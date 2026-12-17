import './styles/triage.css'

export type TriageSeverity = 'critical' | 'high' | 'medium' | 'low'
export type TriagePriority = 'p0' | 'p1' | 'p2'
export type TriageStatus = 'open' | 'in_progress' | 'resolved' | 'dismissed'
export type TriageSource = 'manual' | 'review'

export type TriageStatusFilter = 'all' | TriageStatus
export type TriagePriorityFilter = 'all' | TriagePriority
export type TriageSavedView = 'action_needed' | 'high_critical' | 'resolved' | 'all'

export type TriageItem = Readonly<{
  id: string
  title: string
  repository: string
  pull_request?: string
  pull_request_url?: string
  job_id?: string
  severity: TriageSeverity
  priority: TriagePriority
  status: TriageStatus
  assignee?: string
  notes?: string
  source: TriageSource
  created_at: string
  updated_at: string
}>

export type TriageSummary = Readonly<{
  open: number
  in_progress: number
  resolved: number
  dismissed: number
  high_priority: number
}>

export type TriageListPayload = Readonly<{
  items: readonly TriageItem[]
  summary: TriageSummary
}>

export type CreateTriageInput = Readonly<{
  title: string
  repository: string
  pull_request?: string
  pull_request_url?: string
  severity?: TriageSeverity
  priority?: TriagePriority
  assignee?: string
  notes?: string
}>

export type PatchTriageInput = Readonly<{
  status?: TriageStatus
  priority?: TriagePriority
  assignee?: string
  notes?: string
}>

export type CreateTriageDraft = {
  title: string
  repository: string
  pull_request: string
  pull_request_url: string
  severity: TriageSeverity
  priority: TriagePriority
  assignee: string
  notes: string
}

export type TriageFilterState = Readonly<{
  status: TriageStatusFilter
  priority: TriagePriorityFilter
  search: string
  savedView?: TriageSavedView | null
}>

export type MountTriagePageOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export class TriageApiError extends Error {
  readonly status: number

  constructor(message: string, status: number) {
    super(message)
    this.name = 'TriageApiError'
    this.status = status
  }
}

const VALID_SEVERITIES: readonly TriageSeverity[] = ['critical', 'high', 'medium', 'low'] as const
const VALID_PRIORITIES: readonly TriagePriority[] = ['p0', 'p1', 'p2'] as const
const VALID_STATUSES: readonly TriageStatus[] = ['open', 'in_progress', 'resolved', 'dismissed'] as const
const VALID_SOURCES: readonly TriageSource[] = ['manual', 'review'] as const

const GITHUB_OWNER_PATTERN = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/
const GITHUB_REPO_PATTERN = /^[A-Za-z0-9._-]{1,100}$/
const GITHUB_PR_PATH_PATTERN =
  /^\/([A-Za-z0-9](?:[A-Za-z0-9-]{0,38}))\/([A-Za-z0-9._-]{1,100})\/pull\/([1-9][0-9]*)\/?$/

const STATUS_LABELS: Record<TriageStatus, string> = {
  open: 'Open',
  in_progress: 'In Progress',
  resolved: 'Resolved',
  dismissed: 'Dismissed',
}

const SEVERITY_LABELS: Record<TriageSeverity, string> = {
  critical: 'Critical',
  high: 'High',
  medium: 'Medium',
  low: 'Low',
}

const PRIORITY_LABELS: Record<TriagePriority, string> = {
  p0: 'P0',
  p1: 'P1',
  p2: 'P2',
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isValidRepoSegment(repo: string): boolean {
  if (!GITHUB_REPO_PATTERN.test(repo)) return false
  if (repo === '.' || repo === '..') return false
  if (repo.startsWith('.') || repo.endsWith('.')) return false
  return true
}

export function isValidTriageRepo(value: string): boolean {
  const trimmed = value.trim()
  const parts = trimmed.split('/')
  if (parts.length !== 2) return false
  const [owner, repo] = parts
  if (!owner || !repo) return false
  if (!GITHUB_OWNER_PATTERN.test(owner)) return false
  return isValidRepoSegment(repo)
}

export function isSafeGitHubPrUrl(raw: string | undefined): raw is string {
  if (typeof raw !== 'string') return false
  const trimmed = raw.trim()
  if (!trimmed || !trimmed.startsWith('https://github.com/')) return false
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return false
  }
  if (parsed.protocol !== 'https:') return false
  if (parsed.hostname !== 'github.com') return false
  if (parsed.username || parsed.password || parsed.port) return false
  if (parsed.search || parsed.hash) return false
  const match = GITHUB_PR_PATH_PATTERN.exec(parsed.pathname)
  if (!match) return false
  const repo = match[2]
  return Boolean(repo && isValidRepoSegment(repo))
}

export function buildSafeGitHubRepoUrl(repository: string): string | null {
  if (!isValidTriageRepo(repository)) return null
  const [owner, repo] = repository.trim().split('/')
  return `https://github.com/${owner}/${repo}`
}

function extractPrLabelFromUrl(url: string): string {
  const match = /\/pull\/([1-9][0-9]*)\/?$/.exec(url)
  return match ? `PR #${match[1]}` : 'View PR'
}

export function parseTriageSeverity(value: unknown): TriageSeverity | null {
  if (typeof value !== 'string') return null
  return (VALID_SEVERITIES as readonly string[]).includes(value) ? (value as TriageSeverity) : null
}

export function parseTriagePriority(value: unknown): TriagePriority | null {
  if (typeof value !== 'string') return null
  return (VALID_PRIORITIES as readonly string[]).includes(value) ? (value as TriagePriority) : null
}

export function parseTriageStatus(value: unknown): TriageStatus | null {
  if (typeof value !== 'string') return null
  return (VALID_STATUSES as readonly string[]).includes(value) ? (value as TriageStatus) : null
}

export function parseTriageSource(value: unknown): TriageSource | null {
  if (typeof value !== 'string') return null
  return (VALID_SOURCES as readonly string[]).includes(value) ? (value as TriageSource) : null
}

function readOptionalTrimmedString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  return trimmed.length > 0 ? trimmed : undefined
}

function readNonNegativeInt(value: unknown): number | null {
  if (typeof value !== 'number' || !Number.isFinite(value) || value < 0 || !Number.isInteger(value)) {
    return null
  }
  return value
}

export function parseTriageItem(raw: unknown): TriageItem | null {
  if (!isRecord(raw)) return null
  const id = readOptionalTrimmedString(raw.id)
  const title = readOptionalTrimmedString(raw.title)
  const repository = readOptionalTrimmedString(raw.repository)
  const severity = parseTriageSeverity(raw.severity)
  const priority = parseTriagePriority(raw.priority)
  const status = parseTriageStatus(raw.status)
  const source = raw.source === undefined ? 'manual' : parseTriageSource(raw.source)
  const created_at = typeof raw.created_at === 'string' ? raw.created_at : null
  const updated_at = typeof raw.updated_at === 'string' ? raw.updated_at : created_at

  if (!id || !title || !repository || !severity || !priority || !status || !source || !created_at || !updated_at) {
    return null
  }

  const pull_request = readOptionalTrimmedString(raw.pull_request)
  const rawPrUrl = readOptionalTrimmedString(raw.pull_request_url)
  const pull_request_url = rawPrUrl && isSafeGitHubPrUrl(rawPrUrl) ? rawPrUrl : undefined
  const job_id = readOptionalTrimmedString(raw.job_id)
  const assignee = readOptionalTrimmedString(raw.assignee)
  const notes = readOptionalTrimmedString(raw.notes)

  return {
    id,
    title,
    repository,
    ...(pull_request ? { pull_request } : {}),
    ...(pull_request_url ? { pull_request_url } : {}),
    ...(job_id ? { job_id } : {}),
    severity,
    priority,
    status,
    ...(assignee ? { assignee } : {}),
    ...(notes ? { notes } : {}),
    source,
    created_at,
    updated_at,
  }
}

export function computeTriageSummary(items: readonly TriageItem[]): TriageSummary {
  let open = 0
  let in_progress = 0
  let resolved = 0
  let dismissed = 0
  let high_priority = 0

  for (const item of items) {
    if (item.status === 'open') open += 1
    else if (item.status === 'in_progress') in_progress += 1
    else if (item.status === 'resolved') resolved += 1
    else if (item.status === 'dismissed') dismissed += 1

    if (item.priority === 'p0' && (item.status === 'open' || item.status === 'in_progress')) {
      high_priority += 1
    }
  }

  return { open, in_progress, resolved, dismissed, high_priority }
}

export function parseTriageSummary(raw: unknown, fallbackItems: readonly TriageItem[]): TriageSummary {
  if (!isRecord(raw)) return computeTriageSummary(fallbackItems)
  const open = readNonNegativeInt(raw.open)
  const in_progress = readNonNegativeInt(raw.in_progress)
  const resolved = readNonNegativeInt(raw.resolved)
  const dismissed = readNonNegativeInt(raw.dismissed)
  const high_priority = readNonNegativeInt(raw.high_priority)
  if (
    open === null ||
    in_progress === null ||
    resolved === null ||
    dismissed === null ||
    high_priority === null
  ) {
    return computeTriageSummary(fallbackItems)
  }
  return { open, in_progress, resolved, dismissed, high_priority }
}

export function parseTriageListResponse(raw: unknown): TriageListPayload {
  if (!isRecord(raw) || !Array.isArray(raw.items)) {
    throw new TriageApiError('Received an invalid triage queue payload from the server.', 502)
  }
  const items: TriageItem[] = []
  for (const entry of raw.items) {
    const parsed = parseTriageItem(entry)
    if (parsed) items.push(parsed)
  }
  const summary = parseTriageSummary(raw.summary, items)
  return { items, summary }
}

export function parseTriageItemResponse(raw: unknown): TriageItem {
  if (!isRecord(raw)) {
    throw new TriageApiError('Received an invalid triage item payload from the server.', 502)
  }
  const parsed = parseTriageItem(raw.item)
  if (!parsed) {
    throw new TriageApiError('Received a malformed triage item from the server.', 502)
  }
  return parsed
}

export function parseTriageDeleteResponse(raw: unknown): true {
  if (!isRecord(raw) || raw.deleted !== true) {
    throw new TriageApiError('Unexpected response while deleting triage item.', 502)
  }
  return true
}

export type CreateTriageValidationResult =
  | Readonly<{ ok: true; payload: CreateTriageInput }>
  | Readonly<{ ok: false; error: string }>

export function validateCreateTriageDraft(draft: CreateTriageDraft): CreateTriageValidationResult {
  const title = draft.title.trim()
  if (!title) {
    return { ok: false, error: 'Title is required.' }
  }
  if (title.length > 200) {
    return { ok: false, error: 'Title must be 200 characters or fewer.' }
  }

  const repository = draft.repository.trim()
  if (!repository) {
    return { ok: false, error: 'Repository is required (owner/repo).' }
  }
  if (!isValidTriageRepo(repository)) {
    return { ok: false, error: 'Enter repository as owner/repo (for example, veriforge/core).' }
  }

  const pull_request = draft.pull_request.trim()
  if (pull_request.length > 64) {
    return { ok: false, error: 'Pull request reference must be 64 characters or fewer.' }
  }

  const pull_request_url = draft.pull_request_url.trim()
  if (pull_request_url && !isSafeGitHubPrUrl(pull_request_url)) {
    return {
      ok: false,
      error: 'Pull request URL must be a valid https://github.com/<owner>/<repo>/pull/<number> URL.',
    }
  }

  const severity = parseTriageSeverity(draft.severity)
  if (!severity) {
    return { ok: false, error: 'Select a valid severity level.' }
  }

  const priority = parseTriagePriority(draft.priority)
  if (!priority) {
    return { ok: false, error: 'Select a valid priority level.' }
  }

  const assignee = draft.assignee.trim()
  if (assignee.length > 80) {
    return { ok: false, error: 'Assignee must be 80 characters or fewer.' }
  }

  const notes = draft.notes.trim()
  if (notes.length > 2000) {
    return { ok: false, error: 'Notes must be 2000 characters or fewer.' }
  }

  return {
    ok: true,
    payload: {
      title,
      repository,
      ...(pull_request ? { pull_request } : {}),
      ...(pull_request_url ? { pull_request_url } : {}),
      severity,
      priority,
      ...(assignee ? { assignee } : {}),
      ...(notes ? { notes } : {}),
    },
  }
}

export function filterTriageItems(
  items: readonly TriageItem[],
  filters: TriageFilterState,
): readonly TriageItem[] {
  const query = filters.search.trim().toLowerCase()
  return items.filter((item) => {
    if (filters.savedView === 'action_needed') {
      if (item.status !== 'open' && item.status !== 'in_progress') return false
    } else if (filters.savedView === 'high_critical') {
      const isActionable = item.status === 'open' || item.status === 'in_progress'
      const isSevere = item.severity === 'critical' || item.severity === 'high'
      if (!isActionable || !isSevere) return false
    } else if (filters.savedView === 'resolved') {
      if (item.status !== 'resolved') return false
    }
    if (filters.status !== 'all' && item.status !== filters.status) return false
    if (filters.priority !== 'all' && item.priority !== filters.priority) return false
    if (!query) return true
    const haystack = [item.title, item.repository, item.assignee ?? ''].join(' ').toLowerCase()
    return haystack.includes(query)
  })
}

async function readJsonSafe(response: Response): Promise<unknown> {
  try {
    return await response.json()
  } catch {
    return null
  }
}

function extractApiErrorMessage(body: unknown, status: number, fallback: string): string {
  if (status === 401) {
    return 'Your session expired. Sign in again to access your triage queue.'
  }
  if (isRecord(body)) {
    if (typeof body.error === 'string' && body.error.trim()) return body.error.trim()
    if (typeof body.message === 'string' && body.message.trim()) return body.message.trim()
  }
  return fallback
}

type RequestOptions = Readonly<{
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export async function fetchTriageQueue(options: RequestOptions = {}): Promise<TriageListPayload> {
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  const response = await fetchFn('/v1/me/triage', {
    method: 'GET',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
    },
    signal: options.signal,
  })
  const body = await readJsonSafe(response)
  if (!response.ok) {
    throw new TriageApiError(
      extractApiErrorMessage(body, response.status, 'Could not load your triage queue.'),
      response.status,
    )
  }
  return parseTriageListResponse(body)
}

export async function createTriageItem(
  input: CreateTriageInput,
  options: RequestOptions = {},
): Promise<TriageItem> {
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  const response = await fetchFn('/v1/me/triage', {
    method: 'POST',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(input),
    signal: options.signal,
  })
  const body = await readJsonSafe(response)
  if (!response.ok) {
    throw new TriageApiError(
      extractApiErrorMessage(body, response.status, 'Could not create triage item.'),
      response.status,
    )
  }
  return parseTriageItemResponse(body)
}

export async function updateTriageItem(
  id: string,
  patch: PatchTriageInput,
  options: RequestOptions = {},
): Promise<TriageItem> {
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  const response = await fetchFn(`/v1/me/triage/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(patch),
    signal: options.signal,
  })
  const body = await readJsonSafe(response)
  if (!response.ok) {
    throw new TriageApiError(
      extractApiErrorMessage(body, response.status, 'Could not update triage item.'),
      response.status,
    )
  }
  return parseTriageItemResponse(body)
}

export async function deleteTriageItem(
  id: string,
  options: RequestOptions = {},
): Promise<void> {
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  const response = await fetchFn(`/v1/me/triage/${encodeURIComponent(id)}`, {
    method: 'DELETE',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
    },
    signal: options.signal,
  })
  const body = await readJsonSafe(response)
  if (!response.ok) {
    throw new TriageApiError(
      extractApiErrorMessage(body, response.status, 'Could not delete triage item.'),
      response.status,
    )
  }
  parseTriageDeleteResponse(body)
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

function formatDate(iso: string | undefined): string {
  if (!iso) return 'Just now'
  const date = new Date(iso)
  if (Number.isNaN(date.valueOf())) return 'Just now'
  return new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(date)
}

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
  triageId?: string
  itemIndex?: number
  selectionStart?: number | null
  selectionEnd?: number | null
}>

type WalkableElement = HTMLElement & {
  children?: ArrayLike<unknown>
  disabled?: boolean
  hidden?: boolean
  dataset?: Record<string, string>
  id?: string
  tagName?: string
  selectionStart?: number | null
  selectionEnd?: number | null
  setSelectionRange?: (start: number, end: number) => void
}

function isHiddenElement(node: WalkableElement): boolean {
  return Boolean(node.hidden)
}

function isDisabledElement(node: WalkableElement): boolean {
  return Boolean(node.disabled)
}

function collectVisibleTriageCards(root: HTMLElement): WalkableElement[] {
  const cards: WalkableElement[] = []
  const walk = (node: unknown): void => {
    if (!node || typeof node !== 'object') return
    const candidate = node as WalkableElement
    if (isHiddenElement(candidate)) return
    if (candidate.tagName === 'ARTICLE' && candidate.dataset?.triageId) {
      cards.push(candidate)
      return
    }
    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        walk(candidate.children[i])
      }
    }
  }
  walk(root)
  return cards
}

function findFirstInteractiveIn(node: unknown): WalkableElement | null {
  let fallbackLink: WalkableElement | null = null
  const walk = (current: unknown): WalkableElement | null => {
    if (!current || typeof current !== 'object') return null
    const candidate = current as WalkableElement
    if (isHiddenElement(candidate)) return null
    const tag = candidate.tagName
    if (!isDisabledElement(candidate) && typeof candidate.focus === 'function') {
      if (tag === 'BUTTON' || tag === 'SELECT' || tag === 'INPUT' || tag === 'TEXTAREA') {
        return candidate
      }
      if (!fallbackLink && tag === 'A') {
        fallbackLink = candidate
      }
    }
    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i])
        if (hit) return hit
      }
    }
    return null
  }
  return walk(node) ?? fallbackLink
}

function findFallbackHeading(root: HTMLElement): WalkableElement | null {
  const walk = (node: unknown): WalkableElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as WalkableElement
    if (isHiddenElement(candidate)) return null
    if (candidate.dataset?.focusFallback === 'heading' && typeof candidate.focus === 'function') {
      return candidate
    }
    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i])
        if (hit) return hit
      }
    }
    return null
  }
  return walk(root)
}

function captureActiveFocus(container: HTMLElement): FocusSnapshot | null {
  if (typeof document === 'undefined') return null
  const active = document.activeElement as WalkableElement | null
  if (!active) return null
  const isInside =
    typeof container.contains === 'function' ? container.contains(active) : active === container
  if (!isInside) return null
  const focusKey = active.dataset?.focusKey?.trim() || undefined
  const id = typeof active.id === 'string' && active.id.trim() ? active.id.trim() : undefined
  let triageId = active.dataset?.triageId?.trim() || undefined

  const cards = collectVisibleTriageCards(container)
  let itemIndex: number | undefined
  if (triageId) {
    const idx = cards.findIndex((card) => card.dataset?.triageId === triageId)
    if (idx >= 0) itemIndex = idx
  } else {
    const idx = cards.findIndex(
      (card) => typeof card.contains === 'function' && card.contains(active),
    )
    if (idx >= 0) {
      itemIndex = idx
      triageId = cards[idx]?.dataset?.triageId?.trim() || undefined
    }
  }
  if (!focusKey && !id && !triageId) return null

  const selectionStart = typeof active.selectionStart === 'number' ? active.selectionStart : null
  const selectionEnd = typeof active.selectionEnd === 'number' ? active.selectionEnd : null
  return { focusKey, id, triageId, itemIndex, selectionStart, selectionEnd }
}

function findFocusableBySnapshot(root: HTMLElement, snapshot: FocusSnapshot): WalkableElement | null {
  // Walk the rendered tree directly without interpolating arbitrary strings into CSS selectors,
  // and skip hidden subtrees or disabled controls so focus never lands on an inert element.
  let idMatch: WalkableElement | null = null
  const walk = (node: unknown): WalkableElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as WalkableElement
    if (isHiddenElement(candidate)) return null
    if (!isDisabledElement(candidate) && typeof candidate.focus === 'function') {
      if (snapshot.focusKey && candidate.dataset?.focusKey === snapshot.focusKey) {
        return candidate
      }
      if (!idMatch && snapshot.id && candidate.id === snapshot.id) {
        idMatch = candidate
      }
    }
    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i])
        if (hit) return hit
      }
    }
    return null
  }
  return walk(root) ?? idMatch
}

function findFallbackFocusTarget(root: HTMLElement, snapshot: FocusSnapshot): WalkableElement | null {
  if (typeof snapshot.itemIndex === 'number') {
    const cards = collectVisibleTriageCards(root)
    if (cards.length > 0) {
      const nextCard = cards[Math.min(snapshot.itemIndex, cards.length - 1)]
      const interactive = nextCard ? findFirstInteractiveIn(nextCard) : null
      if (interactive) return interactive
    }
  }
  return findFallbackHeading(root)
}

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return
  const exact = findFocusableBySnapshot(root, snapshot)
  const target = exact ?? findFallbackFocusTarget(root, snapshot)
  if (!target || typeof target.focus !== 'function') return
  target.focus({ preventScroll: true })
  if (
    exact &&
    typeof target.setSelectionRange === 'function' &&
    typeof snapshot.selectionStart === 'number' &&
    typeof snapshot.selectionEnd === 'number'
  ) {
    try {
      target.setSelectionRange(snapshot.selectionStart, snapshot.selectionEnd)
    } catch {
      // Non-selectable input types ignore selection ranges safely.
    }
  }
}

function defaultCreateDraft(): CreateTriageDraft {
  return {
    title: '',
    repository: '',
    pull_request: '',
    pull_request_url: '',
    severity: 'high',
    priority: 'p1',
    assignee: '',
    notes: '',
  }
}

function quickStatusActionsFor(
  status: TriageStatus,
): readonly Readonly<{ label: string; nextStatus: TriageStatus; tone: string; action: string }>[] {
  if (status === 'open') {
    return [
      { label: 'Start', nextStatus: 'in_progress', tone: 'vf-triage-btn-amber', action: 'start' },
      { label: 'Resolve', nextStatus: 'resolved', tone: 'vf-triage-btn-emerald', action: 'resolve' },
      { label: 'Dismiss', nextStatus: 'dismissed', tone: '', action: 'dismiss' },
    ]
  }
  if (status === 'in_progress') {
    return [
      { label: 'Resolve', nextStatus: 'resolved', tone: 'vf-triage-btn-emerald', action: 'resolve' },
      { label: 'Dismiss', nextStatus: 'dismissed', tone: '', action: 'dismiss' },
      { label: 'Reopen', nextStatus: 'open', tone: '', action: 'reopen' },
    ]
  }
  if (status === 'resolved') {
    return [
      { label: 'Reopen', nextStatus: 'open', tone: '', action: 'reopen' },
      { label: 'Dismiss', nextStatus: 'dismissed', tone: '', action: 'dismiss' },
    ]
  }
  return [{ label: 'Reopen', nextStatus: 'open', tone: '', action: 'reopen' }]
}

export function mountTriagePage(
  container: HTMLElement,
  options: MountTriagePageOptions = {},
): () => void {
  const mountController = new AbortController()
  const { signal } = mountController
  let renderController: AbortController | null = null
  let mountedRoot: HTMLElement | null = null

  const onExternalAbort = (): void => {
    mountController.abort()
  }

  if (options.signal) {
    if (options.signal.aborted) {
      mountController.abort()
      return () => {}
    }
    options.signal.addEventListener('abort', onExternalAbort, { once: true })
  }

  // Register a single mount-level abort listener so re-renders never accumulate listeners.
  signal.addEventListener(
    'abort',
    () => {
      renderController?.abort()
    },
    { once: true },
  )

  let loadEpoch = 0
  let loading = true
  let loadError: string | null = null
  let items: readonly TriageItem[] = []
  let summary: TriageSummary = computeTriageSummary([])

  let savedView: TriageSavedView | null = 'all'
  let statusFilter: TriageStatusFilter = 'all'
  let priorityFilter: TriagePriorityFilter = 'all'
  let searchQuery = ''

  let isCreateFormOpen = false
  let createDraft: CreateTriageDraft = defaultCreateDraft()
  let createError: string | null = null
  let creating = false

  let bannerFeedback: Readonly<{ tone: 'ok' | 'error'; message: string }> | null = null
  const busyItemIds = new Set<string>()

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function buildHeader(rSignal: AbortSignal): HTMLElement {
    const header = el('header', undefined, 'vf-triage-header')

    const copy = el('div', undefined, 'vf-triage-header-copy')
    const titleRow = el('div', undefined, 'vf-triage-title-row')
    const heading = el('h1', 'PR & Finding Triage')
    heading.tabIndex = -1
    heading.setAttribute('tabindex', '-1')
    heading.dataset.focusFallback = 'heading'
    titleRow.append(heading)

    const liveBadge = el('span', undefined, 'vf-triage-live-badge')
    liveBadge.append(
      el('span', undefined, 'vf-triage-live-dot'),
      el('span', 'Live · Tenant Isolated'),
    )
    titleRow.append(liveBadge)

    copy.append(
      titleRow,
      el(
        'p',
        'Prioritize, assign, and resolve pull request findings across your isolated workspace.',
        'vf-triage-subtitle',
      ),
    )

    const actions = el('div', undefined, 'vf-triage-header-actions')

    const newBtn = el(
      'button',
      isCreateFormOpen ? 'Close Form' : '+ New Item',
      'vf-triage-btn vf-triage-btn-primary',
    ) as HTMLButtonElement
    newBtn.type = 'button'
    newBtn.dataset.action = 'toggle-create-form'
    newBtn.dataset.focusKey = 'triage-toggle-create'
    newBtn.setAttribute('aria-expanded', isCreateFormOpen ? 'true' : 'false')
    newBtn.addEventListener(
      'click',
      () => {
        isCreateFormOpen = !isCreateFormOpen
        createError = null
        render()
      },
      { signal: rSignal },
    )

    const reviewBtn = el('button', 'Run PR Review →', 'vf-triage-btn') as HTMLButtonElement
    reviewBtn.type = 'button'
    reviewBtn.dataset.action = 'run-pr-review'
    reviewBtn.dataset.focusKey = 'triage-run-review'
    reviewBtn.addEventListener(
      'click',
      () => {
        options.onNavigate?.('/review')
      },
      { signal: rSignal },
    )

    const refreshBtn = el('button', 'Refresh', 'vf-triage-btn') as HTMLButtonElement
    refreshBtn.type = 'button'
    refreshBtn.dataset.action = 'refresh-triage'
    refreshBtn.dataset.focusKey = 'triage-refresh'
    refreshBtn.disabled = loading
    refreshBtn.addEventListener(
      'click',
      () => {
        void loadTriage(items.length > 0 && !loadError)
      },
      { signal: rSignal },
    )

    actions.append(newBtn, reviewBtn, refreshBtn)
    header.append(copy, actions)
    return header
  }

  function buildKpiGrid(): HTMLElement {
    const grid = el('section', undefined, 'vf-triage-kpis')
    grid.setAttribute('aria-label', 'Triage summary metrics')

    const cards: readonly Readonly<{
      key: string
      label: string
      value: number
      hint: string
      accentClass: string
    }>[] = [
      {
        key: 'open',
        label: 'Open',
        value: summary.open,
        hint: 'Awaiting initial triage',
        accentClass: '',
      },
      {
        key: 'in_progress',
        label: 'In Progress',
        value: summary.in_progress,
        hint: 'Actively being investigated',
        accentClass: 'is-amber',
      },
      {
        key: 'resolved',
        label: 'Resolved',
        value: summary.resolved,
        hint: 'Fixed and verified',
        accentClass: 'is-emerald',
      },
      {
        key: 'high_priority',
        label: 'High Priority (P0)',
        value: summary.high_priority,
        hint: 'Urgent P0 findings',
        accentClass: 'is-crimson',
      },
    ]

    for (const card of cards) {
      const box = el('article', undefined, 'vf-triage-kpi')
      box.dataset.kpi = card.key
      box.append(
        el('span', card.label, 'vf-triage-kpi-label'),
        el(
          'strong',
          String(card.value),
          card.accentClass ? `vf-triage-kpi-value ${card.accentClass}` : 'vf-triage-kpi-value',
        ),
        el('span', card.hint, 'vf-triage-kpi-hint'),
      )
      grid.append(box)
    }

    return grid
  }

  function buildCreateFormPanel(rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-triage-panel vf-triage-create-panel')
    panel.id = 'vf-triage-create-panel'
    panel.hidden = !isCreateFormOpen

    const head = el('div', undefined, 'vf-triage-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'New Triage Item'),
      el('p', 'Track a PR finding or security issue directly inside your isolated queue.'),
    )
    head.append(headCopy)

    const errorEl = el('div', createError ?? '', 'vf-triage-feedback is-error')
    errorEl.setAttribute('role', 'alert')
    errorEl.dataset.role = 'create-error'
    errorEl.hidden = !createError

    const form = el('form', undefined, 'vf-triage-form') as HTMLFormElement
    form.noValidate = true
    form.dataset.form = 'create-triage'

    // Row 1: Title + Repository
    const row1 = el('div', undefined, 'vf-triage-form-grid')

    const titleField = el('div', undefined, 'vf-triage-field')
    const titleLabel = el('label', 'Title *', 'vf-triage-label') as HTMLLabelElement
    titleLabel.htmlFor = 'vf-triage-title'
    const titleInput = el('input', undefined, 'vf-triage-input') as HTMLInputElement
    titleInput.id = 'vf-triage-title'
    titleInput.name = 'title'
    titleInput.type = 'text'
    titleInput.placeholder = 'SQL injection risk in PR diff parser'
    titleInput.value = createDraft.title
    titleInput.disabled = creating
    titleInput.dataset.focusKey = 'create-title'
    titleInput.addEventListener(
      'input',
      () => {
        createDraft.title = titleInput.value
      },
      { signal: rSignal },
    )
    titleField.append(titleLabel, titleInput)

    const repoField = el('div', undefined, 'vf-triage-field')
    const repoLabel = el('label', 'Repository (owner/repo) *', 'vf-triage-label') as HTMLLabelElement
    repoLabel.htmlFor = 'vf-triage-repo'
    const repoInput = el('input', undefined, 'vf-triage-input') as HTMLInputElement
    repoInput.id = 'vf-triage-repo'
    repoInput.name = 'repository'
    repoInput.type = 'text'
    repoInput.placeholder = 'veriforge/core'
    repoInput.value = createDraft.repository
    repoInput.disabled = creating
    repoInput.dataset.focusKey = 'create-repository'
    repoInput.addEventListener(
      'input',
      () => {
        createDraft.repository = repoInput.value
      },
      { signal: rSignal },
    )
    repoField.append(repoLabel, repoInput)

    row1.append(titleField, repoField)

    // Row 2: Severity + Priority + Assignee
    const row2 = el('div', undefined, 'vf-triage-form-grid-3')

    const severityField = el('div', undefined, 'vf-triage-field')
    const severityLabel = el('label', 'Severity', 'vf-triage-label') as HTMLLabelElement
    severityLabel.htmlFor = 'vf-triage-severity'
    const severitySelect = el('select', undefined, 'vf-triage-select') as HTMLSelectElement
    severitySelect.id = 'vf-triage-severity'
    severitySelect.name = 'severity'
    severitySelect.disabled = creating
    severitySelect.dataset.focusKey = 'create-severity'
    for (const sev of VALID_SEVERITIES) {
      const opt = el('option', SEVERITY_LABELS[sev]) as HTMLOptionElement
      opt.value = sev
      opt.selected = createDraft.severity === sev
      severitySelect.append(opt)
    }
    severitySelect.value = createDraft.severity
    severitySelect.addEventListener(
      'change',
      () => {
        const parsed = parseTriageSeverity(severitySelect.value)
        if (parsed) createDraft.severity = parsed
      },
      { signal: rSignal },
    )
    severityField.append(severityLabel, severitySelect)

    const priorityField = el('div', undefined, 'vf-triage-field')
    const priorityLabel = el('label', 'Priority', 'vf-triage-label') as HTMLLabelElement
    priorityLabel.htmlFor = 'vf-triage-priority'
    const prioritySelect = el('select', undefined, 'vf-triage-select') as HTMLSelectElement
    prioritySelect.id = 'vf-triage-priority'
    prioritySelect.name = 'priority'
    prioritySelect.disabled = creating
    prioritySelect.dataset.focusKey = 'create-priority'
    for (const prio of VALID_PRIORITIES) {
      const opt = el('option', PRIORITY_LABELS[prio]) as HTMLOptionElement
      opt.value = prio
      opt.selected = createDraft.priority === prio
      prioritySelect.append(opt)
    }
    prioritySelect.value = createDraft.priority
    prioritySelect.addEventListener(
      'change',
      () => {
        const parsed = parseTriagePriority(prioritySelect.value)
        if (parsed) createDraft.priority = parsed
      },
      { signal: rSignal },
    )
    priorityField.append(priorityLabel, prioritySelect)

    const assigneeField = el('div', undefined, 'vf-triage-field')
    const assigneeLabel = el('label', 'Assignee', 'vf-triage-label') as HTMLLabelElement
    assigneeLabel.htmlFor = 'vf-triage-assignee'
    const assigneeInput = el('input', undefined, 'vf-triage-input') as HTMLInputElement
    assigneeInput.id = 'vf-triage-assignee'
    assigneeInput.name = 'assignee'
    assigneeInput.type = 'text'
    assigneeInput.placeholder = '@alice'
    assigneeInput.value = createDraft.assignee
    assigneeInput.disabled = creating
    assigneeInput.dataset.focusKey = 'create-assignee'
    assigneeInput.addEventListener(
      'input',
      () => {
        createDraft.assignee = assigneeInput.value
      },
      { signal: rSignal },
    )
    assigneeField.append(assigneeLabel, assigneeInput)

    row2.append(severityField, priorityField, assigneeField)

    // Row 3: PR Reference + PR URL (optional)
    const row3 = el('div', undefined, 'vf-triage-form-grid')

    const prRefField = el('div', undefined, 'vf-triage-field')
    const prRefLabel = el('label', 'Pull Request (optional)', 'vf-triage-label') as HTMLLabelElement
    prRefLabel.htmlFor = 'vf-triage-pr-ref'
    const prRefInput = el('input', undefined, 'vf-triage-input') as HTMLInputElement
    prRefInput.id = 'vf-triage-pr-ref'
    prRefInput.name = 'pull_request'
    prRefInput.type = 'text'
    prRefInput.placeholder = '#142'
    prRefInput.value = createDraft.pull_request
    prRefInput.disabled = creating
    prRefInput.dataset.focusKey = 'create-pr-ref'
    prRefInput.addEventListener(
      'input',
      () => {
        createDraft.pull_request = prRefInput.value
      },
      { signal: rSignal },
    )
    prRefField.append(prRefLabel, prRefInput)

    const prUrlField = el('div', undefined, 'vf-triage-field')
    const prUrlLabel = el('label', 'GitHub PR URL (optional)', 'vf-triage-label') as HTMLLabelElement
    prUrlLabel.htmlFor = 'vf-triage-pr-url'
    const prUrlInput = el('input', undefined, 'vf-triage-input') as HTMLInputElement
    prUrlInput.id = 'vf-triage-pr-url'
    prUrlInput.name = 'pull_request_url'
    prUrlInput.type = 'url'
    prUrlInput.placeholder = 'https://github.com/veriforge/core/pull/142'
    prUrlInput.value = createDraft.pull_request_url
    prUrlInput.disabled = creating
    prUrlInput.dataset.focusKey = 'create-pr-url'
    prUrlInput.addEventListener(
      'input',
      () => {
        createDraft.pull_request_url = prUrlInput.value
      },
      { signal: rSignal },
    )
    prUrlField.append(prUrlLabel, prUrlInput)

    row3.append(prRefField, prUrlField)

    // Row 4: Notes
    const notesField = el('div', undefined, 'vf-triage-field')
    const notesLabel = el('label', 'Notes', 'vf-triage-label') as HTMLLabelElement
    notesLabel.htmlFor = 'vf-triage-notes'
    const notesInput = el('textarea', undefined, 'vf-triage-textarea') as HTMLTextAreaElement
    notesInput.id = 'vf-triage-notes'
    notesInput.name = 'notes'
    notesInput.placeholder = 'Context, reproduction steps, or remediation checklist…'
    notesInput.value = createDraft.notes
    notesInput.disabled = creating
    notesInput.dataset.focusKey = 'create-notes'
    notesInput.addEventListener(
      'input',
      () => {
        createDraft.notes = notesInput.value
      },
      { signal: rSignal },
    )
    notesField.append(notesLabel, notesInput)

    const formActions = el('div', undefined, 'vf-triage-form-actions')
    const cancelBtn = el('button', 'Cancel', 'vf-triage-btn') as HTMLButtonElement
    cancelBtn.type = 'button'
    cancelBtn.disabled = creating
    cancelBtn.dataset.action = 'cancel-create'
    cancelBtn.dataset.focusKey = 'create-cancel'
    cancelBtn.addEventListener(
      'click',
      () => {
        isCreateFormOpen = false
        createError = null
        render()
      },
      { signal: rSignal },
    )

    const submitBtn = el(
      'button',
      creating ? 'Creating…' : 'Create Item',
      'vf-triage-btn vf-triage-btn-primary',
    ) as HTMLButtonElement
    submitBtn.type = 'submit'
    submitBtn.disabled = creating
    submitBtn.dataset.action = 'submit-create'
    submitBtn.dataset.focusKey = 'create-submit'

    formActions.append(cancelBtn, submitBtn)
    form.append(row1, row2, row3, notesField, formActions)

    form.addEventListener(
      'submit',
      (evt) => {
        evt.preventDefault()
        if (creating || signal.aborted) return

        // Sync latest input values before validation
        createDraft.title = titleInput.value
        createDraft.repository = repoInput.value
        createDraft.pull_request = prRefInput.value
        createDraft.pull_request_url = prUrlInput.value
        createDraft.assignee = assigneeInput.value
        createDraft.notes = notesInput.value
        const parsedSev = parseTriageSeverity(severitySelect.value)
        if (parsedSev) createDraft.severity = parsedSev
        const parsedPrio = parseTriagePriority(prioritySelect.value)
        if (parsedPrio) createDraft.priority = parsedPrio

        const validation = validateCreateTriageDraft(createDraft)
        if (!validation.ok) {
          createError = validation.error
          render()
          return
        }

        creating = true
        createError = null
        bannerFeedback = null
        render()

        void createTriageItem(validation.payload, {
          fetchImpl: options.fetchImpl,
          signal,
        })
          .then((created) => {
            if (signal.aborted) return
            loadEpoch += 1
            loading = false
            loadError = null
            items = [created, ...items.filter((it) => it.id !== created.id)]
            summary = computeTriageSummary(items)
            creating = false
            isCreateFormOpen = false
            createDraft = defaultCreateDraft()
            createError = null
            bannerFeedback = { tone: 'ok', message: `Added "${created.title}" to your triage queue.` }
            render()
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            creating = false
            createError =
              error instanceof TriageApiError ? error.message : 'Could not create triage item.'
            render()
          })
      },
      { signal: rSignal },
    )

    panel.append(head, errorEl, form)
    return panel
  }

  function buildSavedViewsBar(rSignal: AbortSignal): HTMLElement {
    const bar = el('section', undefined, 'vf-triage-saved-views')
    bar.setAttribute('aria-label', 'Saved views')

    const left = el('div', undefined, 'vf-triage-saved-views-left')
    const label = el('span', 'Views', 'vf-triage-saved-views-label')
    const pills = el('div', undefined, 'vf-triage-saved-views-pills')
    pills.setAttribute('role', 'group')
    pills.setAttribute('aria-label', 'Quick saved views')

    const actionNeededCount = items.filter(
      (it) => it.status === 'open' || it.status === 'in_progress',
    ).length
    const highCriticalCount = items.filter(
      (it) =>
        (it.severity === 'critical' || it.severity === 'high') &&
        (it.status === 'open' || it.status === 'in_progress'),
    ).length

    const views: readonly Readonly<{
      id: TriageSavedView
      label: string
      count: number
    }>[] = [
      { id: 'action_needed', label: 'Action Needed', count: actionNeededCount },
      { id: 'high_critical', label: 'High / Critical', count: highCriticalCount },
      { id: 'resolved', label: 'Resolved', count: summary.resolved },
      { id: 'all', label: 'All Items', count: items.length },
    ]

    for (const view of views) {
      const isActive = savedView === view.id
      const pill = el(
        'button',
        undefined,
        isActive ? 'vf-triage-saved-view-pill is-active' : 'vf-triage-saved-view-pill',
      ) as HTMLButtonElement
      pill.type = 'button'
      pill.dataset.savedView = view.id
      pill.dataset.focusKey = `saved-view-${view.id}`
      pill.setAttribute('aria-pressed', isActive ? 'true' : 'false')
      pill.append(
        el('span', view.label),
        el('span', String(view.count), 'vf-triage-tab-count'),
      )
      pill.addEventListener(
        'click',
        () => {
          savedView = view.id
          statusFilter = view.id === 'resolved' ? 'resolved' : 'all'
          priorityFilter = 'all'
          render()
        },
        { signal: rSignal },
      )
      pills.append(pill)
    }

    left.append(label, pills)

    // Compact search input inline on the right of the Saved Views bar
    const searchWrap = el('div', undefined, 'vf-triage-search-wrap')
    const searchInput = el('input', undefined, 'vf-triage-input vf-triage-search') as HTMLInputElement
    searchInput.id = 'vf-triage-search'
    searchInput.type = 'search'
    searchInput.name = 'search'
    searchInput.placeholder = 'Search title, repo, or assignee…'
    searchInput.value = searchQuery
    searchInput.setAttribute('aria-label', 'Search triage items')
    searchInput.dataset.focusKey = 'triage-search'
    searchInput.addEventListener(
      'input',
      () => {
        searchQuery = searchInput.value
        render()
      },
      { signal: rSignal },
    )
    searchWrap.append(searchInput)

    bar.append(left, searchWrap)
    return bar
  }

  function buildToolbar(rSignal: AbortSignal): HTMLElement {
    const toolbar = el('section', undefined, 'vf-triage-toolbar')
    toolbar.setAttribute('aria-label', 'Filter triage items')

    const filterGroup = el('div', undefined, 'vf-triage-filter-group')

    // Status tabs
    const statusTabs = el('div', undefined, 'vf-triage-tabs')
    statusTabs.setAttribute('role', 'group')
    statusTabs.setAttribute('aria-label', 'Filter by status')

    const statusOptions: readonly Readonly<{ key: TriageStatusFilter; label: string; count: number }>[] = [
      { key: 'all', label: 'All', count: items.length },
      { key: 'open', label: 'Open', count: summary.open },
      { key: 'in_progress', label: 'In Progress', count: summary.in_progress },
      { key: 'resolved', label: 'Resolved', count: summary.resolved },
      { key: 'dismissed', label: 'Dismissed', count: summary.dismissed },
    ]

    for (const opt of statusOptions) {
      const btn = el(
        'button',
        undefined,
        statusFilter === opt.key ? 'vf-triage-tab is-active' : 'vf-triage-tab',
      ) as HTMLButtonElement
      btn.type = 'button'
      btn.dataset.statusFilter = opt.key
      btn.dataset.focusKey = `filter-status-${opt.key}`
      btn.setAttribute('aria-pressed', statusFilter === opt.key ? 'true' : 'false')
      btn.append(
        el('span', opt.label),
        el('span', String(opt.count), 'vf-triage-tab-count'),
      )
      btn.addEventListener(
        'click',
        () => {
          if (statusFilter === opt.key && (opt.key !== 'all' || savedView === 'all')) return
          statusFilter = opt.key
          savedView = opt.key === 'resolved' ? 'resolved' : opt.key === 'all' ? 'all' : null
          render()
        },
        { signal: rSignal },
      )
      statusTabs.append(btn)
    }

    // Priority filter pills
    const priorityTabs = el('div', undefined, 'vf-triage-tabs')
    priorityTabs.setAttribute('role', 'group')
    priorityTabs.setAttribute('aria-label', 'Filter by priority')

    const priorityOptions: readonly Readonly<{ key: TriagePriorityFilter; label: string }>[] = [
      { key: 'all', label: 'All' },
      { key: 'p0', label: 'P0' },
      { key: 'p1', label: 'P1' },
      { key: 'p2', label: 'P2' },
    ]

    for (const opt of priorityOptions) {
      const btn = el(
        'button',
        opt.label,
        priorityFilter === opt.key ? 'vf-triage-tab is-active' : 'vf-triage-tab',
      ) as HTMLButtonElement
      btn.type = 'button'
      btn.dataset.priorityFilter = opt.key
      btn.dataset.focusKey = `filter-priority-${opt.key}`
      btn.setAttribute('aria-pressed', priorityFilter === opt.key ? 'true' : 'false')
      btn.addEventListener(
        'click',
        () => {
          if (priorityFilter === opt.key) return
          priorityFilter = opt.key
          render()
        },
        { signal: rSignal },
      )
      priorityTabs.append(btn)
    }

    filterGroup.append(statusTabs, priorityTabs)
    toolbar.append(filterGroup)
    return toolbar
  }

  function handlePatchItem(item: TriageItem, patch: PatchTriageInput, successMessage: string): void {
    if (busyItemIds.has(item.id) || signal.aborted) return
    busyItemIds.add(item.id)
    bannerFeedback = null
    render()

    void updateTriageItem(item.id, patch, {
      fetchImpl: options.fetchImpl,
      signal,
    })
      .then((updated) => {
        if (signal.aborted) return
        busyItemIds.delete(item.id)
        loadEpoch += 1
        loading = false
        loadError = null
        items = items.map((existing) => (existing.id === updated.id ? updated : existing))
        summary = computeTriageSummary(items)
        bannerFeedback = { tone: 'ok', message: successMessage }
        render()
      })
      .catch((error: unknown) => {
        if (signal.aborted) return
        busyItemIds.delete(item.id)
        bannerFeedback = {
          tone: 'error',
          message: error instanceof TriageApiError ? error.message : 'Could not update triage item.',
        }
        render()
      })
  }

  function handleDeleteItem(item: TriageItem): void {
    if (busyItemIds.has(item.id) || signal.aborted) return
    busyItemIds.add(item.id)
    bannerFeedback = null
    render()

    void deleteTriageItem(item.id, {
      fetchImpl: options.fetchImpl,
      signal,
    })
      .then(() => {
        if (signal.aborted) return
        busyItemIds.delete(item.id)
        loadEpoch += 1
        loading = false
        loadError = null
        items = items.filter((existing) => existing.id !== item.id)
        summary = computeTriageSummary(items)
        bannerFeedback = { tone: 'ok', message: `Deleted "${item.title}".` }
        render()
      })
      .catch((error: unknown) => {
        if (signal.aborted) return
        busyItemIds.delete(item.id)
        bannerFeedback = {
          tone: 'error',
          message: error instanceof TriageApiError ? error.message : 'Could not delete triage item.',
        }
        render()
      })
  }

  function buildItemCard(item: TriageItem, rSignal: AbortSignal): HTMLElement {
    const isBusy = busyItemIds.has(item.id)
    const row = el('article', undefined, 'vf-triage-item')
    row.dataset.triageId = item.id
    row.dataset.severity = item.severity
    row.dataset.status = item.status

    const main = el('div', undefined, 'vf-triage-item-main')

    // Flat headline row: subtle severity indicator dot + title + lightweight tags
    const headline = el('div', undefined, 'vf-triage-item-headline')
    const sevDot = el('span', undefined, `vf-triage-sev-dot is-${item.severity}`)
    sevDot.setAttribute('aria-hidden', 'true')
    const title = el('h3', item.title, 'vf-triage-item-title')

    const badges = el('div', undefined, 'vf-triage-badges')
    badges.append(
      el('span', SEVERITY_LABELS[item.severity], `vf-triage-pill vf-triage-severity is-${item.severity}`),
      el('span', PRIORITY_LABELS[item.priority], `vf-triage-pill vf-triage-priority is-${item.priority}`),
      el('span', STATUS_LABELS[item.status], `vf-triage-pill vf-triage-status is-${item.status}`),
      el('span', item.source === 'review' ? 'PR Review' : 'Manual', 'vf-triage-pill vf-triage-source'),
    )
    headline.append(sevDot, title, badges)

    // Meta row (repo link, validated PR link, assignee, updated timestamp)
    const meta = el('div', undefined, 'vf-triage-item-meta')
    const safeRepoUrl = buildSafeGitHubRepoUrl(item.repository)
    if (safeRepoUrl) {
      const repoLink = el('a', item.repository, 'vf-triage-link') as HTMLAnchorElement
      repoLink.href = safeRepoUrl
      repoLink.target = '_blank'
      repoLink.rel = 'noopener noreferrer'
      repoLink.dataset.role = 'repo-link'
      meta.append(repoLink)
    } else {
      meta.append(el('span', item.repository, 'vf-triage-repo-badge'))
    }

    if (isSafeGitHubPrUrl(item.pull_request_url)) {
      const prLink = el(
        'a',
        item.pull_request ?? extractPrLabelFromUrl(item.pull_request_url),
        'vf-triage-link',
      ) as HTMLAnchorElement
      prLink.href = item.pull_request_url
      prLink.target = '_blank'
      prLink.rel = 'noopener noreferrer'
      prLink.dataset.role = 'pr-link'
      meta.append(prLink)
    } else if (item.pull_request) {
      meta.append(el('span', item.pull_request, 'vf-triage-repo-badge'))
    }

    if (item.assignee) {
      meta.append(el('span', `Assignee: ${item.assignee}`))
    }

    meta.append(el('span', `Updated ${formatDate(item.updated_at || item.created_at)}`))

    main.append(headline, meta)

    if (item.notes) {
      main.append(el('p', item.notes, 'vf-triage-item-notes'))
    }

    // Inline row actions on right
    const actions = el('div', undefined, 'vf-triage-item-actions')

    // Inline priority select
    const prioSelect = el(
      'select',
      undefined,
      'vf-triage-select vf-triage-inline-select',
    ) as HTMLSelectElement
    prioSelect.disabled = isBusy
    prioSelect.dataset.action = 'change-priority'
    prioSelect.dataset.triageId = item.id
    prioSelect.dataset.focusKey = `item-priority-${item.id}`
    prioSelect.setAttribute('aria-label', `Priority for ${item.title}`)
    for (const prio of VALID_PRIORITIES) {
      const opt = el('option', PRIORITY_LABELS[prio]) as HTMLOptionElement
      opt.value = prio
      opt.selected = item.priority === prio
      prioSelect.append(opt)
    }
    prioSelect.value = item.priority
    prioSelect.addEventListener(
      'change',
      () => {
        const nextPriority = parseTriagePriority(prioSelect.value)
        if (!nextPriority || nextPriority === item.priority) return
        handlePatchItem(
          item,
          { priority: nextPriority },
          `Updated "${item.title}" priority to ${PRIORITY_LABELS[nextPriority]}.`,
        )
      },
      { signal: rSignal },
    )
    actions.append(prioSelect)

    for (const act of quickStatusActionsFor(item.status)) {
      const btn = el(
        'button',
        act.label,
        act.tone ? `vf-triage-btn vf-triage-btn-sm ${act.tone}` : 'vf-triage-btn vf-triage-btn-sm',
      ) as HTMLButtonElement
      btn.type = 'button'
      btn.disabled = isBusy
      btn.dataset.action = act.action
      btn.dataset.triageId = item.id
      btn.dataset.focusKey = `item-${act.action}-${item.id}`
      btn.setAttribute('aria-label', `${act.label}: ${item.title}`)
      btn.addEventListener(
        'click',
        () => {
          handlePatchItem(
            item,
            { status: act.nextStatus },
            `Marked "${item.title}" as ${STATUS_LABELS[act.nextStatus]}.`,
          )
        },
        { signal: rSignal },
      )
      actions.append(btn)
    }

    // Delete button
    const delBtn = el(
      'button',
      isBusy ? 'Working…' : 'Delete',
      'vf-triage-btn vf-triage-btn-sm vf-triage-btn-danger',
    ) as HTMLButtonElement
    delBtn.type = 'button'
    delBtn.disabled = isBusy
    delBtn.dataset.action = 'delete'
    delBtn.dataset.triageId = item.id
    delBtn.dataset.focusKey = `item-delete-${item.id}`
    delBtn.setAttribute('aria-label', `Delete: ${item.title}`)
    delBtn.addEventListener(
      'click',
      () => {
        handleDeleteItem(item)
      },
      { signal: rSignal },
    )
    actions.append(delBtn)

    row.append(main, actions)
    return row
  }

  function buildEmptyState(hasItems: boolean, rSignal: AbortSignal): HTMLElement {
    const empty = el('section', undefined, 'vf-triage-empty')
    if (!hasItems) {
      empty.dataset.emptyState = 'queue-empty'
      empty.append(
        el('h2', 'Your triage queue is clear'),
        el(
          'p',
          'Run a pull request review to automatically surface verified findings, or add a manual triage item to track follow-ups.',
        ),
      )
      const actions = el('div', undefined, 'vf-triage-empty-actions')
      const runBtn = el('button', 'Run PR Review →', 'vf-triage-btn vf-triage-btn-primary') as HTMLButtonElement
      runBtn.type = 'button'
      runBtn.dataset.action = 'empty-run-review'
      runBtn.dataset.focusKey = 'empty-run-review'
      runBtn.addEventListener(
        'click',
        () => {
          options.onNavigate?.('/review')
        },
        { signal: rSignal },
      )

      const addBtn = el('button', '+ New Item', 'vf-triage-btn') as HTMLButtonElement
      addBtn.type = 'button'
      addBtn.dataset.action = 'empty-add-item'
      addBtn.dataset.focusKey = 'empty-add-item'
      addBtn.addEventListener(
        'click',
        () => {
          isCreateFormOpen = true
          createError = null
          render()
        },
        { signal: rSignal },
      )

      actions.append(runBtn, addBtn)
      empty.append(actions)
    } else {
      empty.dataset.emptyState = 'filtered-empty'
      empty.append(
        el('h2', 'No triage items match these filters'),
        el('p', 'Try clearing your status, priority, or search filters to view all items in your queue.'),
      )
      const actions = el('div', undefined, 'vf-triage-empty-actions')
      const resetBtn = el('button', 'Reset Filters', 'vf-triage-btn') as HTMLButtonElement
      resetBtn.type = 'button'
      resetBtn.dataset.action = 'reset-filters'
      resetBtn.dataset.focusKey = 'empty-reset-filters'
      resetBtn.addEventListener(
        'click',
        () => {
          savedView = 'all'
          statusFilter = 'all'
          priorityFilter = 'all'
          searchQuery = ''
          render()
        },
        { signal: rSignal },
      )
      actions.append(resetBtn)
      empty.append(actions)
    }
    return empty
  }

  function render(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-triage-root')
    root.append(buildHeader(rSignal))

    if (loading) {
      const loadingPanel = el('section', undefined, 'vf-triage-panel')
      loadingPanel.dataset.state = 'loading'
      const head = el('div', undefined, 'vf-triage-panel-head')
      const copy = el('div')
      copy.append(
        el('h2', 'Loading triage queue…'),
        el('p', 'Fetching your isolated PR findings, priorities, and triage status.'),
      )
      head.append(copy)
      loadingPanel.append(head)
      root.append(loadingPanel)
      mountedRoot = root
    container.replaceChildren(root)
      restoreActiveFocus(root, focusSnapshot)
      return
    }

    if (loadError) {
      const errorPanel = el('section', undefined, 'vf-triage-panel')
      errorPanel.dataset.state = 'error'
      const head = el('div', undefined, 'vf-triage-panel-head')
      const copy = el('div')
      copy.append(el('h2', 'Unable to load triage queue'), el('p', loadError))
      const retryBtn = el('button', 'Try again', 'vf-triage-btn vf-triage-btn-primary') as HTMLButtonElement
      retryBtn.type = 'button'
      retryBtn.dataset.action = 'retry-load'
      retryBtn.dataset.focusKey = 'triage-retry'
      retryBtn.addEventListener(
        'click',
        () => {
          void loadTriage(false)
        },
        { signal: rSignal },
      )
      head.append(copy, retryBtn)
      errorPanel.append(head)
      root.append(errorPanel)
      mountedRoot = root
    container.replaceChildren(root)
      restoreActiveFocus(root, focusSnapshot)
      return
    }

    root.append(buildKpiGrid())

    const feedbackEl = el(
      'div',
      bannerFeedback?.message ?? '',
      bannerFeedback?.tone === 'error'
        ? 'vf-triage-feedback is-error'
        : 'vf-triage-feedback is-ok',
    )
    feedbackEl.setAttribute('role', bannerFeedback?.tone === 'error' ? 'alert' : 'status')
    feedbackEl.dataset.role = 'triage-feedback'
    feedbackEl.hidden = !bannerFeedback
    root.append(feedbackEl)

    root.append(buildCreateFormPanel(rSignal))
    root.append(buildSavedViewsBar(rSignal))
    root.append(buildToolbar(rSignal))

    const visibleItems = filterTriageItems(items, {
      status: statusFilter,
      priority: priorityFilter,
      search: searchQuery,
      savedView,
    })

    if (visibleItems.length === 0) {
      root.append(buildEmptyState(items.length > 0, rSignal))
    } else {
      const list = el('section', undefined, 'vf-triage-list')
      list.setAttribute('aria-label', 'Triage items')
      for (const item of visibleItems) {
        list.append(buildItemCard(item, rSignal))
      }
      root.append(list)
    }

    mountedRoot = root
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  async function loadTriage(silent = false): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++loadEpoch
    loadError = null
    if (!silent) {
      loading = true
      render()
    }
    try {
      const payload = await fetchTriageQueue({
        fetchImpl: options.fetchImpl,
        signal,
      })
      if (signal.aborted || requestEpoch !== loadEpoch) return
      items = payload.items
      summary = payload.summary
      loading = false
      loadError = null
      render()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch) return
      const message =
        error instanceof TriageApiError
          ? error.message
          : 'Could not load your triage queue right now.'
      loading = false
      if (silent && items.length > 0) {
        bannerFeedback = { tone: 'error', message }
      } else {
        loadError = message
      }
      render()
    }
  }

  void loadTriage(false)

  return () => {
    options.signal?.removeEventListener('abort', onExternalAbort)
    mountController.abort()
    renderController?.abort()
    if (
      mountedRoot &&
      (typeof container.contains !== 'function' || container.contains(mountedRoot))
    ) {
      container.replaceChildren()
    }
    mountedRoot = null
  }
}
