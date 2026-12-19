// Automations styles are loaded statically via src/styles/automations.css in src/main.ts.

export type AutomationTrigger =
  | 'pr_opened'
  | 'pr_updated'
  | 'high_severity_finding'
  | 'secret_detected'
  | 'schedule_daily'

export type AutomationAction =
  | 'auto_review'
  | 'block_merge_advisory'
  | 'notify_slack'
  | 'create_triage'
  | 'label_pr'

export type AutomationSeverityMin = 'low' | 'medium' | 'high' | 'critical'
export type AutomationRunStatus = 'matched' | 'no_match' | 'skipped'

export type AutomationRule = Readonly<{
  id: string
  name: string
  trigger: AutomationTrigger
  repo_pattern: string
  action: AutomationAction
  severity_min: AutomationSeverityMin
  enabled: boolean
  run_count: number
  last_run_at?: string
  created_at: string
}>

export type AutomationRun = Readonly<{
  id: string
  rule_id: string
  rule_name: string
  trigger: AutomationTrigger
  status: AutomationRunStatus
  matched_count: number
  summary: string
  executed_at: string
}>

export type AutomationsPayload = Readonly<{
  rules: readonly AutomationRule[]
  runs: readonly AutomationRun[]
}>

export type CreateAutomationRulePayload = Readonly<{
  name: string
  trigger: AutomationTrigger
  repo_pattern?: string
  action: AutomationAction
  severity_min?: AutomationSeverityMin
  enabled?: boolean
}>

export type UpdateAutomationRulePayload = Readonly<{
  name?: string
  trigger?: AutomationTrigger
  repo_pattern?: string
  action?: AutomationAction
  severity_min?: AutomationSeverityMin
  enabled?: boolean
}>

export type StarterTemplate = Readonly<{
  id: string
  name: string
  description: string
  trigger: AutomationTrigger
  repo_pattern: string
  action: AutomationAction
  severity_min: AutomationSeverityMin
  enabled: boolean
  accent?: 'emerald' | 'amber'
}>

export type MountAutomationsPageOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export class AutomationsApiError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'AutomationsApiError'
    this.status = status
    this.code = code
  }
}

const VALID_TRIGGERS: ReadonlySet<string> = new Set<AutomationTrigger>([
  'pr_opened',
  'pr_updated',
  'high_severity_finding',
  'secret_detected',
  'schedule_daily',
])

const VALID_ACTIONS: ReadonlySet<string> = new Set<AutomationAction>([
  'auto_review',
  'block_merge_advisory',
  'notify_slack',
  'create_triage',
  'label_pr',
])

const VALID_SEVERITIES: ReadonlySet<string> = new Set<AutomationSeverityMin>([
  'low',
  'medium',
  'high',
  'critical',
])

const VALID_RUN_STATUSES: ReadonlySet<string> = new Set<AutomationRunStatus>([
  'matched',
  'no_match',
  'skipped',
])

const TRIGGER_LABELS: Readonly<Record<AutomationTrigger, string>> = {
  pr_opened: 'PR Opened',
  pr_updated: 'PR Updated',
  high_severity_finding: 'High Severity Finding',
  secret_detected: 'Secret Detected',
  schedule_daily: 'Daily Schedule',
}

const ACTION_LABELS: Readonly<Record<AutomationAction, string>> = {
  auto_review: 'Auto-Review PR',
  block_merge_advisory: 'Block Merge Advisory',
  notify_slack: 'Notify Slack',
  create_triage: 'Create Triage Item',
  label_pr: 'Label PR',
}

const SEVERITY_LABELS: Readonly<Record<AutomationSeverityMin, string>> = {
  low: 'Low+',
  medium: 'Medium+',
  high: 'High+',
  critical: 'Critical Only',
}

const RUN_STATUS_LABELS: Readonly<Record<AutomationRunStatus, string>> = {
  matched: 'Matched',
  no_match: 'No Match',
  skipped: 'Skipped',
}

const TRIGGER_OPTIONS: readonly AutomationTrigger[] = [
  'pr_opened',
  'pr_updated',
  'high_severity_finding',
  'secret_detected',
  'schedule_daily',
]

const ACTION_OPTIONS: readonly AutomationAction[] = [
  'auto_review',
  'block_merge_advisory',
  'notify_slack',
  'create_triage',
  'label_pr',
]

const SEVERITY_OPTIONS: readonly AutomationSeverityMin[] = ['low', 'medium', 'high', 'critical']

const TEMPLATE_TRIGGER_SHORT = new Map<AutomationTrigger, string>([
  ['pr_opened', 'PR opened'],
  ['pr_updated', 'PR updated'],
  ['high_severity_finding', 'High/Critical'],
  ['secret_detected', 'Secret detected'],
  ['schedule_daily', 'Daily schedule'],
])

const TEMPLATE_ACTION_SHORT = new Map<AutomationAction, string>([
  ['auto_review', 'Auto-review'],
  ['block_merge_advisory', 'Block merge'],
  ['notify_slack', 'Notify Slack'],
  ['create_triage', 'Create issue'],
  ['label_pr', 'Label PR'],
])

export const AUTOMATION_STARTER_TEMPLATES: readonly StarterTemplate[] = [
  {
    id: 'auto-review-every-pr',
    name: 'Auto-Review PRs',
    description: 'Run a citation-verified review automatically whenever a new pull request opens.',
    trigger: 'pr_opened',
    repo_pattern: '*',
    action: 'auto_review',
    severity_min: 'low',
    enabled: true,
    accent: 'emerald',
  },
  {
    id: 'escalate-high-critical-triage',
    name: 'Escalate High/Critical to Issues',
    description: 'Route verified high and critical findings straight into your Issues queue.',
    trigger: 'high_severity_finding',
    repo_pattern: '*',
    action: 'create_triage',
    severity_min: 'high',
    enabled: true,
    accent: 'amber',
  },
  {
    id: 'alert-slack-secret-leak',
    name: 'Alert on Secrets',
    description: 'Send an immediate Slack alert whenever a token, key, or secret is detected.',
    trigger: 'secret_detected',
    repo_pattern: '*',
    action: 'notify_slack',
    severity_min: 'critical',
    enabled: true,
    accent: 'amber',
  },
]

const REPO_PATTERN_SAFE = /^[A-Za-z0-9._/*-]+$/

export function isValidRepoPattern(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed || trimmed.length > 120) return false
  if (!REPO_PATTERN_SAFE.test(trimmed)) return false
  if (trimmed.includes('..') || trimmed.includes('//')) return false
  if (trimmed.startsWith('/') || trimmed.endsWith('/')) return false
  return true
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function nonEmptyString(value: unknown): string | null {
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  return trimmed.length > 0 ? trimmed : null
}

function isValidTrigger(value: unknown): value is AutomationTrigger {
  return typeof value === 'string' && VALID_TRIGGERS.has(value)
}

function isValidAction(value: unknown): value is AutomationAction {
  return typeof value === 'string' && VALID_ACTIONS.has(value)
}

function isValidSeverity(value: unknown): value is AutomationSeverityMin {
  return typeof value === 'string' && VALID_SEVERITIES.has(value)
}

function isValidRunStatus(value: unknown): value is AutomationRunStatus {
  return typeof value === 'string' && VALID_RUN_STATUSES.has(value)
}

export function parseAutomationRule(raw: unknown): AutomationRule | null {
  if (!isRecord(raw)) return null
  const id = nonEmptyString(raw.id)
  const name = nonEmptyString(raw.name)
  const repoPattern = nonEmptyString(raw.repo_pattern)
  const createdAt = nonEmptyString(raw.created_at)
  // Fail closed: reject rules missing required fields including repo_pattern (never coerce to '*').
  if (!id || !name || !repoPattern || !createdAt) return null
  if (!isValidTrigger(raw.trigger)) return null
  if (!isValidAction(raw.action)) return null
  if (!isValidSeverity(raw.severity_min)) return null
  if (typeof raw.enabled !== 'boolean') return null

  const runCount =
    typeof raw.run_count === 'number' && Number.isFinite(raw.run_count) && raw.run_count >= 0
      ? Math.floor(raw.run_count)
      : 0
  const lastRunAt = nonEmptyString(raw.last_run_at) ?? undefined

  return {
    id,
    name,
    trigger: raw.trigger,
    repo_pattern: repoPattern,
    action: raw.action,
    severity_min: raw.severity_min,
    enabled: raw.enabled,
    run_count: runCount,
    ...(lastRunAt ? { last_run_at: lastRunAt } : {}),
    created_at: createdAt,
  }
}

export function parseAutomationRun(raw: unknown): AutomationRun | null {
  if (!isRecord(raw)) return null
  const id = nonEmptyString(raw.id)
  const ruleId = nonEmptyString(raw.rule_id)
  const ruleName = nonEmptyString(raw.rule_name)
  const executedAt = nonEmptyString(raw.executed_at)
  if (!id || !ruleId || !ruleName || !executedAt) return null
  if (!isValidTrigger(raw.trigger)) return null
  if (!isValidRunStatus(raw.status)) return null

  const matchedCount =
    typeof raw.matched_count === 'number' &&
    Number.isFinite(raw.matched_count) &&
    raw.matched_count >= 0
      ? Math.floor(raw.matched_count)
      : 0
  const summary = typeof raw.summary === 'string' ? raw.summary : ''

  return {
    id,
    rule_id: ruleId,
    rule_name: ruleName,
    trigger: raw.trigger,
    status: raw.status,
    matched_count: matchedCount,
    summary,
    executed_at: executedAt,
  }
}

export function parseAutomationsPayload(raw: unknown): AutomationsPayload {
  if (!isRecord(raw) || !Array.isArray(raw.rules) || !Array.isArray(raw.runs)) {
    throw new AutomationsApiError('Invalid automations payload received from server.', 502)
  }
  const rules: AutomationRule[] = []
  for (const entry of raw.rules) {
    const parsed = parseAutomationRule(entry)
    if (parsed) rules.push(parsed)
  }
  const runs: AutomationRun[] = []
  for (const entry of raw.runs) {
    const parsed = parseAutomationRun(entry)
    if (parsed) runs.push(parsed)
  }
  return { rules, runs }
}

function formatDate(iso: string | undefined): string {
  if (!iso) return 'Never'
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return 'Unknown'
  return new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(parsed)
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

function markFocusContainer(node: HTMLElement, focusKey: string): void {
  node.tabIndex = -1
  node.setAttribute('tabindex', '-1')
  node.dataset.focusKey = focusKey
}

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
  fallbackKeys: readonly string[]
}>

function captureActiveFocus(container: HTMLElement): FocusSnapshot | null {
  if (typeof document === 'undefined') return null
  const active = document.activeElement as
    | (HTMLElement & { dataset?: Record<string, string>; id?: string })
    | null
  if (!active) return null
  const isInside =
    typeof container.contains === 'function' ? container.contains(active) : active === container
  if (!isInside) return null
  const focusKey = active.dataset?.focusKey?.trim() || undefined
  const id = typeof active.id === 'string' && active.id.trim() ? active.id.trim() : undefined
  const fallbackRaw = active.dataset?.focusFallback?.trim() || ''
  const fallbackKeys = fallbackRaw
    ? fallbackRaw
        .split(',')
        .map((k) => k.trim())
        .filter(Boolean)
    : []
  if (!focusKey && !id && fallbackKeys.length === 0) return null
  return {
    focusKey,
    id,
    fallbackKeys: [...fallbackKeys, 'automations-loading', 'automations-root'],
  }
}

function isNodeOrAncestorHidden(node: HTMLElement | null): boolean {
  let curr: (HTMLElement & { parentElement?: HTMLElement | null }) | null = node
  while (curr) {
    if (curr.hidden === true) return true
    if (typeof curr.hasAttribute === 'function' && curr.hasAttribute('hidden')) return true
    curr = curr.parentElement ?? null
  }
  return false
}

function findFocusableByKeyOrId(
  root: HTMLElement,
  lookup: { focusKey?: string; id?: string },
): HTMLElement | null {
  if (typeof root.querySelector === 'function') {
    const escapeCss = (val: string): string =>
      typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
        ? CSS.escape(val)
        : val.replace(/["\\]/g, '\\$&')
    if (lookup.focusKey) {
      try {
        const byKey = root.querySelector<HTMLElement>(
          `[data-focus-key="${escapeCss(lookup.focusKey)}"]`,
        )
        if (byKey && !isNodeOrAncestorHidden(byKey)) return byKey
      } catch {
        // Fall through to safe tree walk when selector evaluation fails.
      }
    }
    if (lookup.id) {
      try {
        const byId = root.querySelector<HTMLElement>(`#${escapeCss(lookup.id)}`)
        if (byId && !isNodeOrAncestorHidden(byId)) return byId
      } catch {
        // Fall through to safe tree walk when selector evaluation fails.
      }
    }
  }
  const walk = (node: unknown, ancestorHidden: boolean): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as HTMLElement & { children?: ArrayLike<unknown> }
    const hidden =
      ancestorHidden ||
      candidate.hidden === true ||
      (typeof candidate.hasAttribute === 'function' && candidate.hasAttribute('hidden'))
    if (hidden) return null
    if (lookup.focusKey && candidate.dataset?.focusKey === lookup.focusKey) return candidate
    if (lookup.id && candidate.id === lookup.id) return candidate
    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i], hidden)
        if (hit) return hit
      }
    }
    return null
  }
  return walk(root, false)
}

function isFocusableTarget(target: HTMLElement | null): target is HTMLElement {
  if (!target) return false
  if (typeof target.hasAttribute === 'function' && target.hasAttribute('disabled')) return false
  if ((target as HTMLButtonElement).disabled === true) return false
  if (target.hidden === true) return false
  if (typeof target.hasAttribute === 'function' && target.hasAttribute('hidden')) return false
  return typeof target.focus === 'function'
}

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return
  const primary = findFocusableByKeyOrId(root, {
    focusKey: snapshot.focusKey,
    id: snapshot.id,
  })
  if (isFocusableTarget(primary)) {
    primary.focus({ preventScroll: true })
    return
  }
  for (const fallbackKey of snapshot.fallbackKeys) {
    const fallback = findFocusableByKeyOrId(root, { focusKey: fallbackKey })
    if (isFocusableTarget(fallback)) {
      fallback.focus({ preventScroll: true })
      return
    }
  }
}

async function readJsonSafe(response: Response): Promise<unknown> {
  const text = await response.text()
  if (!text.trim()) return null
  try {
    return JSON.parse(text) as unknown
  } catch {
    return null
  }
}

function truncateCodePoints(value: string, maxLength: number): string {
  return Array.from(value).slice(0, maxLength).join('')
}

function extractApiError(response: Response, body: unknown, fallback: string): AutomationsApiError {
  if (isRecord(body)) {
    const rawMsg =
      typeof body.error === 'string'
        ? body.error
        : typeof body.message === 'string'
          ? body.message
          : ''
    const code = typeof body.code === 'string' ? body.code : undefined
    const cleaned = truncateCodePoints(rawMsg.trim(), 240)
    if (cleaned) {
      return new AutomationsApiError(cleaned, response.status, code)
    }
  }
  return new AutomationsApiError(fallback, response.status)
}

async function requestAutomationsJson(
  fetchImpl: typeof fetch,
  url: string,
  init: {
    method: 'GET' | 'POST' | 'PATCH' | 'DELETE'
    body?: unknown
    signal: AbortSignal
  },
  fallbackError: string,
): Promise<unknown> {
  const response = await fetchImpl(url, {
    method: init.method,
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      Accept: 'application/json',
    },
    ...(init.body !== undefined ? { body: JSON.stringify(init.body) } : {}),
    signal: init.signal,
  })
  const parsed = await readJsonSafe(response)
  if (!response.ok) {
    throw extractApiError(response, parsed, fallbackError)
  }
  return parsed
}

function runStatusClass(status: AutomationRunStatus): string {
  if (status === 'matched') return 'vf-auto-run-status is-matched'
  if (status === 'skipped') return 'vf-auto-run-status is-skipped'
  return 'vf-auto-run-status is-no-match'
}

function testResultBoxClass(status: AutomationRunStatus): string {
  if (status === 'matched') return 'vf-auto-test-result'
  if (status === 'skipped') return 'vf-auto-test-result is-skipped'
  return 'vf-auto-test-result is-no-match'
}

function buildPipelineText(trigger: AutomationTrigger, action: AutomationAction): HTMLElement {
  const wrap = el('span', undefined, 'vf-auto-pipeline')
  const triggerText = el('span', `When: ${TRIGGER_LABELS[trigger]}`, 'vf-auto-pipe-trigger')
  const arrow = el('span', '→', 'vf-auto-pipe-arrow')
  arrow.setAttribute('aria-hidden', 'true')
  const actionText = el('span', `Then: ${ACTION_LABELS[action]}`, 'vf-auto-pipe-action')
  wrap.append(triggerText, arrow, actionText)
  return wrap
}

function buildCompactPipelineText(
  trigger: AutomationTrigger,
  action: AutomationAction,
): HTMLElement {
  const wrap = el('span', undefined, 'vf-auto-pipeline vf-auto-pipeline-compact')
  const triggerText = el(
    'span',
    TEMPLATE_TRIGGER_SHORT.get(trigger) ?? 'Trigger',
    'vf-auto-pipe-trigger',
  )
  const arrow = el('span', '→', 'vf-auto-pipe-arrow')
  arrow.setAttribute('aria-hidden', 'true')
  const actionText = el(
    'span',
    TEMPLATE_ACTION_SHORT.get(action) ?? 'Action',
    'vf-auto-pipe-action',
  )
  wrap.append(triggerText, arrow, actionText)
  return wrap
}

function buildSelect<T extends string>(
  id: string,
  name: string,
  focusKey: string,
  focusFallback: string,
  options: readonly T[],
  labels: Readonly<Record<T, string>>,
  selectedValue: T,
  onChange: (value: T) => void,
  rSignal: AbortSignal,
): HTMLSelectElement {
  const select = el('select', undefined, 'vf-auto-select') as HTMLSelectElement
  select.id = id
  select.name = name
  select.dataset.focusKey = focusKey
  select.dataset.focusFallback = focusFallback
  for (const optValue of options) {
    const option = el('option', labels[optValue]) as HTMLOptionElement
    option.value = optValue
    option.selected = optValue === selectedValue
    select.append(option)
  }
  select.value = selectedValue
  select.addEventListener(
    'change',
    () => {
      const next = select.value as T
      if (options.includes(next)) {
        onChange(next)
      }
    },
    { signal: rSignal },
  )
  return select
}

type FeedbackMessage = Readonly<{
  tone: 'ok' | 'error'
  message: string
}>

type CreateFormDraft = {
  name: string
  trigger: AutomationTrigger
  repo_pattern: string
  action: AutomationAction
  severity_min: AutomationSeverityMin
}

export function mountAutomationsPage(
  container: HTMLElement,
  options: MountAutomationsPageOptions = {},
): () => void {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const mountController = new AbortController()
  const { signal } = mountController

  if (options.signal?.aborted) {
    mountController.abort()
    return () => {
      // Already aborted prior to mount.
    }
  }

  let renderController: AbortController | null = null

  // Single mount-level abort listener: never attach per-render listeners to mount signals.
  signal.addEventListener(
    'abort',
    () => {
      renderController?.abort()
    },
    { once: true },
  )

  const handleExternalAbort = (): void => {
    mountController.abort()
  }
  options.signal?.addEventListener('abort', handleExternalAbort, { once: true })

  let loaded = false
  let loading = false
  let refreshing = false
  let loadEpoch = 0
  let inFlightLoadEpoch: number | null = null
  let rules: AutomationRule[] = []
  let runs: AutomationRun[] = []
  let templateFeedback: FeedbackMessage | null = null
  let formFeedback: FeedbackMessage | null = null
  let rulesFeedback: FeedbackMessage | null = null
  let formOpen = false
  let editingRuleId: string | null = null
  let formDirty = false
  let savingForm = false
  let creatingTemplateId: string | null = null
  let pendingFocusKey: string | null = null
  let shouldScrollForm = false
  const togglingRuleIds = new Set<string>()
  const testingRuleIds = new Set<string>()
  const savingRuleIds = new Set<string>()
  const deletingRuleIds = new Set<string>()
  const latestTestByRuleId = new Map<string, AutomationRun>()

  const formDraft: CreateFormDraft = {
    name: '',
    trigger: 'pr_opened',
    repo_pattern: '*',
    action: 'auto_review',
    severity_min: 'high',
  }

  function resetFormDraft(): void {
    editingRuleId = null
    formDirty = false
    formDraft.name = ''
    formDraft.trigger = 'pr_opened'
    formDraft.repo_pattern = '*'
    formDraft.action = 'auto_review'
    formDraft.severity_min = 'high'
  }

  function syncDraftFromRule(rule: AutomationRule): void {
    formDraft.name = rule.name
    formDraft.trigger = rule.trigger
    formDraft.repo_pattern = rule.repo_pattern
    formDraft.action = rule.action
    formDraft.severity_min = rule.severity_min
  }

  function isRuleBusy(ruleId: string): boolean {
    return (
      togglingRuleIds.has(ruleId) ||
      testingRuleIds.has(ruleId) ||
      savingRuleIds.has(ruleId) ||
      deletingRuleIds.has(ruleId)
    )
  }

  function supersedeActiveLoads(): void {
    loadEpoch += 1
    inFlightLoadEpoch = null
    loading = false
    refreshing = false
  }

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function renderLoading(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    resetRenderListeners()
    const root = el('div', undefined, 'vf-auto-root')
    root.dataset.page = 'automations'
    markFocusContainer(root, 'automations-root')

    const panel = el('section', undefined, 'vf-auto-panel')
    markFocusContainer(panel, 'automations-loading')
    panel.setAttribute('aria-busy', 'true')
    const head = el('div', undefined, 'vf-auto-panel-head')
    const copy = el('div')
    copy.append(
      el('h2', 'Loading automations…'),
      el('p', 'Fetching your automation rules and execution logs.'),
    )
    head.append(copy)
    panel.append(head)
    root.append(panel)
    container.replaceChildren(root)
    restoreActiveFocus(container, focusSnapshot)
  }

  function renderLoadError(error: unknown): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()
    const root = el('div', undefined, 'vf-auto-root')
    root.dataset.page = 'automations'
    markFocusContainer(root, 'automations-root')

    const panel = el('section', undefined, 'vf-auto-panel')
    markFocusContainer(panel, 'automations-error')
    const head = el('div', undefined, 'vf-auto-panel-head')
    const copy = el('div')
    const message =
      error instanceof AutomationsApiError
        ? error.message
        : 'Could not load your workflow automations right now.'
    copy.append(el('h2', 'Unable to load workflow automations'), el('p', message))

    const retryBtn = el('button', 'Try again', 'vf-auto-btn vf-auto-btn-primary') as HTMLButtonElement
    retryBtn.type = 'button'
    retryBtn.dataset.focusKey = 'automations-retry'
    retryBtn.dataset.focusFallback = 'automations-loading,automations-root'
    retryBtn.addEventListener('click', () => void loadAutomations(false), { signal: rSignal })

    head.append(copy, retryBtn)
    panel.append(head)
    root.append(panel)
    container.replaceChildren(root)
    restoreActiveFocus(container, focusSnapshot)
  }

  function buildFeedbackBanner(
    feedback: FeedbackMessage | null,
    slotName: string,
  ): HTMLElement {
    const toneClass = feedback ? (feedback.tone === 'ok' ? 'is-ok' : 'is-error') : ''
    const box = el(
      'div',
      feedback?.message ?? '',
      toneClass ? `vf-auto-feedback ${toneClass}` : 'vf-auto-feedback',
    )
    box.dataset.feedbackSlot = slotName
    box.setAttribute('role', feedback?.tone === 'error' ? 'alert' : 'status')
    box.setAttribute('aria-live', feedback?.tone === 'error' ? 'assertive' : 'polite')
    box.hidden = !feedback
    return box
  }

  async function createRuleFromPayload(
    payload: CreateAutomationRulePayload,
    source: { kind: 'form' } | { kind: 'template'; templateId: string },
  ): Promise<void> {
    if (signal.aborted) return
    if (source.kind === 'form') {
      if (savingForm) return
      savingForm = true
      formFeedback = null
    } else {
      if (creatingTemplateId !== null) return
      creatingTemplateId = source.templateId
      templateFeedback = null
    }
    renderPage()

    try {
      const parsed = await requestAutomationsJson(
        fetchImpl,
        '/v1/me/automations',
        { method: 'POST', body: payload, signal },
        'Could not create automation rule.',
      )
      if (signal.aborted) return
      const created = isRecord(parsed) ? parseAutomationRule(parsed.rule) : null
      if (!created) {
        throw new AutomationsApiError('Server returned an invalid automation rule.', 502)
      }
      // Invalidate any older in-flight GET refresh and clear its refreshing flag so UI never sticks.
      supersedeActiveLoads()
      rules = [created, ...rules.filter((item) => item.id !== created.id)]
      if (source.kind === 'form') {
        savingForm = false
        resetFormDraft()
        formOpen = false
        formFeedback = null
        rulesFeedback = {
          tone: 'ok',
          message: `Created automation rule "${created.name}".`,
        }
      } else {
        creatingTemplateId = null
        templateFeedback = {
          tone: 'ok',
          message: `Activated template "${created.name}".`,
        }
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      const message =
        error instanceof AutomationsApiError
          ? error.message
          : 'Could not create automation rule.'
      if (source.kind === 'form') {
        savingForm = false
        formFeedback = { tone: 'error', message }
      } else {
        creatingTemplateId = null
        templateFeedback = { tone: 'error', message }
      }
      renderPage()
    }
  }

  async function updateRuleFromForm(
    ruleId: string,
    payload: UpdateAutomationRulePayload,
  ): Promise<void> {
    if (signal.aborted || savingForm || isRuleBusy(ruleId)) return
    savingForm = true
    savingRuleIds.add(ruleId)
    formFeedback = null
    renderPage()

    try {
      const parsed = await requestAutomationsJson(
        fetchImpl,
        `/v1/me/automations/${encodeURIComponent(ruleId)}`,
        { method: 'PATCH', body: payload, signal },
        'Could not save automation rule changes.',
      )
      if (signal.aborted) return
      const updated = isRecord(parsed) ? parseAutomationRule(parsed.rule) : null
      if (!updated) {
        throw new AutomationsApiError('Server returned an invalid updated rule.', 502)
      }
      supersedeActiveLoads()
      savingForm = false
      savingRuleIds.delete(ruleId)
      rules = rules.map((item) => (item.id === updated.id ? updated : item))
      resetFormDraft()
      formOpen = false
      formFeedback = null
      rulesFeedback = {
        tone: 'ok',
        message: `Updated automation rule "${updated.name}".`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      savingForm = false
      savingRuleIds.delete(ruleId)
      formFeedback = {
        tone: 'error',
        message:
          error instanceof AutomationsApiError
            ? error.message
            : 'Could not save automation rule changes.',
      }
      renderPage()
    } finally {
      if (savingRuleIds.has(ruleId)) {
        savingRuleIds.delete(ruleId)
        savingForm = false
      }
    }
  }

  async function handleToggleRule(rule: AutomationRule): Promise<void> {
    if (signal.aborted || isRuleBusy(rule.id)) return
    togglingRuleIds.add(rule.id)
    rulesFeedback = null
    renderPage()

    try {
      const parsed = await requestAutomationsJson(
        fetchImpl,
        `/v1/me/automations/${encodeURIComponent(rule.id)}`,
        {
          method: 'PATCH',
          body: { enabled: !rule.enabled } satisfies UpdateAutomationRulePayload,
          signal,
        },
        'Could not update automation rule.',
      )
      if (signal.aborted) return
      const updated = isRecord(parsed) ? parseAutomationRule(parsed.rule) : null
      if (!updated) {
        throw new AutomationsApiError('Server returned an invalid updated rule.', 502)
      }
      supersedeActiveLoads()
      togglingRuleIds.delete(rule.id)
      rules = rules.map((item) => (item.id === updated.id ? updated : item))
      rulesFeedback = {
        tone: 'ok',
        message: `"${updated.name}" is now ${updated.enabled ? 'enabled' : 'paused'}.`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      togglingRuleIds.delete(rule.id)
      rulesFeedback = {
        tone: 'error',
        message:
          error instanceof AutomationsApiError
            ? error.message
            : 'Could not update automation rule.',
      }
      renderPage()
    }
  }

  async function handleTestRule(rule: AutomationRule): Promise<void> {
    if (signal.aborted || isRuleBusy(rule.id)) return
    testingRuleIds.add(rule.id)
    rulesFeedback = null
    renderPage()

    try {
      const parsed = await requestAutomationsJson(
        fetchImpl,
        `/v1/me/automations/${encodeURIComponent(rule.id)}/test`,
        {
          method: 'POST',
          body: {},
          signal,
        },
        'Could not run automation test.',
      )
      if (signal.aborted) return
      const updatedRule = isRecord(parsed) ? parseAutomationRule(parsed.rule) : null
      const testRun = isRecord(parsed) ? parseAutomationRun(parsed.run) : null
      if (!updatedRule || !testRun) {
        throw new AutomationsApiError('Server returned an invalid dry-run test payload.', 502)
      }
      supersedeActiveLoads()
      testingRuleIds.delete(rule.id)
      rules = rules.map((item) => (item.id === updatedRule.id ? updatedRule : item))
      runs = [testRun, ...runs.filter((item) => item.id !== testRun.id)]
      latestTestByRuleId.set(updatedRule.id, testRun)
      rulesFeedback = {
        tone: 'ok',
        message: `Test completed for "${updatedRule.name}": ${RUN_STATUS_LABELS[testRun.status]} (${testRun.matched_count} matched).`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      testingRuleIds.delete(rule.id)
      rulesFeedback = {
        tone: 'error',
        message:
          error instanceof AutomationsApiError ? error.message : 'Could not run automation test.',
      }
      renderPage()
    }
  }

  async function handleDeleteRule(rule: AutomationRule): Promise<void> {
    if (signal.aborted || isRuleBusy(rule.id)) return
    deletingRuleIds.add(rule.id)
    rulesFeedback = null
    renderPage()

    try {
      const parsed = await requestAutomationsJson(
        fetchImpl,
        `/v1/me/automations/${encodeURIComponent(rule.id)}`,
        {
          method: 'DELETE',
          signal,
        },
        'Could not delete automation rule.',
      )
      if (signal.aborted) return
      if (!isRecord(parsed) || parsed.deleted !== true) {
        throw new AutomationsApiError('Server did not confirm automation deletion.', 502)
      }
      supersedeActiveLoads()
      deletingRuleIds.delete(rule.id)
      togglingRuleIds.delete(rule.id)
      testingRuleIds.delete(rule.id)
      savingRuleIds.delete(rule.id)
      latestTestByRuleId.delete(rule.id)
      rules = rules.filter((item) => item.id !== rule.id)
      if (editingRuleId === rule.id) {
        if (!formDirty) {
          resetFormDraft()
          formOpen = false
        } else {
          editingRuleId = null
          formOpen = true
          formFeedback = {
            tone: 'ok',
            message: 'The rule you were editing was deleted. Your unsaved draft was kept as a new rule.',
          }
        }
      }
      rulesFeedback = {
        tone: 'ok',
        message: `Deleted automation rule "${rule.name}".`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      deletingRuleIds.delete(rule.id)
      rulesFeedback = {
        tone: 'error',
        message:
          error instanceof AutomationsApiError
            ? error.message
            : 'Could not delete automation rule.',
      }
      renderPage()
    }
  }

  function buildRuleRow(rule: AutomationRule, rSignal: AbortSignal): HTMLTableRowElement {
    const isEditing = formOpen && editingRuleId === rule.id
    const row = el(
      'tr',
      undefined,
      `vf-auto-rule-row ${rule.enabled ? 'is-enabled' : 'is-paused'}${isEditing ? ' is-editing' : ''}`,
    ) as HTMLTableRowElement
    const rowFocusKey = `rule-card-${rule.id}`
    row.dataset.ruleId = rule.id
    markFocusContainer(row, rowFocusKey)
    row.dataset.focusFallback = 'rules-section'

    // Col 1: Rule name, state, and optional inline dry-run test result
    const ruleCell = el('td', undefined, 'vf-auto-cell-rule')
    const mainCol = el('div', undefined, 'vf-auto-rule-main')

    const heading = el('div', undefined, 'vf-auto-rule-heading')
    heading.append(
      el('h3', rule.name, 'vf-auto-rule-name'),
      el(
        'span',
        rule.enabled ? 'Active' : 'Paused',
        `vf-auto-rule-state ${rule.enabled ? 'is-active' : 'is-paused'}`,
      ),
    )

    const lastTest = latestTestByRuleId.get(rule.id)
    const testResultBox = el(
      'div',
      undefined,
      lastTest ? testResultBoxClass(lastTest.status) : 'vf-auto-test-result',
    )
    testResultBox.dataset.testResultRule = rule.id
    testResultBox.setAttribute('role', 'status')
    testResultBox.hidden = !lastTest
    if (lastTest) {
      const summaryText = lastTest.summary.trim() || 'Dry-run test completed.'
      testResultBox.append(
        el(
          'span',
          `${RUN_STATUS_LABELS[lastTest.status]} · ${lastTest.matched_count} matched — ${summaryText}`,
        ),
        el('span', formatDate(lastTest.executed_at), 'vf-auto-run-time'),
      )
    }

    mainCol.append(heading, testResultBox)
    ruleCell.append(mainCol)

    // Col 2: Trigger -> Action pipeline
    const pipelineCell = el('td', undefined, 'vf-auto-cell-pipeline')
    pipelineCell.append(buildPipelineText(rule.trigger, rule.action))

    // Col 3: Repo, min severity, run stats
    const makeSep = (): HTMLElement => {
      const sep = el('span', '·', 'vf-auto-meta-sep')
      sep.setAttribute('aria-hidden', 'true')
      return sep
    }

    const scopeCell = el('td', undefined, 'vf-auto-cell-scope')
    const meta = el('div', undefined, 'vf-auto-rule-meta')
    meta.append(
      el('span', `Repo: ${rule.repo_pattern}`, 'vf-auto-meta-mono'),
      makeSep(),
      el('span', `Min: ${rule.severity_min}`, `vf-auto-severity is-${rule.severity_min}`),
      makeSep(),
      el('span', `${rule.run_count} ${rule.run_count === 1 ? 'run' : 'runs'}`, 'vf-auto-meta-muted'),
      makeSep(),
      el('span', `Last run: ${formatDate(rule.last_run_at)}`, 'vf-auto-meta-muted'),
    )
    scopeCell.append(meta)

    // Col 4: Row actions
    const actionsCell = el('td', undefined, 'vf-auto-cell-actions')
    const actions = el('div', undefined, 'vf-auto-rule-actions')
    const isToggling = togglingRuleIds.has(rule.id)
    const isTesting = testingRuleIds.has(rule.id)
    const isDeleting = deletingRuleIds.has(rule.id)
    const isBusy = isRuleBusy(rule.id)
    const btnFallback = `${rowFocusKey},rules-section`

    // WCAG 2.5.3 Label in Name: aria-label begins with the exact visible button text.
    const toggleVisibleLabel = isToggling ? 'Updating…' : rule.enabled ? 'Enabled' : 'Disabled'
    const toggleBtn = el(
      'button',
      toggleVisibleLabel,
      'vf-auto-btn vf-auto-toggle-btn',
    ) as HTMLButtonElement
    toggleBtn.type = 'button'
    toggleBtn.setAttribute('aria-pressed', rule.enabled ? 'true' : 'false')
    toggleBtn.setAttribute('aria-label', `${toggleVisibleLabel}: ${rule.name}`)
    toggleBtn.dataset.toggleRule = rule.id
    toggleBtn.dataset.focusKey = `toggle-rule-${rule.id}`
    toggleBtn.dataset.focusFallback = btnFallback
    toggleBtn.disabled = isBusy
    toggleBtn.addEventListener('click', () => void handleToggleRule(rule), { signal: rSignal })

    const testVisibleLabel = isTesting ? 'Testing…' : 'Test'
    const testBtn = el(
      'button',
      testVisibleLabel,
      'vf-auto-btn vf-auto-btn-ghost',
    ) as HTMLButtonElement
    testBtn.type = 'button'
    testBtn.setAttribute('aria-label', `${testVisibleLabel}: ${rule.name}`)
    testBtn.dataset.testRule = rule.id
    testBtn.dataset.focusKey = `test-rule-${rule.id}`
    testBtn.dataset.focusFallback = btnFallback
    testBtn.disabled = isBusy
    testBtn.addEventListener('click', () => void handleTestRule(rule), { signal: rSignal })

    const editVisibleLabel = isEditing ? 'Editing' : 'Edit'
    const editBtn = el(
      'button',
      editVisibleLabel,
      'vf-auto-btn vf-auto-btn-ghost',
    ) as HTMLButtonElement
    editBtn.type = 'button'
    editBtn.setAttribute('aria-label', `${editVisibleLabel}: ${rule.name}`)
    editBtn.dataset.editRule = rule.id
    editBtn.dataset.focusKey = `edit-rule-${rule.id}`
    editBtn.dataset.focusFallback = btnFallback
    editBtn.disabled = isBusy || savingForm || isEditing
    editBtn.addEventListener(
      'click',
      () => {
        if (isRuleBusy(rule.id) || savingForm || (formOpen && editingRuleId === rule.id)) return
        editingRuleId = rule.id
        formOpen = true
        formDirty = false
        syncDraftFromRule(rule)
        formFeedback = null
        pendingFocusKey = 'create-name'
        shouldScrollForm = true
        renderPage()
      },
      { signal: rSignal },
    )

    const deleteVisibleLabel = isDeleting ? 'Deleting…' : 'Delete'
    const deleteBtn = el(
      'button',
      deleteVisibleLabel,
      'vf-auto-btn vf-auto-btn-danger',
    ) as HTMLButtonElement
    deleteBtn.type = 'button'
    deleteBtn.setAttribute('aria-label', `${deleteVisibleLabel}: ${rule.name}`)
    deleteBtn.dataset.deleteRule = rule.id
    deleteBtn.dataset.focusKey = `delete-rule-${rule.id}`
    deleteBtn.dataset.focusFallback = btnFallback
    deleteBtn.disabled = isBusy
    deleteBtn.addEventListener('click', () => void handleDeleteRule(rule), { signal: rSignal })

    actions.append(toggleBtn, testBtn, editBtn, deleteBtn)
    actionsCell.append(actions)

    row.append(ruleCell, pipelineCell, scopeCell, actionsCell)
    return row
  }

  function renderPage(): void {
    if (!loaded || signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const activeRulesCount = rules.filter((r) => r.enabled).length
    const totalExecutions = rules.reduce((sum, r) => sum + r.run_count, 0)
    const recentMatchesCount = runs.filter((r) => r.status === 'matched').length

    const root = el('div', undefined, 'vf-auto-root')
    root.dataset.page = 'automations'
    markFocusContainer(root, 'automations-root')

    // 1. Clean 1-Row Header: H1 + 1-line subtitle on left, subtle Refresh + ONE solid primary CTA on right
    const header = el('header', undefined, 'vf-auto-header')
    const headerCopy = el('div', undefined, 'vf-auto-header-copy')
    const h1 = el('h1', 'Automations')
    const subtitle = el(
      'p',
      'Automate PR reviews, issue escalations, and secret alerts with deterministic rules.',
      'vf-auto-subtitle',
    )
    headerCopy.append(h1, subtitle)

    const headerActions = el('div', undefined, 'vf-auto-header-actions')
    const refreshBtn = el(
      'button',
      refreshing || loading ? 'Refreshing…' : 'Refresh',
      'vf-auto-btn vf-auto-btn-ghost',
    ) as HTMLButtonElement
    refreshBtn.type = 'button'
    refreshBtn.dataset.focusKey = 'auto-refresh'
    refreshBtn.dataset.focusFallback = 'automations-root'
    refreshBtn.disabled = refreshing || loading
    refreshBtn.addEventListener('click', () => void loadAutomations(true), { signal: rSignal })
    headerActions.append(refreshBtn)

    const newAutoBtn = el(
      'button',
      '+ New Automation',
      'vf-auto-btn vf-auto-btn-primary',
    ) as HTMLButtonElement
    newAutoBtn.type = 'button'
    newAutoBtn.disabled = savingForm
    newAutoBtn.dataset.newAutomation = 'true'
    newAutoBtn.dataset.focusKey = 'auto-new-rule'
    newAutoBtn.dataset.focusFallback = 'automations-root'
    newAutoBtn.setAttribute(
      'aria-expanded',
      formOpen && editingRuleId === null ? 'true' : 'false',
    )
    newAutoBtn.addEventListener(
      'click',
      () => {
        if (savingForm) return
        if (formOpen && editingRuleId === null) {
          formOpen = false
          formFeedback = null
          renderPage()
          return
        }
        if (editingRuleId !== null) {
          resetFormDraft()
        }
        formOpen = true
        formFeedback = null
        pendingFocusKey = 'create-name'
        shouldScrollForm = true
        renderPage()
      },
      { signal: rSignal },
    )
    headerActions.append(newAutoBtn)

    header.append(headerCopy, headerActions)

    // 2. Single Hairline-Divided Horizontal KPI Strip inside .vf-ds-card
    const kpis = el('section', undefined, 'vf-ds-card vf-auto-kpis')
    kpis.setAttribute('aria-label', 'Automation metrics')
    const kpiDefs = [
      {
        key: 'active-rules',
        label: 'Active Rules',
        value: String(activeRulesCount),
        hint: `of ${rules.length} configured ${rules.length === 1 ? 'rule' : 'rules'}`,
        tone: 'is-emerald',
      },
      {
        key: 'total-executions',
        label: 'Total Executions',
        value: String(totalExecutions),
        hint: 'Recorded across your workspace rules',
        tone: '',
      },
      {
        key: 'recent-matches',
        label: 'Recent Matches',
        value: String(recentMatchesCount),
        hint: `Matched in last ${runs.length} ${runs.length === 1 ? 'run' : 'runs'}`,
        tone: 'is-amber',
      },
    ] as const
    for (const kpi of kpiDefs) {
      const kpiCell = el('div', undefined, 'vf-auto-kpi')
      kpiCell.dataset.kpi = kpi.key
      kpiCell.append(
        el('span', kpi.label, 'vf-auto-kpi-label'),
        el('strong', kpi.value, `vf-auto-kpi-value${kpi.tone ? ` ${kpi.tone}` : ''}`),
        el('span', kpi.hint, 'vf-auto-kpi-hint'),
      )
      kpis.append(kpiCell)
    }

    // 3. Sleek Flat Starter Templates Strip
    const templatesSection = el('section', undefined, 'vf-auto-section')
    templatesSection.setAttribute('aria-label', 'Starter automation templates')
    markFocusContainer(templatesSection, 'templates-section')
    const templatesHead = el('div', undefined, 'vf-auto-section-head')
    const templatesHeadCopy = el('div')
    templatesHeadCopy.append(
      el('h2', '1-Click Starter Templates'),
      el('p', 'Activate proven security and code-review pipelines immediately or prefill them into the rule builder.'),
    )
    templatesHead.append(templatesHeadCopy)

    const templatesStrip = el('div', undefined, 'vf-ds-card vf-auto-templates-strip')
    for (const tpl of AUTOMATION_STARTER_TEMPLATES) {
      const item = el('article', undefined, 'vf-auto-template-item')
      item.dataset.templateCard = tpl.id

      const head = el('div', undefined, 'vf-auto-template-head')
      head.append(
        el('h3', tpl.name, 'vf-auto-template-title'),
        buildCompactPipelineText(tpl.trigger, tpl.action),
        el('p', tpl.description, 'vf-auto-template-desc'),
      )

      const actions = el('div', undefined, 'vf-auto-template-actions')
      const isCreatingThis = creatingTemplateId === tpl.id
      const createBtn = el(
        'button',
        isCreatingThis ? 'Creating…' : 'Use template',
        'vf-auto-btn vf-auto-btn-sm vf-auto-btn-outline',
      ) as HTMLButtonElement
      createBtn.type = 'button'
      createBtn.dataset.templateCreate = tpl.id
      createBtn.dataset.focusKey = `template-create-${tpl.id}`
      createBtn.dataset.focusFallback = 'templates-section'
      createBtn.disabled = creatingTemplateId !== null
      createBtn.addEventListener(
        'click',
        () => {
          void createRuleFromPayload(
            {
              name: tpl.name,
              trigger: tpl.trigger,
              repo_pattern: tpl.repo_pattern,
              action: tpl.action,
              severity_min: tpl.severity_min,
              enabled: tpl.enabled,
            },
            { kind: 'template', templateId: tpl.id },
          )
        },
        { signal: rSignal },
      )

      const prefillBtn = el(
        'button',
        'Prefill Form',
        'vf-auto-btn vf-auto-btn-sm vf-auto-btn-ghost',
      ) as HTMLButtonElement
      prefillBtn.type = 'button'
      prefillBtn.disabled = savingForm
      prefillBtn.dataset.templatePrefill = tpl.id
      prefillBtn.dataset.focusKey = `template-prefill-${tpl.id}`
      prefillBtn.dataset.focusFallback = 'templates-section'
      prefillBtn.addEventListener(
        'click',
        () => {
          if (savingForm) return
          editingRuleId = null
          formOpen = true
          formDirty = true
          formDraft.name = tpl.name
          formDraft.trigger = tpl.trigger
          formDraft.repo_pattern = tpl.repo_pattern
          formDraft.action = tpl.action
          formDraft.severity_min = tpl.severity_min
          formFeedback = {
            tone: 'ok',
            message: `Prefilled "${tpl.name}" in the rule builder below.`,
          }
          pendingFocusKey = 'create-name'
          shouldScrollForm = true
          renderPage()
        },
        { signal: rSignal },
      )

      actions.append(createBtn, prefillBtn)
      item.append(head, actions)
      templatesStrip.append(item)
    }

    templatesSection.append(
      templatesHead,
      buildFeedbackBanner(templateFeedback, 'templates'),
      templatesStrip,
    )

    // 4. Toggleable Full-Width Create / Edit Automation Form Panel (directly above Rules list)
    const isEditing = editingRuleId !== null
    const editingBusy = editingRuleId ? isRuleBusy(editingRuleId) : false

    const createPanel = el('section', undefined, 'vf-ds-card vf-auto-form-panel')
    createPanel.setAttribute('aria-label', isEditing ? 'Edit automation rule' : 'Create automation rule')
    createPanel.dataset.automationsFormPanel = 'true'
    createPanel.hidden = !formOpen
    markFocusContainer(createPanel, 'create-section')

    const createHead = el('div', undefined, 'vf-auto-form-head')
    const createHeadCopy = el('div')
    createHeadCopy.append(
      el('h2', isEditing ? 'Edit Automation Rule' : 'New Automation Rule'),
      el(
        'p',
        isEditing
          ? 'Update the trigger, repository scope, action, or severity threshold for this rule.'
          : 'Define a trigger, repository scope, action, and minimum finding severity.',
      ),
    )

    const closeFormBtn = el(
      'button',
      'Close',
      'vf-auto-btn vf-auto-btn-ghost',
    ) as HTMLButtonElement
    closeFormBtn.type = 'button'
    closeFormBtn.disabled = savingForm
    closeFormBtn.dataset.focusKey = 'create-close'
    closeFormBtn.dataset.focusFallback = 'automations-root'
    closeFormBtn.setAttribute('aria-label', 'Close automation rule form')
    closeFormBtn.addEventListener(
      'click',
      () => {
        if (savingForm) return
        resetFormDraft()
        formOpen = false
        formFeedback = null
        pendingFocusKey = 'auto-new-rule'
        renderPage()
      },
      { signal: rSignal },
    )
    createHead.append(createHeadCopy, closeFormBtn)

    const form = el('form', undefined, 'vf-auto-form') as HTMLFormElement
    form.noValidate = true

    const formGrid = el('div', undefined, 'vf-auto-form-grid')

    // Name + Repo Pattern side-by-side in roomy 2-column grid
    const nameField = el('div', undefined, 'vf-auto-field')
    const nameLabel = el('label', 'Rule Name') as HTMLLabelElement
    nameLabel.htmlFor = 'vf-auto-name'
    const nameInput = el('input', undefined, 'vf-auto-input') as HTMLInputElement
    nameInput.id = 'vf-auto-name'
    nameInput.name = 'name'
    nameInput.type = 'text'
    nameInput.placeholder = 'e.g. Block merge on critical secrets'
    nameInput.value = formDraft.name
    nameInput.disabled = savingForm
    nameInput.dataset.focusKey = 'create-name'
    nameInput.dataset.focusFallback = 'create-section'
    nameInput.addEventListener(
      'input',
      () => {
        formDraft.name = nameInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    nameField.append(nameLabel, nameInput)

    // Repo pattern input
    const repoField = el('div', undefined, 'vf-auto-field')
    const repoLabel = el('label', 'Repository Pattern') as HTMLLabelElement
    repoLabel.htmlFor = 'vf-auto-repo-pattern'
    const repoInput = el('input', undefined, 'vf-auto-input is-mono') as HTMLInputElement
    repoInput.id = 'vf-auto-repo-pattern'
    repoInput.name = 'repo_pattern'
    repoInput.type = 'text'
    repoInput.placeholder = '* or veriforgeai/*'
    repoInput.value = formDraft.repo_pattern
    repoInput.disabled = savingForm
    repoInput.dataset.focusKey = 'create-repo-pattern'
    repoInput.dataset.focusFallback = 'create-section'
    repoInput.addEventListener(
      'input',
      () => {
        formDraft.repo_pattern = repoInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    repoField.append(repoLabel, repoInput)

    // Trigger select
    const triggerField = el('div', undefined, 'vf-auto-field')
    const triggerLabel = el('label', 'Trigger Event') as HTMLLabelElement
    triggerLabel.htmlFor = 'vf-auto-trigger'
    const triggerSelect = buildSelect(
      'vf-auto-trigger',
      'trigger',
      'create-trigger',
      'create-section',
      TRIGGER_OPTIONS,
      TRIGGER_LABELS,
      formDraft.trigger,
      (val) => {
        formDraft.trigger = val
        formDirty = true
      },
      rSignal,
    )
    triggerSelect.disabled = savingForm
    triggerField.append(triggerLabel, triggerSelect)

    // Action select
    const actionField = el('div', undefined, 'vf-auto-field')
    const actionLabel = el('label', 'Action') as HTMLLabelElement
    actionLabel.htmlFor = 'vf-auto-action'
    const actionSelect = buildSelect(
      'vf-auto-action',
      'action',
      'create-action',
      'create-section',
      ACTION_OPTIONS,
      ACTION_LABELS,
      formDraft.action,
      (val) => {
        formDraft.action = val
        formDirty = true
      },
      rSignal,
    )
    actionSelect.disabled = savingForm
    actionField.append(actionLabel, actionSelect)

    // Severity minimum select
    const severityField = el('div', undefined, 'vf-auto-field')
    const severityLabel = el('label', 'Minimum Severity') as HTMLLabelElement
    severityLabel.htmlFor = 'vf-auto-severity'
    const severitySelect = buildSelect(
      'vf-auto-severity',
      'severity_min',
      'create-severity',
      'create-section',
      SEVERITY_OPTIONS,
      SEVERITY_LABELS,
      formDraft.severity_min,
      (val) => {
        formDraft.severity_min = val
        formDirty = true
      },
      rSignal,
    )
    severitySelect.disabled = savingForm
    severityField.append(severityLabel, severitySelect)

    formGrid.append(nameField, repoField, triggerField, actionField, severityField)

    const formActions = el('div', undefined, 'vf-auto-form-actions')
    const formBtnGroup = el('div', undefined, 'vf-auto-form-btns')

    const cancelBtn = el(
      'button',
      isEditing ? 'Cancel Edit' : 'Cancel',
      'vf-auto-btn',
    ) as HTMLButtonElement
    cancelBtn.type = 'button'
    cancelBtn.disabled = savingForm
    cancelBtn.dataset.focusKey = 'create-cancel'
    cancelBtn.dataset.focusFallback = 'automations-root'
    cancelBtn.addEventListener(
      'click',
      () => {
        if (savingForm) return
        resetFormDraft()
        formOpen = false
        formFeedback = null
        pendingFocusKey = 'auto-new-rule'
        renderPage()
      },
      { signal: rSignal },
    )

    const submitLabel = savingForm
      ? isEditing
        ? 'Saving…'
        : 'Creating…'
      : isEditing
        ? 'Save Changes'
        : 'Create Automation Rule'
    const submitBtn = el(
      'button',
      submitLabel,
      'vf-auto-btn vf-auto-btn-primary',
    ) as HTMLButtonElement
    submitBtn.type = 'submit'
    submitBtn.dataset.focusKey = 'create-submit'
    submitBtn.dataset.focusFallback = 'create-section'
    submitBtn.disabled = savingForm || editingBusy

    formBtnGroup.append(cancelBtn, submitBtn)
    formActions.append(
      el('span', 'Rules apply only to repositories in your workspace.', 'vf-auto-form-hint'),
      formBtnGroup,
    )

    form.append(formGrid, buildFeedbackBanner(formFeedback, 'create-form'), formActions)
    form.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        if (savingForm) return

        const name = nameInput.value.trim()
        const rawPattern = repoInput.value.trim()
        const trigger = triggerSelect.value
        const action = actionSelect.value
        const severityMin = severitySelect.value

        formDraft.name = nameInput.value
        formDraft.repo_pattern = repoInput.value

        const nameCodePoints = Array.from(name).length
        if (nameCodePoints < 2 || nameCodePoints > 100) {
          formFeedback = {
            tone: 'error',
            message: 'Rule name must be between 2 and 100 characters.',
          }
          renderPage()
          return
        }
        if (!isValidRepoPattern(rawPattern)) {
          formFeedback = {
            tone: 'error',
            message: 'Enter a valid repository pattern such as * or veriforgeai/*.',
          }
          renderPage()
          return
        }
        if (!isValidTrigger(trigger) || !isValidAction(action) || !isValidSeverity(severityMin)) {
          formFeedback = {
            tone: 'error',
            message: 'Select a valid trigger, action, and severity threshold.',
          }
          renderPage()
          return
        }

        formDraft.trigger = trigger
        formDraft.action = action
        formDraft.severity_min = severityMin

        const targetEditId = editingRuleId
        if (targetEditId) {
          void updateRuleFromForm(targetEditId, {
            name,
            trigger,
            repo_pattern: rawPattern,
            action,
            severity_min: severityMin,
          })
        } else {
          void createRuleFromPayload(
            {
              name,
              trigger,
              repo_pattern: rawPattern,
              action,
              severity_min: severityMin,
              enabled: true,
            },
            { kind: 'form' },
          )
        }
      },
      { signal: rSignal },
    )

    createPanel.append(createHead, form)

    // 5. Full-Width Flat Hairline Active Rules List
    const rulesSection = el('section', undefined, 'vf-auto-section')
    rulesSection.setAttribute('aria-label', 'Active automation rules')
    markFocusContainer(rulesSection, 'rules-section')
    const rulesHead = el('div', undefined, 'vf-auto-section-head')
    const rulesHeadCopy = el('div')
    rulesHeadCopy.append(
      el('h2', 'Active Rules'),
      el('p', 'Toggle rules live, run dry-run simulations against recent workspace activity, edit conditions, or remove obsolete workflows.'),
    )
    rulesHead.append(
      rulesHeadCopy,
      el('span', `${rules.length} ${rules.length === 1 ? 'rule' : 'rules'}`, 'vf-auto-count-meta'),
    )

    let rulesContent: HTMLElement
    if (rules.length === 0) {
      rulesContent = el(
        'div',
        'No automation rules configured yet. Activate a starter template above or click "+ New Automation" to begin.',
        'vf-ds-card vf-auto-empty',
      )
    } else {
      const tableWrap = el('div', undefined, 'vf-ds-table-wrap vf-auto-table-wrap')
      const table = el('table', undefined, 'vf-ds-table vf-auto-table')
      const thead = el('thead')
      const headRow = el('tr')
      for (const col of ['Rule', 'Pipeline', 'Scope & Stats', 'Actions']) {
        headRow.append(el('th', col))
      }
      thead.append(headRow)
      const tbody = el('tbody', undefined, 'vf-auto-rules-list')
      for (const rule of rules) {
        tbody.append(buildRuleRow(rule, rSignal))
      }
      table.append(thead, tbody)
      tableWrap.append(table)
      rulesContent = tableWrap
    }

    rulesSection.append(
      rulesHead,
      buildFeedbackBanner(rulesFeedback, 'rules'),
      rulesContent,
    )

    // 6. Recent Dry-Run / Execution History Bordered Flat Table
    const historySection = el('section', undefined, 'vf-auto-section')
    historySection.setAttribute('aria-label', 'Execution history log')
    const historyHead = el('div', undefined, 'vf-auto-section-head')
    const historyHeadCopy = el('div')
    historyHeadCopy.append(
      el('h2', 'Execution History'),
      el('p', 'Recent live and dry-run evaluations recorded for your automation rules.'),
    )
    historyHead.append(
      historyHeadCopy,
      el('span', `${runs.length} ${runs.length === 1 ? 'run' : 'runs'}`, 'vf-auto-count-meta'),
    )

    if (runs.length === 0) {
      historySection.append(
        historyHead,
        el(
          'div',
          'No executions recorded yet. Click "Test" on any rule to verify its matching logic immediately.',
          'vf-ds-card vf-auto-empty',
        ),
      )
    } else {
      const runsTableWrap = el('div', undefined, 'vf-ds-table-wrap vf-auto-runs-wrap')
      const runsTable = el('table', undefined, 'vf-ds-table vf-auto-runs-table')
      runsTable.setAttribute('aria-label', 'Automation execution history')

      const runsThead = el('thead')
      const runsHeadRow = el('tr')
      for (const col of ['Status', 'Rule & Trigger', 'Summary', 'Matched', 'Executed']) {
        runsHeadRow.append(el('th', col))
      }
      runsThead.append(runsHeadRow)

      const runsTbody = el('tbody', undefined, 'vf-auto-runs-list')
      for (const run of runs) {
        const runRow = el('tr', undefined, 'vf-auto-run-row')
        runRow.dataset.runId = run.id

        const statusCell = el('td')
        statusCell.append(el('span', RUN_STATUS_LABELS[run.status], runStatusClass(run.status)))

        const ruleCell = el('td')
        const ruleCellWrap = el('div', undefined, 'vf-auto-run-title-line')
        ruleCellWrap.append(
          el('strong', run.rule_name, 'vf-auto-run-rule'),
          el('span', TRIGGER_LABELS[run.trigger], 'vf-auto-run-trigger'),
        )
        ruleCell.append(ruleCellWrap)

        const summaryCell = el('td')
        summaryCell.append(el('p', run.summary || '—', 'vf-auto-run-summary'))

        const matchedCell = el('td', `${run.matched_count} matched`, 'vf-auto-run-matched')
        const timeCell = el('td', formatDate(run.executed_at), 'vf-auto-run-time')

        runRow.append(statusCell, ruleCell, summaryCell, matchedCell, timeCell)
        runsTbody.append(runRow)
      }

      runsTable.append(runsThead, runsTbody)
      runsTableWrap.append(runsTable)
      historySection.append(historyHead, runsTableWrap)
    }

    root.append(header, kpis, templatesSection, createPanel, rulesSection, historySection)
    container.replaceChildren(root)

    if (pendingFocusKey) {
      const focusKey = pendingFocusKey
      const doScroll = shouldScrollForm
      pendingFocusKey = null
      shouldScrollForm = false
      const target = findFocusableByKeyOrId(container, { focusKey })
      if (isFocusableTarget(target)) {
        target.focus({ preventScroll: !doScroll })
      } else {
        restoreActiveFocus(container, focusSnapshot)
      }
      if (doScroll && typeof createPanel.scrollIntoView === 'function') {
        createPanel.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
      }
    } else {
      restoreActiveFocus(container, focusSnapshot)
    }
  }

  async function loadAutomations(silent: boolean): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++loadEpoch
    inFlightLoadEpoch = requestEpoch
    if (silent && loaded) {
      refreshing = true
      loading = false
      renderPage()
    } else {
      loading = true
      refreshing = false
      renderLoading()
    }

    try {
      const raw = await requestAutomationsJson(
        fetchImpl,
        '/v1/me/automations',
        { method: 'GET', signal },
        'Could not load workflow automations.',
      )
      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
          refreshing = false
        }
        return
      }
      const payload = parseAutomationsPayload(raw)
      inFlightLoadEpoch = null
      loading = false
      refreshing = false
      rules = [...payload.rules]
      runs = [...payload.runs]
      const validIds = new Set(rules.map((r) => r.id))
      for (const ruleId of latestTestByRuleId.keys()) {
        if (!validIds.has(ruleId)) latestTestByRuleId.delete(ruleId)
      }
      if (editingRuleId) {
        const refreshed = rules.find((r) => r.id === editingRuleId)
        if (!refreshed) {
          if (formDirty) {
            editingRuleId = null
            formOpen = true
            formFeedback = {
              tone: 'ok',
              message: 'The rule you were editing is no longer present. Your unsaved draft was kept as a new rule.',
            }
          } else {
            resetFormDraft()
            formOpen = false
          }
        } else if (!formDirty) {
          syncDraftFromRule(refreshed)
        }
      }
      loaded = true
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
          refreshing = false
        }
        return
      }
      inFlightLoadEpoch = null
      loading = false
      refreshing = false
      if (!loaded) {
        renderLoadError(error)
      } else {
        rulesFeedback = {
          tone: 'error',
          message:
            error instanceof AutomationsApiError
              ? error.message
              : 'Could not refresh workflow automations.',
        }
        renderPage()
      }
    } finally {
      if (inFlightLoadEpoch === requestEpoch) {
        inFlightLoadEpoch = null
        loading = false
        refreshing = false
      }
    }
  }

  void loadAutomations(false)

  return () => {
    options.signal?.removeEventListener('abort', handleExternalAbort)
    mountController.abort()
    renderController?.abort()
  }
}
