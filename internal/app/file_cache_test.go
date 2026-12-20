package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"paperless/internal/db"
	"paperless/internal/db/sqlc"
)

// The review preview keeps one address while its pages, its file and its status
// change. A browser's copy may only be reused while it shows the same pages.
func TestSelectedPDFRevalidatesWithoutServingStalePages(t *testing.T) {
	p, cleanup, err := newProcessor(t.Context(), testServerConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	dir := t.TempDir()
	path := filepath.Join(dir, "scan.pdf")
	if err := os.WriteFile(path, []byte("first scan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.store.Queries.CreateJob(t.Context(), sqlc.CreateJobParams{ID: "cache", Status: StatusNeedsReview, CurrentPath: path, SourceFilename: "scan.pdf", ScanTimestamp: db.Now(), UpdatedAt: db.Now()}); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := p.store.Conn().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE jobs SET page_count=3 WHERE id='cache'`)
	// Like qpdf, this gives every output a different ID.
	tools := t.TempDir()
	if err := os.WriteFile(filepath.Join(tools, "qpdf"), []byte("#!/bin/sh\nfor argument do output=$argument; done\nprintf '%s of %s, ID %s' \"$4\" \"$(cat \"$1\")\" \"$$\" > \"$output\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))

	open := func(tag string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/", nil)
		r.SetPathValue("jobID", "cache")
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
			// Browsers may also send a date, which must never win over the tag.
			r.Header.Set("If-Modified-Since", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
		}
		w := httptest.NewRecorder()
		p.handleSelectedPDF(w, r)
		if policy := w.Header().Get("Cache-Control"); policy != "private, no-cache" {
			t.Fatalf("Cache-Control %q", policy)
		}
		return w
	}
	seen := map[string]string{}
	// expect opens the preview with every copy a browser could still have.
	expect := func(step, content string) {
		t.Helper()
		fresh := open("")
		tag := fresh.Header().Get("ETag")
		if fresh.Code != 200 || !strings.HasPrefix(fresh.Body.String(), content) || tag == "" {
			t.Fatalf("%s: %d %q, tag %q", step, fresh.Code, fresh.Body.String(), tag)
		}
		for old, oldContent := range seen {
			w := open(old)
			if oldContent == content {
				if w.Code != http.StatusNotModified {
					t.Fatalf("%s: current copy was downloaded again", step)
				}
			} else if w.Code != 200 || !strings.HasPrefix(w.Body.String(), content) {
				t.Fatalf("%s: copy of %q was reused: %d %q", step, oldContent, w.Code, w.Body.String())
			}
		}
		if w := open(tag); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
			t.Fatalf("%s: unchanged PDF was sent again: %d", step, w.Code)
		}
		seen[tag] = content
	}
	selectPages := func(body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("jobID", "cache")
		w := httptest.NewRecorder()
		p.handlePageSelection(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}

	expect("all pages", "first scan")
	selectPages(`{"included":[1,3],"order":[1,2,3]}`)
	expect("page removed", "1,3 of first scan")
	selectPages(`{"included":[1,3],"order":[3,1,2]}`)
	expect("pages reordered", "3,1 of first scan")
	selectPages(`{"included":[1,2,3],"order":[1,2,3]}`)
	expect("original order restored", "first scan")
	// Reprocessing can write the same file with the same length and time.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other scan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	expect("reprocessed", "other scan")
	selectPages(`{"included":[1,3],"order":[1,2,3]}`)
	expect("page removed after reprocessing", "1,3 of other scan")
	archived := filepath.Join(dir, "archived.pdf")
	if err := os.WriteFile(archived, []byte("archived scan"), 0o600); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE jobs SET status=?,current_path=? WHERE id='cache'`, StatusArchived, archived)
	expect("archived", "archived scan")
	if err := os.Remove(archived); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.SetPathValue("jobID", "cache")
	w := httptest.NewRecorder()
	p.handleSelectedPDF(w, r)
	if w.Code != 404 || w.Header().Get("ETag") != "" {
		t.Fatalf("missing file: %d %q", w.Code, w.Header().Get("ETag"))
	}
}

func TestServeLocalFileSupportsRanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "page.pdf")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Range", "bytes=2-4")
	w := httptest.NewRecorder()
	serveLocalFile(w, r, path)
	if w.Code != http.StatusPartialContent || w.Body.String() != "234" || w.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
	}
}
