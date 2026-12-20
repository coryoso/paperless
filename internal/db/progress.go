package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"paperless/internal/progress"
)

// JobProgress is the history of a document's latest processing run.
type JobProgress struct {
	RunID  string           `json:"run_id"`
	Events []progress.Event `json:"events"`
}

// SaveProgress replaces the saved history of a run. It changes nothing if the
// document was deleted or has since started another run.
func (s *Store) SaveProgress(ctx context.Context, jobID string, value JobProgress) error {
	data, err := json.Marshal(value.Events)
	if err != nil {
		return err
	}
	_, err = s.conn.ExecContext(ctx, `INSERT INTO job_progress (job_id, run_id, events_json)
 SELECT id, ?, ? FROM jobs WHERE id=?
 ON CONFLICT (job_id) DO UPDATE SET events_json=excluded.events_json WHERE run_id=excluded.run_id`, value.RunID, string(data), jobID)
	return err
}

// startProgress makes runID the document's current run, with an empty history.
func startProgress(ctx context.Context, tx *sql.Tx, jobID, runID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO job_progress (job_id, run_id, events_json) VALUES (?, ?, '[]')
 ON CONFLICT (job_id) DO UPDATE SET run_id=excluded.run_id, events_json=excluded.events_json`, jobID, runID)
	return err
}

// RunProgress returns the saved events of a run, or none if it has no history.
func (s *Store) RunProgress(ctx context.Context, jobID, runID string) ([]progress.Event, error) {
	var data string
	err := s.conn.QueryRowContext(ctx, `SELECT events_json FROM job_progress WHERE job_id=? AND run_id=?`, jobID, runID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var events []progress.Event
	err = json.Unmarshal([]byte(data), &events)
	return events, err
}

// CurrentProgress returns the progress of all unfinished documents, and of the
// most recently changed ones so that a result keeps its history for a while.
func (s *Store) CurrentProgress(ctx context.Context) (map[string]JobProgress, error) {
	rows, err := s.conn.QueryContext(ctx, `SELECT job_id, run_id, events_json FROM job_progress
 JOIN jobs ON jobs.id = job_id
 WHERE jobs.status IN ('received', 'copying_raw', 'processing', 'ocr_complete', 'classified')
 OR jobs.id IN (SELECT id FROM jobs ORDER BY updated_at DESC LIMIT 8)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	current := make(map[string]JobProgress)
	for rows.Next() {
		var jobID, data string
		var value JobProgress
		if err := rows.Scan(&jobID, &value.RunID, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &value.Events); err != nil {
			return nil, err
		}
		current[jobID] = value
	}
	return current, rows.Err()
}
