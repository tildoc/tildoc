package worker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tildoc/tildoc/internal/core"
	"github.com/tildoc/tildoc/internal/testutil"
	"github.com/tildoc/tildoc/internal/worker"
)

type fx struct {
	env *testutil.Env
	ctx context.Context
	p   *core.Principal
	sp  core.Space
	w   *worker.Worker
}

func newFx(t *testing.T) *fx {
	env := testutil.New(t)
	ctx := context.Background()
	env.Svc.SetupAdmin(ctx, "alice", "alicepass", "")
	p, _ := env.Svc.Authenticate(ctx, "alice", "alicepass")
	p.Via = "session"
	p.Inst = core.InstCap(^uint16(0))
	sps, _ := env.Svc.ListSpaces(ctx, p)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if os.Getenv("TILDOC_TEST_LOG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return &fx{env: env, ctx: ctx, p: p, sp: sps[0], w: worker.New(env.Svc, log)}
}

func (f *fx) put(t *testing.T, path string, data []byte) *core.FileInfo {
	t.Helper()
	segs, _ := core.SplitPath(path)
	res, err := f.env.Svc.PutFile(f.ctx, f.p, f.sp.ID, segs, bytes.NewReader(data), core.PutOptions{CreateParents: true})
	if err != nil {
		t.Fatal(err)
	}
	return res.File
}

// drain runs jobs until the queue is empty.
func (f *fx) drain(t *testing.T) {
	t.Helper()
	for i := 0; i < 100 && f.w.RunOne(f.ctx); i++ {
	}
}

func TestJobRetryAndMaintenance(t *testing.T) {
	f := newFx(t)
	if err := core.Enqueue(f.ctx, f.env.Pool, core.JobTransfer, map[string]any{"id": "not-a-uuid"}, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.env.Pool.Exec(f.ctx, `UPDATE jobs SET max_attempts=2`)
	f.w.RunOne(f.ctx)
	var status string
	var attempts int
	f.env.Pool.QueryRow(f.ctx, `SELECT status, attempts FROM jobs WHERE kind='transfer'`).Scan(&status, &attempts)
	if status != "queued" || attempts != 1 {
		t.Fatalf("after first failure: %s %d", status, attempts)
	}
	f.env.Pool.Exec(f.ctx, `UPDATE jobs SET run_after=now() WHERE kind='transfer'`)
	f.w.RunOne(f.ctx)
	f.env.Pool.QueryRow(f.ctx, `SELECT status, attempts FROM jobs WHERE kind='transfer'`).Scan(&status, &attempts)
	if status != "failed" || attempts != 2 {
		t.Fatalf("after max attempts: %s %d", status, attempts)
	}
	st, err := f.env.Svc.AdminStats(f.ctx, f.p)
	if err != nil || len(st.FailedJobs) != 1 {
		t.Fatalf("stats: %+v %v", st, err)
	}
	// purge job enqueues gc
	fi := f.put(t, "/x.txt", []byte("x"))
	f.env.Svc.DeleteLink(f.ctx, f.p, fi.LinkID)
	f.env.Pool.Exec(f.ctx, `UPDATE documents SET deleted_at = now() - interval '400 days'`)
	core.Enqueue(f.ctx, f.env.Pool, core.JobPurgeTrash, map[string]any{}, core.JobPurgeTrash, time.Time{})
	f.drain(t)
	var docs int
	f.env.Pool.QueryRow(f.ctx, `SELECT count(*) FROM documents`).Scan(&docs)
	if docs != 0 {
		t.Fatalf("documents after purge: %d", docs)
	}
	// stale running job reclaimed
	f.env.Pool.Exec(f.ctx, `DELETE FROM jobs`)
	core.Enqueue(f.ctx, f.env.Pool, core.JobGCBlobs, map[string]any{}, "", time.Time{})
	f.env.Pool.Exec(f.ctx, `UPDATE jobs SET status='running', locked_at=now() - interval '2 hours' WHERE kind='gc_blobs'`)
	if n, _ := f.env.Svc.ReclaimStaleJobs(f.ctx, time.Hour); n != 1 {
		t.Fatalf("reclaim: %d", n)
	}
	_ = json.Valid
}

func TestWorkerRunLoop(t *testing.T) {
	f := newFx(t)
	f.w.PollInterval = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { f.w.Run(ctx); close(done) }()
	if err := core.Enqueue(f.ctx, f.env.Pool, core.JobGCBlobs, map[string]any{}, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var status string
		f.env.Pool.QueryRow(f.ctx, `SELECT status FROM jobs WHERE kind='gc_blobs' ORDER BY created_at LIMIT 1`).Scan(&status)
		if status == "done" {
			cancel()
			<-done
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	t.Fatal("worker loop did not process the job")
}

func TestHandOverToPlugin(t *testing.T) {
	f := newFx(t)
	got := make(chan core.StepJob, 1)
	var file, text string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/settings" {
			_, _ = w.Write([]byte(`{"settings":[{"key":"k","type":"bool","default":true}]}`))
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		var j core.StepJob
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			switch p.FormName() {
			case "job":
				_ = json.Unmarshal(b, &j)
			case "file":
				file = string(b)
			case "text":
				text = string(b)
			}
		}
		w.WriteHeader(http.StatusAccepted)
		got <- j
	}))
	t.Cleanup(ts.Close)
	if err := f.env.Svc.Plugins.Register(core.PluginManifest{Name: "push", Priority: 10, Access: core.AccessOpen, URL: ts.URL, NeedsText: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.env.Svc.SyncPlugins(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.Pool.Exec(f.ctx, `UPDATE instance_plugins SET enabled=true WHERE plugin='push'`); err != nil {
		t.Fatal(err)
	}
	r, err := f.env.Svc.PutFile(f.ctx, f.p, f.sp.ID, []string{"p.txt"}, strings.NewReader("pushed"), core.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.env.Svc.StoreText(f.ctx, r.File.SHA256, "x", "the text"); err != nil {
		t.Fatal(err)
	}
	f.w.PushOnce(f.ctx)
	select {
	case j := <-got:
		if j.Plugin != "push" || j.ReplyToken == "" || file != "pushed" || text != "the text" {
			t.Fatalf("job %+v file %q text %q", j, file, text)
		}
		if p, err := f.env.Svc.AuthorizeStep(f.ctx, j.ID, j.ReplyToken); err != nil || p != "push" {
			t.Fatalf("%q %v", p, err)
		}
	default:
		t.Fatal("no job handed over")
	}
	var defs string
	f.env.Pool.QueryRow(f.ctx, `SELECT setting_defs::text FROM instance_plugins WHERE plugin='push'`).Scan(&defs)
	if !strings.Contains(defs, `"k"`) {
		t.Fatalf("settings %s", defs)
	}
}
