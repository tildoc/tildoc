package core

import (
	"context"
	"encoding/hex"
	"strconv"
	"strings"
)

// SearchQuery filters and sorts files.
type SearchQuery struct {
	Q            string   // websearch syntax over extracted text + names
	SpaceID      string   // optional
	FolderID     string   // optional: restrict to subtree
	MIME         string   // optional prefix, e.g. "application/pdf" or "text/"
	Status       string   // optional processing status
	TagIDs       []string // optional: documents carrying all of these tags
	CollectionID string   // optional: documents of this collection (view permission required)
	Sort         string   // relevance | name | modified | created | size
	Desc         bool
	Limit        int
	Offset       int
}

// SearchHit is a matching file.
type SearchHit struct {
	FileInfo
	Rank    float32 `json:"rank"`
	Snippet string  `json:"snippet,omitempty"`
	// Page is the 1-based page of the first highlighted term (PDF text keeps
	// form feeds as page breaks); nil without a content match.
	Page *int `json:"page,omitempty"`
}

// SearchResult is a page of hits.
type SearchResult struct {
	Total int         `json:"total"`
	Hits  []SearchHit `json:"hits"`
}

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// searchSQL builds the search query. It starts from what the indexes can find
// (words, then names), not from every readable document, joins only what the
// filters and the sorting need, and fetches the expensive columns for the
// returned page alone. Per-row functions run only on the few rows that need them.
func searchSQL(q SearchQuery, spaceIDs, tagIDs []string) (string, []any) {
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	spaces := arg(spaceIDs) + "::uuid[]"
	const cols = `l.id, l.document_id, l.name, l.parent_id, l.created_at`
	live := `l.kind = 'link' AND l.deleted_at IS NULL AND l.space_id = ANY(` + spaces + `)`

	var with, matches, rank, tsq string
	if q.Q == "" {
		matches = `SELECT ` + cols + `, 0::real AS rank FROM entries l WHERE ` + live
		rank = `0::real`
	} else {
		tsq = `websearch_to_tsquery('simple', ` + arg(q.Q) + `::text)`
		like := `'%' || ` + arg(likeEscape(q.Q)) + `::text || '%' ESCAPE '\'`
		// A blob's text can live on a variant. search_text_of decides which one;
		// it is only asked when a blob has more than one candidate.
		with = `, restricted AS MATERIALIZED (
			SELECT DISTINCT sha256 FROM blob_steps WHERE access <> 'open'
		), text_hits AS MATERIALIZED (
			SELECT sha256, ts_rank(tsv, ` + tsq + `) AS rank FROM blob_texts WHERE tsv @@ ` + tsq + `
		), text_docs AS MATERIALIZED (
			SELECT h.sha256 AS sha, h.rank FROM text_hits h
			WHERE NOT EXISTS (SELECT 1 FROM blob_derivatives y WHERE y.source_sha256 = h.sha256 AND y.provides_text)
			   OR search_text_of(h.sha256) = h.sha256
			UNION ALL
			SELECT x.source_sha256, h.rank FROM text_hits h
			JOIN blob_derivatives x ON x.derived_sha256 = h.sha256 AND x.provides_text
			WHERE NOT EXISTS (SELECT 1 FROM blob_derivatives z WHERE z.source_sha256 = x.source_sha256 AND z.provides_text AND z.kind <> x.kind)
			   OR search_text_of(x.source_sha256) = h.sha256
		)`
		matches = `SELECT id, document_id, name, parent_id, created_at, max(rank) AS rank FROM (
			SELECT ` + cols + `, t.rank FROM text_docs t
			JOIN document_versions v ON v.sha256 = t.sha
			JOIN documents x ON x.id = v.document_id AND x.current_version = v.version
			JOIN entries l ON l.document_id = x.id
			WHERE ` + live + ` AND (t.sha NOT IN (SELECT sha256 FROM restricted) OR blob_access(t.sha, l.space_id) = 'open')
			UNION ALL
			SELECT ` + cols + `, 0::real FROM entries l
			WHERE ` + live + ` AND (to_tsvector('simple', regexp_replace(l.name, '[._-]+', ' ', 'g')) @@ ` + tsq + `
			      OR l.name ILIKE ` + like + `)
		) found GROUP BY 1, 2, 3, 4, 5`
		rank = `(m.rank + CASE WHEN m.name ILIKE ` + like + ` THEN 1 ELSE 0 END)::real`
	}

	dir := " ASC"
	if q.Desc {
		dir = " DESC"
	}
	needDoc, needBlob := false, q.MIME != "" || q.Status != ""
	var pageOrder, finalOrder string
	switch {
	case q.Sort == "name":
		pageOrder, finalOrder = `m.name COLLATE "C"`+dir, `l.name COLLATE "C"`+dir
	case q.Sort == "modified":
		pageOrder, finalOrder, needDoc = `d.updated_at`+dir, `d.updated_at`+dir, true
	case q.Sort == "created":
		pageOrder, finalOrder = `m.created_at`+dir, `l.created_at`+dir
	case q.Sort == "size":
		pageOrder, finalOrder, needBlob = `b.size`+dir, `b.size`+dir, true
	case q.Q != "":
		pageOrder, finalOrder = `rank DESC`, `p.rank DESC`
	default:
		pageOrder, finalOrder, needDoc = `d.updated_at DESC`, `d.updated_at DESC`, true
	}
	joins := ""
	switch {
	case needBlob:
		joins = ` JOIN document_heads d ON d.id = m.document_id JOIN blobs b ON b.sha256 = d.sha256`
	case needDoc:
		joins = ` JOIN documents d ON d.id = m.document_id`
	}

	filter, sub := "", ""
	if q.FolderID != "" {
		folder := arg(q.FolderID) + "::uuid"
		sub = `sub(id) AS (
			SELECT id FROM entries WHERE id = ` + folder + ` AND kind = 'folder'
			UNION ALL SELECT f.id FROM entries f JOIN sub ON f.parent_id = sub.id AND f.kind = 'folder'
		), `
		filter += ` AND m.parent_id IN (SELECT id FROM sub)`
	}
	if q.MIME != "" {
		filter += ` AND b.mime LIKE ` + arg(q.MIME) + `::text || '%'`
	}
	if q.Status != "" {
		filter += ` AND blob_status(d.sha256) = ` + arg(q.Status) + `::text`
	}
	if len(tagIDs) > 0 {
		tags := arg(tagIDs) + "::uuid[]"
		filter += ` AND (SELECT count(*) FROM document_tags dt WHERE dt.document_id = m.document_id AND dt.tag_id = ANY(` + tags + `)) = cardinality(` + tags + `)`
	}
	if q.CollectionID != "" {
		filter += ` AND m.document_id IN (SELECT collection_documents(` + arg(q.CollectionID) + `::uuid))`
	}
	snippet := `''`
	if q.Q != "" {
		snippet = `coalesce((
			SELECT ts_headline('simple', left(bt.content, 200000), ` + tsq + `,
			       'MaxFragments=2,MinWords=6,MaxWords=20,StartSel=<<,StopSel=>>,FragmentDelimiter= … ')
			FROM blob_texts bt WHERE bt.sha256 = search_text_of(d.sha256) AND blob_access(d.sha256, l.space_id) = 'open' AND bt.tsv @@ ` + tsq + `), '')`
	}
	limit, offset := arg(q.Limit), arg(q.Offset)
	return `WITH RECURSIVE ` + sub + `base AS (SELECT 1)` + with + `, matches AS (` + matches + `), page AS (
			SELECT m.id, ` + rank + ` AS rank, count(*) OVER () AS total
			FROM matches m` + joins + `
			WHERE true` + filter + `
			ORDER BY ` + pageOrder + `, m.id
			LIMIT ` + limit + ` OFFSET ` + offset + `
		)
		SELECT l.id::text, l.document_id::text, l.space_id::text, l.parent_id::text,
		       l.name, folder_path(l.parent_id) || '/' || l.name,
		       b.size, b.sha256, b.md5, b.mime, d.current_version, blob_status(d.sha256),
		       (SELECT count(*) FROM entries x WHERE x.document_id = d.id AND x.kind = 'link' AND x.deleted_at IS NULL),
		       l.created_at, d.updated_at, l.original_path, l.import_id::text, ` + tagsColumn + `,
		       p.rank, p.total, ` + snippet + `
		FROM page p
		JOIN entries l ON l.id = p.id
		JOIN document_heads d ON d.id = l.document_id
		JOIN blobs b ON b.sha256 = d.sha256
		ORDER BY ` + finalOrder + `, l.id`, args
}

// Search runs a full-text + name search over readable spaces.
func (s *Service) Search(ctx context.Context, p *Principal, q SearchQuery) (*SearchResult, error) {
	spaces, err := s.ListSpaces(ctx, p)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, sp := range spaces {
		if q.SpaceID == "" || sp.ID == q.SpaceID {
			ids = append(ids, sp.ID)
		}
	}
	if q.SpaceID != "" && len(ids) == 0 {
		return nil, errf(ErrNotFound, "space not found")
	}
	tagIDs := []string{}
	for _, t := range q.TagIDs {
		if !looksLikeUUID(t) {
			return nil, errf(ErrInvalid, "invalid tag id")
		}
		tagIDs = append(tagIDs, t)
	}
	if q.CollectionID != "" {
		if _, err := s.GetCollection(ctx, p, q.CollectionID); err != nil {
			return nil, err
		}
	}
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	q.Q = strings.TrimSpace(q.Q)
	query, args := searchSQL(q, ids, tagIDs)
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := &SearchResult{Hits: []SearchHit{}}
	for rows.Next() {
		var h SearchHit
		var sha, md5 []byte
		var folder *string
		var total int
		if err := rows.Scan(&h.LinkID, &h.DocumentID, &h.SpaceID, &folder, &h.Name, &h.Path, &h.Size, &sha, &md5, &h.MIME,
			&h.Version, &h.Status, &h.LinkCount, &h.CreatedAt, &h.ModifiedAt, &h.OriginalPath, &h.ImportID, &h.Tags,
			&h.Rank, &total, &h.Snippet); err != nil {
			return nil, err
		}
		if folder != nil {
			h.FolderID = *folder
		}
		copy(h.SHA256[:], sha)
		h.MD5 = hex.EncodeToString(md5)
		h.MIME = displayMIME(h.Name, h.MIME)
		res.Total = total
		res.Hits = append(res.Hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := countPlaces(s, ctx, p, res.Hits, func(h *SearchHit) *FileInfo { return &h.FileInfo }); err != nil {
		return nil, err
	}
	return res, s.fillHitPages(ctx, res.Hits)
}

// firstHighlight returns the first term ts_headline marked in a snippet.
func firstHighlight(snippet string) string {
	i := strings.Index(snippet, "<<")
	if i < 0 {
		return ""
	}
	rest := snippet[i+2:]
	j := strings.Index(rest, ">>")
	if j <= 0 {
		return ""
	}
	return rest[:j]
}

// fillHitPages sets SearchHit.Page by locating the first highlighted term in
// the extracted text and counting the form feeds before it.
func (s *Service) fillHitPages(ctx context.Context, hits []SearchHit) error {
	var idx []int
	var shas [][]byte
	var terms []string
	for i := range hits {
		if t := firstHighlight(hits[i].Snippet); t != "" {
			idx = append(idx, i)
			shas = append(shas, hits[i].SHA256[:])
			terms = append(terms, t)
		}
	}
	if len(idx) == 0 {
		return nil
	}
	rows, err := s.DB.Query(ctx, `
		SELECT x.ord, 1 + length(p.pre) - length(replace(p.pre, E'\f', ''))
		FROM unnest($1::bytea[], $2::text[]) WITH ORDINALITY AS x(sha, term, ord)
		JOIN blob_texts bt ON bt.sha256 = search_text_of(x.sha) AND blob_access(x.sha, NULL) = 'open'
		CROSS JOIN LATERAL (SELECT strpos(bt.content, x.term) AS pos) f
		CROSS JOIN LATERAL (SELECT left(bt.content, f.pos - 1) AS pre) p
		WHERE f.pos > 0`, shas, terms)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ord int64
		var page int
		if err := rows.Scan(&ord, &page); err != nil {
			return err
		}
		pg := page
		hits[idx[ord-1]].Page = &pg
	}
	return rows.Err()
}

// Stats summarizes the installation (admin dashboard).
type Stats struct {
	Users      int            `json:"users"`
	Spaces     int            `json:"spaces"`
	Documents  int            `json:"documents"`
	Trashed    int            `json:"trashed"`
	Blobs      int            `json:"blobs"`
	BlobBytes  int64          `json:"blob_bytes"`
	Processing map[string]int `json:"processing"`
	Jobs       map[string]int `json:"jobs"`
	FailedJobs []JobInfo      `json:"failed_jobs"`
}

// JobInfo describes a job.
type JobInfo struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"last_error"`
}

// AdminStats returns installation statistics (admin only).
func (s *Service) AdminStats(ctx context.Context, p *Principal) (*Stats, error) {
	if err := requireInst(p, InstSettings); err != nil {
		return nil, err
	}
	st := &Stats{Processing: map[string]int{}, Jobs: map[string]int{}, FailedJobs: []JobInfo{}}
	err := s.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM spaces),
		(SELECT count(*) FROM documents WHERE deleted_at IS NULL), (SELECT count(*) FROM documents WHERE deleted_at IS NOT NULL),
		(SELECT count(*) FROM blobs), (SELECT coalesce(sum(size),0) FROM blobs)`).
		Scan(&st.Users, &st.Spaces, &st.Documents, &st.Trashed, &st.Blobs, &st.BlobBytes)
	if err != nil {
		return nil, err
	}
	for _, q := range []struct {
		sql string
		m   map[string]int
	}{
		{`SELECT status, count(*) FROM blob_steps GROUP BY status`, st.Processing},
		{`SELECT status, count(*) FROM jobs GROUP BY status`, st.Jobs},
	} {
		rows, err := s.DB.Query(ctx, q.sql)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return nil, err
			}
			q.m[k] = n
		}
		rows.Close()
	}
	rows, err := s.DB.Query(ctx, `SELECT id::text, kind, status, attempts, last_error FROM jobs WHERE status='failed' ORDER BY updated_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var j JobInfo
		if err := rows.Scan(&j.ID, &j.Kind, &j.Status, &j.Attempts, &j.LastError); err != nil {
			return nil, err
		}
		st.FailedJobs = append(st.FailedJobs, j)
	}
	return st, rows.Err()
}
