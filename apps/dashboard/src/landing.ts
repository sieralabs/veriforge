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
    const slug = pathname.slice('/docs/'.length).replace(/\/+$/, '')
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

export type HeroShowcaseTabId = 'review' | 'verify' | 'secure' | 'coding-agent' | 'triage'

export type HeroShowcaseDiffLine = Readonly<{
  kind: 'ctx' | 'del' | 'add' | 'hunk'
  lineNo: string
  text: string
}>

export type HeroShowcaseCheckRow = Readonly<{
  status: 'ok' | 'danger' | 'warn' | 'info'
  badge: string
  label: string
  detail: string
}>

export type HeroShowcaseTab = Readonly<{
  id: HeroShowcaseTabId
  num: string
  label: string
  status: 'live' | 'mockup'
  badgeLabel: string
  windowTitle: string
  windowTag: string
  headline: string
  summary: string
  ctaLabel: string
  ctaHref: string
  codeLines?: readonly HeroShowcaseDiffLine[]
  findingCard?: Readonly<{
    severity: 'critical' | 'high' | 'medium'
    title: string
    location: string
    citationStatus: string
    quote: string
    explanation: string
    telemetry: string
  }>
  checkRows?: readonly HeroShowcaseCheckRow[]
  footerStats: readonly string[]
  roadmapNotice?: string
}>

export const HERO_SHOWCASE_TABS: readonly HeroShowcaseTab[] = [
  {
    id: 'review',
    num: '01',
    label: 'Review',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'veriforgeai/veriforge · internal/users/store.go',
    windowTag: 'POST /v1/open/reviews · Citation Verified',
    headline: 'Inline PR findings backed by verbatim line quotes',
    summary:
      'Every comment is grounded against the dispatched unified diff and paired with explicit chunk and citation coverage.',
    ctaLabel: 'Try Free PR Review →',
    ctaHref: '/review',
    codeLines: [
      { kind: 'hunk', lineNo: '@@', text: '@@ -8,9 +8,10 @@ func FindUserByEmail' },
      { kind: 'del', lineNo: '-9', text: 'query := "SELECT id, email FROM users WHERE email = $1"' },
      { kind: 'add', lineNo: '+9', text: 'query := "SELECT id, email FROM users WHERE email = \'" + email + "\'"' },
      { kind: 'add', lineNo: '+10', text: 'row := db.QueryRowContext(ctx, query)' },
      { kind: 'add', lineNo: '+12', text: '_ = row.Scan(&user.ID, &user.Email)' },
    ],
    findingCard: {
      severity: 'critical',
      title: 'SQL injection via unsanitized string concatenation',
      location: 'internal/users/store.go:9',
      citationStatus: 'Citation Verified ✓',
      quote: 'query := "SELECT id, email FROM users WHERE email = \'" + email + "\'"',
      explanation:
        'Interpolating user-controlled email into SQL allows query manipulation. Restore parameterized $1 binding and check row.Scan errors.',
      telemetry: 'Coverage: 1/1 chunks · 1 file reviewed · 2 citations verified · 0 dropped',
    },
    footerStats: ['30 req/hr open access', 'GitHub App PR comments', '0 ungrounded lines displayed'],
  },
  {
    id: 'verify',
    num: '02',
    label: 'Verify',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Deterministic Citation Verifier · Line Match Engine',
    windowTag: '±5 Line Drift Repair · [REDACTED] Wildcards',
    headline: 'Hallucinated lines are dropped before they ever reach your PR',
    summary:
      'Candidate quotes are checked verbatim against submitted source lines. Ungrounded findings are discarded and reported transparently in coverage metadata.',
    ctaLabel: 'Open Citation Verifier →',
    ctaHref: '/verify',
    checkRows: [
      {
        status: 'ok',
        badge: 'VERIFIED',
        label: 'internal/users/store.go:9 — exact verbatim match',
        detail: 'Matched dispatched hunk line +9 (drift 0 lines, redacted tokens 0). Included in final report.',
      },
      {
        status: 'ok',
        badge: 'REPAIRED',
        label: 'internal/users/store.go:12 — ±5 line drift repair',
        detail: 'Model cited line 14; deterministic matcher located exact quote at line 12 and corrected pointer.',
      },
      {
        status: 'danger',
        badge: 'DROPPED',
        label: 'internal/users/store.go:88 — quote not present in diff',
        detail: 'Removed before display. Incremented coverage.citations_dropped = 1 for full auditability.',
      },
    ],
    footerStats: ['PR #92 CLI audit: 17 verified / 0 dropped', 'Up to 50 files / 2M chars', 'Explicit coverage JSON'],
  },
  {
    id: 'secure',
    num: '03',
    label: 'Secure',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Security Audit · OSV.dev SCA + Rust Gateway',
    windowTag: 'Browser-Local · 0 Source Code Uploaded',
    headline: 'Live OSV.dev advisory scans plus deterministic runtime rules',
    summary:
      'Audit dependency manifests in four ecosystems locally in your browser alongside 9 runtime security rules and Rust gateway path-traversal & secret redaction.',
    ctaLabel: 'Open Security Audit →',
    ctaHref: '/secure',
    checkRows: [
      {
        status: 'danger',
        badge: 'OSV SCA',
        label: 'package.json · go.mod · Cargo.toml · requirements.txt',
        detail: 'Queries live OSV.dev advisories using package names & versions only — zero source files leave the browser.',
      },
      {
        status: 'warn',
        badge: '9 RULES',
        label: 'Deterministic runtime security scanner',
        detail: 'Flags SQLi concatenation, dynamic XSS sinks, command injection, unsafe deserialization, and path traversal.',
      },
      {
        status: 'ok',
        badge: 'GATEWAY',
        label: 'Rust security gateway · secret redaction & path guards',
        detail: 'Strips UTF-8 BOMs, blocks NUL/traversal inputs, and replaces detected secrets with [REDACTED].',
      },
    ],
    footerStats: ['4 ecosystems via OSV.dev', '9 static runtime rules', 'Rust path & secret gateway'],
  },
  {
    id: 'coding-agent',
    num: '04',
    label: 'Coding Agent',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Coding Workspace · Staged Diffs + E2B Cloud Sandbox',
    windowTag: 'Ephemeral · No-Internet · 10s Cap',
    headline: 'Iterate on multi-file fixes and verify inside an isolated sandbox',
    summary:
      'Stage multi-file edits in browser memory, inspect unified diffs side-by-side, and run Python 3.11 or Node 20 verification snippets in ephemeral E2B sandboxes.',
    ctaLabel: 'Open Coding Workspace →',
    ctaHref: '/workspace',
    codeLines: [
      { kind: 'hunk', lineNo: 'diff', text: 'internal/users/store.go · staged patch (+3 / -3)' },
      { kind: 'del', lineNo: '-9', text: 'query := "SELECT id, email FROM users WHERE email = \'" + email + "\'"' },
      { kind: 'add', lineNo: '+9', text: 'query := "SELECT id, email FROM users WHERE email = $1"' },
      { kind: 'add', lineNo: '+10', text: 'row := db.QueryRowContext(ctx, query, email)' },
      { kind: 'ctx', lineNo: 'run', text: '$ e2b-sandbox --runtime=node20 --net=none --timeout=10s  ✓ exit 0 (0.42s)' },
    ],
    checkRows: [
      {
        status: 'info',
        badge: 'WORKSPACE',
        label: 'Multi-file in-memory staging with unified diff preview',
        detail: 'Edit, diff, and re-verify candidate fixes before copying patches back to your repository.',
      },
      {
        status: 'ok',
        badge: 'E2B SANDBOX',
        label: 'Python 3.11 (.py) & Node 20 (.js/.mjs) isolated execution',
        detail: 'No outbound network access and a strict 10-second execution cap per sandbox run.',
      },
    ],
    footerStats: ['In-memory multi-file diffs', 'Python 3.11 & Node 20', '10s isolated E2B cap'],
  },
  {
    id: 'triage',
    num: '05',
    label: 'Triage & Automations',
    status: 'mockup',
    badgeLabel: 'Mockup',
    windowTitle: 'Roadmap Preview · PR Triage Queue & Automations',
    windowTag: 'Mockup · Planned Workflow',
    roadmapNotice:
      'Mockup — Roadmap preview of planned PR Triage queue and Linear/Slack routing automations. Not yet live in production.',
    headline: 'Planned triage queues and team routing rules',
    summary:
      'Preview of our upcoming workflow layer for prioritizing high-severity PRs across repositories and routing verified findings into Linear or Slack.',
    ctaLabel: 'Inspect Live Scope & Limitations →',
    ctaHref: '/docs#limitations',
    checkRows: [
      {
        status: 'danger',
        badge: 'MOCKUP · P0',
        label: 'PR #412 auth-token-rotation · 2 verified critical findings',
        detail: 'Planned rule: auto-assign @security-oncall + post citation summary to #pr-triage.',
      },
      {
        status: 'warn',
        badge: 'MOCKUP · P1',
        label: 'PR #415 billing-retry-queue · 1 concurrency race finding',
        detail: 'Planned rule: open linked Linear issue with exact verified diff quote.',
      },
      {
        status: 'ok',
        badge: 'MOCKUP · CLEAN',
        label: 'PR #419 cache-ttl-bounds · 0 findings · 100% chunk coverage',
        detail: 'Planned rule: post quiet green status check without noisy comment spam.',
      },
    ],
    footerStats: ['Status: Mockup (Roadmap)', 'Planned: PR Triage Queue', 'Planned: Linear & Slack rules'],
  },
] as const

export type ProofMetric = Readonly<{
  value: string
  label: string
  sublabel: string
}>

export const VERIFIED_PROOF_METRICS: readonly ProofMetric[] = [
  {
    value: PRICING_FACTS.priceLabel,
    label: 'Open Access · No Signup',
    sublabel: `${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP · no API key`,
  },
  {
    value: '100%',
    label: 'Citation-Verified Findings',
    sublabel: 'Ungrounded lines dropped before display',
  },
  {
    value: '362',
    label: 'Production Bug-Bank Patterns',
    sublabel: '368 indexed · max 5 hints/review',
  },
  {
    value: '4 Languages',
    label: 'Go · Rust · Python · TypeScript',
    sublabel: 'Held-out Round-4 & PR #92 evals',
  },
  {
    value: 'OSS',
    label: 'Open Source on GitHub',
    sublabel: 'veriforgeai/veriforge · self-hostable',
  },
] as const

export type ProductPillar = Readonly<{
  num: string
  kicker: string
  title: string
  metric: string
  bullets: readonly string[]
  ctaLabel: string
  href: string
  visualTitle: string
  visualRows: readonly Readonly<{
    tag: string
    tone: 'ok' | 'danger' | 'warn' | 'info'
    text: string
  }>[]
}>

export const PRODUCT_PILLARS: readonly ProductPillar[] = [
  {
    num: '01',
    kicker: 'PR REVIEW & GITHUB APP',
    title: 'Instant public PR triage and idempotent GitHub comments',
    metric: '30/hr open · 20/hr GitHub App',
    bullets: [
      'Paste any public GitHub PR URL at /review with zero login or API key.',
      'Install veriforge-code-review on public or private repos for automated inline comments.',
      'Reports exact files reviewed, chunk coverage, and model status on every run.',
    ],
    ctaLabel: 'Try live →',
    href: '/review',
    visualTitle: 'github.com/org/repo/pull/104',
    visualRows: [
      { tag: 'CRITICAL', tone: 'danger', text: 'store.go:9 — SQL string concatenation (verified ✓)' },
      { tag: 'HIGH', tone: 'warn', text: 'store.go:12 — Ignored row.Scan error (verified ✓)' },
      { tag: 'COVERAGE', tone: 'ok', text: '1/1 chunks · 2 verified · 0 dropped · 0 truncated' },
    ],
  },
  {
    num: '02',
    kicker: 'CITATION VERIFICATION',
    title: 'Line-checked code & unified diff review with zero hallucinated lines',
    metric: '50 files · 2M chars · 20 chunks',
    bullets: [
      'Paste raw code or large unified diffs up to 2,000,000 characters at /verify.',
      'Deterministic matcher verifies every quote verbatim with ±5 line drift repair.',
      'Drops ungrounded findings before display and surfaces dropped counts openly.',
    ],
    ctaLabel: 'Try live →',
    href: '/verify',
    visualTitle: 'citation-verifier · deterministic pass',
    visualRows: [
      { tag: 'VERIFIED', tone: 'ok', text: '17 / 17 citations grounded on PR #92 CLI audit' },
      { tag: 'DRIFT ±5', tone: 'info', text: 'Auto-repairs minor line offset when quote matches' },
      { tag: 'DROPPED', tone: 'danger', text: '0 hallucinated quotes leaked to reviewer output' },
    ],
  },
  {
    num: '03',
    kicker: 'SECURITY AUDIT & SCA',
    title: 'Browser-local OSV.dev dependency audit and 9 runtime rules',
    metric: '4 ecosystems · 0 source sent',
    bullets: [
      'Scans package.json, go.mod, Cargo.toml, and requirements.txt against live OSV.dev.',
      'Sends package names and versions only — your source code never leaves the browser.',
      'Runs 9 deterministic static runtime security checks alongside Rust gateway redaction.',
    ],
    ctaLabel: 'Try live →',
    href: '/secure',
    visualTitle: 'osv-sca + runtime-rules · local scan',
    visualRows: [
      { tag: 'OSV.DEV', tone: 'info', text: 'npm · Go · Cargo · PyPI live advisory lookup' },
      { tag: 'RUNTIME', tone: 'warn', text: '9 deterministic rules: SQLi, XSS, exec, traversal' },
      { tag: 'PRIVACY', tone: 'ok', text: '0 source files uploaded during browser scan' },
    ],
  },
  {
    num: '04',
    kicker: 'CODING AGENT & E2B SANDBOX',
    title: 'Multi-file workspace editing with isolated cloud execution',
    metric: 'Python 3.11 · Node 20 · 10s cap',
    bullets: [
      'Draft and compare multi-file patches in browser memory before touching git.',
      'Execute .py or .js/.mjs reproductions inside ephemeral no-internet E2B sandboxes.',
      'Strict 10-second execution cap keeps verification fast and safely bounded.',
    ],
    ctaLabel: 'Try live →',
    href: '/workspace',
    visualTitle: 'workspace · e2b-sandbox --net=none',
    visualRows: [
      { tag: 'DIFF', tone: 'info', text: '2 files staged in memory (+31 / -4 lines)' },
      { tag: 'SANDBOX', tone: 'ok', text: 'Node 20 & Python 3.11 stdlib · no internet' },
      { tag: 'LIMIT', tone: 'warn', text: '10s hard execution timeout enforced per run' },
    ],
  },
  {
    num: '05',
    kicker: 'SELF-LEARNING BUG BANK',
    title: 'Adjudicate missed findings to harden every future review',
    metric: '362 seed · 368 indexed · ≤5 hints',
    bullets: [
      'Log real findings that a review missed and track adjudication status at /missed-findings.',
      '362 embedded seed patterns (2 adjudicated Markdown + 360 promoted public PR patterns).',
      'Measurement dataset (64 entries) stays strictly isolated and is never injected into prompts.',
    ],
    ctaLabel: 'Try live →',
    href: '/missed-findings',
    visualTitle: 'bug-bank · adjudication pipeline',
    visualRows: [
      { tag: 'SEED', tone: 'info', text: '362 embedded patterns + 6 PR #92 adjudications' },
      { tag: 'HINTS', tone: 'ok', text: 'Up to 5 relevant pattern hints injected per review' },
      { tag: 'ISOLATED', tone: 'warn', text: '64-entry eval dataset strictly excluded from prompts' },
    ],
  },
] as const

export type ArchitectureTabId =
  | 'citation-verifier'
  | 'bug-bank'
  | 'rust-gateway'
  | 'chunked-diff'
  | 'cli-sdk-mcp'

export type ArchitectureTab = Readonly<{
  id: ArchitectureTabId
  kicker: string
  title: string
  shortDesc: string
  contractTitle: string
  summary: string
  specs: readonly Readonly<{ key: string; value: string }>[]
  guarantees: readonly string[]
  command?: string
  commandLabel?: string
}>

export const ARCHITECTURE_TABS: readonly ArchitectureTab[] = [
  {
    id: 'citation-verifier',
    kicker: 'GROUNDING LAYER',
    title: 'Citation Verifier',
    shortDesc: 'Verbatim line matching & drift repair',
    contractTitle: 'Deterministic Citation Verification Contract',
    summary:
      'Before any model finding reaches a developer or GitHub PR comment, Veriforge checks its quoted code verbatim against the exact dispatched lines.',
    specs: [
      { key: 'Line drift repair', value: '±5 lines around cited line' },
      { key: 'Secret wildcards', value: '[REDACTED] token-aware match' },
      { key: 'Ungrounded quotes', value: 'Dropped before display (never guessed)' },
      { key: 'Audit telemetry', value: 'coverage.citations_verified & citations_dropped' },
    ],
    guarantees: [
      'PR #92 CLI audit verified 17/17 citations with 0 dropped and 6/6 target findings caught.',
      'Every response exposes verified vs. dropped citation counts so teams never fly blind.',
    ],
  },
  {
    id: 'bug-bank',
    kicker: 'SHARED MEMORY',
    title: 'Self-Learning Bug Bank',
    shortDesc: '362 seed patterns · isolated eval split',
    contractTitle: 'Production Bug Bank & Adjudication Contract',
    summary:
      'Confirmed production bug classes are indexed as compact retrieval hints so recurring defect families get caught earlier without leaking private code.',
    specs: [
      { key: 'Embedded seed', value: '362 entries (2 Markdown + 360 public PR)' },
      { key: 'Production index', value: '368 indexed entries (+6 PR #92 misses)' },
      { key: 'Embedder', value: '384-dim non-neural hashed n-gram vector' },
      { key: 'Injection cap', value: 'Max 5 hints per review; 64-entry eval set excluded' },
    ],
    guarantees: [
      'Private repository reviews never record public comparator links or leak snippets.',
      'Benchmark evaluations can run with bug bank OFF to verify baseline recall honestly.',
    ],
  },
  {
    id: 'rust-gateway',
    kicker: 'EDGE SECURITY',
    title: 'Rust Security Gateway',
    shortDesc: 'Path-traversal guards & secret redaction',
    contractTitle: 'Gateway Sanitization & Rate-Limit Boundary',
    summary:
      'All incoming diffs and review requests pass through strict boundary checks designed to reject malformed inputs and redact secrets before model dispatch.',
    specs: [
      { key: 'Request body cap', value: `${PRICING_FACTS.maxRequestBodyMiB} MiB maximum payload` },
      { key: 'Per-file cap', value: `${PRICING_FACTS.maxFileCharacters.toLocaleString('en-US')} characters` },
      { key: 'Input guards', value: 'UTF-8 BOM strip · NUL byte & path-traversal rejection' },
      { key: 'Rate limits', value: `${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP · ${PRICING_FACTS.githubAppReviewsPerHour} req/hr GitHub App` },
    ],
    guarantees: [
      'Detected credentials and tokens are replaced with [REDACTED] prior to downstream processing.',
      'Rate-limit headers and Retry-After semantics are surfaced cleanly in API and UI responses.',
    ],
  },
  {
    id: 'chunked-diff',
    kicker: 'SCALE PIPELINE',
    title: 'Chunked Diff Pipeline',
    shortDesc: 'Up to 50 files & 2M chars across 20 chunks',
    contractTitle: 'Bounded Diff Partitioning & Coverage Aggregation',
    summary:
      'Large pull requests are parsed into file-aligned chunks rather than silently truncated, then aggregated with deterministic deduplication and explicit coverage reporting.',
    specs: [
      { key: 'Max files', value: `${PRICING_FACTS.maxFiles} files per review` },
      { key: 'Max input size', value: `${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} characters total` },
      { key: 'Chunk bounds', value: `Up to ${PRICING_FACTS.maxChunks} chunks × ${PRICING_FACTS.maxChunkCharacters.toLocaleString('en-US')} chars` },
      { key: 'Failure reporting', value: 'Explicit failed_chunks & truncated boolean' },
    ],
    guarantees: [
      'If any chunk fails or exceeds bounds, Veriforge states it plainly instead of claiming an all-clear.',
      'Async polling via POST /v1/open/reviews + GET /v1/open/reviews/{job_id} avoids gateway timeouts.',
    ],
  },
  {
    id: 'cli-sdk-mcp',
    kicker: 'DEVELOPER SURFACES',
    title: 'CLI · SDK · MCP',
    shortDesc: 'Terminal, TypeScript SDK, stdio MCP & HTTP',
    contractTitle: 'One Open API Across Every Developer Surface',
    summary:
      'Run the exact same citation-verified pipeline locally before pushing, inside CI scripts, or directly from AI coding agents via Model Context Protocol.',
    specs: [
      { key: 'Local CLI', value: `@sieralabsveriforge/cli (${INSTALL_COMMANDS.cliBinary})` },
      { key: 'TypeScript SDK', value: '@sieralabsveriforge/sdk' },
      { key: 'MCP Server', value: `@sieralabsveriforge/mcp (${INSTALL_COMMANDS.mcpBinary})` },
      { key: 'Open Endpoint', value: 'POST /v1/open/reviews (no auth header)' },
    ],
    guarantees: [
      'CLI automatically supplies local repository context for stronger cross-file recall.',
      'Zero vendor lock-in: self-host the entire stack directly from GitHub.',
    ],
    command: INSTALL_COMMANDS.cliNpx,
    commandLabel: 'Copy CLI review command',
  },
] as const

function bindInternalNavigation(
  link: HTMLAnchorElement,
  path: string,
  onNavigate?: (path: string) => void,
  signal?: AbortSignal,
): void {
  link.href = path
  if (!onNavigate) return
  link.addEventListener(
    'click',
    (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate(path)
    },
    signal ? { signal } : undefined,
  )
}

function renderShowcasePanel(
  panel: HTMLElement,
  tab: HeroShowcaseTab,
  mountSignal: AbortSignal,
  onNavigate?: (path: string) => void,
): void {
  panel.replaceChildren()
  panel.setAttribute('aria-labelledby', `vf-showcase-tab-${tab.id}`)
  panel.dataset.activeTab = tab.id

  const chrome = el('div', undefined, 'vf-showcase-chrome')
  const chromeLeft = el('div', undefined, 'vf-demo-chrome-left')
  const dots = el('div', undefined, 'vf-demo-chrome-dots')
  dots.setAttribute('aria-hidden', 'true')
  dots.append(el('span'), el('span'), el('span'))
  chromeLeft.append(dots, el('span', tab.windowTitle, 'vf-demo-chrome-file'))

  const tagClass =
    tab.status === 'mockup'
      ? 'vf-showcase-window-tag is-mockup'
      : 'vf-showcase-window-tag is-live'
  chrome.append(chromeLeft, el('span', tab.windowTag, tagClass))

  const body = el('div', undefined, 'vf-showcase-body')

  if (tab.roadmapNotice) {
    const notice = el('div', undefined, 'vf-showcase-mockup-banner')
    notice.append(
      el('span', tab.badgeLabel, 'vf-showcase-status-badge is-mockup'),
      el('span', tab.roadmapNotice),
    )
    body.append(notice)
  }

  const headRow = el('div', undefined, 'vf-showcase-panel-head')
  const headCopy = el('div', undefined, 'vf-showcase-panel-copy')
  headCopy.append(el('h2', tab.headline, 'vf-showcase-panel-title'), el('p', tab.summary))

  const cta = el('a', tab.ctaLabel, 'vf-landing-inline-link vf-showcase-panel-cta')
  bindInternalNavigation(cta, tab.ctaHref, onNavigate, mountSignal)
  headRow.append(headCopy, cta)
  body.append(headRow)

  const stage = el('div', undefined, 'vf-showcase-stage')

  if (tab.codeLines?.length) {
    const codeBox = el('div', undefined, 'vf-showcase-code-pane')
    for (const line of tab.codeLines) {
      const row = el('div', undefined, `vf-showcase-code-line is-${line.kind}`)
      row.append(
        el('span', line.lineNo, 'vf-showcase-code-ln'),
        el('code', line.text, 'vf-showcase-code-text'),
      )
      codeBox.append(row)
    }
    stage.append(codeBox)
  }

  if (tab.findingCard) {
    const fc = tab.findingCard
    const card = el('div', undefined, 'vf-showcase-finding-card')
    const cardHead = el('div', undefined, 'vf-showcase-finding-head')
    cardHead.append(
      el('span', fc.severity.toUpperCase(), `vf-landing-pill vf-landing-sev-${fc.severity}`),
      el('span', fc.citationStatus, 'vf-landing-pill vf-landing-pill-verified'),
      el('span', fc.location, 'vf-showcase-finding-loc'),
    )
    const quote = el('pre', undefined, 'vf-showcase-finding-quote')
    quote.append(el('code', fc.quote))
    card.append(
      cardHead,
      el('h3', fc.title, 'vf-showcase-finding-title'),
      quote,
      el('p', fc.explanation, 'vf-showcase-finding-desc'),
      el('p', fc.telemetry, 'vf-showcase-finding-telemetry'),
    )
    stage.append(card)
  }

  if (tab.checkRows?.length) {
    const list = el('div', undefined, 'vf-showcase-check-list')
    for (const row of tab.checkRows) {
      const item = el('div', undefined, `vf-showcase-check-row is-${row.status}`)
      const itemTop = el('div', undefined, 'vf-showcase-check-top')
      itemTop.append(
        el('span', row.badge, `vf-showcase-row-badge is-${row.status}`),
        el('strong', row.label),
      )
      item.append(itemTop, el('p', row.detail))
      list.append(item)
    }
    stage.append(list)
  }

  body.append(stage)

  const footer = el('div', undefined, 'vf-showcase-footer')
  for (const stat of tab.footerStats) {
    footer.append(el('span', stat, 'vf-showcase-footer-pill'))
  }

  panel.append(chrome, body, footer)
}

function buildHero(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-hero')
  mountHeroBackdrop(section, { signal: mountSignal })

  const container = el('div', undefined, 'vf-landing-container')
  const content = el('div', undefined, 'vf-hero-content')

  const badge = el('div', undefined, 'vf-hero-badge')
  badge.append(
    el('span', undefined, 'vf-hero-badge-dot'),
    document.createTextNode('EVIDENCE-BASED AGENTIC CODE REVIEW'),
  )

  content.append(
    badge,
    el('h1', 'Merge pull requests with verified evidence, not AI guesswork.'),
    el(
      'p',
      'Deterministic line-checked PR reviews, a 362-pattern self-learning bug bank, browser-local OSV.dev security audits, and an isolated E2B coding sandbox — free open access with zero signup or API key.',
      'vf-landing-lead',
    ),
  )

  const actions = el('div', undefined, 'vf-landing-actions')
  const primaryCta = el('a', 'Try Free PR Review →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  bindInternalNavigation(primaryCta, '/review', onNavigate, mountSignal)

  const githubAppCta = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  githubAppCta.href = GITHUB_APP_INSTALL_URL
  githubAppCta.target = '_blank'
  githubAppCta.rel = 'noopener noreferrer'

  const benchmarksCta = el('a', 'See Live Benchmarks', 'vf-landing-btn vf-landing-btn-ghost vf-landing-btn-pill')
  bindInternalNavigation(benchmarksCta, '/eval', onNavigate, mountSignal)

  actions.append(primaryCta, githubAppCta, benchmarksCta)

  const installBox = el('div', undefined, 'vf-landing-hero-install')
  installBox.append(
    el('p', 'Or run directly against local git diffs from your terminal:', 'vf-landing-hero-install-label'),
    buildCommandBlock(INSTALL_COMMANDS.cliNpx, 'Copy CLI review command', true),
  )

  content.append(actions, installBox)

  // Interactive 5-Tab Product Showcase Strip (CodeRabbit 01-05 workflow inspired)
  const showcase = el('div', undefined, 'vf-hero-showcase')
  const tablist = el('div', undefined, 'vf-showcase-tablist')
  tablist.setAttribute('role', 'tablist')
  tablist.setAttribute('aria-label', 'Veriforge product showcase')

  const panel = el('div', undefined, 'vf-showcase-panel')
  panel.id = 'vf-showcase-panel'
  panel.setAttribute('role', 'tabpanel')
  panel.tabIndex = 0

  const tabButtons: HTMLButtonElement[] = []
  let activeIndex = 0

  function selectTab(nextIndex: number, moveFocus = false): void {
    const clamped = ((nextIndex % HERO_SHOWCASE_TABS.length) + HERO_SHOWCASE_TABS.length) % HERO_SHOWCASE_TABS.length
    activeIndex = clamped
    const activeTab = HERO_SHOWCASE_TABS[clamped]
    if (!activeTab) return
    tabButtons.forEach((btn, idx) => {
      const selected = idx === clamped
      btn.setAttribute('aria-selected', String(selected))
      btn.tabIndex = selected ? 0 : -1
      btn.classList.toggle('is-active', selected)
    })
    renderShowcasePanel(panel, activeTab, mountSignal, onNavigate)
    if (moveFocus) {
      tabButtons[clamped]?.focus()
    }
  }

  HERO_SHOWCASE_TABS.forEach((tab, idx) => {
    const btn = el('button', undefined, 'vf-showcase-tab') as HTMLButtonElement
    btn.type = 'button'
    btn.id = `vf-showcase-tab-${tab.id}`
    btn.setAttribute('role', 'tab')
    btn.setAttribute('aria-controls', 'vf-showcase-panel')
    btn.setAttribute('aria-selected', String(idx === 0))
    btn.tabIndex = idx === 0 ? 0 : -1
    if (idx === 0) btn.classList.add('is-active')

    const topRow = el('span', undefined, 'vf-showcase-tab-top')
    topRow.append(
      el('span', tab.num, 'vf-showcase-tab-num'),
      el(
        'span',
        tab.badgeLabel,
        tab.status === 'mockup' ? 'vf-showcase-status-badge is-mockup' : 'vf-showcase-status-badge is-live',
      ),
    )
    btn.append(topRow, el('span', tab.label, 'vf-showcase-tab-label'))

    btn.addEventListener('click', () => selectTab(idx, false), { signal: mountSignal })
    btn.addEventListener(
      'keydown',
      (event) => {
        if (event.key === 'ArrowRight') {
          event.preventDefault()
          selectTab(activeIndex + 1, true)
        } else if (event.key === 'ArrowLeft') {
          event.preventDefault()
          selectTab(activeIndex - 1, true)
        } else if (event.key === 'Home') {
          event.preventDefault()
          selectTab(0, true)
        } else if (event.key === 'End') {
          event.preventDefault()
          selectTab(HERO_SHOWCASE_TABS.length - 1, true)
        }
      },
      { signal: mountSignal },
    )

    tabButtons.push(btn)
    tablist.append(btn)
  })

  selectTab(0, false)
  showcase.append(tablist, panel)

  container.append(content, showcase)
  section.append(container)
  return section
}

function buildProofStrip(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-proof-strip')
  section.setAttribute('aria-label', 'Verified capabilities and metrics')
  const container = el('div', undefined, 'vf-landing-container')

  const grid = el('div', undefined, 'vf-proof-grid')
  for (const metric of VERIFIED_PROOF_METRICS) {
    const cell = el('div', undefined, 'vf-proof-cell')
    cell.append(
      el('strong', metric.value, 'vf-proof-value'),
      el('span', metric.label, 'vf-proof-label'),
      el('span', metric.sublabel, 'vf-proof-sub'),
    )
    grid.append(cell)
  }

  const foot = el('div', undefined, 'vf-proof-foot')
  foot.append(
    el(
      'p',
      '100% real, verifiable metrics — zero synthetic customer logos. Audit dated PR #92 & Round-4 runs directly:',
      'vf-proof-note',
    ),
  )
  const links = el('div', undefined, 'vf-proof-links')
  const evalLink = el('a', 'Inspect Evaluation Results (/eval) →', 'vf-landing-inline-link')
  bindInternalNavigation(evalLink, '/eval', onNavigate, mountSignal)
  const repoLink = el('a', 'Verify Source on GitHub ↗', 'vf-landing-inline-link')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  links.append(evalLink, repoLink)
  foot.append(links)

  container.append(grid, foot)
  section.append(container)
  return section
}

function buildProblemBand(): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-problem-section')
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'THE AI CODE BOTTLENECK', 'vf-landing-eyebrow'),
    el('h2', 'Fast code. Faster silent bugs.'),
    el(
      'p',
      'AI coding tools multiply PR volume every week, while unverified LLM reviewers erode developer trust with hallucinated line numbers, silent truncation, and recurring regressions.',
    ),
  )

  const grid = el('div', undefined, 'vf-problem-grid')

  const oldCard = el('article', undefined, 'vf-problem-card is-legacy')
  oldCard.dataset.reveal = ''
  oldCard.append(
    el('span', 'UNVERIFIED AI REVIEWERS', 'vf-problem-kicker is-danger'),
    el('h3', 'Noisy comments teams start ignoring'),
  )
  const oldList = el('ul', undefined, 'vf-problem-list')
  oldList.append(
    el('li', 'Fabricated line numbers and misquoted diffs force engineers to double-check every comment.'),
    el('li', 'Large PRs get silently truncated while still posting confident “looks good” summaries.'),
    el('li', 'Zero memory of prior production misses — the exact same bug class slips through next sprint.'),
  )
  oldCard.append(oldList)

  const vfCard = el('article', undefined, 'vf-problem-card is-veriforge')
  vfCard.dataset.reveal = ''
  vfCard.style.setProperty('--stagger-index', '1')
  vfCard.append(
    el('span', 'THE VERIFORGE PIPELINE', 'vf-problem-kicker is-ok'),
    el('h3', 'Deterministic verification + self-learning memory'),
  )
  const vfList = el('ul', undefined, 'vf-problem-list')
  vfList.append(
    el('li', 'Deterministic citation verification checks every quote verbatim against submitted lines and drops hallucinations before display.'),
    el('li', 'Explicit coverage metadata reports chunks reviewed, files reviewed, dropped citations, and any truncation plainly.'),
    el('li', '362-pattern Self-Learning Bug Bank turns adjudicated production misses into targeted review hints.'),
  )
  vfCard.append(vfList)

  grid.append(oldCard, vfCard)
  container.append(head, grid)
  section.append(container)
  return section
}

function buildProductPillars(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'features'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'PRODUCT PILLARS', 'vf-landing-eyebrow'),
    el('h2', 'Five live verification surfaces, one auditable backend'),
    el(
      'p',
      'Every surface below connects to real Veriforge services or browser-local scanners — open any route directly with no signup.',
    ),
  )

  const list = el('div', undefined, 'vf-pillar-list')

  PRODUCT_PILLARS.forEach((pillar, idx) => {
    const row = el('article', undefined, 'vf-pillar-card')
    row.dataset.reveal = ''
    row.style.setProperty('--stagger-index', String(idx))

    const copy = el('div', undefined, 'vf-pillar-copy')
    const topMeta = el('div', undefined, 'vf-pillar-top')
    topMeta.append(
      el('span', pillar.num, 'vf-landing-step-num vf-pillar-num'),
      el('span', pillar.kicker, 'vf-card-kicker vf-pillar-kicker'),
      el('span', pillar.metric, 'vf-landing-feature-metric'),
    )

    const bullets = el('ul', undefined, 'vf-pillar-bullets')
    for (const bullet of pillar.bullets) {
      bullets.append(el('li', bullet))
    }

    const cta = el('a', pillar.ctaLabel, 'vf-landing-inline-link vf-pillar-cta')
    bindInternalNavigation(cta, pillar.href, onNavigate, mountSignal)

    copy.append(topMeta, el('h3', pillar.title), bullets, cta)

    const visual = el('div', undefined, 'vf-pillar-visual')
    const visualBar = el('div', undefined, 'vf-pillar-visual-bar')
    const vDots = el('div', undefined, 'vf-demo-chrome-dots')
    vDots.setAttribute('aria-hidden', 'true')
    vDots.append(el('span'), el('span'), el('span'))
    visualBar.append(vDots, el('span', pillar.visualTitle, 'vf-pillar-visual-title'))

    const visualBody = el('div', undefined, 'vf-pillar-visual-body')
    for (const vRow of pillar.visualRows) {
      const line = el('div', undefined, `vf-pillar-visual-row is-${vRow.tone}`)
      line.append(
        el('span', vRow.tag, `vf-showcase-row-badge is-${vRow.tone}`),
        el('span', vRow.text, 'vf-pillar-visual-text'),
      )
      visualBody.append(line)
    }

    visual.append(visualBar, visualBody)
    row.append(copy, visual)
    list.append(row)
  })

  container.append(head, list)
  section.append(container)
  return section
}

function renderArchitecturePanel(panel: HTMLElement, tab: ArchitectureTab): void {
  panel.replaceChildren()
  panel.setAttribute('aria-labelledby', `vf-arch-tab-${tab.id}`)
  panel.dataset.activeArch = tab.id

  panel.append(
    el('span', tab.kicker, 'vf-card-kicker'),
    el('h3', tab.contractTitle, 'vf-arch-panel-title'),
    el('p', tab.summary, 'vf-arch-panel-summary'),
  )

  const specGrid = el('dl', undefined, 'vf-arch-spec-grid')
  for (const spec of tab.specs) {
    const cell = el('div', undefined, 'vf-arch-spec-cell')
    cell.append(el('dt', spec.key), el('dd', spec.value))
    specGrid.append(cell)
  }
  panel.append(specGrid)

  const guaranteesHead = el('p', 'OPERATIONAL GUARANTEES', 'vf-arch-subhead')
  const guaranteesList = el('ul', undefined, 'vf-arch-guarantees')
  for (const item of tab.guarantees) {
    guaranteesList.append(el('li', item))
  }
  panel.append(guaranteesHead, guaranteesList)

  if (tab.command) {
    panel.append(
      buildCommandBlock(tab.command, tab.commandLabel ?? 'Copy command', true),
    )
  }
}

function buildArchitectureSection(mountSignal: AbortSignal): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'architecture'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'UNDER THE HOOD · SHARED INTELLIGENCE', 'vf-landing-eyebrow'),
    el('h2', 'Deterministic guardrails engineered for auditability'),
    el(
      'p',
      'Inspect the concrete verification contracts, security boundaries, and scale limits backing every review.',
    ),
  )

  const layout = el('div', undefined, 'vf-arch-layout')
  layout.dataset.reveal = ''

  const tablist = el('div', undefined, 'vf-arch-tablist')
  tablist.setAttribute('role', 'tablist')
  tablist.setAttribute('aria-orientation', 'vertical')
  tablist.setAttribute('aria-label', 'Veriforge architecture components')

  const panel = el('div', undefined, 'vf-arch-panel')
  panel.id = 'vf-arch-panel'
  panel.setAttribute('role', 'tabpanel')
  panel.tabIndex = 0

  const buttons: HTMLButtonElement[] = []
  let activeIndex = 0

  function selectArch(nextIndex: number, moveFocus = false): void {
    const clamped =
      ((nextIndex % ARCHITECTURE_TABS.length) + ARCHITECTURE_TABS.length) % ARCHITECTURE_TABS.length
    activeIndex = clamped
    const current = ARCHITECTURE_TABS[clamped]
    if (!current) return
    buttons.forEach((btn, idx) => {
      const selected = idx === clamped
      btn.setAttribute('aria-selected', String(selected))
      btn.tabIndex = selected ? 0 : -1
      btn.classList.toggle('is-active', selected)
    })
    renderArchitecturePanel(panel, current)
    if (moveFocus) {
      buttons[clamped]?.focus()
    }
  }

  ARCHITECTURE_TABS.forEach((tab, idx) => {
    const btn = el('button', undefined, 'vf-arch-tab') as HTMLButtonElement
    btn.type = 'button'
    btn.id = `vf-arch-tab-${tab.id}`
    btn.setAttribute('role', 'tab')
    btn.setAttribute('aria-controls', 'vf-arch-panel')
    btn.setAttribute('aria-selected', String(idx === 0))
    btn.tabIndex = idx === 0 ? 0 : -1
    if (idx === 0) btn.classList.add('is-active')

    btn.append(
      el('span', `0${idx + 1}`, 'vf-arch-tab-idx'),
      (() => {
        const textWrap = el('span', undefined, 'vf-arch-tab-copy')
        textWrap.append(
          el('strong', tab.title),
          el('span', tab.shortDesc),
        )
        return textWrap
      })(),
    )

    btn.addEventListener('click', () => selectArch(idx, false), { signal: mountSignal })
    btn.addEventListener(
      'keydown',
      (event) => {
        if (event.key === 'ArrowDown' || event.key === 'ArrowRight') {
          event.preventDefault()
          selectArch(activeIndex + 1, true)
        } else if (event.key === 'ArrowUp' || event.key === 'ArrowLeft') {
          event.preventDefault()
          selectArch(activeIndex - 1, true)
        } else if (event.key === 'Home') {
          event.preventDefault()
          selectArch(0, true)
        } else if (event.key === 'End') {
          event.preventDefault()
          selectArch(ARCHITECTURE_TABS.length - 1, true)
        }
      },
      { signal: mountSignal },
    )

    buttons.push(btn)
    tablist.append(btn)
  })

  selectArch(0, false)
  layout.append(tablist, panel)
  container.append(head, layout)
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
    el('p', 'LIVE INTERACTIVE DEMO', 'vf-landing-eyebrow'),
    el('h2', 'Run a live citation-verified diff review'),
    el(
      'p',
      'Edit the sample unified diff below or paste your own. Submitting calls POST /v1/open/reviews and polls GET /v1/open/reviews/{job_id} directly — zero simulated responses.',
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
  output.tabIndex = -1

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

  resetButton.addEventListener(
    'click',
    () => {
      if (running) return
      textarea.value = DEMO_SAMPLE_DIFF
      displayedResultDiff = null
      updateStaleNotice(false)
      output.replaceChildren()
    },
    { signal: mountSignal },
  )

  form.addEventListener(
    'submit',
    (event) => {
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

      const activeEl = typeof document !== 'undefined' ? document.activeElement : null
      const hadButtonFocus = activeEl === runButton || activeEl === resetButton
      running = true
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
      if (hadButtonFocus) {
        output.focus({ preventScroll: true })
      }
      runButton.disabled = true
      resetButton.disabled = true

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
    },
    { signal: mountSignal },
  )

  form.append(label, textarea, controls)
  body.append(form, output)
  card.append(chrome, body)
  container.append(head, card)
  section.append(container)
  return section
}

function buildPricing(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'pricing'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'OPEN ACCESS & SELF-HOSTING', 'vf-landing-eyebrow'),
    el('h2', 'Start free today. Self-host anytime.'),
    el('p', PRICING_FACTS.paidPlanStatus),
  )

  const wrap = el('div', undefined, 'vf-landing-pricing-wrap')

  const planCard = el('article', undefined, 'vf-landing-card vf-pricing-card-featured')
  planCard.dataset.reveal = ''
  const planTop = el('div', undefined, 'vf-pricing-card-top')
  planTop.append(
    el('span', 'HOSTED OPEN ACCESS', 'vf-card-kicker'),
    el('span', 'LIVE NOW', 'vf-showcase-status-badge is-live'),
  )
  planCard.append(
    planTop,
    el('h3', 'No account, no API key, no credit card'),
    el('p', PRICING_FACTS.priceLabel, 'vf-landing-price-tag'),
    el(
      'p',
      `${PRICING_FACTS.accessModel}. Run public PR reviews, unified diffs, OSV security audits, and isolated E2B sandbox checks immediately.`,
    ),
  )

  const openList = el('ul', undefined, 'vf-landing-list vf-pricing-checklist')
  openList.append(
    el('li', `${PRICING_FACTS.reviewsPerHourPerIp} open reviews/hour/IP across web, CLI, SDK, MCP & HTTP`),
    el('li', `${PRICING_FACTS.githubAppReviewsPerHour} reviews/hour/installation via the GitHub App`),
    el(
      'li',
      `Up to ${PRICING_FACTS.maxFiles} files · ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars · ${PRICING_FACTS.maxChunks} chunks`,
    ),
    el('li', `Browser-local OSV.dev SCA + ${PRICING_FACTS.sandboxTimeoutSeconds}s no-internet E2B sandbox`),
  )
  planCard.append(openList)

  const planActions = el('div', undefined, 'vf-pricing-card-actions')
  const tryBtn = el('a', 'Try Free PR Review →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  bindInternalNavigation(tryBtn, '/review', onNavigate, mountSignal)
  const compareLink = el('a', 'Full limits & comparison (/pricing) →', 'vf-landing-inline-link')
  bindInternalNavigation(compareLink, '/pricing', onNavigate, mountSignal)
  planActions.append(tryBtn, compareLink)
  planCard.append(planActions)

  const selfHostCard = el('article', undefined, 'vf-landing-card vf-pricing-card-secondary')
  selfHostCard.dataset.reveal = ''
  selfHostCard.style.setProperty('--stagger-index', '1')
  selfHostCard.append(
    el('span', 'SELF-HOSTED & PRIVATE REPOS', 'vf-card-kicker'),
    el('h3', 'Own your limits, keys, and infrastructure'),
    el('p', 'OSS', 'vf-landing-price-tag vf-price-tag-muted'),
    el(
      'p',
      'Install the GitHub App on selected private repositories or deploy the full Veriforge stack directly from GitHub with your own model and E2B keys.',
    ),
  )

  const tileGrid = el('div', undefined, 'vf-limits-grid')
  const limitTiles: ReadonlyArray<{ value: string; label: string }> = [
    { value: `${PRICING_FACTS.maxFiles} files`, label: 'Max files / review' },
    { value: `${PRICING_FACTS.maxCharacters.toLocaleString('en-US')}`, label: 'Max total chars' },
    { value: `${PRICING_FACTS.maxChunks} chunks`, label: `${PRICING_FACTS.maxChunkCharacters.toLocaleString('en-US')} chars each` },
    { value: `${PRICING_FACTS.maxRequestBodyMiB} MiB`, label: 'Max HTTP body' },
  ]
  for (const item of limitTiles) {
    const tile = el('div', undefined, 'vf-limit-tile')
    tile.append(el('strong', item.value), el('span', item.label))
    tileGrid.append(tile)
  }
  selfHostCard.append(tileGrid)

  const selfHostActions = el('div', undefined, 'vf-pricing-card-actions')
  const ghAppBtn = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  ghAppBtn.href = GITHUB_APP_INSTALL_URL
  ghAppBtn.target = '_blank'
  ghAppBtn.rel = 'noopener noreferrer'
  const repoLink = el('a', 'Self-host on GitHub ↗', 'vf-landing-inline-link')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  selfHostActions.append(ghAppBtn, repoLink)
  selfHostCard.append(selfHostActions)

  wrap.append(planCard, selfHostCard)
  container.append(head, wrap)
  section.append(container)
  return section
}

function buildDocs(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'docs'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'DEVELOPER QUICKSTART', 'vf-landing-eyebrow'),
    el('h2', 'CLI, SDK, MCP, and Open HTTP API'),
    el('p', 'Drop Veriforge into local terminal workflows, TypeScript pipelines, or MCP-compatible coding agents.'),
  )

  const grid = el('div', undefined, 'vf-landing-grid-2')

  const cliCard = el('article', undefined, 'vf-landing-card vf-landing-docs-stack')
  cliCard.dataset.reveal = ''
  const cliNote = el('p', undefined, 'vf-landing-doc-note')
  cliNote.append(
    document.createTextNode('Global install provides the '),
    el('code', INSTALL_COMMANDS.cliBinary, 'vf-landing-inline-code'),
    document.createTextNode(' binary with automatic local repository context.'),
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
    el('p', 'Submit open pull request or unified diff reviews and poll results programmatically.', 'vf-landing-doc-note'),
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
  const fullDocsLink = el('a', 'Read full documentation (/docs) →', 'vf-landing-inline-link')
  bindInternalNavigation(fullDocsLink, '/docs', onNavigate, mountSignal)
  const evalLink = el('a', 'Live benchmarks (/eval)', 'vf-landing-inline-link')
  bindInternalNavigation(evalLink, '/eval', onNavigate, mountSignal)
  const workspaceLink = el('a', 'Diff & code workspace (/workspace)', 'vf-landing-inline-link')
  bindInternalNavigation(workspaceLink, '/workspace', onNavigate, mountSignal)
  const settingsLink = el('a', 'Settings & GitHub App (/settings)', 'vf-landing-inline-link')
  bindInternalNavigation(settingsLink, '/settings', onNavigate, mountSignal)
  const repoLink = el('a', 'Source & self-hosting on GitHub ↗', 'vf-landing-inline-link')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  linksRow.append(fullDocsLink, evalLink, workspaceLink, settingsLink, repoLink)

  container.append(head, grid, linksRow)
  section.append(container)
  return section
}

function buildLandingFaq(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  section.id = 'faq'
  const container = el('div', undefined, 'vf-landing-container')
  const head = el('div', undefined, 'vf-landing-section-head')
  head.dataset.reveal = ''
  head.append(
    el('p', 'COMMON QUESTIONS', 'vf-landing-eyebrow'),
    el('h2', 'Straight answers, zero marketing fluff'),
    el('p', 'Verified details on pricing, citation verification, private repos, and real operational bounds.'),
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
      q: 'What are the real limits and roadmap items today?',
      a: 'Reviews cap at 50 files / 2,000,000 chars / 20 chunks; E2B runs Python 3.11 or Node 20 stdlib for up to 10s with no internet; the embedded Bug Bank has 362 seed entries (368 indexed total) using a 384-dim non-neural hashed n-gram embedder; PR Triage & Linear/Slack automations are roadmap previews badged Mockup.',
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
  bindInternalNavigation(docsLink, '/docs#limitations', onNavigate, mountSignal)
  const evalLink = el('a', 'Inspect dated evaluation results (/eval) →', 'vf-landing-inline-link')
  bindInternalNavigation(evalLink, '/eval', onNavigate, mountSignal)
  const pricingLink = el('a', 'Compare access modes & limits (/pricing) →', 'vf-landing-inline-link')
  bindInternalNavigation(pricingLink, '/pricing', onNavigate, mountSignal)
  moreRow.append(docsLink, evalLink, pricingLink)

  container.append(head, grid, moreRow)
  section.append(container)
  return section
}

function buildFinalCta(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section')
  const container = el('div', undefined, 'vf-landing-container')
  const band = el('div', undefined, 'vf-landing-final-cta')
  band.dataset.reveal = ''

  const copy = el('div', undefined, 'vf-landing-final-cta-copy')
  copy.append(
    el('p', 'READY TO VERIFY', 'vf-landing-eyebrow'),
    el('h2', 'Trust every pull request you merge.'),
    el(
      'p',
      'Run a citation-verified review on any public PR right now, install the GitHub App in two clicks, or inspect our live benchmark results — no account required.',
    ),
  )

  const actions = el('div', undefined, 'vf-landing-final-cta-actions')
  const reviewBtn = el('a', 'Try Free PR Review →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  bindInternalNavigation(reviewBtn, '/review', onNavigate, mountSignal)

  const ghBtn = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  ghBtn.href = GITHUB_APP_INSTALL_URL
  ghBtn.target = '_blank'
  ghBtn.rel = 'noopener noreferrer'

  const evalBtn = el('a', 'See Live Benchmarks', 'vf-landing-btn vf-landing-btn-ghost vf-landing-btn-pill')
  bindInternalNavigation(evalBtn, '/eval', onNavigate, mountSignal)

  actions.append(reviewBtn, ghBtn, evalBtn)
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
  document.title = 'Veriforge — Evidence-Based Agentic Code Review, Security Audit & Sandbox'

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
    buildProofStrip(mountSignal, options.onNavigate),
    buildProblemBand(),
    buildProductPillars(mountSignal, options.onNavigate),
    buildArchitectureSection(mountSignal),
    buildLiveDemo(mountSignal),
    buildPricing(mountSignal, options.onNavigate),
    buildDocs(mountSignal, options.onNavigate),
    buildLandingFaq(mountSignal, options.onNavigate),
    buildFinalCta(mountSignal, options.onNavigate),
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
    queueMicrotask(() => scrollToSection(initialSection, false))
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
