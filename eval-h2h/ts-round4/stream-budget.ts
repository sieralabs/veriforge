import { Buffer } from "node:buffer";

/**
 * Bounded body reader for the webhook receiver.
 *
 * `readCapped` consumes at most `maxBytes` from the upstream reader. When
 * the body is larger than the cap the result is truncated, and the
 * function must cancel the upstream stream before returning so the
 * sender's connection is not left open.
 */
export interface ByteChunk {
  done: boolean;
  value?: Uint8Array;
}

export interface ByteReader {
  read(): Promise<ByteChunk>;
  cancel(reason?: string): Promise<void>;
  releaseLock(): void;
}

export interface CappedRead {
  data: Buffer;
  truncated: boolean;
}

export async function readCapped(reader: ByteReader, maxBytes: number): Promise<CappedRead> {
  const parts: Buffer[] = [];
  let total = 0;
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) {
        break;
      }
      if (!chunk.value) {
        continue;
      }
      const remaining = maxBytes - total;
      if (remaining <= 0) {
        return { data: Buffer.concat(parts), truncated: true };
      }
      if (chunk.value.byteLength > remaining) {
        parts.push(Buffer.from(chunk.value.subarray(0, remaining)));
        return { data: Buffer.concat(parts), truncated: true };
      }
      parts.push(Buffer.from(chunk.value));
      total += chunk.value.byteLength;
    }
    return { data: Buffer.concat(parts), truncated: false };
  } finally {
    reader.releaseLock();
  }
}
