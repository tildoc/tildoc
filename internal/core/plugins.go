package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tildoc/tildoc/internal/blob"
	"github.com/tildoc/tildoc/internal/db"
)

// StatusWaiting: a plugin's step whose turn has not come.
const StatusWaiting = "waiting"

// What a plugin declares about access while it works.
const (
	AccessOpen = "open" // the file stays readable
	AccessHold = "hold" // unreadable until the plugin is done
)

// What a plugin's results may touch.
const (
	ChangeAccess  = "access"
	ChangeTags    = "tags"
	ChangeText    = "text"
	ChangeVersion = "version"
	ChangeVariant = "variant"
	ChangeFacts   = "facts"
)

const (
	stepLease       = 15 * time.Minute
	stepMaxAttempts = 5
)

// PluginManifest is what a plugin declares about itself.
type PluginManifest struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Priority    int      `json:"priority"`    // default position; lower runs first
	Access      string   `json:"access"`      // open | hold
	Changes     []string `json:"changes"`     // what its results may touch
	MIME        []string `json:"mime"`        // prefixes it applies to; empty: everything
	Concurrency int      `json:"concurrency"` // files at a time (external plugins)
	URL         string   `json:"url"`         // where the plugin takes jobs
	URLEnv      string   `json:"url_env"`     // or the environment variable holding it
	// NeedsText: jobs carry the extracted text of the file.
	NeedsText bool `json:"needs_text"`
	// DefaultEnabled: enabled when first seen; an admin decides afterwards.
	DefaultEnabled bool `json:"default_enabled"`
	// ProcessVariants: variants other plugins make are work for this one too.
	ProcessVariants bool `json:"process_variants"`
	// Labels are display names by locale; keys are the plugin's own.
	Labels map[string]map[string]string `json:"labels"`
}

func (m PluginManifest) applies(mime string) bool {
	if len(m.MIME) == 0 {
		return true
	}
	return slices.ContainsFunc(m.MIME, func(p string) bool { return strings.HasPrefix(mime, p) })
}

func (m PluginManifest) declares(change string) bool { return slices.Contains(m.Changes, change) }

var stepKindRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

var pluginNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func (m PluginManifest) validate() error {
	if !pluginNameRe.MatchString(m.Name) {
		return fmt.Errorf("plugin name %q: lower-case letters, digits, dots, dashes, underscores", m.Name)
	}
	if m.Access != AccessOpen && m.Access != AccessHold {
		return fmt.Errorf("plugin %s: access must be open or hold", m.Name)
	}
	for _, c := range m.Changes {
		if !slices.Contains([]string{ChangeAccess, ChangeTags, ChangeText, ChangeVersion, ChangeVariant, ChangeFacts}, c) {
			return fmt.Errorf("plugin %s: unknown change %q", m.Name, c)
		}
	}
	if !strings.HasPrefix(m.URL, "http://") && !strings.HasPrefix(m.URL, "https://") {
		return fmt.Errorf("plugin %s: url must be http or https", m.Name)
	}
	return nil
}

// PluginRegistry knows the plugins installed on this server.
type PluginRegistry struct {
	mu sync.RWMutex
	m  map[string]PluginManifest
}

// NewPluginRegistry starts empty: every plugin is installed from a manifest.
func NewPluginRegistry() *PluginRegistry {
	return &PluginRegistry{m: map[string]PluginManifest{}}
}

// Register installs a plugin.
func (r *PluginRegistry) Register(m PluginManifest) error {
	if err := m.validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[m.Name] = m
	return nil
}

// Get returns an installed plugin.
func (r *PluginRegistry) Get(name string) (PluginManifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.m[name]
	return m, ok
}

// List returns the installed plugins by name.
func (r *PluginRegistry) List() []PluginManifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]PluginManifest, 0, len(r.m))
	for _, m := range r.m {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LoadPlugins reads the manifests in dir (only the server administrator can
// put them there) and records what is installed. A broken manifest stops the
// start: a scanner that silently isn't there would be worse.
func (s *Service) LoadPlugins(ctx context.Context, dir string) error {
	for _, dir := range filepath.SplitList(dir) {
		files, err := filepath.Glob(filepath.Join(dir, "*.json"))
		if err != nil {
			return err
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			var m PluginManifest
			if err := json.Unmarshal(b, &m); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			if v := os.Getenv(m.URLEnv); m.URLEnv != "" && v != "" {
				m.URL = v
			}
			if err := s.Plugins.Register(m); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
		}
	}
	return s.SyncPlugins(ctx)
}

// SyncPlugins writes the installed plugins to the database. A new plugin
// starts as its manifest says; afterwards an admin decides.
func (s *Service) SyncPlugins(ctx context.Context) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		names := []string{}
		for _, m := range s.Plugins.List() {
			names = append(names, m.Name)
			if _, err := tx.Exec(ctx, `INSERT INTO instance_plugins(plugin, installed, priority, enabled) VALUES($1, true, $2, $3)
				ON CONFLICT (plugin) DO UPDATE SET installed = true`, m.Name, m.Priority, m.DefaultEnabled); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE instance_plugins SET installed = plugin = ANY($1)`, names)
		return err
	})
}

// ensureStepsTx creates the steps of new content in the transaction that
// stores it, so that a hold exists from the first moment.
func (s *Service) ensureStepsTx(ctx context.Context, tx pgx.Tx, sha blob.SHA256) error {
	var mime string
	if err := tx.QueryRow(ctx, `SELECT mime FROM blobs WHERE sha256=$1`, sha[:]).Scan(&mime); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT plugin FROM instance_plugins WHERE enabled AND installed ORDER BY priority, plugin`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	added := false
	for _, name := range names {
		m, ok := s.Plugins.Get(name)
		if !ok || !m.applies(mime) {
			continue
		}
		access := "open"
		if m.Access == AccessHold {
			access = "held"
		}
		tag, err := tx.Exec(ctx, `INSERT INTO blob_steps(sha256, plugin, version, status, access) VALUES($1,$2,$3,'waiting',$4)
			ON CONFLICT (sha256, plugin) DO NOTHING`, sha[:], name, m.Version, access)
		if err != nil {
			return err
		}
		added = added || tag.RowsAffected() > 0
	}
	if !added {
		return nil
	}
	return s.advanceTx(ctx, tx, sha)
}

// advanceTx starts the next plugin for content, one at a time by priority.
// A holding plugin that failed stops the rest: nothing else opens that file.
func (s *Service) advanceTx(ctx context.Context, q db.Querier, sha blob.SHA256) error {
	var stop bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM blob_steps b JOIN instance_plugins p USING (plugin)
		WHERE b.sha256=$1 AND p.enabled AND p.installed AND (b.status IN ('pending','processing') OR (b.status='failed' AND b.access='held')))`,
		sha[:]).Scan(&stop); err != nil || stop {
		return err
	}
	var name string
	err := q.QueryRow(ctx, `SELECT b.plugin FROM blob_steps b JOIN instance_plugins p USING (plugin)
		WHERE b.sha256=$1 AND b.status='waiting' AND p.enabled AND p.installed ORDER BY p.priority, b.plugin LIMIT 1`, sha[:]).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `UPDATE blob_steps SET status='pending', updated_at=now() WHERE sha256=$1 AND plugin=$2`, sha[:], name); err != nil {
		return err
	}
	return nil // the plugin picks it up by polling or being pushed
}

func stepResult(r map[string]any) map[string]any {
	if r == nil {
		return map[string]any{}
	}
	return r
}

// noUser matches nobody: a plugin has no account, queries by user find nothing.
const noUser = "00000000-0000-0000-0000-000000000000"

func pluginPrincipal(m PluginManifest) *Principal {
	p := &Principal{Via: "plugin", Plugin: m.Name, Username: "plugin:" + m.Name, UserID: noUser}
	if m.declares(ChangeTags) {
		p.PluginCaps |= CapTag
	}
	if m.declares(ChangeVersion) {
		p.PluginCaps |= CapWrite | CapAdd
	}
	return p
}

// StepJob is the package tildoc hands to a plugin. ReplyToken is the only
// credential the plugin ever gets: for this job, to deliver its results.
type StepJob struct {
	ID         string         `json:"id"`
	Plugin     string         `json:"plugin"`
	SHA256     string         `json:"sha256"`
	MIME       string         `json:"mime"`
	Size       int64          `json:"size"`
	Force      bool           `json:"force"`      // a rerun: do not skip
	VariantOf  string         `json:"variant_of"` // this content is a variant of that file
	Settings   map[string]any `json:"settings"`
	ReplyToken string         `json:"reply_token"`
}

// ClaimSteps takes the next work for a plugin, for the worker to hand over.
// limit 0: as much as the plugin may have at once. Each job gets a new token.
func (s *Service) ClaimSteps(ctx context.Context, plugin string, limit int) ([]StepJob, error) {
	m, ok := s.Plugins.Get(plugin)
	if !ok {
		return nil, errf(ErrNotFound, "no such plugin")
	}
	out := []StepJob{}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT enabled AND installed FROM instance_plugins WHERE plugin=$1`, plugin).Scan(&enabled); err != nil || !enabled {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE blob_steps SET status='failed', error='no answer from the plugin', lease_until=NULL, reply_token_hash=NULL, updated_at=now()
			WHERE plugin=$1 AND attempts >= $2 AND (status='pending' OR (status='processing' AND lease_until < now())) RETURNING sha256`, plugin, stepMaxAttempts)
		if err != nil {
			return err
		}
		given, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		for _, raw := range given {
			var sha blob.SHA256
			copy(sha[:], raw)
			if err := s.advanceTx(ctx, tx, sha); err != nil {
				return err
			}
		}
		// nothing to do where no space takes this plugin's results
		rows, err = tx.Query(ctx, `UPDATE blob_steps b SET status='unsupported', access='open', updated_at=now()
			WHERE b.plugin=$1 AND b.status='pending' AND NOT EXISTS (SELECT 1 FROM document_versions v JOIN documents d ON d.id = v.document_id
				JOIN spaces sp ON sp.id = d.space_id WHERE (v.sha256 = b.sha256 OR v.sha256 IN (SELECT x.source_sha256 FROM blob_derivatives x WHERE x.derived_sha256 = b.sha256))
					AND sp.plugin_write_policy <> 'frozen' AND plugin_applies(d.space_id, $1))
			RETURNING b.sha256`, plugin)
		if err != nil {
			return err
		}
		skipped, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		for _, raw := range skipped {
			var sha blob.SHA256
			copy(sha[:], raw)
			if err := s.advanceTx(ctx, tx, sha); err != nil {
				return err
			}
		}
		settings, err := s.pluginSettings(ctx, tx, plugin)
		if err != nil {
			return err
		}
		capacity := m.Concurrency
		if capacity <= 0 {
			capacity = 4
		}
		var running int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM blob_steps WHERE plugin=$1 AND status='processing' AND lease_until >= now()`, plugin).Scan(&running); err != nil {
			return err
		}
		capacity -= running
		if limit > 0 && limit < capacity {
			capacity = limit
		}
		if capacity <= 0 {
			return nil
		}
		rows, err = tx.Query(ctx, `SELECT id FROM blob_steps WHERE plugin=$1 AND (status='pending' OR (status='processing' AND lease_until < now()))
			ORDER BY updated_at FOR UPDATE SKIP LOCKED LIMIT $2`, plugin, capacity)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[[16]byte])
		if err != nil {
			return err
		}
		for _, id := range ids {
			j := StepJob{Plugin: plugin, Settings: settings, ReplyToken: randomToken(32)}
			err := tx.QueryRow(ctx, `UPDATE blob_steps s SET status='processing', attempts=attempts+1, lease_until=$2, reply_token_hash=$3, updated_at=now()
				FROM blobs b WHERE s.id = $1 AND b.sha256 = s.sha256
				RETURNING s.id::text, encode(s.sha256,'hex'), b.mime, b.size, s.force,
					coalesce((SELECT encode(x.source_sha256,'hex') FROM blob_derivatives x WHERE x.derived_sha256 = s.sha256 LIMIT 1), '')`,
				id, s.now().Add(stepLease), tokenHash(j.ReplyToken)).Scan(&j.ID, &j.SHA256, &j.MIME, &j.Size, &j.Force, &j.VariantOf)
			if err != nil {
				return err
			}
			out = append(out, j)
		}
		return nil
	})
	return out, err
}

// AuthorizeStep checks a job's reply token and says which plugin it is for.
func (s *Service) AuthorizeStep(ctx context.Context, id, token string) (string, error) {
	if !looksLikeUUID(id) {
		return "", ErrUnauthorized
	}
	var plugin string
	err := s.DB.QueryRow(ctx, `SELECT plugin FROM blob_steps WHERE id=$1 AND reply_token_hash=$2 AND status='processing' AND lease_until >= now()`,
		id, tokenHash(token)).Scan(&plugin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return plugin, err
}

func (s *Service) runningStep(ctx context.Context, q db.Querier, plugin, id string) (blob.SHA256, error) {
	var sha blob.SHA256
	if !looksLikeUUID(id) {
		return sha, errf(ErrNotFound, "no such job")
	}
	var raw []byte
	err := q.QueryRow(ctx, `SELECT sha256 FROM blob_steps WHERE id=$1 AND plugin=$2 AND status='processing'`, id, plugin).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return sha, errf(ErrNotFound, "no such job")
	}
	if err != nil {
		return sha, err
	}
	copy(sha[:], raw)
	return sha, nil
}

// OpenStepBlob opens what is handed to a plugin. Plugins get content past the
// readability check: a hold exists so that they can look first.
func (s *Service) OpenStepBlob(sha blob.SHA256) (blob.File, error) { return s.Blobs.Open(sha) }

// StepInputText is the extracted text of a job's content, "" if there is none.
func (s *Service) StepInputText(ctx context.Context, sha blob.SHA256) (string, error) {
	var text string
	err := s.DB.QueryRow(ctx, `SELECT content FROM blob_texts WHERE sha256=$1`, sha[:]).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return text, err
}

// ReleaseStep takes a job back that could not be handed over. busy: the
// plugin was fine but full, which doesn't count as an attempt.
func (s *Service) ReleaseStep(ctx context.Context, id string, busy bool) error {
	_, err := s.DB.Exec(ctx, `UPDATE blob_steps SET status='pending', lease_until=NULL, reply_token_hash=NULL,
		attempts = CASE WHEN $2 THEN greatest(attempts-1, 0) ELSE attempts END, updated_at=now() WHERE id=$1 AND status='processing'`, id, busy)
	return err
}

// StepChanges are a plugin's results; core applies them under the normal rules.
type StepChanges struct {
	Status string `json:"status"` // done (default) | partial | unsupported
	Access string `json:"access"` // "" | open | blocked
	Reason string `json:"reason"`
	Tags   struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	} `json:"tags"`
	Text   *string        `json:"text"`
	Facts  []Fact         `json:"facts"`
	Result map[string]any `json:"result"` // stored as it is, for the plugin's own use and the API
}

func (c *StepChanges) check(m PluginManifest) error {
	need := func(on bool, change string) error {
		if on && !m.declares(change) {
			return errf(ErrForbidden, "the plugin did not declare %q", change)
		}
		return nil
	}
	if c.Status == "" {
		c.Status = StatusDone
	}
	if c.Status != StatusDone && c.Status != StatusUnsupported && c.Status != StatusPartial {
		return errf(ErrInvalid, "status must be done, partial or unsupported")
	}
	if c.Access != "" && c.Access != "open" && c.Access != "blocked" {
		return errf(ErrInvalid, "access must be open or blocked")
	}
	return errors.Join(need(c.Access == "blocked", ChangeAccess), need(len(c.Tags.Add)+len(c.Tags.Remove) > 0, ChangeTags), need(c.Text != nil, ChangeText), need(len(c.Facts) > 0, ChangeFacts))
}

type stepDoc struct{ id, space string }

func (s *Service) stepDocuments(ctx context.Context, q db.Querier, sha blob.SHA256, plugin string) ([]stepDoc, error) {
	rows, err := q.Query(ctx, `SELECT d.id::text, d.space_id::text FROM documents d
		JOIN document_versions v ON v.document_id = d.id AND v.version = d.current_version
		WHERE v.sha256 = $1 AND d.deleted_at IS NULL AND plugin_applies(d.space_id, $2)`, sha[:], plugin)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (stepDoc, error) {
		var d stepDoc
		return d, r.Scan(&d.id, &d.space)
	})
}

// skip reports the refusals of a space's rules: that document stays unchanged.
func skip(err error) bool { return errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) }

// CompleteStep records what an external plugin found.
func (s *Service) CompleteStep(ctx context.Context, plugin, id string, c StepChanges) error {
	m, ok := s.Plugins.Get(plugin)
	if !ok {
		return errf(ErrNotFound, "no such plugin")
	}
	if err := c.check(m); err != nil {
		return err
	}
	sha, err := s.runningStep(ctx, s.DB, plugin, id)
	if err != nil {
		return err
	}
	p := pluginPrincipal(m)
	docs, err := s.stepDocuments(ctx, s.DB, sha, plugin)
	if err != nil {
		return err
	}
	for _, d := range docs {
		for _, name := range c.Tags.Add {
			if err := s.tagByName(ctx, p, d.id, name); err != nil && !skip(err) {
				return err
			}
		}
		for _, name := range c.Tags.Remove {
			var tagID string
			if s.DB.QueryRow(ctx, `SELECT id::text FROM tags WHERE lower(name)=lower($1)`, name).Scan(&tagID) != nil {
				continue
			}
			if err := s.UntagDocument(ctx, p, d.id, tagID); err != nil && !skip(err) {
				return err
			}
		}
	}
	if c.Text != nil {
		if err := s.StoreText(ctx, sha, plugin, *c.Text); err != nil {
			return err
		}
	}
	result := stepResult(c.Result)
	if len(c.Facts) > 0 {
		result["facts"] = c.Facts
	}
	if len(c.Tags.Add) > 0 {
		result["tags"] = c.Tags.Add // a later copy of this content gets them too
	}
	access := "open"
	if c.Access == "blocked" {
		access = "blocked"
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE blob_steps SET status=$2, access=$3, reason=$4, result=$5, error='', force=false, lease_until=NULL, reply_token_hash=NULL, updated_at=now() WHERE id=$1`,
			id, c.Status, access, c.Reason, result); err != nil {
			return err
		}
		if err := s.audit(ctx, tx, p, "plugin.result", "blob", sha.Hex(), "", map[string]any{"access": access, "reason": c.Reason}); err != nil {
			return err
		}
		return s.advanceTx(ctx, tx, sha)
	})
}

// FailStep records that an external plugin could not finish.
func (s *Service) FailStep(ctx context.Context, plugin, id, msg string, retry bool) error {
	sha, err := s.runningStep(ctx, s.DB, plugin, id)
	if err != nil {
		return err
	}
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	status := StatusFailed
	if retry {
		status = StatusPending
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE blob_steps SET status=$2, error=$3, lease_until=NULL, reply_token_hash=NULL, updated_at=now() WHERE id=$1`, id, status, msg); err != nil {
			return err
		}
		return s.advanceTx(ctx, tx, sha)
	})
}

// AddStepVersion stores a plugin's output as a new version of the documents
// holding the job's content.
func (s *Service) AddStepVersion(ctx context.Context, plugin, id string, r io.Reader) error {
	m, ok := s.Plugins.Get(plugin)
	if !ok {
		return errf(ErrNotFound, "no such plugin")
	}
	if !m.declares(ChangeVersion) {
		return errf(ErrForbidden, "the plugin did not declare %q", ChangeVersion)
	}
	sha, err := s.runningStep(ctx, s.DB, plugin, id)
	if err != nil {
		return err
	}
	tmp, err := s.Blobs.TempFile("plugin-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := io.Copy(tmp, r); err != nil {
		return err
	}
	docs, err := s.stepDocuments(ctx, s.DB, sha, plugin)
	if err != nil {
		return err
	}
	p := pluginPrincipal(m)
	for _, d := range docs {
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		// only on top of what the plugin worked on: never over a newer version
		nd, err := s.addDocumentVersion(ctx, p, d.id, tmp, "plugin", &sha)
		if skip(err) || errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return err
		}
		// its own output is not work for the plugin again
		if _, err := s.DB.Exec(ctx, `UPDATE blob_steps SET status='unsupported', updated_at=now(), access='open'
			WHERE sha256=$1 AND plugin=$2 AND status IN ('waiting','pending')`, nd.SHA256[:], plugin); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) tagByName(ctx context.Context, p *Principal, docID, name string) error {
	if _, err := s.writableDocument(ctx, p, docID); err != nil {
		return err
	}
	t, err := s.CreateTag(ctx, p, name, "")
	if err != nil {
		return err
	}
	return s.TagDocument(ctx, p, docID, t.ID)
}

// applyStoredResultsTx gives a new document what plugins already found for
// its content, without another run.
func (s *Service) applyStoredResultsTx(ctx context.Context, tx pgx.Tx, docID, spaceID string, sha blob.SHA256) error {
	rows, err := tx.Query(ctx, `SELECT b.plugin, b.result->'tags' FROM blob_steps b JOIN instance_plugins p USING (plugin)
		WHERE b.sha256=$1 AND p.enabled AND p.installed AND b.result ? 'tags'`, sha[:])
	if err != nil {
		return err
	}
	type found struct {
		plugin string
		tags   []string
	}
	stored, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (found, error) {
		var f found
		return f, r.Scan(&f.plugin, &f.tags)
	})
	if err != nil {
		return err
	}
	for _, f := range stored {
		m, ok := s.Plugins.Get(f.plugin)
		if !ok {
			continue
		}
		if err := s.requireCap(ctx, tx, pluginPrincipal(m), spaceID, CapTag); err != nil {
			if skip(err) {
				continue
			}
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO document_tags(document_id, tag_id, source)
			SELECT $1, id, $3 FROM tags WHERE lower(name) = ANY(SELECT lower(x) FROM unnest($2::text[]) x) ON CONFLICT DO NOTHING`, docID, f.tags, f.plugin); err != nil {
			return err
		}
	}
	return nil
}

// AddStepVariant stores a file a plugin derived from a job's content. input is
// what it ran on: the content or one of its variants ("": the content).
func (s *Service) AddStepVariant(ctx context.Context, plugin, id string, d Derivation, input string, r io.Reader) (blob.SHA256, error) {
	var out blob.SHA256
	m, ok := s.Plugins.Get(plugin)
	if !ok {
		return out, errf(ErrNotFound, "no such plugin")
	}
	if !m.declares(ChangeVariant) {
		return out, errf(ErrForbidden, "the plugin did not declare %q", ChangeVariant)
	}
	if !stepKindRe.MatchString(d.Kind) {
		return out, errf(ErrInvalid, "invalid variant name")
	}
	sha, err := s.runningStep(ctx, s.DB, plugin, id)
	if err != nil {
		return out, err
	}
	d.Input, d.Plugin = sha, plugin
	if input != "" && input != sha.Hex() {
		if d.Input, err = blob.ParseSHA256(input); err != nil {
			return out, errf(ErrInvalid, "invalid input")
		}
		var known bool
		if err := s.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM blob_derivatives WHERE source_sha256=$1 AND derived_sha256=$2)`, sha[:], d.Input[:]).Scan(&known); err != nil {
			return out, err
		}
		if !known {
			return out, errf(ErrInvalid, "input is not this job's content or one of its variants")
		}
	}
	st, err := s.Blobs.Stage(r, s.Cfg.MaxUploadBytes)
	if errors.Is(err, blob.ErrTooLarge) {
		return out, errf(ErrTooLarge, "file exceeds the upload limit")
	}
	if err != nil {
		return out, err
	}
	out = st.SHA256
	if err := s.StoreDerivative(ctx, sha, d, st); err != nil {
		return out, err
	}
	return out, s.tx(ctx, func(tx pgx.Tx) error { return s.ensureVariantStepsTx(ctx, tx, out, plugin) })
}

// ensureVariantStepsTx makes a new variant work for the plugins that process
// variants, never for the one that made it.
func (s *Service) ensureVariantStepsTx(ctx context.Context, tx pgx.Tx, sha blob.SHA256, maker string) error {
	var mime string
	if err := tx.QueryRow(ctx, `SELECT mime FROM blobs WHERE sha256=$1`, sha[:]).Scan(&mime); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT plugin FROM instance_plugins WHERE enabled AND installed ORDER BY priority, plugin`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		m, ok := s.Plugins.Get(name)
		if !ok || !m.ProcessVariants || name == maker || !m.applies(mime) {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO blob_steps(sha256, plugin, version, status) VALUES($1,$2,$3,'waiting')
			ON CONFLICT (sha256, plugin) DO UPDATE SET status='waiting', force=true, updated_at=now()`, sha[:], name, m.Version); err != nil {
			return err
		}
	}
	return s.advanceTx(ctx, tx, sha)
}

// SettingDef is one setting a plugin offers on the Administration page.
type SettingDef struct {
	Key     string   `json:"key"`
	Type    string   `json:"type"` // select | multiselect | bool
	Options []string `json:"options"`
	Default any      `json:"default"`
}

// PublishPluginSettings records what a plugin offers (the worker asks it);
// what can be chosen can depend on how the plugin was built.
func (s *Service) PublishPluginSettings(ctx context.Context, plugin string, defs []SettingDef) error {
	for _, d := range defs {
		if !stepKindRe.MatchString(d.Key) || !slices.Contains([]string{"select", "multiselect", "bool"}, d.Type) {
			return errf(ErrInvalid, "invalid setting %q", d.Key)
		}
	}
	if defs == nil {
		defs = []SettingDef{}
	}
	_, err := s.DB.Exec(ctx, `UPDATE instance_plugins SET setting_defs=$2 WHERE plugin=$1`, plugin, defs)
	return err
}

// pluginSettings are the plugin's defaults with what admins chose on top.
func (s *Service) pluginSettings(ctx context.Context, q db.Querier, plugin string) (map[string]any, error) {
	var defs []SettingDef
	var values map[string]any
	if err := q.QueryRow(ctx, `SELECT setting_defs, settings FROM instance_plugins WHERE plugin=$1`, plugin).Scan(&defs, &values); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, d := range defs {
		out[d.Key] = d.Default
		if v, ok := values[d.Key]; ok {
			out[d.Key] = v
		}
	}
	return out, nil
}

func checkSetting(d SettingDef, v any) error {
	bad := errf(ErrInvalid, "invalid value for %q", d.Key)
	switch d.Type {
	case "bool":
		if _, ok := v.(bool); !ok {
			return bad
		}
	case "select":
		if x, ok := v.(string); !ok || !slices.Contains(d.Options, x) {
			return bad
		}
	case "multiselect":
		list, ok := v.([]any)
		if !ok {
			return bad
		}
		for _, e := range list {
			if x, ok := e.(string); !ok || !slices.Contains(d.Options, x) {
				return bad
			}
		}
	}
	return nil
}

// Fact is something a plugin reports about content; label and value can be
// labels of the plugin.
type Fact struct {
	Plugin string `json:"plugin,omitempty"`
	Label  string `json:"label"`
	Value  string `json:"value"`
}

func (s *Service) factsOf(ctx context.Context, sha blob.SHA256) ([]Fact, error) {
	rows, err := s.DB.Query(ctx, `SELECT b.plugin, f->>'label', f->>'value'
		FROM blob_steps b JOIN instance_plugins p ON p.plugin = b.plugin AND p.enabled AND p.installed,
		LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(b.result->'facts') = 'array' THEN b.result->'facts' ELSE '[]' END) f
		WHERE b.sha256=$1 ORDER BY p.priority, b.plugin`, sha[:])
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Fact])
	if out == nil {
		out = []Fact{}
	}
	return out, err
}

// PluginLabels returns the display names of the enabled plugins:
// plugin -> locale -> key -> text.
func (s *Service) PluginLabels(ctx context.Context) (map[string]map[string]map[string]string, error) {
	rows, err := s.DB.Query(ctx, `SELECT plugin FROM instance_plugins WHERE enabled AND installed`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]map[string]string{}
	for _, n := range names {
		if m, ok := s.Plugins.Get(n); ok && m.Labels != nil {
			out[n] = m.Labels
		}
	}
	return out, nil
}

// PluginInfo is one installed plugin as admins see it.
type PluginInfo struct {
	Name            string                       `json:"name"`
	Version         string                       `json:"version"`
	Access          string                       `json:"access"`
	Changes         []string                     `json:"changes"`
	Labels          map[string]map[string]string `json:"labels"`
	SettingDefs     []SettingDef                 `json:"setting_defs"`
	Settings        map[string]any               `json:"settings"`
	Enabled         bool                         `json:"enabled"`
	Priority        int                          `json:"priority"`
	SpacesMayOptOut bool                         `json:"spaces_may_opt_out"`
}

// ListPlugins lists the installed plugins.
func (s *Service) ListPlugins(ctx context.Context, p *Principal) ([]PluginInfo, error) {
	if err := requireInst(p, InstPlugins); err != nil {
		return nil, err
	}
	out := []PluginInfo{}
	for _, m := range s.Plugins.List() {
		i := PluginInfo{Name: m.Name, Version: m.Version, Access: m.Access, Changes: m.Changes, Labels: m.Labels}
		if err := s.DB.QueryRow(ctx, `SELECT enabled, priority, spaces_may_opt_out, setting_defs FROM instance_plugins WHERE plugin=$1`, m.Name).
			Scan(&i.Enabled, &i.Priority, &i.SpacesMayOptOut, &i.SettingDefs); err != nil {
			return nil, err
		}
		var err error
		if i.Settings, err = s.pluginSettings(ctx, s.DB, m.Name); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Priority < out[b].Priority })
	return out, nil
}

// PluginUpdate changes the server's settings for a plugin; nil stays.
type PluginUpdate struct {
	Enabled         *bool          `json:"enabled"`
	Priority        *int           `json:"priority"`
	SpacesMayOptOut *bool          `json:"spaces_may_opt_out"`
	Settings        map[string]any `json:"settings"` // only the keys given change
}

// UpdatePlugin enables or configures a plugin. Enabling processes what is
// already stored, without holding it: only new content is held.
func (s *Service) UpdatePlugin(ctx context.Context, p *Principal, name string, u PluginUpdate) error {
	if err := requireInst(p, InstPlugins); err != nil {
		return err
	}
	m, ok := s.Plugins.Get(name)
	if !ok {
		return errf(ErrNotFound, "no such plugin")
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var was bool
		if err := tx.QueryRow(ctx, `SELECT enabled FROM instance_plugins WHERE plugin=$1 FOR UPDATE`, name).Scan(&was); err != nil {
			return err
		}
		if len(u.Settings) > 0 {
			var defs []SettingDef
			if err := tx.QueryRow(ctx, `SELECT setting_defs FROM instance_plugins WHERE plugin=$1`, name).Scan(&defs); err != nil {
				return err
			}
			for k, v := range u.Settings {
				i := slices.IndexFunc(defs, func(d SettingDef) bool { return d.Key == k })
				if i < 0 {
					return errf(ErrInvalid, "unknown setting %q", k)
				}
				if err := checkSetting(defs[i], v); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_plugins SET settings = settings || $2 WHERE plugin=$1`, name, u.Settings); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE instance_plugins SET enabled=coalesce($2, enabled), priority=coalesce($3, priority),
			spaces_may_opt_out=coalesce($4, spaces_may_opt_out), updated_at=now() WHERE plugin=$1`, name, u.Enabled, u.Priority, u.SpacesMayOptOut); err != nil {
			return err
		}
		if err := s.audit(ctx, tx, p, "plugin.update", "plugin", name, "", map[string]any{"enabled": u.Enabled, "priority": u.Priority, "spaces_may_opt_out": u.SpacesMayOptOut, "settings": u.Settings}); err != nil {
			return err
		}
		if was || u.Enabled == nil || !*u.Enabled {
			return nil
		}
		return s.backfillTx(ctx, tx, m)
	})
}

func (s *Service) backfillTx(ctx context.Context, tx pgx.Tx, m PluginManifest) error {
	rows, err := tx.Query(ctx, `SELECT sha256, mime FROM blobs b WHERE NOT EXISTS (SELECT 1 FROM blob_steps x WHERE x.sha256=b.sha256 AND x.plugin=$1)`, m.Name)
	if err != nil {
		return err
	}
	type item struct {
		sha  []byte
		mime string
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (item, error) {
		var i item
		return i, r.Scan(&i.sha, &i.mime)
	})
	if err != nil {
		return err
	}
	for _, it := range items {
		if !m.applies(it.mime) {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO blob_steps(sha256, plugin, version, status) VALUES($1,$2,$3,'waiting')`, it.sha, m.Name, m.Version); err != nil {
			return err
		}
		var sha blob.SHA256
		copy(sha[:], it.sha)
		if err := s.advanceTx(ctx, tx, sha); err != nil {
			return err
		}
	}
	return nil
}

// RerunPlugin runs one plugin again on everything it has seen. What is held
// or blocked stays so until the new result is in.
func (s *Service) RerunPlugin(ctx context.Context, p *Principal, name string) (int, error) {
	if err := requireInst(p, InstPlugins); err != nil {
		return 0, err
	}
	if _, ok := s.Plugins.Get(name); !ok {
		return 0, errf(ErrNotFound, "no such plugin")
	}
	n := 0
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE blob_steps SET status='waiting', force=true, error='', attempts=0, lease_until=NULL, updated_at=now()
			WHERE plugin=$1 AND status <> 'waiting' RETURNING sha256`, name)
		if err != nil {
			return err
		}
		shas, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		n = len(shas)
		for _, raw := range shas {
			var sha blob.SHA256
			copy(sha[:], raw)
			if err := s.advanceTx(ctx, tx, sha); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, p, "plugin.rerun", "plugin", name, "", map[string]any{"files": n})
	})
	return n, err
}

// SpacePlugin is one enabled plugin as a space sees it.
type SpacePlugin struct {
	Name      string `json:"name"`
	MayOptOut bool   `json:"may_opt_out"` // false: the server enforces it, the switch is read-only
	OptedOut  bool   `json:"opted_out"`
}

// ListSpacePlugins lists the plugins enabled on the server for a space.
func (s *Service) ListSpacePlugins(ctx context.Context, p *Principal, spaceID string) ([]SpacePlugin, error) {
	if err := s.requireCap(ctx, s.DB, p, spaceID, CapView); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT p.plugin, p.spaces_may_opt_out, p.spaces_may_opt_out AND o.plugin IS NOT NULL
		FROM instance_plugins p LEFT JOIN space_plugin_opt_outs o ON o.plugin = p.plugin AND o.space_id = $1
		WHERE p.enabled AND p.installed ORDER BY p.priority, p.plugin`, spaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SpacePlugin, error) {
		var i SpacePlugin
		return i, r.Scan(&i.Name, &i.MayOptOut, &i.OptedOut)
	})
}

// SetSpacePluginOptOut lets a space leave out a plugin, where the server allows it.
func (s *Service) SetSpacePluginOptOut(ctx context.Context, p *Principal, spaceID, plugin string, optOut bool) error {
	if err := requireLoginOrKey(p); err != nil {
		return err
	}
	if err := s.requireCap(ctx, s.DB, p, spaceID, CapManage); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var policy string
		if err := tx.QueryRow(ctx, `SELECT write_policy FROM spaces WHERE id=$1 FOR UPDATE`, spaceID).Scan(&policy); err != nil {
			return err
		}
		if policy == WriteFrozen {
			return errf(ErrForbidden, "this space is frozen: unfreeze it to change its settings")
		}
		var may bool
		err := tx.QueryRow(ctx, `SELECT spaces_may_opt_out FROM instance_plugins WHERE plugin=$1 AND enabled AND installed`, plugin).Scan(&may)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(ErrNotFound, "no such plugin")
		}
		if err != nil {
			return err
		}
		if !may {
			return errf(ErrForbidden, "the server enforces this plugin")
		}
		var tag interface{ RowsAffected() int64 }
		if optOut {
			tag, err = tx.Exec(ctx, `INSERT INTO space_plugin_opt_outs(space_id, plugin) VALUES($1,$2) ON CONFLICT DO NOTHING`, spaceID, plugin)
		} else {
			tag, err = tx.Exec(ctx, `DELETE FROM space_plugin_opt_outs WHERE space_id=$1 AND plugin=$2`, spaceID, plugin)
		}
		if err != nil {
			return err
		}
		if err := s.audit(ctx, tx, p, "space.plugin", "space", spaceID, spaceID, map[string]any{"plugin": plugin, "opted_out": optOut}); err != nil {
			return err
		}
		if !optOut && tag.RowsAffected() > 0 {
			return s.requeueSpaceTx(ctx, tx, spaceID, plugin)
		}
		return nil
	})
}

// requeueSpaceTx: what a plugin left out in this space can run now ("": any plugin).
func (s *Service) requeueSpaceTx(ctx context.Context, tx pgx.Tx, spaceID, plugin string) error {
	rows, err := tx.Query(ctx, `UPDATE blob_steps b SET status='waiting', force=true, updated_at=now()
		FROM document_versions v JOIN documents d ON d.id = v.document_id
		WHERE d.space_id = $1 AND v.sha256 = b.sha256 AND b.status = 'unsupported' AND ($2 = '' OR b.plugin = $2)
		RETURNING b.sha256`, spaceID, plugin)
	if err != nil {
		return err
	}
	shas, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	for _, raw := range shas {
		var sha blob.SHA256
		copy(sha[:], raw)
		if err := s.advanceTx(ctx, tx, sha); err != nil {
			return err
		}
	}
	return nil
}

// StepInfo is one plugin's work on a document's current content.
type StepInfo struct {
	Plugin    string         `json:"plugin"`
	Version   string         `json:"version"`
	Status    string         `json:"status"`
	Access    string         `json:"access"`
	Reason    string         `json:"reason"`
	Result    map[string]any `json:"result"`
	Error     string         `json:"error"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// DocumentSteps lists what plugins did with a document's current content.
func (s *Service) DocumentSteps(ctx context.Context, p *Principal, docID string) ([]StepInfo, error) {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT b.plugin, b.version, b.status, b.access, b.reason, b.result, b.error, b.updated_at
		FROM blob_steps b JOIN instance_plugins p USING (plugin) WHERE b.sha256=$1 AND plugin_applies($2, b.plugin) ORDER BY p.priority, b.plugin`, d.SHA256[:], d.SpaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StepInfo, error) {
		var i StepInfo
		return i, r.Scan(&i.Plugin, &i.Version, &i.Status, &i.Access, &i.Reason, &i.Result, &i.Error, &i.UpdatedAt)
	})
}

// ReleaseDocument lets whoever manages the space release a held file,
// for example after a plugin failed. Blocked files stay blocked.
func (s *Service) ReleaseDocument(ctx context.Context, p *Principal, docID string) error {
	d, err := s.GetDocument(ctx, p, docID)
	if err != nil {
		return err
	}
	if err := s.requireCap(ctx, s.DB, p, d.SpaceID, CapManage); err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE blob_steps SET access='open', updated_at=now() WHERE sha256=$1 AND access='held'`, d.SHA256[:])
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errf(ErrInvalid, "this file is not held")
		}
		if err := s.audit(ctx, tx, p, "document.release", "document", docID, d.SpaceID, map[string]any{"sha256": hex.EncodeToString(d.SHA256[:])}); err != nil {
			return err
		}
		return s.advanceTx(ctx, tx, d.SHA256)
	})
}
