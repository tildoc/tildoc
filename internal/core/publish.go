package core

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Publishing a change. A new version is at once the content of its document
// for everyone with rights there. To the holders of the earlier content in
// other spaces it only shows as existing, until its author publishes it to
// their space; they can ask for that. Only the author publishes; when the
// author is gone, the maintainer can approve a request on the command line.

// HolderSpace is a space holding content a version descends from: where its
// author can publish it to. Of a space the author can't open, only its name
// and owner are shown.
type HolderSpace struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Published bool   `json:"published"`
	Requests  int    `json:"requests"` // open requests from that space
}

// authoredVersion checks that the caller made a version and can still see its
// document, and returns the document's space.
func (s *Service) authoredVersion(ctx context.Context, p *Principal, docID string, version int) (string, error) {
	if err := requireLoginOrKey(p); err != nil {
		return "", err
	}
	spaceID, _, err := s.viewableDocument(ctx, p, docID)
	if err != nil {
		return "", err
	}
	var mine bool
	err = s.DB.QueryRow(ctx, `SELECT created_by IS NOT DISTINCT FROM $3::uuid FROM document_versions WHERE document_id=$1 AND version=$2`,
		docID, version, p.userRef()).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errf(ErrNotFound, "version not found")
	}
	if err != nil {
		return "", err
	}
	if !mine || p.userRef() == nil {
		return "", errf(ErrForbidden, "only the author of a change can publish it")
	}
	return spaceID, nil
}

// holderSpaces: the mirror image of changeNodes. Going back from the content
// a version was made of, through every document that held it, to the spaces
// whose documents see this version as a change.
func (s *Service) holderSpaces(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, docID string, version int, spaceID string) ([]HolderSpace, error) {
	rows, err := q.Query(ctx, `
		WITH RECURSIVE anc(sha) AS (
			SELECT sha256 FROM document_versions WHERE document_id = $1 AND version < $2
			UNION
			SELECT earlier.sha256 FROM anc r
			JOIN blobs b ON b.sha256 = r.sha AND b.size > 0
			JOIN document_versions base ON base.sha256 = r.sha
			JOIN documents o ON o.id = base.document_id AND o.deleted_at IS NULL
			JOIN spaces os ON os.id = o.space_id AND NOT os.isolated
			JOIN document_versions earlier ON earlier.document_id = base.document_id AND earlier.version < base.version
			WHERE (SELECT count(*) FROM (SELECT 1 FROM document_versions h WHERE h.sha256 = r.sha LIMIT $4) x) < $4
		), holders AS (
			SELECT DISTINCT d.space_id FROM anc r
			JOIN blobs b ON b.sha256 = r.sha AND b.size > 0
			JOIN document_versions v ON v.sha256 = r.sha
			JOIN documents d ON d.id = v.document_id AND d.deleted_at IS NULL AND d.id <> $1 AND d.space_id <> $3
			WHERE (SELECT count(*) FROM (SELECT 1 FROM document_versions h WHERE h.sha256 = r.sha LIMIT $4) x) < $4
			  AND NOT EXISTS (SELECT 1 FROM document_versions mine WHERE mine.document_id = d.id
			                  AND mine.sha256 = (SELECT sha256 FROM document_versions WHERE document_id = $1 AND version = $2))
		)
		SELECT s.id::text, s.name, coalesce(t.name, nullif(u.display_name, ''), u.username, ''),
		       EXISTS (SELECT 1 FROM version_publications vp WHERE vp.document_id = $1 AND vp.version = $2 AND vp.space_id = s.id),
		       (SELECT count(*) FROM change_requests cr JOIN documents fd ON fd.id = cr.for_document_id
		        WHERE cr.document_id = $1 AND cr.version = $2 AND cr.status = 'open' AND fd.space_id = s.id)
		FROM holders h JOIN spaces s ON s.id = h.space_id AND NOT s.isolated
		LEFT JOIN users u ON u.id = s.owner_user_id LEFT JOIN teams t ON t.id = s.owner_team_id
		WHERE NOT (SELECT isolated FROM spaces WHERE id = $3)
		ORDER BY s.name, s.id`, docID, version, spaceID, changeHubLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HolderSpace, error) {
		var h HolderSpace
		return h, r.Scan(&h.ID, &h.Name, &h.Owner, &h.Published, &h.Requests)
	})
}

// ChangeHolders lists the spaces the author of a version can publish it to.
func (s *Service) ChangeHolders(ctx context.Context, p *Principal, docID string, version int) ([]HolderSpace, error) {
	spaceID, err := s.authoredVersion(ctx, p, docID, version)
	if err != nil {
		return nil, err
	}
	l, err := s.holderSpaces(ctx, s.DB, docID, version, spaceID)
	if l == nil {
		l = []HolderSpace{}
	}
	return l, err
}

// PublishChange sets the spaces a version is published to: exactly spaceIDs.
// Open requests from the spaces it is now published to are granted. Taking a
// publication back does not undo what was taken over meanwhile.
func (s *Service) PublishChange(ctx context.Context, p *Principal, docID string, version int, spaceIDs []string) ([]HolderSpace, error) {
	spaceID, err := s.authoredVersion(ctx, p, docID, version)
	if err != nil {
		return nil, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM documents WHERE id=$1 FOR UPDATE`, docID); err != nil {
			return err
		}
		holders, err := s.holderSpaces(ctx, tx, docID, version, spaceID)
		if err != nil {
			return err
		}
		for _, id := range spaceIDs {
			if !slices.ContainsFunc(holders, func(h HolderSpace) bool { return h.ID == id }) {
				return errf(ErrInvalid, "this change can't be published to that space: it holds none of the earlier content")
			}
		}
		for _, h := range holders {
			want := slices.Contains(spaceIDs, h.ID)
			switch {
			case want && !h.Published:
				if err := s.publishTx(ctx, tx, p, docID, version, spaceID, h.ID); err != nil {
					return err
				}
			case !want && h.Published:
				if _, err := tx.Exec(ctx, `DELETE FROM version_publications WHERE document_id=$1 AND version=$2 AND space_id=$3`, docID, version, h.ID); err != nil {
					return err
				}
				if err := s.audit(ctx, tx, p, "change.unpublish", "document", docID, spaceID, map[string]any{"version": version, "to_space": h.ID}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ChangeHolders(ctx, p, docID, version)
}

// publishTx publishes a version to a space and grants the open requests from
// there. p nil: the maintainer.
func (s *Service) publishTx(ctx context.Context, tx pgx.Tx, p *Principal, docID string, version int, spaceID, toSpace string) error {
	by := p.userRef()
	if _, err := tx.Exec(ctx, `INSERT INTO version_publications(document_id, version, space_id, published_by) VALUES($1,$2,$3,$4)
		ON CONFLICT DO NOTHING`, docID, version, toSpace, by); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE change_requests cr SET status='granted', decided_at=now(), decided_by=$4
		FROM documents fd WHERE fd.id = cr.for_document_id AND fd.space_id = $3
		AND cr.document_id=$1 AND cr.version=$2 AND cr.status='open'`, docID, version, toSpace, by); err != nil {
		return err
	}
	return s.audit(ctx, tx, p, "change.publish", "document", docID, spaceID, map[string]any{"version": version, "to_space": toSpace})
}

// RequestChange asks the author of a change the caller only sees as existing
// to publish it to the space of the caller's document.
func (s *Service) RequestChange(ctx context.Context, p *Principal, docID, ref string) error {
	if err := requireLoginOrKey(p); err != nil {
		return err
	}
	if p.userRef() == nil {
		return errf(ErrForbidden, "a user is required")
	}
	n, err := s.changeByRef(ctx, p, docID, ref)
	if err != nil {
		return err
	}
	if n.c.Readable || n.c.Published {
		return errf(ErrInvalid, "this change is shared with you already")
	}
	_, err = s.DB.Exec(ctx, `INSERT INTO change_requests(document_id, version, for_document_id, requested_by) VALUES($1,$2,$3,$4)
		ON CONFLICT DO NOTHING`, n.docID, n.c.Version, docID, p.userRef())
	return err
}

// ChangeRequest is one entry of the notification centre.
type ChangeRequest struct {
	ID        string     `json:"id"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at"`
	Unseen    bool       `json:"unseen"` // outgoing: decided and not looked at yet
	// the change
	Version   int       `json:"version"`
	ChangedAt time.Time `json:"changed_at"`
	Author    string    `json:"author"`
	// incoming: who asks, from which space, about which of the caller's documents
	Requester  string `json:"requester,omitempty"`
	Space      string `json:"space,omitempty"`
	SpaceOwner string `json:"space_owner,omitempty"`
	// the caller's own document: the changed one (incoming) or the holding one (outgoing)
	DocumentID string `json:"document_id,omitempty"`
	Name       string `json:"name,omitempty"`
}

// Inbox is the notification centre of a user.
type Inbox struct {
	Incoming []ChangeRequest `json:"incoming"` // open requests for changes the caller made
	Outgoing []ChangeRequest `json:"outgoing"` // the caller's own requests
	Unread   int             `json:"unread"`
}

const requestSelect = `
	SELECT cr.id::text, cr.status, cr.created_at, cr.decided_at, cr.decided_at IS NOT NULL AND cr.seen_at IS NULL,
	       cr.version, v.created_at, coalesce(nullif(au.display_name, ''), au.username, ''),
	       coalesce(nullif(ru.display_name, ''), ru.username, ''), fs.name, coalesce(ft.name, nullif(fo.display_name, ''), fo.username, ''),
	       cr.document_id::text, cr.for_document_id::text
	FROM change_requests cr
	JOIN document_versions v ON v.document_id = cr.document_id AND v.version = cr.version
	JOIN documents fd ON fd.id = cr.for_document_id JOIN spaces fs ON fs.id = fd.space_id
	LEFT JOIN users au ON au.id = v.created_by LEFT JOIN users ru ON ru.id = cr.requested_by
	LEFT JOIN users fo ON fo.id = fs.owner_user_id LEFT JOIN teams ft ON ft.id = fs.owner_team_id`

// ChangeInbox lists the requests that concern the caller.
func (s *Service) ChangeInbox(ctx context.Context, p *Principal) (*Inbox, error) {
	in := &Inbox{Incoming: []ChangeRequest{}, Outgoing: []ChangeRequest{}}
	if p == nil {
		return nil, ErrUnauthorized
	}
	if p.userRef() == nil {
		return in, nil
	}
	load := func(where string, incoming bool) ([]ChangeRequest, error) {
		rows, err := s.DB.Query(ctx, requestSelect+where, p.userRef())
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []ChangeRequest{}
		for rows.Next() {
			var r ChangeRequest
			var changed, holding string
			if err := rows.Scan(&r.ID, &r.Status, &r.CreatedAt, &r.DecidedAt, &r.Unseen, &r.Version, &r.ChangedAt, &r.Author,
				&r.Requester, &r.Space, &r.SpaceOwner, &changed, &holding); err != nil {
				return nil, err
			}
			if incoming {
				r.DocumentID, r.Unseen = changed, false
			} else {
				r.DocumentID, r.Requester, r.Space, r.SpaceOwner = holding, "", "", ""
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	var err error
	if in.Incoming, err = load(` WHERE v.created_by = $1::uuid AND cr.status = 'open' ORDER BY cr.created_at DESC LIMIT 200`, true); err != nil {
		return nil, err
	}
	if in.Outgoing, err = load(` WHERE cr.requested_by = $1::uuid AND cr.status <> 'withdrawn' ORDER BY cr.created_at DESC LIMIT 200`, false); err != nil {
		return nil, err
	}
	// the name of the caller's own document, where they can still see it
	for _, l := range [][]ChangeRequest{in.Incoming, in.Outgoing} {
		for i := range l {
			if _, _, err := s.viewableDocument(ctx, p, l[i].DocumentID); err != nil {
				l[i].DocumentID = ""
				continue
			}
			if err := s.DB.QueryRow(ctx, `SELECT coalesce((SELECT name FROM entries WHERE document_id=$1 AND kind='link' AND deleted_at IS NULL
				ORDER BY created_at, id LIMIT 1), '')`, l[i].DocumentID).Scan(&l[i].Name); err != nil {
				return nil, err
			}
		}
	}
	in.Unread = len(in.Incoming)
	for _, r := range in.Outgoing {
		if r.Unseen {
			in.Unread++
		}
	}
	return in, nil
}

// MarkRequestsSeen: the caller has looked at the answers to their requests.
func (s *Service) MarkRequestsSeen(ctx context.Context, p *Principal) error {
	if p == nil {
		return ErrUnauthorized
	}
	_, err := s.DB.Exec(ctx, `UPDATE change_requests SET seen_at=now() WHERE requested_by=$1::uuid AND decided_at IS NOT NULL AND seen_at IS NULL`, p.userRef())
	return err
}

// DecideChangeRequest: the author of the change grants a request (the change
// is published to the requester's space) or declines it.
func (s *Service) DecideChangeRequest(ctx context.Context, p *Principal, id string, grant bool) error {
	if err := requireLoginOrKey(p); err != nil {
		return err
	}
	if !looksLikeUUID(id) || p.userRef() == nil {
		return errf(ErrNotFound, "request not found")
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var docID, spaceID, toSpace string
		var version int
		err := tx.QueryRow(ctx, `SELECT cr.document_id::text, cr.version, d.space_id::text, fd.space_id::text FROM change_requests cr
			JOIN document_versions v ON v.document_id = cr.document_id AND v.version = cr.version
			JOIN documents d ON d.id = cr.document_id JOIN documents fd ON fd.id = cr.for_document_id
			WHERE cr.id=$1 AND cr.status='open' AND v.created_by = $2::uuid FOR UPDATE OF cr`, id, p.userRef()).Scan(&docID, &version, &spaceID, &toSpace)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(ErrNotFound, "request not found")
		}
		if err != nil {
			return err
		}
		if grant {
			return s.publishTx(ctx, tx, p, docID, version, spaceID, toSpace)
		}
		_, err = tx.Exec(ctx, `UPDATE change_requests SET status='declined', decided_at=now(), decided_by=$2 WHERE id=$1`, id, p.userRef())
		return err
	})
}

// WithdrawChangeRequest takes the caller's own open request back.
func (s *Service) WithdrawChangeRequest(ctx context.Context, p *Principal, id string) error {
	if p == nil {
		return ErrUnauthorized
	}
	if !looksLikeUUID(id) {
		return errf(ErrNotFound, "request not found")
	}
	tag, err := s.DB.Exec(ctx, `UPDATE change_requests SET status='withdrawn', decided_at=now(), seen_at=now()
		WHERE id=$1 AND requested_by=$2::uuid AND status='open'`, id, p.userRef())
	if err == nil && tag.RowsAffected() == 0 {
		return errf(ErrNotFound, "request not found")
	}
	return err
}

// ApproveChangeRequest grants an open request without its author: for the
// maintainer of the instance, on the command line, when the author's account
// is disabled or gone. Audited as the system.
func (s *Service) ApproveChangeRequest(ctx context.Context, id string) error {
	if !looksLikeUUID(id) {
		return errf(ErrNotFound, "request not found")
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var docID, spaceID, toSpace string
		var version int
		err := tx.QueryRow(ctx, `SELECT cr.document_id::text, cr.version, d.space_id::text, fd.space_id::text FROM change_requests cr
			JOIN documents d ON d.id = cr.document_id JOIN documents fd ON fd.id = cr.for_document_id
			WHERE cr.id=$1 AND cr.status='open' FOR UPDATE OF cr`, id).Scan(&docID, &version, &spaceID, &toSpace)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(ErrNotFound, "no open request with this id")
		}
		if err != nil {
			return err
		}
		return s.publishTx(ctx, tx, SystemPrincipal, docID, version, spaceID, toSpace)
	})
}
