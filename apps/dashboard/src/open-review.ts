import {
  clearSessionReviews,
  loadSessionReviews,
  sessionReviewFromOpenResult,
  upsertSessionReview,
  type SessionReviewEntry,
} from './session-reviews'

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

function mountProgressView(panel: HTMLElement, initial: OpenReviewResult, onStop: () => void): ProgressView {
  panel.replaceChildren()
  const top = el('div', undefined, 'open-result-title-row')
  const statusPill = badge(initial.status, `status-${initial.status}`)
  top.append(el('h2', 'Review in progress'), statusPill)
  const detailText = el('p', '', 'muted')
  const jobText = el('p', '', 'code-location')
  const stopBtn = el('button', 'Stop waiting', 'secondary-button') as HTMLButtonElement
  stopBtn.type = 'button'
  stopBtn.addEventListener('click', onStop)
  panel.append(top, detailText, jobText, stopBtn)

  const update = (result: OpenReviewResult): void => {
    statusPill.textContent = result.status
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
  const triageBody = el('div', undefined, 'open-triage-body')
  triageSection.append(triageHeader, triageBody)

  container.append(header, formCard, output, triageSection)
  root.replaceChildren(container)

  let running = false
  let activeRunController: AbortController | undefined
  let sessionEntries: SessionReviewEntry[] = loadSessionReviews()
  let historyClearEpoch = 0

  function stopActiveRun(): void {
    activeRunController?.abort()
  }

  function recordSessionResult(result: OpenReviewResult, kind: 'pr' | 'diff', runEpoch: number): void {
    if (runEpoch !== historyClearEpoch) return
    sessionEntries = upsertSessionReview(sessionReviewFromOpenResult(result, kind))
    renderTriageQueue()
  }

  function mountInitialPendingView(headingText: string, detailCopy: string): void {
    output.hidden = false
    const stopBtn = el('button', 'Stop waiting', 'secondary-button') as HTMLButtonElement
    stopBtn.type = 'button'
    stopBtn.addEventListener('click', stopActiveRun)
    output.replaceChildren(el('h2', headingText), el('p', detailCopy, 'muted'), stopBtn)
  }

  function renderTriageQueue(): void {
    triageBody.replaceChildren()
    clearBtn.hidden = sessionEntries.length === 0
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

    const list = el('div', undefined, 'open-triage-list')
    for (const entry of sessionEntries) {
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
    renderTriageQueue()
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

  renderTriageQueue()

  return () => {
    mountController.abort()
  }
}

function installOpenReviewStyle(): void {
  if (document.querySelector('style[data-veriforge-open-review]')) return
  const style = document.createElement('style')
  style.dataset.veriforgeOpenReview = ''
  style.textContent = [
    '.open-review-form{display:flex;gap:10px;align-items:stretch}',
    '.open-review-form input{flex:1 1 280px;min-width:0;font:inherit}',
    '.open-mode-select{flex:0 0 auto;font:inherit;cursor:pointer}',
    '.open-review-form .primary-button{margin:0;white-space:nowrap}',
    '.open-form-footnote{margin:10px 0 0}',
    '.open-review-output:empty{display:none}',
    '.open-result-title-row{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:6px}',
    '.open-result-title-row h2{margin:0}',
    '.open-pr-link{display:inline-block;margin-top:8px;font-size:.86rem}',
    '.open-warnings{margin:14px 0}',
    '.open-warnings p{margin:4px 0;font-size:.86rem}',
    '.open-notice-banner{margin-top:12px;padding:10px 14px;border-radius:8px;border:1px solid var(--vf-accent-border,#99f6e4);background:var(--vf-accent-soft,#f0fdfa);color:var(--vf-accent-hover,#0f766e);font-size:.84rem;line-height:1.45}',
    '.open-triage-head{display:flex;align-items:flex-start;justify-content:space-between;gap:12px;flex-wrap:wrap;margin-bottom:14px}',
    '.open-triage-list{display:grid;gap:8px}',
    '.open-triage-card{width:100%;text-align:left;background:var(--vf-surface-muted,#f8fafc);border:1px solid var(--vf-border,#e2e8f0);border-radius:10px;padding:12px 14px;cursor:pointer;display:flex;flex-direction:column;gap:6px;transition:border-color 120ms ease,background-color 120ms ease}',
    '.open-triage-card:hover{border-color:var(--vf-accent,#0d9488);background:var(--vf-surface,#ffffff)}',
    '.open-triage-card:focus-visible{outline:2px solid var(--vf-accent,#0d9488);outline-offset:2px}',
    '.open-triage-card-top{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap}',
    '.open-triage-repo{font-size:.9rem;color:var(--vf-text,#0f172a)}',
    '.open-triage-card-meta{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;font-size:.78rem;color:var(--vf-text-muted,#64748b)}',
    '.open-triage-jobid{font-family:var(--vf-font-mono,ui-monospace,monospace);font-size:.75rem}',
    '.open-empty-link{text-decoration:none;display:inline-flex;align-items:center}',
    '@media(max-width:700px){.open-review-form{flex-direction:column}.open-review-form .primary-button,.open-mode-select{width:100%}}',
  ].join('')
  document.head.appendChild(style)
}
