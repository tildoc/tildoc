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

// The history of a document is a tree of contents, shared by every document
// joined to it (joined_documents). Nothing of it is stored; it follows from
// document_versions.
//
//   - A node is one content. It is made by the first version that brought the
//     content into the tree; its parent is the content that document had
//     before. So every node has at most one parent.
//   - A version whose content is in the tree already makes no node: its
//     document moves there (an upload of a downloaded file, a restore, a
//     take-over, the same content typed again).
//   - A document is a position in the tree: the node of its current version.
//     Its next change continues from there, and branches if that node has a
//     child already.
//
// The tree is the same from every document of the set; an answer only adds
// where the asked document is and was, and what the caller may open.
//
// Who sees what of a node:
//   - everyone who can see a joined document: that it exists, author, time,
//     the hash of its content, and that other files are there;
//   - with a version on it published to a space of theirs (publish.go): its
//     content and name;
//   - with rights on a document that is on it: the file that is.
//
// A change never alters another document: its people go there themselves
// (AdoptChange).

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

// Change is what the server knows about a version of another document (Kind
// content) or a rename of it (Kind name). Answers carry renames only
// (ChangeGraph.Renames); versions appear as nodes.
type Change struct {
	Kind      string    `json:"kind"`    // content | name
	Ref       string    `json:"ref"`     // names the change towards the server; says nothing about its document
	Key       string    `json:"key"`     // names the other document inside this answer only
	Version   int       `json:"version"` // content: the version; name: the version that was current then
	CreatedAt time.Time `json:"created_at"`
	Author    string    `json:"author"`
	Readable  bool      `json:"readable"`          // the caller has rights on the other document
	Published bool      `json:"published"`         // its author published it (content, or the new name) to a space of the caller
	Request   string    `json:"request,omitempty"` // the caller's latest request for it: open, granted, declined, withdrawn
	// with Readable
	DocumentID string `json:"document_id,omitempty"`
	SpaceID    string `json:"space_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Path       string `json:"path,omitempty"`
	LinkID     string `json:"link_id,omitempty"`
	FolderID   string `json:"folder_id,omitempty"`
	// Kind name, with Readable or Published
	NewName string `json:"new_name,omitempty"`
}

// view removes what the caller may not see of a rename.
func (c *Change) view() {
	if !c.Readable {
		c.DocumentID, c.SpaceID, c.Name, c.Path, c.LinkID, c.FolderID = "", "", "", "", "", ""
	}
	if !c.Readable && !c.Published {
		c.NewName = ""
	}
}

// Node is one content in the tree.
type Node struct {
	ID        string    `json:"id"`               // the SHA-256 of the content
	Parent    string    `json:"parent,omitempty"` // the node it was made from; empty: a document started with it
	CreatedAt time.Time `json:"created_at"`       // when the content came into the tree
	Author    string    `json:"author"`           // who brought it
	// Name: the newest name a version on this node got, of those the caller
	// may see (own, Readable or Published).
	Name string `json:"name,omitempty"`
	// Names: every name a version on this node has that the caller may see,
	// oldest first.
	Names []NodeName `json:"names"`
	// Versions: the versions of the asked document with this content.
	Versions []int `json:"versions"`
	// Current: the asked document is here.
	Current bool `json:"current"`
	// Files: the versions of other documents with this content.
	Files []NodeFile `json:"files"`
	// Open: the caller can have the content: through a version of the asked
	// document, rights on another one, or a publication.
	Open bool `json:"open"`
	// Ref addresses a version of another document on this node, to look at
	// it, take it over or ask for it. Empty: only the asked document is here.
	Ref       string `json:"ref,omitempty"`
	Published bool   `json:"published"`         // open through a publication only
	Request   string `json:"request,omitempty"` // the caller's latest request for Ref
	// with Open
	Size int64  `json:"size,omitempty"`
	MIME string `json:"mime,omitempty"`
}

// NodeName is a name a version on a node was given.
type NodeName struct {
	Name    string    `json:"name"`
	At      time.Time `json:"at"`            // when it was given
	Key     string    `json:"key,omitempty"` // the other document (NodeFile.Key); empty: the asked document
	Version int       `json:"version"`       // the version that has the name
}

// NodeFile is a version of another document on a node.
type NodeFile struct {
	Key       string    `json:"key"`     // names the other document inside this answer only
	Version   int       `json:"version"` // its version with that content
	Current   bool      `json:"current"` // that document is here now
	CreatedAt time.Time `json:"created_at"`
	Author    string    `json:"author"`
	Readable  bool      `json:"readable"`  // the caller has rights on that document
	Published bool      `json:"published"` // its author published the version to a space of the caller
	// with Readable or Published
	Source string `json:"source,omitempty"`
	// with Readable
	DocumentID string `json:"document_id,omitempty"`
	SpaceID    string `json:"space_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Path       string `json:"path,omitempty"`
	LinkID     string `json:"link_id,omitempty"`
	FolderID   string `json:"folder_id,omitempty"`
}

// view removes what the caller may not see of a file on a node. Together
// with Change.view and the fields set in buildTree it is all that decides it.
func (f *NodeFile) view() {
	if !f.Readable {
		f.DocumentID, f.SpaceID, f.Name, f.Path, f.LinkID, f.FolderID = "", "", "", "", "", ""
	}
	if !f.Readable && !f.Published {
		f.Source = ""
	}
}

// ChangeGraph is the tree of a document.
type ChangeGraph struct {
	// Nodes: parents before their children.
	Nodes []Node `json:"nodes"`
	// Renames: new names of the other documents, oldest first per document.
	Renames []Change `json:"renames"`
	// Truncated: the tree is larger than one answer holds; part of it is missing.
	Truncated bool `json:"truncated"`
	// WidelyHeld: so many versions on this server hold the document's current
	// content that it joins nothing (0: it joins).
	WidelyHeld int `json:"widely_held"`
}

// changeNode is a version or rename of another document with what the
// server knows about it.
type changeNode struct {
	c       Change
	eventID string // Kind name: the rename
	docID   string
	spaceID string
	sha     blob.SHA256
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

// DocumentChanges returns the tree a document is part of.
func (s *Service) DocumentChanges(ctx context.Context, p *Principal, docID string) (*ChangeGraph, error) {
	set, err := s.changeNodes(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	g := &ChangeGraph{Nodes: set.tree, Renames: []Change{}, Truncated: set.more}
	if g.Nodes == nil {
		g.Nodes = []Node{}
	}
	for _, n := range set.rows {
		if n.c.Kind == changeName {
			c := n.c
			c.view()
			g.Renames = append(g.Renames, c)
		}
	}
	// content held this widely joins nothing: say so instead of showing a lone file
	if err := s.DB.QueryRow(ctx, `SELECT CASE WHEN b.size > 0 AND widely_held(d.sha256, $2)
		THEN (SELECT count(*) FROM (SELECT 1 FROM document_versions h WHERE h.sha256 = d.sha256 LIMIT 100000) x) ELSE 0 END
		FROM document_heads d JOIN blobs b ON b.sha256 = d.sha256 WHERE d.id = $1`, docID, changeHubLimit).Scan(&g.WidelyHeld); err != nil {
		return nil, err
	}
	return g, nil
}

// changeSet is the tree of a document as the caller may see it.
type changeSet struct {
	rows []changeNode // the versions and renames of the other documents, addressed by Ref
	tree []Node
	more bool // there are more versions than one answer holds
}

// treeVersion is a version of a joined document while the tree is built.
type treeVersion struct {
	docID     string
	version   int
	sha       blob.SHA256
	at        time.Time
	order     time.Time // at, but never before the version before it in its document
	author    string
	current   bool
	size      int64
	mime      string
	label     string
	labelAt   time.Time
	source    string
	other     *changeNode // nil: a version of the asked document
	published bool
}

// buildTree makes the nodes from the versions of all joined documents. It
// depends on the caller only in what it tells about a node, never in its
// shape: the versions are taken in the order they were made (per document in
// the order of their numbers), each making a node when its content is new.
func buildTree(vs []treeVersion) []Node {
	last := map[string]time.Time{}
	for i := range vs { // vs comes per document, by version
		v := &vs[i]
		v.order = v.at
		if l, ok := last[v.docID]; ok && l.After(v.order) {
			v.order = l
		}
		last[v.docID] = v.order
	}
	slices.SortStableFunc(vs, func(a, b treeVersion) int {
		if c := a.order.Compare(b.order); c != 0 {
			return c
		}
		if a.docID != b.docID {
			if a.docID < b.docID {
				return -1
			}
			return 1
		}
		return a.version - b.version
	})
	var tree []Node
	at := map[blob.SHA256]int{}    // content -> its node
	on := map[string]blob.SHA256{} // document -> the content it has
	named := map[int]time.Time{}   // node -> when its name was given
	direct := map[int]bool{}       // node -> open without a publication
	chosen := map[int]int{}        // node -> how good its Ref is
	for i := range vs {
		v := &vs[i]
		k, ok := at[v.sha]
		if !ok {
			n := Node{ID: v.sha.Hex(), CreatedAt: v.at, Author: v.author, Versions: []int{}, Files: []NodeFile{}, Names: []NodeName{}}
			if before, had := on[v.docID]; had {
				n.Parent = before.Hex()
			}
			k = len(tree)
			at[v.sha] = k
			tree = append(tree, n)
		}
		on[v.docID] = v.sha
		n := &tree[k]
		mine, readable := v.other == nil, v.other != nil && v.other.c.Readable
		if mine || readable || v.published {
			n.Open, n.Size, n.MIME = true, v.size, v.mime
			direct[k] = direct[k] || mine || readable
			n.Published = !direct[k]
			if v.label != "" {
				name := NodeName{Name: v.label, At: v.labelAt, Version: v.version}
				if !mine {
					name.Key = v.other.c.Key
				}
				n.Names = append(n.Names, name)
				if !v.labelAt.Before(named[k]) {
					n.Name, named[k] = v.label, v.labelAt
				}
			}
		}
		if mine {
			n.Versions = append(n.Versions, v.version)
			n.Current = n.Current || v.current
			continue
		}
		c := v.other.c
		f := NodeFile{Key: c.Key, Version: c.Version, Current: v.current, CreatedAt: c.CreatedAt, Author: c.Author, Readable: c.Readable,
			Published: c.Published, Source: v.source, DocumentID: v.docID, SpaceID: v.other.spaceID, Name: c.Name, Path: c.Path, LinkID: c.LinkID, FolderID: c.FolderID}
		f.view()
		n.Files = append(n.Files, f)
		// the version that stands for the node towards the caller: one they
		// can read, else a published one, else one they asked for, else the first
		rank := 1
		switch {
		case c.Readable:
			rank = 4
		case c.Published:
			rank = 3
		case c.Request != "":
			rank = 2
		}
		if rank > chosen[k] {
			chosen[k], n.Ref, n.Request = rank, c.Ref, c.Request
		}
	}
	for i := range tree {
		slices.SortStableFunc(tree[i].Names, func(a, b NodeName) int { return a.At.Compare(b.At) })
	}
	return tree
}

// changeNodes computes the tree a document is part of, from every version of
// every document joined to it by content (joined_documents).
func (s *Service) changeNodes(ctx context.Context, p *Principal, docID string) (*changeSet, error) {
	set := &changeSet{}
	spaceID, inSpace, err := s.viewableDocument(ctx, p, docID)
	if err != nil || !inSpace { // shared as a single file: nothing about where its content lives
		return set, err
	}
	var isolated bool
	if err := s.DB.QueryRow(ctx, `SELECT isolated FROM spaces WHERE id=$1`, spaceID).Scan(&isolated); err != nil {
		return set, err
	}
	readable, err := s.readableSpaceIDs(ctx, p)
	if err != nil {
		return nil, err
	}
	// The asked document comes first, then the others in a fixed order. An
	// isolated space sees its own document only.
	rows, err := s.DB.Query(ctx, `
		SELECT o.id::text, o.space_id::text, v.version, v.sha256, b.size, v.created_at,
		       coalesce(nullif(u.display_name, ''), u.username, ''), o.space_id = ANY($2::uuid[]),
		       EXISTS (SELECT 1 FROM version_publications vp WHERE vp.document_id = o.id AND vp.version = v.version AND vp.space_id = ANY($2::uuid[])),
		       coalesce((SELECT cr.status FROM change_requests cr WHERE cr.document_id = o.id AND cr.version = v.version
		                 AND cr.for_document_id = $1 AND cr.requested_by = $5::uuid ORDER BY cr.created_at DESC LIMIT 1), ''),
		       coalesce(l.name, ''), CASE WHEN l.id IS NULL THEN '' ELSE folder_path(l.parent_id) || '/' || l.name END,
		       coalesce(l.id::text, ''), coalesce(l.parent_id::text, ''), b.mime, coalesce(v.name, ''), coalesce(v.named_at, v.created_at),
		       v.source, v.version = o.current_version
		FROM (SELECT j FROM joined_documents($1, $3) j WHERE NOT $6 UNION SELECT $1::uuid) j
		JOIN documents o ON o.id = j.j
		JOIN document_versions v ON v.document_id = o.id
		JOIN blobs b ON b.sha256 = v.sha256
		LEFT JOIN users u ON u.id = v.created_by
		LEFT JOIN LATERAL (SELECT e.id, e.name, e.parent_id FROM entries e
			WHERE o.space_id = ANY($2::uuid[]) AND e.document_id = o.id AND e.kind = 'link' AND e.deleted_at IS NULL
			ORDER BY e.created_at, e.id LIMIT 1) l ON true
		ORDER BY o.id <> $1, o.created_at, o.id, v.version LIMIT $4`, docID, readable, changeHubLimit, changeRowLimit+1, p.userRef(), isolated)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var vs []treeVersion
	var nodes []changeNode
	keys := map[string]string{} // document id -> key
	for rows.Next() {
		var n changeNode
		var v treeVersion
		var raw []byte
		if err := rows.Scan(&n.docID, &n.spaceID, &n.c.Version, &raw, &v.size, &n.c.CreatedAt, &n.c.Author,
			&n.c.Readable, &n.c.Published, &n.c.Request, &n.c.Name, &n.c.Path, &n.c.LinkID, &n.c.FolderID, &v.mime, &v.label, &v.labelAt,
			&v.source, &v.current); err != nil {
			return nil, err
		}
		n.sha = blob.SHA256(raw)
		v.docID, v.version, v.sha, v.at, v.author, v.published = n.docID, n.c.Version, n.sha, n.c.CreatedAt, n.c.Author, n.c.Published
		if len(vs) == changeRowLimit {
			set.more = true
			break
		}
		if n.docID != docID {
			if keys[n.docID] == "" {
				keys[n.docID] = "d" + strconv.Itoa(len(keys)+1)
			}
			n.c.Kind, n.c.Key, n.c.Ref = changeContent, keys[n.docID], changeRef(n.docID, n.c.Version)
			n.c.DocumentID, n.c.SpaceID = n.docID, n.spaceID
			nodes = append(nodes, n)
		}
		vs = append(vs, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	k := 0
	for i := range vs {
		if vs[i].docID != docID {
			vs[i].other = &nodes[k]
			k++
		}
	}
	set.tree = buildTree(vs)

	// names: the renames of the joined documents
	byDoc := map[string][]int{}
	var ids []string
	for i := range nodes {
		if byDoc[nodes[i].docID] == nil {
			ids = append(ids, nodes[i].docID)
		}
		byDoc[nodes[i].docID] = append(byDoc[nodes[i].docID], i)
	}
	set.rows = nodes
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
		set.rows = append(set.rows, changeNode{eventID: id, docID: doc, spaceID: base.spaceID, sha: base.sha, c: Change{
			Kind: changeName, Ref: changeRef(id, 0), Key: base.c.Key, Version: base.c.Version,
			CreatedAt: at, Author: author, Readable: base.c.Readable, Published: published, Request: request,
			DocumentID: doc, SpaceID: base.spaceID, Name: base.c.Name, Path: base.c.Path, LinkID: base.c.LinkID, FolderID: base.c.FolderID,
			NewName: path.Base(newPath),
		}})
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
	for i := range set.rows {
		if set.rows[i].c.Ref == ref {
			return &set.rows[i], nil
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
