package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/blob"
)

// The change graph. Documents that hold the same content in any version are
// joined at it: what another document made of that content afterwards is a
// change the holder sees. Nothing of this is stored; it follows from
// document_versions. A change never alters the holder's document: they see
// it and take it over themselves (AdoptChange).
//
// Who sees what of a change:
//   - everyone who can see a holding document: that it exists, author, time;
//   - with view on the space the change was published to (publish.go): its
//     content;
//   - with rights on the other document: the file it is.
//
// A name is part of a file like its content: a rename of another document
// after it joined is a change too (from entry_events). Its new name shows
// only with rights on that document; the holder applies it themselves.

// changeHubLimit: content held by this many versions or more joins nothing
// (a template, a logo): it would tie unrelated documents together.
const changeHubLimit = 50

// changeRowLimit bounds the answer.
const changeRowLimit = 1000

// kinds of change
const (
	changeContent = "content"
	changeName    = "name"
)

// Change is what another document made of content this document holds: a
// version that descends from it (Kind content), or a rename of that document
// afterwards (Kind name).
type Change struct {
	Kind      string       `json:"kind"`          // content | name
	Ref       string       `json:"ref"`           // names the change towards the server; says nothing about its document
	Key       string       `json:"key"`           // names the other document inside this answer only
	Version   int          `json:"version"`       // content: the version; name: the version that was current then
	Seq       int          `json:"seq,omitempty"` // name: which rename after that version (1, 2, ...)
	CreatedAt time.Time    `json:"created_at"`
	Author    string       `json:"author"`
	From      ChangeOrigin `json:"from"`
	Readable  bool         `json:"readable"`          // the caller has rights on the other document
	Published bool         `json:"published"`         // its author published the content to a space of the caller
	Request   string       `json:"request,omitempty"` // the caller's latest request for it: open, granted, declined, withdrawn
	// with Readable or Published
	Size   int64        `json:"size,omitempty"`
	SHA256 *blob.SHA256 `json:"sha256,omitempty"`
	// with Readable
	DocumentID string `json:"document_id,omitempty"`
	SpaceID    string `json:"space_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Path       string `json:"path,omitempty"`
	LinkID     string `json:"link_id,omitempty"`
	FolderID   string `json:"folder_id,omitempty"`
	NewName    string `json:"new_name,omitempty"` // Kind name
}

// ChangeOrigin is the node a change continues from: a version of this
// document (Key empty) or an earlier change.
type ChangeOrigin struct {
	Key     string `json:"key,omitempty"`
	Version int    `json:"version"`
	Seq     int    `json:"seq,omitempty"`
}

// changeNode is a change with what the server knows about it.
type changeNode struct {
	c       Change
	docID   string
	spaceID string
	sha     blob.SHA256
	change  bool
}

// changeRef names a version without giving away its document.
func changeRef(docID string, version int) string {
	h := sha256.Sum256([]byte(docID + ":" + strconv.Itoa(version)))
	return hex.EncodeToString(h[:16])
}

// viewableDocument checks that the caller can see a document and returns its
// space and whether they see the space too (not only the single file).
func (s *Service) viewableDocument(ctx context.Context, p *Principal, docID string) (spaceID string, inSpace bool, err error) {
	if p == nil {
		return "", false, ErrUnauthorized
	}
	if !looksLikeUUID(docID) {
		return "", false, errf(ErrNotFound, "document not found")
	}
	err = s.DB.QueryRow(ctx, `SELECT space_id::text FROM documents WHERE id=$1`, docID).Scan(&spaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, errf(ErrNotFound, "document not found")
	}
	if err != nil {
		return "", false, err
	}
	if err := s.requireDocCap(ctx, s.DB, p, docID, spaceID, CapView); err != nil {
		return "", false, err
	}
	space, err := s.spaceCaps(ctx, s.DB, p, spaceID)
	return spaceID, space.Has(CapView), err
}

// DocumentChanges lists what other documents made of content this document
// holds, oldest first per document.
func (s *Service) DocumentChanges(ctx context.Context, p *Principal, docID string) ([]Change, error) {
	nodes, err := s.changeNodes(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	out := make([]Change, 0, len(nodes))
	for _, n := range nodes {
		c := n.c
		if !c.Readable {
			c.DocumentID, c.SpaceID, c.Name, c.Path, c.LinkID, c.FolderID = "", "", "", "", "", ""
		}
		if c.Kind == changeContent && (c.Readable || c.Published) {
			sha := n.sha
			c.SHA256 = &sha
		} else {
			c.Size = 0
		}
		out = append(out, c)
	}
	return out, nil
}

// changeNodes computes the changes of a document as the caller may see them.
func (s *Service) changeNodes(ctx context.Context, p *Principal, docID string) ([]changeNode, error) {
	spaceID, inSpace, err := s.viewableDocument(ctx, p, docID)
	if err != nil || !inSpace { // shared as a single file: nothing about where its content lives
		return nil, err
	}
	var isolated bool
	if err := s.DB.QueryRow(ctx, `SELECT isolated FROM spaces WHERE id=$1`, spaceID).Scan(&isolated); err != nil || isolated {
		return nil, err
	}
	readable, err := s.readableSpaceIDs(ctx, p)
	if err != nil {
		return nil, err
	}

	// own: the latest version of this document per content
	own := map[blob.SHA256]int{}
	current := 0
	rows, err := s.DB.Query(ctx, `SELECT sha256, version FROM document_versions WHERE document_id=$1 ORDER BY version`, docID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var raw []byte
		var v int
		if err := rows.Scan(&raw, &v); err != nil {
			rows.Close()
			return nil, err
		}
		own[blob.SHA256(raw)], current = v, v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// reach: this document's content and everything made of it, in any live
	// document outside isolated spaces. A document that holds reachable
	// content brings in all its later versions.
	rows, err = s.DB.Query(ctx, `
		WITH RECURSIVE reach(sha) AS (
			SELECT sha256 FROM document_versions WHERE document_id = $1
			UNION
			SELECT later.sha256 FROM reach r
			JOIN blobs b ON b.sha256 = r.sha AND b.size > 0
			JOIN document_versions base ON base.sha256 = r.sha
			JOIN documents o ON o.id = base.document_id AND o.deleted_at IS NULL
			JOIN spaces os ON os.id = o.space_id AND NOT os.isolated
			JOIN document_versions later ON later.document_id = base.document_id AND later.version > base.version
			WHERE (SELECT count(*) FROM (SELECT 1 FROM document_versions h WHERE h.sha256 = r.sha LIMIT $3) x) < $3
		)
		SELECT o.id::text, o.space_id::text, v.version, v.sha256, b.size, v.created_at,
		       coalesce(nullif(u.display_name, ''), u.username, ''), o.space_id = ANY($2::uuid[]),
		       EXISTS (SELECT 1 FROM version_publications vp WHERE vp.document_id = o.id AND vp.version = v.version AND vp.space_id = ANY($2::uuid[])),
		       coalesce((SELECT cr.status FROM change_requests cr WHERE cr.document_id = o.id AND cr.version = v.version
		                 AND cr.for_document_id = $1 AND cr.requested_by = $5::uuid ORDER BY cr.created_at DESC LIMIT 1), ''),
		       coalesce(l.name, ''), CASE WHEN l.id IS NULL THEN '' ELSE folder_path(l.parent_id) || '/' || l.name END,
		       coalesce(l.id::text, ''), coalesce(l.parent_id::text, '')
		FROM reach r
		JOIN blobs b ON b.sha256 = r.sha AND b.size > 0
		JOIN document_versions v ON v.sha256 = r.sha
		JOIN documents o ON o.id = v.document_id AND o.deleted_at IS NULL AND o.id <> $1
		JOIN spaces os ON os.id = o.space_id AND NOT os.isolated
		LEFT JOIN users u ON u.id = v.created_by
		LEFT JOIN LATERAL (SELECT e.id, e.name, e.parent_id FROM entries e
			WHERE o.space_id = ANY($2::uuid[]) AND e.document_id = o.id AND e.kind = 'link' AND e.deleted_at IS NULL
			ORDER BY e.created_at, e.id LIMIT 1) l ON true
		WHERE (SELECT count(*) FROM (SELECT 1 FROM document_versions h WHERE h.sha256 = r.sha LIMIT $3) x) < $3
		ORDER BY o.created_at, o.id, v.version LIMIT $4`, docID, readable, changeHubLimit, changeRowLimit, p.userRef())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []changeNode
	keys := map[string]string{} // document id -> key
	for rows.Next() {
		var n changeNode
		var raw []byte
		if err := rows.Scan(&n.docID, &n.spaceID, &n.c.Version, &raw, &n.c.Size, &n.c.CreatedAt, &n.c.Author,
			&n.c.Readable, &n.c.Published, &n.c.Request, &n.c.Name, &n.c.Path, &n.c.LinkID, &n.c.FolderID); err != nil {
			return nil, err
		}
		n.sha = blob.SHA256(raw)
		if keys[n.docID] == "" {
			keys[n.docID] = "d" + strconv.Itoa(len(keys)+1)
		}
		n.c.Kind, n.c.Key, n.c.Ref = changeContent, keys[n.docID], changeRef(n.docID, n.c.Version)
		n.c.DocumentID, n.c.SpaceID = n.docID, n.spaceID
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// A document's first reachable version is where it joins; what follows and
	// is new to this document is a change, continuing from the version before.
	first := map[blob.SHA256]ChangeOrigin{} // the earliest change with a content
	for i := range nodes {
		n := &nodes[i]
		if i == 0 || nodes[i-1].docID != n.docID {
			continue
		}
		if _, mine := own[n.sha]; mine {
			continue
		}
		n.change = true
		if _, ok := first[n.sha]; !ok {
			first[n.sha] = ChangeOrigin{Key: n.c.Key, Version: n.c.Version}
		}
	}
	var out []changeNode
	for i := range nodes {
		n := nodes[i]
		if !n.change {
			continue
		}
		prev := nodes[i-1]
		switch v, mine := own[prev.sha]; {
		case mine:
			n.c.From = ChangeOrigin{Version: v}
		case prev.change:
			n.c.From = ChangeOrigin{Key: prev.c.Key, Version: prev.c.Version}
		default: // it joined at a change of yet another document
			if o, ok := first[prev.sha]; ok && o.Key != n.c.Key {
				n.c.From = o
			} else {
				n.c.From = ChangeOrigin{Version: current}
			}
		}
		out = append(out, n)
	}
	rows.Close()

	// names: a rename of a joined document, after it joined
	byDoc := map[string][]int{}
	var ids []string
	for i := range nodes {
		if byDoc[nodes[i].docID] == nil {
			ids = append(ids, nodes[i].docID)
		}
		byDoc[nodes[i].docID] = append(byDoc[nodes[i].docID], i)
	}
	if len(ids) == 0 {
		return out, nil
	}
	erows, err := s.DB.Query(ctx, `SELECT e.id::text, e.document_id::text, e.at, e.new_path, coalesce(nullif(u.display_name, ''), u.username, '')
		FROM entry_events e LEFT JOIN users u ON u.id = e.actor_id
		WHERE e.document_id = ANY($1::uuid[]) AND e.kind = 'renamed' ORDER BY e.document_id, e.at, e.id LIMIT $2`, ids, changeRowLimit)
	if err != nil {
		return nil, err
	}
	defer erows.Close()
	renames := map[string]int{} // document and version -> renames so far
	for erows.Next() {
		var id, doc, newPath, author string
		var at time.Time
		if err := erows.Scan(&id, &doc, &at, &newPath, &author); err != nil {
			return nil, err
		}
		idx := byDoc[doc]
		if !at.After(nodes[idx[0]].c.CreatedAt) {
			continue // before it joined: not this document's business
		}
		base := nodes[idx[0]]
		for _, i := range idx {
			if !nodes[i].c.CreatedAt.After(at) {
				base = nodes[i]
			}
		}
		k := doc + ":" + strconv.Itoa(base.c.Version)
		renames[k]++
		n := changeNode{docID: doc, spaceID: base.spaceID, sha: base.sha, change: true, c: Change{
			Kind: changeName, Ref: changeRef(id, 0), Key: base.c.Key, Version: base.c.Version, Seq: renames[k],
			CreatedAt: at, Author: author, Readable: base.c.Readable,
			DocumentID: doc, SpaceID: base.spaceID, Name: base.c.Name, Path: base.c.Path, LinkID: base.c.LinkID, FolderID: base.c.FolderID,
		}}
		if n.c.Readable {
			n.c.NewName = path.Base(newPath)
		}
		switch v, mine := own[base.sha]; {
		case renames[k] > 1:
			n.c.From = ChangeOrigin{Key: base.c.Key, Version: base.c.Version, Seq: renames[k] - 1}
		case base.change:
			n.c.From = ChangeOrigin{Key: base.c.Key, Version: base.c.Version}
		case mine:
			n.c.From = ChangeOrigin{Version: v}
		default:
			if o, ok := first[base.sha]; ok && o.Key != base.c.Key {
				n.c.From = o
			} else {
				n.c.From = ChangeOrigin{Version: current}
			}
		}
		out = append(out, n)
	}
	return out, erows.Err()
}

// changeByRef finds a change of a document by its reference.
func (s *Service) changeByRef(ctx context.Context, p *Principal, docID, ref string) (*changeNode, error) {
	nodes, err := s.changeNodes(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		if nodes[i].c.Ref == ref && nodes[i].c.Kind == changeContent { // a name has no content to read or ask for
			return &nodes[i], nil
		}
	}
	return nil, errf(ErrNotFound, "change not found")
}

// readableChange finds a change whose content the caller may read as a file.
func (s *Service) readableChange(ctx context.Context, p *Principal, docID, ref string) (*changeNode, error) {
	n, err := s.changeByRef(ctx, p, docID, ref)
	if err != nil {
		return nil, err
	}
	caps, err := s.changeCaps(ctx, s.DB, p, n.docID, n.spaceID, n.c.Version)
	if err != nil {
		return nil, err
	}
	if !caps.Has(CapDownload) {
		return nil, errf(ErrForbidden, "the content of this change is not shared with you")
	}
	if err := s.requireReadable(ctx, s.DB, n.sha, n.spaceID); err != nil {
		return nil, err
	}
	return n, nil
}

// OpenChange opens the content of a change. It is delivered under the name
// of the caller's own document: the other document's name is not theirs to see.
func (s *Service) OpenChange(ctx context.Context, p *Principal, docID, ref string) (blob.File, *ContentInfo, error) {
	n, err := s.readableChange(ctx, p, docID, ref)
	if err != nil {
		return nil, nil, err
	}
	ci := &ContentInfo{ModTime: n.c.CreatedAt}
	if err := s.DB.QueryRow(ctx, `SELECT coalesce((SELECT name FROM entries WHERE document_id=$1 AND kind='link' AND deleted_at IS NULL
		ORDER BY created_at, id LIMIT 1), 'change')`, docID).Scan(&ci.Name); err != nil {
		return nil, nil, err
	}
	return s.openBlob(ctx, n.sha, ci)
}

// AdoptChange takes the content of a change over as a new version of this
// document. The other document stays as it is. The caller needs write here
// and must be able to read the change as a file.
func (s *Service) AdoptChange(ctx context.Context, p *Principal, docID, ref string) (*Document, error) {
	n, err := s.readableChange(ctx, p, docID, ref)
	if err != nil {
		return nil, err
	}
	var spaceID string
	var trashed bool
	if err := s.DB.QueryRow(ctx, `SELECT space_id::text, deleted_at IS NOT NULL FROM documents WHERE id=$1`, docID).Scan(&spaceID, &trashed); err != nil {
		return nil, err
	}
	if err := s.requireDocCap(ctx, s.DB, p, docID, spaceID, CapWrite); err != nil {
		return nil, err
	}
	if trashed {
		return nil, errf(ErrInvalid, "the document is in the trash")
	}
	if err := s.requireReadable(ctx, s.DB, n.sha, spaceID); err != nil {
		return nil, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var cur []byte
		var ver int
		if err := tx.QueryRow(ctx, `SELECT v.sha256, d.current_version FROM documents d
			JOIN document_versions v ON v.document_id = d.id AND v.version = d.current_version
			WHERE d.id=$1 FOR UPDATE OF d`, docID).Scan(&cur, &ver); err != nil {
			return err
		}
		if string(cur) == string(n.sha[:]) {
			return nil
		}
		tag, err := tx.Exec(ctx, `INSERT INTO document_versions(document_id, version, sha256, created_by, source, taken_from_document, taken_from_version)
			SELECT $1, $2, sha256, $3, 'adopt', document_id, version FROM document_versions WHERE document_id=$4 AND version=$5 AND sha256=$6`,
			docID, ver+1, p.userRef(), n.docID, n.c.Version, n.sha[:])
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errf(ErrNotFound, "change not found") // purged meanwhile
		}
		_, err = tx.Exec(ctx, `UPDATE documents SET current_version=$2, updated_at=now() WHERE id=$1`, docID, ver+1)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetDocument(ctx, p, docID)
}

// EntryEvent is one event in the history of a document's places: where it was
// put, renamed, moved, trashed and restored.
type EntryEvent struct {
	Kind    string    `json:"kind"` // placed | renamed | moved | trashed | restored | removed
	OldPath string    `json:"old_path,omitempty"`
	NewPath string    `json:"new_path,omitempty"`
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
}

// DocumentEvents lists what happened to the places of a document, oldest
// first. Not for a document shared as a single file: paths belong to its space.
func (s *Service) DocumentEvents(ctx context.Context, p *Principal, docID string) ([]EntryEvent, error) {
	out := []EntryEvent{}
	_, inSpace, err := s.viewableDocument(ctx, p, docID)
	if err != nil || !inSpace {
		return out, err
	}
	rows, err := s.DB.Query(ctx, `SELECT e.kind, coalesce(e.old_path, ''), coalesce(e.new_path, ''), e.at,
		coalesce(nullif(u.display_name, ''), u.username, '')
		FROM entry_events e LEFT JOIN users u ON u.id = e.actor_id WHERE e.document_id=$1 ORDER BY e.at, e.id LIMIT 2000`, docID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e EntryEvent
		if err := rows.Scan(&e.Kind, &e.OldPath, &e.NewPath, &e.At, &e.Actor); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
