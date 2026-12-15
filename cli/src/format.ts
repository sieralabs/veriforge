import { severityRank } from "./types.js";
import type { CliSummary, OpenReviewResult, ReviewFinding, Severity } from "./types.js";

export const FAIL_ON_VALUES: readonly string[] = ["critical", "high", "medium", "low", "info", "never"];

/** Strips terminal control sequences from server-derived text before printing to a TTY. */
export function sanitize(text: string): string {
  return text
    .replace(/\x1B(?:\[[0-9;]*[A-Za-z]|\][^\x07]*\x07)/g, "")
    .replace(/[\x00-\x08\x0B\x0C\x0D\x0E-\x1F\x7F]/g, "");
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
  // Strip whole terminal escape sequences first: removing the ESC byte alone
  // would leave fragments like "[31m" behind, which a later pass cannot recognize.
  return text
    // eslint-disable-next-line no-control-regex
    .replace(/\x1B(?:\[[0-9;]*[A-Za-z]|\][^\x07]*\x07)/g, "")
    // eslint-disable-next-line no-control-regex
    .replace(/[\x00-\x1F\x7F]/g, "");
}

export function describeFinding(finding: ReviewFinding): string {
  const file = finding.file !== undefined && finding.file !== null ? sanitizeLine(String(finding.file)) : undefined;
  const line = typeof finding.line === "number" ? finding.line : undefined;
  const location = file !== undefined && file.length > 0 ? `${file}${line !== undefined ? `:${line}` : ""}` : "<no file>";
  const title = sanitizeLine(String(finding.title ?? ""));
  const severity = sanitizeLine(String(finding.severity ?? ""));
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

export function formatHumanReport(result: OpenReviewResult): string {
  const lines: string[] = [];
  const findings = Array.isArray(result.findings) ? result.findings : [];

  if (findings.length === 0) {
    lines.push("No findings.");
  } else {
    lines.push("Findings:");
    for (const finding of findings) {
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
    .map(([severity, count]) => `${count} ${sanitizeLine(severity)}`)
    .join(", ");
  lines.push(
    findings.length === 0 ? "Summary: no findings" : `Summary: ${findings.length} finding(s)${countText ? ` (${countText})` : ""}`,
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
  if (result.truncated) {
    warnings.push("warning: the review was truncated by server input limits; not all of the diff was reviewed");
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
