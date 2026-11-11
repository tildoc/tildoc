package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/blob"
)

// The change graph. Documents that hold the same content in any version are
// joined at it, and each of them shows the same tree: all versions of all of
// them, also those from before they met. Nothing of this is stored; it follows from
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

// changeHubLimit: content held in this many spaces or more joins nothing
// (a template, a logo): it would tie unrelated documents together. The rule
// is SQL widely_held.
const changeHubLimit = 50

// changeRowLimit bounds the answer (ChangeGraph.Truncated says when it did).
const changeRowLimit = 1000

// nodeTTL: how long a resolved reference is believed to be part of the
// document's tree. Rights are checked on every use, only the walk is saved.
const nodeTTL = 30 * time.Second

// nodeCache remembers which version a changeRef of a document names. Reading
// the content of a change comes in many requests (ranges of a PDF); each
// would walk the whole tree for it. What it holds depends on no caller.
type nodeCache struct {
	mu sync.Mutex
	m  map[string]cachedNode
}

type cachedNode struct {
	n     changeNode
	until time.Time
}

const nodeCacheSize = 4096

func (c *nodeCache) get(key string, now time.Time) (changeNode, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || now.After(e.until) {
		delete(c.m, key)
		return changeNode{}, false
	}
	return e.n, true
}

func (c *nodeCache) put(key string, n changeNode, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= nodeCacheSize { // full: start over, entries are short-lived
		c.m = map[string]cachedNode{}
	}
	// only what names the version: nothing a caller's rights decided
	c.m[key] = cachedNode{until: now.Add(nodeTTL), n: changeNode{docID: n.docID, spaceID: n.spaceID, sha: n.sha,
		c: Change{Kind: n.c.Kind, Version: n.c.Version, CreatedAt: n.c.CreatedAt}}}
}

// kinds of change
const (
	changeContent = "content"
	changeName    = "name"
)

// Change is a node of the tree in another document: a version of it (Kind
// content) or a rename (Kind name).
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
	Published bool         `json:"published"`         // its author published it (content, or the new name) to a space of the caller
	Request   string       `json:"request,omitempty"` // the caller's latest request for it: open, granted, declined, withdrawn
	// with Readable or Published
	Size   int64        `json:"size,omitempty"`
	MIME   string       `json:"mime,omitempty"`
	SHA256 *blob.SHA256 `json:"sha256,omitempty"`
	// with Readable
	DocumentID string `json:"document_id,omitempty"`
	SpaceID    string `json:"space_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Path       string `json:"path,omitempty"`
	LinkID     string `json:"link_id,omitempty"`
	FolderID   string `json:"folder_id,omitempty"`
	Label      string `json:"label,omitempty"` // the name its people gave the version
	// Kind name, with Readable or Published
	NewName string `json:"new_name,omitempty"`
}

// Holding is another document that holds the content of a version of this
// document without having changed it: where the two meet.
type Holding struct {
	Version   int       `json:"version"`    // the version of this document with that content
	Key       string    `json:"key"`        // names the other document inside this answer only
	CreatedAt time.Time `json:"created_at"` // when the other document got the content
	Author    string    `json:"author"`
	Earlier   bool      `json:"earlier"`  // it held the content first: this document continues it
	Readable  bool      `json:"readable"` // the caller has rights on the other document
	// with Readable
	TheirVersion int    `json:"their_version,omitempty"`
	DocumentID   string `json:"document_id,omitempty"`
	SpaceID      string `json:"space_id,omitempty"`
	Name         string `json:"name,omitempty"`
	Path         string `json:"path,omitempty"`
	LinkID       string `json:"link_id,omitempty"`
	FolderID     string `json:"folder_id,omitempty"`
}

// ChangeGraph is what a document's holders see of the same content elsewhere.
type ChangeGraph struct {
	Changes []Change `json:"changes"`
	// Held: the documents that hold content of this one as it is.
	Held []Holding `json:"held"`
	// Joins: a path that runs into a node that is there already.
	Joins []ChangeJoin `json:"joins"`
	// Truncated: the tree is larger than one answer holds; part of it is missing.
	Truncated bool `json:"truncated"`
	// WidelyHeld: so many versions on this server hold the document's current
	// content that it joins nothing (0: it joins).
	WidelyHeld int `json:"widely_held"`
}

// ChangeJoin is an edge between two nodes of the tree besides From: the
// version after From has the content of To.
type ChangeJoin struct {
	From ChangeOrigin `json:"from"`
	To   ChangeOrigin `json:"to"`
}

// ChangeOrigin is the node a change continues from: a version of this
// document (Key empty) or another change. Version 0: nothing, the other
// document starts with this change.
type ChangeOrigin struct {
	Key     string `json:"key,omitempty"`
	Version int    `json:"version"`
	Seq     int    `json:"seq,omitempty"`
}

// changeNode is a change with what the server knows about it.
type changeNode struct {
	c       Change
	eventID string // Kind name: the rename
	docID   string
	spaceID string
	sha     blob.SHA256
	joins   bool         // its content joins documents (not empty, not widely held)
	change  bool         // a node of its own; else it is the node at
	at      ChangeOrigin // the node of the tree this version is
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
func (s *Service) DocumentChanges(ctx context.Context, p *Principal, docID string) (*ChangeGraph, error) {
	set, err := s.changeNodes(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	nodes := set.nodes
	g := &ChangeGraph{Held: []Holding{}, Joins: append([]ChangeJoin{}, set.joins...), Truncated: set.more}
	for _, h := range set.held {
		if !h.Readable {
			h.TheirVersion, h.DocumentID, h.SpaceID, h.Name, h.Path, h.LinkID, h.FolderID = 0, "", "", "", "", "", ""
		}
		g.Held = append(g.Held, h)
	}
	// content held this widely joins nothing: say so instead of showing an empty graph
	if err := s.DB.QueryRow(ctx, `SELECT CASE WHEN b.size > 0 AND widely_held(d.sha256, $2)
		THEN (SELECT count(*) FROM (SELECT 1 FROM document_versions h WHERE h.sha256 = d.sha256 LIMIT 100000) x) ELSE 0 END
		FROM document_heads d JOIN blobs b ON b.sha256 = d.sha256 WHERE d.id = $1`, docID, changeHubLimit).Scan(&g.WidelyHeld); err != nil {
		return nil, err
	}
	out := make([]Change, 0, len(nodes))
	for _, n := range nodes {
		c := n.c
		if !c.Readable {
			c.DocumentID, c.SpaceID, c.Name, c.Path, c.LinkID, c.FolderID, c.Label = "", "", "", "", "", "", ""
		}
		if !c.Readable && !c.Published {
			c.NewName = ""
		}
		if c.Kind == changeContent && (c.Readable || c.Published) {
			sha := n.sha
			c.SHA256 = &sha
		} else {
			c.Size, c.MIME = 0, ""
		}
		out = append(out, c)
	}
	g.Changes = out
	return g, nil
}

// changeSet is the tree of a document as the caller may see it.
type changeSet struct {
	nodes []changeNode // the versions and renames of the other documents
	more  bool         // there are more versions than one answer holds
	held  []Holding    // where other documents hold this one's content
	joins []ChangeJoin // where a path runs into a node that is there already
}

// changeNodes computes the tree a document is part of: every version of
// every document joined to it by content (joined_documents), also those from
// before they met. It is the same tree for each of them. A version with
// content that is in the tree already is that node, not a new one: one of
// this document when it has the content, else the earliest one elsewhere.
func (s *Service) changeNodes(ctx context.Context, p *Principal, docID string) (*changeSet, error) {
	set := &changeSet{}
	spaceID, inSpace, err := s.viewableDocument(ctx, p, docID)
	if err != nil || !inSpace { // shared as a single file: nothing about where its content lives
		return set, err
	}
	var isolated bool
	if err := s.DB.QueryRow(ctx, `SELECT isolated FROM spaces WHERE id=$1`, spaceID).Scan(&isolated); err != nil || isolated {
		return set, err
	}
	readable, err := s.readableSpaceIDs(ctx, p)
	if err != nil {
		return nil, err
	}

	// own: the latest version of this document per content
	own := map[blob.SHA256]int{}
	since := map[blob.SHA256]time.Time{} // when this document first had a content
	rows, err := s.DB.Query(ctx, `SELECT sha256, version, created_at FROM document_versions WHERE document_id=$1 ORDER BY version`, docID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var raw []byte
		var v int
		var at time.Time
		if err := rows.Scan(&raw, &v, &at); err != nil {
			rows.Close()
			return nil, err
		}
		own[blob.SHA256(raw)] = v
		if _, ok := since[blob.SHA256(raw)]; !ok {
			since[blob.SHA256(raw)] = at
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = s.DB.Query(ctx, `
		SELECT o.id::text, o.space_id::text, v.version, v.sha256, b.size, v.created_at,
		       coalesce(nullif(u.display_name, ''), u.username, ''), o.space_id = ANY($2::uuid[]),
		       EXISTS (SELECT 1 FROM version_publications vp WHERE vp.document_id = o.id AND vp.version = v.version AND vp.space_id = ANY($2::uuid[])),
		       coalesce((SELECT cr.status FROM change_requests cr WHERE cr.document_id = o.id AND cr.version = v.version
		                 AND cr.for_document_id = $1 AND cr.requested_by = $5::uuid ORDER BY cr.created_at DESC LIMIT 1), ''),
		       coalesce(l.name, ''), CASE WHEN l.id IS NULL THEN '' ELSE folder_path(l.parent_id) || '/' || l.name END,
		       coalesce(l.id::text, ''), coalesce(l.parent_id::text, ''), b.mime, coalesce(v.name, ''),
		       b.size > 0 AND NOT widely_held(v.sha256, $3)
		FROM joined_documents($1, $3) j
		JOIN documents o ON o.id = j AND o.id <> $1
		JOIN document_versions v ON v.document_id = o.id
		JOIN blobs b ON b.sha256 = v.sha256
		LEFT JOIN users u ON u.id = v.created_by
		LEFT JOIN LATERAL (SELECT e.id, e.name, e.parent_id FROM entries e
			WHERE o.space_id = ANY($2::uuid[]) AND e.document_id = o.id AND e.kind = 'link' AND e.deleted_at IS NULL
			ORDER BY e.created_at, e.id LIMIT 1) l ON true
		ORDER BY o.created_at, o.id, v.version LIMIT $4`, docID, readable, changeHubLimit, changeRowLimit+1, p.userRef())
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
			&n.c.Readable, &n.c.Published, &n.c.Request, &n.c.Name, &n.c.Path, &n.c.LinkID, &n.c.FolderID, &n.c.MIME, &n.c.Label, &n.joins); err != nil {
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
	rows.Close()
	if len(nodes) > changeRowLimit {
		nodes, set.more = nodes[:changeRowLimit], true
	}

	// Each version is a node of the tree: one that is there already (at) or a
	// new one, continuing from the version before it in its document.
	first := map[blob.SHA256]ChangeOrigin{} // the earliest node elsewhere with a content
	meets := map[string]bool{}              // other document and own version
	joined := map[ChangeJoin]bool{}
	for i := range nodes {
		n := &nodes[i]
		n.change = true
		n.at = ChangeOrigin{Key: n.c.Key, Version: n.c.Version}
		if n.joins { // empty and widely held content joins nothing
			if v, mine := own[n.sha]; mine {
				n.change, n.at = false, ChangeOrigin{Version: v}
				if k := n.docID + ":" + strconv.Itoa(v); !meets[k] {
					meets[k] = true
					set.held = append(set.held, Holding{Version: v, Key: n.c.Key, CreatedAt: n.c.CreatedAt, Author: n.c.Author,
						Earlier: n.c.CreatedAt.Before(since[n.sha]), Readable: n.c.Readable, TheirVersion: n.c.Version,
						DocumentID: n.docID, SpaceID: n.spaceID, Name: n.c.Name, Path: n.c.Path, LinkID: n.c.LinkID, FolderID: n.c.FolderID})
				}
			} else if o, ok := first[n.sha]; ok && o.Key != n.c.Key {
				n.change, n.at = false, o
			} else if !ok {
				first[n.sha] = n.at
			}
		}
		var before *ChangeOrigin // nil: the document starts here
		if i > 0 && nodes[i-1].docID == n.docID {
			before = &nodes[i-1].at
		}
		switch {
		case n.change && before != nil:
			n.c.From = *before
		case !n.change && before != nil && *before != n.at:
			if j := (ChangeJoin{From: *before, To: n.at}); !joined[j] {
				joined[j] = true
				set.joins = append(set.joins, j)
			}
		}
	}
	origin := map[ChangeOrigin]ChangeOrigin{} // node -> the node it continues from
	for _, n := range nodes {
		if n.change {
			set.nodes = append(set.nodes, n)
			origin[n.at] = n.c.From
		}
	}
	// a path into a node along the edge the node has anyway is no second edge
	set.joins = slices.DeleteFunc(set.joins, func(j ChangeJoin) bool { return origin[j.To] == j.From && j.To.Key != "" })

	// names: the renames of the joined documents
	byDoc := map[string][]int{}
	var ids []string
	for i := range nodes {
		if byDoc[nodes[i].docID] == nil {
			ids = append(ids, nodes[i].docID)
		}
		byDoc[nodes[i].docID] = append(byDoc[nodes[i].docID], i)
	}
	if len(ids) == 0 {
		return set, nil
	}
	erows, err := s.DB.Query(ctx, `SELECT e.id::text, e.document_id::text, e.at, e.new_path, coalesce(nullif(u.display_name, ''), u.username, ''),
		       EXISTS (SELECT 1 FROM event_publications ep WHERE ep.event_id = e.id AND ep.space_id = ANY($3::uuid[])),
		       coalesce((SELECT cr.status FROM change_requests cr WHERE cr.event_id = e.id
		                 AND cr.for_document_id = $4 AND cr.requested_by = $5::uuid ORDER BY cr.created_at DESC LIMIT 1), '')
		FROM entry_events e LEFT JOIN users u ON u.id = e.actor_id
		WHERE e.document_id = ANY($1::uuid[]) AND e.kind = 'renamed' ORDER BY e.document_id, e.at, e.id LIMIT $2`,
		ids, changeRowLimit, readable, docID, p.userRef())
	if err != nil {
		return nil, err
	}
	defer erows.Close()
	renames := map[string]int{} // document and version -> renames so far
	for erows.Next() {
		var id, doc, newPath, author, request string
		var at time.Time
		var published bool
		if err := erows.Scan(&id, &doc, &at, &newPath, &author, &published, &request); err != nil {
			return nil, err
		}
		idx := byDoc[doc]
		base := nodes[idx[0]] // the version that was current then
		for _, i := range idx {
			if !nodes[i].c.CreatedAt.After(at) {
				base = nodes[i]
			}
		}
		k := doc + ":" + strconv.Itoa(base.c.Version)
		renames[k]++
		n := changeNode{eventID: id, docID: doc, spaceID: base.spaceID, sha: base.sha, change: true, c: Change{
			Kind: changeName, Ref: changeRef(id, 0), Key: base.c.Key, Version: base.c.Version, Seq: renames[k],
			CreatedAt: at, Author: author, Readable: base.c.Readable, Published: published, Request: request,
			DocumentID: doc, SpaceID: base.spaceID, Name: base.c.Name, Path: base.c.Path, LinkID: base.c.LinkID, FolderID: base.c.FolderID,
			NewName: path.Base(newPath),
		}}
		n.c.From = base.at
		if renames[k] > 1 {
			n.c.From = ChangeOrigin{Key: base.c.Key, Version: base.c.Version, Seq: renames[k] - 1}
		}
		set.nodes = append(set.nodes, n)
	}
	return set, erows.Err()
}

// changedElsewhereLimit bounds one question about a file list.
const changedElsewhereLimit = 500

// ChangedElsewhere says which of the given documents have something in their
// tree, in another document, that is newer than the caller's last look at
// it (MarkHistorySeen; before the first look: newer than the document).
// Content the document has itself is nothing new. Only for documents in
// spaces the caller can open.
func (s *Service) ChangedElsewhere(ctx context.Context, p *Principal, ids []string) ([]string, error) {
	if p == nil {
		return nil, ErrUnauthorized
	}
	if len(ids) > changedElsewhereLimit {
		return nil, errf(ErrInvalid, "too many documents at once")
	}
	for _, id := range ids {
		if !looksLikeUUID(id) {
			return nil, errf(ErrInvalid, "invalid document id")
		}
	}
	out := []string{}
	if len(ids) == 0 || p.userRef() == nil {
		return out, nil
	}
	readable, err := s.readableSpaceIDs(ctx, p)
	if err != nil {
		return nil, err
	}
	// most documents share no content: asked first, by index, before any tree
	rows, err := s.DB.Query(ctx, `
		SELECT d.id::text FROM documents d
		JOIN spaces s ON s.id = d.space_id AND NOT s.isolated
		WHERE d.id = ANY($1::uuid[]) AND d.space_id = ANY($2::uuid[]) AND d.deleted_at IS NULL
		  AND EXISTS (SELECT 1 FROM document_versions mv JOIN blobs b ON b.sha256 = mv.sha256 AND b.size > 0
		              JOIN document_versions ov ON ov.sha256 = mv.sha256 AND ov.document_id <> d.id WHERE mv.document_id = d.id)
		ORDER BY d.id`, ids, readable)
	if err != nil {
		return nil, err
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	// Joined documents have the same set: it is walked once and answers for
	// all of them that are listed.
	for len(left) > 0 {
		var set, news []string
		err := s.DB.QueryRow(ctx, `
			WITH j AS MATERIALIZED (SELECT j AS id FROM joined_documents($1, $4) j)
			SELECT ARRAY(SELECT id::text FROM j), ARRAY(
				SELECT d.id::text FROM documents d
				LEFT JOIN history_seen hs ON hs.document_id = d.id AND hs.user_id = $3::uuid
				WHERE d.id = ANY($2::uuid[]) AND d.id IN (SELECT id FROM j) AND (
				    EXISTS (SELECT 1 FROM j JOIN document_versions v ON v.document_id = j.id
				            WHERE j.id <> d.id AND v.created_at > coalesce(hs.seen_at, d.created_at)
				              AND NOT EXISTS (SELECT 1 FROM document_versions m WHERE m.document_id = d.id AND m.sha256 = v.sha256))
				    OR EXISTS (SELECT 1 FROM j JOIN entry_events e ON e.document_id = j.id
				               WHERE j.id <> d.id AND e.kind = 'renamed' AND e.at > coalesce(hs.seen_at, d.created_at))))`,
			left[0], left, p.userRef(), changeHubLimit).Scan(&set, &news)
		if err != nil {
			return nil, err
		}
		out = append(out, news...)
		in := map[string]bool{left[0]: true}
		for _, id := range set {
			in[id] = true
		}
		left = slices.DeleteFunc(left, func(id string) bool { return in[id] })
	}
	return out, nil
}

// MarkHistorySeen: the caller has looked at the tree of a document.
func (s *Service) MarkHistorySeen(ctx context.Context, p *Principal, docID string) error {
	if _, _, err := s.viewableDocument(ctx, p, docID); err != nil {
		return err
	}
	if p.userRef() == nil {
		return nil
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO history_seen(user_id, document_id) VALUES($1::uuid, $2)
		ON CONFLICT (user_id, document_id) DO UPDATE SET seen_at = now()`, p.userRef(), docID)
	return err
}

// changeByRef finds a change of a document by its reference.
func (s *Service) changeByRef(ctx context.Context, p *Principal, docID, ref string) (*changeNode, error) {
	set, err := s.changeNodes(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	nodes := set.nodes
	for i := range nodes {
		if nodes[i].c.Ref == ref {
			return &nodes[i], nil
		}
	}
	return nil, errf(ErrNotFound, "change not found")
}

// nodeByRef is changeByRef for reading: the walk through the tree is saved
// for nodeTTL. What the caller may do with the node is checked by the caller,
// every time; that they can open the space of their document, here.
func (s *Service) nodeByRef(ctx context.Context, p *Principal, docID, ref string) (*changeNode, error) {
	key := docID + ":" + ref
	if n, ok := s.nodes.get(key, time.Now()); ok {
		spaceID, inSpace, err := s.viewableDocument(ctx, p, docID)
		if err != nil {
			return nil, err
		}
		var isolated bool
		if err := s.DB.QueryRow(ctx, `SELECT isolated FROM spaces WHERE id=$1`, spaceID).Scan(&isolated); err != nil {
			return nil, err
		}
		if !inSpace || isolated {
			return nil, errf(ErrNotFound, "change not found")
		}
		return &n, nil
	}
	n, err := s.changeByRef(ctx, p, docID, ref)
	if err != nil {
		return nil, err
	}
	s.nodes.put(key, *n, time.Now())
	return n, nil
}

// readableChange finds a change whose content the caller may read as a file.
func (s *Service) readableChange(ctx context.Context, p *Principal, docID, ref string, reading bool) (*changeNode, error) {
	find := s.changeByRef // a write looks at the tree as it is now
	if reading {
		find = s.nodeByRef
	}
	n, err := find(ctx, p, docID, ref)
	if err != nil {
		return nil, err
	}
	if n.c.Kind != changeContent { // a name has no content
		return nil, errf(ErrNotFound, "change not found")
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
	n, err := s.readableChange(ctx, p, docID, ref, true)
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
	n, err := s.readableChange(ctx, p, docID, ref, false)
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
	ID      string    `json:"id"`
	Mine    bool      `json:"mine"` // the caller did it: a rename of theirs can be published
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
	rows, err := s.DB.Query(ctx, `SELECT e.id::text, e.actor_id IS NOT NULL AND e.actor_id = $2::uuid, e.kind, coalesce(e.old_path, ''), coalesce(e.new_path, ''), e.at,
		coalesce(nullif(u.display_name, ''), u.username, '')
		FROM entry_events e LEFT JOIN users u ON u.id = e.actor_id WHERE e.document_id=$1 ORDER BY e.at, e.id LIMIT 2000`, docID, p.userRef())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e EntryEvent
		if err := rows.Scan(&e.ID, &e.Mine, &e.Kind, &e.OldPath, &e.NewPath, &e.At, &e.Actor); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
