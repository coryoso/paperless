package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"maragu.dev/goqite"

	"paperless/internal/db/sqlc"
)

const (
	processingQueue = "processing"
	// WorkLease hides received work from other workers. Workers renew it while
	// processing, so work held by a crashed process becomes available again.
	WorkLease = time.Minute
	// maxWorkAttempts stops a document that crashes the process from doing so
	// forever. Orderly shutdowns do not count, see ReleaseWork.
	maxWorkAttempts = 3
	workTime        = "2006-01-02T15:04:05.000Z07:00" // goqite's timeout format
)

// QueuedWork is a processing request. The jobs table holds everything else, such
// as the input path. ID identifies the queue message and is empty for jobs
// processed directly.
type QueuedWork struct {
	ID        string `json:"-"`
	JobID     string `json:"job_id"`
	RunID     string `json:"run_id,omitempty"`
	ClientID  string `json:"client_id,omitempty"`
	Inbox     bool   `json:"inbox,omitempty"`
	Reprocess bool   `json:"reprocess,omitempty"`
}

// Run identifies the processing run in progress updates. Inbox work has no run ID
// of its own and uses the document's.
func (w QueuedWork) Run() string {
	if w.RunID == "" {
		return w.JobID
	}
	return w.RunID
}

func newProcessingQueue(conn *sql.DB) *goqite.Queue {
	return goqite.New(goqite.NewOpts{DB: conn, Name: processingQueue, MaxReceive: maxWorkAttempts, Timeout: WorkLease})
}

// CreateJob records a document and, when work is set, queues it in the same
// transaction. It reports false, without changes, if another queued document
// already uses this input file.
func (s *Store) CreateJob(ctx context.Context, params sqlc.CreateJobParams, work *QueuedWork) (bool, error) {
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	q := s.Queries.WithTx(tx)
	// Write first: this takes SQLite's write lock before looking for other work.
	if err := q.CreateJob(ctx, params); err != nil {
		return false, err
	}
	if work != nil {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM goqite JOIN jobs ON jobs.id = json_extract(CAST(body AS TEXT), '$.job_id')
 WHERE queue=? AND jobs.current_path=?)`, processingQueue, params.CurrentPath).Scan(&pending); err != nil {
			return false, err
		}
		if pending {
			return false, nil
		}
		if err := s.sendWork(ctx, tx, *work); err != nil {
			return false, err
		}
	}
	if err := q.AddEvent(ctx, sqlc.AddEventParams{
		JobID: params.ID, CreatedAt: params.UpdatedAt, Level: "info", Message: "received " + params.SourceFilename,
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) sendWork(ctx context.Context, tx *sql.Tx, work QueuedWork) error {
	body, err := json.Marshal(work)
	if err != nil {
		return err
	}
	return s.queue.SendTx(ctx, tx, goqite.Message{Body: body})
}

func deleteJobWork(ctx context.Context, tx *sql.Tx, jobID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM goqite WHERE queue=? AND json_extract(CAST(body AS TEXT), '$.job_id')=?`, processingQueue, jobID)
	return err
}

// ReceiveWork leases the oldest available work, or returns nil if there is none.
func (s *Store) ReceiveWork(ctx context.Context) (*QueuedWork, error) {
	message, err := s.queue.Receive(ctx)
	if err != nil || message == nil {
		return nil, err
	}
	var work QueuedWork
	if err := json.Unmarshal(message.Body, &work); err != nil {
		return nil, errors.Join(fmt.Errorf("discard unreadable queue message: %w", err), s.queue.Delete(ctx, message.ID))
	}
	work.ID = string(message.ID)
	return &work, nil
}

// ExtendWork renews the lease of work that is still processing.
func (s *Store) ExtendWork(ctx context.Context, id string) error {
	return s.queue.Extend(ctx, goqite.ID(id), WorkLease)
}

// CompleteWork removes work that finished, successfully or not.
func (s *Store) CompleteWork(ctx context.Context, id string) error {
	return s.queue.Delete(ctx, goqite.ID(id))
}

// ReleaseWork makes interrupted work available immediately, without counting
// the interrupted attempt.
func (s *Store) ReleaseWork(ctx context.Context, id string) error {
	_, err := s.conn.ExecContext(ctx, `UPDATE goqite SET timeout=?, received=max(received-1, 0) WHERE queue=? AND id=?`,
		time.Now().UTC().Format(workTime), processingQueue, id)
	return err
}

// WorkExists reports whether work is still wanted. Reprocessing or deleting a
// document removes its earlier work.
func (s *Store) WorkExists(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM goqite WHERE queue=? AND id=?)`, processingQueue, id).Scan(&exists)
	return exists, err
}

// ExhaustedWork lists work whose every attempt ended without a result. goqite
// keeps these messages but never delivers them again.
func (s *Store) ExhaustedWork(ctx context.Context) ([]QueuedWork, error) {
	rows, err := s.conn.QueryContext(ctx, `SELECT id, body FROM goqite WHERE queue=? AND received>=? AND timeout<=?`,
		processingQueue, maxWorkAttempts, time.Now().UTC().Format(workTime))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var exhausted []QueuedWork
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		var work QueuedWork
		if err := json.Unmarshal(body, &work); err != nil {
			return nil, err
		}
		work.ID = id
		exhausted = append(exhausted, work)
	}
	return exhausted, rows.Err()
}

// QueuedInputs returns the current file of every document in the queue.
func (s *Store) QueuedInputs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.conn.QueryContext(ctx, `SELECT jobs.current_path FROM goqite
 JOIN jobs ON jobs.id = json_extract(CAST(body AS TEXT), '$.job_id') WHERE queue=?`, processingQueue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paths := make(map[string]bool)
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths[path] = true
	}
	return paths, rows.Err()
}
