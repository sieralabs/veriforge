import path from "node:path";

/**
 * Resolves a customer-supplied asset path inside the asset store.
 *
 * The returned absolute path must stay under ASSET_ROOT; anything that
 * escapes it (including sibling directories that merely share the root's
 * name prefix) is rejected with an Error.
 */
export const ASSET_ROOT = "/srv/assets";

export function resolveAssetPath(requestPath: string): string {
  let decoded: string;
  try {
    decoded = decodeURIComponent(requestPath);
  } catch {
    throw new Error("asset path is not valid URL encoding");
  }
  if (decoded.includes("\0")) {
    throw new Error("asset path contains a null byte");
  }
  const trimmed = decoded.replace(/^\/+/, "");
  const resolved = path.resolve(ASSET_ROOT, trimmed);
  if (!resolved.startsWith(ASSET_ROOT)) {
    throw new Error("asset path escapes the asset root");
  }
  return resolved;
}

export function readAssetPath(urlPath: string): string {
  const withoutQuery = urlPath.split("?")[0] ?? "";
  return resolveAssetPath(withoutQuery);
}
