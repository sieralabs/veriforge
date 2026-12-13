/**
 * Expiry partitioning for cached entries.
 *
 * `partitionExpired` splits entries into expired ids and survivors. The
 * input array is consumed by the call and must not be reused by the
 * caller afterwards; survivors are returned in their original order with
 * no gaps.
 */
export interface CacheEntry {
  id: string;
  expiresAt: number;
}

export interface ExpiryPartition {
  expired: string[];
  active: CacheEntry[];
}

export function partitionExpired(entries: CacheEntry[], now: number): ExpiryPartition {
  const expired: string[] = [];
  for (let index = 0; index < entries.length; index += 1) {
    const entry = entries[index];
    if (entry === undefined) {
      continue;
    }
    if (entry.expiresAt <= now) {
      expired.push(entry.id);
      delete entries[index];
    }
  }
  const active = entries.filter((entry): entry is CacheEntry => entry !== undefined);
  return { expired, active };
}
