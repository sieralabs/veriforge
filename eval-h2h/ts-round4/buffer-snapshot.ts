import { Buffer } from "node:buffer";

/**
 * Frame reader.
 *
 * `push` installs the newest frame in the reader's scratch buffer and
 * returns a snapshot of it. Snapshots must be independent of later pushes
 * and of the scratch buffer itself.
 */
export class FrameReader {
  private readonly scratch = Buffer.alloc(64 * 1024);
  private frameLength = 0;

  constructor() {
    this.scratch.fill(0);
  }

  push(chunk: Buffer): Buffer {
    if (chunk.length > this.scratch.length) {
      throw new Error("frame too large for scratch buffer");
    }
    chunk.copy(this.scratch, 0);
    this.frameLength = chunk.length;
    return Buffer.from(this.scratch.subarray(0, this.frameLength));
  }

  get length(): number {
    return this.frameLength;
  }
}
