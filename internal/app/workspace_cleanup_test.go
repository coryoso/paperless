package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"paperless/internal/config"
	"paperless/internal/db"
	"paperless/internal/ocr"
	"paperless/internal/progress"
)

func writeCleanupFile(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("original image"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func requireFiles(t *testing.T, want bool, paths ...string) {
	t.Helper()
	for _, path := range paths {
		_, err := os.Stat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if (err == nil) != want {
			t.Errorf("exists(%s) = %v, want %v", path, err == nil, want)
		}
	}
}

// writeOCRWorkspace creates the page files, split by whether they are kept.
func writeOCRWorkspace(t *testing.T, workDir string) (kept, dropped []string) {
	t.Helper()
	for _, name := range []string{"cleaned/page-0001.png", "ocr/page-0001.tsv", "ocr/page-0001.txt"} {
		kept = append(kept, writeCleanupFile(t, filepath.Join(workDir, name)))
	}
	for _, name := range []string{"rendered/page-1.png", "ocr/page-0001.pdf"} {
		dropped = append(dropped, writeCleanupFile(t, filepath.Join(workDir, name)))
	}
	return kept, dropped
}

func cleanupJob(t *testing.T, p *Processor, id, status, raw, current string) {
	t.Helper()
	createReprocessTestJob(t, p, id)
	if _, err := p.store.Conn().ExecContext(t.Context(), `UPDATE jobs SET status=?, raw_path=?, current_path=? WHERE id=?`, status, raw, current, id); err != nil {
		t.Fatal(err)
	}
}

func TestProcessingReprocessingAndDeletingLeaveNoInputs(t *testing.T) {
	p := reprocessTestProcessor(t)
	var kept, dropped []string
	mergePages := p.processOCR
	p.processOCR = func(ctx context.Context, cfg config.Config, input, workDir string, reporter progress.Reporter) (ocr.Result, error) {
		kept, dropped = writeOCRWorkspace(t, workDir)
		return mergePages(ctx, cfg, input, workDir, reporter)
	}
	id := "cleanup1-job"
	input := createReprocessTestJob(t, p, id)
	if err := p.processCreatedJob(t.Context(), processingWork{QueuedWork: db.QueuedWork{JobID: id}, inputPath: input, scanTime: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		inputs, err := p.processingInputs()
		if err != nil || len(inputs) != 0 {
			t.Errorf("inputs left = %v, err = %v", inputs, err)
		}
		requireFiles(t, true, kept...)
		requireFiles(t, false, dropped...)
		uploads, _ := filepath.Glob(filepath.Join(p.cfg.Paths.Processing, "uploads", "*"))
		if len(uploads) != 0 {
			t.Errorf("upload folders left = %v", uploads)
		}
		job, err := p.store.Queries.GetJob(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		requireFiles(t, true, job.RawPath, job.CurrentPath, job.TextPath)
	}
	check()

	// An input left by an earlier version goes when the document is reprocessed.
	old := writeCleanupFile(t, filepath.Join(p.cfg.Paths.Processing, "20260101-000000__cleanup1__scan.png"))
	if _, err := p.retryJob(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	requireFiles(t, false, old)
	// Retrying while queued must not leave the superseded upload behind.
	if _, err := p.retryJob(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	runReprocessWork(t, p)
	check()

	writeCleanupFile(t, old)
	other := writeCleanupFile(t, filepath.Join(p.cfg.Paths.Processing, "20260101-000000__another1__scan.png"))
	if err := p.RejectJob(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	requireFiles(t, false, old)
	requireFiles(t, true, other)
}

func TestResumingInterruptedWorkRemovesOldInput(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "resumed1-job"})
	normalOCR := p.processOCR
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	p.processOCR = func(ctx context.Context, _ config.Config, _, _ string, _ progress.Reporter) (ocr.Result, error) {
		stop()
		<-ctx.Done()
		return ocr.Result{}, ctx.Err()
	}
	if err := p.processQueue(ctx, false); err != nil {
		t.Fatal(err)
	}
	if inputs, _ := p.processingInputs(); len(inputs) != 1 {
		t.Fatalf("interrupted input was not kept: %v", inputs)
	}
	p = restartProcessor(t, p)
	// The interrupted document is still queued, so startup must not touch it.
	if err := p.cleanProcessingLeftovers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if inputs, _ := p.processingInputs(); len(inputs) != 1 {
		t.Fatalf("startup removed an unfinished input: %v", inputs)
	}
	p.processOCR = normalOCR
	drainQueue(t, p)
	job := assertJobStatus(t, p, "resumed1-job", StatusNeedsReview)
	requireFiles(t, true, job.RawPath, job.CurrentPath)
	if inputs, _ := p.processingInputs(); len(inputs) != 0 {
		t.Fatalf("inputs left after resuming: %v", inputs)
	}
}

func TestFailedOCRKeepsInput(t *testing.T) {
	p := reprocessTestProcessor(t)
	p.processOCR = func(context.Context, config.Config, string, string, progress.Reporter) (ocr.Result, error) {
		return ocr.Result{}, errors.New("OCR failed")
	}
	input := createReprocessTestJob(t, p, "failed-ocr")
	if err := p.processCreatedJob(t.Context(), processingWork{QueuedWork: db.QueuedWork{JobID: "failed-ocr"}, inputPath: input, scanTime: time.Now()}, nil); err == nil {
		t.Fatal("OCR failure was not reported")
	}
	job, err := p.store.Queries.GetJob(t.Context(), "failed-ocr")
	if err != nil {
		t.Fatal(err)
	}
	requireFiles(t, true, job.CurrentPath, job.RawPath)
}

func TestStartupCleanupOnlyTouchesFinishedDocuments(t *testing.T) {
	p := reprocessTestProcessor(t)
	processing := p.cfg.Paths.Processing
	raw := writeCleanupFile(t, filepath.Join(p.cfg.Paths.Raw, "scan.png"))
	missingRaw := filepath.Join(p.cfg.Paths.Raw, "missing.png")
	var keep, drop []string
	for _, test := range []struct {
		id, status, raw string
		dropPages, drop bool
	}{
		{"archived-1", StatusArchived, raw, true, true},
		{"reviewed-1", StatusNeedsReview, raw, true, true},
		{"noraw-archived", StatusArchived, missingRaw, true, false},
		{"emptyraw-archived", StatusArchived, "", true, false},
		{"failed-12", StatusFailed, raw, false, false},
		{"received-1", StatusReceived, raw, false, false},
		{"processing-1", StatusProcessing, raw, false, false},
		{"classified-1", StatusClassified, raw, false, false},
		// These share an ID prefix, so the unfinished one protects the input.
		{"sharedid-a", StatusArchived, raw, true, false},
		{"sharedid-b", StatusProcessing, raw, false, false},
	} {
		cleanupJob(t, p, test.id, test.status, test.raw, "")
		pages, intermediates := writeOCRWorkspace(t, filepath.Join(processing, test.id))
		keep = append(keep, pages...)
		input := writeCleanupFile(t, filepath.Join(processing, "20260101-000000__"+test.id[:8]+"__scan.png"))
		if test.dropPages {
			drop = append(drop, intermediates...)
		} else {
			keep = append(keep, intermediates...)
		}
		if test.drop {
			drop = append(drop, input)
		} else {
			keep = append(keep, input)
		}
	}
	inUse := filepath.Join(processing, "20260101-000000__currentx__scan.png")
	cleanupJob(t, p, "currentx-1", StatusNeedsReview, raw, inUse)
	keep = append(keep, writeCleanupFile(t, inUse),
		writeCleanupFile(t, filepath.Join(processing, "20260101-000000__unknown1__scan.png")),
		writeCleanupFile(t, filepath.Join(processing, "my-notes.pdf")),
		writeCleanupFile(t, filepath.Join(processing, "uploads", "queued", "scan.png")),
		writeCleanupFile(t, filepath.Join(processing, "dry-run", "running", "scan.png")))
	empty := filepath.Join(processing, "uploads", "finished")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(processing, "dry-run", "stale")
	writeCleanupFile(t, filepath.Join(stale, "scan.png"))
	old := time.Now().Add(-2 * staleDryRunAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	drop = append(drop, empty, stale)

	if err := p.cleanProcessingLeftovers(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireFiles(t, true, keep...)
	requireFiles(t, false, drop...)
}

func TestDryRunRemovesWorkspaceOnFailure(t *testing.T) {
	cfg := testServerConfig(t.TempDir())
	cfg.LLM.Enabled = false
	input := writeCleanupFile(t, filepath.Join(t.TempDir(), "not-an-image.png"))
	if _, err := DryRunFile(t.Context(), cfg, input); err == nil {
		t.Fatal("invalid image accepted")
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Paths.Processing, "dry-run"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("dry-run workspaces = %v, err = %v", entries, err)
	}
}
