export type RunStatus = "queued" | "running" | "passed" | "failed";

export interface WorkflowRun {
  readonly id: number;
  readonly status: RunStatus;
}

export interface RunPage {
  readonly items: WorkflowRun[];
  readonly nextCursor: number | null;
}

/**
 * Cursor-paginated run history. Clients pass the previous page's
 * nextCursor to fetch the runs that follow it.
 */
export class RunHistory {
  private readonly runs: WorkflowRun[];

  constructor(runs: readonly WorkflowRun[]) {
    this.runs = [...runs].sort((left, right) => left.id - right.id);
  }

  list(afterId: number | null, limit: number): RunPage {
    const start = afterId === null ? 0 : this.runs.findIndex((run) => run.id >= afterId);
    const items = start < 0 ? [] : this.runs.slice(start, start + limit);
    const last = items[items.length - 1];
    const nextCursor = items.length === limit && last ? last.id : null;
    return { items, nextCursor };
  }
}
