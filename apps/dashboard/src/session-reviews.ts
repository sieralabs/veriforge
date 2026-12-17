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

let activeReviewStorageUserId: string | undefined

export function getSessionReviewsStorageKey(userId?: string): string {
  const effective = (userId !== undefined ? userId : activeReviewStorageUserId)?.trim()
  return effective ? `${SESSION_REVIEWS_STORAGE_KEY}.${effective}` : SESSION_REVIEWS_STORAGE_KEY
}

export function getActiveReviewStorageUser(): string | undefined {
  return activeReviewStorageUserId
}

export function setActiveReviewStorageUser(userId?: string): void {
  const normalized = userId?.trim() || undefined
  if (normalized === activeReviewStorageUserId) return
  if (activeReviewStorageUserId) {
    memoryFallbackByKey.delete(getSessionReviewsStorageKey(activeReviewStorageUserId))
  }
  activeReviewStorageUserId = normalized
}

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

const memoryFallbackByKey = new Map<string, SessionReviewEntry[]>()
const authoritativeMemoryByStorage = new WeakMap<StorageLike, Set<string>>()

function isAuthoritativeMemory(storage: StorageLike, key: string): boolean {
  return authoritativeMemoryByStorage.get(storage)?.has(key) ?? false
}

function markAuthoritativeMemory(storage: StorageLike, key: string): void {
  let set = authoritativeMemoryByStorage.get(storage)
  if (!set) {
    set = new Set<string>()
    authoritativeMemoryByStorage.set(storage, set)
  }
  set.add(key)
}

function unmarkAuthoritativeMemory(storage: StorageLike, key: string): void {
  authoritativeMemoryByStorage.get(storage)?.delete(key)
}

export function loadSessionReviews(
  storage: StorageLike | undefined = defaultStorage(),
  userId?: string,
): SessionReviewEntry[] {
  const storageKey = getSessionReviewsStorageKey(userId)
  const fallback = memoryFallbackByKey.get(storageKey) ?? []
  if (!storage || isAuthoritativeMemory(storage, storageKey)) return [...fallback]
  try {
    const raw = storage.getItem(storageKey)
    if (!raw) return [...fallback]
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
    memoryFallbackByKey.set(storageKey, entries)
    return [...entries]
  } catch {
    return [...fallback]
  }
}

export function upsertSessionReview(
  entry: SessionReviewEntry,
  storage: StorageLike | undefined = defaultStorage(),
  userId?: string,
): SessionReviewEntry[] {
  const storageKey = getSessionReviewsStorageKey(userId)
  const existing = loadSessionReviews(storage, userId)
  const next = [entry, ...existing.filter((item) => item.job_id !== entry.job_id)].slice(
    0,
    MAX_SESSION_REVIEWS,
  )
  memoryFallbackByKey.set(storageKey, next)
  if (storage) {
    try {
      storage.setItem(storageKey, JSON.stringify(next))
      unmarkAuthoritativeMemory(storage, storageKey)
    } catch {
      // Keep in-memory fallback authoritative when sessionStorage rejects writes.
      markAuthoritativeMemory(storage, storageKey)
    }
  }
  return next
}

export function clearSessionReviews(
  storage: StorageLike | undefined = defaultStorage(),
  userId?: string,
): void {
  const storageKey = getSessionReviewsStorageKey(userId)
  memoryFallbackByKey.set(storageKey, [])
  if (!storage) return
  try {
    storage.removeItem(storageKey)
    unmarkAuthoritativeMemory(storage, storageKey)
  } catch {
    // Keep cleared in-memory state authoritative if removal fails.
    markAuthoritativeMemory(storage, storageKey)
  }
}
export function clearAllSessionReviews(
  storage: StorageLike | undefined = defaultStorage(),
): void {
  const keys = new Set<string>([SESSION_REVIEWS_STORAGE_KEY])
  if (activeReviewStorageUserId) {
    keys.add(getSessionReviewsStorageKey(activeReviewStorageUserId))
  }
  for (const key of memoryFallbackByKey.keys()) {
    keys.add(key)
  }
  if (storage) {
    const maybeFullStorage = storage as Partial<Storage>
    try {
      if (typeof maybeFullStorage.length === 'number' && typeof maybeFullStorage.key === 'function') {
        for (let i = 0; i < maybeFullStorage.length; i += 1) {
          const key = maybeFullStorage.key(i)
          if (
            key &&
            (key === SESSION_REVIEWS_STORAGE_KEY || key.startsWith(`${SESSION_REVIEWS_STORAGE_KEY}.`))
          ) {
            keys.add(key)
          }
        }
      }
    } catch {
      // Ignore storage enumeration errors; explicit keys above are still cleared.
    }
  }

  for (const key of keys) {
    if (!storage) {
      memoryFallbackByKey.delete(key)
      continue
    }
    try {
      storage.removeItem(key)
      memoryFallbackByKey.delete(key)
      unmarkAuthoritativeMemory(storage, key)
    } catch {
      memoryFallbackByKey.set(key, [])
      markAuthoritativeMemory(storage, key)
    }
  }
}
