import type { SessionReviewEntry } from './session-reviews'

export const ONBOARDING_STORAGE_KEY = 'veriforge.onboarding.v1'

export type OnboardingMilestone =
  | 'edgeVerified'
  | 'reviewCompleted'
  | 'securityOrSandboxRun'
  | 'githubAppOrCliOpened'

export type OnboardingState = Readonly<{
  edgeVerified: boolean
  reviewCompleted: boolean
  securityOrSandboxRun: boolean
  githubAppOrCliOpened: boolean
  dismissed: boolean
}>

export type SessionMetrics = Readonly<{
  totalReviews: number
  completedReviews: number
  totalFindings: number
  highCriticalFindings: number
  verifiedCitations: number
}>

export type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>

const DEFAULT_STATE: OnboardingState = {
  edgeVerified: false,
  reviewCompleted: false,
  securityOrSandboxRun: false,
  githubAppOrCliOpened: false,
  dismissed: false,
}

let memoryFallbackState: OnboardingState = { ...DEFAULT_STATE }
const authoritativeMemoryStorages = new WeakSet<StorageLike>()
const onboardingListeners = new Set<(state: OnboardingState) => void>()

export function subscribeOnboardingChanges(
  listener: (state: OnboardingState) => void,
): () => void {
  onboardingListeners.add(listener)
  return () => {
    onboardingListeners.delete(listener)
  }
}

function notifyOnboardingListeners(state: OnboardingState): void {
  for (const listener of onboardingListeners) {
    listener(state)
  }
}

function defaultStorage(): StorageLike | undefined {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      return window.localStorage
    }
  } catch {
    // Ignore restricted storage contexts.
  }
  return undefined
}

function normalizeState(raw: unknown): OnboardingState {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ...DEFAULT_STATE }
  }
  const rec = raw as Record<string, unknown>
  return {
    edgeVerified: rec.edgeVerified === true,
    reviewCompleted: rec.reviewCompleted === true,
    securityOrSandboxRun: rec.securityOrSandboxRun === true,
    githubAppOrCliOpened: rec.githubAppOrCliOpened === true,
    dismissed: rec.dismissed === true,
  }
}

export function loadOnboardingState(
  storage: StorageLike | undefined = defaultStorage(),
): OnboardingState {
  if (!storage || authoritativeMemoryStorages.has(storage)) {
    return { ...memoryFallbackState }
  }
  try {
    const raw = storage.getItem(ONBOARDING_STORAGE_KEY)
    if (!raw) {
      memoryFallbackState = { ...DEFAULT_STATE }
      return { ...DEFAULT_STATE }
    }
    const parsed: unknown = JSON.parse(raw)
    const normalized = normalizeState(parsed)
    memoryFallbackState = normalized
    return normalized
  } catch {
    return { ...memoryFallbackState }
  }
}

function saveOnboardingState(
  next: OnboardingState,
  storage: StorageLike | undefined = defaultStorage(),
): OnboardingState {
  memoryFallbackState = next
  if (storage) {
    try {
      storage.setItem(ONBOARDING_STORAGE_KEY, JSON.stringify(next))
      authoritativeMemoryStorages.delete(storage)
    } catch {
      authoritativeMemoryStorages.add(storage)
    }
  }
  notifyOnboardingListeners(next)
  return next
}

export function markOnboardingMilestone(
  milestone: OnboardingMilestone,
  storage: StorageLike | undefined = defaultStorage(),
): OnboardingState {
  const current = loadOnboardingState(storage)
  if (current[milestone]) return current
  return saveOnboardingState({ ...current, [milestone]: true }, storage)
}

export function setOnboardingDismissed(
  dismissed: boolean,
  storage: StorageLike | undefined = defaultStorage(),
): OnboardingState {
  const current = loadOnboardingState(storage)
  if (current.dismissed === dismissed) return current
  return saveOnboardingState({ ...current, dismissed }, storage)
}

export function resetOnboardingState(
  storage: StorageLike | undefined = defaultStorage(),
): void {
  memoryFallbackState = { ...DEFAULT_STATE }
  if (!storage) return
  try {
    storage.removeItem(ONBOARDING_STORAGE_KEY)
    authoritativeMemoryStorages.delete(storage)
  } catch {
    authoritativeMemoryStorages.add(storage)
  }
}

export function effectiveOnboardingState(
  state: OnboardingState,
  sessionEntries: readonly SessionReviewEntry[],
): OnboardingState {
  const hasCompletedSessionReview = sessionEntries.some((entry) => entry.status === 'completed')
  if (!hasCompletedSessionReview || state.reviewCompleted) return state
  return { ...state, reviewCompleted: true }
}

export function onboardingCompletionCount(state: OnboardingState): { done: number; total: number } {
  const flags = [
    state.edgeVerified,
    state.reviewCompleted,
    state.securityOrSandboxRun,
    state.githubAppOrCliOpened,
  ]
  return { done: flags.filter(Boolean).length, total: flags.length }
}

export function computeSessionMetrics(entries: readonly SessionReviewEntry[]): SessionMetrics {
  let completedReviews = 0
  let totalFindings = 0
  let highCriticalFindings = 0
  let verifiedCitations = 0

  for (const entry of entries) {
    if (entry.status === 'completed') completedReviews += 1
    totalFindings += entry.findings_count
    highCriticalFindings += entry.high_critical_count
    verifiedCitations += entry.citations_verified ?? 0
  }

  return {
    totalReviews: entries.length,
    completedReviews,
    totalFindings,
    highCriticalFindings,
    verifiedCitations,
  }
}
