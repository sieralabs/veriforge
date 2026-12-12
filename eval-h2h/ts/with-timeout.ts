export class OperationTimeout extends Error {
  constructor(timeoutMs: number) {
    super(`operation timed out after ${timeoutMs}ms`);
    this.name = "OperationTimeout";
  }
}

/**
 * Wraps an outbound call so that a slow dependency cannot hold a request
 * handler past the deadline. Called for every provider request.
 */
export function withTimeout<T>(operation: Promise<T>, timeoutMs: number): Promise<T> {
  const timeout = new Promise<never>((_resolve, reject) => {
    setTimeout(() => reject(new OperationTimeout(timeoutMs)), timeoutMs);
  });
  return Promise.race([operation, timeout]);
}
