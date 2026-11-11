-- The role tildoc runs as. Applied by `tildoc migrate`, as the owner, after every
-- migration, so new tables are covered. Never the owner of anything: it can't
-- change the schema or switch off a trigger.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'tildoc_app') THEN
        CREATE ROLE tildoc_app;
    END IF;
END $$;
ALTER ROLE tildoc_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;

REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO tildoc_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO tildoc_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO tildoc_app;

REVOKE UPDATE, DELETE ON audit_events FROM tildoc_app;
REVOKE UPDATE, DELETE ON entry_events FROM tildoc_app; -- gone only with its document
REVOKE INSERT, UPDATE, DELETE ON schema_migrations FROM tildoc_app;
