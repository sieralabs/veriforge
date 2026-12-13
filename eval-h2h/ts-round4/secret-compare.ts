import { timingSafeEqual } from "node:crypto";

/**
 * Secret comparison for signing keys.
 *
 * Content comparison is constant time. The length pre-check only compares
 * lengths, which are not secret: callers send the length in the clear, so
 * no information is leaked by taking the cheap path for mismatched
 * lengths. `timingSafeEqual` itself requires equal lengths.
 */
export function secretsEqual(provided: string, expected: string): boolean {
  const a = Buffer.from(provided, "utf8");
  const b = Buffer.from(expected, "utf8");
  if (a.length !== b.length) {
    return false;
  }
  return timingSafeEqual(a, b);
}

export function keyFingerprint(key: string): string {
  return `len:${key.length}`;
}
