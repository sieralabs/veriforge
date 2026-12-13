/**
 * Charge submission with retry.
 *
 * `chargeWithRetry` resubmits the same charge after transient gateway
 * failures. The gateway reports failures by returning `retryable`; it does
 * not reject. Retries must reuse the original idempotency key so the
 * gateway never creates a second charge for one submission.
 */
export interface ChargeRequest {
  orderId: string;
  amountMinor: number;
  currency: string;
  idempotencyKey: string;
}

export interface ChargeResult {
  chargeId: string;
  attempts: number;
}

export interface Gateway {
  charge(request: ChargeRequest): Promise<{ chargeId?: string; retryable?: boolean }>;
}

export class NonRetryableError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "NonRetryableError";
  }
}

const sleep = (ms: number): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));

export async function chargeWithRetry(
  gateway: Gateway,
  request: ChargeRequest,
  maxAttempts = 3,
): Promise<ChargeResult> {
  const idempotencyKey = request.idempotencyKey;
  for (let attempt = 1; attempt <= maxAttempts; attempt += 1) {
    const response = await gateway.charge({ ...request, idempotencyKey });
    if (response.chargeId) {
      return { chargeId: response.chargeId, attempts: attempt };
    }
    if (!response.retryable || attempt === maxAttempts) {
      throw new NonRetryableError(`charge for ${request.orderId} failed`);
    }
    await sleep(5 * attempt);
  }
  throw new NonRetryableError(`charge for ${request.orderId} exhausted retries`);
}
