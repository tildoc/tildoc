package core_test

import (
	"encoding/json"
	"strings"
	"testing"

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
	if l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)); len(l) != 0 {
		t.Fatalf("the same content alone is no change: %+v", l)
	}

	// bob changes his file twice: alice sees that, and nothing else
	f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "bob two")
	f.put(t, f.bob, f.bhome.ID, "/geheim.txt", "bob three")
	l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	if len(l) != 2 || l[0].Version != 2 || l[1].Version != 3 || l[0].Key != l[1].Key {
		t.Fatalf("changes: %+v", l)
	}
	if l[0].From != (core.ChangeOrigin{Version: 1}) || l[1].From != (core.ChangeOrigin{Key: l[0].Key, Version: 2}) {
		t.Fatalf("origins: %+v %+v", l[0].From, l[1].From)
	}
	for _, c := range l {
		if c.Readable || c.Author != "bob" || c.CreatedAt.IsZero() {
			t.Fatalf("existence, author and time: %+v", c)
		}
		raw, _ := json.Marshal(c)
		for _, secret := range []string{b.File.DocumentID, f.bhome.ID, "geheim", b.File.LinkID, "sha256", "size", "published\":true"} {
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
	if lb := ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID)); len(lb) != 0 {
		t.Fatalf("bob sees changes although nobody changed the content elsewhere: %+v", lb)
	}
	// nothing about documents the caller can't see
	_, err = f.svc.DocumentChanges(f.ctx, f.alice, b.File.DocumentID)
	wantKind(t, err, core.ErrNotFound)

	// a third path, in a space alice can read: the whole change is there
	work := ck(f.svc.CreateSpace(f.ctx, f.alice, "alice-work", "Work", ""))
	w := f.put(t, f.alice, work.ID, "/entwurf.txt", "base")
	f.put(t, f.alice, work.ID, "/entwurf.txt", "work two")
	l = ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	if len(l) != 3 {
		t.Fatalf("three changes on two paths: %+v", l)
	}
	var open core.Change
	for _, c := range l {
		if c.Readable {
			open = c
		}
	}
	if open.DocumentID != w.File.DocumentID || open.Name != "entwurf.txt" || open.Path != "/entwurf.txt" || open.SHA256 == nil ||
		open.From != (core.ChangeOrigin{Version: 1}) || open.Author != "alice" || open.LinkID != w.File.LinkID {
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
	if _, err := f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, open.Ref); core.KindOf(err) != core.ErrNotFound {
		t.Fatalf("what was taken over is no change any more: %v", err)
	}
	// what was taken over is no change any more; bob's two still are
	if l = ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)); len(l) != 2 || l[0].Readable || l[1].Readable {
		t.Fatalf("after adopting: %+v", l)
	}
	// bob now sees that the content was changed elsewhere, twice (two documents), by alice
	lb := ck(f.svc.DocumentChanges(f.ctx, f.bob, b.File.DocumentID))
	if len(lb) != 2 || lb[0].Readable || lb[0].Author != "alice" || lb[0].From != (core.ChangeOrigin{Version: 1}) || lb[0].Key == lb[1].Key {
		t.Fatalf("bob's view: %+v", lb)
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
	l = ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	var three core.Change
	for _, c := range l {
		if c.Readable {
			three = c
		}
	}
	// the version between was purged there: it continues from the shared start
	if three.Version != 3 || three.From != (core.ChangeOrigin{Version: 1}) {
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
	change := func() core.Change {
		t.Helper()
		l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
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
	if c = change(); !c.Published || c.Readable || c.Request != "granted" || c.SHA256 == nil || c.Name != "" || c.DocumentID != "" {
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
	if l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)); len(l) != 1 {
		t.Fatalf("a new change: %+v", l)
	}
	ck(f.svc.UpdateSpaceSettings(f.ctx, f.bob, f.bhome.ID, core.SpaceSettings{Isolated: true}))
	if l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)); len(l) != 0 {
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
	if l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID)); len(l) != 0 {
		t.Fatalf("empty files joined: %+v", l)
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
	l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	if len(l) != 2 {
		t.Fatalf("changes: %+v", l)
	}
	byName := map[string]core.Change{}
	for _, c := range l {
		byName[c.Name] = c
	}
	bc, cc := byName["b.txt"], byName["c.txt"]
	if bc.From != (core.ChangeOrigin{Version: 1}) || cc.From != (core.ChangeOrigin{Key: bc.Key, Version: bc.Version}) || cc.Version != 2 {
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

	l := ck(f.svc.DocumentChanges(f.ctx, f.alice, a.File.DocumentID))
	names := map[string]core.Change{}
	var closed core.Change
	for _, c := range l {
		if c.Kind != "name" {
			continue
		}
		if c.Readable {
			names[c.NewName] = c
		} else {
			closed = c
		}
	}
	if len(l) != 4 || len(names) != 2 {
		t.Fatalf("changes: %+v", l)
	}
	raw, _ := json.Marshal(closed)
	if closed.Author != "bob" || closed.From != (core.ChangeOrigin{Version: 1}) || strings.Contains(string(raw), "geheim") {
		t.Fatalf("a rename without rights: %s", raw)
	}
	first, second := names["final.txt"], names["final-2.txt"]
	if first.From != (core.ChangeOrigin{Version: 1}) || first.Seq != 1 || first.Version != 1 ||
		second.Version != 2 || second.Seq != 1 || second.From != (core.ChangeOrigin{Key: second.Key, Version: 2}) {
		t.Fatalf("readable renames: %+v %+v", first, second)
	}
	// a name is nothing to ask for or take over
	wantKind(t, f.svc.RequestChange(f.ctx, f.alice, a.File.DocumentID, closed.Ref), core.ErrNotFound)
	_, err := f.svc.AdoptChange(f.ctx, f.alice, a.File.DocumentID, first.Ref)
	wantKind(t, err, core.ErrNotFound)
	// the holder's own file keeps its name
	if d := ck(f.svc.GetDocument(f.ctx, f.alice, a.File.DocumentID)); d.Name != "a.txt" {
		t.Fatalf("a rename elsewhere reached this file: %s", d.Name)
	}
}
