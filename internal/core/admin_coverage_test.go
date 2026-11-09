package core_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/tildoc/tildoc/internal/core"
)

func TestDocumentGrantRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	allowSharing(t, f, f.home.ID)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "a")
	id := doc.File.DocumentID
	_, err := f.svc.SetDocumentGrant(f.ctx, f.alice, id, "bob", "", "", "delete")
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.SetDocumentGrant(f.ctx, f.alice, id, "bob", "", "", "no-such")
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.SetDocumentGrant(f.ctx, f.bob, id, "bob", "", "", "view")
	wantKind(t, err, core.ErrNotFound)
	g := ck(f.svc.SetDocumentGrant(f.ctx, f.alice, id, "bob", "", "", "view"))
	if !g.Created {
		t.Fatalf("%+v", g)
	}
	// a share of one file gives nothing else
	_, err = f.svc.ListDocumentGrants(f.ctx, f.bob, id)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.SetDocumentGrant(f.ctx, f.bob, id, "admin", "", "", "view")
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.FolderByPath(f.ctx, f.bob, f.home.ID, nil)
	wantKind(t, err, core.ErrNotFound)

	if got := ck(f.svc.ListDocumentGrants(f.ctx, f.alice, id)); len(got) != 1 || got[0].ID != g.ID {
		t.Fatalf("%+v", got)
	}
	again := ck(f.svc.SetDocumentGrant(f.ctx, f.alice, id, "bob", "", "", "view", "download"))
	if again.ID != g.ID || again.Created {
		t.Fatalf("replace made a new row: %+v", again)
	}
	other := f.put(t, f.alice, f.home.ID, "/b.txt", "b")
	wantKind(t, f.svc.DeleteDocumentGrant(f.ctx, f.alice, other.File.DocumentID, g.ID), core.ErrNotFound)
	wantKind(t, f.svc.DeleteDocumentGrant(f.ctx, f.alice, id, "not-a-uuid"), core.ErrNotFound)
	wantKind(t, f.svc.DeleteDocumentGrant(f.ctx, f.bob, id, g.ID), core.ErrForbidden)
	noErr(t, f.svc.DeleteDocumentGrant(f.ctx, f.alice, id, g.ID))
	_, err = f.svc.GetDocument(f.ctx, f.bob, id)
	wantKind(t, err, core.ErrNotFound)
}

func TestGrantBelongsToItsSpace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	g := ck(f.svc.SetGrant(f.ctx, f.bob, f.bhome.ID, "alice", "", "viewer"))
	wantKind(t, f.svc.DeleteGrant(f.ctx, f.alice, f.home.ID, g.ID), core.ErrNotFound)
	wantKind(t, f.svc.DeleteGrant(f.ctx, f.alice, f.bhome.ID, g.ID), core.ErrForbidden)
	wantKind(t, f.svc.DeleteGrant(f.ctx, f.alice, f.home.ID, "not-a-uuid"), core.ErrNotFound)
	if len(ck(f.svc.ListGrants(f.ctx, f.bob, f.bhome.ID))) != 1 {
		t.Fatal("the grant is gone")
	}
	_, err := f.svc.ListGrants(f.ctx, f.bob, f.home.ID)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.ListGrants(f.ctx, nil, f.bhome.ID)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestInstanceGrants(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	_, err := f.svc.ListInstanceGrants(f.ctx, f.alice)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.SetInstanceGrant(f.ctx, f.alice, "alice", "", "administrator")
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.SetInstanceGrant(f.ctx, admin, "alice", "", "")
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.SetInstanceGrant(f.ctx, admin, "alice", "", "", "view")
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.SetInstanceGrant(f.ctx, admin, "alice", "", "viewer")
	if core.KindOf(err) == nil {
		t.Fatalf("a space role as instance role: %v", err)
	}

	g := ck(f.svc.SetInstanceGrant(f.ctx, admin, "alice", "", "", "tags.manage"))
	if a := session(t, f.svc, "alice", "alicepass"); !a.Can(core.InstTags) || a.Can(core.InstUsers) {
		t.Fatalf("%v", a.Inst.Names())
	}
	found := false
	for _, x := range ck(f.svc.ListInstanceGrants(f.ctx, admin)) {
		found = found || x.ID == g.ID
	}
	if !found {
		t.Fatal("grant not listed")
	}
	wantKind(t, f.svc.DeleteInstanceGrant(f.ctx, f.alice, g.ID), core.ErrForbidden)
	wantKind(t, f.svc.DeleteInstanceGrant(f.ctx, admin, "not-a-uuid"), core.ErrNotFound)
	wantKind(t, f.svc.DeleteInstanceGrant(f.ctx, admin, noSuchID), core.ErrNotFound)
	noErr(t, f.svc.DeleteInstanceGrant(f.ctx, admin, g.ID))
	if a := session(t, f.svc, "alice", "alicepass"); a.Can(core.InstTags) {
		t.Fatal("still held")
	}
	// the last administrator stays
	_, err = f.svc.SetInstanceGrant(f.ctx, admin, "admin", "", "", "tags.manage")
	if core.KindOf(err) == nil {
		t.Fatalf("last administrator demoted: %v", err)
	}
	for _, x := range ck(f.svc.ListInstanceGrants(f.ctx, admin)) {
		if x.Role == "administrator" {
			if err := f.svc.DeleteInstanceGrant(f.ctx, admin, x.ID); core.KindOf(err) == nil {
				t.Fatalf("last administrator removed: %v", err)
			}
		}
	}
	if s := session(t, f.svc, "admin", "supersecret"); !s.Can(core.InstRoles) {
		t.Fatal("no administrator left")
	}
}

func TestRoleRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	_, err := f.svc.CreateRole(f.ctx, f.alice, "x", "space", []string{"view"})
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.CreateRole(f.ctx, admin, "", "space", []string{"view"})
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateRole(f.ctx, admin, strings.Repeat("x", 61), "space", nil)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateRole(f.ctx, admin, "x", "global", nil)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateRole(f.ctx, admin, "x", "space", []string{"users.manage"})
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateRole(f.ctx, admin, "x", "instance", []string{"view"})
	wantKind(t, err, core.ErrInvalid)

	r := ck(f.svc.CreateRole(f.ctx, admin, "Prüfer", "space", []string{"view"}))
	dup := ck(f.svc.CreateRole(f.ctx, admin, "Prüfer 2", "space", []string{"view"}))
	if r.Slug == dup.Slug {
		t.Fatalf("slug clash: %q", r.Slug)
	}
	taken := "Prüfer"
	_, err = f.svc.UpdateRole(f.ctx, admin, dup.ID, &taken, nil)
	wantKind(t, err, core.ErrConflict)
	_, err = f.svc.UpdateRole(f.ctx, admin, "not-a-uuid", nil, nil)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.UpdateRole(f.ctx, admin, noSuchID, nil, nil)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.UpdateRole(f.ctx, admin, r.ID, nil, []string{"users.manage"})
	wantKind(t, err, core.ErrInvalid)

	roles := ck(f.svc.ListRoles(f.ctx, admin))
	byslug := map[string]core.Role{}
	for _, x := range roles {
		byslug[x.Slug] = x
	}
	adm := byslug["administrator"]
	_, err = f.svc.UpdateRole(f.ctx, admin, adm.ID, nil, []string{})
	wantKind(t, err, core.ErrInvalid)
	nn := "Boss"
	_, err = f.svc.UpdateRole(f.ctx, admin, byslug["viewer"].ID, &nn, nil)
	wantKind(t, err, core.ErrInvalid)
	wantKind(t, f.svc.DeleteRole(f.ctx, admin, byslug["viewer"].ID), core.ErrInvalid)
	wantKind(t, f.svc.DeleteRole(f.ctx, f.alice, r.ID), core.ErrForbidden)
	wantKind(t, f.svc.DeleteRole(f.ctx, admin, "not-a-uuid"), core.ErrNotFound)

	// a role in use stays; its grants would lose their meaning
	ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", r.Slug))
	wantKind(t, f.svc.DeleteRole(f.ctx, admin, r.ID), core.ErrConflict)
	noErr(t, f.svc.DeleteRole(f.ctx, admin, dup.ID))
}

func TestSessionsEnd(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	tok, _ := ck2(f.svc.CreateSession(f.ctx, f.alice))
	if p := ck(f.svc.SessionPrincipal(f.ctx, tok)); p.UserID != f.alice.UserID || p.Via != "session" {
		t.Fatalf("%+v", p)
	}
	noErr(t, f.svc.DeleteSession(f.ctx, tok))
	_, err := f.svc.SessionPrincipal(f.ctx, tok)
	wantKind(t, err, core.ErrUnauthorized)
	_, err = f.svc.SessionPrincipal(f.ctx, "garbage")
	wantKind(t, err, core.ErrUnauthorized)

	tok, _ = ck2(f.svc.CreateSession(f.ctx, f.alice))
	exec(t, f, `UPDATE sessions SET expires_at = now() - interval '1 second' WHERE user_id = $1`, f.alice.UserID)
	_, err = f.svc.SessionPrincipal(f.ctx, tok)
	wantKind(t, err, core.ErrUnauthorized)
	noErr(t, f.svc.PruneSessions(f.ctx))
	if n := f.count(t, `SELECT count(*) FROM sessions WHERE expires_at < now()`); n != 0 {
		t.Fatalf("%d expired sessions left", n)
	}

	tok, _ = ck2(f.svc.CreateSession(f.ctx, f.alice))
	off := true
	ck(f.svc.UpdateUser(f.ctx, admin, f.alice.UserID, core.UserUpdate{Disabled: &off}))
	_, err = f.svc.SessionPrincipal(f.ctx, tok)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestUserUpdateRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	yes, no := true, false
	name := "New Name"
	_, err := f.svc.UpdateUser(f.ctx, f.alice, f.bob.UserID, core.UserUpdate{DisplayName: &name})
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.UpdateUser(f.ctx, f.alice, f.alice.UserID, core.UserUpdate{IsAdmin: &yes})
	wantKind(t, err, core.ErrForbidden)
	pw := "another-password"
	_, err = f.svc.UpdateUser(f.ctx, f.alice, f.alice.UserID, core.UserUpdate{Password: &pw})
	wantKind(t, err, core.ErrForbidden)
	u := ck(f.svc.UpdateUser(f.ctx, f.alice, f.alice.UserID, core.UserUpdate{DisplayName: &name}))
	if u.DisplayName != name || u.IsAdmin {
		t.Fatalf("%+v", u)
	}
	short := "short"
	_, err = f.svc.UpdateUser(f.ctx, admin, f.alice.UserID, core.UserUpdate{Password: &short})
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.UpdateUser(f.ctx, admin, admin.UserID, core.UserUpdate{IsAdmin: &no})
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.UpdateUser(f.ctx, admin, admin.UserID, core.UserUpdate{Disabled: &yes})
	wantKind(t, err, core.ErrInvalid)
	wantKind(t, f.svc.DeleteUser(f.ctx, admin, admin.UserID), core.ErrInvalid)
	_, err = f.svc.GetUser(f.ctx, noSuchID)
	wantKind(t, err, core.ErrNotFound)
	if got := ck(f.svc.GetUser(f.ctx, f.alice.UserID)); got.Username != "alice" {
		t.Fatalf("%+v", got)
	}
}

func TestCreateUserRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	_, err := f.svc.CreateUser(f.ctx, f.alice, "x1", "password1", "", false)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.CreateUser(f.ctx, nil, "x1", "password1", "", false)
	wantKind(t, err, core.ErrUnauthorized)
	_, err = f.svc.CreateUser(f.ctx, admin, "x", "password1", "", false)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateUser(f.ctx, admin, "x1", "short", "", false)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateUser(f.ctx, admin, "x1", strings.Repeat("p", 1025), "", false)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.CreateUser(f.ctx, admin, "ALICE", "password1", "", false)
	wantKind(t, err, core.ErrConflict)
	// user names that cannot be slugs get a space all the same
	for _, name := range []string{"api", "dav", "x.y", "a_b"} {
		ck(f.svc.CreateUser(f.ctx, admin, name, "password1", "", false))
		p := session(t, f.svc, name, "password1")
		sp := ck(f.svc.ListSpaces(f.ctx, p))
		if len(sp) != 1 || core.ValidateSlug(sp[0].Slug) != nil {
			t.Errorf("%s: %+v", name, sp)
		}
	}
}

func TestTeamRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	team := ck(f.svc.CreateTeam(f.ctx, admin, "Team A"))
	other := ck(f.svc.CreateTeam(f.ctx, admin, "Team B"))
	_, err := f.svc.GetTeam(f.ctx, f.alice, team.ID)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.ListMembers(f.ctx, f.alice, team.ID)
	wantKind(t, err, core.ErrNotFound)
	wantKind(t, f.svc.RenameTeam(f.ctx, f.alice, team.ID, "Mine"), core.ErrNotFound)
	noErr(t, f.svc.SetMember(f.ctx, admin, team.ID, f.alice.UserID, "member"))
	if g := ck(f.svc.GetTeam(f.ctx, f.alice, team.ID)); g.Name != "Team A" || g.Role != "member" {
		t.Fatalf("%+v", g)
	}
	wantKind(t, f.svc.RenameTeam(f.ctx, f.alice, team.ID, "Mine"), core.ErrForbidden)
	wantKind(t, f.svc.RenameTeam(f.ctx, admin, team.ID, "  "), core.ErrInvalid)
	wantKind(t, f.svc.RenameTeam(f.ctx, admin, team.ID, strings.Repeat("x", 101)), core.ErrInvalid)
	wantKind(t, f.svc.RenameTeam(f.ctx, admin, team.ID, other.Name), core.ErrConflict)
	noErr(t, f.svc.RenameTeam(f.ctx, admin, team.ID, "Renamed"))
	if got := ck(f.svc.ListMembers(f.ctx, f.alice, team.ID)); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestTagAdministration(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	a := ck(f.svc.CreateTag(f.ctx, f.alice, "One", ""))
	ck(f.svc.CreateTag(f.ctx, f.alice, "Two", ""))
	name, bad, good := "Three", "red", "#1F4E79"
	dup := "Two"
	_, err := f.svc.UpdateTag(f.ctx, f.alice, a.ID, &name, nil)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.UpdateTag(f.ctx, admin, a.ID, &dup, nil)
	wantKind(t, err, core.ErrConflict)
	_, err = f.svc.UpdateTag(f.ctx, admin, a.ID, nil, &bad)
	wantKind(t, err, core.ErrInvalid)
	blank := "   "
	_, err = f.svc.UpdateTag(f.ctx, admin, a.ID, &blank, nil)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.UpdateTag(f.ctx, admin, noSuchID, &name, nil)
	wantKind(t, err, core.ErrNotFound)
	got := ck(f.svc.UpdateTag(f.ctx, admin, a.ID, &name, &good))
	if got.Name != name || got.Color != "#1f4e79" {
		t.Fatalf("%+v", got)
	}
}

func TestUpdateSpaceRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "viewer"))
	name, slug := "New", "new-slug"
	_, err := f.svc.UpdateSpace(f.ctx, f.bob, f.home.ID, &name, nil)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.UpdateSpace(f.ctx, nil, f.home.ID, &name, nil)
	wantKind(t, err, core.ErrUnauthorized)
	blank := "  "
	_, err = f.svc.UpdateSpace(f.ctx, f.alice, f.home.ID, &blank, nil)
	wantKind(t, err, core.ErrInvalid)
	for _, bad := range []string{"api", "dav", "a", "A B"} {
		x := bad
		_, err = f.svc.UpdateSpace(f.ctx, f.alice, f.home.ID, nil, &x)
		wantKind(t, err, core.ErrInvalid)
	}
	taken := "bob"
	_, err = f.svc.UpdateSpace(f.ctx, f.alice, f.home.ID, nil, &taken)
	wantKind(t, err, core.ErrConflict)
	sp := ck(f.svc.UpdateSpace(f.ctx, f.alice, f.home.ID, &name, &slug))
	if sp.Name != name || sp.Slug != slug {
		t.Fatalf("%+v", sp)
	}
}

func TestSettingsNeedThePermission(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	on := true
	_, err := f.svc.UpdateSettings(f.ctx, f.alice, core.SettingsUpdate{PublicLinks: &on})
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.GetSettings(f.ctx, f.alice)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.GetSettings(f.ctx, nil)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestSSHKeysAreOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	spub, _ := ssh.NewPublicKey(pub)
	authorized := string(ssh.MarshalAuthorizedKey(spub))
	_, err := f.svc.AddSSHKey(f.ctx, f.alice, "not a key", "x")
	wantKind(t, err, core.ErrInvalid)
	k := ck(f.svc.AddSSHKey(f.ctx, f.alice, authorized, "laptop"))
	_, err = f.svc.AddSSHKey(f.ctx, f.bob, authorized, "copy")
	wantKind(t, err, core.ErrConflict)
	if got := ck(f.svc.ListSSHKeys(f.ctx, f.alice)); len(got) != 1 || got[0].ID != k.ID {
		t.Fatalf("%+v", got)
	}
	if got := ck(f.svc.ListSSHKeys(f.ctx, f.bob)); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	wantKind(t, f.svc.DeleteSSHKey(f.ctx, f.bob, k.ID), core.ErrNotFound)
	noErr(t, f.svc.DeleteSSHKey(f.ctx, f.alice, k.ID))
	wantKind(t, f.svc.DeleteSSHKey(f.ctx, f.alice, k.ID), core.ErrNotFound)
}

func TestAccessKeyAuthentication(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	past := time.Now().Add(-time.Minute)
	_, _, err := f.svc.CreateAccessKey(f.ctx, f.alice, "k", "", false, &past)
	wantKind(t, err, core.ErrInvalid)
	_, _, err = f.svc.CreateAccessKey(f.ctx, f.bob, "k", f.home.ID, false, nil)
	wantKind(t, err, core.ErrNotFound)
	_, _, err = f.svc.CreateAccessKey(f.ctx, &core.Principal{UserID: f.alice.UserID, Via: "accesskey"}, "k", "", false, nil)
	wantKind(t, err, core.ErrForbidden)

	k, secret := ck2(f.svc.CreateAccessKey(f.ctx, f.alice, "k", f.home.ID, true, nil))
	if n := f.count(t, `SELECT count(*) FROM access_keys WHERE position($1::bytea in secret_enc) > 0`, []byte(secret)); n != 0 {
		t.Fatal("secret stored in the clear")
	}
	for _, login := range []string{"alice", k.ID} {
		p := ck(f.svc.AuthenticateAppPassword(f.ctx, login, secret))
		if p.UserID != f.alice.UserID || p.Limit == nil || p.Limit.Caps.Has(core.CapWrite) || len(p.Limit.Spaces) != 1 || p.Limit.Spaces[0] != f.home.ID || p.Via != "accesskey" {
			t.Fatalf("%s: %+v", login, p)
		}
	}
	for name, tc := range map[string][2]string{
		"wrong secret": {"alice", "wrong"},
		"empty secret": {"alice", ""},
		"other user":   {"bob", secret},
		"unknown user": {"nobody", secret},
		"unknown key":  {"DKAAAAAAAAAAAAAAAAAA", secret},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.svc.AuthenticateAppPassword(f.ctx, tc[0], tc[1])
			wantKind(t, err, core.ErrUnauthorized)
		})
	}
	exec(t, f, `UPDATE access_keys SET expires_at = now() - interval '1 second' WHERE id = $1`, k.ID)
	_, err = f.svc.AuthenticateAppPassword(f.ctx, k.ID, secret)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestNonUUIDIDsAreRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, _, err := f.svc.CreateAPIKey(f.ctx, f.alice, "k", []string{"view"}, []string{"not-a-uuid"}, nil)
	wantKind(t, err, core.ErrNotFound)
	wantKind(t, f.svc.DeleteSSHKey(f.ctx, f.alice, "not-a-uuid"), core.ErrNotFound)
	_, err = f.svc.GetUser(f.ctx, "not-a-uuid")
	wantKind(t, err, core.ErrNotFound)
}

func TestRolesManageCannotReachAdministrator(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	ck(f.svc.SetInstanceGrant(f.ctx, admin, "alice", "", "", "roles.manage"))
	a := session(t, f.svc, "alice", "alicepass")
	_, err := f.svc.SetInstanceGrant(f.ctx, a, "alice", "", "administrator")
	wantKind(t, err, core.ErrForbidden)
}

func TestImportBundleRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var buf bytes.Buffer
	if _, err := f.svc.ImportBundle(f.ctx, f.alice, &buf, nil, core.ImportOptions{}, nil); core.KindOf(err) != core.ErrInvalid {
		t.Fatalf("empty archive: %v", err)
	}
	_, err := f.svc.ImportBundle(f.ctx, &core.Principal{UserID: f.alice.UserID, Via: "accesskey"}, &buf, nil, core.ImportOptions{}, nil)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.ImportBundle(f.ctx, nil, &buf, nil, core.ImportOptions{}, nil)
	wantKind(t, err, core.ErrUnauthorized)
}

// A space bundle carries no rights: the imported copy is the importer's alone.
func TestImportedCopyBelongsToTheImporter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put(t, f.alice, f.home.ID, "/a.txt", "a")
	var out bytes.Buffer
	noErr(t, f.svc.ExportBundle(f.ctx, f.alice, core.ExportScope{Kind: "space", ID: f.home.ID}, &out, nil))
	imported := ck(f.svc.ImportBundle(f.ctx, f.bob, bytes.NewReader(out.Bytes()), nil, core.ImportOptions{NewSpaceName: "Copy", NewSpaceSlug: "copy-of-a"}, nil))
	if imported.SpaceID == f.home.ID || imported.Documents != 1 {
		t.Fatalf("%+v", imported)
	}
	if n := f.count(t, `SELECT count(*) FROM grants WHERE space_id = $1 AND user_id = $2`, imported.SpaceID, f.alice.UserID); n != 0 {
		t.Fatal("the original owner keeps access through the bundle")
	}
	_, err := f.svc.GetSpace(f.ctx, f.alice, imported.SpaceID)
	wantKind(t, err, core.ErrNotFound)
}

// Administrators are named by administrators, and nobody passes on what they don't have.
func TestAdministratorsAreNamedByAdministrators(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	ck(f.svc.SetInstanceGrant(f.ctx, admin, "alice", "", "", "roles.manage", "users.manage"))
	a := session(t, f.svc, "alice", "alicepass")

	_, err := f.svc.CreateUser(f.ctx, a, "newadmin", "newadminpass", "", true)
	wantKind(t, err, core.ErrForbidden)
	yes := true
	_, err = f.svc.UpdateUser(f.ctx, a, f.alice.UserID, core.UserUpdate{IsAdmin: &yes})
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.SetInstanceGrant(f.ctx, a, "bob", "", "", "backups.manage") // not held
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.CreateRole(f.ctx, a, "Backdoor", "instance", []string{"backups.manage"})
	wantKind(t, err, core.ErrForbidden)

	// an administrator can, but only with a login
	ck(f.svc.CreateUser(f.ctx, admin, "second", "secondpass1", "", true))
	key := &core.Principal{UserID: admin.UserID, Username: admin.Username, Via: "apikey", Inst: admin.Inst, Limit: &core.KeyLimit{Caps: core.CapView, AllSpaces: true}}
	_, err = f.svc.CreateUser(f.ctx, key, "third", "thirdpass1", "", true)
	wantKind(t, err, core.ErrForbidden)
	ck(f.svc.CreateUser(f.ctx, a, "plain", "plainpass1", "", false)) // normal accounts stay possible
}
