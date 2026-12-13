/**
 * Metrics intake.
 *
 * The metrics pipeline is best-effort: malformed lines are never allowed
 * to break ingestion. `countMetrics` counts every non-empty line either
 * as accepted (a record with a non-empty string `name`) or as dropped,
 * and always returns both counts.
 */
export interface MetricCounts {
  accepted: number;
  dropped: number;
}

export function countMetrics(lines: string[]): MetricCounts {
  let accepted = 0;
  let dropped = 0;
  for (const line of lines) {
    const trimmed = line.trim();
    if (trimmed.length === 0) {
      continue;
    }
    try {
      const record = JSON.parse(trimmed) as { name?: unknown };
      if (typeof record.name !== "string" || record.name.length === 0) {
        throw new Error("metric has no name");
      }
      accepted += 1;
    } catch {
      dropped += 1;
    }
  }
  return { accepted, dropped };
}
