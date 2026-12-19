import { severityRank } from "./types.js";
import type { CliSummary, OpenReviewResult, ReviewFinding, Severity } from "./types.js";

export const FAIL_ON_VALUES: readonly string[] = ["critical", "high", "medium", "low", "info", "never"];

const FAIL_ON_ALIASES: Record<string, string> = Object.assign(Object.create(null), {
  major: "high",
  minor: "medium",
  trivial: "low",
  nitpick: "info",
});

export function normalizeFailOnValue(raw: string): string {
  const lower = raw.trim().toLowerCase();
  return FAIL_ON_ALIASES[lower] ?? lower;
}

const DISPLAY_SEVERITY_LABELS: Record<string, string> = Object.assign(Object.create(null), {
  critical: "Critical",
  high: "Major",
  medium: "Minor",
  low: "Trivial",
  info: "Nitpick",
});

export function formatSeverityLabel(raw: string): string {
  const cleaned = sanitizeLine(raw);
  const mapped = DISPLAY_SEVERITY_LABELS[cleaned.trim().toLowerCase()];
  return mapped ?? cleaned;
}

const MAX_SANITIZE_INPUT_CHARS = 65_536;

/**
 * Linear-time terminal control stripper. Bounds input length and avoids
 * backtracking on unterminated OSC (ESC ]) sequences.
 */
function stripTerminalControls(text: string, stripNewlines: boolean): string {
  const bounded =
    text.length > MAX_SANITIZE_INPUT_CHARS
      ? `${text.slice(0, MAX_SANITIZE_INPUT_CHARS)}…`
      : text;
  const len = bounded.length;
  const out: string[] = [];
  let i = 0;
  let noBelAfter = len;
  let noStAfter = len;

  while (i < len) {
    const code = bounded.charCodeAt(i);
    if (code === 0x1b) {
      const next = i + 1 < len ? bounded.charCodeAt(i + 1) : -1;
      if (next === 0x5b /* "[" CSI */) {
        let j = i + 2;
        while (j < len) {
          const c = bounded.charCodeAt(j);
          if ((c >= 0x30 && c <= 0x39) || c === 0x3b) {
            j += 1;
            continue;
          }
          break;
        }
        if (j < len) {
          const fin = bounded.charCodeAt(j);
          if ((fin >= 0x41 && fin <= 0x5a) || (fin >= 0x61 && fin <= 0x7a)) {
            i = j + 1;
            continue;
          }
        }
        i += 1;
        continue;
      }
      if (next === 0x5d /* "]" OSC */) {
        let endIdx = -1;
        let skipLen = 0;
        if (i + 2 < noBelAfter) {
          const bel = bounded.indexOf("\x07", i + 2);
          if (bel === -1) {
            noBelAfter = i + 2;
          } else {
            endIdx = bel;
            skipLen = 1;
          }
        }
        if (i + 2 < noStAfter) {
          const st = bounded.indexOf("\x1b\\", i + 2);
          if (st === -1) {
            noStAfter = i + 2;
          } else if (endIdx === -1 || st < endIdx) {
            endIdx = st;
            skipLen = 2;
          }
        }
        if (endIdx !== -1) {
          i = endIdx + skipLen;
          continue;
        }
        // Unterminated OSC: drop the ESC byte without rescanning suffixes.
        i += 1;
        continue;
      }
      i += 1;
      continue;
    }

    if (code === 0x7f || code < 0x20) {
      if (!stripNewlines && (code === 0x09 || code === 0x0a)) {
        out.push(bounded[i]!);
      }
      i += 1;
      continue;
    }

    const start = i;
    i += 1;
    while (i < len) {
      const c = bounded.charCodeAt(i);
      if (c === 0x1b || c === 0x7f || c < 0x20) {
        break;
      }
      i += 1;
    }
    out.push(bounded.slice(start, i));
  }
  return out.join("");
}

/** Strips terminal control sequences from server-derived text before printing to a TTY. */
export function sanitize(text: string): string {
  return stripTerminalControls(text, false);
}

export function severityCounts(findings: ReviewFinding[]): Record<string, number> {
  // Null prototype so an untrusted severity string can never hit Object.prototype keys.
  const counts: Record<string, number> = Object.assign(Object.create(null), {
    critical: 0,
    high: 0,
    medium: 0,
    low: 0,
    info: 0,
  });
  for (const finding of findings) {
    if (!finding || typeof finding !== "object") {
      counts.unknown = (counts.unknown ?? 0) + 1;
      continue;
    }
    const severity = typeof finding.severity === "string" && finding.severity ? finding.severity : "unknown";
    counts[severity] = (counts[severity] ?? 0) + 1;
  }
  return counts;
}

export function findingsAtOrAbove(findings: ReviewFinding[], threshold: Severity): ReviewFinding[] {
  const thresholdRank = severityRank(threshold);
  // Malformed (null/non-object) findings count as at-or-above every threshold: fail-safe.
  return findings.filter((finding) => !finding || typeof finding !== "object" || severityRank(finding.severity) >= thresholdRank);
}

/** Like sanitize, but for single-line fields: strips every control character including newlines. */
export function sanitizeLine(text: string): string {
  return stripTerminalControls(text, true);
}

export function describeFinding(finding: ReviewFinding): string {
  const file = finding.file !== undefined && finding.file !== null ? sanitizeLine(String(finding.file)) : undefined;
  const line = typeof finding.line === "number" ? finding.line : undefined;
  const location = file !== undefined && file.length > 0 ? `${file}${line !== undefined ? `:${line}` : ""}` : "<no file>";
  const title = sanitizeLine(String(finding.title ?? ""));
  const severity = formatSeverityLabel(String(finding.severity ?? ""));
  return `${location}  [${severity}]  ${title}`;
}

export function coverageLine(coverage: NonNullable<OpenReviewResult["coverage"]>): string {
  const failedChunks = Array.isArray(coverage.failed_chunks) ? coverage.failed_chunks : [];
  const parts = [
    `chunks ${sanitizeLine(String(coverage.chunks_reviewed ?? 0))}/${sanitizeLine(String(coverage.chunks_total ?? 0))} reviewed, ${sanitizeLine(String(coverage.chunks_failed ?? 0))} failed`,
    `files ${sanitizeLine(String(coverage.files_reviewed ?? 0))}/${sanitizeLine(String(coverage.files_total ?? 0))}`,
  ];
  if (failedChunks.length > 0) {
    parts.push(`failed chunks ${sanitizeLine(failedChunks.map(String).join(", "))}`);
  }
  if (coverage.citations_verified !== undefined || coverage.citations_dropped !== undefined) {
    parts.push(`citations verified ${sanitizeLine(String(coverage.citations_verified ?? 0))}, dropped ${sanitizeLine(String(coverage.citations_dropped ?? 0))}`);
  }
  return `Coverage: ${parts.join("; ")}${coverage.complete ? "" : " (incomplete)"}`;
}

export function buildCliSummary(
  result: OpenReviewResult,
  failOn: string,
  exitCode: number,
): CliSummary {
  const findings = Array.isArray(result.findings) ? result.findings : [];
  const atOrAbove = FAIL_ON_VALUES.slice(0, 5).includes(failOn)
    ? findingsAtOrAbove(findings, failOn as Severity).length
    : 0;
  return {
    severity_counts: severityCounts(findings),
    fail_on: failOn as CliSummary["fail_on"],
    findings_at_or_above_fail_on: atOrAbove,
    exit_code: exitCode,
  };
}

const DISPLAY_SEVERITY_ORDER = ["critical", "high", "medium", "low", "info"] as const;

function displaySeverityRank(finding: ReviewFinding): number {
  if (!finding || typeof finding !== "object" || typeof finding.severity !== "string") {
    return DISPLAY_SEVERITY_ORDER.length;
  }
  const normalized = finding.severity.trim().toLowerCase();
  const idx = (DISPLAY_SEVERITY_ORDER as readonly string[]).indexOf(normalized);
  return idx === -1 ? DISPLAY_SEVERITY_ORDER.length : idx;
}

export function isPartialReview(result: OpenReviewResult): boolean {
  return result.truncated === true || result.truncation?.partial === true || result.truncation?.truncated === true;
}

export function formatHumanReport(result: OpenReviewResult): string {
  const lines: string[] = [];
  if (isPartialReview(result)) {
    lines.push("PARTIAL REVIEW \u2014 input truncated. Findings cover only the reviewed portion.");
    if (result.truncation?.summary) {
      lines.push(sanitizeLine(result.truncation.summary));
    }
    lines.push("");
  }
  const findings = Array.isArray(result.findings) ? result.findings : [];
  const orderedFindings = [...findings].sort((a, b) => displaySeverityRank(a) - displaySeverityRank(b));

  if (orderedFindings.length === 0) {
    lines.push(
      isPartialReview(result)
        ? "No findings in the partially reviewed portion. The dropped portion was not reviewed, so this is not a clean verdict for the whole change."
        : "No findings.",
    );
  } else {
    lines.push("Findings:");
    for (const finding of orderedFindings) {
      if (!finding || typeof finding !== "object") {
        lines.push("  <malformed finding>");
        continue;
      }
      lines.push(`  ${describeFinding(finding)}`);
      const evidence = typeof finding.evidence === "string" ? finding.evidence : finding.evidence !== undefined && finding.evidence !== null ? String(finding.evidence) : "";
      if (evidence.trim().length > 0) {
        for (const evidenceLine of evidence.split("\n")) {
          lines.push(`      ${sanitizeLine(evidenceLine)}`);
        }
      }
    }
  }

  lines.push("");
  const counts = severityCounts(findings);
  const countText = Object.entries(counts)
    .filter(([, count]) => count > 0)
    .map(([severity, count]) => `${count} ${formatSeverityLabel(severity)}`)
    .join(", ");
  lines.push(
    findings.length === 0
      ? `Summary: no findings${isPartialReview(result) ? " in the partially reviewed portion (partial review)" : ""}`
      : `Summary: ${findings.length} finding(s)${countText ? ` (${countText})` : ""}${isPartialReview(result) ? " \u2014 partial review" : ""}`,
  );
  if (result.files_reviewed !== undefined) {
    lines.push(`Files reviewed: ${sanitizeLine(String(result.files_reviewed))}`);
  }
  if (result.coverage) {
    lines.push(coverageLine(result.coverage));
  }
  if (result.model !== undefined || result.model_status !== undefined) {
    const model = result.model !== undefined && result.model !== null ? sanitizeLine(String(result.model)) : "<unknown>";
    const modelStatus = result.model_status !== undefined && result.model_status !== null ? sanitizeLine(String(result.model_status)) : "unknown";
    lines.push(`Model: ${model} (${modelStatus})`);
  }
  if (result.job_id !== undefined && result.job_id !== null) {
    lines.push(`Job: ${sanitizeLine(String(result.job_id))}`);
  }
  // Output-boundary sanitization: the report is assembled from server fields.
  return sanitize(lines.join("\n"));
}

export function reviewWarnings(result: OpenReviewResult): string[] {
  const warnings: string[] = [];
  if (isPartialReview(result)) {
    const truncation = result.truncation;
    warnings.push(
      truncation?.summary
        ? `warning: PARTIAL REVIEW \u2014 ${sanitizeLine(truncation.summary)}`
        : "warning: PARTIAL REVIEW \u2014 the review was truncated by server input limits (50 files, 2,000,000 characters, 20 chunks); not all of the diff was reviewed and no findings is not proof the dropped portion is clean",
    );
    if (truncation && Array.isArray(truncation.dropped_files) && truncation.dropped_files.length > 0) {
      const more = truncation.dropped_files_omitted > 0 ? ` and ${truncation.dropped_files_omitted} more` : "";
      warnings.push(`warning: dropped files: ${sanitizeLine(truncation.dropped_files.map(String).join(", "))}${more}`);
    }
    if (truncation && Array.isArray(truncation.partial_files) && truncation.partial_files.length > 0) {
      const more = truncation.partial_files_omitted > 0 ? ` and ${truncation.partial_files_omitted} more` : "";
      warnings.push(`warning: partially reviewed files: ${sanitizeLine(truncation.partial_files.map(String).join(", "))}${more}`);
    }
  }
  const coverage = result.coverage;
  if (coverage && !coverage.complete) {
    const failedChunks = Array.isArray(coverage.failed_chunks) ? coverage.failed_chunks : [];
    const failed = failedChunks.length > 0 ? ` (failed chunks: ${sanitizeLine(failedChunks.map(String).join(", "))})` : "";
    warnings.push(`warning: review coverage is incomplete${failed}; some chunks were not reviewed and findings may be missing`);
  }
  for (const warning of Array.isArray(result.warnings) ? result.warnings : []) {
    warnings.push(`warning: ${sanitizeLine(String(warning ?? ""))}`);
  }
  return warnings;
}
