package core_test

import (
	"io"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

const fakeToken = "fake-plugin-token-with-enough-characters"

func installFake(t *testing.T, f *fixture, access string, changes ...string) *core.Principal {
	t.Helper()
	noErr(t, f.svc.Plugins.Register(core.PluginManifest{Name: "fake", Version: "1", Priority: 10, Access: access, Changes: changes, Token: fakeToken}))
	noErr(t, f.svc.SyncPlugins(f.ctx))
	admin := session(t, f.svc, "admin", "supersecret")
	on := true
	noErr(t, f.svc.UpdatePlugin(f.ctx, admin, "fake", core.PluginUpdate{Enabled: &on}))
	return admin
}

func claim(t *testing.T, f *fixture, want int) []core.StepJob {
	t.Helper()
	jobs := ck(f.svc.ClaimSteps(f.ctx, "fake", 10))
	if len(jobs) != want {
		t.Fatalf("claimed %d jobs, want %d", len(jobs), want)
	}
	return jobs
}

func TestPluginHoldAndRelease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put(t, f.alice, f.home.ID, "/old.txt", "before the plugin")
	_, err := f.svc.DB.Exec(f.ctx, `UPDATE blob_steps SET status='done'`) // OCR has finished
	noErr(t, err)
	installFake(t, f, core.AccessHold, core.ChangeAccess, core.ChangeTags, core.ChangeText)

	// what exists is processed but stays readable
	old := f.read(t, f.alice, f.home.ID, "/old.txt")
	if old != "before the plugin" {
		t.Fatalf("old file: %q", old)
	}
	for _, j := range claim(t, f, 1) {
		noErr(t, f.svc.CompleteStep(f.ctx, "fake", j.ID, core.StepChanges{}))
	}

	// new content is held everywhere
	doc := f.put(t, f.alice, f.home.ID, "/new.txt", "findme secretword")
	_, err = f.svc.OpenFile(f.ctx, f.alice, doc.File)
	wantKind(t, err, core.ErrHeld)
	_, _, err = f.svc.OpenDocument(f.ctx, f.alice, doc.File.DocumentID, 0, "", false)
	wantKind(t, err, core.ErrHeld)
	_, _, err = f.svc.DocumentText(f.ctx, f.alice, doc.File.DocumentID)
	wantKind(t, err, core.ErrHeld)
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, doc.File.DocumentID)); d.Access != "held" {
		t.Fatalf("access %q", d.Access)
	}

	// its turn comes first: OCR waits
	if n := f.count(t, `SELECT count(*) FROM blob_steps WHERE plugin='tildoc-ocr' AND status='waiting'`); n != 1 {
		t.Fatalf("OCR rows waiting: %d", n)
	}

	jobs := claim(t, f, 1)
	rc := ck(f.svc.OpenStepContent(f.ctx, "fake", jobs[0].ID)) // the plugin reads past the hold
	b, err := io.ReadAll(rc)
	noErr(t, err)
	rc.Close()
	if string(b) != "findme secretword" {
		t.Fatalf("content %q", b)
	}
	text := "findme secretword from the plugin"
	c := core.StepChanges{Text: &text}
	c.Tags.Add = []string{"Rechnung"}
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, c))

	rd := ck(f.svc.OpenFile(f.ctx, f.alice, doc.File))
	rd.Close()
	d := ck(f.svc.GetDocument(f.ctx, f.alice, doc.File.DocumentID))
	if d.Access != "open" || len(d.Tags) != 1 || d.Tags[0].Name != "Rechnung" {
		t.Fatalf("after release %+v", d)
	}
	if n := f.count(t, `SELECT count(*) FROM document_tags WHERE source='fake'`); n != 1 {
		t.Fatalf("tag source: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM blob_steps WHERE plugin='tildoc-ocr' AND status='pending'`); n != 1 {
		t.Fatalf("OCR did not start after the plugin: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM audit_events WHERE action='plugin.result' AND actor='plugin:fake'`); n != 2 {
		t.Fatalf("audit entries: %d", n)
	}

	// a copy of the same content in another space gets the result without a run
	other := ck(f.svc.CreateSpace(f.ctx, f.alice, "zweite", "", ""))
	copied := f.put(t, f.alice, other.ID, "/same.txt", "findme secretword")
	claim(t, f, 0)
	if tags := ck(f.svc.GetDocument(f.ctx, f.alice, copied.File.DocumentID)).Tags; len(tags) != 1 {
		t.Fatalf("copy tags %+v", tags)
	}
}

func TestPluginBlockOptOutAndRelease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := installFake(t, f, core.AccessHold, core.ChangeAccess)

	bad := f.put(t, f.alice, f.home.ID, "/bad.txt", "evil")
	jobs := claim(t, f, 1)
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Access: "blocked", Reason: "test"}))
	_, err := f.svc.OpenFile(f.ctx, f.alice, bad.File)
	wantKind(t, err, core.ErrBlocked)
	wantKind(t, f.svc.ReleaseDocument(f.ctx, f.alice, bad.File.DocumentID), core.ErrInvalid) // only holds can be released

	// the same content in a space that opted out is readable: no effect across spaces
	other := ck(f.svc.CreateSpace(f.ctx, f.alice, "zweite", "", ""))
	noErr(t, f.svc.SetSpacePluginOptOut(f.ctx, f.alice, other.ID, "fake", true))
	there := f.put(t, f.alice, other.ID, "/bad.txt", "evil")
	rd := ck(f.svc.OpenFile(f.ctx, f.alice, there.File))
	rd.Close()

	// enforced by the server: the opt-out stops counting and can't be set
	off := false
	noErr(t, f.svc.UpdatePlugin(f.ctx, admin, "fake", core.PluginUpdate{SpacesMayOptOut: &off}))
	_, err = f.svc.OpenFile(f.ctx, f.alice, there.File)
	wantKind(t, err, core.ErrBlocked)
	wantKind(t, f.svc.SetSpacePluginOptOut(f.ctx, f.alice, f.home.ID, "fake", true), core.ErrForbidden)
	l := ck(f.svc.ListSpacePlugins(f.ctx, f.alice, f.home.ID))
	if len(l) != 2 || l[0].Name != "fake" || l[0].MayOptOut {
		t.Fatalf("space plugins %+v", l)
	}

	// a holding plugin that fails keeps the file held and nothing else runs
	held := f.put(t, f.alice, f.home.ID, "/held.txt", "unknown")
	jobs = claim(t, f, 1)
	noErr(t, f.svc.FailStep(f.ctx, "fake", jobs[0].ID, "scanner down", false))
	_, err = f.svc.OpenFile(f.ctx, f.alice, held.File)
	wantKind(t, err, core.ErrHeld)
	noErr(t, f.svc.ReleaseDocument(f.ctx, f.alice, held.File.DocumentID))
	rd = ck(f.svc.OpenFile(f.ctx, f.alice, held.File))
	rd.Close()

	// disabling a plugin ends what it held or blocked
	no := false
	noErr(t, f.svc.UpdatePlugin(f.ctx, admin, "fake", core.PluginUpdate{Enabled: &no}))
	rd = ck(f.svc.OpenFile(f.ctx, f.alice, bad.File))
	rd.Close()

	// only an admin
	wantKind(t, f.svc.UpdatePlugin(f.ctx, f.alice, "fake", core.PluginUpdate{Enabled: &no}), core.ErrForbidden)
	_, err = f.svc.ListPlugins(f.ctx, f.alice)
	wantKind(t, err, core.ErrForbidden)
}

func TestPluginFollowsTheRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	installFake(t, f, core.AccessOpen, core.ChangeTags, core.ChangeVersion)
	doc := f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	rd := ck(f.svc.OpenFile(f.ctx, f.alice, doc.File)) // open: readable meanwhile
	rd.Close()
	jobs := claim(t, f, 1)

	// only what it declared
	text := "x"
	wantKind(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Text: &text}), core.ErrForbidden)
	wantKind(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Access: "blocked"}), core.ErrForbidden)

	// a frozen space stays as it is, and its version stays
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteFrozen}))
	noErr(t, f.svc.AddStepVersion(f.ctx, "fake", jobs[0].ID, strings.NewReader("changed")))
	c := core.StepChanges{}
	c.Tags.Add = []string{"Neu"}
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, c))
	d := ck(f.svc.GetDocument(f.ctx, f.alice, doc.File.DocumentID))
	if d.Version != 1 || len(d.Tags) != 0 {
		t.Fatalf("frozen space changed: %+v", d)
	}
	_, err := f.svc.ClaimSteps(f.ctx, "nobody", 1)
	wantKind(t, err, core.ErrNotFound)
	if _, known := f.svc.Plugins.ByToken("wrong"); known {
		t.Fatal("unknown token accepted")
	}
	if m, known := f.svc.Plugins.ByToken(fakeToken); !known || m.Name != "fake" {
		t.Fatal("token not found")
	}
}

func TestPluginManifests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, m := range []core.PluginManifest{
		{Name: "Bad Name", Access: core.AccessOpen, Token: fakeToken},
		{Name: "x", Access: "maybe", Token: fakeToken},
		{Name: "x", Access: core.AccessOpen, Token: "short"},
		{Name: "x", Access: core.AccessOpen, Token: fakeToken, Changes: []string{"everything"}},
		{Name: "x", Access: core.AccessOpen, Token: fakeToken, URL: "ftp://x"},
		{Name: core.PluginOCR, Access: core.AccessOpen, Token: fakeToken},
	} {
		if f.svc.Plugins.Register(m) == nil {
			t.Errorf("accepted %+v", m)
		}
	}
	// OCR is preinstalled and preenabled, and follows the same definition
	admin := session(t, f.svc, "admin", "supersecret")
	l := ck(f.svc.ListPlugins(f.ctx, admin))
	if len(l) != 1 || l[0].Name != core.PluginOCR || !l[0].Enabled || !l[0].Builtin || l[0].Access != core.AccessOpen {
		t.Fatalf("plugins %+v", l)
	}
}
