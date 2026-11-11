package core_test

import (
	"io"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/blob"
	"github.com/tildoc/tildoc/internal/core"
)

const fakeURL = "http://plugin.invalid"

func installFake(t *testing.T, f *fixture, access string, changes ...string) *core.Principal {
	t.Helper()
	noErr(t, f.svc.Plugins.Register(core.PluginManifest{Name: "fake", Version: "1", Priority: 10, Access: access, Changes: changes, URL: fakeURL}))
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
	_, err := f.svc.OpenFile(f.ctx, f.alice, doc.File)
	wantKind(t, err, core.ErrHeld)
	_, _, err = f.svc.OpenDocument(f.ctx, f.alice, doc.File.DocumentID, 0, "", false)
	wantKind(t, err, core.ErrHeld)
	_, _, err = f.svc.DocumentText(f.ctx, f.alice, doc.File.DocumentID)
	wantKind(t, err, core.ErrHeld)
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, doc.File.DocumentID)); d.Access != "held" {
		t.Fatalf("access %q", d.Access)
	}

	jobs := claim(t, f, 1)
	if p := ck(f.svc.AuthorizeStep(f.ctx, jobs[0].ID, jobs[0].ReplyToken)); p != "fake" {
		t.Fatalf("plugin %q", p)
	}
	_, err = f.svc.AuthorizeStep(f.ctx, jobs[0].ID, "wrong")
	wantKind(t, err, core.ErrUnauthorized)
	rc := ck(f.svc.OpenStepBlob(doc.File.SHA256)) // handed over past the hold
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
	_, err = f.svc.AuthorizeStep(f.ctx, jobs[0].ID, jobs[0].ReplyToken) // its one use is over
	wantKind(t, err, core.ErrUnauthorized)

	rd := ck(f.svc.OpenFile(f.ctx, f.alice, doc.File))
	rd.Close()
	d := ck(f.svc.GetDocument(f.ctx, f.alice, doc.File.DocumentID))
	if d.Access != "open" || len(d.Tags) != 1 || d.Tags[0].Name != "Rechnung" {
		t.Fatalf("after release %+v", d)
	}
	if n := f.count(t, `SELECT count(*) FROM document_tags WHERE source='fake'`); n != 1 {
		t.Fatalf("tag source: %d", n)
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
	if len(l) != 1 || l[0].Name != "fake" || l[0].MayOptOut {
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

	// its output never lands on top of a version it has not seen
	seen := f.put(t, f.alice, f.home.ID, "/seen.txt", "seen by the plugin")
	late := claim(t, f, 1)
	f.put(t, f.alice, f.home.ID, "/seen.txt", "changed meanwhile")
	noErr(t, f.svc.AddStepVersion(f.ctx, "fake", late[0].ID, strings.NewReader("output for the old content")))
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, seen.File.DocumentID)); d.Version != 2 || f.read(t, f.alice, f.home.ID, "/seen.txt") != "changed meanwhile" {
		t.Fatalf("plugin output over a newer version: version %d", d.Version)
	}
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", late[0].ID, core.StepChanges{}))

	// only what it declared
	text := "x"
	wantKind(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Text: &text}), core.ErrForbidden)
	wantKind(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Access: "blocked"}), core.ErrForbidden)

	// a space frozen for plugins stays as it is, and its version stays
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{PluginWritePolicy: core.WriteFrozen}))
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
	// people are limited separately: they still write there
	if r := f.put(t, f.alice, f.home.ID, "/a.txt", "written by a person"); !r.NewVersion {
		t.Fatalf("people in a space frozen for plugins: %+v", r)
	}
}

func TestPluginManifests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, m := range []core.PluginManifest{
		{Name: "Bad Name", Access: core.AccessOpen, URL: fakeURL},
		{Name: "x", Access: "maybe", URL: fakeURL},
		{Name: "x", Access: core.AccessOpen},
		{Name: "x", Access: core.AccessOpen, URL: fakeURL, Changes: []string{"everything"}},
		{Name: "x", Access: core.AccessOpen, URL: "ftp://x"},
	} {
		if f.svc.Plugins.Register(m) == nil {
			t.Errorf("accepted %+v", m)
		}
	}
}

// markDone records a finished step, as a plugin would.
func markDone(t *testing.T, f *fixture, sha blob.SHA256) {
	t.Helper()
	_, err := f.svc.DB.Exec(f.ctx, `INSERT INTO blob_steps(sha256, plugin, status) VALUES($1, 'fake', 'done')
		ON CONFLICT (sha256, plugin) DO UPDATE SET status='done'`, sha[:])
	noErr(t, err)
}

func TestPluginOnlyOfferedWhereItApplies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := installFake(t, f, core.AccessOpen, core.ChangeText, core.ChangeVariant, core.ChangeFacts)
	a := f.put(t, f.alice, f.home.ID, "/a.pdf", "%PDF same")
	other := ck(f.svc.CreateSpace(f.ctx, f.alice, "zweite", "", ""))
	f.put(t, f.alice, other.ID, "/a.pdf", "%PDF same")

	// one space opting out is not enough; all of them is
	noErr(t, f.svc.SetSpacePluginOptOut(f.ctx, f.alice, f.home.ID, "fake", true))
	jobs := claim(t, f, 1)
	noErr(t, f.svc.FailStep(f.ctx, "fake", jobs[0].ID, "", true))
	noErr(t, f.svc.SetSpacePluginOptOut(f.ctx, f.alice, other.ID, "fake", true))
	claim(t, f, 0)
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, a.File.DocumentID)); d.Status != core.StatusUnsupported {
		t.Fatalf("status %s", d.Status)
	}

	// back in: it runs now, and says it is a rerun
	noErr(t, f.svc.SetSpacePluginOptOut(f.ctx, f.alice, f.home.ID, "fake", false))
	jobs = claim(t, f, 1)
	if !jobs[0].Force {
		t.Fatalf("%+v", jobs[0])
	}

	// variants, facts and text go through the same job
	v := ck(f.svc.AddStepVariant(f.ctx, "fake", jobs[0].ID, core.Derivation{Kind: "better", Description: "d", ProvidesText: true}, "", strings.NewReader("%PDF variant")))
	_, err := f.svc.AddStepVariant(f.ctx, "fake", jobs[0].ID, core.Derivation{Kind: "x"}, strings.Repeat("a", 64), strings.NewReader("y"))
	wantKind(t, err, core.ErrInvalid)
	text := "found words"
	noErr(t, f.svc.CompleteStep(f.ctx, "fake", jobs[0].ID, core.StepChanges{Status: core.StatusPartial, Text: &text, Facts: []core.Fact{{Label: "fact.kind", Value: "kind.x"}}}))
	d := ck(f.svc.GetDocument(f.ctx, f.alice, a.File.DocumentID))
	if d.Status != core.StatusPartial || !d.HasText || len(d.Variants) != 1 || d.Variants[0].SHA256 != v || !d.Variants[0].SearchText || len(d.Facts) != 1 {
		t.Fatalf("%+v", d)
	}
	rc, _ := ck3(f.svc.OpenDocument(f.ctx, f.alice, a.File.DocumentID, 0, "better", false))
	rc.Close()

	// settings: only what the plugin offers
	noErr(t, f.svc.PublishPluginSettings(f.ctx, "fake", []core.SettingDef{{Key: "lang", Type: "select", Options: []string{"eng"}, Default: "eng"}}))
	noErr(t, f.svc.UpdatePlugin(f.ctx, admin, "fake", core.PluginUpdate{Settings: map[string]any{"lang": "eng"}}))
	wantKind(t, f.svc.UpdatePlugin(f.ctx, admin, "fake", core.PluginUpdate{Settings: map[string]any{"lang": "xxx"}}), core.ErrInvalid)
	wantKind(t, f.svc.UpdatePlugin(f.ctx, admin, "fake", core.PluginUpdate{Settings: map[string]any{"other": "x"}}), core.ErrInvalid)
}

func ck3[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

func TestVariantsGetTheirOwnJobs(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := session(t, f.svc, "admin", "supersecret")
	on := true
	for _, m := range []core.PluginManifest{
		{Name: "reader", Priority: 50, Access: core.AccessOpen, Changes: []string{core.ChangeText}, ProcessVariants: true, URL: fakeURL},
		{Name: "maker", Priority: 100, Access: core.AccessOpen, Changes: []string{core.ChangeVariant}, URL: fakeURL},
	} {
		noErr(t, f.svc.Plugins.Register(m))
	}
	noErr(t, f.svc.SyncPlugins(f.ctx))
	noErr(t, f.svc.UpdatePlugin(f.ctx, admin, "reader", core.PluginUpdate{Enabled: &on}))
	noErr(t, f.svc.UpdatePlugin(f.ctx, admin, "maker", core.PluginUpdate{Enabled: &on}))
	doc := f.put(t, f.alice, f.home.ID, "/scan.pdf", "%PDF scan")

	// the original first
	jobs := ck(f.svc.ClaimSteps(f.ctx, "reader", 5))
	if len(jobs) != 1 || jobs[0].VariantOf != "" {
		t.Fatalf("%+v", jobs)
	}
	own := "text of the original"
	noErr(t, f.svc.CompleteStep(f.ctx, "reader", jobs[0].ID, core.StepChanges{Text: &own}))

	// then the plugin that makes a variant, which gets no job for it itself
	mk := ck(f.svc.ClaimSteps(f.ctx, "maker", 5))
	if len(mk) != 1 {
		t.Fatalf("%+v", mk)
	}
	v := ck(f.svc.AddStepVariant(f.ctx, "maker", mk[0].ID, core.Derivation{Kind: "better", ProvidesText: true}, "", strings.NewReader("%PDF variant")))
	noErr(t, f.svc.CompleteStep(f.ctx, "maker", mk[0].ID, core.StepChanges{}))
	if more := ck(f.svc.ClaimSteps(f.ctx, "maker", 5)); len(more) != 0 {
		t.Fatalf("maker got its own output: %+v", more)
	}

	// until the variant's text exists, the original's stands
	if text, _ := ck2(f.svc.DocumentText(f.ctx, f.alice, doc.File.DocumentID)); text != own {
		t.Fatalf("text %q", text)
	}
	jobs = ck(f.svc.ClaimSteps(f.ctx, "reader", 5))
	if len(jobs) != 1 || jobs[0].SHA256 != v.Hex() || jobs[0].VariantOf != doc.File.SHA256.Hex() {
		t.Fatalf("%+v", jobs)
	}
	better := "text of the variant"
	noErr(t, f.svc.CompleteStep(f.ctx, "reader", jobs[0].ID, core.StepChanges{Text: &better}))
	if text, _ := ck2(f.svc.DocumentText(f.ctx, f.alice, doc.File.DocumentID)); text != better {
		t.Fatalf("text %q", text)
	}
	if h := f.hits(t, f.alice, core.SearchQuery{Q: "variant"}); len(h) != 1 {
		t.Fatalf("search: %d", len(h))
	}
	if more := ck(f.svc.ClaimSteps(f.ctx, "reader", 5)); len(more) != 0 {
		t.Fatalf("processed twice: %+v", more)
	}
}
