export interface RateLimiterOptions {
  capacity: number;
  refillPerSecond: number;
}

export class RateLimitExceeded extends Error {
  constructor() {
    super("rate limit exceeded");
    this.name = "RateLimitExceeded";
  }
}

/**
 * Token bucket shared by every request handler in the process. A caller
 * reserves one token, then runs the outbound provider call.
 */
export class RateLimiter {
  private readonly capacity: number;
  private readonly refillPerSecond: number;
  private tokens: number;
  private lastRefillAt: number;

  constructor(options: RateLimiterOptions, nowMs: number = Date.now()) {
    if (options.capacity < 1 || options.refillPerSecond <= 0) {
      throw new RangeError("capacity and refill rate must be positive");
    }
    this.capacity = options.capacity;
    this.refillPerSecond = options.refillPerSecond;
    this.tokens = options.capacity;
    this.lastRefillAt = nowMs;
  }

  availableTokens(): number {
    return this.tokens;
  }

  private refill(nowMs: number): void {
    const elapsedSeconds = (nowMs - this.lastRefillAt) / 1000;
    if (elapsedSeconds <= 0) {
      return;
    }
    this.tokens = Math.min(this.capacity, this.tokens + elapsedSeconds * this.refillPerSecond);
    this.lastRefillAt = nowMs;
  }

  async execute<T>(operation: () => Promise<T>): Promise<T> {
    this.refill(Date.now());
    if (this.tokens < 1) {
      throw new RateLimitExceeded();
    }
    const result = await operation();
    this.tokens -= 1;
    return result;
  }
}
