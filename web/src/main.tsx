import { PDFPreview } from "./PageSelection";
import {
  Archive,
  Check,
  ChevronRight,
  CircleAlert,
  Clock3,
  FileSearch,
  FileCheck2,
  Files,
  FolderArchive,
  Inbox,
  LoaderCircle,
  RotateCcw,
  ScanLine,
  Settings2,
  Trash2,
  Upload,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { api } from "./api";
import { createDashboardLoader, startDashboardRefresh } from "./refresh";
import {
  deletePrompt,
  folderOptions,
  recipientScopes,
  savedRecipientChoice,
  splitAddresses,
} from "./review";
import { FolderPicker, FolderSuggestions } from "./FolderPicker";
import { TextPreview } from "./TextPreview";
import {
  identityText,
  localDate,
  parseAddress,
  primaryAddress,
} from "./document-metadata";
import type { DocumentMetadata } from "./ocr-clusters";
import type { BlockDocument } from "./ocr-clusters";
import { SetupGuide } from "./SetupGuide";
import { SimilarDocuments } from "./SimilarDocuments";
import { Settings } from "./Settings";
import type {
  Dashboard,
  Destination,
  Job,
  JobProgress,
  OCRPage,
  ProgressEvent,
  RecipientProfile,
  UploadProgress,
} from "./types";
import {
  formatFileSize,
  isProcessingStatus,
  supportedDocuments,
} from "./upload";
import {
  mergeUploadProgress,
  reconcileUpload,
  jobTask,
  type UploadTask,
} from "./upload-progress";
import { parseRoute, routePath, type Route, type View } from "./route";
import "./styles.css";

type PreviewMode = "pdf" | "overlay" | "text";
const emptyDashboard: Dashboard = {
  database_backup: { directory: "", latest: "", count: 0, available: false },
  settings: {
    inbox: "",
    archive_root: "",
    archive_exists: false,
    archive_error: "",
    setup_required: true,
    setup_step: "documents",
    scanner_share_checked: false,
    scanner_share_ready: false,
    model: "",
    model_provider: "ollama",
    model_enabled: true,
  },
  stats: { review: 0, archived: 0, failed: 0, total: 0 },
  folders: [],
  review_jobs: [],
  recent_jobs: [],
  all_jobs: [],
};

function App() {
  const [dashboard, setDashboard] = useState(emptyDashboard);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [route, setRoute] = useState(() =>
    parseRoute(window.location.pathname),
  );
  // Switching views returns to the document that was last open there.
  const lastOpened = useRef({ processing: "", document: "" });
  const [liveProgress, setLiveProgress] = useState<
    Record<string, ProgressEvent[]>
  >({});
  const [uploads, setUploads] = useState<UploadTask[]>([]);
  const loader = useMemo(
    () =>
      createDashboardLoader(
        api.dashboard,
        (next) => {
          setError("");
          setDashboard(next);
          setUploads((current) =>
            current.map((item) => reconcileUpload(item, next.all_jobs)),
          );
          setLoading(false);
        },
        (reason) => {
          setError(errorMessage(reason));
          setLoading(false);
        },
      ),
    [],
  );
  const load = loader.load;
  const setupRequired = dashboard.settings.setup_required;
  const view: View = !loading && setupRequired ? "settings" : route.view;

  const navigate = useCallback((next: Route, replace = false) => {
    const path = routePath(next);
    if (path !== window.location.pathname) {
      if (replace) window.history.replaceState(null, "", path);
      else window.history.pushState(null, "", path);
    }
    setRoute(next);
  }, []);

  useEffect(() => {
    const onPopState = () => setRoute(parseRoute(window.location.pathname));
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, []);

  useEffect(() => {
    if (route.view === "processing") lastOpened.current.processing = route.id;
    if (route.view === "review" || route.view === "documents")
      lastOpened.current.document = route.id;
  }, [route]);

  const openView = (next: View) =>
    navigate({
      view: next,
      id:
        next === "processing"
          ? lastOpened.current.processing
          : next === "review" || next === "documents"
            ? lastOpened.current.document
            : "",
    });

  const onUploads = useCallback((snapshots: UploadProgress[]) => {
    setLiveProgress((current) => ({
      ...current,
      ...Object.fromEntries(
        snapshots.map((snapshot) => [snapshot.run_id, snapshot.events]),
      ),
    }));
    setUploads((current) =>
      current.map((item) => mergeUploadProgress(item, snapshots)),
    );
  }, []);

  useEffect(() => {
    void load();
    const stop = startDashboardRefresh(() => void load(), onUploads);
    return () => {
      stop();
      loader.dispose();
    };
  }, [load, loader, onUploads]);

  const processingJobs = useMemo(
    () => dashboard.all_jobs.filter((job) => isProcessingStatus(job.status)),
    [dashboard.all_jobs],
  );
  const activeUploadCount = uploads.filter(
    (item) => item.state === "uploading" || item.state === "processing",
  ).length;
  const representedJobs = new Set(
    uploads.map((item) => item.jobID).filter(Boolean),
  );
  const processingCount =
    activeUploadCount +
    processingJobs.filter((job) => !representedJobs.has(job.id)).length;

  const updateUpload = useCallback(
    (id: string, update: (item: UploadTask) => UploadTask) => {
      setUploads((current) =>
        current.map((item) => (item.id === id ? update(item) : item)),
      );
    },
    [],
  );

  const startUpload = useCallback(
    async (file: File, id: string) => {
      const initialEvent: ProgressEvent = {
        at: new Date().toISOString(),
        level: "info",
        phase: "upload",
        step: "sending",
        message: "Uploading document.",
        percent: 3,
      };
      setUploads((current) => [
        {
          id,
          jobID: "",
          runID: "",
          filename: file.name,
          size: file.size,
          createdAt: initialEvent.at,
          state: "uploading",
          events: [initialEvent],
          serverEventCount: 0,
          error: "",
        },
        ...current,
      ]);

      try {
        const { run_id, job_id } = await api.upload(file, id);
        updateUpload(id, (item) => ({
          ...item,
          runID: run_id,
          jobID: job_id,
          state: item.state === "uploading" ? "processing" : item.state,
        }));
        void load();
      } catch (reason) {
        updateUpload(id, (item) => ({
          ...item,
          state: "failed",
          error: errorMessage(reason),
        }));
      }
    },
    [load, updateUpload],
  );

  const reprocessJob = async (job: Job) => {
    const { run_id, job_id } = await api.retry(job.id);
    // Finish any dashboard fetch started before the restart before introducing
    // the new attempt, so an older snapshot cannot mark it complete.
    await load();
    setUploads((current) => [
      {
        id: run_id,
        jobID: job_id,
        runID: run_id,
        filename: job.source_filename,
        size: 0,
        createdAt: new Date().toISOString(),
        state: "processing",
        events: [
          {
            at: new Date().toISOString(),
            level: "info",
            phase: "prepare",
            step: "queued",
            message: "Reprocessing queued; results will return to Review.",
            percent: 6,
          },
        ],
        serverEventCount: 0,
        error: "",
      },
      ...current.filter((item) => item.jobID !== job.id),
    ]);
    navigate({ view: "processing", id: job_id });
    await load();
  };

  const enqueueFiles = useCallback(
    (files: File[]) => {
      let id = "";
      for (const file of files) {
        id =
          globalThis.crypto?.randomUUID?.() ??
          `upload-${Date.now()}-${Math.random()}`;
        void startUpload(file, id);
      }
      navigate({ view: "processing", id });
    },
    [navigate, startUpload],
  );

  const selected = useMemo(() => {
    const job = dashboard.all_jobs.find((item) => item.id === route.id);
    if (route.view === "review")
      return job?.status === "needs_review" || job?.status === "failed"
        ? job
        : (dashboard.review_jobs[0] ?? null);
    return job ?? dashboard.review_jobs[0] ?? dashboard.recent_jobs[0] ?? null;
  }, [dashboard, route]);

  // Keep the address on the document that is actually shown, so that a reload
  // opens the same one.
  useEffect(() => {
    if (loading || setupRequired) return;
    if (route.view === "processing") {
      // An upload has only a temporary ID until the server has stored it.
      const jobID = uploads.find((item) => item.id === route.id)?.jobID;
      if (jobID && jobID !== route.id)
        navigate({ view: "processing", id: jobID }, true);
    } else if (route.view === "review" || route.view === "documents") {
      const id = selected?.id ?? "";
      if (id !== route.id) navigate({ view: route.view, id }, true);
    }
  }, [loading, navigate, route, selected, setupRequired, uploads]);

  const openJob = (job: Job) =>
    navigate({
      view:
        job.status === "needs_review" || job.status === "failed"
          ? "review"
          : "documents",
      id: job.id,
    });

  return (
    <div
      className={`app-shell${dashboard.settings.setup_required ? " onboarding-shell" : view === "overview" ? " overview-shell" : " workspace-shell"}`}
    >
      <header className="masthead">
        <div className="masthead-inner">
          <div className="brand-row">
            <div className="brand">
              <div className="brand-mark">P</div>
              <div>
                <strong>
                  Paperless
                  {dashboard.build && (
                    <small className="build-version" title="Running version">
                      {dashboard.build.version}
                    </small>
                  )}
                </strong>
                <span>Document archive</span>
              </div>
            </div>
            <nav className="nav-tabs" aria-label="Main navigation">
              {!dashboard.settings.setup_required && (
                <>
                  <NavButton
                    active={view === "overview"}
                    icon={<ScanLine />}
                    label="Overview"
                    onClick={() => openView("overview")}
                  />
                  <NavButton
                    active={view === "processing"}
                    icon={
                      <LoaderCircle className={processingCount ? "spin" : ""} />
                    }
                    label="Processing"
                    count={processingCount}
                    onClick={() => openView("processing")}
                  />
                  <NavButton
                    active={view === "review"}
                    icon={<FileSearch />}
                    label="Review"
                    count={dashboard.stats.review}
                    onClick={() => openView("review")}
                  />
                  <NavButton
                    active={view === "documents"}
                    icon={<Files />}
                    label="Documents"
                    onClick={() => openView("documents")}
                  />
                </>
              )}
              <NavButton
                active={view === "settings"}
                icon={<Settings2 />}
                label={dashboard.settings.setup_required ? "Setup" : "Settings"}
                onClick={() => openView("settings")}
              />
            </nav>
          </div>

          {!dashboard.settings.setup_required && view === "overview" && (
            <div className="header-grid">
              <div className="welcome-block">
                <span className="eyebrow">Local document flow</span>
                <h1>
                  {dashboard.stats.review
                    ? `${dashboard.stats.review} document${dashboard.stats.review === 1 ? "" : "s"} waiting`
                    : "Your archive is up to date"}
                </h1>
                <div className="path-line">
                  <Inbox />{" "}
                  <span>{dashboard.settings.inbox || "Loading inbox..."}</span>
                </div>
              </div>
              <UploadPanel onFiles={enqueueFiles} />
            </div>
          )}
        </div>
      </header>

      <main className="main">
        {error && (
          <div className="error-banner">
            <CircleAlert /> <span>{error}</span>
            <button
              type="button"
              className="icon-button"
              onClick={() => setError("")}
              title="Dismiss"
            >
              <X />
            </button>
          </div>
        )}
        {loading ? <LoadingState /> : null}
        {!loading && dashboard.settings.setup_required && (
          <SetupGuide
            dashboard={dashboard}
            onRefresh={load}
            onComplete={() => openView("overview")}
          />
        )}
        {!loading &&
          !dashboard.settings.setup_required &&
          view === "overview" && (
            <Overview
              dashboard={dashboard}
              onOpenJob={openJob}
              onOpenReview={() => openView("review")}
            />
          )}
        {!loading &&
          !dashboard.settings.setup_required &&
          view === "processing" && (
            <ProcessingWorkspace
              uploads={uploads}
              jobs={processingJobs}
              allJobs={dashboard.all_jobs}
              progress={dashboard.progress ?? {}}
              liveProgress={liveProgress}
              selectedID={route.id}
              onSelect={(id) => navigate({ view: "processing", id })}
              onOpenJob={openJob}
              onReprocess={reprocessJob}
            />
          )}
        {!loading &&
          !dashboard.settings.setup_required &&
          view === "review" && (
            <ReviewWorkspace
              jobs={dashboard.review_jobs}
              folders={dashboard.folders}
              profiles={dashboard.recipient_profiles || []}
              archiveRoot={dashboard.settings.archive_root}
              selected={selected}
              onSelect={(id) => navigate({ view: "review", id })}
              onChanged={load}
              onReprocess={reprocessJob}
            />
          )}
        {!loading &&
          !dashboard.settings.setup_required &&
          view === "documents" && (
            <Documents
              jobs={dashboard.all_jobs}
              archiveRoot={dashboard.settings.archive_root}
              selected={selected}
              onSelect={(id) => navigate({ view: "documents", id })}
              onReprocess={reprocessJob}
            />
          )}
        {!loading &&
          !dashboard.settings.setup_required &&
          view === "settings" && (
            <Settings dashboard={dashboard} onRefresh={load} />
          )}
      </main>
      {!loading &&
        !dashboard.settings.setup_required &&
        view === "overview" && (
          <ArchiveStrip
            dashboard={dashboard}
            onOpenSettings={() => openView("settings")}
          />
        )}
    </div>
  );
}

function NavButton({
  active,
  icon,
  label,
  count,
  onClick,
}: {
  active: boolean;
  icon: React.ReactNode;
  label: string;
  count?: number;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      aria-label={count ? `${label} ${count}` : label}
      aria-current={active ? "page" : undefined}
      className={active ? "nav-button active" : "nav-button"}
      onClick={onClick}
    >
      {icon}
      <span>{label}</span>
      {count ? <b>{count}</b> : null}
    </button>
  );
}

function UploadPanel({ onFiles }: { onFiles: (files: File[]) => void }) {
  const inputRef = useRef<HTMLInputElement>(null);
  const [failed, setFailed] = useState("");
  const [dragDepth, setDragDepth] = useState(0);
  const dragging = dragDepth > 0;

  const queueFiles = (candidates: ArrayLike<File>) => {
    const supported = supportedDocuments(candidates);
    if (!supported.length) {
      setFailed("Choose a PDF, PNG, or JPEG document.");
      return;
    }
    setFailed("");
    onFiles(supported);
  };

  const openFilePicker = () => inputRef.current?.click();

  const handleDragEnter = (event: React.DragEvent<HTMLButtonElement>) => {
    event.preventDefault();
    if (!Array.from(event.dataTransfer.types).includes("Files")) return;
    setDragDepth((depth) => depth + 1);
  };

  const handleDragOver = (event: React.DragEvent<HTMLButtonElement>) => {
    event.preventDefault();
    event.dataTransfer.dropEffect = "copy";
  };

  const handleDragLeave = (event: React.DragEvent<HTMLButtonElement>) => {
    event.preventDefault();
    setDragDepth((depth) => Math.max(0, depth - 1));
  };

  const handleDrop = (event: React.DragEvent<HTMLButtonElement>) => {
    event.preventDefault();
    setDragDepth(0);
    queueFiles(event.dataTransfer.files);
  };

  return (
    <section aria-label="Upload documents">
      <input
        ref={inputRef}
        hidden
        type="file"
        multiple
        accept="application/pdf,image/png,image/jpeg"
        onChange={(event) => {
          if (event.target.files) queueFiles(event.target.files);
          event.currentTarget.value = "";
        }}
      />
      <button
        type="button"
        className={`drop-zone${dragging ? " is-dragging" : ""}`}
        aria-label="Drop documents here or choose files"
        onClick={openFilePicker}
        onDragEnter={handleDragEnter}
        onDragOver={handleDragOver}
        onDragLeave={handleDragLeave}
        onDrop={handleDrop}
      >
        <span className="drop-zone-icon" aria-hidden="true">
          <Upload />
        </span>
        <span className="drop-zone-copy">
          <strong>
            {dragging ? "Drop to process" : "Drop documents here"}
          </strong>
          <span>PDF, PNG or JPEG (processing starts immediately)</span>
        </span>
        {failed && (
          <span className="upload-state error-text" role="alert">
            {failed}
          </span>
        )}
      </button>
    </section>
  );
}

function ProcessingWorkspace({
  uploads,
  jobs,
  allJobs,
  progress,
  liveProgress,
  selectedID,
  onSelect,
  onOpenJob,
  onReprocess,
}: {
  uploads: UploadTask[];
  jobs: Job[];
  allJobs: Job[];
  progress: Record<string, JobProgress>;
  liveProgress: Record<string, ProgressEvent[]>;
  selectedID: string;
  onSelect: (id: string) => void;
  onOpenJob: (job: Job) => void;
  onReprocess: (job: Job) => Promise<void>;
}) {
  const represented = new Set(
    uploads.map((item) => item.jobID).filter(Boolean),
  );
  // Keep showing the open document after it finishes, also across reloads.
  const opened = allJobs.find(
    (job) => job.id === selectedID && !isProcessingStatus(job.status),
  );
  const entries: { id: string; task: UploadTask; job?: Job }[] = [
    ...uploads.map((task) => ({
      id: task.jobID || task.id,
      task,
      job: allJobs.find((job) => job.id === task.jobID),
    })),
    ...(opened ? [...jobs, opened] : jobs)
      .filter((job) => !represented.has(job.id))
      .map((job) => {
        const saved = progress[job.id];
        const live = saved && liveProgress[saved.run_id];
        return { id: job.id, task: jobTask(job, saved, live), job };
      }),
  ];
  const selected =
    entries.find(
      (entry) => entry.id === selectedID || entry.task.id === selectedID,
    ) ?? entries[0];
  const active = entries.filter(
    ({ task }) => task.state === "uploading" || task.state === "processing",
  ).length;

  return (
    <section className="workspace-grid">
      <aside className="queue-column">
        <div className="queue-head">
          <SectionHead title="Processing queue" meta={`${active} active`} />
        </div>
        {entries.length ? (
          <div className="job-list">
            {entries.map((entry) => {
              const state = entry.task.state;
              const percent = processingEntryPercent(entry.task, entry.job);
              return (
                <button
                  type="button"
                  key={entry.id}
                  className={`job-row queue-row${selected?.id === entry.id ? " selected" : ""}`}
                  onClick={() => onSelect(entry.id)}
                >
                  <div className={`doc-icon queue-icon ${state}`}>
                    {state === "failed" ? (
                      <CircleAlert />
                    ) : state === "complete" ? (
                      <Check />
                    ) : (
                      <LoaderCircle className="spin" />
                    )}
                  </div>
                  <div className="job-copy">
                    <strong>{entry.task.filename}</strong>
                    <span>{processingEntryLabel(entry.task, entry.job)}</span>
                    <div className="queue-row-progress" aria-hidden="true">
                      <span style={{ width: `${percent}%` }} />
                    </div>
                  </div>
                  <div className="job-side">
                    <b>{percent}%</b>
                    <ChevronRight />
                  </div>
                </button>
              );
            })}
          </div>
        ) : (
          <EmptyState icon={<FileCheck2 />} title="Nothing is processing" />
        )}
      </aside>
      <div className="detail-column">
        {selected ? (
          <ProcessingDetail
            key={selected.id}
            task={selected.task}
            job={selected.job}
            onOpenJob={onOpenJob}
            onReprocess={onReprocess}
          />
        ) : (
          <EmptyState icon={<LoaderCircle />} title="Select a document" />
        )}
      </div>
    </section>
  );
}

function ProcessingDetail({
  task,
  job,
  onOpenJob,
  onReprocess,
}: {
  task: UploadTask;
  job?: Job;
  onOpenJob: (job: Job) => void;
  onReprocess: (job: Job) => Promise<void>;
}) {
  const state = task.state;
  const percent = processingEntryPercent(task, job);
  const latest = task.events.at(-1);
  const canOpen = job && !isProcessingStatus(job.status);
  return (
    <article className="processing-detail">
      <header className="processing-detail-head">
        <div className={`round-icon queue-icon ${state}`}>
          {state === "failed" ? (
            <CircleAlert />
          ) : state === "complete" ? (
            <Check />
          ) : (
            <LoaderCircle className="spin" />
          )}
        </div>
        <div>
          <span className="eyebrow">{processingEntryLabel(task, job)}</span>
          <h2>{task.filename}</h2>
          <p>{latest?.message || processingStatusMessage(job?.status)}</p>
        </div>
        <strong className="queue-percent">{percent}%</strong>
      </header>
      <div className="detail-progress">
        <span style={{ width: `${percent}%` }} />
      </div>
      {(task.error || job?.error) && (
        <div className="inline-error">
          <CircleAlert /> {task.error || job?.error}
        </div>
      )}
      <div className="fact-row queue-facts">
        <Fact label="Status" value={processingEntryLabel(task, job)} />
        <Fact
          label="Size"
          value={task.size ? formatFileSize(task.size) : "—"}
        />
        <Fact label="Queued" value={formatDate(task.createdAt)} />
        <Fact
          label="Current stage"
          value={displayName(latest?.phase || job?.status || "upload")}
        />
      </div>
      <section className="processing-events">
        <div className="route-head">
          <div>
            <span className="eyebrow">Activity</span>
            <h3>Processing status</h3>
          </div>
          <Clock3 />
        </div>
        {task.events.length ? (
          <div className="queue-timeline">
            {task.events.map((event, index) => (
              <div
                key={`${event.at}-${index}`}
                className={event.done ? "done" : ""}
              >
                <span>{event.percent}%</span>
                <div>
                  <strong>{displayName(event.phase)}</strong>
                  <p>{event.message}</p>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <p className="processing-note">
            {task.state === "processing"
              ? "Steps appear here as soon as processing starts."
              : "No step history is available for this document."}
          </p>
        )}
        {job && (
          <ReprocessButton key={job.id} job={job} onReprocess={onReprocess} />
        )}
        {canOpen && (
          <button
            type="button"
            className="primary-button"
            onClick={() => onOpenJob(job)}
          >
            <FileSearch /> Open document
          </button>
        )}
      </section>
    </article>
  );
}

function ReprocessButton({
  job,
  onReprocess,
  disabled = false,
}: {
  job: Job;
  onReprocess: (job: Job) => Promise<void>;
  disabled?: boolean;
}) {
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  if (job.status === "rejected") return null;
  return (
    <div className="reprocess-action">
      <button
        type="button"
        className="icon-text-button"
        disabled={disabled || pending}
        onClick={async () => {
          setPending(true);
          setError("");
          try {
            await onReprocess(job);
          } catch (reason) {
            setError(errorMessage(reason));
          } finally {
            setPending(false);
          }
        }}
      >
        {pending ? <LoaderCircle className="spin" /> : <RotateCcw />}
        {pending ? "Restarting…" : "Reprocess document"}
      </button>
      <p>
        Run OCR and classification again, then review the results.
        {job.final_path
          ? " The saved file stays in place until you approve. You can then replace it or keep both files."
          : ""}
      </p>
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
    </div>
  );
}

function processingEntryLabel(task: UploadTask, job?: Job): string {
  if (task.state === "uploading") return "Uploading";
  if (task.state === "failed" || job?.status === "failed") return "Failed";
  if (task.state === "complete")
    return job?.status === "needs_review" ? "Ready for review" : "Complete";
  return displayStatus(job?.status || "queued");
}

function processingEntryPercent(task: UploadTask, job?: Job): number {
  if (task.state === "complete") return 100;
  const eventPercent = task.events.at(-1)?.percent;
  if (eventPercent !== undefined) return eventPercent;
  const statusPercent: Record<string, number> = {
    received: 6,
    copying_raw: 10,
    processing: 35,
    ocr_complete: 86,
    classified: 94,
  };
  return (
    statusPercent[job?.status || ""] ??
    (job && !isProcessingStatus(job.status) ? 100 : 0)
  );
}

function processingStatusMessage(status?: string): string {
  const messages: Record<string, string> = {
    received: "Waiting for its turn in the processing queue.",
    copying_raw: "Saving the original document.",
    processing: "Reading and preparing the document.",
    ocr_complete: "Text extraction is complete.",
    classified: "Finishing document classification.",
  };
  return messages[status || ""] || "Waiting for processing updates.";
}

function Overview({
  dashboard,
  onOpenJob,
  onOpenReview,
}: {
  dashboard: Dashboard;
  onOpenJob: (job: Job) => void;
  onOpenReview: () => void;
}) {
  const recentlyArchived = dashboard.all_jobs
    .filter((job) => job.status === "archived")
    .sort((a, b) => b.updated_at.localeCompare(a.updated_at))
    .slice(0, 5);

  return (
    <>
      <section className="stats-grid">
        <Stat
          icon={<Clock3 />}
          value={dashboard.stats.review}
          label="Waiting for review"
          accent
          onClick={onOpenReview}
        />
        <Stat
          icon={<FileCheck2 />}
          value={dashboard.stats.archived}
          label="Archived"
        />
        <Stat
          icon={<Files />}
          value={dashboard.stats.total}
          label="All documents"
        />
        <Stat
          icon={<FolderArchive />}
          value={dashboard.folders.length}
          label="Known folders"
        />
      </section>
      <section className="overview-grid">
        <div>
          <SectionHead
            title="Review queue"
            meta={`${dashboard.review_jobs.length} waiting`}
          />
          <JobList
            jobs={dashboard.review_jobs.slice(0, 4)}
            empty="Nothing needs review."
            onSelect={onOpenJob}
          />
        </div>
        <div>
          <SectionHead
            title="Recently archived"
            meta={`${recentlyArchived.length} latest`}
          />
          <JobList
            jobs={recentlyArchived}
            empty="Reviewed documents will appear here once archived."
            onSelect={onOpenJob}
            compact
          />
        </div>
      </section>
    </>
  );
}

function Stat({
  icon,
  value,
  label,
  accent,
  onClick,
}: {
  icon: React.ReactNode;
  value: number;
  label: string;
  accent?: boolean;
  onClick?: () => void;
}) {
  return (
    <button
      type="button"
      className={accent ? "stat-tile accent" : "stat-tile"}
      onClick={onClick}
      disabled={!onClick}
    >
      <span>{icon}</span>
      <strong>{value}</strong>
      <small>{label}</small>
    </button>
  );
}

function ArchiveStrip({
  dashboard,
  onOpenSettings,
}: {
  dashboard: Dashboard;
  onOpenSettings: () => void;
}) {
  return (
    <footer className="archive-footer">
      <div className="archive-strip">
        <div className="round-icon dark">
          <Archive />
        </div>
        <div>
          <span>Archive location</span>
          <strong title={dashboard.settings.archive_root}>
            {dashboard.settings.archive_root}
          </strong>
        </div>
        <div
          className={
            dashboard.settings.archive_exists
              ? "archive-state ok"
              : "archive-state bad"
          }
        >
          {dashboard.settings.archive_exists ? <Check /> : <CircleAlert />}
          {dashboard.settings.archive_exists ? "Connected" : "Unavailable"}
        </div>
        <button
          type="button"
          className="archive-settings"
          onClick={onOpenSettings}
        >
          <Settings2 /> Settings
        </button>
      </div>
    </footer>
  );
}

function ReviewWorkspace({
  jobs,
  folders,
  profiles,
  archiveRoot,
  selected,
  onSelect,
  onChanged,
  onReprocess,
}: {
  jobs: Job[];
  folders: string[];
  profiles: RecipientProfile[];
  archiveRoot: string;
  selected: Job | null;
  onSelect: (id: string) => void;
  onChanged: () => Promise<void>;
  onReprocess: (job: Job) => Promise<void>;
}) {
  return (
    <section className="workspace-grid">
      <aside className="queue-column">
        <div className="queue-head">
          <SectionHead title="Review queue" meta={`${jobs.length} waiting`} />
        </div>
        <JobList
          jobs={jobs}
          empty="Nothing needs review."
          selectedID={selected?.id}
          onSelect={(job) => onSelect(job.id)}
        />
      </aside>
      <div className="detail-column">
        {selected ? (
          <JobDetail
            job={selected}
            folders={folders}
            profiles={profiles}
            archiveRoot={archiveRoot}
            onChanged={onChanged}
            onReprocess={onReprocess}
            review
          />
        ) : (
          <EmptyState icon={<FileCheck2 />} title="Review complete" />
        )}
      </div>
    </section>
  );
}

function Documents({
  jobs,
  archiveRoot,
  selected,
  onSelect,
  onReprocess,
}: {
  jobs: Job[];
  archiveRoot: string;
  selected: Job | null;
  onSelect: (id: string) => void;
  onReprocess: (job: Job) => Promise<void>;
}) {
  const [query, setQuery] = useState("");
  const visible = jobs.filter((job) =>
    `${job.source_filename} ${job.classification.subject} ${job.classification.sender_display} ${job.classification.recipient_display} ${job.summary} ${job.classification.summary} ${job.classification.sender} ${job.classification.recipient} ${job.final_path}`
      .toLowerCase()
      .includes(query.toLowerCase()),
  );
  return (
    <section className="workspace-grid">
      <aside className="queue-column">
        <div className="queue-head documents-head">
          <SectionHead title="All documents" meta={`${visible.length} shown`} />
          <label className="search-field">
            <FileSearch />
            <input
              aria-label="Search documents"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Search documents"
            />
          </label>
        </div>
        <JobList
          jobs={visible}
          empty="No matching documents."
          selectedID={selected?.id}
          onSelect={(job) => onSelect(job.id)}
          archiveRoot={archiveRoot}
          showArchiveDetails
          compact
        />
      </aside>
      <div className="detail-column">
        {selected ? (
          <JobDetail
            job={selected}
            folders={[]}
            archiveRoot={archiveRoot}
            onChanged={async () => {}}
            onReprocess={onReprocess}
          />
        ) : (
          <EmptyState icon={<Files />} title="Select a document" />
        )}
      </div>
    </section>
  );
}

function JobList({
  jobs,
  empty,
  onSelect,
  selectedID,
  compact,
  archiveRoot = "",
  showArchiveDetails = false,
}: {
  jobs: Job[];
  empty: string;
  onSelect: (job: Job) => void;
  selectedID?: string;
  compact?: boolean;
  archiveRoot?: string;
  showArchiveDetails?: boolean;
}) {
  if (!jobs.length) return <div className="empty-list">{empty}</div>;
  return (
    <div className="job-list">
      {jobs.map((job) => (
        <button
          type="button"
          key={job.id}
          className={`${compact ? "job-row compact" : "job-row"}${selectedID === job.id ? " selected" : ""}`}
          onClick={() => onSelect(job)}
        >
          <div className="doc-icon">
            <FileSearch />
          </div>
          <div className="job-copy">
            <strong>{job.classification.subject || job.source_filename}</strong>
            <span>
              {job.classification.sender_display ||
                displayName(job.classification.sender) ||
                job.source_filename}
            </span>
            {showArchiveDetails && job.status === "archived" && (
              <span title={savedFolder(job.final_path)}>
                Archived to:{" "}
                {savedFolder(job.final_path, archiveRoot) ||
                  "Location unavailable"}
              </span>
            )}
            <small>
              {formatDate(job.updated_at)} · {displayStatus(job.status)}
            </small>
          </div>
          <div className="job-side">
            <span className={`status-dot ${job.status}`} />
            {job.confidence ? <b>{Math.round(job.confidence * 100)}%</b> : null}
            <ChevronRight />
          </div>
        </button>
      ))}
    </div>
  );
}

function JobDetail({
  job,
  folders,
  profiles = [],
  archiveRoot,
  onChanged,
  review,
  onReprocess,
}: {
  job: Job;
  folders: string[];
  profiles?: RecipientProfile[];
  archiveRoot: string;
  onChanged: () => Promise<void>;
  review?: boolean;
  onReprocess: (job: Job) => Promise<void>;
}) {
  const classification = job.classification;
  const needsReview = review && job.status === "needs_review";
  const [folder, setFolder] = useState(classification.suggested_folder || "");
  const [recipient, setRecipient] = useState(
    classification.recipient_display || classification.recipient || "",
  );
  const [recipientAddresses, setRecipientAddresses] = useState(
    primaryAddress(classification.metadata?.recipient)?.lines.join("\n") ?? "",
  );
  const initialAddress = primaryAddress(classification.metadata?.recipient);
  const [street, setStreet] = useState(
    [initialAddress?.street_name, initialAddress?.house_number]
      .filter(Boolean)
      .join(" "),
  );
  const [postalCode, setPostalCode] = useState(
    initialAddress?.postal_code ?? "",
  );
  const [city, setCity] = useState(initialAddress?.city ?? "");
  const updateAddress = (
    streetValue: string,
    postalValue: string,
    cityValue: string,
  ) => {
    setStreet(streetValue);
    setPostalCode(postalValue);
    setCity(cityValue);
    setRecipientAddresses(`${streetValue}\n${postalValue} ${cityValue}`);
  };
  const [recipientScope, setRecipientScope] = useState(
    classification.recipient_scope || "unknown",
  );
  const [filename, setFilename] = useState(
    classification.suggested_filename || job.source_filename,
  );
  const [recipientChoice, setRecipientChoice] = useState(() =>
    savedRecipientChoice(classification, profiles),
  );
  const selectedRecipient = profiles.find(
    (p) => String(p.id) === recipientChoice,
  );
  const [archiveMode, setArchiveMode] = useState<"replace" | "keep_both">(
    "replace",
  );
  const metadata = useMemo(() => {
    const base = classification.metadata;
    if (!base) return undefined;
    if (selectedRecipient)
      return {
        ...base,
        recipient: {
          ...base.recipient,
          names: [selectedRecipient.name],
          addresses: selectedRecipient.addresses?.length
            ? (selectedRecipient.addresses ?? []).map(parseAddress)
            : base.recipient.addresses,
          primary_address: selectedRecipient.addresses?.length
            ? 0
            : base.recipient.primary_address,
          profile_id: selectedRecipient.id,
          source_block_ids: [],
          origin: "profile",
        },
      };
    if (recipientChoice === "new")
      return {
        ...base,
        recipient: {
          ...base.recipient,
          names: recipient ? [recipient] : [],
          addresses: recipientAddresses.trim()
            ? [
                {
                  ...parseAddress(recipientAddresses),
                  street_name: parseAddress(street).street_name || street,
                  postal_code: postalCode,
                  city,
                },
              ]
            : [],
          primary_address: 0,
          origin: "review",
          source_block_ids: [],
        },
      };
    return base;
  }, [
    classification.metadata,
    selectedRecipient,
    recipientChoice,
    recipient,
    recipientAddresses,
    street,
    postalCode,
    city,
  ]);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    const suggestedFolder = classification.suggested_folder || "";
    setFolder(suggestedFolder);
    setRecipient(
      classification.recipient_display || classification.recipient || "",
    );
    setRecipientAddresses(
      primaryAddress(classification.metadata?.recipient)?.lines.join("\n") ??
        "",
    );
    const address = primaryAddress(classification.metadata?.recipient);
    setStreet(
      [address?.street_name, address?.house_number].filter(Boolean).join(" "),
    );
    setPostalCode(address?.postal_code ?? "");
    setCity(address?.city ?? "");
    setRecipientScope(classification.recipient_scope || "unknown");
    setFilename(classification.suggested_filename || job.source_filename);
    setRecipientChoice(savedRecipientChoice(classification, profiles));
    setArchiveMode("replace");
    setError("");
    // Keep edits intact while other documents trigger dashboard refreshes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job.id]);

  // Show the name the file will really get before it is saved.
  const [destination, setDestination] = useState<Destination | null>(null);
  const hasArchive = Boolean(job.final_path);
  useEffect(() => {
    setDestination(null);
    if (!needsReview || !folder.trim() || !filename.trim()) return;
    const controller = new AbortController();
    const timer = setTimeout(() => {
      api
        .destination(
          job.id,
          {
            folder,
            filename,
            ...(hasArchive ? { archive_mode: archiveMode } : {}),
          },
          controller.signal,
        )
        .then(setDestination)
        .catch(() => {}); // Approving reports a folder or name that cannot be used.
    }, 250);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [job.id, needsReview, folder, filename, archiveMode, hasArchive]);

  const approve = async () => {
    setSaving(true);
    setError("");
    try {
      await api.approve(job.id, {
        folder,
        filename,
        ...(job.final_path ? { archive_mode: archiveMode } : {}),
        ...(recipientChoice === "new"
          ? {
              recipient,
              recipient_scope: recipientScope,
              recipient_addresses: splitAddresses(recipientAddresses),
              recipient_postal_address: {
                ...parseAddress(street),
                street_name: parseAddress(street).street_name || street,
                postal_code: postalCode,
                city,
              },
            }
          : { recipient_profile_id: Number(recipientChoice) }),
      });
      await onChanged();
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setSaving(false);
    }
  };
  const reject = async () => {
    if (!window.confirm(deletePrompt(job))) return;
    setSaving(true);
    setError("");
    try {
      await api.reject(job.id);
      await onChanged();
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setSaving(false);
    }
  };

  const documentSummary = (
    <>
      <header className="detail-head">
        <div>
          <span className="eyebrow">
            {displayStatus(job.status)} · {displayInputKind(job.input_kind)}
          </span>
          <h2>{classification.subject || job.source_filename}</h2>
          <p className="current-filename">
            {job.status === "archived"
              ? job.final_path.split("/").pop() || filename
              : filename}
          </p>
          <details className="original-filename">
            <summary>Original upload filename</summary>
            <p>{job.source_filename}</p>
          </details>
        </div>
        <div className="confidence-ring">
          <strong>{Math.round(job.confidence * 100)}%</strong>
          <span>confidence</span>
        </div>
      </header>
      {job.error && (
        <div className="inline-error">
          <CircleAlert /> {job.error}
        </div>
      )}
      {!needsReview && (
        <ReprocessButton
          key={`reprocess-${job.id}`}
          job={job}
          onReprocess={onReprocess}
          disabled={saving}
        />
      )}
      {review && job.status === "failed" && (
        <div className="reprocess-action">
          <button
            type="button"
            className="danger-button"
            disabled={saving}
            onClick={reject}
          >
            <Trash2 /> Delete document
          </button>
          {error && (
            <div className="form-error" role="alert">
              {error}
            </div>
          )}
        </div>
      )}
      <div className="fact-row identity-facts">
        <Fact
          label="Sender"
          value={
            identityText(metadata?.sender) ||
            classification.sender_display ||
            displayName(classification.sender) ||
            "Not extracted"
          }
        />
        <Fact
          label="Recipient"
          value={
            identityText(metadata?.recipient) ||
            classification.recipient_display ||
            displayName(classification.recipient) ||
            "Not extracted"
          }
        />
        <Fact
          label="Date"
          value={localDate(classification.document_date) || "Not extracted"}
        />
        <Fact label="Pages" value={String(job.page_count || 0)} />
      </div>
    </>
  );
  return (
    <article
      className={`document-detail${needsReview ? " review-detail" : ""}`}
    >
      {!needsReview && documentSummary}
      {job.status === "archived" && (
        <section className="archive-location" aria-label="Archive location">
          <FolderArchive aria-hidden="true" />
          <div>
            <span className="eyebrow">Archived to</span>
            <p>{savedFolder(job.final_path) || "Location unavailable"}</p>
            {job.final_path && (
              <div className="archive-filename">
                <span className="eyebrow">Saved filename</span>
                <p>{job.final_path.split("/").pop()}</p>
              </div>
            )}
          </div>
        </section>
      )}

      <div className={needsReview ? "review-body" : undefined}>
        {needsReview && (
          <div className="review-controls">
            {documentSummary}
            <section className="routing-form">
              <div className="route-head">
                <div>
                  <span className="eyebrow">Destination</span>
                  <h3>
                    {folder
                      ? "Choose the final folder"
                      : "No archive folder matched"}
                  </h3>
                </div>
                <FolderArchive />
              </div>
              <div className="recipient-review">
                <label className="filename-field">
                  <span>Recipient</span>
                  <select
                    value={recipientChoice}
                    onChange={(event) => {
                      const choice = event.target.value;
                      setRecipientChoice(choice);
                      const profile = profiles.find(
                        (p) => String(p.id) === choice,
                      );
                      if (
                        profile?.folder_prefix &&
                        folder !== profile.folder_prefix &&
                        !folder.startsWith(`${profile.folder_prefix}/`)
                      )
                        setFolder(profile.folder_prefix);
                    }}
                  >
                    <option value="" disabled>
                      Choose a recipient…
                    </option>
                    {profiles.map((profile) => (
                      <option key={profile.id} value={profile.id}>
                        {profile.name} ·{" "}
                        {
                          recipientScopes.find(
                            (scope) => scope.value === profile.scope,
                          )?.label
                        }
                      </option>
                    ))}
                    <option value="new">
                      Extracted recipient / new profile
                    </option>
                  </select>
                </label>
                {recipientChoice === "new" && (
                  <>
                    <label>
                      <span>Recipient name</span>
                      <input
                        maxLength={200}
                        value={recipient}
                        onChange={(event) => setRecipient(event.target.value)}
                        placeholder="Name on the document"
                      />
                    </label>
                    <label>
                      <span>Capacity</span>
                      <select
                        value={recipientScope}
                        onChange={(event) =>
                          setRecipientScope(event.target.value)
                        }
                      >
                        {recipientScopes.map(({ value, label }) => (
                          <option key={value} value={value}>
                            {label}
                          </option>
                        ))}
                      </select>
                    </label>
                    <div className="recipient-address-row">
                      <label>
                        <span>Street and number</span>
                        <input
                          value={street}
                          onChange={(e) =>
                            updateAddress(e.target.value, postalCode, city)
                          }
                        />
                      </label>
                      <label>
                        <span>Postal code</span>
                        <input
                          autoComplete="postal-code"
                          value={postalCode}
                          onChange={(e) =>
                            updateAddress(street, e.target.value, city)
                          }
                        />
                      </label>
                      <label>
                        <span>City</span>
                        <input
                          autoComplete="address-level2"
                          value={city}
                          onChange={(e) =>
                            updateAddress(street, postalCode, e.target.value)
                          }
                        />
                      </label>
                    </div>
                    {(classification.metadata?.recipient.addresses.length ??
                      0) > 1 && (
                      <label className="filename-field">
                        <span>Use an extracted address</span>
                        <select
                          value=""
                          onChange={(e) => {
                            const a =
                              classification.metadata?.recipient.addresses[
                                Number(e.target.value)
                              ];
                            if (a)
                              updateAddress(
                                [a.street_name, a.house_number]
                                  .filter(Boolean)
                                  .join(" "),
                                a.postal_code ?? "",
                                a.city ?? "",
                              );
                          }}
                        >
                          <option value="" disabled>
                            Choose an alternative…
                          </option>
                          {classification.metadata?.recipient.addresses.map(
                            (a, i) => (
                              <option key={a.lines.join(" ")} value={i}>
                                {a.lines.join(", ")}
                              </option>
                            ),
                          )}
                        </select>
                      </label>
                    )}
                    <p>
                      This recipient will be saved in Settings when you approve.
                    </p>
                  </>
                )}
              </div>
              <FolderSuggestions
                options={folderOptions(classification)}
                value={folder}
                onChange={setFolder}
              />
              <FolderPicker
                key={job.id}
                folders={folders}
                value={folder}
                onChange={setFolder}
              />
              <label className="filename-field">
                <span>Filename</span>
                <input
                  value={filename}
                  onChange={(event) => setFilename(event.target.value)}
                />
              </label>
              <div className="resolved-path">
                <Archive />{" "}
                <span>
                  {destination?.path ??
                    `${archiveRoot}${folder ? `/${folder}` : ""}/${filename}`}
                </span>
              </div>
              {destination?.renamed && (
                <p className="name-taken" role="status">
                  Another file already has this name. It stays as it is, and
                  this document is saved with a number added.
                </p>
              )}
              {job.final_path && (
                <div className="archive-choice">
                  <span className="eyebrow">Previously saved file</span>
                  <p className="previous-path">{job.final_path}</p>
                  <label>
                    <span>When you approve</span>
                    <select
                      value={archiveMode}
                      disabled={saving}
                      onChange={(event) =>
                        setArchiveMode(
                          event.target.value as "replace" | "keep_both",
                        )
                      }
                    >
                      <option value="replace">Replace previous file</option>
                      <option value="keep_both">Keep both files</option>
                    </select>
                  </label>
                  <p>
                    {archiveMode === "replace"
                      ? "Save the reviewed version at the destination above and remove the previous file, even if its name or folder changed."
                      : "Keep the previous file and save another copy. This document will point to the newly saved copy."}{" "}
                    If another file already uses the name, a number will be
                    added.
                  </p>
                </div>
              )}
              <p className="learning-note">
                Approval saves your recipient and folder choices locally to
                guide similar documents.
              </p>
            </section>
            <details className="review-support" key={`comparisons-${job.id}`}>
              <summary>Similar previously approved documents</summary>
              <SimilarDocuments key={`similar-${job.id}`} jobID={job.id} />
            </details>
            <details className="review-support" key={`tools-${job.id}`}>
              <summary>Processing tools</summary>
              <ReprocessButton
                key={`reprocess-${job.id}`}
                job={job}
                onReprocess={onReprocess}
                disabled={saving}
              />
            </details>
            <div className="review-footer">
              {error && (
                <div className="form-error" role="alert">
                  {error}
                </div>
              )}
              <div className="review-actions">
                <button
                  type="button"
                  className="primary-button"
                  disabled={
                    !folder.trim() ||
                    !filename.trim() ||
                    !recipientChoice ||
                    (recipientChoice === "new" && !recipient.trim()) ||
                    (recipientChoice !== "new" && !selectedRecipient) ||
                    saving
                  }
                  onClick={approve}
                >
                  {saving ? <LoaderCircle className="spin" /> : <Check />}
                  {job.final_path
                    ? archiveMode === "replace"
                      ? "Approve & replace"
                      : "Approve & keep both"
                    : "Approve & archive"}
                </button>
                <button
                  type="button"
                  className="danger-button"
                  disabled={saving}
                  onClick={reject}
                >
                  <Trash2 /> Reject & delete
                </button>
              </div>
            </div>
          </div>
        )}
        <DocumentPreview job={job} metadata={metadata} />
      </div>
    </article>
  );
}

function DocumentPreview({
  job,
  metadata,
}: {
  job: Job;
  metadata?: DocumentMetadata;
}) {
  const [mode, setMode] = useState<PreviewMode>("pdf");
  const [pages, setPages] = useState<OCRPage[] | null>(null);
  const [overlayMode, setOverlayMode] = useState<"words" | "clusters">(
    "clusters",
  );
  const [savedBlocks, setSavedBlocks] = useState<BlockDocument | null>(null);
  const [pagesError, setPagesError] = useState("");
  const [opacity, setOpacity] = useState(45);
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    api
      .documentBlocks(job.id, controller.signal)
      .then((doc) => {
        if (!controller.signal.aborted) {
          setSavedBlocks(doc);
        }
      })
      .catch((reason) => {
        if (!controller.signal.aborted) setError(errorMessage(reason));
      });
    return () => controller.abort();
  }, [job.id, job.updated_at]);
  useEffect(() => {
    setPages(null);
    setSavedBlocks(null);
    setError("");
    setMode("pdf");
  }, [job.id, job.updated_at]);
  useEffect(() => {
    let active = true;
    if (mode === "overlay" && pages === null && job.text_source === "ocr") {
      setPagesError("");
      api
        .pages(job.id)
        .then((result) => {
          if (active) setPages(result.pages);
        })
        .catch((reason) => {
          if (active) setPagesError(errorMessage(reason));
        });
    }
    return () => {
      active = false;
    };
  }, [job.id, job.text_source, mode, pages]);

  return (
    <section className="preview-section">
      <div className="preview-toolbar">
        <div className="segmented" role="tablist">
          <button
            type="button"
            className={mode === "pdf" ? "active" : ""}
            onClick={() => setMode("pdf")}
          >
            {job.text_source === "embedded" ? "Original PDF" : "OCR PDF"}
          </button>
          {job.text_source === "ocr" && (
            <button
              type="button"
              className={mode === "overlay" ? "active" : ""}
              onClick={() => setMode("overlay")}
            >
              Overlay
            </button>
          )}
          <button
            type="button"
            className={mode === "text" ? "active" : ""}
            onClick={() => setMode("text")}
          >
            Text
          </button>
        </div>
        {mode === "overlay" && (
          <label className="opacity-control">
            <span>Opacity</span>
            <input
              type="range"
              min="10"
              max="100"
              value={opacity}
              onChange={(event) => setOpacity(Number(event.target.value))}
            />
          </label>
        )}
      </div>
      {error && <div className="inline-error">{error}</div>}
      {pagesError && mode !== "pdf" && (
        <div className="inline-error">
          Could not load OCR word positions: {pagesError}
        </div>
      )}
      {mode === "overlay" && (
        <div className="cluster-toolbar">
          <div className="segmented" role="toolbar" aria-label="Overlay mode">
            <button
              type="button"
              className={overlayMode === "words" ? "active" : ""}
              onClick={() => setOverlayMode("words")}
            >
              Words
            </button>
            <button
              type="button"
              className={overlayMode === "clusters" ? "active" : ""}
              onClick={() => setOverlayMode("clusters")}
            >
              Bounding boxes
            </button>
          </div>
        </div>
      )}
      {mode === "pdf" && <PDFPreview key={job.id + job.updated_at} job={job} />}
      {mode === "text" &&
        (savedBlocks ? (
          <TextPreview
            key={job.id}
            document={savedBlocks}
            metadata={metadata}
          />
        ) : (
          !error && <LoadingState />
        ))}
      {mode === "overlay" && (
        <div className="overlay-stack">
          {pages?.length ? (
            pages.map((page) => (
              <div
                className="ocr-page"
                key={page.page}
                style={{ aspectRatio: `${page.width} / ${page.height}` }}
              >
                <img src={page.image_url} alt={`Cleaned page ${page.page}`} />{" "}
                <div className="box-layer">
                  {(overlayMode === "clusters"
                    ? (savedBlocks?.blocks ?? [])
                        .filter(
                          (block) =>
                            block.page === page.page &&
                            block.position &&
                            block.size,
                        )
                        .map((block) => ({
                          left: block.position?.x ?? 0,
                          top: block.position?.y ?? 0,
                          width: block.size?.width ?? 0,
                          height: block.size?.height ?? 0,
                          content: block.content,
                          label: block,
                        }))
                    : page.boxes
                  ).map((box, index) => {
                    const label = "label" in box ? box.label : undefined;
                    return (
                      <span
                        key={index}
                        className={
                          overlayMode === "clusters" ? "cluster-box" : undefined
                        }
                        data-block-type={label?.type || undefined}
                        title={
                          label
                            ? `${label.id} · ${label.type || "Unclassified"}${label.representation ? ` · ${label.representation}` : ""}\n${label.content}`
                            : "content" in box
                              ? box.content
                              : box.text
                        }
                        style={{
                          left: `${(box.left / page.width) * 100}%`,
                          top: `${(box.top / page.height) * 100}%`,
                          width: `${(box.width / page.width) * 100}%`,
                          height: `${(box.height / page.height) * 100}%`,
                          opacity: opacity / 100,
                        }}
                      >
                        {overlayMode === "clusters" && (
                          <b className="cluster-number">
                            {label?.id}
                            {label?.type ? ` · ${label.type}` : ""}
                            {label?.representation === "table"
                              ? " · table"
                              : ""}
                          </b>
                        )}
                      </span>
                    );
                  })}
                </div>
              </div>
            ))
          ) : pages !== null ? (
            <p className="text-layout-note">
              No OCR page images or word positions are available.
            </p>
          ) : !pagesError ? (
            <LoadingState />
          ) : null}
        </div>
      )}
    </section>
  );
}

function displayInputKind(kind: Job["input_kind"]) {
  if (kind === "digital_pdf") return "Digital PDF";
  if (kind === "mixed_pdf") return "Mixed PDF";
  return "Scan";
}

function Fact({ label, value }: { label: string; value: string }) {
  return (
    <div className="fact">
      <span>{label}</span>
      <strong>{value}</strong>
    </div>
  );
}
function SectionHead({ title, meta }: { title: string; meta: string }) {
  return (
    <div className="section-head">
      <h2>{title}</h2>
      <span>{meta}</span>
    </div>
  );
}
function EmptyState({ icon, title }: { icon: React.ReactNode; title: string }) {
  return (
    <div className="large-empty">
      {icon}
      <strong>{title}</strong>
    </div>
  );
}
function LoadingState() {
  return (
    <div className="loading-state">
      <LoaderCircle className="spin" />
      <span>Loading</span>
    </div>
  );
}
function errorMessage(reason: unknown) {
  return reason instanceof Error ? reason.message : String(reason);
}
function displayName(value: string) {
  return (
    value
      ?.split(/[-_]/)
      .filter(Boolean)
      .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
      .join(" ") ?? ""
  );
}
function displayStatus(value: string) {
  return displayName(value) || "Unknown";
}
function savedFolder(finalPath: string, archiveRoot = "") {
  const separator = finalPath.lastIndexOf("/");
  if (separator < 0) return "";
  const folder = finalPath.slice(0, separator) || "/";
  const root = archiveRoot.replace(/\/+$/, "");
  if (root && folder === root) return "Archive root";
  return root && folder.startsWith(`${root}/`)
    ? folder.slice(root.length + 1)
    : folder;
}
function formatDate(value: string) {
  const date = new Date(value);
  return Number.isNaN(date.getTime())
    ? value
    : new Intl.DateTimeFormat(undefined, {
        dateStyle: "medium",
        timeStyle: "short",
      }).format(date);
}

const root = document.getElementById("root");
if (!root) throw new Error("Missing root element");
createRoot(root).render(<App />);
