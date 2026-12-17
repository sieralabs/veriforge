import { resolveDocsSectionSlug } from './docs-page'
import { mountHeroBackdrop } from './hero-scene-loader'
import { observeReveals, prefersReducedMotion } from './motion'
import {
  isTerminalOpenStatus,
  modelSummary,
  openReviewCoverageSummary,
  openReviewErrorMessage,
  type OpenReviewCoverage,
  type OpenReviewFinding,
  type OpenReviewStatus,
} from './open-review'
import { createPublicFooter, createPublicHeader } from './public-chrome'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL, INSTALL_COMMANDS, PRICING_FACTS } from './site-config'
import { showToast } from './toast'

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
  | Readonly<{ page: 'docs'; sectionId?: string }>
  | Readonly<{ page: 'dashboard' }>
  | Readonly<{ page: 'review' }>
  | Readonly<{ page: 'verify' }>
  | Readonly<{ page: 'secure' }>
  | Readonly<{ page: 'workspace' }>
  | Readonly<{ page: 'missed-findings' }>
  | Readonly<{ page: 'settings' }>

export function routeForPath(pathname: string): AppRoute {
  if (pathname === '/') return { page: 'landing', notFound: false, pathname }
  if (pathname === '/pricing' || pathname === '/pricing/') {
    return { page: 'pricing' }
  }
  if (pathname === '/eval' || pathname === '/eval/') {
    return { page: 'eval' }
  }
  if (pathname === '/docs' || pathname === '/docs/') {
    return { page: 'docs' }
  }
  if (pathname.startsWith('/docs/')) {
    const slug = pathname.slice('/docs/'.length)
    const sectionId = resolveDocsSectionSlug(slug)
    if (sectionId) {
      return { page: 'docs', sectionId }
    }
    return { page: 'landing', notFound: true, pathname }
  }
  if (pathname === '/dashboard' || pathname === '/dashboard/') return { page: 'dashboard' }
  if (pathname === '/review' || pathname === '/review/') return { page: 'review' }
  if (pathname === '/verify' || pathname === '/verify/') return { page: 'verify' }
  if (pathname === '/secure' || pathname === '/secure/') return { page: 'secure' }
  if (pathname === '/workspace' || pathname === '/workspace/') return { page: 'workspace' }
  if (pathname === '/missed-findings' || pathname === '/missed-findings/') {
    return { page: 'missed-findings' }
  }
  if (pathname === '/settings' || pathname === '/settings/') return { page: 'settings' }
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
  const rateLimit = normalizeRateLimit(payload.rate_limit)

  return {
    job_id: jobId,
    status: statusRaw as OpenReviewStatus,
    findings,
    truncated: payload.truncated === true,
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
  const rateLimit = next.rate_limit ?? previous.rate_limit
  const filesReviewed = next.files_reviewed ?? previous.files_reviewed
  const modelStatus = next.model_status ?? previous.model_status
  const model = next.model ?? previous.model
  return {
    job_id: next.job_id,
    status: next.status,
    findings: next.findings,
    truncated: previous.truncated || next.truncated,
    ...(modelStatus !== undefined ? { model_status: modelStatus } : {}),
    ...(model !== undefined ? { model } : {}),
    ...(filesReviewed !== undefined ? { files_reviewed: filesReviewed } : {}),
    ...(warnings !== undefined ? { warnings } : {}),
    ...(coverage !== undefined ? { coverage } : {}),
    ...(rateLimit !== undefined ? { rate_limit: rateLimit } : {}),
  }
}

export function demoEmptyFindingsMessage(modelStatus: string | undefined): string {
  if (modelStatus === 'skipped') return 'Analysis was skipped; no model review ran for this diff.'
  if (modelStatus === 'failed') return 'Model analysis failed before returning findings.'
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

function buildCopyButton(textToCopy: string, label: string): HTMLButtonElement {
  const button = el('button', 'Copy', 'vf-landing-copy-btn')
  button.type = 'button'
  button.setAttribute('aria-label', label)
  let resetTimer: number | undefined
  button.addEventListener('click', () => {
    void (async () => {
      try {
        if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable')
        await navigator.clipboard.writeText(textToCopy)
        button.textContent = 'Copied'
        button.setAttribute('aria-label', `${label} (copied)`)
        showToast('Copied to clipboard', 'ok')
      } catch {
        button.textContent = 'Copy manually'
        button.setAttribute('aria-label', `${label} (clipboard unavailable, copy manually)`)
        showToast('Clipboard unavailable — copy manually', 'error')
      }
      if (resetTimer !== undefined) window.clearTimeout(resetTimer)
      resetTimer = window.setTimeout(() => {
        button.textContent = 'Copy'
        button.setAttribute('aria-label', label)
      }, 1600)
    })()
  })
  return button
}

function buildCommandBlock(command: string, label: string, showPrompt = false): HTMLElement {
  const wrapper = el('div', undefined, 'vf-landing-code-wrap')
  if (showPrompt) {
    const prompt = el('span', '$', 'vf-landing-code-prompt')
    prompt.setAttribute('aria-hidden', 'true')
    wrapper.append(prompt)
  }
  const pre = el('pre', undefined, 'vf-landing-code')
  const code = el('code', command)
  pre.append(code)
  wrapper.append(pre, buildCopyButton(command, label))
  return wrapper
}

function createSkeletonStack(): HTMLElement {
  const stack = el('div', undefined, 'vf-skeleton-stack')
  stack.setAttribute('aria-hidden', 'true')
  stack.append(
    el('div', undefined, 'vf-skeleton vf-skeleton-line is-medium'),
    el('div', undefined, 'vf-skeleton vf-skeleton-line is-short'),
    el('div', undefined, 'vf-skeleton vf-skeleton-card'),
  )
  return stack
}

function renderDemoFindings(result: DemoReviewResult): HTMLElement {
  const list = el('div', undefined, 'vf-landing-finding-list')
  const sorted = [...result.findings].sort(
    (a, b) => SEVERITY_ORDER.indexOf(a.severity) - SEVERITY_ORDER.indexOf(b.severity),
  )
  for (const finding of sorted) {
    const card = el('article', undefined, 'vf-landing-finding')
    const header = el('div', undefined, 'vf-landing-finding-head')
    header.append(el('h3', finding.title, 'vf-landing-finding-title'))

    const badges = el('div', undefined, 'vf-landing-badge-row')
    badges.append(
      el('span', finding.severity, `vf-landing-pill vf-landing-sev-${finding.severity}`),
    )
    if (finding.citation_verified === true) {
      badges.append(el('span', 'citation verified', 'vf-landing-pill vf-landing-pill-verified'))
    }
    header.append(badges)
    card.append(header)

    const locationText = finding.file
      ? `${finding.file}${finding.line !== undefined ? `:${finding.line}` : ''}`
      : 'Location not reported'
    card.append(el('p', locationText, 'vf-landing-finding-loc'))

    if (finding.evidence) {
      card.append(el('p', finding.evidence, 'vf-landing-finding-evidence'))
    }
    list.append(card)
  }
  return list
}

function renderDemoMeta(result: DemoReviewResult): HTMLElement {
  const metaParts: string[] = [`Job ${result.job_id}`]
  if (result.files_reviewed !== undefined) {
    metaParts.push(`${result.files_reviewed} ${result.files_reviewed === 1 ? 'file' : 'files'}`)
  }
  if (result.model_status || result.model) {
    metaParts.push(`model ${modelSummary(result.model_status, result.model)}`)
  }
  if (result.truncated) {
    metaParts.push('input truncated')
  }
  if (result.rate_limit) {
    const rl = result.rate_limit
    metaParts.push(
      rl.limit !== undefined
        ? `rate limit ${rl.remaining}/${rl.limit} remaining`
        : `rate limit ${rl.remaining} remaining`,
    )
  }
  return el('p', metaParts.join(' · '), 'vf-landing-demo-meta')
}

function renderDemoProgress(container: HTMLElement, result: DemoReviewResult): void {
  container.replaceChildren()
  const head = el('div', undefined, 'vf-landing-demo-status-row')
  const statusPill = el('span', undefined, 'vf-landing-pill vf-landing-status-running')
  statusPill.append(el('span', undefined, 'vf-dot vf-dot-live'), document.createTextNode(result.status))
  head.append(el('h3', 'Review in progress', 'vf-landing-demo-heading'), statusPill)
  container.append(
    head,
    el(
      'p',
      'Polling /v1/open/reviews every 3 seconds until completion (client timeout: 5 minutes).',
      'vf-landing-muted',
    ),
    renderDemoMeta(result),
    createSkeletonStack(),
  )
}

function renderDemoResult(container: HTMLElement, result: DemoReviewResult): void {
  container.replaceChildren()
  const head = el('div', undefined, 'vf-landing-demo-status-row')
  const headingText =
    result.status === 'completed'
      ? `Review completed (${result.findings.length} ${result.findings.length === 1 ? 'finding' : 'findings'})`
      : `Review ${result.status}`
  const statusClass =
    result.status === 'completed'
      ? 'vf-landing-status-completed'
      : 'vf-landing-status-failed'
  head.append(
    el('h3', headingText, 'vf-landing-demo-heading'),
    el('span', result.status, `vf-landing-pill ${statusClass}`),
  )
  container.append(head, renderDemoMeta(result))

  if (result.truncated) {
    container.append(
      el(
        'p',
        'Input was truncated to fit reviewer bounds; review coverage does not include omitted lines.',
        'vf-landing-callout vf-landing-callout-warn',
      ),
    )
  }

  if (result.coverage) {
    container.append(el('p', openReviewCoverageSummary(result.coverage), 'vf-landing-coverage'))
  }

  if (result.warnings?.length) {
    const warningBox = el('div', undefined, 'vf-landing-callout vf-landing-callout-warn')
    warningBox.append(el('strong', 'Warnings'))
    for (const warning of result.warnings) {
      warningBox.append(el('p', warning))
    }
    container.append(warningBox)
  }

  if (result.status !== 'completed') {
    container.append(
      el(
        'p',
        result.status === 'failed'
          ? 'The review failed before findings were returned.'
          : 'The review was cancelled before completion.',
        'vf-landing-muted',
      ),
    )
    return
  }

  if (!result.findings.length) {
    container.append(el('p', demoEmptyFindingsMessage(result.model_status), 'vf-landing-empty'))
    return
  }

  container.append(renderDemoFindings(result))
}

function renderDemoError(container: HTMLElement, heading: string, message: string): void {
  container.replaceChildren()
  const box = el('div', undefined, 'vf-landing-callout vf-landing-callout-error')
  box.append(el('h3', heading, 'vf-landing-demo-heading'), el('p', message))
  container.append(box)
}

function installLandingStyle(): void {
  // Landing styles are loaded statically via src/styles/landing.css in src/main.ts.
}

function buildHero(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-hero')
  mountHeroBackdrop(section, { signal: mountSignal })

  const container = el('div', undefined, 'vf-landing-container')
  const content = el('div', undefined, 'vf-hero-content')

  const badge = el('div', undefined, 'vf-hero-badge')
  badge.append(
    el('span', undefined, 'vf-hero-badge-dot'),
    document.createTextNode('OPEN CODE REVIEW · SECURITY · SANDBOX'),
  )

  content.append(
    badge,
    el('h1', 'Verified code review for PRs, diffs, and security.'),
    el(
      'p',
      'Deterministic citation-verified reviews for public GitHub pull requests and unified diffs — paired with OSV.dev dependency checks, static runtime rules, and an isolated E2B coding sandbox. Zero account or API key required.',
      'vf-landing-lead',
    ),
  )

  const actions = el('div', undefined, 'vf-landing-actions')
  const primaryCta = el('a', 'Review a public PR', 'vf-landing-btn vf-landing-btn-primary')
  primaryCta.href = '/review'
  const workspaceCta = el('a', 'Open Workspace', 'vf-landing-btn vf-landing-btn-secondary')
  workspaceCta.href = '/workspace'
  const secondaryCta = el('a', 'Try live demo', 'vf-landing-btn vf-landing-btn-secondary')
  secondaryCta.href = '#demo'
  if (onNavigate) {
    primaryCta.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/review')
    })
    workspaceCta.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/workspace')
    })
  }
  secondaryCta.addEventListener('click', (event) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
    event.preventDefault()
    scrollToSection('demo', true)
  })
  actions.append(primaryCta, workspaceCta, secondaryCta)

  const installBox = el('div', undefined, 'vf-landing-hero-install')
  installBox.append(
    el('p', 'Or review local git diffs directly from your terminal:', 'vf-landing-hero-install-label'),
    buildCommandBlock(INSTALL_COMMANDS.cliNpx, 'Copy CLI review command', true),
  )

  const specs = el('div', undefined, 'vf-hero-specs')
  const specItems: ReadonlyArray<{ value: string; label: string }> = [
    { value: PRICING_FACTS.priceLabel, label: 'Free open access' },
    { value: `${PRICING_FACTS.reviewsPerHourPerIp} / hr`, label: 'Default limit per IP' },
    { value: `${PRICING_FACTS.maxFiles} files`, label: `Up to ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars` },
    { value: 'OSV + E2B', label: 'Security & cloud sandbox' },
  ]
  for (const spec of specItems) {
    const cell = el('div', undefined, 'vf-hero-spec')
    cell.append(el('strong', spec.value), el('span', spec.label))
    specs.append(cell)
  }

  content.append(actions, installBox, specs)
  container.append(content)
  section.append(container)
  return section
}

function buildHowItWorks(): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'HOW IT WORKS', 'vf-landing-eyebrow'),
    el('h2', 'Three steps from diff to verified findings'),
    el('p', 'Submit a public GitHub pull request or raw unified diff and inspect every finding alongside its coverage metadata.'),
  )

  const grid = el('div', undefined, 'vf-landing-grid-3')
  const steps = [
    {
      num: '01',
      title: 'Paste a PR link or diff',
      body: 'Submit any public GitHub pull request URL at /review, paste a diff in /workspace, or call /v1/open/reviews with no account or API key.',
    },
    {
      num: '02',
      title: 'Review runs, chunked if large',
      body: 'Inputs up to 50 files and 2,000,000 characters are prepared and split into chunks of at most 400,000 characters (up to 20 chunks).',
    },
    {
      num: '03',
      title: 'Findings with verified citations and coverage',
      body: 'Every finding is checked against submitted code lines, and the response reports verified/dropped citations plus chunk and file coverage.',
    },
  ]

  steps.forEach((step, idx) => {
    const card = el('article', undefined, 'vf-landing-card')
    card.dataset.reveal = ''
    card.style.setProperty('--stagger-index', String(idx))
    card.append(
      el('span', step.num, 'vf-landing-step-num'),
      el('h3', step.title),
      el('p', step.body),
    )
    grid.append(card)
  })

  container.append(head, grid)
  section.append(container)
  return section
}

function buildDifferentiators(): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'WHY VERIFORGE', 'vf-landing-eyebrow'),
    el('h2', 'Built to report what was verified — and what was not'),
    el('p', 'No hidden truncation, no fabricated clean checks, and no inflated claims about training banks.'),
  )

  const grid = el('div', undefined, 'vf-landing-grid-2')
  const items = [
    {
      kicker: 'CITATION CHECK',
      title: 'Deterministic citation verification',
      body: 'Findings whose cited line does not match the submitted code are dropped before display, and both verified and dropped citation counts are reported in the coverage metadata.',
    },
    {
      kicker: 'COVERAGE METADATA',
      title: 'Explicit coverage reporting',
      body: 'Each review reports chunks reviewed, files reviewed, any failed chunk indexes, and whether input was truncated. Incomplete coverage is stated plainly, never hidden.',
    },
    {
      kicker: 'SCALE BOUNDS',
      title: 'Large-diff chunking',
      body: `Accepts up to ${PRICING_FACTS.maxFiles} files and ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} characters, splitting large inputs into chunks of at most ${PRICING_FACTS.maxChunkCharacters.toLocaleString('en-US')} characters and at most ${PRICING_FACTS.maxChunks} chunks.`,
    },
    {
      kicker: 'HONEST BASELINE',
      title: 'Production bug bank (107 embedded seed entries)',
      body: 'The production bug bank ships with 107 embedded seed entries (2 adjudicated Markdown + 105 promoted public PR-review patterns) — still small, and growing through adjudication of real misses.',
    },
  ]

  items.forEach((item, idx) => {
    const card = el('article', undefined, 'vf-landing-card')
    card.dataset.reveal = ''
    card.style.setProperty('--stagger-index', String(idx))
    card.append(
      el('span', item.kicker, 'vf-card-kicker'),
      el('h3', item.title),
      el('p', item.body),
    )
    grid.append(card)
  })

  container.append(head, grid)
  section.append(container)
  return section
}

function buildLiveDemo(mountSignal: AbortSignal): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'demo'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'LIVE DEMO', 'vf-landing-eyebrow'),
    el('h2', 'Run a live diff review'),
    el(
      'p',
      'Edit the sample unified diff below or paste your own. Submitting calls POST /v1/open/reviews and polls GET /v1/open/reviews/{job_id} directly — no simulated responses.',
    ),
  )

  const card = el('div', undefined, 'vf-landing-demo-card')
  card.dataset.reveal = ''

  const chrome = el('div', undefined, 'vf-demo-chrome')
  const chromeLeft = el('div', undefined, 'vf-demo-chrome-left')
  const dots = el('div', undefined, 'vf-demo-chrome-dots')
  dots.setAttribute('aria-hidden', 'true')
  dots.append(el('span'), el('span'), el('span'))
  chromeLeft.append(dots, el('span', 'internal/users/store.go · unified diff', 'vf-demo-chrome-file'))
  chrome.append(chromeLeft, el('span', 'POST /v1/open/reviews', 'vf-demo-chrome-endpoint'))

  const body = el('div', undefined, 'vf-demo-body')
  const form = el('form')
  const label = el('label', 'Unified diff input', 'vf-landing-label')
  const textareaId = 'vf-landing-demo-diff'
  label.htmlFor = textareaId

  const textarea = el('textarea', undefined, 'vf-landing-textarea')
  textarea.id = textareaId
  textarea.name = 'diff'
  textarea.spellcheck = false
  textarea.value = DEMO_SAMPLE_DIFF

  const controls = el('div', undefined, 'vf-landing-demo-controls')
  const buttonGroup = el('div', undefined, 'vf-landing-demo-btn-group')
  const runButton = el('button', 'Run live review', 'vf-landing-btn vf-landing-btn-primary')
  runButton.type = 'submit'
  const resetButton = el('button', 'Reset sample diff', 'vf-landing-btn vf-landing-btn-secondary')
  resetButton.type = 'button'
  buttonGroup.append(runButton, resetButton)

  const hint = el(
    'p',
    `Client demo guard: up to ${DEMO_MAX_DIFF_CHARS.toLocaleString('en-US')} characters. Per-IP rate limit applies.`,
    'vf-landing-demo-hint',
  )
  controls.append(buttonGroup, hint)

  const output = el('div', undefined, 'vf-landing-demo-output')
  output.setAttribute('aria-live', 'polite')
  output.setAttribute('role', 'region')
  output.setAttribute('aria-label', 'Live review output')

  const staleNotice = el(
    'div',
    undefined,
    'vf-landing-callout vf-landing-callout-warn vf-landing-demo-stale',
  )
  const resultsBody = el('div', undefined, 'vf-landing-demo-results')

  let running = false
  let displayedResultDiff: string | null = null
  let displayedStale = false

  function updateStaleNotice(attachIfConnected = true): void {
    const nextStale = isDemoResultStale(displayedResultDiff, textarea.value)
    if (nextStale === displayedStale) return
    displayedStale = nextStale
    resultsBody.classList.toggle('vf-landing-demo-results-stale', nextStale)
    if (nextStale) {
      staleNotice.replaceChildren(
        el('strong', 'Diff changed since this review'),
        el('p', DEMO_STALE_RESULT_MESSAGE),
      )
      if (attachIfConnected && resultsBody.isConnected && !staleNotice.isConnected) {
        output.prepend(staleNotice)
      }
    } else {
      staleNotice.remove()
      staleNotice.replaceChildren()
    }
  }

  textarea.addEventListener(
    'input',
    () => {
      updateStaleNotice()
    },
    { signal: mountSignal },
  )

  resetButton.addEventListener('click', () => {
    if (running) return
    textarea.value = DEMO_SAMPLE_DIFF
    displayedResultDiff = null
    updateStaleNotice(false)
    output.replaceChildren()
  })

  form.addEventListener('submit', (event) => {
    event.preventDefault()
    if (running) return

    const submittedDiff = textarea.value
    const validated = buildDemoReviewRequest(submittedDiff)
    if (!validated.ok) {
      displayedResultDiff = null
      updateStaleNotice(false)
      renderDemoError(output, 'Check the diff input', validated.error)
      textarea.focus()
      return
    }

    running = true
    runButton.disabled = true
    resetButton.disabled = true
    runButton.textContent = 'Running review…'
    displayedResultDiff = null
    updateStaleNotice(false)
    output.replaceChildren()
    const statusHead = el('div', undefined, 'vf-landing-demo-status-row')
    const submittingPill = el('span', undefined, 'vf-landing-pill vf-landing-status-running')
    submittingPill.append(el('span', undefined, 'vf-dot vf-dot-live'), document.createTextNode('submitting'))
    statusHead.append(el('h3', 'Submitting diff', 'vf-landing-demo-heading'), submittingPill)
    output.append(
      statusHead,
      el('p', 'Sending diff to /v1/open/reviews…', 'vf-landing-muted'),
      createSkeletonStack(),
    )

    void (async () => {
      try {
        const finalResult = await runDemoReview(validated.request, {
          signal: mountSignal,
          onProgress: (progressResult) => {
            if (!isTerminalOpenStatus(progressResult.status)) {
              renderDemoProgress(output, progressResult)
            }
          },
        })
        if (mountSignal.aborted) return
        displayedResultDiff = submittedDiff
        renderDemoResult(resultsBody, finalResult)
        updateStaleNotice(false)
        if (displayedStale) {
          output.replaceChildren(staleNotice, resultsBody)
        } else {
          output.replaceChildren(resultsBody)
        }
      } catch (error) {
        if (mountSignal.aborted) return
        displayedResultDiff = null
        updateStaleNotice(false)
        renderDemoError(
          output,
          'Review could not complete',
          error instanceof Error ? error.message : 'The review service could not be reached.',
        )
      } finally {
        running = false
        runButton.disabled = false
        resetButton.disabled = false
        runButton.textContent = 'Run live review'
      }
    })()
  })

  form.append(label, textarea, controls)
  body.append(form, output)
  card.append(chrome, body)
  container.append(head, card)
  section.append(container)
  return section
}

function buildPricing(onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'pricing'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'PRICING', 'vf-landing-eyebrow'),
    el('h2', 'Free open access'),
    el('p', PRICING_FACTS.paidPlanStatus),
  )

  const wrap = el('div', undefined, 'vf-landing-pricing-wrap')

  const planCard = el('article', undefined, 'vf-landing-card')
  planCard.dataset.reveal = ''
  planCard.append(
    el('span', 'OPEN ACCESS', 'vf-card-kicker'),
    el('h3', 'No account, no API key'),
    el('p', PRICING_FACTS.priceLabel, 'vf-landing-price-tag'),
    el(
      'p',
      `${PRICING_FACTS.accessModel}. Default limit is ${PRICING_FACTS.reviewsPerHourPerIp} open reviews per hour per IP.`,
    ),
  )
  const selfHostNote = el('p', 'Need your own limits or private repositories? ', 'vf-landing-doc-note')
  const selfHostLink = el('a', 'Self-host from the GitHub repository', 'vf-landing-inline-link')
  selfHostLink.href = GITHUB_REPO_URL
  selfHostLink.target = '_blank'
  selfHostLink.rel = 'noopener noreferrer'
  selfHostNote.append(selfHostLink, document.createTextNode('. '))
  const fullPricingLink = el('a', 'View full pricing & comparison →', 'vf-landing-inline-link')
  fullPricingLink.href = '/pricing'
  if (onNavigate) {
    fullPricingLink.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/pricing')
    })
  }
  selfHostNote.append(fullPricingLink)
  planCard.append(selfHostNote)

  const limitsCard = el('article', undefined, 'vf-landing-card')
  limitsCard.dataset.reveal = ''
  limitsCard.style.setProperty('--stagger-index', '1')
  limitsCard.append(el('span', 'REAL BOUNDS', 'vf-card-kicker'), el('h3', 'Current open-access limits'))

  const tileGrid = el('div', undefined, 'vf-limits-grid')
  const metricTiles: ReadonlyArray<{ target: number; suffix?: string; label: string }> = [
    { target: PRICING_FACTS.reviewsPerHourPerIp, suffix: ' / hr', label: 'Reviews per IP (default)' },
    { target: PRICING_FACTS.maxFiles, label: 'Max files per review' },
    { target: PRICING_FACTS.maxCharacters, label: 'Max characters per review' },
    { target: PRICING_FACTS.maxChunks, label: `Chunks (up to ${PRICING_FACTS.maxChunkCharacters.toLocaleString('en-US')} chars each)` },
  ]
  for (const item of metricTiles) {
    const tile = el('div', undefined, 'vf-limit-tile')
    const strong = el('strong', `${item.target.toLocaleString('en-US')}${item.suffix ?? ''}`)
    strong.dataset.reveal = ''
    strong.dataset.countTarget = String(item.target)
    if (item.suffix) strong.dataset.countSuffix = item.suffix
    tile.append(strong, el('span', item.label))
    tileGrid.append(tile)
  }
  limitsCard.append(tileGrid)

  const list = el('ul', undefined, 'vf-landing-list')
  list.append(
    el('li', 'Coverage and truncation are reported explicitly on every response'),
    el('li', 'GitHub App webhook: 20 reviews/hour/installation on public or installed repositories'),
  )
  limitsCard.append(list)

  wrap.append(planCard, limitsCard)
  container.append(head, wrap)
  section.append(container)
  return section
}

function buildDocs(onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'docs'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'DOCS', 'vf-landing-eyebrow'),
    el('h2', 'CLI, SDK, MCP, and HTTP API'),
    el('p', 'Use the web UI, local CLI, TypeScript SDK, stdio MCP server, or call the open HTTP endpoint directly.'),
  )

  const grid = el('div', undefined, 'vf-landing-grid-2')

  const cliCard = el('article', undefined, 'vf-landing-card vf-landing-docs-stack')
  cliCard.dataset.reveal = ''
  const cliNote = el('p', undefined, 'vf-landing-doc-note')
  cliNote.append(
    document.createTextNode('Global install provides the '),
    el('code', INSTALL_COMMANDS.cliBinary, 'vf-landing-inline-code'),
    document.createTextNode(' binary.'),
  )
  cliCard.append(
    el('span', 'TERMINAL', 'vf-card-kicker'),
    el('h3', 'CLI'),
    buildCommandBlock(INSTALL_COMMANDS.cliNpx, 'Copy npx CLI review command', true),
    buildCommandBlock(INSTALL_COMMANDS.cliGlobal, 'Copy global CLI install command', true),
    cliNote,
  )

  const sdkCard = el('article', undefined, 'vf-landing-card vf-landing-docs-stack')
  sdkCard.dataset.reveal = ''
  sdkCard.style.setProperty('--stagger-index', '1')
  sdkCard.append(
    el('span', 'NODE / TYPESCRIPT', 'vf-card-kicker'),
    el('h3', 'TypeScript SDK'),
    buildCommandBlock(INSTALL_COMMANDS.sdk, 'Copy SDK install command', true),
    el('p', 'Submit open pull request or unified diff reviews and poll results from Node or TypeScript.', 'vf-landing-doc-note'),
  )

  const mcpCard = el('article', undefined, 'vf-landing-card vf-landing-docs-stack')
  mcpCard.dataset.reveal = ''
  mcpCard.style.setProperty('--stagger-index', '2')
  const mcpNote = el('p', undefined, 'vf-landing-doc-note')
  mcpNote.append(
    document.createTextNode('Runs the stdio MCP server (binary name '),
    el('code', INSTALL_COMMANDS.mcpBinary, 'vf-landing-inline-code'),
    document.createTextNode(').'),
  )
  mcpCard.append(
    el('span', 'AGENT PROTOCOL', 'vf-card-kicker'),
    el('h3', 'MCP server'),
    buildCommandBlock(INSTALL_COMMANDS.mcpNpx, 'Copy MCP server command', true),
    mcpNote,
  )

  const apiCard = el('article', undefined, 'vf-landing-card vf-landing-docs-stack')
  apiCard.dataset.reveal = ''
  apiCard.style.setProperty('--stagger-index', '3')
  apiCard.append(
    el('span', 'DIRECT HTTP', 'vf-card-kicker'),
    el('h3', 'Open HTTP API'),
    buildCommandBlock(INSTALL_COMMANDS.apiSubmitCurl, 'Copy curl submit command'),
    buildCommandBlock(INSTALL_COMMANDS.apiPollCurl, 'Copy curl poll command'),
    el(
      'p',
      'Pass exactly one of pull_request_url or diff in the JSON body. No Authorization header is required.',
      'vf-landing-doc-note',
    ),
  )

  grid.append(cliCard, sdkCard, mcpCard, apiCard)

  const linksRow = el('div', undefined, 'vf-landing-doc-links')
  const attachInternal = (a: HTMLAnchorElement, path: string): void => {
    if (!onNavigate) return
    a.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate(path)
    })
  }
  const fullDocsLink = el('a', 'Read full documentation (/docs) →', 'vf-landing-inline-link')
  fullDocsLink.href = '/docs'
  attachInternal(fullDocsLink, '/docs')
  const reviewLink = el('a', 'Open PR review (/review)', 'vf-landing-inline-link')
  reviewLink.href = '/review'
  attachInternal(reviewLink, '/review')
  const workspaceLink = el('a', 'Diff & code workspace (/workspace)', 'vf-landing-inline-link')
  workspaceLink.href = '/workspace'
  attachInternal(workspaceLink, '/workspace')
  const settingsLink = el('a', 'Settings & GitHub App (/settings)', 'vf-landing-inline-link')
  settingsLink.href = '/settings'
  attachInternal(settingsLink, '/settings')
  const repoLink = el('a', 'Source & self-hosting on GitHub', 'vf-landing-inline-link')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  linksRow.append(fullDocsLink, reviewLink, workspaceLink, settingsLink, repoLink)

  container.append(head, grid, linksRow)
  section.append(container)
  return section
}

function buildCapabilities(onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'features'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'PLATFORM CAPABILITIES', 'vf-landing-eyebrow'),
    el('h2', 'Four verification surfaces, one auditable backend'),
    el(
      'p',
      'Every surface below runs against live Veriforge services or browser-local scanners — zero placeholder dashboards or simulated responses.',
    ),
  )

  const grid = el('div', undefined, 'vf-landing-grid-2')
  const pillars: ReadonlyArray<{
    kicker: string
    title: string
    metric: string
    body: string
    ctaLabel: string
    href: string
    external?: boolean
  }> = [
    {
      kicker: 'PR TRIAGE & GITHUB APP',
      title: 'Public PR reviews & automated comments',
      metric: '30/hr open · 20/hr GitHub App',
      body: 'Paste any public GitHub PR URL at /review for immediate triage, or install veriforge-code-review on public or private repositories for idempotent PR comments.',
      ctaLabel: 'Open PR Review',
      href: '/review',
    },
    {
      kicker: 'DIFF VERIFICATION',
      title: 'Citation-verified code & diff review',
      metric: '50 files · 2M chars · 20 chunks',
      body: 'Paste raw code or unified diffs in /verify. Findings are deterministically grounded against dispatched lines, with verified/dropped citation counts reported explicitly.',
      ctaLabel: 'Open Verify Code',
      href: '/verify',
    },
    {
      kicker: 'SECURITY AUDIT',
      title: 'Browser-local OSV.dev & 9 runtime rules',
      metric: '4 ecosystems · 0 source sent',
      body: 'Scan package.json, go.mod, Cargo.toml, and requirements.txt against live OSV.dev advisories (names/versions only) alongside 9 deterministic runtime security rules.',
      ctaLabel: 'Open Security Audit',
      href: '/secure',
    },
    {
      kicker: 'CODING AGENT & E2B SANDBOX',
      title: 'Multi-file edits & isolated execution',
      metric: '10s cap · no-internet sandbox',
      body: 'Iterate on files with the Coding Agent, preview diffs in browser memory, and execute Python (.py) or Node (.js/.mjs) code inside ephemeral no-internet E2B sandboxes.',
      ctaLabel: 'Open Coding Workspace',
      href: '/workspace',
    },
  ]

  pillars.forEach((pillar, idx) => {
    const card = el('article', undefined, 'vf-landing-card vf-landing-feature-card')
    card.dataset.reveal = ''
    card.style.setProperty('--stagger-index', String(idx))
    const top = el('div', undefined, 'vf-landing-feature-top')
    top.append(
      el('span', pillar.kicker, 'vf-card-kicker'),
      el('span', pillar.metric, 'vf-landing-feature-metric'),
    )
    const link = el('a', `${pillar.ctaLabel} →`, 'vf-landing-inline-link vf-landing-feature-link')
    link.href = pillar.href
    if (pillar.external) {
      link.target = '_blank'
      link.rel = 'noopener noreferrer'
    } else if (onNavigate) {
      link.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        onNavigate(pillar.href)
      })
    }
    card.append(top, el('h3', pillar.title), el('p', pillar.body), link)
    grid.append(card)
  })

  container.append(head, grid)
  section.append(container)
  return section
}

function buildLandingFaq(onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'faq'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'COMMON QUESTIONS', 'vf-landing-eyebrow'),
    el('h2', 'Straight answers, zero marketing fluff'),
    el('p', 'Verified details on pricing, citation verification, private repos, and sandbox isolation.'),
  )

  const items: ReadonlyArray<{ q: string; a: string }> = [
    {
      q: 'Is Veriforge free, and do I need an account or API key?',
      a: 'Yes — open access is $0 today with no account and no API key required (default 30 requests/hour/IP). There is no paid plan or checkout today, and limits may change.',
    },
    {
      q: 'How does deterministic citation verification reduce false positives?',
      a: 'Every candidate finding quote is checked verbatim against submitted code lines (±5 line drift repair, [REDACTED] wildcard support). Ungrounded quotes are dropped before display and counted openly in coverage.citations_dropped.',
    },
    {
      q: 'Can I use Veriforge on private repositories?',
      a: 'Yes — install the veriforge-code-review GitHub App on selected private repositories (private reviews omit public links and skip comparator recording), or self-host Veriforge from GitHub with your own model and E2B keys.',
    },
    {
      q: 'What are the real limits and gaps today?',
      a: 'Reviews cap at 50 files / 2,000,000 chars / 20 chunks; E2B runs Python 3.11 or Node 20 stdlib for up to 10s with no internet; the embedded Bug Bank has 107 seed entries (2 adjudicated Markdown + 105 promoted public PR-review patterns) and uses a 384-dim non-neural hashed n-gram embedder.',
    },
  ]

  const grid = el('div', undefined, 'vf-faq-grid')
  items.forEach((item, index) => {
    const details = el('details', undefined, 'vf-faq-item')
    if (index < 2) details.open = true
    details.append(el('summary', item.q), el('p', item.a, 'vf-faq-answer'))
    grid.append(details)
  })

  const moreRow = el('div', undefined, 'vf-landing-doc-links')
  const docsLink = el('a', 'Read full documentation & honest limitations (/docs) →', 'vf-landing-inline-link')
  docsLink.href = '/docs#limitations'
  const pricingLink = el('a', 'Compare access modes & limits (/pricing) →', 'vf-landing-inline-link')
  pricingLink.href = '/pricing'
  if (onNavigate) {
    docsLink.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/docs#limitations')
    })
    pricingLink.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/pricing')
    })
  }
  moreRow.append(docsLink, pricingLink)

  container.append(head, grid, moreRow)
  section.append(container)
  return section
}

function buildFinalCta(onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  const container = el('div', undefined, 'vf-landing-container')
  const band = el('div', undefined, 'vf-landing-final-cta')
  band.dataset.reveal = ''

  const copy = el('div', undefined, 'vf-landing-final-cta-copy')
  copy.append(
    el('p', 'START NOW', 'vf-landing-eyebrow'),
    el('h2', 'Verify your next pull request in 60 seconds'),
    el(
      'p',
      'Run a citation-verified review in the browser, install the GitHub App on your repositories, or call the open CLI directly from your terminal.',
    ),
  )

  const actions = el('div', undefined, 'vf-landing-final-cta-actions')
  const reviewBtn = el('a', 'Review a public PR', 'vf-landing-btn vf-landing-btn-primary')
  reviewBtn.href = '/review'
  const ghBtn = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary')
  ghBtn.href = GITHUB_APP_INSTALL_URL
  ghBtn.target = '_blank'
  ghBtn.rel = 'noopener noreferrer'
  const docsBtn = el('a', 'Read documentation', 'vf-landing-btn vf-landing-btn-secondary')
  docsBtn.href = '/docs'

  if (onNavigate) {
    reviewBtn.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/review')
    })
    docsBtn.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate('/docs')
    })
  }

  actions.append(reviewBtn, ghBtn, docsBtn)
  band.append(copy, actions)
  container.append(band)
  section.append(container)
  return section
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
  document.title = 'Veriforge — open code review, security audit & coding sandbox'

  if (activeMountController) {
    activeMountController.abort()
  }
  activeMountController = new AbortController()
  const mountSignal = activeMountController.signal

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
        `No page matches "${displayPath}". The Veriforge overview and live demo are available below.`,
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
    buildLiveDemo(mountSignal),
    buildCapabilities(options.onNavigate),
    buildHowItWorks(),
    buildDifferentiators(),
    buildPricing(options.onNavigate),
    buildDocs(options.onNavigate),
    buildLandingFaq(options.onNavigate),
    buildFinalCta(options.onNavigate),
  )
  wrapper.append(header, main, createPublicFooter({ signal: mountSignal, onNavigate: options.onNavigate }))
  root.replaceChildren(wrapper)
  observeReveals(wrapper, mountSignal)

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

  if (!options.onNavigate) {
    activePopstateHandler = () => {
      const nextRoute = routeForPath(window.location.pathname)
      if (nextRoute.page !== 'landing') {
        window.location.reload()
        return
      }
      applyLandingRouteUpdate(nextRoute)
    }
    window.addEventListener('popstate', activePopstateHandler)
  }

  if (route.section) {
    const initialSection = route.section
    queueMicrotask(() => scrollToSection(initialSection, false))
  }

  return () => {
    if (activeMountController) {
      activeMountController.abort()
      activeMountController = undefined
    }
    if (activePopstateHandler) {
      window.removeEventListener('popstate', activePopstateHandler)
      activePopstateHandler = undefined
    }
  }
}
