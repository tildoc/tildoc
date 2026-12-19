package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/blob"
)

// userRef returns the user id for created_by columns (nil for system jobs).
func (p *Principal) userRef() *string {
	if p == nil || p.Via == "system" || p.Via == "plugin" || p.UserID == "" {
		return nil
	}
	return &p.UserID
}

// PutOptions controls a file write.
type PutOptions struct {
	Protocol      string            // web | api | webdav | sftp | s3 ("" = api)
	ImportID      string            // explicit import batch (optional)
	ClientRoot    string            // client side root for new imports (optional)
	Meta          map[string]string // user metadata stored on the version
	CreateParents bool
	SHA256        string // the upload must hash to this (hex), or it is refused
	IfMatch       string // only replace the file with this ETag; "*": it must exist
	CreateOnly    bool   // only if nothing exists at the path
}

// PutResult describes what a write did.
type PutResult struct {
	File        *FileInfo
	NewLink     bool // a new link was created
	NewVersion  bool // an existing document got a new version
	NewDocument bool // a new document was created
	NewBlob     bool // bytes were not stored before
}

// PutFile streams r into the space at path segs (last segment = file name).
// A file at that path gets a new version; any other path gets a document of
// its own, whatever the content: only the bytes are stored once.
func (s *Service) PutFile(ctx context.Context, p *Principal, spaceID string, segs []string, r io.Reader, opt PutOptions) (*PutResult, error) {
	if len(segs) == 0 {
		return nil, errf(ErrInvalid, "file name required")
	}
	if err := s.requireAddOrWrite(ctx, s.DB, p, spaceID); err != nil {
		return nil, err
	}
	st, err := s.Blobs.Stage(r, s.Cfg.MaxUploadBytes)
	if errors.Is(err, blob.ErrTooLarge) {
		return nil, errf(ErrTooLarge, "file exceeds the upload limit")
	}
	if err != nil {
		return nil, err
	}
	return s.PutStaged(ctx, p, spaceID, segs, st, opt)
}

// PutStaged commits an already staged blob at path segs. The staged blob is
// consumed in every case.
func (s *Service) PutStaged(ctx context.Context, p *Principal, spaceID string, segs []string, st *blob.Staged, opt PutOptions) (*PutResult, error) {
	if len(segs) == 0 {
		s.Blobs.Discard(st)
		return nil, errf(ErrInvalid, "file name required")
	}
	if err := s.requireAddOrWrite(ctx, s.DB, p, spaceID); err != nil {
		s.Blobs.Discard(st)
		return nil, err
	}
	if opt.SHA256 != "" && !strings.EqualFold(opt.SHA256, st.SHA256.Hex()) {
		s.Blobs.Discard(st)
		return nil, errf(ErrChecksum, "the upload does not match its checksum")
	}
	if opt.Protocol == "" {
		opt.Protocol = "api"
	}
	c := s.claim(st)
	defer c.discardUnused()
	res := &PutResult{}
	var linkID string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := actAs(ctx, tx, p); err != nil {
			return err
		}
		if err := c.commit(ctx, tx); err != nil {
			return err
		}
		*res = PutResult{NewBlob: c.isNew}
		if err := s.registerBlobTx(ctx, tx, st); err != nil {
			return err
		}
		dirSegs, name := segs[:len(segs)-1], segs[len(segs)-1]
		var folderID string
		if opt.CreateParents {
			id, err := s.mkdirAllTx(ctx, tx, p, spaceID, dirSegs)
			if err != nil {
				return err
			}
			folderID = id
		} else {
			id, n, err := resolveFolder(ctx, tx, spaceID, dirSegs)
			if err != nil {
				return err
			}
			if n != len(dirSegs) {
				return errf(ErrNotFound, "parent folder %q not found", JoinPath(dirSegs...))
			}
			folderID = id
		}
		if _, err := lockFolder(ctx, tx, folderID); err != nil {
			return err
		}
		fold, existing, err := child(ctx, tx, folderID, name)
		if err != nil {
			return err
		}
		if fold != "" {
			return errf(ErrIsFolder, "%q is a folder", name)
		}
		if existing == "" {
			if existing, err = s.reviveTx(ctx, tx, p, folderID, name); err != nil {
				return err
			}
		}
		if err := s.checkPreconditions(ctx, tx, existing, opt); err != nil {
			return err
		}
		if existing != "" {
			linkID = existing
			changed, err := s.writeVersionTx(ctx, tx, p, existing, st.SHA256, opt.Protocol, opt.Meta)
			res.NewVersion = changed
			return err
		}
		if err := s.requireCap(ctx, tx, p, spaceID, CapAdd); err != nil {
			return err
		}
		docID, err := s.createDocTx(ctx, tx, p, spaceID, st.SHA256, opt.Protocol, opt.Meta)
		if err != nil {
			return err
		}
		res.NewDocument = true
		importID, err := s.importTx(ctx, tx, p, spaceID, opt)
		if err != nil {
			return err
		}
		linkID, err = createLinkTx(ctx, tx, p, docID, folderID, name, importID, JoinPath(segs...))
		res.NewLink = true
		return err
	})
	if err != nil {
		return nil, err
	}
	res.File, err = scanFile(s.DB.QueryRow(ctx, fileSelect+` WHERE l.id=$1`, linkID))
	return res, err
}

// checkPreconditions applies If-Match and create-only to the file at the path.
func (s *Service) checkPreconditions(ctx context.Context, tx pgx.Tx, linkID string, opt PutOptions) error {
	if linkID == "" {
		if opt.IfMatch != "" {
			return errf(ErrPrecondition, "there is no file to replace")
		}
		return nil
	}
	if opt.CreateOnly {
		return errf(ErrPrecondition, "a file already exists at this path")
	}
	if opt.IfMatch == "" || opt.IfMatch == "*" {
		return nil
	}
	var md5 string
	err := tx.QueryRow(ctx, `SELECT encode(b.md5, 'hex') FROM entries l JOIN document_heads d ON d.id = l.document_id
		JOIN blobs b ON b.sha256 = d.sha256 WHERE l.id = $1`, linkID).Scan(&md5)
	if err != nil {
		return err
	}
	if strings.Trim(opt.IfMatch, `"`) != md5 {
		return errf(ErrPrecondition, "the file has changed")
	}
	return nil
}

// registerBlobTx records blob metadata and schedules processing for new content.
func (s *Service) registerBlobTx(ctx context.Context, tx pgx.Tx, st *blob.Staged) error {
	_, err := tx.Exec(ctx, `INSERT INTO blobs(sha256, md5, size, mime) VALUES($1,$2,$3,$4)
		ON CONFLICT (sha256) DO NOTHING`, st.SHA256[:], st.MD5[:], st.Size, DetectMIME(st.Head))
	if err != nil {
		return err
	}
	return s.ensureStepsTx(ctx, tx, st.SHA256)
}

func (s *Service) createDocTx(ctx context.Context, tx pgx.Tx, p *Principal, spaceID string, sha blob.SHA256, source string, meta map[string]string) (string, error) {
	var id string
	if meta == nil {
		meta = map[string]string{}
	}
	err := tx.QueryRow(ctx, `INSERT INTO documents(space_id, current_version, created_by)
		VALUES($1,1,$2) RETURNING id::text`, spaceID, p.userRef()).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO document_versions(document_id, version, sha256, created_by, source, meta)
		VALUES($1,1,$2,$3,$4,$5)`, id, sha[:], p.userRef(), source, meta); err != nil {
		return "", err
	}
	return id, s.applyStoredResultsTx(ctx, tx, id, spaceID, sha)
}

func createLinkTx(ctx context.Context, tx pgx.Tx, p *Principal, docID, folderID, name string, importID *string, origPath string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO entries(space_id, kind, document_id, parent_id, name, import_id, original_path, created_by)
		SELECT space_id, 'link', id, $2, $3, $4, $5, $6 FROM documents WHERE id=$1 RETURNING id::text`,
		docID, folderID, name, importID, origPath, p.userRef()).Scan(&id)
	return id, err
}

// writeVersionTx appends a version with sha to the document behind linkID.
// Every place of the document shows the new version. Returns whether
// anything changed.
func (s *Service) writeVersionTx(ctx context.Context, tx pgx.Tx, p *Principal, linkID string, sha blob.SHA256, source string, meta map[string]string) (bool, error) {
	var docID string
	if err := tx.QueryRow(ctx, `SELECT document_id::text FROM entries WHERE id=$1 AND kind='link'`, linkID).Scan(&docID); err != nil {
		return false, err
	}
	var cur []byte
	var ver int
	var spaceID string
	err := tx.QueryRow(ctx, `SELECT v.sha256, d.current_version, d.space_id::text
		FROM documents d JOIN document_versions v ON v.document_id = d.id AND v.version = d.current_version
		WHERE d.id=$1 FOR UPDATE OF d`, docID).Scan(&cur, &ver, &spaceID)
	if err != nil {
		return false, err
	}
	if string(cur) == string(sha[:]) {
		return false, nil
	}
	if err := s.requireCap(ctx, tx, p, spaceID, CapWrite); err != nil {
		return false, err
	}
	if meta == nil {
		meta = map[string]string{}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_versions(document_id, version, sha256, created_by, source, meta)
		VALUES($1,$2,$3,$4,$5,$6)`, docID, ver+1, sha[:], p.userRef(), source, meta); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE documents SET current_version=$2, updated_at=now() WHERE id=$1`, docID, ver+1)
	return true, err
}

// copyDocTx creates a document in targetSpace holding the current content of
// docID as its one version. The copy knows where it came from; the history
// stays with the original. Tags come along, nothing else does.
func (s *Service) copyDocTx(ctx context.Context, tx pgx.Tx, p *Principal, docID, targetSpace string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO documents(space_id, current_version, created_by, copied_from, copied_version)
		SELECT $2, 1, $3, id, current_version FROM documents WHERE id=$1 RETURNING id::text`, docID, targetSpace, p.userRef()).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO document_versions(document_id, version, sha256, created_by, source, meta)
		SELECT $2, 1, sha256, $3, 'copy', meta FROM document_heads WHERE id=$1`, docID, id, p.userRef()); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO document_tags(document_id, tag_id, added_by, added_at, source)
		SELECT $2, tag_id, added_by, added_at, source FROM document_tags WHERE document_id=$1`, docID, id)
	return id, err
}

// importTx returns the import batch for a write: the explicit one, or the
// caller's current batch for (protocol, space), opening a new one after 10
// minutes of inactivity.
func (s *Service) importTx(ctx context.Context, tx pgx.Tx, p *Principal, spaceID string, opt PutOptions) (*string, error) {
	if p.userRef() == nil {
		return nil, nil
	}
	proto := opt.Protocol
	if proto == "" {
		proto = "api"
	}
	if opt.ImportID != "" {
		tag, err := tx.Exec(ctx, `UPDATE imports SET last_activity_at=now() WHERE id=$1 AND user_id=$2 AND space_id=$3`,
			opt.ImportID, p.UserID, spaceID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, errf(ErrInvalid, "unknown import")
		}
		return &opt.ImportID, nil
	}
	var id string
	err := tx.QueryRow(ctx, `UPDATE imports SET last_activity_at=now() WHERE id = (
		SELECT id FROM imports WHERE user_id=$1 AND protocol=$2 AND space_id=$3 AND last_activity_at > now() - interval '10 minutes'
		ORDER BY last_activity_at DESC LIMIT 1) RETURNING id::text`, p.UserID, proto, spaceID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO imports(user_id, space_id, protocol, client_root) VALUES($1,$2,$3,$4) RETURNING id::text`,
			p.UserID, spaceID, proto, opt.ClientRoot).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// Import is an upload batch.
type Import struct {
	ID         string    `json:"id"`
	SpaceID    string    `json:"space_id"`
	Protocol   string    `json:"protocol"`
	ClientRoot string    `json:"client_root"`
	CreatedAt  time.Time `json:"created_at"`
	LastActive time.Time `json:"last_activity_at"`
	Files      int       `json:"files"`
}

// CreateImport opens an explicit upload batch (used by the web UI).
func (s *Service) CreateImport(ctx context.Context, p *Principal, spaceID, protocol, clientRoot string) (*Import, error) {
	if err := s.requireAddOrWrite(ctx, s.DB, p, spaceID); err != nil { // each file is checked again when it is written
		return nil, err
	}
	im := &Import{SpaceID: spaceID, Protocol: protocol, ClientRoot: clientRoot}
	err := s.DB.QueryRow(ctx, `INSERT INTO imports(user_id, space_id, protocol, client_root) VALUES($1,$2,$3,$4)
		RETURNING id::text, created_at, last_activity_at`, p.UserID, spaceID, protocol, clientRoot).
		Scan(&im.ID, &im.CreatedAt, &im.LastActive)
	return im, err
}

// ListImports lists the caller's imports.
func (s *Service) ListImports(ctx context.Context, p *Principal, limit int) ([]Import, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.DB.Query(ctx, `SELECT i.id::text, i.space_id::text, i.protocol, i.client_root, i.created_at, i.last_activity_at,
		(SELECT count(*) FROM entries l WHERE l.import_id = i.id)
		FROM imports i WHERE i.user_id=$1 ORDER BY i.last_activity_at DESC LIMIT $2`, p.UserID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Import{}
	for rows.Next() {
		var im Import
		if err := rows.Scan(&im.ID, &im.SpaceID, &im.Protocol, &im.ClientRoot, &im.CreatedAt, &im.LastActive, &im.Files); err != nil {
			return nil, err
		}
		out = append(out, im)
	}
	return out, rows.Err()
}

// AddDocumentVersion uploads a new version to a document itself.
func (s *Service) AddDocumentVersion(ctx context.Context, p *Principal, docID string, r io.Reader, source string) (*Document, error) {
	return s.addDocumentVersion(ctx, p, docID, r, source, nil)
}

// addDocumentVersion: with onlyOver the version is added only while that is
// still the document's content (ErrConflict otherwise).
func (s *Service) addDocumentVersion(ctx context.Context, p *Principal, docID string, r io.Reader, source string, onlyOver *blob.SHA256) (*Document, error) {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	if d.DeletedAt != nil {
		return nil, errf(ErrInvalid, "document is in trash")
	}
	if err := s.requireDocCap(ctx, s.DB, p, docID, d.SpaceID, CapWrite); err != nil {
		return nil, err
	}
	st, err := s.Blobs.Stage(r, s.Cfg.MaxUploadBytes)
	if errors.Is(err, blob.ErrTooLarge) {
		return nil, errf(ErrTooLarge, "file exceeds the upload limit")
	}
	if err != nil {
		return nil, err
	}
	c := s.claim(st)
	defer c.discardUnused()
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := c.commit(ctx, tx); err != nil {
			return err
		}
		if err := s.registerBlobTx(ctx, tx, st); err != nil {
			return err
		}
		var cur []byte
		var ver int
		if err := tx.QueryRow(ctx, `SELECT v.sha256, d.current_version FROM documents d
				JOIN document_versions v ON v.document_id = d.id AND v.version = d.current_version
				WHERE d.id=$1 FOR UPDATE OF d`, docID).Scan(&cur, &ver); err != nil {
			return err
		}
		if onlyOver != nil && string(cur) != string(onlyOver[:]) {
			return errf(ErrConflict, "the document has changed")
		}
		if string(cur) == string(st.SHA256[:]) {
			return nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO document_versions(document_id, version, sha256, created_by, source)
			VALUES($1,$2,$3,$4,$5)`, docID, ver+1, st.SHA256[:], p.userRef(), source); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE documents SET current_version=$2, updated_at=now() WHERE id=$1`, docID, ver+1)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetDocument(ctx, p, docID)
}

// RestoreVersion makes an old version current again (as a new version).
func (s *Service) RestoreVersion(ctx context.Context, p *Principal, docID string, version int) (*Document, error) {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	if err := s.requireDocCap(ctx, s.DB, p, docID, d.SpaceID, CapWrite); err != nil { // like any other write to this document
		return nil, err
	}
	if d.DeletedAt != nil {
		return nil, errf(ErrInvalid, "document is in trash")
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var sha []byte
		err := tx.QueryRow(ctx, `SELECT sha256 FROM document_versions WHERE document_id=$1 AND version=$2`, docID, version).Scan(&sha)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(ErrNotFound, "version not found")
		}
		if err != nil {
			return err
		}
		var ver int
		var cur []byte
		if err := tx.QueryRow(ctx, `SELECT d.current_version, v.sha256 FROM documents d
				JOIN document_versions v ON v.document_id = d.id AND v.version = d.current_version
				WHERE d.id=$1 FOR UPDATE OF d`, docID).Scan(&ver, &cur); err != nil {
			return err
		}
		if string(cur) == string(sha) {
			return nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO document_versions(document_id, version, sha256, created_by, source, restored_from)
			VALUES($1,$2,$3,$4,'restore',$5)`, docID, ver+1, sha, p.userRef(), version); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE documents SET current_version=$2, updated_at=now() WHERE id=$1`, docID, ver+1)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetDocument(ctx, p, docID)
}

// uniqueName returns name or "name (n).ext" not taken in folder.
func uniqueName(ctx context.Context, tx pgx.Tx, folderID, name, tag string) (string, error) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if ext == name {
		ext, base = "", name
	}
	cand := name
	for i := 1; i < 1000; i++ {
		f, l, err := child(ctx, tx, folderID, cand)
		if err != nil {
			return "", err
		}
		if f == "" && l == "" {
			return cand, nil
		}
		if i == 1 {
			cand = fmt.Sprintf("%s (%s)%s", base, tag, ext)
		} else {
			cand = fmt.Sprintf("%s (%s %d)%s", base, tag, i, ext)
		}
	}
	return "", errf(ErrConflict, "no free name for %q", name)
}
