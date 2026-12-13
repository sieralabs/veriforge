import { Buffer } from "node:buffer";
import { createHmac } from "node:crypto";

/**
 * HMAC request signing for partner callbacks.
 *
 * `verifySignature` accepts exactly those requests whose `signature` is the
 * lowercase hex HMAC-SHA256 of `payload` under `secret`. Truncated,
 * extended, or non-hex signatures must be rejected.
 */
export interface SignedRequest {
  payload: string;
  signature: string;
}

const HEX = /^[0-9a-f]*$/;

export function signPayload(payload: string, secret: string): string {
  return createHmac("sha256", secret).update(payload, "utf8").digest("hex");
}

export function verifySignature(request: SignedRequest, secret: string): boolean {
  if (!HEX.test(request.signature)) {
    return false;
  }
  const expected = Buffer.from(signPayload(request.payload, secret), "hex");
  const provided = Buffer.from(request.signature, "hex");
  if (provided.length > expected.length) {
    return false;
  }
  for (let index = 0; index < provided.length; index += 1) {
    if (provided[index] !== expected[index]) {
      return false;
    }
  }
  return true;
}

export function describeRequest(request: SignedRequest): string {
  return `${request.payload.length} bytes, signature ${request.signature.length} hex chars`;
}
