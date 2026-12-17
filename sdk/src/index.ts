const DEFAULT_BASE_URL = "https://veriforge.sieralabs.com";
const MAX_SERVER_WAIT_SECONDS = 900;
const SUBMISSION_TIMEOUT_MARGIN_MS = 120_000;
const MAX_NATIVE_FETCH_WAIT_SECONDS = 180;
const POLL_INTERVAL_MS = 3_000;
const pullRequestUrlPattern = /^https:\/\/github\.com\/[^/]+\/[^/]+\/pull\/[1-9][0-9]*\/?$/;
const openJobPattern = /^open-[0-9a-f]{24}$/;
const bugReportIdPattern = /^bug-[0-9a-f]{24}$/;
const BUG_REPORT_REQUEST_TIMEOUT_MS = 30_000;
const MAX_BUG_REPORT_TITLE_CHARS = 200;
const MAX_BUG_REPORT_DESCRIPTION_CHARS = 10_000;
const BUG_REPORT_CATEGORIES: readonly BugReportCategory[] = ["missed-bug", "false-positive", "product-bug", "other"];

export type ReviewMode = "review" | "security" | "qa";
export type ReviewStatus = "queued" | "running" | "completed" | "failed" | "cancelled";
export type ReviewSeverity = "critical" | "high" | "medium" | "low" | "info";
export type BugReportCategory = "missed-bug" | "false-positive" | "product-bug" | "other";

export interface VeriforgeClientOptions {
  baseUrl?: string;
  fetch?: typeof fetch;
}

export interface ReviewFinding {
  severity: ReviewSeverity;
  file?: string;
  line?: number;
  title: string;
  evidence?: string;
  validated: boolean;
  /** True when the platform machine-verified the quoted evidence against the reviewed code. */
  citation_verified?: boolean;
}

export interface OpenRateLimit {
  limit: number;
  remaining: number;
  reset_at: string;
  unlimited?: boolean;
}

export interface OpenReviewResult {
  job_id: string;
  status: ReviewStatus;
  findings: ReviewFinding[];
  model_status?: "reviewed" | "skipped" | "failed";
  model?: string;
  repository: string;
  pull_request?: number;
  pull_request_url?: string;
  commit_sha: string;
  mode: ReviewMode;
  files_reviewed: number;
  truncated: boolean;
  warnings?: string[];
  rate_limit: OpenRateLimit;
}

export interface SubmitReviewOptions {
  mode?: ReviewMode;
  wait?: boolean;
  waitSeconds?: number;
}

export interface BugReportInput {
  title: string;
  description: string;
  category?: BugReportCategory;
  reviewId?: string;
  repo?: string;
  url?: string;
  contact?: string;
}

export interface BugReportResult {
  id: string;
  status: "received";
  title: string;
  description: string;
  category: BugReportCategory;
  review_id?: string;
  repo?: string;
  url?: string;
  created_at: string;
  rate_limit: OpenRateLimit;
}

export interface VeriforgeApiErrorBody {
  error?: {
    code?: string;
    message?: string;
  };
}

export class VeriforgeApiError extends Error {
  readonly status: number;
  readonly code?: string;
  readonly body: unknown;

  constructor(status: number, message: string, body: unknown, code?: string) {
    super(message);
    this.name = "VeriforgeApiError";
    this.status = status;
    this.code = code;
    this.body = body;
  }
}

export class VeriforgeClient {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;

  constructor(options: VeriforgeClientOptions = {}) {
    const environmentBaseUrl = typeof process === "undefined" ? undefined : process.env.VERIFORGE_BASE_URL?.trim();
    const rawBaseUrl = options.baseUrl ?? (environmentBaseUrl || DEFAULT_BASE_URL);
    if (rawBaseUrl.includes("?") || rawBaseUrl.includes("#")) {
      throw new TypeError("baseUrl must not include a query or fragment");
    }
    const parsedBaseUrl = new URL(rawBaseUrl);
    if (parsedBaseUrl.protocol !== "http:" && parsedBaseUrl.protocol !== "https:") {
      throw new TypeError("baseUrl must use http or https");
    }
    if (parsedBaseUrl.username || parsedBaseUrl.password) {
      throw new TypeError("baseUrl must not include credentials");
    }
    if (parsedBaseUrl.protocol === "http:" && !isLoopbackHostname(parsedBaseUrl.hostname)) {
      throw new TypeError("remote baseUrl must use https");
    }
    this.baseUrl = parsedBaseUrl.toString().replace(/\/+$/, "");
    const customFetch = options.fetch;
    this.fetchImpl = customFetch
      ? (input, init) => customFetch(input, init)
      : (input, init) => fetch(input, init);
  }

  async submitPullRequestReview(pullRequestUrl: string, options: SubmitReviewOptions = {}): Promise<OpenReviewResult> {
    if (!pullRequestUrlPattern.test(pullRequestUrl)) {
      throw new TypeError("pullRequestUrl must be a public github.com pull request URL without a query or fragment");
    }
    return this.submitReview({ pull_request_url: pullRequestUrl, ...requestOptions(options) }, options);
  }

  async submitDiffReview(diff: string, options: SubmitReviewOptions = {}): Promise<OpenReviewResult> {
    if (!diff) {
      throw new TypeError("diff must not be empty");
    }
    return this.submitReview({ diff, ...requestOptions(options) }, options);
  }

  async getOpenReview(jobId: string): Promise<OpenReviewResult> {
    if (!openJobPattern.test(jobId)) {
      throw new TypeError("jobId must be an open review job id");
    }
    return this.request<OpenReviewResult>(`/v1/open/reviews/${encodeURIComponent(jobId)}`);
  }

  async reportBug(input: BugReportInput): Promise<BugReportResult> {
    const title = typeof input?.title === "string" ? input.title.trim() : "";
    if (!title) {
      throw new TypeError("title must not be empty");
    }
    if (title.length > MAX_BUG_REPORT_TITLE_CHARS) {
      throw new TypeError(`title must be at most ${MAX_BUG_REPORT_TITLE_CHARS} characters`);
    }
    const description = typeof input?.description === "string" ? input.description.trim() : "";
    if (!description) {
      throw new TypeError("description must not be empty");
    }
    if (description.length > MAX_BUG_REPORT_DESCRIPTION_CHARS) {
      throw new TypeError(`description must be at most ${MAX_BUG_REPORT_DESCRIPTION_CHARS} characters`);
    }
    const body: Record<string, unknown> = { title, description };
    if (input.category !== undefined) {
      if (!BUG_REPORT_CATEGORIES.includes(input.category)) {
        throw new TypeError("category must be missed-bug, false-positive, product-bug, or other");
      }
      body.category = input.category;
    }
    if (input.reviewId !== undefined && input.reviewId.trim() !== "") {
      body.review_id = input.reviewId.trim();
    }
    if (input.repo !== undefined && input.repo.trim() !== "") {
      body.repo = input.repo.trim();
    }
    if (input.url !== undefined && input.url.trim() !== "") {
      body.url = input.url.trim();
    }
    if (input.contact !== undefined && input.contact.trim() !== "") {
      body.contact = input.contact.trim();
    }
    return this.request<BugReportResult>("/v1/open/bug-reports", {
      method: "POST",
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(BUG_REPORT_REQUEST_TIMEOUT_MS),
    });
  }

  async getBugReport(id: string): Promise<BugReportResult> {
    if (!bugReportIdPattern.test(id)) {
      throw new TypeError("id must be a bug report id");
    }
    return this.request<BugReportResult>(`/v1/open/bug-reports/${encodeURIComponent(id)}`, {
      signal: AbortSignal.timeout(BUG_REPORT_REQUEST_TIMEOUT_MS),
    });
  }

  private async submitReview(body: Record<string, unknown>, options: SubmitReviewOptions): Promise<OpenReviewResult> {
    const waitSeconds = options.waitSeconds ?? MAX_SERVER_WAIT_SECONDS;
    const serverWaitSeconds = Math.min(waitSeconds, MAX_NATIVE_FETCH_WAIT_SECONDS);
    const submissionBody = { ...body };
    if (options.wait !== false) {
      submissionBody.wait = options.wait ?? true;
      submissionBody.wait_seconds = serverWaitSeconds;
    }
    const waitMs = options.wait === false ? 0 : serverWaitSeconds * 1000;
    const deadline = Date.now() + waitSeconds * 1000;
    let result = await this.request<OpenReviewResult>("/v1/open/reviews", {
      method: "POST",
      body: JSON.stringify(submissionBody),
      signal: AbortSignal.timeout(waitMs + SUBMISSION_TIMEOUT_MARGIN_MS),
    });
    if (options.wait === false || isTerminalStatus(result.status)) {
      return result;
    }
    while (!isTerminalStatus(result.status) && Date.now() < deadline) {
      await sleep(Math.min(POLL_INTERVAL_MS, Math.max(0, deadline - Date.now())));
      try {
        result = await this.request<OpenReviewResult>(`/v1/open/reviews/${encodeURIComponent(result.job_id)}`, {
          signal: AbortSignal.timeout(30_000),
        });
      } catch {
        return result;
      }
    }
    return result;
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const headers = new Headers(init.headers);
    headers.set("accept", "application/json");
    if (init.body && !headers.has("content-type")) {
      headers.set("content-type", "application/json");
    }
    const response = await this.fetchImpl(new URL(path.replace(/^\/+/, ""), `${this.baseUrl}/`), {
      ...init,
      headers,
      redirect: "error",
    });
    const text = await response.text();
    const body = parseJson(text);
    if (!response.ok) {
      throw apiError(response.status, body, text);
    }
    return body as T;
  }
}

function isTerminalStatus(status: ReviewStatus): boolean {
  return status === "completed" || status === "failed" || status === "cancelled";
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function isLoopbackHostname(hostname: string): boolean {
  const normalized = hostname.toLowerCase();
  if (normalized === "localhost" || normalized === "[::1]") {
    return true;
  }
  const octets = normalized.split(".");
  return octets.length === 4 && octets[0] === "127" && octets.every((octet) => {
    if (!/^[0-9]{1,3}$/.test(octet)) {
      return false;
    }
    const value = Number(octet);
    return value >= 0 && value <= 255;
  });
}

function requestOptions(options: SubmitReviewOptions): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  if (options.mode !== undefined) {
    if (options.mode !== "review" && options.mode !== "security" && options.mode !== "qa") {
      throw new TypeError("mode must be review, security, or qa");
    }
    out.mode = options.mode;
  }
  if (options.wait !== undefined) {
    out.wait = options.wait;
  }
  if (options.waitSeconds !== undefined) {
    if (!Number.isInteger(options.waitSeconds) || options.waitSeconds < 1 || options.waitSeconds > 900) {
      throw new TypeError("waitSeconds must be an integer from 1 through 900");
    }
    out.wait_seconds = options.waitSeconds;
  }
  return out;
}

function parseJson(text: string): unknown {
  if (!text) {
    return undefined;
  }
  try {
    return JSON.parse(text) as unknown;
  } catch {
    return text;
  }
}

function apiError(status: number, body: unknown, text: string): VeriforgeApiError {
  if (typeof body === "object" && body !== null) {
    const errorBody = (body as VeriforgeApiErrorBody).error;
    if (errorBody) {
      const detail = errorBody.message ?? errorBody.code;
      const message = detail ? `Veriforge API error ${status}: ${detail}` : `Veriforge API error ${status}`;
      return new VeriforgeApiError(status, message, body, errorBody.code);
    }
  }
  const detail = text || undefined;
  return new VeriforgeApiError(status, `Veriforge API error ${status}${detail ? `: ${detail}` : ""}`, body);
}
