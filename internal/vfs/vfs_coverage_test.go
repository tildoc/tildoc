package vfs_test

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
	"github.com/tildoc/tildoc/internal/testutil"
	"github.com/tildoc/tildoc/internal/vfs"
)

type vfix struct {
	env *testutil.Env
	fs  *vfs.FS
	ctx context.Context
	p   *core.Principal
	opt core.PutOptions
}

func newVfix(t *testing.T) *vfix {
	t.Helper()
	env := testutil.New(t)
	ctx := context.Background()
	if _, err := env.Svc.SetupAdmin(ctx, "alice", "alicepass", ""); err != nil {
		t.Fatal(err)
	}
	p, err := env.Svc.Authenticate(ctx, "alice", "alicepass")
	if err != nil {
		t.Fatal(err)
	}
	p.Via = "session"
	return &vfix{env: env, fs: vfs.New(env.Svc), ctx: ctx, p: p, opt: core.PutOptions{Protocol: "api", CreateParents: true}}
}

func (f *vfix) put(t *testing.T, path, data string) {
	t.Helper()
	if _, err := f.fs.Put(f.ctx, f.p, path, strings.NewReader(data), f.opt); err != nil {
		t.Fatalf("put %s: %v", path, err)
	}
}

func (f *vfix) exists(path string) bool {
	_, err := f.fs.Stat(f.ctx, f.p, path)
	return err == nil
}

func wantIs(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestSplit(t *testing.T) {
	for path, want := range map[string][2]string{
		"":          {"", ""},
		"/":         {"", ""},
		"/a":        {"a", ""},
		"//a//b/c/": {"a", "b|c"},
	} {
		slug, segs, err := vfs.Split(path)
		if err != nil || slug != want[0] || strings.Join(segs, "|") != want[1] {
			t.Errorf("%q: %q %v %v", path, slug, segs, err)
		}
	}
	for _, bad := range []string{"/a/../b", "/a/./b", "/a\x00b"} {
		if _, _, err := vfs.Split(bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestWritesOutsideASpaceAreRefused(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/a.txt", "a")
	for _, target := range []string{"/", "/alice", "/@collections", "/@collections/x", "/@collections/x/y.txt"} {
		if _, err := f.fs.Put(f.ctx, f.p, target, strings.NewReader("x"), f.opt); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("put %s: %v", target, err)
		}
		if err := f.fs.Mkdir(f.ctx, f.p, target); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("mkdir %s: %v", target, err)
		}
		if err := f.fs.Copy(f.ctx, f.p, "/alice/a.txt", target, true); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("copy to %s: %v", target, err)
		}
		if err := f.fs.Rename(f.ctx, f.p, "/alice/a.txt", target, true); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("rename to %s: %v", target, err)
		}
	}
	for _, from := range []string{"/", "/alice", "/@collections"} {
		if err := f.fs.Rename(f.ctx, f.p, from, "/alice/z", false); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("rename %s: %v", from, err)
		}
		if err := f.fs.Copy(f.ctx, f.p, from, "/alice/z", false); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("copy %s: %v", from, err)
		}
		if err := f.fs.Remove(f.ctx, f.p, from); !errors.Is(err, core.ErrForbidden) {
			t.Errorf("remove %s: %v", from, err)
		}
	}
	if !f.exists("/alice/a.txt") {
		t.Fatal("the source is gone")
	}
}

func TestPutStagedRefusalDiscards(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	st, err := f.env.Blobs.Stage(strings.NewReader("x"), 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.fs.PutStaged(f.ctx, f.p, "/alice", st, f.opt)
	wantIs(t, err, core.ErrForbidden)
	left, err := os.ReadDir(f.env.Blobs.TempDir())
	if err != nil || len(left) != 0 {
		t.Fatalf("%d staged files left: %v", len(left), err)
	}
	st2, err := f.env.Blobs.Stage(strings.NewReader("ok"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.fs.PutStaged(f.ctx, f.p, "/alice/s.txt", st2, f.opt); err != nil || n.Size != 2 || n.Kind != vfs.KindFile {
		t.Fatalf("%+v %v", n, err)
	}
}

func TestKindMismatches(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/dir/a.txt", "a")
	_, _, err := f.fs.Open(f.ctx, f.p, "/alice/dir")
	wantIs(t, err, core.ErrIsFolder)
	_, err = f.fs.List(f.ctx, f.p, "/alice/dir/a.txt")
	wantIs(t, err, core.ErrNotFolder)
	wantIs(t, f.fs.RemoveEmptyDir(f.ctx, f.p, "/alice/dir/a.txt"), core.ErrNotFolder)
	wantIs(t, f.fs.RemoveEmptyDir(f.ctx, f.p, "/alice"), core.ErrForbidden)
	wantIs(t, f.fs.RemoveEmptyDir(f.ctx, f.p, "/alice/dir"), core.ErrNotEmpty)
	wantIs(t, f.fs.RemoveEmptyDir(f.ctx, f.p, "/alice/missing"), core.ErrNotFound)
	if err := f.fs.Mkdir(f.ctx, f.p, "/alice/empty"); err != nil {
		t.Fatal(err)
	}
	if err := f.fs.RemoveEmptyDir(f.ctx, f.p, "/alice/empty"); err != nil {
		t.Fatal(err)
	}
	if f.exists("/alice/empty") {
		t.Fatal("still there")
	}
}

func TestMkdirAllOfExistingRoots(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	if err := f.fs.MkdirAll(f.ctx, f.p, "/"); err != nil {
		t.Errorf("root: %v", err)
	}
	if err := f.fs.MkdirAll(f.ctx, f.p, "/alice"); err != nil {
		t.Errorf("space: %v", err)
	}
	wantIs(t, f.fs.MkdirAll(f.ctx, f.p, "/nospace"), core.ErrNotFound)
	wantIs(t, f.fs.MkdirAll(f.ctx, f.p, "/alice/../x"), core.ErrInvalid)
}

func TestOtherUsersSpacesDoNotExist(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/secret.txt", "s")
	admin := f.p
	if _, err := f.env.Svc.CreateUser(f.ctx, admin, "bob", "bobpass12", "", false); err != nil {
		t.Fatal(err)
	}
	bob, err := f.env.Svc.Authenticate(f.ctx, "bob", "bobpass12")
	if err != nil {
		t.Fatal(err)
	}
	bob.Via = "session"
	_, err = f.fs.Stat(f.ctx, bob, "/alice/secret.txt")
	wantIs(t, err, core.ErrNotFound)
	_, _, err = f.fs.Open(f.ctx, bob, "/alice/secret.txt")
	wantIs(t, err, core.ErrNotFound)
	_, err = f.fs.Put(f.ctx, bob, "/alice/x.txt", strings.NewReader("x"), f.opt)
	wantIs(t, err, core.ErrNotFound)
	wantIs(t, f.fs.Remove(f.ctx, bob, "/alice/secret.txt"), core.ErrNotFound)
	ls, err := f.fs.List(f.ctx, bob, "/")
	if err != nil || len(ls) != 1 || ls[0].Name != "bob" {
		t.Fatalf("%+v %v", ls, err)
	}
	// a move into someone else's space is the same as a missing target
	if _, err := f.fs.Put(f.ctx, bob, "/bob/b.txt", strings.NewReader("b"), f.opt); err != nil {
		t.Fatal(err)
	}
	wantIs(t, f.fs.Rename(f.ctx, bob, "/bob/b.txt", "/alice/b.txt", false), core.ErrNotFound)
	wantIs(t, f.fs.Copy(f.ctx, bob, "/bob/b.txt", "/alice/b.txt", false), core.ErrNotFound)
}

func TestRenameOntoItselfIsANoOp(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/a.txt", "a")
	if err := f.fs.Rename(f.ctx, f.p, "/alice/a.txt", "/alice/a.txt", true); err != nil {
		t.Fatal(err)
	}
	n, err := f.fs.Stat(f.ctx, f.p, "/alice/a.txt")
	if err != nil || n.File.Version != 1 {
		t.Fatalf("%+v %v", n, err)
	}
}

func TestOverwriteRules(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/file.txt", "file")
	f.put(t, "/alice/dir/inner.txt", "inner")
	f.put(t, "/alice/dir2/other.txt", "other")

	// without overwrite nothing changes
	wantIs(t, f.fs.Rename(f.ctx, f.p, "/alice/file.txt", "/alice/dir", false), core.ErrConflict)
	wantIs(t, f.fs.Copy(f.ctx, f.p, "/alice/file.txt", "/alice/dir", false), core.ErrConflict)
	wantIs(t, f.fs.Rename(f.ctx, f.p, "/alice/dir", "/alice/dir2", false), core.ErrConflict)
	wantIs(t, f.fs.Copy(f.ctx, f.p, "/alice/dir", "/alice/dir2", false), core.ErrConflict)
	for _, p := range []string{"/alice/file.txt", "/alice/dir/inner.txt", "/alice/dir2/other.txt"} {
		if !f.exists(p) {
			t.Fatalf("%s is gone", p)
		}
	}

	// with overwrite a folder replaces a folder
	if err := f.fs.Copy(f.ctx, f.p, "/alice/dir", "/alice/dir2", true); err != nil {
		t.Fatal(err)
	}
	if f.exists("/alice/dir2/other.txt") || !f.exists("/alice/dir2/inner.txt") || !f.exists("/alice/dir/inner.txt") {
		t.Fatal("copy over a folder")
	}
	// and a file replaces a folder
	if err := f.fs.Rename(f.ctx, f.p, "/alice/file.txt", "/alice/dir2", true); err != nil {
		t.Fatal(err)
	}
	n, err := f.fs.Stat(f.ctx, f.p, "/alice/dir2")
	if err != nil || n.Kind != vfs.KindFile || f.exists("/alice/file.txt") {
		t.Fatalf("%+v %v", n, err)
	}
}

func TestRefusedMoveKeepsDestination(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/a/b/keep.txt", "keep")
	// a folder cannot move into itself, and the refusal must cost nothing
	if err := f.fs.Rename(f.ctx, f.p, "/alice/a", "/alice/a/b", true); err == nil {
		t.Fatal("moved a folder into itself")
	}
	if !f.exists("/alice/a/b/keep.txt") {
		t.Fatal("a refused move deleted its destination")
	}
}

func TestMoveFileOntoOwnParent(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/a/x.txt", "x")
	f.put(t, "/alice/a/sibling.txt", "s")
	err := f.fs.Rename(f.ctx, f.p, "/alice/a/x.txt", "/alice/a", true)
	if err == nil {
		n, serr := f.fs.Stat(f.ctx, f.p, "/alice/a")
		if serr != nil || n.Kind != vfs.KindFile {
			t.Fatalf("reported success, but %+v %v", n, serr)
		}
		return
	}
	if !f.exists("/alice/a/x.txt") || !f.exists("/alice/a/sibling.txt") {
		t.Fatalf("refused (%v), and the files are gone", err)
	}
}

func TestCopyFolderIntoItself(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/a/b/keep.txt", "keep")
	err := f.fs.Copy(f.ctx, f.p, "/alice/a", "/alice/a/b", true)
	if err == nil && f.exists("/alice/a/b/b/keep.txt") {
		return // a real copy of the tree is a valid answer
	}
	if !f.exists("/alice/a/b/keep.txt") {
		t.Fatalf("err %v, and the destination is gone", err)
	}
}

func TestCollectionsAreReadOnly(t *testing.T) {
	t.Parallel()
	f := newVfix(t)
	f.put(t, "/alice/a.txt", "content")
	if ls, _ := f.fs.List(f.ctx, f.p, "/"); len(ls) != 1 {
		t.Fatalf("no collections, but %+v", ls)
	}
	n, err := f.fs.Stat(f.ctx, f.p, "/alice/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.env.Svc.CreateCollection(f.ctx, f.p, "Reading", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.env.Svc.AddToCollection(f.ctx, f.p, c.ID, []string{n.File.DocumentID}); err != nil {
		t.Fatal(err)
	}
	ls, err := f.fs.List(f.ctx, f.p, "/")
	if err != nil || len(ls) != 2 || ls[1].Name != vfs.CollectionsDir {
		t.Fatalf("%+v %v", ls, err)
	}
	cols, err := f.fs.List(f.ctx, f.p, "/@collections")
	if err != nil || len(cols) != 1 || cols[0].Name != "Reading" || !cols[0].IsDir() {
		t.Fatalf("%+v %v", cols, err)
	}
	files, err := f.fs.List(f.ctx, f.p, "/@collections/Reading")
	if err != nil || len(files) != 1 || files[0].Name != "a.txt" || !files[0].ReadOnly {
		t.Fatalf("%+v %v", files, err)
	}
	const inside = "/@collections/Reading/a.txt"
	_, rd, err := f.fs.Open(f.ctx, f.p, inside)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rd)
	rd.Close()
	if string(b) != "content" {
		t.Fatalf("%q", b)
	}
	wantIs(t, f.fs.Remove(f.ctx, f.p, inside), core.ErrForbidden)
	wantIs(t, f.fs.Remove(f.ctx, f.p, "/@collections/Reading"), core.ErrForbidden)
	wantIs(t, f.fs.Rename(f.ctx, f.p, inside, "/alice/moved.txt", false), core.ErrForbidden)
	wantIs(t, f.fs.Rename(f.ctx, f.p, "/@collections/Reading", "/alice/r", false), core.ErrForbidden)
	wantIs(t, f.fs.Copy(f.ctx, f.p, "/@collections/Reading", "/alice/r", false), core.ErrForbidden)
	if !f.exists("/alice/a.txt") {
		t.Fatal("the original is gone")
	}
	// copying out is reading
	if err := f.fs.Copy(f.ctx, f.p, inside, "/alice/copy.txt", false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/@collections/Missing", "/@collections/Reading/none.txt", "/@collections/Reading/a.txt/deeper"} {
		_, err := f.fs.Stat(f.ctx, f.p, p)
		wantIs(t, err, core.ErrNotFound)
	}
}
