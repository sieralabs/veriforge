export type MissedClassification = 'matched' | 'veriforge_only' | 'coderabbit_only'
export type MissedStatus = 'candidate' | 'confirmed' | 'false_positive'

export type MissedItem = Readonly<{
  id: string
  classification: MissedClassification
  status?: MissedStatus
  repository: string
  pull_request?: number
  file: string
  line?: number
  severity: string
  title: string
  summary?: string
  same_head: boolean
  similarity: number
  exported_entry_id?: string
  export_eligible?: boolean
  export_reason?: string
  production_entry_id?: string
  production_reason?: string
  adjudicated_by?: string
  adjudicated_at?: string
  adjudicated_seq?: number
}>

export type MissedComparison = Readonly<{
  job_id: string
  repository: string
  pull_request?: number
  pull_request_url?: string
  commit_sha: string
  // Hash of the recording evidence this comparison was derived from.
  // Actions present it so the service can reject a decision made
  // against a stale snapshot.
  recording_revision?: string
  generated_at: string
  model_status?: string
  comparator_status?: string
  complete?: boolean
  counts: Readonly<{ matched: number; veriforge_only: number; coderabbit_only: number }>
  items: readonly MissedItem[]
}>

export type MissedAuth = Readonly<{ token: string; tenant: string }>

const classifications: ReadonlySet<string> = new Set(['matched', 'veriforge_only', 'coderabbit_only'])
const statuses: ReadonlySet<string> = new Set(['candidate', 'confirmed', 'false_positive'])

function recordOf(value: unknown): Record<string, unknown> {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) throw new Error('The missed-finding service returned an invalid object.')
  return value as Record<string, unknown>
}
function stringOf(value: unknown, field: string): string {
  if (typeof value !== 'string' || !value.trim()) throw new Error(`The missed-finding service returned an invalid ${field}.`)
  return value
}
function optionalStringOf(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value : undefined
}
function fileOf(value: unknown): string {
  // A finding may carry no file location; an empty file must not reject
  // the whole comparison.
  if (typeof value !== 'string') throw new Error('The missed-finding service returned an invalid file.')
  return value
}
export function missedPullRequestNumber(value: string): number | undefined {
  const trimmed = value.trim()
  if (!/^[0-9]+$/.test(trimmed)) return undefined
  const parsed = Number(trimmed)
  return Number.isSafeInteger(parsed) && parsed >= 1 ? parsed : undefined
}
function countOf(value: unknown, field: string): number {
  if (typeof value !== 'number' || !Number.isInteger(value) || value < 0) throw new Error(`The missed-finding service returned an invalid ${field}.`)
  return value
}

export function normalizeMissedItem(entry: unknown): MissedItem {
  const item = recordOf(entry)
  const classification = stringOf(item.classification, 'classification')
  if (!classifications.has(classification)) throw new Error('The missed-finding service returned an unknown classification.')
  const status = optionalStringOf(item.status)
  if (status !== undefined && !statuses.has(status)) throw new Error('The missed-finding service returned an unknown adjudication status.')
  if (item.same_head !== undefined && typeof item.same_head !== 'boolean') throw new Error('The missed-finding service returned an invalid same_head flag.')
  if (item.line !== undefined && (typeof item.line !== 'number' || !Number.isInteger(item.line) || item.line < 1)) throw new Error('The missed-finding service returned an invalid line.')
  return {
    id: stringOf(item.id, 'item id'),
    classification: classification as MissedClassification,
    status: status as MissedStatus | undefined,
    repository: stringOf(item.repository, 'repository'),
    pull_request: typeof item.pull_request === 'number' ? item.pull_request : undefined,
    file: fileOf(item.file),
    line: item.line as number | undefined,
    severity: stringOf(item.severity, 'severity'),
    title: typeof item.title === 'string' ? item.title : '',
    summary: optionalStringOf(item.summary),
    same_head: item.same_head === true,
    similarity: typeof item.similarity === 'number' ? item.similarity : 0,
    exported_entry_id: optionalStringOf(item.exported_entry_id),
    export_eligible: typeof item.export_eligible === 'boolean' ? item.export_eligible : undefined,
    export_reason: optionalStringOf(item.export_reason),
    production_entry_id: optionalStringOf(item.production_entry_id),
    production_reason: optionalStringOf(item.production_reason),
    adjudicated_by: optionalStringOf(item.adjudicated_by),
    adjudicated_at: optionalStringOf(item.adjudicated_at),
    adjudicated_seq: typeof item.adjudicated_seq === 'number' && item.adjudicated_seq >= 0 ? item.adjudicated_seq : undefined,
  }
}

export function normalizeMissedComparison(value: unknown): MissedComparison {
  const raw = recordOf(value)
  const counts = recordOf(raw.counts)
  const rawItems = raw.items
  if (!Array.isArray(rawItems)) throw new Error('The missed-finding service returned an invalid item list.')
  const items = rawItems.map(normalizeMissedItem)
  return {
    job_id: stringOf(raw.job_id, 'job id'),
    repository: stringOf(raw.repository, 'repository'),
    pull_request: typeof raw.pull_request === 'number' ? raw.pull_request : undefined,
    pull_request_url: optionalStringOf(raw.pull_request_url),
    commit_sha: stringOf(raw.commit_sha, 'commit SHA'),
    recording_revision: optionalStringOf(raw.recording_revision),
    generated_at: stringOf(raw.generated_at, 'generated timestamp'),
    model_status: optionalStringOf(raw.model_status),
    comparator_status: optionalStringOf(raw.comparator_status),
    complete: typeof raw.complete === 'boolean' ? raw.complete : undefined,
    counts: {
      matched: countOf(counts.matched, 'matched count'),
      veriforge_only: countOf(counts.veriforge_only, 'veriforge-only count'),
      coderabbit_only: countOf(counts.coderabbit_only, 'coderabbit-only count'),
    },
    items,
  }
}

export function missedComparisonQuery(input: Readonly<{ jobId?: string; repository?: string; pullRequest?: number }>): string {
  const params = new URLSearchParams()
  if (input.jobId?.trim()) params.set('job_id', input.jobId.trim())
  else {
    if (input.repository?.trim()) params.set('repository', input.repository.trim())
    if (input.pullRequest !== undefined) params.set('pull_request', String(input.pullRequest))
  }
  return params.toString()
}

export function missedActionPath(itemId: string, action: 'adjudicate' | 'export'): string {
  return `/v1/missed-findings/${encodeURIComponent(itemId)}/${action}`
}

function missedHeaders(auth: MissedAuth, jsonBody = false): HeadersInit {
  const headers: Record<string, string> = {
    Accept: 'application/json',
    Authorization: `Bearer ${auth.token}`,
    'X-Veriforge-Tenant': auth.tenant,
  }
  if (jsonBody) headers['Content-Type'] = 'application/json'
  return headers
}

async function readPayload(response: Response): Promise<unknown> {
  try { return await response.json() } catch { return undefined }
}

function serviceError(status: number, payload: unknown): Error {
  const raw = payload !== null && typeof payload === 'object' && !Array.isArray(payload) ? payload as Record<string, unknown> : undefined
  const error = raw?.error !== null && typeof raw?.error === 'object' && !Array.isArray(raw?.error) ? raw.error as Record<string, unknown> : undefined
  if (typeof error?.message === 'string' && error.message.trim()) return new Error(error.message)
  if (status === 401 || status === 403) return new Error('Sign-in is required, or this identity cannot access missed findings for that repository.')
  if (status === 404) return new Error('No recording was found for that pull request.')
  if (status >= 500) return new Error('The missed-finding service returned an error.')
  return new Error('The missed-finding request was rejected.')
}

export async function loadMissedComparison(fetchImpl: typeof fetch, query: string, auth: MissedAuth): Promise<MissedComparison> {
  let response: Response
  try { response = await fetchImpl(`/v1/missed-findings?${query}`, { headers: missedHeaders(auth) }) } catch { throw new Error('The missed-finding service could not be reached.') }
  const payload = await readPayload(response)
  if (!response.ok) throw serviceError(response.status, payload)
  return normalizeMissedComparison(payload)
}

export async function postMissedAdjudication(fetchImpl: typeof fetch, itemId: string, jobId: string, status: MissedStatus, auth: MissedAuth, recordingRevision: string): Promise<MissedItem> {
  let response: Response
  try { response = await fetchImpl(missedActionPath(itemId, 'adjudicate'), { method: 'POST', headers: missedHeaders(auth, true), body: JSON.stringify({ job_id: jobId, status, recording_revision: recordingRevision }) }) } catch { throw new Error('The missed-finding service could not be reached.') }
  const payload = await readPayload(response)
  if (!response.ok) throw serviceError(response.status, payload)
  return normalizeMissedItem(payload)
}

export async function postMissedExport(fetchImpl: typeof fetch, itemId: string, jobId: string, auth: MissedAuth, recordingRevision: string): Promise<Readonly<{ entry_id: string; status: string }>> {
  let response: Response
  try { response = await fetchImpl(missedActionPath(itemId, 'export'), { method: 'POST', headers: missedHeaders(auth, true), body: JSON.stringify({ job_id: jobId, recording_revision: recordingRevision }) }) } catch { throw new Error('The missed-finding service could not be reached.') }
  const payload = await readPayload(response)
  if (!response.ok) throw serviceError(response.status, payload)
  const raw = recordOf(payload)
  return { entry_id: stringOf(raw.entry_id, 'entry id'), status: optionalStringOf(raw.status) ?? 'exported' }
}

// An action acknowledgment applies only while the displayed comparison
// still carries the recording revision the action was taken against. A
// refresh that changed the evidence (same job, new revision) must not
// inherit a decision made for the previous snapshot.
export function missedAckApplies(actionRecordingRevision: string, displayedRecordingRevision: string | undefined): boolean {
  return actionRecordingRevision === (displayedRecordingRevision ?? '')
}

// Action errors are bound to the recording revision they failed against:
// when an accepted refresh changes the evidence, the old snapshot's
// errors must not render under the new one. Same-evidence refreshes keep
// their errors.
export function pruneMissedActionErrors(errors: Map<string, string>, jobId: string, previousRevision: string | undefined, nextRevision: string | undefined): void {
  if (previousRevision === nextRevision) return
  const prefix = `${jobId}|`
  for (const key of [...errors.keys()]) {
    if (key.startsWith(prefix)) errors.delete(key)
  }
}

// An export acknowledgment only adds its export marker to the latest
// displayed item. Overlaying the render-time snapshot would undo a
// decision a newer comparison already showed.
export function mergeMissedExportAck(base: MissedItem, entryId: string): MissedItem {
  return { ...base, exported_entry_id: entryId }
}

// An adjudication acknowledgment must not replace a decision the server
// stamped newer than the response snapshot. The newer decision wins;
// the response can still contribute an export marker neither side had.
// Compares server RFC 3339 timestamps without losing fractional-second
// precision (Date.parse truncates to milliseconds, which would make two
// decisions committed within one millisecond look simultaneous). Server
// timestamps are UTC, so the seconds prefix compares directly and the
// fractional part is zero-padded to nanoseconds.
export function compareMissedTimestamps(a: string, b: string): number {
  const parse = (value: string): readonly [string, string] => {
    const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?/.exec(value)
    if (!match) return [value, '']
    return [match[1] ?? value, (match[2] ?? '').padEnd(9, '0').slice(0, 9)]
  }
  const [aSecond, aFrac] = parse(a)
  const [bSecond, bFrac] = parse(b)
  if (aSecond !== bSecond) return aSecond < bSecond ? -1 : 1
  if (aFrac === bFrac) return 0
  return aFrac < bFrac ? -1 : 1
}

export function mergeMissedAdjudicationAck(base: MissedItem, result: MissedItem): MissedItem {
  // Store-assigned decision versions order acknowledgments by commit
  // order, immune to server clock skew. Timestamps are only a fallback
  // for responses predating versions.
  if (base.adjudicated_seq !== undefined || result.adjudicated_seq !== undefined) {
    // A legacy decision without a version counts as version zero, so a
    // versioned response always outranks it (and vice versa). A stale
    // response keeps the displayed export marker; the response marker
    // only fills in when none is displayed.
    const baseSeq = base.adjudicated_seq ?? 0
    const resultSeq = result.adjudicated_seq ?? 0
    if (baseSeq >= resultSeq) {
      return { ...base, exported_entry_id: base.exported_entry_id ?? result.exported_entry_id }
    }
    return { ...result, exported_entry_id: result.exported_entry_id ?? base.exported_entry_id }
  }
  const baseAt = base.adjudicated_at ?? ''
  const resultAt = result.adjudicated_at ?? ''
  if (baseAt !== '' && (resultAt === '' || compareMissedTimestamps(baseAt, resultAt) >= 0)) {
    return { ...base, exported_entry_id: base.exported_entry_id ?? result.exported_entry_id }
  }
  return { ...result, exported_entry_id: result.exported_entry_id ?? base.exported_entry_id }
}

export const demoMissedComparison: MissedComparison = {
  job_id: 'open-000000000000000000000000',
  repository: 'sieralabs/veriforge',
  pull_request: 58,
  commit_sha: '0000000000000000000000000000000000000000',
  recording_revision: 'demo-recording-revision',
  generated_at: '2026-01-01T00:00:00Z',
  counts: { matched: 1, veriforge_only: 1, coderabbit_only: 1 },
  items: [
    { id: 'matched-coderabbit-1', classification: 'matched', repository: 'sieralabs/veriforge', pull_request: 58, file: 'services/platform-go/main.go', line: 120, severity: 'high', title: 'Unchecked error return value', summary: 'The error return value is unchecked here', same_head: true, similarity: 0.9 },
    { id: 'veriforge-2', classification: 'veriforge_only', repository: 'sieralabs/veriforge', pull_request: 58, file: 'docs/configuration.md', line: 11, severity: 'medium', title: 'Invalid freshness value silently disables the check', same_head: false, similarity: 0 },
    { id: 'coderabbit-3', classification: 'coderabbit_only', status: 'candidate', repository: 'sieralabs/veriforge', pull_request: 58, file: 'docs/api.md', line: 77, severity: 'unknown', title: 'Polling examples omit the failure exit code', summary: 'Polling examples omit the failure exit code', same_head: true, similarity: 0 },
  ],
}

export function missedClassificationLabel(classification: MissedClassification): string {
  if (classification === 'matched') return 'Matched'
  if (classification === 'veriforge_only') return 'Veriforge only'
  return 'CodeRabbit only'
}

export function missedStatusLabel(status: MissedStatus | undefined): string {
  if (status === 'confirmed') return 'Confirmed'
  if (status === 'false_positive') return 'False positive'
  return 'Candidate'
}

function el<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string, className?: string): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  node.textContent = text ?? ''
  if (className) node.className = className
  return node
}

function badge(text: string, className: string): HTMLSpanElement { return el('span', text, `badge ${className}`) }

function shortSha(value: string): string { return value.length > 7 ? value.slice(0, 7) : value }

type MissedPageState = {
  comparison?: MissedComparison
  // Bumped whenever a fresh comparison replaces the current one
  // wholesale (load or refresh). An action captures it on click so a
  // delayed response cannot overwrite a newer accepted comparison.
  revision: number
  // Action results acknowledged by the service while a newer
  // comparison was already accepted. They overlay the stale item
  // until an accepted refresh (which starts after the action
  // committed) reconciles them.
  acknowledged: Map<string, MissedItem>
  live: boolean
  auth: MissedAuth
  busy: boolean
  pendingActions: Set<string>
  actionErrors: Map<string, string>
  focusRestore?: Readonly<{ itemId: string; label: string }>
  refreshWarning?: string
  message?: string
  query?: string
}

function renderMissedItem(item: MissedItem, state: MissedPageState, rerender: () => Promise<void>, getGeneration: () => number, redraw: () => void, paint: () => void): HTMLElement {
  const actionJobId = state.comparison?.job_id ?? ''
  const actionRecordingRevision = state.comparison?.recording_revision ?? ''
  const actionAuth = state.auth
  const renderGeneration = getGeneration()
  const article = el('article', undefined, 'finding')
  article.dataset.itemId = item.id
  const top = el('div', undefined, 'finding-header')
  top.append(el('h3', item.title || item.summary || item.id), badge(missedClassificationLabel(item.classification), `status-${item.classification === 'matched' ? 'completed' : 'queued'}`))
  const tags = el('div', undefined, 'finding-tags')
  tags.append(badge(item.severity, `severity-${item.severity}`))
  if (item.classification === 'coderabbit_only') tags.append(badge(missedStatusLabel(item.status), 'unvalidated'))
  if (item.production_entry_id) tags.append(badge('In bug bank', 'validated'))
  if (item.exported_entry_id) tags.append(badge('Exported', 'validated'))
  top.append(tags)
  article.append(top)
  const location = item.file ? `${item.file}${item.line ? `:${item.line}` : ''}` : 'Location not reported'
  article.append(el('p', `${location} · ${item.repository}${item.pull_request ? ` · PR #${item.pull_request}` : ''}${item.same_head ? ' · reviewed head' : ''}`, 'code-location'))
  if (item.summary && item.summary !== item.title) article.append(el('p', item.summary, 'evidence'))
  if (item.classification === 'coderabbit_only') {
    const actions = el('div', undefined, 'missed-actions-bar')
    const actionKey = item.pull_request ? `${item.repository}#${item.pull_request}:${item.id}` : `${actionJobId}:${item.id}`
    const errorKey = `${actionJobId}|${actionRecordingRevision}|${actionKey}`
    const applyAdjudication = (result: unknown, base: MissedItem): MissedItem => mergeMissedAdjudicationAck(base, result as MissedItem)
    const applyExport = (result: unknown, base: MissedItem): MissedItem => {
      const exported = result as Readonly<{ entry_id: string }>
      return mergeMissedExportAck(base, exported.entry_id)
    }
    const makeButton = (label: string, run: () => Promise<unknown>, disabled: boolean, apply?: (result: unknown, base: MissedItem) => MissedItem): HTMLButtonElement => {
      const btn = el('button', label, 'secondary-button') as HTMLButtonElement
      btn.type = 'button'
      btn.disabled = disabled || state.busy || !state.live || state.pendingActions.has(actionKey)
      btn.addEventListener('click', () => {
        if (state.pendingActions.has(actionKey)) return
        if (document.activeElement === btn) {
          state.focusRestore = { itemId: item.id, label }
        }
        const startRevision = state.revision
        state.actionErrors.delete(errorKey)
        state.pendingActions.add(actionKey)
        actions.querySelectorAll('button').forEach((button) => { button.disabled = true })
        void run()
          .then((result) => {
            if (renderGeneration !== getGeneration()) return
            // A PR refresh can switch to a newer recording job without a
            // generation change; never apply an older job's result there.
            if (!state.comparison || state.comparison.job_id !== actionJobId) return
            // A refresh may have accepted a newer comparison while this
            // action was in flight. Replacing the item from that newer
            // read is unsafe, but the service already acknowledged this
            // action: overlay the acknowledged item until the settle
            // path's fresh read reconciles it, so a failed refresh
            // cannot resurrect the pre-action status.
            // A refresh that changed the recording evidence makes this
            // acknowledgment stale: do not apply it to the new snapshot.
            // The settle refresh below still reconciles with the server.
            if (missedAckApplies(actionRecordingRevision, state.comparison.recording_revision)) {
              // Merge into the latest displayed item (an accepted newer
              // comparison or an earlier acknowledgment), never into the
              // snapshot captured at render time.
              const latest = state.acknowledged.get(item.id) ?? state.comparison.items.find((entry) => entry.id === item.id) ?? item
              const updated = apply?.(result, latest)
              if (updated) {
                if (state.acknowledged.has(updated.id)) {
                  // An overlay from an earlier action wins rendering over
                  // the comparison item, so replace the overlay itself.
                  state.acknowledged.set(updated.id, updated)
                } else if (state.revision === startRevision) {
                  state.comparison = { ...state.comparison, items: state.comparison.items.map((entry) => (entry.id === updated.id ? updated : entry)) }
                } else {
                  state.acknowledged.set(updated.id, updated)
                }
              }
              state.actionErrors.delete(errorKey)
              if (state.actionErrors.size === 0) state.message = undefined
            }
            paint()
          })
          .catch((error: unknown) => {
            if (renderGeneration === getGeneration() && state.comparison && state.comparison.job_id === actionJobId && missedAckApplies(actionRecordingRevision, state.comparison.recording_revision)) {
              state.actionErrors.set(errorKey, error instanceof Error ? error.message : 'The action could not be completed.')
              paint()
            }
          })
          .finally(() => {
            // Only the load that started this action may clear its
            // key: a settled older request must not unlock a newer
            // action reusing the same key.
            if (renderGeneration === getGeneration()) {
              state.pendingActions.delete(actionKey)
            }
            if (renderGeneration === getGeneration()) {
              paint()
              void rerender()
            } else {
              paint()
              redraw()
            }
          })
      })
      return btn
    }
    actions.append(
      makeButton('Confirm', () => postMissedAdjudication(fetch, item.id, actionJobId, 'confirmed', actionAuth, actionRecordingRevision), item.status === 'confirmed', applyAdjudication),
      makeButton('False positive', () => postMissedAdjudication(fetch, item.id, actionJobId, 'false_positive', actionAuth, actionRecordingRevision), item.status === 'false_positive', applyAdjudication),
      makeButton('Export to bug bank', () => postMissedExport(fetch, item.id, actionJobId, actionAuth, actionRecordingRevision), item.status !== 'confirmed' || (!item.same_head && !item.exported_entry_id) || (item.export_eligible === false && !item.exported_entry_id), applyExport),
    )
    if (item.export_eligible === false && !item.exported_entry_id && item.export_reason) {
      actions.append(el('span', `Export unavailable: ${item.export_reason}`, 'missed-action-note'))
    }
    if (item.production_entry_id) {
      actions.append(el('span', `Promoted to production bug bank (${item.production_entry_id}).`, 'missed-action-note'))
    } else if (item.production_reason) {
      actions.append(el('span', `Bug bank promotion skipped: ${item.production_reason}`, 'missed-action-note'))
    }
    article.append(actions)
    if (!state.live) article.append(el('p', 'Demo data: sign in with an owner or operator token to adjudicate.', 'muted'))
  }
  return article
}

function renderComparison(rootEl: HTMLElement, state: MissedPageState, rerender: () => Promise<void>, getGeneration: () => number, redraw: () => void, paint: () => void): void {
  const comparison = state.comparison
  if (!comparison) {
    const emptyPanel = el('section', undefined, 'panel')
    const box = el('div', undefined, 'vf-empty-state')
    box.append(
      el('h3', state.message ? 'Comparison not loaded' : 'Sign in with a bearer token to inspect missed findings'),
      el(
        'p',
        state.message ??
          'Enter a job ID (or repository and pull request number), tenant (default "open"), and an access token above. Reviewer tokens can read comparisons for authorized repositories; owner or operator tokens are required to adjudicate or export. Eligible confirmed misses may promote into the production bug bank.',
      ),
    )
    emptyPanel.append(box)
    rootEl.replaceChildren(emptyPanel)
    return
  }
  const summary = el('section', undefined, 'panel')
  summary.append(el('h2', `${comparison.repository}${comparison.pull_request ? ` · PR #${comparison.pull_request}` : ''} · ${shortSha(comparison.commit_sha)}`))
  const stats = el('div', undefined, 'stats missed-summary-stats')
  ;[['Matched', comparison.counts.matched], ['Veriforge only', comparison.counts.veriforge_only], ['CodeRabbit only', comparison.counts.coderabbit_only]].forEach(([label, value]) => {
    const stat = el('div', undefined, 'stat')
    stat.append(el('strong', String(value)), el('span', String(label)))
    stats.append(stat)
  })
  summary.append(stats)
  if (comparison.pull_request_url) {
    const link = el('a', 'Open the pull request', 'open-pr-link')
    link.href = comparison.pull_request_url
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    summary.append(link)
  }
  if (comparison.complete === false) {
    const model = comparison.model_status || 'unknown'
    const comparator = comparison.comparator_status || 'unknown'
    const pending = model === 'pending' || model === 'queued' || comparator === 'pending'
    summary.append(el('p', `Partial comparison: the model review status is ${model} and the CodeRabbit fetch status is ${comparator}. The recorded inputs may be incomplete${pending ? ' until both inputs succeed' : ''}.`, 'muted'))
  }
  if (state.message) summary.append(el('p', state.message, 'muted'))
  if (state.refreshWarning) summary.append(el('p', state.refreshWarning, 'muted'))
  state.actionErrors.forEach((message, key) => {
    if (key.startsWith(`${comparison.job_id}|${comparison.recording_revision ?? ''}|`)) summary.append(el('p', message, 'muted'))
  })
  const list = el('section', undefined, 'panel')
  const listHeading = el('h2', 'Findings')
  listHeading.tabIndex = -1
  list.append(listHeading)
  const items = el('div', undefined, 'finding-list')
  if (comparison.items.length) comparison.items.forEach((item) => items.append(renderMissedItem(state.acknowledged.get(item.id) ?? item, state, rerender, getGeneration, redraw, paint)))
  else items.append(el('p', 'No findings were recorded for this comparison.', 'muted'))
  list.append(items)
  const active = rootEl.ownerDocument?.activeElement
  const savedFocus = state.focusRestore
  let focusItemId = savedFocus?.itemId ?? ''
  let focusLabel = savedFocus?.label ?? ''
  state.focusRestore = undefined
  // A keyboard user who tabbed away from the action to any other
  // control keeps their place: the settled render must not pull
  // focus back to the saved button. Only focus that fell back to the
  // document body (a disabled clicked button) uses the saved target
  // and heading fallback; a control inside this output is recaptured
  // by the focused-element logic below.
  if (active !== null && active !== undefined && active !== rootEl.ownerDocument?.body) {
    focusItemId = ''
    focusLabel = ''
  }
  let focusHref = ''
  let focusPRLink = false
  let focusHeading = false
  if (!focusItemId && active !== null && rootEl.contains(active)) {
    if (active instanceof HTMLButtonElement) {
      const article = active.closest('article') as HTMLElement | null
      focusItemId = article?.dataset.itemId ?? ''
      focusLabel = active.textContent ?? ''
    } else if (active instanceof HTMLAnchorElement) {
      if (active.textContent === 'Open the pull request') {
        focusPRLink = true
      } else {
        focusHref = active.getAttribute('href') ?? ''
      }
    } else if (active instanceof HTMLHeadingElement && active.textContent === 'Findings') {
      focusHeading = true
    }
  }
  rootEl.replaceChildren(summary, list)
  if (focusPRLink) {
    // The URL may have changed with the recording; restore by role.
    const link = Array.from(rootEl.querySelectorAll('a')).find((anchor) => anchor.textContent === 'Open the pull request')
    if (link) {
      link.focus()
    } else {
      listHeading.focus()
    }
  } else if (focusHref) {
    const link = Array.from(rootEl.querySelectorAll('a')).find((anchor) => anchor.getAttribute('href') === focusHref)
    if (link) link.focus()
  } else if (focusHeading) {
    listHeading.focus()
  } else if (focusItemId && focusLabel) {
    const target = Array.from(rootEl.querySelectorAll('article')).find(
      (article) => (article as HTMLElement).dataset.itemId === focusItemId,
    )
    let restored = false
    let pendingTarget = false
    target?.querySelectorAll('button').forEach((button) => {
      if (button.textContent !== focusLabel) return
      if (!button.disabled) {
        if (!restored) {
          button.focus()
          restored = true
        }
      } else if (Array.from(state.pendingActions).some((key) => key.endsWith(`:${focusItemId}`))) {
        // The action is still pending: keep the saved target so the
        // settled paint can restore it to the re-enabled button.
        pendingTarget = true
      }
    })
    if (pendingTarget) {
      state.focusRestore = savedFocus
    } else if (!restored) {
      listHeading.focus()
    }
  }
}

export function mountMissedFindingsPage(root: HTMLElement): void {
  installMissedStyle()
  const main = el('div', undefined, 'shell missed-page')
  const header = el('header', undefined, 'page-header')
  header.append(el('p', 'VERIFORGE / BUG BANK & MISSED FINDINGS'), el('h1', 'Missed findings & bug bank adjudication'), el('p', 'Compare recorded Veriforge reviews against CodeRabbit findings. Eligible confirmed misses may promote into the production bug bank after owner or operator adjudication.'))
  const formCard = el('section', undefined, 'panel')
  const form = el('form', undefined, 'missed-form-grid') as HTMLFormElement
  const field = (id: string, labelText: string, type: string, value: string, placeholder: string): { wrap: HTMLElement; input: HTMLInputElement } => {
    const wrap = el('div', undefined, 'missed-field')
    const label = el('label', labelText) as HTMLLabelElement
    label.htmlFor = id
    const input = el('input') as HTMLInputElement
    input.id = id
    input.type = type
    input.value = value
    input.placeholder = placeholder
    wrap.append(label, input)
    return { wrap, input }
  }
  const repositoryField = field('missed-repo', 'Repository', 'text', '', 'veriforgeai/veriforge')
  const prField = field('missed-pr', 'Pull Request #', 'text', '', 'e.g. 58')
  const jobField = field('missed-job', 'Job ID (optional)', 'text', '', 'open-… overrides repository')
  const tenantField = field('missed-tenant', 'Tenant', 'text', 'open', 'open')
  const tokenField = field('missed-token', 'Access Token', 'password', '', 'reviewer, operator, or owner bearer token')
  const repositoryInput = repositoryField.input
  const prInput = prField.input
  const jobInput = jobField.input
  const tenantInput = tenantField.input
  const tokenInput = tokenField.input
  tokenInput.autocomplete = 'off'
  const submitWrap = el('div', undefined, 'missed-field-submit')
  const submit = el('button', 'Load comparison', 'primary-button') as HTMLButtonElement
  submit.type = 'submit'
  submitWrap.append(submit)
  form.append(repositoryField.wrap, prField.wrap, jobField.wrap, tenantField.wrap, tokenField.wrap, submitWrap)
  const formMessage = el('p', '', 'missed-form-error')
  formCard.append(form, el('p', 'Reads require a bearer token for the recorded repository. Adjudication and export additionally require the owner or operator role. The token stays in this page memory only.', 'missed-form-note'), formMessage)
  const output = el('div')
  main.append(header, formCard, output)
  root.replaceChildren(main)

  const state: MissedPageState = { comparison: undefined, revision: 0, acknowledged: new Map(), live: false, auth: { token: '', tenant: 'open' }, busy: false, pendingActions: new Set<string>(), actionErrors: new Map<string, string>() }
  let requestGeneration = 0
  let readSequence = 0
  const getGeneration = (): number => requestGeneration
  let refreshAfterLoad = false
  const paint = (): void => {
    readSequence += 1
    if (!state.busy) renderComparison(output, state, rerender, getGeneration, redraw, paint)
  }
  const redraw = (): void => {
    // A stale action settled: never apply its response, but do refresh
    // the current selection with the current token once any load that
    // may have read pre-action state has finished.
    if (state.busy) {
      refreshAfterLoad = true
      return
    }
    void rerender()
  }
  const rerender = async (): Promise<void> => {
    const generation = requestGeneration
    const sequence = ++readSequence
    if (state.live && state.query) {
      try {
        const comparison = await loadMissedComparison(fetch, state.query, state.auth)
        if (generation !== requestGeneration || sequence !== readSequence) return
        pruneMissedActionErrors(state.actionErrors, comparison.job_id, state.comparison?.recording_revision, comparison.recording_revision)
        state.comparison = comparison
        state.revision += 1
        state.acknowledged.clear()
        state.refreshWarning = undefined
      } catch {
        // Keep the last acknowledged state (including any applied action
        // result) and say the rest of the comparison may be stale.
        if (generation === requestGeneration && sequence === readSequence && state.refreshWarning === undefined) {
          state.refreshWarning = 'The comparison could not be refreshed. Showing the last acknowledged state; other items may be stale.'
        }
      }
    }
    if (generation !== requestGeneration || sequence !== readSequence) return
    renderComparison(output, state, rerender, getGeneration, redraw, paint)
  }
  renderComparison(output, state, rerender, getGeneration, redraw, paint)

  form.addEventListener('submit', (event) => {
    event.preventDefault()
    const jobValue = jobInput.value.trim()
    const prText = prInput.value.trim()
    const prNumber = !jobValue && prText !== '' ? missedPullRequestNumber(prText) : undefined
    if (!jobValue && prText !== '' && prNumber === undefined) {
      // Validation errors live only beside the form so an unrelated
      // action completion cannot clear them while the input is invalid.
      formMessage.textContent = 'Enter a numeric pull request number, or leave it empty and use a job ID.'
      return
    }
    if (!jobValue && (repositoryInput.value.trim() === '' || prText === '')) {
      formMessage.textContent = 'Enter a job ID, or a repository and pull request number.'
      return
    }
    formMessage.textContent = ''
    requestGeneration += 1
    readSequence += 1
    // A new load starts fresh: an action left pending by the previous
    // selection must not keep this selection's buttons disabled.
    state.pendingActions.clear()
    state.refreshWarning = undefined
    const generation = requestGeneration
    const token = tokenInput.value.trim()
    const tenant = tenantInput.value.trim() || 'open'
    state.auth = { token, tenant }
    if (!token) {
      state.busy = false
      state.actionErrors.clear()
      state.live = false
      state.comparison = undefined
      state.revision += 1
      state.acknowledged.clear()
      state.message = 'An access token for the recorded repository is required to load a comparison (reviewer tokens can read; owner or operator tokens can adjudicate). No placeholder data is shown.'
      renderComparison(output, state, rerender, getGeneration, redraw, paint)
      return
    }
    const query = missedComparisonQuery({
      jobId: jobValue || undefined,
      repository: repositoryInput.value.trim(),
      pullRequest: prNumber,
    })
    state.busy = true
    state.message = undefined
    state.actionErrors.clear()
    state.query = query
    const loading = el('section', undefined, 'panel missed-loading-panel')
    const skeleton = el('div', undefined, 'vf-skeleton-stack')
    skeleton.setAttribute('aria-hidden', 'true')
    skeleton.append(
      el('div', undefined, 'vf-skeleton vf-skeleton-line is-medium'),
      el('div', undefined, 'vf-skeleton vf-skeleton-card'),
    )
    loading.append(el('h2', 'Loading comparison…'), skeleton)
    output.replaceChildren(loading)
    void loadMissedComparison(fetch, query, state.auth)
      .then((comparison) => { if (generation !== requestGeneration) return; state.comparison = comparison; state.revision += 1; state.acknowledged.clear(); state.live = true })
      .catch((error: unknown) => { if (generation !== requestGeneration) return; state.live = false; state.comparison = undefined; state.revision += 1; state.acknowledged.clear(); state.message = error instanceof Error ? error.message : 'The comparison could not be loaded.' })
      .finally(() => {
        if (generation !== requestGeneration) return
        state.busy = false
        renderComparison(output, state, rerender, getGeneration, redraw, paint)
        if (refreshAfterLoad) { refreshAfterLoad = false; void rerender() }
      })
  })
}

function installMissedStyle(): void {
  // Missed-findings styles are loaded statically via src/styles/missed-findings.css in src/main.ts.
}
