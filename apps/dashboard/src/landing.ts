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
      'Analyzing your diff and verifying citations (updates every 3 seconds).',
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
    shortCaption: '362+ learned patterns',
    status: 'live',
    badgeLabel: 'Live',
    windowTitle: 'Closed-Loop Bug Memory · 362+ Patterns',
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
    label: 'Free Open Access',
    detail: 'Try in 10 seconds with zero signup',
  },
  {
    value: '100%',
    countTarget: 100,
    countSuffix: '%',
    label: 'Citation-Verified',
    detail: 'Hallucinated lines auto-dropped',
  },
  {
    value: '362+',
    countTarget: 108,
    countSuffix: '+',
    label: 'Learned Bug Patterns',
    detail: 'Grows from real team misses',
  },
  {
    value: '4 Core',
    label: 'Languages Supported',
    detail: 'Go, TypeScript, Python, Rust',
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
  { num: '3', title: 'Bug Bank + AI Review', caption: '362+ learned defect patterns' },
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
    shortDesc: '362+ learned defect patterns recalled automatically',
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
    signal ? { signal } : undefined,
  )
}

function createCheckSvg(): SVGSVGElement {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('width', '15')
  svg.setAttribute('height', '15')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '2.5')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  svg.setAttribute('aria-hidden', 'true')
  const path = document.createElementNS(ns, 'path')
  path.setAttribute('d', 'M5 13l4 4L19 7')
  svg.append(path)
  return svg
}

function createBentoIcon(kind: ProductPillar['widgetKind']): SVGSVGElement {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('width', '20')
  svg.setAttribute('height', '20')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '1.9')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  svg.setAttribute('aria-hidden', 'true')

  const p = document.createElementNS(ns, 'path')
  if (kind === 'citation') {
    p.setAttribute('d', 'M9 12l2 2 4-4m5 2a9 9 0 11-18 0 9 9 0 0118 0z')
  } else if (kind === 'security') {
    p.setAttribute('d', 'M12 3l7 4v5c0 5-3 8-7 9-4-1-7-4-7-9V7l7-4z')
  } else if (kind === 'bug-bank') {
    p.setAttribute('d', 'M4 12a8 8 0 0114.9-4M20 4v4h-4M20 12a8 8 0 01-14.9 4M4 20v-4h4')
  } else {
    p.setAttribute('d', 'M4 6h16a1 1 0 011 1v10a1 1 0 01-1 1H4a1 1 0 01-1-1V7a1 1 0 011-1zm5 4l3 3-3 3m5 0h3')
  }
  svg.append(p)
  return svg
}

/* ---------- Flagship Visual Showcase Views (4 Live Product Mockups) ---------- */

function buildShowcaseReviewView(): HTMLElement {
  const view = el('div', undefined, 'vf-sv-review')

  const prHead = el('div', undefined, 'vf-sv-pr-header')
  const prTitleGroup = el('div', undefined, 'vf-sv-pr-title-group')
  const prTopLine = el('div', undefined, 'vf-sv-pr-topline')
  prTopLine.append(
    el('span', 'Open', 'vf-sv-pr-state'),
    el('strong', '#107 · Enforce private review isolation', 'vf-sv-pr-title'),
  )
  prTitleGroup.append(
    prTopLine,
    el('span', 'veriforgeai/veriforge · main ← fix/private-isolation', 'vf-sv-pr-branch'),
  )

  const prMetrics = el('div', undefined, 'vf-sv-pr-pills')
  prMetrics.append(
    el('span', '1 Verified Issue', 'vf-sv-chip is-danger'),
    el('span', '0 Hallucinations', 'vf-sv-chip is-ok'),
    el('span', '420ms', 'vf-sv-chip is-neutral'),
  )
  prHead.append(prTitleGroup, prMetrics)

  const commentCard = el('div', undefined, 'vf-sv-comment')
  const commentHead = el('div', undefined, 'vf-sv-comment-head')
  const botIdent = el('div', undefined, 'vf-sv-bot-ident')
  botIdent.append(
    el('span', 'VF', 'vf-sv-bot-avatar'),
    el('strong', 'veriforge-bot', 'vf-sv-bot-name'),
    el('span', 'APP', 'vf-sv-bot-tag'),
    el('span', 'reviewed just now', 'vf-sv-bot-time'),
  )
  const commentBadges = el('div', undefined, 'vf-sv-comment-badges')
  commentBadges.append(
    el('span', 'High Severity', 'vf-sv-chip is-danger'),
    el('span', 'Verified Citation ✓', 'vf-sv-chip is-ok'),
  )
  commentHead.append(botIdent, commentBadges)

  const explanation = el(
    'p',
    'Private review lookup omits the workspace tenant check, allowing another caller with a known job ID to read private findings.',
    'vf-sv-comment-body',
  )

  const snippet = el('div', undefined, 'vf-sv-snippet')
  const snippetHead = el('div', undefined, 'vf-sv-snippet-head')
  snippetHead.append(
    el('span', 'internal/review/store.go', 'vf-sv-snippet-file'),
    el('span', 'Line 42 · Exact match', 'vf-sv-snippet-match'),
  )
  const snippetLines = el('div', undefined, 'vf-sv-snippet-lines')
  const lines: readonly { no: string; code: string; highlight?: boolean }[] = [
    { no: '41', code: 'func GetReview(ctx context.Context, id string) {' },
    { no: '42', code: '  return store.FindByID(ctx, id) // missing tenant check', highlight: true },
    { no: '43', code: '}' },
  ]
  for (const item of lines) {
    const row = el('div', undefined, `vf-sv-code-row${item.highlight ? ' is-highlight' : ''}`)
    row.append(
      el('span', item.no, 'vf-sv-code-no'),
      el('code', item.code, 'vf-sv-code-text'),
    )
    snippetLines.append(row)
  }
  snippet.append(snippetHead, snippetLines)

  const fixFooter = el('div', undefined, 'vf-sv-comment-foot')
  fixFooter.append(
    el('span', 'Suggested fix: scope query with workspaceID from authenticated context.', 'vf-sv-fix-note'),
    el('span', 'Evidence: 3/3 checks passed', 'vf-sv-evidence-tag'),
  )

  commentCard.append(commentHead, explanation, snippet, fixFooter)
  view.append(prHead, commentCard)
  return view
}

function buildShowcaseVerifyView(): HTMLElement {
  const view = el('div', undefined, 'vf-sv-verify')

  const meters = el('div', undefined, 'vf-sv-meter-grid')
  const meterItems: readonly { val: string; label: string; pct: string; tone: string }[] = [
    { val: '100%', label: 'Verified Citations', pct: '100%', tone: 'is-ok' },
    { val: '0', label: 'Hallucinated Lines Published', pct: '100%', tone: 'is-ok' },
    { val: '3 / 3', label: 'Evidence Gates Required', pct: '100%', tone: 'is-accent' },
  ]
  for (const m of meterItems) {
    const card = el('div', undefined, 'vf-sv-meter-card')
    const top = el('div', undefined, 'vf-sv-meter-top')
    top.append(
      el('strong', m.val, `vf-sv-meter-val ${m.tone}`),
      el('span', m.label, 'vf-sv-meter-label'),
    )
    const track = el('div', undefined, 'vf-sv-meter-track')
    const fill = el('div', undefined, `vf-sv-meter-fill ${m.tone}`)
    fill.style.width = m.pct
    track.append(fill)
    card.append(top, track)
    meters.append(card)
  }

  const gates = el('div', undefined, 'vf-sv-gate-row')
  const gateItems: readonly { title: string; desc: string }[] = [
    { title: 'Quote Match ✓', desc: 'Verifies quoted code exists verbatim in your file.' },
    { title: 'Line Bounds ✓', desc: 'Confirms cited line numbers exist inside the file.' },
    { title: 'Diff Scope ✓', desc: 'Ensures findings point to lines changed in the PR.' },
  ]
  for (const g of gateItems) {
    const gate = el('div', undefined, 'vf-sv-gate-card')
    gate.append(el('strong', g.title, 'vf-sv-gate-title'), el('p', g.desc, 'vf-sv-gate-desc'))
    gates.append(gate)
  }

  const outcome = el('div', undefined, 'vf-sv-verify-outcome')
  const dropped = el('div', undefined, 'vf-sv-outcome-box is-dropped')
  dropped.append(
    el('span', 'Auto-Dropped Before PR', 'vf-sv-chip is-danger'),
    el('p', 'Draft finding referenced validateToken() on line 204 — symbol not found in diff. Filtered out silently.'),
  )
  const kept = el('div', undefined, 'vf-sv-outcome-box is-kept')
  kept.append(
    el('span', 'Published to PR ✓', 'vf-sv-chip is-ok'),
    el('p', 'store.go:42 verified against exact diff hunk and line bounds. Delivered to developer with zero noise.'),
  )
  outcome.append(dropped, kept)

  view.append(meters, gates, outcome)
  return view
}

function buildShowcaseSecureView(): HTMLElement {
  const view = el('div', undefined, 'vf-sv-secure')

  const tiles = el('div', undefined, 'vf-sv-posture-grid')
  const postureItems: readonly { val: string; label: string; tone: string }[] = [
    { val: '0', label: 'Critical', tone: 'is-ok' },
    { val: '2', label: 'High Caught', tone: 'is-danger' },
    { val: 'OSV.dev', label: 'Live SCA', tone: 'is-info' },
    { val: 'Rust Guard', label: 'Path-Traversal Safe', tone: 'is-accent' },
  ]
  for (const tile of postureItems) {
    const box = el('div', undefined, `vf-sv-posture-tile ${tile.tone}`)
    box.append(el('strong', tile.val), el('span', tile.label))
    tiles.append(box)
  }

  const findings = el('div', undefined, 'vf-sv-sec-list')
  const items: readonly { sev: string; title: string; summary: string; badge: string }[] = [
    {
      sev: 'High',
      title: 'Vulnerable dependency detected · Go stdlib database/sql',
      summary: 'Live OSV.dev advisory flags a query cancellation race condition in your dependency version. Upgrade before shipping.',
      badge: 'OSV.dev Live SCA',
    },
    {
      sev: 'High',
      title: 'Archive path-traversal attempt blocked · archive_extract.rs',
      summary: 'Relative ../ archive entry can write outside the target folder. Caught deterministically by the Rust security guard.',
      badge: 'Rust Policy Guard',
    },
  ]
  for (const item of items) {
    const card = el('div', undefined, 'vf-sv-sec-card')
    const head = el('div', undefined, 'vf-sv-sec-head')
    head.append(
      el('span', item.sev, 'vf-sv-chip is-danger'),
      el('strong', item.title, 'vf-sv-sec-title'),
      el('span', item.badge, 'vf-sv-chip is-neutral'),
    )
    card.append(head, el('p', item.summary, 'vf-sv-sec-desc'))
    findings.append(card)
  }

  view.append(tiles, findings)
  return view
}

function buildShowcaseBugBankView(): HTMLElement {
  const view = el('div', undefined, 'vf-sv-bugbank')

  const loop = el('div', undefined, 'vf-sv-loop')
  const loopSteps: readonly { step: string; title: string }[] = [
    { step: '01', title: 'Missed Bug Reported' },
    { step: '02', title: 'Human Adjudication' },
    { step: '03', title: 'Pattern Indexed (362+)' },
    { step: '04', title: 'Auto-Caught in Future PRs' },
  ]
  loopSteps.forEach((node, idx) => {
    const box = el('div', undefined, `vf-sv-loop-node${idx === 3 ? ' is-final' : ''}`)
    box.append(el('span', node.step, 'vf-sv-loop-num'), el('strong', node.title))
    loop.append(box)
    if (idx < loopSteps.length - 1) {
      const arrow = el('span', '→', 'vf-sv-loop-arrow')
      arrow.setAttribute('aria-hidden', 'true')
      loop.append(arrow)
    }
  })

  const patterns = el('div', undefined, 'vf-sv-pattern-grid')
  const examples: readonly { area: string; title: string; desc: string }[] = [
    {
      area: 'UI / Accessibility',
      title: 'Focus loss on modal close',
      desc: 'Catches dialogs that close on Escape without returning keyboard focus to the trigger control.',
    },
    {
      area: 'CSS / Layout',
      title: 'CSS [hidden] display override',
      desc: 'Flags flex/grid rules that accidentally keep [hidden] panels visible on screen.',
    },
    {
      area: 'Auth / Security',
      title: 'IDOR visibility leak',
      desc: 'Detects single-record fetch handlers missing workspace or owner authorization checks.',
    },
  ]
  for (const ex of examples) {
    const card = el('div', undefined, 'vf-sv-pattern-card')
    const top = el('div', undefined, 'vf-sv-pattern-top')
    top.append(
      el('span', ex.area, 'vf-sv-pattern-area'),
      el('span', 'Active ✓', 'vf-sv-chip is-ok'),
    )
    card.append(top, el('strong', ex.title, 'vf-sv-pattern-title'), el('p', ex.desc, 'vf-sv-pattern-desc'))
    patterns.append(card)
  }

  view.append(loop, patterns)
  return view
}

function renderShowcasePanel(
  panel: HTMLElement,
  tab: HeroShowcaseTab,
  onNavigate?: (path: string) => void,
  signal?: AbortSignal,
): void {
  panel.replaceChildren()
  panel.dataset.activeTab = tab.id
  panel.setAttribute('aria-labelledby', `vf-showcase-tab-${tab.id}`)

  const chrome = el('div', undefined, 'vf-showcase-chrome')
  const chromeLeft = el('div', undefined, 'vf-showcase-chrome-left')
  const dots = el('div', undefined, 'vf-showcase-dots')
  dots.setAttribute('aria-hidden', 'true')
  dots.append(el('span'), el('span'), el('span'))
  chromeLeft.append(dots, el('span', tab.windowTitle, 'vf-showcase-window-title'))

  const chromeRight = el('div', undefined, 'vf-showcase-chrome-right')
  chromeRight.append(el('span', 'Live', 'vf-showcase-pill is-live'))
  const ctaLink = el('a', tab.ctaLabel, 'vf-showcase-cta')
  bindRouteLink(ctaLink, tab.ctaHref, onNavigate, signal)
  chromeRight.append(ctaLink)
  chrome.append(chromeLeft, chromeRight)

  const body = el('div', undefined, 'vf-showcase-body')
  if (tab.id === 'review') {
    body.append(buildShowcaseReviewView())
  } else if (tab.id === 'verify') {
    body.append(buildShowcaseVerifyView())
  } else if (tab.id === 'secure') {
    body.append(buildShowcaseSecureView())
  } else {
    body.append(buildShowcaseBugBankView())
  }

  panel.append(chrome, body)
}

/* ---------- Section 1: Centered Hero + 4-Tab Live Visual Product Showcase ---------- */

function buildHero(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-hero')

  mountHeroBackdrop(section, { signal: mountSignal })

  const container = el('div', undefined, 'vf-landing-container')
  const heroContent = el('div', undefined, 'vf-hero-content')

  const badge = el('div', undefined, 'vf-hero-badge')
  const badgeDot = el('span', undefined, 'vf-hero-badge-dot')
  badgeDot.setAttribute('aria-hidden', 'true')
  badge.append(badgeDot, document.createTextNode('AI Code Review · Citation-Verified'))

  const h1 = el('h1', 'Ship AI-speed code without shipping silent bugs.')
  const lead = el(
    'p',
    'Veriforge reviews every pull request, verifies every finding against your real code, and learns from every missed bug — free to try in 10 seconds with zero signup.',
    'vf-landing-lead',
  )

  const actions = el('div', undefined, 'vf-landing-actions')
  const primaryCta = el('a', 'Review a PR Free →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  bindRouteLink(primaryCta, '/review', onNavigate, mountSignal)

  const ghAppCta = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  ghAppCta.href = GITHUB_APP_INSTALL_URL
  ghAppCta.target = '_blank'
  ghAppCta.rel = 'noopener noreferrer'

  actions.append(primaryCta, ghAppCta)

  const benchRow = el('p', undefined, 'vf-hero-bench-row')
  const benchLink = el('a', 'See live benchmarks →', 'vf-landing-inline-link')
  bindRouteLink(benchLink, '/eval', onNavigate, mountSignal)
  benchRow.append(benchLink)

  heroContent.append(badge, h1, lead, actions, benchRow)

  // Flagship 4-tab live visual product showcase peeking right above the fold
  const showcase = el('div', undefined, 'vf-hero-showcase')
  const tablist = el('div', undefined, 'vf-showcase-tablist')
  tablist.setAttribute('role', 'tablist')
  tablist.setAttribute('aria-label', 'Veriforge live product views')

  const panel = el('div', undefined, 'vf-showcase-panel')
  panel.id = 'vf-showcase-panel'
  panel.setAttribute('role', 'tabpanel')
  panel.tabIndex = 0

  let activeIndex = 0
  const tabButtons: HTMLButtonElement[] = []

  const selectTab = (nextIndex: number, moveFocus: boolean): void => {
    const clamped = (nextIndex + HERO_SHOWCASE_TABS.length) % HERO_SHOWCASE_TABS.length
    activeIndex = clamped
    const currentTab = HERO_SHOWCASE_TABS[clamped]!
    tabButtons.forEach((btn, idx) => {
      const selected = idx === clamped
      btn.setAttribute('aria-selected', String(selected))
      btn.tabIndex = selected ? 0 : -1
      btn.classList.toggle('is-active', selected)
    })
    renderShowcasePanel(panel, currentTab, onNavigate, mountSignal)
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
      el('span', tab.badgeLabel, 'vf-showcase-pill is-live'),
    )
    btn.append(
      topRow,
      el('span', tab.label, 'vf-showcase-tab-label'),
      el('span', tab.shortCaption, 'vf-showcase-tab-caption'),
    )

    btn.addEventListener('click', () => selectTab(idx, false), { signal: mountSignal })
    btn.addEventListener(
      'keydown',
      (event) => {
        if (event.key === 'ArrowRight' || event.key === 'ArrowDown') {
          event.preventDefault()
          selectTab(activeIndex + 1, true)
        } else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') {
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
  container.append(heroContent, showcase)
  section.append(container)

  return section
}

/* ---------- Section 2: Confident Proof Bar ---------- */

function buildProofStrip(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-proof-section')
  section.setAttribute('aria-label', 'Veriforge highlights')

  const container = el('div', undefined, 'vf-landing-container')
  const grid = el('div', undefined, 'vf-proof-grid')

  VERIFIED_PROOF_METRICS.forEach((metric, idx) => {
    const item = el('div', undefined, 'vf-proof-item')
    item.dataset.reveal = ''
    item.style.setProperty('--stagger-index', String(idx))

    const valueEl = el('div', metric.value, 'vf-proof-value tabular-nums')
    if (metric.countTarget !== undefined) {
      valueEl.dataset.reveal = ''
      valueEl.dataset.countTarget = String(metric.countTarget)
      if (metric.countPrefix) valueEl.dataset.countPrefix = metric.countPrefix
      if (metric.countSuffix) valueEl.dataset.countSuffix = metric.countSuffix
    }
    item.append(
      valueEl,
      el('div', metric.label, 'vf-proof-label'),
      el('div', metric.detail, 'vf-proof-detail'),
    )
    grid.append(item)
  })

  const foot = el('div', undefined, 'vf-proof-foot')
  const evalLink = el('a', 'Explore benchmark methodology →', 'vf-landing-inline-link')
  bindRouteLink(evalLink, '/eval', onNavigate, mountSignal)
  foot.append(evalLink)

  container.append(grid, foot)
  section.append(container)
  return section
}

/* ---------- Section 3: Visual Before vs After Band ---------- */

function buildProblemBand(): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-problem-section')
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'WHY VERIFORGE', 'vf-landing-eyebrow'),
    el('h2', 'Fast code. Faster silent bugs.'),
    el(
      'p',
      'AI assistants ship pull requests in minutes. Noisy reviewers get ignored in seconds. Veriforge keeps only the real defects that matter.',
    ),
  )

  const grid = el('div', undefined, 'vf-compare-grid')

  // Left: Typical AI Reviewer mockup
  const beforeCard = el('article', undefined, 'vf-compare-card is-before')
  beforeCard.dataset.reveal = ''
  const beforeTop = el('div', undefined, 'vf-compare-top')
  beforeTop.append(
    el('h3', 'Typical AI Reviewer'),
    el('span', '14 Comments · Ignored', 'vf-sv-chip is-danger'),
  )
  const beforeFeed = el('div', undefined, 'vf-compare-feed')
  const noisyRows: readonly { tag: string; tone: string; text: string }[] = [
    {
      tag: 'Nitpick · Line 12',
      tone: 'is-muted',
      text: 'Consider renaming variable u to userRecord for readability.',
    },
    {
      tag: 'Wrong Line · Line 99',
      tone: 'is-danger',
      text: 'Hallucinated reference to checkSession() — line does not exist in diff.',
    },
    {
      tag: 'Repeat Miss',
      tone: 'is-warn',
      text: 'Same missing tenant check slips through again in next week’s PR.',
    },
  ]
  for (const r of noisyRows) {
    const row = el('div', undefined, `vf-mini-comment ${r.tone}`)
    row.append(el('span', r.tag, 'vf-mini-comment-tag'), el('p', r.text))
    beforeFeed.append(row)
  }
  const beforeFoot = el(
    'p',
    'Outcome: Engineers click “Resolve all” and merge the real bug.',
    'vf-compare-outcome is-before',
  )
  beforeCard.append(beforeTop, beforeFeed, beforeFoot)

  // Right: Veriforge mockup
  const afterCard = el('article', undefined, 'vf-compare-card is-after')
  afterCard.dataset.reveal = ''
  afterCard.style.setProperty('--stagger-index', '1')
  const afterTop = el('div', undefined, 'vf-compare-top')
  afterTop.append(
    el('h3', 'Veriforge'),
    el('span', '1 Verified Issue · Fixed', 'vf-sv-chip is-ok'),
  )
  const afterMock = el('div', undefined, 'vf-compare-veriforge-box')
  const vfHead = el('div', undefined, 'vf-compare-vf-head')
  vfHead.append(
    el('span', 'VF', 'vf-sv-bot-avatar'),
    el('strong', 'veriforge-bot'),
    el('span', 'Verified Citation ✓', 'vf-sv-chip is-ok'),
  )
  const vfMsg = el(
    'p',
    'SQL query concatenates raw email input on store.go:12. Switch to parameterized query ($1) before merging.',
    'vf-compare-vf-msg',
  )
  const vfChips = el('div', undefined, 'vf-compare-vf-chips')
  vfChips.append(
    el('span', 'Exact code matched ✓', 'vf-sv-chip is-ok'),
    el('span', 'Fixed before merge', 'vf-sv-chip is-neutral'),
    el('span', 'Saved to Bug Bank', 'vf-sv-chip is-accent'),
  )
  afterMock.append(vfHead, vfMsg, vfChips)

  const afterFoot = el(
    'p',
    'Outcome: Zero noise. Real defect caught early and remembered forever.',
    'vf-compare-outcome is-after',
  )
  afterCard.append(afterTop, afterMock, afterFoot)

  grid.append(beforeCard, afterCard)
  container.append(head, grid)
  section.append(container)
  return section
}

/* ---------- Section 4: Compact 4-Step Pipeline + 2x2 Visual Bento Grid ---------- */

function buildBentoMicroWidget(kind: ProductPillar['widgetKind']): HTMLElement {
  const box = el('div', undefined, `vf-bento-widget is-${kind}`)
  if (kind === 'citation') {
    const row = el('div', undefined, 'vf-bento-pills')
    row.append(
      el('span', 'Quote ✓', 'vf-sv-chip is-ok'),
      el('span', 'Bounds ✓', 'vf-sv-chip is-ok'),
      el('span', 'Scope ✓', 'vf-sv-chip is-ok'),
    )
    const bar = el('div', undefined, 'vf-bento-bar')
    const fill = el('div', undefined, 'vf-bento-bar-fill')
    fill.style.width = '100%'
    bar.append(fill)
    box.append(row, bar)
  } else if (kind === 'security') {
    const row = el('div', undefined, 'vf-bento-pills')
    row.append(
      el('span', 'OSV.dev Live', 'vf-sv-chip is-info'),
      el('span', 'Secret Scan', 'vf-sv-chip is-ok'),
      el('span', 'Path Guard', 'vf-sv-chip is-accent'),
    )
    box.append(row)
  } else if (kind === 'bug-bank') {
    const row = el('div', undefined, 'vf-bento-loop')
    row.append(
      el('span', 'Missed Bug', 'vf-sv-chip is-danger'),
      el('span', '→', 'vf-bento-arrow'),
      el('span', '362+ Patterns', 'vf-sv-chip is-accent'),
      el('span', '→', 'vf-bento-arrow'),
      el('span', 'Blocked Next PR', 'vf-sv-chip is-ok'),
    )
    box.append(row)
  } else {
    const row = el('div', undefined, 'vf-bento-pills')
    const livePill = el('span', undefined, 'vf-sv-chip is-ok')
    livePill.append(el('span', undefined, 'vf-dot vf-dot-live'), document.createTextNode('Sandbox Ready'))
    row.append(
      livePill,
      el('span', 'Tests Verified', 'vf-sv-chip is-neutral'),
      el('span', 'Isolated E2B', 'vf-sv-chip is-info'),
    )
    box.append(row)
  }
  return box
}

function buildFeaturesBento(
  mountSignal: AbortSignal,
  onNavigate?: (path: string) => void,
): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-features-section')
  section.id = 'features'
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'HOW IT WORKS', 'vf-landing-eyebrow'),
    el('h2', 'Every pull request, verified end to end'),
    el(
      'p',
      'One streamlined pipeline combines deterministic security guards, team bug memory, and citation-checked AI review.',
    ),
  )

  // Single horizontal 4-step pipeline strip
  const pipeline = el('ol', undefined, 'vf-pipeline-strip')
  pipeline.dataset.reveal = ''
  PIPELINE_STEPS.forEach((step, idx) => {
    const item = el('li', undefined, 'vf-pipeline-step')
    item.append(
      el('span', step.num, 'vf-pipeline-num'),
      (() => {
        const copy = el('div', undefined, 'vf-pipeline-copy')
        copy.append(el('strong', step.title), el('span', step.caption))
        return copy
      })(),
    )
    pipeline.append(item)
    if (idx < PIPELINE_STEPS.length - 1) {
      const sep = el('li', '→', 'vf-pipeline-arrow')
      sep.setAttribute('aria-hidden', 'true')
      pipeline.append(sep)
    }
  })

  // Compact 2x2 Visual Bento Grid
  const bento = el('div', undefined, 'vf-bento-grid')
  PRODUCT_PILLARS.forEach((pillar, idx) => {
    const card = el('article', undefined, 'vf-bento-card')
    card.dataset.reveal = ''
    card.style.setProperty('--stagger-index', String(idx))

    const top = el('div', undefined, 'vf-bento-top')
    const iconBox = el('span', undefined, 'vf-bento-icon')
    iconBox.append(createBentoIcon(pillar.widgetKind))
    top.append(iconBox, el('span', pillar.eyebrow, 'vf-bento-eyebrow'))

    const title = el('h3', pillar.title, 'vf-bento-title')
    const desc = el('p', pillar.description, 'vf-bento-desc')
    const widget = buildBentoMicroWidget(pillar.widgetKind)

    const link = el('a', pillar.ctaLabel, 'vf-bento-link')
    bindRouteLink(link, pillar.href, onNavigate, mountSignal)

    card.append(top, title, desc, widget, link)
    bento.append(card)
  })

  container.append(head, pipeline, bento)
  section.append(container)
  return section
}

/* ---------- Section 5: Friendly 1-Click Interactive Try-It-Live Section ---------- */

function buildLiveDemo(mountSignal: AbortSignal): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-demo-section')
  section.id = 'demo'
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'TRY IT LIVE', 'vf-landing-eyebrow'),
    el('h2', 'Try Veriforge on a real sample — zero signup'),
    el(
      'p',
      'Run a real citation-verified review against our Go sample in one click, or expand the editor to test your own diff.',
    ),
  )

  const layout = el('div', undefined, 'vf-demo-grid')
  layout.dataset.reveal = ''

  const form = el('form', undefined, 'vf-demo-control-card')

  // Clean 1-Click Sample Card FIRST
  const sampleCard = el('div', undefined, 'vf-demo-sample-card')
  const sampleMeta = el('div', undefined, 'vf-demo-sample-meta')
  sampleMeta.append(
    el('span', 'Go · Security & Reliability', 'vf-sv-chip is-accent'),
    el('span', 'Ready to run', 'vf-sv-chip is-ok'),
  )
  sampleCard.append(
    sampleMeta,
    el('h3', 'Sample: Go SQL Injection & Auth Check', 'vf-demo-sample-title'),
    el(
      'p',
      'Tests string-concatenated SQL input and swallowed error handling in internal/users/store.go.',
      'vf-demo-sample-desc',
    ),
  )

  const buttonGroup = el('div', undefined, 'vf-landing-demo-btn-group')
  const runButton = el('button', 'Run Live Review →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  runButton.type = 'submit'
  const resetButton = el('button', 'Reset Sample', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  resetButton.type = 'button'
  buttonGroup.append(runButton, resetButton)
  sampleCard.append(buttonGroup)

  // Editable unified diff tucked neatly inside a collapsible <details> disclosure
  const disclosure = el('details', undefined, 'vf-demo-disclosure')
  const disclosureSummary = el('summary', 'Customize or paste your own diff', 'vf-demo-disclosure-summary')

  const editorWrap = el('div', undefined, 'vf-demo-editor-wrap')
  const label = el('label', 'Unified diff input', 'vf-landing-label')
  const textareaId = 'vf-landing-demo-diff'
  label.htmlFor = textareaId

  const textarea = el('textarea', undefined, 'vf-landing-textarea')
  textarea.id = textareaId
  textarea.name = 'diff'
  textarea.spellcheck = false
  textarea.value = DEMO_SAMPLE_DIFF

  const hint = el(
    'p',
    `Up to ${DEMO_MAX_DIFF_CHARS.toLocaleString('en-US')} characters. Free open access with fair rate limits.`,
    'vf-landing-demo-hint',
  )
  editorWrap.append(label, textarea, hint)
  disclosure.append(disclosureSummary, editorWrap)

  form.append(sampleCard, disclosure)

  // Output panel
  const output = el('div', undefined, 'vf-landing-demo-output')
  output.setAttribute('aria-live', 'polite')
  output.setAttribute('role', 'region')
  output.setAttribute('aria-label', 'Live review output')
  output.tabIndex = -1

  const renderReadyState = (): void => {
    output.replaceChildren()
    const ready = el('div', undefined, 'vf-demo-ready')
    ready.append(
      el('span', 'Live Reviewer Ready', 'vf-sv-chip is-ok'),
      el('h3', 'Citation-verified findings will appear here', 'vf-demo-ready-title'),
      el(
        'p',
        'Click “Run Live Review →” to execute a real review and inspect severity badges, exact file locations, and verified evidence.',
        'vf-demo-ready-desc',
      ),
    )
    output.append(ready)
  }
  renderReadyState()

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
      renderReadyState()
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
        disclosure.open = true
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
        el('p', 'Sending changes to the live Veriforge reviewer…', 'vf-landing-muted'),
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
          runButton.textContent = 'Run Live Review →'
        }
      })()
    },
    { signal: mountSignal },
  )

  layout.append(form, output)
  container.append(head, layout)
  section.append(container)
  return section
}

/* ---------- Section 6: Compact Single-Card Tabbed Ecosystem & Quickstart ---------- */

function buildEcosystemSection(
  mountSignal: AbortSignal,
  onNavigate?: (path: string) => void,
): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-ecosystem-section')
  section.id = 'docs'
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'INTEGRATIONS', 'vf-landing-eyebrow'),
    el('h2', 'Works where your team already ships'),
    el(
      'p',
      'Install the GitHub App for automatic PR comments or plug Veriforge into your terminal, AI coding agent, or CI.',
    ),
  )

  const card = el('div', undefined, 'vf-ecosystem-card')
  card.dataset.reveal = ''

  const tablist = el('div', undefined, 'vf-eco-tablist')
  tablist.setAttribute('role', 'tablist')
  tablist.setAttribute('aria-label', 'Veriforge integrations')

  const panel = el('div', undefined, 'vf-eco-panel')
  panel.id = 'vf-eco-panel'
  panel.setAttribute('role', 'tabpanel')
  panel.tabIndex = 0

  let activeIndex = 0
  const buttons: HTMLButtonElement[] = []

  const renderEcoTab = (tab: EcosystemTab): void => {
    panel.replaceChildren()
    panel.dataset.activeEco = tab.id
    panel.setAttribute('aria-labelledby', `vf-eco-tab-${tab.id}`)

    const copy = el('div', undefined, 'vf-eco-copy')
    copy.append(el('h3', tab.headline), el('p', tab.description))

    const actionArea = el('div', undefined, 'vf-eco-action')
    if (tab.command) {
      actionArea.append(
        buildCommandBlock(tab.command, tab.commandAriaLabel ?? `Copy ${tab.label} command`, Boolean(tab.commandPrompt)),
      )
    } else if (tab.actionLabel && tab.actionHref) {
      const link = el('a', tab.actionLabel, 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
      link.href = tab.actionHref
      if (tab.actionExternal) {
        link.target = '_blank'
        link.rel = 'noopener noreferrer'
      }
      actionArea.append(link)
    }

    panel.append(copy, actionArea)
  }

  const selectEco = (nextIndex: number, moveFocus: boolean): void => {
    const clamped = (nextIndex + ECOSYSTEM_TABS.length) % ECOSYSTEM_TABS.length
    activeIndex = clamped
    const current = ECOSYSTEM_TABS[clamped]!
    buttons.forEach((btn, idx) => {
      const selected = idx === clamped
      btn.setAttribute('aria-selected', String(selected))
      btn.tabIndex = selected ? 0 : -1
      btn.classList.toggle('is-active', selected)
    })
    renderEcoTab(current)
    if (moveFocus) {
      buttons[clamped]?.focus()
    }
  }

  ECOSYSTEM_TABS.forEach((tab, idx) => {
    const btn = el('button', tab.label, 'vf-eco-tab') as HTMLButtonElement
    btn.type = 'button'
    btn.id = `vf-eco-tab-${tab.id}`
    btn.setAttribute('role', 'tab')
    btn.setAttribute('aria-controls', 'vf-eco-panel')
    btn.setAttribute('aria-selected', String(idx === 0))
    btn.tabIndex = idx === 0 ? 0 : -1
    if (idx === 0) btn.classList.add('is-active')

    btn.addEventListener('click', () => selectEco(idx, false), { signal: mountSignal })
    btn.addEventListener(
      'keydown',
      (event) => {
        if (event.key === 'ArrowRight' || event.key === 'ArrowDown') {
          event.preventDefault()
          selectEco(activeIndex + 1, true)
        } else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') {
          event.preventDefault()
          selectEco(activeIndex - 1, true)
        } else if (event.key === 'Home') {
          event.preventDefault()
          selectEco(0, true)
        } else if (event.key === 'End') {
          event.preventDefault()
          selectEco(ECOSYSTEM_TABS.length - 1, true)
        }
      },
      { signal: mountSignal },
    )

    buttons.push(btn)
    tablist.append(btn)
  })

  selectEco(0, false)

  const cardFoot = el('div', undefined, 'vf-eco-foot')
  const docsBtn = el('a', 'Explore Developer Docs →', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  bindRouteLink(docsBtn, '/docs', onNavigate, mountSignal)
  cardFoot.append(
    el('span', 'Full setup guides, configuration reference, and CI recipes.', 'vf-eco-foot-note'),
    docsBtn,
  )

  card.append(tablist, panel, cardFoot)
  container.append(head, card)
  section.append(container)
  return section
}

/* ---------- Section 7: Clean, Confident Pricing Section ---------- */

function buildPricing(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-pricing-section')
  section.id = 'pricing'
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'PRICING', 'vf-landing-eyebrow'),
    el('h2', 'Free to start. Open source to self-host.'),
    el(
      'p',
      'Review public pull requests right away with zero signup, or run Veriforge privately on your own infrastructure.',
    ),
  )

  const grid = el('div', undefined, 'vf-plan-grid')

  const plans: readonly {
    name: string
    price: string
    cadence: string
    summary: string
    highlighted: boolean
    benefits: readonly string[]
    ctaLabel: string
    ctaHref: string
    ctaExternal?: boolean
  }[] = [
    {
      name: 'Cloud Open Access',
      price: PRICING_FACTS.priceLabel,
      cadence: 'free to start',
      summary: 'Instant citation-verified reviews for public GitHub PRs and pasted diffs.',
      highlighted: true,
      benefits: [
        'Zero account, credit card, or API key required',
        '100% citation verification with zero hallucinated lines',
        '362+ Self-Learning Bug Bank patterns included',
        'GitHub App, CLI, MCP Server, and web reviewer ready now',
      ],
      ctaLabel: 'Review a PR Free →',
      ctaHref: '/review',
    },
    {
      name: 'Self-Hosted & Private Repos',
      price: 'Open Source',
      cadence: 'deploy anywhere',
      summary: 'Full control for private repositories, custom model keys, and internal security policies.',
      highlighted: false,
      benefits: [
        'Review private repositories inside your own network',
        'Bring your own LLM keys and custom Bug Bank rules',
        'Full Rust security gateway and isolated fix sandbox',
        'Deploy with Docker or source with zero vendor lock-in',
      ],
      ctaLabel: 'Deploy from GitHub ↗',
      ctaHref: GITHUB_REPO_URL,
      ctaExternal: true,
    },
  ]

  plans.forEach((plan, idx) => {
    const card = el('article', undefined, `vf-plan-card${plan.highlighted ? ' is-highlighted' : ''}`)
    card.dataset.reveal = ''
    card.style.setProperty('--stagger-index', String(idx))

    const top = el('div', undefined, 'vf-plan-top')
    top.append(el('h3', plan.name))
    if (plan.highlighted) {
      top.append(el('span', 'Most Popular', 'vf-sv-chip is-ok'))
    }

    const priceRow = el('div', undefined, 'vf-plan-price-row')
    priceRow.append(
      el('span', plan.price, 'vf-plan-price'),
      el('span', plan.cadence, 'vf-plan-cadence'),
    )

    const list = el('ul', undefined, 'vf-plan-benefits')
    for (const b of plan.benefits) {
      const li = el('li')
      const icon = el('span', undefined, 'vf-plan-check')
      icon.append(createCheckSvg())
      li.append(icon, document.createTextNode(b))
      list.append(li)
    }

    const cta = el(
      'a',
      plan.ctaLabel,
      `vf-landing-btn ${plan.highlighted ? 'vf-landing-btn-primary' : 'vf-landing-btn-secondary'} vf-landing-btn-pill vf-plan-cta`,
    )
    if (plan.ctaExternal) {
      cta.href = plan.ctaHref
      cta.target = '_blank'
      cta.rel = 'noopener noreferrer'
    } else {
      bindRouteLink(cta, plan.ctaHref, onNavigate, mountSignal)
    }

    card.append(top, priceRow, el('p', plan.summary, 'vf-plan-summary'), list, cta)
    grid.append(card)
  })

  const foot = el('div', undefined, 'vf-plan-foot')
  const limitsLink = el('a', 'View full limits & pricing →', 'vf-landing-inline-link')
  bindRouteLink(limitsLink, '/pricing', onNavigate, mountSignal)
  foot.append(limitsLink)

  container.append(head, grid, foot)
  section.append(container)
  return section
}

/* ---------- Section 8: Compact "On the Roadmap (UI Mockups)" Strip ---------- */

function buildRoadmapStrip(
  mountSignal: AbortSignal,
  onNavigate?: (path: string) => void,
): HTMLElement {
  const section = el('section', undefined, 'vf-roadmap-section')
  section.setAttribute('aria-label', 'Upcoming workflow UI mockups')
  const container = el('div', undefined, 'vf-landing-container')

  const bar = el('div', undefined, 'vf-roadmap-bar')
  bar.dataset.reveal = ''

  const lead = el('div', undefined, 'vf-roadmap-lead')
  lead.append(
    el('strong', 'On the Roadmap'),
    el('span', 'Interactive UI mockups of upcoming team workflows:', 'vf-roadmap-desc'),
  )

  const pills = el('div', undefined, 'vf-roadmap-pills')
  for (const item of ROADMAP_MOCKUPS) {
    const link = el('a', undefined, 'vf-roadmap-pill')
    link.append(
      el('span', item.label),
      el('span', 'Mockup', 'vf-roadmap-pill-badge'),
    )
    bindRouteLink(link, item.href, onNavigate, mountSignal)
    pills.append(link)
  }

  bar.append(lead, pills)
  container.append(bar)
  section.append(container)
  return section
}

/* ---------- Section 9: Single-Column Centered FAQ ---------- */

function buildLandingFaq(): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-faq-section')
  const container = el('div', undefined, 'vf-landing-container')

  const head = el('div', undefined, 'vf-landing-section-head vf-section-head-center')
  head.dataset.reveal = ''
  head.append(
    el('p', 'FAQ', 'vf-landing-eyebrow'),
    el('h2', 'Common questions'),
    el('p', 'Straight answers on verification, privacy, and getting started.'),
  )

  const list = el('div', undefined, 'vf-landing-faq-list')
  list.dataset.reveal = ''

  const items: readonly { q: string; a: string }[] = [
    {
      q: 'How does Veriforge avoid hallucinated code review comments?',
      a: 'Every draft finding passes a three-step verification check before it is shown: the quoted code must match your file verbatim, line numbers must exist within the file, and the issue must map to your diff. Anything unverified is dropped automatically.',
    },
    {
      q: 'Do I need an account or API key to try Veriforge?',
      a: 'No. Cloud Open Access is free to try on any public pull request or unified diff in about 10 seconds with zero signup or credit card.',
    },
    {
      q: 'How does the Self-Learning Bug Bank work?',
      a: 'When your team catches a bug that slipped past review, you can record it as a missed finding. Once reviewed and indexed into the Bug Bank, Veriforge automatically checks future pull requests for that same failure pattern.',
    },
    {
      q: 'Can we use Veriforge on private repositories?',
      a: 'Yes. Veriforge is open source and designed to self-host inside your own infrastructure, so private codebases, model keys, and security policies stay under your control.',
    },
    {
      q: 'Which languages and developer tools are supported?',
      a: 'Veriforge has deep pattern coverage for Go, TypeScript, Python, and Rust, and works across the GitHub App, local CLI, MCP Server for AI coding agents, TypeScript SDK, and HTTP API.',
    },
  ]

  for (const item of items) {
    const details = el('details', undefined, 'vf-faq-item')
    details.append(el('summary', item.q), el('p', item.a, 'vf-faq-answer'))
    list.append(details)
  }

  container.append(head, list)
  section.append(container)
  return section
}

/* ---------- Section 10: High-Contrast Final CTA Banner ---------- */

function buildFinalCta(mountSignal: AbortSignal, onNavigate?: (path: string) => void): HTMLElement {
  const section = el('section', undefined, 'vf-landing-section vf-final-cta-section')
  const container = el('div', undefined, 'vf-landing-container')

  const banner = el('div', undefined, 'vf-final-cta-card')
  banner.dataset.reveal = ''
  banner.append(
    el('p', 'GET STARTED IN 10 SECONDS', 'vf-landing-eyebrow'),
    el('h2', 'Trust every pull request you merge.'),
    el(
      'p',
      'Run your first citation-verified pull request review free — no signup, no setup friction.',
      'vf-final-cta-sub',
    ),
  )

  const actions = el('div', undefined, 'vf-final-cta-actions')
  const tryBtn = el('a', 'Try Free PR Review →', 'vf-landing-btn vf-landing-btn-primary vf-landing-btn-pill')
  bindRouteLink(tryBtn, '/review', onNavigate, mountSignal)

  const ghBtn = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary vf-landing-btn-pill')
  ghBtn.href = GITHUB_APP_INSTALL_URL
  ghBtn.target = '_blank'
  ghBtn.rel = 'noopener noreferrer'

  actions.append(tryBtn, ghBtn)
  banner.append(actions)
  container.append(banner)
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
  document.title = 'Veriforge — Citation-Verified AI Code Review & Security'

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
    buildFeaturesBento(mountSignal, options.onNavigate),
    buildLiveDemo(mountSignal),
    buildEcosystemSection(mountSignal, options.onNavigate),
    buildPricing(mountSignal, options.onNavigate),
    buildRoadmapStrip(mountSignal, options.onNavigate),
    buildLandingFaq(),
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
