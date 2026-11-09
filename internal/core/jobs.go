package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/tildoc/tildoc/internal/db"
)

// Job kinds.
const (
	JobProcessStep = "process_step"
	JobPurgeTrash  = "purge_trash"
	JobGCBlobs     = "gc_blobs"
)

// Enqueue inserts a job. With a dedup key, an identical queued/running job
// suppresses the insert.
func Enqueue(ctx context.Context, q db.Querier, kind string, payload any, dedupKey string, runAfter time.Time) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if runAfter.IsZero() {
		runAfter = time.Now()
	}
	var dk *string
	if dedupKey != "" {
		dk = &dedupKey
	}
	_, err = q.Exec(ctx, `INSERT INTO jobs(kind, payload, dedup_key, run_after) VALUES($1,$2,$3,$4)
		ON CONFLICT (dedup_key) WHERE status IN ('queued','running') DO NOTHING`, kind, b, dk, runAfter)
	return err
}

// ProcessPayload is the payload of JobProcessStep.
type ProcessPayload struct {
	SHA256 string `json:"sha256"`
	Plugin string `json:"plugin"`
	Force  bool   `json:"force,omitempty"`
}

func enqueueStep(ctx context.Context, q db.Querier, shaHex, plugin string, force bool) error {
	return Enqueue(ctx, q, JobProcessStep, ProcessPayload{SHA256: shaHex, Plugin: plugin, Force: force}, JobProcessStep+":"+plugin+":"+shaHex, time.Time{})
}

// enqueueProcess runs tildoc's own OCR plugin for content again.
func enqueueProcess(ctx context.Context, q db.Querier, shaHex string, force bool) error {
	return enqueueStep(ctx, q, shaHex, PluginOCR, force)
}
