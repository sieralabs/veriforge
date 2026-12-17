import { describe, expect, it } from 'vitest'
import type { OpenReviewResult } from './open-review'
import {
  clearAllSessionReviews,
  clearSessionReviews,
  getSessionReviewsStorageKey,
  loadSessionReviews,
  setActiveReviewStorageUser,
  MAX_SESSION_REVIEWS,
  normalizeSessionReviewEntry,
  SESSION_REVIEWS_STORAGE_KEY,
  sessionReviewFromOpenResult,
  upsertSessionReview,
  type StorageLike,
} from './session-reviews'

function createMemoryStorage(): StorageLike {
  const map = new Map<string, string>()
  return {
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => {
      map.set(key, value)
    },
    removeItem: (key) => {
      map.delete(key)
    },
  }
}

function sampleOpenResult(overrides: Partial<OpenReviewResult> = {}): OpenReviewResult {
  return {
    job_id: 'open-0123456789abcdef01234567',
    status: 'completed',
    findings: [
      { severity: 'high', title: 'SQL injection', file: 'store.go', line: 12, citation_verified: true },
      { severity: 'low', title: 'Unused var', file: 'store.go', line: 20, citation_verified: false },
    ],
    model_status: 'reviewed',
    model: 'muse-ember-1.1',
    repository: 'veriforgeai/veriforge',
    pull_request: 89,
    pull_request_url: 'https://github.com/veriforgeai/veriforge/pull/89',
    commit_sha: 'cb99acc00000',
    mode: 'security',
    files_reviewed: 3,
    truncated: false,
    rate_limit: { limit: 30, remaining: 29, reset_at: '2026-12-16T15:00:00Z' },
    coverage: {
      chunks_total: 1,
      chunks_reviewed: 1,
      chunks_failed: 0,
      files_total: 3,
      files_reviewed: 3,
      complete: true,
      failed_chunks: [],
      citations_verified: 1,
      citations_dropped: 0,
    },
    ...overrides,
  }
}

describe('session-reviews store', () => {
  it('converts a real OpenReviewResult into a SessionReviewEntry accurately', () => {
    const entry = sessionReviewFromOpenResult(sampleOpenResult(), 'pr', '2026-12-16T14:00:00Z')
    expect(entry).toEqual({
      job_id: 'open-0123456789abcdef01234567',
      kind: 'pr',
      repository: 'veriforgeai/veriforge',
      pull_request: 89,
      pull_request_url: 'https://github.com/veriforgeai/veriforge/pull/89',
      mode: 'security',
      status: 'completed',
      findings_count: 2,
      high_critical_count: 1,
      citations_verified: 1,
      model_status: 'reviewed',
      recorded_at: '2026-12-16T14:00:00Z',
    })
  })

  it('upserts, deduplicates by job_id, caps length, and clears cleanly', () => {
    const storage = createMemoryStorage()
    expect(loadSessionReviews(storage)).toEqual([])

    const first = sessionReviewFromOpenResult(
      sampleOpenResult({ job_id: 'open-aaaaaaaaaaaaaaaaaaaaaaaa', status: 'queued', findings: [] }),
      'pr',
      '2026-12-16T14:00:00Z',
    )
    upsertSessionReview(first, storage)
    expect(loadSessionReviews(storage)).toHaveLength(1)

    const updatedFirst = sessionReviewFromOpenResult(
      sampleOpenResult({ job_id: 'open-aaaaaaaaaaaaaaaaaaaaaaaa', status: 'completed' }),
      'pr',
      '2026-12-16T14:01:00Z',
    )
    const afterUpdate = upsertSessionReview(updatedFirst, storage)
    expect(afterUpdate).toHaveLength(1)
    expect(afterUpdate[0]?.status).toBe('completed')

    for (let i = 0; i < MAX_SESSION_REVIEWS + 5; i += 1) {
      const hex = i.toString(16).padStart(24, '0')
      upsertSessionReview(
        sessionReviewFromOpenResult(sampleOpenResult({ job_id: `open-${hex}` }), 'diff'),
        storage,
      )
    }
    expect(loadSessionReviews(storage)).toHaveLength(MAX_SESSION_REVIEWS)

    clearSessionReviews(storage)
    expect(loadSessionReviews(storage)).toEqual([])
  })

  it('ignores malformed or corrupted storage payloads safely', () => {
    const storage = createMemoryStorage()
    storage.setItem(SESSION_REVIEWS_STORAGE_KEY, '{not-json')
    expect(loadSessionReviews(storage)).toEqual([])

    storage.setItem(
      SESSION_REVIEWS_STORAGE_KEY,
      JSON.stringify([
        { job_id: '', kind: 'pr' },
        { job_id: 'open-1', kind: 'invalid', repository: 'a/b', mode: 'review', status: 'completed', findings_count: 0, high_critical_count: 0, recorded_at: '2026-12-16T00:00:00Z' },
        { job_id: 'open-2', kind: 'diff', repository: 'Local diff', mode: 'review', status: 'completed', findings_count: 0, high_critical_count: 0, recorded_at: '2026-12-16T00:00:00Z' },
      ]),
    )
    const loaded = loadSessionReviews(storage)
    expect(loaded).toHaveLength(1)
    expect(loaded[0]?.job_id).toBe('open-2')
  })

  it('rejects negative finding counts in normalizeSessionReviewEntry', () => {
    expect(
      normalizeSessionReviewEntry({
        job_id: 'open-3',
        kind: 'pr',
        repository: 'a/b',
        mode: 'review',
        status: 'completed',
        findings_count: -1,
        high_critical_count: 0,
        recorded_at: '2026-12-16T00:00:00Z',
      }),
    ).toBeUndefined()
  })

  it('retains entries in memory fallback when storage is unavailable', () => {
    clearSessionReviews(undefined)
    const first = sessionReviewFromOpenResult(sampleOpenResult({ job_id: 'open-111111111111111111111111' }), 'pr')
    const second = sessionReviewFromOpenResult(sampleOpenResult({ job_id: 'open-222222222222222222222222' }), 'diff')
    upsertSessionReview(first, undefined)
    const afterSecond = upsertSessionReview(second, undefined)
    expect(afterSecond).toHaveLength(2)
    expect(loadSessionReviews(undefined)).toHaveLength(2)
    clearSessionReviews(undefined)
  })

  it('keeps in-memory state authoritative after failed setItem or removeItem', () => {
    let failWrites = false
    const backing = new Map<string, string>()
    const flakyStorage: StorageLike = {
      getItem: (key) => backing.get(key) ?? null,
      setItem: (key, value) => {
        if (failWrites) throw new Error('quota exceeded')
        backing.set(key, value)
      },
      removeItem: (key) => {
        if (failWrites) throw new Error('storage locked')
        backing.delete(key)
      },
    }

    const first = sessionReviewFromOpenResult(sampleOpenResult({ job_id: 'open-aaaaaaaaaaaaaaaaaaaaaaaa' }), 'pr')
    const second = sessionReviewFromOpenResult(sampleOpenResult({ job_id: 'open-bbbbbbbbbbbbbbbbbbbbbbbb' }), 'diff')
    upsertSessionReview(first, flakyStorage)

    failWrites = true
    upsertSessionReview(second, flakyStorage)
    const loadedAfterFailedWrite = loadSessionReviews(flakyStorage)
    expect(loadedAfterFailedWrite.map((item) => item.job_id)).toEqual([
      'open-bbbbbbbbbbbbbbbbbbbbbbbb',
      'open-aaaaaaaaaaaaaaaaaaaaaaaa',
    ])

    clearSessionReviews(flakyStorage)
    expect(loadSessionReviews(flakyStorage)).toEqual([])
  })

  it('clearAllSessionReviews wipes active-user, legacy unscoped, and multi-user storage keys', () => {
    const map = new Map<string, string>()
    const fullStorage = {
      get length() {
        return map.size
      },
      key: (index: number) => Array.from(map.keys())[index] ?? null,
      getItem: (key: string) => map.get(key) ?? null,
      setItem: (key: string, value: string) => {
        map.set(key, value)
      },
      removeItem: (key: string) => {
        map.delete(key)
      },
    }

    const entryA = sessionReviewFromOpenResult(sampleOpenResult({ job_id: 'open-aaaaaaaaaaaaaaaaaaaaaaaa' }), 'pr')
    const entryB = sessionReviewFromOpenResult(sampleOpenResult({ job_id: 'open-bbbbbbbbbbbbbbbbbbbbbbbb' }), 'diff')
    upsertSessionReview(entryA, fullStorage, undefined)
    setActiveReviewStorageUser('usr_a')
    upsertSessionReview(entryA, fullStorage, 'usr_a')
    upsertSessionReview(entryB, fullStorage, 'usr_b')
    fullStorage.setItem('unrelated.key', 'keep-me')

    expect(map.has(SESSION_REVIEWS_STORAGE_KEY)).toBe(true)
    expect(map.has(getSessionReviewsStorageKey('usr_a'))).toBe(true)
    expect(map.has(getSessionReviewsStorageKey('usr_b'))).toBe(true)

    clearAllSessionReviews(fullStorage)

    expect(map.has(SESSION_REVIEWS_STORAGE_KEY)).toBe(false)
    expect(map.has(getSessionReviewsStorageKey('usr_a'))).toBe(false)
    expect(map.has(getSessionReviewsStorageKey('usr_b'))).toBe(false)
    expect(map.get('unrelated.key')).toBe('keep-me')
    expect(loadSessionReviews(fullStorage, 'usr_a')).toEqual([])
    expect(loadSessionReviews(fullStorage, 'usr_b')).toEqual([])
    setActiveReviewStorageUser(undefined)
  })
})
