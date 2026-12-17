// Billing, usage, spend alerts & personal API keys styles are loaded statically
// via src/styles/billing.css in src/main.ts.

import {
  getCachedAuthUser,
  isAuthBootstrapped,
  setCachedAuthUser,
} from './auth-client'

export type BillingPlan = 'free' | 'pro' | 'team'

export type BillingUsage = Readonly<{
  reviews_used: number
  reviews_limit: number
  security_scans_used: number
  security_scans_limit: number
  api_keys_count: number
  api_keys_limit: number
  repositories_count: number
  repositories_limit: number
}>

export type SpendAlertConfig = Readonly<{
  enabled: boolean
  monthly_cap_usd: number
  alert_at_80_pct: boolean
  alert_email: string
}>

export type BillingInvoice = Readonly<{
  id: string
  period: string
  amount_usd: number
  status: string
  issued_at?: string
}>

export type BillingPayload = Readonly<{
  plan: BillingPlan
  plan_label: string
  monthly_price_usd: number
  usage: BillingUsage
  spend_alert: SpendAlertConfig
  invoices: readonly BillingInvoice[]
}>

export type ApiKeyScope = 'review' | 'security' | 'read'

export type ApiKeyRecord = Readonly<{
  id: string
  name: string
  prefix: string
  scopes: readonly string[]
  created_at: string
  last_used_at?: string
}>

export type CreateApiKeyResult = Readonly<{
  key: ApiKeyRecord
  secret: string
}>

export type BillingPatchPayload = Readonly<{
  plan?: BillingPlan
  spend_alert?: Readonly<{
    enabled?: boolean
    monthly_cap_usd?: number
    alert_at_80_pct?: boolean
    alert_email?: string
  }>
}>

export type MountBillingPageOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export type PlanTierDefinition = Readonly<{
  id: BillingPlan
  name: string
  priceDisplay: string
  cadenceDisplay: string
  tagline: string
  features: readonly string[]
}>

export const BILLING_PLAN_CATALOG: readonly PlanTierDefinition[] = [
  {
    id: 'free',
    name: 'Free',
    priceDisplay: '$0',
    cadenceDisplay: 'forever',
    tagline: 'Transparent starter limits for individual developers and public repositories.',
    features: [
      'Deterministic PR verification & security checks',
      'Clear monthly review and scan allowances in USD terms',
      'Personal API keys for Veriforge CLI & MCP',
    ],
  },
  {
    id: 'pro',
    name: 'Pro',
    priceDisplay: '$15',
    cadenceDisplay: '/seat/mo',
    tagline: 'Private repository coverage, expanded monthly quotas, and proactive spend controls.',
    features: [
      'Private repositories with isolated verification runs',
      'Higher monthly PR review & security scan limits',
      'Configurable USD monthly cap and 80% threshold alerts',
    ],
  },
  {
    id: 'team',
    name: 'Team',
    priceDisplay: '$49',
    cadenceDisplay: '/team/mo',
    tagline: 'High-volume team quotas, multi-repo governance, and full CLI/MCP automation.',
    features: [
      'Team-wide quotas with predictable flat monthly pricing',
      'Expanded tracked repositories and scoped personal keys',
      'Priority security scanning and spend cap safeguards',
    ],
  },
]

export const API_KEY_SCOPE_DEFINITIONS: readonly Readonly<{
  scope: ApiKeyScope
  label: string
  description: string
}>[] = [
  {
    scope: 'review',
    label: 'review',
    description: 'Trigger and fetch PR & diff reviews from CLI or MCP.',
  },
  {
    scope: 'security',
    label: 'security',
    description: 'Run sandboxed security scans and audit verification jobs.',
  },
  {
    scope: 'read',
    label: 'read',
    description: 'Read repositories, findings, and usage summaries.',
  },
]

const VALID_PLANS: ReadonlySet<string> = new Set<BillingPlan>(['free', 'pro', 'team'])
const EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/
const MAX_ERROR_CODE_POINTS = 240
const MAX_KEY_NAME_CODE_POINTS = 80
const MAX_MONTHLY_CAP_USD = 1_000_000

export class BillingApiError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'BillingApiError'
    this.status = status
    this.code = code
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function truncateCodePoints(value: string, maxLength = MAX_ERROR_CODE_POINTS): string {
  if (maxLength <= 0) return ''
  return Array.from(value).slice(0, maxLength).join('')
}

function readFiniteNonNegativeNumber(raw: unknown, fieldName: string): number {
  if (typeof raw !== 'number' || !Number.isFinite(raw) || raw < 0) {
    throw new BillingApiError(
      `Invalid billing metric "${fieldName}" in server response.`,
      502,
      'invalid_response',
    )
  }
  return raw
}

export function computeUsagePercent(used: number, limit: number): number {
  if (!Number.isFinite(used) || !Number.isFinite(limit) || used <= 0) {
    return 0
  }
  if (limit <= 0) {
    return 100
  }
  const raw = (used / limit) * 100
  if (!Number.isFinite(raw)) return 100
  return Math.min(100, Math.max(0, Math.round(raw)))
}

export function formatMaskedKeyPrefix(prefix: string): string {
  const trimmed = prefix.trim()
  if (!trimmed) return 'vf_••••'
  if (trimmed.includes('•') || trimmed.includes('…') || trimmed.endsWith('...')) {
    return trimmed
  }
  return `${trimmed}••••`
}

function parseInvoiceRecord(raw: unknown): BillingInvoice {
  if (!isRecord(raw)) {
    throw new BillingApiError('Invalid invoice entry in billing response.', 502, 'invalid_response')
  }
  const id = typeof raw.id === 'string' ? raw.id.trim() : ''
  if (!id) {
    throw new BillingApiError('Invoice entry is missing an id.', 502, 'invalid_response')
  }
  const period =
    typeof raw.period === 'string' && raw.period.trim()
      ? raw.period.trim()
      : typeof raw.issued_at === 'string' && raw.issued_at.trim()
        ? raw.issued_at.trim()
        : 'Current cycle'
  const amount_usd = readFiniteNonNegativeNumber(raw.amount_usd, 'invoices[].amount_usd')
  const status =
    typeof raw.status === 'string' && raw.status.trim() ? raw.status.trim() : 'recorded'
  const issued_at =
    typeof raw.issued_at === 'string' && raw.issued_at.trim() ? raw.issued_at.trim() : undefined

  return {
    id,
    period,
    amount_usd,
    status,
    ...(issued_at ? { issued_at } : {}),
  }
}

export function parseBillingPayload(raw: unknown): BillingPayload {
  if (!isRecord(raw)) {
    throw new BillingApiError('Invalid billing payload returned by server.', 502, 'invalid_response')
  }
  const planRaw = typeof raw.plan === 'string' ? raw.plan.trim().toLowerCase() : ''
  if (!VALID_PLANS.has(planRaw)) {
    throw new BillingApiError('Invalid plan tier in billing payload.', 502, 'invalid_response')
  }
  const plan = planRaw as BillingPlan
  const plan_label =
    typeof raw.plan_label === 'string' && raw.plan_label.trim() ? raw.plan_label.trim() : ''
  if (!plan_label) {
    throw new BillingApiError('Billing payload is missing a valid plan_label.', 502, 'invalid_response')
  }
  const monthly_price_usd = readFiniteNonNegativeNumber(raw.monthly_price_usd, 'monthly_price_usd')

  if (!isRecord(raw.usage)) {
    throw new BillingApiError('Billing payload is missing usage metrics.', 502, 'invalid_response')
  }
  const usage: BillingUsage = {
    reviews_used: readFiniteNonNegativeNumber(raw.usage.reviews_used, 'usage.reviews_used'),
    reviews_limit: readFiniteNonNegativeNumber(raw.usage.reviews_limit, 'usage.reviews_limit'),
    security_scans_used: readFiniteNonNegativeNumber(
      raw.usage.security_scans_used,
      'usage.security_scans_used',
    ),
    security_scans_limit: readFiniteNonNegativeNumber(
      raw.usage.security_scans_limit,
      'usage.security_scans_limit',
    ),
    api_keys_count: readFiniteNonNegativeNumber(raw.usage.api_keys_count, 'usage.api_keys_count'),
    api_keys_limit: readFiniteNonNegativeNumber(raw.usage.api_keys_limit, 'usage.api_keys_limit'),
    repositories_count: readFiniteNonNegativeNumber(
      raw.usage.repositories_count,
      'usage.repositories_count',
    ),
    repositories_limit: readFiniteNonNegativeNumber(
      raw.usage.repositories_limit,
      'usage.repositories_limit',
    ),
  }

  if (!isRecord(raw.spend_alert)) {
    throw new BillingApiError(
      'Billing payload is missing spend_alert settings.',
      502,
      'invalid_response',
    )
  }
  if (typeof raw.spend_alert.enabled !== 'boolean') {
    throw new BillingApiError('Invalid spend_alert.enabled value.', 502, 'invalid_response')
  }
  if (typeof raw.spend_alert.alert_at_80_pct !== 'boolean') {
    throw new BillingApiError('Invalid spend_alert.alert_at_80_pct value.', 502, 'invalid_response')
  }
  if (typeof raw.spend_alert.alert_email !== 'string') {
    throw new BillingApiError('Invalid spend_alert.alert_email value.', 502, 'invalid_response')
  }
  const spend_alert: SpendAlertConfig = {
    enabled: raw.spend_alert.enabled,
    monthly_cap_usd: readFiniteNonNegativeNumber(
      raw.spend_alert.monthly_cap_usd,
      'spend_alert.monthly_cap_usd',
    ),
    alert_at_80_pct: raw.spend_alert.alert_at_80_pct,
    alert_email: raw.spend_alert.alert_email.trim(),
  }

  if (!Array.isArray(raw.invoices)) {
    throw new BillingApiError('Billing payload is missing an invoices list.', 502, 'invalid_response')
  }
  const invoices = raw.invoices.map((item) => parseInvoiceRecord(item))

  return {
    plan,
    plan_label,
    monthly_price_usd,
    usage,
    spend_alert,
    invoices,
  }
}

export function parseApiKeyRecord(raw: unknown): ApiKeyRecord {
  if (!isRecord(raw)) {
    throw new BillingApiError('Invalid API key entry returned by server.', 502, 'invalid_response')
  }
  const id = typeof raw.id === 'string' ? raw.id.trim() : ''
  const name = typeof raw.name === 'string' ? raw.name.trim() : ''
  const prefix = typeof raw.prefix === 'string' ? raw.prefix.trim() : ''
  if (!id || !name || !prefix) {
    throw new BillingApiError('API key entry is missing required fields.', 502, 'invalid_response')
  }
  if (!Array.isArray(raw.scopes)) {
    throw new BillingApiError('API key entry has invalid scopes.', 502, 'invalid_response')
  }
  const scopes: string[] = []
  for (const scope of raw.scopes) {
    if (typeof scope !== 'string' || !scope.trim()) {
      throw new BillingApiError('API key entry contains an invalid scope.', 502, 'invalid_response')
    }
    scopes.push(scope.trim())
  }
  const created_at = typeof raw.created_at === 'string' ? raw.created_at.trim() : ''
  const lastUsedRaw = raw.last_used_at
  if (
    lastUsedRaw !== undefined &&
    lastUsedRaw !== null &&
    typeof lastUsedRaw !== 'string'
  ) {
    throw new BillingApiError('API key entry has invalid last_used_at.', 502, 'invalid_response')
  }
  const last_used_at =
    typeof lastUsedRaw === 'string' && lastUsedRaw.trim() ? lastUsedRaw.trim() : undefined

  return {
    id,
    name,
    prefix,
    scopes,
    created_at,
    ...(last_used_at ? { last_used_at } : {}),
  }
}

export function parseApiKeysListResponse(raw: unknown): readonly ApiKeyRecord[] {
  if (!isRecord(raw) || !Array.isArray(raw.keys)) {
    throw new BillingApiError('Invalid API keys list returned by server.', 502, 'invalid_response')
  }
  return raw.keys.map((entry) => parseApiKeyRecord(entry))
}

export function parseCreateApiKeyResponse(raw: unknown): CreateApiKeyResult {
  if (!isRecord(raw)) {
    throw new BillingApiError('Invalid create API key response from server.', 502, 'invalid_response')
  }
  const key = parseApiKeyRecord(raw.key)
  const secret = typeof raw.secret === 'string' ? raw.secret.trim() : ''
  if (!secret) {
    throw new BillingApiError(
      'Server did not return a one-time API key secret.',
      502,
      'invalid_response',
    )
  }
  return { key, secret }
}

export function parseDeleteApiKeyResponse(raw: unknown): Readonly<{ deleted: true }> {
  if (!isRecord(raw) || raw.deleted !== true) {
    throw new BillingApiError('Invalid API key revoke response from server.', 502, 'invalid_response')
  }
  return { deleted: true }
}

async function readJsonSafe(response: Response): Promise<{ parsed: unknown; rawText: string }> {
  try {
    const rawText = await response.text()
    if (!rawText.trim()) return { parsed: null, rawText: '' }
    try {
      return { parsed: JSON.parse(rawText) as unknown, rawText }
    } catch {
      return { parsed: null, rawText }
    }
  } catch {
    return { parsed: null, rawText: '' }
  }
}

function extractApiError(
  response: Response,
  parsed: unknown,
  rawText: string,
  fallback: string,
): BillingApiError {
  let rawMessage = ''
  let code: string | undefined

  if (isRecord(parsed)) {
    if (isRecord(parsed.error)) {
      if (typeof parsed.error.message === 'string' && parsed.error.message.trim()) {
        rawMessage = parsed.error.message.trim()
      }
      if (typeof parsed.error.code === 'string' && parsed.error.code.trim()) {
        code = parsed.error.code.trim()
      }
    } else if (typeof parsed.error === 'string' && parsed.error.trim()) {
      rawMessage = parsed.error.trim()
    }
    if (!rawMessage && typeof parsed.message === 'string' && parsed.message.trim()) {
      rawMessage = parsed.message.trim()
    }
    if (!code && typeof parsed.code === 'string' && parsed.code.trim()) {
      code = parsed.code.trim()
    }
  } else if (rawText.trim()) {
    rawMessage = rawText.trim()
  }

  if (rawMessage) {
    return new BillingApiError(truncateCodePoints(rawMessage, MAX_ERROR_CODE_POINTS), response.status, code)
  }

  if (response.status === 401) {
    return new BillingApiError(
      'Sign in to manage your Veriforge plan, usage limits, spend alerts, and personal API keys.',
      401,
      code ?? 'unauthorized',
    )
  }
  if (response.status === 403) {
    return new BillingApiError(
      'You do not have permission to modify billing or API keys for this account.',
      403,
      code ?? 'forbidden',
    )
  }
  if (response.status === 429) {
    return new BillingApiError(
      'Too many requests. Please wait a moment and try again.',
      429,
      code ?? 'rate_limited',
    )
  }

  return new BillingApiError(
    truncateCodePoints(`${fallback} (HTTP ${response.status}).`, MAX_ERROR_CODE_POINTS),
    response.status,
    code,
  )
}

async function requestBillingJson(
  fetchImpl: typeof fetch,
  path: string,
  options: Readonly<{
    method: 'GET' | 'PATCH' | 'POST' | 'DELETE'
    body?: unknown
    signal: AbortSignal
  }>,
  fallbackError: string,
): Promise<unknown> {
  const response = await fetchImpl(path, {
    method: options.method,
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      Accept: 'application/json',
    },
    body: options.body !== undefined ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
  })
  const { parsed, rawText } = await readJsonSafe(response)
  if (!response.ok) {
    throw extractApiError(response, parsed, rawText, fallbackError)
  }
  if (parsed === null) {
    throw new BillingApiError('Server returned malformed JSON.', 502, 'invalid_response')
  }
  return parsed
}

const OPEN_REVIEWS_API_ENDPOINT = 'https://veriforge.sieralabs.com/v1/open/reviews'

function escapeForDoubleQuotedShell(value: string): string {
  return value
    .replace(/[\u0000-\u001F\u007F]/g, '')
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\$/g, '\\$')
    .replace(/`/g, '\\`')
    .replace(/!/g, '"\'!\'"')
}

export function buildApiKeyCurlCommand(secret: string): string {
  const safeToken = escapeForDoubleQuotedShell(secret.trim()) || 'vf_live_••••••••'
  return [
    `curl -sS -X POST ${OPEN_REVIEWS_API_ENDPOINT} \\`,
    `  -H "Authorization: Bearer ${safeToken}" \\`,
    '  -H "Content-Type: application/json" \\',
    '  -d \'{"pull_request_url":"https://github.com/owner/repo/pull/1","mode":"review"}\'',
  ].join('\n')
}

function formatDateLabel(iso: string | undefined): string {
  if (!iso || !iso.trim()) return 'Unknown'
  const parsed = new Date(iso)
  if (!Number.isFinite(parsed.valueOf())) return 'Unknown'
  try {
    return new Intl.DateTimeFormat('en', { dateStyle: 'medium' }).format(parsed)
  } catch {
    return 'Unknown'
  }
}

export function formatLastUsedLabel(iso: string | undefined): string {
  if (!iso || !iso.trim()) return 'Never used'
  const parsed = new Date(iso)
  if (!Number.isFinite(parsed.valueOf())) return 'Last used Unknown'
  try {
    return `Last used ${new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(parsed)}`
  } catch {
    return 'Last used Unknown'
  }
}

function formatUsd(amount: number): string {
  const safe = Number.isFinite(amount) && amount >= 0 ? amount : 0
  return Number.isInteger(safe) ? `$${safe}` : `$${safe.toFixed(2)}`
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
  selectionStart?: number | null
  selectionEnd?: number | null
}>

type WalkableEl = HTMLElement & {
  disabled?: boolean
  hidden?: boolean
  children?: ArrayLike<unknown>
  selectionStart?: number | null
  selectionEnd?: number | null
  setSelectionRange?: (start: number, end: number) => void
}

function captureActiveFocus(container: HTMLElement): FocusSnapshot | null {
  if (typeof document === 'undefined') return null
  const active = document.activeElement as
    | (WalkableEl & { dataset?: Record<string, string>; id?: string })
    | null
  if (!active) return null
  const isInside =
    typeof container.contains === 'function' ? container.contains(active) : active === container
  if (!isInside) return null
  const focusKey = active.dataset?.focusKey?.trim() || undefined
  const id = typeof active.id === 'string' && active.id.trim() ? active.id.trim() : undefined
  if (!focusKey && !id) return null
  return {
    focusKey,
    id,
    selectionStart: typeof active.selectionStart === 'number' ? active.selectionStart : null,
    selectionEnd: typeof active.selectionEnd === 'number' ? active.selectionEnd : null,
  }
}

function isHiddenNode(node: WalkableEl): boolean {
  if (node.hidden) return true
  if (typeof node.getAttribute === 'function') {
    if (node.getAttribute('aria-hidden') === 'true') return true
    if (node.getAttribute('hidden') !== null) return true
  }
  return false
}

function findFocusableBySnapshot(root: HTMLElement, snapshot: FocusSnapshot): WalkableEl | null {
  let idFallback: WalkableEl | null = null

  const walk = (node: unknown, ancestorHidden: boolean): WalkableEl | null => {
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

function findFallbackHeading(root: HTMLElement): WalkableEl | null {
  const walk = (node: unknown, ancestorHidden: boolean): WalkableEl | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as WalkableEl
    const hidden = ancestorHidden || isHiddenNode(candidate)
    if (hidden) return null

    const tag = typeof candidate.tagName === 'string' ? candidate.tagName.toUpperCase() : ''
    if (tag === 'H1' && typeof candidate.focus === 'function') {
      return candidate
    }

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

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return
  const matched = findFocusableBySnapshot(root, snapshot)
  const target = matched ?? findFallbackHeading(root)
  if (!target || typeof target.focus !== 'function') return
  target.focus({ preventScroll: true })
  if (
    matched &&
    typeof snapshot.selectionStart === 'number' &&
    typeof snapshot.selectionEnd === 'number' &&
    typeof matched.setSelectionRange === 'function'
  ) {
    try {
      matched.setSelectionRange(snapshot.selectionStart, snapshot.selectionEnd)
    } catch {
      // Non-selectable input types ignore selection ranges.
    }
  }
}

function syncCachedAuthPlan(plan: BillingPlan): void {
  const cached = getCachedAuthUser()
  if (cached && cached.plan !== plan) {
    setCachedAuthUser({ ...cached, plan }, isAuthBootstrapped())
  }
}

type FeedbackMessage = Readonly<{
  tone: 'ok' | 'error'
  message: string
}>

type SpendAlertDraft = {
  enabled: boolean
  monthlyCapUsd: string
  alertAt80Pct: boolean
  alertEmail: string
}

type ApiKeyFormDraft = {
  name: string
  scopes: Record<ApiKeyScope, boolean>
}

type RevealedSecretState = {
  keyId: string
  keyName: string
  secret: string
  copyStatus: 'idle' | 'copied' | 'failed'
  curlCopyStatus: 'idle' | 'copied' | 'failed'
}

function createFeedbackBanner(feedback: FeedbackMessage | null, dataRole: string): HTMLElement {
  const box = el(
    'div',
    feedback ? feedback.message : '',
    `vf-billing-feedback ${feedback?.tone === 'error' ? 'is-error' : 'is-ok'}`,
  )
  box.dataset.billingFeedback = dataRole
  if (feedback?.tone === 'error') {
    box.setAttribute('role', 'alert')
    box.setAttribute('aria-live', 'assertive')
  } else {
    box.setAttribute('role', 'status')
    box.setAttribute('aria-live', 'polite')
  }
  box.hidden = feedback === null
  return box
}

function createPrimaryHeading(text: string): HTMLHeadingElement {
  const heading = el('h1', text, 'vf-billing-heading')
  heading.id = 'vf-billing-heading'
  heading.dataset.focusKey = 'billing-heading'
  heading.tabIndex = -1
  heading.setAttribute('tabindex', '-1')
  return heading
}

export function mountBillingPage(
  container: HTMLElement,
  options: MountBillingPageOptions = {},
): () => void {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch
  const externalSignal = options.signal
  const mountController = new AbortController()
  const signal = mountController.signal

  if (externalSignal?.aborted) {
    mountController.abort()
    return () => {
      // Already aborted prior to mount.
    }
  }

  let renderController: AbortController | null = null
  let mountedRoot: HTMLElement | null = null

  function clearMountedDom(): void {
    if (
      mountedRoot &&
      (typeof container.contains !== 'function' || container.contains(mountedRoot))
    ) {
      container.replaceChildren()
    }
    mountedRoot = null
  }

  const onExternalAbort = (): void => {
    mountController.abort()
    renderController?.abort()
    revealedSecret = null
    clearMountedDom()
  }
  externalSignal?.addEventListener('abort', onExternalAbort, { once: true })

  let loaded = false
  let loading = false
  let refreshing = false
  let loadEpoch = 0
  let inFlightLoadEpoch: number | null = null

  let billing: BillingPayload | null = null
  let apiKeys: ApiKeyRecord[] = []

  let globalFeedback: FeedbackMessage | null = null
  let spendFeedback: FeedbackMessage | null = null
  let keysFeedback: FeedbackMessage | null = null

  let switchingPlan: BillingPlan | null = null
  let savingSpendAlert = false
  let creatingKey = false
  let apiUsageOpen = false
  const revokingKeyIds = new Set<string>()

  let spendDraftDirty = false
  const spendDraft: SpendAlertDraft = {
    enabled: false,
    monthlyCapUsd: '50',
    alertAt80Pct: true,
    alertEmail: '',
  }

  const keyFormDraft: ApiKeyFormDraft = {
    name: '',
    scopes: {
      review: true,
      security: true,
      read: true,
    },
  }

  let revealedSecret: RevealedSecretState | null = null

  function syncSpendDraftFromBilling(config: SpendAlertConfig): void {
    spendDraft.enabled = config.enabled
    spendDraft.monthlyCapUsd = String(config.monthly_cap_usd)
    spendDraft.alertAt80Pct = config.alert_at_80_pct
    spendDraft.alertEmail = config.alert_email
  }

  function isBillingPatchBusy(): boolean {
    return switchingPlan !== null || savingSpendAlert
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

  function commitRoot(root: HTMLElement, focusSnapshot: FocusSnapshot | null): void {
    mountedRoot = root
    container.replaceChildren(root)
    restoreActiveFocus(container, focusSnapshot)
  }

  function renderLoading(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    resetRenderListeners()

    const root = el('div', undefined, 'vf-billing-root')
    root.dataset.page = 'billing'

    const panel = el('section', undefined, 'vf-billing-state-panel')
    panel.dataset.billingState = 'loading'
    panel.setAttribute('role', 'status')
    panel.setAttribute('aria-live', 'polite')

    const heading = createPrimaryHeading('Plan, Usage & Personal API Keys')
    const message = el(
      'p',
      'Loading your live plan limits, usage meters, spend alerts, and personal API keys…',
      'vf-billing-subtitle',
    )
    panel.append(heading, message)
    root.append(panel)
    commitRoot(root, focusSnapshot)
  }

  function renderLoadError(error: unknown): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const renderSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-billing-root')
    root.dataset.page = 'billing'

    const panel = el('section', undefined, 'vf-billing-state-panel')
    panel.dataset.billingState = 'error'
    panel.setAttribute('role', 'alert')
    panel.setAttribute('aria-live', 'assertive')

    const isUnauth = error instanceof BillingApiError && error.status === 401
    const messageText =
      error instanceof BillingApiError
        ? error.message
        : 'Could not load billing settings and personal API keys right now.'

    const heading = createPrimaryHeading('Plan, Usage & Personal API Keys')
    const message = el('p', messageText, 'vf-billing-subtitle')

    const actions = el('div', undefined, 'vf-billing-state-actions')
    if (isUnauth && options.onNavigate) {
      const signInBtn = el('button', 'Sign In', 'vf-billing-btn vf-billing-btn-primary')
      signInBtn.type = 'button'
      signInBtn.dataset.focusKey = 'billing-signin'
      signInBtn.addEventListener(
        'click',
        () => {
          options.onNavigate?.('/login?next=%2Fsettings%2Fbilling')
        },
        { signal: renderSignal },
      )
      actions.append(signInBtn)
    }

    const retryBtn = el('button', 'Retry', 'vf-billing-btn')
    retryBtn.type = 'button'
    retryBtn.dataset.focusKey = 'billing-retry'
    retryBtn.addEventListener(
      'click',
      () => {
        void loadBillingData(false)
      },
      { signal: renderSignal },
    )
    actions.append(retryBtn)

    panel.append(heading, message, actions)
    root.append(panel)
    commitRoot(root, focusSnapshot)
  }

  function buildUsageSection(usage: BillingUsage): HTMLElement {
    const grid = el('section', undefined, 'vf-billing-usage-grid')
    grid.setAttribute('aria-label', 'Monthly usage meters')

    const meters: readonly Readonly<{
      id: string
      label: string
      used: number
      limit: number
    }>[] = [
      {
        id: 'reviews',
        label: 'PR Reviews',
        used: usage.reviews_used,
        limit: usage.reviews_limit,
      },
      {
        id: 'security_scans',
        label: 'Security Scans',
        used: usage.security_scans_used,
        limit: usage.security_scans_limit,
      },
      {
        id: 'repositories',
        label: 'Tracked Repositories',
        used: usage.repositories_count,
        limit: usage.repositories_limit,
      },
      {
        id: 'api_keys',
        label: 'Personal API Keys',
        used: usage.api_keys_count,
        limit: usage.api_keys_limit,
      },
    ]

    for (const meter of meters) {
      const pct = computeUsagePercent(meter.used, meter.limit)
      const isWarning = pct >= 80
      const toneClass = isWarning ? 'is-amber' : 'is-emerald'
      const remaining = Math.max(0, meter.limit - meter.used)

      const card = el(
        'article',
        undefined,
        `vf-billing-meter-card ${isWarning ? 'is-amber' : ''}`.trim(),
      )
      card.dataset.usageMeter = meter.id

      const top = el('div', undefined, 'vf-billing-meter-top')
      top.append(
        el('span', meter.label, 'vf-billing-meter-label'),
        el('span', `${pct}%`, `vf-billing-pill ${toneClass}`),
      )

      const values = el('div', undefined, 'vf-billing-meter-values')
      values.append(
        el('span', String(meter.used), 'vf-billing-meter-used'),
        el('span', `/ ${meter.limit}`, 'vf-billing-meter-limit'),
      )

      const track = el('div', undefined, 'vf-billing-meter-track')
      track.setAttribute('role', 'progressbar')
      track.setAttribute('aria-label', `${meter.label} usage`)
      track.setAttribute('aria-valuemin', '0')
      track.setAttribute('aria-valuemax', '100')
      track.setAttribute('aria-valuenow', String(pct))

      const fill = el('div', undefined, `vf-billing-meter-fill ${toneClass}`)
      fill.style.width = `${pct}%`
      track.append(fill)

      const metaText =
        meter.limit <= 0
          ? meter.used > 0
            ? 'Usage exceeds zero quota'
            : 'No quota configured'
          : remaining === 0
            ? 'Monthly allowance reached'
            : `${remaining} remaining this cycle`
      const meta = el('span', metaText, 'vf-billing-meter-meta')

      card.append(top, values, track, meta)
      grid.append(card)
    }

    return grid
  }

  function buildPlansSection(current: BillingPayload, renderSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-billing-panel')
    panel.dataset.billingSection = 'plans'

    const head = el('div', undefined, 'vf-billing-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'Transparent Plan Tiers', 'vf-billing-panel-title'),
      el(
        'p',
        `Current plan: ${current.plan_label} (${formatUsd(current.monthly_price_usd)}/mo) — predictable USD pricing with clear monthly allowances.`,
        'vf-billing-panel-desc',
      ),
    )
    const activeSummary = el(
      'span',
      `Active · ${current.plan_label}`,
      'vf-billing-pill is-emerald',
    )
    head.append(headCopy, activeSummary)

    const grid = el('div', undefined, 'vf-billing-plan-grid')
    for (const tier of BILLING_PLAN_CATALOG) {
      const isActive = current.plan === tier.id
      const isSwitchingThis = switchingPlan === tier.id

      const card = el(
        'article',
        undefined,
        `vf-billing-plan-card ${isActive ? 'is-active' : ''}`.trim(),
      )
      card.dataset.planCard = tier.id

      const top = el('div')
      const cardHead = el('div', undefined, 'vf-billing-plan-head')
      cardHead.append(el('h3', tier.name, 'vf-billing-plan-name'))
      if (isActive) {
        cardHead.append(el('span', 'Active Plan', 'vf-billing-pill is-emerald'))
      }

      const priceRow = el('div', undefined, 'vf-billing-plan-price-row')
      priceRow.append(
        el('span', tier.priceDisplay, 'vf-billing-plan-price'),
        el('span', tier.cadenceDisplay, 'vf-billing-plan-cadence'),
      )

      const tagline = el('p', tier.tagline, 'vf-billing-plan-tagline')

      const list = el('ul', undefined, 'vf-billing-plan-features')
      for (const feat of tier.features) {
        list.append(el('li', feat))
      }

      top.append(cardHead, priceRow, tagline, list)

      const btn = el(
        'button',
        isActive ? 'Current Plan' : isSwitchingThis ? 'Switching…' : 'Switch Plan',
        `vf-billing-btn vf-billing-btn-full ${isActive ? '' : 'vf-billing-btn-primary'}`.trim(),
      )
      btn.type = 'button'
      btn.dataset.focusKey = `plan-switch-${tier.id}`
      btn.dataset.planSwitch = tier.id
      btn.disabled = isActive || isBillingPatchBusy()
      btn.setAttribute(
        'aria-label',
        isActive ? `${tier.name} is your current plan` : `Switch Plan to ${tier.name}`,
      )

      if (!isActive) {
        btn.addEventListener(
          'click',
          () => {
            void handlePlanSwitch(tier.id)
          },
          { signal: renderSignal },
        )
      }

      card.append(top, btn)
      grid.append(card)
    }

    panel.append(head, grid)
    return panel
  }

  function buildSpendAlertsSection(renderSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-billing-panel')
    panel.dataset.billingSection = 'spend-alerts'

    const head = el('div', undefined, 'vf-billing-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'Monthly Spend Alerts', 'vf-billing-panel-title'),
      el(
        'p',
        'Set a clear monthly USD threshold and get notified before your workspace approaches its cap.',
        'vf-billing-panel-desc',
      ),
    )

    const dirtyBadge = el('span', 'Unsaved changes', 'vf-billing-pill is-amber')
    dirtyBadge.dataset.spendDirtyBadge = 'true'
    dirtyBadge.hidden = !spendDraftDirty

    head.append(headCopy, dirtyBadge)

    const feedbackBox = createFeedbackBanner(spendFeedback, 'spend-alert')

    const form = el('form', undefined, 'vf-billing-form')
    form.noValidate = true
    form.dataset.spendAlertForm = 'true'

    const markDirty = (): void => {
      spendDraftDirty = true
      dirtyBadge.hidden = false
    }

    // Toggle: Enable Monthly Cap
    const enabledRow = el('label', undefined, 'vf-billing-checkbox-row')
    enabledRow.htmlFor = 'vf-billing-cap-enabled'
    const enabledCheckbox = el('input', undefined, 'vf-billing-checkbox')
    enabledCheckbox.type = 'checkbox'
    enabledCheckbox.id = 'vf-billing-cap-enabled'
    enabledCheckbox.dataset.focusKey = 'spend-enabled'
    enabledCheckbox.checked = spendDraft.enabled
    enabledCheckbox.disabled = isBillingPatchBusy()
    enabledCheckbox.addEventListener(
      'change',
      () => {
        spendDraft.enabled = enabledCheckbox.checked
        markDirty()
      },
      { signal: renderSignal },
    )
    const enabledCopy = el('div', undefined, 'vf-billing-checkbox-copy')
    enabledCopy.append(
      el('span', 'Enable Monthly Cap', 'vf-billing-checkbox-title'),
      el(
        'span',
        'Track monthly spend against a fixed USD budget ceiling.',
        'vf-billing-checkbox-desc',
      ),
    )
    enabledRow.append(enabledCheckbox, enabledCopy)

    // Input: Monthly Cap (USD)
    const capField = el('div', undefined, 'vf-billing-field')
    const capLabel = el('label', 'Monthly Cap (USD)', 'vf-billing-label')
    capLabel.htmlFor = 'vf-billing-cap-usd'
    const capInput = el('input', undefined, 'vf-billing-input vf-billing-input-mono')
    capInput.type = 'number'
    capInput.id = 'vf-billing-cap-usd'
    capInput.dataset.focusKey = 'spend-cap-usd'
    capInput.setAttribute('min', '0')
    capInput.setAttribute('step', '1')
    capInput.placeholder = '50'
    capInput.value = spendDraft.monthlyCapUsd
    capInput.disabled = isBillingPatchBusy()
    capInput.addEventListener(
      'input',
      () => {
        spendDraft.monthlyCapUsd = capInput.value
        markDirty()
      },
      { signal: renderSignal },
    )
    capField.append(
      capLabel,
      capInput,
      el('span', 'Enter a whole or decimal USD cap (e.g. 50 or 125).', 'vf-billing-hint'),
    )

    // Checkbox: Warn at 80% usage
    const warn80Row = el('label', undefined, 'vf-billing-checkbox-row')
    warn80Row.htmlFor = 'vf-billing-warn-80'
    const warn80Checkbox = el('input', undefined, 'vf-billing-checkbox')
    warn80Checkbox.type = 'checkbox'
    warn80Checkbox.id = 'vf-billing-warn-80'
    warn80Checkbox.dataset.focusKey = 'spend-warn-80'
    warn80Checkbox.checked = spendDraft.alertAt80Pct
    warn80Checkbox.disabled = isBillingPatchBusy()
    warn80Checkbox.addEventListener(
      'change',
      () => {
        spendDraft.alertAt80Pct = warn80Checkbox.checked
        markDirty()
      },
      { signal: renderSignal },
    )
    const warn80Copy = el('div', undefined, 'vf-billing-checkbox-copy')
    warn80Copy.append(
      el('span', 'Warn at 80% usage', 'vf-billing-checkbox-title'),
      el(
        'span',
        'Send an early heads-up alert when monthly spend or quota reaches 80%.',
        'vf-billing-checkbox-desc',
      ),
    )
    warn80Row.append(warn80Checkbox, warn80Copy)

    // Input: Alert Email
    const emailField = el('div', undefined, 'vf-billing-field')
    const emailLabel = el('label', 'Alert Email', 'vf-billing-label')
    emailLabel.htmlFor = 'vf-billing-alert-email'
    const emailInput = el('input', undefined, 'vf-billing-input')
    emailInput.type = 'email'
    emailInput.id = 'vf-billing-alert-email'
    emailInput.dataset.focusKey = 'spend-alert-email'
    emailInput.autocomplete = 'email'
    emailInput.placeholder = 'billing@yourteam.com'
    emailInput.value = spendDraft.alertEmail
    emailInput.disabled = isBillingPatchBusy()
    emailInput.addEventListener(
      'input',
      () => {
        spendDraft.alertEmail = emailInput.value
        markDirty()
      },
      { signal: renderSignal },
    )
    emailField.append(
      emailLabel,
      emailInput,
      el(
        'span',
        'Optional recipient for budget threshold emails (defaults to your account email if blank).',
        'vf-billing-hint',
      ),
    )

    const actions = el('div', undefined, 'vf-billing-form-actions')
    const saveBtn = el(
      'button',
      savingSpendAlert ? 'Saving…' : 'Save Alert Settings',
      'vf-billing-btn vf-billing-btn-amber',
    )
    saveBtn.type = 'submit'
    saveBtn.dataset.focusKey = 'billing-save-spend'
    saveBtn.disabled = isBillingPatchBusy()
    actions.append(saveBtn)

    form.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        void handleSaveSpendAlert()
      },
      { signal: renderSignal },
    )

    form.append(enabledRow, capField, warn80Row, emailField, actions)
    panel.append(head, feedbackBox, form)
    return panel
  }

  function buildApiKeysSection(renderSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-billing-panel')
    panel.dataset.billingSection = 'api-keys'

    const head = el('div', undefined, 'vf-billing-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'Personal API Keys', 'vf-billing-panel-title'),
      el(
        'p',
        'Create scoped bearer tokens for Veriforge CLI and MCP clients. Secrets are displayed once at creation.',
        'vf-billing-panel-desc',
      ),
    )
    head.append(
      headCopy,
      el('span', `${apiKeys.length} active`, 'vf-billing-pill is-emerald'),
    )

    const feedbackBox = createFeedbackBanner(keysFeedback, 'api-keys')

    // One-time secret banner (in-memory only, never persisted to storage)
    const secretBanner = el('div', undefined, 'vf-billing-secret-banner')
    secretBanner.dataset.oneTimeSecretBanner = 'true'
    secretBanner.setAttribute('role', 'region')
    secretBanner.setAttribute('aria-label', 'New API key secret')
    secretBanner.hidden = revealedSecret === null

    if (revealedSecret !== null) {
      const activeSecret = revealedSecret
      const secretHead = el('div', undefined, 'vf-billing-secret-head')
      secretHead.append(
        el('h3', `New API key created: ${activeSecret.keyName}`, 'vf-billing-secret-title'),
        el('span', 'Shown once — save it now.', 'vf-billing-secret-warning'),
      )

      const codeRow = el('div', undefined, 'vf-billing-secret-code-row')
      const secretCode = el('code', activeSecret.secret, 'vf-billing-secret-value')
      secretCode.dataset.oneTimeSecretValue = 'true'

      const secretActions = el('div', undefined, 'vf-billing-secret-actions')
      const copyBtn = el(
        'button',
        activeSecret.copyStatus === 'copied' ? 'Copied!' : 'Copy Key',
        'vf-billing-btn vf-billing-btn-primary',
      )
      copyBtn.type = 'button'
      copyBtn.dataset.focusKey = 'billing-copy-secret'
      copyBtn.dataset.copySecret = 'true'
      copyBtn.addEventListener(
        'click',
        () => {
          void handleCopySecret(activeSecret.keyId, activeSecret.secret)
        },
        { signal: renderSignal },
      )

      const dismissBtn = el('button', 'Dismiss', 'vf-billing-btn')
      dismissBtn.type = 'button'
      dismissBtn.dataset.focusKey = 'billing-dismiss-secret'
      dismissBtn.dataset.dismissSecret = 'true'
      dismissBtn.addEventListener(
        'click',
        () => {
          revealedSecret = null
          renderPage()
        },
        { signal: renderSignal },
      )

      const copyCurlBtn = el(
        'button',
        activeSecret.curlCopyStatus === 'copied' ? 'Copied cURL!' : 'Copy cURL Command',
        'vf-billing-btn',
      )
      copyCurlBtn.type = 'button'
      copyCurlBtn.dataset.focusKey = 'billing-copy-curl'
      copyCurlBtn.dataset.copyCurl = 'true'
      copyCurlBtn.setAttribute(
        'aria-label',
        'Copy ready-to-run cURL command with this API key',
      )
      copyCurlBtn.addEventListener(
        'click',
        () => {
          void handleCopyCurlCommand(activeSecret.keyId, activeSecret.secret)
        },
        { signal: renderSignal },
      )

      secretActions.append(copyBtn, copyCurlBtn, dismissBtn)
      codeRow.append(secretCode, secretActions)

      const syncHint = el('p', undefined, 'vf-billing-secret-hint')
      syncHint.dataset.secretSyncHint = 'true'
      syncHint.append(
        'Reviews run with ',
        el('code', 'Authorization: Bearer vf_live_…', 'vf-billing-inline-code'),
        ' automatically sync to your Dashboard, Analytics, and Triage queue.',
      )

      secretBanner.append(secretHead, codeRow, syncHint)
    }

    // Create Key Form
    const createForm = el('form', undefined, 'vf-billing-form')
    createForm.noValidate = true
    createForm.dataset.createKeyForm = 'true'

    const nameField = el('div', undefined, 'vf-billing-field')
    const nameLabel = el('label', 'Key Name', 'vf-billing-label')
    nameLabel.htmlFor = 'vf-billing-key-name'
    const nameInput = el('input', undefined, 'vf-billing-input')
    nameInput.type = 'text'
    nameInput.id = 'vf-billing-key-name'
    nameInput.dataset.focusKey = 'api-key-name'
    nameInput.placeholder = 'Local CLI · MacBook Pro'
    nameInput.value = keyFormDraft.name
    nameInput.disabled = creatingKey
    nameInput.addEventListener(
      'input',
      () => {
        keyFormDraft.name = nameInput.value
      },
      { signal: renderSignal },
    )
    nameField.append(nameLabel, nameInput)

    const scopesField = el('div', undefined, 'vf-billing-field')
    scopesField.append(el('span', 'Scopes', 'vf-billing-label'))
    const scopesGrid = el('div', undefined, 'vf-billing-scopes-grid')
    for (const def of API_KEY_SCOPE_DEFINITIONS) {
      const optionLabel = el('label', undefined, 'vf-billing-scope-option')
      optionLabel.htmlFor = `vf-billing-scope-${def.scope}`
      const cb = el('input', undefined, 'vf-billing-checkbox')
      cb.type = 'checkbox'
      cb.id = `vf-billing-scope-${def.scope}`
      cb.dataset.focusKey = `api-key-scope-${def.scope}`
      cb.dataset.keyScope = def.scope
      cb.checked = keyFormDraft.scopes[def.scope]
      cb.disabled = creatingKey
      cb.addEventListener(
        'change',
        () => {
          keyFormDraft.scopes[def.scope] = cb.checked
        },
        { signal: renderSignal },
      )
      const copy = el('div', undefined, 'vf-billing-checkbox-copy')
      copy.append(
        el('span', def.label, 'vf-billing-scope-name'),
        el('span', def.description, 'vf-billing-scope-desc'),
      )
      optionLabel.append(cb, copy)
      scopesGrid.append(optionLabel)
    }
    scopesField.append(scopesGrid)

    const createActions = el('div', undefined, 'vf-billing-form-actions')
    const createBtn = el(
      'button',
      creatingKey ? 'Creating…' : 'Create API Key',
      'vf-billing-btn vf-billing-btn-primary',
    )
    createBtn.type = 'submit'
    createBtn.dataset.focusKey = 'billing-create-key'
    createBtn.disabled = creatingKey
    createActions.append(createBtn)

    createForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        void handleCreateApiKey()
      },
      { signal: renderSignal },
    )
    createForm.append(nameField, scopesField, createActions)

    // Active Keys List
    const listWrap = el('div', undefined, 'vf-billing-keys-list')
    listWrap.dataset.apiKeysList = 'true'

    if (apiKeys.length === 0) {
      listWrap.append(
        el(
          'div',
          'No personal API keys yet. Create one above to authenticate Veriforge CLI or MCP.',
          'vf-billing-empty',
        ),
      )
    } else {
      for (const key of apiKeys) {
        const isRevoking = revokingKeyIds.has(key.id)
        const row = el('article', undefined, 'vf-billing-key-row')
        row.dataset.apiKeyRow = key.id

        const main = el('div', undefined, 'vf-billing-key-main')
        const titleRow = el('div', undefined, 'vf-billing-key-title-row')
        titleRow.append(
          el('span', key.name, 'vf-billing-key-name'),
          el('code', formatMaskedKeyPrefix(key.prefix), 'vf-billing-key-prefix'),
        )

        const metaRow = el('div', undefined, 'vf-billing-key-meta-row')
        for (const scope of key.scopes) {
          metaRow.append(el('span', scope, 'vf-billing-scope-pill'))
        }
        metaRow.append(
          el('span', `Created ${formatDateLabel(key.created_at)}`, 'vf-billing-key-date'),
        )
        const lastUsedEl = el(
          'span',
          formatLastUsedLabel(key.last_used_at),
          key.last_used_at ? 'vf-billing-key-date is-used' : 'vf-billing-key-date is-unused',
        )
        lastUsedEl.dataset.apiKeyLastUsed = key.last_used_at ? 'used' : 'never'
        metaRow.append(lastUsedEl)
        main.append(titleRow, metaRow)

        const revokeBtn = el(
          'button',
          isRevoking ? 'Revoking…' : 'Revoke',
          'vf-billing-btn vf-billing-btn-danger',
        )
        revokeBtn.type = 'button'
        revokeBtn.dataset.focusKey = `revoke-key-${key.id}`
        revokeBtn.dataset.revokeKeyId = key.id
        revokeBtn.disabled = isRevoking
        revokeBtn.setAttribute('aria-label', `Revoke API key: ${key.name}`)
        revokeBtn.addEventListener(
          'click',
          () => {
            void handleRevokeApiKey(key)
          },
          { signal: renderSignal },
        )

        row.append(main, revokeBtn)
        listWrap.append(row)
      }
    }

    // Quick CLI / API Usage collapsible snippet
    const usageDetails = el('details', undefined, 'vf-billing-usage-details') as HTMLDetailsElement
    usageDetails.dataset.apiUsageDetails = 'true'
    usageDetails.open = apiUsageOpen
    if (apiUsageOpen) {
      usageDetails.setAttribute('open', '')
    }
    usageDetails.addEventListener(
      'toggle',
      () => {
        apiUsageOpen = Boolean(usageDetails.open)
      },
      { signal: renderSignal },
    )

    const usageSummary = el('summary', 'Quick CLI / API Usage', 'vf-billing-usage-summary')
    usageSummary.dataset.focusKey = 'billing-api-usage-toggle'

    const usageBody = el('div', undefined, 'vf-billing-usage-body')
    const usageNote = el('p', undefined, 'vf-billing-usage-note')
    usageNote.append(
      'Pass your personal API key via ',
      el('code', 'Authorization: Bearer vf_live_••••••••', 'vf-billing-inline-code'),
      ' to auto-sync reviews into your Dashboard, Analytics, and Triage queue. ',
      el('code', 'last_used_at', 'vf-billing-inline-code'),
      ' updates automatically on first use.',
    )

    const usagePre = el('pre', undefined, 'vf-billing-usage-pre')
    const usageCode = el('code', buildApiKeyCurlCommand('vf_live_••••••••'), 'vf-billing-usage-code')
    usageCode.dataset.apiUsageSnippet = 'true'
    usagePre.append(usageCode)
    usageBody.append(usageNote, usagePre)
    usageDetails.append(usageSummary, usageBody)

    panel.append(head, feedbackBox, secretBanner, createForm, usageDetails, listWrap)
    return panel
  }

  function buildInvoicesSection(invoices: readonly BillingInvoice[]): HTMLElement {
    const panel = el('section', undefined, 'vf-billing-panel')
    panel.dataset.billingSection = 'invoices'

    const head = el('div', undefined, 'vf-billing-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'Billing History & Invoices', 'vf-billing-panel-title'),
      el(
        'p',
        'Itemized USD statements for completed billing periods.',
        'vf-billing-panel-desc',
      ),
    )
    head.append(headCopy, el('span', `${invoices.length} total`, 'vf-billing-pill'))

    if (invoices.length === 0) {
      panel.append(
        head,
        el(
          'div',
          'No invoices yet. Monthly USD receipts appear here once a paid billing cycle closes.',
          'vf-billing-empty',
        ),
      )
      return panel
    }

    const list = el('div', undefined, 'vf-billing-invoice-list')
    for (const inv of invoices) {
      const row = el('div', undefined, 'vf-billing-invoice-row')
      row.dataset.invoiceId = inv.id
      row.append(
        el('span', inv.period, 'vf-billing-invoice-period'),
        el('span', formatUsd(inv.amount_usd), 'vf-billing-invoice-amount'),
        el('span', inv.status, 'vf-billing-pill'),
      )
      list.append(row)
    }
    panel.append(head, list)
    return panel
  }

  function renderPage(): void {
    if (signal.aborted || !billing) return
    const focusSnapshot = captureActiveFocus(container)
    const renderSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-billing-root')
    root.dataset.page = 'billing'

    // Header
    const header = el('header', undefined, 'vf-billing-header')
    const headerCopy = el('div', undefined, 'vf-billing-header-copy')
    const titleRow = el('div', undefined, 'vf-billing-title-row')
    const heading = createPrimaryHeading('Plan, Usage & Personal API Keys')

    const liveBadge = el('span', undefined, 'vf-billing-badge-live')
    liveBadge.append(el('span', undefined, 'vf-billing-live-dot'), 'Live · Transparent USD Limits')
    titleRow.append(heading, liveBadge)

    const subtitle = el(
      'p',
      'Monitor monthly Veriforge usage in plain numbers, switch plans in one click, cap monthly spend in USD, and manage scoped personal API keys for CLI & MCP.',
      'vf-billing-subtitle',
    )
    headerCopy.append(titleRow, subtitle)

    const headerActions = el('div', undefined, 'vf-billing-header-actions')
    const refreshBtn = el('button', refreshing ? 'Refreshing…' : 'Refresh', 'vf-billing-btn')
    refreshBtn.type = 'button'
    refreshBtn.dataset.focusKey = 'billing-refresh'
    refreshBtn.dataset.billingRefresh = 'true'
    refreshBtn.disabled = loading || refreshing
    refreshBtn.addEventListener(
      'click',
      () => {
        void loadBillingData(true)
      },
      { signal: renderSignal },
    )
    headerActions.append(refreshBtn)
    header.append(headerCopy, headerActions)

    const globalBanner = createFeedbackBanner(globalFeedback, 'global')
    const usageSection = buildUsageSection(billing.usage)
    const plansSection = buildPlansSection(billing, renderSignal)

    const mainGrid = el('div', undefined, 'vf-billing-main-grid')
    mainGrid.append(
      buildSpendAlertsSection(renderSignal),
      buildApiKeysSection(renderSignal),
    )

    const invoicesSection = buildInvoicesSection(billing.invoices)

    root.append(header, globalBanner, usageSection, plansSection, mainGrid, invoicesSection)
    commitRoot(root, focusSnapshot)
  }

  async function loadBillingData(silent: boolean): Promise<void> {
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
      const [rawBilling, rawKeys] = await Promise.all([
        requestBillingJson(
          fetchImpl,
          '/v1/me/billing',
          { method: 'GET', signal },
          'Could not load billing summary',
        ),
        requestBillingJson(
          fetchImpl,
          '/v1/me/api-keys',
          { method: 'GET', signal },
          'Could not load personal API keys',
        ),
      ])

      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
          refreshing = false
        }
        return
      }

      const parsedBilling = parseBillingPayload(rawBilling)
      const parsedKeys = parseApiKeysListResponse(rawKeys)

      inFlightLoadEpoch = null
      loading = false
      refreshing = false
      billing = parsedBilling
      apiKeys = [...parsedKeys]
      if (!spendDraftDirty) {
        syncSpendDraftFromBilling(parsedBilling.spend_alert)
      }
      syncCachedAuthPlan(parsedBilling.plan)
      loaded = true
      if (silent) {
        globalFeedback = null
      }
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
        globalFeedback = {
          tone: 'error',
          message:
            error instanceof BillingApiError
              ? error.message
              : 'Could not refresh billing data right now.',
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

  async function handlePlanSwitch(targetPlan: BillingPlan): Promise<void> {
    if (signal.aborted || !billing || isBillingPatchBusy() || billing.plan === targetPlan) {
      return
    }
    supersedeActiveLoads()
    switchingPlan = targetPlan
    globalFeedback = null
    renderPage()

    const payload: BillingPatchPayload = { plan: targetPlan }

    try {
      const raw = await requestBillingJson(
        fetchImpl,
        '/v1/me/billing',
        { method: 'PATCH', body: payload, signal },
        'Could not switch plan',
      )
      if (signal.aborted) return
      supersedeActiveLoads()
      const updated = parseBillingPayload(raw)
      billing = updated
      if (!spendDraftDirty) {
        syncSpendDraftFromBilling(updated.spend_alert)
      }
      syncCachedAuthPlan(updated.plan)
      switchingPlan = null
      globalFeedback = {
        tone: 'ok',
        message: `Switched to ${updated.plan_label} (${formatUsd(updated.monthly_price_usd)}/mo).`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      switchingPlan = null
      globalFeedback = {
        tone: 'error',
        message:
          error instanceof BillingApiError
            ? error.message
            : 'Could not update your plan right now. Please try again.',
      }
      renderPage()
    }
  }

  async function handleSaveSpendAlert(): Promise<void> {
    if (signal.aborted || !billing || isBillingPatchBusy()) return

    const trimmedCap = spendDraft.monthlyCapUsd.trim()
    const parsedCap = trimmedCap === '' ? Number.NaN : Number(trimmedCap)
    if (!Number.isFinite(parsedCap) || parsedCap < 0 || parsedCap > MAX_MONTHLY_CAP_USD) {
      spendFeedback = {
        tone: 'error',
        message: 'Enter a valid monthly USD cap between 0 and 1,000,000.',
      }
      renderPage()
      return
    }

    const trimmedEmail = spendDraft.alertEmail.trim()
    if (trimmedEmail && (trimmedEmail.length > 254 || !EMAIL_PATTERN.test(trimmedEmail))) {
      spendFeedback = {
        tone: 'error',
        message: 'Enter a valid alert email address (or leave blank to use your account email).',
      }
      renderPage()
      return
    }

    supersedeActiveLoads()
    savingSpendAlert = true
    spendFeedback = null
    renderPage()

    const payload: BillingPatchPayload = {
      spend_alert: {
        enabled: spendDraft.enabled,
        monthly_cap_usd: Math.round(parsedCap * 100) / 100,
        alert_at_80_pct: spendDraft.alertAt80Pct,
        alert_email: trimmedEmail,
      },
    }

    try {
      const raw = await requestBillingJson(
        fetchImpl,
        '/v1/me/billing',
        { method: 'PATCH', body: payload, signal },
        'Could not save spend alert settings',
      )
      if (signal.aborted) return
      supersedeActiveLoads()
      const updated = parseBillingPayload(raw)
      billing = updated
      spendDraftDirty = false
      syncSpendDraftFromBilling(updated.spend_alert)
      syncCachedAuthPlan(updated.plan)
      savingSpendAlert = false
      spendFeedback = {
        tone: 'ok',
        message: updated.spend_alert.enabled
          ? `Spend alerts saved (${formatUsd(updated.spend_alert.monthly_cap_usd)}/mo cap${updated.spend_alert.alert_at_80_pct ? ' · 80% warning enabled' : ''}).`
          : 'Monthly spend cap disabled and saved.',
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      savingSpendAlert = false
      spendFeedback = {
        tone: 'error',
        message:
          error instanceof BillingApiError
            ? error.message
            : 'Could not save spend alert settings right now.',
      }
      renderPage()
    }
  }

  async function handleCreateApiKey(): Promise<void> {
    if (signal.aborted || !billing || creatingKey) return

    const trimmedName = keyFormDraft.name.trim()
    const nameLen = Array.from(trimmedName).length
    if (nameLen === 0 || nameLen > MAX_KEY_NAME_CODE_POINTS) {
      keysFeedback = {
        tone: 'error',
        message: `Enter a key name between 1 and ${MAX_KEY_NAME_CODE_POINTS} characters.`,
      }
      renderPage()
      return
    }

    const selectedScopes = API_KEY_SCOPE_DEFINITIONS.filter(
      (def) => keyFormDraft.scopes[def.scope],
    ).map((def) => def.scope)

    if (selectedScopes.length === 0) {
      keysFeedback = {
        tone: 'error',
        message: 'Select at least one scope (review, security, or read) for the API key.',
      }
      renderPage()
      return
    }

    supersedeActiveLoads()
    creatingKey = true
    keysFeedback = null
    renderPage()

    try {
      const raw = await requestBillingJson(
        fetchImpl,
        '/v1/me/api-keys',
        {
          method: 'POST',
          body: { name: trimmedName, scopes: selectedScopes },
          signal,
        },
        'Could not create personal API key',
      )
      if (signal.aborted) return
      supersedeActiveLoads()
      const created = parseCreateApiKeyResponse(raw)
      apiKeys = [created.key, ...apiKeys.filter((item) => item.id !== created.key.id)]
      if (billing) {
        billing = {
          ...billing,
          usage: {
            ...billing.usage,
            api_keys_count: apiKeys.length,
          },
        }
      }
      revealedSecret = {
        keyId: created.key.id,
        keyName: created.key.name,
        secret: created.secret,
        copyStatus: 'idle',
        curlCopyStatus: 'idle',
      }
      keyFormDraft.name = ''
      creatingKey = false
      keysFeedback = {
        tone: 'ok',
        message: `Created API key "${created.key.name}". Copy your secret now — it is shown once.`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      creatingKey = false
      keysFeedback = {
        tone: 'error',
        message:
          error instanceof BillingApiError
            ? error.message
            : 'Could not create API key right now. Please try again.',
      }
      renderPage()
    }
  }

  async function handleCopySecret(keyId: string, secret: string): Promise<void> {
    if (signal.aborted || !revealedSecret || revealedSecret.keyId !== keyId) return
    const clipboard =
      typeof navigator !== 'undefined' && navigator.clipboard ? navigator.clipboard : undefined
    if (!clipboard || typeof clipboard.writeText !== 'function') {
      revealedSecret = { ...revealedSecret, copyStatus: 'failed' }
      keysFeedback = {
        tone: 'error',
        message: 'Clipboard access is unavailable here. Select the key above and copy it manually.',
      }
      renderPage()
      return
    }
    try {
      await clipboard.writeText(secret)
      if (signal.aborted || !revealedSecret || revealedSecret.keyId !== keyId) return
      revealedSecret = { ...revealedSecret, copyStatus: 'copied' }
      keysFeedback = {
        tone: 'ok',
        message: 'API key secret copied to clipboard.',
      }
      renderPage()
    } catch {
      if (signal.aborted || !revealedSecret || revealedSecret.keyId !== keyId) return
      revealedSecret = { ...revealedSecret, copyStatus: 'failed' }
      keysFeedback = {
        tone: 'error',
        message: 'Could not copy automatically. Select the key above and copy it manually.',
      }
      renderPage()
    }
  }

  async function handleCopyCurlCommand(keyId: string, secret: string): Promise<void> {
    if (signal.aborted || !revealedSecret || revealedSecret.keyId !== keyId) return
    const clipboard =
      typeof navigator !== 'undefined' && navigator.clipboard ? navigator.clipboard : undefined
    if (!clipboard || typeof clipboard.writeText !== 'function') {
      revealedSecret = { ...revealedSecret, curlCopyStatus: 'failed' }
      keysFeedback = {
        tone: 'error',
        message:
          'Clipboard access is unavailable here. Copy the key above and use the Quick CLI / API Usage snippet below.',
      }
      renderPage()
      return
    }
    try {
      await clipboard.writeText(buildApiKeyCurlCommand(secret))
      if (signal.aborted || !revealedSecret || revealedSecret.keyId !== keyId) return
      revealedSecret = { ...revealedSecret, curlCopyStatus: 'copied' }
      keysFeedback = {
        tone: 'ok',
        message:
          'cURL command copied to clipboard — reviews auto-sync to your Dashboard, Analytics, and Triage queue.',
      }
      renderPage()
    } catch {
      if (signal.aborted || !revealedSecret || revealedSecret.keyId !== keyId) return
      revealedSecret = { ...revealedSecret, curlCopyStatus: 'failed' }
      keysFeedback = {
        tone: 'error',
        message:
          'Could not copy cURL command automatically. Copy the key above and paste it into the Quick CLI / API Usage snippet.',
      }
      renderPage()
    }
  }

  async function handleRevokeApiKey(key: ApiKeyRecord): Promise<void> {
    if (signal.aborted || !billing || revokingKeyIds.has(key.id)) return

    supersedeActiveLoads()
    revokingKeyIds.add(key.id)
    keysFeedback = null
    renderPage()

    try {
      const raw = await requestBillingJson(
        fetchImpl,
        `/v1/me/api-keys/${encodeURIComponent(key.id)}`,
        { method: 'DELETE', signal },
        'Could not revoke API key',
      )
      if (signal.aborted) return
      supersedeActiveLoads()
      parseDeleteApiKeyResponse(raw)
      revokingKeyIds.delete(key.id)
      apiKeys = apiKeys.filter((item) => item.id !== key.id)
      if (billing) {
        billing = {
          ...billing,
          usage: {
            ...billing.usage,
            api_keys_count: apiKeys.length,
          },
        }
      }
      if (revealedSecret?.keyId === key.id) {
        revealedSecret = null
      }
      keysFeedback = {
        tone: 'ok',
        message: `Revoked API key "${key.name}".`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      revokingKeyIds.delete(key.id)
      keysFeedback = {
        tone: 'error',
        message:
          error instanceof BillingApiError
            ? error.message
            : `Could not revoke API key "${key.name}" right now.`,
      }
      renderPage()
    }
  }

  void loadBillingData(false)

  return () => {
    externalSignal?.removeEventListener('abort', onExternalAbort)
    mountController.abort()
    renderController?.abort()
    revealedSecret = null
    clearMountedDom()
  }
}
