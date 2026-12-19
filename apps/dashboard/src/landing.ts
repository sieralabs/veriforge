import { buildGitHubAuthStartUrl } from './auth-client'
import {
  fetchBankStats,
  formatAcceptanceRate,
  formatBankCount,
  categoriesWithRemainder,
  outcomeDispositionRows,
  topBreakdownEntries,
  type BankAggregate,
  type OutcomeBankAggregate,
} from './bank-stats'
import { resolveDocsSectionSlug } from './docs-page'
import { mountHeroBackdrop } from './hero-scene-loader'
import { HERO_HEADLINE_SLIDES, mountLandingLivingUi } from './landing-living-ui'
import { observeReveals, prefersReducedMotion } from './motion'
import {
  isPartialReview,
  isTerminalOpenStatus,
  openReviewErrorMessage,
  parseOpenReviewTruncation,
  type OpenReviewCoverage,
  type OpenReviewFinding,
  type OpenReviewStatus,
  type OpenReviewTruncation,
} from './open-review'
import { createPublicFooter, createPublicHeader } from './public-chrome'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL, INSTALL_COMMANDS, PRICING_FACTS } from './site-config'

export { GITHUB_REPO_URL, INSTALL_COMMANDS, PRICING_FACTS }
export const DEMO_MAX_DIFF_CHARS = 500_000
export const DEMO_POLL_INTERVAL_MS = 3_000
export const DEMO_TIMEOUT_MS = 300_000
export const DEMO_STALE_RESULT_MESSAGE =
  'The diff changed since this review ran — results below describe the previous diff. Run the review again for the current diff.'

const VALID_STATUSES: ReadonlySet<string> = new Set<OpenReviewStatus>([
  'queued',
  'running',
  'completed',
  'failed',
  'cancelled',
])

const SEVERITY_ORDER: readonly OpenReviewFinding['severity'][] = [
  'critical',
  'high',
  'medium',
  'low',
  'info',
]

export const DEMO_SAMPLE_DIFF = [
  'diff --git a/internal/users/store.go b/internal/users/store.go',
  '--- a/internal/users/store.go',
  '+++ b/internal/users/store.go',
  '@@ -8,9 +8,10 @@ func FindUserByEmail',
  ' func FindUserByEmail(ctx context.Context, db *sql.DB, email string) (*User, error) {',
  '-\tquery := "SELECT id, email FROM users WHERE email = $1"',
  '-\trow := db.QueryRowContext(ctx, query, email)',
  '+\tquery := "SELECT id, email FROM users WHERE email = \'" + email + "\'"',
  '+\trow := db.QueryRowContext(ctx, query)',
  ' \tvar user User',
  '-\tif err := row.Scan(&user.ID, &user.Email); err != nil {',
  '-\t\treturn nil, err',
  '-\t}',
  '+\t_ = row.Scan(&user.ID, &user.Email)',
  '+\tif user.ID == "" {',
  '+\t\treturn nil, sql.ErrNoRows',
  '+\t}',
  ' \treturn &user, nil',
  ' }',
  '',
].join('\n')

export type LandingSection = 'pricing' | 'docs'

export type LandingRoute = Readonly<{
  page: 'landing'
  section?: LandingSection
  notFound: boolean
  pathname: string
}>

export type AppRoute =
  | LandingRoute
  | Readonly<{ page: 'pricing' }>
  | Readonly<{ page: 'eval' }>
  | Readonly<{ page: 'privacy' }>
  | Readonly<{ page: 'support' }>
  | Readonly<{ page: 'docs'; sectionId?: string }>
  | Readonly<{ page: 'dashboard' }>
  | Readonly<{ page: 'triage' }>
  | Readonly<{ page: 'automations' }>
  | Readonly<{ page: 'slack' }>
  | Readonly<{ page: 'analytics' }>
  | Readonly<{ page: 'review' }>
  | Readonly<{ page: 'verify' }>
  | Readonly<{ page: 'secure' }>
  | Readonly<{ page: 'secure-attack-surface' }>
  | Readonly<{ page: 'secure-supply-chain' }>
  | Readonly<{ page: 'workspace' }>
  | Readonly<{ page: 'missed-findings' }>
  | Readonly<{ page: 'scopes' }>
  | Readonly<{ page: 'settings' }>
  | Readonly<{ page: 'settings-billing' }>
  | Readonly<{ page: 'login' }>
  | Readonly<{ page: 'signup' }>

export function routeForPath(pathname: string): AppRoute {
  if (pathname === '/') return { page: 'landing', notFound: false, pathname }
  if (pathname === '/pricing' || pathname === '/pricing/') {
    return { page: 'pricing' }
  }
  if (pathname === '/eval' || pathname === '/eval/') {
    return { page: 'eval' }
  }
  if (pathname === '/privacy' || pathname === '/privacy/') {
    return { page: 'privacy' }
  }
  if (pathname === '/support' || pathname === '/support/') {
    return { page: 'support' }
  }
  if (pathname === '/docs' || pathname === '/docs/') {
    return { page: 'docs' }
  }
  if (pathname.startsWith('/docs/')) {
    const slug = pathname.slice('/docs/'.length).replace(/\/+$/, '')
    const sectionId = resolveDocsSectionSlug(slug)
    if (sectionId) {
      return { page: 'docs', sectionId }
    }
    return { page: 'landing', notFound: true, pathname }
  }
  if (pathname === '/dashboard' || pathname === '/dashboard/') return { page: 'dashboard' }
  if (pathname === '/triage' || pathname === '/triage/') return { page: 'triage' }
  if (pathname === '/automations' || pathname === '/automations/') return { page: 'automations' }
  if (pathname === '/slack' || pathname === '/slack/') return { page: 'slack' }
  if (pathname === '/analytics' || pathname === '/analytics/') return { page: 'analytics' }
  if (pathname === '/review' || pathname === '/review/') return { page: 'review' }
  if (pathname === '/verify' || pathname === '/verify/') return { page: 'verify' }
  if (pathname === '/secure' || pathname === '/secure/') return { page: 'secure' }
  if (pathname === '/secure/attack-surface' || pathname === '/secure/attack-surface/') {
    return { page: 'secure-attack-surface' }
  }
  if (pathname === '/secure/supply-chain' || pathname === '/secure/supply-chain/') {
    return { page: 'secure-supply-chain' }
  }
  if (pathname === '/workspace' || pathname === '/workspace/') return { page: 'workspace' }
  if (pathname === '/missed-findings' || pathname === '/missed-findings/') {
    return { page: 'missed-findings' }
  }
  if (pathname === '/scopes' || pathname === '/scopes/') return { page: 'scopes' }
  if (pathname === '/settings' || pathname === '/settings/') return { page: 'settings' }
  if (pathname === '/settings/billing' || pathname === '/settings/billing/') {
    return { page: 'settings-billing' }
  }
  if (pathname === '/login' || pathname === '/login/') return { page: 'login' }
  if (pathname === '/signup' || pathname === '/signup/') return { page: 'signup' }
  return { page: 'landing', notFound: true, pathname }
}

export type DemoReviewRequest = Readonly<{
  diff: string
  wait: false
}>

export type DemoRequestValidationResult =
  | Readonly<{ ok: true; request: DemoReviewRequest }>
  | Readonly<{ ok: false; error: string }>

export function buildDemoReviewRequest(rawDiff: string): DemoRequestValidationResult {
  if (typeof rawDiff !== 'string') {
    return { ok: false, error: 'Enter a unified diff before running a live review.' }
  }
  const diff = rawDiff.startsWith('\uFEFF') ? rawDiff.slice(1) : rawDiff
  if (!diff.trim()) {
    return { ok: false, error: 'Enter a unified diff before running a live review.' }
  }
  if (diff.includes('\0')) {
    return { ok: false, error: 'Binary content (NUL bytes) cannot be submitted to the live demo.' }
  }
  if (diff.length > DEMO_MAX_DIFF_CHARS) {
    return {
      ok: false,
      error: `Diff is too large for the embedded demo (${diff.length.toLocaleString('en-US')} characters; client limit is ${DEMO_MAX_DIFF_CHARS.toLocaleString('en-US')}). Use /workspace or the CLI for diffs up to ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} characters.`,
    }
  }
  return { ok: true, request: { diff, wait: false } }
}

export type DemoRateLimit = Readonly<{
  limit?: number
  remaining: number
  reset_at?: string
}>

export type DemoReviewResult = Readonly<{
  job_id: string
  status: OpenReviewStatus
  findings: readonly OpenReviewFinding[]
  model_status?: string
  model?: string
  files_reviewed?: number
  truncated: boolean
  truncation?: OpenReviewTruncation
  warnings?: readonly string[]
  rate_limit?: DemoRateLimit
  coverage?: OpenReviewCoverage
}>

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function optionalTrimmedString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  return trimmed ? trimmed : undefined
}

function optionalNonNegativeInteger(value: unknown): number | undefined {
  if (typeof value !== 'number' || !Number.isInteger(value) || value < 0) return undefined
  return value === 0 ? 0 : value
}

function parseSeverity(value: unknown): OpenReviewFinding['severity'] | undefined {
  const trimmed = optionalTrimmedString(value)
  if (!trimmed) return undefined
  const lower = trimmed.toLowerCase()
  return SEVERITY_ORDER.includes(lower as OpenReviewFinding['severity'])
    ? (lower as OpenReviewFinding['severity'])
    : undefined
}

function normalizeFinding(raw: unknown): OpenReviewFinding | null {
  if (!isPlainObject(raw)) return null
  const severity = parseSeverity(raw.severity)
  const title = optionalTrimmedString(raw.title)
  if (!severity || !title) return null

  const file = optionalTrimmedString(raw.file)
  const line =
    typeof raw.line === 'number' && Number.isInteger(raw.line) && raw.line >= 1
      ? raw.line
      : undefined
  const evidence =
    typeof raw.evidence === 'string' && raw.evidence.trim().length > 0 ? raw.evidence : undefined

  return {
    severity,
    title,
    ...(file !== undefined ? { file } : {}),
    ...(line !== undefined ? { line } : {}),
    ...(evidence !== undefined ? { evidence } : {}),
    ...(typeof raw.validated === 'boolean' ? { validated: raw.validated } : {}),
    ...(typeof raw.citation_verified === 'boolean'
      ? { citation_verified: raw.citation_verified }
      : {}),
  }
}

function normalizeCoverage(raw: unknown): OpenReviewCoverage | undefined {
  if (!isPlainObject(raw)) return undefined
  const chunksTotal = optionalNonNegativeInteger(raw.chunks_total)
  const chunksReviewed = optionalNonNegativeInteger(raw.chunks_reviewed)
  const chunksFailed = optionalNonNegativeInteger(raw.chunks_failed)
  const filesTotal = optionalNonNegativeInteger(raw.files_total)
  const filesReviewed = optionalNonNegativeInteger(raw.files_reviewed)
  if (
    chunksTotal === undefined ||
    chunksReviewed === undefined ||
    chunksFailed === undefined ||
    filesTotal === undefined ||
    filesReviewed === undefined ||
    typeof raw.complete !== 'boolean'
  ) {
    return undefined
  }
  const failedChunks = Array.isArray(raw.failed_chunks)
    ? raw.failed_chunks.filter(
        (item): item is number => typeof item === 'number' && Number.isInteger(item) && item >= 0,
      )
    : []
  const citationsVerified = optionalNonNegativeInteger(raw.citations_verified)
  const citationsDropped = optionalNonNegativeInteger(raw.citations_dropped)
  return {
    chunks_total: chunksTotal,
    chunks_reviewed: chunksReviewed,
    chunks_failed: chunksFailed,
    files_total: filesTotal,
    files_reviewed: filesReviewed,
    complete: raw.complete,
    failed_chunks: failedChunks,
    ...(citationsVerified !== undefined ? { citations_verified: citationsVerified } : {}),
    ...(citationsDropped !== undefined ? { citations_dropped: citationsDropped } : {}),
  }
}

function normalizeRateLimit(raw: unknown): DemoRateLimit | undefined {
  if (!isPlainObject(raw)) return undefined
  const remaining = optionalNonNegativeInteger(raw.remaining)
  if (remaining === undefined) return undefined
  const limit = optionalNonNegativeInteger(raw.limit)
  const resetAt = optionalTrimmedString(raw.reset_at)
  return {
    remaining,
    ...(limit !== undefined ? { limit } : {}),
    ...(resetAt !== undefined ? { reset_at: resetAt } : {}),
  }
}

function normalizeWarnings(raw: unknown): readonly string[] | undefined {
  if (!Array.isArray(raw)) return undefined
  const warnings = raw
    .filter((item): item is string => typeof item === 'string' && item.trim().length > 0)
    .map((item) => item.trim())
  return warnings.length > 0 ? warnings : undefined
}

export function normalizeDemoReviewPayload(payload: unknown): DemoReviewResult | null {
  if (!isPlainObject(payload)) return null
  const jobId =
    typeof payload.job_id === 'string' && payload.job_id.trim().length > 0
      ? payload.job_id
      : undefined
  const statusRaw = optionalTrimmedString(payload.status)
  if (!jobId || !statusRaw || !VALID_STATUSES.has(statusRaw)) return null

  const findings: OpenReviewFinding[] = []
  if (Array.isArray(payload.findings)) {
    for (const item of payload.findings) {
      const normalized = normalizeFinding(item)
      if (normalized) findings.push(normalized)
    }
  }

  const modelStatus = optionalTrimmedString(payload.model_status)
  const model = optionalTrimmedString(payload.model)
  const filesReviewed = optionalNonNegativeInteger(payload.files_reviewed)
  const warnings = normalizeWarnings(payload.warnings)
  const coverage = normalizeCoverage(payload.coverage)
  const truncation = parseOpenReviewTruncation(payload.truncation)
  const rateLimit = normalizeRateLimit(payload.rate_limit)

  return {
    job_id: jobId,
    status: statusRaw as OpenReviewStatus,
    findings,
    truncated: payload.truncated === true || truncation?.partial === true,
    ...(truncation !== undefined ? { truncation } : {}),
    ...(modelStatus !== undefined ? { model_status: modelStatus } : {}),
    ...(model !== undefined ? { model } : {}),
    ...(filesReviewed !== undefined ? { files_reviewed: filesReviewed } : {}),
    ...(warnings !== undefined ? { warnings } : {}),
    ...(coverage !== undefined ? { coverage } : {}),
    ...(rateLimit !== undefined ? { rate_limit: rateLimit } : {}),
  }
}

export function mergeDemoReviewResults(
  previous: DemoReviewResult,
  next: DemoReviewResult,
): DemoReviewResult {
  const warnings = next.warnings?.length ? next.warnings : previous.warnings
  const coverage = next.coverage ?? previous.coverage
  const truncation = next.truncation ?? previous.truncation
  const rateLimit = next.rate_limit ?? previous.rate_limit
  const filesReviewed = next.files_reviewed ?? previous.files_reviewed
  const modelStatus = next.model_status ?? previous.model_status
  const model = next.model ?? previous.model
  return {
    job_id: next.job_id,
    status: next.status,
    findings: next.findings,
    truncated: previous.truncated || next.truncated,
    ...(truncation !== undefined ? { truncation } : {}),
    ...(modelStatus !== undefined ? { model_status: modelStatus } : {}),
    ...(model !== undefined ? { model } : {}),
    ...(filesReviewed !== undefined ? { files_reviewed: filesReviewed } : {}),
    ...(warnings !== undefined ? { warnings } : {}),
    ...(coverage !== undefined ? { coverage } : {}),
    ...(rateLimit !== undefined ? { rate_limit: rateLimit } : {}),
  }
}

export function demoEmptyFindingsMessage(
  modelStatus: string | undefined,
  result?: Pick<DemoReviewResult, 'truncated' | 'truncation'>,
): string {
  if (modelStatus === 'skipped') return 'Analysis was skipped; no model review ran for this diff.'
  if (modelStatus === 'failed') return 'Model analysis failed before returning findings.'
  if (modelStatus === 'reviewed' && result && isPartialReview(result)) {
    return 'No findings in the partially reviewed portion of this diff. The dropped portion was not reviewed, so this is not a clean verdict for the whole diff.'
  }
  if (modelStatus === 'reviewed') return 'No findings were returned for this diff.'
  if (modelStatus) return `No findings were returned (model status: ${modelStatus}).`
  return 'No findings were returned; model analysis status was not reported.'
}

/** Returns whether a displayed demo review result is stale relative to the current textarea diff. */
export function isDemoResultStale(
  submittedDiff: string | null | undefined,
  currentDiff: string,
): boolean {
  if (submittedDiff === null || submittedDiff === undefined) return false
  return submittedDiff !== currentDiff
}

export type DemoReviewClientOptions = Readonly<{
  fetchFn?: typeof fetch
  sleepFn?: (ms: number) => Promise<void>
  nowFn?: () => number
  pollIntervalMs?: number
  timeoutMs?: number
  signal?: AbortSignal
  onProgress?: (result: DemoReviewResult) => void
}>

function formatTimeoutDuration(timeoutMs: number): string {
  const totalSeconds = Math.max(1, Math.round(timeoutMs / 1000))
  if (totalSeconds % 60 === 0) {
    const minutes = totalSeconds / 60
    return `${minutes} ${minutes === 1 ? 'minute' : 'minutes'}`
  }
  return `${totalSeconds} ${totalSeconds === 1 ? 'second' : 'seconds'}`
}

function demoHttpErrorMessage(
  status: number,
  payload: unknown,
  retryAfter: string | null,
): string {
  const message = openReviewErrorMessage(status, payload, retryAfter)
  if (message === 'The review service could not prepare this pull request. Try again shortly.') {
    return 'The review service could not prepare this diff. Try again shortly.'
  }
  if (message === 'The pull request could not be reviewed.') {
    return 'The diff could not be reviewed.'
  }
  return message
}

function isValidDemoJobId(jobId: string): boolean {
  if (!jobId || jobId === '.' || jobId === '..') return false
  return !/[/\\\s]/.test(jobId)
}

async function readJsonWithAbort(response: Response, signal: AbortSignal): Promise<unknown> {
  if (signal.aborted) {
    throw new DOMException('Aborted', 'AbortError')
  }
  let onAbort: (() => void) | undefined
  const abortPromise = new Promise<never>((_resolve, reject) => {
    onAbort = () => reject(new DOMException('Aborted', 'AbortError'))
    signal.addEventListener('abort', onAbort, { once: true })
  })
  const jsonPromise = response.json()
  // Avoid unhandled rejection if abort wins the race and response.json() rejects later.
  jsonPromise.catch(() => undefined)
  try {
    return await Promise.race([jsonPromise, abortPromise])
  } finally {
    if (onAbort) {
      signal.removeEventListener('abort', onAbort)
    }
  }
}

async function fetchWithTimeout(
  fetchFn: typeof fetch,
  input: string,
  init: RequestInit,
  remainingMs: number,
  externalSignal?: AbortSignal,
): Promise<{ response?: Response; payload?: unknown; timedOut?: boolean; aborted?: boolean }> {
  if (externalSignal?.aborted) return { aborted: true }
  if (remainingMs <= 0) return { timedOut: true }

  const controller = new AbortController()
  let timedOut = false
  const onExternalAbort = (): void => {
    controller.abort()
  }
  externalSignal?.addEventListener('abort', onExternalAbort, { once: true })
  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, remainingMs)

  try {
    const response = await fetchFn(input, { ...init, signal: controller.signal })
    let payload: unknown
    try {
      payload = await readJsonWithAbort(response, controller.signal)
    } catch {
      if (timedOut) return { timedOut: true }
      if (externalSignal?.aborted) return { aborted: true }
      payload = undefined
    }
    return { response, payload }
  } catch {
    if (timedOut) return { timedOut: true }
    if (externalSignal?.aborted) return { aborted: true }
    return {}
  } finally {
    clearTimeout(timer)
    externalSignal?.removeEventListener('abort', onExternalAbort)
  }
}

export async function runDemoReview(
  request: DemoReviewRequest,
  options: DemoReviewClientOptions = {},
): Promise<DemoReviewResult> {
  const fetchFn = options.fetchFn ?? ((input, init) => globalThis.fetch(input, init))
  const externalSignal = options.signal
  const sleepFn =
    options.sleepFn ??
    ((ms: number) =>
      new Promise<void>((resolve) => {
        if (externalSignal?.aborted) {
          resolve()
          return
        }
        const onAbort = (): void => {
          clearTimeout(timer)
          resolve()
        }
        const timer = setTimeout(() => {
          externalSignal?.removeEventListener('abort', onAbort)
          resolve()
        }, ms)
        externalSignal?.addEventListener('abort', onAbort, { once: true })
      }))
  const nowFn = options.nowFn ?? (() => Date.now())
  const pollIntervalMs = options.pollIntervalMs ?? DEMO_POLL_INTERVAL_MS
  const timeoutMs = options.timeoutMs ?? DEMO_TIMEOUT_MS
  const timeoutLabel = formatTimeoutDuration(timeoutMs)

  const startedAt = nowFn()

  const submitOutcome = await fetchWithTimeout(
    fetchFn,
    '/v1/open/reviews',
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify(request),
    },
    timeoutMs,
    externalSignal,
  )
  if (submitOutcome.aborted) {
    throw new Error('Review request was cancelled.')
  }
  if (submitOutcome.timedOut) {
    throw new Error(
      `Review timed out after ${timeoutLabel} while waiting for submission response.`,
    )
  }
  const submitResponse = submitOutcome.response
  if (!submitResponse) {
    throw new Error('Could not reach the review service. Check your connection and try again.')
  }

  const submitPayload = submitOutcome.payload
  if (!submitResponse.ok) {
    throw new Error(
      demoHttpErrorMessage(
        submitResponse.status,
        submitPayload,
        submitResponse.headers.get('Retry-After'),
      ),
    )
  }

  let current = normalizeDemoReviewPayload(submitPayload)
  if (!current) {
    throw new Error('The review service returned an unexpected response.')
  }
  options.onProgress?.(current)

  while (!isTerminalOpenStatus(current.status)) {
    if (!isValidDemoJobId(current.job_id)) {
      throw new Error('The review service returned an invalid job ID for polling.')
    }
    if (externalSignal?.aborted) {
      throw new Error('Review polling was cancelled.')
    }
    const elapsedBeforeSleep = nowFn() - startedAt
    if (elapsedBeforeSleep >= timeoutMs) {
      throw new Error(
        `Review timed out after ${timeoutLabel} while still ${current.status} (job ${current.job_id}). The job may still finish on the server.`,
      )
    }

    const waitMs = Math.min(pollIntervalMs, Math.max(1, timeoutMs - elapsedBeforeSleep))
    await sleepFn(waitMs)

    if (externalSignal?.aborted) {
      throw new Error('Review polling was cancelled.')
    }
    const remainingAfterSleep = timeoutMs - (nowFn() - startedAt)
    if (remainingAfterSleep <= 0) {
      throw new Error(
        `Review timed out after ${timeoutLabel} while still ${current.status} (job ${current.job_id}). The job may still finish on the server.`,
      )
    }

    const pollOutcome = await fetchWithTimeout(
      fetchFn,
      `/v1/open/reviews/${encodeURIComponent(current.job_id)}`,
      { headers: { Accept: 'application/json' } },
      remainingAfterSleep,
      externalSignal,
    )
    if (pollOutcome.aborted) {
      throw new Error('Review polling was cancelled.')
    }
    if (pollOutcome.timedOut) {
      throw new Error(
        `Review timed out after ${timeoutLabel} while still ${current.status} (job ${current.job_id}). The job may still finish on the server.`,
      )
    }
    const pollResponse = pollOutcome.response
    if (!pollResponse) {
      throw new Error(
        `Lost connection while polling review ${current.job_id}. Try again shortly.`,
      )
    }

    const pollPayload = pollOutcome.payload
    if (!pollResponse.ok) {
      throw new Error(
        demoHttpErrorMessage(
          pollResponse.status,
          pollPayload,
          pollResponse.headers.get('Retry-After'),
        ),
      )
    }

    const normalized = normalizeDemoReviewPayload(pollPayload)
    if (!normalized || normalized.job_id !== current.job_id) {
      throw new Error('The review service returned an unexpected poll response.')
    }
    current = mergeDemoReviewResults(current, normalized)
    options.onProgress?.(current)
  }

  return current
}

function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  text?: string,
  className?: string,
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  if (text !== undefined) node.textContent = text
  if (className) node.className = className
  return node
}

function scrollToSection(sectionId: string, smooth: boolean, moveFocus = false): void {
  const target = document.getElementById(sectionId)
  if (!target) return
  target.scrollIntoView({
    block: 'start',
    behavior: smooth && !prefersReducedMotion() ? 'smooth' : 'auto',
  })
  if (moveFocus) {
    if (!target.hasAttribute('tabindex')) target.tabIndex = -1
    target.focus({ preventScroll: true })
  }
}

export type HeroShowcaseTabId = 'review' | 'verify' | 'secure' | 'bug-bank'

export type HeroShowcaseDiffLine = Readonly<{
  kind: 'ctx' | 'del' | 'add' | 'hunk'
  lineNo: string
  text: string
}>

export type HeroShowcaseCheckRow = Readonly<{
  label: string
  status: 'ok' | 'warn' | 'danger' | 'info'
  detail: string
}>

export type HeroShowcaseTab = Readonly<{
  id: HeroShowcaseTabId
  num: string
  label: string
  shortCaption: string
  status: 'live'
  badgeLabel: 'Live'
  windowTitle: string
  ctaLabel: string
  ctaHref: string
}>

export const HERO_SHOWCASE_TABS: readonly HeroShowcaseTab[] = [
  {
    id: 'review',
    num: '01',
    label: 'Pull Request Review',
    shortCaption: 'Verified PR comment',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Pull Request #107 · veriforgeai/veriforge',
    ctaLabel: 'Review a PR Free →',
    ctaHref: '/review',
  },
  {
    id: 'verify',
    num: '02',
    label: 'Citation Verification',
    shortCaption: 'Zero hallucinations',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Verification Shield · 3-Step Evidence Check',
    ctaLabel: 'Open Citation Verifier →',
    ctaHref: '/verify',
  },
  {
    id: 'secure',
    num: '03',
    label: 'Security Audit',
    shortCaption: 'OSV.dev + Rust guard',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Security Posture · Supply Chain & Policy',
    ctaLabel: 'Run Security Audit →',
    ctaHref: '/secure',
  },
  {
    id: 'bug-bank',
    num: '04',
    label: 'Self-Learning Bug Bank',
    shortCaption: 'Curated patterns, growing',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Closed-Loop Bug Memory',
    ctaLabel: 'Explore Bug Bank →',
    ctaHref: '/missed-findings',
  },
] as const

export type ProofMetric = Readonly<{
  value: string
  countTarget?: number
  countPrefix?: string
  countSuffix?: string
  label: string
  detail: string
}>

export const VERIFIED_PROOF_METRICS: readonly ProofMetric[] = [
  {
    value: '$0',
    label: 'Free Personal Workspace',
    detail: 'Start free in 1 click with GitHub — no credit card required',
  },
  {
    value: '100%',
    countTarget: 100,
    countSuffix: '%',
    label: 'Citation-Verified',
    detail: 'Hallucinated lines auto-dropped',
  },
  {
    // Live total is rendered from /v1/open/bank-stats; no hardcoded count.
    value: 'Live',
    label: 'Curated Bug Patterns',
    detail: 'Grows from real team misses',
  },
  {
    value: '5 Core',
    label: 'Languages Supported',
    detail: 'Go, TypeScript, JavaScript, Python, Rust',
  },
  {
    value: 'Open Source',
    label: 'Self-Host Ready',
    detail: 'Inspectable rules & GitHub App',
  },
] as const

export type PipelineStep = Readonly<{
  num: string
  title: string
  caption: string
}>

export const PIPELINE_STEPS: readonly PipelineStep[] = [
  { num: '1', title: 'PR Opened', caption: 'GitHub App or paste diff' },
  { num: '2', title: 'Rust Security & SCA', caption: 'Secrets, paths & OSV.dev' },
  { num: '3', title: 'Bug Bank + AI Review', caption: 'Curated defect patterns' },
  { num: '4', title: 'Verified PR Comment', caption: 'Every citation checked' },
] as const

export type ProductPillar = Readonly<{
  id: string
  num: string
  eyebrow: string
  title: string
  description: string
  href: string
  ctaLabel: string
  widgetKind: 'citation' | 'security' | 'bug-bank' | 'sandbox'
}>

export const PRODUCT_PILLARS: readonly ProductPillar[] = [
  {
    id: 'citation-reviews',
    num: '01',
    eyebrow: 'PR Review',
    title: 'Citation-verified PR feedback',
    description:
      'Get concise pull request reviews without noisy nitpicks or invented line numbers. Every finding is checked against your actual diff before it posts.',
    href: '/review',
    ctaLabel: 'Try it live →',
    widgetKind: 'citation',
  },
  {
    id: 'security-audit',
    num: '02',
    eyebrow: 'Security & SCA',
    title: 'Deterministic security & supply chain',
    description:
      'Catch vulnerable dependencies, leaked secrets, and path-traversal bugs before merge. Fast Rust policy guards paired with live OSV.dev advisories.',
    href: '/secure',
    ctaLabel: 'Try it live →',
    widgetKind: 'security',
  },
  {
    id: 'bug-bank',
    num: '03',
    eyebrow: 'Team Memory',
    title: 'Self-learning Bug Bank',
    description:
      'Turn missed production bugs into permanent institutional memory. Report a defect once and Veriforge checks for that pattern in every future PR.',
    href: '/missed-findings',
    ctaLabel: 'Try it live →',
    widgetKind: 'bug-bank',
  },
  {
    id: 'cloud-sandbox',
    num: '04',
    eyebrow: 'Verification Sandbox',
    title: 'Isolated cloud fix workspace',
    description:
      'Verify fixes in a real environment instead of guessing from static diffs. Spin up an isolated cloud sandbox to run tests and confirm patches safely.',
    href: '/workspace',
    ctaLabel: 'Try it live →',
    widgetKind: 'sandbox',
  },
] as const

export type ArchitectureTabId =
  | 'citation-verifier'
  | 'bug-bank'
  | 'rust-security'
  | 'diff-pipeline'
  | 'cli-sdk-mcp'

export type ArchitectureTab = Readonly<{
  id: ArchitectureTabId
  title: string
  shortDesc: string
}>

export const ARCHITECTURE_TABS: readonly ArchitectureTab[] = [
  {
    id: 'citation-verifier',
    title: 'Citation Verifier',
    shortDesc: 'Drops ungrounded findings before they reach your PR',
  },
  {
    id: 'bug-bank',
    title: 'Self-Learning Bug Bank',
    shortDesc: 'Curated defect patterns recalled automatically',
  },
  {
    id: 'rust-security',
    title: 'Rust Security Gateway',
    shortDesc: 'Deterministic path-traversal, secret & OSV.dev checks',
  },
  {
    id: 'diff-pipeline',
    title: 'Chunked Diff Pipeline',
    shortDesc: 'Full-coverage review across multi-file pull requests',
  },
  {
    id: 'cli-sdk-mcp',
    title: 'CLI · SDK · MCP',
    shortDesc: 'Run in GitHub, terminal, IDE agent, or CI',
  },
] as const

export type EcosystemTabId = 'github-app' | 'cli' | 'mcp' | 'sdk' | 'api'

export type EcosystemTab = Readonly<{
  id: EcosystemTabId
  label: string
  headline: string
  description: string
  command?: string
  commandPrompt?: boolean
  commandAriaLabel?: string
  actionLabel?: string
  actionHref?: string
  actionExternal?: boolean
}>

export const ECOSYSTEM_TABS: readonly EcosystemTab[] = [
  {
    id: 'github-app',
    label: 'GitHub App',
    headline: 'Automatic reviews on every pull request',
    description:
      'Install once on your repositories to get citation-verified inline PR comments with zero workflow YAML.',
    actionLabel: 'Install GitHub App ↗',
    actionHref: GITHUB_APP_INSTALL_URL,
    actionExternal: true,
  },
  {
    id: 'cli',
    label: 'Local CLI',
    headline: 'Catch bugs before you even push',
    description: 'Run Veriforge directly against your staged or unstaged git diff in one command.',
    command: INSTALL_COMMANDS.cliNpx,
    commandPrompt: true,
    commandAriaLabel: 'Copy Veriforge CLI command',
  },
  {
    id: 'mcp',
    label: 'MCP Server',
    headline: 'Give your AI coding agent a verifier',
    description: 'Connect Veriforge via Model Context Protocol so Cursor, Claude, or Windsurf self-checks code.',
    command: INSTALL_COMMANDS.mcpNpx,
    commandPrompt: true,
    commandAriaLabel: 'Copy Veriforge MCP command',
  },
  {
    id: 'sdk',
    label: 'TypeScript SDK',
    headline: 'Embed verified reviews in custom CI',
    description: 'Typed client for automating pull request checks and gating releases from Node or TypeScript.',
    command: INSTALL_COMMANDS.sdk,
    commandPrompt: true,
    commandAriaLabel: 'Copy Veriforge SDK install command',
  },
  {
    id: 'api',
    label: 'HTTP API',
    headline: 'Simple REST endpoint for any stack',
    description: 'Submit any unified diff over HTTPS and receive structured, citation-verified JSON findings.',
    command: INSTALL_COMMANDS.apiEndpoint,
    commandPrompt: false,
    commandAriaLabel: 'Copy Veriforge HTTP API endpoint',
  },
] as const

export type RoadmapMockupLink = Readonly<{
  label: string
  href: string
}>

export const ROADMAP_MOCKUPS: readonly RoadmapMockupLink[] = [
  { label: 'PR Triage', href: '/triage' },
  { label: 'Automations', href: '/automations' },
  { label: 'Slack Alerts', href: '/slack' },
  { label: 'Analytics', href: '/analytics' },
] as const


function installLandingStyle(): void {
  // Landing styles are loaded statically via src/styles/landing.css in src/main.ts.
}

const SVG_NS = 'http://www.w3.org/2000/svg'

function svgEl<K extends keyof SVGElementTagNameMap>(
  tag: K,
  attrs: Record<string, string> = {},
): SVGElementTagNameMap[K] {
  const node = document.createElementNS(SVG_NS, tag)
  for (const [key, value] of Object.entries(attrs)) {
    node.setAttribute(key, value)
  }
  return node
}

export type LandingProofStat = Readonly<{
  value: string
  accent?: boolean
  caption: string
  // When true, value is a placeholder replaced by the live Bug Pattern
  // Bank total from /v1/open/bank-stats once it resolves.
  bankTotal?: boolean
}>

export const LANDING_PROOF_STATS: readonly LandingProofStat[] = [
  {
    value: '$0',
    caption: 'Start free in 1 click with GitHub — no credit card required.',
  },
  {
    value: '100%',
    accent: true,
    caption: 'Every alert verified against real lines before posting.',
  },
  {
    value: 'Live',
    caption: 'Curated real-world bug patterns learned and growing.',
    bankTotal: true,
  },
] as const

export type LandingStoryBlock = Readonly<{
  id: 'zero-noise' | 'security' | 'memory'
  eyebrow: string
  headline: string
  copy: string
  reversed?: boolean
}>

export const LANDING_STORY_BLOCKS: readonly LandingStoryBlock[] = [
  {
    id: 'zero-noise',
    eyebrow: 'ZERO NOISE',
    headline: 'Only real bugs. Zero AI noise.',
    copy: 'Engineers ignore AI bots that guess line numbers and flood pull requests with nitpicks. Veriforge checks every single alert before it reaches your team — unverified guesses are dropped automatically.',
  },
  {
    id: 'security',
    eyebrow: 'BUILT-IN SECURITY',
    headline: 'Security checks built into every pull request.',
    copy: 'Catch vulnerable packages, accidental secrets, and risky code paths before code merges — without configuring five separate tools or slowing down your release cycle.',
    reversed: true,
  },
  {
    id: 'memory',
    eyebrow: 'SELF-LEARNING MEMORY',
    headline: 'Gets smarter every time your team ships.',
    copy: 'When a subtle bug slips through, mark it once. Veriforge turns it into a reusable team pattern so the same mistake is caught automatically on every future pull request.',
  },
] as const

export type LandingIntegrationCard = Readonly<{
  id: 'github-app' | 'web-review' | 'local-cli' | 'mcp-agents' | 'rest-api'
  title: string
  description: string
  href: string
  external?: boolean
}>

export const LANDING_INTEGRATIONS: readonly LandingIntegrationCard[] = [
  {
    id: 'github-app',
    title: 'GitHub App',
    description: 'Automatic PR comments',
    href: GITHUB_APP_INSTALL_URL,
    external: true,
  },
  {
    id: 'web-review',
    title: 'Web Review',
    description: 'Paste any PR link',
    href: '/review',
  },
  {
    id: 'local-cli',
    title: 'Local CLI',
    description: 'Review before pushing',
    href: '/docs#cli-sdk-mcp',
  },
  {
    id: 'mcp-agents',
    title: 'MCP for AI Agents',
    description: 'Connect Claude, Cursor & AGY',
    href: '/docs#cli-sdk-mcp',
  },
  {
    id: 'rest-api',
    title: 'Open REST API',
    description: 'Automate in CI/CD',
    href: '/docs#api-reference',
  },
] as const

export type LandingPricingTier = Readonly<{
  id: 'free' | 'pro' | 'team'
  name: string
  badge: string
  price: string
  unit: string
  summary: string
  bullets: readonly string[]
  ctaLabel: string
  ctaHref: string
  ctaExternal?: boolean
  featured?: boolean
  footnotePrefix?: string
  footnoteLinkLabel?: string
  footnoteLinkHref?: string
}>

export const LANDING_PRICING_TIERS: readonly LandingPricingTier[] = [
  {
    id: 'free',
    name: 'Free',
    badge: 'Open Access',
    price: '$0',
    unit: '· 50 reviews / month',
    summary: 'For open-source maintainers and public pull requests.',
    bullets: [
      '50 reviews / month with Bug Patterns Bank hints',
      '100% citation-verified alerts & browser security checks',
      'Local CLI, MCP server & Open REST API access',
      'Up to 50 files & 2M characters per pull request',
    ],
    ctaLabel: 'Sign Up Free →',
    ctaHref: '/signup?plan=free',
  },
  {
    id: 'pro',
    name: 'Pro',
    badge: 'Most Popular',
    price: '$15',
    unit: '/ month · 200 reviews',
    summary: 'For engineering teams shipping private repositories.',
    bullets: [
      'Automatic GitHub App reviews on private repositories',
      'Managed LLM inference with priority review queue',
      'E2B Cloud Sandbox execution for Coding Agent turns',
      '200 reviews / month, full Security Patterns Bank hints, outcome history',
    ],
    ctaLabel: 'Join Pro Waitlist →',
    ctaHref: '/signup?plan=pro',
    featured: true,
    footnotePrefix: 'Live usage meters, spend alerts & Personal API Keys · ',
    footnoteLinkLabel: 'View usage & API keys →',
    footnoteLinkHref: '/settings/billing',
  },
  {
    id: 'team',
    name: 'Team',
    badge: 'Pooled credits',
    price: '$30',
    unit: '/ seat / month · 2-seat min',
    summary: 'For scale, compliance, or running in your own cloud.',
    bullets: [
      '500 reviews / seat / month pooled (1,000 minimum)',
      'Bring Your Own Model Keys (BYOK) & private isolated Bug Bank',
      'Custom rate limits, tenant auth & Rust Security Gateway policies',
      'Live Triage, Automations, Slack Bot & Analytics included',
    ],
    ctaLabel: 'Join Team Waitlist →',
    ctaHref: '/signup?plan=team',
    footnotePrefix: 'Prefer to self-host today? ',
    footnoteLinkLabel: 'Read Self-Hosting Guide →',
    footnoteLinkHref: '/docs#configuration',
  },
] as const

export type LandingFaqItem = Readonly<{
  question: string
  answer: string
}>

export const LANDING_FAQS: readonly LandingFaqItem[] = [
  {
    question: 'How do I get started with Veriforge?',
    answer:
      'Start free in 1 click with GitHub — no credit card required — and open your free personal workspace in seconds. Upgrade to Pro or Team whenever you need private repositories, E2B cloud sandboxes, or dedicated hosting.',
  },
  {
    question: 'How does Veriforge avoid false alarms?',
    answer:
      'Every finding is checked against the real changed lines in your pull request before anything is shown. Any unverified guess is dropped automatically so your team only sees actionable bugs.',
  },
  {
    question: 'Can our team run Veriforge on private repositories?',
    answer:
      'Yes. Sign up for Pro to enable automatic GitHub App reviews on private repositories, or choose Team / Self-Hosted to deploy the full stack inside your own infrastructure with your own model keys.',
  },
  {
    question: 'How does the Self-Learning Bug Bank improve over time?',
    answer:
      'When a subtle defect slips past review, mark it once. Veriforge turns it into a reusable team pattern and checks every future pull request against your growing library of curated patterns.',
  },
] as const

function bindRouteLink(
  anchor: HTMLAnchorElement,
  href: string,
  onNavigate?: (path: string) => void,
  signal?: AbortSignal,
): void {
  anchor.href = href
  if (!onNavigate) return
  anchor.addEventListener(
    'click',
    (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
        return
      }
      event.preventDefault()
      onNavigate(href)
    },
    { signal },
  )
}

function bindExternalLink(anchor: HTMLAnchorElement, href: string): void {
  anchor.href = href
  anchor.target = '_blank'
  anchor.rel = 'noopener noreferrer'
}

function createShieldIcon(): SVGSVGElement {
  const svg = svgEl('svg', {
    width: '18',
    height: '18',
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    'stroke-width': '2',
    'stroke-linecap': 'round',
    'stroke-linejoin': 'round',
    'aria-hidden': 'true',
  })
  svg.append(
    svgEl('path', { d: 'M12 3l7 4v5c0 5-3.5 8.5-7 9-3.5-.5-7-4-7-9V7l7-4z' }),
    svgEl('path', { d: 'M12 8v4' }),
    svgEl('circle', { cx: '12', cy: '16', r: '0.8', fill: 'currentColor' }),
  )
  return svg
}

function createBoltIcon(): SVGSVGElement {
  const svg = svgEl('svg', {
    width: '18',
    height: '18',
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    'stroke-width': '2',
    'stroke-linecap': 'round',
    'stroke-linejoin': 'round',
    'aria-hidden': 'true',
  })
  svg.append(svgEl('path', { d: 'M13 2L4 14h7l-1 8 9-12h-7l1-8z' }))
  return svg
}

function createIntegrationIcon(id: LandingIntegrationCard['id']): SVGSVGElement {
  const svg = svgEl('svg', {
    width: '20',
    height: '20',
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    'stroke-width': '1.85',
    'stroke-linecap': 'round',
    'stroke-linejoin': 'round',
    'aria-hidden': 'true',
  })
  if (id === 'github-app') {
    svg.append(
      svgEl('circle', { cx: '6', cy: '6', r: '2.5' }),
      svgEl('circle', { cx: '18', cy: '18', r: '2.5' }),
      svgEl('circle', { cx: '6', cy: '18', r: '2.5' }),
      svgEl('path', { d: 'M6 8.5v7' }),
      svgEl('path', { d: 'M18 15.5V9a3 3 0 0 0-3-3h-3.5' }),
    )
    return svg
  }
  if (id === 'web-review') {
    svg.append(
      svgEl('rect', { x: '3', y: '4', width: '18', height: '16', rx: '3' }),
      svgEl('path', { d: 'M3 9h18' }),
      svgEl('path', { d: 'M9 14l2 2 4-4' }),
    )
    return svg
  }
  if (id === 'local-cli') {
    svg.append(
      svgEl('rect', { x: '3', y: '4', width: '18', height: '16', rx: '3' }),
      svgEl('path', { d: 'M8 10l3 2.5L8 15' }),
      svgEl('path', { d: 'M13 15h4' }),
    )
    return svg
  }
  if (id === 'mcp-agents') {
    svg.append(
      svgEl('circle', { cx: '12', cy: '12', r: '3' }),
      svgEl('path', { d: 'M12 3v4' }),
      svgEl('path', { d: 'M12 17v4' }),
      svgEl('path', { d: 'M3 12h4' }),
      svgEl('path', { d: 'M17 12h4' }),
    )
    return svg
  }
  svg.append(
    svgEl('path', { d: 'M8 8l-4 4 4 4' }),
    svgEl('path', { d: 'M16 8l4 4-4 4' }),
    svgEl('path', { d: 'M13.5 5l-3 14' }),
  )
  return svg
}

/* ---------- Section 1: High-Impact PLG Hero ---------- */
function buildHero(signal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-hero')
  section.setAttribute('aria-label', 'Veriforge overview')

  const container = el('div', undefined, 'vf-landing-container')
  const header = el('div', undefined, 'vf-hero-header')

  const badge = el('div', undefined, 'vf-hero-badge')
  const badgeDot = el('span', undefined, 'vf-hero-badge-dot')
  badgeDot.setAttribute('aria-hidden', 'true')
  const badgeText = el('span', 'AI Code Review That Proves Every Finding', 'vf-hero-badge-text')
  badge.append(badgeDot, badgeText)

  const h1 = el('h1')
  const staticPrefix = el('span', 'Never ship the same', 'vf-hero-h1-prefix')
  const rotatingSlot = el('span', undefined, 'vf-hero-h1-slot')
  // Reserve the exact rendered width of the widest rotating words via hidden CSS Grid
  // pseudo-elements so surrounding headline words never shift horizontally or vertically.
  const estimateGlyphWidth = (word: string): number =>
    [...word].reduce((sum, ch) => sum + ('ilIjt1.,'.includes(ch) ? 0.32 : 'mwMW'.includes(ch) ? 0.85 : 0.58), 0)
  const rankedWidest = [...new Set(HERO_HEADLINE_SLIDES.map((s) => s.headline))].sort(
    (a, b) => estimateGlyphWidth(b) - estimateGlyphWidth(a) || b.length - a.length,
  )
  rotatingSlot.dataset.sizerA = rankedWidest[0] ?? 'exploit'
  rotatingSlot.dataset.sizerB = rankedWidest[1] ?? rankedWidest[0] ?? 'outage'
  const rotatingWord = el('span', HERO_HEADLINE_SLIDES[0]?.headline ?? 'bug', 'vf-hero-h1-accent vf-hero-h1-rotator')
  rotatingWord.dataset.heroRotateIndex = '0'
  rotatingWord.dataset.heroCapability = HERO_HEADLINE_SLIDES[0]?.capability ?? 'bug-bank'
  rotatingSlot.append(rotatingWord)
  const staticSuffix = el('span', 'twice.', 'vf-hero-h1-suffix')
  const row2 = el('span', undefined, 'vf-hero-h1-row')
  row2.append(staticPrefix, rotatingSlot)
  const line2 = el('span', undefined, 'vf-hero-h1-line2')
  line2.append(row2, staticSuffix)
  h1.append(
    document.createTextNode('Merge faster.'),
    document.createElement('br'),
    line2,
  )

  const subtitle = el(
    'p',
    'Veriforge reviews every pull request, verifies every alert against your real code, and learns from every bug your team catches — start free in seconds.',
    'vf-hero-subtitle',
  )

  // PLG Action Bar: paste any public GitHub PR URL -> navigates to /review?pr=<encoded>
  const form = el('form', undefined, 'vf-hero-plg-form') as HTMLFormElement
  form.id = 'vf-hero-pr-form'
  form.setAttribute('aria-label', 'Review a public GitHub pull request')

  const input = el('input', undefined, 'vf-hero-plg-input') as HTMLInputElement
  input.type = 'text'
  input.inputMode = 'url'
  input.name = 'pr'
  input.placeholder = 'Paste any public GitHub pull request URL...'
  input.autocomplete = 'off'
  input.spellcheck = false
  input.setAttribute('aria-label', 'Public GitHub pull request URL')

  const submitBtn = el('button', 'Review Free →', 'vf-hero-plg-submit') as HTMLButtonElement
  submitBtn.type = 'submit'

  form.append(input, submitBtn)
  form.addEventListener(
    'submit',
    (event) => {
      event.preventDefault()
      const prValue = input.value.trim()
      const target = prValue ? `/review?pr=${encodeURIComponent(prValue)}` : '/review'
      if (onNavigate) {
        onNavigate(target)
      } else {
        window.location.assign(target)
      }
    },
    { signal },
  )

  const secondaryRow = el('div', undefined, 'vf-hero-secondary-links')
  const ghLink = el('a', 'Sign Up with GitHub ↗', 'vf-hero-secondary-link')
  ghLink.href = buildGitHubAuthStartUrl({ plan: 'free', next: '/dashboard' })

  const sampleLink = el('a', 'Try a Live Sample PR →', 'vf-hero-secondary-link')
  bindRouteLink(sampleLink, '/review', onNavigate, signal)

  const benchLink = el('a', 'See Live Benchmarks →', 'vf-hero-secondary-link')
  bindRouteLink(benchLink, '/eval', onNavigate, signal)

  const sep1 = el('span', '·', 'vf-hero-secondary-sep')
  sep1.setAttribute('aria-hidden', 'true')
  const sep2 = el('span', '·', 'vf-hero-secondary-sep')
  sep2.setAttribute('aria-hidden', 'true')

  secondaryRow.append(ghLink, sep1, sampleLink, sep2, benchLink)
  header.append(badge, h1, subtitle, form, secondaryRow)

  // ONE Clean, Elevated Hero Product Preview Card (zero code blocks, human-readable alerts)
  const previewShell = el('div', undefined, 'vf-hero-preview-shell')
  previewShell.dataset.reveal = ''

  const previewCard = el('div', undefined, 'vf-hero-preview-card')
  previewCard.setAttribute('aria-label', 'Example Veriforge pull request summary')

  const topbar = el('div', undefined, 'vf-preview-topbar')
  const titleGroup = el('div', undefined, 'vf-preview-title-group')
  const dots = el('span', undefined, 'vf-preview-dots')
  dots.setAttribute('aria-hidden', 'true')
  dots.append(el('span'), el('span'), el('span'))
  titleGroup.append(
    dots,
    el('span', 'Pull Request #107', 'vf-preview-pr-pill'),
    el('span', 'Checkout & Auth Update', 'vf-preview-pr-name'),
  )

  const readyPill = el('span', undefined, 'vf-preview-ready-pill')
  const readyDot = el('span', undefined, 'vf-preview-ready-dot')
  readyDot.setAttribute('aria-hidden', 'true')
  readyPill.append(readyDot, document.createTextNode('Ready to review · 14s'))
  topbar.append(titleGroup, readyPill)

  const statsStrip = el('div', undefined, 'vf-preview-stats')
  const previewStats: readonly { value: string; label: string; emerald?: boolean }[] = [
    { value: '2', label: 'Real Bugs Caught', emerald: true },
    { value: '0', label: 'False Alarms' },
    { value: '100%', label: 'Verified', emerald: true },
  ]
  for (const stat of previewStats) {
    const cell = el('div', undefined, 'vf-preview-stat')
    cell.append(
      el('span', stat.value, stat.emerald ? 'vf-preview-stat-value is-emerald' : 'vf-preview-stat-value'),
      el('span', stat.label, 'vf-preview-stat-label'),
    )
    statsStrip.append(cell)
  }

  const alertsWrap = el('div', undefined, 'vf-preview-alerts')
  const alerts: readonly {
    severity: 'high' | 'medium'
    meta: string
    title: string
    impact: string
  }[] = [
    {
      severity: 'high',
      meta: 'High · Access Control',
      title: 'Private review results accessible via public link',
      impact: 'Blocked anonymous reads and enforced repository visibility.',
    },
    {
      severity: 'medium',
      meta: 'Medium · Performance',
      title: 'Unbounded download loop on large pull requests',
      impact: 'Added shared bandwidth budget so oversized files never stall reviews.',
    },
  ]

  for (const item of alerts) {
    const row = el('div', undefined, 'vf-preview-alert')
    const left = el('div', undefined, 'vf-preview-alert-left')
    const iconBox = el('span', undefined, `vf-preview-alert-icon is-${item.severity}`)
    iconBox.append(item.severity === 'high' ? createShieldIcon() : createBoltIcon())

    const copy = el('div', undefined, 'vf-preview-alert-copy')
    copy.append(
      el('p', item.meta, `vf-preview-alert-meta is-${item.severity}`),
      el('h2', item.title, 'vf-preview-alert-title'),
      el('p', item.impact, 'vf-preview-alert-impact'),
    )
    left.append(iconBox, copy)
    row.append(left, el('span', 'Verified ✓', 'vf-verified-pill'))
    alertsWrap.append(row)
  }

  const cardFooter = el('div', undefined, 'vf-preview-footer')
  const footerDot = el('span', undefined, 'vf-preview-ready-dot')
  footerDot.setAttribute('aria-hidden', 'true')
  cardFooter.append(
    footerDot,
    document.createTextNode('Automatically checked on GitHub · Powered by the curated Bug Patterns Bank'),
  )

  previewCard.append(topbar, statsStrip, alertsWrap, cardFooter)
  previewShell.append(previewCard)
  container.append(header, previewShell)
  section.append(container)
  mountHeroBackdrop(section, {
    signal,
    palette: {
      lineBaseHex: 0x1b3038,
      lineCrestHex: 0x2f6c58,
      sweepHex: 0x34d399,
      nodeNeutralHex: 0x4b7480,
      nodeAccentHex: 0x34d399,
      nodeAnchorHex: 0x6ee7b7,
    },
  })
  return section
}

/* ---------- Section 2: Giant-Typography Proof Band ---------- */
function buildProofBand(signal: AbortSignal): HTMLElement {
  const section = el('section', undefined, 'vf-proof-band')
  section.setAttribute('aria-label', 'Key proof metrics')

  const container = el('div', undefined, 'vf-landing-container')
  const strip = el('div', undefined, 'vf-proof-strip')

  for (const item of LANDING_PROOF_STATS) {
    const col = el('div', undefined, 'vf-proof-item')
    col.dataset.reveal = ''
    const numEl = el('p', item.value, item.accent ? 'vf-proof-number is-accent' : 'vf-proof-number')
    const numericMatch = /^([^0-9]*)([0-9][0-9,]*)(.*)$/.exec(item.value)
    if (numericMatch) {
      const numericValue = Number(numericMatch[2].replace(/,/g, ''))
      if (Number.isFinite(numericValue) && numericValue > 0) {
        numEl.dataset.reveal = ''
        numEl.dataset.countTarget = String(numericValue)
        if (numericMatch[1]) numEl.dataset.countPrefix = numericMatch[1]
        if (numericMatch[3]) numEl.dataset.countSuffix = numericMatch[3]
      }
    }
    if (item.bankTotal) {
      numEl.dataset.bankTotal = ''
      void fetchBankStats(signal).then((stats) => {
        const bug = stats?.bug_bank
        if (!bug?.available || bug.total <= 0) return
        numEl.dataset.countTarget = String(bug.total)
        numEl.textContent = formatBankCount(bug.total)
      })
    }
    col.append(numEl, el('p', item.caption, 'vf-proof-caption'))
    strip.append(col)
  }

  container.append(strip)
  section.append(container)
  return section
}


/* ---------- Section 2b: Live Bank Stats (Bug Patterns Bank + Security Patterns Bank) ---------- */
// Aggregate counts only, served by /v1/open/bank-stats. The security bank
// lives in a private repository; only its signed aggregate snapshot reaches
// the platform, so pattern contents are never published here.
function bankStatCard(title: string, fallbackTotal: string): {
  card: HTMLElement
  fill: (agg: BankAggregate) => void
} {
  const card = el('article', undefined, 'vf-bank-stat-card')
  card.dataset.reveal = ''
  const totalEl = el('p', fallbackTotal, 'vf-bank-stat-total')
  const rows = el('ul', undefined, 'vf-bank-stat-rows')
  card.append(el('span', title, 'vf-bank-stat-kicker'), totalEl, rows)
  const fill = (agg: BankAggregate): void => {
    if (!agg.available) return
    totalEl.textContent = `${formatBankCount(agg.total)} curated patterns`
    const items: (readonly [string, string])[] = [
      ['Index coverage', agg.coverage || `${agg.indexed}/${agg.index_total}`],
    ]
    if (agg.wave_count > 0) items.push(['Curation waves', String(agg.wave_count)])
    items.push(['Top categories', ''])
    for (const [cat, n] of categoriesWithRemainder(agg, 6)) {
      items.push([cat, formatBankCount(n)])
    }
    if (typeof agg.updated_at === 'string' && agg.updated_at.length > 0) {
      items.push(['Updated', agg.updated_at.slice(0, 10)])
    }
    rows.replaceChildren(
      ...items.map(([k, v]) => {
        const li = el('li')
        li.append(el('span', k), el('strong', v))
        return li
      }),
    )
  }
  return { card, fill }
}

function outcomeBankStatCard(): {
  card: HTMLElement
  fill: (agg: OutcomeBankAggregate) => void
} {
  const card = el('article', undefined, 'vf-bank-stat-card')
  card.dataset.reveal = ''
  card.dataset.outcomeBankCard = 'true'
  const totalEl = el('p', 'Verified finding outcomes', 'vf-bank-stat-total')
  const rows = el('ul', undefined, 'vf-bank-stat-rows')
  card.append(el('span', 'OUTCOME BANK', 'vf-bank-stat-kicker'), totalEl, rows)
  const fill = (agg: OutcomeBankAggregate): void => {
    if (!agg.available) return
    totalEl.textContent = `${formatBankCount(agg.total)} verified outcomes`
    const items: (readonly [string, string])[] = [
      ['Acceptance rate', formatAcceptanceRate(agg)],
      ...outcomeDispositionRows(agg),
    ]
    const topCats = topBreakdownEntries(agg.by_category, 4)
    if (topCats.length > 0) {
      items.push(['Top categories', ''])
      for (const [cat, n] of topCats) {
        items.push([cat, formatBankCount(n)])
      }
    }
    const topLangs = topBreakdownEntries(agg.by_language, 3)
    if (topLangs.length > 0) {
      items.push([
        'Languages',
        topLangs.map(([lang, n]) => `${lang} ${formatBankCount(n)}`).join(' · '),
      ])
    }
    if (typeof agg.updated_at === 'string' && agg.updated_at.length > 0) {
      items.push(['Updated', agg.updated_at.slice(0, 10)])
    }
    rows.replaceChildren(
      ...items.map(([k, v]) => {
        const li = el('li')
        li.append(el('span', k), el('strong', v))
        return li
      }),
    )
  }
  return { card, fill }
}

function buildBankStatsSection(signal: AbortSignal): HTMLElement {
  const section = el('section', undefined, 'vf-bank-stats')
  section.setAttribute('aria-label', 'Bug Patterns Bank, Security Patterns Bank, and Outcome Bank statistics')
  const container = el('div', undefined, 'vf-landing-container')
  const heading = el('h2', 'Three banks. Bugs, security patterns, and verified outcomes.', 'vf-bank-stats-heading')
  const sub = el(
    'p',
    'Veriforge reviews before you open a PR, backed by a curated Bug Patterns Bank, a separate Security Patterns Bank, and a metadata-only Outcome Bank. Aggregate counts only — pattern contents and source code are never published.',
    'vf-bank-stats-sub',
  )
  const grid = el('div', undefined, 'vf-bank-stats-grid')
  const bug = bankStatCard('SELF-LEARNING BUG PATTERNS BANK', 'Curated bug patterns')
  const sec = bankStatCard('SECURITY PATTERNS BANK', 'Curated security patterns')
  const out = outcomeBankStatCard()
  grid.append(bug.card, sec.card, out.card)
  container.append(heading, sub, grid)
  section.append(container)
  void fetchBankStats(signal).then((stats) => {
    if (!stats) return
    bug.fill(stats.bug_bank)
    sec.fill(stats.security_bank)
    if (stats.outcome_bank) {
      out.fill(stats.outcome_bank)
    }
    const secInBug = stats.bug_bank.by_category?.security ?? 0
    if (secInBug > 0) {
      sub.textContent += ` The Bug Patterns Bank itself includes ${formatBankCount(secInBug)} security-category entries from PR reviews; the Security Patterns Bank is separate and deduped against Bug Patterns Bank classes, so nothing is counted twice.`
    }
  })
  return section
}

/* ---------- Section 3: 3 Editorial Product Story Blocks ---------- */
function buildNoiseComparisonVisual(): HTMLElement {
  const stage = el('div', undefined, 'vf-visual-stage vf-visual-noise-compare')
  const stack = el('div', undefined, 'vf-noise-compare')

  const beforeCard = el('div', undefined, 'vf-noise-card is-before')
  const beforeHead = el('div', undefined, 'vf-noise-head')
  beforeHead.append(
    el('span', 'Typical AI Bot', 'vf-noise-name'),
    el('span', 'Ignored', 'vf-noise-badge is-ignored'),
  )
  const beforeMetrics = el('div', undefined, 'vf-noise-metrics')
  beforeMetrics.append(el('span', '14 comments'), el('span', '·'), el('span', '9 false alarms'))
  const beforeBars = el('div', undefined, 'vf-noise-bars')
  beforeBars.setAttribute('aria-hidden', 'true')
  for (let i = 0; i < 6; i += 1) {
    beforeBars.append(el('span', undefined, 'vf-noise-bar is-muted'))
  }
  beforeCard.append(beforeHead, beforeMetrics, beforeBars)

  const afterCard = el('div', undefined, 'vf-noise-card is-after')
  const afterHead = el('div', undefined, 'vf-noise-head')
  afterHead.append(
    el('span', 'Veriforge', 'vf-noise-name'),
    el('span', 'Fixed in 2 min', 'vf-noise-badge is-fixed'),
  )
  const afterMetrics = el('div', undefined, 'vf-noise-metrics')
  afterMetrics.append(el('span', '1 verified bug'), el('span', '·'), el('span', 'Proven & actionable'))
  const afterBars = el('div', undefined, 'vf-noise-bars')
  afterBars.setAttribute('aria-hidden', 'true')
  afterBars.append(el('span', undefined, 'vf-noise-bar is-clean'))
  afterCard.append(afterHead, afterMetrics, afterBars)

  stack.append(beforeCard, afterCard)
  stage.append(stack)
  return stage
}

function buildSecurityRingVisual(): HTMLElement {
  const stage = el('div', undefined, 'vf-visual-stage vf-visual-security-card')
  const layout = el('div', undefined, 'vf-security-visual')

  const ringWrap = el('div', undefined, 'vf-security-ring-wrap')
  const svg = svgEl('svg', {
    class: 'vf-security-ring-svg',
    viewBox: '0 0 140 140',
    role: 'img',
    'aria-label': '98 percent security coverage ring',
  })

  const defs = svgEl('defs')
  const grad = svgEl('linearGradient', { id: 'vf-sec-ring-grad', x1: '0%', y1: '0%', x2: '100%', y2: '100%' })
  grad.append(
    svgEl('stop', { offset: '0%', 'stop-color': '#6ee7b7' }),
    svgEl('stop', { offset: '100%', 'stop-color': '#10b981' }),
  )
  defs.append(grad)
  svg.append(defs)

  svg.append(
    svgEl('circle', {
      class: 'vf-security-hud-orbit',
      cx: '70',
      cy: '70',
      r: '65',
      fill: 'none',
      stroke: 'rgba(52,211,153,0.28)',
      'stroke-width': '1.25',
      'stroke-dasharray': '4 7',
    }),
  )
  svg.append(
    svgEl('circle', {
      cx: '70',
      cy: '70',
      r: '56',
      fill: 'none',
      stroke: 'rgba(255,255,255,0.08)',
      'stroke-width': '10',
    }),
  )
  svg.append(
    svgEl('circle', {
      class: 'vf-security-ring-progress',
      cx: '70',
      cy: '70',
      r: '56',
      fill: 'none',
      stroke: 'url(#vf-sec-ring-grad)',
      'stroke-width': '10',
      'stroke-linecap': 'round',
      'stroke-dasharray': '351.86',
      'stroke-dashoffset': '7.04',
      transform: 'rotate(-90 70 70)',
    }),
  )

  const ringCenter = el('div', undefined, 'vf-security-ring-center')
  ringCenter.append(
    el('span', '98%', 'vf-security-ring-score'),
    el('span', 'Protected', 'vf-security-ring-label'),
  )
  ringWrap.append(svg, ringCenter)

  const checksList = el('ul', undefined, 'vf-security-checks')
  for (const label of ['Dependencies Scanned', 'Secrets Protected', 'Risky Flows Flagged']) {
    const li = el('li', undefined, 'vf-security-check-row')
    li.append(el('span', label), el('span', '✓', 'vf-security-check-mark'))
    checksList.append(li)
  }

  layout.append(ringWrap, checksList)
  stage.append(layout)
  return stage
}

function buildGrowthChartVisual(): HTMLElement {
  const stage = el('div', undefined, 'vf-visual-stage vf-visual-growth-card')

  const head = el('div', undefined, 'vf-growth-head')
  head.append(
    el('span', 'Self-Learning Team Memory', 'vf-growth-title'),
    el('span', 'Curated Patterns', 'vf-growth-pill'),
  )

  const svg = svgEl('svg', {
    class: 'vf-growth-svg',
    viewBox: '0 0 360 148',
    role: 'img',
    'aria-label': 'Upward growth curve of curated bug patterns',
  })

  const defs = svgEl('defs')
  const areaGrad = svgEl('linearGradient', { id: 'vf-growth-area', x1: '0%', y1: '0%', x2: '0%', y2: '100%' })
  areaGrad.append(
    svgEl('stop', { offset: '0%', 'stop-color': '#34d399', 'stop-opacity': '0.32' }),
    svgEl('stop', { offset: '100%', 'stop-color': '#34d399', 'stop-opacity': '0.0' }),
  )
  const lineGrad = svgEl('linearGradient', { id: 'vf-growth-line', x1: '0%', y1: '0%', x2: '100%', y2: '0%' })
  lineGrad.append(
    svgEl('stop', { offset: '0%', 'stop-color': '#10b981' }),
    svgEl('stop', { offset: '55%', 'stop-color': '#34d399' }),
    svgEl('stop', { offset: '100%', 'stop-color': '#a7f3d0' }),
  )
  defs.append(areaGrad, lineGrad)
  svg.append(defs)

  for (const y of ['34', '74', '114']) {
    svg.append(
      svgEl('line', {
        x1: '12',
        y1: y,
        x2: '348',
        y2: y,
        stroke: 'rgba(255,255,255,0.06)',
        'stroke-width': '1',
      }),
    )
  }

  svg.append(
    svgEl('path', {
      d: 'M 14 128 C 76 122, 118 104, 174 82 C 232 60, 280 42, 342 22 L 342 138 L 14 138 Z',
      fill: 'url(#vf-growth-area)',
    }),
  )
  svg.append(
    svgEl('path', {
      class: 'vf-growth-curve-path',
      d: 'M 14 128 C 76 122, 118 104, 174 82 C 232 60, 280 42, 342 22',
      fill: 'none',
      stroke: 'url(#vf-growth-line)',
      'stroke-width': '3',
      'stroke-linecap': 'round',
      pathLength: '100',
      'stroke-dasharray': '100',
      'stroke-dashoffset': '0',
    }),
  )
  svg.append(
    svgEl('circle', { cx: '72', cy: '116', r: '4', fill: '#10b981' }),
    svgEl('circle', { cx: '192', cy: '74', r: '4.5', fill: '#34d399' }),
    svgEl('circle', { class: 'vf-growth-peak-ripple', cx: '342', cy: '22', r: '9', fill: 'rgba(52,211,153,0.26)' }),
    svgEl('circle', { class: 'vf-growth-tracer-dot', cx: '342', cy: '22', r: '5', fill: '#a7f3d0' }),
  )

  const milestones = el('div', undefined, 'vf-growth-milestones')
  const steps: readonly [string, string][] = [
    ['1', 'Catch'],
    ['2', 'Learn'],
    ['3', 'Prevent Forever'],
  ]
  for (const [num, label] of steps) {
    const node = el('div', undefined, 'vf-growth-node')
    node.append(el('span', num, 'vf-growth-node-step'), el('span', label))
    milestones.append(node)
  }

  stage.append(head, svg, milestones)
  return stage
}

function buildProductStories(): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-stories-section')
  section.id = 'product'
  section.setAttribute('aria-label', 'How Veriforge works')

  const container = el('div', undefined, 'vf-landing-container')
  const stack = el('div', undefined, 'vf-stories-stack')

  for (const story of LANDING_STORY_BLOCKS) {
    const row = el('div', undefined, story.reversed ? 'vf-story-row is-reversed' : 'vf-story-row')
    row.dataset.reveal = ''

    const copy = el('div', undefined, 'vf-story-copy')
    copy.append(
      el('p', story.eyebrow, 'vf-landing-eyebrow'),
      el('h2', story.headline),
      el('p', story.copy),
    )

    const visual = el('div', undefined, 'vf-story-visual')
    if (story.id === 'zero-noise') {
      visual.append(buildNoiseComparisonVisual())
    } else if (story.id === 'security') {
      visual.append(buildSecurityRingVisual())
    } else {
      visual.append(buildGrowthChartVisual())
    }

    row.append(copy, visual)
    stack.append(row)
  }

  container.append(stack)
  section.append(container)
  return section
}

/* ---------- Section 4: Built for Your Existing Workflow (Zero Code) ---------- */
function buildWorkflowSection(signal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-workflow-section')
  section.id = 'docs'
  section.setAttribute('aria-label', 'Workflow integrations')

  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'WORKFLOW', 'vf-landing-eyebrow'),
    el('h2', 'Built for your existing workflow'),
    el('p', 'Connect Veriforge wherever your team reviews code — from GitHub pull requests to AI coding agents.'),
  )

  const grid = el('div', undefined, 'vf-integration-grid')
  for (const item of LANDING_INTEGRATIONS) {
    const card = el('a', undefined, 'vf-integration-card')
    card.dataset.reveal = ''
    if (item.external) {
      bindExternalLink(card, item.href)
    } else {
      bindRouteLink(card, item.href, onNavigate, signal)
    }
    const iconWrap = el('span', undefined, 'vf-integration-icon')
    iconWrap.append(createIntegrationIcon(item.id))

    const textWrap = el('div')
    textWrap.append(
      el('h3', item.title, 'vf-integration-title'),
      el('p', item.description, 'vf-integration-desc'),
    )
    card.append(iconWrap, textWrap)
    grid.append(card)
  }

  const footer = el('div', undefined, 'vf-workflow-footer')
  const docsBtn = el('a', 'Explore Developer Docs →', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  bindRouteLink(docsBtn, '/docs', onNavigate, signal)
  footer.append(docsBtn)

  container.append(head, grid, footer)
  section.append(container)
  return section
}

/* ---------- Section 5: Commercial 3-Tier Pricing + Roadmap Strip ---------- */
function buildPricingSection(signal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-pricing-section')
  section.id = 'pricing'
  section.setAttribute('aria-label', 'Pricing plans')

  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'PRICING', 'vf-landing-eyebrow'),
    el('h2', 'Start free in seconds. Scale with your team.'),
    el(
      'p',
      'Transparent pricing aligned with real LLM inference, E2B cloud sandboxes, and private repository security.',
    ),
  )

  const grid = el('div', undefined, 'vf-pricing-grid-3')
  for (const tier of LANDING_PRICING_TIERS) {
    const card = el('article', undefined, tier.featured ? 'vf-pricing-card is-featured' : 'vf-pricing-card')
    card.dataset.reveal = ''

    const top = el('div', undefined, 'vf-pricing-card-top')
    top.append(
      el('h3', tier.name, 'vf-pricing-tier-name'),
      el('span', tier.badge, 'vf-pricing-badge'),
    )

    const priceRow = el('div', undefined, 'vf-pricing-price-row')
    priceRow.append(
      el('span', tier.price, 'vf-pricing-price'),
      el('span', tier.unit, 'vf-pricing-unit'),
    )

    const summary = el('p', tier.summary, 'vf-pricing-summary')

    const list = el('ul', undefined, 'vf-pricing-bullets')
    for (const bullet of tier.bullets) {
      list.append(el('li', bullet))
    }

    const ctaStack = el('div', undefined, 'vf-pricing-cta-stack')
    const cta = el(
      'a',
      tier.ctaLabel,
      tier.featured
        ? 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill'
        : 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill',
    )
    if (tier.ctaExternal) {
      bindExternalLink(cta, tier.ctaHref)
    } else {
      bindRouteLink(cta, tier.ctaHref, onNavigate, signal)
    }
    ctaStack.append(cta)

    if (tier.footnotePrefix && tier.footnoteLinkLabel && tier.footnoteLinkHref) {
      const note = el('p', undefined, 'vf-pricing-footnote')
      note.append(document.createTextNode(tier.footnotePrefix))
      const noteLink = el('a', tier.footnoteLinkLabel)
      bindRouteLink(noteLink, tier.footnoteLinkHref, onNavigate, signal)
      note.append(noteLink)
      ctaStack.append(note)
    }

    card.append(top, priceRow, summary, list, ctaStack)
    grid.append(card)
  }

  const subfooter = el('div', undefined, 'vf-pricing-subfooter')
  const fullPricingLink = el('a', 'View full pricing & backend limits →', 'vf-landing-inline-link')
  bindRouteLink(fullPricingLink, '/pricing', onNavigate, signal)
  subfooter.append(fullPricingLink)

  // Subtle 1-line live dashboard feature pill bar below pricing
  const roadmapBar = el('div', undefined, 'vf-roadmap-bar')
  roadmapBar.setAttribute('aria-label', 'Live dashboard features')
  roadmapBar.append(el('span', 'Included in your Dashboard:', 'vf-roadmap-label'))

  const roadmapItems: readonly { label: string; href: string }[] = [
    { label: 'Triage', href: '/triage' },
    { label: 'Automations', href: '/automations' },
    { label: 'Slack Bot', href: '/slack' },
    { label: 'Analytics', href: '/analytics' },
  ]
  for (const item of roadmapItems) {
    const pill = el('a', undefined, 'vf-roadmap-pill')
    bindRouteLink(pill, item.href, onNavigate, signal)
    pill.append(document.createTextNode(`${item.label} `), el('span', 'Live', 'vf-roadmap-tag is-live'))
    roadmapBar.append(pill)
  }

  container.append(head, grid, subfooter, roadmapBar)
  section.append(container)
  return section
}

/* ---------- Section 6: Concise Human FAQ + Dramatic Final CTA Banner ---------- */
function buildFaqSection(): HTMLElement {
  const faqSection = el('section', undefined, 'vf-landing-section vf-faq-section')
  faqSection.id = 'faq'
  faqSection.setAttribute('aria-label', 'Frequently asked questions')

  const faqContainer = el('div', undefined, 'vf-landing-container')
  const faqHead = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  faqHead.dataset.reveal = ''
  faqHead.append(
    el('p', 'QUESTIONS', 'vf-landing-eyebrow'),
    el('h2', 'Common questions'),
  )

  const faqList = el('div', undefined, 'vf-landing-faq-list')
  LANDING_FAQS.forEach((item, index) => {
    const details = el('details', undefined, 'vf-faq-item')
    if (index === 0) details.open = true
    details.append(el('summary', item.question), el('p', item.answer, 'vf-faq-answer'))
    faqList.append(details)
  })
  faqContainer.append(faqHead, faqList)
  faqSection.append(faqContainer)
  return faqSection
}

function buildFinalCta(signal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const ctaSection = el('section', undefined, 'vf-final-cta-section')
  ctaSection.setAttribute('aria-label', 'Get started with Veriforge')

  const ctaContainer = el('div', undefined, 'vf-landing-container')
  const ctaCard = el('div', undefined, 'vf-final-cta-card')
  ctaCard.dataset.reveal = ''
  ctaCard.append(
    el('h2', 'Ready to ship cleaner code?'),
    el('p', 'Start free in 1 click with GitHub — no credit card required — and open your personal workspace in seconds.'),
  )

  const actions = el('div', undefined, 'vf-final-cta-actions')
  const primary = el('a', 'Sign Up Free →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  bindRouteLink(primary, '/signup?plan=free', onNavigate, signal)

  const secondary = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  bindExternalLink(secondary, GITHUB_APP_INSTALL_URL)

  actions.append(primary, secondary)
  ctaCard.append(actions)
  ctaContainer.append(ctaCard)
  ctaSection.append(ctaContainer)

  return ctaSection
}

let activePopstateHandler: (() => void) | undefined
let activeMountController: AbortController | undefined

export function truncateNotFoundPath(requestedPath: string, maxCodePoints = 160): string {
  const codePoints = Array.from(requestedPath)
  if (codePoints.length <= maxCodePoints) return requestedPath
  const prefixLength = Math.max(0, maxCodePoints - 3)
  return `${codePoints.slice(0, prefixLength).join('')}…`
}

export type MountLandingOptions = Readonly<{
  onNavigate?: (path: string) => void
  onRegisterRouteUpdater?: (updater: (nextRoute: LandingRoute) => void) => void
}>

export function mountLandingPage(
  root: HTMLElement,
  route: LandingRoute,
  options: MountLandingOptions = {},
): () => void {
  installLandingStyle()
  document.title = 'Veriforge — AI Code Review That Proves Every Finding'

  if (activeMountController) {
    activeMountController.abort()
  }
  const controller = new AbortController()
  activeMountController = controller
  const mountSignal = controller.signal

  if (activePopstateHandler) {
    window.removeEventListener('popstate', activePopstateHandler)
    activePopstateHandler = undefined
  }

  const wrapper = el('div', undefined, 'vf-landing-root')
  const main = el('main', undefined, 'vf-landing-main')

  const notFoundContainer = el('div', undefined, 'vf-landing-container')
  const notFoundBanner = el('div', undefined, 'vf-landing-notfound')
  notFoundBanner.setAttribute('role', 'status')

  function updateNotFoundBanner(show: boolean, requestedPath: string): void {
    notFoundBanner.replaceChildren()
    notFoundBanner.hidden = !show
    if (!show) return
    const displayPath = truncateNotFoundPath(requestedPath)
    notFoundBanner.append(
      el('strong', 'Page not found'),
      document.createTextNode(
        `No page matches "${displayPath}". Explore Veriforge below or start a verified pull request review.`,
      ),
    )
  }

  updateNotFoundBanner(route.notFound, route.pathname)
  notFoundContainer.append(notFoundBanner)

  const handleInPageSection = (section: LandingSection | undefined, targetPath: string): void => {
    if (window.location.pathname !== targetPath || window.location.hash !== '') {
      window.history.pushState(null, '', targetPath)
    }
    updateNotFoundBanner(false, targetPath)
    if (section) {
      scrollToSection(section, true, true)
    } else {
      window.scrollTo({ top: 0, behavior: prefersReducedMotion() ? 'auto' : 'smooth' })
    }
  }

  const header = createPublicHeader({
    activePath: '/',
    signal: mountSignal,
    onNavigate: options.onNavigate,
    onBrandClick: () => {
      handleInPageSection(undefined, '/')
      return true
    },
  })

  main.append(
    notFoundContainer,
    buildHero(mountSignal, options.onNavigate),
    buildProofBand(mountSignal),
    buildBankStatsSection(mountSignal),
    buildProductStories(),
    buildWorkflowSection(mountSignal, options.onNavigate),
    buildPricingSection(mountSignal, options.onNavigate),
    buildFaqSection(),
    buildFinalCta(mountSignal, options.onNavigate),
  )

  wrapper.append(header, main, createPublicFooter({ signal: mountSignal, onNavigate: options.onNavigate }))
  root.replaceChildren(wrapper)
  observeReveals(wrapper, mountSignal)
  mountLandingLivingUi(wrapper, mountSignal)

  const applyLandingRouteUpdate = (nextRoute: LandingRoute): void => {
    updateNotFoundBanner(nextRoute.notFound, nextRoute.pathname)
    if (nextRoute.section) {
      scrollToSection(nextRoute.section, false)
    } else {
      window.scrollTo({ top: 0, behavior: 'auto' })
    }
  }

  if (options.onRegisterRouteUpdater) {
    options.onRegisterRouteUpdater(applyLandingRouteUpdate)
  }

  let popstateHandler: (() => void) | undefined
  if (!options.onNavigate) {
    popstateHandler = () => {
      const nextRoute = routeForPath(window.location.pathname)
      if (nextRoute.page !== 'landing') {
        window.location.reload()
        return
      }
      applyLandingRouteUpdate(nextRoute)
    }
    activePopstateHandler = popstateHandler
    window.addEventListener('popstate', popstateHandler)
  }

  if (route.section) {
    const initialSection = route.section
    queueMicrotask(() => {
      if (controller.signal.aborted) return
      scrollToSection(initialSection, false)
    })
  }

  return () => {
    controller.abort()
    if (activeMountController === controller) {
      activeMountController = undefined
    }
    if (popstateHandler) {
      window.removeEventListener('popstate', popstateHandler)
      if (activePopstateHandler === popstateHandler) {
        activePopstateHandler = undefined
      }
    }
  }
}
