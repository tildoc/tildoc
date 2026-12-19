package core_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

// docx is content the office server opens (sniffed as a ZIP container).
func docx(s string) string { return "PK\x03\x04\x14\x00" + s }

// wopiAs is p as the office server acts for them.
func wopiAs(p *core.Principal) *core.Principal {
	w := *p
	w.Via = "wopi"
	return &w
}

func (f *fixture) str(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := f.env.Pool.QueryRow(f.ctx, sql, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *fixture) versionOf(t *testing.T, docID string) int {
	t.Helper()
	return f.count(t, `SELECT current_version FROM documents WHERE id=$1`, docID)
}

func (f *fixture) keptWork(t *testing.T, docID string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM office_sessions WHERE document_id=$1 AND working_sha256 IS NOT NULL`, docID)
}

func (f *fixture) exportHome(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	noErr(t, f.svc.ExportBundle(f.ctx, f.alice, core.ExportScope{Kind: "space", ID: f.home.ID}, &b, nil))
	return b.Bytes()
}

// A bundle only brings what it carries: naming stored content by its hash
// ("included": false) claims nothing, even when the content is on the server.
func TestImportRefusesContentNotInTheFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.put(t, f.alice, f.home.ID, "/secret.txt", "alice's secret")
	f.put(t, f.alice, f.home.ID, "/other.txt", "other")
	sha := secret.File.SHA256.Hex()

	var entries [][2]string
	tr := tar.NewReader(bytes.NewReader(f.exportHome(t)))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		noErr(t, err)
		data, err := io.ReadAll(tr)
		noErr(t, err)
		entries = append(entries, [2]string{hdr.Name, string(data)})
	}
	var m map[string]any
	noErr(t, json.Unmarshal([]byte(entries[0][1]), &m))
	named := false
	for _, b := range m["blobs"].([]any) {
		if mb := b.(map[string]any); mb["sha256"] == sha {
			mb["included"], named = false, true
		}
	}
	if !named {
		t.Fatalf("the manifest does not list %s", sha)
	}
	raw, err := json.Marshal(m)
	noErr(t, err)
	forged := [][2]string{{entries[0][0], string(raw)}}
	for _, e := range entries[1:] {
		if e[0] != "blobs/"+sha {
			forged = append(forged, e)
		}
	}

	spaces := len(ck(f.svc.ListSpaces(f.ctx, f.bob)))
	_, err = f.svc.ImportBundle(f.ctx, f.bob, bytes.NewReader(tarOf(t, forged...)), nil, core.ImportOptions{NewSpaceName: "Claimed"}, nil)
	wantKind(t, err, core.ErrInvalid)
	if n := len(ck(f.svc.ListSpaces(f.ctx, f.bob))); n != spaces {
		t.Fatalf("a refused import left a space behind (%d -> %d)", spaces, n)
	}
	if n := f.count(t, `SELECT count(*) FROM document_versions v JOIN documents d ON d.id = v.document_id
		WHERE v.sha256 = $1 AND d.space_id <> $2`, secret.File.SHA256[:], f.home.ID); n != 0 {
		t.Fatalf("the content reached %d versions outside alice's space", n)
	}
}

// Processing results, text and variants in a file are not taken over: the
// plugins of the importing server look at the content again.
func TestImportedContentIsProcessedAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put(t, f.alice, f.home.ID, "/a.pdf", "%PDF one")
	v2 := f.put(t, f.alice, f.home.ID, "/a.pdf", "%PDF two")
	setupDerived(t, f, v2, "Inhalt Zebrastreifen") // done step, text and a variant travel in the bundle
	bundle := f.exportHome(t)

	env2, carol := secondInstance(t)
	root := session(t, env2.Svc, "root", "rootpass1")
	noErr(t, env2.Svc.Plugins.Register(core.PluginManifest{Name: "fake", Version: "1", Priority: 10, Access: core.AccessHold,
		Changes: []string{core.ChangeAccess, core.ChangeText, core.ChangeVariant}, URL: fakeURL}))
	noErr(t, env2.Svc.SyncPlugins(f.ctx))
	on := true
	noErr(t, env2.Svc.UpdatePlugin(f.ctx, root, "fake", core.PluginUpdate{Enabled: &on}))

	res := ck(env2.Svc.ImportBundle(f.ctx, carol, bytes.NewReader(bundle), nil, core.ImportOptions{NewSpaceName: "Kopie"}, nil))
	file := ck(env2.Svc.FileByPath(f.ctx, carol, res.SpaceID, []string{"a.pdf"}))
	d := ck(env2.Svc.GetDocument(f.ctx, carol, file.DocumentID))
	if len(d.Versions) != 2 || d.HasText || len(d.Variants) != 0 || d.Status == core.StatusDone || d.Access != "held" {
		t.Fatalf("imported document: versions %d text %v variants %d status %s access %s", len(d.Versions), d.HasText, len(d.Variants), d.Status, d.Access)
	}
	_, err := env2.Svc.OpenFile(f.ctx, carol, file)
	wantKind(t, err, core.ErrHeld)
	var n int
	for q, want := range map[string]int{
		`SELECT count(*) FROM blob_steps WHERE status <> 'waiting' AND status <> 'pending'`:          0,
		`SELECT count(*) FROM blob_steps WHERE plugin = 'fake' AND status IN ('waiting', 'pending')`: 2, // both versions
		`SELECT count(*) FROM blob_texts`:       0,
		`SELECT count(*) FROM blob_derivatives`: 0,
	} {
		noErr(t, env2.Pool.QueryRow(f.ctx, q).Scan(&n))
		if n != want {
			t.Errorf("%s: %d, want %d", q, n, want)
		}
	}
	if h := ck(env2.Svc.Search(f.ctx, carol, core.SearchQuery{Q: "Zebrastreifen"})); h.Total != 0 {
		t.Fatalf("text from the file is searchable: %d", h.Total)
	}
}

// Everything an import brings is the importer's: a user of the same name on
// this server is never made the author of it.
func TestImportCreditsTheImporter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	f.put(t, f.alice, f.home.ID, "/a.txt", "two")
	ck(f.svc.MoveLink(f.ctx, f.alice, a.File.LinkID, "", "b.txt", false))
	bundle := f.exportHome(t)

	// "alice" exists here: the bundle's people must not map to her
	res := ck(f.svc.ImportBundle(f.ctx, f.bob, bytes.NewReader(bundle), nil, core.ImportOptions{NewSpaceName: "Kopie"}, nil))
	for what, q := range map[string]string{
		"documents": `SELECT count(*) FROM documents WHERE space_id = $1 AND created_by IS DISTINCT FROM $2::uuid`,
		"versions": `SELECT count(*) FROM document_versions v JOIN documents d ON d.id = v.document_id
			WHERE d.space_id = $1 AND v.created_by IS DISTINCT FROM $2::uuid`,
		"places": `SELECT count(*) FROM entries WHERE space_id = $1 AND kind = 'link' AND created_by IS DISTINCT FROM $2::uuid`,
		"events": `SELECT count(*) FROM entry_events e JOIN documents d ON d.id = e.document_id
			WHERE d.space_id = $1 AND e.actor_id IS DISTINCT FROM $2::uuid`,
	} {
		if n := f.count(t, q, res.SpaceID, f.bob.UserID); n != 0 {
			t.Errorf("%s: %d not credited to the importer", what, n)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM document_versions v JOIN documents d ON d.id = v.document_id WHERE d.space_id = $1`, res.SpaceID); n != 2 {
		t.Fatalf("versions imported: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM entry_events e JOIN documents d ON d.id = e.document_id WHERE d.space_id = $1`, res.SpaceID); n < 3 {
		t.Fatalf("events imported: %d", n)
	}
	// the importer is the author of what came along
	file := ck(f.svc.FileByPath(f.ctx, f.bob, res.SpaceID, []string{"b.txt"}))
	ck(f.svc.ChangeHolders(f.ctx, f.bob, file.DocumentID, 2))
}

// Granting a request hands a version on: its author must still see the
// document. Declining stays possible.
func TestGrantNeedsTheAuthorToSeeTheDocument(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	ck(f.svc.CreateUser(f.ctx, admin, "carol", "carolpass", "", false))
	carol := session(t, f.svc, "carol", "carolpass")
	chome := ck(f.svc.ListSpaces(f.ctx, carol))[0]
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	g := ck(f.svc.SetGrant(f.ctx, f.alice, work.ID, "bob", "", "editor"))
	f.put(t, f.alice, work.ID, "/w.txt", "base")
	w := f.put(t, f.bob, work.ID, "/w.txt", "bob two") // bob is the author of version 2
	c := f.put(t, carol, chome.ID, "/c.txt", "base")

	l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, carol, c.File.DocumentID)))
	if len(l) != 1 {
		t.Fatalf("changes: %+v", l)
	}
	noErr(t, f.svc.RequestChange(f.ctx, carol, c.File.DocumentID, l[0].Ref))
	in := ck(f.svc.ChangeInbox(f.ctx, f.bob))
	if len(in.Incoming) != 1 {
		t.Fatalf("bob's inbox: %+v", in)
	}
	id := in.Incoming[0].ID

	noErr(t, f.svc.DeleteGrant(f.ctx, f.alice, work.ID, g.ID))
	if k := core.KindOf(f.svc.DecideChangeRequest(f.ctx, f.bob, id, true)); k != core.ErrNotFound && k != core.ErrForbidden {
		t.Fatalf("granted without access: %v", k)
	}
	if n := f.count(t, `SELECT count(*) FROM version_publications WHERE document_id = $1`, w.File.DocumentID); n != 0 {
		t.Fatalf("published: %d", n)
	}
	if s := f.str(t, `SELECT status FROM change_requests WHERE id = $1`, id); s != "open" {
		t.Fatalf("request after the refused grant: %s", s)
	}
	noErr(t, f.svc.DecideChangeRequest(f.ctx, f.bob, id, false))
	if s := f.str(t, `SELECT status FROM change_requests WHERE id = $1`, id); s != "declined" {
		t.Fatalf("request after declining: %s", s)
	}
}

// Content a plugin holds or blocked does not leave its space by a copy or a
// move, not even to a space where that plugin does not apply.
func TestHeldContentStaysInItsSpace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	installFake(t, f, core.AccessHold, core.ChangeAccess)
	other := ck(f.svc.CreateSpace(f.ctx, f.alice, "zweite", "", ""))
	noErr(t, f.svc.SetSpacePluginOptOut(f.ctx, f.alice, other.ID, "fake", true)) // the content would be readable there
	oroot := ck(f.svc.FolderByPath(f.ctx, f.alice, other.ID, nil))
	away := func(linkID string, want error) {
		t.Helper()
		_, err := f.svc.CopyLink(f.ctx, f.alice, linkID, oroot.ID, "", false)
		wantKind(t, err, want)
		_, err = f.svc.MoveLink(f.ctx, f.alice, linkID, oroot.ID, "", false)
		wantKind(t, err, want)
	}

	held := f.put(t, f.alice, f.home.ID, "/held.txt", "unchecked")
	away(held.File.LinkID, core.ErrHeld)
	ck(f.svc.MoveLink(f.ctx, f.alice, held.File.LinkID, "", "renamed.txt", false)) // within its space it still moves

	jobs := claim(t, f, 1)
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Access: "blocked", Reason: "test"}))
	away(held.File.LinkID, core.ErrBlocked)
	if n := f.count(t, `SELECT count(*) FROM documents WHERE space_id = $1`, other.ID); n != 0 {
		t.Fatalf("documents in the other space: %d", n)
	}

	// checked content goes anywhere
	fine := f.put(t, f.alice, f.home.ID, "/fine.txt", "checked")
	jobs = claim(t, f, 1)
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{}))
	ck(f.svc.CopyLink(f.ctx, f.alice, fine.File.LinkID, oroot.ID, "copy.txt", false))
	if m := ck(f.svc.MoveLink(f.ctx, f.alice, fine.File.LinkID, oroot.ID, "", false)); m.SpaceID != other.ID {
		t.Fatalf("move: %+v", m)
	}
}

// A file protocol write revives a document deleted moments ago only for the
// user who deleted it (their program's save pattern); anyone else's write at
// that path is a new document and the deleted one stays in the trash.
func TestReviveOnlyForWhoDeleted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sp := f.home.ID
	ck(f.svc.SetGrant(f.ctx, f.alice, sp, "bob", "", "editor"))
	client := func(p *core.Principal, user string) *core.Principal {
		_, sec := ck2(f.svc.CreateAccessKey(f.ctx, p, "sftp", "", false, nil))
		return ck(f.svc.AuthenticateAppPassword(f.ctx, user, sec))
	}
	ac, bc := client(f.alice, "alice"), client(f.bob, "bob")
	inTrash := func(docID string) bool {
		return slices.ContainsFunc(ck(f.svc.ListTrash(f.ctx, f.alice, sp)), func(i core.TrashItem) bool { return i.DocumentID == docID })
	}

	// upload by someone else
	theirs := f.put(t, ac, sp, "/theirs.txt", "alice v1")
	noErr(t, f.svc.DeleteLink(f.ctx, ac, theirs.File.LinkID))
	r := f.put(t, bc, sp, "/theirs.txt", "bob's file")
	if !r.NewDocument || r.File.DocumentID == theirs.File.DocumentID || !inTrash(theirs.File.DocumentID) {
		t.Fatalf("another user's upload revived the deleted document: %+v", r.File)
	}
	// temp file + rename by someone else
	gone := f.put(t, ac, sp, "/gone.txt", "alice v1")
	noErr(t, f.svc.DeleteLink(f.ctx, ac, gone.File.LinkID))
	part := f.put(t, bc, sp, "/gone.txt.part", "bob's version")
	m := ck(f.svc.MoveLink(f.ctx, bc, part.File.LinkID, "", "gone.txt", false))
	if m.DocumentID != part.File.DocumentID || m.DocumentID == gone.File.DocumentID || !inTrash(gone.File.DocumentID) {
		t.Fatalf("another user's rename revived the deleted document: %+v", m)
	}

	// the user who deleted it still saves into it
	mine := f.put(t, ac, sp, "/mine.txt", "v1")
	noErr(t, f.svc.DeleteLink(f.ctx, ac, mine.File.LinkID))
	r = f.put(t, ac, sp, "/mine.txt", "v2")
	if r.File.DocumentID != mine.File.DocumentID || r.File.Version != 2 || inTrash(mine.File.DocumentID) {
		t.Fatalf("own save pattern: %+v", r.File)
	}
}

// The space turns read-only during an office session: the session's saves
// and its end are accepted and kept, and become the version as soon as
// writing is allowed again.
func TestOfficeWorkKeptWhileReadOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w := wopiAs(f.alice)
	doc := f.put(t, f.alice, f.home.ID, "/r.docx", docx("start")).File.DocumentID
	noErr(t, f.svc.LockOffice(f.ctx, w, doc, "L1", ""))
	ck(f.svc.SaveOffice(f.ctx, w, doc, "L1", strings.NewReader(docx("one")), false))

	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteReadOnly}))
	ck(f.svc.SaveOffice(f.ctx, w, doc, "L1", strings.NewReader(docx("two")), false))
	noErr(t, f.svc.UnlockOffice(f.ctx, w, doc, "L1"))
	if v, k := f.versionOf(t, doc), f.keptWork(t, doc); v != 1 || k != 1 {
		t.Fatalf("read-only: version %d, kept sessions %d", v, k)
	}
	rd := ck(f.svc.OpenOfficeFile(f.ctx, w, doc))
	b, _ := io.ReadAll(rd)
	rd.Close()
	if string(b) != docx("two") {
		t.Fatalf("kept working copy: %q", b)
	}

	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteOpen}))
	if v, k := f.versionOf(t, doc), f.keptWork(t, doc); v != 2 || k != 0 {
		t.Fatalf("open again: version %d, kept sessions %d", v, k)
	}
	if got := ck(f.readDoc(f.alice, doc)); got != docx("two") {
		t.Fatalf("content %q", got)
	}
	if s := f.str(t, `SELECT source || ' ' || created_by::text FROM document_versions WHERE document_id = $1 AND version = 2`, doc); s != "office "+f.alice.UserID {
		t.Fatalf("version 2: %s", s)
	}
}

// The document goes to the trash during an office session: saves and the end
// are kept, the restore from the trash makes the version.
func TestOfficeWorkKeptInTrash(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w := wopiAs(f.alice)
	r := f.put(t, f.alice, f.home.ID, "/r.docx", docx("start"))
	doc := r.File.DocumentID
	noErr(t, f.svc.LockOffice(f.ctx, w, doc, "L1", ""))
	ck(f.svc.SaveOffice(f.ctx, w, doc, "L1", strings.NewReader(docx("one")), false))

	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, r.File.LinkID))
	ck(f.svc.SaveOffice(f.ctx, w, doc, "L1", strings.NewReader(docx("two")), false))
	noErr(t, f.svc.UnlockOffice(f.ctx, w, doc, "L1"))
	if v, k := f.versionOf(t, doc), f.keptWork(t, doc); v != 1 || k != 1 {
		t.Fatalf("in the trash: version %d, kept sessions %d", v, k)
	}
	wantKind(t, f.svc.LockOffice(f.ctx, w, doc, "L2", ""), core.ErrNotFound) // no new session in the trash

	d := ck(f.svc.RestoreDocument(f.ctx, f.alice, doc))
	if d.Version != 2 || f.keptWork(t, doc) != 0 {
		t.Fatalf("restored: version %d, kept sessions %d", d.Version, f.keptWork(t, doc))
	}
	if got := ck(f.readDoc(f.alice, doc)); got != docx("two") {
		t.Fatalf("content %q", got)
	}
}

// Housekeeping goes on past a session it can't end now, and ends it later.
func TestOfficeExpiryGoesOnPastKeptWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w := wopiAs(f.alice)
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	kept := f.put(t, f.alice, f.home.ID, "/kept.docx", docx("start")).File.DocumentID
	done := f.put(t, f.alice, work.ID, "/done.docx", docx("start")).File.DocumentID
	for _, id := range []string{kept, done} {
		noErr(t, f.svc.LockOffice(f.ctx, w, id, "L", ""))
		ck(f.svc.SaveOffice(f.ctx, w, id, "L", strings.NewReader(docx("before the crash")), false))
	}
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteReadOnly}))
	_, err := f.svc.DB.Exec(f.ctx, `UPDATE office_sessions SET expires_at = now() - interval '1 second'`)
	noErr(t, err)

	if n, err := f.svc.ExpireOfficeSessions(f.ctx); err != nil || n != 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	if f.versionOf(t, done) != 2 || f.versionOf(t, kept) != 1 || f.keptWork(t, kept) != 1 {
		t.Fatalf("after expiry: done v%d, kept v%d with %d sessions", f.versionOf(t, done), f.versionOf(t, kept), f.keptWork(t, kept))
	}
	if n, err := f.svc.ExpireOfficeSessions(f.ctx); err != nil || n != 0 { // the next round: still kept, no error
		t.Fatalf("second round: %d %v", n, err)
	}
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteOpen}))
	if f.versionOf(t, kept) != 2 || f.keptWork(t, kept) != 0 {
		t.Fatalf("open again: kept v%d", f.versionOf(t, kept))
	}
}

// Kept work is never dropped by a new lock: while writing is off nobody
// starts a session, and once it is back the next editor starts from it.
func TestOfficeLockOverKeptWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w := wopiAs(f.alice)
	doc := f.put(t, f.alice, f.home.ID, "/r.docx", docx("start")).File.DocumentID
	noErr(t, f.svc.LockOffice(f.ctx, w, doc, "L1", ""))
	ck(f.svc.SaveOffice(f.ctx, w, doc, "L1", strings.NewReader(docx("kept")), false))
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteReadOnly}))
	noErr(t, f.svc.UnlockOffice(f.ctx, w, doc, "L1"))

	wantKind(t, f.svc.LockOffice(f.ctx, w, doc, "L2", ""), core.ErrForbidden)
	if f.keptWork(t, doc) != 1 {
		t.Fatal("a refused lock dropped the kept work")
	}
	// writing comes back without the settings applying the work (a direct
	// change): the next lock makes it the version before the new session
	_, err := f.svc.DB.Exec(f.ctx, `UPDATE spaces SET write_policy = 'open' WHERE id = $1`, f.home.ID)
	noErr(t, err)
	noErr(t, f.svc.LockOffice(f.ctx, w, doc, "L2", ""))
	if v := f.versionOf(t, doc); v != 2 {
		t.Fatalf("version %d", v)
	}
	if lock := ck(f.svc.OfficeLockOf(f.ctx, w, doc)); lock != "L2" {
		t.Fatalf("lock %q", lock)
	}
	rd := ck(f.svc.OpenOfficeFile(f.ctx, w, doc))
	b, _ := io.ReadAll(rd)
	rd.Close()
	if string(b) != docx("kept") {
		t.Fatalf("the new session starts from %q", b)
	}
}

// Keeping saves is only for a session that was open: without one, or without
// write held at all, a save is refused as before.
func TestOfficeSaveRefusedWithoutSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w := wopiAs(f.alice)
	r := f.put(t, f.alice, f.home.ID, "/r.docx", docx("start"))
	doc := r.File.DocumentID
	ck(f.svc.SetGrant(f.ctx, f.alice, f.home.ID, "bob", "", "viewer"))

	// a viewer can't save, not even with the lock of a running session
	noErr(t, f.svc.LockOffice(f.ctx, w, doc, "L1", ""))
	_, err := f.svc.SaveOffice(f.ctx, wopiAs(f.bob), doc, "L1", strings.NewReader(docx("bob")), false)
	wantKind(t, err, core.ErrForbidden)
	noErr(t, f.svc.UnlockOffice(f.ctx, w, doc, "L1"))

	// read-only, no session
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteReadOnly}))
	_, err = f.svc.SaveOffice(f.ctx, w, doc, "L2", strings.NewReader(docx("late")), false)
	wantKind(t, err, core.ErrForbidden)
	// in the trash, no session
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteOpen}))
	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, r.File.LinkID))
	_, err = f.svc.SaveOffice(f.ctx, w, doc, "L3", strings.NewReader(docx("late")), false)
	wantKind(t, err, core.ErrNotFound) // no session: a trashed document is not there for office

	if n := f.count(t, `SELECT count(*) FROM office_sessions WHERE document_id = $1`, doc); n != 0 || f.versionOf(t, doc) != 1 {
		t.Fatalf("sessions %d, version %d", n, f.versionOf(t, doc))
	}
}

// Restoring a version is a write to that document: a single-file grant with
// write is enough; a document in the trash is not changed.
func TestRestoreVersionRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	allowSharing(t, f, f.home.ID)
	r := f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	f.put(t, f.alice, f.home.ID, "/a.txt", "two")
	id := r.File.DocumentID

	ck(f.svc.SetDocumentGrant(f.ctx, f.alice, id, "bob", "", "", "view"))
	_, err := f.svc.RestoreVersion(f.ctx, f.bob, id, 1)
	wantKind(t, err, core.ErrForbidden)
	ck(f.svc.SetDocumentGrant(f.ctx, f.alice, id, "bob", "", "", "view", "write"))
	if d := ck(f.svc.RestoreVersion(f.ctx, f.bob, id, 1)); d.Version != 3 {
		t.Fatalf("restored by a file grant: version %d", d.Version)
	}
	if got := ck(f.readDoc(f.alice, id)); got != "one" {
		t.Fatalf("content %q", got)
	}

	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, r.File.LinkID))
	_, err = f.svc.RestoreVersion(f.ctx, f.alice, id, 2)
	wantKind(t, err, core.ErrInvalid)
	if v := f.versionOf(t, id); v != 3 {
		t.Fatalf("a document in the trash got version %d", v)
	}
}

// A drop link only adds files: it is made and used in an append-only space,
// and stops where adding stops.
func TestDropLinkInAppendOnlySpace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	on := true
	ck(f.svc.UpdateSettings(f.ctx, admin, core.SettingsUpdate{PublicLinks: &on}))
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{AllowDropLinks: true, WritePolicy: core.WriteAppendOnly}))
	_, tok := ck2(f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "drop"}))
	a, _ := ck2(f.svc.OpenShare(f.ctx, tok, "", "", nil))
	noErr(t, f.svc.ShareUpload(f.ctx, a, "in.txt", strings.NewReader("dropped")))
	if got := f.read(t, f.alice, f.home.ID, "/in.txt"); got != "dropped" {
		t.Fatalf("dropped file: %q", got)
	}

	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{AllowDropLinks: true, WritePolicy: core.WriteReadOnly}))
	_, _, err := f.svc.CreateShareLink(f.ctx, f.alice, core.NewShareLink{SpaceID: f.home.ID, Kind: "drop"})
	wantKind(t, err, core.ErrForbidden)
	_, _, err = f.svc.OpenShare(f.ctx, tok, "", "", nil)
	wantKind(t, err, core.ErrNotFound)
}

// An upload batch needs add or write: what is written is checked per file.
func TestCreateImportWithAdd(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	key := func(perms ...string) *core.Principal {
		_, token := ck2(f.svc.CreateAPIKey(f.ctx, f.alice, "x", perms, []string{f.home.ID}, nil))
		return ck(f.svc.APIKeyPrincipal(f.ctx, token))
	}
	ck(f.svc.CreateImport(f.ctx, key("view", "add"), f.home.ID, "api", ""))
	_, err := f.svc.CreateImport(f.ctx, key("view"), f.home.ID, "api", "")
	wantKind(t, err, core.ErrForbidden)

	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteAppendOnly}))
	ck(f.svc.CreateImport(f.ctx, f.alice, f.home.ID, "web", ""))
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteReadOnly}))
	_, err = f.svc.CreateImport(f.ctx, f.alice, f.home.ID, "web", "")
	wantKind(t, err, core.ErrForbidden)
}
