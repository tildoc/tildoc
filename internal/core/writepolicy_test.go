package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/tildoc/tildoc/internal/core"
)

func TestWritePolicies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	docID, linkID := doc.File.DocumentID, doc.File.LinkID
	root := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, nil))
	tag := ck(f.svc.CreateTag(f.ctx, f.alice, "Beleg", ""))
	set := func(policy string) {
		t.Helper()
		ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: policy}))
	}
	put := func(name, content string) error {
		_, err := f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{name}, strings.NewReader(content), core.PutOptions{})
		return err
	}
	// what exists can't change, whatever the policy but open
	fixed := func() {
		t.Helper()
		wantKind(t, put("a.txt", "two"), core.ErrForbidden)
		_, err := f.svc.AddDocumentVersion(f.ctx, f.alice, docID, strings.NewReader("two"), "web")
		wantKind(t, err, core.ErrForbidden)
		_, err = f.svc.MoveLink(f.ctx, f.alice, linkID, root.ID, "b.txt", false)
		wantKind(t, err, core.ErrForbidden)
		wantKind(t, f.svc.DeleteLink(f.ctx, f.alice, linkID), core.ErrForbidden)
	}

	set(core.WriteAppendOnly)
	fixed()
	noErr(t, put("a.txt", "one")) // the same content again changes nothing
	noErr(t, put("new.txt", "new"))
	ck(f.svc.Mkdir(f.ctx, f.alice, root.ID, "sub"))
	noErr(t, f.svc.TagDocument(f.ctx, f.alice, docID, tag.ID))

	set(core.WriteReadOnly)
	fixed()
	wantKind(t, put("new2.txt", "x"), core.ErrForbidden)
	noErr(t, f.svc.UntagDocument(f.ctx, f.alice, docID, tag.ID)) // about the data, not the tags

	set(core.WriteFrozen)
	fixed()
	wantKind(t, put("new2.txt", "x"), core.ErrForbidden)
	wantKind(t, f.svc.TagDocument(f.ctx, f.alice, docID, tag.ID), core.ErrForbidden)
	_, err := f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteFrozen, AllowDropIn: true})
	wantKind(t, err, core.ErrForbidden)
	ck(f.svc.GetDocument(f.ctx, f.alice, docID)) // reading goes on

	// omitted: stays as it is, a partial update can't open a space
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteAppendOnly}))
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{AllowDropIn: true}))
	if p := spaceFor(t, f, f.alice, f.home.ID).Settings.WritePolicy; p != core.WriteAppendOnly {
		t.Fatalf("policy became %q", p)
	}
	_, err = f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: "nonsense"})
	wantKind(t, err, core.ErrInvalid)

	// the database refuses it too
	for _, q := range []string{
		`UPDATE entries SET name='x.txt' WHERE id=$1`,
		`DELETE FROM entries WHERE id=$1`,
	} {
		if _, err := f.svc.DB.Exec(f.ctx, q, linkID); err == nil {
			t.Fatalf("%s went through", q)
		}
	}
	if _, err := f.svc.DB.Exec(f.ctx, `DELETE FROM document_versions WHERE document_id=$1`, docID); err == nil {
		t.Fatal("deleted a version in an append-only space")
	}

	set(core.WriteOpen)
	noErr(t, put("a.txt", "two"))
	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, linkID))
}

func TestAddOnlyKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	_, token := ck2(f.svc.CreateAPIKey(f.ctx, f.alice, "x", []string{"view", "add"}, []string{f.home.ID}, nil))
	key := ck(f.svc.APIKeyPrincipal(f.ctx, token))
	put := func(name, content string) error {
		_, err := f.svc.PutFile(f.ctx, key, f.home.ID, []string{name}, strings.NewReader(content), core.PutOptions{})
		return err
	}
	noErr(t, put("b.txt", "new"))
	noErr(t, put("a.txt", "one"))
	wantKind(t, put("a.txt", "changed"), core.ErrForbidden)
}

func TestExternalReferences(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	put := func(ref, path, content string, opt core.PutOptions) (*core.PutResult, error) {
		segs := ck(core.SplitPath(path))
		return f.svc.PutExternal(f.ctx, f.alice, f.home.ID, "billing", ref, segs, strings.NewReader(content), opt)
	}
	first := ck(put("42", "/Invoices/42.pdf", "one", core.PutOptions{}))
	if !first.NewDocument {
		t.Fatalf("%+v", first)
	}
	again := ck(put("42", "/elsewhere.pdf", "one", core.PutOptions{}))
	if again.NewVersion || again.NewDocument || again.File.DocumentID != first.File.DocumentID {
		t.Fatalf("retry changed something: %+v", again)
	}
	second := ck(put("42", "", "two", core.PutOptions{}))
	if !second.NewVersion || second.File.Path != first.File.Path {
		t.Fatalf("%+v", second)
	}
	e := ck(f.svc.GetExternal(f.ctx, f.alice, f.home.ID, "billing", "42"))
	if e.DocumentID != first.File.DocumentID {
		t.Fatalf("%+v", e)
	}
	// conditions
	_, err := put("43", "/43.pdf", "x", core.PutOptions{SHA256: strings.Repeat("0", 64)})
	wantKind(t, err, core.ErrChecksum)
	_, err = put("42", "", "three", core.PutOptions{IfMatch: `"00000000000000000000000000000000"`})
	wantKind(t, err, core.ErrPrecondition)
	ck(put("42", "", "three", core.PutOptions{IfMatch: second.File.ETag()}))
	_, err = put("44", first.File.Path, "x", core.PutOptions{CreateOnly: true})
	wantKind(t, err, core.ErrPrecondition)
	// invalid names, other people
	_, err = f.svc.GetExternal(f.ctx, f.alice, f.home.ID, "Bad Source", "1")
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.GetExternal(f.ctx, f.bob, f.home.ID, "billing", "42")
	wantKind(t, err, core.ErrNotFound)
	// pages
	for _, r := range []string{"a", "b", "c"} {
		ck(put(r, "/"+r+".pdf", r, core.PutOptions{}))
	}
	seen := 0
	cursor := ""
	for {
		items, next := ck2(f.svc.ListExternal(f.ctx, f.alice, f.home.ID, "billing", cursor, 2))
		seen += len(items)
		if next == "" {
			break
		}
		cursor = next
	}
	if seen != 4 {
		t.Fatalf("listed %d references", seen)
	}
	noErr(t, f.svc.DeleteExternal(f.ctx, f.alice, f.home.ID, "billing", "a"))
	_, err = f.svc.GetExternal(f.ctx, f.alice, f.home.ID, "billing", "a")
	wantKind(t, err, core.ErrNotFound)
	// append-only: a retry works, new content under the same reference doesn't
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteAppendOnly}))
	ck(put("b", "", "b", core.PutOptions{}))
	_, err = put("b", "", "changed", core.PutOptions{})
	wantKind(t, err, core.ErrForbidden)
}

// A key limited to one space must not be able to mint wider credentials.
func TestAPIKeyCannotMintCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, token := ck2(f.svc.CreateAPIKey(f.ctx, f.alice, "x", []string{"view"}, []string{f.home.ID}, nil))
	key := ck(f.svc.APIKeyPrincipal(f.ctx, token))
	_, _, err := f.svc.CreateAccessKey(f.ctx, key, "x", "", false, nil)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.AddSSHKey(f.ctx, key, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGJvb2dhbG9vZ2Fib29nYWxvb2dhYm9vZ2Fsb29nYWJvb2c x", "x")
	wantKind(t, err, core.ErrForbidden)
}

func TestAPIKeyRights(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	ck(f.svc.CreateUser(f.ctx, admin, "carol", "carolpass", "", false))
	carol := session(t, f.svc, "carol", "carolpass")
	keyOf := func(token string) *core.Principal { return ck(f.svc.APIKeyPrincipal(f.ctx, token)) }

	// not more than the user has
	_, _, err := f.svc.CreateAPIKey(f.ctx, carol, "x", []string{"users.manage"}, nil, nil)
	wantKind(t, err, core.ErrForbidden)

	// with the permission held and ticked the key does the job
	g := ck(f.svc.SetInstanceGrant(f.ctx, admin, "carol", "", "", "users.manage", "spaces.create"))
	carol = session(t, f.svc, "carol", "carolpass")
	k, token := ck2(f.svc.CreateAPIKey(f.ctx, carol, "x", []string{"users.manage"}, nil, nil))
	ck(f.svc.CreateUser(f.ctx, keyOf(token), "dave", "davepass1", "", false))

	// nothing else comes along: spaces.create is held but not ticked
	_, err = f.svc.CreateSpace(f.ctx, keyOf(token), "keyspace", "", "")
	wantKind(t, err, core.ErrForbidden)

	// the user loses it: so does the key, at once
	noErr(t, f.svc.DeleteInstanceGrant(f.ctx, admin, g.ID))
	_, err = f.svc.CreateUser(f.ctx, keyOf(token), "erin", "erinpass1", "", false)
	wantKind(t, err, core.ErrForbidden)

	// extending: a tick already there may stay, a new one must be held
	ck(f.svc.SetInstanceGrant(f.ctx, admin, "carol", "", "", "spaces.create"))
	carol = session(t, f.svc, "carol", "carolpass")
	ck(f.svc.UpdateAPIKeyPermissions(f.ctx, carol, k.ID, []string{"users.manage", "spaces.create", "view"}))
	ck(f.svc.CreateSpace(f.ctx, keyOf(token), "keyspace", "", ""))
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, carol, k.ID, []string{"users.manage", "backups.manage"})
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, f.bob, k.ID, []string{"view"})
	wantKind(t, err, core.ErrNotFound)

	// an old key gains nothing by itself
	f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	view, viewToken := ck2(f.svc.CreateAPIKey(f.ctx, f.alice, "v", []string{"view"}, []string{f.home.ID}, nil))
	_, err = f.svc.PutFile(f.ctx, keyOf(viewToken), f.home.ID, []string{"b.txt"}, strings.NewReader("x"), core.PutOptions{})
	wantKind(t, err, core.ErrForbidden)
	ck(f.svc.UpdateAPIKeyPermissions(f.ctx, f.alice, view.ID, []string{"view", "add"}))
	_, err = f.svc.PutFile(f.ctx, keyOf(viewToken), f.home.ID, []string{"b.txt"}, strings.NewReader("x"), core.PutOptions{})
	noErr(t, err)

	// credentials and the password stay with the login
	key := keyOf(viewToken)
	_, _, err = f.svc.CreateAPIKey(f.ctx, key, "y", []string{"view"}, nil, nil)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, key, view.ID, []string{"view", "write"})
	wantKind(t, err, core.ErrForbidden)
	wantKind(t, f.svc.ChangePassword(f.ctx, key, "x", "newpassword1"), core.ErrForbidden)
	pw := "newpassword1"
	_, err = f.svc.UpdateUser(f.ctx, key, key.UserID, core.UserUpdate{Password: &pw})
	wantKind(t, err, core.ErrForbidden)

	// team membership is not a ticked permission
	team := ck(f.svc.CreateTeam(f.ctx, f.alice, "Kanzlei"))
	wantKind(t, f.svc.RenameTeam(f.ctx, key, team.ID, "Neu"), core.ErrForbidden)

	// the audit log names the key
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{}))
	mgr, mgrToken := ck2(f.svc.CreateAPIKey(f.ctx, f.alice, "m", []string{"view", "manage"}, []string{f.home.ID}, nil))
	ck(f.svc.UpdateSpaceSettings(f.ctx, keyOf(mgrToken), f.home.ID, core.SpaceSettings{AllowDropIn: true}))
	var n int
	noErr(t, f.svc.DB.QueryRow(f.ctx, `SELECT count(*) FROM audit_events WHERE details->>'api_key' = $1`, mgr.ID).Scan(&n))
	if n != 1 {
		t.Fatalf("audit entries naming the key: %d", n)
	}
}

func TestCleanups(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")

	// expired sessions go away, others stay
	ck2(f.svc.CreateSession(f.ctx, admin))
	ck2(f.svc.CreateSession(f.ctx, f.alice))
	_, err := f.svc.DB.Exec(f.ctx, `UPDATE sessions SET expires_at = now() - interval '1 hour' WHERE user_id = $1`, admin.UserID)
	noErr(t, err)
	before := f.count(t, `SELECT count(*) FROM sessions`)
	noErr(t, f.svc.PruneSessions(f.ctx))
	if after := f.count(t, `SELECT count(*) FROM sessions`); after >= before || after == 0 {
		t.Fatalf("sessions %d -> %d", before, after)
	}

	// granting anew tells a new grant from an updated one
	first := ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "viewer"))
	second := ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "editor"))
	if !first.Created || second.Created {
		t.Fatalf("created: %v, %v", first.Created, second.Created)
	}

	// drop links store no preset but still read as drop
	yes := true
	ck(f.svc.UpdateSettings(f.ctx, admin, core.SettingsUpdate{PublicLinks: &yes}))
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{AllowDropLinks: true}))
	l, _ := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "drop", Preset: "drop"}))
	if l.Preset != "drop" {
		t.Fatalf("preset %q", l.Preset)
	}
	if n := f.count(t, `SELECT count(*) FROM share_links WHERE preset IS NULL`); n != 1 {
		t.Fatalf("stored preset: %d", n)
	}

	// access keys can expire
	past := time.Now().Add(-time.Hour)
	_, _, err = f.svc.CreateAccessKey(f.ctx, f.alice, "x", "", false, &past)
	wantKind(t, err, core.ErrInvalid)
	future := time.Now().Add(time.Hour)
	k, _ := ck2(f.svc.CreateAccessKey(f.ctx, f.alice, "x", "", false, &future))
	if k.ExpiresAt == nil {
		t.Fatal("no expiry")
	}
	_, err = f.svc.DB.Exec(f.ctx, `UPDATE access_keys SET expires_at = now() - interval '1 minute' WHERE id = $1`, k.ID)
	noErr(t, err)
	_, _, err = f.svc.AccessKeySecret(f.ctx, k.ID)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestSetupOnlyOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t) // the fixture has run setup
	_, err := f.svc.SetupAdmin(f.ctx, "intruder", "intruderpass", "")
	wantKind(t, err, core.ErrForbidden)
}
