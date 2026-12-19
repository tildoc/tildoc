# Files, history and places

How tildoc stores a file once, keeps everything that happened to it, and keeps
it private. This is the guide for people who use or run tildoc. The reference
for developers, with data model, invariants and known gaps, is
[history.md](history.md).

Contents: [in short](#in-short) · [the words](#the-words) ·
[what happens when a file arrives](#what-happens-when-a-file-arrives) ·
[how duplicates are avoided](#how-duplicates-are-avoided) ·
[the history](#the-history) · [places](#places) ·
[how history and places fit together](#how-history-and-places-fit-together) ·
[who sees what](#who-sees-what) · [what you can do](#what-you-can-do) ·
[what is kept, what can be removed](#what-is-kept-what-can-be-removed) ·
[good to know](#good-to-know)

## In short

- **Content is stored once.** The same bytes, uploaded ten times by ten
  people, take the room of one file.
- **Your file stays yours.** Equal content never ties your file to somebody
  else's. Nobody's upload, edit or deletion changes your file.
- **Nothing is overwritten.** Writing to a file adds a version. Every earlier
  content stays and can be looked at and made current again.
- **Files with the same content share one history.** Download a file, upload
  it somewhere else under any name: tildoc knows it is the same content and
  shows both files in one history tree.
- **Seeing that something exists is not seeing it.** Of a file you have no
  rights on, you learn that a version exists, who made it and when. Its
  content, its name and where it lies stay closed until its author shares it.

## The words

| Word | What it is |
|---|---|
| Space | A room for files with its own people and rights: your personal space, a team space. |
| Document | A file as a thing with a history. It lives in one space. |
| Version | One content of a document. Versions are numbered from 1. |
| Content | The bytes, identified by their SHA-256 hash. The history shows its first 8 characters, the full hash on a click. |
| Place | Where a document shows up: a folder and a name. The file list counts them in the column "Places". |
| History | The tree of all contents a file and the files joined to it ever had. |
| Joined | Two documents had the same content at some point. They share one history. |

## What happens when a file arrives

tildoc decides by **what you do**, never by what the file contains.

| You do | Result |
|---|---|
| Upload to a path where no file is | A new document, version 1. |
| Upload to a path where a file is | A new version of that document. |
| Upload the same content to the same path again | Nothing. |
| Save in the text editor, or end an office session | A new version. |
| Copy a file | A new document with one version. It remembers what it was copied from. |
| Rename or move a file | The same document at another place. No new version. |
| Make an earlier content current again | A new version with that content. |

This holds for the web interface, WebDAV, SFTP, S3 and the API alike. Programs
that save by writing a temporary file and renaming it over the original are
recognized by the path they write to, so the document keeps its history.

## How duplicates are avoided

Two things are kept apart: the **bytes** and the **document**.

```mermaid
flowchart LR
    subgraph Space A
      D1["report.pdf<br/>document, 2 versions"]
    end
    subgraph Space B
      D2["report-final.pdf<br/>document, 1 version"]
    end
    D1 -- "version 1" --> B1[("content 3f2a…")]
    D1 -- "version 2" --> B2[("content 9c41…")]
    D2 -- "version 1" --> B2
```

- **Bytes are stored once per server.** A content is found by its hash. A
  second upload of the same bytes stores nothing new, in whichever space and
  under whichever name. What was derived from the content (extracted text, a
  searchable variant, the preview) exists once as well.
- **Documents are never merged.** The second upload is its own document, with
  its own versions, tags, rights and place. A new version in space A does not
  change the file in space B. Deleting one leaves the other.
- **You see the duplicates you may see.** "History and places" of a file lists the
  other documents with the same current content in spaces you can open, and
  the file list shows the number. Rename or open them from there.
- **Stored content is only removed when no version needs it any more.**

What this does **not** do: it does not recognize "almost the same" files. A
PDF saved again by a program, a photo with changed metadata, a text with one
more space are different content.

## The history

The history of a file is a **tree of contents**. A file is a position in it.
If you know git: a content is a commit, a file is a branch name.

1. A content that was not there before makes a **node**, below the content
   the file had before.
2. A content that is in the tree already makes **no node**. The file **moves**
   to that node. That is what happens when you upload a downloaded file again,
   make an earlier content current, or take a version over from another file.
3. A file **is on** the node of its current version. What you write next
   continues from there. If the node has a successor already, a **branch**
   starts.
4. The tree is **the same from every file** that is part of it. Each file only
   shows where it is, where it was, and what you may open.

An example. A team writes `draft.txt` in two steps. Somebody downloads it and
uploads it to a personal space as `mine.txt`. Later they go back to the first
content and write something else.

```mermaid
flowchart TD
    A["a1b2c3d4 · Ada<br/>first lines"] --> B["e5f6a7b8 · Ada<br/>draft.txt is here"]
    A --> C["c9d0e1f2 · Ben<br/>mine.txt is here"]
```

- `mine.txt` arrived on `e5f6a7b8`: same content, so no new node.
- Going back to `a1b2c3d4` moved `mine.txt` there. The file got a new version
  number; the tree did not change.
- What Ben wrote then is a second successor of `a1b2c3d4`: a branch.

Each node shows the short hash, who brought the content into the tree, when,
and its size if you may open it. A node can be given a **name** ("sent to the
client"). The newest name counts, whichever file gave it, for everyone who may
see names of that node.

**Looking is not changing.** Selecting a node shows that content in the
preview or the viewer. Nothing is stored by that. Only "Make current" changes
the file, and it does so by adding a version.

**Variants.** What tildoc derives from a content (a searchable PDF, extracted
text) hangs below the node it was made from. Variants are not versions.

**What joins files.** Any content they have in common, at any version. Not
joined are: empty files, content that is held in 50 spaces or more (a
template, a logo), files in the trash, and files in a space that is set to
"Isolated".

## Places

A place is a folder and a name. History and places are shown together: the
History tab of a file has a small tree to choose what the preview shows, and
the button "History and places…" opens the wide view.

| In the wide view | What it shows |
|---|---|
| The tree (left) | Every content, who is on it, and what can be done. Small rows between the contents say what happened to places: this file placed, renamed, moved, moved to the trash, restored; a joined file renamed. They sit where the file was at that time. |
| The selected content (right) | Its full hash, who brought it and when; **every name** it was given, with the file and the time, and which one is shown; the files that are on it now and those that went on. |
| This document | The places of the file itself. Rename a place there. |
| Same content in other documents | Other files with the same current content, in spaces you can open, with their space and folder. Open or rename them from there. |

The new name of a renamed file elsewhere shows if you have rights there or its
author shared it. "Use this name" gives your file the same name; that is
always your step.

The number of places, in the History tab and in the "Places" column of the
file list, is the same: the places of the document plus the places of other
documents with the same content that you may open.

## How history and places fit together

A name is not part of the content, and the content is not part of the name.
That is why a renamed, moved or re-uploaded file keeps its history.

```mermaid
flowchart LR
    P1["place<br/>/Team/draft.txt"] --> D1["document"]
    P2["place<br/>/Private/mine.txt"] --> D2["document"]
    D1 -- "versions 1, 2" --> T
    D2 -- "versions 1, 2, 3" --> T
    subgraph T["one history tree"]
      N1["a1b2c3d4"] --> N2["e5f6a7b8"]
      N1 --> N3["c9d0e1f2"]
    end
```

| Question | Answered by |
|---|---|
| Where is this file, and what is it called? | Its places. |
| What was in it, and in which order? | Its versions. |
| What else became of this content, anywhere? | The history tree. |
| Who else has exactly this content now? | "History and places": the files on the content, and "Same content in other documents". |
| Was it renamed or moved, by whom? | The small rows in the tree. |

- Renaming or moving changes a place. Version and history stay as they are.
- Writing changes the version. The place stays.
- Uploading known content under a new name makes a new document and a new
  place; in the history it lands on the node that exists.

## Who sees what

Rights belong to spaces and documents. The history tree crosses spaces, so it
shows less than a file list does:

| About a node of a file elsewhere | Always | After its author shared it with your space | With rights on that file |
|---|---|---|---|
| That it exists, where it sits in the tree | yes | yes | yes |
| Who made it, when | yes | yes | yes |
| The hash of the content | yes | yes | yes |
| The content, its size and type | no | yes | yes |
| The name given to the version | no | yes | yes |
| The new name of a rename | no | yes, shared separately | yes |
| File name, folder, space | no | no | yes |

One exception: whoever made a version sees the names of the spaces that hold
a joined file when choosing where to share it, and a request for a version
names the space that asks. The file names and folders stay hidden there too.

How content gets from one space to another:

```mermaid
sequenceDiagram
    participant H as You (see a closed node)
    participant A as Author of that version
    H->>A: "Ask for it" (arrives in the author's notifications)
    A->>H: shares the version with your space, or declines
    H->>H: looks at it read-only, then "Make current" if wanted
```

- **Only the author** of a version shares it, and only with spaces that are
  part of the same history. An administrator cannot share or read it in the
  application: instance rights give no access to documents. When an author
  can't answer any more, whoever maintains the server can approve a request
  that was asked for, on the command line (`tildoc request approve ID`).
- **A share gives one version**, to look at and to download. It gives no
  rights on the file it came from, and it can be taken back.
- **Nothing is applied for you.** Seeing, asking, sharing and taking over are
  four separate steps by people.
- **The hash opens nothing.** There is no way to get content by naming its
  hash. It tells you which nodes are the same content.
- **Isolated spaces.** A space set to "Isolated" takes no part in any shared
  history: its files show nothing from elsewhere, and nothing of them shows
  elsewhere. Their bytes are still stored once.
- **Encryption** is per server, not per space; that is what lets equal content
  be stored once across spaces.

## What you can do

| In "History and places" | Needs | Effect |
|---|---|---|
| Select a node your file was on | view | Shown read-only. Nothing is stored. |
| Select a node of another file | open content | Shown read-only, the same way. |
| Make current | write, and open content | A new version with that content. Text is compared first. The other file is untouched. |
| Give the node a name | write, and a version of your file on it | Shown to everyone who may see names of that node. |
| Share… | being the author of the version | Choose the spaces that may open it. |
| Ask for it | – | The author is asked in their notifications. |
| Download a version | download | The file as it was. |
| Delete a version for good | purge | That version is removed from the file. |

A dot next to a file in the list says that its history got something new
elsewhere since you last looked at it.

## What is kept, what can be removed

- **Trash:** a deleted file lies in the trash with all its versions and can be
  restored. While it is there, it takes no part in shared histories.
- **Purging** a version or emptying the trash removes versions for good. The
  bytes go when no other version, in any space, has them.
- **ZIP download** contains the latest version of each file.
- **Export of a space** (`.tildoc`) and **server backups** carry all versions,
  their names, what was shared and what happened to the places.

## Good to know

- **Any equal file joins.** Two people who never worked together and upload
  the same file share a history: each sees the other's name and the times of
  their versions, nothing else. A space that should not take part is set to
  "Isolated".
- **Existence can be tested.** Who uploads a file learns from the history
  whether the same content is on the server already.
- **Seeing who changed what** across spaces can count as monitoring of people
  at work. Check what applies where you run tildoc.
- **Small files join by chance.** Empty files are left out, but two files
  that contain only `{}` are the same content.
- **Changed outside, link lost.** A file edited in another program and
  uploaded under a new name has new content: tildoc cannot know what it
  continues. Upload it to the path of the original to keep one history.
- **Large histories are cut** at 1,000 versions per view; the History tab says
  so.
