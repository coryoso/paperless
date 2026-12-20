package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"paperless/internal/db"
	"paperless/internal/db/sqlc"
)

// retryJob restarts the existing record, bypassing ingestion's duplicate check.
// The dashboard workers also run in serve-only mode, without an inbox watcher.
func (p *Processor) retryJob(ctx context.Context, jobID string) (string, error) {
	if !isSafeID(jobID) {
		return "", errors.New("invalid document ID")
	}
	if p.cfg.NeedsSetup() {
		return "", errors.New("finish setup before reprocessing documents")
	}
	p.processingMu.Lock()
	defer p.processingMu.Unlock()
	if attempt := p.activeJobs[jobID]; attempt != nil {
		attempt.cancel()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-attempt.done:
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", errors.New("previous processing is still stopping; try again shortly")
		}
	}
	job, err := p.store.Queries.GetJob(ctx, jobID)
	if err != nil {
		return "", err
	}
	if job.Status == StatusRejected {
		return "", errors.New("deleted documents cannot be reprocessed")
	}
	source := job.RawPath
	if source == "" {
		source = job.CurrentPath
	}
	if source == "" {
		return "", errors.New("document has no source file to reprocess")
	}
	inputPath, err := p.restoreInput(job, source)
	if err != nil {
		return "", err
	}
	runID := randomID()
	if err := p.resetJob(ctx, job.ID, inputPath, &db.QueuedWork{JobID: job.ID, RunID: runID, Reprocess: true}); err != nil {
		_ = os.RemoveAll(filepath.Dir(inputPath))
		return "", err
	}
	p.removeSupersededInputs(ctx, job)
	p.notifyDashboard()
	p.runs.open(runID, "").publish(progressEvent("prepare", "queued", "Reprocessing queued; results will return to Review.", 6))
	p.wakeQueue()
	// A job interrupted before ingestion moved its source can still be in the
	// watched inbox. Its replacement is now safely queued outside that folder.
	if inboxSource, err := validateJobArtifact(jobArtifact{path: job.CurrentPath, roots: []string{p.cfg.Paths.Inbox}}); err == nil && inboxSource != "" {
		if err := removeJobArtifact(inboxSource, false); err != nil {
			slog.Warn("could not remove superseded inbox input", "job", job.ID, "error", err)
		}
	}
	_ = p.store.Queries.AddEvent(ctx, sqlc.AddEventParams{JobID: job.ID, CreatedAt: db.Now(), Level: "info", Message: "reprocessing requested"})
	return runID, nil
}

// restoreInput copies a preserved source into a fresh input folder.
func (p *Processor) restoreInput(job sqlc.Job, source string) (string, error) {
	inputDir := filepath.Join(p.cfg.Paths.Processing, "uploads", randomID())
	if err := os.MkdirAll(inputDir, 0700); err != nil {
		return "", err
	}
	inputPath := filepath.Join(inputDir, safeInputName(job.SourceFilename))
	if err := copyFile(source, inputPath); err != nil {
		_ = os.RemoveAll(inputDir)
		return "", fmt.Errorf("read original document: %w", err)
	}
	return inputPath, nil
}

// resetJob clears generated OCR artifacts so pages from an earlier attempt
// cannot leak into the new preview. The raw original and existing archive file
// are kept. When work is set, it replaces the document's queued work.
func (p *Processor) resetJob(ctx context.Context, jobID, inputPath string, work *db.QueuedWork) error {
	p.blocksMu.Lock()
	defer p.blocksMu.Unlock()
	p.pagesMu.Lock()
	defer p.pagesMu.Unlock()
	if err := os.RemoveAll(filepath.Join(p.cfg.Paths.Processing, jobID)); err != nil {
		return err
	}
	if _, err := p.store.Conn().ExecContext(ctx, "DELETE FROM document_pages WHERE job_id=?", jobID); err != nil {
		return err
	}
	return p.store.ResetJobForReprocessing(ctx, jobID, inputPath, work)
}
