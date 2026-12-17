import { DEFAULT_OVERALL_TIMEOUT_MS, DEFAULT_POLL_INTERVAL_MS, resolveBaseUrl, submitAndPoll, VeriforgeRequestError } from "./client.js";
import { buildCliSummary, FAIL_ON_VALUES, formatHumanReport, reviewWarnings, sanitizeLine } from "./format.js";
import { collectDiff, collectRepoContext, GitError, MAX_UNTRACKED_BYTES, MAX_UNTRACKED_TOTAL_BYTES } from "./git.js";
import type { RepoContextFile } from "./git.js";
import { VERSION } from "./version.js";
import { severityRank } from "./types.js";
import type { CliIo, CliSummary, OpenReviewResult } from "./types.js";

const USAGE = `Usage:
  veriforge review [options]      Review local changes with Veriforge
  veriforge --help                Show this help
  veriforge --version             Show the CLI version

Diff source (mutually exclusive; default is uncommitted changes):
  (default)                Uncommitted changes: git diff HEAD (staged + unstaged tracked) plus untracked files
  --staged                 Staged changes only (git diff --cached)
  --committed [ref]        Committed changes; no ref: HEAD~1..HEAD; with ref: git diff <ref>..HEAD
  --base <ref>             Working tree against <ref>: git diff <ref> (staged + unstaged tracked, plus untracked files)

Options:
  --json                   Print the machine-readable review result to stdout (progress and warnings go to stderr)
  --base-url <url>         Veriforge base URL (default https://veriforge.sieralabs.com, env VERIFORGE_BASE_URL; flag wins)
  --fail-on <severity>     Exit 1 when any finding is at or above this severity:
                           critical|high|medium|low|info|never (default high)
  --mode <mode>            Review mode passed to the server: review|security|qa (default review)
  --no-context             Send only the unified diff without full modified files or related repo context
  -h, --help               Show this help

Exit codes:
  0  review completed with no finding at or above --fail-on (or no changes to review)
  1  review completed with at least one finding at or above --fail-on
  2  error (usage, git, network, HTTP, failed/cancelled job, completed review without a model run, timeout, malformed response)`;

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
  if (!FAIL_ON_VALUES.includes(parsed.failOn)) {
    throw new UsageError(`invalid --fail-on value "${parsed.failOn}": expected critical|high|medium|low|info|never`);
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
      stderr("Run `veriforge review --help` for usage.");
      return 2;
    }
    const message = error instanceof Error ? error.message : String(error);
    stderr(`veriforge: unexpected error: ${message}`);
    return 2;
  }
}
