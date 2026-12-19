package core

import (
	"context"
	"errors"
	"github.com/tildoc/tildoc/internal/blob"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/db"
)

// Cap is a set of permissions on a space or document. The catalogue is the
// `permissions` table; roles and grants are data. Every check goes through
// spaceCaps or docCaps.
type Cap uint32

// Space permissions.
const (
	CapView        Cap = 1 << iota // list, preview, search, read metadata
	CapDownload                    // get the file itself
	CapExport                      // bulk export (ZIP, bundle)
	CapWrite                       // upload, edit, move within the space, tag
	CapMove                        // move out of the space
	CapDelete                      // move to the trash
	CapPurge                       // delete for good, empty the trash
	CapManage                      // rename and delete the space
	CapTransfer                    // hand the space to another owner
	CapDropIn                      // send files in with a Drop-In token
	CapSharePeople                 // with people and teams, the space or a file
	CapShareLinks                  // sign-in and public links; the space's settings say which
	CapShareDrop                   // links to upload into the space
	CapAdd                         // new documents and folders
	CapTag                         // tags and external references: describing, not changing
)

var capNames = []struct {
	c Cap
	n string
}{{CapView, "view"}, {CapDownload, "download"}, {CapExport, "export"}, {CapWrite, "write"}, {CapAdd, "add"}, {CapTag, "tag"}, {CapMove, "move"},
	{CapDelete, "delete"}, {CapPurge, "purge"}, {CapManage, "manage"}, {CapTransfer, "transfer"}, {CapDropIn, "drop_in"},
	{CapSharePeople, "share.people"}, {CapShareLinks, "share.links"}, {CapShareDrop, "share.drop"}}

const (
	capRead  = CapView | CapDownload | CapExport
	capShare = CapSharePeople | CapShareLinks | CapShareDrop
	capAll   = capRead | CapWrite | CapAdd | CapTag | CapMove | CapDelete | CapPurge | CapManage | CapTransfer | CapDropIn | capShare
	// capFile: what a grant on a single file can give
	capFile = CapView | CapDownload | CapWrite
)

// capRequires says what a permission is useless without; parents come first.
// drop_in stands alone on purpose: a Drop-In key sees nothing.
var capRequires = []struct{ c, needs Cap }{
	{CapDownload, CapView}, {CapExport, CapDownload}, {CapWrite, CapView}, {CapAdd, CapView}, {CapTag, CapView},
	{CapMove, CapView}, {CapDelete, CapView}, {CapPurge, CapDelete}, {CapManage, CapView}, {CapTransfer, CapView},
	{CapSharePeople, CapView}, {CapShareLinks, CapView}, {CapShareDrop, CapView},
}

// withRequired drops what lacks what it requires.
func withRequired(c Cap) Cap {
	for _, r := range capRequires {
		if !c.Has(r.needs) {
			c &^= r.c
		}
	}
	return c
}

// Has reports whether all of want are present.
func (c Cap) Has(want Cap) bool { return c&want == want }

// Names lists the permissions (for API clients).
func (c Cap) Names() []string {
	out := []string{}
	for _, x := range capNames {
		if c.Has(x.c) {
			out = append(out, x.n)
		}
	}
	return out
}

func capsFromNames(names []string) Cap {
	var c Cap
	for _, n := range names {
		for _, x := range capNames {
			if x.n == n {
				c |= x.c
			}
		}
	}
	return c
}

// InstCap is a set of instance permissions. They never give access to documents.
type InstCap uint16

// Instance permissions.
const (
	InstAdministrator InstCap = 1 << iota // only the Administrator role, see requireAdministrator
	InstUsers
	InstTeams
	InstTeamsCreate
	InstRoles
	InstSpacesCreate
	InstSpacesRecover
	InstTags
	InstBackups
	InstSettings
	InstAudit
	InstPlugins
)

var instNames = []struct {
	c InstCap
	n string
}{{InstAdministrator, "administrator"}, {InstUsers, "users.manage"}, {InstTeams, "teams.manage"}, {InstTeamsCreate, "teams.create"}, {InstRoles, "roles.manage"},
	{InstSpacesCreate, "spaces.create"}, {InstSpacesRecover, "spaces.recover"}, {InstTags, "tags.manage"},
	{InstBackups, "backups.manage"}, {InstSettings, "settings.manage"}, {InstAudit, "audit.view"}, {InstPlugins, "plugins.manage"}}

func instFromNames(names []string) InstCap {
	var c InstCap
	for _, n := range names {
		for _, x := range instNames {
			if x.n == n {
				c |= x.c
			}
		}
	}
	return c
}

// Names lists the instance permissions.
func (c InstCap) Names() []string {
	out := []string{}
	for _, x := range instNames {
		if c&x.c == x.c {
			out = append(out, x.n)
		}
	}
	return out
}

// Can reports an instance permission. Background jobs may do everything.
func (p *Principal) Can(want InstCap) bool {
	return p != nil && (p.Via == "system" || p.Inst&want == want)
}

// requireAddOrWrite lets an upload start: a new file needs add, a new version
// of an existing one write, and which it is only shows under the folder lock.
func (s *Service) requireAddOrWrite(ctx context.Context, q db.Querier, p *Principal, spaceID string) error {
	got, err := s.spaceCaps(ctx, q, p, spaceID)
	if err != nil {
		return err
	}
	if !got.Has(CapView) {
		return errf(ErrNotFound, "space not found")
	}
	if !got.Has(CapAdd) && !got.Has(CapWrite) {
		return errf(ErrForbidden, "insufficient permission on space")
	}
	return nil
}

// requireAdministrator: administrators are named only by administrators, with
// a login: not through an API key, and not through roles.manage or users.manage.
func (s *Service) requireAdministrator(ctx context.Context, q db.Querier, p *Principal) error {
	if p != nil && p.Via == "system" {
		return nil
	}
	if err := requireSession(p); err != nil {
		return err
	}
	var admin bool
	if err := q.QueryRow(ctx, `SELECT is_administrator($1::uuid)`, p.UserID).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		return errf(ErrForbidden, "only an administrator can do this")
	}
	return nil
}

// requireHoldsInst: instance permissions can only be passed on by who holds them.
func requireHoldsInst(p *Principal, perms []string) error {
	for _, x := range perms {
		if !p.Can(instFromNames([]string{x})) {
			return errf(ErrForbidden, "you do not have the permission %q", x)
		}
	}
	return nil
}

func requireInst(p *Principal, want InstCap) error {
	if p == nil {
		return ErrUnauthorized
	}
	if !p.Can(want) {
		return errf(ErrForbidden, "not allowed")
	}
	return nil
}

// effectiveCaps applies a key's limit and what permissions require.
func effectiveCaps(p *Principal, spaceID string, c Cap) Cap {
	if p.Via == "system" {
		return capAll
	}
	if l := p.Limit; l != nil {
		if !l.AllSpaces && !slices.Contains(l.Spaces, spaceID) {
			return 0
		}
		c &= l.Caps
	}
	return withRequired(c)
}

// roleLabel names a permission set for display: a built-in role if it matches.
func roleLabel(c Cap) string {
	switch c {
	case 0:
		return ""
	case capAll:
		return "owner"
	case CapView:
		return "restricted_viewer"
	case capRead:
		return "viewer"
	case capRead | CapWrite | CapAdd | CapTag | CapDropIn:
		return "editor"
	case capAll &^ CapTransfer:
		return "manager"
	}
	return "custom"
}

// spaceCaps returns the caller's permissions on a space.
func (s *Service) spaceCaps(ctx context.Context, q db.Querier, p *Principal, spaceID string) (Cap, error) {
	if p == nil {
		return 0, ErrUnauthorized
	}
	if !looksLikeUUID(spaceID) {
		return 0, errf(ErrNotFound, "space not found")
	}
	if p.Via == "plugin" {
		return s.pluginCaps(ctx, q, p, spaceID)
	}
	var names []string
	err := q.QueryRow(ctx, `SELECT space_permissions(id, $2::uuid) FROM spaces WHERE id=$1`, spaceID, p.userRef()).Scan(&names)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errf(ErrNotFound, "space not found")
	}
	if err != nil {
		return 0, err
	}
	return effectiveCaps(p, spaceID, capsFromNames(names)), nil
}

// heldCaps is what the caller holds on a space before the space's settings
// take anything away: the limit for what they may pass on.
func (s *Service) heldCaps(ctx context.Context, q db.Querier, p *Principal, spaceID string) (Cap, error) {
	var names []string
	if err := q.QueryRow(ctx, `SELECT space_permissions_held($1::uuid, $2::uuid)`, spaceID, p.userRef()).Scan(&names); err != nil {
		return 0, err
	}
	return effectiveCaps(p, spaceID, capsFromNames(names)), nil
}

// docCaps returns the caller's permissions on a document: those of its space
// plus grants on the document itself.
func (s *Service) docCaps(ctx context.Context, q db.Querier, p *Principal, docID, spaceID string) (Cap, error) {
	if p == nil {
		return 0, ErrUnauthorized
	}
	if p.Via == "plugin" {
		return s.pluginCaps(ctx, q, p, spaceID)
	}
	var names []string
	if err := q.QueryRow(ctx, `SELECT document_permissions($1::uuid, $2::uuid)`, docID, p.userRef()).Scan(&names); err != nil {
		return 0, err
	}
	return effectiveCaps(p, spaceID, capsFromNames(names)), nil
}

// changeCaps is what the caller may do with one version of another document
// that is a change to them: their rights on that document, plus view and
// download wherever its author published it to a space they hold them in.
func (s *Service) changeCaps(ctx context.Context, q db.Querier, p *Principal, docID, spaceID string, version int) (Cap, error) {
	c, err := s.docCaps(ctx, q, p, docID, spaceID)
	if err != nil {
		return 0, err
	}
	rows, err := q.Query(ctx, `SELECT space_id::text FROM version_publications WHERE document_id=$1 AND version=$2`, docID, version)
	if err != nil {
		return 0, err
	}
	spaces, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, sid := range spaces {
		sc, err := s.spaceCaps(ctx, q, p, sid)
		if err != nil {
			return 0, err
		}
		c |= sc & (CapView | CapDownload)
	}
	return withRequired(c), nil
}

// pluginCaps: a plugin has what it declares, within the space's write policy
// for plugins and only in spaces it applies to. It needs no user.
func (s *Service) pluginCaps(ctx context.Context, q db.Querier, p *Principal, spaceID string) (Cap, error) {
	var names []string
	var applies bool
	err := q.QueryRow(ctx, `SELECT ARRAY(SELECT n FROM unnest($3::text[]) n WHERE write_policy_allows(s.plugin_write_policy, n)), plugin_applies(s.id, $2)
		FROM spaces s WHERE s.id = $1`, spaceID, p.Plugin, (CapView|CapDownload|p.PluginCaps).Names()).Scan(&names, &applies)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errf(ErrNotFound, "space not found")
	}
	if err != nil || !applies {
		return 0, err
	}
	return capsFromNames(names), nil
}

// sharingOn refuses what the space's settings switch off: which kinds of link,
// and whether single files can be shared with people.
func (s *Service) sharingOn(ctx context.Context, q db.Querier, spaceID, what string) error {
	var on bool
	err := q.QueryRow(ctx, `SELECT CASE $2 WHEN 'login' THEN allow_login_links WHEN 'public' THEN allow_public_links
		WHEN 'file' THEN allow_file_shares ELSE false END FROM spaces WHERE id = $1`, spaceID, what).Scan(&on)
	if err != nil {
		return err
	}
	if !on {
		return errf(ErrForbidden, "this kind of sharing is switched off for this space")
	}
	return nil
}

// requireFileSharing checks that the caller may share a document with people.
func (s *Service) requireFileSharing(ctx context.Context, q db.Querier, p *Principal, docID, spaceID string) error {
	if err := s.requireDocCap(ctx, q, p, docID, spaceID, CapSharePeople); err != nil {
		return err
	}
	return s.sharingOn(ctx, q, spaceID, "file")
}

// holdsDocWrite: p holds write on the document before the space's write policy
// takes anything away. Only an office session uses it, to keep the saves of a
// session that was open when the policy changed (see SaveOffice).
func (s *Service) holdsDocWrite(ctx context.Context, q db.Querier, p *Principal, docID, spaceID string) (bool, error) {
	if p == nil || p.Via == "plugin" {
		return false, nil
	}
	var names []string
	err := q.QueryRow(ctx, `SELECT space_permissions_held($1::uuid, $3::uuid) || ARRAY(
		SELECT e.permission FROM grant_effective e JOIN documents d ON d.id = e.document_id JOIN spaces s ON s.id = d.space_id
		WHERE e.document_id = $2::uuid AND s.allow_file_shares -- as in document_permissions()
		  AND (e.user_id = $3::uuid OR e.team_id IN (SELECT team_id FROM team_members WHERE user_id = $3::uuid)))`,
		spaceID, docID, p.userRef()).Scan(&names)
	if err != nil {
		return false, err
	}
	return effectiveCaps(p, spaceID, capsFromNames(names)).Has(CapWrite), nil
}

// requireReadable refuses content that a processing plugin holds or blocked.
// It applies to every principal, also the system one that serves share links.
func (s *Service) requireReadable(ctx context.Context, q db.Querier, sha blob.SHA256, spaceID string) error {
	var access string
	if err := q.QueryRow(ctx, `SELECT blob_access($1, nullif($2, '')::uuid)`, sha[:], spaceID).Scan(&access); err != nil {
		return err
	}
	switch access {
	case "held":
		return errf(ErrHeld, "this file is still being checked")
	case "blocked":
		return errf(ErrBlocked, "this file is blocked")
	}
	return nil
}

// requireCap checks permissions on a space. Spaces the caller cannot view
// are reported as not found (no existence leak).
func (s *Service) requireCap(ctx context.Context, q db.Querier, p *Principal, spaceID string, want Cap) error {
	got, err := s.spaceCaps(ctx, q, p, spaceID)
	if err != nil {
		return err
	}
	if !got.Has(CapView) {
		return errf(ErrNotFound, "space not found")
	}
	if !got.Has(want) {
		return errf(ErrForbidden, "insufficient permission on space")
	}
	return nil
}

// requireDocCap is requireCap for one document; grants on it count.
func (s *Service) requireDocCap(ctx context.Context, q db.Querier, p *Principal, docID, spaceID string, want Cap) error {
	got, err := s.docCaps(ctx, q, p, docID, spaceID)
	if err != nil {
		return err
	}
	if !got.Has(CapView) {
		return errf(ErrNotFound, "document not found")
	}
	if !got.Has(want) {
		return errf(ErrForbidden, "insufficient permission on document")
	}
	return nil
}
