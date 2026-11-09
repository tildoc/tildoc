package core

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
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

// PluginOCR is tildoc's own text extraction and OCR.
const PluginOCR = "tildoc-ocr"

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
	pluginMinToken  = 32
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
	URL         string   `json:"url"`         // push: tildoc sends jobs here; empty: the plugin polls
	Token       string   `json:"token"`       // the plugin's credential; never leaves the server
	Builtin     bool     `json:"-"`
}

func (m PluginManifest) applies(mime string) bool {
	if len(m.MIME) == 0 {
		return true
	}
	return slices.ContainsFunc(m.MIME, func(p string) bool { return strings.HasPrefix(mime, p) })
}

func (m PluginManifest) declares(change string) bool { return slices.Contains(m.Changes, change) }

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
	if !m.Builtin && len(m.Token) < pluginMinToken {
		return fmt.Errorf("plugin %s: token needs at least %d characters", m.Name, pluginMinToken)
	}
	if m.URL != "" && !strings.HasPrefix(m.URL, "http://") && !strings.HasPrefix(m.URL, "https://") {
		return fmt.Errorf("plugin %s: url must be http or https", m.Name)
	}
	return nil
}

// StepRun is one job for a plugin that runs inside the worker.
type StepRun struct {
	SHA256 blob.SHA256
	Force  bool
}

// Step is a plugin built into tildoc. External plugins follow the same
// manifest and results through REST.
type Step interface {
	Manifest() PluginManifest
	Run(ctx context.Context, run StepRun) error
}

// OCRManifest is what tildoc's own plugin declares.
func OCRManifest() PluginManifest {
	return PluginManifest{Name: PluginOCR, Priority: 100, Access: AccessOpen,
		Changes: []string{ChangeText, ChangeVariant, ChangeFacts}, Builtin: true}
}

// PluginRegistry knows the plugins installed on this server.
type PluginRegistry struct {
	mu sync.RWMutex
	m  map[string]PluginManifest
}

// NewPluginRegistry holds the plugins that are part of tildoc.
func NewPluginRegistry() *PluginRegistry {
	return &PluginRegistry{m: map[string]PluginManifest{PluginOCR: OCRManifest()}}
}

// Register installs a plugin.
func (r *PluginRegistry) Register(m PluginManifest) error {
	if err := m.validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.m[m.Name]; ok && old.Builtin && !m.Builtin {
		return fmt.Errorf("plugin %s is built in", m.Name)
	}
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

// ByToken finds the external plugin a token belongs to.
func (r *PluginRegistry) ByToken(token string) (PluginManifest, bool) {
	got := sha256.Sum256([]byte(token))
	for _, m := range r.List() {
		want := sha256.Sum256([]byte(m.Token))
		if !m.Builtin && subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
			return m, true
		}
	}
	return PluginManifest{}, false
}

// LoadPlugins reads the manifests in dir (only the server administrator can
// put them there) and records what is installed. A broken manifest stops the
// start: a scanner that silently isn't there would be worse.
func (s *Service) LoadPlugins(ctx context.Context, dir string) error {
	if dir != "" {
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
			if err := s.Plugins.Register(m); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
		}
	}
	return s.SyncPlugins(ctx)
}

// SyncPlugins writes the installed plugins to the database. A new plugin
// starts disabled; an admin enables it.
func (s *Service) SyncPlugins(ctx context.Context) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		names := []string{}
		for _, m := range s.Plugins.List() {
			names = append(names, m.Name)
			if _, err := tx.Exec(ctx, `INSERT INTO instance_plugins(plugin, installed, priority) VALUES($1, true, $2)
				ON CONFLICT (plugin) DO UPDATE SET installed = true`, m.Name, m.Priority); err != nil {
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
	if m, ok := s.Plugins.Get(name); ok && m.Builtin {
		return enqueueStep(ctx, q, sha.Hex(), name, false)
	}
	return nil // external plugins pick it up by polling or being pushed
}

// FinishStep is called when a built-in plugin has run.
func (s *Service) FinishStep(ctx context.Context, sha blob.SHA256, plugin string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE blob_steps SET access='open', lease_until=NULL WHERE sha256=$1 AND plugin=$2 AND access='held'
			AND status IN ('done','unsupported','partial')`, sha[:], plugin); err != nil {
			return err
		}
		return s.advanceTx(ctx, tx, sha)
	})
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
		p.KeyCaps |= CapTag
	}
	if m.declares(ChangeVersion) {
		p.KeyCaps |= CapWrite | CapAdd
	}
	return p
}

// StepJob is the work handed to an external plugin.
type StepJob struct {
	ID          string `json:"id"`
	Plugin      string `json:"plugin"`
	SHA256      string `json:"sha256"`
	MIME        string `json:"mime"`
	Size        int64  `json:"size"`
	ContentPath string `json:"content_path"`
	TextPath    string `json:"text_path"`
}

// ClaimSteps hands out work: to a polling plugin, or to the worker for
// pushing. limit 0: as much as the plugin may have at once.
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
		rows, err := tx.Query(ctx, `UPDATE blob_steps SET status='failed', error='no answer from the plugin', lease_until=NULL, updated_at=now()
			WHERE plugin=$1 AND status='processing' AND lease_until < now() AND attempts >= $2 RETURNING sha256`, plugin, stepMaxAttempts)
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
		rows, err = tx.Query(ctx, `WITH picked AS (
				SELECT id FROM blob_steps WHERE plugin=$1 AND (status='pending' OR (status='processing' AND lease_until < now()))
				ORDER BY updated_at FOR UPDATE SKIP LOCKED LIMIT $2)
			UPDATE blob_steps s SET status='processing', attempts=attempts+1, lease_until=$3, updated_at=now()
			FROM picked, blobs b WHERE s.id = picked.id AND b.sha256 = s.sha256
			RETURNING s.id::text, encode(s.sha256,'hex'), b.mime, b.size`, plugin, capacity, s.now().Add(stepLease))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j := StepJob{Plugin: plugin}
			if err := rows.Scan(&j.ID, &j.SHA256, &j.MIME, &j.Size); err != nil {
				return err
			}
			j.ContentPath, j.TextPath = "/api/v1/plugin/jobs/"+j.ID+"/content", "/api/v1/plugin/jobs/"+j.ID+"/text"
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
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

// OpenStepContent gives a plugin the file of a job it holds. Plugins read past
// the readability check: a hold exists so that they can look first.
func (s *Service) OpenStepContent(ctx context.Context, plugin, id string) (blob.File, error) {
	sha, err := s.runningStep(ctx, s.DB, plugin, id)
	if err != nil {
		return nil, err
	}
	return s.Blobs.Open(sha)
}

// StepText returns the extracted text of a job's content.
func (s *Service) StepText(ctx context.Context, plugin, id string) (string, error) {
	sha, err := s.runningStep(ctx, s.DB, plugin, id)
	if err != nil {
		return "", err
	}
	var text string
	err = s.DB.QueryRow(ctx, `SELECT content FROM blob_texts WHERE sha256=text_sha($1)`, sha[:]).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errf(ErrNotFound, "no text available")
	}
	return text, err
}

// StepChanges are a plugin's results; core applies them under the normal rules.
type StepChanges struct {
	Status string `json:"status"` // done (default) | unsupported
	Access string `json:"access"` // "" | open | blocked
	Reason string `json:"reason"`
	Tags   struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	} `json:"tags"`
	Text   *string        `json:"text"`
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
	if c.Status != StatusDone && c.Status != StatusUnsupported {
		return errf(ErrInvalid, "status must be done or unsupported")
	}
	if c.Access != "" && c.Access != "open" && c.Access != "blocked" {
		return errf(ErrInvalid, "access must be open or blocked")
	}
	return errors.Join(need(c.Access == "blocked", ChangeAccess), need(len(c.Tags.Add)+len(c.Tags.Remove) > 0, ChangeTags), need(c.Text != nil, ChangeText))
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
		if err := s.StoreText(ctx, sha, "plugin", *c.Text); err != nil {
			return err
		}
	}
	result := stepResult(c.Result)
	if len(c.Tags.Add) > 0 {
		result["tags"] = c.Tags.Add // a later copy of this content gets them too
	}
	access := "open"
	if c.Access == "blocked" {
		access = "blocked"
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE blob_steps SET status=$2, access=$3, reason=$4, result=$5, error='', lease_until=NULL, updated_at=now() WHERE id=$1`,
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
		if _, err := tx.Exec(ctx, `UPDATE blob_steps SET status=$2, error=$3, lease_until=NULL, updated_at=now() WHERE id=$1`, id, status, msg); err != nil {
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
	tmp, err := os.CreateTemp("", "tildoc-plugin-*")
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
		nd, err := s.AddDocumentVersion(ctx, p, d.id, tmp, "plugin")
		if skip(err) {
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

// PluginInfo is one installed plugin as admins see it.
type PluginInfo struct {
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	Builtin         bool     `json:"builtin"`
	Access          string   `json:"access"`
	Changes         []string `json:"changes"`
	Mode            string   `json:"mode"` // builtin | poll | push
	Enabled         bool     `json:"enabled"`
	Priority        int      `json:"priority"`
	SpacesMayOptOut bool     `json:"spaces_may_opt_out"`
}

// ListPlugins lists the installed plugins.
func (s *Service) ListPlugins(ctx context.Context, p *Principal) ([]PluginInfo, error) {
	if err := requireInst(p, InstPlugins); err != nil {
		return nil, err
	}
	out := []PluginInfo{}
	for _, m := range s.Plugins.List() {
		i := PluginInfo{Name: m.Name, Version: m.Version, Builtin: m.Builtin, Access: m.Access, Changes: m.Changes, Mode: "poll"}
		if m.Builtin {
			i.Mode = "builtin"
		} else if m.URL != "" {
			i.Mode = "push"
		}
		if err := s.DB.QueryRow(ctx, `SELECT enabled, priority, spaces_may_opt_out FROM instance_plugins WHERE plugin=$1`, m.Name).
			Scan(&i.Enabled, &i.Priority, &i.SpacesMayOptOut); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Priority < out[b].Priority })
	return out, nil
}

// PluginUpdate changes the server's settings for a plugin; nil stays.
type PluginUpdate struct {
	Enabled         *bool `json:"enabled"`
	Priority        *int  `json:"priority"`
	SpacesMayOptOut *bool `json:"spaces_may_opt_out"`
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
		if _, err := tx.Exec(ctx, `UPDATE instance_plugins SET enabled=coalesce($2, enabled), priority=coalesce($3, priority),
			spaces_may_opt_out=coalesce($4, spaces_may_opt_out), updated_at=now() WHERE plugin=$1`, name, u.Enabled, u.Priority, u.SpacesMayOptOut); err != nil {
			return err
		}
		if err := s.audit(ctx, tx, p, "plugin.update", "plugin", name, "", map[string]any{"enabled": u.Enabled, "priority": u.Priority, "spaces_may_opt_out": u.SpacesMayOptOut}); err != nil {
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
	m, ok := s.Plugins.Get(name)
	if !ok {
		return 0, errf(ErrNotFound, "no such plugin")
	}
	n := 0
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE blob_steps SET status='pending', error='', attempts=0, lease_until=NULL, updated_at=now()
			WHERE plugin=$1 AND status <> 'waiting' RETURNING encode(sha256,'hex')`, name)
		if err != nil {
			return err
		}
		shas, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		n = len(shas)
		if m.Builtin {
			for _, sha := range shas {
				if err := enqueueStep(ctx, tx, sha, name, true); err != nil {
					return err
				}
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
		if !optOut && tag.RowsAffected() > 0 && plugin == PluginOCR {
			return s.requeueOCRTx(ctx, tx, spaceID)
		}
		return nil
	})
}

// requeueOCRTx: what OCR left out in this space can run now.
func (s *Service) requeueOCRTx(ctx context.Context, tx pgx.Tx, spaceID string) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT encode(v.sha256, 'hex') FROM document_versions v
		JOIN documents d ON d.id = v.document_id JOIN blob_ocr bp ON bp.sha256 = v.sha256
		WHERE d.space_id = $1 AND bp.status = 'done' AND bp.kind IN ('pdf-scanned', 'pdf-mixed', 'pdf-ocred')`, spaceID)
	if err != nil {
		return err
	}
	shas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, sha := range shas {
		if err := enqueueProcess(ctx, tx, sha, true); err != nil {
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
