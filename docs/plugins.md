# Processing plugins

A plugin does work on files: text extraction, OCR, classification, virus scanning. tildoc knows nothing about what a plugin does. Text extraction and OCR are plugins too: separate programs in the git submodules `plugins/tildoc-text` and `plugins/tildoc-ocr`, each in its own container and enabled by default in the compose setup.

## Install and enable

Only the server administrator can install a plugin, by placing a manifest on the server: a JSON file in `deploy/plugins/` (`TILDOC_PLUGIN_DIR` in the containers), then restarting. Nothing can be installed from the UI or the API. A broken manifest stops the start.

```json
{
  "name": "scanner",
  "version": "1.0",
  "priority": 10,
  "access": "hold",
  "changes": ["access"],
  "mime": [],
  "concurrency": 4,
  "url": "http://scanner:8000",
  "needs_text": false,
  "default_enabled": false,
  "labels": { "en-us": { "name": "Scanner", "fact.result": "Result" } }
}
```

| Field | Meaning |
|---|---|
| `priority` | Lower runs first, one after the other per file. Suggested: scanners 10, `tildoc-ocr` 100, classification 200 |
| `access` | `open`: the file stays readable while the plugin works. `hold`: unreadable until it is done |
| `changes` | What its results may touch: `access`, `tags`, `text`, `facts`, `variant`, `version` |
| `mime` | Type prefixes it applies to; empty means everything |
| `url` / `url_env` | Where the plugin takes jobs, or the environment variable holding it |
| `needs_text` | Jobs carry the extracted text of the file |
| `process_variants` | Variants other plugins make are work for this one too, as their own jobs (`variant_of` says of which file) |
| `default_enabled` | Enabled when first seen; an admin decides afterwards |
| `labels` | Display names by locale: `name`, `opt_out`, `opt_out_help`, `variant.<kind>`, `setting.<key>`, `setting.<key>.<option>`, and any label used in facts |

A new plugin starts disabled. Admins (permission `plugins.manage`) enable it on the Administration page, change its priority, and decide whether spaces may opt out. If they may not, the switch in the space settings is read-only.

## How work reaches a plugin

tildoc starts every exchange, and a plugin holds no credential. The worker sends the whole package to `POST <url>/jobs` as multipart: `job` (JSON), `text` if the plugin needs it, and `file`. The plugin answers `202`, or `503` when it is full, which tildoc retries. At most `concurrency` jobs are out at once. tildoc asks `GET <url>/settings` for what the plugin offers.

```json
{"id": "...", "plugin": "scanner", "sha256": "...", "mime": "application/pdf", "size": 1234,
 "force": false, "variant_of": "", "settings": {"languages": ["eng"]}, "reply_token": "..."}
```

To answer, the plugin calls these on tildoc with `Authorization: Bearer <reply_token>`:

```
PUT  /api/v1/plugin/jobs/{id}/variants/{kind}  a derived file (input, engine, description, provides_text, meta)
PUT  /api/v1/plugin/jobs/{id}/version          output as a new document version
POST /api/v1/plugin/jobs/{id}/complete         results
POST /api/v1/plugin/jobs/{id}/fail             {"error": "...", "retry": true}
```

The token is valid for this one job only, and ends with `complete`, `fail` or the job's lease. There is no route to fetch files or other jobs.

Results:

```json
{"status": "done", "access": "blocked", "reason": "Found: EICAR",
 "tags": {"add": ["Invoice"], "remove": []}, "text": "...",
 "facts": [{"label": "fact.result", "value": "clean"}], "result": {"any": "data"}}
```

`status` is `done`, `partial` or `unsupported`. A variant marked `provides_text` stands for the file in search once its text exists. Only what the manifest declares is accepted. A job is not offered where no space takes the plugin's results (opted out or frozen). A job not finished within 15 minutes is handed over again, up to five attempts. Results follow each space's rules: a frozen space gets no new tags, an append-only space no new version.

## Containers

The shipped plugins run with no database credentials, no master key and no standing credential. Each has its own network without internet, shared only with tildoc's server and worker, so no other container can send it jobs. They have no Linux capabilities, a read-only root filesystem, and memory and process limits. nginx does not forward `/api/v1/plugin/`, so they talk to the server directly. A plugin on another host needs its own protection for incoming jobs, such as mutual TLS, and its own allowed path back to tildoc over TLS.

## Readable or not

While a plugin holds a file, content and text are refused and search doesn't look inside it. Name, size and status stay visible. Only spaces the plugin applies to are affected.

- REST and WebDAV answer 423, S3 answers 503 `SlowDown`, SFTP refuses. Blocked files answer 403.
- A holding plugin that fails keeps the file held and nothing else runs on it. Whoever manages the space can release it, which is logged.
- Disabling a plugin ends what it held or blocked.
- Enabling a plugin processes existing files but leaves them readable. Only new content is held.
