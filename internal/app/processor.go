package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"paperless/internal/classify"
	"paperless/internal/config"
	"paperless/internal/db"
	"paperless/internal/db/sqlc"
	"paperless/internal/decide"
	"paperless/internal/document"
	"paperless/internal/ocr"
	"paperless/internal/policy"
	"paperless/internal/progress"
)

const (
	StatusReceived    = "received"
	StatusCopyingRaw  = "copying_raw"
	StatusProcessing  = "processing"
	StatusOCRComplete = "ocr_complete"
	StatusClassified  = "classified"
	StatusArchived    = "archived"
	StatusNeedsReview = "needs_review"
	StatusFailed      = "failed"
	StatusDuplicate   = "duplicate"
	StatusRejected    = "rejected"
)

// copyTimeFormat starts the names of raw copies, processing inputs, and duplicates.
const copyTimeFormat = "20060102-150405"

var supportedInputs = map[string]bool{
	".pdf":  true,
	".png":  true,
	".jpg":  true,
	".jpeg": true,
}

type processingAttempt struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type Processor struct {
	pagesMu               sync.Mutex
	blocksMu              sync.Mutex
	processingMu          sync.Mutex
	activeJobs            map[string]*processingAttempt
	similarityMu          sync.RWMutex
	similarity            similarityState
	similarityWake        chan struct{}
	cfg                   config.Config
	configPath            string
	store                 *db.Store
	dashboardEvents       dashboardEvents
	servingDashboard      atomic.Bool
	dashboardRelayToken   string
	runs                  *runRegistry
	queueWake             chan struct{}
	restart               chan struct{}
	directoryChooser      func(context.Context) (string, error)
	sharingSettingsOpener func(context.Context) error
	ocrSlots              chan struct{}
	classificationSlots   chan struct{}
	processOCR            func(context.Context, config.Config, string, string, progress.Reporter) (ocr.Result, error)
	modelInstallBusy      atomic.Bool
	ocrInstallBusy        atomic.Bool
	labelsInstallBusy     atomic.Bool
	labelsInstaller       func(context.Context, config.Config, func(string)) error
	ocrInstaller          func(context.Context, config.Config, func(string)) error
	modelInstaller        bonsaiInstaller
}

type DryRunResult struct {
	RunID          string                  `json:"run_id"`
	OriginalPath   string                  `json:"original_path"`
	SuggestedPath  string                  `json:"suggested_path"`
	WouldAutoFile  bool                    `json:"would_auto_file"`
	PolicyReasons  []string                `json:"policy_reasons"`
	TextPath       string                  `json:"text_path"`
	OCRPDFPath     string                  `json:"ocr_pdf_path"`
	OCRText        string                  `json:"ocr_text"`
	OCR            ocr.Result              `json:"ocr"`
	Classification classify.Classification `json:"classification"`
}

func ProcessOnce(ctx context.Context, cfg config.Config) (int, error) {
	processor, cleanup, err := newProcessor(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	return processor.ProcessInboxOnce(ctx)
}

func DryRunFile(ctx context.Context, cfg config.Config, path string) (DryRunResult, error) {
	processor, cleanup, err := newProcessor(ctx, cfg)
	if err != nil {
		return DryRunResult{}, err
	}
	defer cleanup()
	// The paths in the result point into this workspace; callers use its text.
	runID := randomID()
	defer func() {
		if err := os.RemoveAll(filepath.Join(cfg.Paths.Processing, "dry-run", runID)); err != nil {
			slog.Warn("could not remove dry-run workspace", "error", err)
		}
	}()
	return processor.dryRunFile(ctx, path, runID, nil)
}

func newProcessor(ctx context.Context, cfg config.Config) (*Processor, func(), error) {
	return newProcessorAtPath(ctx, cfg, config.DefaultPath())
}

func newProcessorAtPath(ctx context.Context, cfg config.Config, configPath string) (*Processor, func(), error) {
	if err := cfg.EnsureDirs(); err != nil {
		return nil, nil, err
	}
	store, err := db.Open(ctx, cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	processor := &Processor{
		cfg:                   cfg,
		activeJobs:            make(map[string]*processingAttempt),
		similarityWake:        make(chan struct{}, 1),
		configPath:            configPath,
		store:                 store,
		runs:                  newRunRegistry(),
		queueWake:             make(chan struct{}, 16),
		restart:               make(chan struct{}, 1),
		directoryChooser:      chooseDocumentsDirectory,
		sharingSettingsOpener: openSharingSettings,
		ocrSlots:              make(chan struct{}, ocrWorkerCount(cfg)),
		classificationSlots:   make(chan struct{}, 1),
		processOCR:            ocr.ProcessWithProgress,
	}
	if err := processor.syncFolderInventory(ctx); err != nil {
		store.Close()
		return nil, nil, err
	}
	return processor, func() { decide.Stop(); store.Close() }, nil
}

func (p *Processor) ProcessFile(ctx context.Context, inboxPath string) (string, error) {
	return p.processFile(ctx, randomID(), inboxPath, false, nil)
}

func (p *Processor) ProcessUploadedFile(ctx context.Context, jobID, uploadPath string, reporter progress.Reporter) (string, error) {
	if jobID == "" {
		jobID = randomID()
	}
	return p.processFile(ctx, jobID, uploadPath, true, reporter)
}

func (p *Processor) processFile(ctx context.Context, jobID, inboxPath string, forceReview bool, reporter progress.Reporter) (string, error) {
	info, err := os.Stat(inboxPath)
	if err != nil {
		return "", err
	}
	if err := p.createJob(ctx, jobID, inboxPath, info, reporter); err != nil {
		return "", err
	}
	work := processingWork{QueuedWork: db.QueuedWork{JobID: jobID, Inbox: !forceReview}, inputPath: inboxPath, scanTime: info.ModTime()}
	if err := p.processCreatedJob(ctx, work, reporter); err != nil {
		return jobID, err
	}
	return jobID, nil
}

func (p *Processor) createJob(ctx context.Context, jobID, inputPath string, info os.FileInfo, reporter progress.Reporter) error {
	_, err := p.recordJob(ctx, jobID, inputPath, info, nil, reporter)
	return err
}

// queueJob records a document together with its queued work. It reports false if
// the input file is already queued.
func (p *Processor) queueJob(ctx context.Context, work db.QueuedWork, inputPath string, info os.FileInfo, reporter progress.Reporter) (bool, error) {
	created, err := p.recordJob(ctx, work.JobID, inputPath, info, &work, reporter)
	if created {
		p.wakeQueue()
	}
	return created, err
}

func (p *Processor) recordJob(ctx context.Context, jobID, inputPath string, info os.FileInfo, work *db.QueuedWork, reporter progress.Reporter) (bool, error) {
	reporter.Info("prepare", "database", "Creating document record.", 0, 0, 8)
	created, err := p.store.CreateJob(ctx, sqlc.CreateJobParams{
		ID:             jobID,
		SourceFilename: filepath.Base(inputPath),
		CurrentPath:    inputPath,
		ScanTimestamp:  scanTimestamp(info),
		UpdatedAt:      db.Now(),
		Status:         StatusReceived,
	}, work)
	if err != nil || !created {
		return false, err
	}
	p.notifyDashboard()
	return true, nil
}

func scanTimestamp(info os.FileInfo) string {
	return info.ModTime().UTC().Format(time.RFC3339)
}

func (p *Processor) processCreatedJob(ctx context.Context, work processingWork, reporter progress.Reporter) error {
	p.processingMu.Lock()
	if attempt := p.activeJobs[work.JobID]; attempt != nil {
		select {
		case <-attempt.done:
		default:
			p.processingMu.Unlock()
			return fmt.Errorf("%w: document is already processing", errWorkDeferred)
		}
	}
	job, err := p.store.Queries.GetJob(ctx, work.JobID)
	if err != nil {
		p.processingMu.Unlock()
		return p.stopWork(ctx, work, err)
	}
	if work.ID != "" {
		ready, err := p.claimQueuedWork(ctx, job, &work)
		if err != nil || !ready {
			defer p.processingMu.Unlock()
			if err != nil {
				return p.stopWork(ctx, work, err)
			}
			return nil
		}
	} else if job.Status != StatusReceived || job.CurrentPath != work.inputPath {
		p.processingMu.Unlock()
		return errWorkSuperseded
	}
	jobCtx, cancel := context.WithCancel(ctx)
	attempt := &processingAttempt{cancel: cancel, done: make(chan struct{})}
	p.activeJobs[work.JobID] = attempt
	p.processingMu.Unlock()
	defer func() {
		cancel()
		// Signal before acquiring the mutex: reprocessing waits while holding it.
		close(attempt.done)
		p.processingMu.Lock()
		if p.activeJobs[work.JobID] == attempt {
			delete(p.activeJobs, work.JobID)
		}
		p.processingMu.Unlock()
	}()
	if err := p.processJob(jobCtx, work, reporter); err != nil {
		return p.stopWork(ctx, work, err)
	}
	return nil
}

func (p *Processor) processJob(ctx context.Context, work processingWork, reporter progress.Reporter) error {
	jobID, inboxPath := work.JobID, work.inputPath
	timestamp := time.Now().Format(copyTimeFormat)
	// Preserve the input format until OCR converts it to a searchable PDF.
	// Renaming an image to .pdf makes the renderer send it to Poppler.
	sourceName := safeInputName(filepath.Base(inboxPath))
	job, err := p.store.Queries.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	// An existing raw copy means an earlier attempt already checked for duplicates.
	if job.RawPath == "" {
		reporter.Info("prepare", "raw", "Keeping an untouched raw copy.", 0, 0, 10)
		rawPath := uniquePath(filepath.Join(p.cfg.Paths.Raw, timestamp+"__"+jobID[:8]+"__"+sourceName))
		if err := copyFile(inboxPath, rawPath); err != nil {
			_ = os.Remove(rawPath) // A partial copy is not an original.
			return err
		}
		hash, err := sha256File(rawPath)
		if err != nil {
			return err
		}
		params := sqlc.SetRawCopyParams{RawPath: rawPath, FileHash: hash, Status: StatusCopyingRaw, UpdatedAt: db.Now(), ID: jobID}
		if work.Reprocess {
			err = p.store.Queries.SetRawCopy(ctx, params)
		} else {
			var duplicate sqlc.Job
			duplicate, err = p.store.RegisterRawCopy(ctx, params)
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
			job.DuplicateOf = duplicate.ID
		}
		if err != nil {
			return err
		}
		p.notifyDashboard()
	}
	if job.DuplicateOf != "" {
		duplicatePath := uniquePath(filepath.Join(p.cfg.Paths.Duplicates, timestamp+"__"+jobID[:8]+"__"+sourceName))
		if err := moveFile(inboxPath, duplicatePath); err != nil {
			return err
		}
		p.removeEmptyUploadDir(inboxPath)
		// The file has moved: record that even if processing is being canceled.
		if err := p.store.Queries.SetDuplicate(context.WithoutCancel(ctx), sqlc.SetDuplicateParams{
			CurrentPath:            duplicatePath,
			Status:                 StatusDuplicate,
			DuplicateOf:            job.DuplicateOf,
			PhysicalOriginalAction: "discard_candidate",
			UpdatedAt:              db.Now(),
			ID:                     jobID,
		}); err != nil {
			return err
		}
		p.notifyDashboard()
		return nil
	}

	processingInput := uniquePath(filepath.Join(p.cfg.Paths.Processing, timestamp+"__"+jobID[:8]+"__"+sourceName))
	reporter.Info("prepare", "processing", "Moving document into the processing workspace.", 0, 0, 12)
	if err := moveFile(inboxPath, processingInput); err != nil {
		return err
	}
	p.removeEmptyUploadDir(inboxPath)
	if err := p.store.Queries.SetCurrentStatus(ctx, sqlc.SetCurrentStatusParams{
		CurrentPath: processingInput, Status: StatusProcessing, UpdatedAt: db.Now(), ID: jobID,
	}); err != nil {
		return err
	}
	p.notifyDashboard()

	workDir := filepath.Join(p.cfg.Paths.Processing, jobID)
	ocrResult, err := p.runOCR(ctx, processingInput, workDir, reporter)
	if err != nil {
		return err
	}
	if err := p.saveDocumentBlocks(ctx, jobID, ocrResult.BlockDocument); err != nil {
		return err
	}
	if err := p.store.Queries.SetOCRComplete(ctx, sqlc.SetOCRCompleteParams{
		CurrentPath: ocrResult.SearchablePDF,
		TextPath:    ocrResult.TextPath,
		TextHash:    ocrResult.TextHash,
		PageCount:   int64(ocrResult.PageCount),
		InputKind:   ocrResult.InputKind,
		TextSource:  ocrResult.TextSource,
		Status:      StatusOCRComplete,
		UpdatedAt:   db.Now(),
		ID:          jobID,
	}); err != nil {
		return err
	}
	// The job now points to the searchable PDF, and the raw copy is untouched.
	logCleanup(errors.Join(removeJobArtifact(processingInput, false), p.removeOCRIntermediates(jobID)), jobID)
	p.notifyDashboard()

	if err := p.waitForClassification(ctx, reporter); err != nil {
		return err
	}
	defer func() { <-p.classificationSlots }()

	folders, err := p.folders(ctx)
	if err != nil {
		return err
	}
	p.readDocumentBlocks(ctx, &ocrResult.BlockDocument, reporter)
	if err := p.saveDocumentBlocks(ctx, jobID, ocrResult.BlockDocument); err != nil {
		return err
	}
	classification := p.classifyDocument(ctx, ocrResult.ReadingText(), filepath.Base(inboxPath), work.scanTime, folders, p.similarExamples(ctx, jobID, reporter), reporter, ocrResult.BlockDocument)
	classify.ApplyUnified(&classification, ocrResult.BlockDocument.Unified)
	classificationJSON, _ := json.Marshal(classification)
	if err := p.store.Queries.SetClassified(ctx, sqlc.SetClassifiedParams{
		ClassificationJson:     string(classificationJSON),
		Confidence:             classification.Confidence,
		Summary:                classification.Summary,
		PhysicalOriginalAction: classification.PhysicalOriginalAction,
		Status:                 StatusClassified,
		UpdatedAt:              db.Now(),
		ID:                     jobID,
	}); err != nil {
		return err
	}
	p.notifyDashboard()

	forceReview := !work.Inbox
	// Suggested cuts always pass through review so users can restore a page.
	p.pagesMu.Lock()
	pageJob, pageErr := p.store.Queries.GetJob(ctx, jobID)
	if pageErr == nil {
		choices, e := p.pageChoices(ctx, pageJob)
		pageErr = e
		for _, choice := range choices {
			if choice.SuggestedBlank {
				forceReview = true
			}
		}
	}
	p.pagesMu.Unlock()
	if pageErr != nil {
		return pageErr
	}
	decision := policy.Evaluate(ctx, p.cfg, p.store.Queries, classification)
	if decision.AutoFile && !forceReview {
		finalPath, err := p.archiveDestination(classification.SuggestedFolder, classification.SuggestedFilename)
		if err != nil {
			return err
		}
		reporter.Info("archive", "move", "Moving document into the archive.", 0, 0, 98)
		if finalPath, err = copyToFreePath(ocrResult.SearchablePDF, finalPath); err != nil {
			return err
		}
		logCleanup(removeJobArtifact(ocrResult.SearchablePDF, false), jobID)
		// The file has moved: canceling now must not lead to filing it again.
		if err := p.store.Queries.SetArchived(context.WithoutCancel(ctx), sqlc.SetArchivedParams{
			CurrentPath: finalPath, FinalPath: finalPath, Status: StatusArchived, UpdatedAt: db.Now(), ID: jobID,
		}); err != nil {
			return err
		}
		p.notifyDashboard()
		_ = p.store.Queries.AddEvent(ctx, sqlc.AddEventParams{
			JobID: jobID, CreatedAt: db.Now(), Level: "info", Message: "archived to " + finalPath,
		})
		return nil
	}

	reviewName := jobID[:8] + "__" + safePDFName(classification.SuggestedFilename)
	reporter.Info("review", "queue", "Adding document to the review queue.", 0, 0, 98)
	reviewPath := uniquePath(filepath.Join(p.cfg.Paths.Review, reviewName))
	if err := moveFile(ocrResult.SearchablePDF, reviewPath); err != nil {
		return err
	}
	if err := p.store.Queries.SetNeedsReview(context.WithoutCancel(ctx), sqlc.SetNeedsReviewParams{
		CurrentPath: reviewPath, Status: StatusNeedsReview, UpdatedAt: db.Now(), ID: jobID,
	}); err != nil {
		return err
	}
	p.notifyDashboard()
	_ = p.store.Queries.AddEvent(ctx, sqlc.AddEventParams{
		JobID: jobID, CreatedAt: db.Now(), Level: "info", Message: "needs review: " + strings.Join(decision.Reasons, "; "),
	})
	return nil
}

func (p *Processor) DryRunFile(ctx context.Context, path string) (DryRunResult, error) {
	return p.dryRunFile(ctx, path, randomID(), nil)
}

func (p *Processor) dryRunFile(ctx context.Context, path string, runID string, reporter progress.Reporter) (DryRunResult, error) {
	if runID == "" {
		runID = randomID()
	}
	workDir := filepath.Join(p.cfg.Paths.Processing, "dry-run", runID)
	reporter.Info("prepare", "workspace", "Preparing dry-run workspace.", 0, 0, 8)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return DryRunResult{}, err
	}
	inputPath := filepath.Join(workDir, filepath.Base(path))
	reporter.Info("prepare", "copy", "Copying uploaded document into workspace.", 0, 0, 10)
	if err := copyFile(path, inputPath); err != nil {
		return DryRunResult{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return DryRunResult{}, err
	}
	reporter.Info("ocr", "start", "Starting OCR pipeline.", 0, 0, 12)
	ocrResult, err := p.runOCR(ctx, inputPath, workDir, reporter)
	if err != nil {
		return DryRunResult{}, err
	}
	if err := p.waitForClassification(ctx, reporter); err != nil {
		return DryRunResult{}, err
	}
	defer func() { <-p.classificationSlots }()

	reporter.Info("classify", "folders", "Loading archive folders for routing.", 0, 0, 87)
	folders, err := p.folders(ctx)
	if err != nil {
		return DryRunResult{}, err
	}
	p.readDocumentBlocks(ctx, &ocrResult.BlockDocument, reporter)
	// A dry run stores nothing, so it has no index entry to compare.
	classification := p.classifyDocument(ctx, ocrResult.ReadingText(), filepath.Base(path), info.ModTime(), folders, nil, reporter, ocrResult.BlockDocument)
	classify.ApplyUnified(&classification, ocrResult.BlockDocument.Unified)
	reporter.Info("policy", "evaluate", "Checking auto-file policy.", 0, 0, 97)
	decision := policy.Evaluate(ctx, p.cfg, p.store.Queries, classification)
	suggestedPath := classification.SuggestedFilename
	if classification.SuggestedFolder != "" {
		suggestedPath = filepath.Join(classification.SuggestedFolder, classification.SuggestedFilename)
	}
	return DryRunResult{
		RunID:          runID,
		OriginalPath:   path,
		SuggestedPath:  suggestedPath,
		WouldAutoFile:  decision.AutoFile,
		PolicyReasons:  decision.Reasons,
		TextPath:       ocrResult.TextPath,
		OCRPDFPath:     ocrResult.SearchablePDF,
		OCRText:        ocrResult.Text,
		OCR:            ocrResult,
		Classification: classification,
	}, nil
}

type RecipientCorrection struct {
	PostalAddress *document.PostalAddress `json:"recipient_postal_address,omitempty"`
	Addresses     []string                `json:"recipient_addresses"`
	ProfileID     int64                   `json:"recipient_profile_id"`
	Recipient     string                  `json:"recipient"`
	Scope         string                  `json:"recipient_scope"`
}

func (p *Processor) ApproveJob(ctx context.Context, jobID, folder, filename, physicalAction, archiveMode string, recipient ...RecipientCorrection) (string, error) {
	p.processingMu.Lock()
	defer p.processingMu.Unlock()
	if archiveMode != "" && archiveMode != "replace" && archiveMode != "keep_both" {
		return "", errors.New("choose replace or keep_both for the previous archived file")
	}
	folder = strings.TrimSpace(folder)
	if filepath.IsAbs(folder) {
		return "", errors.New("folder must be relative to the archive root")
	}
	if folder != "" {
		folder = filepath.ToSlash(filepath.Clean(folder))
	}
	job, err := p.store.Queries.GetJob(ctx, jobID)
	if err != nil {
		return "", err
	}
	if job.Status != StatusNeedsReview {
		return "", errors.New("only documents awaiting review can be approved")
	}
	if folder == "" {
		return "", errors.New("folder is required")
	}
	var c classify.Classification
	_ = json.Unmarshal([]byte(job.ClassificationJson), &c)
	if c.DetectedRecipient == "" {
		c.DetectedRecipient = c.Recipient
	}
	profiles, err := p.store.RecipientProfiles(ctx)
	if err != nil {
		return "", err
	}
	var profileID int64
	var recipientName string
	var recipientAddresses []string
	if len(recipient) > 0 {
		correction := recipient[0]
		if correction.ProfileID != 0 {
			for _, profile := range profiles {
				if profile.ID == correction.ProfileID {
					profileID = profile.ID
					correction.Recipient, correction.Scope = profile.Name, profile.Scope
					correction.Addresses = profile.Addresses
					break
				}
			}
			if profileID == 0 {
				return "", errors.New("saved recipient no longer exists; choose a recipient again")
			}
		}
		if len(strings.TrimSpace(correction.Recipient)) > 200 {
			return "", errors.New("recipient name is too long")
		}
		recipientName = document.NormalizeName(correction.Recipient, correction.Scope == "personal" || correction.Scope == "sole_proprietor")
		if profileID != 0 {
			recipientName = correction.Recipient
		}
		if len(correction.Addresses) > 30 {
			return "", errors.New("at most 30 recipient addresses are allowed")
		}
		for _, address := range correction.Addresses {
			if len(address) > 2000 {
				return "", errors.New("recipient address is too long")
			}
		}
		recipientAddresses = correction.Addresses
		if c.Metadata == nil {
			c.Metadata = &document.Metadata{Version: document.MetadataVersion, Date: c.DocumentDate, Subject: c.Subject, Sender: document.NormalizeIdentity(document.Party{}, false), Recipient: document.NormalizeIdentity(document.Party{}, true)}
		}
		identity := document.NormalizeIdentity(document.Party{Names: []string{recipientName}, Addresses: recipientAddresses}, correction.Scope == "personal" || correction.Scope == "sole_proprietor")
		if profileID == 0 && correction.PostalAddress != nil {
			address := *correction.PostalAddress
			values := []*string{&address.StreetName, &address.HouseNumber, &address.PostalCode, &address.City}
			for _, value := range values {
				*value = strings.TrimSpace(*value)
				if len(*value) > 500 {
					return "", errors.New("postal address component is too long")
				}
			}
			address.Lines = nil
			for _, line := range []string{strings.TrimSpace(address.StreetName + " " + address.HouseNumber), strings.TrimSpace(address.PostalCode + " " + address.City)} {
				if line != "" {
					address.Lines = append(address.Lines, line)
				}
			}
			identity.Addresses = []document.PostalAddress{}
			recipientAddresses = nil
			if len(strings.Join(address.Lines, "\n")) > 2000 {
				return "", errors.New("recipient address is too long")
			}
			if len(address.Lines) > 0 {
				identity.Addresses = append(identity.Addresses, address)
				recipientAddresses = []string{strings.Join(address.Lines, "\n")}
			}
			identity.PrimaryAddress = 0
			identity.AddressSelection = "Confirmed during document review"
		}

		if profileID != 0 {
			identity.Names = []string{recipientName}
			identity.ProfileID = profileID
			identity.Origin = "profile"
			if len(identity.Addresses) == 0 {
				identity.Addresses = c.Metadata.Recipient.Addresses
			}
		} else {
			identity.Origin = "review"
		}
		c.Metadata.Recipient = identity
		c.RecipientDisplay = strings.Join(identity.Names, ", ")
		c.RecipientProfileID = profileID
		if !classify.ValidRecipientScope(correction.Scope) {
			return "", errors.New("invalid recipient capacity")
		}
		if correction.Scope != "unknown" && recipientName == "" {
			return "", errors.New("recipient name is required for a personal or business capacity")
		}
		c.Recipient = classify.Slug(recipientName)
		c.RecipientScope = correction.Scope
		c.RecipientNeedsReview = correction.Scope == "unknown"
		c.RecipientEvidence = "Confirmed during document review"
		switch correction.Scope {
		case "personal", "sole_proprietor":
			c.RecipientType = "person"
		case "gbr", "organization":
			c.RecipientType = "company"
		default:
			c.RecipientType = "unknown"
		}
	}
	if c.RecipientScope == "" {
		c.RecipientScope = "unknown"
		c.RecipientNeedsReview = true
	}
	profiles = append(append([]config.RecipientProfile{}, p.cfg.RecipientProfiles...), profiles...)
	if c.RecipientScope != "unknown" && !classify.FolderFitsRecipient(folder, c, profiles) {
		return "", errors.New("this folder belongs to a different recipient or capacity; check the recipient or choose another folder")
	}
	destination, err := p.archiveDestination(folder, filename)
	if err != nil {
		return "", err
	}
	p.pagesMu.Lock()
	defer p.pagesMu.Unlock()
	selectedPath, _, selectionErr := p.selectedPDF(ctx, job)
	if selectionErr != nil {
		return "", selectionErr
	}
	if selectedPath != job.CurrentPath {
		defer os.Remove(selectedPath)
	}
	archiveJob := job
	archiveJob.CurrentPath = selectedPath
	archive, err := p.prepareReviewArchive(ctx, archiveJob, destination, archiveMode == "replace")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := archive.rollback(); err != nil {
			slog.Error("could not restore archive after failed approval", "job", jobID, "error", err)
		}
	}()
	finalPath := archive.path
	c.SuggestedFolder = strings.Trim(folder, "/")
	c.SuggestedFilename = filepath.Base(finalPath)
	physicalAction = "review"
	c.PhysicalOriginalAction = physicalAction
	classificationJSON, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	p.blocksMu.Lock()
	err = p.store.SaveReviewedClassification(ctx, sqlc.SetClassifiedParams{
		ClassificationJson: string(classificationJSON), Confidence: job.Confidence, Summary: job.Summary, PhysicalOriginalAction: physicalAction, Status: job.Status, UpdatedAt: db.Now(), ID: jobID,
	}, c.Metadata)
	p.blocksMu.Unlock()
	if err != nil {
		return "", err
	}

	// The correction is already saved. Notify even if archiving fails, so other
	// dashboards display the state that actually persisted.
	defer p.notifyDashboard()
	if err := p.store.Queries.SetManualArchived(ctx, sqlc.SetManualArchivedParams{
		CurrentPath:            finalPath,
		FinalPath:              finalPath,
		Status:                 StatusArchived,
		PhysicalOriginalAction: physicalAction,
		ManualOverride:         db.BoolInt(true),
		UpdatedAt:              db.Now(),
		ID:                     jobID,
	}); err != nil {
		return "", err
	}
	archive.committed = true
	// The document is archived: later problems must not look like a failed
	// approval, and a closed browser tab must not skip the remaining steps.
	if err := archive.cleanup(job.CurrentPath); err != nil {
		slog.Warn("document archived, but could not remove previous copies", "job", jobID, "error", err)
	}
	if err := p.store.LearnApproval(context.WithoutCancel(ctx), db.Approval{
		RecipientProfileID: profileID,
		RecipientName:      recipientName,
		RecipientAddresses: recipientAddresses,
		DetectedRecipient:  c.DetectedRecipient,
		JobID:              jobID,
		Sender:             c.Sender,
		Recipient:          c.Recipient,
		RecipientScope:     c.RecipientScope,
		Folder:             c.SuggestedFolder,
		Filename:           c.SuggestedFilename,
		Weight:             1,
	}); err != nil {
		slog.Warn("document archived, but could not learn from the approval", "job", jobID, "error", err)
	}
	p.wakeSimilarity()
	return finalPath, nil
}

func (p *Processor) RejectJob(ctx context.Context, jobID string) error {
	p.processingMu.Lock()
	defer p.processingMu.Unlock()
	job, err := p.store.Queries.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	if job.Status != StatusNeedsReview && job.Status != StatusFailed && job.Status != StatusRejected {
		return fmt.Errorf("only review jobs can be rejected, got status %q", job.Status)
	}

	if p.inboxFileReplaced(job) {
		job.CurrentPath = "" // A newer scan took over the filename.
	}
	files := []jobArtifact{
		{path: job.CurrentPath, roots: p.jobRuntimeRoots()},
		{path: job.RawPath, roots: []string{p.cfg.Paths.Raw}},
		{path: job.TextPath, roots: []string{p.cfg.Paths.Processing}},
	}
	if job.RawPath != "" {
		files = append(files, jobArtifact{
			path:  filepath.Join(p.cfg.Paths.Processing, filepath.Base(job.RawPath)),
			roots: []string{p.cfg.Paths.Processing},
		})
	}
	// Reprocessing and interruptions can leave more copies than the record names.
	copies, err := p.namedCopies(ctx, job, p.cfg.Paths.Raw, p.cfg.Paths.Processing, p.cfg.Paths.Review, p.cfg.Paths.Duplicates)
	if err != nil {
		return err
	}
	for _, artifact := range copies {
		if !sameFile(artifact.path, job.FinalPath) {
			files = append(files, artifact)
		}
	}
	files = append(files, jobArtifact{
		path:      filepath.Join(p.cfg.Paths.Processing, job.ID),
		roots:     []string{p.cfg.Paths.Processing},
		recursive: true,
	})
	validatedPaths := make([]string, len(files))
	for index, artifact := range files {
		validatedPath, err := validateJobArtifact(artifact)
		if err != nil {
			return err
		}
		validatedPaths[index] = validatedPath
	}
	for index, artifact := range files {
		remove := p.removeStoredCopy
		if artifact.recursive {
			remove = os.RemoveAll
		}
		if err := remove(validatedPaths[index]); err != nil {
			return err
		}
	}
	p.removeEmptyUploadDir(job.CurrentPath)
	if err := p.removeJobInputs(ctx, jobID); err != nil {
		return err
	}
	if err := p.store.DeleteJob(ctx, jobID); err != nil {
		return err
	}
	p.notifyDashboard()
	return nil
}

// inboxFileReplaced reports whether the inbox file that job failed to ingest has
// since changed, so that it no longer belongs to job.
func (p *Processor) inboxFileReplaced(job sqlc.Job) bool {
	if _, err := validateJobArtifact(jobArtifact{path: job.CurrentPath, roots: []string{p.cfg.Paths.Inbox}}); err != nil || job.CurrentPath == "" {
		return false
	}
	info, err := os.Stat(job.CurrentPath)
	return err == nil && scanTimestamp(info) != job.ScanTimestamp
}

type jobArtifact struct {
	path      string
	roots     []string
	recursive bool
}

func (p *Processor) jobRuntimeRoots() []string {
	return []string{
		p.cfg.Paths.Inbox,
		p.cfg.Paths.Raw,
		p.cfg.Paths.Processing,
		p.cfg.Paths.Review,
		p.cfg.Paths.Rejected,
		p.cfg.Paths.Duplicates,
	}
}

func validateJobArtifact(artifact jobArtifact) (string, error) {
	if artifact.path == "" {
		return "", nil
	}
	absPath, err := filepath.Abs(artifact.path)
	if err != nil {
		return "", err
	}
	allowed := false
	for _, root := range artifact.roots {
		if root == "" {
			continue
		}
		absRoot, rootErr := filepath.Abs(root)
		if rootErr != nil {
			return "", rootErr
		}
		rel, relErr := filepath.Rel(absRoot, absPath)
		if relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("refusing to delete job artifact outside runtime folders: %s", artifact.path)
	}
	return absPath, nil
}

func removeJobArtifact(path string, recursive bool) error {
	if path == "" {
		return nil
	}
	if recursive {
		return os.RemoveAll(path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (p *Processor) failJob(ctx context.Context, jobID string, cause error) error {
	_ = p.store.Queries.AddEvent(ctx, sqlc.AddEventParams{
		JobID: jobID, CreatedAt: db.Now(), Level: "error", Message: cause.Error(),
	})
	if err := p.store.Queries.SetFailed(ctx, sqlc.SetFailedParams{
		Status:                 StatusFailed,
		Error:                  cause.Error(),
		PhysicalOriginalAction: "review",
		UpdatedAt:              db.Now(),
		ID:                     jobID,
	}); err != nil {
		return err
	}
	p.notifyDashboard()
	return nil
}

func (p *Processor) candidateFiles() ([]string, error) {
	entries, err := os.ReadDir(p.cfg.Paths.Inbox)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(p.cfg.Paths.Inbox, entry.Name())
		if supportedInputs[strings.ToLower(filepath.Ext(path))] {
			files = append(files, path)
		}
	}
	sort.Strings(files)
	return files, nil
}

func (p *Processor) folders(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, folder := range p.cfg.Policy.KnownFolders {
		folder = strings.Trim(folder, "/")
		if folder != "" && !seen[folder] {
			seen[folder] = true
			out = append(out, folder)
		}
	}
	root := p.cfg.Paths.ArchiveRoot
	if info, statErr := os.Stat(root); statErr == nil && info.IsDir() {
		walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return skipUnreadable(entry) // syncFolderInventory logs these.
			}
			if !entry.IsDir() || path == root {
				return nil
			}
			if strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			if depth(rel) > 5 {
				return filepath.SkipDir
			}
			folder := filepath.ToSlash(rel)
			if !seen[folder] {
				seen[folder] = true
				out = append(out, folder)
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}
	sort.Strings(out)
	return out, nil
}

func candidateFolders(text string, folders []string, limit int) []string {
	if limit <= 0 || len(folders) <= limit {
		return append([]string(nil), folders...)
	}
	haystack := classify.Slug(text)
	type scoredFolder struct {
		path  string
		score int
		depth int
	}
	scored := make([]scoredFolder, 0, len(folders))
	for _, folder := range folders {
		score := 0
		folderSlug := classify.Slug(folder)
		for _, token := range strings.Split(folderSlug, "-") {
			if len(token) >= 4 && strings.Contains(haystack, token) {
				score += len(token)
			}
		}
		if folderSlug != "" && strings.Contains(haystack, folderSlug) {
			score += 30
		}

		scored = append(scored, scoredFolder{path: folder, score: score, depth: depth(folder)})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if scored[i].depth != scored[j].depth {
			return scored[i].depth < scored[j].depth
		}
		return scored[i].path < scored[j].path
	})
	selected := make([]string, 0, limit)
	for _, candidate := range scored[:limit] {
		selected = append(selected, candidate.path)
	}
	sort.Strings(selected)
	return selected
}

func containsAnyString(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func (p *Processor) syncFolderInventory(ctx context.Context) error {
	now := db.Now()
	if err := p.store.Queries.DeleteUnapprovedConfigFolders(ctx); err != nil {
		return err
	}
	for _, folder := range p.cfg.Policy.KnownFolders {
		if err := p.store.Queries.UpsertFolder(ctx, sqlc.UpsertFolderParams{
			Path: strings.Trim(folder, "/"), Source: "config", FirstSeen: now, LastSeen: now,
		}); err != nil {
			return err
		}
	}
	root := p.cfg.Paths.ArchiveRoot
	if _, err := os.Stat(root); err != nil {
		return nil
	}
	rootReadable := true
	var unreadable []string
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			slog.Warn("skipping unreadable archive folder", "path", path, "error", err)
			if path == root {
				rootReadable = false
			} else if rel, relErr := filepath.Rel(root, path); relErr == nil && !errors.Is(err, os.ErrNotExist) {
				unreadable = append(unreadable, filepath.ToSlash(rel))
			}
			return skipUnreadable(d)
		}
		if !d.IsDir() || path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if strings.HasPrefix(filepath.Base(path), ".") {
			return filepath.SkipDir
		}
		if depth(rel) > 5 {
			return filepath.SkipDir
		}
		return p.store.Queries.UpsertFolder(ctx, sqlc.UpsertFolderParams{
			Path: filepath.ToSlash(rel), Source: "archive", FirstSeen: now, LastSeen: now,
		})
	}); err != nil {
		return err
	}
	if !rootReadable {
		return nil
	}
	// Folders that could not be checked are not stale.
	for _, folder := range unreadable {
		if _, err := p.store.Conn().ExecContext(ctx, `UPDATE folders SET last_seen=? WHERE substr(path, 1, length(?)) = ?`, now, folder+"/", folder+"/"); err != nil {
			return err
		}
	}
	return p.store.Queries.DeleteStaleArchiveFolders(ctx, now)
}

// skipUnreadable continues a folder walk after an error. entry is nil if the
// root itself is missing.
func skipUnreadable(entry os.DirEntry) error {
	if entry == nil || entry.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

// archiveDestination returns the wanted archive path and creates its folder.
func (p *Processor) archiveDestination(folder, filename string) (string, error) {
	path, err := p.archiveFile(folder, filename)
	if err != nil {
		return "", err
	}
	return path, os.MkdirAll(filepath.Dir(path), 0o755)
}

func (p *Processor) archiveFile(folder, filename string) (string, error) {
	root := p.cfg.Paths.ArchiveRoot
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("archive root is unavailable: %s", root)
	}
	folder = strings.TrimSpace(folder)
	if filepath.IsAbs(folder) {
		return "", errors.New("folder must be relative to the archive root")
	}
	if folder == "" {
		return "", errors.New("folder is required")
	}
	destination := filepath.Clean(filepath.Join(root, filepath.FromSlash(folder)))
	rel, err := filepath.Rel(root, destination)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("folder must be a relative path inside the archive root")
	}
	if filename == "" {
		filename = "scan.pdf"
	}
	return filepath.Join(destination, safePDFName(filename)), nil
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func moveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyFile(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

// uniquePath adds a number to a name that is already taken. It never returns the
// path of an existing file.
func uniquePath(path string) string {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 2; i < 10000; i++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return stem + "-" + randomID() + ext
}

func safePDFName(name string) string {
	stem := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	stem = safeFilenameStem(stem)
	if stem == "" {
		stem = "scan"
	}
	return stem + ".pdf"
}

func safeInputName(name string) string {
	return strings.TrimSuffix(safePDFName(name), ".pdf") + strings.ToLower(filepath.Ext(name))
}

func safeFilenameStem(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var out strings.Builder
	lastDash := false
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			out.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			out.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(out.String(), "-")
}

func randomID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(bytes[:])
}

func depth(path string) int {
	if path == "." || path == "" {
		return 0
	}
	return len(strings.Split(filepath.ToSlash(path), "/"))
}
