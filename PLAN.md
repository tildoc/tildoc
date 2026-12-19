# PLAN.md — tildoc: Self-Hosted Document Management

## Goal

Build **tildoc** — a self-hosted, multi-user document management system inspired
by Immich's architecture and UI philosophy, but focused on documents.

- **Accept every file type.** Supported types (PDF, plain text) get advanced
  services (text extraction, OCR, searchable PDF, full-text search). All other
  files are stored, versioned, listed and downloadable.
- Documents are organized in **Spaces** — personal (user-owned) or **Team**-owned.
- Inside a space, documents live in a **folder hierarchy**. Imported structures
  are preserved as dropped, but can be **remapped** freely without touching files.
- Access via **Web UI** (search-driven details list, customizable columns) and
  **file protocols**: S3-compatible API, WebDAV, SFTP (Dolphin/KDE on Arch Linux
  as primary desktop client).
- Architecturally ready for ML-powered search/classification and additional
  document types without rewriting core components.

**Scope of this build:** Phases 0–6 (incl. OCR). Embeddings/ML classification
remain future work.

---

## Design Principles

### Originals Are Sacred

- Uploaded bytes are never modified. Blobs are **content-addressed** (SHA-256), immutable.
- Overwriting creates a **new version**; previous versions remain.
- Deleting is a **soft delete** (trash with retention, then purge + blob GC).
- Derived artifacts (text, searchable PDF) are keyed by **blob hash** and can be regenerated.

### Never Store Twice, Never Guess Identity

Content is stored once per server (SHA-256). Which Document a file is, is
decided by the act, never by the content (Decision 48).

| Situation | Result |
|-----------|--------|
| Upload to a new path | New Document and Link; the Blob is stored only if its hash is unknown |
| Upload to a path that holds a Document | New **Version** of that Document; same hash as current → no-op |
| Copy (UI, WebDAV, SFTP, S3 `CopyObject`) | New Document with one Version, which names the Document and Version it was copied from |
| Further place for a Document, on purpose | Another Link to the same Document; a write through any Link changes it |

- S3 has no rename: a delete of the only Link of a Document just copied
  hands the Document to the copy's Link, so identity and history survive.
- Derived artifacts are per Blob → known content is searchable at once.
- Documents that hold the same content in any Version form one change graph
  (Decision 49, Phase 52).
- Hashing happens server-side after streaming to a temp file.

> **WARNING (privacy):** no "do you have hash X?" endpoint across spaces/users.
> Responses (timing, ETag) must not differ between new and already known content.

### Copy-on-Write for Multi-Linked Documents

Writing a new version **through a link** whose document has more than one live
link forks that link into its own document (history copied, new version appended).
Other links keep the old content — filesystem semantics for users.

### Identity ≠ Link

A document's identity (ID, versions, metadata, derived data) is independent of
where it appears. Moving/renaming documents or subtrees is a metadata operation.
The original import location is recorded as **provenance** and never lost.

### Adapters Over Core

REST, S3, WebDAV and SFTP are thin adapters over a shared **core** (ingest,
documents/folders/links, authz) and a path-based **VFS layer**. No adapter
touches storage or the database directly.

### Processing Pipeline

File type detection is **content-based** (magic bytes, `http.DetectContentType`,
UTF-8 validation). The worker dispatches by MIME type; new types = new processor.

| Category | Detection | Processing |
|----------|-----------|------------|
| Digital PDF | `pdftotext` yields text on every page | Extract text → index |
| Scanned / mixed PDF | Pages without text (form-feed split) | `ocrmypdf --skip-text` → text + derived searchable PDF |
| Text | Valid UTF-8, no NUL | Index content |
| Other | — | `unsupported` (stored, not indexed) |

OCR binary missing → status `ocr_pending`; bulk re-processing available.

---

## Glossary

| Term | Meaning | Protocol mapping |
|------|---------|------------------|
| **Team** | A group of users, with managers; rights come from the team's grants | — |
| **Space** | Top-level container, personal or team-owned; isolation boundary | S3 bucket; WebDAV/SFTP top-level folder |
| **Folder** | Node in the folder tree of a space | S3 prefix / dir marker; directory |
| **Document** | Identity: versions, metadata, derived data | — |
| **Link** | Where a document appears: folder + name; 1..N per document | S3 key; file path |
| **Version** | Immutable revision of a document → blob | overwrite creates one |
| **Blob** | Immutable content, SHA-256 addressed (internal) | ETag (MD5) |
| **Import** | Upload batch incl. original drop location (provenance) | per client session |
| **Entry** | Internal: a row of the namespace table `entries` — a Folder or a Link | — |
| **Change** | What another Document made of content this Document holds: a later Version there, or a rename | — |
| **Holder** | A Document (and its Space) holding earlier content of a Change | — |
| **Publication** | A Version made visible to a Holder's Space by its author | — |
| **Tag** | Server-wide label attached to documents | S3 object tagging; WebDAV `tildoc:tags` |
| **Collection** | Personal or team list of documents across spaces; grants no access | read-only `/@collections/<name>/` in WebDAV/SFTP |

---

## Core Concepts

- **Teams:** roles viewer (read), member (+write: upload, mkdir, move, version),
  admin (+delete, manage members), owner (+manage team/owners). Multi-team users.
- **Spaces:** unique `slug` (`[a-z0-9-]`, 3–63, S3 bucket rules). Personal space
  auto-created per user. Team spaces created by team admins/owners.
- **Folders:** adjacency list, each space has a root folder. Unique names per
  parent among folders **and** links (enforced in service under parent row lock).
  Deleting a folder soft-deletes all links below (remembering their path), then
  removes the folder rows.
- **Links:** `deleted_path` kept on delete; documents go to trash when their last
  link is deleted. Restore recreates folders as needed. Every document lists all
  its links (UI, REST, WebDAV prop `tildoc:links`, S3 `x-amz-meta-tildoc-links`).
- **Imports / provenance:** `links.original_path` + `import_id`. Rename shortly
  after creation (editor/KIO `.part` save) updates provenance. "Restore original
  structure" per link or per import.
- **Sharing:** deferred. Access purely space-based.

---

## Architecture

```mermaid
flowchart LR
  UI[Web UI - SvelteKit static]
  RC[rclone / aws-cli]
  DOL[Dolphin]
  UI --> NGX[nginx - TLS]
  RC --> NGX
  DOL -- webdavs:// --> NGX
  DOL -- sftp:// --> SFTP[SFTP :2222]
  NGX -- /api --> REST[REST :8080]
  NGX -- /dav --> DAV[WebDAV :8080]
  NGX -- :9443 --> S3[S3 :9000]
  REST --> CORE
  DAV --> VFS
  SFTP --> VFS
  S3 --> VFS
  VFS[VFS layer] --> CORE
  subgraph CORE[Core]
    ING[Ingest + dedup]
    DOC[Spaces / Folders / Documents / Links / Trash]
    AUTHZ[AuthN / AuthZ]
  end
  ING --> BLOB[Blob Store - local disk]
  CORE --> PG[(PostgreSQL + job queue)]
  PG --> W[Worker]
  W --> BLOB
  W -.-> OCR[pdftotext / ocrmypdf]
```

- **Single binary** `tildoc` with subcommands: `serve` (REST+WebDAV+S3+SFTP),
  `worker`, `migrate`, `user`.
- **Queue:** Postgres table, `FOR UPDATE SKIP LOCKED`, `LISTEN/NOTIFY` wakeups;
  jobs are enqueued in the same transaction as the ingest.
- **Dependencies:** `pgx/v5`, `golang.org/x/{crypto,net,text,image}`, `pkg/sftp`.
  Everything else stdlib (SigV4, aws-chunked, XML, argon2id via x/crypto, AES-GCM).
- **TLS:** nginx (template `deploy/nginx/`), self-signed cert generated if absent.
  SFTP direct (SSH). nginx must stream (`proxy_request_buffering off`,
  `client_max_body_size 0`), keep `Host` incl. port (`$http_host`) and raw URI.

### Security

- Passwords: argon2id. Sessions: random token, hashed in DB, HttpOnly cookie;
  unsafe methods with cookie auth require `X-Tildoc-CSRF` header.
- Access keys (S3 SigV4, WebDAV/SFTP app passwords): secret AES-256-GCM encrypted
  with master key; scope optional (space, read-only). SSH public keys for SFTP.
- Failed-auth rate limiting per IP + identity.
- File content responses: `X-Content-Type-Options: nosniff`, `CSP: sandbox`
  (except inline PDF), downloads as attachment → no stored XSS on the UI origin.
- Names: NFC-normalized, no `/`, NUL, control chars, `.`/`..`, ≤255 bytes.
- First-run setup endpoint creates the first admin only while no user exists.

---

## Phases

### Phase 0 — Foundation
- [x] git init, `.gitignore`, Go module, layout (`cmd/tildoc`, `internal/*`, `web/`, `deploy/`, `test/`)
- [x] Config from env (`deploy/.env.example` template, `.env` gitignored), slog logging
- [x] Migrations (embedded SQL, own runner)
- [x] Test harness: Postgres in Docker, per-test database from template

### Phase 1 — Data Model & Blob Store
- [x] Schema: users, sessions, access_keys, ssh_keys, teams, team_members, spaces, folders, blobs, documents, document_versions, links, imports, blob_processing, blob_texts, blob_derivatives, jobs, multipart uploads
- [x] Blob store: streaming stage (SHA-256 + MD5 + sniff), atomic commit, open (ReadSeeker + ReaderAt)
- [x] Tests

### Phase 2 — Auth & AuthZ
- [x] Users, argon2id, sessions, access keys (encrypted secrets), SSH keys, rate limiter
- [x] Teams, members, roles, spaces, permission checks
- [x] Tests

### Phase 3 — Core: Ingest, Folders, Links, Trash
- [x] Ingest with dedup / versioning / copy-on-write / provenance; job enqueue
- [x] Folder + link ops (mkdir, move, rename, copy, delete, restore, restore-original), cross-space moves
- [x] Trash purge + blob GC
- [x] VFS layer (path resolution, stat/list/open/put/mkdir/rename/copy/remove)
- [x] Tests

### Phase 4 — REST API & Search
- [x] Setup/login/me, users (admin), keys, teams, spaces, folders, documents, links, uploads (raw streaming PUT with relative path), downloads (original/searchable/version), trash, imports, bulk move, search (tsvector), admin jobs/reprocess
- [x] Integration tests via HTTP

### Phase 4b — Protocol Gateways
- [x] S3: SigV4 (header + presigned), all payload modes (signed, UNSIGNED, aws-chunked signed/unsigned + trailers, CRC32/CRC32C/CRC64NVME/SHA1/SHA256), ListBuckets, Head/GetBucketLocation, CreateBucket (exists → ok), ListObjects V1+V2, Head/Get (Range)/Put/Copy/Delete/DeleteObjects, multipart, dir markers, `x-amz-meta-*`
- [x] WebDAV: `x/net/webdav` on VFS, intercepted MOVE/COPY (versioning-preserving overwrite), Basic auth with app passwords, `tildoc:links` prop
- [x] SFTP: `x/crypto/ssh` + `pkg/sftp` request server on VFS, pubkey + app-password auth, posix-rename
- [x] Integration tests (own SigV4 client validated against AWS test vectors, raw WebDAV, pkg/sftp client)
- [x] Real-client E2E in Docker: aws-cli, rclone (s3, webdav, sftp backends)

### Phase 5 — Web UI
- [x] SvelteKit (Svelte 5, adapter-static, SPA), plain CSS, light/dark
- [x] Setup/login; space/folder tree; details list (sortable, customizable + persisted columns, responsive); search; drag & drop upload preserving folder structure; move/rename/delete/new folder/link; document panel (preview, versions, links, text, status, downloads, new version, reprocess); trash; settings (password, access keys, SSH keys, connection help incl. Dolphin/rclone); teams; admin (users, jobs)
- [x] UI smoke test (Chromium via playwright-core, `test/ui/run.sh`)

### Phase 6 — Worker & OCR
- [x] Job runner (SKIP LOCKED, retries/backoff, stale-lock reclaim, NOTIFY)
- [x] Processors: text, PDF (`pdftotext`), OCR (`ocrmypdf --skip-text`, sidecar text, searchable PDF as derived blob), unsupported
- [x] Periodic: trash purge, blob GC, stale multipart cleanup
- [x] Tests in Docker test image (poppler + ocrmypdf + tesseract deu/eng)

### Phase 7 — Deployment & Docs
- [x] Dockerfile (targets: server, worker incl. OCR tools, web), docker compose (postgres, server, worker, nginx), nginx template + cert generation
- [x] README: setup, Arch/Dolphin client setup (webdavs, sftp, rclone + fuse3 systemd user unit)
- [x] Full-stack smoke test via compose

### Phase 8 — Frontend Rework

**Goal:** a modern, distinctive UI and a document viewer that scales from the
quick side preview up to reading a whole PDF full-window, with page
navigation, zoom, thumbnails and in-document search.

#### Design direction: "light table"

The subject is a personal or team archive of letters, invoices, contracts and
scans. The documents are the content and the UI is the table they lie on.
Only document pages are bright white paper. The chrome sits on a calm, tinted
board, and the viewer puts the pages on a dark stage, like a light box. The
design takes one risk: the **highlighter**. Search hits are marked in
highlighter yellow everywhere: in result snippets, the text layer of a PDF
page, extracted text, and thumbnails of pages that have hits. Everything else
stays quiet.

| Token | Light | Dark | Use |
|-------|-------|------|-----|
| `--board` | `#DCE1DA` | `#1B2024` | app background (grey-green archive board) |
| `--surface` | `#F4F6F2` | `#242B30` | lists, panels, dialogs |
| `--paper` | `#FFFFFF` | `#FFFFFF` | document pages only |
| `--ink` | `#1D2A35` | `#E4E9EC` | text (blue-black ink, not tinted black) |
| `--accent` | `#1F4E79` | `#86AED8` | selection, primary actions (Prussian blue) |
| `--highlight` | `#F2E35B` | `#E2CF45` | search hits (the bold element) |
| `--manila` | `#C49A4A` | `#D3AC5E` | folder icons (functional, not decoration) |
| `--stage` | `#2A3137` | `#15191C` | viewer background |

- **Type:** *Atkinson Hyperlegible Next* everywhere (variable weights,
  tabular figures for sizes and dates). OFL, **self-hosted** under
  `web/static/vendor/fonts` (no font CDN: privacy and CSP). Literata was tried
  for titles and reading text and dropped at the user's request. Scale on 15 px with ratio
  1.2: 12.5 / 15 / 18 / 21.6 / 26. Sentence case throughout, no all-caps labels.
- **Structure means something:** no identical card grid. Settings and admin are
  headed sections divided by rules. Radius has a hierarchy: 4 px for controls,
  8 px for panels, 0 for document pages (paper has square corners). Shadows
  only under paper.
- **Motion:** one orchestrated moment. Opening a document morphs the preview
  page into the viewer (View Transitions API, off under
  `prefers-reduced-motion`). No entrance animations or hover lifts.
- **Copy:** separate labelled fields instead of `PDF · 2 MB · v3` meta strings;
  actions named by outcome ("Move to folder", "Restore version 2"); empty
  states tell the user what to do next ("Drop files here or press U to upload").

#### Shell and file browser

```
┌────────┬──────────────────────────────────────────────┬─────────────────────┐
│ Spaces │  Finance / Invoices / 2026     [search ⌘K]   │  Peek panel         │
│ ▸ Home │ ┌──────────────────────────────────────────┐ │  ┌───────────────┐  │
│ ▾ Team │ │ ▢ Name            Modified   Size  Links │ │  │   page 1      │  │
│   ▸ …  │ │ ▣ invoice-03.pdf  2 Nov      212 KB  2   │◀┼──│   (paper)     │  │
│        │ │ ▢ contract.pdf    28 Oct     1.4 MB  1   │ │  │   scrolls     │  │
│ Trash  │ │ ▢ notes.txt       12 Oct     4 KB    1   │ │  └───────────────┘  │
│ Teams  │ └──────────────────────────────────────────┘ │  Open  Download  ⋯  │
│ ⚙      │   drop zone overlay on drag                  │  Info · Versions …  │
└────────┴──────────────────────────────────────────────┴─────────────────────┘
```

- The left rail holds spaces with the folder tree, then trash, teams and
  settings. It collapses to icons below 1100 px and becomes a drawer on
  mobile.
- File list: a dense table (36 px rows), checkbox multi-select, keyboard
  navigation (↑↓, Enter opens, Space peeks, Del, F2 rename, U upload),
  breadcrumb with drop targets, and a full-area drop overlay showing the
  target folder.
- Peek panel (replaces DocumentPanel):
  - **resizable** from 320 px to 60 % of the window (width saved per browser);
  - preview pages rendered with pdf.js, so the whole PDF already scrolls here;
  - tabs below the preview for Info, Versions, Links and Text.
- ⌘K / Ctrl+K quick search: a palette that jumps to documents and folders.
- Left aligned throughout. Only login and setup are centred, as a single
  column.

#### Document viewer (the core of this phase)

Three levels, one component: **row → peek panel → viewer**. The viewer is its
own route, `/view/[linkId]?page=&q=&v=`:
- it can be bookmarked and deep-linked;
- the browser back button or Esc closes it and returns to the folder, with the
  selection kept.

```
┌──────────────────────────────────────────────────────────────────────────────┐
│ ✕  contract.pdf   ‹ prev  next ›     ◂ 3 / 12 ▸   − 110 % +  Fit ▾   Find  ⓘ │
├──────┬───────────────────────────────────────────────────────┬───────────────┤
│ ▭ 1  │                                                       │ Info drawer   │
│ ▭ 2  │            ┌──────────────────────────┐               │ Original /    │
│ ▣ 3 ●│            │                          │  dark stage   │ Searchable    │
│ ▭ 4  │            │   page 3   ▇▇ highlight  │               │ Versions      │
│ ▭ 5 ●│            │                          │               │ Links (2)     │
│ …    │            └──────────────────────────┘               │ Text          │
│thumbs│            continuous scroll, lazy pages              │ Download      │
└──────┴───────────────────────────────────────────────────────┴───────────────┘
  ● = page contains search hits
```

- **PDF:**
  - pages scroll continuously and only the visible pages ±2 are rendered;
    canvases are released again, so large PDFs stay light;
  - a text layer allows selecting and copying text;
  - **Find** (Ctrl+F inside the viewer) highlights hits and steps through them
    with Enter / Shift+Enter;
  - thumbnails, with markers on pages that have hits;
  - zoom: fit width, fit page, 50–400 %, Ctrl+wheel and pinch;
  - view-only rotation;
  - page input; Original vs Searchable (OCR) toggle; version switcher.
- **Images:** fit or 1:1, zoom and pan, the same stage.
- **Text:** a reading column ≤ 75ch, monospace for code and
  structured types, find with highlights.
- **Other types:** a large file sheet with type, size, versions and links, plus
  Download.
- **Navigation:** `[` / `]` move to the previous or next document in the
  folder. Esc closes.
- **Arriving from search:** the server returns the **page of the first hit**
  (pdftotext keeps `\f` page breaks), so the viewer opens on that page with the
  terms highlighted.
- **Mobile:** full screen; thumbnails and the info drawer become bottom sheets.
- **Print and "open in browser":** download only. See the security note below.

#### Other screens

Search becomes a result list with highlighted snippets, page numbers, a
space/folder/type filter and a row click into the viewer. Trash, Spaces,
Teams, Settings (access keys, SSH keys, connection help), Admin, Login and
Setup are restyled with the new tokens, copy and section structure. Toasts,
modals and the folder picker are redone.

#### Technical notes

- **Dependency:** `pdfjs-dist` 6.4 (Mozilla, Apache-2.0), pinned. It is the only new
  runtime dependency. It is loaded lazily, so the worker loads only when a PDF
  is shown. PDF scripting and XFA are off (the QuickJS engine is not even
  shipped); the CSP forbids JS eval. Links inside PDFs open with
  `noopener,noreferrer` after a confirm prompt, internal links jump to the page.
  Assets (cmaps, standard fonts, WASM decoders, fonts) are copied from the
  pinned npm packages by `web/scripts/vendor-assets.mjs` into the gitignored
  `web/static/vendor/` before `dev` and `build`.
- **Viewer preference:** `users.prefs` (jsonb, `pdf_viewer`: `pdfjs` default |
  `native`), set in *Settings and access → Opening documents*. `native` shows
  PDFs in an iframe with the browser's viewer; only for users with that
  preference does `?inline=1&viewer=native` drop the sandbox CSP (checked
  server-side).
- **CSP (UI):**
  - add `worker-src 'self'`;
  - add `'wasm-unsafe-eval'` to `script-src` (pdf.js v5 decodes
    JPX/JBIG2 images via WASM);
  - `script-src` stays hash-based.
- **Security fix:** inline PDF responses get `CSP: sandbox` too. Today they are
  the one inline type served without it. Since pdf.js fetches the bytes and
  renders them to canvas on the UI origin, the browser's own PDF viewer is no
  longer needed. Entry for HISTORY.md.
- **Server additions:**
  - search results include `page`;
  - a `pages` count in the document DTO (already in `blob_processing`);
  - no new endpoints; byte ranges already work, so pdf.js streams large PDFs.
- **No UI libraries:** components stay in plain Svelte 5 and plain CSS, with
  tokens in `app.css`.

#### Steps

- [x] 8.1 Tokens, self-hosted fonts, base controls (buttons, inputs, tables, tabs, dialogs, toasts), light and dark themes
- [x] 8.2 Shell: rail with folder tree, header with breadcrumb and quick search, responsive drawer
- [x] 8.3 File browser: table, keyboard navigation, selection, drop overlay, empty states
- [x] 8.4 Viewer core: pdf.js loader, lazy page virtualisation, text layer, zoom/fit, page navigation
- [x] 8.5 Viewer features: thumbnails, find with highlights, OCR/version toggle, info drawer, prev/next, image and text modes, mobile sheets
- [x] 8.6 Peek panel on the viewer component (resizable), view-transition open
- [x] 8.7 Server: search hit page, `pages` in DTO, CSP update, sandbox for inline PDF + HISTORY.md
- [x] 8.8 Search, trash, spaces, teams, settings, admin, login/setup restyle
- [x] 8.9 Tests: extend `test/ui/smoke.mjs` (multi-page fixture; open viewer, page jump, find count, OCR toggle, Esc restores selection, mobile, dark, **no CSP/console errors**); Go tests for hit page; screenshot review pass; commit "Phase 8"
- [x] 8.10 Follow-up: one typeface, hints below inputs, full-width subpages, row click shows the preview and the file name opens the viewer

### Phase 9 — Data Model Cleanup

**Goal:** move invariants from Go into the schema, remove redundancy, fold
everything into `0001_init.sql` (development mode, dev databases are
recreated).

- [x] 9.1 Space integrity in the DB: `links.space_id` plus composite FKs
  `(folder_id, space_id) → folders(id, space_id)` and
  `(document_id, space_id) → documents(id, space_id)`; `folders.parent_id`
  likewise `(parent_id, space_id)`. A link can then never point across spaces.
- [x] 9.2 One namespace per folder: replace `folders` + `links` placement by a
  single `entries` table (`id, space_id, parent_id, name, kind folder|link,
  document_id`) with `UNIQUE (parent_id, name)`, so a file and a folder can
  never share a name (today only the Go lock in `child()` prevents it).
- [x] 9.3 No duplicated document head: drop `documents.current_sha256`; keep
  `current_version` with a deferrable FK `(id, current_version) →
  document_versions`. The content hash then lives only in `document_versions`.
- [x] 9.4 Trash state in one place: a document is in the trash exactly when it
  has no live link. Keep `documents.deleted_at` (purge clock) but enforce
  the invariant with a constraint trigger, or derive it.
- [x] 9.5 Value rules as CHECKs: names (non-empty, no `/`, no control chars,
  ≤ 255 bytes), slug and username patterns, closed value sets for
  `imports.protocol`, `document_versions.source`, `blob_texts.method`,
  `blob_processing.kind`, `blob_derivatives.kind`, `jobs.kind`.
- [x] 9.6 Preferences as typed columns: `users.pdf_viewer text NOT NULL DEFAULT
  'pdfjs' CHECK (...)` instead of the `prefs` jsonb (folded into 0001,
  0002 removed).
- [x] 9.7 Tests: schema-level tests that try to violate each invariant directly
  in SQL; full suites green.
- [x] 9.8 Dedup on cross-space moves: moving a document into a space that
  already holds the same content currently leaves two documents with equal
  content there (violates decision 10). Merge rule needed (see open questions).
- [x] 9.9 (accepted, decision 23) Per-document processing view: `blob_processing` is shared by all
  spaces, so a second uploader of the same bytes sees "Indexed"/OCR done at
  once (reveals that the file existed on the server), and "Extract text
  again" by one user resets the status for everybody.

Verified by tests (`internal/core/storage_test.go`):
- Moving between spaces only remaps references: same document id, link id and
  history; blob files on disk untouched (inode + mtime), no new blob rows, no
  reprocessing; access (incl. search and text) follows the new space; multi-
  placed documents split copy-on-write; folder trees move the same way.
- Content and its text index are stored once per server; search (text, names,
  space/folder filters), document/content/text access, links to foreign
  documents and trash are all limited to readable spaces, also for server
  admins; purging one owner keeps the bytes for the other, GC removes them
  once unreferenced.

### Phase 10 — Tags and Collections

- [x] 10.1 Core: tags (create by anyone, rename/merge/delete by admins, per-caller counts), document tags, S3-style replace by names
- [x] 10.2 Core: collections (personal/team, view/edit/manage by role, tag rule, items filtered by readable spaces), search filters `tag`/`collection`
- [x] 10.3 Protocols: read-only `/@collections/<name>/` in WebDAV/SFTP (name clashes "name (2).ext", team suffix for duplicate names), S3 object tagging, WebDAV `tildoc:tags`
- [x] 10.4 REST: `/api/tags`, `/api/documents/{id}/tags`, `/api/collections`
- [x] 10.5 UI: tags in details and file lists, collections in the rail, collection page, "Add to collection", viewer prev/next within a collection, tag/collection search filters, tag administration
- [x] 10.6 Tests: core (permissions, isolation, tag rule, moves/trash), vfs read-only, e2e (aws tagging, rclone WebDAV/SFTP collections), UI smoke (32 steps)

**Tags** (central vocabulary per server instance):

```mermaid
erDiagram
  tags ||--o{ document_tags : ""
  documents ||--o{ document_tags : ""
  tags { uuid id text name "unique, case-insensitive" text color text description }
  document_tags { uuid document_id uuid tag_id uuid added_by timestamptz added_at }
```

- Tags attach to the **document** (all its places show them; forks copy them).
- Vocabulary managed centrally (admins create/rename/merge/delete); users
  with write access to a space assign existing tags to its documents.
- Search: `tag:steuer-2025` filter, tag facets, tag column in file lists.
- Protocols: S3 object tagging (`?tagging`), WebDAV property `tildoc:tags`.

**Collections** (virtual grouping across spaces):

```mermaid
erDiagram
  collections ||--o{ collection_items : ""
  documents ||--o{ collection_items : ""
  collections { uuid id text name uuid owner_user_id uuid owner_team_id text rule }
  collection_items { uuid collection_id uuid document_id uuid added_by timestamptz added_at }
```

- References **documents**, not paths: moving or renaming a file keeps it in
  the collection; deleting removes it.
- A collection never grants access: each viewer sees only the items in
  spaces they can read (a personal + team "Steuer 2025" collection shows team
  members only the team items).
- Optional rule (smart collection), e.g. all documents tagged `steuer-2025`.
- UI: "Collections" in the rail, "Add to collection" on files, viewer
  prev/next within a collection. Protocol view (read-only
  `/@collections/<name>/` in WebDAV/SFTP) later.

### Phase 11 — Export, Import, Backup

**Goal:** get data out of and into tildoc in three forms, with one import
path that behaves like every other way of adding files. Everything is
identified by UUIDs; names and short names are only labels.

| Form | For | Contents | Scope | Trash |
|------|-----|----------|-------|-------|
| **Files export** | People, other programs | ZIP of the current files in the shown folder structure with the shown names | space, folder, collection | no |
| **Bundle** | Another tildoc server | all versions, all derived variants (text, OCR PDFs), places, original paths, tags, collections | space, collection | no |
| **Server backup** | Operators | bundle of the whole server incl. users, teams, keys; full or differential | whole instance | yes |

```mermaid
flowchart LR
  subgraph Export
    S[(snapshot<br/>REPEATABLE READ)] --> W[archive writer<br/>zip or bundle tar]
    W --> E[encryption stage<br/>later: age]
    E --> O[HTTP download / backup dir / CLI]
  end
  subgraph Import
    U[upload / file / CLI] --> D[decryption stage] --> R[archive reader]
    R -->|each blob| ST[Stage + Commit<br/>SHA-256 verified, dedup]
    R -->|manifest| M[validate] --> A[apply in one transaction<br/>same rules as uploads]
    ST --> A
  end
```

#### 11.0 UUIDs everywhere

- All entities already use UUIDs (users, teams, spaces, entries, documents,
  tags, collections, imports). Exceptions stay deliberate: S3 access key ids
  (`DK…` format required by S3 clients), session token hashes (secrets),
  blobs (content address = SHA-256).
- Switch the remaining technical ids to UUIDs: `jobs.id` (bigserial) and
  `multipart_uploads.id` (random text; the S3 UploadId becomes the UUID).
- Defaults become `uuidv7()` (PostgreSQL 18): time ordered, better index
  locality, still opaque.
- Bundles and backups reference everything by UUID. Space short names
  (slugs) remain only the protocol label (S3 bucket, WebDAV/SFTP folder) and
  can be changed freely.

#### Files export (ZIP)

- Streamed directly into the download (no temporary copy), `archive/zip`
  from the stdlib (UTF-8 names, ZIP64).
- Exactly what UI and WebDAV show: folder tree and names of a space or
  folder; a collection flat with the names of `/@collections/<name>/`.
  Current versions only, no trash, empty folders included.
- REST `GET /api/spaces/{id}/export`, `/api/folders/{id}/export`,
  `/api/collections/{id}/export`; UI "Export as ZIP"; CLI `tildoc export`.
- Permission: read access (decision 26).

#### Bundle (tildoc to tildoc)

- Format `tildoc-bundle` v1 (`docs/bundle-format.md`): tar stream,
  `manifest.json` first, then `blobs/<sha256>` (each content once).
- Manifest: format version, kind (space | collection | server), source
  instance UUID, folders, documents with **all versions** and the **full
  derivative tree** (text, OCR PDFs, later image-only variants; see Phase 12),
  places (path, original path, created), tags, collections. Every object
  carries its UUID; users referenced by UUID + username (no credentials,
  except in server backups).
- Consistent snapshot (REPEATABLE READ); blob GC waits while an export runs.

#### Import (one path, same rules as uploads)

- Every blob goes through the normal ingest: `Stage` → SHA-256 checked
  against the manifest → `Commit` → `registerBlob`. Bytes already on the
  server are not stored again; derived data from the bundle is taken over
  (no OCR rerun).
- Documents and places follow the upload/move rules: identical content in
  the target space becomes another place of that document and the
  histories merge (decision 22); taken names get " (imported)".
- **Remapping (users):** a user imports a space bundle as a **new space**
  (new UUIDs, own name and short name, the importer or one of their teams as
  owner) or **into an existing space/folder** they can write. Tags matched by
  name (created if missing), collections become the importer's personal
  collections (or a team's, if the importer manages it).
- Hostile input is expected: version check, name/path validation (no
  traversal, `valid_name`), size and count limits, hash of every blob,
  unknown fields rejected; metadata applied in one transaction (all or
  nothing; orphan blobs are collected by GC).
- Runs as a job (upload to staging, then apply) with progress; REST
  `POST /api/imports/bundle`, UI "Import space" (Spaces page) and
  "Import into this folder"; CLI `tildoc import`.
- A plain ZIP (e.g. a files export) can be imported into a folder through
  the same upload path.

#### Server backup: full and differential

```mermaid
flowchart LR
  F1[Full 1<br/>metadata + all blobs] --> D1[Differential<br/>metadata + blobs new since Full 1]
  F1 --> D2[Differential<br/>metadata + blobs new since Full 1]
  F2[Full 2] --> D3[Differential]
```

- **Full:** complete metadata snapshot + every referenced blob.
- **Differential:** complete metadata snapshot (small) + only the blobs not
  contained in its base full backup. Restore needs exactly two files: the
  full backup and the newest differential. (Blobs are immutable and content
  addressed, so "not in the base" is an exact set difference, no change
  tracking needed.)
- Includes trash, all versions, derived data, users (password hashes),
  teams, memberships, spaces, tags, collections, SSH keys, access keys
  (secrets stay encrypted; `TILDOC_MASTER_KEY` is not in the backup).
  Excludes sessions, jobs, multipart uploads.
- Stored only on the server in `TILDOC_BACKUP_DIR` (decision 27); whoever
  has file system access copies them. Administration shows the list
  (mode, base, date, size, status), starts backups and deletes them;
  retention keeps the last N full backups with their differentials (a full
  backup cannot be deleted while differentials depend on it).
- Schema: `backups(id uuid, mode full|differential, base_id → backups,
  status, started_at, finished_at, file, size, blob_count, error)` and
  `backup_blobs(backup_id, sha256)` for full backups (the set the
  differentials are computed against).
- CLI: `tildoc backup full|differential` (cron / systemd timer),
  `tildoc backup verify <file>`, `tildoc restore <full> [<differential>]`
  into an empty instance only, UUIDs preserved (decision 28). Logical
  format, independent of the schema version.

#### Encryption (later, prepared now)

- Writer/reader chains with an optional encryption stage; format `age`
  (passphrase or public key) when implemented (decision 29).

#### Steps

- [x] 11.0 UUIDs: `jobs.id`, `multipart_uploads.id` as UUID, `uuidv7()` defaults
- [x] 11.1 Export foundation: writer chain with encryption stage, snapshot reader, GC guard
- [x] 11.2 Files export (ZIP): space, folder, collection; REST, UI, CLI
- [x] 11.3 Bundle format v1 spec + exporter (space, collection) incl. all versions and derivative tree
- [x] 11.4 Bundle importer: validation, blob ingest with dedup, documents/history/places/tags/collections, remap to new or existing space, atomic apply, job + progress; REST, UI, CLI
- [x] 11.5 ZIP import into a folder (upload path)
- [x] 11.6 Server backup full/differential: schema, job, backup dir, retention, Administration UI, CLI backup/verify/restore
- [x] 11.7 Tests: round trips between two test instances (files, bundle, full + differential restore), dedup/merge on import, remap, permissions, hostile bundles, ZIP checked with `unzip`/`bsdtar`, UI smoke
- [x] 11.8 Docs: README (export, import, backup, restore), bundle format

### Phase 12 — OCR variants

- A document version can have a **tree of derived variants**:
  - original without text layer → our OCR as searchable PDF;
  - original with an existing (foreign) OCR layer → an image-only variant
    split off the original → our OCR on it.
- Server administration chooses which OCR is preferred for search, text
  view and the viewer ("existing layer" vs "tildoc OCR"), per installation.
- The document details visualize the variant tree (original → image-only →
  OCR), with engine, language and date, and allow viewing/downloading each.
- Data model: `blob_derivatives` already chains (source → derived); it gets
  kinds `image_only_pdf` and `searchable_pdf` with engine metadata.
- Exports (bundles, backups) carry the whole tree (Phase 11).

- [x] 12.1 Schema: `blob_derivatives.input_sha256/engine/meta`, kinds `image_only_pdf`, `pdf-ocred`; `instance_settings.ocr_preference`; SQL `text_sha()` picks the text for search and the text view
- [x] 12.2 Worker: detect foreign OCR (every page a full-page image with text: `pdfinfo` + `pdfimages`), image-only variant via Ghostscript `-dFILTERTEXT` (images passed through, no downsampling), own OCR via ocrmypdf; switch `TILDOC_OCR_REDO_FOREIGN`
- [x] 12.3 API/UI: variants tree in document details (view/download per variant, "used for search"), viewer switch "Existing OCR / tildoc OCR", OCR preference in Administration
- [x] 12.4 Tests: worker test in the OCR image, compose E2E with the real worker image

### Phase 13 — Permission model

- Today: personal spaces (owner) and team spaces (team roles owner, admin,
  member, viewer) map to one level read < write < delete < manage, computed
  in one place (`requirePerm`).
- Proposed: **capabilities** instead of levels (`view`, `download`,
  `export`, `write`, `delete`, `manage`, `share`), roles as named capability
  sets, and **space grants** (`space_grants(space_id, user_id | team_id,
  role)`) so a space can be shared with single people or several teams.
- Not needed for Phase 11: export uses read access (decision 26), and the
  check lives in the one permission function, so the capability model can
  replace it later without touching the export code.

- [x] 13.1 Capabilities (`view, download, export, write, delete, share, manage`) in `internal/core/permissions.go`; roles are capability sets; access keys (scope, read-only) restrict them; spaces report `caps`
- [x] 13.2 `space_grants` (user or team, role viewer/member/admin) and SQL `space_role()`: strongest of ownership, owning-team role, direct grant, team grant capped by the member's team role
- [x] 13.3 Sharing API and dialog; nobody grants more than their own role; owners only through ownership
- [x] 13.4 Tests: sharing, team capping, revoke, read-only keys, collections and search follow the grants

### Phase 14 — Encryption of exports and backups (`age`)

**Goal:** exports (ZIP, bundle) and server backups can be encrypted with
[age](https://age-encryption.org/v1); imports, `verify` and `restore`
decrypt them. Files stay readable with the standard `age` CLI
(`age -d -i key.txt backup.tildoc.age > backup.tildoc`).

```mermaid
flowchart LR
  A[archive writer<br/>zip / bundle tar] --> S{Sealer}
  S -->|recipients<br/>X25519 / ML-KEM hybrid| B[backup file .age]
  S -->|passphrase<br/>scrypt| E[download .zip.age / .tildoc.age]
  U[upload / file] --> D{auto-detect<br/>age header} -->|identity or passphrase| R[archive reader]
  D -->|plain| R
```

- **Library:** `filippo.io/age` (reference implementation; its only
  dependencies are `golang.org/x/crypto`/`x/sys`, already in use, plus
  `filippo.io/edwards25519`). Own crypto is not an option.
- **Core:** `internal/core/agecrypt.go` implements `Sealer`/`Opener`:
  `RecipientSealer` (public keys), `PassphraseSealer`, `IdentityOpener`
  (identity file and/or passphrase). `open()` detects the age header
  (`age-encryption.org/v1`), so plain and encrypted input share one path;
  an encrypted file without a key fails with a clear error.
- **Backups:** encrypted to the public keys in
  `TILDOC_BACKUP_RECIPIENTS` (comma-separated) or
  `TILDOC_BACKUP_RECIPIENTS_FILE`. The server never holds a private key,
  so it can write backups but not read them. Files get `.age`;
  `backups.encrypted` + recipient fingerprints are recorded and shown in
  Administration. `tildoc backup verify|restore --identity key.txt`.
  Differentials still work (computed from `backup_blobs`, not the files).
- **Exports (UI/REST):** optional passphrase. The browser downloads via
  GET (no CSRF header possible), so: `POST …/export` with the passphrase
  (JSON, CSRF header) → single-use download ticket (random 256-bit, 60 s,
  bound to the session, in memory) → `GET /api/exports/{ticket}` streams
  the encrypted file. The passphrase never appears in a URL or log.
- **Imports (UI/REST):** encrypted bundles/ZIPs are decrypted while the
  upload streams into the staging file; the passphrase comes in a request
  header and is never stored (the background job only sees plaintext,
  like any upload). Only passphrases in the browser — private keys are not
  uploaded to the server.
- **CLI:** `export --passphrase-file f | --recipient age1… | --recipients-file f`,
  `import --identity f | --passphrase-file f`; `TILDOC_PASSPHRASE` as
  alternative; never as a plain argument (shell history, `ps`).
- **Security limits:** scrypt is memory-hard (work factor 18 ≈ 256 MiB,
  ~1 s): server-side passphrase operations run through a semaphore
  (2 concurrent) and decryption caps the work factor at 18 (bundles are
  untrusted: a header with factor 22 would cost 4 GiB). Minimum
  passphrase length 12. Ciphertext is authenticated per 64 KiB chunk;
  truncation is detected at EOF, and imports only apply after the full
  stream verified.

#### Steps

- [ ] 14.1 `filippo.io/age`; `agecrypt.go` (sealers, opener, header detection, work-factor cap, semaphore)
- [ ] 14.2 Backups: recipients config, `.age` files, `backups.encrypted`/`recipients`, verify/restore with identity, Administration shows state + warning when unencrypted
- [ ] 14.3 Exports: ticket endpoint, passphrase field in the export menu (ZIP and bundle)
- [ ] 14.4 Imports: passphrase in ImportDialog, decrypt while staging, clear error for missing/wrong key
- [ ] 14.5 CLI flags for export/import/backup/restore
- [ ] 14.6 Tests: round trips (recipient, passphrase, both decrypted with the `age` CLI in e2e), wrong key, truncated/tampered file, oversized work factor, ticket single-use/expiry/other session, UI smoke (encrypted export + import)
- [ ] 14.7 Docs: README (key generation, restore), bundle-format (encryption layer), HISTORY.md

#### Open questions

1. Backups without `TILDOC_BACKUP_RECIPIENTS`: (a) allowed with a warning
   in Administration and logs (recommended for dev), or (b) refused?
2. Should exports also support encrypting to a user's **public key** stored
   in their profile (no shared passphrase)? Proposed: later.
3. Post-quantum: accept hybrid ML-KEM recipients (`age1pq…`) besides
   X25519? Proposed: yes, `age.ParseRecipients` handles both; README
   recommends generating PQ keys (`age-keygen -pq`).

### Phase 15 — UI performance and live updates

**Goal:** the UI loads less, waits less and shows changes made elsewhere
(worker, WebDAV/S3/SFTP, other people) without polling or reloading.

```mermaid
flowchart LR
  W[worker / any adapter] -->|UPDATE blob_processing,<br/>entries, documents, transfers| PG[(PostgreSQL)]
  PG -->|trigger: pg_notify tildoc_events<br/>deduplicated per transaction| HUB[core.EventHub<br/>LISTEN, resolve blob → documents]
  HUB -->|filtered by readable spaces / owner| SSE[GET /api/events<br/>Server-Sent Events]
  SSE --> UI[events.svelte.js] --> V[folder, collection, viewer,<br/>tree, transfers: quiet reload]
  UI -.->|disconnected| P[watchBusy polling fallback]
```

- **Events:** triggers on `blob_processing`, `entries`, `documents`,
  `document_versions`, `document_tags`, `transfers` send small payloads
  (`{"t":"space","id":…}`, `{"t":"blob","sha":…}`, `{"t":"transfer",…}`);
  identical payloads in one transaction are delivered once, so bulk uploads
  do not flood. The hub resolves blobs to `(space, document)` and sends each
  subscriber only events of spaces it can read (cached 30 s) and its own
  transfers. Connections live at most 5 min (re-auth + fresh grants on
  reconnect), heartbeat 25 s, max 8 per user. After a reconnect the UI
  refreshes everything once (missed events).
- **Transport:** JSON GET responses get a strong `ETag` (SHA-256 of the body)
  and `304` on `If-None-Match`, gzip when accepted and > 1 KiB; they stay
  `no-store` (no authenticated data in the browser's disk cache): the
  in-memory client cache sends `If-None-Match` itself. Static UI is
  precompressed at build (`.br`, `.gz`); Go and nginx (`gzip_static`) serve
  the variants, nginx gzips proxied JSON too.
- **Client cache:** stale-while-revalidate for folders, collections,
  documents (max 100 entries): back-navigation renders instantly, then
  revalidates (mostly a `304`).
- **Fewer round trips:** session data (`/me`, `/spaces`, `/collections`,
  `/info`) in parallel; `GET /files/{id}?include=document`; the folder
  tree only fetches the space of the current folder.
- **In-document search:** pages are pre-selected with the server's
  extracted text (pages separated by form feeds); pdf.js only extracts text
  of candidate pages. Falls back to a full scan when the page count does not
  match or no text exists.
- **Large folders:** the file table renders only visible rows (> 200 rows).
  Server-side paging and sorting: later.
- **Preloading:** viewer code on hover of a file name, pdf.js when the peek
  panel opens.

#### Steps

- [x] 15.1 Schema: notify triggers; `core.EventHub` (LISTEN with reconnect, blob → documents, permission filter); `GET /api/events` (SSE)
- [x] 15.2 JSON middleware: ETag/304, gzip; `include=document`
- [x] 15.3 Static compression: adapter `precompress`, Go serves `.br`/`.gz`, nginx `gzip_static` + JSON gzip
- [x] 15.4 UI: events client (polling fallback, resync), cache with ETag, parallel session load, viewer start, folder tree
- [x] 15.5 UI: find via server text, virtual file table, preloading
- [x] 15.6 Tests: events (filtering, dedup, transfer owner), ETag/gzip, compression headers, UI smoke (live status without polling, large folder, find), compose (SSE through nginx)
- [x] 15.7 Docs: README (events, nginx), AGENTS.md

### Phase 16 — History graph: versions and variants in one tree

**Goal:** the document details show one graph instead of the separate
"Versions" list and "Content variants" tree. Versions form the main line,
derived variants branch off diagonally (like `git log --graph`), and a
version that continues from a variant (or restores an old version) joins
back from that node. Drawn with a small Svelte SVG component, no library.

Example: v1 is a scan with foreign OCR, v2 came via WebDAV, v3 is tildoc's
OCR PDF of v1 uploaded again, v4 restores v2.

```mermaid
flowchart TB
  v1((v1 original)) --> v2((v2))
  v1 -.->|split off| io1[image only]
  io1 -.->|ocrmypdf| ocr1[tildoc OCR<br/>used for search]
  v2 --> v3((v3))
  ocr1 ==>|continued from| v3
  v3 --> v4((v4 current))
  v2 ==>|restored| v4
```

Intended drawing (oldest at the top, the original is the starting point):

```
●  v1  scan.pdf          12 Mar, web          [view] [⤓]
│╲
│ ○  image only          Ghostscript          [view] [⤓]
│ │╲
│ │ ◉  tildoc OCR       deu+eng, search      [view] [⤓]
│ │ │
●  ┊ │  v2               14 Mar, WebDAV       [view] [restore] [⤓]
│  │ │
● ─┊─╯  v3  continued from tildoc OCR of v1
│  ┊
●──╯    v4  current, restored from v2
```

**Data (no new tables):**
- Per version its variant tree (`blob_derivatives` by the version's blob;
  today only the current version's variants are returned).
- "Continued from" is derived, not stored: a version whose content equals
  a variant of an earlier version (same SHA-256) continues from that
  variant; equal to an earlier version means re-upload of it.
- "Restored from" today lives in `document_versions.meta` as text; becomes a
  real column `restored_from integer` with a foreign key to the same
  document's version (decision pending, see questions).

**Layout:** lane 0 is the main line of versions; each variant chain gets the
next free lane, branching diagonally from its input; a lane is held until
its last use (a later version continuing from it) and then reused. Rows:
each node one row, variants directly below their version. Nodes: filled =
version, hollow = variant, ring = current / being viewed, marker = used for
search. Labels and actions (view, download, restore) are HTML rows next to
the SVG (keyboard and screen reader friendly); the SVG is decoration
(`aria-hidden`), the list carries the meaning.

#### Steps

- [x] 16.1 Core/API: variants per version, `continued_from` (version + variant kind) and `restored_from` per version in the document JSON
- [x] 16.2 Schema (if confirmed): `document_versions.restored_from` column + FK, restore writes it, bundles carry it (bundle format v2 or optional field)
- [x] 16.3 UI: `lib/history.js` (lane layout, pure function, unit-testable), `HistoryGraph.svelte` (SVG + rows), replaces the Versions tab and the variants tree; compact mode for the peek panel
- [x] 16.4 Worker (if confirmed): content that is already a tildoc variant is not OCRed again
- [x] 16.5 Tests: layout function (lanes, reuse, merge back, restore), API, UI smoke (graph shows variants and versions, open a variant of an old version)
- [x] 16.6 Docs: README (history), bundle format if changed
- [x] 16.7 ~~Viewer toolbar: the graph horizontally~~ removed again (2026-11-09): the history stays in the document properties (History tab), also in the viewer's drawer
- [x] 16.8 Selecting or opening a file starts at its latest node (newest version, newest variant); horizontal strip widened and flattened

Answers (2026-11-08): oldest at the top; one "History" tab; `restored_from`
as a column with FK; tildoc's own OCR output is not OCRed again (kind
`pdf-tildoc-ocr`). Decision 36.

Open questions: see below.

### Phase 17 — Text editor

**Goal:** text files (`text/*`, up to 5 MB) open directly in an editor in the
full viewer; the preview stays read-only. Saving is confirmed in a review of
the changes and creates a new version. Only one person edits a document at a
time (edit lease, live via SSE).

**Editor:** CodeMirror 6, lazy-loaded like pdf.js (packages `@codemirror/state`,
`view`, `commands`, `search`, `language`, `merge`, and language modules for
Markdown, JSON, XML/HTML, YAML, CSS, JavaScript; all from the CodeMirror
project, MIT). Search/replace (Ctrl+F/H), move lines (Alt+↑/↓), duplicate
(Shift+Alt+↓), undo history, line numbers, syntax highlighting by type and
extension; theme from the design tokens (light/dark).

```mermaid
sequenceDiagram
  participant A as Browser A (editor)
  participant S as tildoc
  participant B as Browser B
  A->>S: POST /documents/{id}/edit-lease
  S-->>A: lease (holder A, base version 3)
  S-)B: SSE: document changed (lease)
  B->>S: GET document → lease held by A
  Note over B: read-only, "being edited by A", follows live
  loop every 5 s
    A->>S: heartbeat (lease renewed, expires after 15 s)
  end
  A->>S: PUT content, base_version 3, lease
  S-->>A: version 4
  A->>S: DELETE lease (or tab closed: expires after 15 s)
  S-)B: SSE → B may edit now
```

**Concurrent changes:** the lease covers editors in the UI (other users and
other tabs of the same user). WebDAV, SFTP and S3 clients cannot take part in
it and are not blocked (decision 37). The last save wins: if a version
arrived meanwhile through another channel, the review warns and shows the
difference against that newer version; saving makes the editor's text the
current version, the other one stays in the history.

**Details:**
- Lease in the database (`edit_leases`: document, user, client id, base
  version, expires_at), one per document, renewed by heartbeat, expires 15 s
  after the last one; a trigger sends the change over the existing event
  stream. The holder can take over its own lease from another tab after a
  confirmation.
- Open read-only (with the reason) when: no write permission, larger than
  5 MB, not valid UTF-8, or someone else holds the lease. Line endings (LF /
  CRLF) and a UTF-8 BOM are kept as they were.
- Save: Ctrl+S or "Save" → review dialog with the diff (unified, against the
  version opened) → "Save as version N" → confirmation toast; leaving with
  unsaved changes asks first.

#### Steps

- [x] 17.1 Schema + core: `edit_leases` (acquire, heartbeat, release, expiry), event trigger; save requires the lease, version source `editor`; limits (5 MB, UTF-8)
- [x] 17.2 API: lease endpoints, `PUT /api/documents/{id}/text` (lease), lease state in the document JSON
- [x] 17.3 UI: `TextEditor.svelte` (CodeMirror lazy, theme, languages, keys), editor mode in the viewer for text files, read-only states with reason, live lease updates
- [x] 17.4 UI: review dialog with diff (`@codemirror/merge`), warning when a version arrived meanwhile, unsaved-changes guard
- [x] 17.5 Tests: core (lease exclusivity, expiry, takeover, base version conflict, size/encoding limits), API, UI smoke (edit, Alt+↑, search/replace, review + save → version, second user read-only then free after release, conflict via WebDAV write), compose (lease through nginx)
- [x] 17.6 Docs: README, AGENTS.md

Answers (2026-11-09): WebDAV/SFTP/S3 are not blocked, the last save wins;
the review before saving is always shown. Decision 37.

---

### Phase 18 — Name, licence, icon

Goal: the project is called **tildoc** (Go module `github.com/tildoc/tildoc`),
licensed AGPL-3.0-only, with its own icon.

- [x] 18.1 Rename everywhere: module path and imports, `cmd/tildoc`, `TILDOC_*`
  env vars, Docker images/user/compose project, DB names, `pg_notify` channel,
  cookie, localStorage keys, bundle format `tildoc-bundle` (`.tildoc`), OCR
  kind `pdf-tildoc-ocr`, WebDAV/S3 metadata names, nginx files.
- [x] 18.2 `LICENSE` (AGPL-3.0-only), `license` in `web/package.json`, README
  section; AGENTS.md: new dependencies need a permissive licence.
- [x] 18.3 Icon: master `docs/assets/tildoc.png`; `web/static/icon-{32,64,180}.png`
  (cropped, generated with ffmpeg) as favicon, apple-touch icon and brand mark.

---

### Phase 19 — Office documents with Collabora Online

**Goal:** office files (`.docx`, `.xlsx`, `.pptx`, `.odt`, `.ods`, `.odp`, …:
whatever Collabora's discovery lists) open as a web application in the full
viewer. An editing session produces **one version, when it ends**; saves
during the session are not versions.

```mermaid
sequenceDiagram
  participant B as Browser
  participant T as tildoc
  participant C as Collabora (own origin)
  B->>T: POST /api/documents/{id}/office
  T-->>B: action URL, access_token, ttl
  B->>C: form POST into iframe
  C->>T: CheckFileInfo, GetFile (token, proof)
  C->>T: LOCK → office session starts
  loop while editing
    C->>T: REFRESH_LOCK
    C->>T: PutFile (autosave / Ctrl+S) → working copy only
  end
  alt last editor leaves
    C->>T: PutFile (exit save) and/or UNLOCK
    T->>T: working copy ≠ current version → new version (source office)
  else Collabora gone, lock expires after 30 min
    T->>T: housekeeping: same promotion
  end
  T-)B: SSE: document changed
```

**Sessions and versions:**
- `office_sessions` (document PK, WOPI lock string, working copy → `blobs`,
  last saving user, `expires_at`, trigger for SSE). Not `edit_leases`: a
  session has several co-editors and a WOPI lock, not one browser tab.
- `PutFile` without exit flag replaces the working copy. `GetFile` returns the
  working copy during a session, so joining editors see the current state.
  WebDAV, SFTP, S3 and the viewer see the last version until the session ends.
- The session ends on exit save, on `UNLOCK` (Collabora writes nothing on exit
  when the last autosave already holds everything, so the exit-save header
  alone would lose those edits), or on lock expiry. A working copy that differs
  from the current version becomes one version; its author is the user of the
  last save. The working copy is then released (normal blob GC rules:
  `blobClaim`, shared advisory lock).
- Text editor and Collabora never share a document: `text/*` always goes to
  the text editor, WOPI refuses it.
- Other channels are not blocked, the last save wins (decision 37). A version
  arriving during a session shows a notice in the viewer; no WOPI 1010 conflict
  dialog. Trash or purge ends the session and later `PutFile`s fail.
- Server backups and bundles do not contain sessions or working copies.

**Security:**
- Collabora runs on its **own origin** (own subdomain), never under
  tildoc's origin: it renders untrusted documents and must not reach the
  session cookie or `/api`. The build's CSP (meta tag) cannot know that
  origin, so it allows http(s) frames and form posts and the servers narrow
  both to that origin with a response header (both policies apply);
  Collabora's `frame_ancestors` and `aliasgroup1` allow only tildoc.
- `wopi_tokens`: random, stored hashed, bound to user, document and login
  session (logout revokes), TTL 10 h. Every WOPI call builds a Principal from
  the token and goes through `requireCap` again, so revoked access applies
  immediately. `UserCanWrite` follows `PermWrite`; without it the file opens
  read-only and `PutFile` is refused.
- `X-WOPI-Proof` verified with the discovery public key (`crypto/rsa`,
  timestamp window, old key accepted during rotation); compose generates the
  key.
- `access_token` is in query strings: masked in nginx `log_format` and in
  tildoc's request log.
- Only the configured discovery URL is fetched; extensions and action URLs from
  it are validated against the office origin. `PutFile` obeys
  `TILDOC_MAX_UPLOAD_BYTES`.

**Configuration:** `TILDOC_OFFICE_URL` (public origin; empty = feature off, no
buttons, `/wopi` answers 404), `TILDOC_OFFICE_INTERNAL_URL` (discovery),
`TILDOC_WOPI_URL` (how Collabora reaches tildoc). Compose: pinned
`collabora/code` service (CODE edition only: development notice, soft limit around
20 documents/connections) behind nginx with websocket proxying, enabled via a
compose profile (~1.5 GB image, 1–2 GB RAM).

#### Steps

- [x] 19.1 Schema + core (`internal/core/office.go`): `office_sessions`, `wopi_tokens`, source `office`, working copy and promotion, housekeeping for expired locks and tokens, GC protection
- [x] 19.2 Discovery client: extensions, view/edit actions, proof keys, refresh and failure handling
- [x] 19.3 WOPI adapter (`internal/api/wopi.go`): CheckFileInfo, GetFile, PutFile (autosave/exit headers), Lock, RefreshLock, Unlock, GetLock, proof check; header names, discovery format and proof key checked against CODE 26.04.6.1.1 (a complete editing session with real CODE is still open)
- [x] 19.4 API + UI: `POST /api/documents/{id}/office`, `GET /api/office` (extensions), `office_session` in the document JSON, `OfficeView.svelte` (iframe, never re-mounted; no postMessage needed), "being edited" and newer-version notices, History label "Office"
- [x] 19.5 Deployment: compose profile, nginx server block on its own origin, websocket, log masking, `.env.example`
- [x] 19.6 Tests: core (promotion on exit save, UNLOCK and expiry; no version from autosaves; unchanged session = no version; revoked access; trash during a session), WOPI protocol against a stub Collabora (discovery, proof signatures), UI smoke with a stub iframe; no test against real CODE for now
- [x] 19.7 Docs: README, AGENTS.md, bundle format (source value), decision 38

Later (not in this phase): store a PDF of office documents for archiving,
produced directly with `/cool/convert-to/pdf`; this would also give them
previews and full-text search.

Answers (2026-11-09): only the end of a session creates a version; always the
CODE edition for now (no paid edition, no image option; MPL-2.0 is accepted
because it is a separate, optional container, not linked or shipped in
tildoc's images); a session ending without exit save (crash, lost connection)
is promoted after the lock expires; several users edit together (Collabora's
co-editing); Collabora runs on its own subdomain; tests use a stub Collabora
only. Decision 38.

### Phase 20 — Choice of office server: Collabora or ONLYOFFICE

**Goal:** the deployment chooses Collabora or ONLYOFFICE; both go through the
one WOPI interface of Phase 19 (decision 39). The choice is a compose profile
plus the upstream in `deploy/.env` (`docs/office-servers.md`); no code depends
on it.

ONLYOFFICE differences that tildoc handles: exit save header prefix `X-LOOL-`;
`PutFile` by default only when everyone left. Limits of WOPI there: `.doc`,
`.xls`, `.ppt` open read-only (conversion needs `PutRelativeFile`, which tildoc
turns off); the Docs API remains a later option for its extra features.

- [x] 20.1 WOPI: accept the `X-LOOL-` exit-save header; `SupportsGetLock`
- [x] 20.2 Compose profiles `collabora` / `onlyoffice`, `TILDOC_OFFICE_UPSTREAM`, nginx proxy for both, ONLYOFFICE proof key kept in a volume
- [x] 20.3 Tests: discovery parsing against the real documents of both servers (`internal/wopi/testdata`), exit save with `X-LOOL-`, both compose profiles valid
- [x] 20.4 Test guide `docs/office-servers.md`
- [ ] 20.5 Manual test of a real editing session with each server (owner)

### Phase 21 — New files, ONLYOFFICE as default, office files in the preview

**Goal:** create files directly in the folder view ("New file": a text file
with any ending, or any format the connected office server can create);
ONLYOFFICE becomes the default office server; office files are recognized
correctly in the docker image and the preview explains itself; the wait for a
new version after closing is visible.

**Findings:**
- Wrong type: the image has no `/etc/mime.types`, so `mime.TypeByExtension`
  knows no office types and `.ods`/`.docx` stay `application/zip` (the dev
  machine has the file, so it wasn't visible there).
- Live updates: a promoted version does send its event, and a browser test
  where it arrives 3 s after the viewer closed updates without reload (step
  46). The real delay is at least 10 s (ONLYOFFICE saves after everyone left),
  and nothing shows that a save is still coming.
- Creating: discovery has `editnew` for docx, xlsx, pptx, pdf, dotx, xltx, potx
  (ONLYOFFICE). The WOPI flow is: the host creates a 0-byte file, the server
  fills it from its template on open. Identical content is deduplicated into
  one document on upload, so new files must bypass that.

#### Steps

- [x] 21.1 Default: `onlyoffice` in compose defaults, `.env.example`, `docs/office-servers.md`
- [x] 21.2 Office MIME types registered in code (stdlib `mime.AddExtensionType`), independent of the image
- [x] 21.3 Preview: office files say "No preview for this format; open it to view and edit"; no live editor in the panel (each selection would start an editing session on the office server)
- [x] 21.4 Live state: rows and preview show "In Office" while a session runs, until its version has arrived; regression test (step 46) extended to the list
- [x] 21.5 Core + API: `POST /api/folders/{id}/new-file` (name, needs write, always a new document, name conflict = error); 0-byte files open in the text editor unless they were made for the office server
- [x] 21.6 WOPI: `create` list in `GET /api/office` from `editnew`; 0-byte documents open with `editnew`
- [x] 21.7 UI: "New file" dropdown next to "New folder": Text file (name prompt, any ending), then the office formats; opens the new file in the viewer
- [x] 21.8 Tests (core, API, stub, UI smoke), docs

An empty first version stays in the history (versions are immutable); a new file that is never edited stays an empty file.

Answers (2026-11-09): PDFs open in the PDF viewer by default, "Edit in Office"
opens them in the office server; the dropdown offers everything the server can
create, the main formats first.

### Phase 22 — Version from git

**Goal:** tildoc's version is `git describe --tags --long`
(`<tag>-<commits since the tag>-g<commit>`), shown after login next to the
program name. Only for logged-in users (`/api/me`), not on `/api/info`.

- [x] 22.1 `internal/version`, set at link time (Makefile, `scripts/dev.sh`, Dockerfile; `-dirty` outside Docker)
- [x] 22.2 `version` in `GET /api/me`, shown in the sidebar and mobile bar
- [x] 22.3 Tests (API, UI smoke, compose); first tag `v0.1.0`

### Phase 23 — Dual licence, fresh history

**Goal:** dual licensing (GNU AGPL-3.0-only and commercial, holder Matthias
Robert Wiora), a CLA, the source link on the program name, and a git history
with neither the former names nor the former licence.

- [x] 23.1 `LICENSE` (AGPL-3.0), README, `package.json`, AGENTS.md, `CLA.md`
- [x] 23.2 The name "tildoc" links to github.com/tildoc/tildoc (login, setup, app)
- [x] 23.3 Dependencies checked: Go modules MIT or BSD, web MIT and Apache-2.0
- [x] 23.4 History rewritten: names, `LICENSE` in every commit, licence mentions

### Phase 24 — Permission model: roles, teams, matrix, sharing, API keys

**Goal:** permissions become data instead of code: admins define **roles**
(named permission sets); **teams** collect users; on every space a **matrix**
of users/teams × permissions decides what each may do. Ownership of a space can
be transferred. Spaces and single files can be shared in several ways, each
allowed separately. API keys for the REST API. Identity is separated from the
user so that OAuth/OIDC providers can be added later.

**Concepts**

| Term | Meaning |
|---|---|
| Permission | fixed list in code and schema; scopes: space, instance |
| Role | named set of permissions of one scope, editable; built-in ones are seeded |
| Team | a set of users, with managers (no per-member roles any more) |
| Grant | one matrix row: subject (user or team) + optional role + individual extra permissions, on a space or a file |
| Owner | exactly one user or team per space; always has all space permissions |
| Share link | a URL giving access to a space or file, with or without login |
| API key | REST access on behalf of a user, limited to chosen permissions and spaces |

Permissions only add up (no deny): effective = owner ∪ every grant of the user
and their teams (role ∪ extras). Access keys and API keys can only reduce that.
All checks stay in `permissions.go`. Per space only: a folder that needs other
rights moves as a whole into another space.

**Space permissions:** `view`, `download`, `export`, `write`, `move`, `delete`,
`purge`, `manage`, `transfer`, plus the seven sharing permissions below.

**Instance permissions:** `users.manage`, `teams.manage`, `teams.create`, `roles.manage`,
`spaces.create`, `spaces.recover`, `tags.manage`, `backups.manage`,
`settings.manage`. They replace `users.is_admin` and never give access to
documents.

| Built-in space role | view | download | export | write | move | delete | purge | share (all) | manage | transfer |
|---|---|---|---|---|---|---|---|---|---|---|
| Restricted viewer | x | | | | | | | | | |
| Viewer | x | x | x | | | | | | | |
| Editor | x | x | x | x | | | | | | |
| Manager | x | x | x | x | x | x | x | x | x | |
| (Owner) | x | x | x | x | x | x | x | x | x | x |

**Restricted viewer** (`view` without `download`/`export`)

⚠️ WARNING: `download` is defined but checked nowhere today: reading content
needs only `view`. Harmless so far (every role has both), and it must be
enforced before this role exists.

- `download` is now checked: attachment downloads, WebDAV/SFTP/S3 reads, copies to another place, and types the browser can't render need it.
- `view` keeps the browser preview, search and metadata. The UI offers no download or export, and the office server opens read-only.
- By decision this is deliberately simple: the browser receives the file to show it.

**Sharing:** each cell is its own permission in the matrix, so every variant is
allowed separately for spaces and for files.

| Variant | Space | File |
|---|---|---|
| People (users, teams) | `share.space.people` | `share.file.people` |
| Link for signed-in users | `share.space.login_link` | `share.file.login_link` |
| Public link (no account) | `share.space.public_link` | `share.file.public_link` |
| Drop link (no account, upload only) | `share.space.drop_link` | not applicable |

- File grants attach to the document (all its places and versions); they allow
  `view`, `download`, `write`. Recipients find them under "Shared with me".
  Documents stay out of WebDAV/S3/SFTP for them at first.
- Links: preset restricted view or view + download (drop: upload only, always a new file, nothing visible); optional password and
  expiry; revocable. Token stored hashed, shown once, carried in the URL fragment so it never reaches logs. Rate-limited password
  attempts, `noindex`, no referrer. Public links never write.
- A link never exceeds the current rights of its creator: losing access ends it.
- Public links are off until an admin enables them for the instance.
- Nobody shares more than they have (subset check). One page lists a space's shares.

**API keys** (separate from access keys, which S3/WebDAV need in plain form)
- `Authorization: Bearer tildoc_<id>_<secret>`, stored hashed, shown once.
- Belong to a user; limited to chosen permissions and spaces, optional expiry, last use shown, revocable.
- Effective = key limits ∩ the user's current rights. No instance permissions and no key, share or account management with a key.

**Schema** (folded into `0001_init.sql`; replaces `space_grants`, `space_role()`, `users.is_admin`, `users.password_hash`, `team_members.role`)

```mermaid
erDiagram
  users ||--o{ identities : "logs in with"
  users ||--o{ team_members : ""
  teams ||--o{ team_members : ""
  teams ||--o{ team_links : "synced from provider"
  roles ||--o{ role_permissions : ""
  permissions ||--o{ role_permissions : ""
  spaces ||--o{ grants : ""
  documents ||--o{ grants : ""
  grants }o--o| roles : ""
  grants ||--o{ grant_permissions : "individual extras"
  spaces ||--o{ share_links : ""
  documents ||--o{ share_links : ""
  users ||--o{ api_keys : ""
```

- `permissions(name PK, scope)`, seeded
- `roles(id, name, scope, built_in)`, `role_permissions(role_id, permission)`
- `team_members(team_id, user_id, is_manager, source_provider NULL)`
- `grants(id, space_id | document_id | neither = instance, user_id | team_id, role_id NULL, created_by)`, `grant_permissions(grant_id, permission)`
- `spaces.owner_user_id | owner_team_id` stay; team-owned: team managers count as owner, other members get the team's grant (created with the space, default Editor)
- `share_links(id, token_hash, space_id | document_id, kind login|public, preset, password_hash NULL, expires_at NULL, created_by, revoked_at)`
- `api_keys(id, user_id, secret_hash, label, permissions, space_ids NULL, expires_at NULL, last_used_at, revoked_at)`
- `identities(id, user_id, provider, subject, password_hash NULL, created_at, last_login_at; UNIQUE(provider, subject))`
- `team_links(team_id, provider, external_group)`
- SQL `space_permissions(space, user)` replaces `space_role()`; `sessions` get the identity

**Rules**
- Transfer: takes effect at once, after confirming by typing the space name; needs `transfer` (or `spaces.recover`). The previous owner keeps a chosen role or nothing. Slug, documents and grants stay. Personal spaces too; a user left without one gets a new empty one.
- At least one user always keeps every instance permission (no lock-out).
- ⚠️ Today deleting a user deletes their spaces (`owner_user_id ON DELETE CASCADE`). New: `RESTRICT`; transfer or delete them first.

**Authentication**
- `Authenticator` interface; `local` (password) first, OIDC later as a second implementation.
- Accounts link by (provider, subject) only, never by e-mail address.
- WebDAV, S3, SFTP cannot do OAuth: those users use access keys.
- Provider groups fill `team_members` with `source_provider` set; sync only touches its own rows. Instance permissions from a provider only through an explicit `team_links` entry.

**Breaking:** schema (`down -v`) and bundle format (`BundleVersion` 3).

#### Steps

- [x] 24.1 Schema, seed, `space_permissions()`, schema tests
- [x] 24.2 Core: permission catalogue, `requireCap`/`Principal` on the new model; `is_admin` and all role comparisons removed
- [x] 24.3 Enforce `download` on every content path; restricted viewer
- [x] 24.4 Core + API: teams, roles CRUD, grants with subset check
- [x] 24.5 Ownership transfer, user deletion restricted
- [x] 24.6 File grants, `requireDocCap`, "Shared with me"
- [x] 24.7 Share links (login and public): routes, password, expiry, revocation, public viewer
- [x] 24.8 API keys
- [x] 24.9 Identities: `Authenticator` interface, `local` provider
- [x] 24.10 UI: role matrix, teams, sharing matrix and dialog, transfer, API keys
- [x] 24.11 Bundles and backups (version 3), restore
- [x] 24.12 Tests (matrix, subset, union of teams, key limits, no content for admins, no download by any channel for restricted viewers, links, transfer, lock-out), docs, Glossary

Answers (2026-11-09): Teams keep their name and take the meaning of groups;
matrix rows are a role plus individual permissions; no deny; transfers take
effect without acceptance; personal spaces can be transferred; per space only.
Also (2026-11-09): drop links are included; the restricted viewer simply offers
no download or export.

### Phase 25 — Space settings, Access page, permission help

**Goal:** settings on each space; every permission explained where it is shown;
people and permissions on their own page.

All settings are **off by default**; enabling one adds a way of sharing, stops
writing, or stops tildoc's processing. Stored on `spaces`, changed with `manage`.

| Setting | When enabled |
|---|---|
| Sign-in links, public links, drop links, file shares | that kind of sharing is available (the matrix and the server switch still apply); off again stops existing ones at once |
| Write protection | nobody, the owner included, can upload, edit, move or delete, by any channel, until it is switched off |
| No tildoc OCR | no OCR and no image-only variant |

- `space_permissions()` applies the settings to `space_permissions_held()`, so
  every channel follows. What someone may pass on and their role label use the
  held permissions.
- Originals are never changed. Text extraction for search stays.
- Content is processed once: tildoc's OCR runs if at least one space holding
  that content allows it. Switching it back on processes that space's scans.
  Variants that exist already stay.
- Built-in roles stay as they are.

- [x] 25.1 Schema and core: settings, write protection, links and file shares follow them
- [x] 25.2 Worker: no OCR or image-only step where switched off
- [x] 25.3 Settings dialog (space list and folder view)
- [x] 25.4 Permission descriptions on hover
- [x] 25.5 Access page, settings icon next to sign-out
- [x] 25.6 Tests, docs

---

### Phase 26 — Drop-In API token

**Goal:** scripts and devices send files into a space with one request.

An API key limited to one thing: a new space permission `drop_in`, bound to one
space and optionally one folder.

```
curl -T file.pdf -H "Authorization: Bearer tildoc_…" https://host/api/drop/
```

- Created in Settings > API keys ("Drop-In") or in the space's sharing dialog; the command is shown with the real token, once.
- `PUT /api/drop/{name}`: uploads only. Without `view` the key can't list or read anything.
- Always a new file; an existing name gets a counter, identical content is not merged.
- Never more than its owner: the key stops if they lose `drop_in`. Optional expiry; last use shown.
- Editor, Manager and owners hold `drop_in`; a new space setting "Drop-In tokens" (off by default) allows it.
- Separate from drop links: a link is for people in a browser and needs the public-link switch; a token belongs to an account and doesn't.

- [x] 26.1 `drop_in`, `allow_drop_in`, `api_keys.folder_id`; `PUT /api/drop/{name}`
- [x] 26.2 Created in the sharing dialog and in Settings; command shown once
- [x] 26.3 Tests

---

### Phase 27 — Google login (OIDC)

Prepared: `identities`, `Authenticator`, `team_links`. Google is the first provider and the reference for others.

- Authorization Code with PKCE; state and nonce checked; ID token verified against Google's keys. `golang.org/x/oauth2` (BSD), `coreos/go-oidc` (Apache-2.0).
- Configuration: `TILDOC_GOOGLE_CLIENT_ID`, `TILDOC_GOOGLE_CLIENT_SECRET` (`.env` only); without them no Google button. Redirect URI `<public URL>/api/auth/google/callback`.
- **Approval:** first login creates a pending account (`users.status`: `pending`, `active`). It can't sign in or hold permissions until an administrator approves it on the Access page; declining deletes it. It gets a personal space on approval.
- Accounts link by Google's `sub`, never by e-mail address. Password login stays.
- WebDAV, S3 and SFTP use access keys, as for everyone.

To set up: a Google Cloud OAuth client (web application) with that redirect URI.

- [x] 27.1 `internal/oidc`, `/api/auth/google/*`, state cookie, PKCE, nonce
- [x] 27.2 Pending accounts, approval on the Access page
- [x] 27.3 Tests against a fake issuer
- [ ] 27.4 Real sign-in with a Google client (owner)

### Phase 28 — Data model review

**Goal:** the changes from the review of the data model, before the first
release. Answers (2026-11-09): all accepted, except that format upgraders wait:
during development only the current export format is imported, and from
productivation (to be defined) importing older exports is mandatory.

- [x] 28.1 Backups: test that every column is exported; team group mappings added
- [x] 28.2 Single versions can be purged; `purge_log` and `purge.log`, applied on restore
- [x] 28.3 `audit_events`, append-only; Activity on the Access page; `audit.view`
- [x] 28.4 Identities unique per issuer
- [x] 28.5 Database refuses folder cycles (deferred trigger per space); `folder_path` guarded
- [x] 28.6 Shares and links end on a cross-space move
- [x] 28.7 One `users.status` (`pending`, `active`, `disabled`)
- [x] 28.8 Folder targets of links and Drop-In keys constrained to folders of the same space
- [x] 28.9 Sealed secrets carry a key version; per-space encryption keys ruled out
- [x] 28.10 Real lint bugs fixed

### Phase 29 — Translations

**Goal:** the English text moves out of the code into `en-us`, so that others
can contribute translations from a template. Decided: UI only for now (server
messages stay English), contributions by pull request, Weblate-compatible files.

No library: `web/src/lib/i18n/index.js` (`tx`, `labels`, `txParts`).
Format: i18next JSON v4 (flat keys, `{{name}}`, `key_one` / `key_other` / …).

```
web/src/lib/i18n/locales/en-us.json     source of truth
web/src/lib/i18n/locales/template.json  generated: same keys, empty values
web/src/lib/i18n/locales/<locale>.json  one file per translation
```

```mermaid
flowchart LR
  code["tx('key') / Rich key=..."] --> lookup
  lookup -->|chosen language| tr[de-de.json]
  lookup -->|missing or empty| en[en-us.json]
  tpl[template.json] -->|copy, translate, PR| tr
  en -->|npm run i18n:template| tpl
```

- Translations load on demand; a missing or empty text falls back to English.
- Language: `users.locale` (Settings), else the browser's. English keeps the browser's date and number formats.
- Sentences with inline emphasis stay whole: `<strong>`, `<code>`, `<kbd>` in the text, rendered by `Rich.svelte` without `{@html}`.
- `npm run i18n:check`: runs in `npm test` and CI.

- [x] 29.1 `tx()`, locale loading, fallback, language setting (`users.locale`, breaking schema change)
- [x] 29.2 Move all UI text into `en-us.json`
- [x] 29.3 Template generator and `i18n:check`, in tests and CI
- [x] 29.4 `docs/translating.md`, tests (browser test switches to a fixture translation)
- [ ] 29.5 Server messages: stable codes the UI translates (later)

### Phase 30 — REST API v1 and write policies per space

**Goal:** the whole REST API becomes `/api/v1`, documented by OpenAPI, so that
any application can use tildoc as its document store next to S3, WebDAV and
SFTP. Spaces get a write policy. tildoc stays independent: no client application
is named or special-cased. While in development everything is v1; breaking
changes are a step to v2 once that is decided.

#### Write policy (per space, set by whoever has `manage`, audited)

| `write_policy` | New documents | Change, rename, move, delete | Tags | Other settings, OCR |
|---|---|---|---|---|
| `open` (default) | yes | yes | yes | yes |
| `append_only` | yes | no | yes | yes |
| `read_only` ("Write protection": about the data inside) | no | no | yes | yes |
| `frozen` (nothing changes) | no | no | no | no; only unfreezing |

- New permissions: `add` (new documents and folders), `tag` (tags, external references). `write` only changes what exists. Roles with `write` also got both.
- Removed in `space_permissions()`, so every protocol is covered; database triggers on `entries` and `document_versions` back it up.
- Collections belong to people and teams, not to the space, so no policy touches them. Sharing is access, not data, so it stays possible (each kind still needs its setting).
- Known limit: clients that upload to a temporary name and rename fail, because a rename is a change.

#### API

- Every route moved from `/api/` to `/api/v1/`, including `/api/v1/auth/google/callback`.
- Sessions and API keys as before. API keys hold no instance permissions, so administration needs a signed-in user.
- Uploads: `X-Content-SHA256` (422), `If-Match`, `If-None-Match: *` (412).
- External references: `PUT|GET|DELETE /spaces/{id}/external/{source}/{ref}`, `GET /spaces/{id}/external` (paged). New glossary term: an application's own id for a document, so that retries are safe.
- Contract: OpenAPI 3.1, built at runtime from the route table and the Go types, served at `/api/v1/openapi.json`, exported by `tildoc openapi`. Not committed: a workflow publishes it for pull requests (artifact) and releases (asset). A test fails when a route is undocumented.

#### Steps

- [x] 30.1 Move the API to `/api/v1`
- [x] 30.2 Schema: `write_policy`, `add`, `tag`, triggers, `external_refs`; backup, bundle v4
- [x] 30.3 `core`: add/write/tag on every path; checksum and conditions; external references
- [x] 30.4 Space settings UI, permission help, translations
- [x] 30.5 Tests: policies over REST, WebDAV, S3 and SFTP; external references
- [x] 30.6 OpenAPI generator, `docs/api.md`

### Phase 31 — Tests grouped by change

**Goal:** after a change, run only the tests it needs; a full run stays possible
on request and on every push to `main`.

Measured locally: Go 70 s (of which `internal/core` 63 s), web 1 s, real clients
119 s, browser 132 s, full stack 431 s; about 13 min plus OCR (`make test-docker`,
not measured). CI runs no tests today, only lint, translations and builds.

| Changed | Runs |
|---|---|
| `docs/`, `*.md` | nothing |
| `locales/` | `i18n:check` |
| `web/` | web tests, browser |
| `internal/api`, `internal/core`, migrations | Go, browser |
| `internal/s3`, `dav`, `sftpd`, `vfs` | Go, real clients |
| `internal/worker` | Go, OCR in Docker |
| `Dockerfile`, `deploy/`, `internal/wopi`, `go.mod` | everything |
| anything not listed | everything |

- [x] 31.1 `make test` without `-count=1`: Go's test cache then reruns only packages whose code or dependencies changed; `make test-full` keeps `-count=1`
- [x] 31.2 `t.Parallel()` for `internal/core` (each test already has its own database); measure the gain
- [x] 31.3 `scripts/test-changed.sh` (changes against `main` plus the working tree), `make test-changed`, `--list` shows the choice without running
- [x] 31.4 `make test-full`: every suite
- [x] 31.5 `pipeline.yml`: pull requests run the matching group; pushes to `main` and manual runs run everything

### Phase 32 — API keys can do what their user can

**Goal:** a key does the job when its user has the permission. Today keys hold no
instance permissions and `requireSession` also refuses them ordinary operations
(spaces, space settings, grants, share links, collections, teams, imports, new
files, transfers). That was a cautious default from Phase 24, not a requirement.

- A key's effective rights: its ticked permissions, limited to what its user holds at that moment, as for space permissions today.
- Instance permissions and the `share.*`, `manage`, `transfer` permissions become selectable on a key.
- Stays session-only: creating or revoking any credential (API, Drop-In and access keys, SSH keys), the password, and browser-bound work (edit leases, office sessions). A key must not be able to issue credentials wider than itself (privilege escalation).
- Audit entries name the key, not only the user.

- [x] 32.1 `APIKeyPrincipal` sets `Inst`; `createKey` accepts and limits instance permissions
- [x] 32.2 Replace `requireSession` by the normal permission checks everywhere except the list above
- [x] 32.3 Key form in Settings, OpenAPI markers, audit
- [x] 32.4 Tests: allowed with the permission, refused without it, refused once the user loses it, no credential from a key

Decided: permissions are ticked; never more than the user holds at that moment, checked on every request. Keys never gain permissions on their own; they can be extended (`PATCH /me/api-keys/{id}`, Settings).

### Phase 33 — Client certificates at nginx (gate)

**Goal:** nginx only lets clients with a valid certificate through; the normal
login follows. tildoc itself does not change. Off unless a CA is provided.

- `ca.pem` (optional `crl.pem`) in a mounted `client-ca` directory switches it on for the web/API server and the office server.
- S3 port: separate switch, because not every S3 client can present a certificate.
- Not covered: SFTP (does not go through nginx). Public and drop links then need a certificate too.

- [x] 33.1 `10-tildoc-cert.sh` renders the include only when `ca.pem` exists; compose mount
- [x] 33.2 `docs/client-certificates.md`
- [x] 33.3 Stack test: refused without a certificate, works with one, default setup unchanged

### Phase 34 — API key form and dialogs

**Goal:** creating an API key works like creating an access key; its rights are
easy to read; every question to the user is an overlay, never a browser dialog.

**API key form**, one row like access keys: label, space, access, Create.
Access: Read only (`view`, `download`, `export`), Read and write (those plus
`add`, `write`, `tag`, `move`, `delete`, `purge`), Custom. The new key appears in an
overlay with Copy and a curl example, as for access keys. The table shows
"Read only", "Read and write" or "Custom, 7 permissions".

**Rights overlay**, for Custom and for editing a key: grouped, each right with its
explanation visible, and a tick-all per group. Only what the user holds is offered; a
right already on the key that the user has lost is marked and can only be removed.

| Group | Rights |
|---|---|
| Reading | view, download, export |
| Changing data | add, write, tag, move, delete, purge |
| Sharing | `share.*` |
| Managing the space | manage, transfer |
| Server administration | instance permissions |

**Dialogs:** 12 calls of browser `prompt`/`confirm` become overlays through one
host in the layout (`await askConfirm(...)`, `await askText(...)`), so call sites
stay simple. `i18n:check` refuses new ones. Only the browser's own warning when
closing a tab can't be replaced.

- [x] 34.1 Dialog host, `askConfirm`, `askText` (password variant); replace all 12 calls; the editor's leave warning re-navigates after the answer
- [x] 34.2 Check against new browser dialogs
- [x] 34.3 API key row, created overlay, table summary
- [x] 34.4 Rights overlay with groups; "Manage the space" instead of the misleading "Rename space"
- [x] 34.5 Browser test: create by preset and custom, edit, a replaced dialog

### Phase 35 — Processing plugins

**Goal:** further processing can be added to files through one interface: classification,
virus scanning, anything else. tildoc's own OCR is the first plugin and follows the
same definition. Each plugin declares for itself what it does. No antivirus or other new
plugin ships now; a fake plugin in the tests proves the interface.

#### What a plugin declares

```
name, version
priority     lower runs first, one after the other per file (the admin can change it)
access       open: file readable meanwhile / hold: unreadable until done
changes      what its results may touch
concurrency  a slow plugin must not hold up others
```

Priority exists so that a scanner can run before anything else opens the file. Suggested:
scanners 10, `tildoc-ocr` 100, classification 200 (it can then use the OCR text).

| Plugin `tildoc-ocr` | |
|---|---|
| access | open: the file is readable before |
| changes | search text; variants (searchable PDF, image-only PDF, with their new blobs); file facts (kind, pages, status shown in the details) |

Other possible changes: readable or blocked, tags, fields, a real new document
version, name or folder. Results are typed and applied by `core`; a plugin never gets the
database. OCR does not create document versions today: its PDFs are variants.

#### Install and enable

- **Install: only the real server administrator**, on the host: built into the binary, or a manifest in a mounted plugin directory with the plugin's address and token. Nothing can be installed from the UI or API.
- **Enable: only an admin**, new instance permission `plugins.manage` (Administrator role).
- `tildoc-ocr` is preinstalled and preenabled.

#### How plugins talk to tildoc: REST

Built-in plugins run in the worker; external ones use the same job and result format.

```
POST /api/v1/plugin/jobs/claim            polling: next job, with a lease
(tildoc POSTs the same job to the plugin) pushing: for plugins with an address
GET  <content and text URLs in the job>   valid for this job only
POST /api/v1/plugin/jobs/{id}/complete    { changes }
POST /api/v1/plugin/jobs/{id}/fail        { error, retry }
```

Each plugin has its own token. An expired lease puts the job back in the queue.

#### Data model

```sql
blob_steps(sha256, plugin, version,
           status,        -- pending, running, partial, done, unsupported, failed
           access,        -- open, held, blocked
           reason, result jsonb, error, updated_at)   -- PK (sha256, plugin)
instance_plugins(plugin, installed, enabled, priority, spaces_may_opt_out)
space_plugin_opt_outs(space_id, plugin)              -- replaces spaces.no_ocr
document_tags.source                                  -- 'user' or the plugin
```

`blob_processing` goes away: its status and error move to the `tildoc-ocr` row, kind and
pages to its result. `partial` replaces `ocr_pending` (text there, OCR still running).
Breaking change. In backups, as today.

#### Readable or not

- One SQL function `blob_access(sha, space)`: only enabled plugins count that apply to that space.
- Rows are written in the ingest transaction, so there is no moment before the hold exists; also for copies, moves into another space and imports.
- The check is in `core` and applies to every principal, also `SystemPrincipal`: `OpenDocument`, `OpenFile`, `PreviewFile`, `office.go`, ZIP export, bundle export. WebDAV, S3, SFTP, REST and share links go through these.
- Text too: `DocumentText`, document details, the three queries in `search.go`. Name, size and status stay visible.
- Plugins and server backups read past the check.
- `ErrHeld`: REST and WebDAV 423, S3 503 `SlowDown`, SFTP permission denied. `ErrBlocked`: 403. The UI says so.
- A holding plugin that fails keeps the file held; whoever has `manage` can release it, audited. Disabling the plugin releases it.
- Enabling a holding plugin: existing files are processed but stay readable; only new content is held.

#### Changes through the normal rules

Results are applied under a principal `Via: "plugin"` holding exactly what the plugin
declares. A frozen space gets no new tags, an append-only space no new version. The audit log
names the plugin. Results are stored per content and applied per document; a later copy of
the same content gets them without a new run.

#### Steps

- [x] 35.1 Schema: `blob_steps`, `instance_plugins`, `plugins.manage`, `document_tags.source`, `blob_access()`; `blob_processing` removed; backup and bundle
- [x] 35.2 Plugin registry, manifests, ordering by priority, job kind `process_step`, concurrency, rerun one plugin
- [x] 35.3 `tildoc-ocr` moved onto the interface, same behaviour
- [x] 35.4 Readability check on content and text; `ErrHeld`, `ErrBlocked` in all adapters
- [x] 35.5 Applying changes under the plugin principal
- [x] 35.6 REST for external plugins: claim, complete, fail, push; own tokens
- [x] 35.7 Admin page: plugins, what they declare, enable, priority; status in the UI
- [x] 35.8 Tests with a fake plugin: polling and pushing, held over REST, WebDAV, S3, SFTP and search, released, blocked, frozen space; OCR suite unchanged

Decided: whether spaces may opt out of a plugin is a server setting per plugin (`spaces_may_opt_out`); where it is enforced, the switch in the space is read-only.

Not done: external plugins cannot add variants, set fields, rename or move yet. Those changes are declared in the same way when a first plugin needs them.

### Phase 36 — Data model and API clean-ups

- [x] 36.1 Expired sessions are removed by the worker
- [x] 36.2 `multipart_parts.path` removed (derived from upload and part); `transfers.file` is a name, not a path
- [x] 36.3 `share_links.preset` empty for drop links (the kind says it); the API still answers `drop`
- [x] 36.4 Access keys can expire (`expires_at`, REST only so far)
- [x] 36.5 New grants answer 201; `createTag` has JSON names; `GET /users` is never `null`; all error codes documented
- [x] 36.6 `HISTORY.md` caught up

### Phase 37 — OCR out of the main application

**Goal:** tildoc itself knows nothing about OCR. Everything OCR-specific lives in a separate
program that talks to tildoc only through the plugin REST API, in its own container, with no
database credentials or master key.

#### What the main application knows today, and what replaces it

| Today | Afterwards |
|---|---|
| `internal/worker/processor.go`, `plugin_ocr.go`, built-in steps | gone; the worker has no plugins of its own |
| `PluginOCR`, `OCRAllowed`, `IsTildocOCR`, `SetProcessing`, `requeueOCRTx`, reprocess calls | generic: rerun per plugin; a job is only offered if some space applies and allows the change |
| `blob_ocr` view, seeded plugin row, `partial` | status summed up from all plugins' `blob_steps` |
| `blob_derivatives.kind` limited to two values | any name the plugin declares; labels from the manifest |
| `blob_texts` one text per blob, `method` limited, `text_sha()` | `blob_texts(sha256, plugin, content, tsv)`, one search text per file, a later plugin replaces it; the plugin decides what it reports |
| `instance_settings.ocr_preference`, `TILDOC_OCR_*` | the plugin's own settings |
| Document fields `kind`, `pages`, `has_searchable`, `foreign_ocr`, `ocr_preference`, `text_method` | generic `facts` a plugin reports, shown as label and value |
| `?variant=searchable`, `.tildoc-ocr.pdf` | `?variant=<name>`, file name from the manifest |
| Import checks listing OCR kinds and methods | checks without names; bundle format v6 |
| UI: history labels, details texts, Admin "Text extraction" buttons, search status filter, "No tildoc OCR", 23 translated texts | generic, from what plugins declare |
| Dockerfile: Tesseract, ocrmypdf, Poppler in the worker and test images | only in the plugin's image |

#### Decided

- Own repository, included as a git submodule at `plugins/tildoc-ocr`. Only building its image needs it; the main application builds without it. Own `go.mod`, standard library only.
- Two plugins in one program: `tildoc-text` (text extraction) and `tildoc-ocr`. "No tildoc OCR" keeps embedded text searchable.
- Without the plugins there is no content search and no text view; name search stays. `tildoc all` alone has no OCR.
- OCR settings are UI settings: a plugin declares them, the Admin page shows them generically, jobs carry the values. Which languages exist is fixed at image build time (`eng,deu`, build argument); the program reports them as the options.
- Display names come from the manifest, in `en-us` with optional translations.
- Shipped manifests in the compose setup with `default_enabled`; tokens from `deploy/.env`.

#### Additions to the plugin interface

- Upload a variant with its name, input and metadata; report facts; report `partial`.
- The job says: forced rerun, and "this content is your own variant" (today `IsTildocOCR`).
- A variant as a job's input, for the image-only then OCR chain.
- Offering a job takes opt-outs and write policies into account; opting back in reruns generically.
- Manifest: labels, variant names, display of facts, `default_enabled`, token from the environment.

#### Steps

- [x] 37.1 Plugin interface additions, generic `blob_texts`, variants and facts; bundle v6; breaking, stacks are recreated
- [x] 37.2 The new program: extraction and OCR ported, REST only, polling
- [x] 37.3 Its image and compose service, network limited to the tildoc server
- [x] 37.4 Remove OCR from `internal/`, `cmd/`, schema, Dockerfile targets of the server and worker
- [x] 37.5 Web UI generic
- [x] 37.6 Tests move: OCR suite with the program; stack test end to end; a check that fails if the main application mentions OCR
- [x] 37.7 Docs

### Phase 38 — Text extraction strictly separate from OCR, hardened plugins

**Goal:** `tildoc-text` is the only thing that extracts text, `tildoc-ocr` only produces
variants. Two repositories, two programs, two containers.

```mermaid
flowchart LR
  up[New file] --> t1[tildoc-text on the original]
  t1 --> o[tildoc-ocr: variant if text is missing]
  o -->|new variant| t2[tildoc-text on the variant]
  t2 --> s[Search uses the variant's text if the variant says so]
```

No fixed order after OCR is needed: a new variant is new content and gets its own job.

- Main application, generic: a manifest can declare `"process_variants": true`; a variant a plugin stored then gets steps for those plugins only (so `tildoc-ocr` never processes its own output). Jobs for a variant carry `variant_of`.
- Text is stored per file again, for the original and for a variant. Search and the text view use the text of the variant with `provides_text`, else the original's.
- `tildoc-text`: new repository and submodule `plugins/tildoc-text`; its image only has Poppler. Runs on originals and variants. Reports facts.
- `tildoc-ocr`: no `text` change any more; it reads the original's text through `text_path` to decide (pages without text), and no longer extracts text.
- Compose: a second service, each with one token; the REST client exists in both programs.
- With `tildoc-ocr` off or opted out, `tildoc-text` still works alone.

- [x] 38.1 Main application: `process_variants`, `variant_of`, search text from the variant
- [x] 38.2 `tildoc-text` as its own program and submodule
- [x] 38.3 `tildoc-ocr` without text extraction
- [x] 38.4 Compose, pipeline, docs, tests (original and variant are each extracted once)
- [x] 38.5 Hardening: plugin network without internet, nginx blocks `/api/v1/plugin/`, no capabilities, read-only root, memory and process limits

### Phase 39 — tildoc hands work to plugins

**Goal:** plugins hold no standing credential and cannot fetch anything. The worker sends each job as one package; the plugin answers with a token valid for that job only.

- [x] 39.1 Worker hands over job, optional text and file by multipart; 503 means busy and is retried; settings are fetched from the plugin
- [x] 39.2 Reply token per job, stored hashed, ends with the job
- [x] 39.3 Claim, content, text and settings routes removed; manifests have no token
- [x] 39.4 Both plugin programs are small HTTP servers
- [x] 39.5 One internal network per plugin; compose without plugin secrets

### Phase 40 — Bugs found by the new tests

- [x] 40.1 Trashed files no longer readable through share links
- [x] 40.2 Administrators are named only by administrators, with a login; instance permissions are only passed on by who holds them, in grants and role definitions
- [x] 40.3 A refused move or copy costs nothing (paths inside each other are refused first)
- [x] 40.4 Clearing S3 tags, office origin with default port, malformed password hashes, non-UUID ids, inherited column names
- [x] 40.5 Setup: a second click is told at once instead of queueing; the form can't be sent twice; finished setup leads to the login. A plugin without settings no longer logs errors

### Phase 41 — Published images

- [x] 41.1 A published release builds all five images and pushes them to `ghcr.io/tildoc/` with its tag and `latest`, only if every image built
- [x] 41.2 Compose runs the published images; `--build` builds from the checkout (`TILDOC_VERSION` picks the release)
- [x] 41.3 The plugin manifests are part of the server and worker images, so running published images needs no submodules

### Phase 42 — Container and database isolation

**Goal:** a compromised office server cannot reach PostgreSQL; server, worker and nginx run as restricted as the plugins; the runtime database role cannot change the schema or the audit trail; npm dependencies are checked daily.

```mermaid
flowchart LR
  net((internet)) --> nginx
  net --> server
  subgraph database [database, internal]
    postgres
  end
  subgraph office [office, internal]
    collabora
    onlyoffice
  end
  nginx --> server
  nginx --> office
  office -->|WOPI| server
  server --> postgres
  worker --> postgres
  migrate -.->|once, owner role| postgres
  server --> text
  worker --> text
  server --> ocr
  worker --> ocr
```

**Steps**

- [x] 42.1 Networks: `database` (internal: postgres, migrate, server, worker), `office` (internal: nginx, server, collabora, onlyoffice), `default` only for nginx and server (published ports, Google login). The worker gets no internet. Plugin networks stay.
- [x] 42.2 server, worker: `read_only`, tmpfs `/tmp`, `cap_drop: [ALL]`, `no-new-privileges`, memory and pids limits (`TILDOC_*_MEMORY` to override). The plugin hand-over temp file moves to the data volume so a large file doesn't count as memory.
- [x] 42.3 nginx: runs as non-root so it needs no capabilities at all; same restrictions; tmpfs for `conf.d`, cache and `/run`; certs volume owned by the nginx user.
- [x] 42.4 Database roles: one-shot compose service `migrate` with the owner credentials (`TILDOC_MIGRATE_DATABASE_URL`). It creates `tildoc_app` (no superuser, no create rights, password `TILDOC_DB_APP_PASSWORD`) and applies `internal/db/grants.sql` after every run: read/write on tables, only SELECT and INSERT on `audit_events`, only SELECT on `schema_migrations`. server and worker get only the `tildoc_app` URL.
- [x] 42.5 `serve` and `worker` no longer migrate; they refuse to start with a clear message if the schema is behind. Dev scripts and test scripts run `migrate` first.
- [x] 42.6 Passwords in `.env`: documented as `openssl rand -hex 32` (base64 can contain `/` and `+`, which break the database URL). README, `.env.example`, site.
- [x] 42.7 Tests: the whole Go suite connects as `tildoc_app`; a new test proves UPDATE, DELETE, TRUNCATE on `audit_events`, `DISABLE TRIGGER` and `DROP` are refused; the compose test checks that the office network cannot reach postgres and server has no owner password.
- [x] 42.8 Daily `vulncheck-npm` job next to the two Go jobs: `npm audit --omit=dev` at any severity, the full tree from `moderate` up.

**Breaks:** existing stacks need the new `TILDOC_DB_APP_PASSWORD` and new certs volume ownership; simplest is `down -v` (deletes data).

**Decided:** migrations run as `POSTGRES_USER`; the limits start as listed and get adjusted if they cause trouble.

**Not tested here:** the real Collabora and ONLYOFFICE on the internal network; the owner tests these.

### Phase 43 — Several stacks on one host

**Goal:** run several independent tildoc stacks on one host. Each is named by one identifier, states its domain and ports once; S3 moves onto the web port as a subdomain.

```mermaid
flowchart LR
  c[Clients] -->|TILDOC_HTTPS_PORT| n[nginx of the stack]
  c -->|TILDOC_SFTP_PORT| s[server]
  n -->|SERVER_NAME: web, API, WebDAV| s
  n -->|s3.SERVER_NAME: S3| s
  n -->|office.SERVER_NAME| o[office server]
```

**Steps**

- [x] 43.1 `TILDOC_STACK` (default `tildoc`) becomes the compose project name, so containers, networks and volumes are separate per stack. One env file per stack.
- [x] 43.2 One block in the env file: `TILDOC_STACK`, `TILDOC_DOMAIN` (replaces `TILDOC_SERVER_NAME`, default `localhost`), `TILDOC_HTTPS_PORT`, `TILDOC_SFTP_PORT`. All public URLs and names are derived from it, so each value is written once; explicit URLs stay possible behind a reverse proxy.
- [x] 43.3 S3 on the HTTPS port through `<TILDOC_S3_SUBDOMAIN>.<domain>` (default `s3`, so `s3.localhost` in development), as the office server already works. Port 9443 and `TILDOC_S3_PORT` go away. `TILDOC_CLIENT_CERT_S3` keeps working, since S3 stays a separate nginx server block. The self-signed certificate gets the S3 name.
- [x] 43.4 Office: `<TILDOC_OFFICE_SUBDOMAIN>.<domain>` (default `office`); the office URL follows from `COMPOSE_PROFILES`, so enabling a server needs no URL.
- [x] 43.5 Docs and site: ports, S3 endpoint, running a second stack; `--build` overwrites the shared image tag, so stacks built locally need distinct `TILDOC_VERSION` values.
- [x] 43.6 Tests: `compose.sh` uses S3 through the new name and starts a second stack alongside, checking that both answer and neither sees the other's data.

**Breaks:** `TILDOC_SERVER_NAME` is gone (`TILDOC_DOMAIN`); S3 clients need the new endpoint; real certificates must cover the S3 name; a self-signed certificate must be regenerated (remove the certs volume).

### Phase 44 — PDF information in the viewer

- [x] 44.1 A "PDF" tab in the one properties view (`DocDetails`), in the preview and the viewer alike: what the file says about itself from pdf.js (`lib/viewer/pdfinfo.js`, `PdfInfo.svelte`), no backend or schema change
- [x] 44.2 Values are untrusted: cleaned of control and direction characters, cut when long, plain text only
- [x] 44.3 Signatures only as "present", with a note that they are not checked; restrictions labelled as the author's requests
- [x] 44.4 pdf.js 6.5 and Vite 8.3.7; Docker build and pipeline on Node 26

### Phase 45 — UI corrections

- [x] 45.1 Tag merge button shows a plain label instead of the sentence with markup and placeholder
- [x] 45.2 Teams page built like the Spaces page: one table, members and team spaces in a dialog, new team below
- [x] 45.3 Escape closes only the top dialog when dialogs are stacked

### Phase 46 — New start page (trial)

Saved before this trial: `git stash list`, "Phase 45 UI corrections, before the new start page trial".

**Goal:** the start page is search and Collections. The left side lists Spaces and Team spaces in the look of the navigation buttons.

**Steps**

- [x] 46.1 `SearchBox` extracted from `QuickSearch`: one component used both inline and in the Ctrl+K palette.
- [x] 46.2 `/` becomes the start page instead of redirecting to the personal space: search field centred at the top, results open below it.
- [x] 46.3 Ctrl+K keeps working on every page; on the start page it focuses the field instead of opening the palette over it.
- [x] 46.4 Collections below the search, built like the Spaces page: table (name, belongs to, tag rule, documents, created, actions Edit and Delete), "New collection" form below it.
- [x] 46.5 Sidebar: search button removed; groups "Spaces" and "Team spaces", each space as a row in the `.nav` button style with icon and active state.
- [x] 46.6 "All documents" removed from the navigation.
- [x] 46.7 UI test updated to the new start page and navigation; run only on the owner's command.
- [x] 46.8 Sidebar: field to find a space by name; each group limited in height, no scroll bar, the edges fade out when there is more.
- [x] 46.9 Spaces and Teams: the creation form above the list; "New team space" as an action of each team.
- [x] 46.10 Start page: new collection form below the search and above the list; the search field has one colour in the dark theme.

**Decided:** the folder tree stays under each space row; Collections leave the sidebar; `/search` stays without a navigation entry, reached from the last row of the search and with Ctrl+Enter in the search field.

### Phase 47 — Left side and keyboard

- [x] 47.1 Logo on top of the left side, then name and version, then the field to find a space
- [x] 47.2 "Spaces" and "Team spaces" are the buttons to their management pages; the duplicates at the bottom are gone
  On hover they show the settings icon on their right side.
- [x] 47.3 Both groups always get half of the available height
- [x] 47.4 Search results: arrow keys move through the hits, Enter opens, coming back continues at the same hit
- [x] 47.5 Shortcuts: Ctrl+Enter opens the search and replaces Ctrl+K, also from text fields; Ctrl+Shift+Home start page; Ctrl+Shift+End search results list

### Phase 48 — Export and ZIP cleaned up

**Goal:** two things with fixed meanings. **ZIP** is always the latest version of each file, for use elsewhere. **Export** (`.tildoc`) always contains everything: all versions, variants and metadata, for moving into a tildoc. Collections offer ZIP only; their definition stays on the server.

| Scope | ZIP | Export | Import |
|---|---|---|---|
| Single file | Download instead | – | – |
| Selected files | new | – | – |
| Folder | yes | – | – (API only) |
| Space | yes | yes | Export as a new space |
| Collection | yes | removed | removed |
| Server | – | backup, separate | restore, separate |

**Steps**

- [x] 48.1 The same two names everywhere, "ZIP" and "Export", with one explanation each; shown only when allowed.
- [x] 48.2 `export` requires `download`, in the role editor and in the database (closes the custom-role gap).
- [x] 48.3 ZIP of a collection: says how many of its documents are included when some are in spaces without `export`, never silently partial.
- [x] 48.4 Remove the collection archive: export route format, `kind: collection`, its import path and UI.
- [x] 48.5 Space exports no longer carry collections; server backups still do. Bump `BundleVersion`, update `docs/bundle-format.md`.
- [x] 48.6 Import options, both on by default: "Old versions" and "Metadata" (tags, extracted text, variants, facts). Without them only the latest version arrives and the plugins process it again.
- [x] 48.7 ZIP of selected files, up to 200 in one folder.
- [x] 48.8 Tests; run only on the owner's command.

**Breaks:** existing `.tildoc` files can no longer be imported (development mode: only the current format is imported).

**Decided:** collections are removed from space exports too; Import and Export buttons exist only on the Spaces overview; importing into a folder stays in the API.

### Phase 49 — Shared files show up in their space

- [x] 49.1 "Shared with me" removed. A space the user can't open, but holds single files of, appears under Spaces and shows only those files, without folders
- [x] 49.2 Kept out of `ListSpaces`: a separate list used only for the navigation, no rights on the space
- [x] 49.3 The file share dialog says that people also see the name of the space

### Phase 50 — Permissions model cleaned up

**Goal:** every rule exists once. Basics stay: fixed catalogue, roles as sets, additive only, rights per space, ownership outside grants.

- [x] 50.1 One check system: `requireCap` only, the `Perm` levels go.
- [x] 50.2 The catalogue says what each permission requires (`export` -> `download` -> `view`); one rule applies it; roles can't be saved against it.
- [x] 50.3 Write policy rules in one place, used by SQL rights, plugins and the trigger.
- [x] 50.4 One key restriction ("at most these permissions, in these spaces") for all key types.
- [x] 50.5 Sharing permissions: `share.people`, `share.links`, `share.drop`; space settings remain the switches. Removes finer role distinctions, decided by the owner.
- [x] 50.6 A real `administrator` permission instead of comparing role names.
- [x] 50.7 One query for all spaces a user has rights on, with those rights.

**Breaks:** databases are recreated; API keys and custom roles with `share.*` permissions must be set up again.

### Phase 51 — Search performance

Measured on 300,000 documents in 1,000 spaces (`.data/perf`, gitignored).

- [x] 51.1 Search starts from the indexes (words, then names), not from every readable document; expensive columns only for the returned page; joins only for what filters and sorting need
- [x] 51.2 Just-in-time compilation off for tildoc's connections
- [x] 51.3 Index for words in file names; the link count uses its index in search and folder listings
- [x] 51.4 Tests

### Phase 52 — Change graph across documents

**Goal:** content is stored once and its change paths are the centre of the
application. Every upload is its own Document in its Space; Documents that hold
the same Blob in any Version are joined in one graph. A change made in one
Space never alters another Space's Document, but the holders of the earlier
content see at once that it happened and who made it. The content of the change
stays with its Space until it is published to chosen Spaces; holders can ask
for that. Spaces, Team spaces and Collections stay as they are.

Decided by the owner (2026-11-11): existence and author are visible at once;
content only after publishing per Space; requests arrive in a notification
centre.

Term: "publish a change" ("release" already means lifting a plugin hold:
`ReleaseDocument`, audit action `document.release`).

```mermaid
flowchart LR
  S[Blob S] --> A1[A: v1, by X]
  S --> B1[B: v1, by Y]
  B1 --> B2[B: v2 = S', by Y]
  B2 -. existence and author .-> X((X))
  X -. request .-> Y((Y))
  B2 -- published to A --> A2[A: v2 = S', adopted]
```

**52.A Identity by act (prerequisite, breaking)**
- [x] 52.1 A new path always creates a Document; ingest no longer links to an
  existing Document with the same content (revokes Decisions 6 and 10)
- [x] 52.2 No copy-on-write fork: a write through any Link writes the Document
  (revokes Decision 17); copy creates a Document with one Version and
  `copied_from` + `copied_version`
- [x] 52.3 Cross-space move and import no longer merge by content (revokes
  Decision 22); `mergeHistoryTx` goes; re-import is idempotent by path
- [x] 52.4 `AddStepVersion` only adds a Version while the job's Blob is still
  current (race found in review)
- [x] 52.4a Rename by copy + delete (S3 has no move): a file protocol client
  that deletes the only place of a Document it copied within the provenance
  window, the copy untouched, keeps the Document under the copy's place
  (`renameByCopyTx`)
- [x] 52.4b Tests of 52.A adapted; all six suites green (2026-11-11)

**52.B Graph**
- [x] 52.5 Rule: a holder sees changes that descend from content their
  Document holds in any Version. Derived from `document_versions.sha256`,
  never stored (`internal/core/changes.go`). Empty files never join; content
  held by 50 Versions or more joins nothing
- [x] 52.6 `GET /documents/{id}/changes`: one recursive query. With rights on
  the other Document (its Space is readable) the whole change; otherwise that
  it exists, author and time. A Document only shared as a single file shows
  none
- [x] 52.7 History graph: one lane per other Document, any number of paths
  from one node, a change of a change branches off that change; changes
  without rights as open, dashed nodes. "Take over" (`POST
  /documents/{id}/adopt`, source `adopt`, needs write here and download
  there): a new Version on the same Blob, which stores what it was taken from
  (`taken_from_document`, `taken_from_version`; the hook for a later merge)
- [x] 52.7a Live: a new Version notifies the viewers of Documents holding its
  earlier content (trigger `versions_event`, resolved in the event hub;
  holders further down the graph see it on the next load)
- [x] 52.7b Tests (`changes_test.go`, `history.test.js`), green 2026-11-11
- [x] 52.7c Compare, the count for widely held content and a UI smoke step: see 52.F

**52.C Publishing and requests**
- [x] 52.8 `version_publications`: the author of a Version publishes it to
  Spaces that hold content it descends from (`ChangeHolders`, the mirror of
  the graph query). It gives view and download of that one Version where the
  caller has them in that Space (`changeCaps` in `permissions.go`); nothing
  about its Document. Taking it back does not undo what was taken over.
  Audited (`change.publish`, `change.unpublish`)
- [x] 52.8a Changes are addressed by an opaque reference, never by the other
  Document's id: `/documents/{id}/changes/{ref}/content|adopt|request`. The
  content is delivered under the name of the caller's own file
- [x] 52.9 `change_requests`: a holder asks, the author grants (publishes to
  the Space of the holder's Document) or declines; the notification centre
  (bell, `GET /me/requests`) is derived from the requests, with a live event
  per user. No separate notifications table
- [x] 52.10 Search unchanged: published Versions are found only once adopted
- [x] 52.11 Server backups carry publications and requests; Space bundles do
  not
- [x] 52.15 Space setting "isolated" (moved up from 52.D): its changes are
  announced to nobody and it is shown none
- [x] 52.16 `tildoc request approve <id>` (moved up from 52.D): the maintainer
  grants a request in place of its author; audited as the system
- [x] 52.12 Tests (`changes_test.go`: visibility with and without rights,
  three paths, take over, publish, request, decline, approve, isolation;
  `history.test.js`), green 2026-11-11
- [x] 52.12a The tests still missing here: see 52.F

**52.D Names in the change path, policies**
- [x] 52.13 `entry_events`: placed, renamed, moved, trashed, restored,
  removed, with old and new path, when and who. Written by the trigger
  `entries_history` in the transaction that makes the change, so no code path
  can skip it; core only names the actor (`actAs`). Append-only for the
  application. Shown in the History tab on the main line
  (`GET /documents/{id}/events`)
- [x] 52.13a A rename of a joined Document is a change (kind `name`): holders
  see that it happened, by whom and when; the new name only with rights on
  that Document, where "Use this name" renames the holder's own file
- [x] 52.14 Write policy split: `spaces.plugin_write_policy` (same values).
  `pluginCaps` and the version trigger read it for plugins; people keep
  `write_policy`. Taking a change over is a write by a person
- [x] 52.13b Publishing a rename, events in Space bundles, folder renames: see 52.F

**52.G One tree for every holder, marker in the list**

Goal: every Document joined by content shows the same tree: all Versions of
all joined Documents, also those before they met. What differs per viewer is
only which line is theirs and what they may read. A file whose tree got
something new is marked in the file list.

- [x] 52.30 SQL function `joined_documents(doc, hub)`: the Documents joined
  by content, in both directions. `changeNodes`, `holderSpaces` and the event
  hub all use it (three recursive queries before). A Version with content
  that is in the tree already is that node; a Document that started on its
  own is a path without origin (`from.version` 0), and where it reaches known
  content it runs into that node (`joins`). Limits stay (`changeHubLimit`,
  `changeRowLimit`)
- [x] 52.31 Layout (`history.js`): paths without origin start at the top;
  `joins` are drawn as edges into the node (`merge`, upwards `link`)
- [x] 52.32 Any node of another Document can be asked for, published and
  taken over; a Version is published to any Space with a joined Document
- [x] 52.33 Marker in file lists: `history_seen(user_id, document_id,
  seen_at)` (in server backups); `POST /documents/changed-elsewhere` answers
  for up to 500 listed Documents (`historyNews.svelte.js`, asked by
  `FileTable` on every load, so live events refresh it); the dot fades a few
  times and stays until the History tab was opened (`POST
  /documents/{id}/changes/seen`); no animation with `prefers-reduced-motion`
- [x] 52.34 Tests written: core (tree, earlier Versions asked for and
  published, marker), layout, UI smoke step
- [x] 52.35 Measured on `perf_graph` (300,000 Documents, 450,000 Versions):
  `joined_documents` 7 ms for a Document that shares nothing, 25 ms for a
  set of 49 with 289 Versions; the marker for 200 files of a folder that
  share nothing 16 ms; worst case 0.8 s (49 listed files of one large set,
  nothing new: the set is walked once per file). See `docs/history.md`
- Decided by the owner: Versions of other Documents from before they met show
  as existing (author, time); any node can be asked for and published; the
  marker counts only what is new in other Documents
- Later (owner's idea): delete a path of the tree so that it disappears for
  everyone

**52.H Schema check, read-only view, names of Versions, the history document**
- [x] 52.36 `schema_migrations.checksum`: `migrate` refuses a migration that
  was edited after it was applied, `serve`/`worker` refuse such a database
  (a rebuilt binary on an old development database failed silently before)
- [x] 52.37 A Version of another file is looked at read-only (History tab,
  `ChangeViewDialog`; the change content endpoint serves `inline=1`). Own
  earlier Versions were read-only already
- [x] 52.38 A Version can be named (`document_versions.name`, `PATCH
  /documents/{id}/versions/{v}`, needs write): click on its title in the
  History tab, Enter applies, an empty name takes it away. In bundles and
  backups; in the tree elsewhere only with rights on that Document
- [x] 52.39 The event hub asks for the joined set only for Documents that
  share content (every upload passes there since 52.29)
- [x] 52.40 `docs/history.md`: the model in one place, with what can be
  optimized and the blind spots
- [x] 52.41 From the blind spots and costs in `docs/history.md`: widely held
  is counted by Space (`widely_held`; copies in one Space no longer cut a
  tree); `joined_documents` keeps its plan (plpgsql, 7 ms to under 1 ms);
  a cut tree says so (`truncated`); reading the content of a node remembers
  the walk for 30 s, rights checked each time; the marker walks each joined
  set once; a model test that all Documents of a set show the same contents
- Left for the owner to decide (`docs/history.md`, blind spot 1): whether
  Documents of people who never worked together are joined at all
- [x] 52.42 Suites run and green

**52.F The open points of 52.B to 52.D**
- [x] 52.21 A rename can be published and asked for like a Version
  (`event_publications`; `change_requests` name a Version or a rename). Who
  renamed shares the new name with the Spaces of holders; only the name
- [x] 52.22 A folder renamed or moved is a `moved` event of every file below
  it (trigger `folders_history`, one statement)
- [x] 52.23 The history of places travels inside each Document in Space
  bundles and server backups (`events`); an import validates it like the rest
- [x] 52.24 Text is compared before it is taken over (the editor's diff
  view); other content is taken over as it is
- [x] 52.25 Content held by 50 Versions or more joins nothing; the History
  tab says so with the count
- [x] 52.26 Live updates reach every holder, also further down the graph
- [x] 52.27 Tests: the continuation rule row by row, a model-based identity
  test over 250 random acts, concurrent writes (versions without a gap, one
  conditional write, one creator), rename publishing, folder moves, widely
  held content, events in bundles; a UI smoke step for ask, share, compare,
  take over
- [x] 52.28 Graph query measured on 300,000 Documents with 450,000 Versions
  (`.data/perf`, database `perf_graph`): 3 ms without shared content, 21 ms
  with one holder and five changes, 166 ms for 49 holders with 240 changes
- [x] 52.29 A Document shows where it meets others (`held` in the change
  graph): a file downloaded and uploaded elsewhere showed nothing of the file
  it came from, because only changes were listed. Each Version now says
  "continues X" (the other held the content first) or "same content as X";
  without rights only that it exists, by whom and since when. A first Version
  notifies the holders too (`versions_event` without the Version > 1 limit)
- Still open: the continuation rule is tested in core and by the e2e suites,
  not adapter by adapter; publishing a move is not offered (only renames)

**52.E Clean-up of what the earlier model left behind**
- [x] 52.17 `forked_from`/`forked_version` are `copied_from`/`copied_version`
  (schema, API, bundle); the origin of a copy is only named to callers with
  rights on it (`copy` says that it is one)
- [x] 52.18 Index for the copies of a Document: the rename by copy + delete
  asked on every delete without one
- [x] 52.19 Import result `unchanged` instead of `merged`; test names; a test
  step that updated a table gone since Phase 9 and so tested nothing; the
  external reference no longer follows a fork that can't happen
- [x] 52.20 Concept section and glossary of this plan describe the current
  model
- Checked and left: no unreachable Go code (one unused interface method), no
  unused translations, every SQL function is used; the only columns no Go
  code names are the four `*_kind` helpers of foreign keys and `singleton`

**Breaks:** databases are recreated; identical files in one Space become
separate Documents; bundle format version 8; Decisions 6, 10, 17, 22.

**Answers of the owner (2026-11-11):**
1. Existence shows author and time; never the file name. Accepted: whoever
   holds the base content learns who changed a copy of it and when.
2. Only the author publishes. With a disabled author the change stays hidden;
   the maintainer can approve a request by its id on the command line.
3. Isolation is a Space setting; immutability against people and against
   plugins are separate settings.
4. Nothing is ever applied to another holder's Document: they see a change
   and apply it themselves. Renames are changes too.

5. Inside its own Space a change is the current Version at once for everyone
   with rights there; publishing concerns other Spaces only.
6. The author can always publish, without a sharing permission. Accepted: a
   Version is a whole state, so this also discloses earlier edits of others in
   that Space.
7. The publish list shows Space name and owner of Spaces the editor can't open.
8. Permission changes are shown only in the Document's own Space.
9. Order: 52.A and 52.B, then 52.C, then 52.D. Plan confirmed, breaking
   existing behaviour accepted.

### Phase 53 — One node model for the history

**Goal:** the history is described once and rendered once. Today it has three
shapes (`VersionInfo` for own Versions, `Change` for Versions elsewhere,
`Holding` for equal content) with three renderers; each shows different
metadata, and a Version that is folded into a node loses what it carried.
Found on the running instance: Version 2 of `Untitled.txt` (named "adding
Hello World") has the content of Version 1 of `Untitled2.txt` in another
Space; in the history of `Untitled2.txt` it is folded into the own Version 1
and its name is gone.

**Model (as in git: Blob = tree, Version = commit, Document = branch)**

- A **node** is one content at one point of the tree. Every Version of every
  joined Document belongs to exactly one node; a Version whose content is in
  the tree already is a further **holder** of that node (rule as today), and
  keeps everything it carries.
- A node has the same fields whoever holds it: short hash, holders, edges.
  A **holder** is one Version: author, time, source, name of the Version,
  own or elsewhere, and with rights the file, path and Space.
- One function decides what a caller sees of a holder (`holderView`); nothing
  else removes fields.

```mermaid
flowchart LR
  subgraph today
    V[VersionInfo] --> R1[version row]
    C[Change] --> R2[change row]
    H[Holding] --> R3[note in a version row]
  end
  subgraph Phase 53
    N[Node with holders] --> R[one row]
  end
```

**Decided by the owner (2026-11-12):** author and hash (short, full on a
click) are always shown; the name of a Version like a file name, with rights
or after its publication; one term "Places" (count in lists, count in the tab
title, the places in the tab).

**Steps**

- [x] 53.1 `internal/core/changes.go`: own Versions and Versions elsewhere are
  nodes of one type (`Change`; `ChangeGraph.Own`, `.Changes`); `Holding` is
  replaced by `Holder` on the node. `Change.view` is the only place that
  applies visibility. `joins` stays: edges besides `from`.
- [x] 53.2 Name of a Version on every node and holder; a node without a name
  shows the one a holder gave. `versions_named` reaches joined Documents.
- [x] 53.3 SHA-256 on every content node; UI shows 8 characters, the full
  hash on a click.
- [x] 53.4 `HistoryGraph.svelte`: one meta line (hash, author, date, size,
  source) and one holder list for all Version rows; "author unknown".
- [x] 53.5 Details tab: the two notes about other files are removed.
- [x] 53.6 `FileInfo.place_count` (`countPlaces`, same query as the Places
  tab); column and badge "Places"; Places tab redesigned. Empty content is
  nobody's place.
- [x] 53.7 Column chooser: box and name on one line.
- [x] 53.8 Tests: invariant in `TestJoinedDocumentsShowTheSameTree`, name and
  visibility in `TestSameContentElsewhereIsShown`, UI smoke (hash, author,
  chooser, Places column).
- [x] 53.9 `docs/history.md`, `AGENTS.md`, API description.
- [ ] Test run by the owner; database of the running stack recreated
  (`0001_init.sql` changed).

**Breaking**

- `GET /api/v1/documents/{id}/changes`: `held` is gone, `own` is new, nodes
  carry `holders`; `sha256` is always there. File lists: `place_count`.
- `0001_init.sql` changed (trigger function): recreate development databases.

**Open**

- The layout (`web/src/lib/history.js`) still takes own Versions from the
  Document and the others from the tree; only the row is shared.
- `place_count` is not set for files shared singly (equals `link_count`).

### Phase 54 — The history is one tree of contents; files are positions in it

**Why (owner, 2026-11-12):** the same history looks different from each file
(own Versions on a straight line, the others as side paths); a name given to
a Version stays with one file; taking a Version over is drawn as a new step
at the end of the own line. Cause: the tree is built per file, from its
Versions, and the others are fitted around them.

**Model**

- A **node** is one content (SHA-256) in a joined set. It is made by the
  first Version that brought this content into the set; its parent is the
  content that Document had before (none: a root). Every node has at most one
  parent: a real tree, no merge edges, no cycles.
- A **Version** whose content is in the tree already makes no node and no
  edge: its file **moves** to that node. That holds for an upload of a
  downloaded file, a restore, a take-over and typing the same content again.
- A **file** is a position in the tree (like a branch name in git): the node
  of its current Version. Its earlier Versions say which nodes it was on.
- The next change of a file continues from the node it is on. If that node
  has a child already, a branch starts there.
- The tree and its layout are the same for every file of the set. A file's
  view only marks where it is, where it was, and what the caller may open.
- The **name** belongs to the node: the newest name any of its Versions got
  (`document_versions.named_at`, new), as far as the caller may see names.
- Derived from `document_versions` as today, nothing new is stored but
  `named_at`.

The owner's case (`HelloWorld1.txt` in the team Space, downloaded and uploaded
as `HelloWorld2.txt`, both took the empty content over):

```mermaid
flowchart TD
    E["e3b0c442 (empty) · admin<br/>HelloWorld1.txt and HelloWorld2.txt are here"] --> H["ca51ce1f · admin · 'NoHi' (named last)"]
```

**Owner (2026-11-12):** an old version opens without creating one (as the
preview does); a downloaded file that is uploaded again is the same content
whatever its name; names are unified in the Places tab; later: mark a file as
the continuation of an existing version by hand.

**Steps**

- [x] 54.1 `buildTree`: nodes by content, parent by first appearance, files
  as positions; `joins`, `own`, `holders` are gone. API: `nodes`, `renames`.
- [x] 54.2 `named_at` (schema, bundle, backup); node name = newest visible.
- [x] 54.3 `history.js`: layout from the tree only; `treeOf` for a file
  without a loaded tree.
- [x] 54.4 `HistoryGraph.svelte`: one row per node, "this file is here",
  other files that are there, "Make current" for restore and take-over.
- [x] 54.5 Asking, publishing, opening, taking over address `ref` of a node.
- [x] 54.6 Places tab: rename a place there; renames elsewhere and what
  happened to the own places moved here from the tree.
- [x] 54.7 Tests rewritten (Go, layout, UI smoke); `docs/history.md`,
  `AGENTS.md`.
- [ ] Test run by the owner; database of the running stack recreated.

**Next (not built)**

- [ ] Mark a file as the continuation of a Version by hand, for files changed
  outside. Needs a stored parent (`documents.continues_document/_version`),
  `joined_documents` following it, bundle and backup, rights (read on the
  target), and a picker in the UI.
- [ ] A Version with the content of a variant is not drawn below the variant.
- [ ] The source of a Version shows only on nodes the file was on.

### Phase 55 — Every node opens the same way; history and places in one overlay

**Why (owner, 2026-11-13):** a content the file itself had is shown in the
preview by selecting its node; a content it never had (the earlier content of
the file it was downloaded from) only opens in a separate dialog, although
the caller may read it. And History and Places are two narrow tabs for one
subject.

**55.A Selecting a node**

- [x] Every node the caller may open is selectable, whether this file was on
  it or not (`viewNode`). Preview and viewer show it read-only (`DocView`
  with `contentBase`); the viewer takes it from the URL (`?n=ref`).
  `ChangeViewDialog` is gone.
- [x] A node the caller may not open stays unselectable, with "Ask for it".
- [x] Pill and note say when the content is a version of another file.

**55.B One overlay: "History and places"**

- [x] A wide overlay ("History and places…" in the History tab; `Modal`
  `full`). Left: the tree with names, actions and the events of places as
  rows at the node the file was on then (`placeEvents`). Right: the selected
  content with every name it was given (`nodes[].names`), the files on it,
  and the places of the document with rename.
- [x] The details panel keeps a small tree (select only); the Places tab is
  gone.
- [x] UI smoke adapted, layout test, `docs/history.md`,
  `docs/files-history-places.md`.
- [ ] Not built: a key that opens the overlay; the overlay in the viewer's
  drawer works the same way but was not looked at separately.
- [ ] Test run by the owner.

**Decided (owner, 2026-11-13):** the details panel keeps a small tree (select
only); events of places are rows inside the tree, at the node the file was on
then.

### Phase 56 — Idle worker stays idle

- [x] 56.1 A job notification woke the worker's loops, and each woken loop woke the next again: idle loops passed the wake-up around without end, about 8,400 empty job claims a second. Each loop now has its own wake-up, filled once per notification (`wakeAll`).
- [ ] 56.2 Tests, on the owner's command

### Phase 57 — Versioning gaps, security fixes, document processing guide (branch fix/versioning-gaps)

**Goal:** close the most critical gaps in how files are versioned without breaking the office suites (no lost work, no save that fails for the user), fix the bugs found on the way, and write an exact, readable user guide on how documents are processed, deduplicated and kept from people without rights. Options for the larger design questions are worked out and tested against the real implementation (a lab stack with ONLYOFFICE), not implemented without the owner.

**Fixes (bugs)**

- [x] 57.1 WARNING: a space import accepted content not contained in the file if it existed on the server, so anyone allowed to import could claim content by hash (the history tree shows hashes). User imports now refuse it; only server backups may refer to stored content.
- [x] 57.2 WARNING: imports took over plugin steps, text and variants from the file, so a crafted file could mark content as already scanned or set its search text. User imports now let this server's plugins process everything again.
- [x] 57.3 WARNING: imports credited versions and renames to local users with the same user name. The importer is the author now.
- [x] 57.4 WARNING: an author who lost access could still grant a request for their version. Deciding a request now checks that the author can still see the document.
- [x] 57.5 Copying a held or blocked file to another space made it readable there. Copy checks the content can be read.
- [x] 57.6 A file written over a file protocol within two minutes after a delete revived the deleted document for anyone. Only the user who deleted it revives it now.
- [x] 57.7 Office: a session whose end is refused (write policy tightened, trash) stopped the ending of all other sessions; the work is kept and the others end.
- [x] 57.8 Restore of an old version uses the document's rights and refuses trashed documents.
- [x] 57.9 Drop links need add, not write, so they keep working in append-only spaces; ZIP import needs add only.
- [x] 57.10 Docs: the user guide claimed other files' spaces are never shown; stale import comment.

**Options for the owner (tested in the lab, not implemented)**

- [x] 57.11 Also fixed: WebDAV and S3 honour If-Match and If-None-Match (412); a single-file grant gives no access to a trashed document; office work kept while a space is read-only or the file is in the trash becomes a version at once when that ends.

**Measured in the lab (real ONLYOFFICE 10, driven by a browser)**

- ONLYOFFICE saves only when the editor closes (no save within 90 s of typing). A write by another channel during the session is stored; closing then stores the office content, built on the older version, on top. Nobody is told.
- Any refused save makes ONLYOFFICE give up: it files the document in its own "forgotten" storage, which only its administrator can reach. So a design must never refuse an office save. Before the fix this happened when a space became read-only during a session; now the work is kept and applied later.
- ONLYOFFICE restarts its document service once, about five minutes after its container starts; a session open at that moment is lost. Not caused by tildoc; worth a note in the office setup guide.

**Options for the owner (not implemented)**

1. Another writer during an office session or editor lease:
   - A. Record the base version of every write and of each session; append as today, but the tree shows the real branch and both sides get a notice "changed meanwhile". Office never fails. Needs `document_versions.base_version` and `office_sessions.base_version`. **Recommended.**
   - B. Refuse other writers while a session is open (WebDAV 423, S3 409, SFTP error, web upload refused). Office safe; other programs fail to save, sync tools stop.
   - C. Divert the other writer's save into a conflict copy beside the file ("report (conflict, Ben, 2026-12-19).docx"), as Dropbox does. Nothing fails, nothing is lost, users resolve by hand; changes the rule that a write to a path continues its document.
   - D. Divert the office result into a conflict copy when the file changed meanwhile. Office never fails; the other writer keeps the file.
2. WebDAV locks: today accepted but never enforced (in memory, per process).
   - A. Enforce them, stored in the database, on PUT, MOVE, COPY and DELETE, and show an office session as a lock. **Recommended** together with 1A, because Microsoft Office over WebDAV relies on locks.
   - B. Stop offering locks. Some clients then refuse to open files for editing.
3. LOCK on a new path creates an empty first version: create the file only with the following PUT (RFC 4918 lock-null resource). Needs checking with real clients (Finder, Windows, Office).
4. Save pattern "rename original to x~, write x, delete x~" (vim, some editors): recognize it like the other patterns, or leave it as a known gap.
5. Share links outlive their creator's right to share (they check only view and download). Recommended: also require the sharing right.

**Guide**

- [x] 57.12 `docs/document-processing.md`: life of a file, duplicates, continuation, who sees what, working at the same time.
- [x] 57.13 Tests for every fix; the suites pass in CI on the pull request. CI repaired on the way: the runner lacked pdftotext (failing on main since at least Phase 55.B), and the browser test filled a form before its page had loaded.

## Open Topics

Collected 2026-11-08; each becomes a phase or step when picked up.

**Planned, not started**

- [ ] **Signature verification, a separate phase on its own** (not part of the
  PDF information panel): show for each signature whether it is valid and whether
  its signer is trusted. Separate states, never one green tick: changed after
  signing, valid but signer unknown, trusted, could not be checked.
  - Two containers, because one that parses untrusted PDFs and has internet could
    send documents out. *Verifier:* a plugin without internet, results as `facts`.
    *Trust fetcher:* internet, never sees a document, publishes lists to the
    verifier through a read-only volume, and verifies the EU list's signature
    against pinned keys first.
  - Revocation: proofs embedded in long-term signatures work offline; CRLs fetched
    ahead for listed CAs; OCSP optional (it tells the CA who is checking), only to
    addresses from a trusted CA certificate, never a URL from the PDF.
  - Roots: EU Trusted Lists shipped or fetched (the Adobe list is licensed);
    imported roots as a plugin setting or volume, administrator only, audited.
  - Needs from tildoc: a way for a plugin to report "my data changed, run me
    again" (a data version), since verdicts go stale; the UI shows when a signature
    was last checked. Without the fetcher the verifier still works and shows "could
    not be checked". Licence of the PDF signature library to check.
- [ ] **Idea: signature server (signing PDFs):** sign a document from tildoc, the
  result is a new Version. To settle in the design: where the private key lives
  (separate container or HSM via PKCS#11, never in the server process or database);
  whose key (per user, team or instance) and which permission may use it, audited;
  which eIDAS level (simple or advanced is possible ourselves, qualified needs a
  qualified trust service provider); trusted timestamps (RFC 3161); signing is a
  user's explicit action, while plugins run automatically per blob, so this does
  not fit the plugin model as it is.
- [ ] **Idea: passwords of password-protected originals** (insurances, for
  example, protect their PDFs): store the password as metadata of the file, so
  the viewer can open it, and text extraction, OCR and an image-split variant
  become possible at all. To settle in the design: encrypted at rest with the
  master key, never searchable, and how exports and backups treat it; who may
  read or set it; attached to Document or Version rather than Blob (blobs are
  shared across spaces); how it reaches a plugin for one job, since plugins hold
  no credential today; plain variants expose the content to anyone with `view`;
  detecting protected files and asking for the password in an overlay.
- [ ] **Reducing damage after a leak** (later): intrusion detection, irregular
  behaviour of keys and accounts. Permissions describe what someone may do; they
  are not the protection against a leaked key.
- [ ] **Client certificate as a login** (possible later use, after the gate of
  Phase 33): nginx passes the verification result and subject in headers it
  always sets itself; tildoc adds a login type matching `identities` by issuer
  and subject; a first login is `pending` until approved. The headers may be
  trusted only from `TrustedProxies`, and port 8080 must never be exposed.
- [ ] **Phase 14 — `age` encryption** of exports and backups (plan above).
  Open questions: backups without recipients (warn vs. refuse), exports
  encrypted to a public key stored in the user's profile, post-quantum
  recipients (`age1pq…`).

**Scaling**

- [ ] Server-side paging and sorting for folder listings (today the API
  returns all rows; the UI only renders the visible window).
- [ ] Bundle and backup manifests are built in memory; stream them for very
  large installations.
- [ ] Search and collection pages: paging works, but the result pages are
  not live-updated (snapshot on load).

**Live updates**

- [ ] Collection membership changed by someone else (team collections,
  `collection_items`) is not pushed; needs a trigger + event type.
- [ ] Sidebar collection counts and the spaces list do not follow events
  (new shares, renamed spaces appear after a reload).
- [ ] Revoked access: a subscriber may receive ids of the space for up to
  30 s (readable-space cache). Option: invalidate on `space_grants` /
  `team_members` changes via an event.
- [ ] Admin backup list still polls (2 s) while a backup runs; move to an
  event like transfers.

**Change graph (after Phase 52)**

- [ ] **Merging change paths** (owner, 2026-11-11; not part of Phase 52). Any
  number of paths can leave one node (three people working from the same
  file); Phase 52 shows them and lets a holder adopt one whole. Merging two
  paths into one Version comes later:
  - A merged Version has two parents, and its content is new, so the second
    parent can't be derived from hashes: it must be stored. Phase 52 already
    stores where an adopted Version was taken from; a merge is the same
    reference on a Version with new content. No git-like object store is
    needed for this: Blobs are the objects, Versions the commits, Documents
    the branches.
  - The common ancestor of two paths is the node where they share a Blob,
    which the graph knows. That is what a three-way merge needs.
  - Scope (owner, 2026-11-11): text files only, merged three-way in the
    editor. Binary formats (office files, PDFs, scans) are not merged; there a
    path is adopted whole.
  - UI idea: a merge window as an overlay like the search (Ctrl+Enter), both
    paths side by side with the result.

**Viewer and search**

- [ ] In-document find skips pages whose server text lacks a term that
  pdf.js would find (different extraction); consider per-page text from
  pdf.js cached server-side, or a fallback scan when nothing is found.
- [ ] Server-assisted find only for the current version; older versions
  scan all pages (needs `GET /documents/{id}/text?version=`).

### CI: the Strix workflow (branch fix/strix-workflow, 2026-11-30)

The Strix AI penetration test as in tpm2-trust/assh and tpm2-trust/kira, the same file
(Strix's official GitHub Actions setup, made explicit), with the plugin submodules checked out.

- [x] `.github/workflows/strix-security-scan.yml`: manual runs (standard by default) always;
      PRs only from a branch ending in `pentest`, scoped to their diff against the base;
      manual runs the whole tree; exit 0/1/2 decide the job; the console uploaded; provider
      refusals (`ModelRefusalError`) counted in the summary and the PR comment.
- [ ] The owner sets the secrets `STRIX_LLM` and `LLM_API_KEY`.
- [ ] PR into `main`, merged with a merge commit (a manual run needs the file on the default
      branch); a manual run.

## Decisions

| # | Topic | Decision |
|---|-------|----------|
| 1 | File types | Accept all; advanced services for supported types |
| 2 | Structure | Folder tree preserved as dropped; remappable; provenance kept |
| 3 | Overwrite | New version |
| 4 | Sharing | Deferred; space-based access only |
| 5 | S3 implementation | Own, Go stdlib |
| 6 | Deduplication | revoked by 48 (was: known file in space → new link only). Bytes are still stored once per server |
| 7 | Desktop protocols | WebDAV **and** SFTP |
| 8 | Libraries | `golang.org/x/*`, `pkg/sftp`, `pgx/v5` |
| 9 | TLS | nginx in front of HTTP adapters |
| 10 | Duplicate in same space | revoked by 48 (was: one document, multiple links) |
| 11 | Delete link | Only that link; document to trash with last link; all links visible |
| 12 | Terminology | Space, Team, Folder, Document, Link (Blob internal) |
| 13 | PDF text | poppler `pdftotext` |
| 14 | Queue | Postgres (replaces Redis) |
| 15 | Scope | Phases 0–6 incl. OCR |
| 16 | Repo | git, one commit per phase; tests via Docker; no AWS SDK |
| 17 | Write via multi-linked doc | revoked by 48: the write changes the document for all its links |
| 18 | PDF viewer | pdf.js (`pdfjs-dist`) by default; browser viewer selectable per user |
| 19 | UI font | Atkinson Hyperlegible Next only, self-hosted |
| 20 | Access key secrets | 40 alphanumeric chars (no leading `-` that CLIs parse as a flag) |
| 21 | Namespace | one `entries` table (folders + file placements), one name per folder |
| 22 | Move into space with same content | revoked by 48: the document moves and stays itself |
| 23 | Shared processing state | accepted side channel (dedup reveals prior existence of identical bytes) |
| 24 | Tags | central vocabulary, users create, admins rename/merge/delete; attached to documents |
| 25 | Collections | personal or team-owned, reference documents, never grant access, read-only in WebDAV/SFTP |
| 26 | Export permission | anyone with read access (finer model: Phase 13) |
| 27 | Server backups | full and differential, kept on the server only (no download in the UI) |
| 28 | Restore | whole server only via CLI into an empty instance; users import space bundles and remap them to new or existing spaces |
| 29 | Export encryption (later) | `age` |
| 30 | Trash in exports | excluded from files exports and bundles, included in server backups; bundles carry all versions and derived variants |
| 31 | Ids | UUIDv7 for every entity (jobs and multipart uploads included); exceptions: S3 key ids, session token hashes, blob SHA-256 |
| 32 | OCR preference | server-wide `existing` (default) or `tildoc` for search and the text view; foreign OCR is always kept, tildoc OCR is added. What opens is the latest node of the history (2026-11-09), not the preference |
| 33 | Permissions | capabilities + roles; spaces can be shared with users and teams (`space_grants`) |
| 34 | Live updates | PostgreSQL triggers + LISTEN/NOTIFY, Server-Sent Events filtered per subscriber; polling only as fallback |
| 35 | HTTP caching | JSON `no-store` + ETag revalidated by the in-memory UI cache (no authenticated data in the browser disk cache) |
| 36 | History | one graph of versions and variants, oldest first; restores stored (`restored_from`), continuations derived from content hashes |
| 37 | Text editor | CodeMirror 6 (lazy); one UI editor per document via a 15 s lease (SSE); other channels not blocked, last save wins; review with diff before every save |
| 38 | Office documents | Collabora Online via WOPI on its own origin; only the end of an editing session creates a version, saves during it go to a working copy |
| 39 | Office servers | Collabora or ONLYOFFICE, chosen per deployment; one interface (WOPI), ONLYOFFICE's Docs API not used |
| 40 | Permissions | Permissions fixed in the schema; roles and grants (user or team × role + extras, on a space, file or the instance) are data; only additive; per space, not per folder; Teams kept as the groups |
| 41 | Sharing | people, sign-in link, public link for spaces and files, drop link for spaces; each its own permission; public links off until enabled; a link never exceeds its creator's current rights |
| 42 | Space settings | off by default; applied in `space_permissions()`; one "no OCR" setting also stops the image-only step |
| 43 | Export compatibility | development: only the current format; from productivation (to be defined) importing older exports is mandatory |
| 44 | Encryption scope | instance-level only; no per-space keys |
| 45 | Translations | UI first, server messages stay English for now; pull requests on i18next JSON files, compatible with Weblate |
| 46 | REST API | everything is v1 while in development; breaking changes are a step to v2 |
| 47 | Write policy | per space: open, append only, read only (data), frozen (everything); reversible by whoever manages the space, audited |
| 48 | Identity | a Document is created by an act (upload to a new path, new file, copy) and continued only by a write addressed to it (path or id). Content never links, forks or merges Documents; a copy is one Version and names its origin (2026-11-11) |
| 49 | Change graph | Documents sharing a Blob in any Version form one graph; holders see at once that and by whom a copy was changed, never the file name; content only once its author published it to their Space; nothing is applied to another holder's Document (2026-11-11) |

## Open Questions

None for Phase 11 (answers 2026-11-08 recorded as decisions 26–30).

Earlier decisions (Phase 9/10, 2026-11-08):
1. 9.2 single `entries` table: yes.
2. 9.4 trash invariant: constraint trigger.
3. 9.8 move into a space with the same content: merge; the moved document's
   history is merged into the existing document (chronologically).
4. 9.9 shared processing state: accepted (documented risk).
5. Tags: users may create tags; admins rename, merge and delete.
6. Collections: personal and team-owned.
7. Collections appear read-only in WebDAV/SFTP under `/@collections/`.
