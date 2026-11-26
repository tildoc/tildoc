package core_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tildoc/tildoc/internal/core"
)

// Documents holding the same content are joined at it. What another document
// made of it afterwards shows to every holder as existing, with author and
// time; the file itself only with rights on that document.
func TestChangesElsewhere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "base")
	b := f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "base")
	if l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))); len(l) != 0 {
		t.Fatalf("the same content alone is no change: %+v", l)
	}

	// bob changes his file twice: alice sees that, and nothing else
	f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "bob two")
	f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "bob three")
	base := at(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)), 1)
	l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)))
	if len(l) != 2 || l[0].Version != 2 || l[1].Version != 3 || l[0].Key != l[1].Key {
		t.Fatalf("changes: %+v", l)
	}
	if l[0].From != base || l[1].From != l[0].Node.ID {
		t.Fatalf("origins: %+v %+v", l[0].From, l[1].From)
	}
	for _, c := range l {
		if c.Readable || c.Author != "bob" || c.CreatedAt.IsZero() {
			t.Fatalf("existence, author and time: %+v", c)
		}
		raw, _ := json.Marshal(c.Node)
		for _, secret := range []string{b.File.DocumentID, f.bhome.ID, "geheim", b.File.LinkID, "size", "mime", "source", "published\":true", "open\":true"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("a change without rights says too much (%s): %s", secret, raw)
			}
		}
	}
	// its content can't be taken over or read without rights there
	_, err := f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, l[0].Ref)
	wantKind(t, err, core.ErrForbidden)
	_, _, err = f.svc.OpenChange(f.ctx, f.alice, a.File.DocumentID, l[0].Ref)
	wantKind(t, err, core.ErrForbidden)
	_, err = f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, "0123456789abcdef0123456789abcdef")
	wantKind(t, err, core.ErrNotFound)
	// bob's document is not changed by anything alice does, and he sees none of hers
	if lb := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID))); len(lb) != 0 {
		t.Fatalf("bob sees changes although nobody changed the content elsewhere: %+v", lb)
	}
	// nothing about documents the caller can't see
	_, err = f.svc.DocumentChanges(f.ctx, f.alice, b.File.DocumentID)
	wantKind(t, err, core.ErrNotFound)

	// a third path, in a space alice can read: the whole change is there
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	w := f.put(t, f.alice, work.ID, "/entwurf.txt", "base")
	f.put(t, f.alice, work.ID, "/entwurf.txt", "work two")
	l = elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)))
	if len(l) != 3 {
		t.Fatalf("three changes on two paths: %+v", l)
	}
	var open chg
	for _, c := range l {
		if c.Readable {
			open = c
		}
	}
	if open.DocumentID != w.File.DocumentID || open.Name != "entwurf.txt" || open.Path != "/entwurf.txt" || !open.Node.Open ||
		open.From != base || open.Author != "alice" || open.LinkID != w.File.LinkID {
		t.Fatalf("readable change: %+v", open)
	}

	// taking it over: a new version here with that content; the other document stays
	d := ck(f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, open.Ref))
	if d.Version != 2 || d.Versions[0].Source != "adopt" || f.read(t, f.alice, f.home.ID, "/a.txt") != "work two" {
		t.Fatalf("adopt: version %d source %s", d.Version, d.Versions[0].Source)
	}
	if n := f.count(t, `SELECT count(*) FROM document_versions WHERE document_id=$1 AND version=2 AND taken_from_document=$2 AND taken_from_version=2`,
		a.File.DocumentID, w.File.DocumentID); n != 1 {
		t.Fatal("where the version was taken from is not stored")
	}
	if wd := ck(f.svc.GetDocument(f.ctx, f.alice, w.File.DocumentID)); wd.Version != 2 || len(wd.Versions) != 2 {
		t.Fatalf("the other document changed: %+v", wd.Versions)
	}
	// going where the document is already changes nothing
	if d = ck(f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, open.Ref)); d.Version != 2 {
		t.Fatalf("taken over twice: version %d", d.Version)
	}
	// what was taken over is no change any more; bob's two still are
	if l = elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))); len(l) != 2 || l[0].Readable || l[1].Readable {
		t.Fatalf("after adopting: %+v", l)
	}
	// bob now sees that the content was changed elsewhere by alice: once, the
	// two documents hold the same content, which is one node of the tree
	gb := ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID))
	if lb := elsewhere(gb); len(lb) != 1 || lb[0].Readable || lb[0].Author != "alice" || lb[0].From != at(gb, 1) || len(lb[0].Node.Files) != 2 {
		t.Fatalf("bob's view: %+v", gb)
	}
	// purging the version it was taken from leaves the adopted version
	f.put(t, f.alice, work.ID, "/entwurf.txt", "work three")
	if err := f.svc.PurgeVersion(f.ctx, f.alice, w.File.DocumentID, 2); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM document_versions WHERE document_id=$1 AND version=2 AND source='adopt' AND taken_from_document IS NULL`, a.File.DocumentID); n != 1 {
		t.Fatal("adopted version after the purge of its origin")
	}

	// a write policy that forbids writing forbids taking over
	l = elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)))
	var three chg
	for _, c := range l {
		if c.Readable {
			three = c
		}
	}
	// the version between was purged there: it continues from the shared start
	if three.Version != 3 || three.From != base {
		t.Fatalf("the next change after a purge: %+v", three)
	}
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteFrozen}))
	_, err = f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, three.Ref)
	wantKind(t, err, core.ErrForbidden)
}

// A change is published by its author, to the spaces holding the earlier
// content; holders can ask for it; the maintainer can stand in for an author.
func TestPublishAndRequestChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "base")
	b := f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "base")
	f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "bob two")
	change := func() chg {
		t.Helper()
		l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)))
		if len(l) != 1 {
			t.Fatalf("changes: %+v", l)
		}
		return l[0]
	}

	// the author sees where it can go: name and owner of a space he can't open
	hs := ck(f.svc.ChangeHolders(f.ctx, f.bob, b.File.DocumentID, 2))
	if len(hs) != 1 || hs[0].ID != f.home.ID || hs[0].Name != f.home.Name || hs[0].Owner != "alice" || hs[0].Published || hs[0].Requests != 0 {
		t.Fatalf("holders: %+v", hs)
	}
	// only the author
	_, err := f.svc.ChangeHolders(f.ctx, f.alice, b.File.DocumentID, 2)
	wantKind(t, err, core.ErrNotFound)
	admin := session(t, f.svc, "admin", "supersecret")
	_, err = f.svc.PublishChange(f.ctx, admin, b.File.DocumentID, 2, []string{f.home.ID})
	wantKind(t, err, core.ErrNotFound) // instance rights give no access to documents
	// only to spaces that hold the earlier content
	work := ck(f.svc.CreateSpace(f.ctx, f.bob, "bob-work", "Work", ""))
	_, err = f.svc.PublishChange(f.ctx, f.bob, b.File.DocumentID, 2, []string{work.ID})
	wantKind(t, err, core.ErrInvalid)

	// alice asks; bob finds it in his notification centre and declines
	c := change()
	noErr(t, f.svc.RequestChange(f.ctx, f.alice, a.File.DocumentID, c.Ref))
	noErr(t, f.svc.RequestChange(f.ctx, f.alice, a.File.DocumentID, c.Ref)) // once
	if c = change(); c.Request != "open" || c.Published {
		t.Fatalf("after asking: %+v", c)
	}
	in := ck(f.svc.ChangeInbox(f.ctx, f.bob))
	if len(in.Incoming) != 1 || in.Unread != 1 || in.Incoming[0].Requester != "alice" || in.Incoming[0].Space != f.home.Name ||
		in.Incoming[0].Name != "geheim.txt" || in.Incoming[0].Version != 2 {
		t.Fatalf("bob's inbox: %+v", in)
	}
	wantKind(t, f.svc.DecideChangeRequest(f.ctx, f.alice, in.Incoming[0].ID, true), core.ErrNotFound) // not hers to grant
	noErr(t, f.svc.DecideChangeRequest(f.ctx, f.bob, in.Incoming[0].ID, false))
	mine := ck(f.svc.ChangeInbox(f.ctx, f.alice))
	if len(mine.Outgoing) != 1 || mine.Outgoing[0].Status != "declined" || mine.Unread != 1 || mine.Outgoing[0].Name != "a.txt" || mine.Outgoing[0].Author != "bob" {
		t.Fatalf("alice's inbox: %+v", mine)
	}
	raw, _ := json.Marshal(mine)
	if strings.Contains(string(raw), "geheim") || strings.Contains(string(raw), b.File.DocumentID) {
		t.Fatalf("the requester learns about the other document: %s", raw)
	}
	noErr(t, f.svc.MarkRequestsSeen(f.ctx, f.alice))
	if mine = ck(f.svc.ChangeInbox(f.ctx, f.alice)); mine.Unread != 0 {
		t.Fatalf("seen: %+v", mine)
	}
	_, err = f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, c.Ref)
	wantKind(t, err, core.ErrForbidden)

	// she asks again; the maintainer approves it by its id
	noErr(t, f.svc.RequestChange(f.ctx, f.alice, a.File.DocumentID, c.Ref))
	in = ck(f.svc.ChangeInbox(f.ctx, f.bob))
	noErr(t, f.svc.ApproveChangeRequest(f.ctx, in.Incoming[0].ID))
	wantKind(t, f.svc.ApproveChangeRequest(f.ctx, in.Incoming[0].ID), core.ErrNotFound)
	if c = change(); !c.Published || c.Readable || c.Request != "granted" || !c.Node.Open || c.Name != "" || c.DocumentID != "" {
		t.Fatalf("published: %+v", c)
	}
	// the content, under the name of her own file
	rd, ci, err := f.svc.OpenChange(f.ctx, f.alice, a.File.DocumentID, c.Ref)
	noErr(t, err)
	rd.Close()
	if ci.Name != "a.txt" || ci.Size != int64(len("bob two")) {
		t.Fatalf("content of a published change: %+v", ci)
	}
	// nothing else of bob's document opens
	_, err = f.svc.GetDocument(f.ctx, f.alice, b.File.DocumentID)
	wantKind(t, err, core.ErrNotFound)
	_, _, err = f.svc.OpenDocument(f.ctx, f.alice, b.File.DocumentID, 2, "", false)
	wantKind(t, err, core.ErrNotFound)

	// bob takes it back, publishes it again himself; then she takes it over
	if hs = ck(f.svc.PublishChange(f.ctx, f.bob, b.File.DocumentID, 2, nil)); len(hs) != 1 || hs[0].Published {
		t.Fatalf("taken back: %+v", hs)
	}
	if c = change(); c.Published {
		t.Fatal("still published")
	}
	if hs = ck(f.svc.PublishChange(f.ctx, f.bob, b.File.DocumentID, 2, []string{f.home.ID})); !hs[0].Published {
		t.Fatalf("published again: %+v", hs)
	}
	d := ck(f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, c.Ref))
	if d.Version != 2 || f.read(t, f.alice, f.home.ID, "/a.txt") != "bob two" {
		t.Fatalf("taken over: %+v", d.Version)
	}
	// who took it over is no holder to publish to any more
	if hs = ck(f.svc.ChangeHolders(f.ctx, f.bob, b.File.DocumentID, 2)); len(hs) != 0 {
		t.Fatalf("holders after it was taken over: %+v", hs)
	}
	if n := f.count(t, `SELECT count(*) FROM audit_events WHERE action IN ('change.publish', 'change.unpublish')`); n != 3 {
		t.Fatalf("audit events: %d", n)
	}

	// an isolated space announces nothing and is shown nothing
	f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "bob three")
	if l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))); len(l) != 1 {
		t.Fatalf("a new change: %+v", l)
	}
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.bob, f.bhome.ID, core.SpaceSettings{Isolated: true}))
	if l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))); len(l) != 0 {
		t.Fatalf("changes of an isolated space: %+v", l)
	}
	if hs = ck(f.svc.ChangeHolders(f.ctx, f.bob, b.File.DocumentID, 3)); len(hs) != 0 {
		t.Fatalf("an isolated space publishes nowhere: %+v", hs)
	}
}

// Empty files join nothing: every new file starts empty.
func TestEmptyFilesShareNoChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "")
	f.put(t, f.bob, f.bhome.ID, "/b.txt", "")
	f.put(t, f.bob, f.bhome.ID, "/b.txt", "bob wrote this")
	if g := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)); len(g.Nodes) != 1 || len(g.Nodes[0].Files) != 0 {
		t.Fatalf("empty files joined: %+v", g)
	}
}

// What yet another document made of a change continues from that change.
func TestChangeOfAChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	f.put(t, f.alice, work.ID, "/b.txt", "one")
	f.put(t, f.alice, work.ID, "/b.txt", "two")
	f.put(t, f.alice, work.ID, "/c.txt", "two") // holds b's change
	f.put(t, f.alice, work.ID, "/c.txt", "three")
	g := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	l := elsewhere(g)
	if len(l) != 2 {
		t.Fatalf("changes: %+v", l)
	}
	byName := map[string]chg{}
	for _, c := range l {
		byName[c.Name] = c
	}
	bc, cc := byName["b.txt"], byName["c.txt"]
	// "two" was made in b.txt; c.txt arrived on it and went on from there
	if bc.From != at(g, 1) || len(bc.Node.Files) != 2 || cc.From != bc.Node.ID || cc.Version != 2 {
		t.Fatalf("b: %+v c: %+v", bc, cc)
	}
}

// The places of a document are part of its history: the database records
// every one of them with who did it.
func TestPlacesHaveAHistory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/in/a.txt", "one")
	root := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, nil))
	ck(f.svc.MoveLink(f.ctx, f.alice, a.File.LinkID, "", "b.txt", false))
	ck(f.svc.MoveLink(f.ctx, f.alice, a.File.LinkID, root.ID, "", false))
	noErr(t, f.svc.DeleteLink(f.ctx, f.alice, a.File.LinkID))
	ck(f.svc.RestoreDocument(f.ctx, f.alice, a.File.DocumentID))
	var got []string
	for _, e := range ck(f.svc.DocumentEvents(f.ctx, f.alice, a.File.DocumentID)) {
		if e.Actor != "alice" || e.At.IsZero() {
			t.Fatalf("who and when: %+v", e)
		}
		got = append(got, e.Kind+" "+e.OldPath+">"+e.NewPath)
	}
	want := "placed >/in/a.txt|renamed /in/a.txt>/in/b.txt|moved /in/b.txt>/b.txt|trashed /b.txt>|restored >/b.txt"
	if strings.Join(got, "|") != want {
		t.Fatalf("events:\n got %s\nwant %s", strings.Join(got, "|"), want)
	}
	// the history can't be rewritten
	if _, err := f.svc.DB.Exec(f.ctx, `UPDATE entry_events SET new_path = '/x' WHERE document_id = $1`, a.File.DocumentID); err == nil {
		t.Fatal("the application could change the history of places")
	}
	if _, err := f.svc.DB.Exec(f.ctx, `DELETE FROM entry_events WHERE document_id = $1`, a.File.DocumentID); err == nil {
		t.Fatal("the application could delete the history of places")
	}
	_, err := f.svc.DocumentEvents(f.ctx, f.bob, a.File.DocumentID)
	wantKind(t, err, core.ErrNotFound)
}

// A rename of a joined document is a change: everyone holding the content
// sees that it happened, the new name only with rights on that document.
func TestRenamesElsewhere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "base")
	b := f.put(t, f.bob, f.bhome.ID, "/b.txt", "base")
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	w := f.put(t, f.alice, work.ID, "/w.txt", "base")
	ck(f.svc.MoveLink(f.ctx, f.bob, b.File.LinkID, "", "streng-geheim.txt", false))
	ck(f.svc.MoveLink(f.ctx, f.alice, w.File.LinkID, "", "final.txt", false))
	f.put(t, f.alice, work.ID, "/final.txt", "work two")
	ck(f.svc.MoveLink(f.ctx, f.alice, w.File.LinkID, "", "final-2.txt", false))

	l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)).Renames
	names := map[string]core.Change{}
	var closed core.Change
	for _, c := range l {
		if c.Readable {
			names[c.NewName] = c
		} else {
			closed = c
		}
	}
	if len(l) != 3 || len(names) != 2 {
		t.Fatalf("renames: %+v", l)
	}
	raw, _ := json.Marshal(closed)
	if closed.Author != "bob" || closed.Version != 1 || strings.Contains(string(raw), "geheim") {
		t.Fatalf("a rename without rights: %s", raw)
	}
	first, second := names["final.txt"], names["final-2.txt"]
	if first.Version != 1 || second.Version != 2 {
		t.Fatalf("readable renames: %+v %+v", first, second)
	}
	// a name is no content to take over
	_, err := f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, first.Ref)
	wantKind(t, err, core.ErrNotFound)

	// but it can be asked for: who renamed shares the name, and nothing else
	noErr(t, f.svc.RequestChange(f.ctx, f.alice, a.File.DocumentID, closed.Ref))
	in := ck(f.svc.ChangeInbox(f.ctx, f.bob))
	if len(in.Incoming) != 1 || in.Incoming[0].Kind != "name" || in.Incoming[0].Requester != "alice" {
		t.Fatalf("bob's inbox: %+v", in)
	}
	var rename string
	for _, e := range ck(f.svc.DocumentEvents(f.ctx, f.bob, b.File.DocumentID)) {
		if e.Kind == "renamed" && e.Mine {
			rename = e.ID
		}
	}
	// both of alice's spaces hold the content; the request came from her home
	hs := ck(f.svc.RenameHolders(f.ctx, f.bob, b.File.DocumentID, rename))
	home := func() core.HolderSpace {
		t.Helper()
		for _, h := range hs {
			if h.ID == f.home.ID {
				return h
			}
		}
		t.Fatalf("alice's home is no holder: %+v", hs)
		return core.HolderSpace{}
	}
	if len(hs) != 2 || home().Published || home().Requests != 1 {
		t.Fatalf("holders of the rename: %+v", hs)
	}
	_, err = f.svc.RenameHolders(f.ctx, f.alice, b.File.DocumentID, rename)
	wantKind(t, err, core.ErrNotFound)
	noErr(t, f.svc.DecideChangeRequest(f.ctx, f.bob, in.Incoming[0].ID, true))
	shared := func() core.Change {
		t.Helper()
		for _, c := range ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)).Renames {
			if c.Ref == closed.Ref {
				return c
			}
		}
		t.Fatal("the rename is gone")
		return core.Change{}
	}
	if c := shared(); !c.Published || c.Readable || c.NewName != "streng-geheim.txt" || c.DocumentID != "" || c.Request != "granted" {
		t.Fatalf("a published rename: %+v", c)
	}
	if hs = ck(f.svc.PublishRename(f.ctx, f.bob, b.File.DocumentID, rename, nil)); home().Published {
		t.Fatalf("taken back: %+v", hs)
	}
	if c := shared(); c.Published || c.NewName != "" {
		t.Fatalf("a rename taken back: %+v", c)
	}
	// the holder's own file keeps its name
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, a.File.DocumentID)); d.Name != "a.txt" {
		t.Fatalf("a rename elsewhere reached this file: %s", d.Name)
	}
}

// A folder renamed or moved is a move of every file below it.
func TestFolderMovesAreInTheHistoryOfItsFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	x := f.put(t, f.alice, f.home.ID, "/alt/tief/x.txt", "x")
	dir := ck(f.svc.FolderByPath(f.ctx, f.alice, f.home.ID, []string{"alt"}))
	ck(f.svc.MoveFolder(f.ctx, f.alice, dir.ID, "", "neu"))
	evs := ck(f.svc.DocumentEvents(f.ctx, f.alice, x.File.DocumentID))
	if len(evs) != 2 || evs[1].Kind != "moved" || evs[1].OldPath != "/alt/tief/x.txt" || evs[1].NewPath != "/neu/tief/x.txt" || evs[1].Actor != "alice" {
		t.Fatalf("events after a folder rename: %+v", evs)
	}
}

// Content held very widely joins nothing; the holder is told so.
func TestWidelyHeldContentJoinsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const tpl = "the template everyone has"
	a := f.put(t, f.alice, f.home.ID, "/vorlage.txt", tpl)
	// many copies in one space are one holder: nobody takes a tree apart by storing copies
	for i := 0; i < 60; i++ {
		f.put(t, f.bob, f.bhome.ID, "/v"+strconv.Itoa(i)+".txt", tpl)
	}
	f.put(t, f.bob, f.bhome.ID, "/v0.txt", "filled in")
	g := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	if g.WidelyHeld != 0 || len(elsewhere(g)) != 1 || len(g.Nodes) != 2 || len(g.Nodes[0].Files) != 60 || g.Truncated {
		t.Fatalf("copies in one space: widely held %d, %d nodes", g.WidelyHeld, len(g.Nodes))
	}
	// held in 50 spaces: it joins nothing
	for i := 0; i < 48; i++ {
		sp := ck(f.svc.CreateSpace(f.ctx, f.bob, "bob-"+strconv.Itoa(i), "Bob "+strconv.Itoa(i), ""))
		f.put(t, f.bob, sp.ID, "/vorlage.txt", tpl)
	}
	g = ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	if g.WidelyHeld != 61+48 || len(g.Nodes) != 1 || len(g.Nodes[0].Files) != 0 {
		t.Fatalf("widely held: %d, nodes %+v", g.WidelyHeld, g.Nodes)
	}
}

// Every document of a joined set shows the same nodes: the contents of all
// of them. Checked against a model after random writes.
func TestJoinedDocumentsShowTheSameTree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	spaces := []string{f.home.ID, ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-b", "B", "")).ID, ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-c", "C", "")).ID}
	rnd := rand.New(rand.NewSource(52))
	docs := map[string]string{}           // "space/path" -> document id
	holds := map[string]map[string]bool{} // document id -> its contents
	for i := 0; i < 80; i++ {
		sp, name, content := spaces[rnd.Intn(len(spaces))], "/f"+strconv.Itoa(rnd.Intn(3))+".txt", "content "+strconv.Itoa(rnd.Intn(9))
		id := f.put(t, f.alice, sp, name, content).File.DocumentID
		docs[sp+name] = id
		if holds[id] == nil {
			holds[id] = map[string]bool{}
		}
		holds[id][content] = true
	}
	// the model: documents sharing a content are joined, and so on
	set := map[string]string{}
	for id := range holds {
		set[id] = id
	}
	for changed := true; changed; {
		changed = false
		for a := range holds {
			for b := range holds {
				if set[a] < set[b] {
					for c := range holds[a] {
						if holds[b][c] {
							set[b], changed = set[a], true
						}
					}
				}
			}
		}
	}
	sha := func(content string) string {
		h := sha256.Sum256([]byte(content))
		return hex.EncodeToString(h[:])
	}
	shapes := map[string]string{} // joined set -> its tree
	for id := range holds {
		want := map[string]bool{}
		for other, cs := range holds {
			if set[other] == set[id] {
				for c := range cs {
					want[sha(c)] = true
				}
			}
		}
		g := ck(f.svc.DocumentChanges(f.ctx, f.alice, id))
		got := map[string]bool{}
		versions, positions := 0, 0
		for other := range holds {
			if set[other] == set[id] {
				versions += len(ck(f.svc.GetDocument(f.ctx, f.alice, other)).Versions)
			}
		}
		// the shape of the tree, without what depends on the asked document
		var shape []string
		for _, n := range g.Nodes {
			if got[n.ID] || (n.Parent != "" && !got[n.Parent]) {
				t.Fatalf("a node of %s twice, or before its parent: %+v", id, n)
			}
			got[n.ID] = true
			if n.Author == "" || n.CreatedAt.IsZero() || !n.Open {
				t.Fatalf("a node of %s without its facts: %+v", id, n)
			}
			positions += len(n.Versions) + len(n.Files)
			shape = append(shape, n.ID+"<"+n.Parent+" "+n.Author+" "+n.CreatedAt.Format(time.RFC3339Nano)+" "+strconv.Itoa(len(n.Versions)+len(n.Files)))
		}
		if !maps.Equal(got, want) {
			t.Fatalf("document %s shows %d contents, its joined set has %d", id, len(got), len(want))
		}
		// every version of every joined document is on exactly one node
		if positions != versions {
			t.Fatalf("the tree of %s has %d versions, its joined set %d", id, positions, versions)
		}
		// and it is the same tree from every document of the set
		if was, ok := shapes[set[id]]; ok && was != strings.Join(shape, "\n") {
			t.Fatalf("the tree looks different from %s:\n%s\n--\n%s", id, was, strings.Join(shape, "\n"))
		}
		shapes[set[id]] = strings.Join(shape, "\n")
	}
}

// The history of places travels with an exported space.
func TestHistoryOfPlacesInABundle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "one")
	ck(f.svc.MoveLink(f.ctx, f.alice, a.File.LinkID, "", "b.txt", false))
	var bundle bytes.Buffer
	noErr(t, f.svc.ExportBundle(f.ctx, f.alice, core.ExportScope{Kind: "space", ID: f.home.ID}, &bundle, nil))
	res := ck(f.svc.ImportBundle(f.ctx, f.alice, bytes.NewReader(bundle.Bytes()), nil, core.ImportOptions{NewSpaceName: "Kopie"}, nil))
	file := ck(f.svc.FileByPath(f.ctx, f.alice, res.SpaceID, []string{"b.txt"}))
	var got []string
	for _, e := range ck(f.svc.DocumentEvents(f.ctx, f.alice, file.DocumentID)) {
		got = append(got, e.Kind+" "+e.OldPath+">"+e.NewPath)
	}
	if strings.Join(got, "|") != "placed >/a.txt|renamed /a.txt>/b.txt|placed >/b.txt" {
		t.Fatalf("events after the import: %v", got)
	}
}

// A file downloaded from one space and uploaded to another is its own
// document; both show where they meet, and only the earlier one is continued.
func TestSameContentElsewhereIsShown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-team", "Team", ""))
	team := f.put(t, f.alice, work.ID, "/Untitled.docx", "empty")
	f.put(t, f.alice, work.ID, "/Untitled.docx", "written")
	mine := f.put(t, f.alice, f.home.ID, "/Untitled2.docx", "written")

	// both files show the same tree: the empty draft, then what was written; the upload is on the second node
	g := ck(f.svc.DocumentChanges(f.ctx, f.alice, mine.File.DocumentID))
	gt := ck(f.svc.DocumentChanges(f.ctx, f.alice, team.File.DocumentID))
	if len(g.Nodes) != 2 || len(gt.Nodes) != 2 || g.Nodes[0].ID != gt.Nodes[0].ID || g.Nodes[1].ID != gt.Nodes[1].ID ||
		g.Nodes[1].Parent != g.Nodes[0].ID || gt.Nodes[1].Parent != gt.Nodes[0].ID || g.Nodes[0].Parent != "" {
		t.Fatalf("one tree for both files: %+v\n%+v", g.Nodes, gt.Nodes)
	}
	if n := g.Nodes[1]; !n.Current || len(n.Versions) != 1 || len(n.Files) != 1 || !n.Files[0].Current || n.Files[0].Name != "Untitled.docx" ||
		n.Files[0].Version != 2 || n.Files[0].DocumentID != team.File.DocumentID || n.Author != "alice" || !n.Open {
		t.Fatalf("where the upload is: %+v", n)
	}
	if n := gt.Nodes[1]; !n.Current || len(n.Versions) != 1 || n.Versions[0] != 2 || n.Files[0].DocumentID != mine.File.DocumentID {
		t.Fatalf("where the team file is: %+v", n)
	}
	// a name belongs to the node: the newest one, whichever file gave it
	ck(f.svc.RenameVersion(f.ctx, f.alice, team.File.DocumentID, 2, "adding Hello World"))
	if n := ck(f.svc.DocumentChanges(f.ctx, f.alice, mine.File.DocumentID)).Nodes[1]; n.Name != "adding Hello World" {
		t.Fatalf("the name given in the team file: %+v", n)
	}
	ck(f.svc.RenameVersion(f.ctx, f.alice, mine.File.DocumentID, 1, "no hello"))
	if n := ck(f.svc.DocumentChanges(f.ctx, f.alice, team.File.DocumentID)).Nodes[1]; n.Name != "no hello" || len(n.Names) != 2 ||
		n.Names[0].Name != "adding Hello World" || n.Names[0].Key != "" || n.Names[0].Version != 2 || n.Names[1].Key == "" {
		t.Fatalf("the name given in the upload: %+v", n)
	}

	// going to the empty draft moves the upload there: a version in the file, no node in the tree
	d := ck(f.svc.AdoptChange(f.ctx, f.alice, mine.File.DocumentID, g.Nodes[0].Ref))
	g = ck(f.svc.DocumentChanges(f.ctx, f.alice, mine.File.DocumentID))
	if d.Version != 2 || len(g.Nodes) != 2 || !g.Nodes[0].Current || g.Nodes[1].Current || len(g.Nodes[1].Versions) != 1 {
		t.Fatalf("a move: version %d, %+v", d.Version, g.Nodes)
	}
	// what is written from there is a branch: a second child of the draft
	f.put(t, f.alice, f.home.ID, "/Untitled2.docx", "written differently")
	g = ck(f.svc.DocumentChanges(f.ctx, f.alice, team.File.DocumentID))
	if len(g.Nodes) != 3 || g.Nodes[2].Parent != g.Nodes[0].ID || g.Nodes[1].Parent != g.Nodes[0].ID || len(elsewhere(g)) != 1 {
		t.Fatalf("a branch: %+v", g.Nodes)
	}

	// without rights there: that it exists, by whom and since when, nothing else
	b := f.put(t, f.bob, f.bhome.ID, "/geheim.docx", "written")
	g = ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID))
	if len(g.Nodes) != 3 || len(g.Nodes[1].Files) != 2 || !g.Nodes[1].Current {
		t.Fatalf("bob's file meets both: %+v", g)
	}
	raw, _ := json.Marshal([]any{g.Nodes[0], g.Nodes[2], g.Nodes[1].Files, g.Renames})
	for _, secret := range []string{team.File.DocumentID, mine.File.DocumentID, work.ID, f.home.ID, "Untitled", "hello", "Hello", "link_id", "source", "size"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("a tree without rights says too much (%s): %s", secret, raw)
		}
	}
	if g.Nodes[1].Name != "" || len(g.Nodes[1].Names) != 0 {
		t.Fatalf("a name given elsewhere, without rights: %+v", g.Nodes[1])
	}
	// what was before the two met can be asked for and published like the rest
	early := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID)))
	var first chg
	for _, c := range early {
		if c.From == "" {
			first = c
		}
	}
	if first.Ref == "" || first.Readable || first.Author != "alice" || first.Name != "" || first.Node.Open {
		t.Fatalf("bob sees that the team file had an earlier version, and no more: %+v", early)
	}
	noErr(t, f.svc.RequestChange(f.ctx, f.bob, b.File.DocumentID, first.Ref))
	hs := ck(f.svc.PublishChange(f.ctx, f.alice, team.File.DocumentID, 1, []string{f.bhome.ID}))
	published := false
	for _, h := range hs {
		published = published || h.ID == f.bhome.ID && h.Published
	}
	if !published {
		t.Fatalf("published to a space that joined later: %+v", hs)
	}
	rd, _, err := f.svc.OpenChange(f.ctx, f.bob, b.File.DocumentID, first.Ref)
	noErr(t, err)
	rd.Close()

	// an isolated space meets nothing
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.bob, f.bhome.ID, core.SpaceSettings{Isolated: true}))
	// what bob just read is closed to him at once, although the walk to it is remembered
	_, _, err = f.svc.OpenChange(f.ctx, f.bob, b.File.DocumentID, first.Ref)
	wantKind(t, err, core.ErrNotFound)
	for _, n := range ck(f.svc.DocumentChanges(f.ctx, f.alice, mine.File.DocumentID)).Nodes {
		for _, nf := range n.Files {
			if nf.DocumentID != team.File.DocumentID {
				t.Fatalf("an isolated space takes no part: %+v", n)
			}
		}
	}
}

// A file whose tree got something new elsewhere is marked in lists until its
// history was looked at.
func TestChangedElsewhereIsMarkedUntilSeen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "base")
	other := f.put(t, f.alice, f.home.ID, "/other.txt", "something else")
	b := f.put(t, f.bob, f.bhome.ID, "/b.txt", "base")
	ids := []string{a.File.DocumentID, other.File.DocumentID, b.File.DocumentID}
	if l := ck(f.svc.ChangedElsewhere(f.ctx, f.alice, ids)); len(l) != 0 {
		t.Fatalf("the same content alone is nothing new: %v", l)
	}
	f.put(t, f.bob, f.bhome.ID, "/b.txt", "bob two")
	if l := ck(f.svc.ChangedElsewhere(f.ctx, f.alice, ids)); len(l) != 1 || l[0] != a.File.DocumentID {
		t.Fatalf("marked (and nothing about bob's document): %v", l)
	}
	if l := ck(f.svc.ChangedElsewhere(f.ctx, f.bob, ids)); len(l) != 0 {
		t.Fatalf("his own change is nothing new in his file: %v", l)
	}
	noErr(t, f.svc.MarkHistorySeen(f.ctx, f.alice, a.File.DocumentID))
	wantKind(t, f.svc.MarkHistorySeen(f.ctx, f.alice, b.File.DocumentID), core.ErrNotFound)
	if l := ck(f.svc.ChangedElsewhere(f.ctx, f.alice, ids)); len(l) != 0 {
		t.Fatalf("seen: %v", l)
	}
	// a rename elsewhere marks it again; taking a change over does not
	ck(f.svc.MoveLink(f.ctx, f.bob, b.File.LinkID, "", "c.txt", false))
	if l := ck(f.svc.ChangedElsewhere(f.ctx, f.alice, ids)); len(l) != 1 {
		t.Fatalf("a rename elsewhere: %v", l)
	}
	_, err := f.svc.ChangedElsewhere(f.ctx, f.alice, []string{"not-an-id"})
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.ChangedElsewhere(f.ctx, f.alice, make([]string, 501))
	wantKind(t, err, core.ErrInvalid)
}

// A version can be given a name by who may write; it travels with the
// document and shows elsewhere only with rights on it.
func TestVersionsCanBeNamed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.put(t, f.alice, f.home.ID, "/a.txt", "base")
	f.put(t, f.alice, f.home.ID, "/a.txt", "final")
	b := f.put(t, f.bob, f.bhome.ID, "/b.txt", "base")
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	w := f.put(t, f.alice, work.ID, "/w.txt", "base")

	name := func(d *core.Document, version int) string {
		for _, v := range d.Versions {
			if v.Version == version {
				return v.Name
			}
		}
		return "?"
	}
	d := ck(f.svc.RenameVersion(f.ctx, f.alice, a.File.DocumentID, 2, "  sent to the client "))
	if name(d, 2) != "sent to the client" || name(d, 1) != "" || d.Version != 2 {
		t.Fatalf("named: %+v", d.Versions)
	}
	_, err := f.svc.RenameVersion(f.ctx, f.alice, a.File.DocumentID, 2, strings.Repeat("x", 121))
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.RenameVersion(f.ctx, f.alice, a.File.DocumentID, 2, "two\nlines")
	wantKind(t, err, core.ErrInvalid)
	_, err = f.svc.RenameVersion(f.ctx, f.alice, a.File.DocumentID, 9, "x")
	wantKind(t, err, core.ErrNotFound)
	_, err = f.svc.RenameVersion(f.ctx, f.bob, a.File.DocumentID, 2, "bob was here")
	wantKind(t, err, core.ErrNotFound)

	// in the tree: with rights on the document, not without
	if l := elsewhere(ck(f.svc.DocumentChanges(f.ctx, f.alice, w.File.DocumentID))); len(l) != 1 || l[0].Node.Name != "sent to the client" {
		t.Fatalf("the name of a version of her own other file: %+v", l)
	}
	raw, _ := json.Marshal(ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID)))
	if strings.Contains(string(raw), "sent to the client") {
		t.Fatalf("the name of a version without rights: %s", raw)
	}

	// an empty name takes it away; a frozen space takes no names
	if d = ck(f.svc.RenameVersion(f.ctx, f.alice, a.File.DocumentID, 2, "")); name(d, 2) != "" {
		t.Fatalf("name taken away: %+v", d.Versions)
	}
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.alice, f.home.ID, core.SpaceSettings{WritePolicy: core.WriteFrozen}))
	_, err = f.svc.RenameVersion(f.ctx, f.alice, a.File.DocumentID, 2, "x")
	wantKind(t, err, core.ErrForbidden)
}

// chg is a node of the tree the asked document has no version on, with the
// file on it that the caller sees most of.
type chg struct {
	Node                            core.Node
	Ref, Key, Author, From, Request string
	Name, Path, DocumentID, LinkID  string
	Version                         int
	Readable, Published             bool
	CreatedAt                       time.Time
}

// elsewhere lists the nodes of a tree that the asked document was never on.
func elsewhere(g *core.ChangeGraph) []chg {
	var out []chg
	for _, n := range g.Nodes {
		if len(n.Versions) > 0 {
			continue
		}
		nf := n.Files[0]
		for _, x := range n.Files {
			if x.Readable && !nf.Readable {
				nf = x
			}
		}
		out = append(out, chg{Node: n, Ref: n.Ref, Key: nf.Key, Author: n.Author, From: n.Parent, Request: n.Request, Name: nf.Name, Path: nf.Path,
			DocumentID: nf.DocumentID, LinkID: nf.LinkID, Version: nf.Version, Readable: nf.Readable, Published: n.Published, CreatedAt: n.CreatedAt})
	}
	return out
}

// at is the node the asked document is on with one of its versions.
func at(g *core.ChangeGraph, version int) string {
	for _, n := range g.Nodes {
		if slices.Contains(n.Versions, version) {
			return n.ID
		}
	}
	return ""
}
