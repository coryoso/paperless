package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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
	state := p.runs.open(runID, "")
	state.publish(progressEvent("prepare", "queued", "Reprocessing queued; results will return to Review.", 6))
	p.persistRun(state, job.ID)
	p.notifyDashboard()
	p.wakeQueue()
	p.removeSupersededCopies(ctx, job, inputPath)
	_ = p.store.Queries.AddEvent(ctx, sqlc.AddEventParams{JobID: job.ID, CreatedAt: db.Now(), Level: "info", Message: "reprocessing requested"})
	return runID, nil
}

// removeSupersededCopies deletes what earlier attempts stored for a document once
// inputPath has replaced it. job is the record from before the reset. The raw
// original and archived files are kept. The caller holds processingMu.
func (p *Processor) removeSupersededCopies(ctx context.Context, job sqlc.Job, inputPath string) {
	roots := []string{p.cfg.Paths.Processing, p.cfg.Paths.Review, p.cfg.Paths.Duplicates}
	copies, err := p.namedCopies(context.WithoutCancel(ctx), job, roots...)
	if err != nil {
		slog.Warn("could not find all superseded copies", "job", job.ID, "error", err)
	}
	copies = append(copies, jobArtifact{path: job.CurrentPath, roots: roots})
	// A job that stopped before ingestion moved its source can still be in the
	// watched inbox. A newer scan may have taken over that filename.
	if sameContent(job.CurrentPath, inputPath) {
		copies = append(copies, jobArtifact{path: job.CurrentPath, roots: []string{p.cfg.Paths.Inbox}})
	}
	for _, artifact := range copies {
		path, err := validateJobArtifact(artifact)
		if err != nil || path == "" || sameFile(path, inputPath) || sameFile(path, job.FinalPath) {
			continue // Files outside these folders, such as archived ones, stay.
		}
		if err := p.removeStoredCopy(path); err != nil {
			slog.Warn("could not remove superseded copy", "job", job.ID, "path", path, "error", err)
		}
	}
}

// namedCopies finds the files in the given folders that processing named after
// job. The database only knows the latest one.
func (p *Processor) namedCopies(ctx context.Context, job sqlc.Job, folders ...string) ([]jobArtifact, error) {
	if len(job.ID) < 8 {
		return nil, nil
	}
	prefix := job.ID[:8] + "__"
	// Names contain only the start of the ID. If another document shares it,
	// accept only exact copies of this document's original.
	var shared bool
	if err := p.store.Conn().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE id != ? AND substr(id, 1, 8) = ?)`, job.ID, job.ID[:8]).Scan(&shared); err != nil {
		return nil, err
	}
	var copies []jobArtifact
	var errs error
	for _, folder := range folders {
		entries, err := os.ReadDir(folder)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = errors.Join(errs, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if timestamp, rest, ok := strings.Cut(name, "__"); ok {
				if _, err := time.Parse(copyTimeFormat, timestamp); err == nil {
					name = rest
				}
			}
			if entry.IsDir() || !strings.HasPrefix(name, prefix) {
				continue
			}
			path := filepath.Join(folder, entry.Name())
			if shared {
				if hash, err := sha256File(path); err != nil || hash != job.FileHash {
					continue
				}
			}
			copies = append(copies, jobArtifact{path: path, roots: []string{folder}})
		}
	}
	return copies, errs
}

// removeStoredCopy also removes the folder that an upload or restored input had
// to itself.
func (p *Processor) removeStoredCopy(path string) error {
	if err := removeJobArtifact(path, false); err != nil {
		return err
	}
	if uploads, err := filepath.Abs(filepath.Join(p.cfg.Paths.Processing, "uploads")); err == nil && filepath.Dir(filepath.Dir(path)) == uploads {
		_ = os.Remove(filepath.Dir(path)) // Fails if it is not empty.
	}
	return nil
}

func sameFile(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func sameContent(a, b string) bool {
	hashA, errA := sha256File(a)
	hashB, errB := sha256File(b)
	return errA == nil && errB == nil && hashA == hashB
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
