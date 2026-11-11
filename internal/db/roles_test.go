package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tildoc/tildoc/internal/db"
	"github.com/tildoc/tildoc/internal/testutil"
)

// The application's role can't rewrite history or the schema, even when an
// attacker controls its SQL.
func TestRuntimeRoleIsRestricted(t *testing.T) {
	env := testutil.New(t)
	ctx := context.Background()
	var user string
	var super bool
	if err := env.Pool.QueryRow(ctx, `SELECT current_user, rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&user, &super); err != nil {
		t.Fatal(err)
	}
	if user != "tildoc_app" || super {
		t.Fatalf("tests run as %q (superuser %v)", user, super)
	}
	for _, sql := range []string{
		`UPDATE audit_events SET actor = 'x'`,
		`DELETE FROM audit_events`,
		`TRUNCATE audit_events`,
		`ALTER TABLE audit_events DISABLE TRIGGER audit_events_immutable`,
		`DROP TRIGGER audit_events_immutable ON audit_events`,
		`DROP TABLE audit_events`,
		`ALTER TABLE users ADD COLUMN x int`,
		`CREATE TABLE x(v int)`,
		`INSERT INTO schema_migrations(version) VALUES('x')`,
		`CREATE ROLE y`,
		`ALTER ROLE tildoc_app SUPERUSER`,
	} {
		_, err := env.Pool.Exec(ctx, sql)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "42501" {
			t.Errorf("%s: want permission denied, got %v", sql, err)
		}
	}
}

func TestCheckSchema(t *testing.T) {
	env := testutil.New(t)
	ctx := context.Background()
	if err := db.CheckSchema(ctx, env.Pool); err != nil {
		t.Fatal(err)
	}
	// a migration edited after it was applied: the schema is not this binary's
	if _, err := env.Owner(t).Exec(ctx, `UPDATE schema_migrations SET checksum = 'other'`); err != nil {
		t.Fatal(err)
	}
	if err := db.CheckSchema(ctx, env.Pool); err == nil || !strings.Contains(err.Error(), "tildoc migrate") {
		t.Fatalf("changed migration: %v", err)
	}
	if err := db.Migrate(ctx, env.Owner(t)); err == nil || !strings.Contains(err.Error(), "was changed after it was applied") {
		t.Fatalf("migrate over a changed migration: %v", err)
	}
	if _, err := env.Owner(t).Exec(ctx, `DELETE FROM schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := db.CheckSchema(ctx, env.Pool); err == nil || !strings.Contains(err.Error(), "tildoc migrate") {
		t.Fatalf("schema behind: %v", err)
	}
}
