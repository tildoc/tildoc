package db_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tildoc/tildoc/internal/db"
	"github.com/tildoc/tildoc/internal/testutil"
)

func TestErrorClassifiers(t *testing.T) {
	pe := func(code string) error { return fmt.Errorf("wrap: %w", &pgconn.PgError{Code: code}) }
	for _, tc := range []struct {
		err        error
		unique, fk bool
	}{
		{pe("23505"), true, false},
		{pe("23503"), false, true},
		{pe("23001"), false, true},
		{pe("23514"), false, false},
		{errors.New("23505"), false, false},
		{nil, false, false},
	} {
		if got := db.IsUniqueViolation(tc.err); got != tc.unique {
			t.Errorf("unique(%v) = %v", tc.err, got)
		}
		if got := db.IsForeignKeyViolation(tc.err); got != tc.fk {
			t.Errorf("fk(%v) = %v", tc.err, got)
		}
	}
}

func TestInTx(t *testing.T) {
	t.Parallel()
	env := testutil.New(t)
	ctx := context.Background()
	if _, err := env.Owner(t).Exec(ctx, `CREATE TABLE tx_t(v int); GRANT ALL ON tx_t TO tildoc_app`); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := env.Pool.QueryRow(ctx, `SELECT count(*) FROM tx_t`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// an error rolls back and is not retried
	boom := errors.New("boom")
	var calls atomic.Int32
	err := db.InTx(ctx, env.Pool, func(tx pgx.Tx) error {
		calls.Add(1)
		if _, err := tx.Exec(ctx, `INSERT INTO tx_t VALUES(1)`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || calls.Load() != 1 || count() != 0 {
		t.Fatalf("err %v, calls %d, rows %d", err, calls.Load(), count())
	}

	// serialization failures and deadlocks are retried, and the last try counts
	for _, code := range []string{"40001", "40P01"} {
		calls.Store(0)
		err = db.InTx(ctx, env.Pool, func(tx pgx.Tx) error {
			if calls.Add(1) < 3 {
				return &pgconn.PgError{Code: code}
			}
			_, err := tx.Exec(ctx, `INSERT INTO tx_t VALUES(2)`)
			return err
		})
		if err != nil || calls.Load() != 3 {
			t.Fatalf("%s: err %v, calls %d", code, err, calls.Load())
		}
	}
	if count() != 2 {
		t.Fatalf("%d rows", count())
	}

	// retries end
	calls.Store(0)
	err = db.InTx(ctx, env.Pool, func(tx pgx.Tx) error {
		calls.Add(1)
		return &pgconn.PgError{Code: "40001"}
	})
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || calls.Load() != 4 {
		t.Fatalf("err %v, calls %d", err, calls.Load())
	}

	// a unique violation is an answer, not something to retry
	calls.Store(0)
	err = db.InTx(ctx, env.Pool, func(tx pgx.Tx) error {
		calls.Add(1)
		return &pgconn.PgError{Code: "23505"}
	})
	if calls.Load() != 1 || !db.IsUniqueViolation(err) {
		t.Fatalf("err %v, calls %d", err, calls.Load())
	}
}

func TestOpenRefusesBadURL(t *testing.T) {
	if _, err := db.Open(context.Background(), "not a url ://"); err == nil {
		t.Fatal("accepted")
	}
}
