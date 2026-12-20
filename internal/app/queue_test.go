package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"paperless/internal/config"
	"paperless/internal/db"
	"paperless/internal/db/sqlc"
	"paperless/internal/ocr"
	"paperless/internal/progress"
)

// restartProcessor opens the same configuration again, as a new process would.
func restartProcessor(t *testing.T, p *Processor) *Processor {
	t.Helper()
	next, cleanup, err := newProcessor(t.Context(), p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	next.processOCR = p.processOCR
	return next
}

func queueTestJob(t *testing.T, p *Processor, work db.QueuedWork) string {
	t.Helper()
	input := filepath.Join(p.cfg.Paths.Inbox, work.JobID+".png")
	if err := os.WriteFile(input, []byte("original image"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(input)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := p.queueJob(t.Context(), work, input, info, nil); err != nil || !created {
		t.Fatalf("queue job: %v, %v", created, err)
	}
	return input
}

func expireLeases(t *testing.T, p *Processor) {
	t.Helper()
	if _, err := p.store.Conn().ExecContext(t.Context(), `UPDATE goqite SET timeout='2000-01-01T00:00:00.000Z'`); err != nil {
		t.Fatal(err)
	}
}

func drainQueue(t *testing.T, p *Processor) {
	t.Helper()
	if err := p.processQueue(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := p.store.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM goqite`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d messages left: %v", left, err)
	}
}

func assertJobStatus(t *testing.T, p *Processor, id, want string) sqlc.Job {
	t.Helper()
	job, err := p.store.Queries.GetJob(t.Context(), id)
	if err != nil || job.Status != want {
		t.Fatalf("job %s = %s (%s), want %s: %v", id, job.Status, job.Error, want, err)
	}
	return job
}

func TestQueuedWorkSurvivesRestart(t *testing.T) {
	p := reprocessTestProcessor(t)
	p.cfg.Service.FileStabilitySeconds = 0
	queueTestJob(t, p, db.QueuedWork{JobID: "queued-1234", RunID: "run-1", ClientID: "client-1"})
	p = restartProcessor(t, p)
	if count, err := p.queueInboxOnce(t.Context()); err != nil || count != 0 {
		t.Fatalf("queued file was ingested again: %d, %v", count, err)
	}
	drainQueue(t, p)
	assertJobStatus(t, p, "queued-1234", StatusNeedsReview)
	if state, ok := p.runs.get("run-1"); !ok || state.clientID != "client-1" || !state.done {
		t.Fatal("upload progress was not reported after the restart")
	}
}

func TestShutdownKeepsActiveWorkQueued(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "active-1234"})
	normalOCR := p.processOCR
	ctx, stop := context.WithCancel(t.Context())
	p.processOCR = func(ctx context.Context, _ config.Config, _, _ string, _ progress.Reporter) (ocr.Result, error) {
		stop()
		<-ctx.Done()
		return ocr.Result{}, ctx.Err()
	}
	// More restarts than the crash limit must not use up the document's attempts.
	for range 5 {
		if err := p.processQueue(ctx, false); err != nil {
			t.Fatal(err)
		}
		assertJobStatus(t, p, "active-1234", StatusProcessing)
		// Every restart restores the input from the raw copy.
		if inputs, err := filepath.Glob(filepath.Join(p.cfg.Paths.Processing, "*__active-1__*")); err != nil || len(inputs) != 1 {
			t.Fatalf("want only the current input, got %v, %v", inputs, err)
		}
		p = restartProcessor(t, p)
		ctx, stop = context.WithCancel(t.Context())
	}
	stop()
	p.processOCR = normalOCR
	drainQueue(t, p) // Released work is available without waiting for its lease.
	job := assertJobStatus(t, p, "active-1234", StatusNeedsReview)
	if raw, err := os.ReadDir(p.cfg.Paths.Raw); err != nil || len(raw) != 1 || job.Error != "" {
		t.Fatalf("resumed job = %+v, raw copies = %d, %v", job, len(raw), err)
	}
}

// Simulates a crash after each step that changes durable state.
func TestCrashedWorkResumesFromEveryStep(t *testing.T) {
	for _, status := range []string{StatusReceived, StatusCopyingRaw, StatusProcessing, StatusOCRComplete, StatusClassified} {
		for _, inputMoved := range []bool{false, true} {
			if status == StatusReceived && inputMoved {
				continue // The input only moves once a raw copy exists.
			}
			t.Run(status, func(t *testing.T) {
				p := reprocessTestProcessor(t)
				input := queueTestJob(t, p, db.QueuedWork{JobID: "crashed-1234", Inbox: true})
				takeQueuedWork(t, p)
				if status != StatusReceived {
					raw := filepath.Join(p.cfg.Paths.Raw, "raw.png")
					if err := copyFile(input, raw); err != nil {
						t.Fatal(err)
					}
					hash, err := sha256File(raw)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := p.store.RegisterRawCopy(t.Context(), sqlc.SetRawCopyParams{ID: "crashed-1234", RawPath: raw, FileHash: hash, Status: status, UpdatedAt: db.Now()}); !errors.Is(err, sql.ErrNoRows) {
						t.Fatal(err)
					}
				}
				if inputMoved {
					// A different scan has since arrived under the same name.
					if err := os.WriteFile(input, []byte("another document"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				p = restartProcessor(t, p)
				if work, err := p.store.ReceiveWork(t.Context()); err != nil || work != nil {
					t.Fatalf("leased work was delivered twice: %+v, %v", work, err)
				}
				expireLeases(t, p)
				drainQueue(t, p)
				assertJobStatus(t, p, "crashed-1234", StatusNeedsReview)
				if data, err := os.ReadFile(input); inputMoved && (err != nil || string(data) != "another document") {
					t.Fatalf("unrelated scan changed: %q, %v", data, err)
				}
			})
		}
	}
}

func TestInterruptedDuplicatesKeepOneOriginal(t *testing.T) {
	p := reprocessTestProcessor(t)
	ids := []string{"original-1234", "duplicate-1234"}
	for _, id := range ids {
		input := queueTestJob(t, p, db.QueuedWork{JobID: id})
		takeQueuedWork(t, p)
		raw := filepath.Join(p.cfg.Paths.Raw, id+".png")
		if err := copyFile(input, raw); err != nil {
			t.Fatal(err)
		}
		hash, err := sha256File(raw)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = p.store.RegisterRawCopy(t.Context(), sqlc.SetRawCopyParams{ID: id, RawPath: raw, FileHash: hash, Status: StatusCopyingRaw, UpdatedAt: db.Now()})
	}
	p = restartProcessor(t, p)
	expireLeases(t, p)
	drainQueue(t, p)
	assertJobStatus(t, p, ids[0], StatusNeedsReview)
	if job := assertJobStatus(t, p, ids[1], StatusDuplicate); job.DuplicateOf != ids[0] {
		t.Fatalf("duplicate of %q", job.DuplicateOf)
	}
}

func TestRepeatedCrashesFailDocument(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "poison-1234"})
	for range 3 {
		takeQueuedWork(t, p)
		expireLeases(t, p)
	}
	drainQueue(t, p)
	assertJobStatus(t, p, "poison-1234", StatusFailed)
	if _, err := p.retryJob(t.Context(), "poison-1234"); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, p)
	assertJobStatus(t, p, "poison-1234", StatusNeedsReview)
}

func TestFinishedWorkIsNotRepeated(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "finished-1234"})
	work := takeQueuedWork(t, p)
	if err := p.processCreatedJob(t.Context(), processingWork{QueuedWork: work}, nil); err != nil {
		t.Fatal(err)
	}
	before := assertJobStatus(t, p, "finished-1234", StatusNeedsReview)
	expireLeases(t, p) // Crashed before removing the message.
	drainQueue(t, p)
	if after := assertJobStatus(t, p, "finished-1234", StatusNeedsReview); after != before {
		t.Fatalf("finished document changed: %+v", after)
	}
}

func TestExpiredLeaseLeavesActiveWorkAlone(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "asleep-1234"})
	normalOCR := p.processOCR
	started, release := make(chan struct{}), make(chan struct{})
	p.processOCR = func(ctx context.Context, cfg config.Config, input, workDir string, reporter progress.Reporter) (ocr.Result, error) {
		close(started)
		<-release
		return normalOCR(ctx, cfg, input, workDir, reporter)
	}
	done := make(chan error, 1)
	go func() { done <- p.processQueue(t.Context(), true) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("OCR never started")
	}
	expireLeases(t, p) // As if the computer slept past the lease.
	second := takeQueuedWork(t, p)
	p.processQueuedWork(t.Context(), second)
	assertJobStatus(t, p, "asleep-1234", StatusProcessing)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	drainQueue(t, p)
	assertJobStatus(t, p, "asleep-1234", StatusNeedsReview)
}
