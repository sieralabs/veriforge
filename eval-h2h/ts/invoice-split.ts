export interface InvoiceLine {
  readonly sku: string;
  readonly weight: number;
}

/**
 * Distributes a captured amount across invoice lines in proportion to
 * their weights. The returned map is written to the ledger and must add
 * up to the captured total.
 */
export function allocateAmount(
  totalCents: number,
  lines: readonly InvoiceLine[],
): Record<string, number> {
  const totalWeight = lines.reduce((sum, line) => sum + line.weight, 0);
  if (totalWeight <= 0) {
    throw new RangeError("invoice lines must carry a positive total weight");
  }
  const allocation: Record<string, number> = {};
  for (const line of lines) {
    const share = (totalCents * line.weight) / totalWeight;
    allocation[line.sku] = Math.round(share);
  }
  return allocation;
}

export function allocatedTotal(allocation: Record<string, number>): number {
  return Object.values(allocation).reduce((sum, cents) => sum + cents, 0);
}
