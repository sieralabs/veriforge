const severityOrder = ['critical', 'high', 'medium', 'low', 'info'] as const
const terminalStatuses = new Set(['completed', 'failed', 'cancelled'])
const pullPathPattern = /^\/([^/]+)\/([^/]+)\/pull\/([1-9][0-9]*)\/?$/

export type OpenReviewStatus = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled'
export type OpenReviewFinding = Readonly<{ severity: typeof severityOrder[number]; file?: string; line?: number; title: string; evidence?: string; validated?: boolean; citation_verified?: boolean }>
export type OpenReviewCoverage = Readonly<{ chunks_total: number; chunks_reviewed: number; chunks_failed: number; files_total: number; files_reviewed: number; complete: boolean; failed_chunks: readonly number[]; citations_verified?: number; citations_dropped?: number }>
export type OpenReviewResult = Readonly<{ job_id: string; status: OpenReviewStatus; findings: readonly OpenReviewFinding[]; model_status?: string; model?: string; repository: string; pull_request?: number; pull_request_url?: string; commit_sha: string; mode: string; files_reviewed: number; truncated: boolean; warnings?: readonly string[]; rate_limit: Readonly<{ limit: number; remaining: number; reset_at: string }>; coverage?: OpenReviewCoverage }>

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
function sleep(ms: number): Promise<void> { return new Promise((resolve) => window.setTimeout(resolve, ms)) }
function shortSha(value: string): string { return value.length > 12 ? `${value.slice(0, 7)}…${value.slice(-4)}` : value }
async function readJson(response: Response): Promise<unknown> { try { return await response.json() } catch { return undefined } }
async function postOpenReview(pullRequestUrl: string): Promise<OpenReviewResult> {
  const response = await fetch('/v1/open/reviews', { method: 'POST', headers: { 'Content-Type': 'application/json', Accept: 'application/json' }, body: JSON.stringify({ pull_request_url: pullRequestUrl, wait: true, wait_seconds: 120 }) })
  const payload = await readJson(response)
  if (!response.ok) throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  return payload as OpenReviewResult
}
async function getOpenReview(jobId: string): Promise<OpenReviewResult> {
  const response = await fetch(`/v1/open/reviews/${encodeURIComponent(jobId)}`, { headers: { Accept: 'application/json' } })
  const payload = await readJson(response)
  if (!response.ok) throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  return payload as OpenReviewResult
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
  findingBadges(finding).forEach((text) => top.append(badge(text, text === 'citation verified' ? 'citation-verified' : `severity-${text}`)))
  article.append(top)
  article.append(el('p', `${finding.file ?? 'Location redacted'}${finding.line ? `:${finding.line}` : ''}`, 'code-location'))
  if (finding.evidence) article.append(el('p', finding.evidence, 'evidence'))
  return article
}
function renderResult(panel: HTMLElement, result: OpenReviewResult): void {
  panel.replaceChildren()
  const summary = el('div', undefined, 'open-result-summary')
  const title = el('h2', result.status === 'completed' ? 'Findings' : `Review ${result.status}`)
  const meta = el('p', `${result.repository}${result.pull_request ? ` · PR #${result.pull_request}` : ''} · ${shortSha(result.commit_sha)} · ${result.files_reviewed} files${result.truncated ? ' · truncated input' : ''} · model ${modelSummary(result.model_status, result.model)}`, 'muted')
  summary.append(title, meta)
  if (result.coverage) summary.append(el('p', openReviewCoverageSummary(result.coverage), 'open-coverage'))
  if (result.pull_request_url) { const link = el('a', 'Open the pull request', 'open-pr-link'); link.href = result.pull_request_url; link.target = '_blank'; link.rel = 'noopener noreferrer'; summary.append(link) }
  panel.append(summary)
  if (result.warnings?.length) { const warnings = el('div', undefined, 'open-warnings'); result.warnings.forEach((warning) => warnings.append(el('p', warning))); panel.append(warnings) }
  if (result.status !== 'completed') { panel.append(el('p', result.status === 'failed' ? 'The review failed before findings were returned.' : 'The review did not finish.', 'muted')); return }
  if (!result.findings.length) { panel.append(el('p', emptyFindingsMessage(result.model_status), 'open-no-findings')); return }
  const list = el('div', undefined, 'finding-list')
  ;[...result.findings].sort((a, b) => severityOrder.indexOf(a.severity) - severityOrder.indexOf(b.severity)).forEach((finding) => list.append(findingCard(finding)))
  panel.append(list)
}
function renderProgress(panel: HTMLElement, result: OpenReviewResult): void {
  panel.replaceChildren()
  panel.append(el('h2', 'Review in progress'), el('p', `${result.repository} · ${result.status}. This can take several minutes; keep this page open.`, 'muted'), el('p', `Job ${result.job_id}`, 'code-location'))
}
export function mountOpenReviewPage(root: HTMLElement): void {
  installOpenReviewStyle()
  const main = el('main', undefined, 'shell open-review-page')
  const header = el('header', undefined, 'page-header')
  header.append(el('p', 'VERIFORGE / OPEN REVIEW'), el('h1', 'Review a public pull request.'), el('p', 'Paste a GitHub pull request link. No account, signup, API key, or token.'))
  const formCard = el('section', undefined, 'panel open-review-form-card')
  const form = el('form', undefined, 'open-review-form') as HTMLFormElement
  const input = el('input') as HTMLInputElement
  input.type = 'text'; input.inputMode = 'url'; input.name = 'pull_request_url'; input.required = true; input.placeholder = 'https://github.com/owner/repo/pull/123'; input.autocomplete = 'off'; input.spellcheck = false
  const submit = el('button', 'Review pull request', 'primary-button') as HTMLButtonElement
  submit.type = 'submit'
  form.append(input, submit)
  formCard.append(form, el('p', 'Abuse protection is only a per-IP rate limit. Review input is bounded and truncated when it exceeds reviewer limits.', 'muted'))
  const output = el('section', undefined, 'panel open-review-output')
  output.hidden = true
  main.append(header, formCard, output)
  root.replaceChildren(main)
  let running = false
  form.addEventListener('submit', (event) => {
    event.preventDefault()
    if (running) return
    output.replaceChildren()
    let canonical: string
    try { canonical = normalizeGitHubPullRequestUrl(input.value) } catch (error) { output.hidden = false; output.replaceChildren(el('h2', 'Check the link'), el('p', error instanceof Error ? error.message : 'Enter a valid pull request URL.', 'muted')); input.focus(); return }
    running = true; submit.disabled = true; input.value = canonical; output.hidden = false; output.replaceChildren(el('h2', 'Submitting review'), el('p', 'Fetching the public pull request and queueing analysis…', 'muted'))
    void (async () => {
      try {
        let result = await postOpenReview(canonical)
        while (!isTerminalOpenStatus(result.status)) { renderProgress(output, result); await sleep(3000); result = mergePolledOpenReview(result, await getOpenReview(result.job_id)) }
        renderResult(output, result)
      } catch (error) { output.replaceChildren(el('h2', 'Review could not start'), el('p', error instanceof Error ? error.message : 'The review service could not be reached.', 'muted')) } finally { running = false; submit.disabled = false }
    })()
  })
}

function installOpenReviewStyle(): void {
const style = document.createElement('style')
style.textContent = '.open-review-page .page-header h1{font-size:clamp(3rem,8vw,6rem)}.open-review-form{display:flex;gap:12px}.open-review-form input{flex:1;min-width:0;background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font:inherit;padding:13px 14px}.open-review-form input:focus{border-color:#79d7c5;outline:2px solid #173c3a}.open-review-form .primary-button{margin:0;white-space:nowrap}.open-review-form .primary-button:disabled{cursor:wait;opacity:.55}.open-review-output:empty{display:none}.open-result-summary h2{font-size:1.7rem;margin:0 0 8px}.open-pr-link{color:#79d7c5;display:inline-block;margin-top:10px}.open-warnings{border:1px solid #5c4d25;border-radius:8px;color:#f6cd74;margin:16px 0;padding:10px 14px}.open-warnings p{margin:4px 0}.open-no-findings{color:#78e2b4}.badge.citation-verified{border-color:#2c5c4d;color:#78e2b4}@media(max-width:650px){.open-review-form{align-items:stretch;flex-direction:column}.open-review-form .primary-button{width:100%}}'
document.head.appendChild(style)
}
