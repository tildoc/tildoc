// Package core contains tildoc's domain logic. All protocol adapters (REST,
// S3, WebDAV, SFTP) use this package; none of them access the database or
// the blob store directly.
package core

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tildoc/tildoc/internal/blob"
	"github.com/tildoc/tildoc/internal/config"
	"github.com/tildoc/tildoc/internal/db"
)

// Service is the core domain service.
type Service struct {
	DB      *pgxpool.Pool
	Blobs   blob.Store
	Cfg     *config.Config
	Log     *slog.Logger
	Plugins *PluginRegistry
	now     func() time.Time
	nodes   nodeCache // changes.go
}

// New creates a Service.
func New(pool *pgxpool.Pool, blobs blob.Store, cfg *config.Config, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: pool, Blobs: blobs, Cfg: cfg, Log: log, Plugins: NewPluginRegistry(), now: time.Now}
}

func (s *Service) tx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return db.InTx(ctx, s.DB, fn)
}

// actAs names who acts in a transaction, for the history the database writes
// itself (entries_history). Without it an event has no actor.
func actAs(ctx context.Context, tx pgx.Tx, p *Principal) error {
	id := ""
	if u := p.userRef(); u != nil {
		id = *u
	}
	_, err := tx.Exec(ctx, `SELECT set_config('tildoc.actor', $1, true)`, id)
	return err
}

// Principal is an authenticated caller.
type Principal struct {
	UserID      string
	Username    string
	Inst        InstCap   // instance permissions
	Limit       *KeyLimit // a key can do at most this; nil: what the user can do
	Via         string    // session | accesskey | ssh | system | apikey | plugin
	Plugin      string    // Via plugin: which one
	PluginCaps  Cap       // Via plugin: what it declared
	KeyID       string
	KeyFolder   *string // Via apikey: Drop-In target
	SessionHash []byte  // Via session: the login session
	IdentityID  string  // how the user logged in
}

// SystemPrincipal is used by background jobs.
var SystemPrincipal = &Principal{UserID: "00000000-0000-0000-0000-000000000000", Username: "system", Via: "system"}

// KeyLimit narrows what a key can do, for every kind of key.
type KeyLimit struct {
	Caps      Cap
	AllSpaces bool
	Spaces    []string
}

// readOnly: this key may change nothing.
func (p *Principal) readOnly() bool { return p.Limit != nil && p.Limit.Caps&^capRead == 0 }
