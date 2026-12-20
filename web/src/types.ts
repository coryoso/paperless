export type Classification = {
  metadata?: import("./ocr-clusters").DocumentMetadata;
  subject?: string;
  sender_display?: string;
  recipient_display?: string;
  sender: string;
  recipient: string;
  detected_recipient?: string;
  recipient_profile_id?: number;
  recipient_type: string;
  recipient_scope?: string;
  recipient_evidence?: string;
  recipient_address?: string;
  recipient_needs_review?: boolean;
  document_date: string;
  summary: string;
  suggested_folder: string;
  suggested_filename: string;
  physical_original_action: string;
  confidence: number;
  reasons: string[];
  sensitive: boolean;
  source: string;
  folder_rankings: { folder: string; confidence: number; reason: string }[];
};

export type Job = {
  id: string;
  source_filename: string;
  scan_timestamp: string;
  updated_at: string;
  status: string;
  page_count: number;
  input_kind: "scan" | "digital_pdf" | "mixed_pdf";
  text_source: "ocr" | "embedded";
  summary: string;
  confidence: number;
  physical_original_action: string;
  error: string;
  final_path: string;
  classification: Classification;
  suggested_path: string;
  urls: {
    current: string;
    raw: string;
    text: string;
    pages: string;
  };
};

// Where an approval would save the file. A taken name gets a number.
export type Destination = { path: string; renamed: boolean };

export type SimilarityResult = {
  status: "disabled" | "indexing" | "ready" | "unavailable" | "no_text";
  message: string;
  matches: {
    job_id: string;
    filename: string;
    folder: string;
    recipient: string;
    recipient_scope: string;
    excerpt: string;
    query_excerpt: string;
  }[];
};

export type JobProgress = { run_id: string; events: ProgressEvent[] };

export type Dashboard = {
  // Progress of unfinished and recently finished documents, by document ID.
  progress?: Record<string, JobProgress>;
  build?: {
    version: string;
    commit: string;
    built_at: string;
  };
  similarity?: {
    status: string;
    message: string;
    indexed: number;
    skipped: number;
  };
  database_backup?: {
    directory: string;
    latest: string;
    count: number;
    available: boolean;
  };
  recipient_profiles?: RecipientProfile[];
  recipient_addresses?: string[];
  learning_count?: number;
  learning_path?: string;
  settings: {
    embeddings_enabled?: boolean;
    embedding_model?: string;
    embedding_endpoint?: string;
    inbox: string;
    archive_root: string;
    archive_exists: boolean;
    archive_error: string;
    setup_required: boolean;
    setup_step: "documents" | "scanner" | "model" | "ready" | "complete";
    scanner_share_checked: boolean;
    scanner_share_ready: boolean;
    model: string;
    model_provider: "ollama" | "fm" | "bonsai";
    model_enabled: boolean;
    ocr_engine?: "ocria" | "tesseract";
    ocr_installed?: boolean;
    labels_engine?: "d1" | "bonsai";
    labels_installed?: boolean;
    labels_supported?: boolean;
  };
  stats: {
    review: number;
    archived: number;
    failed: number;
    total: number;
  };
  folders: string[];
  review_jobs: Job[];
  recent_jobs: Job[];
  all_jobs: Job[];
};

export type RecipientProfile = {
  id: number;
  name: string;
  scope: string;
  aliases: string[];
  addresses?: string[];
  folder_prefix: string;
};

export type ProgressEvent = {
  at: string;
  level: string;
  phase: string;
  step: string;
  message: string;
  current?: number;
  total?: number;
  percent: number;
  done?: boolean;
};

export type UploadProgress = {
  run_id: string;
  client_upload_id: string;
  events: ProgressEvent[];
};

export type OCRPage = {
  page: number;
  width: number;
  height: number;
  image_url: string;
  boxes: {
    left: number;
    top: number;
    width: number;
    height: number;
    confidence: number;
    text: string;
  }[];
};
