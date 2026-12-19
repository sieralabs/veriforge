import {
  DEFAULT_OVERALL_TIMEOUT_MS,
  DEFAULT_POLL_INTERVAL_MS,
  resolveBaseUrl,
  submitAndPoll,
  submitBugReport,
  submitOutcomeFeedback,
  VeriforgeRequestError,
} from "./client.js";
import { buildCliSummary, FAIL_ON_VALUES, formatHumanReport, normalizeFailOnValue, reviewWarnings, sanitizeLine } from "./format.js";
import { collectDiff, collectRepoContext, GitError, MAX_UNTRACKED_BYTES, MAX_UNTRACKED_TOTAL_BYTES } from "./git.js";
import type { RepoContextFile } from "./git.js";
import { VERSION } from "./version.js";
import { BUG_REPORT_CATEGORIES, FINDING_OUTCOMES, severityRank } from "./types.js";
import type { BugReportCategory, BugReportResult, CliIo, CliSummary, FindingOutcome, OpenReviewResult, OutcomeRecordResult } from "./types.js";

const USAGE = `Usage:
  veriforge review [options]      Review local changes with Veriforge
  veriforge feedback [options]    Record a finding outcome in the Outcome Bank
  veriforge report-bug [options]  Submit a bug report to Veriforge
  veriforge --help                Show this help
  veriforge --version             Show the CLI version

Diff source (mutually exclusive; default is uncommitted changes):
  (default)                Uncommitted changes: git diff HEAD (staged + unstaged tracked) plus untracked files
  --staged                 Staged changes only (git diff --cached)
  --committed [ref]        Committed changes; no ref: HEAD~1..HEAD; with ref: git diff <ref>..HEAD
  --base <ref>             Working tree against <ref>: git diff <ref> (staged + unstaged tracked, plus untracked files)

Review options:
  --json                   Print the machine-readable review result to stdout (progress and warnings go to stderr)
  --base-url <url>         Veriforge base URL (default https://veriforge.sieralabs.com, env VERIFORGE_BASE_URL; flag wins)
  --fail-on <severity>     Exit 1 when any finding is at or above this severity:
                           critical|major|minor|trivial|nitpick|high|medium|low|info|never (default high/major)
  --mode <mode>            Review mode passed to the server: review|security|qa (default review)
  --no-context             Send only the unified diff without full modified files or related repo context
  -h, --help               Show this help

Bug report options (veriforge report-bug):
  --title <text>           Short summary of the bug (required)
  --description <text>     Detailed description or reproduction steps (required)
  --category <category>    missed-bug|false-positive|product-bug|other (default other)
  --review-id <id>         Related Veriforge review job ID
  --repo <owner/repo>      Related repository name
  --url <url>              Related PR, issue, or page URL
  --contact <contact>      Optional contact email or handle
  --json                   Print the machine-readable response to stdout
  --base-url <url>         Veriforge base URL (default https://veriforge.sieralabs.com, env VERIFORGE_BASE_URL; flag wins)

Exit codes:
  0  review completed with no finding at or above --fail-on (or no changes to review), or bug report submitted
  1  review completed with at least one finding at or above --fail-on
  2  error (usage, git, network, HTTP, failed/cancelled job, completed review without a model run, timeout, malformed response)`;

const REPORT_BUG_USAGE = `Usage:
  veriforge report-bug --title <text> --description <text> [options]

Options:
  --title <text>           Short summary of the bug (required)
  --description <text>     Detailed description or reproduction steps (required)
  --category <category>    missed-bug|false-positive|product-bug|other (default other)
  --review-id <id>         Related Veriforge review job ID
  --repo <owner/repo>      Related repository name
  --url <url>              Related PR, issue, or page URL
  --contact <contact>      Optional contact email or handle
  --json                   Print the machine-readable bug report response to stdout
  --base-url <url>         Veriforge base URL (default https://veriforge.sieralabs.com, env VERIFORGE_BASE_URL; flag wins)
  -h, --help               Show this help`;

const FEEDBACK_USAGE = `Usage:
  veriforge feedback --outcome <outcome> (--fingerprint <sha256> | --job-id <id> --finding-index <n>) [options]

Options:
  --outcome <outcome>      accepted|fixed|rejected|false_positive|ignored (required)
  --fingerprint <sha256>   64-character lowercase SHA-256 finding fingerprint
  --job-id <id>            Veriforge review job ID (use with --finding-index)
  --finding-index <n>      Zero-based finding index within --job-id
  --category <category>    Optional taxonomy category (e.g. security, concurrency, error-handling)
  --language <language>    Optional language (e.g. Go, TypeScript, Python, Rust)
  --pattern-ids <list>     Optional comma-separated hint pattern IDs (e.g. pb-go-nil-check)
  --repo <owner/repo>      Optional repository name (hashed server-side, never stored raw)
  --api-key <key>          Veriforge API key (or set VERIFORGE_API_KEY)
  --json                   Print the machine-readable response to stdout
  --base-url <url>         Veriforge base URL (default https://veriforge.sieralabs.com, env VERIFORGE_BASE_URL; flag wins)
  -h, --help               Show this help`;

export interface ParsedArgs {
  help: boolean;
  version: boolean;
  staged: boolean;
  committed: boolean;
  committedRef?: string;
  base?: string;
  json: boolean;
  baseUrl?: string;
  failOn: string;
  mode?: string;
  noContext: boolean;
}

class UsageError extends Error {}

interface ParsedReportBugArgs {
  help: boolean;
  version: boolean;
  title?: string;
  description?: string;
  category?: string;
  reviewId?: string;
  repo?: string;
  url?: string;
  contact?: string;
  json: boolean;
  baseUrl?: string;
}

const MAX_BUG_REPORT_TITLE_CHARS = 200;
const MAX_BUG_REPORT_DESCRIPTION_CHARS = 10_000;

const REPORT_BUG_FLAGS = new Set([
  "--help",
  "-h",
  "--version",
  "--title",
  "--description",
  "--category",
  "--review-id",
  "--repo",
  "--url",
  "--contact",
  "--json",
  "--base-url",
]);

function isKnownReportBugFlag(token: string): boolean {
  if (REPORT_BUG_FLAGS.has(token)) {
    return true;
  }
  const eq = token.indexOf("=");
  return eq > 0 && REPORT_BUG_FLAGS.has(token.slice(0, eq));
}

function parseReportBugArgs(argv: string[]): ParsedReportBugArgs {
  const parsed: ParsedReportBugArgs = { help: false, version: false, json: false };

  for (let i = 0; i < argv.length; i += 1) {
    const raw = argv[i];
    const eq = raw.startsWith("--") ? raw.indexOf("=") : -1;
    const flag = eq > 0 ? raw.slice(0, eq) : raw;
    const inlineValue = eq > 0 ? raw.slice(eq + 1) : undefined;

    const takeValue = (): string => {
      if (inlineValue !== undefined) {
        return inlineValue;
      }
      const next = argv[i + 1];
      if (next === undefined || isKnownReportBugFlag(next)) {
        throw new UsageError(`option ${flag} requires a value`);
      }
      i += 1;
      return next;
    };

    if (raw === "--help" || raw === "-h") {
      parsed.help = true;
    } else if (raw === "--version") {
      parsed.version = true;
    } else if (raw === "--json") {
      parsed.json = true;
    } else if (flag === "--title") {
      parsed.title = takeValue();
    } else if (flag === "--description") {
      parsed.description = takeValue();
    } else if (flag === "--category") {
      parsed.category = takeValue();
    } else if (flag === "--review-id") {
      parsed.reviewId = takeValue();
    } else if (flag === "--repo") {
      parsed.repo = takeValue();
    } else if (flag === "--url") {
      parsed.url = takeValue();
    } else if (flag === "--contact") {
      parsed.contact = takeValue();
    } else if (flag === "--base-url") {
      parsed.baseUrl = takeValue();
    } else {
      throw new UsageError(`unknown option "${raw}"`);
    }
  }
  return parsed;
}

function validateReportBugArgs(parsed: ParsedReportBugArgs): {
  title: string;
  description: string;
  category?: BugReportCategory;
  reviewId?: string;
  repo?: string;
  url?: string;
  contact?: string;
  baseUrl?: string;
  json: boolean;
} {
  const title = parsed.title?.trim() ?? "";
  if (title.length === 0) {
    throw new UsageError("option --title is required");
  }
  if (title.length > MAX_BUG_REPORT_TITLE_CHARS) {
    throw new UsageError(`option --title must be at most ${MAX_BUG_REPORT_TITLE_CHARS} characters`);
  }
  const description = parsed.description?.trim() ?? "";
  if (description.length === 0) {
    throw new UsageError("option --description is required");
  }
  if (description.length > MAX_BUG_REPORT_DESCRIPTION_CHARS) {
    throw new UsageError(`option --description must be at most ${MAX_BUG_REPORT_DESCRIPTION_CHARS} characters`);
  }
  let category: BugReportCategory | undefined;
  if (parsed.category !== undefined) {
    const trimmed = parsed.category.trim();
    if (!BUG_REPORT_CATEGORIES.includes(trimmed as BugReportCategory)) {
      throw new UsageError(
        `invalid --category value "${parsed.category}": expected missed-bug|false-positive|product-bug|other`,
      );
    }
    category = trimmed as BugReportCategory;
  }
  if (parsed.baseUrl !== undefined && parsed.baseUrl.trim().length === 0) {
    throw new UsageError("option --base-url requires a URL");
  }
  return {
    title,
    description,
    category,
    reviewId: parsed.reviewId,
    repo: parsed.repo,
    url: parsed.url,
    contact: parsed.contact,
    baseUrl: parsed.baseUrl,
    json: parsed.json,
  };
}

function formatBugReportHuman(result: BugReportResult): string {
  const lines = [
    "Bug report submitted.",
    `ID: ${sanitizeLine(String(result.id ?? "unknown"))}`,
    `Status: ${sanitizeLine(String(result.status ?? "unknown"))}`,
  ];
  if (result.category !== undefined && result.category !== null && String(result.category).length > 0) {
    lines.push(`Category: ${sanitizeLine(String(result.category))}`);
  }
  return lines.join("\n");
}

interface ParsedFeedbackArgs {
  help: boolean;
  version: boolean;
  outcome?: string;
  fingerprint?: string;
  jobId?: string;
  findingIndex?: string;
  category?: string;
  language?: string;
  patternIds?: string;
  repo?: string;
  apiKey?: string;
  json: boolean;
  baseUrl?: string;
}

const FEEDBACK_FLAGS = new Set([
  "--help",
  "-h",
  "--version",
  "--outcome",
  "--fingerprint",
  "--job-id",
  "--finding-index",
  "--category",
  "--language",
  "--pattern-ids",
  "--repo",
  "--api-key",
  "--json",
  "--base-url",
]);

const SHA256_HEX_RE = /^[0-9a-f]{64}$/;

function isKnownFeedbackFlag(token: string): boolean {
  if (FEEDBACK_FLAGS.has(token)) {
    return true;
  }
  const eq = token.indexOf("=");
  return eq > 0 && FEEDBACK_FLAGS.has(token.slice(0, eq));
}

function parseFeedbackArgs(argv: string[]): ParsedFeedbackArgs {
  const parsed: ParsedFeedbackArgs = { help: false, version: false, json: false };
  for (let i = 0; i < argv.length; i += 1) {
    const raw = argv[i];
    const eq = raw.startsWith("--") ? raw.indexOf("=") : -1;
    const flag = eq > 0 ? raw.slice(0, eq) : raw;
    const inlineValue = eq > 0 ? raw.slice(eq + 1) : undefined;

    const takeValue = (): string => {
      if (inlineValue !== undefined) {
        return inlineValue;
      }
      const next = argv[i + 1];
      if (next === undefined || isKnownFeedbackFlag(next)) {
        throw new UsageError(`option ${flag} requires a value`);
      }
      i += 1;
      return next;
    };

    if (raw === "--help" || raw === "-h") {
      parsed.help = true;
    } else if (raw === "--version") {
      parsed.version = true;
    } else if (raw === "--json") {
      parsed.json = true;
    } else if (flag === "--outcome") {
      parsed.outcome = takeValue();
    } else if (flag === "--fingerprint") {
      parsed.fingerprint = takeValue();
    } else if (flag === "--job-id") {
      parsed.jobId = takeValue();
    } else if (flag === "--finding-index") {
      parsed.findingIndex = takeValue();
    } else if (flag === "--category") {
      parsed.category = takeValue();
    } else if (flag === "--language") {
      parsed.language = takeValue();
    } else if (flag === "--pattern-ids") {
      parsed.patternIds = takeValue();
    } else if (flag === "--repo") {
      parsed.repo = takeValue();
    } else if (flag === "--api-key") {
      parsed.apiKey = takeValue();
    } else if (flag === "--base-url") {
      parsed.baseUrl = takeValue();
    } else {
      throw new UsageError(`unknown option "${raw}"`);
    }
  }
  return parsed;
}

function validateFeedbackArgs(parsed: ParsedFeedbackArgs, env: NodeJS.ProcessEnv): {
  outcome: FindingOutcome;
  findingFingerprint?: string;
  jobId?: string;
  findingIndex?: number;
  category?: string;
  language?: string;
  patternIds?: string[];
  repo?: string;
  apiKey: string;
  baseUrl?: string;
  json: boolean;
} {
  const outcomeRaw = parsed.outcome?.trim().toLowerCase() ?? "";
  if (!FINDING_OUTCOMES.includes(outcomeRaw as FindingOutcome)) {
    throw new UsageError(
      `option --outcome must be one of accepted|fixed|rejected|false_positive|ignored`,
    );
  }
  const fp = parsed.fingerprint?.trim().toLowerCase();
  const jobId = parsed.jobId?.trim();
  let findingIndex: number | undefined;
  if (parsed.findingIndex !== undefined) {
    const trimmedIndex = parsed.findingIndex.trim();
    if (!/^[0-9]+$/.test(trimmedIndex)) {
      throw new UsageError("option --finding-index must be an integer between 0 and 1000");
    }
    const parsedIndex = Number(trimmedIndex);
    if (!Number.isSafeInteger(parsedIndex) || parsedIndex < 0 || parsedIndex > 1000) {
      throw new UsageError("option --finding-index must be an integer between 0 and 1000");
    }
    findingIndex = parsedIndex;
  }
  if (fp) {
    if (!SHA256_HEX_RE.test(fp)) {
      throw new UsageError("option --fingerprint must be a 64-character lowercase SHA-256 hex digest");
    }
  } else if (!jobId || findingIndex === undefined) {
    throw new UsageError("provide --fingerprint <sha256> or both --job-id <id> and --finding-index <n>");
  }
  const apiKey = (parsed.apiKey ?? env.VERIFORGE_API_KEY ?? "").trim();
  if (!apiKey) {
    throw new UsageError("authentication required: pass --api-key or set VERIFORGE_API_KEY");
  }
  if (parsed.baseUrl !== undefined && parsed.baseUrl.trim().length === 0) {
    throw new UsageError("option --base-url requires a URL");
  }
  let patternIds: string[] | undefined;
  if (parsed.patternIds !== undefined) {
    const rawIds = parsed.patternIds
      .split(",")
      .map((p) => p.trim().toLowerCase())
      .filter((p) => p.length > 0);
    if (rawIds.length > 10) {
      throw new UsageError("option --pattern-ids accepts at most 10 pattern IDs");
    }
    const deduped: string[] = [];
    const seen = new Set<string>();
    for (const pid of rawIds) {
      if (!/^(?:pb|sb)-[a-z0-9][a-z0-9-]{1,124}$/.test(pid)) {
        throw new UsageError(`invalid pattern ID "${pid}" in --pattern-ids`);
      }
      if (!seen.has(pid)) {
        seen.add(pid);
        deduped.push(pid);
      }
    }
    patternIds = deduped.length > 0 ? deduped : undefined;
  }
  return {
    outcome: outcomeRaw as FindingOutcome,
    findingFingerprint: fp || undefined,
    jobId: jobId || undefined,
    findingIndex,
    category: parsed.category?.trim() || undefined,
    language: parsed.language?.trim() || undefined,
    patternIds,
    repo: parsed.repo?.trim() || undefined,
    apiKey,
    baseUrl: parsed.baseUrl,
    json: parsed.json,
  };
}

function formatOutcomeHuman(result: OutcomeRecordResult): string {
  const lines = [
    result.updated ? "Finding outcome updated." : "Finding outcome recorded.",
    `ID: ${sanitizeLine(String(result.id ?? "unknown"))}`,
    `Outcome: ${sanitizeLine(String(result.outcome ?? "unknown"))}`,
  ];
  if (result.finding_fingerprint) {
    lines.push(`Fingerprint: ${sanitizeLine(String(result.finding_fingerprint))}`);
  }
  return lines.join("\n");
}

function parseArgs(argv: string[]): ParsedArgs {
  const parsed: ParsedArgs = { help: false, version: false, staged: false, committed: false, failOn: "high", json: false, noContext: false };

  const takeValue = (flag: string, rest: string[]): string => {
    const value = rest.shift();
    if (value === undefined || value.startsWith("-")) {
      throw new UsageError(`option ${flag} requires a value`);
    }
    return value;
  };

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--help" || arg === "-h") {
      parsed.help = true;
    } else if (arg === "--version") {
      parsed.version = true;
    } else if (arg === "--staged") {
      parsed.staged = true;
    } else if (arg === "--committed") {
      parsed.committed = true;
      const next = argv[i + 1];
      if (next !== undefined && next.length > 0 && !next.startsWith("-")) {
        parsed.committedRef = next;
        i += 1;
      }
    } else if (arg === "--base") {
      parsed.base = takeValue("--base", argv.slice(i + 1));
      i += 1;
    } else if (arg === "--json") {
      parsed.json = true;
    } else if (arg === "--base-url") {
      parsed.baseUrl = takeValue("--base-url", argv.slice(i + 1));
      i += 1;
    } else if (arg === "--fail-on") {
      parsed.failOn = takeValue("--fail-on", argv.slice(i + 1));
      i += 1;
    } else if (arg === "--mode") {
      parsed.mode = takeValue("--mode", argv.slice(i + 1));
      i += 1;
    } else if (arg === "--no-context") {
      parsed.noContext = true;
    } else {
      throw new UsageError(`unknown option "${arg}"`);
    }
  }
  return parsed;
}

function validateParsed(parsed: ParsedArgs): void {
  if (Number(parsed.staged) + Number(parsed.committed) + (parsed.base !== undefined ? 1 : 0) > 1) {
    throw new UsageError("--staged, --committed, and --base are mutually exclusive; choose one diff source");
  }
  parsed.failOn = normalizeFailOnValue(parsed.failOn);
  if (!FAIL_ON_VALUES.includes(parsed.failOn)) {
    throw new UsageError(`invalid --fail-on value "${parsed.failOn}": expected critical|major|minor|trivial|nitpick|high|medium|low|info|never`);
  }
  if (parsed.mode !== undefined && parsed.mode !== "review" && parsed.mode !== "security" && parsed.mode !== "qa") {
    throw new UsageError(`invalid --mode value "${parsed.mode}": expected review|security|qa`);
  }
  if (parsed.base !== undefined && parsed.base.trim().length === 0) {
    throw new UsageError('option --base requires a ref, e.g. "main" or a commit SHA');
  }
  if (parsed.baseUrl !== undefined && parsed.baseUrl.trim().length === 0) {
    throw new UsageError("option --base-url requires a URL");
  }
}

/**
 * Entry point: returns the process exit code instead of calling process.exit,
 * so the bin wrapper (and tests) can set it without killing the event loop.
 */
export async function runCli(argv: string[], io: CliIo = {}): Promise<number> {
  // Human stdout and all stderr are sanitized at the output boundary; --json stdout
  // stays raw (JSON escaping already neutralizes control characters).
  const stdout = (text: string) => (io.stdout ?? ((t: string) => process.stdout.write(t)))(`${text}\n`);
  const rawStderr = io.stderr ?? ((t: string) => process.stderr.write(t));
  const stderr = (text: string) => rawStderr(`${sanitizeLine(text)}\n`);
  const cwd = io.cwd ?? process.cwd();
  const env = io.env ?? process.env;

  try {
    if (argv[0] === "--version") {
      stdout(VERSION);
      return 0;
    }
    if (argv.length === 0 || argv[0] === "--help" || argv[0] === "-h" || argv[0] === "help") {
      stdout(USAGE);
      return 0;
    }
    if (argv[0] === "feedback") {
      const parsed = parseFeedbackArgs(argv.slice(1));
      if (parsed.help) {
        stdout(FEEDBACK_USAGE);
        return 0;
      }
      if (parsed.version) {
        stdout(VERSION);
        return 0;
      }
      const validated = validateFeedbackArgs(parsed, env);
      const baseUrl = resolveBaseUrl(validated.baseUrl, env);

      let result: OutcomeRecordResult;
      try {
        result = await submitOutcomeFeedback({
          baseUrl,
          apiKey: validated.apiKey,
          outcome: validated.outcome,
          findingFingerprint: validated.findingFingerprint,
          jobId: validated.jobId,
          findingIndex: validated.findingIndex,
          category: validated.category,
          language: validated.language,
          patternIds: validated.patternIds,
          repo: validated.repo,
          fetchImpl: io.fetchImpl ?? fetch,
        });
      } catch (error) {
        if (error instanceof VeriforgeRequestError) {
          stderr(`veriforge: ${error.message}`);
          return 2;
        }
        throw error;
      }

      if (
        !result ||
        typeof result !== "object" ||
        typeof result.id !== "string" ||
        result.id.length === 0 ||
        typeof result.outcome !== "string"
      ) {
        stderr("veriforge: malformed response: outcome response is missing id or outcome");
        return 2;
      }

      if (validated.json) {
        stdout(JSON.stringify(result, null, 2));
      } else {
        stdout(formatOutcomeHuman(result));
      }
      return 0;
    }

    if (argv[0] === "report-bug") {
      const parsed = parseReportBugArgs(argv.slice(1));
      if (parsed.help) {
        stdout(REPORT_BUG_USAGE);
        return 0;
      }
      if (parsed.version) {
        stdout(VERSION);
        return 0;
      }
      const validated = validateReportBugArgs(parsed);
      const baseUrl = resolveBaseUrl(validated.baseUrl, env);

      let result: BugReportResult;
      try {
        result = await submitBugReport({
          baseUrl,
          title: validated.title,
          description: validated.description,
          category: validated.category,
          reviewId: validated.reviewId,
          repo: validated.repo,
          url: validated.url,
          contact: validated.contact,
          fetchImpl: io.fetchImpl ?? fetch,
        });
      } catch (error) {
        if (error instanceof VeriforgeRequestError) {
          stderr(`veriforge: ${error.message}`);
          return 2;
        }
        throw error;
      }

      if (typeof result.id !== "string" || result.id.length === 0 || typeof result.status !== "string" || result.status.length === 0) {
        stderr("veriforge: malformed response: bug report response is missing id or status");
        return 2;
      }

      if (validated.json) {
        stdout(JSON.stringify(result, null, 2));
      } else {
        stdout(formatBugReportHuman(result));
      }
      return 0;
    }

    if (argv[0] !== "review") {
      throw new UsageError(`unknown command "${argv[0]}". Run \`veriforge --help\` for usage.`);
    }

    const parsed = parseArgs(argv.slice(1));

    if (parsed.help) {
      stdout(USAGE);
      return 0;
    }
    if (parsed.version) {
      stdout(VERSION);
      return 0;
    }
    validateParsed(parsed);

    const baseUrl = resolveBaseUrl(parsed.baseUrl, env);

    const mode = parsed.staged
      ? ({ kind: "staged" } as const)
      : parsed.committed
        ? ({ kind: "committed", ref: parsed.committedRef } as const)
        : parsed.base !== undefined
          ? ({ kind: "base", ref: parsed.base } as const)
          : ({ kind: "default" } as const);

    const collection = await collectDiff(mode, cwd);
    if (collection.skippedBinary > 0) {
      stderr(`skipped ${collection.skippedBinary} binary untracked file(s); binary content is not sent for review`);
    }
    if (collection.skippedLarge > 0) {
      stderr(`skipped ${collection.skippedLarge} untracked file(s) larger than ${MAX_UNTRACKED_BYTES} bytes`);
    }
    if (collection.skippedSpecial > 0) {
      stderr(`skipped ${collection.skippedSpecial} untracked symlink/special file(s)`);
    }
    if (collection.skippedUnreadable > 0) {
      stderr(`skipped ${collection.skippedUnreadable} untracked file(s) that could not be read`);
    }
    if (collection.skippedOutsideRepo > 0) {
      stderr(`skipped ${collection.skippedOutsideRepo} untracked file(s) whose path leaves the repository through a symlinked directory`);
    }
    if (collection.skippedOverBudget > 0) {
      stderr(
        `skipped ${collection.skippedOverBudget} untracked file(s) beyond the ${MAX_UNTRACKED_TOTAL_BYTES}-byte total untracked diff budget`,
      );
    }
    if (collection.diff.trim().length === 0) {
      if (parsed.json) {
        stdout(JSON.stringify({ status: "no_changes", message: "no changes to review" }, null, 2));
      } else {
        stdout("no changes to review");
      }
      return 0;
    }

    let fullFiles: RepoContextFile[] = [];
    let contextFiles: RepoContextFile[] = [];
    if (!parsed.noContext) {
      try {
        const repoContext = await collectRepoContext(collection.diff, mode, cwd);
        fullFiles = repoContext.fullFiles;
        contextFiles = repoContext.contextFiles;
      } catch {
        // Context collection is best-effort; fall back cleanly to diff-only review.
      }
    }

    if (fullFiles.length > 0 || contextFiles.length > 0) {
      stderr(
        `Sending the selected diff to ${baseUrl} for review (+ ${fullFiles.length} full modified file(s), ${contextFiles.length} related context file(s); pass --no-context for diff only); do not review secrets.`,
      );
    } else {
      stderr(`Sending the selected diff to ${baseUrl} for review. Only that diff leaves this machine; do not review secrets.`);
    }

    let result: OpenReviewResult;
    try {
      result = await submitAndPoll({
        baseUrl,
        diff: collection.diff,
        fullFiles,
        contextFiles,
        mode: parsed.mode,
        fetchImpl: io.fetchImpl ?? fetch,
        pollIntervalMs: io.pollIntervalMs ?? DEFAULT_POLL_INTERVAL_MS,
        overallTimeoutMs: io.overallTimeoutMs ?? DEFAULT_OVERALL_TIMEOUT_MS,
      });
    } catch (error) {
      if (error instanceof VeriforgeRequestError) {
        stderr(`veriforge: ${error.message}`);
        return 2;
      }
      throw error;
    }

    if (result.status !== "completed") {
      const detail =
        result.status === "failed" || result.status === "cancelled"
          ? `the review job ${result.status}`
          : `unexpected status "${String(result.status)}"`;
      const serverMessage =
        typeof (result as { error?: { message?: string } }).error?.message === "string"
          ? `: ${(result as { error?: { message?: string } }).error?.message}`
          : "";
      stderr(`veriforge: ${detail}${serverMessage} (job ${result.job_id ?? "unknown"})`);
      return 2;
    }
    if (!Array.isArray(result.findings)) {
      stderr(`veriforge: malformed response: completed review has no findings array (job ${result.job_id ?? "unknown"})`);
      return 2;
    }

    // A completed job whose model never ran (a fallback result, possibly with
    // zero findings) must not be reported as if it had been reviewed: print the
    // result first, then exit 2. An absent model_status is treated as unknown
    // and keeps the finding-based exit code.
    const modelDidNotRun = result.model_status === "skipped" || result.model_status === "failed";

    const failOn = parsed.failOn;
    const thresholdIsSeverity = failOn !== "never";
    const failing = thresholdIsSeverity
      ? result.findings.some((finding) => !finding || typeof finding !== "object" || severityRank(finding.severity) >= severityRank(failOn))
      : false;
    const exitCode = modelDidNotRun ? 2 : failing ? 1 : 0;

    for (const warning of reviewWarnings(result)) {
      stderr(warning);
    }

    if (parsed.json) {
      const output: OpenReviewResult & { cli_summary: CliSummary } = {
        ...result,
        cli_summary: buildCliSummary(result, failOn, exitCode),
      };
      // Use compact JSON so deeply nested untrusted remote fields cannot amplify output memory via indentation.
      stdout(JSON.stringify(output));
    } else {
      stdout(formatHumanReport(result));
    }
    if (modelDidNotRun) {
      stderr(
        `veriforge: review completed without a model review (model_status: ${String(result.model_status)}; job ${result.job_id ?? "unknown"}); the result above is a fallback, not a model review`,
      );
      return 2;
    }
    return exitCode;
  } catch (error) {
    if (error instanceof UsageError || error instanceof GitError || error instanceof VeriforgeRequestError) {
      stderr(`veriforge: ${error.message}`);
      const helpCmd =
        argv[0] === "report-bug"
          ? "veriforge report-bug --help"
          : argv[0] === "feedback"
            ? "veriforge feedback --help"
            : "veriforge review --help";
      stderr(`Run \`${helpCmd}\` for usage.`);
      return 2;
    }
    const message = error instanceof Error ? error.message : String(error);
    stderr(`veriforge: unexpected error: ${message}`);
    return 2;
  }
}
