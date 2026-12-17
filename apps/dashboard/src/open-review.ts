import { getCachedAuthUser, syncUserReview } from './auth-client'
import { probeServiceHealth } from './health'
import {
  computeSessionMetrics,
  effectiveOnboardingState,
  loadOnboardingState,
  markOnboardingMilestone,
  onboardingCompletionCount,
  setOnboardingDismissed,
  subscribeOnboardingChanges,
} from './onboarding'
import {
  clearSessionReviews,
  loadSessionReviews,
  sessionReviewFromOpenResult,
  upsertSessionReview,
  type SessionReviewEntry,
} from './session-reviews'
import { GITHUB_APP_INSTALL_URL, INSTALL_COMMANDS } from './site-config'
import { showToast } from './toast'

const severityOrder = ['critical', 'high', 'medium', 'low', 'info'] as const
const terminalStatuses = new Set(['completed', 'failed', 'cancelled'])
const pullPathPattern = /^\/([^/]+)\/([^/]+)\/pull\/([1-9][0-9]*)\/?$/
const OPEN_REVIEW_MODES = ['review', 'security', 'qa'] as const
const OPEN_REVIEW_STATUSES = new Set<string>(['queued', 'running', 'completed', 'failed', 'cancelled'])
const OPEN_REVIEW_POLL_INTERVAL_MS = 3_000
const OPEN_REVIEW_TIMEOUT_MS = 300_000

export type OpenReviewMode = typeof OPEN_REVIEW_MODES[number]
export type OpenReviewStatus = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled'
export type OpenReviewFinding = Readonly<{ severity: typeof severityOrder[number]; file?: string; line?: number; title: string; evidence?: string; validated?: boolean; citation_verified?: boolean }>
export type OpenReviewCoverage = Readonly<{ chunks_total: number; chunks_reviewed: number; chunks_failed: number; files_total: number; files_reviewed: number; complete: boolean; failed_chunks: readonly number[]; citations_verified?: number; citations_dropped?: number }>
export type OpenReviewBugBank = Readonly<{ assisted?: boolean; entries?: readonly Readonly<{ id: string; class?: string; language?: string; similarity?: number }>[] }>
export type OpenReviewResult = Readonly<{ job_id: string; status: OpenReviewStatus; findings: readonly OpenReviewFinding[]; model_status?: string; model?: string; repository: string; pull_request?: number; pull_request_url?: string; commit_sha: string; mode: string; files_reviewed: number; truncated: boolean; warnings?: readonly string[]; rate_limit: Readonly<{ limit: number; remaining: number; reset_at: string; unlimited?: boolean }>; coverage?: OpenReviewCoverage; bug_bank?: OpenReviewBugBank }>

export function normalizeGitHubPullRequestUrl(rawValue: string): string {
  const value = rawValue.trim()
  if (!value) throw new Error('Paste a public GitHub pull request URL.')
  let url: URL
  try { url = new URL(value.includes('://') ? value : `https://${value}`) } catch { throw new Error('Enter a pull request URL such as github.com/owner/repo/pull/123.') }
  if (url.protocol !== 'https:' || url.hostname !== 'github.com' || url.username || url.password || url.port) throw new Error('Only public github.com/owner/repo/pull/123 URLs are supported.')
  const match = pullPathPattern.exec(url.pathname)
  if (!match) throw new Error('The URL must point directly to a pull request: /owner/repo/pull/123.')
  return `https://github.com/${match[1]}/${match[2]}/pull/${match[3]}`
}

export function normalizeOpenReviewMode(rawValue: string | undefined): OpenReviewMode {
  if (rawValue === 'security' || rawValue === 'qa') return rawValue
  return 'review'
}

export function isTerminalOpenStatus(status: string): boolean { return terminalStatuses.has(status) }
export function openReviewErrorMessage(status: number, payload: unknown, retryAfter: string | null): string {
  const record = payload !== null && typeof payload === 'object' && !Array.isArray(payload) ? payload as Record<string, unknown> : undefined
  const error = record?.error !== null && typeof record?.error === 'object' && !Array.isArray(record.error) ? record.error as Record<string, unknown> : undefined
  if (status === 429) return `Rate limit reached for this IP. ${retryAfter ? `Try again in about ${retryAfter} seconds.` : 'Try again after the rate-limit reset.'}`
  if (typeof error?.message === 'string' && error.message.trim()) return error.message
  if (status >= 500) return 'The review service could not prepare this pull request. Try again shortly.'
  return 'The pull request could not be reviewed.'
}

export function mergePolledOpenReview(submitted: OpenReviewResult, polled: OpenReviewResult): OpenReviewResult {
  return {
    ...polled,
    pull_request_url: polled.pull_request_url ?? submitted.pull_request_url,
    files_reviewed: polled.files_reviewed || submitted.files_reviewed,
    truncated: polled.truncated || submitted.truncated,
    warnings: polled.warnings?.length ? polled.warnings : submitted.warnings,
    coverage: polled.coverage ?? submitted.coverage,
    bug_bank: polled.bug_bank ?? submitted.bug_bank,
  }
}

export function openReviewCoverageSummary(coverage: OpenReviewCoverage): string {
  const parts = [`${coverage.chunks_reviewed}/${coverage.chunks_total} chunks reviewed`, `${coverage.files_reviewed}/${coverage.files_total} files reviewed`]
  if (coverage.failed_chunks.length) parts.push(`failed chunks ${coverage.failed_chunks.join(', ')}`)
  if (coverage.citations_verified !== undefined || coverage.citations_dropped !== undefined) parts.push(`citations verified ${coverage.citations_verified ?? 0}, dropped ${coverage.citations_dropped ?? 0}`)
  parts.push(coverage.complete ? 'complete' : 'incomplete')
  return `Coverage: ${parts.join(' · ')}`
}

export function emptyFindingsMessage(modelStatus: string | undefined): string {
  if (modelStatus === 'skipped') return 'Analysis was skipped; no model review ran for this pull request.'
  if (modelStatus === 'failed') return 'Model analysis failed before returning findings.'
  if (modelStatus === 'reviewed') return 'No findings returned for this pull request.'
  return 'No findings returned; the model status was not reported.'
}

export function modelSummary(modelStatus: string | undefined, model: string | undefined): string {
  const status = modelStatus ?? 'not reported'
  return model ? `${status} (${model})` : status
}

function el<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string, className?: string): HTMLElementTagNameMap[K] { const node = document.createElement(tag); if (text !== undefined) node.textContent = text; if (className) node.className = className; return node }
function abortableSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) { reject(new DOMException('Aborted', 'AbortError')); return }
    const onAbort = (): void => { window.clearTimeout(timer); reject(new DOMException('Aborted', 'AbortError')) }
    const timer = window.setTimeout(() => { signal.removeEventListener('abort', onAbort); resolve() }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}
function shortSha(value: string): string { return value.length > 12 ? `${value.slice(0, 7)}…${value.slice(-4)}` : value }
function formatTimestamp(iso: string): string {
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return iso
  return new Intl.DateTimeFormat('en', { dateStyle: 'short', timeStyle: 'short' }).format(parsed)
}
export function isSafeHttpUrl(rawUrl: string | undefined): rawUrl is string {
  if (!rawUrl || !rawUrl.trim()) return false
  try {
    const parsed = new URL(rawUrl)
    return parsed.protocol === 'https:'
  } catch {
    return false
  }
}

export function assertOpenReviewPayload(payload: unknown): OpenReviewResult {
  if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) {
    throw new Error('The review service returned an unexpected response.')
  }
  const record = payload as Record<string, unknown>
  if (typeof record.job_id !== 'string' || !record.job_id.trim()) {
    throw new Error('The review service response is missing a valid job_id.')
  }
  if (typeof record.status !== 'string' || !OPEN_REVIEW_STATUSES.has(record.status)) {
    throw new Error('The review service returned an unknown review status.')
  }
  const findings = Array.isArray(record.findings) ? (record.findings as OpenReviewFinding[]) : []
  const rateLimitRaw =
    record.rate_limit !== null && typeof record.rate_limit === 'object' && !Array.isArray(record.rate_limit)
      ? (record.rate_limit as Record<string, unknown>)
      : {}
  return {
    ...(record as OpenReviewResult),
    job_id: record.job_id.trim(),
    status: record.status as OpenReviewStatus,
    findings,
    repository: typeof record.repository === 'string' ? record.repository : 'external/diff',
    commit_sha: typeof record.commit_sha === 'string' ? record.commit_sha : '',
    mode: typeof record.mode === 'string' && record.mode.trim() ? record.mode : 'review',
    files_reviewed: typeof record.files_reviewed === 'number' ? record.files_reviewed : 0,
    truncated: Boolean(record.truncated),
    rate_limit: {
      limit: typeof rateLimitRaw.limit === 'number' ? rateLimitRaw.limit : 0,
      remaining: typeof rateLimitRaw.remaining === 'number' ? rateLimitRaw.remaining : 0,
      reset_at: typeof rateLimitRaw.reset_at === 'string' ? rateLimitRaw.reset_at : '',
      ...(typeof rateLimitRaw.unlimited === 'boolean' ? { unlimited: rateLimitRaw.unlimited } : {}),
    },
  }
}

async function readJson(response: Response): Promise<unknown> { try { return await response.json() } catch { return undefined } }
async function postOpenReview(pullRequestUrl: string, mode: OpenReviewMode, signal: AbortSignal): Promise<OpenReviewResult> {
  const response = await fetch('/v1/open/reviews', { method: 'POST', headers: { 'Content-Type': 'application/json', Accept: 'application/json' }, body: JSON.stringify({ pull_request_url: pullRequestUrl, mode, wait: false }), signal })
  const payload = await readJson(response)
  if (!response.ok) throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  return assertOpenReviewPayload(payload)
}
async function getOpenReview(jobId: string, signal: AbortSignal): Promise<OpenReviewResult> {
  const response = await fetch(`/v1/open/reviews/${encodeURIComponent(jobId)}`, { headers: { Accept: 'application/json' }, signal })
  const payload = await readJson(response)
  if (!response.ok) throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  return assertOpenReviewPayload(payload)
}
function badge(text: string, className: string): HTMLSpanElement { return el('span', text, `badge ${className}`) }
export function findingBadges(finding: OpenReviewFinding): string[] {
  const badges: string[] = [finding.severity]
  if (finding.citation_verified) badges.push('citation verified')
  return badges
}
function findingCard(finding: OpenReviewFinding): HTMLElement {
  const article = el('article', undefined, 'finding')
  const top = el('div', undefined, 'finding-header')
  top.append(el('h3', finding.title || 'Untitled finding'))
  const tags = el('div', undefined, 'finding-tags')
  findingBadges(finding).forEach((text) => tags.append(badge(text, text === 'citation verified' ? 'citation-verified' : `severity-${text}`)))
  top.append(tags)
  article.append(top)
  article.append(el('p', `${finding.file ?? 'Location redacted'}${finding.line ? `:${finding.line}` : ''}`, 'code-location'))
  if (finding.evidence) article.append(el('p', finding.evidence, 'evidence'))
  return article
}
function renderResult(panel: HTMLElement, result: OpenReviewResult): void {
  panel.replaceChildren()
  const summary = el('div', undefined, 'open-result-summary')
  const titleRow = el('div', undefined, 'open-result-title-row')
  titleRow.append(
    el('h2', result.status === 'completed' ? `Findings (${result.findings.length})` : `Review ${result.status}`),
    badge(result.status, `status-${result.status}`),
  )
  if (result.bug_bank?.assisted) {
    titleRow.append(badge('Bug bank assisted', 'citation-verified'))
  }
  const metaParts = [
    `${result.repository}${result.pull_request ? ` · PR #${result.pull_request}` : ''}`,
    shortSha(result.commit_sha),
    `${result.mode} mode`,
    `${result.files_reviewed} files`,
    ...(result.truncated ? ['truncated input'] : []),
    `model ${modelSummary(result.model_status, result.model)}`,
  ]
  if (result.rate_limit && !result.rate_limit.unlimited) {
    metaParts.push(`quota ${result.rate_limit.remaining}/${result.rate_limit.limit}`)
  }
  const meta = el('p', metaParts.join(' · '), 'muted')
  summary.append(titleRow, meta)
  if (result.coverage) summary.append(el('p', openReviewCoverageSummary(result.coverage), 'open-coverage'))
  if (isSafeHttpUrl(result.pull_request_url)) { const link = el('a', 'Open pull request on GitHub ↗', 'open-pr-link'); link.href = result.pull_request_url; link.target = '_blank'; link.rel = 'noopener noreferrer'; summary.append(link) }
  panel.append(summary)
  if (result.warnings?.length) { const warnings = el('div', undefined, 'open-warnings'); result.warnings.forEach((warning) => warnings.append(el('p', warning))); panel.append(warnings) }
  if (result.status !== 'completed') { panel.append(el('p', result.status === 'failed' ? 'The review failed before findings were returned.' : 'The review did not finish.', 'muted')); return }
  if (!result.findings.length) { panel.append(el('p', emptyFindingsMessage(result.model_status), 'open-no-findings')); return }
  const list = el('div', undefined, 'finding-list')
  ;[...result.findings].sort((a, b) => severityOrder.indexOf(a.severity) - severityOrder.indexOf(b.severity)).forEach((finding) => list.append(findingCard(finding)))
  panel.append(list)
}
type ProgressView = Readonly<{
  update: (result: OpenReviewResult) => void
}>

function createPendingSkeleton(): HTMLElement {
  const stack = el('div', undefined, 'vf-skeleton-stack')
  stack.setAttribute('aria-hidden', 'true')
  stack.append(
    el('div', undefined, 'vf-skeleton vf-skeleton-line is-medium'),
    el('div', undefined, 'vf-skeleton vf-skeleton-line is-short'),
    el('div', undefined, 'vf-skeleton vf-skeleton-card'),
  )
  return stack
}

function mountProgressView(panel: HTMLElement, initial: OpenReviewResult, onStop: () => void): ProgressView {
  panel.replaceChildren()
  const wrap = el('div', undefined, 'open-pending-stack')
  const top = el('div', undefined, 'open-result-title-row')
  const statusPill = el('span', undefined, `badge status-${initial.status}`)
  const dot = el('span', undefined, 'vf-dot vf-dot-live')
  const statusText = document.createTextNode(initial.status)
  statusPill.append(dot, statusText)
  top.append(el('h2', 'Review in progress'), statusPill)
  const detailText = el('p', '', 'muted')
  const jobText = el('p', '', 'code-location')
  const actions = el('div', undefined, 'open-pending-actions')
  const stopBtn = el('button', 'Stop waiting', 'secondary-button') as HTMLButtonElement
  stopBtn.type = 'button'
  stopBtn.addEventListener('click', onStop)
  actions.append(stopBtn)
  wrap.append(top, detailText, jobText, createPendingSkeleton(), actions)
  panel.append(wrap)

  const update = (result: OpenReviewResult): void => {
    statusText.textContent = result.status
    statusPill.className = `badge status-${result.status}`
    detailText.textContent = `${result.repository}${result.pull_request ? ` · PR #${result.pull_request}` : ''} · polling /v1/open/reviews every 3 seconds (client timeout 5 minutes).`
    jobText.textContent = `Job ${result.job_id}`
  }
  update(initial)
  return { update }
}

export type MountOpenReviewOptions = Readonly<{
  notice?: string
  onNavigate?: (path: string) => void
}>

export function mountOpenReviewPage(root: HTMLElement, options: MountOpenReviewOptions = {}): () => void {
  installOpenReviewStyle()
  const mountController = new AbortController()
  const container = el('div', undefined, 'shell open-review-page')

  const header = el('header', undefined, 'page-header')
  header.append(
    el('p', 'VERIFORGE / TRIAGE & OPEN REVIEW'),
    el('h1', 'Review a public pull request'),
    el('p', 'Paste a public GitHub pull request URL and choose Review, Security, or QA mode. No account, signup, or API key required.'),
  )

  if (options.notice) {
    const noticeBox = el('div', options.notice, 'open-notice-banner')
    noticeBox.setAttribute('role', 'status')
    header.append(noticeBox)
  }

  const formCard = el('section', undefined, 'panel open-review-form-card')
  const form = el('form', undefined, 'open-review-form') as HTMLFormElement
  const input = el('input') as HTMLInputElement
  input.type = 'text'
  input.inputMode = 'url'
  input.name = 'pull_request_url'
  input.required = true
  input.placeholder = 'https://github.com/owner/repo/pull/123'
  input.autocomplete = 'off'
  input.spellcheck = false
  input.setAttribute('aria-label', 'GitHub pull request URL')
  if (typeof window !== 'undefined' && window.location?.search) {
    const prefillPr = new URLSearchParams(window.location.search).get('pr')?.trim()
    if (prefillPr) input.value = prefillPr
  }

  const modeSelect = el('select', undefined, 'open-mode-select') as HTMLSelectElement
  modeSelect.name = 'mode'
  modeSelect.setAttribute('aria-label', 'Review mode')
  for (const [value, label] of [
    ['review', 'Review mode'],
    ['security', 'Security mode'],
    ['qa', 'QA mode'],
  ] as const) {
    const option = el('option', label) as HTMLOptionElement
    option.value = value
    modeSelect.append(option)
  }

  const submit = el('button', 'Run PR review', 'primary-button') as HTMLButtonElement
  submit.type = 'submit'
  form.append(input, modeSelect, submit)
  formCard.append(
    form,
    el('p', 'Protected only by a per-IP rate limit (30 reviews/hr default). Input is chunked up to 50 files / 2,000,000 characters with explicit coverage reporting.', 'muted open-form-footnote'),
  )

  const output = el('section', undefined, 'panel open-review-output')
  output.hidden = true
  output.setAttribute('aria-live', 'polite')

  // Verifiable Getting Started Checklist (CodeRabbit Quick Start pattern, zero fake states)
  const onboardingSection = el('section', undefined, 'panel open-onboarding-panel')
  const onboardingBody = el('div', undefined, 'open-onboarding-body')
  onboardingSection.append(onboardingBody)

  // Honest Session KPI Strip (strictly derived from latest 20 retained browser session reviews)
  const kpiSection = el('section', undefined, 'panel open-kpi-panel')
  const kpiHead = el('div', undefined, 'open-kpi-head')
  kpiHead.append(
    el('h2', 'Session summary'),
    el('span', 'Latest 20 session reviews', 'badge status-neutral'),
  )
  const kpiGrid = el('div', undefined, 'open-kpi-grid')
  const kpiNote = el(
    'p',
    'Veriforge open access is stateless — counters above reflect up to the latest 20 reviews retained in this browser session. Historical org-wide analytics and trend charts are not available on the current backend.',
    'open-kpi-note',
  )
  kpiSection.append(kpiHead, kpiGrid, kpiNote)

  // Session Triage Queue (real session reviews only, zero fake data)
  const triageSection = el('section', undefined, 'panel open-triage-panel')
  const triageHeader = el('div', undefined, 'open-triage-head')
  const triageTitleWrap = el('div')
  triageTitleWrap.append(
    el('h2', 'Session triage queue'),
    el('p', 'Reviews submitted in this browser session. Select any job to reload its live status and findings from /v1/open/reviews.', 'muted'),
  )
  const clearBtn = el('button', 'Clear session history', 'secondary-button') as HTMLButtonElement
  clearBtn.type = 'button'
  clearBtn.hidden = true
  triageHeader.append(triageTitleWrap, clearBtn)

  const triageControls = el('div', undefined, 'open-triage-controls')
  triageControls.hidden = true
  const triageSearch = el('input', undefined, 'open-triage-search') as HTMLInputElement
  triageSearch.type = 'search'
  triageSearch.placeholder = 'Filter by repository or job ID…'
  triageSearch.setAttribute('aria-label', 'Filter session reviews')
  const triageFilters = el('div', undefined, 'open-triage-filters')
  triageFilters.setAttribute('role', 'group')
  triageFilters.setAttribute('aria-label', 'Filter by review mode')
  let activeModeFilter: 'all' | OpenReviewMode = 'all'
  const filterButtons: HTMLButtonElement[] = []
  for (const [value, label] of [
    ['all', 'All'],
    ['review', 'Review'],
    ['security', 'Security'],
    ['qa', 'QA'],
  ] as const) {
    const btn = el('button', label, 'open-filter-pill') as HTMLButtonElement
    btn.type = 'button'
    btn.dataset.mode = value
    btn.setAttribute('aria-pressed', String(value === 'all'))
    btn.addEventListener('click', () => {
      activeModeFilter = value
      for (const peer of filterButtons) {
        peer.setAttribute('aria-pressed', String(peer.dataset.mode === value))
      }
      renderTriageQueue()
    })
    filterButtons.push(btn)
    triageFilters.append(btn)
  }
  triageSearch.addEventListener('input', () => renderTriageQueue(), { signal: mountController.signal })
  triageControls.append(triageSearch, triageFilters)

  const triageBody = el('div', undefined, 'open-triage-body')
  triageSection.append(triageHeader, triageControls, triageBody)

  container.append(header, onboardingSection, formCard, output, kpiSection, triageSection)
  root.replaceChildren(container)

  let running = false
  let activeRunController: AbortController | undefined
  let sessionEntries: SessionReviewEntry[] = loadSessionReviews()
  let historyClearEpoch = 0

  function stopActiveRun(): void {
    activeRunController?.abort()
  }

  function renderOnboardingChecklist(): void {
    const activeEl = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const previousFocusKey =
      activeEl && onboardingBody.contains(activeEl) ? activeEl.dataset.checklistFocus : undefined

    const state = effectiveOnboardingState(loadOnboardingState(), sessionEntries)
    const { done, total } = onboardingCompletionCount(state)
    onboardingBody.replaceChildren()

    const restoreFocus = (): void => {
      if (!previousFocusKey) return
      const target = onboardingBody.querySelector<HTMLElement>(
        `[data-checklist-focus="${CSS.escape(previousFocusKey)}"]`,
      )
      target?.focus()
    }

    if (state.dismissed) {
      const collapsed = el('div', undefined, 'open-onboarding-collapsed')
      collapsed.append(
        el('span', `Quick Start checklist (${done}/${total} verified)`, 'open-onboarding-collapsed-label'),
      )
      const showBtn = el('button', 'Show checklist', 'secondary-button open-onboarding-toggle') as HTMLButtonElement
      showBtn.type = 'button'
      showBtn.dataset.checklistFocus = 'toggle'
      showBtn.addEventListener('click', () => {
        setOnboardingDismissed(false)
      })
      collapsed.append(showBtn)
      onboardingBody.append(collapsed)
      restoreFocus()
      return
    }

    const head = el('div', undefined, 'open-onboarding-head')
    const headLeft = el('div')
    headLeft.append(
      el('p', 'QUICK START · VERIFIABLE SETUP', 'open-onboarding-kicker'),
      el('h2', `Getting started (${done} / ${total} verified)`),
    )
    const hideBtn = el('button', 'Hide', 'secondary-button open-onboarding-toggle') as HTMLButtonElement
    hideBtn.type = 'button'
    hideBtn.dataset.checklistFocus = 'toggle'
    hideBtn.addEventListener('click', () => {
      setOnboardingDismissed(true)
    })
    head.append(headLeft, hideBtn)

    const progressTrack = el('div', undefined, 'open-onboarding-progress')
    const progressFill = el('div', undefined, 'open-onboarding-progress-fill')
    progressFill.style.width = `${Math.round((done / total) * 100)}%`
    progressTrack.append(progressFill)

    const list = el('ul', undefined, 'open-onboarding-list')

    const makeStep = (
      completed: boolean,
      title: string,
      detail: string,
      actionEl?: HTMLElement,
    ): HTMLLIElement => {
      const li = el('li', undefined, `open-onboarding-item${completed ? ' is-done' : ''}`)
      const check = el('span', completed ? '✓' : '○', 'open-onboarding-check')
      check.setAttribute('aria-hidden', 'true')
      const srState = el('span', completed ? 'Completed: ' : 'Not completed: ', 'vf-sr-only')
      const copy = el('div', undefined, 'open-onboarding-copy')
      const titleEl = el('strong')
      titleEl.append(srState, document.createTextNode(title))
      copy.append(titleEl, el('p', detail))
      li.append(check, copy)
      if (actionEl) li.append(actionEl)
      return li
    }

    const statusAction = el('a', 'Status', 'secondary-button open-onboarding-action')
    statusAction.href = '/settings'
    statusAction.dataset.checklistFocus = 'status'
    if (options.onNavigate) {
      const nav = options.onNavigate
      statusAction.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        nav('/settings')
      })
    }

    const reviewAction = el('button', 'Focus PR form', 'secondary-button open-onboarding-action') as HTMLButtonElement
    reviewAction.type = 'button'
    reviewAction.dataset.checklistFocus = 'focus-form'
    reviewAction.addEventListener('click', () => {
      input.focus()
    })

    const secAction = el('a', 'Open Secure', 'secondary-button open-onboarding-action')
    secAction.href = '/secure'
    secAction.dataset.checklistFocus = 'open-secure'
    if (options.onNavigate) {
      const nav = options.onNavigate
      secAction.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        nav('/secure')
      })
    }

    const setupActions = el('div', undefined, 'open-onboarding-action-group')
    const copyCliBtn = el('button', 'Copy CLI', 'secondary-button open-onboarding-action') as HTMLButtonElement
    copyCliBtn.type = 'button'
    copyCliBtn.dataset.checklistFocus = 'copy-cli'
    copyCliBtn.addEventListener('click', () => {
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        void navigator.clipboard.writeText(INSTALL_COMMANDS.cliNpx).then(
          () => {
            if (mountController.signal.aborted) return
            markOnboardingMilestone('githubAppOrCliOpened')
            showToast('Copied CLI review command', 'ok')
          },
          () => {
            if (!mountController.signal.aborted) showToast('Clipboard copy failed', 'error')
          },
        )
      } else {
        showToast('Clipboard API unavailable', 'error')
      }
    })
    const ghAppBtn = el('a', 'GitHub App ↗', 'secondary-button open-onboarding-action')
    ghAppBtn.href = GITHUB_APP_INSTALL_URL
    ghAppBtn.target = '_blank'
    ghAppBtn.rel = 'noopener noreferrer'
    ghAppBtn.dataset.checklistFocus = 'github-app'
    ghAppBtn.addEventListener('click', () => {
      markOnboardingMilestone('githubAppOrCliOpened')
    })
    setupActions.append(copyCliBtn, ghAppBtn)

    list.append(
      makeStep(
        state.edgeVerified,
        'Confirm live edge reachability',
        'Verified automatically when GET /healthz returns 200 OK.',
        statusAction,
      ),
      makeStep(
        state.reviewCompleted,
        'Complete a PR or diff review job',
        'Checked automatically once a /v1/open/reviews job reaches status completed.',
        reviewAction,
      ),
      makeStep(
        state.securityOrSandboxRun,
        'Run a security audit or E2B sandbox execution',
        'Checked automatically after an OSV/runtime scan in /secure or a sandbox run in /workspace.',
        secAction,
      ),
      makeStep(
        state.githubAppOrCliOpened,
        'Open GitHub App install or copy the CLI command',
        'Tracks only link click or copy in this browser — GitHub App installation state lives on GitHub.',
        setupActions,
      ),
    )

    onboardingBody.append(head, progressTrack, list)
    restoreFocus()
  }

  function renderSessionKpis(): void {
    const metrics = computeSessionMetrics(sessionEntries)
    kpiGrid.replaceChildren()
    const tiles: ReadonlyArray<{ label: string; value: string; hint: string }> = [
      {
        label: 'Session reviews',
        value: String(metrics.totalReviews),
        hint: `${metrics.completedReviews} completed`,
      },
      {
        label: 'Findings surfaced',
        value: String(metrics.totalFindings),
        hint: 'Across session jobs',
      },
      {
        label: 'High / Critical',
        value: String(metrics.highCriticalFindings),
        hint: 'Prioritized severity',
      },
      {
        label: 'Verified citations',
        value: String(metrics.verifiedCitations),
        hint: 'Line-grounded quotes',
      },
    ]
    for (const tile of tiles) {
      const card = el('div', undefined, 'open-kpi-tile')
      card.append(
        el('span', tile.label, 'open-kpi-label'),
        el('strong', tile.value, 'open-kpi-value'),
        el('span', tile.hint, 'open-kpi-hint'),
      )
      kpiGrid.append(card)
    }
  }

  function recordSessionResult(result: OpenReviewResult, kind: 'pr' | 'diff', runEpoch: number): void {
    if (runEpoch !== historyClearEpoch) return
    const entry = sessionReviewFromOpenResult(result, kind)
    sessionEntries = upsertSessionReview(entry)
    if (getCachedAuthUser()) {
      void syncUserReview(entry, { signal: mountController.signal }).catch(() => {
        // Keep open-review UX non-blocking if background personal-dashboard sync fails.
      })
    }
    if (result.status === 'completed') {
      markOnboardingMilestone('reviewCompleted')
    }
    renderOnboardingChecklist()
    renderSessionKpis()
    renderTriageQueue()
  }

  function mountInitialPendingView(headingText: string, detailCopy: string): void {
    output.hidden = false
    const wrap = el('div', undefined, 'open-pending-stack')
    const top = el('div', undefined, 'open-result-title-row')
    const pill = el('span', undefined, 'badge status-running')
    pill.append(el('span', undefined, 'vf-dot vf-dot-live'), document.createTextNode('working'))
    top.append(el('h2', headingText), pill)
    const actions = el('div', undefined, 'open-pending-actions')
    const stopBtn = el('button', 'Stop waiting', 'secondary-button') as HTMLButtonElement
    stopBtn.type = 'button'
    stopBtn.addEventListener('click', stopActiveRun)
    actions.append(stopBtn)
    wrap.append(top, el('p', detailCopy, 'muted'), createPendingSkeleton(), actions)
    output.replaceChildren(wrap)
  }

  function renderTriageQueue(): void {
    triageBody.replaceChildren()
    clearBtn.hidden = sessionEntries.length === 0
    triageControls.hidden = sessionEntries.length === 0
    if (!sessionEntries.length) {
      const empty = el('div', undefined, 'vf-empty-state')
      empty.append(
        el('h3', 'No reviews in this session yet'),
        el('p', 'Submit a public GitHub pull request above, or verify a local diff in Verify Code. Veriforge does not display placeholder or synthetic reviews.'),
      )
      const actions = el('div', undefined, 'vf-empty-actions')
      const verifyLink = el('a', 'Verify local diff', 'secondary-button open-empty-link')
      verifyLink.href = '/verify'
      const secureLink = el('a', 'Run Security Audit', 'secondary-button open-empty-link')
      secureLink.href = '/secure'
      if (options.onNavigate) {
        const nav = options.onNavigate
        verifyLink.addEventListener('click', (event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
          event.preventDefault()
          nav('/verify')
        })
        secureLink.addEventListener('click', (event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
          event.preventDefault()
          nav('/secure')
        })
      }
      actions.append(verifyLink, secureLink)
      empty.append(actions)
      triageBody.append(empty)
      return
    }

    const query = triageSearch.value.trim().toLowerCase()
    const filtered = sessionEntries.filter((entry) => {
      if (activeModeFilter !== 'all' && entry.mode !== activeModeFilter) return false
      if (!query) return true
      const haystack = `${entry.repository} ${entry.pull_request ?? ''} ${entry.job_id} ${entry.status}`.toLowerCase()
      return haystack.includes(query)
    })

    if (!filtered.length) {
      const noMatch = el('div', undefined, 'vf-empty-state')
      noMatch.append(
        el('h3', 'No matching session reviews'),
        el('p', 'Clear the search box or switch the mode filter to see all reviews submitted in this browser session.'),
      )
      triageBody.append(noMatch)
      return
    }

    const list = el('div', undefined, 'open-triage-list')
    for (const entry of filtered) {
      const row = el('button', undefined, 'open-triage-card') as HTMLButtonElement
      row.type = 'button'
      const top = el('div', undefined, 'open-triage-card-top')
      const titleText = entry.pull_request
        ? `${entry.repository} #${entry.pull_request}`
        : entry.repository
      top.append(
        el('strong', titleText, 'open-triage-repo'),
        badge(entry.status, `status-${entry.status}`),
      )
      const meta = el('div', undefined, 'open-triage-card-meta')
      meta.append(
        el('span', `${entry.mode} · ${entry.findings_count} ${entry.findings_count === 1 ? 'finding' : 'findings'}${entry.high_critical_count ? ` (${entry.high_critical_count} high/critical)` : ''}`),
        el('span', `${entry.job_id} · ${formatTimestamp(entry.recorded_at)}`, 'open-triage-jobid'),
      )
      row.append(top, meta)
      row.addEventListener('click', () => {
        if (running) return
        void inspectExistingJob(entry)
      })
      list.append(row)
    }
    triageBody.append(list)
  }

  async function pollUntilTerminal(
    initial: OpenReviewResult,
    kind: 'pr' | 'diff',
    signal: AbortSignal,
    runEpoch: number,
  ): Promise<OpenReviewResult> {
    let result = initial
    let progressView: ProgressView | undefined
    while (!isTerminalOpenStatus(result.status)) {
      if (!progressView) {
        progressView = mountProgressView(output, result, stopActiveRun)
      } else {
        progressView.update(result)
      }
      await abortableSleep(OPEN_REVIEW_POLL_INTERVAL_MS, signal)
      const polled = await getOpenReview(result.job_id, signal)
      result = mergePolledOpenReview(result, polled)
      recordSessionResult(result, kind, runEpoch)
    }
    return result
  }

  async function inspectExistingJob(entry: SessionReviewEntry): Promise<void> {
    running = true
    submit.disabled = true
    const runEpoch = historyClearEpoch
    const runController = new AbortController()
    activeRunController = runController
    let timedOut = false
    const deadlineTimer = window.setTimeout(() => {
      timedOut = true
      runController.abort()
    }, OPEN_REVIEW_TIMEOUT_MS)
    const onMountAbort = (): void => runController.abort()
    mountController.signal.addEventListener('abort', onMountAbort, { once: true })
    mountInitialPendingView('Loading review', `Fetching live status for ${entry.job_id} from /v1/open/reviews…`)
    try {
      const current = await getOpenReview(entry.job_id, runController.signal)
      const finalResult = await pollUntilTerminal(current, entry.kind, runController.signal, runEpoch)
      recordSessionResult(finalResult, entry.kind, runEpoch)
      renderResult(output, finalResult)
    } catch (error) {
      if (mountController.signal.aborted) return
      if (timedOut) {
        output.replaceChildren(
          el('h2', 'Review timed out'),
          el('p', `Review ${entry.job_id} did not finish within 5 minutes. Select it below to check again.`, 'muted'),
        )
        return
      }
      if (runController.signal.aborted) {
        output.replaceChildren(
          el('h2', 'Stopped waiting'),
          el('p', `Polling stopped for ${entry.job_id}. Select it below anytime to refresh its live status.`, 'muted'),
        )
        return
      }
      output.replaceChildren(
        el('h2', 'Could not load review'),
        el('p', error instanceof Error ? error.message : 'The review service could not be reached.', 'muted'),
      )
    } finally {
      window.clearTimeout(deadlineTimer)
      mountController.signal.removeEventListener('abort', onMountAbort)
      running = false
      submit.disabled = false
      activeRunController = undefined
    }
  }

  clearBtn.addEventListener('click', () => {
    historyClearEpoch += 1
    clearSessionReviews()
    sessionEntries = []
    renderOnboardingChecklist()
    renderSessionKpis()
    renderTriageQueue()
    showToast('Session review history cleared', 'neutral')
  })

  form.addEventListener('submit', (event) => {
    event.preventDefault()
    if (running) return
    output.replaceChildren()
    let canonical: string
    try { canonical = normalizeGitHubPullRequestUrl(input.value) } catch (error) { output.hidden = false; output.replaceChildren(el('h2', 'Check the link'), el('p', error instanceof Error ? error.message : 'Enter a valid pull request URL.', 'muted')); input.focus(); return }

    const mode = normalizeOpenReviewMode(modeSelect.value)
    const runEpoch = historyClearEpoch
    running = true
    submit.disabled = true
    input.value = canonical
    const runController = new AbortController()
    activeRunController = runController
    let timedOut = false
    const deadlineTimer = window.setTimeout(() => {
      timedOut = true
      runController.abort()
    }, OPEN_REVIEW_TIMEOUT_MS)
    const onMountAbort = (): void => runController.abort()
    mountController.signal.addEventListener('abort', onMountAbort, { once: true })

    mountInitialPendingView('Submitting review', `Queueing ${mode} analysis for ${canonical}…`)
    void (async () => {
      try {
        const submitted = await postOpenReview(canonical, mode, runController.signal)
        recordSessionResult(submitted, 'pr', runEpoch)
        const finalResult = await pollUntilTerminal(submitted, 'pr', runController.signal, runEpoch)
        recordSessionResult(finalResult, 'pr', runEpoch)
        renderResult(output, finalResult)
      } catch (error) {
        if (mountController.signal.aborted) return
        if (timedOut) {
          output.replaceChildren(
            el('h2', 'Review timed out'),
            el('p', 'The review did not finish within 5 minutes. If it was queued, select it from your session queue below to check again.', 'muted'),
          )
          return
        }
        if (runController.signal.aborted) {
          output.replaceChildren(
            el('h2', 'Stopped waiting'),
            el('p', 'Stopped waiting in this tab. Any queued review remains in your session queue below.', 'muted'),
          )
          return
        }
        output.replaceChildren(el('h2', 'Review could not start'), el('p', error instanceof Error ? error.message : 'The review service could not be reached.', 'muted'))
      } finally {
        window.clearTimeout(deadlineTimer)
        mountController.signal.removeEventListener('abort', onMountAbort)
        running = false
        submit.disabled = false
        activeRunController = undefined
      }
    })()
  })

  const unsubscribeOnboarding = subscribeOnboardingChanges(() => {
    if (!mountController.signal.aborted) {
      renderOnboardingChecklist()
    }
  })

  renderOnboardingChecklist()
  renderSessionKpis()
  renderTriageQueue()

  if (typeof fetch === 'function') {
    void probeServiceHealth(fetch, mountController.signal)
      .then((state) => {
        if (mountController.signal.aborted) return
        if (state.kind === 'ok') {
          markOnboardingMilestone('edgeVerified')
        }
      })
      .catch(() => {
        // Ignore transient probe failures.
      })
  }

  return () => {
    unsubscribeOnboarding()
    mountController.abort()
  }
}

function installOpenReviewStyle(): void {
  // Open review styles are loaded statically via src/styles/open-review.css in src/main.ts.
}
