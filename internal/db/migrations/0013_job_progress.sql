-- Progress of each document's latest processing run.
CREATE TABLE job_progress (
 job_id TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
 run_id TEXT NOT NULL,
 events_json TEXT NOT NULL
);
