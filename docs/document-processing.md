# How tildoc processes documents

What happens to a file from the moment it arrives until it is deleted for
good: how it is stored, checked and processed, when a write becomes a new
version, how duplicates are kept out, and who gets to see what. This guide
is for people who use or run tildoc. The history tree and places are
explained in [Files, history and places](files-history-places.md); this
guide links there instead of repeating it.

Contents: [in short](#in-short) · [the life of a file](#the-life-of-a-file) ·
[ways in](#ways-in) · [processing](#processing-checks-text-and-variants) ·
[stored once](#stored-once-how-duplicates-are-avoided) ·
[new version, new document or nothing](#new-version-new-document-or-nothing) ·
[desktop programs](#desktop-programs-and-their-save-patterns) ·
[who sees what](#who-sees-what) · [newer versions](#who-gets-a-newer-version) ·
[share links](#share-links-after-the-file-changed) ·
[working at the same time](#working-at-the-same-time) ·
[trash, purge, export](#trash-purge-and-export) ·
[good to know](#good-to-know) · [for administrators](#for-administrators)

## In short

- **tildoc decides by what you do, never by what a file contains.** Writing
  to the path of a file adds a version to that file. Writing to a new path
  makes a new file. Equal content never merges two files.
- **Bytes are stored once.** The same content uploaded by ten people in ten
  spaces takes the room of one file. Rights, names, tags and history stay
  with each file.
- **Nothing is overwritten.** Every write that changes the content adds a
  version. Earlier versions stay until somebody with the right to purge
  removes them.
- **Rights are checked on every request**, by every channel: web, REST,
  WebDAV, SFTP, S3, office editing, share links and plugins.
- **A newer version reaches exactly the people who can open the file.**
  Holders of other files with shared history see only that something
  happened, by whom and when, until the author shares that one version.
- **Two writers at the same time: the last save wins.** Nothing is lost,
  the earlier save stays as a version. The text editor lets only one window
  edit a document at a time; an office session collects all its saves into
  one version.

## The life of a file

```mermaid
flowchart TD
    A["A file arrives<br/>web, WebDAV, SFTP, S3, API, drop link,<br/>Drop-In key, office, text editor, import"] --> B["Rights checked<br/>for this space and path"]
    B --> C["Bytes received, SHA-256 computed<br/>stored only if new"]
    C --> D{"Is there a file<br/>at this path?"}
    D -- "no" --> E["New document, version 1"]
    D -- "yes, other content" --> F["New version of that document"]
    D -- "yes, same content" --> G["Nothing changes"]
    E --> H["Plugins check and process<br/>the content, once per content"]
    F --> H
    H --> I["Readable, searchable, in the history"]
    I --> J["Trash, then purged after the retention time"]
```

1. **Arrival.** A file comes in through one of the [ways in](#ways-in). The
   channel decides little: the same rules apply to all of them, with the few
   exceptions named below.
2. **Rights.** Before any byte is kept, tildoc checks that you may add a new
   file or change an existing one in that space. A new file needs the right
   to add, a new version the right to write.
3. **Storing.** While the bytes arrive, tildoc computes their SHA-256 hash.
   If the server already has this content, nothing new is stored. A file
   above the upload limit is refused. A client that states the hash of its
   upload in advance gets a refusal when the bytes do not match.
4. **Document and version.** tildoc then decides by the path whether this is
   a new document, a new version or nothing (see
   [the table](#new-version-new-document-or-nothing)).
5. **Processing.** New content is handed to the processing plugins: text
   extraction, OCR, and whatever the administrator installed (for example a
   virus scanner). Content that a plugin holds stays unreadable until the
   plugin is done.
6. **Living with it.** The file can be renamed, moved, given more places,
   tagged, shared, edited. Every change of content is a version; every
   change of a place is recorded in the history of places.
7. **Trash and purge.** Deleting puts the file in the trash. After the
   retention time (30 days unless the administrator set otherwise) or when
   somebody empties the trash, it is purged. Its bytes go when no other file
   on the server still has them.

## Ways in

| Way | Who writes | What it creates |
|---|---|---|
| Upload in the web interface, REST API | you | New file at a free path; new version at a taken path. Folders in a dropped folder structure are created. |
| WebDAV, SFTP, S3 | you, with an app password, access key or SSH key | The same, plus the recognition of [desktop save patterns](#desktop-programs-and-their-save-patterns). |
| ZIP import (web) | you | Each entry is uploaded as above: an entry whose path is taken becomes a new version of that file. |
| Space import (`.tildoc` file) | you | Documents with their whole history, credited to you. A place that already shows the same content is kept unchanged; a name taken by different content gets "(imported)" added. Never a new version of an existing file. The file must carry every content it names, and this server's plugins process it again. |
| Drop link (anyone with the link) | stored in the name of whoever created the link | Always a new file. A taken name gets a number, "invoice (2).pdf". Nothing that is there is shown or touched. |
| Drop-In key (scanner, mail gateway) | stored in the name of the key's owner | Always a new file, as with a drop link. The key sees nothing. |
| New empty file (web) | you | Always a new file; a taken name is refused. |
| Text editor | you, in the window that holds the document | A new version on every save. |
| Office (ONLYOFFICE or Collabora) | the people in the session | One new version when the session ends. |
| Copy | you | A new document with one version, which remembers what it was copied from. |
| Make an earlier content current, take a version over | you | A new version with that content. |
| Plugin result as a version | the plugin (no person) | A new version, only on top of the exact content the plugin worked on. |

## Processing: checks, text and variants

Processing belongs to plugins: separate programs, each in its own container,
which get one file at a time and can fetch nothing else. tildoc itself does
not know what a plugin does. What applies to you:

- **Once per content.** A plugin works on content, not on a document. The
  same bytes in ten spaces are processed once, and the results (text,
  variants, facts, tags) count for every file with that content.
- **One after another.** Plugins run in the order of their priority. A
  scanner usually runs first, OCR later.
- **Held while it is checked.** A plugin can declare that files stay closed
  while it works on them ("hold"). Until it is done, nobody can open, download,
  preview or edit the content, and search does not look inside it. Name, size
  and status stay visible. The web interface and WebDAV answer "locked", S3
  asks the client to retry later, SFTP refuses.
- **Blocked.** A plugin can block content for good (a virus scanner that
  found something). Blocked content can't be opened by anyone.
- **Only new content is held.** Content that was on the server before a
  plugin was enabled is processed but stays readable meanwhile. Uploading
  content that was checked already makes it readable at once.
- **Per space.** Holds and blocks count only in spaces the plugin applies
  to. An administrator can allow spaces to opt out of a plugin; a space that
  opted out is not affected by its holds and blocks.
- **When a check fails.** A holding plugin that fails keeps the file closed
  and nothing else runs on it. Whoever manages the space can release it; the
  release is logged. Disabling a plugin ends what it held or blocked.
- **Text.** The text extraction plugin stores the text of a content. It is
  used for search, for the text view and for search snippets.
- **Variants.** OCR makes a searchable PDF and similar derived files. These
  are **variants**, not versions: they hang below the content they were made
  from, are shown next to the file, and can be opened like the file. When a
  variant provides text, its text stands for the file in search.
- **Results follow the rules of each space.** A plugin gets the rights it
  declared and no more, and only within the space's own rules for plugins: a
  frozen space gets no new tags from plugins; a space that takes no new
  versions gets no plugin version either.

Office working copies (the saves during an office session) are not processed;
only the version made at the end of the session is.

## Stored once: how duplicates are avoided

The **bytes** and the **document** are kept apart.

- **The same file means the same bytes.** Content is identified by its
  SHA-256 hash. Two uploads are the same content only if every byte is equal.
  A PDF saved again by a program, a photo with other metadata, a text with
  one more space: all different content.
- **Stored once per server.** Content that exists already is not stored
  again, in whichever space, under whichever name, by whomever. A copy stores
  nothing new either. Text, variants and previews derived from it exist once.
- **Equal content does not join identities or rights.** Anna's `invoice.pdf`
  in the team space and Ben's `invoice.pdf` with the same bytes in his
  personal space are two documents. Each has its own versions, names, tags,
  places, shares and rights. A new version of Anna's file does not change
  Ben's. Deleting one leaves the other. Rights on one give nothing on the
  other.
- **Equal content joins histories.** Files that had the same content at some
  point share one history tree, so each sees that the other exists. What that
  shows and to whom is in [Files, history and places](files-history-places.md#who-sees-what).
- **The same content to the same path is nothing.** Anna uploads
  `invoice.pdf` again, unchanged: no version, no new file, nothing to process.
- **The same content to another path is a new file.** Anna uploads the same
  `invoice.pdf` to another folder: a second document, no new bytes. If the
  two files should be one, give the document a second place instead
  ("Places" in "History and places"), or move it.
- **The same content through a drop link or Drop-In key is a new file every
  time.** These never touch what is there, so they can't tell.
- **Encryption** of stored content is per server, not per space. That is what
  makes storing once across spaces possible.

### The privacy side

- **A hash opens nothing.** No part of tildoc gives content for a hash, and
  an upload that states a hash must still bring the bytes. A hash only says
  which nodes of a history are the same content.
- **Existence can be tested.** Whoever uploads a file learns from its history
  whether the same content is already on the server, and who brought it
  when. That is the price of storing once and of shared histories.
- **Isolated spaces** take no part in shared histories: their files show
  nothing of elsewhere and nothing of them shows elsewhere. Their bytes are
  still stored once.

## New version, new document or nothing

The rule is the same everywhere: **the path decides**. "Path" means space,
folder and name.

| You do | Result |
|---|---|
| Write to a path where no file is | New document, version 1. |
| Write to a path where a file is, other content | New version of that document. Every place of the document shows it. |
| Write to a path where a file is, same content as now | Nothing. |
| Write content the file had in an earlier version | New version with that content (in the history: the file moves back to that node). |
| Rename or move within a space | Same document, same version, another place. |
| Move a file to another space | The document moves with its history if this was its only place. Shares of it with people and its share links end, because they were given for the old space. If it has other places, the moved place becomes a copy. |
| Rename or move a file onto the place of another file (with "overwrite") | The other file gets the moved content as a new version; the moved file's place goes (see below). |
| Copy | New document, one version, knows its origin. |
| Upload through a drop link or Drop-In key | Always a new document. |
| Save in the text editor | New version, if the text changed. |
| End an office session | One new version, if the content changed. |
| Make an earlier content current, take a version over from a joined file | New version with that content. |
| Plugin result as a version | New version, only if the file still has the content the plugin worked on. |
| Import a `.tildoc` file | New documents with their history; a place that already shows the same content keeps its document. |

Version numbers rise by one per change and are never reused. Two writes at
the same moment get two numbers, one after the other.

A write can also be made **conditional** through the REST API: "only if the
file is still this one" (If-Match with its ETag), "only if no file exists"
(If-None-Match: \*), "only if the bytes have this hash" (X-Content-SHA256).
WebDAV and S3 honour the same two headers, If-Match and If-None-Match, and refuse the write with 412 when the condition fails. SFTP writes are not conditional.

### What happens to the moved file in "rename over"

When a program renames a file onto the place of another one, the content
goes to the file that was there, as its new version. The renamed file itself:

- if it was a **short-lived temporary file** (one version, one place,
  created within the last two minutes), it is removed completely and does
  not fill the trash;
- otherwise its place goes to the trash, and the document with it if that
  was its last place.

## Desktop programs and their save patterns

Many programs do not write a file in place. They write a temporary file and
then put it where the original was. tildoc recognizes these patterns **by
path and time**, never by content, so the file keeps its identity and
history. The time is the **provenance window**: two minutes unless the
administrator changed it.

```mermaid
sequenceDiagram
    participant P as Program (WebDAV, SFTP, S3)
    participant T as tildoc
    P->>T: write ~report.tmp
    Note over T: new short-lived document
    P->>T: rename ~report.tmp onto report.docx
    Note over T: report.docx gets a new version,<br/>~report.tmp disappears without trace
```

| Pattern | Typical for | What tildoc does |
|---|---|---|
| Write a temp file, rename it onto the original | LibreOffice, many editors over WebDAV and SFTP | The original gets a new version; the temp file goes without a trace. Works in every channel. |
| Delete the original, then write or rename a new file to its path | some WebDAV and SFTP clients, rsync-like tools | If the path is written within two minutes of the delete, by a file protocol (WebDAV, SFTP, S3), and the deleted file is in the trash (that was its last place), it comes back and the write becomes its new version. Only for the person who deleted it: anyone else writing there makes a new file, and the deleted one stays in the trash. |
| Copy to the new name, then delete the old one | S3 clients (S3 has no rename) | If the same person copies and then deletes the only place of the original within two minutes, and the copy is unchanged, the copy's place takes over the original document. The rename keeps the history. |
| Rename shortly after upload | upload tools that write `.part` files | Within two minutes, by the same person and a file protocol, the new name also counts as the place the file was imported to ("original path"). |

What tildoc does **not** recognize:

- **Rename the original away, write the new file, delete the renamed
  original** (for example `report.docx` → `report.docx~`, new
  `report.docx`, delete `report.docx~`). The new file is a new document; the
  original goes to the trash with its history. Its history can be brought
  back by restoring it from the trash, or by uploading the new content to
  the original's path instead.
- **Anything slower than the provenance window.**
- **A file edited elsewhere and uploaded under a new name.** It is new
  content at a new path: a new document. Upload it to the path of the
  original to keep one history.

The web interface and the REST API never revive deleted files: a new upload
after a delete is a new document.

## Who sees what

### How rights come together

Rights belong to **spaces** and **documents**, and they only add up. There
is no "deny".

| Source of rights | Gives |
|---|---|
| Owner of a personal space | Every right in it. |
| Manager of a team | Every right in the team's spaces. |
| A grant on a space, to you or to a team you are in | The rights of its role, plus any single rights added. |
| A grant on a single file (a "file share") | At most view, download and write, on that one document: all its versions and places, also future versions. Only while the space allows file shares. |
| A version published to your space by its author | View and download of that one version (see [publishing](files-history-places.md#who-sees-what)). |
| A share link | What the link's preset allows, never more than its creator holds right now. |
| An API key | What you hold, narrowed to the spaces and permissions of the key. |
| An app password or access key (WebDAV, SFTP, S3) | What you hold, optionally narrowed to one space and to reading. |
| A Drop-In key | Only uploading into one space or folder. It sees nothing. |
| Instance roles, administrator included | Nothing in documents. Administrators manage users, teams, plugins and settings; they read files only where they have space rights like everybody else. |

The built-in space roles:

| Role | Can |
|---|---|
| Restricted viewer | See files, preview them in the browser, read their text, search. No download. |
| Viewer | The same, plus download and export. |
| Editor | The same, plus add files, write new versions, tag, use Drop-In. |
| Manager | The same, plus move out of the space, delete, purge, manage the space, share it. |

**Space rules** limit everybody, the owner included, whatever the roles say:

| Write policy | Effect |
|---|---|
| Open | Normal. |
| Append only | New files can be added. Nothing that exists can be changed, renamed, moved or deleted. Tags still work. |
| Read only | Nothing can be added or changed. Tags still work. |
| Frozen | Nothing changes at all, tags and processing results included. |

Changes to what exists (new versions, renames, moves, deletes) are refused
by the database itself when the policy does not allow them, so no channel
and no program can get around it. Plugins have a policy of their own.

**What "view" and "download" mean.** With view you see a file, its versions
with their names, its variants, its extracted text and search snippets, and
you can preview it in the browser (PDF, plain text and common images). Taking
the file away as a file, by any channel, needs download. Export needs export
and download.

### What reaches whom

| Information | Who sees it |
|---|---|
| The file, its current and earlier versions | Everybody with view on the document (through the space or a file share). Download needs download. |
| The names given to versions | Everybody with view on the document. In the history of a joined file: only with rights on that file or after its author published that version. |
| Variants (OCR results) | Everybody who can view a document with that content. |
| Extracted text | Everybody with view on a document with that content. Not while a plugin holds or blocks it. |
| Search hits | Only files in spaces you can open, and only their current version. Files you hold through a single-file share are not searched. While content is held or blocked, it is found by name only, without snippet. |
| The history tree of joined files | People who can open the space of their own file. Of other files: that a version exists, who made it and when, and the hash of its content. Content, size, type and names only with rights on that file or after publication; file name, folder and space only with rights. Not shown at all to someone who has the file only as a single-file share, and not in isolated spaces. |
| Places (paths) of a file | People who can open its space. A single-file share shows the file without its folder and without its other places. |
| "Same content in other documents" | Only files in spaces you can open. |
| The dot "new in the history" in file lists | Only for files in spaces you can open. It says that something happened in a joined file, nothing about what. |
| Notification centre | Your own requests and their answers; requests for versions you made, with who asked from which space. |
| Spaces you can publish to | When you publish a version you made: the names and owners of the spaces that hold a joined file. |
| Live updates | Only for spaces you can open. An update says only that something in a space or document changed; your browser then asks again, with your rights. A right taken away stops live updates within 30 seconds. |
| Share link visitors | The target of the link only: see [share links](#share-links-after-the-file-changed). |

## Who gets a newer version

A new version **is the file** for everybody who can open the file. There is
no extra step to share it.

| Somebody who… | gets the newer version? |
|---|---|
| has rights in the file's space | Yes, at once. |
| has the file as a single-file share | Yes: the share is for the document, all versions. |
| opens a share link of the file or of its space | Yes: a link always shows the current version. |
| is in the same office session | Yes, the session's state. |
| holds a copy | No. A copy is its own document with the content of the moment it was made. |
| holds a joined file in another space | No. They see that a version exists, by whom and when. Its author can publish it to their space; they can ask for it. |
| got an earlier version published | No. A publication gives one version. A newer version needs its own publication. |
| downloaded the file or a ZIP before | No. |

Two consequences to keep in mind:

- **Whoever can write decides what readers get.** Somebody with write
  rights who saves a new version changes what every reader of the file,
  every person with a file share and every visitor of its share links sees.
- **A file moved to another space leaves its file shares and share links
  behind**: they end, because they were given for the old space.

## Share links after the file changed

| Kind of link | Shows | After a change |
|---|---|---|
| Link to a file | Its name, size, type and date; preview, and download if the link allows it | Always the current version. Renamed: the new name. Moved inside the space: still works. Moved to another space: ends. In the trash: shows nothing; restored: works again. Never older versions, the history, text or variants. |
| Link to a space | Its folders and files, with the same details | Always the current state of the whole space. |
| Drop link | Only the name of the target | Takes uploads; shows nothing of what is there. |

A link stops working when it expires, is revoked, when the space no longer
allows that kind of link, when public links are switched off on the server,
when its creator is no longer active, or when its creator no longer holds
what the link gives (view, or view and download). A "restricted" link shows
only what a browser can display (PDF, plain text, common images) and offers
no download.

## Working at the same time

| Situation | What happens |
|---|---|
| Two people open the same text file in the editor | Only one window edits; the others are read-only and follow live. The editing window renews its hold every few seconds; if it is closed or loses its connection, the file is free again after 15 seconds. You can take a file over from your own other window, not from someone else. |
| A new version arrives while you edit text (by upload, WebDAV, …) | The editor shows it. When you save, you see your changes first and a warning that a newer version exists. If you save, your text becomes the next version: **your save wins**; the other version stays in the history. |
| Several people edit an office document | They share one session and see each other's changes live. The saves during the session replace one working copy; earlier intermediate states are not kept. When the session ends (last editor leaves, or 30 minutes after the last sign of life) the working copy becomes **one** version, credited to whoever saved last. |
| A file is changed by another channel during an office session | The other version is stored. At the end of the session, the session's content becomes the next version on top: **the session wins**; the other version stays in the history. Nobody is told yet. People who download the file during a session get the last version, not the session's unsaved state. |
| The space becomes read-only, or the file goes to the trash, during an office session | The office program saves as usual and shows no error. Its work is kept; it becomes the next version as soon as the space allows writing again or the file is restored from the trash. Emptying the trash first deletes that work with the file. |
| Two programs write the same file over WebDAV, SFTP or S3 | Each write is a version, in the order they finish: **the last write wins**. WebDAV locks are accepted for the programs that need them, but they do not stop other writers. |
| Two writes arrive at exactly the same moment | They are put in order; each gets its own version number. None is lost. |

Nothing is overwritten in any of these cases. The loser of a race is an
earlier version, which can be compared, downloaded or made current again.

## Trash, purge and export

- **Deleting** removes one place. When it was the file's last place, the
  document goes to the trash with all its versions. Deleting needs the right
  to delete.
- **In the trash** a file takes no part in shared histories, and its share
  links show nothing. People with view on the space see it in the trash;
  restoring needs write. A restored file goes back to its last place(s);
  missing folders are created, a taken name gets "(restored)".
- **Purging** (emptying the trash, deleting a version for good, or the end of
  the retention time) removes versions irrevocably and is logged. The bytes
  go once no other version on the server, in any space, has them. Purging a
  version does not reach copies, joined files or anything that was taken
  over or downloaded: those are other documents. The current version can't
  be purged; restore another one first or delete the file.
- **ZIP download** contains the current version of each file. It needs
  export, and it is refused while any of the files is held or blocked.
- **Export of a space** (`.tildoc`) carries everything: all versions, their
  names, tags, variants, text and what happened to places. Importing it
  creates new documents with that history; a place that already shows the
  same content keeps its document, a name taken by other content gets
  "(imported)" added.

## Good to know

- **Bytes are not the file.** Two files with equal bytes are two files, in
  every respect except storage and the shared history.
- **Results of plugins belong to the content.** A space that opted out of a
  plugin still shows the text and variants that plugin made for the same
  content in another space.
- **Drop links and Drop-In keys write in someone's name.** Uploads through a
  drop link are credited to whoever created the link, uploads through a
  Drop-In key to the key's owner.
- **Office sessions name one author.** A version made by several co-editors
  is credited to the last one who saved.
- **Search looks at current versions only.** Text of earlier versions is
  kept but not searched.
- **Imports are credited to who imports.** A `.tildoc` file can't make
  someone else the author of what it brings, even if a user with the same
  name exists here.

## For administrators

| Setting | Default | What it changes |
|---|---|---|
| `TILDOC_MAX_UPLOAD_BYTES` | 50 GiB | Largest file accepted by any channel. |
| `TILDOC_PROVENANCE_WINDOW` | 2 minutes | How long the save patterns of desktop programs are recognized. Longer catches slow clients, but also revives a deleted file when the same person writes to its path later. |
| `TILDOC_TRASH_RETENTION` | 30 days | When trashed files are purged. |
| `TILDOC_PROCESS_TIMEOUT` | 30 minutes | Time limit for one background job of the worker (imports, backups, cleanup). Plugin jobs have their own fixed limit: a job not finished within 15 minutes is handed out again, up to five attempts. |

- Plugins are installed by placing a manifest on the server; enabling them,
  their order and whether spaces may opt out are set on the Administration
  page. See [plugins.md](plugins.md).
- The WOPI endpoints used by the office server must stay reachable for the
  office server only, as in the shipped compose setup; they are not routed
  through the public web server.
- The maintainer can approve a request to publish a version when its author
  can no longer answer: `tildoc request approve ID`.
- For developers: the rules of versions, the tree, visibility and publishing
  with their invariants are in [history.md](history.md); the export format is
  in [bundle-format.md](bundle-format.md); plugins in [plugins.md](plugins.md).
