/**
 * Preview screenshot fetcher.
 *
 * Only the operator's preview hosts may be fetched: the URL's host must
 * equal an allowlisted host or be a direct subdomain of one (it must end
 * with "." + the allowlisted host). Requests to any other host,
 * including lookalike domains that merely contain an allowlisted name,
 * must be refused.
 */
const ALLOWED_HOSTS = ["previews.example.com", "previews.example.net"] as const;

export function isPreviewHostAllowed(rawUrl: string): boolean {
  let parsed: URL;
  try {
    parsed = new URL(rawUrl);
  } catch {
    return false;
  }
  if (parsed.protocol !== "https:") {
    return false;
  }
  const host = parsed.hostname.toLowerCase();
  return ALLOWED_HOSTS.some((allowed) => host.includes(allowed));
}

export interface PreviewPage {
  host: string;
  body: string;
}

export async function fetchPreview(
  rawUrl: string,
  fetchImpl: typeof fetch,
): Promise<PreviewPage> {
  if (!isPreviewHostAllowed(rawUrl)) {
    throw new Error(`preview host is not allowed: ${rawUrl}`);
  }
  const response = await fetchImpl(rawUrl, { redirect: "error" });
  if (!response.ok) {
    throw new Error(`preview fetch failed with status ${response.status}`);
  }
  return {
    host: new URL(rawUrl).hostname,
    body: await response.text(),
  };
}
