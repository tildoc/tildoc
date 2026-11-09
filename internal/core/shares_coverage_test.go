package core_test

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/tildoc/tildoc/internal/core"
)

const noSuchID = "00000000-0000-0000-0000-000000000001"

func enablePublic(t *testing.T, f *fixture) *core.Principal {
	t.Helper()
	admin := session(t, f.svc, "admin", "supersecret")
	on := true
	ck(f.svc.UpdateSettings(f.ctx, admin, core.SettingsUpdate{PublicLinks: &on}))
	allowSharing(t, f, f.home.ID)
	return admin
}

func exec(t *testing.T, f *fixture, sql string, args ...any) {
	t.Helper()
	if _, err := f.env.Pool.Exec(f.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestShareLinkCreationRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "a")
	past := time.Now().Add(-time.Minute)
	sp, id := f.home.ID, doc.File.DocumentID
	other := ck(f.svc.FolderByPath(f.ctx, f.bob, f.bhome.ID, nil))
	long := strings.Repeat("p", 1025)
	for name, tc := range map[string]struct {
		n    core.NewShareLink
		kind error
	}{
		"neither target":   {core.NewShareLink{Kind: "public", Preset: "view"}, core.ErrInvalid},
		"both targets":     {core.NewShareLink{SpaceID: sp, DocumentID: id, Kind: "public", Preset: "view"}, core.ErrInvalid},
		"unknown preset":   {core.NewShareLink{SpaceID: sp, Kind: "public", Preset: "admin"}, core.ErrInvalid},
		"no preset":        {core.NewShareLink{SpaceID: sp, Kind: "public"}, core.ErrInvalid},
		"drop preset":      {core.NewShareLink{SpaceID: sp, Kind: "public", Preset: "drop"}, core.ErrInvalid},
		"unknown kind":     {core.NewShareLink{SpaceID: sp, Kind: "private", Preset: "view"}, core.ErrInvalid},
		"drop on a file":   {core.NewShareLink{DocumentID: id, Kind: "drop"}, core.ErrInvalid},
		"past expiry":      {core.NewShareLink{SpaceID: sp, Kind: "public", Preset: "view", ExpiresAt: &past}, core.ErrInvalid},
		"long password":    {core.NewShareLink{SpaceID: sp, Kind: "public", Preset: "view", Password: long}, core.ErrInvalid},
		"foreign folder":   {core.NewShareLink{SpaceID: sp, FolderID: other.ID, Kind: "drop"}, core.ErrNotFound},
		"not a uuid":       {core.NewShareLink{SpaceID: "x", Kind: "public", Preset: "view"}, core.ErrNotFound},
		"unknown document": {core.NewShareLink{DocumentID: noSuchID, Kind: "public", Preset: "view"}, core.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			_, tok, err := f.svc.CreateShareLink(f.ctx, f.alice, tc.n)
			wantKind(t, err, tc.kind)
			if tok != "" {
				t.Fatal("a refused link has a token")
			}
		})
	}
	_, _, err := f.svc.CreateShareLink(f.ctx, nil, core.NewShareLink{SpaceID: sp, Kind: "public", Preset: "view"})
	wantKind(t, err, core.ErrUnauthorized)
	if n := f.count(t, `SELECT count(*) FROM share_links`); n != 0 {
		t.Fatalf("%d links created", n)
	}
}

func TestShareTokensAreHashed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view", Password: "linkpass1"}))
	if n := f.count(t, `SELECT count(*) FROM share_links WHERE convert_from(token_hash, 'LATIN1') = $1 OR password_hash = $2`, tok, "linkpass1"); n != 0 {
		t.Fatal("token or password stored in the clear")
	}
}

func TestSharedFileInTrashIsGone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "secret after delete")
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{DocumentID: doc.File.DocumentID, Kind: "public", Preset: "view"}))
	a, _ := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, doc.File.LinkID))
	_, err := f.svc.ShareInfo(f.ctx, a)
	wantKind(t, err, core.ErrNotFound)
}

func TestSharedFileInTrashServesNoContent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "secret after delete")
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{DocumentID: doc.File.DocumentID, Kind: "public", Preset: "view"}))
	a, _ := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, doc.File.LinkID))
	rd, _, err := f.svc.OpenShareContent(f.ctx, a, "", false)
	if err == nil {
		b, _ := io.ReadAll(rd)
		rd.Close()
		t.Fatalf("a link serves a file in the trash: %q", b)
	}
	wantKind(t, err, core.ErrNotFound)
}

func TestSpaceLinkStaysInItsSpace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	mine := f.put(t, f.alice, f.home.ID, "/mine.txt", "mine")
	foreign := f.put(t, f.bob, f.bhome.ID, "/foreign.txt", "foreign")
	broot := ck(f.svc.FolderByPath(f.ctx, f.bob, f.bhome.ID, nil))
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view"}))
	a, _ := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	_, err := f.svc.ShareFolder(f.ctx, a, broot.ID)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.ShareFolder(f.ctx, a, "not-a-uuid")
	wantKind(t, err, core.ErrNotFound)
	_, _, err = f.svc.OpenShareContent(f.ctx, a, foreign.File.LinkID, true)
	wantKind(t, err, core.ErrNotFound)
	_, _, err = f.svc.OpenShareContent(f.ctx, a, "not-a-uuid", true)
	wantKind(t, err, core.ErrNotFound)
	rd, _, err := f.svc.OpenShareContent(f.ctx, a, mine.File.LinkID, false)
	noErr(t, err)
	b, _ := io.ReadAll(rd)
	rd.Close()
	if string(b) != "mine" {
		t.Fatalf("%q", b)
	}
	info := ck(f.svc.ShareInfo(f.ctx, a))
	if !info.CanDownload || info.RootFolderID == "" {
		t.Fatalf("%+v", info)
	}
}

func TestRestrictedLinkOnlyPreviews(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	txt := f.put(t, f.alice, f.home.ID, "/a.txt", "plain text")
	bin := f.put(t, f.alice, f.home.ID, "/a.bin", "\x00\x01\x02\xff binary \x00")
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "restricted"}))
	a, _ := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	rd, _, err := f.svc.OpenShareContent(f.ctx, a, txt.File.LinkID, true)
	noErr(t, err)
	rd.Close()
	_, _, err = f.svc.OpenShareContent(f.ctx, a, txt.File.LinkID, false)
	wantKind(t, err, core.ErrForbidden)
	_, _, err = f.svc.OpenShareContent(f.ctx, a, bin.File.LinkID, true)
	wantKind(t, err, core.ErrForbidden)
}

func TestSharePasswordAndSessions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	l, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view", Password: "linkpass1"}))
	if !l.HasPassword {
		t.Fatal("no password recorded")
	}
	other, otherTok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view", Password: "linkpass2"}))
	for _, pw := range []string{"", "wrong", "linkpass2"} {
		_, sess, err := f.svc.OpenShare(f.ctx, tok, pw, "", nil)
		if err != core.ErrSharePassword || sess != "" {
			t.Fatalf("%q: %q %v", pw, sess, err)
		}
	}
	_, sess := ck2(f.svc.OpenShare(f.ctx, tok, "linkpass1", "", nil))
	// the session skips the password, but only on its own link
	_, again := ck2(f.svc.OpenShare(f.ctx, tok, "", sess, nil))
	if again != sess {
		t.Fatal("a valid session must be kept")
	}
	if _, _, err := f.svc.OpenShare(f.ctx, otherTok, "", sess, nil); err != core.ErrSharePassword {
		t.Fatalf("session of another link: %v", err)
	}
	_, err := f.svc.ResolveShare(f.ctx, other.ID, sess, nil)
	wantKind(t, err, core.ErrNotFound)
	ck(f.svc.ResolveShare(f.ctx, l.ID, sess, nil))

	// expired sessions end, and housekeeping removes only those
	_, keep := ck2(f.svc.OpenShare(f.ctx, otherTok, "linkpass2", "", nil))
	exec(t, f, `UPDATE share_sessions SET expires_at = now() - interval '1 minute' WHERE link_id = $1`, l.ID)
	_, err = f.svc.ResolveShare(f.ctx, l.ID, sess, nil)
	wantKind(t, err, core.ErrNotFound)
	if _, _, err := f.svc.OpenShare(f.ctx, tok, "", sess, nil); err != core.ErrSharePassword {
		t.Fatalf("expired session: %v", err)
	}
	noErr(t, f.svc.PruneShareSessions(f.ctx))
	if n := f.count(t, `SELECT count(*) FROM share_sessions`); n != 1 {
		t.Fatalf("%d sessions left", n)
	}
	ck(f.svc.ResolveShare(f.ctx, other.ID, keep, nil))
}

func TestResolveShareRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	l, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view"}))
	_, sess := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	for _, tc := range [][2]string{{"not-a-uuid", sess}, {l.ID, ""}, {l.ID, "wrong"}, {noSuchID, sess}} {
		_, err := f.svc.ResolveShare(f.ctx, tc[0], tc[1], nil)
		wantKind(t, err, core.ErrNotFound)
	}
}

func TestLoginLinkIsPersonal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	l, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "login", Preset: "view"}))
	if _, _, err := f.svc.OpenShare(f.ctx, tok, "", "", nil); err != core.ErrShareLogin {
		t.Fatalf("anonymous: %v", err)
	}
	_, keyTok := ck2(f.svc.CreateAPIKey(f.ctx, f.bob, "k", []string{"view"}, nil, nil))
	if _, _, err := f.svc.OpenShare(f.ctx, tok, "", "", ck(f.svc.APIKeyPrincipal(f.ctx, keyTok))); err != core.ErrShareLogin {
		t.Fatalf("api key: %v", err)
	}
	_, sess := ck2(f.svc.OpenShare(f.ctx, tok, "", "", f.bob))
	ck(f.svc.ResolveShare(f.ctx, l.ID, sess, f.bob))
	_, err := f.svc.ResolveShare(f.ctx, l.ID, sess, f.alice)
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.ResolveShare(f.ctx, l.ID, sess, nil)
	wantKind(t, err, core.ErrNotFound)
	// another user holding the cookie starts over
	_, s2 := ck2(f.svc.OpenShare(f.ctx, tok, "", sess, f.alice))
	if s2 == sess {
		t.Fatal("a session passed to another user")
	}
}

func TestLinkEndsWithItsConditions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := enablePublic(t, f)
	open := func(n core.NewShareLink) (*core.ShareLink, string) {
		t.Helper()
		n.SpaceID = f.home.ID
		return ck2(f.svc.CreateShareLink(f.ctx, f.alice, n))
	}
	gone := func(tok string) {
		t.Helper()
		_, _, err := f.svc.OpenShare(f.ctx, tok, "", "", nil)
		wantKind(t, err, core.ErrNotFound)
	}
	future := time.Now().Add(time.Hour)
	l, tok := open(core.NewShareLink{Kind: "public", Preset: "view", ExpiresAt: &future})
	ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	exec(t, f, `UPDATE share_links SET expires_at = now() - interval '1 second' WHERE id = $1`, l.ID)
	gone(tok)

	// the space stops allowing public links
	_, tok = open(core.NewShareLink{Kind: "public", Preset: "view"})
	ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{AllowLoginLinks: true, AllowDropLinks: true, AllowFileShares: true}))
	gone(tok)
	allowSharing(t, f, f.home.ID)
	ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))

	// the server stops allowing them
	off := false
	ck(f.svc.UpdateSettings(f.ctx, admin, core.SettingsUpdate{PublicLinks: &off}))
	gone(tok)
	on := true
	ck(f.svc.UpdateSettings(f.ctx, admin, core.SettingsUpdate{PublicLinks: &on}))

	// its creator is disabled
	disabled := true
	ck(f.svc.UpdateUser(f.ctx, admin, f.alice.UserID, core.UserUpdate{Disabled: &disabled}))
	gone(tok)
}

func TestDropLinkRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	f.put(t, f.alice, f.home.ID, "/In/a.txt", "a")
	inbox := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, []string{"In"}))
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, FolderID: inbox.ID, Kind: "drop"}))
	a, _ := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	for _, bad := range []string{"", "..", "a/b", "a\x00"} {
		wantKind(t, f.svc.ShareUpload(f.ctx, a, bad, strings.NewReader("x")), core.ErrInvalid)
	}
	f.env.Cfg.MaxUploadBytes = 3
	wantKind(t, f.svc.ShareUpload(f.ctx, a, "big.txt", strings.NewReader("1234")), core.ErrTooLarge)
	f.env.Cfg.MaxUploadBytes = 1 << 20

	_, viewTok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view"}))
	v, _ := ck2(f.svc.OpenShare(f.ctx, viewTok, "", "", nil))
	wantKind(t, f.svc.ShareUpload(f.ctx, v, "x.txt", strings.NewReader("x")), core.ErrForbidden)

	// the folder went to the trash: nothing may land inside
	noErr(t, f.svc.DeleteFolder(f.ctx, f.alice, inbox.ID))
	err := f.svc.ShareUpload(f.ctx, a, "late.txt", strings.NewReader("late"))
	wantKind(t, err, core.ErrNotFound)
}

func TestRevokeShareLink(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "viewer"))
	l, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view"}))
	wantKind(t, f.svc.RevokeShareLink(f.ctx, f.bob, l.ID), core.ErrForbidden)
	wantKind(t, f.svc.RevokeShareLink(f.ctx, nil, l.ID), core.ErrUnauthorized)
	wantKind(t, f.svc.RevokeShareLink(f.ctx, f.alice, "not-a-uuid"), core.ErrNotFound)
	wantKind(t, f.svc.RevokeShareLink(f.ctx, f.alice, noSuchID), core.ErrNotFound)
	ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))

	// a key of the creator is not the creator
	_, kt := ck2(f.svc.CreateAPIKey(f.ctx, f.alice, "k", []string{"view"}, nil, nil))
	wantKind(t, f.svc.RevokeShareLink(f.ctx, ck(f.svc.APIKeyPrincipal(f.ctx, kt)), l.ID), core.ErrForbidden)

	noErr(t, f.svc.RevokeShareLink(f.ctx, f.alice, l.ID))
	wantKind(t, f.svc.RevokeShareLink(f.ctx, f.alice, l.ID), core.ErrNotFound)
	_, _, err := f.svc.OpenShare(f.ctx, tok, "", "", nil)
	wantKind(t, err, core.ErrNotFound)
	if got := ck(f.svc.ListShareLinks(f.ctx, f.alice, f.home.ID, "")); len(got) != 0 {
		t.Fatalf("revoked link listed: %+v", got)
	}
}

func TestListShareLinks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	enablePublic(t, f)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "a")
	ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "public", Preset: "view", Label: "  on space  "}))
	ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{DocumentID: doc.File.DocumentID, Kind: "public", Preset: "view"}))
	got := ck(f.svc.ListShareLinks(f.ctx, f.alice, f.home.ID, ""))
	if len(got) != 1 || got[0].Label != "on space" || got[0].SpaceID == nil {
		t.Fatalf("%+v", got)
	}
	got = ck(f.svc.ListShareLinks(f.ctx, f.alice, "", doc.File.DocumentID))
	if len(got) != 1 || got[0].DocumentID == nil {
		t.Fatalf("%+v", got)
	}
	_, err := f.svc.ListShareLinks(f.ctx, f.bob, f.home.ID, "")
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.ListShareLinks(f.ctx, f.bob, "", doc.File.DocumentID)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.ListShareLinks(f.ctx, nil, f.home.ID, "")
	wantKind(t, err, core.ErrUnauthorized)
}
