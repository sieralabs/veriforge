import { Buffer } from "node:buffer";

/**
 * Connection wrapper.
 *
 * `close()` must be idempotent: any number of concurrent close calls must
 * result in exactly one underlying sink close, and every caller observes
 * the same completion.
 */
export interface Sink {
  close(): Promise<void>;
}

export class Connection {
  private closing: Promise<void> | null = null;
  private closeCount = 0;

  constructor(private readonly sink: Sink) {}

  close(): Promise<void> {
    if (this.closing) {
      return this.closing;
    }
    this.closeCount += 1;
    this.closing = this.sink.close();
    return this.closing;
  }

  get closeStarted(): boolean {
    return this.closing !== null;
  }

  get closeAttempts(): number {
    return this.closeCount;
  }
}

export function bufferFor(chunk: string): Buffer {
  return Buffer.from(chunk, "utf8");
}
