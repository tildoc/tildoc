// Package db provides the PostgreSQL connection pool, migrations and
// transaction helpers.
package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

//go:embed grants.sql
var grantsSQL string

// Querier is satisfied by *pgxpool.Pool and pgx.Tx.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Open connects to PostgreSQL and verifies the connection.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	// Just-in-time compilation adds seconds to the queries here and gains nothing.
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["jit"] = "off"
	if cfg.MaxConns < 10 {
		cfg.MaxConns = 20
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Migrate applies all embedded migrations that are not yet applied.
// A session advisory lock serializes concurrent migrators.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	const lockID = 0x646f63746f6e69 // "tildoc"
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID) //nolint:errcheck // the lock ends with the connection anyway

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum text`); err != nil {
		return err
	}
	entries, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(entries)
	for _, name := range entries {
		version := strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".sql")
		sqlText, err := migrationsFS.ReadFile(name)
		if err != nil {
			return err
		}
		sum := checksum(sqlText)
		var applied *string
		err = conn.QueryRow(ctx, `SELECT coalesce(checksum, '') FROM schema_migrations WHERE version=$1`, version).Scan(&applied)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if applied != nil {
			if *applied != sum {
				// an applied migration can't be applied again: the schema it left is not the one this binary expects
				return fmt.Errorf("migration %s was changed after it was applied to this database: "+
					"recreate the database (during development migrations are edited in place)", version)
			}
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sqlText)); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version, checksum) VALUES($1, $2)`, version, sum); err != nil {
			tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// SetRuntimeRole creates or updates the restricted role the application runs as.
func SetRuntimeRole(ctx context.Context, pool *pgxpool.Pool, password string) error {
	return InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, grantsSQL); err != nil {
			return err
		}
		var stmt string // ALTER ROLE takes no parameters
		if err := tx.QueryRow(ctx, `SELECT format('ALTER ROLE tildoc_app PASSWORD %L', $1::text)`, password).Scan(&stmt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, stmt)
		return err
	})
}

// checksum of a migration as it was applied.
func checksum(sqlText []byte) string {
	h := sha256.Sum256(sqlText)
	return hex.EncodeToString(h[:])
}

// CheckSchema reports a database that `tildoc migrate` has not brought up to
// this binary's schema, or that was migrated with other migrations than this
// binary's. The application can't migrate it itself.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool) error {
	entries, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	versions, sums := make([]string, len(entries)), make([]string, len(entries))
	for i, name := range entries {
		versions[i] = strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".sql")
		sqlText, err := migrationsFS.ReadFile(name)
		if err != nil {
			return err
		}
		sums[i] = checksum(sqlText)
	}
	var missing int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM unnest($1::text[], $2::text[]) m(v, sum)
		WHERE NOT EXISTS (SELECT 1 FROM schema_migrations s WHERE s.version = m.v AND s.checksum = m.sum)`, versions, sums).Scan(&missing)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42703") { // no schema_migrations yet, or without checksums
		missing = len(versions)
	} else if err != nil {
		return err
	}
	if missing > 0 {
		return errors.New("the database schema is not the one of this version: run `tildoc migrate`")
	}
	return nil
}

// InTx runs fn in a transaction. Deadlocks and serialization failures are
// retried a few times.
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error {
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		err = pgx.BeginFunc(ctx, pool, fn)
		if err == nil || !retryable(err) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	return err
}

func retryable(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code == "40001" || pe.Code == "40P01"
	}
	return false
}

// IsUniqueViolation reports whether err is a unique constraint violation.
func IsUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

// IsForeignKeyViolation reports whether err is a FK violation.
func IsForeignKeyViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "23503" || pe.Code == "23001")
}

// MigrationsHash returns a short hash over all embedded migrations. Test
// harnesses use it to cache migrated template databases.
func MigrationsHash() string {
	h := sha256.New()
	entries, _ := fs.Glob(migrationsFS, "migrations/*.sql")
	sort.Strings(entries)
	for _, e := range entries {
		b, _ := migrationsFS.ReadFile(e)
		h.Write([]byte(e))
		h.Write(b)
	}
	h.Write([]byte(grantsSQL))
	return hex.EncodeToString(h.Sum(nil))[:12]
}
