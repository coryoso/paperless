package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"paperless/internal/db"
	"paperless/internal/db/sqlc"
)

func serveLocal(p *Processor, method, path, body string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	p.handler().ServeHTTP(response, httptest.NewRequest(method, "http://127.0.0.1:8844"+path, strings.NewReader(body)))
	return response
}

func TestDashboardSecurityHeaders(t *testing.T) {
	p, cleanup, err := newProcessor(t.Context(), testServerConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	raw := filepath.Join(p.cfg.Paths.Raw, "scan.pdf")
	if err := os.WriteFile(raw, []byte("%PDF-1.4"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.store.Queries.CreateJob(t.Context(), sqlc.CreateJobParams{
		ID: "headers-job", SourceFilename: "scan.pdf", CurrentPath: raw, ScanTimestamp: db.Now(), UpdatedAt: db.Now(), Status: StatusArchived,
	}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path, csp string
		status    int
	}{
		{"/", dashboardCSP, 200},
		{"/api/dashboard", dashboardCSP, 200},
		{"/api/missing", dashboardCSP, 404},
		// Document responses keep the framing limit without restricting the PDF viewer.
		{"/files/headers-job/current", "frame-ancestors 'self'", 200},
		{"/api/jobs/headers-job/selected.pdf", "frame-ancestors 'self'", 200},
	} {
		header := serveLocal(p, "GET", test.path, "")
		if header.Code != test.status || header.Header().Get("X-Content-Type-Options") != "nosniff" ||
			header.Header().Get("X-Frame-Options") != "SAMEORIGIN" || header.Header().Get("Content-Security-Policy") != test.csp {
			t.Errorf("%s: %d %v", test.path, header.Code, header.Header())
		}
	}
}

func TestUnknownAPIPathReturnsJSONNotFound(t *testing.T) {
	for _, path := range []string{"/api/", "/api/missing", "/api/jobs/12345678/missing"} {
		response := serveLocal(&Processor{}, "GET", path, "")
		var body map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v: %s", path, err, response.Body.String())
		}
		if response.Code != http.StatusNotFound || body["error"] == "" || response.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %v", path, response.Code, body)
		}
	}
	if response := serveLocal(&Processor{}, "GET", "/review", ""); response.Code != 200 || !strings.Contains(response.Body.String(), `<div id="root">`) {
		t.Errorf("web app fallback: %d", response.Code)
	}
}

func TestApproveLimitsRequestBody(t *testing.T) {
	// No processor state: an oversized body must be refused before any lookup.
	response := serveLocal(&Processor{}, "POST", "/api/jobs/12345678/approve", `{"folder":"`+strings.Repeat("a", 64<<10)+`"}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "too large") {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
}

func TestDashboardReturnsEveryReviewJob(t *testing.T) {
	p, cleanup, err := newProcessor(t.Context(), testServerConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for i := range 131 {
		status := StatusNeedsReview
		if i%10 == 0 {
			status = StatusFailed
		}
		if i == 130 {
			status = StatusArchived
		}
		if err := p.store.Queries.CreateJob(t.Context(), sqlc.CreateJobParams{
			ID: fmt.Sprintf("review-job-%03d", i), SourceFilename: "scan.pdf", ScanTimestamp: db.Now(), UpdatedAt: db.Now(), Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	response := serveLocal(p, "GET", "/api/dashboard", "")
	var dashboard dashboardResponse
	if err := json.Unmarshal(response.Body.Bytes(), &dashboard); err != nil {
		t.Fatal(err)
	}
	if dashboard.Stats.Review != 130 || len(dashboard.ReviewJobs) != 130 {
		t.Fatalf("count = %d, listed = %d; want 130", dashboard.Stats.Review, len(dashboard.ReviewJobs))
	}
}

func TestRejectAPIDeletesFailedJob(t *testing.T) {
	p, cleanup, err := newProcessor(t.Context(), testServerConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	source := filepath.Join(p.cfg.Paths.Processing, "broken.pdf")
	if err := os.WriteFile(source, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.store.Queries.CreateJob(t.Context(), sqlc.CreateJobParams{
		ID: "failed-job", SourceFilename: "broken.pdf", CurrentPath: source, ScanTimestamp: db.Now(), UpdatedAt: db.Now(), Status: StatusFailed,
	}); err != nil {
		t.Fatal(err)
	}
	if response := serveLocal(p, "POST", "/api/jobs/failed-job/reject", ""); response.Code != http.StatusOK {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("stored copy remains: %v", err)
	}
}

// The service can stop after recording a failure but before settling its queued work.
func TestDeletedFailedJobStaysDeletedAfterRestart(t *testing.T) {
	p := reprocessTestProcessor(t)
	input := queueTestJob(t, p, db.QueuedWork{JobID: "deleted-job"})
	if err := p.failJob(t.Context(), "deleted-job", errors.New("unreadable scan")); err != nil {
		t.Fatal(err)
	}
	if response := serveLocal(p, "POST", "/api/jobs/deleted-job/reject", ""); response.Code != http.StatusOK {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
	var queued int
	if err := p.store.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM goqite`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("%d messages left after deletion: %v", queued, err)
	}
	next := restartProcessor(t, p)
	drainQueue(t, next)
	if _, err := next.store.Queries.GetJob(t.Context(), "deleted-job"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted document returned: %v", err)
	}
	if _, err := os.Stat(input); !os.IsNotExist(err) {
		t.Fatalf("input remains: %v", err)
	}
}
