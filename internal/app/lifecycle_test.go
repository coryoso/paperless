package app

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"paperless/internal/config"
	"paperless/internal/db"
	"paperless/internal/ocr"
	"paperless/internal/progress"
)

// storedFiles lists every file below the folders that hold copies of documents.
func storedFiles(t *testing.T, p *Processor) []string {
	t.Helper()
	var files []string
	for _, root := range p.jobRuntimeRoots() {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				files = append(files, path)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// restrictFolder removes permissions from a folder until the returned function runs.
func restrictFolder(t *testing.T, path string, mode os.FileMode) func() {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("folder permissions do not restrict root")
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	restore := func() { _ = os.Chmod(path, 0700) }
	t.Cleanup(restore)
	return restore
}

func reprocessJob(t *testing.T, p *Processor, id string) {
	t.Helper()
	if _, err := p.retryJob(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, p)
}

func TestRescanOfFailedDocumentIsProcessed(t *testing.T) {
	p := reprocessTestProcessor(t)
	normalOCR := p.processOCR
	p.processOCR = func(context.Context, config.Config, string, string, progress.Reporter) (ocr.Result, error) {
		return ocr.Result{}, errors.New("test OCR failure")
	}
	queueTestJob(t, p, db.QueuedWork{JobID: "failed-first-1234", Inbox: true})
	drainQueue(t, p)
	assertJobStatus(t, p, "failed-first-1234", StatusFailed)
	p.processOCR = normalOCR
	queueTestJob(t, p, db.QueuedWork{JobID: "rescan-second-1234", Inbox: true})
	drainQueue(t, p)
	assertJobStatus(t, p, "rescan-second-1234", StatusNeedsReview)
	// Later copies belong to the document that worked, not to the failed one.
	queueTestJob(t, p, db.QueuedWork{JobID: "copy-third-1234", Inbox: true})
	drainQueue(t, p)
	if job := assertJobStatus(t, p, "copy-third-1234", StatusDuplicate); job.DuplicateOf != "rescan-second-1234" {
		t.Fatalf("duplicate of %q", job.DuplicateOf)
	}
}

func TestUnchangedInboxFileFailsOnlyOnce(t *testing.T) {
	for _, blocked := range []string{"raw", "processing"} {
		t.Run(blocked, func(t *testing.T) {
			p := reprocessTestProcessor(t)
			p.cfg.Service.FileStabilitySeconds = 0
			input := filepath.Join(p.cfg.Paths.Inbox, "scan.png")
			writeScan := func(modified time.Time) {
				t.Helper()
				if err := os.WriteFile(input, []byte("original image"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(input, modified, modified); err != nil {
					t.Fatal(err)
				}
			}
			poll := func(wantQueued, wantJobs int) string {
				t.Helper()
				if count, err := p.queueInboxOnce(t.Context()); err != nil || count != wantQueued {
					t.Fatalf("queued %d files, want %d: %v", count, wantQueued, err)
				}
				drainQueue(t, p)
				var jobs int
				var latest string
				if err := p.store.Conn().QueryRowContext(t.Context(), `SELECT count(*), (SELECT id FROM jobs ORDER BY rowid DESC LIMIT 1) FROM jobs`).Scan(&jobs, &latest); err != nil || jobs != wantJobs {
					t.Fatalf("%d jobs, want %d: %v", jobs, wantJobs, err)
				}
				return latest
			}
			folder := p.cfg.Paths.Raw
			if blocked == "processing" {
				folder = p.cfg.Paths.Processing
			}
			restore := restrictFolder(t, folder, 0500)
			modified := time.Now().Add(-time.Hour)
			writeScan(modified)
			first := poll(1, 1)
			assertJobStatus(t, p, first, StatusFailed)
			poll(0, 1)
			p = restartProcessor(t, p)
			poll(0, 1)

			writeScan(modified.Add(time.Minute))
			second := poll(1, 2)
			assertJobStatus(t, p, second, StatusFailed)
			poll(0, 2)

			// Deleting the older failure must not take the newer scan with it.
			if err := p.RejectJob(t.Context(), first); blocked == "raw" && err != nil {
				t.Fatal(err)
			}
			if !exists(input) {
				t.Fatal("rejecting an old failure deleted a newer scan")
			}
			restore()
			reprocessJob(t, p, second)
			assertJobStatus(t, p, second, StatusNeedsReview)
			if exists(input) {
				t.Fatal("retried file remains in the inbox")
			}
		})
	}
}

func TestReprocessKeepsNewerInboxScan(t *testing.T) {
	p := reprocessTestProcessor(t)
	input := queueTestJob(t, p, db.QueuedWork{JobID: "stuck-1234", Inbox: true})
	restore := restrictFolder(t, p.cfg.Paths.Processing, 0500)
	drainQueue(t, p)
	assertJobStatus(t, p, "stuck-1234", StatusFailed)
	restore()
	if err := os.WriteFile(input, []byte("another document"), 0600); err != nil {
		t.Fatal(err)
	}
	reprocessJob(t, p, "stuck-1234")
	assertJobStatus(t, p, "stuck-1234", StatusNeedsReview)
	assertArchiveContent(t, input, "another document")
}

func TestReprocessThenRejectLeavesNoCopies(t *testing.T) {
	for _, upload := range []bool{false, true} {
		for _, fails := range []bool{false, true} {
			name := "inbox"
			if upload {
				name = "upload"
			}
			if fails {
				name += " failed"
			}
			t.Run(name, func(t *testing.T) {
				p := reprocessTestProcessor(t)
				id := "reject-copies-1234"
				input := filepath.Join(p.cfg.Paths.Inbox, "scan.png")
				if upload {
					input = filepath.Join(p.cfg.Paths.Processing, "uploads", "run-1", "scan.png")
				}
				if err := os.MkdirAll(filepath.Dir(input), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(input, []byte("original image"), 0600); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(input)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.queueJob(t.Context(), db.QueuedWork{JobID: id, Inbox: !upload}, input, info, nil); err != nil {
					t.Fatal(err)
				}
				drainQueue(t, p)
				first := assertJobStatus(t, p, id, StatusNeedsReview)
				// Input names contain the second in which processing started.
				time.Sleep(1100 * time.Millisecond)
				if fails {
					p.processOCR = func(context.Context, config.Config, string, string, progress.Reporter) (ocr.Result, error) {
						return ocr.Result{}, errors.New("test OCR failure")
					}
				}
				if _, err := p.retryJob(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				if exists(first.CurrentPath) {
					t.Fatal("reprocessing orphaned the previous review PDF")
				}
				// Only the raw original and the new input are still needed.
				if files := storedFiles(t, p); len(files) != 2 {
					t.Fatalf("stored files while queued: %v", files)
				}
				drainQueue(t, p)
				if err := p.RejectJob(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				if files := storedFiles(t, p); len(files) != 0 {
					t.Fatalf("copies remain after permanent deletion: %v", files)
				}
			})
		}
	}
}

func TestRejectRemovesUploadsThatNeverStarted(t *testing.T) {
	p := reprocessTestProcessor(t)
	input := filepath.Join(p.cfg.Paths.Processing, "uploads", "run-1", "scan.png")
	if err := copyFile(createReprocessTestJob(t, p, "other-1234"), input); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(input)
	if err != nil {
		t.Fatal(err)
	}
	restrictFolder(t, p.cfg.Paths.Raw, 0500)
	id := "upload-1234"
	if _, err := p.queueJob(t.Context(), db.QueuedWork{JobID: id}, input, info, nil); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, p)
	reprocessJob(t, p, id)
	job := assertJobStatus(t, p, id, StatusFailed)
	if exists(filepath.Dir(input)) || !exists(job.CurrentPath) {
		t.Fatalf("retry kept the old upload or lost the new one: %s", job.CurrentPath)
	}
	if err := p.RejectJob(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if uploads, err := os.ReadDir(filepath.Join(p.cfg.Paths.Processing, "uploads")); err != nil || len(uploads) != 0 {
		t.Fatalf("uploads remain: %v, %v", uploads, err)
	}
}

// File names only contain the start of a document ID.
func TestRejectKeepsFilesOfDocumentsWithSimilarIDs(t *testing.T) {
	p := reprocessTestProcessor(t)
	normalOCR := p.processOCR
	p.processOCR = func(ctx context.Context, cfg config.Config, input, workDir string, reporter progress.Reporter) (ocr.Result, error) {
		if data, err := os.ReadFile(input); err != nil || string(data) == "other image" {
			return ocr.Result{}, errors.New("test OCR failure")
		}
		return normalOCR(ctx, cfg, input, workDir, reporter)
	}
	other := queueTestJob(t, p, db.QueuedWork{JobID: "12345678-other"})
	if err := os.WriteFile(other, []byte("other image"), 0600); err != nil {
		t.Fatal(err)
	}
	drainQueue(t, p)
	before := storedFiles(t, p)
	if len(before) != 2 {
		t.Fatalf("fixture files: %v", before)
	}
	queueTestJob(t, p, db.QueuedWork{JobID: "12345678-rejected"})
	drainQueue(t, p)
	assertJobStatus(t, p, "12345678-rejected", StatusNeedsReview)
	if err := p.RejectJob(t.Context(), "12345678-rejected"); err != nil {
		t.Fatal(err)
	}
	if after := storedFiles(t, p); !slices.Equal(before, after) {
		t.Fatalf("files = %v, want %v", after, before)
	}
}

func TestReprocessKeepsArchiveInsideReviewFolder(t *testing.T) {
	p := reprocessTestProcessor(t)
	p.cfg.Paths.ArchiveRoot = filepath.Join(p.cfg.Paths.Review, "archive")
	if err := os.MkdirAll(p.cfg.Paths.ArchiveRoot, 0700); err != nil {
		t.Fatal(err)
	}
	id := "nested-archive-1234"
	queueTestJob(t, p, db.QueuedWork{JobID: id})
	drainQueue(t, p)
	final, err := p.ApproveJob(t.Context(), id, "Letters", "kept.pdf", "", "")
	if err != nil {
		t.Fatal(err)
	}
	reprocessJob(t, p, id)
	assertArchiveContent(t, final, "new PDF")
}

func TestApprovalSucceedsDespitePostCommitFailures(t *testing.T) {
	approvals := func(t *testing.T, p *Processor, id string) (count int) {
		t.Helper()
		if err := p.store.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM routing_examples WHERE source_job_id=?`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	t.Run("cleanup", func(t *testing.T) {
		p, id, _, review := archivedReviewFixture(t)
		restrictFolder(t, filepath.Dir(review), 0500)
		if response := approveReviewAPI(t, p, id, "Letters", "new.pdf", "replace"); response.Code != http.StatusOK {
			t.Fatalf("approve: %d %s", response.Code, response.Body.String())
		}
		job := assertJobStatus(t, p, id, StatusArchived)
		assertArchiveContent(t, job.FinalPath, "new PDF")
		if count := approvals(t, p, id); count != 1 {
			t.Fatalf("learned %d approvals, want 1", count)
		}
	})
	t.Run("learning", func(t *testing.T) {
		p, id, _, review := archivedReviewFixture(t)
		if _, err := p.store.Conn().ExecContext(t.Context(), `CREATE TRIGGER fail_learning BEFORE INSERT ON routing_examples BEGIN SELECT RAISE(FAIL, 'simulated learning failure'); END`); err != nil {
			t.Fatal(err)
		}
		if response := approveReviewAPI(t, p, id, "Letters", "new.pdf", "replace"); response.Code != http.StatusOK {
			t.Fatalf("approve: %d %s", response.Code, response.Body.String())
		}
		job := assertJobStatus(t, p, id, StatusArchived)
		assertArchiveContent(t, job.FinalPath, "new PDF")
		if exists(review) {
			t.Fatal("review file remains")
		}
	})
}

func TestUnreadableArchiveFolderIsSkipped(t *testing.T) {
	p := reprocessTestProcessor(t)
	for _, folder := range []string{"Letters/2025", "Locked/Child_1", "LockedX/Gone", "Zoo"} {
		if err := os.MkdirAll(filepath.Join(p.cfg.Paths.ArchiveRoot, folder), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.syncFolderInventory(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(p.cfg.Paths.ArchiveRoot, "LockedX/Gone")); err != nil {
		t.Fatal(err)
	}
	// Timestamps have second precision: make this an earlier inventory.
	if _, err := p.store.Conn().ExecContext(t.Context(), `UPDATE folders SET last_seen='2000-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	assertFolders := func(want string) {
		t.Helper()
		folders, err := p.store.Queries.ListFolders(t.Context())
		if err != nil || strings.Join(folders, " ") != want {
			t.Fatalf("folders = %q, want %q: %v", folders, want, err)
		}
	}
	restrictFolder(t, filepath.Join(p.cfg.Paths.ArchiveRoot, "Locked"), 0)
	p = restartProcessor(t, p)
	assertFolders("Letters Letters/2025 Locked Locked/Child_1 LockedX Zoo")
	response := httptest.NewRecorder()
	p.handleDashboardAPI(response, httptest.NewRequest(http.MethodGet, "/api/dashboard", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Zoo") {
		t.Fatalf("dashboard: %d %s", response.Code, response.Body.String())
	}

	// An unreadable root says nothing about the folders below it.
	if _, err := p.store.Conn().ExecContext(t.Context(), `UPDATE folders SET last_seen='2000-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	restrictFolder(t, p.cfg.Paths.ArchiveRoot, 0)
	restartProcessor(t, p)
	assertFolders("Letters Letters/2025 Locked Locked/Child_1 LockedX Zoo")
}
