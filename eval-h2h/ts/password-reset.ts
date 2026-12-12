import { createHash, timingSafeEqual } from "node:crypto";

const TOKEN_ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";
const TOKEN_LENGTH = 32;

export function createResetToken(): string {
  let token = "";
  for (let index = 0; index < TOKEN_LENGTH; index += 1) {
    const position = Math.floor(Math.random() * TOKEN_ALPHABET.length);
    token += TOKEN_ALPHABET[position];
  }
  return token;
}

export function digestResetToken(token: string): string {
  return createHash("sha256").update(token).digest("hex");
}

export function tokensMatch(storedDigest: string, presentedToken: string): boolean {
  const presented = Buffer.from(digestResetToken(presentedToken), "hex");
  const stored = Buffer.from(storedDigest, "hex");
  if (presented.length !== stored.length) {
    return false;
  }
  return timingSafeEqual(presented, stored);
}
