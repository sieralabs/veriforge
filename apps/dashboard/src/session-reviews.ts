import type { OpenReviewResult, OpenReviewStatus } from './open-review'

export const SESSION_REVIEWS_STORAGE_KEY = 'veriforge.session.reviews.v1'
export const MAX_SESSION_REVIEWS = 20

export type SessionReviewKind = 'pr' | 'diff'

export type SessionReviewEntry = Readonly<{
  job_id: string
  kind: SessionReviewKind
  repository: string
  pull_request?: number
  pull_request_url?: string
  mode: string
  status: OpenReviewStatus
  findings_count: number
  high_critical_count: number
  citations_verified?: number
  model_status?: string
  recorded_at: string
}>

const VALID_STATUSES: ReadonlySet<string> = new Set<OpenReviewStatus>([
  'queued',
  'running',
  'completed',
  'failed',
  'cancelled',
])

const VALID_KINDS: ReadonlySet<string> = new Set<SessionReviewKind>(['pr', 'diff'])

export type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>

function defaultStorage(): StorageLike | undefined {
  try {
    if (typeof window !== 'undefined' && window.sessionStorage) {
      return window.sessionStorage
    }
  } catch {
    // Ignore restricted storage contexts (e.g. sandboxed iframes or privacy mode).
  }
  return undefined
}

function isNonNegativeInt(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0
}

export function normalizeSessionReviewEntry(raw: unknown): SessionReviewEntry | undefined {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const record = raw as Record<string, unknown>
  if (typeof record.job_id !== 'string' || !record.job_id.trim()) return undefined
  if (typeof record.kind !== 'string' || !VALID_KINDS.has(record.kind)) return undefined
  if (typeof record.repository !== 'string') return undefined
  if (typeof record.mode !== 'string' || !record.mode.trim()) return undefined
  if (typeof record.status !== 'string' || !VALID_STATUSES.has(record.status)) return undefined
  if (!isNonNegativeInt(record.findings_count)) return undefined
  if (!isNonNegativeInt(record.high_critical_count)) return undefined
  if (typeof record.recorded_at !== 'string' || !record.recorded_at.trim()) return undefined

  const pullRequest =
    typeof record.pull_request === 'number' && Number.isInteger(record.pull_request) && record.pull_request > 0
      ? record.pull_request
      : undefined
  const pullRequestUrl =
    typeof record.pull_request_url === 'string' && record.pull_request_url.trim()
      ? record.pull_request_url.trim()
      : undefined
  const citationsVerified = isNonNegativeInt(record.citations_verified)
    ? record.citations_verified
    : undefined
  const modelStatus =
    typeof record.model_status === 'string' && record.model_status.trim()
      ? record.model_status.trim()
      : undefined

  return {
    job_id: record.job_id.trim(),
    kind: record.kind as SessionReviewKind,
    repository: record.repository.trim() || 'diff submission',
    ...(pullRequest !== undefined ? { pull_request: pullRequest } : {}),
    ...(pullRequestUrl !== undefined ? { pull_request_url: pullRequestUrl } : {}),
    mode: record.mode.trim(),
    status: record.status as OpenReviewStatus,
    findings_count: record.findings_count,
    high_critical_count: record.high_critical_count,
    ...(citationsVerified !== undefined ? { citations_verified: citationsVerified } : {}),
    ...(modelStatus !== undefined ? { model_status: modelStatus } : {}),
    recorded_at: record.recorded_at.trim(),
  }
}

export function sessionReviewFromOpenResult(
  result: OpenReviewResult,
  kind: SessionReviewKind,
  recordedAt = new Date().toISOString(),
): SessionReviewEntry {
  const highCriticalCount = result.findings.filter(
    (finding) => finding.severity === 'critical' || finding.severity === 'high',
  ).length
  const citationsVerified =
    result.coverage?.citations_verified ??
    result.findings.filter((finding) => finding.citation_verified === true).length
  return {
    job_id: result.job_id,
    kind,
    repository: result.repository?.trim() || (kind === 'diff' ? 'Local diff' : 'GitHub PR'),
    ...(result.pull_request !== undefined ? { pull_request: result.pull_request } : {}),
    ...(result.pull_request_url ? { pull_request_url: result.pull_request_url } : {}),
    mode: result.mode || 'review',
    status: result.status,
    findings_count: result.findings.length,
    high_critical_count: highCriticalCount,
    ...(citationsVerified >= 0 ? { citations_verified: citationsVerified } : {}),
    ...(result.model_status ? { model_status: result.model_status } : {}),
    recorded_at: recordedAt,
  }
}

let memoryFallbackEntries: SessionReviewEntry[] = []
const authoritativeMemoryStorages = new WeakSet<StorageLike>()

export function loadSessionReviews(storage: StorageLike | undefined = defaultStorage()): SessionReviewEntry[] {
  if (!storage || authoritativeMemoryStorages.has(storage)) return [...memoryFallbackEntries]
  try {
    const raw = storage.getItem(SESSION_REVIEWS_STORAGE_KEY)
    if (!raw) return [...memoryFallbackEntries]
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const entries: SessionReviewEntry[] = []
    const seen = new Set<string>()
    for (const item of parsed) {
      const normalized = normalizeSessionReviewEntry(item)
      if (!normalized || seen.has(normalized.job_id)) continue
      seen.add(normalized.job_id)
      entries.push(normalized)
      if (entries.length >= MAX_SESSION_REVIEWS) break
    }
    memoryFallbackEntries = entries
    return entries
  } catch {
    return [...memoryFallbackEntries]
  }
}

export function upsertSessionReview(
  entry: SessionReviewEntry,
  storage: StorageLike | undefined = defaultStorage(),
): SessionReviewEntry[] {
  const existing = loadSessionReviews(storage)
  const next = [entry, ...existing.filter((item) => item.job_id !== entry.job_id)].slice(
    0,
    MAX_SESSION_REVIEWS,
  )
  memoryFallbackEntries = next
  if (storage) {
    try {
      storage.setItem(SESSION_REVIEWS_STORAGE_KEY, JSON.stringify(next))
      authoritativeMemoryStorages.delete(storage)
    } catch {
      // Keep in-memory fallback authoritative when sessionStorage rejects writes.
      authoritativeMemoryStorages.add(storage)
    }
  }
  return next
}

export function clearSessionReviews(storage: StorageLike | undefined = defaultStorage()): void {
  memoryFallbackEntries = []
  if (!storage) return
  try {
    storage.removeItem(SESSION_REVIEWS_STORAGE_KEY)
    authoritativeMemoryStorages.delete(storage)
  } catch {
    // Keep cleared in-memory state authoritative if removal fails.
    authoritativeMemoryStorages.add(storage)
  }
}
