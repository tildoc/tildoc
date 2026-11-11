package core_test

import (
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

// The schema itself must refuse inconsistent data, independent of the Go code.
func TestSchemaInvariants(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	a := f.put(t, f.alice, f.home.ID, "/dir/a.txt", "alpha")
	w := f.put(t, f.alice, work.ID, "/w.txt", "omega")
	dir := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, []string{"dir"}))
	wroot := ck(f.svc.FolderByPath(f.ctx, f.alice, work.ID, nil))

	refuse := func(name, sql string, args ...any) {
		t.Helper()
		if _, err := f.env.Pool.Exec(f.ctx, sql, args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// namespace: space membership, folder parents, one name per folder
	refuse("link into a folder of another space",
		`UPDATE entries SET parent_id=$2 WHERE id=$1`, a.File.LinkID, wroot.ID)
	refuse("link to a document of another space",
		`UPDATE entries SET document_id=$2 WHERE id=$1`, a.File.LinkID, w.File.DocumentID)
	refuse("folder and file with the same name",
		`INSERT INTO entries(space_id, kind, parent_id, name) VALUES($1, 'folder', $2, 'a.txt')`, f.home.ID, dir.ID)
	refuse("link as parent",
		`INSERT INTO entries(space_id, kind, parent_id, name) VALUES($1, 'folder', $2, 'sub')`, f.home.ID, a.File.LinkID)
	refuse("second root folder",
		`INSERT INTO entries(space_id, kind, parent_id, name) VALUES($1, 'folder', NULL, '')`, f.home.ID)
	refuse("live link without folder",
		`UPDATE entries SET parent_id=NULL WHERE id=$1`, a.File.LinkID)
	refuse("deleting a folder that still holds a live file",
		`DELETE FROM entries WHERE id=$1`, dir.ID)
	refuse("folder with a document",
		`UPDATE entries SET document_id=$2 WHERE id=$1`, dir.ID, a.File.DocumentID)
	for _, bad := range []string{"a/b", "..", ".", "x\x01y", "é", strings.Repeat("x", 256)} {
		refuse("invalid name "+bad, `UPDATE entries SET name=$2 WHERE id=$1`, dir.ID, bad)
	}

	// documents: head must exist, trash state must match the links
	refuse("current version without a version row",
		`UPDATE documents SET current_version=7 WHERE id=$1`, a.File.DocumentID)
	refuse("trashed document with a live link",
		`UPDATE documents SET deleted_at=now() WHERE id=$1`, a.File.DocumentID)
	refuse("live document without a live link",
		`UPDATE entries SET deleted_at=now(), deleted_path='/dir/a.txt' WHERE id=$1`, a.File.LinkID)

	// closed value sets and formats
	refuse("unknown viewer", `UPDATE users SET pdf_viewer='acrobat'`)
	refuse("username with capitals", `UPDATE users SET username='Alice' WHERE username='alice'`)
	refuse("invalid slug", `UPDATE spaces SET slug='Bad--Slug' WHERE id=$1`, work.ID)
	refuse("reserved slug", `UPDATE spaces SET slug='dav' WHERE id=$1`, work.ID)
	refuse("unknown protocol", `UPDATE imports SET protocol='ftp'`)
	refuse("unknown version source", `UPDATE document_versions SET source='magic'`)
	refuse("unknown job kind", `INSERT INTO jobs(kind) VALUES('bogus')`)
	refuse("running job without lock", `INSERT INTO jobs(kind, status) VALUES('gc_blobs', 'running')`)
	refuse("tag name with outer spaces", `INSERT INTO tags(name) VALUES(' tax ')`)
	if _, err := f.env.Pool.Exec(f.ctx, `INSERT INTO tags(name) VALUES('Steuer')`); err != nil {
		t.Fatal(err)
	}
	refuse("tag names are unique ignoring case", `INSERT INTO tags(name) VALUES('steuer')`)

	// the Go code keeps everything consistent through normal operations
	ck(f.svc.MoveLink(f.ctx, f.alice, a.File.LinkID, wroot.ID, "", false))
	if err := f.svc.DeleteFolder(f.ctx, f.alice, dir.ID); err != nil {
		t.Fatal(err)
	}
}

// A document moved into a space that already holds the same content stays a
// document of its own: content never merges documents or their histories.
func TestMoveIntoSpaceWithSameContentKeepsIdentity(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	wroot := ck(f.svc.FolderByPath(f.ctx, f.alice, work.ID, nil))

	f.put(t, f.alice, work.ID, "/a.txt", "draft A")
	a := f.put(t, f.alice, work.ID, "/a.txt", "final")
	f.put(t, f.alice, f.home.ID, "/b.txt", "draft B")
	b := f.put(t, f.alice, f.home.ID, "/b.txt", "final")
	files := blobFiles(t, f)

	m := ck(f.svc.MoveLink(f.ctx, f.alice, b.File.LinkID, wroot.ID, "", false))
	if m.DocumentID != b.File.DocumentID || m.LinkID != b.File.LinkID || m.SpaceID != work.ID || m.LinkCount != 1 || m.Version != 2 {
		t.Fatalf("move: %+v", m)
	}
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, a.File.DocumentID)); len(d.Versions) != 2 || len(d.Links) != 1 {
		t.Fatalf("the document already there changed: %d versions, %d places", len(d.Versions), len(d.Links))
	}
	if n := f.count(t, `SELECT count(*) FROM documents WHERE space_id=$1`, work.ID); n != 2 {
		t.Fatalf("documents in work: %d", n)
	}
	sameFiles(t, "move", files, blobFiles(t, f))

	// one of several places leaves as a copy: the source keeps its other
	// place and its history, the copy starts with one version
	f.put(t, f.alice, f.home.ID, "/c.txt", "draft C")
	c := f.put(t, f.alice, f.home.ID, "/c.txt", "final")
	hroot := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, nil))
	ck(f.svc.AddLink(f.ctx, f.alice, c.File.DocumentID, hroot.ID, "c2.txt"))
	mc := ck(f.svc.MoveLink(f.ctx, f.alice, c.File.LinkID, wroot.ID, "", false))
	if mc.DocumentID == c.File.DocumentID || mc.LinkID != c.File.LinkID || mc.LinkCount != 1 || mc.Version != 1 {
		t.Fatalf("move of one of two places: %+v", mc)
	}
	src := ck(f.svc.GetDocument(f.ctx, f.alice, c.File.DocumentID))
	if len(src.Links) != 1 || src.Links[0].Name != "c2.txt" || len(src.Versions) != 2 {
		t.Fatalf("source after the move: %+v", src)
	}
	if cp := ck(f.svc.GetDocument(f.ctx, f.alice, mc.DocumentID)); cp.ForkedFrom == nil || *cp.ForkedFrom != c.File.DocumentID ||
		cp.ForkedVersion == nil || *cp.ForkedVersion != 2 {
		t.Fatalf("copy origin: %+v %+v", cp.ForkedFrom, cp.ForkedVersion)
	}

	// a fresh upload of the same bytes is a document of its own
	if r := f.put(t, f.alice, work.ID, "/again.txt", "final"); !r.NewDocument || r.NewBlob || r.File.DocumentID == a.File.DocumentID {
		t.Fatalf("same content again: %+v", r)
	}
	_ = core.ErrNotFound
}
