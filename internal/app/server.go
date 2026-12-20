package app

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"paperless/internal/document"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"paperless/internal/buildinfo"
	"paperless/internal/classify"
	"paperless/internal/config"
	"paperless/internal/db"
	"paperless/internal/db/sqlc"
	"paperless/internal/decide"
	"paperless/internal/ocria"
	"paperless/internal/progress"
)

//go:embed webdist
var webAssets embed.FS

type jobView struct {
	ID                     string                  `json:"id"`
	SourceFilename         string                  `json:"source_filename"`
	ScanTimestamp          string                  `json:"scan_timestamp"`
	UpdatedAt              string                  `json:"updated_at"`
	Status                 string                  `json:"status"`
	PageCount              int64                   `json:"page_count"`
	InputKind              string                  `json:"input_kind"`
	TextSource             string                  `json:"text_source"`
	Summary                string                  `json:"summary"`
	Confidence             float64                 `json:"confidence"`
	PhysicalOriginalAction string                  `json:"physical_original_action"`
	Error                  string                  `json:"error"`
	FinalPath              string                  `json:"final_path"`
	Classification         classify.Classification `json:"classification"`
	SuggestedPath          string                  `json:"suggested_path"`
	URLs                   jobURLs                 `json:"urls"`
}

type jobURLs struct {
	Current string `json:"current"`
	Raw     string `json:"raw"`
	Text    string `json:"text"`
	Pages   string `json:"pages"`
}

type dashboardResponse struct {
	Build              buildinfo.Manifest        `json:"build"`
	Similarity         similarityState           `json:"similarity"`
	DatabaseBackup     databaseBackupStatus      `json:"database_backup"`
	Settings           dashboardSettings         `json:"settings"`
	Stats              dashboardStats            `json:"stats"`
	Folders            []string                  `json:"folders"`
	ReviewJobs         []jobView                 `json:"review_jobs"`
	RecentJobs         []jobView                 `json:"recent_jobs"`
	AllJobs            []jobView                 `json:"all_jobs"`
	Progress           map[string]db.JobProgress `json:"progress"`
	RecipientProfiles  []config.RecipientProfile `json:"recipient_profiles"`
	RecipientAddresses []string                  `json:"recipient_addresses"`
	LearningCount      int64                     `json:"learning_count"`
	LearningPath       string                    `json:"learning_path"`
}

type dashboardSettings struct {
	EmbeddingsEnabled   bool   `json:"embeddings_enabled"`
	EmbeddingModel      string `json:"embedding_model"`
	EmbeddingEndpoint   string `json:"embedding_endpoint"`
	Inbox               string `json:"inbox"`
	ArchiveRoot         string `json:"archive_root"`
	ArchiveExists       bool   `json:"archive_exists"`
	ArchiveError        string `json:"archive_error"`
	SetupRequired       bool   `json:"setup_required"`
	SetupStep           string `json:"setup_step"`
	ScannerShareChecked bool   `json:"scanner_share_checked"`
	ScannerShareReady   bool   `json:"scanner_share_ready"`
	Model               string `json:"model"`
	ModelProvider       string `json:"model_provider"`
	OCREngine           string `json:"ocr_engine"`
	OCRInstalled        bool   `json:"ocr_installed"`
	LabelsEngine        string `json:"labels_engine"`
	LabelsInstalled     bool   `json:"labels_installed"`
	LabelsSupported     bool   `json:"labels_supported"`
	ModelEnabled        bool   `json:"model_enabled"`
}

type dashboardStats struct {
	Review   int `json:"review"`
	Archived int `json:"archived"`
	Failed   int `json:"failed"`
	Total    int `json:"total"`
}

type pageView struct {
	Page     int      `json:"page"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	ImageURL string   `json:"image_url"`
	Boxes    []ocrBox `json:"boxes"`
}

type ocrBox struct {
	Left       int     `json:"left"`
	Top        int     `json:"top"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Confidence float64 `json:"confidence"`
	Text       string  `json:"text"`
}

func serveDashboard(ctx context.Context, cfg config.Config, configPath string) error {
	processor, cleanup, err := newProcessorAtPath(ctx, cfg, configPath)
	if err != nil {
		return err
	}
	defer cleanup()
	return processor.serve(ctx)
}

func runService(ctx context.Context, cfg config.Config, configPath string) error {
	processor, cleanup, err := newProcessorAtPath(ctx, cfg, configPath)
	if err != nil {
		return err
	}
	defer cleanup()
	serviceCtx, stopService := context.WithCancel(ctx)
	serverErr := make(chan error, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		serverErr <- processor.serve(serviceCtx)
		stopService()
	}()
	defer func() { stopService(); <-serverDone }()
	ticker := time.NewTicker(time.Duration(cfg.Service.PollSeconds) * time.Second)
	defer ticker.Stop()
	backupTicker := time.NewTicker(24 * time.Hour)
	defer backupTicker.Stop()
	initialBackup := time.After(30 * time.Second)
	backup := func() {
		if strings.TrimSpace(cfg.Paths.ArchiveRoot) == "" {
			return
		}
		path, err := processor.backupDatabase(ctx)
		if err != nil {
			slog.Warn("database backup failed", "error", err)
			return
		}
		slog.Info("database backup created", "path", path)
	}
	slog.Info("paperless service running", "inbox", cfg.Paths.Inbox)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-serverErr:
			return err
		case <-initialBackup:
			backup()
			initialBackup = nil
		case <-backupTicker.C:
			backup()
		case <-ticker.C:
			count, err := processor.queueInboxOnce(serviceCtx)
			if err != nil {
				slog.Error("inbox processing failed", "error", err)
			} else if count > 0 {
				slog.Info("queued inbox files", "count", count)
			}
		}
	}
}

func (p *Processor) serve(ctx context.Context) error {
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	addr := net.JoinHostPort(p.cfg.Service.Host, strconv.Itoa(p.cfg.Service.Port))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	// Holding the port means no other service is running, and no worker has started.
	if err := p.cleanProcessingLeftovers(ctx); err != nil {
		slog.Warn("could not remove all processing leftovers", "error", err)
	}
	relayConfig := p.cfg
	relayConfig.Service.Port = listener.Addr().(*net.TCPAddr).Port
	stopRelay, err := p.startDashboardRelay(relayConfig.DashboardURL())
	if err != nil {
		return fmt.Errorf("start dashboard notification relay: %w", err)
	}
	defer stopRelay()
	defer p.dashboardEvents.close()
	defer p.runs.changes.close()
	workersDone := make(chan struct{})
	go func() { defer close(workersDone); _ = p.processQueue(workerCtx, false) }()
	defer func() { stopWorkers(); <-workersDone }()
	similarityDone := make(chan struct{})
	go func() { defer close(similarityDone); p.processSimilarity(workerCtx) }()
	defer func() { stopWorkers(); <-similarityDone }()

	server := &http.Server{Addr: addr, Handler: p.handler(), ReadHeaderTimeout: 10 * time.Second}
	var restarting atomic.Bool
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-workerCtx.Done():
		case <-p.restart:
			restarting.Store(true)
		}
		p.dashboardEvents.close()
		p.runs.changes.close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	slog.Info("dashboard listening", "url", p.cfg.DashboardURL())
	err = server.Serve(listener)
	if err == http.ErrServerClosed {
		<-shutdownDone
		if restarting.Load() {
			return errRestartRequested
		}
		return nil
	}
	return err
}

func (p *Processor) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/jobs/{jobID}/similar", p.handleSimilarDocumentsAPI)
	mux.HandleFunc("POST /api/setup/embeddings", p.handleEmbeddingSetupAPI)
	mux.HandleFunc("GET /api/dashboard", p.handleDashboardAPI)
	mux.HandleFunc("GET /api/dashboard/events", p.handleDashboardEvents)
	mux.HandleFunc("POST /api/internal/dashboard/notify", p.handleDashboardNotification)
	mux.HandleFunc("GET /api/jobs", p.handleJobsAPI)
	mux.HandleFunc("GET /api/jobs/{jobID}", p.handleJobAPI)
	mux.HandleFunc("GET /api/jobs/{jobID}/destination", p.handleDestinationAPI)
	mux.HandleFunc("GET /api/jobs/{jobID}/page-selection", p.handlePageSelection)
	mux.HandleFunc("POST /api/jobs/{jobID}/page-selection", p.handlePageSelection)
	mux.HandleFunc("GET /api/jobs/{jobID}/selected.pdf", p.handleSelectedPDF)
	mux.HandleFunc("GET /api/jobs/{jobID}/pages", p.handleJobPagesAPI)
	mux.HandleFunc("GET /api/jobs/{jobID}/blocks", p.handleDocumentBlocksAPI)
	mux.HandleFunc("POST /api/jobs/{jobID}/classify-blocks", p.handleClassifyBlocksAPI)
	mux.HandleFunc("POST /api/uploads", p.handleUploadAPI)
	mux.HandleFunc("GET /api/uploads/{runID}/events", p.handleRunEvents)
	mux.HandleFunc("POST /api/jobs/{jobID}/approve", p.handleApproveAPI)
	mux.HandleFunc("POST /api/jobs/{jobID}/reject", p.handleRejectAPI)
	mux.HandleFunc("POST /api/jobs/{jobID}/retry", p.handleRetryAPI)
	mux.HandleFunc("POST /api/folders/refresh", p.handleRefreshFoldersAPI)
	mux.HandleFunc("POST /api/recipients", p.handleSaveRecipientAPI)
	mux.HandleFunc("PUT /api/recipient-addresses", p.handleSaveRecipientAddressesAPI)
	mux.HandleFunc("POST /api/backups", p.handleDatabaseBackupAPI)
	mux.HandleFunc("POST /api/setup/documents-directory", p.handleChooseDocumentsDirectoryAPI)
	mux.HandleFunc("POST /api/setup/model", p.handleModelSetupAPI)
	mux.HandleFunc("POST /api/setup/progress", p.handleSetupProgressAPI)
	mux.HandleFunc("POST /api/setup/bonsai/install", p.handleBonsaiInstallAPI)
	mux.HandleFunc("POST /api/setup/ocr", p.handleOCREngineAPI)
	mux.HandleFunc("POST /api/setup/labels/install", p.handleLabelsInstallAPI)
	mux.HandleFunc("POST /api/setup/ocr/install", p.handleOCRInstallAPI)
	mux.HandleFunc("POST /api/setup/open-sharing-settings", p.handleOpenSharingSettingsAPI)
	mux.HandleFunc("GET /files/{jobID}/{kind}", p.handleJobFile)
	mux.HandleFunc("GET /files/{jobID}/pages/{page}/cleaned", p.handleJobPageImage)
	// Registered routes win; without this, the web app would answer unknown ones.
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, _ *http.Request) {
		writeAPIError(w, errors.New("API endpoint not found"), http.StatusNotFound)
	})
	mux.HandleFunc("GET /", handleWebAsset)

	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, errors.New("cross-origin requests are not allowed; use the Paperless dashboard"), http.StatusForbidden)
	}))
	return withSecurityHeaders(newHostPolicy(p.cfg.Service).protect(protection.Handler(mux)))
}

// The app loads only its own bundled files. The PDF preview is a same-origin frame.
const dashboardCSP = "default-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'self'"

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", dashboardCSP)
		next.ServeHTTP(w, r)
	})
}

func (p *Processor) handleDashboardAPI(w http.ResponseWriter, r *http.Request) {
	if err := p.syncFolderInventory(r.Context()); err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	reviews, err := p.store.Queries.ListReviewJobs(r.Context(), -1) // SQLite: no limit
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	recent, err := p.store.Queries.ListRecentJobs(r.Context(), 8)
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	all, err := p.store.Queries.ListAllJobs(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	currentProgress, err := p.store.CurrentProgress(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	folders, err := p.folders(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	share := InboxShareStatus(p.cfg.Paths.Inbox)
	profiles, err := p.store.RecipientProfiles(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	addresses, err := p.store.RecipientAddresses(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	learningCount, err := p.store.Queries.CountRoutingExamples(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	archiveExists, archiveError := archiveDirectoryStatus(p.cfg.Paths.ArchiveRoot)
	if folders == nil {
		folders = []string{}
	}
	response := dashboardResponse{
		Build:              buildinfo.Current(),
		Similarity:         p.similaritySnapshot(),
		DatabaseBackup:     databaseBackups(p.cfg.Paths.ArchiveRoot),
		RecipientProfiles:  profiles,
		RecipientAddresses: addresses,
		LearningCount:      learningCount,
		LearningPath:       p.cfg.DBPath(),
		Settings: dashboardSettings{
			EmbeddingsEnabled:   p.cfg.Embeddings.Enabled,
			EmbeddingModel:      p.cfg.Embeddings.Model,
			EmbeddingEndpoint:   p.cfg.Embeddings.Endpoint,
			Inbox:               p.cfg.Paths.Inbox,
			ArchiveRoot:         p.cfg.Paths.ArchiveRoot,
			ArchiveExists:       archiveExists,
			ArchiveError:        archiveError,
			SetupRequired:       p.cfg.NeedsSetup(),
			SetupStep:           p.cfg.SetupStep(),
			ScannerShareChecked: share.Checked,
			ScannerShareReady:   share.Shared,
			Model:               p.cfg.ModelName(),
			ModelProvider:       p.cfg.LLM.Provider,
			OCREngine:           p.cfg.OCR.Engine,
			OCRInstalled:        ocria.Available(p.cfg) == nil,
			LabelsEngine:        p.cfg.Labels.Engine,
			LabelsInstalled:     decide.Available(p.cfg) == nil,
			LabelsSupported:     decide.Supported(),
			ModelEnabled:        p.cfg.LLM.Enabled,
		},
		Stats:      calculateDashboardStats(reviews, all),
		Folders:    folders,
		ReviewJobs: jobsToViews(reviews),
		RecentJobs: jobsToViews(recent),
		AllJobs:    jobsToViews(all),
		Progress:   currentProgress,
	}
	writeJSON(w, http.StatusOK, response)
}

func (p *Processor) handleJobsAPI(w http.ResponseWriter, r *http.Request) {
	jobs, err := p.store.Queries.ListRecentJobs(r.Context(), 100)
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, jobsToViews(jobs))
}

func (p *Processor) handleJobAPI(w http.ResponseWriter, r *http.Request) {
	job, err := p.store.Queries.GetJob(r.Context(), r.PathValue("jobID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, jobToView(job))
}

func (p *Processor) handleUploadAPI(w http.ResponseWriter, r *http.Request) {
	if p.cfg.NeedsSetup() {
		writeAPIError(w, errors.New("finish the setup guide before uploading documents"), http.StatusConflict)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 100<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("document")
	if err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	defer file.Close()
	clientID := r.FormValue("upload_id")
	if len(clientID) > 128 {
		writeAPIError(w, errors.New("upload ID is too long"), http.StatusBadRequest)
		return
	}
	filename := filepath.Base(header.Filename)
	if !supportedInputs[strings.ToLower(filepath.Ext(filename))] {
		writeAPIError(w, fmt.Errorf("unsupported file type: %s", filepath.Ext(filename)), http.StatusBadRequest)
		return
	}
	runID := randomID()
	jobID := randomID()
	state := p.runs.create(runID, clientID)
	state.publish(progressEvent("upload", "received", "Upload received by server.", 4))
	uploadDir := filepath.Join(p.cfg.Paths.Processing, "uploads", runID)
	if err := os.MkdirAll(uploadDir, 0o755); err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	created := false
	defer func() {
		if !created {
			_ = os.RemoveAll(uploadDir)
		}
	}()
	uploadPath := filepath.Join(uploadDir, filename)
	out, err := os.Create(uploadPath)
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	_, copyErr := io.Copy(out, file)
	closeErr := out.Close()
	if copyErr != nil {
		writeAPIError(w, copyErr, http.StatusInternalServerError)
		return
	}
	if closeErr != nil {
		writeAPIError(w, closeErr, http.StatusInternalServerError)
		return
	}
	info, err := os.Stat(uploadPath)
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	// Publish first: a worker may start as soon as the job is committed.
	state.publish(progressEvent("upload", "saved", "Upload stored; queueing document processing.", 6))
	if _, err := p.queueJob(r.Context(), db.QueuedWork{JobID: jobID, RunID: runID, ClientID: clientID}, uploadPath, info, state.reporter()); err != nil {
		state.finish(err)
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	created = true
	p.persistRun(state, jobID)
	writeJSON(w, http.StatusAccepted, map[string]string{"run_id": runID, "job_id": jobID})
}

func (p *Processor) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runID")
	if !isSafeID(runID) {
		http.NotFound(w, r)
		return
	}
	state, ok := p.runs.get(runID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, fmt.Errorf("streaming unsupported"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	_, _ = io.WriteString(w, "retry: 1000\n\n")
	snapshot, events, done := state.subscribe()
	for _, event := range snapshot {
		if err := writeSSE(w, event); err != nil {
			if events != nil {
				state.unsubscribe(events)
			}
			return
		}
		flusher.Flush()
	}
	if done {
		return
	}
	defer state.unsubscribe(events)
	for {
		select {
		case <-r.Context().Done():
			return
		case event, open := <-events:
			if !open {
				return
			}
			if err := writeSSE(w, event); err != nil {
				return
			}
			flusher.Flush()
			if event.Done {
				return
			}
		}
	}
}

func (p *Processor) handleApproveAPI(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Folder                 string                  `json:"folder"`
		Filename               string                  `json:"filename"`
		PhysicalOriginalAction string                  `json:"physical_original_action"`
		RecipientProfileID     *int64                  `json:"recipient_profile_id"`
		Recipient              *string                 `json:"recipient"`
		RecipientScope         *string                 `json:"recipient_scope"`
		RecipientAddresses     []string                `json:"recipient_addresses"`
		RecipientPostalAddress *document.PostalAddress `json:"recipient_postal_address"`
		ArchiveMode            string                  `json:"archive_mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&input); err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	var corrections []RecipientCorrection
	if input.RecipientProfileID != nil {
		if *input.RecipientProfileID <= 0 || input.Recipient != nil || input.RecipientScope != nil {
			writeAPIError(w, errors.New("choose either a saved recipient or a new recipient"), http.StatusBadRequest)
			return
		}
		corrections = append(corrections, RecipientCorrection{ProfileID: *input.RecipientProfileID})
	} else if input.Recipient != nil || input.RecipientScope != nil {
		if input.Recipient == nil || input.RecipientScope == nil {
			writeAPIError(w, errors.New("recipient and capacity must be supplied together"), http.StatusBadRequest)
			return
		}
		corrections = append(corrections, RecipientCorrection{Recipient: *input.Recipient, Scope: *input.RecipientScope, Addresses: input.RecipientAddresses, PostalAddress: input.RecipientPostalAddress})
	}
	finalPath, err := p.ApproveJob(r.Context(), r.PathValue("jobID"), input.Folder, input.Filename, input.PhysicalOriginalAction, input.ArchiveMode, corrections...)
	if err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	_ = p.syncFolderInventory(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"final_path": finalPath})
}

// handleDestinationAPI tells the reviewer the name a file will really get.
func (p *Processor) handleDestinationAPI(w http.ResponseWriter, r *http.Request) {
	job, err := p.store.Queries.GetJob(r.Context(), r.PathValue("jobID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	path, renamed, err := p.archivePreview(job, query.Get("folder"), query.Get("filename"), query.Get("archive_mode") == "replace")
	if err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "renamed": renamed})
}

func (p *Processor) handleRejectAPI(w http.ResponseWriter, r *http.Request) {
	if err := p.RejectJob(r.Context(), r.PathValue("jobID")); err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (p *Processor) handleRetryAPI(w http.ResponseWriter, r *http.Request) {
	runID, err := p.retryJob(r.Context(), r.PathValue("jobID"))
	if err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"run_id": runID, "job_id": r.PathValue("jobID")})
}

func (p *Processor) handleRefreshFoldersAPI(w http.ResponseWriter, r *http.Request) {
	if err := p.syncFolderInventory(r.Context()); err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	p.notifyDashboard()
	folders, err := p.folders(r.Context())
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"folders": folders})
}

func (p *Processor) handleJobFile(w http.ResponseWriter, r *http.Request) {
	job, err := p.store.Queries.GetJob(r.Context(), r.PathValue("jobID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var filePath string
	switch r.PathValue("kind") {
	case "raw":
		filePath = job.RawPath
	case "current":
		filePath = job.CurrentPath
	case "text":
		filePath = job.TextPath
	default:
		http.NotFound(w, r)
		return
	}
	serveLocalFile(w, r, filePath)
}

func (p *Processor) handleJobPagesAPI(w http.ResponseWriter, r *http.Request) {
	job, err := p.store.Queries.GetJob(r.Context(), r.PathValue("jobID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	pages := make([]pageView, 0, job.PageCount)
	for pageNumber := 1; pageNumber <= int(job.PageCount); pageNumber++ {
		imagePath := filepath.Join(p.cfg.Paths.Processing, job.ID, "cleaned", fmt.Sprintf("page-%04d.png", pageNumber))
		width, height, err := imageDimensions(imagePath)
		if err != nil {
			continue
		}
		tsvPath := filepath.Join(p.cfg.Paths.Processing, job.ID, "ocr", fmt.Sprintf("page-%04d.tsv", pageNumber))
		tsv, _ := os.ReadFile(tsvPath)
		pages = append(pages, pageView{
			Page:     pageNumber,
			Width:    width,
			Height:   height,
			ImageURL: fmt.Sprintf("/files/%s/pages/%d/cleaned", job.ID, pageNumber),
			Boxes:    parseOCRBoxes(string(tsv)),
		})
	}
	writeJSON(w, http.StatusOK, map[string][]pageView{"pages": pages})
}

func (p *Processor) handleJobPageImage(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("jobID")
	if !isSafeID(jobID) {
		http.NotFound(w, r)
		return
	}
	pageNumber, err := strconv.Atoi(r.PathValue("page"))
	if err != nil || pageNumber < 1 || pageNumber > 1000 {
		http.NotFound(w, r)
		return
	}
	filePath := filepath.Join(p.cfg.Paths.Processing, jobID, "cleaned", fmt.Sprintf("page-%04d.png", pageNumber))
	serveLocalFile(w, r, filePath)
}

func jobsToViews(jobs []sqlc.Job) []jobView {
	views := make([]jobView, 0, len(jobs))
	for _, job := range jobs {
		views = append(views, jobToView(job))
	}
	return views
}

func jobToView(job sqlc.Job) jobView {
	classification := classify.Classification{}
	_ = json.Unmarshal([]byte(job.ClassificationJson), &classification)
	if classification.Reasons == nil {
		classification.Reasons = []string{}
	}
	if classification.FolderRankings == nil {
		classification.FolderRankings = []classify.FolderRanking{}
	}
	suggestedPath := classification.SuggestedFilename
	if classification.SuggestedFolder != "" {
		suggestedPath = path.Join(classification.SuggestedFolder, classification.SuggestedFilename)
	}
	base := "/files/" + job.ID
	return jobView{
		ID:                     job.ID,
		SourceFilename:         job.SourceFilename,
		ScanTimestamp:          job.ScanTimestamp,
		UpdatedAt:              job.UpdatedAt,
		Status:                 job.Status,
		PageCount:              job.PageCount,
		InputKind:              job.InputKind,
		TextSource:             job.TextSource,
		Summary:                job.Summary,
		Confidence:             job.Confidence,
		PhysicalOriginalAction: job.PhysicalOriginalAction,
		Error:                  job.Error,
		FinalPath:              job.FinalPath,
		Classification:         classification,
		SuggestedPath:          suggestedPath,
		URLs: jobURLs{
			Current: base + "/current",
			Raw:     base + "/raw",
			Text:    base + "/text",
			Pages:   "/api/jobs/" + job.ID + "/pages",
		},
	}
}

func calculateDashboardStats(reviews, all []sqlc.Job) dashboardStats {
	stats := dashboardStats{Review: len(reviews), Total: len(all)}
	for _, job := range all {
		switch job.Status {
		case StatusArchived:
			stats.Archived++
		case StatusFailed:
			stats.Failed++
		}
	}
	return stats
}

func parseOCRBoxes(tsv string) []ocrBox {
	lines := strings.Split(tsv, "\n")
	boxes := make([]ocrBox, 0)
	for index, line := range lines {
		if index == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 12 || fields[0] != "5" || strings.TrimSpace(fields[11]) == "" {
			continue
		}
		confidence, err := strconv.ParseFloat(fields[10], 64)
		if err != nil || confidence < 0 {
			continue
		}
		left, leftErr := strconv.Atoi(fields[6])
		top, topErr := strconv.Atoi(fields[7])
		width, widthErr := strconv.Atoi(fields[8])
		height, heightErr := strconv.Atoi(fields[9])
		if leftErr != nil || topErr != nil || widthErr != nil || heightErr != nil {
			continue
		}
		boxes = append(boxes, ocrBox{Left: left, Top: top, Width: width, Height: height, Confidence: confidence, Text: fields[11]})
	}
	return boxes
}

func imageDimensions(filePath string) (int, int, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return 0, 0, err
	}
	defer file.Close()
	config, _, err := image.DecodeConfig(file)
	if err != nil {
		return 0, 0, err
	}
	return config.Width, config.Height, nil
}

func serveLocalFile(w http.ResponseWriter, r *http.Request, filePath string) {
	serveTaggedFile(w, r, filePath, "")
}

// serveTaggedFile lets browsers keep a copy but makes them ask for a newer one
// every time. The same address serves other content after page edits or another
// OCR run, so an empty tag is replaced by a hash of the bytes being sent. File
// times are left out: an older file can replace a newer one.
func serveTaggedFile(w http.ResponseWriter, r *http.Request, filePath, tag string) {
	file, err := os.Open(filePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if tag == "" {
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil {
			http.Error(w, "file could not be read", http.StatusInternalServerError)
			return
		}
		tag = `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "private, no-cache")
	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(filePath)))
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	// Browsers' built-in PDF viewers can fail under the app's resource policy.
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	w.Header().Set("Content-Disposition", "inline; filename=\""+strings.ReplaceAll(filepath.Base(filePath), "\"", "")+"\"")
	http.ServeContent(w, r, "", time.Time{}, file)
}

func handleWebAsset(w http.ResponseWriter, r *http.Request) {
	assets, err := fs.Sub(webAssets, "webdist")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	requested := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if requested == "." || requested == "" {
		requested = "index.html"
	}
	content, err := fs.ReadFile(assets, requested)
	if err != nil {
		requested = "index.html"
		content, err = fs.ReadFile(assets, requested)
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if contentType := mime.TypeByExtension(path.Ext(requested)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if requested != "index.html" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	_, _ = w.Write(content)
}

func writeSSE(w io.Writer, event progress.Event) error {
	eventName := "progress"
	if event.Done && event.Level == "error" {
		eventName = "failed"
	} else if event.Done {
		eventName = "done"
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, payload)
	return err
}

func progressEvent(phase, step, message string, percent int) progress.Event {
	return progress.Event{At: time.Now().UTC(), Level: "info", Phase: phase, Step: step, Message: message, Percent: percent}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, err error, status int) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func directoryExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func isSafeID(value string) bool {
	if len(value) < 8 || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '-' && char != '_' {
			return false
		}
	}
	return true
}
