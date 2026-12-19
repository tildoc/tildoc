package core

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Publishing a change. A new version is at once the content of its document
// for everyone with rights there. To the holders of joined documents in
// other spaces it only shows as existing, until its author publishes it to
// their space; they can ask for that. Only the author publishes; when the
// author is gone, the maintainer can approve a request on the command line.

// HolderSpace is a space with a document joined to this one: where the
// author of a version can publish it to. Of a space the author can't open, only its name
// and owner are shown.
type HolderSpace struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Published bool   `json:"published"`
	Requests  int    `json:"requests"` // open requests from that space
}

// published names what is published: a version of a document, or a rename of
// it (eventID set).
type published struct {
	docID   string
	version int    // the version; for a rename: the one after the version that was current then
	eventID string // "" = a version
	spaceID string // the document's space
}

func (t published) event() *string {
	if t.eventID == "" {
		return nil
	}
	return &t.eventID
}

// authored checks that the caller made a version or a rename and can still
// see its document.
func (s *Service) authored(ctx context.Context, p *Principal, docID string, version int, eventID string) (published, error) {
	t := published{docID: docID, version: version, eventID: eventID}
	if err := requireLoginOrKey(p); err != nil {
		return t, err
	}
	var err error
	if t.spaceID, _, err = s.viewableDocument(ctx, p, docID); err != nil {
		return t, err
	}
	var mine bool
	if eventID == "" {
		err = s.DB.QueryRow(ctx, `SELECT created_by IS NOT DISTINCT FROM $3::uuid FROM document_versions WHERE document_id=$1 AND version=$2`,
			docID, version, p.userRef()).Scan(&mine)
	} else if !looksLikeUUID(eventID) {
		err = pgx.ErrNoRows
	} else {
		err = s.DB.QueryRow(ctx, `SELECT e.actor_id IS NOT DISTINCT FROM $3::uuid,
			1 + coalesce((SELECT max(v.version) FROM document_versions v WHERE v.document_id = e.document_id AND v.created_at <= e.at), 0)
			FROM entry_events e WHERE e.document_id=$1 AND e.id=$2 AND e.kind='renamed'`, docID, eventID, p.userRef()).Scan(&mine, &t.version)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return t, errf(ErrNotFound, "change not found")
	}
	if err != nil {
		return t, err
	}
	if !mine || p.userRef() == nil {
		return t, errf(ErrForbidden, "only who made a change can publish it")
	}
	return t, nil
}

// holderSpaces: the spaces of the documents joined to this one (changeNodes
// shows them the same tree), without those that have the version's content
// already.
func (s *Service) holderSpaces(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, t published) ([]HolderSpace, error) {
	rows, err := q.Query(ctx, `
		WITH holders AS (
			SELECT DISTINCT d.space_id FROM joined_documents($1, $4) j
			JOIN documents d ON d.id = j AND d.id <> $1 AND d.space_id <> $3
			WHERE NOT EXISTS (SELECT 1 FROM document_versions mine WHERE mine.document_id = d.id
			                  AND mine.sha256 = (SELECT sha256 FROM document_versions WHERE document_id = $1 AND version = $2))
		)
		SELECT s.id::text, s.name, coalesce(t.name, nullif(u.display_name, ''), u.username, ''),
		       CASE WHEN $5::uuid IS NULL
		            THEN EXISTS (SELECT 1 FROM version_publications vp WHERE vp.document_id = $1 AND vp.version = $2 AND vp.space_id = s.id)
		            ELSE EXISTS (SELECT 1 FROM event_publications ep WHERE ep.event_id = $5::uuid AND ep.space_id = s.id) END,
		       (SELECT count(*) FROM change_requests cr JOIN documents fd ON fd.id = cr.for_document_id
		        WHERE cr.document_id = $1 AND cr.status = 'open' AND fd.space_id = s.id
		          AND CASE WHEN $5::uuid IS NULL THEN cr.version = $2 ELSE cr.event_id = $5::uuid END)
		FROM holders h JOIN spaces s ON s.id = h.space_id AND NOT s.isolated
		LEFT JOIN users u ON u.id = s.owner_user_id LEFT JOIN teams t ON t.id = s.owner_team_id
		WHERE NOT (SELECT isolated FROM spaces WHERE id = $3)
		ORDER BY s.name, s.id`, t.docID, t.version, t.spaceID, changeHubLimit, t.event())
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
	return s.holders(ctx, p, docID, version, "")
}

// RenameHolders lists the spaces who renamed a document can publish its new
// name to.
func (s *Service) RenameHolders(ctx context.Context, p *Principal, docID, eventID string) ([]HolderSpace, error) {
	return s.holders(ctx, p, docID, 0, eventID)
}

func (s *Service) holders(ctx context.Context, p *Principal, docID string, version int, eventID string) ([]HolderSpace, error) {
	t, err := s.authored(ctx, p, docID, version, eventID)
	if err != nil {
		return nil, err
	}
	l, err := s.holderSpaces(ctx, s.DB, t)
	if l == nil {
		l = []HolderSpace{}
	}
	return l, err
}

// PublishChange sets the spaces a version is published to: exactly spaceIDs.
// Open requests from the spaces it is now published to are granted. Taking a
// publication back does not undo what was taken over meanwhile.
func (s *Service) PublishChange(ctx context.Context, p *Principal, docID string, version int, spaceIDs []string) ([]HolderSpace, error) {
	return s.publish(ctx, p, docID, version, "", spaceIDs)
}

// PublishRename does the same for the new name of a rename.
func (s *Service) PublishRename(ctx context.Context, p *Principal, docID, eventID string, spaceIDs []string) ([]HolderSpace, error) {
	return s.publish(ctx, p, docID, 0, eventID, spaceIDs)
}

func (s *Service) publish(ctx context.Context, p *Principal, docID string, version int, eventID string, spaceIDs []string) ([]HolderSpace, error) {
	t, err := s.authored(ctx, p, docID, version, eventID)
	if err != nil {
		return nil, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM documents WHERE id=$1 FOR UPDATE`, docID); err != nil {
			return err
		}
		holders, err := s.holderSpaces(ctx, tx, t)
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
				if err := s.publishTx(ctx, tx, p, t, h.ID); err != nil {
					return err
				}
			case !want && h.Published:
				if t.eventID == "" {
					_, err = tx.Exec(ctx, `DELETE FROM version_publications WHERE document_id=$1 AND version=$2 AND space_id=$3`, t.docID, t.version, h.ID)
				} else {
					_, err = tx.Exec(ctx, `DELETE FROM event_publications WHERE event_id=$1 AND space_id=$2`, t.eventID, h.ID)
				}
				if err != nil {
					return err
				}
				if err := s.audit(ctx, tx, p, "change.unpublish", "document", docID, t.spaceID, t.details(h.ID)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.holders(ctx, p, docID, version, eventID)
}

func (t published) details(toSpace string) map[string]any {
	if t.eventID != "" {
		return map[string]any{"rename": t.eventID, "to_space": toSpace}
	}
	return map[string]any{"version": t.version, "to_space": toSpace}
}

// publishTx publishes to a space and grants the open requests from there.
// The system principal: the maintainer.
func (s *Service) publishTx(ctx context.Context, tx pgx.Tx, p *Principal, t published, toSpace string) error {
	by := p.userRef()
	var err error
	if t.eventID == "" {
		_, err = tx.Exec(ctx, `INSERT INTO version_publications(document_id, version, space_id, published_by) VALUES($1,$2,$3,$4)
			ON CONFLICT DO NOTHING`, t.docID, t.version, toSpace, by)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO event_publications(event_id, space_id, published_by) VALUES($1,$2,$3)
			ON CONFLICT DO NOTHING`, t.eventID, toSpace, by)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE change_requests cr SET status='granted', decided_at=now(), decided_by=$4
		FROM documents fd WHERE fd.id = cr.for_document_id AND fd.space_id = $3 AND cr.document_id=$1 AND cr.status='open'
		AND CASE WHEN $5::uuid IS NULL THEN cr.version = $2 ELSE cr.event_id = $5::uuid END`, t.docID, t.version, toSpace, by, t.event()); err != nil {
		return err
	}
	return s.audit(ctx, tx, p, "change.publish", "document", t.docID, t.spaceID, t.details(toSpace))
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
	var version *int
	var event *string
	if n.c.Kind == changeName {
		event = &n.eventID
	} else {
		version = &n.c.Version
	}
	_, err = s.DB.Exec(ctx, `INSERT INTO change_requests(document_id, version, event_id, for_document_id, requested_by) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT DO NOTHING`, n.docID, version, event, docID, p.userRef())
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
	Kind      string    `json:"kind"`    // content | name
	Version   int       `json:"version"` // content: which version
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
	       CASE WHEN cr.event_id IS NULL THEN 'content' ELSE 'name' END,
	       coalesce(cr.version, 0), coalesce(v.created_at, ev.at), coalesce(nullif(au.display_name, ''), au.username, ''),
	       coalesce(nullif(ru.display_name, ''), ru.username, ''), fs.name, coalesce(ft.name, nullif(fo.display_name, ''), fo.username, ''),
	       cr.document_id::text, cr.for_document_id::text
	FROM change_requests cr
	LEFT JOIN document_versions v ON v.document_id = cr.document_id AND v.version = cr.version
	LEFT JOIN entry_events ev ON ev.id = cr.event_id
	JOIN documents fd ON fd.id = cr.for_document_id JOIN spaces fs ON fs.id = fd.space_id
	LEFT JOIN users au ON au.id = coalesce(v.created_by, ev.actor_id) LEFT JOIN users ru ON ru.id = cr.requested_by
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
			if err := rows.Scan(&r.ID, &r.Status, &r.CreatedAt, &r.DecidedAt, &r.Unseen, &r.Kind, &r.Version, &r.ChangedAt, &r.Author,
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
	if in.Incoming, err = load(` WHERE coalesce(v.created_by, ev.actor_id) = $1::uuid AND cr.status = 'open' ORDER BY cr.created_at DESC LIMIT 200`, true); err != nil {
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
		t, toSpace, err := openRequestTx(ctx, tx, id, p.userRef())
		if err != nil {
			return err
		}
		if grant {
			// the author must still be able to see the document: losing access
			// ends the right to hand its changes on
			if _, err := s.authored(ctx, p, t.docID, t.version, t.eventID); err != nil {
				return err
			}
			return s.publishTx(ctx, tx, p, t, toSpace)
		}
		_, err = tx.Exec(ctx, `UPDATE change_requests SET status='declined', decided_at=now(), decided_by=$2 WHERE id=$1`, id, p.userRef())
		return err
	})
}

// openRequestTx locks an open request and says what it asks for and for which
// space. With author only a request for a change that user made is found.
func openRequestTx(ctx context.Context, tx pgx.Tx, id string, author *string) (published, string, error) {
	var t published
	var toSpace string
	var event *string
	err := tx.QueryRow(ctx, `SELECT cr.document_id::text, coalesce(cr.version, 0), cr.event_id::text, d.space_id::text, fd.space_id::text
		FROM change_requests cr
		LEFT JOIN document_versions v ON v.document_id = cr.document_id AND v.version = cr.version
		LEFT JOIN entry_events ev ON ev.id = cr.event_id
		JOIN documents d ON d.id = cr.document_id JOIN documents fd ON fd.id = cr.for_document_id
		WHERE cr.id=$1 AND cr.status='open' AND ($2::uuid IS NULL OR coalesce(v.created_by, ev.actor_id) = $2::uuid)
		FOR UPDATE OF cr`, id, author).Scan(&t.docID, &t.version, &event, &t.spaceID, &toSpace)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, "", errf(ErrNotFound, "no open request with this id")
	}
	if event != nil {
		t.eventID = *event
	}
	return t, toSpace, err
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
		t, toSpace, err := openRequestTx(ctx, tx, id, nil)
		if err != nil {
			return err
		}
		return s.publishTx(ctx, tx, SystemPrincipal, t, toSpace)
	})
}
