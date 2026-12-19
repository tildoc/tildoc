package core

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/blob"
)

type linkRow struct {
	ID, DocID, FolderID, Name, SpaceID string
	CreatedAt                          time.Time
	CreatedBy                          *string
}

func loadLinkTx(ctx context.Context, q pgx.Tx, linkID string) (*linkRow, error) {
	l := &linkRow{ID: linkID}
	err := q.QueryRow(ctx, `SELECT document_id::text, parent_id::text, name, space_id::text, created_at, created_by::text
		FROM entries WHERE id=$1 AND kind='link' AND deleted_at IS NULL FOR UPDATE`, linkID).
		Scan(&l.DocID, &l.FolderID, &l.Name, &l.SpaceID, &l.CreatedAt, &l.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errf(ErrNotFound, "file not found")
	}
	return l, err
}

// softDeleteLinkTx moves a link to the trash and trashes its document when
// it was the last live link.
func softDeleteLinkTx(ctx context.Context, tx pgx.Tx, linkID string) error {
	var docID string
	err := tx.QueryRow(ctx, `UPDATE entries SET deleted_at=now(), deleted_path=folder_path(parent_id) || '/' || name, updated_at=now()
		WHERE id=$1 AND kind='link' AND deleted_at IS NULL RETURNING document_id::text`, linkID).Scan(&docID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errf(ErrNotFound, "file not found")
	}
	if err != nil {
		return err
	}
	return trashOrphans(ctx, tx, []string{docID})
}

// retireLinkTx removes the source link after its content was written over
// another link (rename-over). Transient uploads (KIO ".part" files, editor
// temp files: single version, younger than the provenance window, no other
// links) are removed completely instead of filling the trash.
func (s *Service) retireLinkTx(ctx context.Context, tx pgx.Tx, l *linkRow) error {
	var others, versions int
	var created time.Time
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM entries WHERE document_id=d.id AND deleted_at IS NULL AND id<>$2),
		d.current_version, d.created_at FROM documents d WHERE d.id=$1`, l.DocID, l.ID).Scan(&others, &versions, &created)
	if err != nil {
		return err
	}
	if others == 0 && versions == 1 && s.now().Sub(created) < s.Cfg.ProvenanceWindow {
		_, err := tx.Exec(ctx, `DELETE FROM documents WHERE id=$1`, l.DocID)
		return err
	}
	return softDeleteLinkTx(ctx, tx, l.ID)
}

// fileProtocol reports whether the caller is a file protocol client
// (WebDAV, SFTP, S3). Such clients save via temp file + rename; a rename
// shortly after creation then still belongs to the upload and updates the
// link's provenance.
func (p *Principal) fileProtocol() bool { return p.Via == "accesskey" || p.Via == "ssh" }

// reviveTx handles clients that replace files via DELETE + upload (or
// DELETE + rename of a temp file): if a protocol client writes to a path
// whose link the same user deleted within the provenance window (a save
// pattern of their program, never someone else's file) and whose document
// is still in the trash, that link and document are restored so the write
// becomes a new version instead of a new document. Returns the revived
// link id or "".
func (s *Service) reviveTx(ctx context.Context, tx pgx.Tx, p *Principal, folderID, name string) (string, error) {
	if !p.fileProtocol() {
		return "", nil
	}
	var linkID, docID string
	err := tx.QueryRow(ctx, `SELECT l.id::text, l.document_id::text FROM entries l JOIN documents d ON d.id = l.document_id
		WHERE l.parent_id=$1 AND l.name=$2 AND l.deleted_at > now() - make_interval(secs => $3) AND d.deleted_at IS NOT NULL
		  AND (SELECT e.actor_id FROM entry_events e WHERE e.document_id = l.document_id AND e.kind = 'trashed'
		       ORDER BY e.at DESC LIMIT 1) = $4::uuid
		ORDER BY l.deleted_at DESC LIMIT 1 FOR UPDATE OF l, d`, folderID, name, s.Cfg.ProvenanceWindow.Seconds(), p.userRef()).Scan(&linkID, &docID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE entries SET deleted_at=NULL, deleted_path=NULL, updated_at=now() WHERE id=$1`, linkID); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE documents SET deleted_at=NULL WHERE id=$1`, docID)
	return linkID, err
}

// moveLinkTx moves/renames a link. With overwrite, an existing file at the
// destination receives the content as a new version (history preserved).
func (s *Service) moveLinkTx(ctx context.Context, tx pgx.Tx, p *Principal, linkID, dstFolderID, newName string, overwrite bool) (string, error) {
	l, err := loadLinkTx(ctx, tx, linkID)
	if err != nil {
		return "", err
	}
	if newName == "" {
		newName = l.Name
	}
	if err := lockFolders(ctx, tx, l.FolderID, dstFolderID); err != nil {
		return "", err
	}
	var dstSpace string
	if err := tx.QueryRow(ctx, `SELECT space_id::text FROM entries WHERE id=$1 AND kind='folder'`, dstFolderID).Scan(&dstSpace); err != nil {
		return "", err
	}
	fold, other, err := child(ctx, tx, dstFolderID, newName)
	if err != nil {
		return "", err
	}
	if fold != "" {
		return "", errf(ErrIsFolder, "%q is a folder", newName)
	}
	if other == linkID {
		return linkID, nil
	}
	if other == "" && dstSpace == l.SpaceID {
		if other, err = s.reviveTx(ctx, tx, p, dstFolderID, newName); err != nil {
			return "", err
		}
		if other != "" {
			overwrite = true
		}
	}
	if other != "" {
		if !overwrite {
			return "", errf(ErrConflict, "%q already exists", newName)
		}
		if err := s.requireCap(ctx, tx, p, dstSpace, CapWrite); err != nil {
			return "", err
		}
		var otherDoc string
		if err := tx.QueryRow(ctx, `SELECT document_id::text FROM entries WHERE id=$1`, other).Scan(&otherDoc); err != nil {
			return "", err
		}
		if otherDoc != l.DocID {
			var sha []byte
			var meta map[string]string
			if err := tx.QueryRow(ctx, `SELECT sha256, meta FROM document_heads WHERE id=$1`, l.DocID).Scan(&sha, &meta); err != nil {
				return "", err
			}
			var h [32]byte
			copy(h[:], sha)
			if _, err := s.writeVersionTx(ctx, tx, p, other, h, "rename", meta); err != nil {
				return "", err
			}
		}
		return other, s.retireLinkTx(ctx, tx, l)
	}
	if dstSpace == l.SpaceID {
		_, err = tx.Exec(ctx, `UPDATE entries SET parent_id=$2, name=$3, updated_at=now(),
			original_path = CASE WHEN $6 AND created_at > now() - make_interval(secs => $4) AND created_by IS NOT DISTINCT FROM $5::uuid
				THEN folder_path($2) || '/' || $3 ELSE original_path END
			WHERE id=$1`, linkID, dstFolderID, newName, s.Cfg.ProvenanceWindow.Seconds(), p.userRef(), p.fileProtocol())
		return linkID, err
	}
	// cross-space move: the document goes with its only place and keeps its
	// identity and history. One of several places leaves as a copy.
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM entries WHERE document_id=$1 AND deleted_at IS NULL`, l.DocID).Scan(&live); err != nil {
		return "", err
	}
	docID := l.DocID
	if live == 1 {
		if _, err := tx.Exec(ctx, `DELETE FROM entries WHERE document_id=$1 AND deleted_at IS NOT NULL`, docID); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE documents SET space_id=$2 WHERE id=$1`, docID, dstSpace); err != nil {
			return "", err
		}
		// a share was given for the old space; the new space's people didn't give it
		if _, err := tx.Exec(ctx, `DELETE FROM grants WHERE document_id=$1`, docID); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE share_links SET revoked_at = now() WHERE document_id=$1 AND revoked_at IS NULL`, docID); err != nil {
			return "", err
		}
	} else {
		if docID, err = s.copyDocTx(ctx, tx, p, l.DocID, dstSpace); err != nil {
			return "", err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE entries SET document_id=$2, space_id=$3, parent_id=$4, name=$5, updated_at=now() WHERE id=$1`,
		linkID, docID, dstSpace, dstFolderID, newName)
	return linkID, err
}

// MoveLink moves and/or renames a file. dstFolderID "" keeps the folder,
// newName "" keeps the name.
func (s *Service) MoveLink(ctx context.Context, p *Principal, linkID, dstFolderID, newName string, overwrite bool) (*FileInfo, error) {
	f, err := s.GetFile(ctx, p, linkID)
	if err != nil {
		return nil, err
	}
	if dstFolderID == "" {
		dstFolderID = f.FolderID
	}
	if newName != "" {
		if newName, err = NormalizeName(newName); err != nil {
			return nil, err
		}
	}
	dst, err := s.GetFolder(ctx, p, dstFolderID)
	if err != nil {
		return nil, err
	}
	need := CapWrite
	if dst.SpaceID != f.SpaceID {
		need = CapMove
	}
	if err := s.requireCap(ctx, s.DB, p, f.SpaceID, need); err != nil {
		return nil, err
	}
	if dst.SpaceID != f.SpaceID {
		if err := s.requireReadable(ctx, s.DB, f.SHA256, f.SpaceID); err != nil { // see CopyLink
			return nil, err
		}
	}
	if err := s.requireCap(ctx, s.DB, p, dst.SpaceID, CapAdd); err != nil {
		return nil, err
	}
	var result string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := actAs(ctx, tx, p); err != nil {
			return err
		}
		var err error
		result, err = s.moveLinkTx(ctx, tx, p, linkID, dstFolderID, newName, overwrite)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFile(ctx, p, result)
}

func (s *Service) copyLinkTx(ctx context.Context, tx pgx.Tx, p *Principal, linkID, dstFolderID, newName string, overwrite bool) (string, error) {
	var docID, name string
	var sha []byte
	err := tx.QueryRow(ctx, `SELECT l.document_id::text, l.name, d.sha256 FROM entries l
		JOIN document_heads d ON d.id=l.document_id WHERE l.id=$1 AND l.kind='link' AND l.deleted_at IS NULL`, linkID).Scan(&docID, &name, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errf(ErrNotFound, "file not found")
	}
	if err != nil {
		return "", err
	}
	if newName == "" {
		newName = name
	}
	dstSpace, err := lockFolder(ctx, tx, dstFolderID)
	if err != nil {
		return "", err
	}
	fold, other, err := child(ctx, tx, dstFolderID, newName)
	if err != nil {
		return "", err
	}
	if fold != "" {
		return "", errf(ErrIsFolder, "%q is a folder", newName)
	}
	if other == linkID {
		return linkID, nil
	}
	var h [32]byte
	copy(h[:], sha)
	if other != "" {
		if !overwrite {
			return "", errf(ErrConflict, "%q already exists", newName)
		}
		if err := s.requireCap(ctx, tx, p, dstSpace, CapWrite); err != nil {
			return "", err
		}
		_, err := s.writeVersionTx(ctx, tx, p, other, h, "copy", nil)
		return other, err
	}
	target, err := s.copyDocTx(ctx, tx, p, docID, dstSpace)
	if err != nil {
		return "", err
	}
	var path string
	if err := tx.QueryRow(ctx, `SELECT folder_path($1) || '/' || $2`, dstFolderID, newName).Scan(&path); err != nil {
		return "", err
	}
	return createLinkTx(ctx, tx, p, target, dstFolderID, newName, nil, path)
}

// requireTreeReadable refuses a folder whose files hold content a plugin holds
// or blocked: copied or moved into a space where that plugin does not apply,
// it would become readable there.
func (s *Service) requireTreeReadable(ctx context.Context, folderID, spaceID string) error {
	rows, err := s.DB.Query(ctx, `WITH RECURSIVE tree(id) AS (
			SELECT $1::uuid UNION ALL SELECT e.id FROM entries e JOIN tree t ON e.parent_id = t.id AND e.kind = 'folder'
		)
		SELECT DISTINCT d.sha256 FROM entries l JOIN tree t ON l.parent_id = t.id
		JOIN document_heads d ON d.id = l.document_id
		WHERE l.kind = 'link' AND l.deleted_at IS NULL
		  AND d.sha256 IN (SELECT sha256 FROM blob_steps WHERE access <> 'open')`, folderID)
	if err != nil {
		return err
	}
	shas, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	for _, sha := range shas {
		var h blob.SHA256
		copy(h[:], sha)
		if err := s.requireReadable(ctx, s.DB, h, spaceID); err != nil {
			return err
		}
	}
	return nil
}

// CopyLink copies a file: a new document with the current content as its one
// version, which knows what it was copied from. No bytes are stored again.
func (s *Service) CopyLink(ctx context.Context, p *Principal, linkID, dstFolderID, newName string, overwrite bool) (*FileInfo, error) {
	src, err := s.GetFile(ctx, p, linkID)
	if err != nil {
		return nil, err
	}
	if err := s.requireDocCap(ctx, s.DB, p, src.DocumentID, src.SpaceID, CapDownload); err != nil { // a copy is a download
		return nil, err
	}
	// held or blocked content must not become readable through a copy into a
	// space where the checking plugin does not apply
	if err := s.requireReadable(ctx, s.DB, src.SHA256, src.SpaceID); err != nil {
		return nil, err
	}
	if newName != "" {
		var err error
		if newName, err = NormalizeName(newName); err != nil {
			return nil, err
		}
	}
	dst, err := s.GetFolder(ctx, p, dstFolderID)
	if err != nil {
		return nil, err
	}
	if err := s.requireCap(ctx, s.DB, p, dst.SpaceID, CapAdd); err != nil {
		return nil, err
	}
	var result string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := actAs(ctx, tx, p); err != nil {
			return err
		}
		var err error
		result, err = s.copyLinkTx(ctx, tx, p, linkID, dstFolderID, newName, overwrite)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFile(ctx, p, result)
}

// CopyFolder copies a folder tree. The destination must not exist.
func (s *Service) CopyFolder(ctx context.Context, p *Principal, folderID, dstParentID, newName string) (*FolderInfo, error) {
	src, err := s.GetFolder(ctx, p, folderID)
	if err != nil {
		return nil, err
	}
	if err := s.requireCap(ctx, s.DB, p, src.SpaceID, CapDownload); err != nil { // a copy is a download
		return nil, err
	}
	if newName == "" {
		newName = src.Name
	}
	if newName, err = NormalizeName(newName); err != nil {
		return nil, err
	}
	dst, err := s.GetFolder(ctx, p, dstParentID)
	if err != nil {
		return nil, err
	}
	if err := s.requireCap(ctx, s.DB, p, dst.SpaceID, CapAdd); err != nil {
		return nil, err
	}
	if err := s.requireTreeReadable(ctx, folderID, src.SpaceID); err != nil { // see CopyLink
		return nil, err
	}
	var newID string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := actAs(ctx, tx, p); err != nil {
			return err
		}
		if anc, err := isAncestor(ctx, tx, folderID, dstParentID); err != nil {
			return err
		} else if anc {
			return errf(ErrInvalid, "cannot copy a folder into itself")
		}
		var err error
		newID, err = s.copyTreeTx(ctx, tx, p, folderID, dstParentID, newName)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.folderInfo(ctx, s.DB, newID)
}

func (s *Service) copyTreeTx(ctx context.Context, tx pgx.Tx, p *Principal, srcID, dstParentID, name string) (string, error) {
	newID, err := s.mkdirTx(ctx, tx, p, dstParentID, name)
	if err != nil {
		return "", err
	}
	type item struct{ id, name string }
	collect := func(sql string) ([]item, error) {
		rows, err := tx.Query(ctx, sql, srcID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.name); err != nil {
				return nil, err
			}
			out = append(out, it)
		}
		return out, rows.Err()
	}
	links, err := collect(`SELECT id::text, name FROM entries WHERE parent_id=$1 AND kind='link' AND deleted_at IS NULL`)
	if err != nil {
		return "", err
	}
	for _, l := range links {
		if _, err := s.copyLinkTx(ctx, tx, p, l.id, newID, "", false); err != nil {
			return "", err
		}
	}
	subs, err := collect(`SELECT id::text, name FROM entries WHERE parent_id=$1 AND kind='folder'`)
	if err != nil {
		return "", err
	}
	for _, c := range subs {
		if _, err := s.copyTreeTx(ctx, tx, p, c.id, newID, c.name); err != nil {
			return "", err
		}
	}
	return newID, nil
}

// AddLink makes an existing document additionally appear at folder/name.
func (s *Service) AddLink(ctx context.Context, p *Principal, docID, folderID, name string) (*FileInfo, error) {
	name, err := NormalizeName(name)
	if err != nil {
		return nil, err
	}
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	if d.DeletedAt != nil {
		return nil, errf(ErrInvalid, "document is in trash")
	}
	dst, err := s.GetFolder(ctx, p, folderID)
	if err != nil {
		return nil, err
	}
	if dst.SpaceID != d.SpaceID {
		return nil, errf(ErrInvalid, "links must stay within the document's space (use copy)")
	}
	if err := s.requireCap(ctx, s.DB, p, d.SpaceID, CapAdd); err != nil {
		return nil, err
	}
	var id string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := actAs(ctx, tx, p); err != nil {
			return err
		}
		if _, err := lockFolder(ctx, tx, folderID); err != nil {
			return err
		}
		f, l, err := child(ctx, tx, folderID, name)
		if err != nil {
			return err
		}
		if f != "" || l != "" {
			return errf(ErrConflict, "%q already exists", name)
		}
		id, err = createLinkTx(ctx, tx, p, docID, folderID, name, nil, JoinPath(dst.Path, name))
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetFile(ctx, p, id)
}

// DeleteLink deletes a file (link). The document goes to the trash when it
// has no other live links.
func (s *Service) DeleteLink(ctx context.Context, p *Principal, linkID string) error {
	f, err := s.GetFile(ctx, p, linkID)
	if err != nil {
		return err
	}
	if err := s.requireCap(ctx, s.DB, p, f.SpaceID, CapDelete); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := actAs(ctx, tx, p); err != nil {
			return err
		}
		if _, err := lockFolder(ctx, tx, f.FolderID); err != nil {
			return err
		}
		if err := s.renameByCopyTx(ctx, tx, p, linkID); err != nil {
			return err
		}
		return softDeleteLinkTx(ctx, tx, linkID)
	})
}

// renameByCopyTx handles clients that rename with copy + delete (S3 has no
// move): when a file protocol client deletes the only place of a document it
// has just copied, and the copy is untouched, the copy's place takes over the
// document, so that identity and history follow the rename. The copy goes.
func (s *Service) renameByCopyTx(ctx context.Context, tx pgx.Tx, p *Principal, linkID string) error {
	if !p.fileProtocol() {
		return nil
	}
	var docID, copyID string
	err := tx.QueryRow(ctx, `SELECT d.id::text, c.id::text FROM entries l
		JOIN documents d ON d.id = l.document_id
		JOIN documents c ON c.copied_from = d.id AND c.copied_version = d.current_version
		WHERE l.id = $1 AND l.kind = 'link' AND l.deleted_at IS NULL
		  AND c.space_id = d.space_id AND c.deleted_at IS NULL AND c.current_version = 1
		  AND c.created_at > now() - make_interval(secs => $2) AND c.created_by IS NOT DISTINCT FROM $3::uuid
		  AND (SELECT count(*) FROM entries x WHERE x.document_id = d.id AND x.deleted_at IS NULL) = 1
		ORDER BY c.created_at DESC LIMIT 1 FOR UPDATE OF d, c`, linkID, s.Cfg.ProvenanceWindow.Seconds(), p.userRef()).Scan(&docID, &copyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE entries SET document_id=$2, updated_at=now() WHERE document_id=$1`, copyID, docID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM documents WHERE id=$1`, copyID)
	return err
}

// RestoreOriginal moves links back to the path they were imported at
// (recreating folders; conflicting names get a suffix).
func (s *Service) RestoreOriginal(ctx context.Context, p *Principal, linkIDs []string) ([]FileInfo, error) {
	out := []FileInfo{}
	for _, id := range linkIDs {
		f, err := s.GetFile(ctx, p, id)
		if err != nil {
			return out, err
		}
		if err := s.requireCap(ctx, s.DB, p, f.SpaceID, CapWrite); err != nil {
			return out, err
		}
		if f.Path == f.OriginalPath {
			out = append(out, *f)
			continue
		}
		segs, err := SplitPath(f.OriginalPath)
		if err != nil || len(segs) == 0 {
			continue
		}
		err = s.tx(ctx, func(tx pgx.Tx) error {
			if err := actAs(ctx, tx, p); err != nil {
				return err
			}
			dir, err := s.mkdirAllTx(ctx, tx, p, f.SpaceID, segs[:len(segs)-1])
			if err != nil {
				return err
			}
			if err := lockFolders(ctx, tx, f.FolderID, dir); err != nil {
				return err
			}
			name, err := uniqueName(ctx, tx, dir, segs[len(segs)-1], "restored")
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE entries SET parent_id=$2, name=$3, updated_at=now() WHERE id=$1`, id, dir, name)
			return err
		})
		if err != nil {
			return out, err
		}
		nf, err := s.GetFile(ctx, p, id)
		if err != nil {
			return out, err
		}
		out = append(out, *nf)
	}
	return out, nil
}

// ImportLinks returns the live link ids of an import batch owned by the caller.
func (s *Service) ImportLinks(ctx context.Context, p *Principal, importID string) ([]string, error) {
	rows, err := s.DB.Query(ctx, `SELECT l.id::text FROM entries l JOIN imports i ON i.id=l.import_id
		WHERE i.id=$1 AND i.user_id=$2 AND l.deleted_at IS NULL`, importID, p.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
