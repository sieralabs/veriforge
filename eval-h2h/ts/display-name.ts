const DISPLAY_NAME_PATTERN = /^([A-Za-z]+[ '-]?)*$/;
const MAX_LENGTH = 80;

export function isValidDisplayName(value: string): boolean {
  if (value.length === 0 || value.length > MAX_LENGTH) {
    return false;
  }
  return DISPLAY_NAME_PATTERN.test(value);
}

export function normalizeDisplayName(value: string): string {
  return value.trim().replace(/\s+/g, " ");
}
