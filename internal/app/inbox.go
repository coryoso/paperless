package app

import (
	"context"
	"errors"
	"os"
	"time"

	"paperless/internal/db"
)

// ProcessInboxOnce queues the current inbox files, then works until the queue is
// empty. That includes work left behind by an interrupted process.
func (p *Processor) ProcessInboxOnce(ctx context.Context) (int, error) {
	count, err := p.queueInboxOnce(ctx)
	return count, errors.Join(err, p.processQueue(ctx, true), ctx.Err())
}

// Observe the whole batch over one stability interval, then hand it to the
// shared workers. The service can scan again while those documents process.
func (p *Processor) queueInboxOnce(ctx context.Context) (int, error) {
	if p.cfg.NeedsSetup() {
		return 0, nil
	}
	paths, err := p.candidateFiles()
	if err != nil {
		return 0, err
	}
	queued, err := p.store.QueuedInputs(ctx)
	if err != nil {
		return 0, err
	}
	first := make(map[string]os.FileInfo, len(paths))
	for _, path := range paths {
		if queued[path] {
			continue
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		first[path] = info
	}
	if len(first) == 0 {
		return 0, nil
	}
	timer := time.NewTimer(time.Duration(p.cfg.Service.FileStabilitySeconds) * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
	}
	count := 0
	for _, path := range paths {
		before := first[path]
		if before == nil {
			continue
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return count, err
		}
		if before.Size() != info.Size() || !before.ModTime().Equal(info.ModTime()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return count, err
		}
		// An unchanged file that already failed is not queued again; its document
		// can be retried from the dashboard.
		if failed, err := p.store.InputFailed(ctx, path, scanTimestamp(info)); err != nil {
			return count, err
		} else if failed {
			continue
		}
		created, err := p.queueJob(ctx, db.QueuedWork{JobID: randomID(), Inbox: true}, path, info, nil)
		if err != nil {
			return count, err
		}
		if created {
			count++
		}
	}
	return count, nil
}
