export class DeliveryError extends Error {
  readonly cause?: unknown;
  readonly retryable: boolean;

  constructor(message: string, retryable: boolean, cause?: unknown) {
    super(message);
    this.name = "DeliveryError";
    this.cause = cause;
    this.retryable = retryable;
  }

  static isRetryable(error: unknown): boolean {
    return error instanceof DeliveryError && error.retryable;
  }
}

export interface Receipt {
  readonly orderId: string;
  readonly email: string;
}

export interface ReceiptAck {
  readonly messageId: string;
}

export interface ReceiptTransport {
  send(receipt: Receipt): Promise<ReceiptAck>;
}

function sleep(milliseconds: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, milliseconds));
}

/**
 * Delivers order receipts through a transport that fails transiently.
 * The retry policy classifies failures as DeliveryError, so the loop
 * relies on every transport failure carrying that type.
 */
export class ReceiptClient {
  private readonly transport: ReceiptTransport;
  private readonly maxAttempts: number;

  constructor(transport: ReceiptTransport, maxAttempts = 3) {
    this.transport = transport;
    this.maxAttempts = maxAttempts;
  }

  async deliver(receipt: Receipt): Promise<ReceiptAck> {
    let lastFailure: unknown;
    for (let attempt = 1; attempt <= this.maxAttempts; attempt += 1) {
      try {
        return await this.send(receipt);
      } catch (error) {
        lastFailure = error;
        if (!DeliveryError.isRetryable(error)) {
          break;
        }
        await sleep(50 * 2 ** (attempt - 1));
      }
    }
    throw new DeliveryError("receipt delivery failed", false, lastFailure);
  }

  private async send(receipt: Receipt): Promise<ReceiptAck> {
    try {
      return this.transport.send(receipt);
    } catch (error) {
      throw new DeliveryError("transport rejected the receipt", true, error);
    }
  }
}
