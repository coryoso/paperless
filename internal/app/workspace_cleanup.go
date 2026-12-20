package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"paperless/internal/db/sqlc"
)

// A CLI dry run can overlap with a service start, so only old ones are stale.
const staleDryRunAge = 24 * time.Hour

// Working inputs are named <date>-<time>__<first 8 ID characters>__<source name>.
var processingInputName = regexp.MustCompile(`^\d{8}-\d{6}__(.{8})__.`)

// removeOCRIntermediates deletes page renders and single-page PDFs, which are
// unused once the pages are merged. Cleaned pages, TSV and text stay because
// the overlay, blank detection and block editing read them.
func (p *Processor) removeOCRIntermediates(jobID string) error {
	if !isSafeID(jobID) {
		return errors.New("invalid document ID")
	}
	workDir := filepath.Join(p.cfg.Paths.Processing, jobID)
	err := os.RemoveAll(filepath.Join(workDir, "rendered"))
	entries, readErr := os.ReadDir(filepath.Join(workDir, "ocr"))
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		err = errors.Join(err, readErr)
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && filepath.Ext(entry.Name()) == ".pdf" {
			err = errors.Join(err, removeJobArtifact(filepath.Join(workDir, "ocr", entry.Name()), false))
		}
	}
	return err
}

// removeEmptyUploadDir removes the per-run folder around an upload or reprocess
// input. os.Remove refuses to delete it while it still holds a file.
func (p *Processor) removeEmptyUploadDir(inputPath string) {
	dir := filepath.Dir(inputPath)
	if filepath.Dir(dir) == filepath.Join(p.cfg.Paths.Processing, "uploads") {
		_ = os.Remove(dir)
	}
}

// processingInputs groups the working inputs by the ID prefix in their names.
func (p *Processor) processingInputs() (map[string][]string, error) {
	entries, err := os.ReadDir(p.cfg.Paths.Processing)
	if err != nil {
		return nil, err
	}
	inputs := map[string][]string{}
	for _, entry := range entries {
		match := processingInputName.FindStringSubmatch(entry.Name())
		if match != nil && entry.Type().IsRegular() {
			inputs[match[1]] = append(inputs[match[1]], filepath.Join(p.cfg.Paths.Processing, entry.Name()))
		}
	}
	return inputs, nil
}

// removeJobInputs deletes the working inputs left by every attempt at a job.
// Names only hold an ID prefix, so nothing is removed if another job shares it.
func (p *Processor) removeJobInputs(ctx context.Context, jobID string) error {
	if !isSafeID(jobID) {
		return errors.New("invalid document ID")
	}
	var shared int
	if err := p.store.Conn().QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE id != ? AND substr(id, 1, 8) = ?`, jobID, jobID[:8]).Scan(&shared); err != nil {
		return err
	}
	if shared != 0 {
		return nil
	}
	inputs, err := p.processingInputs()
	if err != nil {
		return err
	}
	for _, path := range inputs[jobID[:8]] {
		err = errors.Join(err, removeJobArtifact(path, false))
	}
	return err
}

// removeSupersededInputs deletes the inputs of earlier attempts once the job
// points to a restored one. It takes the job as it was before that change.
func (p *Processor) removeSupersededInputs(ctx context.Context, previous sqlc.Job) {
	uploads := filepath.Join(p.cfg.Paths.Processing, "uploads")
	if path, err := validateJobArtifact(jobArtifact{path: previous.CurrentPath, roots: []string{uploads}}); err == nil && path != "" {
		logCleanup(removeJobArtifact(path, false), previous.ID)
		p.removeEmptyUploadDir(path)
	}
	logCleanup(p.removeJobInputs(ctx, previous.ID), previous.ID)
}

// cleanProcessingLeftovers removes files that finished work no longer needs. It
// must run before the workers start: a job reprocessed meanwhile would otherwise
// still look finished here. Unfinished and failed jobs keep all their files.
func (p *Processor) cleanProcessingLeftovers(ctx context.Context) error {
	jobs, err := p.store.Queries.ListAllJobs(ctx)
	if err != nil {
		return err
	}
	inputs, err := p.processingInputs()
	if err != nil {
		return err
	}
	byPrefix := map[string][]sqlc.Job{}
	current := map[string]bool{}
	for _, job := range jobs {
		current[job.CurrentPath] = true
		if !isSafeID(job.ID) {
			continue
		}
		byPrefix[job.ID[:8]] = append(byPrefix[job.ID[:8]], job)
		if job.Status == StatusArchived || job.Status == StatusNeedsReview {
			err = errors.Join(err, p.removeOCRIntermediates(job.ID))
		}
	}
	for prefix, paths := range inputs {
		if !inputsDisposable(byPrefix[prefix]) {
			continue
		}
		for _, path := range paths {
			if !current[path] {
				err = errors.Join(err, removeJobArtifact(path, false))
			}
		}
	}
	uploads, uploadsErr := os.ReadDir(filepath.Join(p.cfg.Paths.Processing, "uploads"))
	if uploadsErr != nil && !errors.Is(uploadsErr, os.ErrNotExist) {
		err = errors.Join(err, uploadsErr)
	}
	for _, entry := range uploads {
		if entry.IsDir() {
			p.removeEmptyUploadDir(filepath.Join(p.cfg.Paths.Processing, "uploads", entry.Name(), "input"))
		}
	}
	dryRunDir := filepath.Join(p.cfg.Paths.Processing, "dry-run")
	dryRuns, dryRunErr := os.ReadDir(dryRunDir)
	if dryRunErr != nil && !errors.Is(dryRunErr, os.ErrNotExist) {
		err = errors.Join(err, dryRunErr)
	}
	for _, entry := range dryRuns {
		info, infoErr := entry.Info()
		if infoErr == nil && entry.IsDir() && time.Since(info.ModTime()) > staleDryRunAge {
			err = errors.Join(err, os.RemoveAll(filepath.Join(dryRunDir, entry.Name())))
		}
	}
	return err
}

// inputsDisposable reports whether every job that could own an input is finished
// and still has its raw original, so the input is not the only copy.
func inputsDisposable(owners []sqlc.Job) bool {
	for _, job := range owners {
		if job.Status != StatusArchived && job.Status != StatusNeedsReview {
			return false
		}
		if info, err := os.Stat(job.RawPath); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return len(owners) != 0
}

// logCleanup reports a failed cleanup. Leftover files never fail a document.
func logCleanup(err error, jobID string) {
	if err != nil {
		slog.Warn("could not remove processing leftovers", "job", jobID, "error", err)
	}
}
