package worker

import (
	"context"

	"github.com/tildoc/tildoc/internal/core"
)

// ocrStep is tildoc's own text extraction and OCR as a plugin.
type ocrStep struct{ p *Processor }

func (ocrStep) Manifest() core.PluginManifest { return core.OCRManifest() }

func (o ocrStep) Run(ctx context.Context, run core.StepRun) error {
	return o.p.Process(ctx, run.SHA256, run.Force)
}
