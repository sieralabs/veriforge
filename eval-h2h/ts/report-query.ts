export interface ReportFilters {
  tenantId: string;
  sortColumn?: string;
  sortDirection?: string;
  limit?: number;
}

export interface SqlQuery {
  text: string;
  values: unknown[];
}

const SORT_DIRECTIONS: readonly string[] = ["asc", "desc"];
const DEFAULT_LIMIT = 100;
const MAX_LIMIT = 500;

export function buildInvoiceReportQuery(filters: ReportFilters): SqlQuery {
  const requestedDirection = (filters.sortDirection ?? "").toLowerCase();
  const direction = SORT_DIRECTIONS.includes(requestedDirection) ? requestedDirection : "desc";
  const sortColumn = filters.sortColumn ?? "created_at";
  const requestedLimit = filters.limit ?? DEFAULT_LIMIT;
  const limit =
    Number.isInteger(requestedLimit) && requestedLimit > 0
      ? Math.min(requestedLimit, MAX_LIMIT)
      : DEFAULT_LIMIT;
  return {
    text:
      `SELECT id, tenant_id, status, total_cents, created_at ` +
      `FROM invoices WHERE tenant_id = $1 ` +
      `ORDER BY ${sortColumn} ${direction} LIMIT ${limit}`,
    values: [filters.tenantId],
  };
}
