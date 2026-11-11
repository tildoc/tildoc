# History and versions

How tildoc keeps the history of a file, how histories of different files meet,
and who sees what of it. This is the core of the product; everything here is
binding for code, schema, API and UI. The short rules are in `AGENTS.md`, the
decisions and their dates in `PLAN.md` (Phase 52).

Contents: [principles](#1-principles) · [terms](#2-terms) ·
[data model](#3-data-model) · [how a version comes to be](#4-how-a-version-comes-to-be) ·
[the tree](#5-the-tree) · [who sees what](#6-who-sees-what) ·
[publishing and asking](#7-publishing-and-asking) ·
[acting on the history](#8-acting-on-the-history) ·
[history of places](#9-history-of-places) ·
[live updates and the list marker](#10-live-updates-and-the-list-marker) ·
[bundles and backups](#11-bundles-and-backups) · [invariants](#12-invariants) ·
[code map](#13-code-map) · [what can be optimized](#14-what-can-be-optimized) ·
[blind spots](#15-blind-spots)

## 1. Principles

1. **Identity by act.** A Document exists because somebody did something: an
   upload to a new path, a new file, a copy. It is never found by its content.
   Equal content shares the stored Blob and nothing else.
2. **A Version belongs to one Document.** It is added only by a write addressed
   to that Document (its path or id). Nothing is ever written into another
   holder's Document.
3. **Histories meet by content.** Documents that hold the same content in any
   Version are *joined*. All joined Documents show the same tree.
4. **The tree is derived, never stored.** It follows from `document_versions`
   (and `entry_events` for renames). Stored are only acts of people: a restore,
   a take-over, a publication, a request, a name.
5. **Existence is visible, content is not.** That a Version exists elsewhere,
   by whom and when, shows to every holder. Its content, name and place show
   only with rights on that Document, or after its author published it.
6. **Explicit steps only.** Seeing, asking, publishing and taking over are
   separate acts by a person. No step implies the next.

## 2. Terms

| Term | Meaning |
|---|---|
| Document | A file as a thing with a history. Lives in one Space. |
| Version | One content of a Document, numbered from 1. Numbers rise and may have gaps (purged). |
| Blob | Stored content, addressed by SHA-256. Shared by every Version with that content. |
| Link | A place of a Document: folder + name. |
| Joined | Two Documents hold the same Blob in some Version, directly or through others. |
| Tree | All Versions of all joined Documents, as one graph. |
| Node | A Version in the tree. Versions with equal content are one node. |
| Holding | Another Document that has the content of one of this Document's Versions. |
| Change (API) | A node that belongs to another Document, or a rename of it. |
| Publication | The author of a Version (or rename) makes it readable to a Space. |
| Request | A holder asks the author for a publication. |
| Isolated Space | A Space that takes no part in any tree. |

## 3. Data model

```mermaid
erDiagram
    documents ||--o{ document_versions : has
    blobs ||--o{ document_versions : "content of"
    documents ||--o{ entries : "placed by (Link)"
    documents ||--o{ entry_events : "history of places"
    document_versions ||--o{ version_publications : "published to a Space"
    entry_events ||--o{ event_publications : "rename published to a Space"
    document_versions ||--o{ change_requests : "asked for"
    entry_events ||--o{ change_requests : "asked for"
    documents ||--o{ history_seen : "last looked at, per user"
```

| Table / column | Stored or derived | What it says |
|---|---|---|
| `document_versions(document_id, version, sha256, created_by, created_at, source)` | stored | The history itself. |
| `document_versions.restored_from` | stored | This Version re-added the content of an earlier one of the same Document. |
| `document_versions.taken_from_document/_version` | stored | This Version was taken over from another Document (source `adopt`). |
| `document_versions.name` | stored | What its people call the Version. Empty: its number. |
| `documents.copied_from/copied_version` | stored | The Document is a copy; one Version, taken from there. |
| `entry_events` | stored by triggers | Placed, renamed, moved, trashed, restored, removed. |
| `version_publications`, `event_publications` | stored | Author made a Version / a new name readable to a Space. |
| `change_requests` | stored | A holder asked; status `open`, `granted`, `declined`, `withdrawn`. |
| `history_seen` | stored | When a user last looked at a Document's tree. |
| Continuation inside one Document (`continued_from`) | derived | A Version has the content of an earlier node (variant or Version). |
| Joined set, tree, nodes, edges, Holdings | derived | `joined_documents()` + `changeNodes`. |
| Notification centre | derived | From `change_requests`. |

Constraints live in the schema, not only in Go: a Version number is at least
1, `restored_from` is smaller than the Version and only with source `restore`,
`taken_from_*` only with source `adopt` and never the Document itself, a
request names exactly one of Version or rename.

## 4. How a Version comes to be

| Act | Result | `source` |
|---|---|---|
| Upload to a path that has no file | New Document, Version 1 | `web`, `api`, `webdav`, `sftp`, `s3`, `drop` |
| Upload to a path that has a file | New Version of that Document | same |
| Same content again to the same path | Nothing | - |
| Save in the text editor | New Version | `editor` |
| End of an office session | New Version | `office` |
| Copy | New Document with one Version, `copied_from` set | `copy` |
| Restore an earlier Version | New Version with that content, `restored_from` set | `restore` |
| Take over a Version from another Document | New Version with that content, `taken_from` set | `adopt` |
| Plugin delivers a result as a Version | New Version, only over the content it worked on | `plugin` |

**Continuation rule.** Clients save in patterns (write a temp file, delete the
old, rename). These are matched *by path*, never by content: `reviveTx` (a
file written again where one was just removed), `retireLinkTx`,
`renameByCopyTx` (S3 copy + delete is a rename and keeps the Document).

**Variants** (searchable PDF, image-only PDF) are data derived from a Blob by
plugins. They are not Versions. A variant uploaded as a file becomes a Version
that *continues from* that variant; this is derived from the hashes.

## 5. The tree

### 5.1 Joined set

`joined_documents(doc, hub)` in `0001_init.sql` is the only place that walks
the join. Starting at one Document it follows shared Blobs in both directions
until nothing new is found.

Not joined:
- empty content;
- content held in `changeHubLimit` (50) Spaces or more (a template, a logo),
  or by 1,000 Versions (SQL `widely_held`). Copies inside one Space count
  once, so nobody takes a tree apart by storing copies of their own;
- Documents in the trash;
- Documents in isolated Spaces (and nothing is reached *through* them).

### 5.2 Nodes and edges

`changeNodes` turns the Versions of the joined Documents into the tree, seen
from one Document ("this"):

1. Every Version of this Document is a node on the main line.
2. Every Version of another Document is a node, **unless** its content is in
   the tree already. Then it *is* that node: the Version of this Document if
   it has the content, else the node of the Document created first.
3. Each node continues from the node before it in its own Document (`from`).
   A Document that started on its own has a first node without origin
   (`from.version` 0).
4. Where a path reaches a node that exists already, the edge is listed in
   `joins`.
5. `held` lists, per Version of this Document, the other Documents that have
   exactly that content, with `earlier` when they had it first ("continues").
6. A rename of a joined Document is a node of kind `name`, after the Version
   that was current then.

```mermaid
flowchart TD
    T1["Team file v1 (empty draft)"] --> M["Team file v2 = Private file v1"]
    M --> P2["Private file v2"]
    M --> B2["Bob's file v2"]
    B2 --> B3["Bob's file: renamed"]
    P2 -. taken over .-> T3["Team file v3 = Private file v2"]
```

The same graph for all three files; only the main line and what can be read
differ. Limits: `changeRowLimit` (1,000 rows per answer; `truncated` says
when it cut, and the History tab shows that).

### 5.3 Addressing

A node of another Document is addressed by `changeRef` (a hash of Document id
and Version, or of the rename's id), never by the other Document's id. Inside
one answer, Documents are named `d1`, `d2`, ... (`key`); these keys mean
nothing outside that answer.

## 6. Who sees what

For a node of another Document, seen by someone who can open the Space of
their own joined Document:

| What | Always | Author published it to your Space | You have rights on its Space |
|---|---|---|---|
| That it exists, author, time | yes | yes | yes |
| Position in the tree | yes | yes | yes |
| Content, size, hash, type | no | yes | yes |
| File name, path, Space, Document id, link | no | no | yes |
| Name of the Version | no | no | yes |
| New name of a rename | no | yes (the rename, published separately) | yes |

Not shown at all: anything to someone who only has the file as a single-file
share; anything about or to an isolated Space.

Instance permissions (administrator included) give none of this. Reading
content as a file needs `download` in the Space it was published to, or on the
other Document.

## 7. Publishing and asking

```mermaid
stateDiagram-v2
    [*] --> Exists: a Version is written
    Exists --> Asked: a holder asks (request open)
    Asked --> Published: author grants
    Asked --> Declined: author declines
    Asked --> Withdrawn: requester withdraws
    Asked --> Published: maintainer approves on the command line
    Exists --> Published: author publishes on their own
    Published --> Exists: author takes it back
    Declined --> Asked: asked again
```

- **Who publishes:** only the author of the Version (`created_by`) or of the
  rename (`actor_id`), who must still be able to see the Document. Nobody
  approves the author.
- **Where to:** any Space with a joined Document that does not have that
  content already. Of a Space the author can't open, only its name and owner
  are shown.
- **What it gives:** `view` and `download` of that one Version to whoever has
  them in the target Space (`changeCaps`). For a rename: the new name.
- **When the author can't:** `tildoc request approve <id>` by the instance
  maintainer.
- **Audit:** `change.publish`, `change.unpublish`.

## 8. Acting on the history

| Action | Needs | Effect |
|---|---|---|
| Look at an own earlier Version | `view` | Shown read-only in preview or viewer. |
| Look at a Version of another Document | readable content (section 6) + `download` | Shown read-only in a dialog. Office formats: a file sheet with download. |
| Compare before taking over | as above, text up to 2 MB | Diff against the current Version. |
| Take over | readable content + `write` here | New Version here (`adopt`). The other Document is untouched. |
| Use a name from elsewhere | readable name + `write` here | This file is renamed, by hand. |
| Restore | `write` | New Version with the old content. |
| Name a Version | `write` | `document_versions.name`; empty takes it away. |
| Purge a Version | `purge` | Row deleted, logged in `purge_log`; publications and requests of it go with it. |

The write policy of the Space applies to all of these (`write_policy_allows`;
a frozen Space changes nothing).

## 9. History of places

`entry_events` records where a Document was placed, renamed, moved, trashed,
restored and removed, with the actor. It is written by the triggers
`entries_history` and `folders_history` (a folder rename or move is a `moved`
event of every file below). Go inserts only what a bundle or backup brings.
Every transaction that changes Links or Folders calls `actAs` first.

Own events show in the History tab. Of other Documents only **renames** enter
the tree; moves do not.

## 10. Live updates and the list marker

- **Live:** triggers send `change` on a new Version, a publication and a
  request. The event hub resolves the joined Documents and tells the viewers of
  their Spaces to reload. Nothing about the content travels in the event.
- **Marker:** a file row shows a dot when another Document in its tree has a
  Version or rename newer than the user's last look (`history_seen`; before
  the first look: newer than the Document). Content the file has itself is
  nothing new. Opening the History tab clears it. Asked per list with
  `POST /documents/changed-elsewhere`, at most 500 ids.

## 11. Bundles and backups

- A Space bundle carries Versions with `restored_from`, `taken_from`, `name`,
  and the `events` of each Document. Imports validate all of it and go through
  the normal ingest rules.
- Server backups additionally carry `version_publications`,
  `event_publications`, `change_requests`, `history_seen`.
- `TestBackupCoversEveryColumn` fails for any column that is not handled.

## 12. Invariants

Each is guarded by a test in `internal/core` (`identity_test.go`,
`changes_test.go`) or by the schema.

1. No write creates, links, forks or merges a Document because of its content.
2. A Version is never added to a Document other than the addressed one.
3. Version numbers of a Document rise without reuse; concurrent writes leave
   no gap and no duplicate.
4. Without rights or publication, an answer about another Document contains no
   name, path, Space, size, hash, type or id of it.
5. A publication never gives more than `view` and `download` of one Version.
6. Only the author publishes; instance rights do not.
7. An isolated Space appears in no tree and sees none.
8. Empty and widely held content joins nothing.
9. Taking over, restoring and naming need `write` and obey the write policy.
10. `entry_events` is complete: every change of a Link or Folder leaves one.

## 13. Code map

| Concern | Where |
|---|---|
| Writes, continuation rule | `internal/core/ingest.go`, `files.go` |
| Joined set | SQL `joined_documents` (`internal/db/migrations/0001_init.sql`) |
| Tree, Holdings, take over, marker | `internal/core/changes.go` |
| Publishing, requests, notification centre | `internal/core/publish.go` |
| What a publication gives | `changeCaps` in `internal/core/permissions.go` |
| Live events | `internal/core/events.go`, triggers at the end of `0001_init.sql` |
| Versions of a Document, names | `internal/core/documents.go` |
| Layout of the graph (pure) | `web/src/lib/history.js` |
| History tab | `HistoryGraph.svelte`, `DocDetails.svelte` |
| Dialogs | `PublishDialog`, `CompareDialog`, `ChangeViewDialog`, `NotificationCenter` |
| List marker | `historyNews.svelte.js`, `FileTable.svelte` |

## 14. What can be optimized

Measured on 300,000 Documents with 450,000 Versions (`.data/perf`):
`joined_documents` under 1 ms for a Document that shares nothing (once the
session has its plan), 25 ms for a set of 49 Documents with 289 Versions.

Done:
- `joined_documents` is plpgsql, so its plan is kept per session. Planning
  the nine joins cost 7 ms per call, running them 0.5 ms.
- Reading the content of a node (many range requests for a PDF) remembers
  for 30 seconds which Version a reference names (`nodeCache`). Rights are
  checked on every request; only the walk through the tree is saved. Price:
  a Version purged or a Space isolated elsewhere stays readable to those who
  had it open for up to 30 seconds.
- The marker walks each joined set once per request and answers for all its
  listed members (before: once per listed file, 0.8 s for 49 files of one
  set).

Open:
1. **Asking and taking over still compute the whole tree** to resolve one
   `changeRef`. They are single clicks, so this is accepted. A reference that
   resolves on its own (Document id and Version sealed with a server key)
   would remove it.
2. **The marker costs one query per joined set in a list.** A folder of 200
   files in 200 different sets is 200 queries.
3. **The tree itself is not asked "does it share anything" first**; marker
   and event hub are.
4. **`widely_held` is evaluated per Version in the walk.** A per-Blob counter
   maintained by trigger would make it a lookup, at the price of a stored
   number that must stay right.
5. **Three round trips for one History tab** (document, tree, events) and a
   reload of all three on every live event. One answer would do.
6. **Node identity depends on document order.** Which Document "owns" a
   shared node is the one created first. Ordering by the time the content
   first appeared would be closer to what people expect and is the same cost.
7. **A stored set id** (one id per joined set, maintained on write) would
   remove the recursion from every read. It contradicts "derived, never
   stored" and must be maintained on purge, trash, isolation and the hub
   limit. Only worth it if the measurements above become a problem.

## 15. Blind spots

Ordered by how much they can hurt.

1. **Strangers are joined by any equal file.** Two people who never worked
   together but both uploaded the same downloaded PDF see each other's display
   name and the times of every Version of the other's file. Below 50 holders
   nothing stops this. On an instance with several organisations this
   discloses who works with what. Isolation is opt-in per Space. Options: join
   only inside a Team or organisation by default; or require one side to have
   rights on the other, or a first explicit "follow".
2. **Existence can be probed.** Uploading a file answers "does somebody here
   have exactly this file, who, and since when". This is the known side
   channel of content-addressed storage, here shown in the UI.
3. **A tree can still be cut, with effort.** Content held in 50 Spaces, or
   by 1,000 Versions, joins nothing. Copies in one Space no longer count
   (before, 49 uploads sufficed). Someone who may create 50 Spaces, or who
   uploads 1,000 copies, still removes the tree for all holders, open
   requests included. Both leave a trail in the audit log; neither is
   limited.
4. **Showing who changed what, across Spaces, is monitoring of people.** In
   many jurisdictions this needs a legal basis or works-council agreement. Not
   legally reviewed. There is no setting to hide authors.
5. **Large trees are cut.** Above 1,000 rows the answer says `truncated` and
   the History tab shows a note; which part is missing is not chosen (order
   of creation). Not tested at the limit.
6. **"The same tree" means the same contents, not the same picture.** Each
   viewer's own Versions absorb equal content, rights differ, keys differ per
   answer, and trashing a Document removes its nodes for everyone.
   `TestJoinedDocumentsShowTheSameTree` asserts that every member of a set
   shows exactly the contents of the whole set and that no edge leaves the
   answer; it does not compare the edges between members.
7. **The graph is not a tree.** Content that returns (A, B, A again in
   another Document) creates edges back up. The layout draws them; the term
   and some code comments assume a tree.
8. **Tiny files join by accident.** Empty content is excluded, but `{}`, a
   single newline or a short standard text joins unrelated Documents until 50
   holders are reached.
9. **Author is one person.** A Version made by an office session with several
   editors, by a plugin or by an API key has at most one `created_by`. With
   none (plugin, deleted user) nobody can publish; only the maintainer's
   command works. Not checked: whom an office session with several editors
   names.
10. **Time decides several things.** "Continues", the Version a rename
    belongs to and the marker compare `created_at` values. Imported Versions
    keep their original times, so an import can place nodes before existing
    ones and never raises a marker.
11. **Rights on a single file do not count.** "Readable" means rights on the
    other Document's Space. Someone who holds that Document only through a
    single-file share is treated as without rights.
12. **Publications outlive their reason.** After a Space is isolated or a
    Document leaves the set, its publications and requests stay in the tables,
    unreachable but not removed.
13. **No merge.** Two paths can only be reconciled by taking one over
    completely. Planned for text (three-way), not for binary formats.
14. **Moves are not part of the tree**, only renames. A folder rename shows
    as `moved` and so does not reach other holders either.
15. **Names of Versions** are not audited, can't be published, and are not
    covered by requests.
16. **A path can't be removed.** Because nothing of the tree is stored, there
    is nowhere to record "hide this path for everyone" (planned idea).
17. **Marker gaps.** Only the first 500 rows of a list are asked about; search
    results are not marked; there is no "mark all as seen".
18. **Tests.** The continuation rule is tested in `core` and through real
    clients, not adapter by adapter. The limits (row limit, hub limit at
    exactly 50, large sets) have one test each at most.
