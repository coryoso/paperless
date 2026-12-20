package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"paperless/internal/config"
	"paperless/internal/db"
	"paperless/internal/ocr"
	"paperless/internal/progress"
)

func dashboardProgress(t *testing.T, p *Processor, jobID string) db.JobProgress {
	t.Helper()
	w := httptest.NewRecorder()
	p.handleDashboardAPI(w, httptest.NewRequest(http.MethodGet, "/api/dashboard", nil))
	var response struct {
		Progress map[string]db.JobProgress `json:"progress"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
		t.Fatalf("dashboard: %d, %v", w.Code, err)
	}
	return response.Progress[jobID]
}

func hasStep(events []progress.Event, step string) bool {
	for _, event := range events {
		if event.Step == step {
			return true
		}
	}
	return false
}

// A page opened at any time must see the current step without having watched the
// stream, including for inbox scans and after a restart.
func TestDashboardReadsCurrentStep(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "inbox-1234", Inbox: true})
	normalOCR := p.processOCR
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	p.processOCR = func(ctx context.Context, _ config.Config, _, _ string, reporter progress.Reporter) (ocr.Result, error) {
		reporter.Info("ocr", "page", "Reading page 2 of 3.", 2, 3, 40)
		current := dashboardProgress(t, p, "inbox-1234").Events
		if len(current) == 0 || current[len(current)-1].Step != "page" || current[len(current)-1].Current != 2 {
			t.Errorf("current step = %+v", current)
		}
		stop()
		<-ctx.Done()
		return ocr.Result{}, ctx.Err()
	}
	if err := p.processQueue(ctx, false); err != nil {
		t.Fatal(err)
	}

	p = restartProcessor(t, p)
	if saved := dashboardProgress(t, p, "inbox-1234").Events; !hasStep(saved, "page") {
		t.Fatalf("restart lost the current step: %+v", saved)
	}
	p.processOCR = normalOCR
	drainQueue(t, p)
	saved := dashboardProgress(t, p, "inbox-1234").Events
	if !hasStep(saved, "page") || !saved[len(saved)-1].Done {
		t.Fatalf("history after resuming = %+v", saved)
	}
	if _, ok := p.runs.get("inbox-1234"); ok {
		t.Fatal("finished inbox run stayed in memory")
	}
}

func TestSupersededRunKeepsNewProgress(t *testing.T) {
	p := reprocessTestProcessor(t)
	queueTestJob(t, p, db.QueuedWork{JobID: "again-1234", RunID: "old-run"})
	old := p.openRun(t.Context(), takeQueuedWork(t, p))
	old.publish(progressEvent("ocr", "page", "Reading.", 40))

	runID, err := p.retryJob(t.Context(), "again-1234")
	if err != nil {
		t.Fatal(err)
	}
	old.finish(errors.New("canceled"))
	current := dashboardProgress(t, p, "again-1234")
	if current.RunID != runID || len(current.Events) != 1 || current.Events[0].Step != "queued" {
		t.Fatalf("progress = %+v", current)
	}
}
