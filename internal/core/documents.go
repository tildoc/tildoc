package core

import (
	"context"
	"encoding/hex"
	"errors"
	"mime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/blob"
)

// Document is the identity of a piece of content in a space.
type Document struct {
	ID            string        `json:"id"`
	SpaceID       string        `json:"space_id"`
	Version       int           `json:"version"`
	SHA256        blob.SHA256   `json:"sha256"`
	MD5           string        `json:"md5"`
	Size          int64         `json:"size"`
	MIME          string        `json:"mime"`
	Status        string        `json:"status"`
	ProcessError  string        `json:"process_error,omitempty"`
	Facts         []Fact        `json:"facts"`
	Access        string        `json:"access"` // open | held | blocked (processing plugins)
	CreatedAt     time.Time     `json:"created_at"`
	UpdatedAt     time.Time     `json:"updated_at"`
	DeletedAt     *time.Time    `json:"deleted_at"`
	Copy          bool          `json:"copy"`           // made as a copy of another document
	CopiedFrom    *string       `json:"copied_from"`    // which one (only with rights on it),
	CopiedVersion *int          `json:"copied_version"` // and from which version
	HasText       bool          `json:"has_text"`
	Versions      []VersionInfo `json:"versions"`
	Links         []LinkRef     `json:"links"`
	// SameContent: places of other documents with identical current content
	// (e.g. the same file uploaded to a personal and a team space; stored and
	// processed once, but a separate document per space). Only places in
	// spaces the caller can read.
	SameContent []ContentPlace `json:"same_content"`
	// EditLease: someone edits the document in the web editor right now.
	EditLease *EditLease `json:"edit_lease"`
	// OfficeSession: the document is open in Collabora right now.
	OfficeSession *OfficeSession  `json:"office_session"`
	Caps          []string        `json:"caps"` // the caller's permissions on this document
	Tags          []TagRef        `json:"tags"`
	Collections   []CollectionRef `json:"collections"` // the caller's collections containing it
	Variants      []Variant       `json:"variants"`    // derived variants of the current content
	Name          string          `json:"name"`        // name of the first live link (or last deleted)
}

// Variant is a derived variant of the current content. Variants form a
// tree through Input, the file the plugin ran on.
type Variant struct {
	Kind        string         `json:"kind"` // named by the plugin
	SHA256      blob.SHA256    `json:"sha256"`
	Input       blob.SHA256    `json:"input"`
	Engine      string         `json:"engine"`
	Meta        map[string]any `json:"meta"`
	Size        int64          `json:"size"`
	CreatedAt   time.Time      `json:"created_at"`
	Plugin      string         `json:"plugin"`
	Description string         `json:"description"`
	SearchText  bool           `json:"search_text"` // its text is used for search and the text view
}

// VersionInfo describes one version with its own variant tree.
type VersionInfo struct {
	Version   int               `json:"version"`
	Name      string            `json:"name,omitempty"` // given by its people (RenameVersion)
	SHA256    blob.SHA256       `json:"sha256"`
	Size      int64             `json:"size"`
	MIME      string            `json:"mime"`
	CreatedAt time.Time         `json:"created_at"`
	CreatedBy string            `json:"created_by"`
	Source    string            `json:"source"`
	Meta      map[string]string `json:"meta,omitempty"`
	Facts     []Fact            `json:"facts"`
	Variants  []Variant         `json:"variants"`
	// RestoredFrom: this version re-added the content of an earlier one.
	RestoredFrom *int `json:"restored_from,omitempty"`
	// ContinuedFrom: the content equals a variant (or the original) of an
	// earlier version, e.g. a variant uploaded as a new version.
	// Derived from the content hashes, not stored.
	ContinuedFrom *Continuation `json:"continued_from,omitempty"`
}

// Continuation points at the node of the history a version continues from.
type Continuation struct {
	Version int    `json:"version"`
	Variant string `json:"variant,omitempty"` // "" = that version itself, else the variant kind
}

// linkHistory derives ContinuedFrom for versions sorted ascending: the
// nearest earlier version whose original or variant has the same content.
func linkHistory(vs []VersionInfo) {
	for k := range vs {
		if vs[k].RestoredFrom != nil {
			continue
		}
		for j := k - 1; j >= 0 && vs[k].ContinuedFrom == nil; j-- {
			if j < k-1 && vs[j].SHA256 == vs[k].SHA256 {
				vs[k].ContinuedFrom = &Continuation{Version: vs[j].Version}
				break
			}
			for _, v := range vs[j].Variants {
				if v.SHA256 == vs[k].SHA256 {
					vs[k].ContinuedFrom = &Continuation{Version: vs[j].Version, Variant: v.Kind}
					break
				}
			}
		}
	}
}

// LinkRef is a place where a document appears.
type LinkRef struct {
	ID           string    `json:"id"`
	FolderID     string    `json:"folder_id"`
	Name         string    `json:"name"`
	Path         string    `json:"path"`
	OriginalPath string    `json:"original_path"`
	ImportID     *string   `json:"import_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// ContentPlace is a place of another document with the same content.
type ContentPlace struct {
	LinkRef
	SpaceID    string `json:"space_id"`
	DocumentID string `json:"document_id"`
}

// sameContentPlaces lists live places of other documents whose current
// content equals sha, restricted to the spaces p can read.
// sameContent: the places e of other documents h with the current content
// q.sha of document q.id, in the spaces $3. Empty content is nobody's place.
const sameContent = `document_heads h JOIN entries e ON e.document_id = h.id AND e.kind = 'link' AND e.deleted_at IS NULL
	JOIN blobs hb ON hb.sha256 = h.sha256 AND hb.size > 0
	WHERE h.sha256 = q.sha AND h.id <> q.id AND h.deleted_at IS NULL AND h.space_id = ANY($3::uuid[])`

const sameContentCount = `SELECT count(*) FROM ` + sameContent

func (s *Service) sameContentPlaces(ctx context.Context, p *Principal, docID string, sha blob.SHA256) ([]ContentPlace, error) {
	out := []ContentPlace{}
	spaces, err := s.readableSpaceIDs(ctx, p)
	if err != nil || len(spaces) == 0 {
		return out, err
	}
	rows, err := s.DB.Query(ctx, `
		SELECT e.id::text, e.parent_id::text, e.name, folder_path(e.parent_id) || '/' || e.name, e.original_path, e.import_id::text,
		       e.created_at, e.space_id::text, e.document_id::text
		FROM (SELECT $1::uuid AS id, $2::bytea AS sha) q, `+sameContent+`
		ORDER BY e.created_at`, docID, sha[:], spaces)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ContentPlace
		if err := rows.Scan(&c.ID, &c.FolderID, &c.Name, &c.Path, &c.OriginalPath, &c.ImportID, &c.CreatedAt, &c.SpaceID, &c.DocumentID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetDocument returns a document with versions and links (read permission).
func (s *Service) GetDocument(ctx context.Context, p *Principal, id string) (*Document, error) {
	if !looksLikeUUID(id) {
		return nil, errf(ErrNotFound, "document not found")
	}
	d := &Document{ID: id}
	var sha, md5 []byte
	err := s.DB.QueryRow(ctx, `
		SELECT d.space_id::text, d.current_version, d.sha256, b.md5, b.size, b.mime,
		       blob_status(d.sha256), blob_step_error(d.sha256),
		       d.created_at, d.updated_at, d.deleted_at, d.copied_from::text, d.copied_version,
		       t.sha256 IS NOT NULL
		FROM document_heads d JOIN blobs b ON b.sha256=d.sha256
		LEFT JOIN blob_texts t ON t.sha256=search_text_of(d.sha256)
		WHERE d.id=$1`, id).Scan(&d.SpaceID, &d.Version, &sha, &md5, &d.Size, &d.MIME, &d.Status,
		&d.ProcessError, &d.CreatedAt, &d.UpdatedAt, &d.DeletedAt, &d.CopiedFrom, &d.CopiedVersion, &d.HasText)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errf(ErrNotFound, "document not found")
	}
	if err != nil {
		return nil, err
	}
	caps, err := s.docCaps(ctx, s.DB, p, id, d.SpaceID)
	if err != nil {
		return nil, err
	}
	if !caps.Has(CapView) {
		return nil, errf(ErrNotFound, "document not found")
	}
	if d.DeletedAt != nil { // the trash belongs to the space: a grant on the file alone ends with it
		if sc, err := s.spaceCaps(ctx, s.DB, p, d.SpaceID); err != nil || !sc.Has(CapView) {
			return nil, errf(ErrNotFound, "document not found")
		}
	}
	d.Caps = caps.Names()
	copy(d.SHA256[:], sha)
	d.MD5 = hex.EncodeToString(md5)

	rows, err := s.DB.Query(ctx, `SELECT v.version, v.sha256, b.size, b.mime, v.created_at, coalesce(u.username,''), v.source, v.meta,
		v.restored_from, coalesce(v.name, '')
		FROM document_versions v JOIN blobs b ON b.sha256=v.sha256 LEFT JOIN users u ON u.id=v.created_by
		WHERE v.document_id=$1 ORDER BY v.version`, id)
	if err != nil {
		return nil, err
	}
	var shas [][]byte
	for rows.Next() {
		var v VersionInfo
		var vs []byte
		if err := rows.Scan(&v.Version, &vs, &v.Size, &v.MIME, &v.CreatedAt, &v.CreatedBy, &v.Source, &v.Meta, &v.RestoredFrom, &v.Name); err != nil {
			rows.Close()
			return nil, err
		}
		copy(v.SHA256[:], vs)
		d.Versions = append(d.Versions, v)
		shas = append(shas, vs)
	}
	rows.Close()
	variants, err := s.variantsOf(ctx, shas)
	if err != nil {
		return nil, err
	}
	for i := range d.Versions {
		d.Versions[i].Variants = variants[d.Versions[i].SHA256]
		if d.Versions[i].Variants == nil {
			d.Versions[i].Variants = []Variant{}
		}
	}
	linkHistory(d.Versions)
	slices.Reverse(d.Versions) // newest first, as before

	rows, err = s.DB.Query(ctx, `SELECT id::text, coalesce(parent_id::text,''), name,
		CASE WHEN deleted_at IS NULL THEN folder_path(parent_id) || '/' || name ELSE deleted_path END,
		original_path, import_id::text, created_at, deleted_at IS NOT NULL
		FROM entries WHERE document_id=$1 AND (deleted_at IS NULL OR $2) ORDER BY created_at`, id, d.DeletedAt != nil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d.Links = []LinkRef{}
	var lastDeleted string
	for rows.Next() {
		var l LinkRef
		var deleted bool
		if err := rows.Scan(&l.ID, &l.FolderID, &l.Name, &l.Path, &l.OriginalPath, &l.ImportID, &l.CreatedAt, &deleted); err != nil {
			return nil, err
		}
		if deleted {
			lastDeleted = l.Name
			continue
		}
		if d.Name == "" {
			d.Name = l.Name
		}
		d.Links = append(d.Links, l)
	}
	if d.Name == "" {
		d.Name = lastDeleted
	}
	d.MIME = displayMIME(d.Name, d.MIME)
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if d.Tags, err = documentTags(ctx, s.DB, id); err != nil {
		return nil, err
	}
	if p.UserID != "" {
		if d.Collections, err = s.documentCollections(ctx, p, id); err != nil {
			return nil, err
		}
	}
	if err := s.loadVariants(ctx, d); err != nil {
		return nil, err
	}
	if d.Facts, err = s.factsOf(ctx, d.SHA256); err != nil {
		return nil, err
	}
	for i := range d.Versions {
		if d.Versions[i].Facts, err = s.factsOf(ctx, d.Versions[i].SHA256); err != nil {
			return nil, err
		}
	}
	if d.SameContent, err = s.sameContentPlaces(ctx, p, id, d.SHA256); err != nil {
		return nil, err
	}
	if d.EditLease, err = s.editLease(ctx, p, id); err != nil {
		return nil, err
	}
	if d.OfficeSession, err = s.officeSession(ctx, id); err != nil {
		return nil, err
	}
	if space, err := s.spaceCaps(ctx, s.DB, p, d.SpaceID); err != nil {
		return nil, err
	} else if !space.Has(CapView) { // shared as a single file: nothing about where it lives
		d.Links, d.SameContent = []LinkRef{}, []ContentPlace{}
	}
	if err := s.DB.QueryRow(ctx, `SELECT blob_access($1, $2::uuid)`, d.SHA256[:], d.SpaceID).Scan(&d.Access); err != nil {
		return nil, err
	}
	// that it is a copy is its own business; of which document only with rights there
	d.Copy = d.CopiedFrom != nil
	if d.Copy {
		if _, _, err := s.viewableDocument(ctx, p, *d.CopiedFrom); err != nil {
			d.CopiedFrom, d.CopiedVersion = nil, nil
		}
	}
	return d, nil
}

func (s *Service) loadVariants(ctx context.Context, d *Document) error {
	vs, err := s.variantsOf(ctx, [][]byte{d.SHA256[:]})
	if err != nil {
		return err
	}
	d.Variants = vs[d.SHA256]
	if d.Variants == nil {
		d.Variants = []Variant{}
	}
	return nil
}

// variantsOf returns the derived variants of several contents, by source.
func (s *Service) variantsOf(ctx context.Context, sources [][]byte) (map[blob.SHA256][]Variant, error) {
	out := map[blob.SHA256][]Variant{}
	rows, err := s.DB.Query(ctx, `SELECT x.source_sha256, x.kind, x.derived_sha256, x.input_sha256, x.engine, x.meta, b.size, x.created_at,
		x.provides_text, x.plugin, x.description
		FROM blob_derivatives x JOIN blobs b ON b.sha256 = x.derived_sha256
		WHERE x.source_sha256 = ANY($1) ORDER BY x.created_at`, sources)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Variant
		var src, der, in []byte
		if err := rows.Scan(&src, &v.Kind, &der, &in, &v.Engine, &v.Meta, &v.Size, &v.CreatedAt, &v.SearchText, &v.Plugin, &v.Description); err != nil {
			return nil, err
		}
		copy(v.SHA256[:], der)
		copy(v.Input[:], in)
		var key blob.SHA256
		copy(key[:], src)
		out[key] = append(out[key], v)
	}
	return out, rows.Err()
}

// ContentInfo describes content returned by OpenDocument.
type ContentInfo struct {
	Name    string
	Size    int64
	MIME    string
	SHA256  blob.SHA256
	MD5     string
	ModTime time.Time
}

// OpenDocument opens the content of a document version. version 0 means
// current; variant names one of its variants.
//
// inline: for showing it in the browser, which needs only view; anything else
// (and any type the browser can't render itself) needs download.
func (s *Service) OpenDocument(ctx context.Context, p *Principal, docID string, version int, variant string, inline bool) (blob.File, *ContentInfo, error) {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return nil, nil, err
	}
	ci := &ContentInfo{Name: d.Name, ModTime: d.UpdatedAt}
	sha := d.SHA256
	if version != 0 && version != d.Version {
		found := false
		for _, v := range d.Versions {
			if v.Version == version {
				sha, ci.ModTime, found = v.SHA256, v.CreatedAt, true
			}
		}
		if !found {
			return nil, nil, errf(ErrNotFound, "version not found")
		}
	}
	if err := s.requireReadable(ctx, s.DB, sha, d.SpaceID); err != nil {
		return nil, nil, err
	}
	if variant != "" && variant != "original" {
		var derived []byte
		err := s.DB.QueryRow(ctx, `SELECT derived_sha256 FROM blob_derivatives WHERE source_sha256=$1 AND kind=$2`,
			sha[:], variant).Scan(&derived)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, errf(ErrNotFound, "this variant does not exist")
		}
		if err != nil {
			return nil, nil, err
		}
		copy(sha[:], derived)
	}
	f, ci, err := s.openBlob(ctx, sha, ci)
	if err != nil {
		return nil, nil, err
	}
	if !inline || !InlineSafe(ci.MIME) {
		if err := s.requireDocCap(ctx, s.DB, p, docID, d.SpaceID, CapDownload); err != nil {
			f.Close()
			return nil, nil, err
		}
	}
	return f, ci, nil
}

func (s *Service) openBlob(ctx context.Context, sha blob.SHA256, ci *ContentInfo) (blob.File, *ContentInfo, error) {
	var md5 []byte
	var mt string
	if err := s.DB.QueryRow(ctx, `SELECT md5, size, mime FROM blobs WHERE sha256=$1`, sha[:]).Scan(&md5, &ci.Size, &mt); err != nil {
		return nil, nil, err
	}
	ci.SHA256, ci.MD5, ci.MIME = sha, hex.EncodeToString(md5), displayMIME(ci.Name, mt)
	f, err := s.Blobs.Open(sha)
	if err != nil {
		return nil, nil, err
	}
	return f, ci, nil
}

// OpenFile opens the current content of a link as a file (needs download).
func (s *Service) OpenFile(ctx context.Context, p *Principal, f *FileInfo) (blob.File, error) {
	if err := s.requireDocCap(ctx, s.DB, p, f.DocumentID, f.SpaceID, CapDownload); err != nil {
		return nil, err
	}
	if err := s.requireReadable(ctx, s.DB, f.SHA256, f.SpaceID); err != nil {
		return nil, err
	}
	return s.Blobs.Open(f.SHA256)
}

// PreviewFile opens the content for showing it in the browser (needs view).
func (s *Service) PreviewFile(ctx context.Context, p *Principal, f *FileInfo) (blob.File, error) {
	if err := s.requireDocCap(ctx, s.DB, p, f.DocumentID, f.SpaceID, CapView); err != nil {
		return nil, err
	}
	if err := s.requireReadable(ctx, s.DB, f.SHA256, f.SpaceID); err != nil {
		return nil, err
	}
	return s.Blobs.Open(f.SHA256)
}

// InlineSafe lists the types the browser may render itself: only those can
// be shown without the download permission.
func InlineSafe(mt string) bool {
	base, _, _ := mime.ParseMediaType(mt)
	switch {
	case base == "application/pdf", strings.HasPrefix(base, "text/"):
		return true
	case base == "image/png", base == "image/jpeg", base == "image/gif", base == "image/webp":
		return true
	}
	return false
}

// DocumentText returns extracted text of the current version.
func (s *Service) DocumentText(ctx context.Context, p *Principal, docID string) (string, string, error) {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return "", "", err
	}
	if err := s.requireReadable(ctx, s.DB, d.SHA256, d.SpaceID); err != nil {
		return "", "", err
	}
	var content, method string
	err = s.DB.QueryRow(ctx, `SELECT content, plugin FROM blob_texts WHERE sha256=search_text_of($1)`, d.SHA256[:]).Scan(&content, &method)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", errf(ErrNotFound, "no text available")
	}
	return content, method, err
}

// Reprocess runs all plugins again on a document's current content.
func (s *Service) Reprocess(ctx context.Context, p *Principal, docID string) error {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return err
	}
	if err := s.requireDocCap(ctx, s.DB, p, d.ID, d.SpaceID, CapWrite); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE blob_steps SET status='waiting', force=true, error='', attempts=0, lease_until=NULL, updated_at=now() WHERE sha256=$1`, d.SHA256[:]); err != nil {
			return err
		}
		return s.advanceTx(ctx, tx, d.SHA256)
	})
}

// ReprocessAll queues the steps with the given statuses again (admin only).
// Empty statuses = everything.
func (s *Service) ReprocessAll(ctx context.Context, p *Principal, statuses []string) (int, error) {
	if err := requireInst(p, InstSettings); err != nil {
		return 0, err
	}
	n := 0
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE blob_steps SET status='waiting', force=true, error='', attempts=0, lease_until=NULL, updated_at=now()
			WHERE (cardinality($1::text[]) = 0 OR status = ANY($1::text[]))
			  AND sha256 NOT IN (SELECT derived_sha256 FROM blob_derivatives)
			RETURNING sha256`, statuses)
		if err != nil {
			return err
		}
		shas, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		n = len(shas)
		for _, raw := range shas {
			var sha blob.SHA256
			copy(sha[:], raw)
			if err := s.advanceTx(ctx, tx, sha); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// versionNameMax bounds the name of a version (the schema holds the same).
const versionNameMax = 120

// RenameVersion gives a version a name of its own, or takes it away (empty).
// Its content, number and place in the history stay as they are.
func (s *Service) RenameVersion(ctx context.Context, p *Principal, docID string, version int, name string) (*Document, error) {
	if !looksLikeUUID(docID) {
		return nil, errf(ErrNotFound, "document not found")
	}
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > versionNameMax || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return nil, errf(ErrInvalid, "a version name has at most %d characters, in one line", versionNameMax)
	}
	var spaceID string
	err := s.DB.QueryRow(ctx, `SELECT space_id::text FROM documents WHERE id=$1`, docID).Scan(&spaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errf(ErrNotFound, "document not found")
	}
	if err != nil {
		return nil, err
	}
	if err := s.requireDocCap(ctx, s.DB, p, docID, spaceID, CapWrite); err != nil {
		return nil, err
	}
	tag, err := s.DB.Exec(ctx, `UPDATE document_versions SET name = nullif($3, ''), named_at = CASE WHEN $3 = '' THEN NULL ELSE now() END WHERE document_id=$1 AND version=$2`, docID, version, name)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errf(ErrNotFound, "version not found")
	}
	return s.GetDocument(ctx, p, docID)
}
