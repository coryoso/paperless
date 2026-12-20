package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"paperless/internal/db"
	"paperless/internal/db/sqlc"
	"paperless/internal/progress"
)

// Work queued in this process wakes a worker directly. Polling only finds work
// queued by another process or left behind by a crash.
const queuePollInterval = 5 * time.Second

var (
	errWorkSuperseded  = errors.New("processing attempt was superseded")
	errWorkInterrupted = errors.New("processing was interrupted")
	errWorkDeferred    = errors.New("processing was deferred")
)

type processingWork struct {
	db.QueuedWork
	inputPath string
	scanTime  time.Time
}

func (p *Processor) wakeQueue() {
	select {
	case p.queueWake <- struct{}{}:
	default: // Enough workers are waking up; they continue until the queue is empty.
	}
}

// processQueue runs the workers until ctx ends, or with drain set, until no work
// is available.
func (p *Processor) processQueue(ctx context.Context, drain bool) error {
	if p.cfg.NeedsSetup() {
		if !drain {
			<-ctx.Done() // Finishing setup reloads the service.
		}
		return nil
	}
	// One worker can classify while the others perform bounded OCR work.
	errs := make([]error, ocrWorkerCount(p.cfg)+1)
	var workers sync.WaitGroup
	for i := range errs {
		workers.Go(func() { errs[i] = p.processWorker(ctx, drain) })
	}
	workers.Wait()
	return errors.Join(errs...)
}

func (p *Processor) processWorker(ctx context.Context, drain bool) error {
	for ctx.Err() == nil {
		work, err := p.store.ReceiveWork(ctx)
		if work != nil {
			p.processQueuedWork(ctx, *work)
			continue
		}
		if err == nil {
			err = p.failExhaustedWork(ctx)
		}
		if drain {
			return err
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("could not read the processing queue", "error", err)
		}
		timer := time.NewTimer(queuePollInterval)
		select {
		case <-ctx.Done():
		case <-p.queueWake:
		case <-timer.C:
		}
		timer.Stop()
	}
	return nil
}

func (p *Processor) processQueuedWork(ctx context.Context, work db.QueuedWork) {
	state := p.openRun(ctx, work)
	stopRenewing := p.renewLease(ctx, work.ID)
	processCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	err := p.processCreatedJob(processCtx, processingWork{QueuedWork: work}, state.reporter())
	cancel()
	stopRenewing()

	// Settle the work even when the service is stopping.
	settleCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if errors.Is(err, errWorkDeferred) {
		return // The work becomes available again when its lease expires.
	}
	if errors.Is(err, errWorkInterrupted) {
		if err := p.store.ReleaseWork(settleCtx, work.ID); err != nil {
			slog.Warn("could not release interrupted work", "job", work.JobID, "error", err)
		}
		return
	}
	if err := p.store.CompleteWork(settleCtx, work.ID); err != nil {
		slog.Warn("could not remove finished work", "job", work.JobID, "error", err)
	}
	state.finish(err)
	if work.RunID == "" {
		// No browser waits for this run by ID; its saved progress is enough.
		p.runs.remove(work.Run())
		if err != nil {
			slog.Error("inbox processing failed", "job", work.JobID, "error", err)
		}
	}
	p.notifyDashboard()
}

// openRun returns the progress of queued work. It continues the saved history
// after a restart and saves every further event, so the dashboard can read the
// current step at any time.
func (p *Processor) openRun(ctx context.Context, work db.QueuedWork) *runState {
	state := p.runs.open(work.Run(), work.ClientID)
	if events, err := p.store.RunProgress(ctx, work.JobID, work.Run()); err != nil {
		slog.Warn("could not read saved progress", "job", work.JobID, "error", err)
	} else {
		state.restore(events)
	}
	p.persistRun(state, work.JobID)
	return state
}

func (p *Processor) persistRun(state *runState, jobID string) {
	state.persist(func(events []progress.Event) {
		// Also save the last events while the service is stopping. Progress is
		// informational, so failing to save it never fails the document.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := p.store.SaveProgress(ctx, jobID, db.JobProgress{RunID: state.id, Events: events}); err != nil {
			slog.Warn("could not save progress", "job", jobID, "error", err)
		}
	})
}

// renewLease keeps work reserved until the returned function is called.
func (p *Processor) renewLease(ctx context.Context, workID string) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(db.WorkLease / 4)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := p.store.ExtendWork(ctx, workID); err != nil && ctx.Err() == nil {
					slog.Warn("could not renew processing lease", "work", workID, "error", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// claimQueuedWork finds the input for queued work, restoring it from the raw copy
// if an earlier attempt was interrupted. It reports false if the document
// already has a result. The caller holds processingMu.
func (p *Processor) claimQueuedWork(ctx context.Context, job sqlc.Job, work *processingWork) (bool, error) {
	wanted, err := p.store.WorkExists(ctx, work.ID)
	if err != nil {
		return false, err
	}
	if !wanted {
		return false, errWorkSuperseded
	}
	scanTime, err := time.Parse(time.RFC3339, job.ScanTimestamp)
	if err != nil {
		scanTime = time.Now()
	}
	work.scanTime = scanTime.Local()
	work.inputPath = job.CurrentPath

	switch job.Status {
	case StatusReceived:
		if job.RawPath == "" || exists(job.CurrentPath) {
			return true, nil
		}
	case StatusCopyingRaw:
		// Compare contents: a new scan may have taken over the inbox filename.
		if hash, err := sha256File(job.CurrentPath); err == nil && hash == job.FileHash {
			return true, nil
		}
	case StatusProcessing, StatusOCRComplete, StatusClassified:
	default:
		return false, nil // The process stopped after saving the result.
	}
	if work.inputPath, err = p.restoreInput(job, job.RawPath); err != nil {
		return false, err
	}
	if job.Status == StatusCopyingRaw {
		// Nothing derived exists yet; keep the recorded duplicate decision.
		err = p.store.Queries.SetCurrentStatus(ctx, sqlc.SetCurrentStatusParams{
			CurrentPath: work.inputPath, Status: StatusCopyingRaw, UpdatedAt: db.Now(), ID: job.ID,
		})
	} else {
		err = p.resetJob(ctx, job.ID, work.inputPath, nil)
	}
	if err != nil {
		_ = os.RemoveAll(filepath.Dir(work.inputPath))
		return false, err
	}
	p.removeSupersededInputs(ctx, job)
	p.removeSupersededCopies(ctx, job, work.inputPath)
	_ = p.store.Queries.AddEvent(ctx, sqlc.AddEventParams{JobID: job.ID, CreatedAt: db.Now(), Level: "info", Message: "resumed interrupted processing"})
	p.notifyDashboard()
	return true, nil
}

// stopWork records why processing ended. Queued work is not a failure when the
// service is stopping: it stays in the queue and resumes after the restart.
func (p *Processor) stopWork(ctx context.Context, work processingWork, cause error) error {
	if errors.Is(cause, errWorkSuperseded) {
		return cause
	}
	if work.ID != "" && errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("%w: %w", errWorkInterrupted, cause)
	}
	// Persist cancellation too, before allowing a replacement attempt to start.
	failureCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err := p.failJob(failureCtx, work.JobID, cause); err != nil && work.ID != "" {
		return fmt.Errorf("%w: %w", errWorkDeferred, errors.Join(cause, err))
	}
	return cause
}

// failExhaustedWork gives up on documents that repeatedly took down the process.
func (p *Processor) failExhaustedWork(ctx context.Context) error {
	exhausted, err := p.store.ExhaustedWork(ctx)
	if err != nil || len(exhausted) == 0 {
		return err
	}
	p.processingMu.Lock()
	defer p.processingMu.Unlock()
	for _, work := range exhausted {
		if p.activeJobs[work.JobID] != nil {
			continue // A lease can expire while the computer sleeps.
		}
		// Another worker may have settled it, or the user may have retried it.
		if wanted, err := p.store.WorkExists(ctx, work.ID); err != nil {
			return err
		} else if !wanted {
			continue
		}
		job, err := p.store.Queries.GetJob(ctx, work.JobID)
		if err != nil {
			return err
		}
		switch job.Status {
		case StatusReceived, StatusCopyingRaw, StatusProcessing, StatusOCRComplete, StatusClassified:
			if err := p.failJob(ctx, work.JobID, errors.New("processing repeatedly stopped unexpectedly; retry the document to try again")); err != nil {
				return err
			}
		}
		if err := p.store.CompleteWork(ctx, work.ID); err != nil {
			return err
		}
	}
	return nil
}
