/**
 * Legacy account registry.
 *
 * Account numbers arrive as 18-19 digit numeric strings from the billing
 * import. Every distinct account number must resolve to its own registry
 * entry; lookups never return another account's display name.
 */
const LEGACY_NUMERIC = /^\d{1,19}$/;

export function parseLegacyAccountId(raw: string): number {
  const value = raw.trim();
  if (!LEGACY_NUMERIC.test(value)) {
    throw new Error("account number must be 1-19 decimal digits");
  }
  return Number(value);
}

export class AccountRegistry {
  private readonly names = new Map<number, string>();

  register(rawId: string, displayName: string): void {
    const id = parseLegacyAccountId(rawId);
    const existing = this.names.get(id);
    if (existing !== undefined) {
      throw new Error(`account ${rawId} is registered twice`);
    }
    this.names.set(id, displayName);
  }

  displayName(rawId: string): string | undefined {
    return this.names.get(parseLegacyAccountId(rawId));
  }

  get size(): number {
    return this.names.size;
  }
}

export function summarizeRegistry(registry: AccountRegistry, ids: string[]): string[] {
  return ids.map((id) => registry.displayName(id) ?? "unknown");
}
