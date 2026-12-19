// Package worker runs background jobs: maintenance (trash purge, blob GC,
// upload cleanup), transfers, backups, and offering work to plugins.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tildoc/tildoc/internal/blob"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tildoc/tildoc/internal/core"
)

// Worker processes the job queue.
type Worker struct {
	Svc           *core.Service
	Log           *slog.Logger
	ID            string
	settingsMu    sync.Mutex
	settingsAsked map[string]time.Time
	// PushInterval is how often jobs are offered to plugins.
	PushInterval time.Duration
	// PollInterval is the fallback polling interval (NOTIFY wakes earlier).
	PollInterval time.Duration
	// MaintenanceInterval controls periodic maintenance jobs.
	MaintenanceInterval time.Duration
}

// New creates a worker.
func New(svc *core.Service, log *slog.Logger) *Worker {
	host, _ := os.Hostname()
	return &Worker{
		Svc: svc, Log: log, ID: host + "-" + strconv.Itoa(os.Getpid()),
		PushInterval:        2 * time.Second,
		settingsAsked:       map[string]time.Time{},
		PollInterval:        5 * time.Second,
		MaintenanceInterval: 15 * time.Minute,
	}
}

// Run processes jobs until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	w.Log.Info("worker started", "id", w.ID, "concurrency", w.Svc.Cfg.WorkerConcurrency)
	go w.pushLoop(ctx)
	wakes := make([]chan struct{}, w.Svc.Cfg.WorkerConcurrency)
	for i := range wakes {
		wakes[i] = make(chan struct{}, 1)
	}
	go w.listen(ctx, func() { wakeAll(wakes) })
	go w.maintenance(ctx)

	var wg sync.WaitGroup
	for _, wake := range wakes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(w.PollInterval)
			defer t.Stop()
			for {
				for ctx.Err() == nil && w.RunOne(ctx) {
				}
				select {
				case <-ctx.Done():
					return
				case <-wake:
				case <-t.C:
				}
			}
		}()
	}
	wg.Wait()
	return nil
}

// wakeAll tells every loop once to look for work. A loop never passes a
// wake-up on: that made idle loops wake each other without end.
func wakeAll(wakes []chan struct{}) {
	for _, c := range wakes {
		select {
		case c <- struct{}{}:
		default: // already woken
		}
	}
}

// listen wakes workers on new jobs via LISTEN/NOTIFY.
func (w *Worker) listen(ctx context.Context, signal func()) {
	for ctx.Err() == nil {
		conn, err := w.Svc.DB.Acquire(ctx)
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		if _, err := conn.Exec(ctx, "LISTEN tildoc_jobs"); err != nil {
			conn.Release()
			time.Sleep(time.Second)
			continue
		}
		for {
			if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
				break
			}
			signal()
		}
		conn.Conn().Close(context.Background())
		conn.Release()
	}
}

func (w *Worker) maintenance(ctx context.Context) {
	tick := func() {
		logErr := func(what string, err error) {
			if err != nil && ctx.Err() == nil {
				w.Log.Warn("maintenance: "+what, "err", err)
			}
		}
		logErr("queue trash purge", core.Enqueue(ctx, w.Svc.DB, core.JobPurgeTrash, map[string]any{}, core.JobPurgeTrash, time.Time{}))
		if n, err := w.Svc.ReclaimStaleJobs(ctx, w.Svc.Cfg.ProcessTimeout+5*time.Minute); err == nil && n > 0 {
			w.Log.Warn("reclaimed stale jobs", "count", n)
		}
		logErr("prune jobs", w.Svc.PruneJobs(ctx, 7*24*time.Hour))
		logErr("prune edit leases", w.Svc.PruneEditLeases(ctx))
		logErr("prune sessions", w.Svc.PruneSessions(ctx))
		logErr("prune share sessions", w.Svc.PruneShareSessions(ctx))
		logErr("prune sign-ins", w.Svc.PruneOAuthLogins(ctx))
		if n, err := w.Svc.ExpireOfficeSessions(ctx); err != nil {
			w.Log.Warn("expire office sessions", "err", err)
		} else if n > 0 {
			w.Log.Info("office sessions ended by lock expiry", "count", n)
		}
		if n, err := w.Svc.CleanupUploads(ctx, w.Svc.Cfg.MultipartMaxAge); err == nil && n > 0 {
			w.Log.Info("aborted stale multipart uploads", "count", n)
		}
	}
	tick()
	t := time.NewTicker(w.MaintenanceInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// RunOne claims and executes one job. Returns false if no job was due.
func (w *Worker) RunOne(ctx context.Context) bool {
	j, err := w.Svc.ClaimJob(ctx, w.ID)
	if err != nil {
		if ctx.Err() == nil {
			w.Log.Error("claim job", "err", err)
		}
		return false
	}
	if j == nil {
		return false
	}
	start := time.Now()
	jctx, cancel := context.WithTimeout(ctx, w.Svc.Cfg.ProcessTimeout)
	err = w.execute(jctx, j)
	cancel()
	if err != nil {
		w.Log.Warn("job failed", "id", j.ID, "kind", j.Kind, "attempt", j.Attempts, "err", err)
		if ferr := w.Svc.FailJob(context.Background(), j, err); ferr != nil {
			w.Log.Error("fail job", "err", ferr)
		}
		return true
	}
	w.Log.Debug("job done", "id", j.ID, "kind", j.Kind, "took", time.Since(start))
	if err := w.Svc.CompleteJob(context.Background(), j.ID); err != nil {
		w.Log.Error("complete job", "err", err)
	}
	return true
}

func (w *Worker) execute(ctx context.Context, j *core.Job) error {
	switch j.Kind {
	case core.JobPurgeTrash:
		n, err := w.Svc.PurgeExpired(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			w.Log.Info("purged expired trash", "documents", n)
		}
		return core.Enqueue(ctx, w.Svc.DB, core.JobGCBlobs, map[string]any{}, core.JobGCBlobs, time.Time{})
	case core.JobGCBlobs:
		n, ok, err := w.Svc.GCBlobs(ctx, nil)
		if err != nil {
			return err
		}
		if !ok { // an export or import holds the blobs: try again later
			return core.Enqueue(ctx, w.Svc.DB, core.JobGCBlobs, map[string]any{}, core.JobGCBlobs, time.Now().Add(5*time.Minute))
		}
		o, err := w.Svc.SweepOrphanFiles(ctx, 24*time.Hour)
		if n+o > 0 {
			w.Log.Info("blob gc", "deleted", n, "orphans", o)
		}
		return err
	case core.JobTransfer, core.JobBackup:
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return err
		}
		if j.Kind == core.JobTransfer {
			return w.Svc.RunTransfer(ctx, p.ID)
		}
		return w.Svc.RunBackup(ctx, p.ID)
	}
	return fmt.Errorf("unknown job kind %q", j.Kind)
}

// pushLoop offers work to the external plugins that have an address.
func (w *Worker) pushLoop(ctx context.Context) {
	t := time.NewTicker(w.PushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.PushOnce(ctx)
		}
	}
}

// PushOnce hands waiting jobs to the plugins, one goroutine per plugin.
func (w *Worker) PushOnce(ctx context.Context) {
	var wg sync.WaitGroup
	for _, m := range w.Svc.Plugins.List() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.pushPlugin(ctx, m)
		}()
	}
	wg.Wait()
}

func (w *Worker) pushPlugin(ctx context.Context, m core.PluginManifest) {
	w.settingsMu.Lock()
	due := time.Since(w.settingsAsked[m.Name]) > time.Minute
	w.settingsMu.Unlock()
	if due {
		w.askSettings(ctx, m)
	}
	jobs, err := w.Svc.ClaimSteps(ctx, m.Name, 0)
	if err != nil {
		w.Log.Error("claim plugin jobs", "plugin", m.Name, "err", err)
		return
	}
	for _, j := range jobs {
		busy, err := w.handOver(ctx, m, j)
		if err == nil {
			continue
		}
		if !busy {
			w.Log.Warn("hand job to plugin", "plugin", m.Name, "err", err)
		}
		if err := w.Svc.ReleaseStep(context.WithoutCancel(ctx), j.ID, busy); err != nil {
			w.Log.Error("release job", "err", err)
		}
		if busy {
			return // the rest would be turned away too
		}
	}
}

// pluginClient follows no redirects: a plugin can't send a file elsewhere.
var pluginClient = &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// handOver streams the job package to the plugin: job, text if it needs it, file.
func (w *Worker) handOver(ctx context.Context, m core.PluginManifest, j core.StepJob) (busy bool, err error) {
	sha, err := blob.ParseSHA256(j.SHA256)
	if err != nil {
		return false, err
	}
	f, err := w.Svc.OpenStepBlob(sha)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var text string
	if m.NeedsText {
		if text, err = w.Svc.StepInputText(ctx, sha); err != nil {
			return false, err
		}
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		pw.CloseWithError(func() error {
			meta, err := json.Marshal(j)
			if err != nil {
				return err
			}
			if err := mw.WriteField("job", string(meta)); err != nil {
				return err
			}
			if m.NeedsText {
				if err := mw.WriteField("text", text); err != nil {
					return err
				}
			}
			part, err := mw.CreateFormFile("file", "content")
			if err != nil {
				return err
			}
			if _, err := io.Copy(part, f); err != nil {
				return err
			}
			return mw.Close()
		}())
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.URL, "/")+"/jobs", pr)
	if err != nil {
		_ = pr.Close()
		return false, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := pluginClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusAccepted:
		return false, nil
	case http.StatusServiceUnavailable:
		return true, errors.New("busy")
	}
	return false, fmt.Errorf("status %d", resp.StatusCode)
}

// askSettings fetches what a plugin offers on the Administration page.
func (w *Worker) askSettings(ctx context.Context, m core.PluginManifest) {
	w.settingsMu.Lock()
	w.settingsAsked[m.Name] = time.Now()
	w.settingsMu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(m.URL, "/")+"/settings", nil)
	if err != nil {
		return
	}
	resp, err := pluginClient.Do(req)
	if err != nil {
		return // not up yet: asked again
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var b struct {
		Settings []core.SettingDef `json:"settings"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&b) != nil {
		return
	}
	if err := w.Svc.PublishPluginSettings(ctx, m.Name, b.Settings); err != nil {
		w.Log.Warn("plugin settings", "plugin", m.Name, "err", err)
	}
}
