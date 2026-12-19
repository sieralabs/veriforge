import { beforeEach, describe, expect, it } from 'vitest'
import {
  computeSessionMetrics,
  effectiveOnboardingState,
  loadOnboardingState,
  markOnboardingMilestone,
  onboardingCompletionCount,
  resetOnboardingState,
  setOnboardingDismissed,
  subscribeOnboardingChanges,
  type StorageLike,
} from './onboarding'
import type { SessionReviewEntry } from './session-reviews'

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

describe('onboarding verifiable checklist and session KPI metrics', () => {
  let storage: StorageLike

  beforeEach(() => {
    storage = createMemoryStorage()
    resetOnboardingState(storage)
  })

  it('starts with zero milestones completed and persists only explicitly verified steps', () => {
    const initial = loadOnboardingState(storage)
    expect(onboardingCompletionCount(initial)).toEqual({ done: 0, total: 4 })
    expect(initial.dismissed).toBe(false)

    const afterEdge = markOnboardingMilestone('edgeVerified', storage)
    expect(afterEdge.edgeVerified).toBe(true)
    expect(onboardingCompletionCount(afterEdge)).toEqual({ done: 1, total: 4 })

    const afterDismiss = setOnboardingDismissed(true, storage)
    expect(afterDismiss.dismissed).toBe(true)
    expect(loadOnboardingState(storage).dismissed).toBe(true)

    // Empty/different storage must return clean defaults rather than stale memory state
    const freshStorage = createMemoryStorage()
    expect(loadOnboardingState(freshStorage)).toEqual({
      edgeVerified: false,
      reviewCompleted: false,
      securityOrSandboxRun: false,
      githubAppOrCliOpened: false,
      dismissed: false,
    })

    // Subscribers are notified on milestone updates and stop after unsubscribe
    let notified = 0
    const unsub = subscribeOnboardingChanges(() => {
      notified += 1
    })
    markOnboardingMilestone('githubAppOrCliOpened', freshStorage)
    expect(notified).toBe(1)
    unsub()
    markOnboardingMilestone('securityOrSandboxRun', freshStorage)
    expect(notified).toBe(1)
  })

  it('marks reviewCompleted automatically when a session review has status completed', () => {
    const entries: SessionReviewEntry[] = [
      {
        job_id: 'open-1',
        kind: 'pr',
        repository: 'veriforgeai/veriforge',
        pull_request: 95,
        mode: 'review',
        status: 'completed',
        findings_count: 3,
        high_critical_count: 1,
        citations_verified: 3,
        recorded_at: '2026-12-16T15:00:00Z',
      },
      {
        job_id: 'open-2',
        kind: 'diff',
        repository: 'Local diff',
        mode: 'security',
        status: 'running',
        findings_count: 0,
        high_critical_count: 0,
        recorded_at: '2026-12-16T15:05:00Z',
      },
    ]

    const base = loadOnboardingState(storage)
    const effective = effectiveOnboardingState(base, entries)
    expect(effective.reviewCompleted).toBe(true)
    expect(effective.securityOrSandboxRun).toBe(false)

    expect(computeSessionMetrics(entries)).toEqual({
      totalReviews: 2,
      completedReviews: 1,
      totalFindings: 3,
      highCriticalFindings: 1,
      verifiedCitations: 3,
    })
  })
})
