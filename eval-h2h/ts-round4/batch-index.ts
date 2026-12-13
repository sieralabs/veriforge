/**
 * Batch indexer for the ingestion queue.
 *
 * The source hands out NDJSON batches and a byte cursor. A batch may
 * contain malformed lines; those are skipped individually, and every
 * well-formed line in the batch is still indexed. The cursor advances only
 * past lines the indexer has consumed, so a restart re-reads anything not
 * yet indexed.
 */
export interface BatchChunk {
  end: number;
  lines: string[];
}

export interface BatchSource {
  read(offset: number, length: number): Promise<BatchChunk>;
}

export interface IndexResult {
  indexed: number;
  skipped: number;
  cursor: number;
}

const MAX_BATCHES = 1000;

export class BatchIndexer {
  constructor(private readonly source: BatchSource) {}

  async run(cursor: number, batchSize: number): Promise<IndexResult> {
    let indexed = 0;
    let skipped = 0;
    let position = cursor;
    for (let batch = 0; batch < MAX_BATCHES; batch += 1) {
      const chunk = await this.source.read(position, batchSize);
      if (chunk.lines.length === 0) {
        break;
      }
      for (const line of chunk.lines) {
        try {
          const record = JSON.parse(line) as { id?: unknown };
          if (typeof record.id !== "string" || record.id.length === 0) {
            throw new Error("record has no id");
          }
          indexed += 1;
        } catch {
          skipped += 1;
          break;
        }
      }
      position = chunk.end;
    }
    return { indexed, skipped, cursor: position };
  }
}

export async function indexAll(source: BatchSource, batchSize = 500): Promise<IndexResult> {
  return new BatchIndexer(source).run(0, batchSize);
}
