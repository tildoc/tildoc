package core_test

import (
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/tildoc/tildoc/internal/core"
)

func apiKey(t *testing.T, f *fixture, p *core.Principal, perms, spaces []string) (*core.APIKey, *core.Principal, string) {
	t.Helper()
	k, tok := ck2(f.svc.CreateAPIKey(f.ctx, p, "k", perms, spaces, nil))
	return k, ck(f.svc.APIKeyPrincipal(f.ctx, tok)), tok
}

func TestAPIKeyTokenChecks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	k, _, tok := apiKey(t, f, f.alice, []string{"view"}, nil)
	if !strings.HasPrefix(tok, core.APIKeyPrefix) {
		t.Fatalf("%q", tok)
	}
	for name, bad := range map[string]string{
		"empty":        "",
		"no separator": core.APIKeyPrefix + k.ID,
		"id not uuid":  core.APIKeyPrefix + "abc_secret",
		"wrong secret": core.APIKeyPrefix + k.ID + "_wrong",
		"empty secret": core.APIKeyPrefix + k.ID + "_",
		"unknown id":   core.APIKeyPrefix + noSuchID + "_" + tok[len(core.APIKeyPrefix)+37:],
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.svc.APIKeyPrincipal(f.ctx, bad)
			wantKind(t, err, core.ErrUnauthorized)
		})
	}
	if n := f.count(t, `SELECT count(*) FROM api_keys WHERE convert_from(secret_hash, 'LATIN1') = $1`, tok); n != 0 {
		t.Fatal("secret stored in the clear")
	}
}

func TestAPIKeyEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	k, _, tok := apiKey(t, f, f.alice, []string{"view"}, nil)
	exec(t, f, `UPDATE api_keys SET expires_at = now() - interval '1 second' WHERE id = $1`, k.ID)
	_, err := f.svc.APIKeyPrincipal(f.ctx, tok)
	wantKind(t, err, core.ErrUnauthorized)

	k, _, tok = apiKey(t, f, f.alice, []string{"view"}, nil)
	noErr(t, f.svc.RevokeAPIKey(f.ctx, f.alice, k.ID))
	_, err = f.svc.APIKeyPrincipal(f.ctx, tok)
	wantKind(t, err, core.ErrUnauthorized)
	wantKind(t, f.svc.RevokeAPIKey(f.ctx, f.alice, k.ID), core.ErrNotFound)

	_, _, tok = apiKey(t, f, f.alice, []string{"view"}, nil)
	off := true
	ck(f.svc.UpdateUser(f.ctx, admin, f.alice.UserID, core.UserUpdate{Disabled: &off}))
	_, err = f.svc.APIKeyPrincipal(f.ctx, tok)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestKeysCannotManageKeys(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	k, kp, _ := apiKey(t, f, f.alice, []string{"view", "write"}, nil)
	for name, p := range map[string]*core.Principal{"api key": kp, "access key": {UserID: f.alice.UserID, Via: "accesskey"}, "ssh": {UserID: f.alice.UserID, Via: "ssh"}} {
		t.Run(name, func(t *testing.T) {
			_, _, err := f.svc.CreateAPIKey(f.ctx, p, "x", []string{"view"}, nil, nil)
			wantKind(t, err, core.ErrForbidden)
			_, err = f.svc.ListAPIKeys(f.ctx, p)
			wantKind(t, err, core.ErrForbidden)
			wantKind(t, f.svc.RevokeAPIKey(f.ctx, p, k.ID), core.ErrForbidden)
			_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, p, k.ID, []string{"view"})
			wantKind(t, err, core.ErrForbidden)
		})
	}
	_, _, err := f.svc.CreateAPIKey(f.ctx, nil, "x", []string{"view"}, nil, nil)
	wantKind(t, err, core.ErrUnauthorized)
}

func TestAPIKeyCreationRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	past := time.Now().Add(-time.Second)
	create := func(perms, spaces []string, exp *time.Time) error {
		_, _, err := f.svc.CreateAPIKey(f.ctx, f.alice, "k", perms, spaces, exp)
		return err
	}
	wantKind(t, create(nil, nil, nil), core.ErrInvalid)
	wantKind(t, create([]string{"drop_in"}, nil, nil), core.ErrInvalid)
	wantKind(t, create([]string{"no-such"}, nil, nil), core.ErrInvalid)
	wantKind(t, create([]string{"view"}, nil, &past), core.ErrInvalid)
	wantKind(t, create([]string{"users.manage"}, nil, nil), core.ErrForbidden)
	wantKind(t, create([]string{"view"}, []string{f.bhome.ID}, nil), core.ErrForbidden)
	if n := f.count(t, `SELECT count(*) FROM api_keys`); n != 0 {
		t.Fatalf("%d keys created", n)
	}
}

func TestAPIKeyListAndRevokeAreOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	k, _, _ := apiKey(t, f, f.alice, []string{"view"}, []string{f.home.ID})
	apiKey(t, f, f.bob, []string{"view"}, nil)
	got := ck(f.svc.ListAPIKeys(f.ctx, f.alice))
	if len(got) != 1 || got[0].ID != k.ID || got[0].AllSpaces || len(got[0].SpaceIDs) != 1 || got[0].Permissions[0] != "view" {
		t.Fatalf("%+v", got)
	}
	wantKind(t, f.svc.RevokeAPIKey(f.ctx, f.bob, k.ID), core.ErrNotFound)
	wantKind(t, f.svc.RevokeAPIKey(f.ctx, f.alice, "not-a-uuid"), core.ErrNotFound)
	_, err := f.svc.UpdateAPIKeyPermissions(f.ctx, f.bob, k.ID, []string{"view"})
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, f.alice, "not-a-uuid", []string{"view"})
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, f.alice, k.ID, nil)
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, f.alice, k.ID, []string{"drop_in"})
	wantKind(t, err, core.ErrInvalid)
	if a := f.count(t, `SELECT count(*) FROM audit_events WHERE action = 'api_key.create' AND target_id = $1`, k.ID); a != 1 {
		t.Fatalf("%d audit rows", a)
	}
}

func TestAPIKeyLimitsAndLostRights(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	g := ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "editor"))
	root := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, nil))
	k, kp, tok := apiKey(t, f, f.bob, []string{"view", "write", "add"}, []string{f.home.ID})

	// listed space only, and never anything unticked
	_, err := f.svc.FolderByPath(f.ctx, kp, f.bhome.ID, nil)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.PutFile(f.ctx, kp, f.home.ID, []string{"k.txt"}, strings.NewReader("k"), core.PutOptions{})
	noErr(t, err)
	sub := ck(f.svc.Mkdir(f.ctx, f.alice, root.ID, "sub"))
	wantKind(t, f.svc.DeleteFolder(f.ctx, kp, sub.ID), core.ErrForbidden)

	// the user loses the right: the key follows at once
	ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "viewer"))
	kp = ck(f.svc.APIKeyPrincipal(f.ctx, tok))
	_, err = f.svc.PutFile(f.ctx, kp, f.home.ID, []string{"k2.txt"}, strings.NewReader("k2"), core.PutOptions{})
	wantKind(t, err, core.ErrForbidden)

	// a key may keep what its user lost, but cannot gain anything new
	if _, err := f.svc.UpdateAPIKeyPermissions(f.ctx, f.bob, k.ID, []string{"view", "write", "add"}); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.UpdateAPIKeyPermissions(f.ctx, f.bob, k.ID, []string{"view", "delete"})
	wantKind(t, err, core.ErrForbidden)

	noErr(t, f.svc.DeleteGrant(f.ctx, f.alice, f.home.ID, g.ID))
	kp = ck(f.svc.APIKeyPrincipal(f.ctx, tok))
	_, err = f.svc.FolderByPath(f.ctx, kp, f.home.ID, nil)
	wantKind(t, err, core.ErrNotFound)
}

func TestAPIKeyInstancePermissions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	ck(f.svc.CreateUser(f.ctx, admin, "carol", "carolpass", "", true))
	carol := session(t, f.svc, "carol", "carolpass")
	_, kp, tok := apiKey(t, f, carol, []string{"users.manage"}, nil)
	if !kp.Can(core.InstUsers) || kp.Can(core.InstTags) || kp.Can(core.InstRoles) {
		t.Fatalf("%v", kp.Inst.Names())
	}
	off := false
	u := ck(f.svc.UpdateUser(f.ctx, admin, carol.UserID, core.UserUpdate{IsAdmin: &off}))
	if u.IsAdmin {
		t.Fatal("still an administrator")
	}
	kp = ck(f.svc.APIKeyPrincipal(f.ctx, tok))
	if kp.Can(core.InstUsers) {
		t.Fatal("a key outlives the instance permission of its user")
	}
}

func TestDropInKeyRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{AllowDropIn: true}))
	f.put(t, f.alice, f.home.ID, "/In/a.txt", "a")
	inbox := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, []string{"In"}))
	broot := ck(f.svc.FolderByPath(f.ctx, f.bob, f.bhome.ID, nil))
	_, _, err := f.svc.CreateDropInKey(f.ctx, f.alice, "s", f.home.ID, broot.ID, nil)
	wantKind(t, err, core.ErrNotFound)
	_, _, err = f.svc.CreateDropInKey(f.ctx, f.bob, "s", f.home.ID, "", nil)
	wantKind(t, err, core.ErrNotFound)
	_, tok := ck2(f.svc.CreateDropInKey(f.ctx, f.alice, "s", f.home.ID, inbox.ID, nil))
	p := ck(f.svc.APIKeyPrincipal(f.ctx, tok))
	for _, bad := range []string{"", "..", "a/b"} {
		wantKind(t, f.svc.DropIn(f.ctx, p, bad, strings.NewReader("x")), core.ErrInvalid)
	}
	wantKind(t, f.svc.DropIn(f.ctx, nil, "a.txt", strings.NewReader("x")), core.ErrForbidden)
	wantKind(t, f.svc.DropIn(f.ctx, f.alice, "a.txt", strings.NewReader("x")), core.ErrForbidden)
	// a drop-in key sees nothing of what is there
	_, err = f.svc.FolderByPath(f.ctx, p, f.home.ID, nil)
	wantKind(t, err, core.ErrNotFound)
	// the target went to the trash: nothing may land inside
	noErr(t, f.svc.DeleteFolder(f.ctx, f.alice, inbox.ID))
	wantKind(t, f.svc.DropIn(f.ctx, p, "late.txt", strings.NewReader("late")), core.ErrNotFound)
}

func TestUploadPreconditions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	put := func(name, data string, opt core.PutOptions) (*core.PutResult, error) {
		return f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{name}, strings.NewReader(data), opt)
	}
	sum := func(s string) string {
		h := md5.Sum([]byte(s))
		return hex.EncodeToString(h[:])
	}
	_, err := put("a.txt", "one", core.PutOptions{IfMatch: "*"})
	wantKind(t, err, core.ErrPrecondition)
	_, err = put("a.txt", "one", core.PutOptions{IfMatch: "abc"})
	wantKind(t, err, core.ErrPrecondition)
	if _, err = put("a.txt", "one", core.PutOptions{CreateOnly: true}); err != nil {
		t.Fatal(err)
	}
	_, err = put("a.txt", "two", core.PutOptions{CreateOnly: true})
	wantKind(t, err, core.ErrPrecondition)
	_, err = put("a.txt", "two", core.PutOptions{IfMatch: strings.Repeat("0", 32)})
	wantKind(t, err, core.ErrPrecondition)
	if r, err := put("a.txt", "two", core.PutOptions{IfMatch: `"` + sum("one") + `"`}); err != nil || r.File.Version != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	_, err = put("a.txt", "three", core.PutOptions{IfMatch: sum("one")})
	wantKind(t, err, core.ErrPrecondition)
	if r, err := put("a.txt", "three", core.PutOptions{IfMatch: "*"}); err != nil || r.File.Version != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := f.read(t, f.alice, f.home.ID, "/a.txt"); got != "three" {
		t.Fatalf("%q", got)
	}
}

func TestUploadChecksum(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const data = "checked"
	const wrong = "4a5da21d7ad6cb0b84a12d6ae4e41d4a23d0b6fb3b9ad9e6f4b1c5ad77a1e5f4"
	sha := func(s string) string {
		st, err := f.env.Blobs.Stage(strings.NewReader(s), 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.env.Blobs.Discard(st)
		return st.SHA256.Hex()
	}
	_, err := f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{"a.txt"}, strings.NewReader(data), core.PutOptions{SHA256: wrong})
	wantKind(t, err, core.ErrChecksum)
	if n := f.count(t, `SELECT count(*) FROM documents WHERE space_id = $1`, f.home.ID); n != 0 {
		t.Fatalf("%d documents after a bad checksum", n)
	}
	real := sha(data)
	for _, sum := range []string{real, strings.ToUpper(real)} {
		if _, err := f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{"a.txt"}, strings.NewReader(data), core.PutOptions{SHA256: sum}); err != nil {
			t.Fatalf("%s: %v", sum, err)
		}
	}
}

func TestUploadLimitsAndNames(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.env.Cfg.MaxUploadBytes = 4
	_, err := f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{"big.txt"}, strings.NewReader("12345"), core.PutOptions{})
	wantKind(t, err, core.ErrTooLarge)
	if _, err = f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{"ok.txt"}, strings.NewReader("1234"), core.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.PutFile(f.ctx, f.alice, f.home.ID, nil, strings.NewReader("x"), core.PutOptions{})
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.PutFile(f.ctx, f.alice, f.home.ID, []string{"no", "parent.txt"}, strings.NewReader("x"), core.PutOptions{})
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.PutFile(f.ctx, f.bob, f.home.ID, []string{"x.txt"}, strings.NewReader("x"), core.PutOptions{})
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.PutFile(f.ctx, nil, f.home.ID, []string{"x.txt"}, strings.NewReader("x"), core.PutOptions{})
	wantKind(t, err, core.ErrUnauthorized)
	_, err = f.svc.PutFile(f.ctx, f.alice, "not-a-uuid", []string{"x.txt"}, strings.NewReader("x"), core.PutOptions{})
	wantKind(t, err, core.ErrNotFound)
}
