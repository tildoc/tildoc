-- tildoc schema. Development mode: this file is the whole schema; breaking
-- changes are folded in here until the first release.
--
-- Invariants live in the database: names, closed value sets, space
-- membership of every entry (composite foreign keys), one name per folder,
-- the document head (current version) and the trash state.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- valid_name: a file, folder or collection name (NFC, no '/', no control
-- characters, not "." or "..", at most 255 bytes).
CREATE FUNCTION valid_name(n text) RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT n <> '' AND n IS NFC NORMALIZED AND n NOT IN ('.', '..') AND strpos(n, '/') = 0
       AND octet_length(n) <= 255 AND n !~ '[\x01-\x1f\x7f-\u009f]'
$$;

-- ---------------------------------------------------------------- instance
-- Exactly one row: the identity and server-wide settings of this instance.
CREATE TABLE instance_settings (
    singleton      boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    instance_id    uuid NOT NULL DEFAULT uuidv7(),
    backup_keep    integer NOT NULL DEFAULT 3 CHECK (backup_keep BETWEEN 1 AND 100),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    public_links   boolean NOT NULL DEFAULT false
);
INSERT INTO instance_settings DEFAULT VALUES;

-- ---------------------------------------------------------------- identity
CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    username      text NOT NULL UNIQUE CHECK (username ~ '^[a-z0-9][a-z0-9._-]{1,31}$'),
    display_name  text NOT NULL DEFAULT '',
    status        text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'pending', 'disabled')), -- pending: first login with a provider, waits for approval
    pdf_viewer    text NOT NULL DEFAULT 'pdfjs' CHECK (pdf_viewer IN ('pdfjs', 'native')),
    locale        text NOT NULL DEFAULT '' CHECK (locale ~ '^([a-z]{2,3}(-[a-z0-9]{2,8})*)?$'), -- UI language; empty: the browser's
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- how a user logs in: one row per provider (local password, later OIDC).
-- Accounts are matched by (provider, subject), never by e-mail address.
CREATE TABLE identities (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id       uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    provider      text NOT NULL CHECK (provider ~ '^[a-z0-9-]{1,40}$'),
    issuer        text NOT NULL CHECK (issuer <> ''), -- subjects are unique only per issuer
    subject       text NOT NULL CHECK (subject <> ''),
    password_hash text,
    email         text NOT NULL DEFAULT '', -- as the provider reports it: shown, never used to match accounts
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz,
    UNIQUE (issuer, subject),
    CHECK ((provider = 'local') = (password_hash IS NOT NULL))
);
CREATE INDEX identities_user ON identities(user_id);

CREATE TABLE sessions (
    token_hash   bytea PRIMARY KEY CHECK (length(token_hash) = 32),
    user_id      uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    identity_id  uuid REFERENCES identities ON DELETE CASCADE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE teams (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    name       text NOT NULL UNIQUE CHECK (btrim(name) = name AND name <> ''),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE team_members (
    team_id    uuid NOT NULL REFERENCES teams ON DELETE CASCADE,
    user_id    uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    is_manager boolean NOT NULL DEFAULT false,
    source_provider text, -- set: maintained by that login provider's group sync
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, user_id)
);
-- provider groups mapped to teams (filled once a provider supports it)
CREATE TABLE team_links (
    team_id        uuid NOT NULL REFERENCES teams ON DELETE CASCADE,
    provider       text NOT NULL,
    external_group text NOT NULL CHECK (external_group <> ''),
    PRIMARY KEY (provider, external_group)
);
CREATE INDEX team_members_user ON team_members(user_id);

CREATE TABLE spaces (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    slug          text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$' AND strpos(slug, '--') = 0
                                              AND slug NOT IN ('api', 'dav')),
    name          text NOT NULL CHECK (btrim(name) = name AND name <> ''),
    owner_user_id uuid REFERENCES users ON DELETE RESTRICT,
    owner_team_id uuid REFERENCES teams ON DELETE CASCADE,
    -- settings of the space, all off by default: enabling one adds a way of
    -- sharing or limits writing (write_policy)
    allow_login_links  boolean NOT NULL DEFAULT false,
    allow_public_links boolean NOT NULL DEFAULT false,
    allow_drop_links   boolean NOT NULL DEFAULT false,
    allow_file_shares  boolean NOT NULL DEFAULT false,
    allow_drop_in      boolean NOT NULL DEFAULT false,
    -- isolated: changes of its documents are announced to nobody, and it is
    -- shown no changes of others (the change graph ends at this space)
    isolated           boolean NOT NULL DEFAULT false,
    write_policy       text NOT NULL DEFAULT 'open' CHECK (write_policy IN ('open', 'append_only', 'read_only', 'frozen')),
    -- the same for what plugins change (versions, tags): people and plugins
    -- are limited separately
    plugin_write_policy text NOT NULL DEFAULT 'open' CHECK (plugin_write_policy IN ('open', 'append_only', 'read_only', 'frozen')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    CHECK ((owner_user_id IS NULL) <> (owner_team_id IS NULL))
);
CREATE INDEX spaces_owner_user ON spaces(owner_user_id);
CREATE INDEX spaces_owner_team ON spaces(owner_team_id);

-- A space can additionally be shared with single users or whole teams.
-- Grants never confer ownership.
-- PERMISSIONS: a fixed catalogue; roles are editable sets of it; grants are
-- the rows of a matrix (subject x permissions) on a space, a document or, with
-- neither, the instance. Everything only adds up, there are no deny entries.
CREATE TABLE permissions (
    name  text PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('space', 'instance'))
);
INSERT INTO permissions(name, scope)
SELECT n, 'space' FROM unnest(ARRAY['view', 'download', 'export', 'write', 'add', 'tag', 'move', 'delete', 'purge', 'manage', 'transfer', 'drop_in',
    'share.people', 'share.links', 'share.drop']) n
UNION ALL
SELECT n, 'instance' FROM unnest(ARRAY['administrator', 'users.manage', 'teams.manage', 'teams.create', 'roles.manage', 'spaces.create',
    'spaces.recover', 'tags.manage', 'backups.manage', 'settings.manage', 'audit.view', 'plugins.manage']) n;

CREATE TABLE roles (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    slug       text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9_-]{1,40}$'),
    name       text NOT NULL UNIQUE CHECK (btrim(name) = name AND name <> ''),
    scope      text NOT NULL CHECK (scope IN ('space', 'instance')),
    built_in   boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE role_permissions (
    role_id    uuid NOT NULL REFERENCES roles ON DELETE CASCADE,
    permission text NOT NULL REFERENCES permissions,
    PRIMARY KEY (role_id, permission)
);
CREATE FUNCTION role_permission_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (SELECT scope FROM roles WHERE id = NEW.role_id) <> (SELECT scope FROM permissions WHERE name = NEW.permission) THEN
        RAISE EXCEPTION 'permission % has another scope than its role', NEW.permission;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER role_permission_scope BEFORE INSERT OR UPDATE ON role_permissions
    FOR EACH ROW EXECUTE FUNCTION role_permission_scope();

INSERT INTO roles(slug, name, scope, built_in) VALUES
    ('restricted_viewer', 'Restricted viewer', 'space', true), ('viewer', 'Viewer', 'space', true),
    ('editor', 'Editor', 'space', true), ('manager', 'Manager', 'space', true),
    ('administrator', 'Administrator', 'instance', true), ('user', 'User', 'instance', true);
INSERT INTO role_permissions(role_id, permission)
SELECT r.id, x.p FROM roles r JOIN (VALUES
    ('restricted_viewer', ARRAY['view']),
    ('viewer', ARRAY['view', 'download', 'export']),
    ('editor', ARRAY['view', 'download', 'export', 'write', 'add', 'tag', 'drop_in']),
    ('manager', ARRAY['view', 'download', 'export', 'write', 'add', 'tag', 'drop_in', 'move', 'delete', 'purge', 'manage',
        'share.people', 'share.links', 'share.drop']),
    ('user', ARRAY['spaces.create', 'teams.create'])
) AS v(slug, ps) ON v.slug = r.slug CROSS JOIN LATERAL unnest(v.ps) AS x(p);
INSERT INTO role_permissions(role_id, permission)
SELECT r.id, p.name FROM roles r JOIN permissions p ON p.scope = 'instance' WHERE r.slug = 'administrator';

CREATE TABLE grants (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id    uuid REFERENCES spaces ON DELETE CASCADE,
    document_id uuid,
    user_id     uuid REFERENCES users ON DELETE CASCADE,
    team_id     uuid REFERENCES teams ON DELETE CASCADE,
    role_id     uuid REFERENCES roles ON DELETE RESTRICT,
    created_by  uuid REFERENCES users ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    CHECK (num_nonnulls(user_id, team_id) = 1),
    CHECK (num_nonnulls(space_id, document_id) <= 1)
);
CREATE UNIQUE INDEX grants_space_user ON grants(space_id, user_id) WHERE space_id IS NOT NULL AND user_id IS NOT NULL;
CREATE UNIQUE INDEX grants_space_team ON grants(space_id, team_id) WHERE space_id IS NOT NULL AND team_id IS NOT NULL;
CREATE UNIQUE INDEX grants_doc_user ON grants(document_id, user_id) WHERE document_id IS NOT NULL AND user_id IS NOT NULL;
CREATE UNIQUE INDEX grants_doc_team ON grants(document_id, team_id) WHERE document_id IS NOT NULL AND team_id IS NOT NULL;
CREATE UNIQUE INDEX grants_instance_user ON grants(user_id) WHERE space_id IS NULL AND document_id IS NULL AND user_id IS NOT NULL;
CREATE UNIQUE INDEX grants_instance_team ON grants(team_id) WHERE space_id IS NULL AND document_id IS NULL AND team_id IS NOT NULL;
CREATE INDEX grants_user ON grants(user_id);
CREATE INDEX grants_team ON grants(team_id);

CREATE TABLE grant_permissions (
    grant_id   uuid NOT NULL REFERENCES grants ON DELETE CASCADE,
    permission text NOT NULL REFERENCES permissions,
    PRIMARY KEY (grant_id, permission)
);

-- a grant's role and extras must fit what it applies to
CREATE FUNCTION grant_scope_check() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    want text;
    got  text;
BEGIN
    IF TG_TABLE_NAME = 'grants' THEN
        want := CASE WHEN NEW.space_id IS NULL AND NEW.document_id IS NULL THEN 'instance' ELSE 'space' END;
        SELECT scope INTO got FROM roles WHERE id = NEW.role_id;
    ELSE
        SELECT CASE WHEN g.space_id IS NULL AND g.document_id IS NULL THEN 'instance' ELSE 'space' END INTO want
        FROM grants g WHERE g.id = NEW.grant_id;
        SELECT scope INTO got FROM permissions WHERE name = NEW.permission;
    END IF;
    IF got IS NOT NULL AND got <> want THEN
        RAISE EXCEPTION 'a % grant cannot hold a % permission or role', want, got;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER grants_scope BEFORE INSERT OR UPDATE ON grants FOR EACH ROW EXECUTE FUNCTION grant_scope_check();
CREATE TRIGGER grant_permissions_scope BEFORE INSERT OR UPDATE ON grant_permissions FOR EACH ROW EXECUTE FUNCTION grant_scope_check();

-- every permission a grant gives: from its role and individually
CREATE VIEW grant_effective AS
    SELECT g.id, g.space_id, g.document_id, g.user_id, g.team_id, rp.permission
    FROM grants g JOIN role_permissions rp ON rp.role_id = g.role_id
    UNION
    SELECT g.id, g.space_id, g.document_id, g.user_id, g.team_id, gp.permission
    FROM grants g JOIN grant_permissions gp ON gp.grant_id = g.id;

-- the owner has every space permission (a team: its managers); others the
-- sum of their own grants and their teams' grants
CREATE FUNCTION space_permissions_held(sid uuid, uid uuid) RETURNS text[] LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN EXISTS (
        SELECT 1 FROM spaces s WHERE s.id = sid AND (s.owner_user_id = uid OR EXISTS (
            SELECT 1 FROM team_members m WHERE m.team_id = s.owner_team_id AND m.user_id = uid AND m.is_manager)))
    THEN ARRAY(SELECT name FROM permissions WHERE scope = 'space' ORDER BY name)
    ELSE ARRAY(SELECT DISTINCT e.permission FROM grant_effective e WHERE e.space_id = sid AND (
        e.user_id = uid OR e.team_id IN (SELECT team_id FROM team_members WHERE user_id = uid)))
    END
$$;

-- what a write policy leaves of a permission: the one place for this rule
CREATE FUNCTION write_policy_allows(policy text, perm text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN perm IN ('write', 'move', 'delete', 'purge') THEN policy = 'open'
                WHEN perm IN ('add', 'drop_in') THEN policy IN ('open', 'append_only')
                WHEN perm = 'tag' THEN policy <> 'frozen'
                ELSE true END
$$;

-- what can be done now: the space's settings take away what they switch off
CREATE FUNCTION space_settings_allow(s spaces, held text[]) RETURNS text[] LANGUAGE sql STABLE AS $$
    SELECT ARRAY(SELECT h FROM unnest(held) h WHERE write_policy_allows(s.write_policy, h) AND NOT (
        (NOT s.allow_drop_in AND h = 'drop_in')
        OR (NOT (s.allow_login_links OR s.allow_public_links) AND h = 'share.links')
        OR (NOT s.allow_drop_links AND h = 'share.drop')))
$$;

CREATE FUNCTION space_permissions(sid uuid, uid uuid) RETURNS text[] LANGUAGE sql STABLE AS $$
    SELECT space_settings_allow(s, space_permissions_held(sid, uid)) FROM spaces s WHERE s.id = sid
$$;

-- the spaces a user has any rights on: what listings start from, so that their
-- cost doesn't grow with the number of spaces on the server
CREATE FUNCTION spaces_of(uid uuid) RETURNS SETOF uuid LANGUAGE sql STABLE AS $$
    SELECT id FROM spaces WHERE owner_user_id = uid
    UNION
    SELECT s.id FROM spaces s JOIN team_members m ON m.team_id = s.owner_team_id WHERE m.user_id = uid AND m.is_manager
    UNION
    SELECT space_id FROM grants WHERE space_id IS NOT NULL
        AND (user_id = uid OR team_id IN (SELECT team_id FROM team_members WHERE user_id = uid))
$$;

CREATE FUNCTION instance_permissions(uid uuid) RETURNS text[] LANGUAGE sql STABLE AS $$
    SELECT ARRAY(SELECT DISTINCT e.permission FROM grant_effective e WHERE e.space_id IS NULL AND e.document_id IS NULL AND (
        e.user_id = uid OR e.team_id IN (SELECT team_id FROM team_members WHERE user_id = uid)))
$$;

CREATE FUNCTION is_administrator(uid uuid) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM grant_effective e
        WHERE e.user_id = uid AND e.space_id IS NULL AND e.document_id IS NULL AND e.permission = 'administrator')
$$;

CREATE TABLE access_keys (
    id           text PRIMARY KEY CHECK (id ~ '^DK[A-Z2-7]{18}$'),
    user_id      uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    secret_enc   bytea NOT NULL,
    label        text NOT NULL DEFAULT '',
    space_id     uuid REFERENCES spaces ON DELETE CASCADE,
    read_only    boolean NOT NULL DEFAULT false,
    expires_at   timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX access_keys_user ON access_keys(user_id);

CREATE TABLE ssh_keys (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id      uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    fingerprint  text NOT NULL UNIQUE,
    public_key   text NOT NULL,
    label        text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE INDEX ssh_keys_user ON ssh_keys(user_id);

-- ---------------------------------------------------------------- content
CREATE TABLE blobs (
    sha256       bytea PRIMARY KEY CHECK (length(sha256) = 32),
    md5          bytea NOT NULL CHECK (length(md5) = 16),
    size         bigint NOT NULL CHECK (size >= 0),
    mime         text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE imports (
    id               uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id          uuid REFERENCES users ON DELETE SET NULL,
    space_id         uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    protocol         text NOT NULL CHECK (protocol IN ('web', 'api', 'webdav', 'sftp', 's3')),
    client_root      text NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT now(),
    last_activity_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX imports_user ON imports(user_id, protocol, space_id, last_activity_at);

-- A document is the identity of a file inside one space. It is created by an
-- act (upload, new file, copy), never found by its content: equal content in
-- two documents shares the blob and nothing else. Its content is the current
-- version; the hash lives only in document_versions.
CREATE TABLE documents (
    id              uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id        uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    current_version integer NOT NULL CHECK (current_version >= 1),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    created_by      uuid REFERENCES users ON DELETE SET NULL,
    -- a copy: the document and the version it was taken from
    copied_from     uuid REFERENCES documents ON DELETE SET NULL,
    copied_version  integer, -- NULL with copied_from set: that version was purged
    deleted_at      timestamptz, -- in the trash since (exactly when no live link exists)
    UNIQUE (id, space_id)
);
CREATE INDEX documents_space ON documents(space_id);
CREATE INDEX documents_deleted ON documents(deleted_at) WHERE deleted_at IS NOT NULL;
-- finds the copies of a document: a rename by copy + delete asks on every delete
CREATE INDEX documents_copied_from ON documents(copied_from) WHERE copied_from IS NOT NULL;

CREATE TABLE document_versions (
    document_id uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    version     integer NOT NULL CHECK (version >= 1),
    sha256      bytea NOT NULL REFERENCES blobs,
    created_at  timestamptz NOT NULL DEFAULT now(),
    created_by  uuid REFERENCES users ON DELETE SET NULL,
    source      text NOT NULL CHECK (source IN ('web', 'api', 'webdav', 'sftp', 's3', 'rename', 'copy', 'restore', 'editor', 'office', 'plugin', 'drop', 'adopt')),
    meta        jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(meta) = 'object'),
    -- what its people call this version ("sent to the client"); NULL: its number
    name        text CHECK (name <> '' AND length(name) <= 120),
    -- when it got that name: in the tree the newest name of a content counts
    named_at    timestamptz,
    CHECK ((name IS NULL) = (named_at IS NULL)),
    -- a restore re-adds the content of an earlier version of the same document
    restored_from integer CHECK (restored_from < version),
    PRIMARY KEY (document_id, version),
    FOREIGN KEY (document_id, restored_from) REFERENCES document_versions (document_id, version)
        ON DELETE SET NULL (restored_from) DEFERRABLE INITIALLY DEFERRED,
    CHECK (restored_from IS NULL OR source = 'restore'), -- NULL with source restore: that version was purged
    -- an adopted change: the version of another document whose content was
    -- taken over. Stored, not derived: several documents can hold that content,
    -- and a later merge has new content with this second parent.
    taken_from_document uuid,
    taken_from_version  integer,
    FOREIGN KEY (taken_from_document, taken_from_version) REFERENCES document_versions (document_id, version)
        ON DELETE SET NULL,
    CHECK ((taken_from_document IS NULL) = (taken_from_version IS NULL)),
    CHECK (taken_from_document IS NULL OR source = 'adopt' AND taken_from_document <> document_id) -- NULL with source adopt: it was purged
);
CREATE INDEX document_versions_taken ON document_versions(taken_from_document, taken_from_version) WHERE taken_from_document IS NOT NULL;
CREATE INDEX document_versions_sha ON document_versions(sha256);

ALTER TABLE documents ADD FOREIGN KEY (id, current_version)
    REFERENCES document_versions (document_id, version) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE documents ADD FOREIGN KEY (copied_from, copied_version)
    REFERENCES document_versions (document_id, version) ON DELETE SET NULL (copied_version);

-- document_heads: documents with the content of their current version.
CREATE VIEW document_heads AS
    SELECT d.id, d.space_id, d.current_version, d.created_at, d.updated_at, d.created_by, d.copied_from, d.copied_version, d.deleted_at,
           v.sha256, v.meta
    FROM documents d JOIN document_versions v ON v.document_id = d.id AND v.version = d.current_version;

-- ---------------------------------------------------------------- namespace
-- entries is the namespace of a space: folders and links (a document's
-- placement under a name in a folder). One name per folder, parents are
-- folders of the same space, links point to documents of the same space.
-- A trashed link keeps its parent while the folder exists (needed to revive
-- protocol "delete + recreate" saves) and its former path in deleted_path.
CREATE TABLE entries (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id      uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    kind          text NOT NULL CHECK (kind IN ('folder', 'link')),
    parent_id     uuid,
    parent_kind   text NOT NULL DEFAULT 'folder' CHECK (parent_kind = 'folder'), -- makes the FK below accept folders only
    name          text NOT NULL,
    document_id   uuid,
    import_id     uuid REFERENCES imports ON DELETE SET NULL,
    original_path text,
    deleted_at    timestamptz,
    deleted_path  text,
    created_at    timestamptz NOT NULL DEFAULT now(),
    created_by    uuid REFERENCES users ON DELETE SET NULL,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, space_id, kind),
    FOREIGN KEY (parent_id, space_id, parent_kind) REFERENCES entries (id, space_id, kind)
        ON DELETE SET NULL (parent_id) DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (document_id, space_id) REFERENCES documents (id, space_id)
        ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    CHECK (kind = 'folder' AND document_id IS NULL AND import_id IS NULL AND original_path IS NULL
               AND deleted_at IS NULL AND deleted_path IS NULL
        OR kind = 'link' AND document_id IS NOT NULL AND original_path IS NOT NULL),
    -- the root folder is the only entry without a name; folders have a parent
    -- unless they are the root; live links always have a parent
    CHECK (name = '' AND kind = 'folder' AND parent_id IS NULL OR valid_name(name) AND (parent_id IS NOT NULL OR deleted_at IS NOT NULL)),
    CHECK ((deleted_at IS NULL) = (deleted_path IS NULL))
);
CREATE UNIQUE INDEX entries_name ON entries(parent_id, name) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX entries_root ON entries(space_id) WHERE parent_id IS NULL AND kind = 'folder';
CREATE INDEX entries_document ON entries(document_id) WHERE kind = 'link';
CREATE INDEX entries_import ON entries(import_id) WHERE import_id IS NOT NULL;
CREATE INDEX entries_trashed ON entries(parent_id, name, deleted_at) WHERE deleted_at IS NOT NULL;
CREATE INDEX entries_name_trgm ON entries USING gin (name gin_trgm_ops) WHERE kind = 'link';
-- search: words in file names, the expression must match searchSQL
CREATE INDEX entries_name_tsv ON entries USING gin (to_tsvector('simple', regexp_replace(name, '[._-]+', ' ', 'g'))) WHERE kind = 'link';

-- What happened to the places of a document: its names are part of its
-- history like its versions. Written by the trigger below in the transaction
-- that makes the change, append-only. A path is the folder path with the name.
-- A folder renamed or moved is a move of every file below it.
CREATE TABLE entry_events (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    document_id uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    kind        text NOT NULL CHECK (kind IN ('placed', 'renamed', 'moved', 'trashed', 'restored', 'removed')),
    old_path    text,
    new_path    text,
    at          timestamptz NOT NULL DEFAULT now(),
    actor_id    uuid REFERENCES users ON DELETE SET NULL, -- NULL: unknown, the system, or that user is gone
    CHECK ((kind IN ('placed', 'restored')) = (old_path IS NULL)),
    CHECK ((kind IN ('trashed', 'removed')) = (new_path IS NULL))
);
CREATE INDEX entry_events_document ON entry_events(document_id, at);

-- The actor comes from the transaction (core sets tildoc.actor); a restore of
-- a backup brings its own events (tildoc.restoring).
CREATE FUNCTION entries_history() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    actor uuid := nullif(current_setting('tildoc.actor', true), '')::uuid;
    old_path text;
    new_path text;
BEGIN
    IF current_setting('tildoc.restoring', true) = 'on' THEN
        RETURN NULL;
    END IF;
    IF TG_OP = 'INSERT' THEN
        INSERT INTO entry_events(document_id, kind, new_path, actor_id)
        VALUES (NEW.document_id, 'placed', folder_path(NEW.parent_id) || '/' || NEW.name, coalesce(actor, NEW.created_by));
        RETURN NULL;
    END IF;
    old_path := coalesce(OLD.deleted_path, folder_path(OLD.parent_id) || '/' || OLD.name);
    new_path := folder_path(NEW.parent_id) || '/' || NEW.name;
    IF NEW.document_id <> OLD.document_id THEN -- the place shows another document now
        IF EXISTS (SELECT 1 FROM documents WHERE id = OLD.document_id) THEN
            INSERT INTO entry_events(document_id, kind, old_path, actor_id) VALUES (OLD.document_id, 'removed', old_path, actor);
        END IF;
        INSERT INTO entry_events(document_id, kind, new_path, actor_id) VALUES (NEW.document_id, 'placed', new_path, actor);
    ELSIF OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL THEN
        INSERT INTO entry_events(document_id, kind, old_path, actor_id) VALUES (NEW.document_id, 'trashed', NEW.deleted_path, actor);
    ELSIF OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL THEN
        INSERT INTO entry_events(document_id, kind, new_path, actor_id) VALUES (NEW.document_id, 'restored', new_path, actor);
    ELSIF NEW.deleted_at IS NULL AND NEW.parent_id IS DISTINCT FROM OLD.parent_id THEN
        INSERT INTO entry_events(document_id, kind, old_path, new_path, actor_id) VALUES (NEW.document_id, 'moved', old_path, new_path, actor);
    ELSIF NEW.deleted_at IS NULL AND NEW.name <> OLD.name THEN
        INSERT INTO entry_events(document_id, kind, old_path, new_path, actor_id) VALUES (NEW.document_id, 'renamed', old_path, new_path, actor);
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER entries_history AFTER INSERT OR UPDATE OF parent_id, name, document_id, deleted_at ON entries
    FOR EACH ROW WHEN (NEW.kind = 'link') EXECUTE FUNCTION entries_history();

-- a folder renamed or moved inside its space: every live file below it moved
-- (a move into itself is refused at commit by entries_no_cycle: until then
-- the walk must end by itself)
CREATE FUNCTION folders_history() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    actor uuid := nullif(current_setting('tildoc.actor', true), '')::uuid;
    old_dir text := folder_path(OLD.parent_id) || '/' || OLD.name;
    new_dir text := folder_path(NEW.id);
BEGIN
    IF current_setting('tildoc.restoring', true) = 'on' OR old_dir = new_dir THEN
        RETURN NULL;
    END IF;
    INSERT INTO entry_events(document_id, kind, old_path, new_path, actor_id)
    WITH RECURSIVE sub(id) AS (
        SELECT NEW.id
        UNION ALL
        SELECT f.id FROM entries f JOIN sub ON f.parent_id = sub.id AND f.kind = 'folder'
    ) CYCLE id SET is_cycle USING cycle_path
    SELECT l.document_id, 'moved', old_dir || substr(p.path, length(new_dir) + 1), p.path, actor
    FROM entries l JOIN sub ON l.parent_id = sub.id AND NOT sub.is_cycle
    CROSS JOIN LATERAL (SELECT folder_path(l.parent_id) || '/' || l.name AS path) p
    WHERE l.kind = 'link' AND l.deleted_at IS NULL;
    RETURN NULL;
END $$;
CREATE TRIGGER folders_history AFTER UPDATE OF parent_id, name ON entries
    FOR EACH ROW WHEN (NEW.kind = 'folder' AND NEW.parent_id IS NOT NULL AND OLD.parent_id IS NOT NULL
                       AND (NEW.parent_id <> OLD.parent_id OR NEW.name <> OLD.name))
    EXECUTE FUNCTION folders_history();

-- A document is in the trash exactly when none of its links is live.
CREATE FUNCTION check_document_trash() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    ids uuid[] := ARRAY[]::uuid[];
    doc uuid;
BEGIN
    IF TG_TABLE_NAME = 'documents' THEN
        ids := ARRAY[NEW.id];
    ELSE
        IF TG_OP <> 'INSERT' AND OLD.document_id IS NOT NULL THEN ids := ids || OLD.document_id; END IF;
        IF TG_OP <> 'DELETE' AND NEW.document_id IS NOT NULL THEN ids := ids || NEW.document_id; END IF;
    END IF;
    FOREACH doc IN ARRAY ids LOOP
        IF EXISTS (SELECT 1 FROM documents d WHERE d.id = doc AND (d.deleted_at IS NULL) <>
                   EXISTS (SELECT 1 FROM entries e WHERE e.document_id = d.id AND e.deleted_at IS NULL)) THEN
            RAISE EXCEPTION 'document % must be in the trash exactly when it has no live link', doc
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
    END LOOP;
    RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER entries_document_trash AFTER INSERT OR UPDATE OR DELETE ON entries
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_document_trash();
CREATE CONSTRAINT TRIGGER documents_trash AFTER INSERT OR UPDATE OF deleted_at ON documents
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_document_trash();

-- folder_path returns "" for a root folder and "/a/b" otherwise.
CREATE FUNCTION folder_path(fid uuid) RETURNS text LANGUAGE sql STABLE AS $$
    WITH RECURSIVE up(id, parent_id, name, depth) AS (
        SELECT id, parent_id, name, 0 FROM entries WHERE id = fid AND kind = 'folder'
        UNION ALL
        SELECT e.id, e.parent_id, e.name, up.depth + 1 FROM entries e JOIN up ON e.id = up.parent_id
    ) CYCLE id SET is_cycle USING cycle_path
    SELECT coalesce(string_agg('/' || name, '' ORDER BY depth DESC) FILTER (WHERE parent_id IS NOT NULL), '')
    FROM up WHERE NOT is_cycle
$$;

-- two moves at once can each pass the application's check; at commit, one
-- after the other per space, the second sees the first and fails
CREATE FUNCTION entries_no_cycle() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    cur uuid := NEW.parent_id;
    steps integer := 0;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended(NEW.space_id::text, 42));
    WHILE cur IS NOT NULL LOOP
        IF cur = NEW.id OR steps > 100000 THEN
            RAISE EXCEPTION 'folder % would be inside itself', NEW.id USING ERRCODE = 'check_violation';
        END IF;
        SELECT parent_id INTO cur FROM entries WHERE id = cur;
        steps := steps + 1;
    END LOOP;
    RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER entries_no_cycle AFTER INSERT OR UPDATE OF parent_id ON entries
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.kind = 'folder' AND NEW.parent_id IS NOT NULL)
    EXECUTE FUNCTION entries_no_cycle();

-- ---------------------------------------------------------------- tags & collections
-- Tags are one vocabulary per server; they attach to documents.
CREATE TABLE tags (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    name       text NOT NULL CHECK (btrim(name) = name AND name <> '' AND char_length(name) <= 64
                                    AND name IS NFC NORMALIZED AND name !~ '[\x01-\x1f\x7f-\u009f]'),
    color      text NOT NULL DEFAULT '' CHECK (color = '' OR color ~ '^#[0-9a-f]{6}$'),
    created_by uuid REFERENCES users ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tags_name ON tags(lower(name));

CREATE TABLE document_tags (
    document_id uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    tag_id      uuid NOT NULL REFERENCES tags ON DELETE CASCADE,
    added_by    uuid REFERENCES users ON DELETE SET NULL,
    added_at    timestamptz NOT NULL DEFAULT now(),
    source      text NOT NULL DEFAULT 'user', -- 'user' or the plugin
    PRIMARY KEY (document_id, tag_id)
);
CREATE INDEX document_tags_tag ON document_tags(tag_id);

-- A collection groups documents across spaces. It never grants access:
-- viewers only see items in spaces they can read. With tag_id set it also
-- contains every document carrying that tag.
CREATE TABLE collections (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    name          text NOT NULL CHECK (valid_name(name) AND btrim(name) = name),
    owner_user_id uuid REFERENCES users ON DELETE CASCADE,
    owner_team_id uuid REFERENCES teams ON DELETE CASCADE,
    tag_id        uuid REFERENCES tags ON DELETE SET NULL,
    created_by    uuid REFERENCES users ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CHECK ((owner_user_id IS NULL) <> (owner_team_id IS NULL))
);
CREATE UNIQUE INDEX collections_user_name ON collections(owner_user_id, name) WHERE owner_user_id IS NOT NULL;
CREATE UNIQUE INDEX collections_team_name ON collections(owner_team_id, name) WHERE owner_team_id IS NOT NULL;

CREATE TABLE collection_items (
    collection_id uuid NOT NULL REFERENCES collections ON DELETE CASCADE,
    document_id   uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    added_by      uuid REFERENCES users ON DELETE SET NULL,
    added_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (collection_id, document_id)
);
CREATE INDEX collection_items_document ON collection_items(document_id);

-- collection_documents: manual items plus documents carrying the collection's tag.
CREATE FUNCTION collection_documents(cid uuid) RETURNS SETOF uuid LANGUAGE sql STABLE AS $$
    SELECT document_id FROM collection_items WHERE collection_id = cid
    UNION
    SELECT dt.document_id FROM collections c JOIN document_tags dt ON dt.tag_id = c.tag_id WHERE c.id = cid
$$;

-- ---------------------------------------------------------------- derived (per blob)
-- Processing plugins. Installed on the server (built in, or a manifest in the
-- plugin directory); an admin enables them.
CREATE TABLE instance_plugins (
    plugin             text PRIMARY KEY CHECK (plugin ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    installed          boolean NOT NULL DEFAULT false,
    enabled            boolean NOT NULL DEFAULT false,
    priority           integer NOT NULL DEFAULT 100, -- lower runs first
    spaces_may_opt_out boolean NOT NULL DEFAULT true,
    settings           jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(settings) = 'object'),
    setting_defs       jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(setting_defs) = 'array'), -- what the plugin offers
    updated_at         timestamptz NOT NULL DEFAULT now()
);

-- One plugin's work on one content. waiting: not its turn; partial: results
-- usable, the rest could not be done.
CREATE TABLE blob_steps (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    sha256      bytea NOT NULL REFERENCES blobs ON DELETE CASCADE,
    plugin      text NOT NULL CHECK (plugin ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    version     text NOT NULL DEFAULT '',
    status      text NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'pending', 'processing', 'partial', 'done', 'unsupported', 'failed')),
    access      text NOT NULL DEFAULT 'open' CHECK (access IN ('open', 'held', 'blocked')),
    reason      text NOT NULL DEFAULT '',
    result      jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(result) = 'object'),
    error       text NOT NULL DEFAULT '',
    attempts    integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    force       boolean NOT NULL DEFAULT false, -- a rerun: the plugin must not skip it
    reply_token_hash bytea, -- only while the job is out: its one credential
    lease_until timestamptz,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (sha256, plugin)
);
CREATE INDEX blob_steps_ready ON blob_steps(plugin, updated_at) WHERE status IN ('pending', 'processing');
CREATE INDEX blob_steps_restricted ON blob_steps(sha256) WHERE access <> 'open';

-- the state of a file across the enabled plugins
CREATE FUNCTION blob_status(sha bytea) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN bool_or(b.status = 'processing') THEN 'processing'
                WHEN bool_or(b.status IN ('waiting', 'pending')) THEN 'pending'
                WHEN bool_or(b.status = 'failed') THEN 'failed'
                WHEN bool_or(b.status = 'partial') THEN 'partial'
                WHEN bool_or(b.status = 'done') THEN 'done'
                ELSE 'unsupported' END
    FROM blob_steps b JOIN instance_plugins p ON p.plugin = b.plugin AND p.enabled AND p.installed
    WHERE b.sha256 = sha
$$;

CREATE FUNCTION blob_step_error(sha bytea) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT coalesce(max(b.error), '') FROM blob_steps b WHERE b.sha256 = sha AND b.status = 'failed'
$$;

CREATE TABLE blob_texts (
    sha256     bytea PRIMARY KEY REFERENCES blobs ON DELETE CASCADE,
    plugin     text NOT NULL, -- who provided it; a later plugin replaces it
    content    text NOT NULL,
    tsv        tsvector NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX blob_texts_tsv ON blob_texts USING gin(tsv);

-- Variants a plugin derived from a blob. They form a tree through
-- input_sha256 (the blob the tool ran on).
CREATE TABLE blob_derivatives (
    source_sha256  bytea NOT NULL REFERENCES blobs ON DELETE CASCADE,
    kind           text NOT NULL CHECK (kind ~ '^[a-z0-9][a-z0-9_.-]{0,63}$'),
    plugin         text NOT NULL,
    description    text NOT NULL DEFAULT '', -- a label of the plugin
    provides_text  boolean NOT NULL DEFAULT false, -- the search text came from this file
    derived_sha256 bytea NOT NULL REFERENCES blobs,
    input_sha256   bytea NOT NULL REFERENCES blobs,
    engine         text NOT NULL DEFAULT '',
    meta           jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(meta) = 'object'),
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source_sha256, kind),
    CHECK (derived_sha256 <> source_sha256)
);

-- whose text stands for a file in search and the text view: the variant its
-- plugin marked, once that variant's text is there, else the file's own
CREATE FUNCTION search_text_of(sha bytea) RETURNS bytea LANGUAGE sql STABLE AS $$
    SELECT coalesce((SELECT x.derived_sha256 FROM blob_derivatives x
                     JOIN blob_texts t ON t.sha256 = x.derived_sha256
                     WHERE x.source_sha256 = sha AND x.provides_text
                     ORDER BY x.created_at DESC LIMIT 1), sha)
$$;
CREATE INDEX blob_derivatives_derived ON blob_derivatives(derived_sha256);
CREATE INDEX blob_derivatives_input ON blob_derivatives(input_sha256);

-- ---------------------------------------------------------------- jobs
CREATE TABLE jobs (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    kind         text NOT NULL CHECK (kind IN ('purge_trash', 'gc_blobs', 'transfer', 'backup')),
    payload      jsonb NOT NULL DEFAULT '{}',
    dedup_key    text,
    status       text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    attempts     integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 5 CHECK (max_attempts >= 1),
    run_after    timestamptz NOT NULL DEFAULT now(),
    locked_at    timestamptz,
    locked_by    text,
    last_error   text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'running') = (locked_at IS NOT NULL))
);
CREATE UNIQUE INDEX jobs_dedup ON jobs(dedup_key) WHERE status IN ('queued', 'running');
CREATE INDEX jobs_ready ON jobs(run_after) WHERE status = 'queued';
CREATE INDEX jobs_running ON jobs(locked_at) WHERE status = 'running';

CREATE FUNCTION jobs_notify() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('tildoc_jobs', NEW.kind);
    RETURN NULL;
END $$;
CREATE TRIGGER jobs_notify AFTER INSERT ON jobs FOR EACH ROW EXECUTE FUNCTION jobs_notify();

-- ---------------------------------------------------------------- s3 multipart
CREATE TABLE multipart_uploads (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id    uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    space_id   uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    key        text NOT NULL,
    meta       jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(meta) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE multipart_parts (
    upload_id   uuid NOT NULL REFERENCES multipart_uploads ON DELETE CASCADE,
    part_number integer NOT NULL CHECK (part_number BETWEEN 1 AND 10000),
    size        bigint NOT NULL CHECK (size >= 0),
    md5         bytea NOT NULL CHECK (length(md5) = 16),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (upload_id, part_number)
);

-- ---------------------------------------------------------------- transfers & backups
-- An import runs as a job: the uploaded file is staged, then applied.
CREATE TABLE transfers (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    kind        text NOT NULL CHECK (kind IN ('import_bundle', 'import_zip')),
    user_id     uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    status      text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    options     jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(options) = 'object'),
    file        text NOT NULL CHECK (file <> '' AND file !~ '/'), -- name inside the transfer directory
    size        bigint NOT NULL CHECK (size >= 0),
    progress    real NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 1),
    result      jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(result) = 'object'),
    error       text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    CHECK ((status IN ('done', 'failed')) = (finished_at IS NOT NULL))
);
CREATE INDEX transfers_user ON transfers(user_id, created_at);

-- Server backups: full (all blobs) or differential (blobs not in its base).
CREATE TABLE backups (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    mode        text NOT NULL CHECK (mode IN ('full', 'differential')),
    base_id     uuid REFERENCES backups ON DELETE RESTRICT,
    status      text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    file        text NOT NULL DEFAULT '',
    size        bigint NOT NULL DEFAULT 0 CHECK (size >= 0),
    blob_count  integer NOT NULL DEFAULT 0 CHECK (blob_count >= 0),
    error       text NOT NULL DEFAULT '',
    created_by  uuid REFERENCES users ON DELETE SET NULL,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    CHECK ((mode = 'differential') = (base_id IS NOT NULL)),
    CHECK ((status IN ('done', 'failed')) = (finished_at IS NOT NULL))
);

-- the blob set of a full backup (differentials store the difference)
CREATE TABLE backup_blobs (
    backup_id uuid NOT NULL REFERENCES backups ON DELETE CASCADE,
    sha256    bytea NOT NULL CHECK (length(sha256) = 32),
    PRIMARY KEY (backup_id, sha256)
);

-- One web editor per document at a time (internal/core/editing.go). The
-- editing browser tab (client_id) renews the lease by heartbeat; it is free
-- again once expires_at has passed (tab closed, connection lost).
CREATE TABLE edit_leases (
    document_id uuid PRIMARY KEY REFERENCES documents ON DELETE CASCADE,
    user_id     uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    client_id   uuid NOT NULL,
    acquired_at timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    CHECK (expires_at > acquired_at)
);

-- an office editing session (Collabora, WOPI): one per document, shared by
-- its co-editors. Saves replace the working copy; the end of the session
-- turns it into one version.
CREATE TABLE office_sessions (
    document_id    uuid PRIMARY KEY REFERENCES documents ON DELETE CASCADE,
    lock_id        text NOT NULL CHECK (length(lock_id) BETWEEN 1 AND 1024),
    working_sha256 bytea REFERENCES blobs,
    saved_by       uuid REFERENCES users ON DELETE SET NULL,
    saved_at       timestamptz,
    started_at     timestamptz NOT NULL DEFAULT now(),
    expires_at     timestamptz NOT NULL,
    CHECK ((working_sha256 IS NULL) = (saved_at IS NULL))
);
CREATE INDEX office_sessions_expiry ON office_sessions(expires_at);
CREATE INDEX office_sessions_working ON office_sessions(working_sha256) WHERE working_sha256 IS NOT NULL;

-- what Collabora presents for one user and document; ends with the login session
CREATE TABLE wopi_tokens (
    token_hash   bytea PRIMARY KEY CHECK (length(token_hash) = 32),
    document_id  uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    session_hash bytea NOT NULL REFERENCES sessions ON DELETE CASCADE,
    expires_at   timestamptz NOT NULL
);
CREATE INDEX wopi_tokens_expiry ON wopi_tokens(expires_at);

-- Live events for the web UI (internal/core/events.go). Payloads are small
-- JSON objects on channel tildoc_events; PostgreSQL delivers identical
-- payloads of one transaction only once. Receivers filter by permission.
CREATE FUNCTION notify_space(sid uuid, doc uuid, tree boolean) RETURNS void LANGUAGE sql AS $$
    SELECT pg_notify('tildoc_events', json_build_object('t', 'space', 'id', sid, 'doc', doc, 'tree', tree)::text)
$$;

CREATE FUNCTION entries_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP <> 'INSERT' THEN
        PERFORM notify_space(OLD.space_id, OLD.document_id, OLD.kind = 'folder');
    END IF;
    IF TG_OP <> 'DELETE' THEN
        PERFORM notify_space(NEW.space_id, NEW.document_id, NEW.kind = 'folder');
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER entries_event AFTER INSERT OR UPDATE OR DELETE ON entries FOR EACH ROW EXECUTE FUNCTION entries_event();

CREATE FUNCTION documents_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.space_id <> NEW.space_id THEN
        PERFORM notify_space(OLD.space_id, OLD.id, false);
    END IF;
    PERFORM notify_space(NEW.space_id, NEW.id, false);
    RETURN NULL;
END $$;
CREATE TRIGGER documents_event AFTER UPDATE ON documents FOR EACH ROW
    WHEN (OLD.current_version IS DISTINCT FROM NEW.current_version OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at
          OR OLD.space_id IS DISTINCT FROM NEW.space_id)
    EXECUTE FUNCTION documents_event();

-- Content held this widely joins nothing (a template, a logo): in hub spaces
-- or more. Counted by space, so that nobody takes a tree apart by storing
-- copies of their own; the number of versions looked at is bounded (20 times
-- hub: more than that is widely held too).
CREATE FUNCTION widely_held(sha bytea, hub int) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT count(DISTINCT d.space_id) >= hub OR count(*) >= hub * 20
    FROM (SELECT h.document_id FROM document_versions h WHERE h.sha256 = sha LIMIT hub * 20) x
    JOIN documents d ON d.id = x.document_id
$$;

-- The documents joined to one by content, itself included: every live
-- document outside isolated spaces that shares a blob with one of them. Empty
-- and widely held content joins nothing. (plpgsql: its plan is kept by the
-- session; planning the nine joins costs ten times what running them does)
CREATE FUNCTION joined_documents(doc uuid, hub int) RETURNS SETOF uuid LANGUAGE plpgsql STABLE AS $$
BEGIN
    RETURN QUERY
    WITH RECURSIVE j(id) AS (
        SELECT doc
        UNION
        SELECT v2.document_id FROM j
        JOIN documents jd ON jd.id = j.id
        JOIN spaces js ON js.id = jd.space_id AND NOT js.isolated
        JOIN document_versions v1 ON v1.document_id = j.id
        JOIN blobs b ON b.sha256 = v1.sha256 AND b.size > 0
        JOIN document_versions v2 ON v2.sha256 = v1.sha256
        JOIN documents o ON o.id = v2.document_id AND o.deleted_at IS NULL
        JOIN spaces os ON os.id = o.space_id AND NOT os.isolated
        WHERE NOT widely_held(v1.sha256, hub)
    )
    SELECT j.id FROM j;
END $$;

-- a version got a name: the views of its document show it
CREATE FUNCTION versions_named() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM notify_space(d.space_id, d.id, false) FROM documents d WHERE d.id = NEW.document_id;
    -- the name is shown in the tree of every joined document
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'change', 'id', NEW.document_id)::text);
    RETURN NULL;
END $$;
CREATE TRIGGER versions_named AFTER UPDATE OF name ON document_versions FOR EACH ROW
    WHEN (OLD.name IS DISTINCT FROM NEW.name) EXECUTE FUNCTION versions_named();

-- When a user last looked at the tree of a document: what is newer elsewhere
-- is marked in file lists.
CREATE TABLE history_seen (
    user_id     uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    document_id uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    seen_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, document_id)
);
CREATE INDEX history_seen_document ON history_seen(document_id);

-- a version: the holders of the document's content see at once that it is
-- held elsewhere or was changed (the hub finds them)
CREATE FUNCTION versions_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'change', 'id', NEW.document_id)::text);
    RETURN NULL;
END $$;
CREATE TRIGGER versions_event AFTER INSERT ON document_versions FOR EACH ROW
    EXECUTE FUNCTION versions_event();

CREATE FUNCTION document_tags_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    r record;
BEGIN
    SELECT id, space_id INTO r FROM documents WHERE id = CASE WHEN TG_OP = 'DELETE' THEN OLD.document_id ELSE NEW.document_id END;
    IF FOUND THEN
        PERFORM notify_space(r.space_id, r.id, false);
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER document_tags_event AFTER INSERT OR DELETE ON document_tags FOR EACH ROW EXECUTE FUNCTION document_tags_event();

CREATE FUNCTION blob_steps_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'blob', 'sha', encode(NEW.sha256, 'hex'))::text);
    RETURN NULL;
END $$;
CREATE TRIGGER blob_steps_event AFTER INSERT OR UPDATE OF status, access ON blob_steps FOR EACH ROW
    EXECUTE FUNCTION blob_steps_event();

CREATE FUNCTION transfers_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'transfer', 'id', NEW.id, 'user', NEW.user_id,
        'status', NEW.status, 'progress', NEW.progress)::text);
    RETURN NULL;
END $$;
CREATE TRIGGER transfers_event AFTER INSERT OR UPDATE ON transfers FOR EACH ROW EXECUTE FUNCTION transfers_event();

-- lease taken, handed over or released: viewers of the document switch
-- between read-only and editable (heartbeats change only expires_at: silent)
CREATE FUNCTION edit_leases_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    doc uuid := CASE WHEN TG_OP = 'DELETE' THEN OLD.document_id ELSE NEW.document_id END;
    sid uuid;
BEGIN
    SELECT space_id INTO sid FROM documents WHERE id = doc;
    IF FOUND THEN
        PERFORM notify_space(sid, doc, false);
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER edit_leases_event AFTER INSERT OR DELETE OR UPDATE OF client_id, user_id ON edit_leases
    FOR EACH ROW EXECUTE FUNCTION edit_leases_event();

-- session started or ended (refreshes and autosaves are silent)
CREATE TRIGGER office_sessions_event AFTER INSERT OR DELETE ON office_sessions
    FOR EACH ROW EXECUTE FUNCTION edit_leases_event();

ALTER TABLE grants ADD FOREIGN KEY (document_id) REFERENCES documents ON DELETE CASCADE;
CREATE INDEX grants_document ON grants(document_id) WHERE document_id IS NOT NULL;

-- a file grant applies to the document (all its places and versions) and can
-- only give what makes sense for one file
CREATE FUNCTION document_permissions(doc uuid, uid uuid) RETURNS text[] LANGUAGE sql STABLE AS $$
    SELECT ARRAY(
        SELECT unnest(space_permissions(d.space_id, uid)) FROM documents d WHERE d.id = doc
        UNION
        SELECT e.permission FROM grant_effective e
        JOIN documents d ON d.id = e.document_id JOIN spaces s ON s.id = d.space_id
        WHERE e.document_id = doc AND s.allow_file_shares AND e.permission IN ('view', 'download', 'write')
          AND write_policy_allows(s.write_policy, e.permission) AND (
            e.user_id = uid OR e.team_id IN (SELECT team_id FROM team_members WHERE user_id = uid)))
$$;

-- The write policy also holds below the application: what exists in a space
-- that isn't open can't be renamed, moved, deleted or given a new version.
CREATE FUNCTION entries_write_policy() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND (OLD.parent_id, OLD.name, OLD.document_id, OLD.deleted_at)
            IS NOT DISTINCT FROM (NEW.parent_id, NEW.name, NEW.document_id, NEW.deleted_at) THEN
        RETURN NEW;
    END IF;
    IF EXISTS (SELECT 1 FROM spaces WHERE id = OLD.space_id AND NOT write_policy_allows(write_policy, 'write')) THEN
        RAISE EXCEPTION 'the write policy of this space does not allow this' USING ERRCODE = 'check_violation';
    END IF;
    RETURN COALESCE(NEW, OLD);
END $$;
CREATE TRIGGER entries_write_policy BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION entries_write_policy();

CREATE FUNCTION versions_write_policy() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE doc uuid := COALESCE(NEW.document_id, OLD.document_id);
BEGIN
    IF (TG_OP = 'DELETE' OR NEW.version > 1) AND EXISTS (SELECT 1 FROM documents d JOIN spaces s ON s.id = d.space_id
            WHERE d.id = doc AND NOT write_policy_allows(
                CASE WHEN TG_OP = 'INSERT' AND NEW.source = 'plugin' THEN s.plugin_write_policy ELSE s.write_policy END, 'write')) THEN
        RAISE EXCEPTION 'the write policy of this space does not allow this' USING ERRCODE = 'check_violation';
    END IF;
    RETURN COALESCE(NEW, OLD);
END $$;
CREATE TRIGGER versions_write_policy BEFORE INSERT OR DELETE ON document_versions
    FOR EACH ROW EXECUTE FUNCTION versions_write_policy();

-- A change made visible to another space by its author. It gives view and
-- download of that one version to whoever has them in that space; nothing
-- about the document it belongs to.
CREATE TABLE version_publications (
    document_id  uuid NOT NULL,
    version      integer NOT NULL,
    space_id     uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    published_by uuid REFERENCES users ON DELETE SET NULL, -- NULL: the maintainer, on the command line
    published_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (document_id, version, space_id),
    FOREIGN KEY (document_id, version) REFERENCES document_versions (document_id, version) ON DELETE CASCADE
);
CREATE INDEX version_publications_space ON version_publications(space_id);

-- holders looking at their document see a publication come and go at once
CREATE FUNCTION version_publications_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'change', 'id',
        CASE WHEN TG_OP = 'DELETE' THEN OLD.document_id ELSE NEW.document_id END)::text);
    RETURN NULL;
END $$;
CREATE TRIGGER version_publications_event AFTER INSERT OR DELETE ON version_publications
    FOR EACH ROW EXECUTE FUNCTION version_publications_event();

-- A rename made visible to another space by who renamed: the name, nothing else.
CREATE TABLE event_publications (
    event_id     uuid NOT NULL REFERENCES entry_events ON DELETE CASCADE,
    space_id     uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    published_by uuid REFERENCES users ON DELETE SET NULL, -- NULL: the maintainer, on the command line
    published_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (event_id, space_id)
);
CREATE INDEX event_publications_space ON event_publications(space_id);

CREATE FUNCTION event_publications_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'change', 'id', (SELECT document_id FROM entry_events
        WHERE id = CASE WHEN TG_OP = 'DELETE' THEN OLD.event_id ELSE NEW.event_id END))::text);
    RETURN NULL;
END $$;
CREATE TRIGGER event_publications_event AFTER INSERT OR DELETE ON event_publications
    FOR EACH ROW EXECUTE FUNCTION event_publications_event();

-- Someone who sees that a change exists asks its author to publish it to
-- the space of their own document holding the earlier content (for_document).
-- The change is a version of document_id, or a rename of it (event_id).
-- seen_at: the requester has seen the answer.
CREATE TABLE change_requests (
    id              uuid PRIMARY KEY DEFAULT uuidv7(),
    document_id     uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    version         integer,
    event_id        uuid REFERENCES entry_events ON DELETE CASCADE,
    for_document_id uuid NOT NULL REFERENCES documents ON DELETE CASCADE,
    requested_by    uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    status          text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'granted', 'declined', 'withdrawn')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    decided_at      timestamptz,
    decided_by      uuid REFERENCES users ON DELETE SET NULL, -- NULL once decided: the maintainer, or that user is gone
    seen_at         timestamptz,
    FOREIGN KEY (document_id, version) REFERENCES document_versions (document_id, version) ON DELETE CASCADE,
    CHECK (num_nonnulls(version, event_id) = 1),
    CHECK (document_id <> for_document_id),
    CHECK ((status = 'open') = (decided_at IS NULL)),
    CHECK (seen_at IS NULL OR decided_at IS NOT NULL)
);
CREATE UNIQUE INDEX change_requests_open ON change_requests(document_id, version, event_id, for_document_id, requested_by)
    NULLS NOT DISTINCT WHERE status = 'open';
CREATE INDEX change_requests_document ON change_requests(document_id, version);
CREATE INDEX change_requests_event ON change_requests(event_id) WHERE event_id IS NOT NULL;
CREATE INDEX change_requests_requester ON change_requests(requested_by);
CREATE INDEX change_requests_for ON change_requests(for_document_id);

-- the notification centres of the author and of the requester follow at once
CREATE FUNCTION change_requests_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE author uuid;
BEGIN
    IF NEW.event_id IS NULL THEN
        SELECT created_by INTO author FROM document_versions WHERE document_id = NEW.document_id AND version = NEW.version;
    ELSE
        SELECT actor_id INTO author FROM entry_events WHERE id = NEW.event_id;
    END IF;
    PERFORM pg_notify('tildoc_events', json_build_object('t', 'requests', 'user', NEW.requested_by)::text);
    IF author IS NOT NULL THEN
        PERFORM pg_notify('tildoc_events', json_build_object('t', 'requests', 'user', author)::text);
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER change_requests_event AFTER INSERT OR UPDATE OF status ON change_requests
    FOR EACH ROW EXECUTE FUNCTION change_requests_event();

-- an application's own id for a document: makes its uploads safe to retry
CREATE TABLE external_refs (
    space_id    uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    source      text NOT NULL CHECK (source ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    ref         text NOT NULL CHECK (length(ref) BETWEEN 1 AND 255),
    document_id uuid NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (space_id, source, ref),
    FOREIGN KEY (document_id, space_id) REFERENCES documents (id, space_id) ON DELETE CASCADE
);
CREATE INDEX external_refs_document ON external_refs(document_id);

-- a space's choice not to use a plugin; only counts where the server allows it
CREATE TABLE space_plugin_opt_outs (
    space_id uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    plugin   text NOT NULL REFERENCES instance_plugins ON DELETE CASCADE,
    PRIMARY KEY (space_id, plugin)
);

CREATE FUNCTION plugin_applies(sid uuid, name text) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT NOT EXISTS (SELECT 1 FROM space_plugin_opt_outs o JOIN instance_plugins p USING (plugin)
                       WHERE o.space_id = sid AND o.plugin = name AND p.spaces_may_opt_out)
$$;

-- Whether content can be read in a space: only enabled plugins that apply to
-- that space count. sid NULL: in any space.
CREATE FUNCTION blob_access(sha bytea, sid uuid) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN bool_or(b.access = 'blocked') THEN 'blocked' WHEN bool_or(b.access = 'held') THEN 'held' ELSE 'open' END
    FROM blob_steps b JOIN instance_plugins p ON p.plugin = b.plugin AND p.enabled AND p.installed
    WHERE b.sha256 = sha AND b.access <> 'open' AND (sid IS NULL OR plugin_applies(sid, b.plugin))
$$;

-- a URL giving access to a space or file. The token is stored hashed.
-- login: signed-in users; public: anyone; drop: anyone may only upload.
-- A link never exceeds the current rights of its creator.
CREATE TABLE share_links (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    token_hash    bytea NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    space_id      uuid REFERENCES spaces ON DELETE CASCADE,
    document_id   uuid REFERENCES documents ON DELETE CASCADE,
    folder_id     uuid, -- drop links: where uploads land
    folder_kind   text NOT NULL DEFAULT 'folder' CHECK (folder_kind = 'folder'), -- makes the FK below accept folders only
    kind          text NOT NULL CHECK (kind IN ('login', 'public', 'drop')),
    preset        text CHECK (preset IN ('restricted', 'view')), -- a drop link has none: it only takes uploads
    label         text NOT NULL DEFAULT '',
    password_hash text,
    expires_at    timestamptz,
    created_by    uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    created_at    timestamptz NOT NULL DEFAULT now(),
    revoked_at    timestamptz,
    CHECK (num_nonnulls(space_id, document_id) = 1),
    CHECK ((kind = 'drop') = (preset IS NULL)),
    CHECK (kind <> 'drop' OR space_id IS NOT NULL),
    CHECK (folder_id IS NULL OR kind = 'drop'),
    FOREIGN KEY (folder_id, space_id, folder_kind) REFERENCES entries (id, space_id, kind) ON DELETE CASCADE
);
CREATE INDEX share_links_space ON share_links(space_id) WHERE space_id IS NOT NULL;
CREATE INDEX share_links_document ON share_links(document_id) WHERE document_id IS NOT NULL;

-- a browser that opened a link (after its password, if any)
CREATE TABLE share_sessions (
    token_hash bytea PRIMARY KEY CHECK (length(token_hash) = 32),
    link_id    uuid NOT NULL REFERENCES share_links ON DELETE CASCADE,
    user_id    uuid REFERENCES users ON DELETE CASCADE, -- login links: who opened it
    expires_at timestamptz NOT NULL
);
CREATE INDEX share_sessions_expiry ON share_sessions(expires_at);

-- REST access on behalf of a user, limited to chosen permissions and spaces
CREATE TABLE api_keys (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id      uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    secret_hash  bytea NOT NULL CHECK (length(secret_hash) = 32),
    label        text NOT NULL DEFAULT '',
    all_spaces   boolean NOT NULL DEFAULT false, -- explicit: no rows in api_key_spaces means no space
    expires_at   timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX api_keys_user ON api_keys(user_id);
CREATE TABLE api_key_permissions (
    key_id     uuid NOT NULL REFERENCES api_keys ON DELETE CASCADE,
    permission text NOT NULL REFERENCES permissions,
    PRIMARY KEY (key_id, permission)
);
CREATE TABLE api_key_spaces (
    key_id      uuid NOT NULL REFERENCES api_keys ON DELETE CASCADE,
    space_id    uuid NOT NULL REFERENCES spaces ON DELETE CASCADE,
    folder_id   uuid, -- Drop-In keys: where uploads land
    folder_kind text NOT NULL DEFAULT 'folder' CHECK (folder_kind = 'folder'),
    PRIMARY KEY (key_id, space_id),
    FOREIGN KEY (folder_id, space_id, folder_kind) REFERENCES entries (id, space_id, kind) ON DELETE CASCADE
);

-- a sign-in with an external provider that is under way
CREATE TABLE oauth_logins (
    state_hash bytea PRIMARY KEY CHECK (length(state_hash) = 32),
    provider   text NOT NULL,
    nonce      text NOT NULL,
    verifier   text NOT NULL,
    expires_at timestamptz NOT NULL
);

-- security-relevant changes: append-only, and without foreign keys so that it
-- outlives what it talks about
CREATE TABLE audit_events (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    at          timestamptz NOT NULL DEFAULT now(),
    actor_id    uuid,
    actor       text NOT NULL,
    action      text NOT NULL,
    target_type text NOT NULL,
    target_id   text NOT NULL DEFAULT '',
    space_id    uuid,
    details     jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object')
);
CREATE INDEX audit_events_at ON audit_events(at DESC);
CREATE INDEX audit_events_space ON audit_events(space_id) WHERE space_id IS NOT NULL;
CREATE FUNCTION audit_events_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only';
END $$;
CREATE TRIGGER audit_events_immutable BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_immutable();

-- what was deleted for good: a restore of an older backup applies this, so
-- purged content does not come back
CREATE TABLE purge_log (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    document_id uuid NOT NULL,
    version     integer, -- NULL: the whole document
    purged_at   timestamptz NOT NULL DEFAULT now()
);
