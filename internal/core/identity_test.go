package core_test

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

// The continuation rule, one step per row of its table (Decision 48): which
// act makes a new document, which a new version, which changes nothing.
func TestContinuationRule(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sp := f.home.ID
	root := ck(f.svc.FolderByPath(f.ctx, f.alice, sp, nil))
	_, sec := ck2(f.svc.CreateAccessKey(f.ctx, f.alice, "dav", "", false, nil))
	dav := ck(f.svc.AuthenticateAppPassword(f.ctx, "alice", sec)) // a file protocol client
	file := func(path string) *core.FileInfo {
		t.Helper()
		return ck(f.svc.FileByPath(f.ctx, f.alice, sp, ck(core.SplitPath(path))))
	}
	same := func(what string, got *core.FileInfo, doc string, version int) {
		t.Helper()
		if got.DocumentID != doc || got.Version != version {
			t.Fatalf("%s: document %s version %d, want %s version %d", what, got.DocumentID, got.Version, doc, version)
		}
	}

	a := f.put(t, f.alice, sp, "/a.txt", "one")
	if !a.NewDocument || a.File.Version != 1 {
		t.Fatalf("upload to a new path: %+v", a)
	}
	doc := a.File.DocumentID
	if r := f.put(t, f.alice, sp, "/a.txt", "two"); !r.NewVersion || r.NewDocument {
		t.Fatalf("upload to an existing path: %+v", r)
	}
	same("upload to an existing path", file("/a.txt"), doc, 2)
	if r := f.put(t, f.alice, sp, "/a.txt", "two"); r.NewVersion || r.NewDocument {
		t.Fatalf("the same content again: %+v", r)
	}
	if r := f.put(t, f.alice, sp, "/b.txt", "two"); !r.NewDocument || r.NewBlob || r.File.DocumentID == doc {
		t.Fatalf("identical content at another path: %+v", r)
	}

	// file protocols: delete + recreate is a save
	noErr(t, f.svc.DeleteLink(f.ctx, dav, a.File.LinkID))
	if r := f.put(t, dav, sp, "/a.txt", "three"); !r.NewVersion || r.NewDocument {
		t.Fatalf("delete and recreate through a file protocol: %+v", r)
	}
	same("delete and recreate", file("/a.txt"), doc, 3)
	// file protocols: temporary file renamed over the target is a save
	tmp := f.put(t, dav, sp, "/a.txt.part", "four")
	ck(f.svc.MoveLink(f.ctx, dav, tmp.File.LinkID, "", "a.txt", true))
	same("temporary file renamed over", file("/a.txt"), doc, 4)
	if _, err := f.svc.FileByPath(f.ctx, f.alice, sp, []string{"a.txt.part"}); err == nil {
		t.Fatal("the temporary file is still there")
	}
	// the web UI deleting and uploading again starts a new document
	gone := f.put(t, f.alice, sp, "/web.txt", "x")
	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, gone.File.LinkID))
	if r := f.put(t, f.alice, sp, "/web.txt", "y"); !r.NewDocument {
		t.Fatalf("delete and upload again in the web UI: %+v", r)
	}

	// rename and move: the document, untouched
	link := file("/a.txt").LinkID
	ck(f.svc.MoveLink(f.ctx, f.alice, link, "", "renamed.txt", false))
	same("rename", file("/renamed.txt"), doc, 4)
	dir := ck(f.svc.Mkdir(f.ctx, f.alice, root.ID, "dir"))
	ck(f.svc.MoveLink(f.ctx, f.alice, link, dir.ID, "", false))
	same("move", file("/dir/renamed.txt"), doc, 4)

	// copy: a document of its own with one version
	cp := ck(f.svc.CopyLink(f.ctx, f.alice, link, root.ID, "copy.txt", false))
	if cp.DocumentID == doc || cp.Version != 1 {
		t.Fatalf("copy: %+v", cp)
	}
	same("the original after a copy", file("/dir/renamed.txt"), doc, 4)
	// file protocols: copy + delete of the source is a rename
	cp2 := ck(f.svc.CopyLink(f.ctx, dav, link, root.ID, "s3-renamed.txt", false))
	if cp2.DocumentID == doc {
		t.Fatal("a copy through a file protocol must be a document of its own first")
	}
	noErr(t, f.svc.DeleteLink(f.ctx, dav, link))
	same("copy and delete through a file protocol", file("/s3-renamed.txt"), doc, 4)
	link = file("/s3-renamed.txt").LinkID

	// restore: a new version of the same document
	if d := ck(f.svc.RestoreVersion(f.ctx, f.alice, doc, 1)); d.Version != 5 || d.Versions[0].RestoredFrom == nil {
		t.Fatalf("restore: %+v", d.Versions[0])
	}
	// text editor: a new version
	const client = "0190a000-0000-7000-8000-000000000001"
	ck(f.svc.AcquireEditLease(f.ctx, f.alice, doc, client, false))
	if d := ck(f.svc.SaveText(f.ctx, f.alice, doc, client, strings.NewReader("six"))); d.Version != 6 || d.Versions[0].Source != "editor" {
		t.Fatalf("editor save: %+v", d.Versions[0])
	}
	// move to another space: the document goes along
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	wroot := ck(f.svc.FolderByPath(f.ctx, f.alice, work.ID, nil))
	if m := ck(f.svc.MoveLink(f.ctx, f.alice, link, wroot.ID, "", false)); m.DocumentID != doc || m.Version != 6 || m.SpaceID != work.ID {
		t.Fatalf("move to another space: %+v", m)
	}
}

// Identity under a random sequence of acts: a model says which document
// every path must show and how many versions it has.
func TestIdentityModel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sp := f.home.ID
	root := ck(f.svc.FolderByPath(f.ctx, f.alice, sp, nil))
	type place struct{ doc, link string }
	type state struct {
		version int
		content string
	}
	places := map[string]place{} // name -> what is there
	docs := map[string]*state{}
	names := []string{"a", "b", "c", "d", "e"}
	rng := rand.New(rand.NewSource(52))
	pick := func() string { return names[rng.Intn(len(names))] }
	var log []string
	for i := 0; i < 250; i++ {
		src, dst := pick(), pick()
		from, has := places[src]
		_, taken := places[dst]
		op := rng.Intn(5)
		step := fmt.Sprintf("%d: op %d %s -> %s", i, op, src, dst)
		log = append(log, step)
		switch {
		case op == 0: // upload
			content := fmt.Sprintf("content %d", rng.Intn(6))
			r := f.put(t, f.alice, sp, "/"+src, content)
			if has {
				st := docs[from.doc]
				if st.content != content {
					st.version, st.content = st.version+1, content
				}
				if r.NewDocument || r.File.DocumentID != from.doc {
					t.Fatalf("%s: an existing path got another document\n%s", step, strings.Join(log, "\n"))
				}
			} else {
				if !r.NewDocument || docs[r.File.DocumentID] != nil {
					t.Fatalf("%s: a new path must be a new document\n%s", step, strings.Join(log, "\n"))
				}
				docs[r.File.DocumentID] = &state{1, content}
				places[src] = place{r.File.DocumentID, r.File.LinkID}
			}
		case op == 1 && has && !taken: // rename
			ck(f.svc.MoveLink(f.ctx, f.alice, from.link, "", dst, false))
			places[dst] = from
			delete(places, src)
		case op == 2 && has && !taken: // copy
			c := ck(f.svc.CopyLink(f.ctx, f.alice, from.link, root.ID, dst, false))
			if docs[c.DocumentID] != nil {
				t.Fatalf("%s: a copy must be a new document\n%s", step, strings.Join(log, "\n"))
			}
			docs[c.DocumentID] = &state{1, docs[from.doc].content}
			places[dst] = place{c.DocumentID, c.LinkID}
		case op == 3 && has && !taken: // a second place
			l := ck(f.svc.AddLink(f.ctx, f.alice, from.doc, root.ID, dst))
			places[dst] = place{from.doc, l.LinkID}
		case op == 4 && has: // delete
			noErr(t, f.svc.DeleteLink(f.ctx, f.alice, from.link))
			delete(places, src)
		}
		for name, want := range places {
			got, err := f.svc.FileByPath(f.ctx, f.alice, sp, []string{name})
			if err != nil || got.DocumentID != want.doc || got.Version != docs[want.doc].version {
				t.Fatalf("%s: %s shows %+v (%v), want document %s version %d\n%s", step, name, got, err, want.doc, docs[want.doc].version, strings.Join(log, "\n"))
			}
		}
	}
}

// Writes at the same time: every one is a version, none is lost, and a
// condition lets exactly one through.
func TestConcurrentWrites(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sp := f.home.ID
	const n = 8
	run := func(fn func(i int) error) []error {
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = fn(i)
			}()
		}
		wg.Wait()
		return errs
	}
	put := func(path, content string, opt core.PutOptions) (*core.PutResult, error) {
		opt.Protocol, opt.CreateParents = "api", true
		return f.svc.PutFile(f.ctx, f.alice, sp, ck(core.SplitPath(path)), strings.NewReader(content), opt)
	}

	// one path, n different contents: n new versions without a gap
	a := f.put(t, f.alice, sp, "/a.txt", "start")
	for i, err := range run(func(i int) error {
		_, err := put("/a.txt", fmt.Sprintf("writer %d", i), core.PutOptions{})
		return err
	}) {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}
	d := ck(f.svc.GetDocument(f.ctx, f.alice, a.File.DocumentID))
	if d.Version != n+1 || len(d.Versions) != n+1 {
		t.Fatalf("after %d writers: version %d, %d versions", n, d.Version, len(d.Versions))
	}
	for i, v := range d.Versions { // newest first
		if v.Version != n+1-i {
			t.Fatalf("version numbers have a gap: %+v", d.Versions)
		}
	}

	// the same condition for all: exactly one write gets through
	etag := ck(f.svc.FileByPath(f.ctx, f.alice, sp, []string{"a.txt"})).ETag()
	won := 0
	for i, err := range run(func(i int) error {
		_, err := put("/a.txt", fmt.Sprintf("conditional %d", i), core.PutOptions{IfMatch: etag})
		return err
	}) {
		switch {
		case err == nil:
			won++
		case core.KindOf(err) != core.ErrPrecondition:
			t.Fatalf("conditional writer %d: %v", i, err)
		}
	}
	if won != 1 {
		t.Fatalf("%d conditional writes got through, want 1", won)
	}

	// one new path, n creators: one document
	created := make([]bool, n)
	for i, err := range run(func(i int) error {
		r, err := put("/new.txt", fmt.Sprintf("creator %d", i), core.PutOptions{})
		if err == nil {
			created[i] = r.NewDocument
		}
		return err
	}) {
		if err != nil {
			t.Fatalf("creator %d: %v", i, err)
		}
	}
	docsMade := 0
	for _, c := range created {
		if c {
			docsMade++
		}
	}
	nd := ck(f.svc.GetDocument(f.ctx, f.alice, ck(f.svc.FileByPath(f.ctx, f.alice, sp, []string{"new.txt"})).DocumentID))
	if docsMade != 1 || nd.Version != n {
		t.Fatalf("%d documents made at one path, version %d (want 1 and %d)", docsMade, nd.Version, n)
	}

	// create-only: one wins, the others are told
	won = 0
	for i, err := range run(func(i int) error {
		_, err := put("/once.txt", fmt.Sprintf("once %d", i), core.PutOptions{CreateOnly: true})
		return err
	}) {
		switch {
		case err == nil:
			won++
		case core.KindOf(err) != core.ErrPrecondition:
			t.Fatalf("create-only writer %d: %v", i, err)
		}
	}
	if won != 1 {
		t.Fatalf("%d create-only writes got through, want 1", won)
	}
}
