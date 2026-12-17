// Slack integration styles are loaded statically via src/styles/slack.css in src/main.ts.

export type SlackSeverity = 'low' | 'medium' | 'high' | 'critical'

export type SlackEvents = Readonly<{
  high_critical_findings: boolean
  review_completed: boolean
  triage_escalations: boolean
  daily_digest: boolean
}>

export type SlackEventKey = keyof SlackEvents

export type SlackDeliveryStatus = 'delivered' | 'failed'

export type SlackDelivery = Readonly<{
  id: string
  event: string
  status: SlackDeliveryStatus
  http_status: number
  latency_ms: number
  message: string
  sent_at: string
}>

export type SlackConfigView = Readonly<{
  connected: boolean
  channel_name: string
  webhook_url_masked: string
  min_severity: SlackSeverity
  events: SlackEvents
  updated_at?: string
  deliveries: readonly SlackDelivery[]
}>

export type SlackTestResponse = Readonly<{
  delivery: SlackDelivery
  config: SlackConfigView
}>

export type SlackUpdatePayload = Readonly<{
  webhook_url?: string
  channel_name: string
  min_severity: SlackSeverity
  events: SlackEvents
}>

export type MountSlackPageOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export const SLACK_WEBHOOK_URL_PATTERN =
  /^https:\/\/hooks\.slack\.com\/services\/[A-Za-z0-9]+\/[A-Za-z0-9]+\/[A-Za-z0-9]+$/

const SLACK_CHANNEL_PATTERN = /^#[A-Za-z0-9][A-Za-z0-9._-]{0,79}$/

const VALID_SEVERITIES: ReadonlySet<string> = new Set(['low', 'medium', 'high', 'critical'])

export const SLACK_SEVERITY_OPTIONS: readonly Readonly<{
  value: SlackSeverity
  label: string
  badge: string
}>[] = [
  { value: 'low', label: 'Low & above', badge: 'LOW+' },
  { value: 'medium', label: 'Medium & above', badge: 'MEDIUM+' },
  { value: 'high', label: 'High & above', badge: 'HIGH+' },
  { value: 'critical', label: 'Critical only', badge: 'CRITICAL' },
]

export const SLACK_EVENT_DEFINITIONS: readonly Readonly<{
  key: SlackEventKey
  label: string
  description: string
  shortLabel: string
}>[] = [
  {
    key: 'high_critical_findings',
    label: 'High & Critical Findings',
    description: 'Instant alert whenever Veriforge verifies a high or critical vulnerability.',
    shortLabel: 'High/Critical',
  },
  {
    key: 'review_completed',
    label: 'Review Completed',
    description: 'Summary card posted when a pull request security review finishes.',
    shortLabel: 'Review Done',
  },
  {
    key: 'triage_escalations',
    label: 'Triage Escalations',
    description: 'Notify the channel when a finding is escalated or approaches its SLA.',
    shortLabel: 'Escalations',
  },
  {
    key: 'daily_digest',
    label: 'Daily Digest',
    description: 'Morning rollup of open findings, resolved fixes, and security trend metrics.',
    shortLabel: 'Daily Digest',
  },
]

export class SlackApiError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'SlackApiError'
    this.status = status
    this.code = code
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function isValidSlackWebhookUrl(value: string): boolean {
  const trimmed = value.trim()
  if (!SLACK_WEBHOOK_URL_PATTERN.test(trimmed)) return false
  try {
    const parsed = new URL(trimmed)
    return (
      parsed.protocol === 'https:' &&
      parsed.hostname === 'hooks.slack.com' &&
      parsed.port === '' &&
      parsed.username === '' &&
      parsed.password === '' &&
      parsed.search === '' &&
      parsed.hash === ''
    )
  } catch {
    return false
  }
}

export function normalizeSlackChannelName(value: string): string {
  const trimmed = value.trim()
  if (!trimmed) return ''
  return trimmed.startsWith('#') ? trimmed : `#${trimmed}`
}

export function isValidSlackChannelName(value: string): boolean {
  const normalized = normalizeSlackChannelName(value)
  return SLACK_CHANNEL_PATTERN.test(normalized)
}

export function parseSlackDelivery(raw: unknown): SlackDelivery {
  if (!isRecord(raw)) {
    throw new SlackApiError('Invalid Slack delivery entry in server response.', 502)
  }
  const { id, event, status, http_status, latency_ms, message, sent_at } = raw
  if (typeof id !== 'string' || !id.trim()) {
    throw new SlackApiError('Invalid Slack delivery id in server response.', 502)
  }
  if (typeof event !== 'string' || !event.trim()) {
    throw new SlackApiError('Invalid Slack delivery event in server response.', 502)
  }
  if (status !== 'delivered' && status !== 'failed') {
    throw new SlackApiError('Invalid Slack delivery status in server response.', 502)
  }
  if (
    typeof http_status !== 'number' ||
    !Number.isInteger(http_status) ||
    http_status < 0 ||
    http_status > 599
  ) {
    throw new SlackApiError('Invalid Slack delivery HTTP status in server response.', 502)
  }
  if (typeof latency_ms !== 'number' || !Number.isFinite(latency_ms) || latency_ms < 0) {
    throw new SlackApiError('Invalid Slack delivery latency in server response.', 502)
  }
  if (typeof message !== 'string') {
    throw new SlackApiError('Invalid Slack delivery message in server response.', 502)
  }
  if (typeof sent_at !== 'string') {
    throw new SlackApiError('Invalid Slack delivery timestamp in server response.', 502)
  }
  return {
    id: id.trim(),
    event: event.trim(),
    status,
    http_status,
    latency_ms: Math.round(latency_ms),
    message,
    sent_at,
  }
}

export function parseSlackConfigView(raw: unknown): SlackConfigView {
  if (!isRecord(raw)) {
    throw new SlackApiError('Invalid Slack configuration response from server.', 502)
  }
  const {
    connected,
    channel_name,
    webhook_url_masked,
    min_severity,
    events,
    updated_at,
    deliveries,
  } = raw

  if (typeof connected !== 'boolean') {
    throw new SlackApiError('Invalid Slack connection status in server response.', 502)
  }
  if (typeof channel_name !== 'string') {
    throw new SlackApiError('Invalid Slack channel name in server response.', 502)
  }
  if (typeof webhook_url_masked !== 'string') {
    throw new SlackApiError('Invalid Slack webhook mask in server response.', 502)
  }
  if (typeof min_severity !== 'string' || !VALID_SEVERITIES.has(min_severity)) {
    throw new SlackApiError('Invalid Slack minimum severity in server response.', 502)
  }
  if (!isRecord(events)) {
    throw new SlackApiError('Invalid Slack event subscriptions in server response.', 502)
  }
  const {
    high_critical_findings,
    review_completed,
    triage_escalations,
    daily_digest,
  } = events
  if (
    typeof high_critical_findings !== 'boolean' ||
    typeof review_completed !== 'boolean' ||
    typeof triage_escalations !== 'boolean' ||
    typeof daily_digest !== 'boolean'
  ) {
    throw new SlackApiError('Invalid Slack event flag types in server response.', 502)
  }
  if (updated_at !== undefined && typeof updated_at !== 'string') {
    throw new SlackApiError('Invalid Slack updated_at field in server response.', 502)
  }
  if (!Array.isArray(deliveries)) {
    throw new SlackApiError('Invalid Slack delivery history in server response.', 502)
  }

  const parsedDeliveries = deliveries.map((entry) => parseSlackDelivery(entry))

  return {
    connected,
    channel_name,
    webhook_url_masked,
    min_severity: min_severity as SlackSeverity,
    events: {
      high_critical_findings,
      review_completed,
      triage_escalations,
      daily_digest,
    },
    updated_at: updated_at?.trim() || undefined,
    deliveries: parsedDeliveries,
  }
}

export function parseSlackTestResponse(raw: unknown): SlackTestResponse {
  if (!isRecord(raw)) {
    throw new SlackApiError('Invalid Slack test alert response from server.', 502)
  }
  return {
    delivery: parseSlackDelivery(raw.delivery),
    config: parseSlackConfigView(raw.config),
  }
}

async function readErrorMessage(response: Response): Promise<{ message: string; code?: string }> {
  let payload: unknown = null
  try {
    payload = await response.json()
  } catch {
    // Non-JSON error body; fall back to status text below.
  }
  if (isRecord(payload)) {
    if (
      isRecord(payload.error) &&
      typeof payload.error.message === 'string' &&
      payload.error.message.trim()
    ) {
      return {
        message: payload.error.message.trim(),
        code: typeof payload.error.code === 'string' ? payload.error.code : undefined,
      }
    }
    if (typeof payload.error === 'string' && payload.error.trim()) {
      return { message: payload.error.trim() }
    }
    if (typeof payload.message === 'string' && payload.message.trim()) {
      return {
        message: payload.message.trim(),
        code: typeof payload.code === 'string' ? payload.code : undefined,
      }
    }
  }
  if (response.status === 401) {
    return {
      message: 'Sign in to configure your isolated Slack alert routing.',
      code: 'unauthorized',
    }
  }
  if (response.status === 403) {
    return {
      message: 'You do not have permission to update this Slack integration.',
      code: 'forbidden',
    }
  }
  return { message: `Slack request failed (HTTP ${response.status}).` }
}

async function slackRequest(
  path: string,
  method: 'GET' | 'PUT' | 'POST' | 'DELETE',
  options: Readonly<{
    body?: unknown
    fetchImpl?: typeof fetch
    signal: AbortSignal
  }>,
): Promise<unknown> {
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  const response = await fetchFn(path, {
    method,
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      Accept: 'application/json',
    },
    body: options.body !== undefined ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
  })
  if (!response.ok) {
    const err = await readErrorMessage(response)
    throw new SlackApiError(err.message, response.status, err.code)
  }
  try {
    return await response.json()
  } catch {
    throw new SlackApiError('Server returned malformed JSON for Slack configuration.', 502)
  }
}

function formatTimestamp(iso: string | undefined): string {
  if (!iso) return 'Just now'
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return iso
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

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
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
  if (!focusKey && !id) return null
  return { focusKey, id }
}

type WalkableEl = HTMLElement & {
  disabled?: boolean
  hidden?: boolean
  children?: ArrayLike<unknown>
}

function isHiddenNode(node: WalkableEl): boolean {
  if (node.hidden) return true
  if (typeof node.getAttribute === 'function') {
    if (node.getAttribute('aria-hidden') === 'true') return true
    if (node.getAttribute('hidden') !== null) return true
  }
  return false
}

function findFocusableBySnapshot(root: HTMLElement, snapshot: FocusSnapshot): HTMLElement | null {
  let idFallback: HTMLElement | null = null

  const walk = (node: unknown, ancestorHidden: boolean): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as WalkableEl
    const hidden = ancestorHidden || isHiddenNode(candidate)
    if (hidden) return null

    const isUsable = !candidate.disabled && typeof candidate.focus === 'function'
    if (isUsable) {
      if (snapshot.focusKey && candidate.dataset?.focusKey === snapshot.focusKey) {
        return candidate
      }
      if (!idFallback && snapshot.id && candidate.id === snapshot.id) {
        idFallback = candidate
      }
    }

    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i], hidden)
        if (hit) return hit
      }
    }
    return null
  }

  return walk(root, false) ?? idFallback
}

function findFallbackHeading(root: HTMLElement): HTMLElement | null {
  let h2Fallback: HTMLElement | null = null

  const walk = (node: unknown, ancestorHidden: boolean): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as WalkableEl
    const hidden = ancestorHidden || isHiddenNode(candidate)
    if (hidden) return null

    const tag = typeof candidate.tagName === 'string' ? candidate.tagName.toUpperCase() : ''
    if (tag === 'H1' && typeof candidate.focus === 'function') {
      return candidate
    }
    if (!h2Fallback && tag === 'H2' && typeof candidate.focus === 'function') {
      h2Fallback = candidate
    }

    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i], hidden)
        if (hit) return hit
      }
    }
    return null
  }

  return walk(root, false) ?? h2Fallback
}

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return
  const target = findFocusableBySnapshot(root, snapshot) ?? findFallbackHeading(root)
  if (target && typeof target.focus === 'function') {
    target.focus({ preventScroll: true })
  }
}

type DraftState = {
  webhookUrl: string
  channelName: string
  minSeverity: SlackSeverity
  events: {
    high_critical_findings: boolean
    review_completed: boolean
    triage_escalations: boolean
    daily_digest: boolean
  }
}

type FeedbackBanner = Readonly<{
  tone: 'ok' | 'error'
  message: string
}>

type MutationAction = 'save' | 'test' | 'disconnect' | null

function previewSampleForSeverity(severity: SlackSeverity): Readonly<{
  badge: string
  headline: string
  summary: string
  repository: string
  location: string
}> {
  switch (severity) {
    case 'critical':
      return {
        badge: 'CRITICAL',
        headline: 'SQL Injection in checkout query builder · PR #891',
        summary:
          'User-controlled order filter is interpolated directly into a raw SQL clause. Verified via deterministic exploit harness.',
        repository: 'acme-payments/checkout-api',
        location: 'src/orders/search.ts · line 142',
      }
    case 'high':
      return {
        badge: 'HIGH',
        headline: 'SSRF bypass on webhook target validation · PR #412',
        summary:
          'Outbound HTTP client follows redirects into link-local metadata endpoints when hostname checks run before redirect resolution.',
        repository: 'acme-core/webhook-dispatcher',
        location: 'services/hooks/deliver.go · line 88',
      }
    case 'medium':
      return {
        badge: 'MEDIUM',
        headline: 'Missing rate limit on OAuth token exchange · PR #308',
        summary:
          'Session refresh endpoint lacks per-subject throttling, allowing unbounded replay pressure under valid client credentials.',
        repository: 'acme-auth/identity-gateway',
        location: 'internal/auth/refresh.go · line 61',
      }
    case 'low':
      return {
        badge: 'LOW',
        headline: 'Over-scoped read/write token in PR lint job · PR #214',
        summary:
          'Workflow requests repository write permissions even though static verification only reads diff context.',
        repository: 'acme-infra/ci-pipelines',
        location: '.github/workflows/verify.yml · line 24',
      }
  }
}

function severityThresholdBadge(severity: SlackSeverity): string {
  const found = SLACK_SEVERITY_OPTIONS.find((opt) => opt.value === severity)
  return found ? `Min severity: ${found.badge}` : 'Min severity: HIGH+'
}

function buildBlockKitPreviewContent(draft: DraftState, connected: boolean): HTMLElement {
  const sample = previewSampleForSeverity(draft.minSeverity)
  const displayChannel = normalizeSlackChannelName(draft.channelName) || '#security-alerts'
  const activeCount = SLACK_EVENT_DEFINITIONS.filter((def) => draft.events[def.key]).length

  const surface = el('div', undefined, 'vf-slack-preview-surface')
  surface.dataset.slackPreview = 'true'

  const chrome = el('div', undefined, 'vf-slack-preview-chrome')
  const channelLabel = el('span', displayChannel, 'vf-slack-preview-channel')
  channelLabel.dataset.slackPreviewChannel = 'true'
  const thresholdPill = el(
    'span',
    severityThresholdBadge(draft.minSeverity),
    `vf-slack-preview-threshold is-${draft.minSeverity}`,
  )
  thresholdPill.dataset.slackPreviewSeverity = draft.minSeverity
  chrome.append(channelLabel, thresholdPill)

  const body = el('div', undefined, 'vf-slack-preview-body')

  const botHead = el('div', undefined, 'vf-slack-bot-head')
  botHead.append(el('div', 'VF', 'vf-slack-bot-avatar'))
  const botMeta = el('div', undefined, 'vf-slack-bot-meta')
  botMeta.append(
    el('span', 'Veriforge', 'vf-slack-bot-name'),
    el('span', 'APP', 'vf-slack-app-tag'),
    el('span', connected ? 'Live channel route' : 'Preview mode', 'vf-slack-bot-time'),
  )
  botHead.append(botMeta)

  const card = el('div', undefined, `vf-slack-blockkit-card is-${draft.minSeverity}`)
  const titleRow = el('div', undefined, 'vf-slack-bk-title-row')
  titleRow.append(
    el('span', sample.badge, `vf-slack-preview-threshold is-${draft.minSeverity}`),
    el('h3', sample.headline, 'vf-slack-bk-title'),
  )
  const summary = el('p', sample.summary, 'vf-slack-bk-summary')

  const fields = el('div', undefined, 'vf-slack-bk-fields')
  const fieldItems: readonly Readonly<[string, string]>[] = [
    ['Repository', sample.repository],
    ['Location', sample.location],
    ['Verification', 'Sandbox Verified'],
    ['Routing', `${activeCount} of ${SLACK_EVENT_DEFINITIONS.length} events active`],
  ]
  for (const [label, value] of fieldItems) {
    const field = el('div', undefined, 'vf-slack-bk-field')
    field.append(
      el('span', label, 'vf-slack-bk-field-label'),
      el('span', value, 'vf-slack-bk-field-value'),
    )
    fields.append(field)
  }

  const actions = el('div', undefined, 'vf-slack-bk-actions')
  actions.append(
    el('span', 'Inspect Finding', 'vf-slack-bk-chip is-emerald'),
    el('span', 'Acknowledge', 'vf-slack-bk-chip'),
    el('span', 'Assign Triage', 'vf-slack-bk-chip'),
  )

  const footer = el(
    'div',
    `Veriforge Alert Engine · Routing to ${displayChannel}`,
    'vf-slack-bk-footer',
  )

  card.append(titleRow, summary, fields, actions, footer)

  const subs = el('div', undefined, 'vf-slack-preview-subs')
  for (const def of SLACK_EVENT_DEFINITIONS) {
    const enabled = draft.events[def.key]
    subs.append(
      el(
        'span',
        enabled ? `${def.shortLabel} · ON` : `${def.shortLabel} · OFF`,
        `vf-slack-sub-pill ${enabled ? 'is-active' : 'is-muted'}`,
      ),
    )
  }

  body.append(botHead, card, subs)
  surface.append(chrome, body)
  return surface
}

function buildDeliveryRow(delivery: SlackDelivery): HTMLElement {
  const item = el('article', undefined, 'vf-slack-delivery-item')
  item.dataset.deliveryId = delivery.id
  item.dataset.deliveryStatus = delivery.status

  const main = el('div', undefined, 'vf-slack-delivery-main')
  const head = el('div', undefined, 'vf-slack-delivery-head')
  const badge = el(
    'span',
    delivery.status === 'delivered' ? 'delivered' : 'failed',
    `vf-slack-delivery-badge ${delivery.status === 'delivered' ? 'is-delivered' : 'is-failed'}`,
  )
  const eventTag = el('span', delivery.event, 'vf-slack-delivery-event')
  head.append(badge, eventTag)

  const msg = el(
    'p',
    delivery.message || 'No response details recorded.',
    'vf-slack-delivery-message',
  )
  main.append(head, msg)

  const metrics = el('div', undefined, 'vf-slack-delivery-metrics')
  metrics.append(
    el('span', `HTTP ${delivery.http_status}`, 'vf-slack-metric-chip'),
    el('span', `${delivery.latency_ms} ms`, 'vf-slack-metric-chip'),
    el('span', formatTimestamp(delivery.sent_at), 'vf-slack-metric-chip'),
  )

  item.append(main, metrics)
  return item
}

export function mountSlackPage(
  container: HTMLElement,
  options: MountSlackPageOptions = {},
): () => void {
  const controller = new AbortController()
  const { signal } = controller

  const externalSignal = options.signal
  const onExternalAbort = (): void => {
    controller.abort()
  }
  if (externalSignal) {
    if (externalSignal.aborted) {
      controller.abort()
      return () => {}
    }
    externalSignal.addEventListener('abort', onExternalAbort, { once: true })
  }

  let config: SlackConfigView | null = null
  let loadEpoch = 0
  let busyAction: MutationAction = null
  let refreshing = false
  let draftDirty = false
  let feedback: FeedbackBanner | null = null
  let webhookError: string | null = null
  let channelError: string | null = null
  let renderController: AbortController | null = null
  let previewHost: HTMLElement | null = null

  const draft: DraftState = {
    webhookUrl: '',
    channelName: '#security-alerts',
    minSeverity: 'high',
    events: {
      high_critical_findings: true,
      review_completed: true,
      triage_escalations: true,
      daily_digest: false,
    },
  }

  // Register a single mount-level abort listener so re-renders never accumulate listeners.
  signal.addEventListener(
    'abort',
    () => {
      renderController?.abort()
    },
    { once: true },
  )

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function syncDraftFromConfig(next: SlackConfigView): void {
    draft.webhookUrl = ''
    draft.channelName = next.channel_name.trim() || '#security-alerts'
    draft.minSeverity = next.min_severity
    draft.events = {
      high_critical_findings: next.events.high_critical_findings,
      review_completed: next.events.review_completed,
      triage_escalations: next.events.triage_escalations,
      daily_digest: next.events.daily_digest,
    }
    draftDirty = false
  }

  function updatePreviewInPlace(): void {
    if (!previewHost || !config || signal.aborted) return
    previewHost.replaceChildren(buildBlockKitPreviewContent(draft, config.connected))
  }

  function renderLoading(): void {
    if (signal.aborted) return
    resetRenderListeners()
    previewHost = null
    const root = el('div', undefined, 'vf-slack-root')
    const card = el('section', undefined, 'vf-slack-card')
    const head = el('div', undefined, 'vf-slack-card-head')
    const copy = el('div', undefined, 'vf-slack-card-head-copy')
    copy.append(
      el('h2', 'Loading Slack Bot & Alert Routing…'),
      el('p', 'Fetching your isolated Slack webhook configuration and recent delivery telemetry.'),
    )
    head.append(copy)
    card.append(head)
    root.append(card)
    container.replaceChildren(root)
  }

  function renderLoadError(error: unknown): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()
    previewHost = null

    const root = el('div', undefined, 'vf-slack-root')
    const card = el('section', undefined, 'vf-slack-card')
    const head = el('div', undefined, 'vf-slack-card-head')
    const copy = el('div', undefined, 'vf-slack-card-head-copy')
    const message =
      error instanceof SlackApiError
        ? error.message
        : 'Could not load your Slack integration settings right now.'
    const errTitle = el('h2', 'Unable to load Slack alert routing')
    errTitle.tabIndex = -1
    errTitle.setAttribute('tabindex', '-1')
    errTitle.dataset.focusKey = 'slack-error-title'
    copy.append(errTitle, el('p', message))

    const actions = el('div', undefined, 'vf-slack-actions')
    const retryBtn = el('button', 'Try again', 'vf-slack-btn vf-slack-btn-primary') as HTMLButtonElement
    retryBtn.type = 'button'
    retryBtn.dataset.slackAction = 'retry'
    retryBtn.dataset.focusKey = 'slack-retry'
    retryBtn.addEventListener('click', () => void loadConfig(), { signal: rSignal })
    actions.append(retryBtn)

    if (error instanceof SlackApiError && error.status === 401 && options.onNavigate) {
      const signInBtn = el('button', 'Sign in', 'vf-slack-btn') as HTMLButtonElement
      signInBtn.type = 'button'
      signInBtn.dataset.slackAction = 'signin'
      signInBtn.dataset.focusKey = 'slack-signin'
      signInBtn.addEventListener(
        'click',
        () => {
          options.onNavigate?.('/login?next=%2Fslack')
        },
        { signal: rSignal },
      )
      actions.append(signInBtn)
    }

    head.append(copy, actions)
    card.append(head)
    root.append(card)
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  function renderPage(): void {
    if (!config || signal.aborted) return
    const currentConfig = config
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-slack-root')
    const isMutating = busyAction !== null

    // 1. Header with live status badge
    const header = el('header', undefined, 'vf-slack-header')
    const headerCopy = el('div', undefined, 'vf-slack-header-copy')

    const kickerRow = el('div', undefined, 'vf-slack-kicker-row')
    const kicker = el('span', undefined, 'vf-slack-kicker')
    kicker.append(
      el('span', undefined, 'vf-slack-kicker-dot'),
      el('span', 'Isolated Per-User Routing'),
    )
    kickerRow.append(kicker)
    if (currentConfig.updated_at) {
      kickerRow.append(
        el('span', `Updated ${formatTimestamp(currentConfig.updated_at)}`, 'vf-slack-updated-meta'),
      )
    }

    const pageHeading = el('h1', 'Slack Bot & Alert Routing')
    pageHeading.tabIndex = -1
    pageHeading.setAttribute('tabindex', '-1')
    pageHeading.dataset.focusKey = 'slack-page-title'

    headerCopy.append(
      kickerRow,
      pageHeading,
      el(
        'p',
        'Route verified security findings, pull request reviews, and triage escalations directly to your Slack workspace with real-time delivery telemetry.',
        'vf-slack-subtitle',
      ),
    )

    const headerStatus = el('div', undefined, 'vf-slack-header-status')
    const channelBadgeName = currentConfig.channel_name.trim() || '#security-alerts'
    const statusBadge = el(
      'span',
      undefined,
      `vf-slack-status-badge ${currentConfig.connected ? 'is-connected' : 'is-disconnected'}`,
    )
    statusBadge.dataset.slackStatus = currentConfig.connected ? 'connected' : 'disconnected'
    statusBadge.append(
      el('span', undefined, 'vf-slack-status-dot'),
      el('span', currentConfig.connected ? `Connected · ${channelBadgeName}` : 'Not Connected'),
    )

    const refreshBtn = el(
      'button',
      refreshing ? 'Refreshing…' : 'Refresh',
      'vf-slack-btn vf-slack-btn-ghost',
    ) as HTMLButtonElement
    refreshBtn.type = 'button'
    refreshBtn.dataset.slackAction = 'refresh'
    refreshBtn.dataset.focusKey = 'slack-refresh'
    refreshBtn.disabled = refreshing || isMutating
    refreshBtn.addEventListener(
      'click',
      () => {
        void loadConfig(true)
      },
      { signal: rSignal },
    )

    headerStatus.append(statusBadge, refreshBtn)
    header.append(headerCopy, headerStatus)

    // 2. Main hairline split (Webhook Configuration + Live Block Kit Preview)
    const grid = el('div', undefined, 'vf-slack-grid')

    // 2a. Webhook Configuration Section
    const configCard = el('section', undefined, 'vf-slack-card vf-slack-config-col')
    const configHead = el('div', undefined, 'vf-slack-card-head')
    const configHeadCopy = el('div', undefined, 'vf-slack-card-head-copy')
    configHeadCopy.append(
      el('h2', 'Webhook Configuration'),
      el(
        'p',
        'Connect an Incoming Webhook from your Slack workspace and choose which security events trigger alerts.',
      ),
    )
    configHead.append(configHeadCopy)

    const form = el('form', undefined, 'vf-slack-form') as HTMLFormElement
    form.noValidate = true
    form.dataset.slackForm = 'config'

    // Incoming Webhook URL hairline row
    const webhookField = el('div', undefined, 'vf-slack-field vf-slack-config-row')
    const webhookLabel = el('label', 'Incoming Webhook URL') as HTMLLabelElement
    webhookLabel.htmlFor = 'vf-slack-webhook-url'

    const webhookInput = el(
      'input',
      undefined,
      `vf-slack-input is-mono${webhookError ? ' is-invalid' : ''}`,
    ) as HTMLInputElement
    webhookInput.id = 'vf-slack-webhook-url'
    webhookInput.name = 'webhook_url'
    webhookInput.type = 'url'
    webhookInput.placeholder = 'https://hooks.slack.com/services/T000/B000/XXXX'
    webhookInput.autocomplete = 'off'
    webhookInput.spellcheck = false
    webhookInput.value = draft.webhookUrl
    webhookInput.disabled = isMutating
    webhookInput.dataset.focusKey = 'slack-webhook-url'
    if (webhookError) {
      webhookInput.setAttribute('aria-invalid', 'true')
    }

    const maskedHint = el('div', undefined, 'vf-slack-masked-hint')
    maskedHint.dataset.slackMaskedHint = 'true'
    const hasMaskedSecret =
      currentConfig.connected && Boolean(currentConfig.webhook_url_masked.trim())
    maskedHint.hidden = !hasMaskedSecret
    if (hasMaskedSecret) {
      maskedHint.textContent = `Saved webhook: ${currentConfig.webhook_url_masked} — leave blank to update settings without re-pasting your secret.`
    }

    const webhookErrEl = el('div', webhookError ?? '', 'vf-slack-field-error')
    webhookErrEl.dataset.slackWebhookError = 'true'
    webhookErrEl.setAttribute('role', 'alert')
    webhookErrEl.setAttribute('aria-live', 'assertive')
    webhookErrEl.hidden = !webhookError

    webhookInput.addEventListener(
      'input',
      () => {
        draft.webhookUrl = webhookInput.value
        draftDirty = true
        if (webhookError) {
          webhookError = null
          webhookErrEl.textContent = ''
          webhookErrEl.hidden = true
          webhookInput.className = 'vf-slack-input is-mono'
          webhookInput.removeAttribute('aria-invalid')
        }
      },
      { signal: rSignal },
    )

    webhookField.append(webhookLabel, webhookInput, maskedHint, webhookErrEl)

    // Channel Name + Minimum Severity hairline row
    const channelSeverityRow = el('div', undefined, 'vf-slack-field-row vf-slack-config-row')

    const channelField = el('div', undefined, 'vf-slack-field')
    const channelLabel = el('label', 'Target Channel Name') as HTMLLabelElement
    channelLabel.htmlFor = 'vf-slack-channel-name'
    const channelInput = el(
      'input',
      undefined,
      `vf-slack-input${channelError ? ' is-invalid' : ''}`,
    ) as HTMLInputElement
    channelInput.id = 'vf-slack-channel-name'
    channelInput.name = 'channel_name'
    channelInput.type = 'text'
    channelInput.placeholder = '#security-alerts'
    channelInput.value = draft.channelName
    channelInput.disabled = isMutating
    channelInput.dataset.focusKey = 'slack-channel-name'
    if (channelError) {
      channelInput.setAttribute('aria-invalid', 'true')
    }

    const channelErrEl = el('div', channelError ?? '', 'vf-slack-field-error')
    channelErrEl.dataset.slackChannelError = 'true'
    channelErrEl.setAttribute('role', 'alert')
    channelErrEl.setAttribute('aria-live', 'assertive')
    channelErrEl.hidden = !channelError

    channelInput.addEventListener(
      'input',
      () => {
        draft.channelName = channelInput.value
        draftDirty = true
        if (channelError) {
          channelError = null
          channelErrEl.textContent = ''
          channelErrEl.hidden = true
          channelInput.className = 'vf-slack-input'
          channelInput.removeAttribute('aria-invalid')
        }
        updatePreviewInPlace()
      },
      { signal: rSignal },
    )
    channelField.append(channelLabel, channelInput, channelErrEl)

    const sevField = el('div', undefined, 'vf-slack-field')
    const sevLabel = el('label', 'Minimum Severity') as HTMLLabelElement
    sevLabel.htmlFor = 'vf-slack-min-severity'
    const sevSelect = el('select', undefined, 'vf-slack-select') as HTMLSelectElement
    sevSelect.id = 'vf-slack-min-severity'
    sevSelect.name = 'min_severity'
    sevSelect.disabled = isMutating
    sevSelect.dataset.focusKey = 'slack-min-severity'

    for (const opt of SLACK_SEVERITY_OPTIONS) {
      const optionEl = el('option', opt.label) as HTMLOptionElement
      optionEl.value = opt.value
      optionEl.selected = draft.minSeverity === opt.value
      sevSelect.append(optionEl)
    }
    sevSelect.value = draft.minSeverity
    sevSelect.addEventListener(
      'change',
      () => {
        if (VALID_SEVERITIES.has(sevSelect.value)) {
          draft.minSeverity = sevSelect.value as SlackSeverity
          draftDirty = true
          updatePreviewInPlace()
        }
      },
      { signal: rSignal },
    )
    sevField.append(sevLabel, sevSelect)

    channelSeverityRow.append(channelField, sevField)

    // 4 Event Subscription compact inline toggles
    const eventsFieldset = el('fieldset', undefined, 'vf-slack-events-fieldset vf-slack-config-row')
    eventsFieldset.append(el('legend', 'Event Subscriptions', 'vf-slack-events-legend'))

    for (const def of SLACK_EVENT_DEFINITIONS) {
      const row = el('label', undefined, 'vf-slack-event-row')
      const copyWrap = el('span', undefined, 'vf-slack-event-copy')
      copyWrap.append(
        el('span', def.label, 'vf-slack-event-title'),
        el('span', def.description, 'vf-slack-event-desc'),
      )

      const checkbox = el('input', undefined, 'vf-slack-event-checkbox') as HTMLInputElement
      checkbox.type = 'checkbox'
      checkbox.name = def.key
      checkbox.checked = draft.events[def.key]
      checkbox.disabled = isMutating
      checkbox.dataset.slackEvent = def.key
      checkbox.dataset.focusKey = `slack-event-${def.key}`
      checkbox.addEventListener(
        'change',
        () => {
          draft.events[def.key] = checkbox.checked
          draftDirty = true
          updatePreviewInPlace()
        },
        { signal: rSignal },
      )

      row.append(copyWrap, checkbox)
      eventsFieldset.append(row)
    }

    // Inline feedback banner
    const feedbackEl = el(
      'div',
      feedback?.message ?? '',
      `vf-slack-feedback ${feedback?.tone === 'error' ? 'is-error' : 'is-ok'}`,
    )
    feedbackEl.dataset.slackFeedback = 'true'
    const isErrorFeedback = feedback?.tone === 'error'
    feedbackEl.setAttribute('role', isErrorFeedback ? 'alert' : 'status')
    feedbackEl.setAttribute('aria-live', isErrorFeedback ? 'assertive' : 'polite')
    feedbackEl.hidden = !feedback

    // Action buttons
    const actionsRow = el('div', undefined, 'vf-slack-actions')

    const saveBtn = el(
      'button',
      busyAction === 'save' ? 'Saving…' : 'Save Slack Config',
      'vf-slack-btn vf-slack-btn-primary',
    ) as HTMLButtonElement
    saveBtn.type = 'submit'
    saveBtn.dataset.slackAction = 'save'
    saveBtn.dataset.focusKey = 'slack-save'
    saveBtn.disabled = isMutating

    const testBtn = el(
      'button',
      busyAction === 'test' ? 'Sending Test…' : 'Send Live Test Alert',
      'vf-slack-btn vf-slack-btn-amber',
    ) as HTMLButtonElement
    testBtn.type = 'button'
    testBtn.dataset.slackAction = 'test'
    testBtn.dataset.focusKey = 'slack-test'
    testBtn.disabled = isMutating || !currentConfig.connected
    testBtn.addEventListener(
      'click',
      () => {
        void handleTestAlert()
      },
      { signal: rSignal },
    )

    actionsRow.append(saveBtn, testBtn)

    if (currentConfig.connected) {
      const disconnectBtn = el(
        'button',
        busyAction === 'disconnect' ? 'Disconnecting…' : 'Disconnect',
        'vf-slack-btn vf-slack-btn-danger',
      ) as HTMLButtonElement
      disconnectBtn.type = 'button'
      disconnectBtn.dataset.slackAction = 'disconnect'
      disconnectBtn.dataset.focusKey = 'slack-disconnect'
      disconnectBtn.disabled = isMutating
      disconnectBtn.addEventListener(
        'click',
        () => {
          void handleDisconnect()
        },
        { signal: rSignal },
      )
      actionsRow.append(disconnectBtn)
    }

    form.addEventListener(
      'submit',
      (evt) => {
        evt.preventDefault()
        void handleSave()
      },
      { signal: rSignal },
    )

    form.append(webhookField, channelSeverityRow, eventsFieldset, feedbackEl, actionsRow)
    configCard.append(configHead, form)

    // 2b. Live Slack Block Kit Preview Section
    const previewCard = el('section', undefined, 'vf-slack-card vf-slack-preview-col')
    const previewHead = el('div', undefined, 'vf-slack-card-head')
    const previewHeadCopy = el('div', undefined, 'vf-slack-card-head-copy')
    previewHeadCopy.append(
      el('h2', 'Live Slack Block Kit Preview'),
      el('p', 'Visual preview of how Veriforge formats verified findings in your target channel.'),
    )
    previewHead.append(previewHeadCopy)

    const host = el('div', undefined, 'vf-slack-preview-host')
    host.append(buildBlockKitPreviewContent(draft, currentConfig.connected))
    previewHost = host
    previewCard.append(previewHead, host)

    grid.append(configCard, previewCard)

    // 3. Recent Delivery History Section
    const historyCard = el('section', undefined, 'vf-slack-card vf-slack-history-section')
    const historyHead = el('div', undefined, 'vf-slack-card-head')
    const historyHeadCopy = el('div', undefined, 'vf-slack-card-head-copy')
    historyHeadCopy.append(
      el('h2', 'Recent Delivery History'),
      el(
        'p',
        'Live webhook delivery telemetry including HTTP status codes and end-to-end latency.',
      ),
    )
    const countLabel =
      currentConfig.deliveries.length === 1
        ? '1 delivery'
        : `${currentConfig.deliveries.length} deliveries`
    historyHead.append(historyHeadCopy, el('span', countLabel, 'vf-slack-count-pill'))
    historyCard.append(historyHead)

    if (currentConfig.deliveries.length === 0) {
      historyCard.append(
        el(
          'div',
          'No Slack deliveries recorded yet. Save a verified Incoming Webhook URL and click "Send Live Test Alert" to confirm end-to-end delivery.',
          'vf-slack-empty',
        ),
      )
    } else {
      const list = el('div', undefined, 'vf-slack-delivery-list')
      list.dataset.slackDeliveryList = 'true'
      for (const delivery of currentConfig.deliveries) {
        list.append(buildDeliveryRow(delivery))
      }
      historyCard.append(list)
    }

    root.append(header, grid, historyCard)
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  async function loadConfig(silent = false): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++loadEpoch
    if (silent && config) {
      refreshing = true
      renderPage()
    } else if (!silent) {
      renderLoading()
    }
    try {
      const raw = await slackRequest('/v1/me/slack', 'GET', {
        fetchImpl: options.fetchImpl,
        signal,
      })
      const parsed = parseSlackConfigView(raw)
      if (signal.aborted || requestEpoch !== loadEpoch) return
      const shouldSyncDraft = !silent || config === null || !draftDirty
      config = parsed
      if (shouldSyncDraft) {
        syncDraftFromConfig(parsed)
      }
      refreshing = false
      renderPage()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch) return
      refreshing = false
      if (silent && config) {
        feedback = {
          tone: 'error',
          message:
            error instanceof SlackApiError
              ? error.message
              : 'Could not refresh Slack configuration.',
        }
        renderPage()
        return
      }
      renderLoadError(error)
    }
  }

  async function handleSave(): Promise<void> {
    if (!config || busyAction !== null || signal.aborted) return
    feedback = null
    webhookError = null
    channelError = null

    const trimmedWebhook = draft.webhookUrl.trim()
    if (!config.connected) {
      if (!trimmedWebhook || !isValidSlackWebhookUrl(trimmedWebhook)) {
        webhookError =
          'Enter a valid Slack Incoming Webhook URL matching https://hooks.slack.com/services/T000/B000/XXXX.'
        feedback = { tone: 'error', message: webhookError }
        renderPage()
        return
      }
    } else if (trimmedWebhook && !isValidSlackWebhookUrl(trimmedWebhook)) {
      webhookError =
        'Webhook URL must strictly match https://hooks.slack.com/services/T000/B000/XXXX (HTTPS hooks.slack.com only).'
      feedback = { tone: 'error', message: webhookError }
      renderPage()
      return
    }

    const normalizedChannel = normalizeSlackChannelName(draft.channelName)
    if (!isValidSlackChannelName(normalizedChannel)) {
      channelError =
        'Enter a valid Slack channel name such as #security-alerts (letters, numbers, ".", "_", or "-").'
      feedback = { tone: 'error', message: channelError }
      renderPage()
      return
    }

    const payload: SlackUpdatePayload = {
      ...(trimmedWebhook ? { webhook_url: trimmedWebhook } : {}),
      channel_name: normalizedChannel,
      min_severity: draft.minSeverity,
      events: {
        high_critical_findings: draft.events.high_critical_findings,
        review_completed: draft.events.review_completed,
        triage_escalations: draft.events.triage_escalations,
        daily_digest: draft.events.daily_digest,
      },
    }

    const requestEpoch = ++loadEpoch
    refreshing = false
    busyAction = 'save'
    renderPage()

    try {
      const raw = await slackRequest('/v1/me/slack', 'PUT', {
        body: payload,
        fetchImpl: options.fetchImpl,
        signal,
      })
      const updated = parseSlackConfigView(raw)
      if (signal.aborted || requestEpoch !== loadEpoch) return
      config = updated
      syncDraftFromConfig(updated)
      busyAction = null
      feedback = {
        tone: 'ok',
        message: `Slack alert routing saved for ${updated.channel_name || normalizedChannel}.`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch) return
      busyAction = null
      feedback = {
        tone: 'error',
        message:
          error instanceof SlackApiError
            ? error.message
            : 'Could not save Slack configuration. Please try again.',
      }
      renderPage()
    }
  }

  async function handleTestAlert(): Promise<void> {
    if (!config || !config.connected || busyAction !== null || signal.aborted) return
    feedback = null
    const requestEpoch = ++loadEpoch
    refreshing = false
    busyAction = 'test'
    renderPage()

    try {
      const raw = await slackRequest('/v1/me/slack/test', 'POST', {
        fetchImpl: options.fetchImpl,
        signal,
      })
      const result = parseSlackTestResponse(raw)
      if (signal.aborted || requestEpoch !== loadEpoch) return
      config = result.config
      busyAction = null
      feedback =
        result.delivery.status === 'delivered'
          ? {
              tone: 'ok',
              message: `Live test alert delivered (HTTP ${result.delivery.http_status} · ${result.delivery.latency_ms} ms).`,
            }
          : {
              tone: 'error',
              message: `Test alert failed (HTTP ${result.delivery.http_status}): ${result.delivery.message}`,
            }
      renderPage()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch) return
      busyAction = null
      feedback = {
        tone: 'error',
        message:
          error instanceof SlackApiError
            ? error.message
            : 'Could not send live test alert right now.',
      }
      renderPage()
    }
  }

  async function handleDisconnect(): Promise<void> {
    if (!config || !config.connected || busyAction !== null || signal.aborted) return
    feedback = null
    webhookError = null
    channelError = null
    const requestEpoch = ++loadEpoch
    refreshing = false
    busyAction = 'disconnect'
    renderPage()

    try {
      const raw = await slackRequest('/v1/me/slack', 'DELETE', {
        fetchImpl: options.fetchImpl,
        signal,
      })
      const updated = parseSlackConfigView(raw)
      if (signal.aborted || requestEpoch !== loadEpoch) return
      config = updated
      syncDraftFromConfig(updated)
      busyAction = null
      feedback = {
        tone: 'ok',
        message: 'Slack webhook disconnected. Alert routing is paused until you reconnect.',
      }
      renderPage()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch) return
      busyAction = null
      feedback = {
        tone: 'error',
        message:
          error instanceof SlackApiError
            ? error.message
            : 'Could not disconnect Slack integration right now.',
      }
      renderPage()
    }
  }

  void loadConfig()

  return () => {
    externalSignal?.removeEventListener('abort', onExternalAbort)
    controller.abort()
    renderController?.abort()
  }
}
