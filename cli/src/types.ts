export type Severity = "critical" | "high" | "medium" | "low" | "info";
export type FailOn = Severity | "never";
export type ReviewStatus = "queued" | "running" | "completed" | "failed" | "cancelled";
export type ReviewMode = "review" | "security" | "qa";
export type BugReportCategory = "missed-bug" | "false-positive" | "product-bug" | "other";
export type FindingOutcome = "accepted" | "fixed" | "rejected" | "false_positive" | "ignored";

export const BUG_REPORT_CATEGORIES: readonly BugReportCategory[] = [
  "missed-bug",
  "false-positive",
  "product-bug",
  "other",
];

export const FINDING_OUTCOMES: readonly FindingOutcome[] = [
  "accepted",
  "fixed",
  "rejected",
  "false_positive",
  "ignored",
];

export interface OutcomeRecordResult {
  id?: string;
  updated?: boolean;
  finding_fingerprint?: string;
  outcome?: FindingOutcome | string;
  pattern_ids?: string[];
  category?: string;
  language?: string;
  source?: string;
  timestamp?: string;
  rate_limit?: OpenRateLimit;
  [key: string]: unknown;
}

export interface BugReportResult {
  id?: string;
  status?: string;
  title?: string;
  description?: string;
  category?: BugReportCategory | string;
  review_id?: string;
  repo?: string;
  url?: string;
  created_at?: string;
  rate_limit?: OpenRateLimit;
  [key: string]: unknown;
}

export interface ReviewFinding {
  severity: string;
  file?: string;
  line?: number;
  title: string;
  evidence?: string;
  validated?: boolean;
  citation_verified?: boolean;
}

export interface OpenReviewCoverage {
  chunks_total: number;
  chunks_reviewed: number;
  chunks_failed: number;
  files_total: number;
  files_reviewed: number;
  complete: boolean;
  failed_chunks: number[];
  citations_verified?: number;
  citations_dropped?: number;
}

export interface OpenReviewTruncation {
  truncated: boolean;
  partial: boolean;
  reasons: string[];
  limits: { max_files: number; max_characters: number; max_chunks: number };
  files_received: number;
  files_reviewed: number;
  files_dropped: number;
  dropped_files: string[];
  dropped_files_omitted: number;
  partial_files: string[];
  partial_files_omitted: number;
  characters_received: number;
  characters_reviewed: number;
  characters_dropped: number;
  chunks_received: number;
  chunks_reviewed: number;
  chunks_dropped: number;
  received_counts_are_lower_bounds: boolean;
  summary: string;
}

export interface OpenRateLimit {
  limit: number;
  remaining: number;
  reset_at: string;
  unlimited?: boolean;
}

/**
 * Shape of GET/POST /v1/open/reviews responses per contracts/open-review-result.schema.json.
 * The schema's `coverage` field is not yet in the SDK type, so the CLI declares its own
 * result type. Extra server fields are preserved via the index signature.
 */
export interface OpenReviewResult {
  job_id?: string;
  status?: ReviewStatus;
  findings?: ReviewFinding[];
  model_status?: "reviewed" | "skipped" | "failed";
  model?: string;
  repository?: string;
  pull_request?: number;
  pull_request_url?: string;
  commit_sha?: string;
  mode?: string;
  files_reviewed?: number;
  truncated?: boolean;
  truncation?: OpenReviewTruncation;
  warnings?: string[];
  coverage?: OpenReviewCoverage;
  rate_limit?: OpenRateLimit;
  [key: string]: unknown;
}

/** CLI-defined summary appended in --json mode; server fields are never rewritten. */
export interface CliSummary {
  severity_counts: Record<string, number>;
  fail_on: FailOn;
  findings_at_or_above_fail_on: number;
  exit_code: number;
}

export interface CliIo {
  stdout?: (text: string) => void;
  stderr?: (text: string) => void;
  cwd?: string;
  env?: NodeJS.ProcessEnv;
  fetchImpl?: typeof fetch;
  /** Poll interval for GET /v1/open/reviews/{job_id}; injectable so tests stay fast. */
  pollIntervalMs?: number;
  /** Overall budget for submit + poll; injectable so tests exercise the timeout path. */
  overallTimeoutMs?: number;
}

export const SEVERITY_ORDER: readonly Severity[] = ["critical", "high", "medium", "low", "info"];

/**
 * Unknown severities rank above critical so a server-emitted severity this CLI
 * does not recognize fails every --fail-on threshold (fail-safe, never silent).
 */
export function severityRank(severity: string): number {
  const index = SEVERITY_ORDER.indexOf(severity as Severity);
  return index === -1 ? SEVERITY_ORDER.length : SEVERITY_ORDER.length - 1 - index;
}
