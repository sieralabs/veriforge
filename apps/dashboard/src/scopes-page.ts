// Review Rules & Repo Scopes styles are loaded statically via src/styles/scopes.css in src/main.ts.

export type ScopeLanguagePreset = 'typescript' | 'go' | 'python' | 'rust' | 'sql' | 'docker'
export type ScopeReviewProfile = 'balanced' | 'strict' | 'fast'
export type ScopeViewMode = 'visual' | 'yaml'

export type WorkspaceScope = Readonly<{
  id: string
  name: string
  description: string
  repo_pattern: string
  include_paths: readonly string[]
  exclude_paths: readonly string[]
  language_presets: readonly ScopeLanguagePreset[]
  review_profile: ScopeReviewProfile
  custom_instructions: string
  enabled: boolean
  created_at: string
  updated_at: string
}>

export type ScopesPayload = Readonly<{
  scopes: readonly WorkspaceScope[]
  yaml_preview: string
}>

export type CreateWorkspaceScopePayload = Readonly<{
  name: string
  description?: string
  repo_pattern: string
  include_paths?: readonly string[]
  exclude_paths?: readonly string[]
  language_presets?: readonly ScopeLanguagePreset[]
  review_profile?: ScopeReviewProfile
  custom_instructions?: string
  enabled?: boolean
}>

export type UpdateWorkspaceScopePayload = Readonly<{
  name?: string
  description?: string
  repo_pattern?: string
  include_paths?: readonly string[]
  exclude_paths?: readonly string[]
  language_presets?: readonly ScopeLanguagePreset[]
  review_profile?: ScopeReviewProfile
  custom_instructions?: string
  enabled?: boolean
}>

export type MountScopesPageOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export type LanguagePresetOption = Readonly<{
  id: ScopeLanguagePreset
  label: string
  hint: string
}>

export type ReviewProfileOption = Readonly<{
  id: ScopeReviewProfile
  label: string
  summary: string
}>

export class ScopesApiError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'ScopesApiError'
    this.status = status
    this.code = code
  }
}

export const SCOPE_LANGUAGE_PRESETS: readonly LanguagePresetOption[] = [
  { id: 'typescript', label: 'TypeScript', hint: 'Strict types, async & DOM sinks' },
  { id: 'go', label: 'Go', hint: 'Concurrency, error handling & context' },
  { id: 'python', label: 'Python', hint: 'Typing, injection & subprocess safety' },
  { id: 'rust', label: 'Rust', hint: 'Unsafe blocks, panics & lifetimes' },
  { id: 'sql', label: 'SQL', hint: 'Parameterized queries & migrations' },
  { id: 'docker', label: 'Docker', hint: 'Least-privilege images & secrets' },
]

export const SCOPE_REVIEW_PROFILES: readonly ReviewProfileOption[] = [
  {
    id: 'fast',
    label: 'Fast',
    summary: 'Quick smoke checks for high-velocity branches',
  },
  {
    id: 'balanced',
    label: 'Balanced',
    summary: 'Recommended default for production repositories',
  },
  {
    id: 'strict',
    label: 'Strict',
    summary: 'Zero-tolerance security & edge-case verification',
  },
]

const VALID_LANGUAGE_PRESETS: ReadonlySet<string> = new Set<ScopeLanguagePreset>([
  'typescript',
  'go',
  'python',
  'rust',
  'sql',
  'docker',
])

const VALID_REVIEW_PROFILES: ReadonlySet<string> = new Set<ScopeReviewProfile>([
  'fast',
  'balanced',
  'strict',
])

const LANGUAGE_PRESET_LABELS: Readonly<Record<ScopeLanguagePreset, string>> = {
  typescript: 'TypeScript',
  go: 'Go',
  python: 'Python',
  rust: 'Rust',
  sql: 'SQL',
  docker: 'Docker',
}

const REVIEW_PROFILE_LABELS: Readonly<Record<ScopeReviewProfile, string>> = {
  fast: 'Fast',
  balanced: 'Balanced',
  strict: 'Strict',
}

const REPO_PATTERN_SAFE = /^[A-Za-z0-9._/*-]+$/

export function isValidRepoPattern(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed || trimmed.length > 120) return false
  if (!REPO_PATTERN_SAFE.test(trimmed)) return false
  if (trimmed.includes('..') || trimmed.includes('//')) return false
  if (trimmed.startsWith('/') || trimmed.endsWith('/')) return false
  return true
}

export function truncateCodePoints(value: string, maxLength: number): string {
  if (maxLength <= 0) return ''
  return Array.from(value).slice(0, maxLength).join('')
}

export function truncateExcerpt(value: string, maxCodePoints = 140): string {
  const points = Array.from(value.trim())
  if (points.length <= maxCodePoints) return points.join('')
  if (maxCodePoints <= 1) return '…'
  return `${points.slice(0, maxCodePoints - 1).join('').trimEnd()}…`
}

export function parseGlobList(input: string): string[] {
  const seen = new Set<string>()
  const result: string[] = []
  for (const rawPart of input.split(',')) {
    const part = rawPart.trim()
    if (!part) continue
    if (!seen.has(part)) {
      seen.add(part)
      result.push(part)
    }
  }
  return result
}

export function formatGlobList(globs: readonly string[]): string {
  return globs.join(', ')
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function nonEmptyString(value: unknown): string | null {
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  return trimmed.length > 0 ? trimmed : null
}

function optionalString(value: unknown): string | null {
  if (value === undefined || value === null) return ''
  if (typeof value === 'string') return value
  return null
}

function parseStringArray(value: unknown): string[] | null {
  if (!Array.isArray(value)) return null
  const seen = new Set<string>()
  const out: string[] = []
  for (const item of value) {
    if (typeof item !== 'string') return null
    const trimmed = item.trim()
    if (trimmed && !seen.has(trimmed)) {
      seen.add(trimmed)
      out.push(trimmed)
    }
  }
  return out
}

function isValidLanguagePreset(value: unknown): value is ScopeLanguagePreset {
  return typeof value === 'string' && VALID_LANGUAGE_PRESETS.has(value)
}

function isValidReviewProfile(value: unknown): value is ScopeReviewProfile {
  return typeof value === 'string' && VALID_REVIEW_PROFILES.has(value)
}

function parseLanguagePresets(value: unknown): ScopeLanguagePreset[] | null {
  if (!Array.isArray(value)) return null
  const seen = new Set<ScopeLanguagePreset>()
  const out: ScopeLanguagePreset[] = []
  for (const item of value) {
    if (!isValidLanguagePreset(item)) return null
    if (!seen.has(item)) {
      seen.add(item)
      out.push(item)
    }
  }
  return out
}

export function parseWorkspaceScope(raw: unknown): WorkspaceScope | null {
  if (!isRecord(raw)) return null
  const id = nonEmptyString(raw.id)
  const name = nonEmptyString(raw.name)
  // Fail closed: reject scopes missing or empty repo_pattern (never coerce to '*').
  const repoPattern = nonEmptyString(raw.repo_pattern)
  const createdAt = nonEmptyString(raw.created_at)
  const updatedAt = nonEmptyString(raw.updated_at)
  if (!id || !name || !repoPattern || !createdAt || !updatedAt) return null

  const description = optionalString(raw.description)
  const customInstructions = optionalString(raw.custom_instructions)
  if (description === null || customInstructions === null) return null

  const includePaths = parseStringArray(raw.include_paths)
  const excludePaths = parseStringArray(raw.exclude_paths)
  const languagePresets = parseLanguagePresets(raw.language_presets)
  if (!includePaths || !excludePaths || !languagePresets) return null

  if (!isValidReviewProfile(raw.review_profile)) return null
  if (typeof raw.enabled !== 'boolean') return null

  return {
    id,
    name,
    description,
    repo_pattern: repoPattern,
    include_paths: includePaths,
    exclude_paths: excludePaths,
    language_presets: languagePresets,
    review_profile: raw.review_profile,
    custom_instructions: customInstructions,
    enabled: raw.enabled,
    created_at: createdAt,
    updated_at: updatedAt,
  }
}

export function parseScopesPayload(raw: unknown): ScopesPayload {
  if (!isRecord(raw) || !Array.isArray(raw.scopes) || typeof raw.yaml_preview !== 'string') {
    throw new ScopesApiError('Invalid scopes payload received from server.', 502)
  }
  const scopes: WorkspaceScope[] = []
  for (const entry of raw.scopes) {
    const parsed = parseWorkspaceScope(entry)
    if (parsed) scopes.push(parsed)
  }
  return {
    scopes,
    yaml_preview: raw.yaml_preview,
  }
}

export function parseScopeMutationResponse(
  raw: unknown,
): Readonly<{ scope: WorkspaceScope; yaml_preview: string }> {
  if (!isRecord(raw) || typeof raw.yaml_preview !== 'string') {
    throw new ScopesApiError('Server returned an invalid scope response.', 502)
  }
  const scope = parseWorkspaceScope(raw.scope)
  if (!scope) {
    throw new ScopesApiError('Server returned an invalid scope object.', 502)
  }
  return {
    scope,
    yaml_preview: raw.yaml_preview,
  }
}

export function parseScopeDeleteResponse(
  raw: unknown,
): Readonly<{ deleted: true; yaml_preview: string }> {
  if (!isRecord(raw) || raw.deleted !== true || typeof raw.yaml_preview !== 'string') {
    throw new ScopesApiError('Server returned an invalid delete response.', 502)
  }
  return {
    deleted: true,
    yaml_preview: raw.yaml_preview,
  }
}

function formatDate(iso: string | undefined): string {
  if (!iso) return 'Unknown'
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

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
}>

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

function findFocusableBySnapshot(root: HTMLElement, snapshot: FocusSnapshot): HTMLElement | null {
  let idFallback: HTMLElement | null = null

  const walk = (node: unknown, ancestorHidden: boolean): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as WalkableEl
    const hidden = ancestorHidden || isHiddenNode(candidate)
    if (hidden) return null

    const isDisabled =
      candidate.disabled === true ||
      (typeof candidate.hasAttribute === 'function' && candidate.hasAttribute('disabled'))
    const isUsable = !isDisabled && typeof candidate.focus === 'function'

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

async function readJsonSafe(response: Response): Promise<unknown> {
  const text = await response.text()
  if (!text.trim()) return null
  try {
    return JSON.parse(text) as unknown
  } catch {
    return null
  }
}

function extractApiError(response: Response, body: unknown, fallback: string): ScopesApiError {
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
      return new ScopesApiError(cleaned, response.status, code)
    }
  }
  return new ScopesApiError(fallback, response.status)
}

async function requestScopesJson(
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

type FeedbackMessage = Readonly<{
  tone: 'ok' | 'error'
  message: string
}>

type ScopeFormDraft = {
  name: string
  repo_pattern: string
  description: string
  review_profile: ScopeReviewProfile
  language_presets: ScopeLanguagePreset[]
  include_paths_text: string
  exclude_paths_text: string
  custom_instructions: string
  enabled: boolean
}

function profilePillClass(profile: ScopeReviewProfile): string {
  if (profile === 'strict') return 'vf-scopes-profile-tag is-strict'
  if (profile === 'fast') return 'vf-scopes-profile-tag is-fast'
  return 'vf-scopes-profile-tag is-balanced'
}

export function mountScopesPage(
  container: HTMLElement,
  options: MountScopesPageOptions = {},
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

  // Single mount-level abort listener: never attach per-render listeners to mount signal.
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
  let scopes: WorkspaceScope[] = []
  let yamlPreview = ''
  let viewMode: ScopeViewMode = 'visual'

  let formOpen = false
  let editingScopeId: string | null = null
  let formDirty = false
  let savingForm = false
  let copyingYaml = false
  let pendingFocusKey: string | null = null
  let shouldScrollForm = false

  let scopesFeedback: FeedbackMessage | null = null
  let formFeedback: FeedbackMessage | null = null
  let yamlFeedback: FeedbackMessage | null = null

  const togglingScopeIds = new Set<string>()
  const savingScopeIds = new Set<string>()
  const deletingScopeIds = new Set<string>()

  const formDraft: ScopeFormDraft = {
    name: '',
    repo_pattern: '*',
    description: '',
    review_profile: 'balanced',
    language_presets: [],
    include_paths_text: '',
    exclude_paths_text: '',
    custom_instructions: '',
    enabled: true,
  }

  function isScopeBusy(scopeId: string): boolean {
    return (
      togglingScopeIds.has(scopeId) ||
      savingScopeIds.has(scopeId) ||
      deletingScopeIds.has(scopeId)
    )
  }

  function supersedeActiveLoads(): void {
    loadEpoch += 1
    inFlightLoadEpoch = null
    loading = false
    refreshing = false
  }

  function resetFormDraft(): void {
    editingScopeId = null
    formDirty = false
    formDraft.name = ''
    formDraft.repo_pattern = '*'
    formDraft.description = ''
    formDraft.review_profile = 'balanced'
    formDraft.language_presets = []
    formDraft.include_paths_text = ''
    formDraft.exclude_paths_text = ''
    formDraft.custom_instructions = ''
    formDraft.enabled = true
  }

  function syncDraftFromScope(scope: WorkspaceScope): void {
    formDraft.name = scope.name
    formDraft.repo_pattern = scope.repo_pattern
    formDraft.description = scope.description
    formDraft.review_profile = scope.review_profile
    formDraft.language_presets = [...scope.language_presets]
    formDraft.include_paths_text = formatGlobList(scope.include_paths)
    formDraft.exclude_paths_text = formatGlobList(scope.exclude_paths)
    formDraft.custom_instructions = scope.custom_instructions
    formDraft.enabled = scope.enabled
  }

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function buildFocusableHeading(text: string, focusKey: string): HTMLHeadingElement {
    const h1 = el('h1', text)
    h1.tabIndex = -1
    h1.setAttribute('tabindex', '-1')
    h1.dataset.focusKey = focusKey
    return h1
  }

  function buildFeedbackBanner(feedback: FeedbackMessage | null, slotName: string): HTMLElement {
    const isError = feedback?.tone === 'error'
    const toneClass = feedback ? (isError ? 'is-error' : 'is-ok') : ''
    const box = el(
      'div',
      feedback?.message ?? '',
      toneClass ? `vf-scopes-feedback ${toneClass}` : 'vf-scopes-feedback',
    )
    box.dataset.feedbackSlot = slotName
    box.setAttribute('role', isError ? 'alert' : 'status')
    box.setAttribute('aria-live', isError ? 'assertive' : 'polite')
    box.hidden = !feedback
    return box
  }

  function renderLoading(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    resetRenderListeners()

    const root = el('div', undefined, 'vf-scopes-root')
    root.dataset.scopesPage = 'true'
    root.dataset.scopesState = 'loading'

    const panel = el('section', undefined, 'vf-scopes-panel vf-scopes-loading')
    const h1 = buildFocusableHeading('Review Rules & Repo Scopes', 'scopes-heading')
    const sub = el(
      'p',
      'Loading your tenant-isolated repository scopes and veriforge.yaml preview…',
      'vf-scopes-subtitle',
    )
    sub.setAttribute('role', 'status')
    sub.setAttribute('aria-live', 'polite')

    const skeletonGrid = el('div', undefined, 'vf-scopes-skeleton-grid')
    for (let i = 0; i < 3; i += 1) {
      const bar = el('div', undefined, 'vf-scopes-skeleton-card')
      bar.setAttribute('aria-hidden', 'true')
      skeletonGrid.append(bar)
    }

    panel.append(h1, sub, skeletonGrid)
    root.append(panel)
    container.replaceChildren(root)
    restoreActiveFocus(container, focusSnapshot)
  }

  function renderLoadError(message: string): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-scopes-root')
    root.dataset.scopesPage = 'true'
    root.dataset.scopesState = 'error'

    const panel = el('section', undefined, 'vf-scopes-panel vf-scopes-error-panel')
    const h1 = buildFocusableHeading('Review Rules & Repo Scopes', 'scopes-heading')
    const alert = el('p', message, 'vf-scopes-feedback is-error')
    alert.setAttribute('role', 'alert')
    alert.setAttribute('aria-live', 'assertive')

    const retryBtn = el('button', 'Retry', 'vf-scopes-btn vf-scopes-btn-primary') as HTMLButtonElement
    retryBtn.type = 'button'
    retryBtn.dataset.focusKey = 'scopes-retry'
    retryBtn.addEventListener(
      'click',
      () => {
        void loadScopes(false)
      },
      { signal: rSignal },
    )

    panel.append(h1, alert, retryBtn)
    root.append(panel)
    container.replaceChildren(root)
    restoreActiveFocus(container, focusSnapshot)
  }

  async function handleCopyYaml(): Promise<void> {
    if (signal.aborted || copyingYaml) return
    const textToCopy = yamlPreview.trim() ? yamlPreview : '# No active review scopes configured yet.\n'
    copyingYaml = true
    yamlFeedback = null
    renderPage()

    try {
      const clipboard = globalThis.navigator?.clipboard
      if (!clipboard || typeof clipboard.writeText !== 'function') {
        throw new Error('Clipboard API is not available in this browser context.')
      }
      await clipboard.writeText(textToCopy)
      if (signal.aborted) return
      copyingYaml = false
      yamlFeedback = {
        tone: 'ok',
        message: 'Copied veriforge.yaml to clipboard.',
      }
      renderPage()
    } catch {
      if (signal.aborted) return
      copyingYaml = false
      yamlFeedback = {
        tone: 'error',
        message: 'Could not copy YAML to clipboard. Select and copy manually from YAML Preview.',
      }
      renderPage()
    }
  }

  async function handleToggleScope(scope: WorkspaceScope): Promise<void> {
    if (signal.aborted || isScopeBusy(scope.id)) return
    togglingScopeIds.add(scope.id)
    scopesFeedback = null
    renderPage()

    try {
      const raw = await requestScopesJson(
        fetchImpl,
        `/v1/me/scopes/${encodeURIComponent(scope.id)}`,
        {
          method: 'PATCH',
          body: { enabled: !scope.enabled } satisfies UpdateWorkspaceScopePayload,
          signal,
        },
        'Could not update review scope.',
      )
      if (signal.aborted) return
      const { scope: updated, yaml_preview } = parseScopeMutationResponse(raw)
      supersedeActiveLoads()
      togglingScopeIds.delete(scope.id)
      scopes = scopes.map((item) => (item.id === updated.id ? updated : item))
      yamlPreview = yaml_preview
      if (editingScopeId === updated.id && !formDirty) {
        syncDraftFromScope(updated)
      }
      scopesFeedback = {
        tone: 'ok',
        message: `"${updated.name}" is now ${updated.enabled ? 'enabled' : 'disabled'}.`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      togglingScopeIds.delete(scope.id)
      scopesFeedback = {
        tone: 'error',
        message: error instanceof ScopesApiError ? error.message : 'Could not update review scope.',
      }
      renderPage()
    }
  }

  async function handleDeleteScope(scope: WorkspaceScope): Promise<void> {
    if (signal.aborted || isScopeBusy(scope.id)) return
    deletingScopeIds.add(scope.id)
    scopesFeedback = null
    renderPage()

    try {
      const raw = await requestScopesJson(
        fetchImpl,
        `/v1/me/scopes/${encodeURIComponent(scope.id)}`,
        { method: 'DELETE', signal },
        'Could not delete review scope.',
      )
      if (signal.aborted) return
      const { yaml_preview } = parseScopeDeleteResponse(raw)
      supersedeActiveLoads()
      deletingScopeIds.delete(scope.id)
      scopes = scopes.filter((item) => item.id !== scope.id)
      yamlPreview = yaml_preview
      if (editingScopeId === scope.id) {
        if (!formDirty) {
          resetFormDraft()
          formOpen = false
        } else {
          editingScopeId = null
          formOpen = true
          formFeedback = {
            tone: 'ok',
            message: 'The scope you were editing was deleted. Your unsaved draft was kept as a new scope.',
          }
        }
      }
      scopesFeedback = {
        tone: 'ok',
        message: `Deleted review scope "${scope.name}".`,
      }
      renderPage()
    } catch (error) {
      if (signal.aborted) return
      deletingScopeIds.delete(scope.id)
      scopesFeedback = {
        tone: 'error',
        message: error instanceof ScopesApiError ? error.message : 'Could not delete review scope.',
      }
      renderPage()
    }
  }

  async function handleSubmitForm(): Promise<void> {
    if (signal.aborted || savingForm) return
    const targetEditId = editingScopeId
    if (targetEditId && isScopeBusy(targetEditId)) return

    const trimmedName = formDraft.name.trim()
    const trimmedPattern = formDraft.repo_pattern.trim()
    const trimmedDesc = formDraft.description.trim()
    const trimmedInstructions = formDraft.custom_instructions.trim()

    if (!trimmedName) {
      formFeedback = { tone: 'error', message: 'Rule name is required.' }
      renderPage()
      return
    }
    if (Array.from(trimmedName).length > 120) {
      formFeedback = { tone: 'error', message: 'Rule name must be 120 characters or fewer.' }
      renderPage()
      return
    }
    if (!isValidRepoPattern(trimmedPattern)) {
      formFeedback = {
        tone: 'error',
        message: 'Repository pattern must look like *, owner/*, or owner/repo (no .. or //).',
      }
      renderPage()
      return
    }
    if (Array.from(trimmedDesc).length > 300) {
      formFeedback = { tone: 'error', message: 'Description must be 300 characters or fewer.' }
      renderPage()
      return
    }
    if (Array.from(trimmedInstructions).length > 2000) {
      formFeedback = {
        tone: 'error',
        message: 'Custom team instructions must be 2,000 characters or fewer.',
      }
      renderPage()
      return
    }

    const includePaths = parseGlobList(formDraft.include_paths_text)
    const excludePaths = parseGlobList(formDraft.exclude_paths_text)
    const languagePresets = [...formDraft.language_presets]

    savingForm = true
    if (targetEditId) {
      savingScopeIds.add(targetEditId)
    }
    formFeedback = null
    renderPage()

    try {
      if (targetEditId) {
        const payload: UpdateWorkspaceScopePayload = {
          name: trimmedName,
          description: trimmedDesc,
          repo_pattern: trimmedPattern,
          include_paths: includePaths,
          exclude_paths: excludePaths,
          language_presets: languagePresets,
          review_profile: formDraft.review_profile,
          custom_instructions: trimmedInstructions,
          enabled: formDraft.enabled,
        }
        const raw = await requestScopesJson(
          fetchImpl,
          `/v1/me/scopes/${encodeURIComponent(targetEditId)}`,
          { method: 'PATCH', body: payload, signal },
          'Could not save scope changes.',
        )
        if (signal.aborted) return
        const { scope: updated, yaml_preview } = parseScopeMutationResponse(raw)
        supersedeActiveLoads()
        savingForm = false
        savingScopeIds.delete(targetEditId)
        scopes = scopes.map((item) => (item.id === updated.id ? updated : item))
        yamlPreview = yaml_preview
        resetFormDraft()
        formOpen = false
        formFeedback = null
        scopesFeedback = {
          tone: 'ok',
          message: `Updated review scope "${updated.name}".`,
        }
        renderPage()
      } else {
        const payload: CreateWorkspaceScopePayload = {
          name: trimmedName,
          description: trimmedDesc,
          repo_pattern: trimmedPattern,
          include_paths: includePaths,
          exclude_paths: excludePaths,
          language_presets: languagePresets,
          review_profile: formDraft.review_profile,
          custom_instructions: trimmedInstructions,
          enabled: formDraft.enabled,
        }
        const raw = await requestScopesJson(
          fetchImpl,
          '/v1/me/scopes',
          { method: 'POST', body: payload, signal },
          'Could not create review scope.',
        )
        if (signal.aborted) return
        const { scope: created, yaml_preview } = parseScopeMutationResponse(raw)
        supersedeActiveLoads()
        savingForm = false
        scopes = [created, ...scopes.filter((item) => item.id !== created.id)]
        yamlPreview = yaml_preview
        resetFormDraft()
        formOpen = false
        formFeedback = null
        scopesFeedback = {
          tone: 'ok',
          message: `Created review scope "${created.name}".`,
        }
        renderPage()
      }
    } catch (error) {
      if (signal.aborted) return
      savingForm = false
      if (targetEditId) {
        savingScopeIds.delete(targetEditId)
      }
      formFeedback = {
        tone: 'error',
        message:
          error instanceof ScopesApiError
            ? error.message
            : targetEditId
              ? 'Could not save scope changes.'
              : 'Could not create review scope.',
      }
      renderPage()
    }
  }

  function buildScopeRow(scope: WorkspaceScope, rSignal: AbortSignal): HTMLElement {
    const busy = isScopeBusy(scope.id)
    const toggling = togglingScopeIds.has(scope.id)
    const deleting = deletingScopeIds.has(scope.id)
    const isEditing = formOpen && editingScopeId === scope.id

    const row = el(
      'article',
      undefined,
      `vf-scopes-row${scope.enabled ? '' : ' is-disabled'}${isEditing ? ' is-editing' : ''}`,
    )
    row.dataset.scopeId = scope.id

    const mainCol = el('div', undefined, 'vf-scopes-row-main')

    const titleLine = el('div', undefined, 'vf-scopes-row-title-line')
    const title = el('h3', scope.name, 'vf-scopes-row-title')
    const repoText = el('span', scope.repo_pattern, 'vf-scopes-row-repo')
    repoText.dataset.scopeRepoPattern = scope.repo_pattern

    const profileTag = el(
      'span',
      REVIEW_PROFILE_LABELS[scope.review_profile],
      profilePillClass(scope.review_profile),
    )
    profileTag.dataset.scopeProfile = scope.review_profile

    titleLine.append(title, repoText, profileTag)
    mainCol.append(titleLine)

    if (scope.description.trim()) {
      mainCol.append(el('p', scope.description.trim(), 'vf-scopes-row-desc'))
    }

    const metaLine = el('div', undefined, 'vf-scopes-row-meta')

    const langsSpan = el('span', undefined, 'vf-scopes-meta-group')
    if (scope.language_presets.length > 0) {
      scope.language_presets.forEach((preset, idx) => {
        if (idx > 0) langsSpan.append(', ')
        const langItem = el('span', LANGUAGE_PRESET_LABELS[preset], 'vf-scopes-meta-lang')
        langItem.dataset.langChip = preset
        langsSpan.append(langItem)
      })
    } else {
      langsSpan.append(el('span', 'All languages', 'vf-scopes-meta-muted'))
    }
    metaLine.append(langsSpan)

    const makeSep = (): HTMLElement => {
      const sep = el('span', '·', 'vf-scopes-meta-sep')
      sep.setAttribute('aria-hidden', 'true')
      return sep
    }

    if (scope.include_paths.length > 0) {
      metaLine.append(
        makeSep(),
        el('span', `Include: ${scope.include_paths.join(', ')}`, 'vf-scopes-meta-path is-include'),
      )
    }
    if (scope.exclude_paths.length > 0) {
      metaLine.append(
        makeSep(),
        el('span', `Exclude: ${scope.exclude_paths.join(', ')}`, 'vf-scopes-meta-path is-exclude'),
      )
    }
    metaLine.append(
      makeSep(),
      el('span', `Updated ${formatDate(scope.updated_at)}`, 'vf-scopes-meta-updated'),
    )
    mainCol.append(metaLine)

    if (scope.custom_instructions.trim()) {
      const excerptBox = el('p', undefined, 'vf-scopes-row-excerpt')
      const excerptLabel = el('span', 'Custom Instructions: ', 'vf-scopes-excerpt-label')
      const excerptBody = el(
        'span',
        truncateExcerpt(scope.custom_instructions, 160),
        'vf-scopes-excerpt-body',
      )
      excerptBox.append(excerptLabel, excerptBody)
      mainCol.append(excerptBox)
    }

    const actions = el('div', undefined, 'vf-scopes-row-actions')

    const toggleLabel = toggling ? 'Updating…' : scope.enabled ? 'Enabled' : 'Disabled'
    const toggleBtn = el(
      'button',
      toggleLabel,
      `vf-scopes-toggle-btn${scope.enabled ? ' is-on' : ' is-off'}`,
    ) as HTMLButtonElement
    toggleBtn.type = 'button'
    toggleBtn.disabled = busy
    toggleBtn.setAttribute('aria-pressed', scope.enabled ? 'true' : 'false')
    toggleBtn.setAttribute(
      'aria-label',
      toggling
        ? `Updating… — ${scope.name}`
        : scope.enabled
          ? `Enabled — disable ${scope.name}`
          : `Disabled — enable ${scope.name}`,
    )
    toggleBtn.dataset.focusKey = `scope-toggle-${scope.id}`
    toggleBtn.dataset.scopeToggle = scope.id
    toggleBtn.addEventListener(
      'click',
      () => {
        void handleToggleScope(scope)
      },
      { signal: rSignal },
    )

    const editLabel = isEditing ? 'Editing' : 'Edit'
    const editBtn = el('button', editLabel, 'vf-scopes-btn vf-scopes-btn-ghost') as HTMLButtonElement
    editBtn.type = 'button'
    editBtn.disabled = busy || savingForm || isEditing
    editBtn.setAttribute('aria-label', `${editLabel} ${scope.name}`)
    editBtn.dataset.focusKey = `scope-edit-${scope.id}`
    editBtn.dataset.scopeEdit = scope.id
    editBtn.addEventListener(
      'click',
      () => {
        if (isScopeBusy(scope.id) || savingForm || (formOpen && editingScopeId === scope.id)) return
        editingScopeId = scope.id
        formOpen = true
        formDirty = false
        syncDraftFromScope(scope)
        formFeedback = null
        viewMode = 'visual'
        pendingFocusKey = 'scope-form-name'
        shouldScrollForm = true
        renderPage()
      },
      { signal: rSignal },
    )

    const deleteLabel = deleting ? 'Deleting…' : 'Delete'
    const deleteBtn = el('button', deleteLabel, 'vf-scopes-btn vf-scopes-btn-danger') as HTMLButtonElement
    deleteBtn.type = 'button'
    deleteBtn.disabled = busy
    deleteBtn.setAttribute('aria-label', `${deleteLabel} ${scope.name}`)
    deleteBtn.dataset.focusKey = `scope-delete-${scope.id}`
    deleteBtn.dataset.scopeDelete = scope.id
    deleteBtn.addEventListener(
      'click',
      () => {
        void handleDeleteScope(scope)
      },
      { signal: rSignal },
    )

    actions.append(toggleBtn, editBtn, deleteBtn)
    row.append(mainCol, actions)

    return row
  }

  function buildEditorForm(rSignal: AbortSignal): HTMLElement {
    const isEditing = editingScopeId !== null
    const editingBusy = editingScopeId ? isScopeBusy(editingScopeId) : false

    const panel = el('section', undefined, 'vf-scopes-form-panel')
    panel.dataset.scopesFormPanel = 'true'
    panel.hidden = !formOpen

    const panelHead = el('div', undefined, 'vf-scopes-form-head')
    const headCopy = el('div', undefined, 'vf-scopes-form-head-copy')
    const heading = el(
      'h2',
      isEditing ? 'Edit Scope Rule' : 'New Scope Rule',
      'vf-scopes-section-title',
    )
    const sub = el(
      'p',
      isEditing
        ? 'Update repository targeting, language stack presets, or review strictness.'
        : 'Define repository patterns, language stack presets, and custom review instructions.',
      'vf-scopes-section-sub',
    )
    headCopy.append(heading, sub)

    const closeBtn = el('button', 'Close', 'vf-scopes-btn vf-scopes-btn-ghost') as HTMLButtonElement
    closeBtn.type = 'button'
    closeBtn.disabled = savingForm
    closeBtn.dataset.focusKey = 'scope-form-close'
    closeBtn.dataset.scopesFormClose = 'true'
    closeBtn.setAttribute('aria-label', 'Close scope rule form')
    closeBtn.addEventListener(
      'click',
      () => {
        if (savingForm) return
        resetFormDraft()
        formOpen = false
        formFeedback = null
        pendingFocusKey = 'scopes-new-rule'
        renderPage()
      },
      { signal: rSignal },
    )
    panelHead.append(headCopy, closeBtn)

    const feedbackBox = buildFeedbackBanner(formFeedback, 'form')

    const form = el('form', undefined, 'vf-scopes-form') as HTMLFormElement
    form.noValidate = true
    form.dataset.scopesForm = 'true'
    form.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        void handleSubmitForm()
      },
      { signal: rSignal },
    )

    // Top 2-column row: Rule Name + Repository Pattern side-by-side
    const topFieldsGrid = el('div', undefined, 'vf-scopes-two-col')

    const nameField = el('div', undefined, 'vf-scopes-field')
    const nameLabel = el('label', 'Rule Name', 'vf-scopes-label') as HTMLLabelElement
    nameLabel.htmlFor = 'vf-scope-name'
    const nameInput = el('input', undefined, 'vf-scopes-input') as HTMLInputElement
    nameInput.id = 'vf-scope-name'
    nameInput.name = 'name'
    nameInput.type = 'text'
    nameInput.placeholder = 'e.g. Core Backend Services'
    nameInput.value = formDraft.name
    nameInput.disabled = savingForm
    nameInput.dataset.focusKey = 'scope-form-name'
    nameInput.addEventListener(
      'input',
      () => {
        formDraft.name = nameInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    nameField.append(nameLabel, nameInput)

    const repoField = el('div', undefined, 'vf-scopes-field')
    const repoLabel = el('label', 'Repository Pattern', 'vf-scopes-label') as HTMLLabelElement
    repoLabel.htmlFor = 'vf-scope-repo-pattern'
    const repoInput = el('input', undefined, 'vf-scopes-input is-mono') as HTMLInputElement
    repoInput.id = 'vf-scope-repo-pattern'
    repoInput.name = 'repo_pattern'
    repoInput.type = 'text'
    repoInput.placeholder = '*, owner/*, or owner/repo'
    repoInput.value = formDraft.repo_pattern
    repoInput.disabled = savingForm
    repoInput.dataset.focusKey = 'scope-form-repo'
    repoInput.addEventListener(
      'input',
      () => {
        formDraft.repo_pattern = repoInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    const repoHint = el(
      'span',
      'Matches all repos (*), an organization (acme/*), or a single repo (acme/payments).',
      'vf-scopes-field-hint',
    )
    repoField.append(repoLabel, repoInput, repoHint)

    topFieldsGrid.append(nameField, repoField)

    // Description
    const descField = el('div', undefined, 'vf-scopes-field')
    const descLabel = el('label', 'Description', 'vf-scopes-label') as HTMLLabelElement
    descLabel.htmlFor = 'vf-scope-description'
    const descInput = el('input', undefined, 'vf-scopes-input') as HTMLInputElement
    descInput.id = 'vf-scope-description'
    descInput.name = 'description'
    descInput.type = 'text'
    descInput.placeholder = 'Optional summary of what this rule scope protects'
    descInput.value = formDraft.description
    descInput.disabled = savingForm
    descInput.dataset.focusKey = 'scope-form-desc'
    descInput.addEventListener(
      'input',
      () => {
        formDraft.description = descInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    descField.append(descLabel, descInput)

    // Review Profile roomy 3-column horizontal selector (radio group)
    const profileFieldset = el('fieldset', undefined, 'vf-scopes-fieldset')
    const profileLegend = el('legend', 'Review Profile', 'vf-scopes-legend')
    const profileGrid = el('div', undefined, 'vf-scopes-profile-grid')

    for (const option of SCOPE_REVIEW_PROFILES) {
      const selected = formDraft.review_profile === option.id
      const cardLabel = el(
        'label',
        undefined,
        `vf-scopes-profile-option${selected ? ' is-selected' : ''}`,
      ) as HTMLLabelElement
      cardLabel.htmlFor = `vf-scope-profile-${option.id}`
      cardLabel.dataset.profileCard = option.id

      const radio = el('input', undefined, 'vf-scopes-radio-input') as HTMLInputElement
      radio.type = 'radio'
      radio.name = 'review_profile'
      radio.id = `vf-scope-profile-${option.id}`
      radio.value = option.id
      radio.checked = selected
      radio.disabled = savingForm
      radio.dataset.focusKey = `scope-form-profile-${option.id}`
      radio.addEventListener(
        'change',
        () => {
          if (radio.checked) {
            formDraft.review_profile = option.id
            formDirty = true
            renderPage()
          }
        },
        { signal: rSignal },
      )

      const copyWrap = el('span', undefined, 'vf-scopes-profile-copy')
      const titleSpan = el('span', option.label, 'vf-scopes-profile-name')
      const summarySpan = el('span', option.summary, 'vf-scopes-profile-summary')
      copyWrap.append(titleSpan, summarySpan)

      cardLabel.append(radio, copyWrap)
      profileGrid.append(cardLabel)
    }
    profileFieldset.append(profileLegend, profileGrid)

    // 6 Language Stack Presets — compact inline pill/chip checkboxes
    const langFieldset = el('fieldset', undefined, 'vf-scopes-fieldset')
    const langLegend = el('legend', 'Language Stack Presets', 'vf-scopes-legend')
    const langChips = el('div', undefined, 'vf-scopes-lang-chips')

    for (const preset of SCOPE_LANGUAGE_PRESETS) {
      const checked = formDraft.language_presets.includes(preset.id)
      const presetLabel = el(
        'label',
        undefined,
        `vf-scopes-lang-pill${checked ? ' is-selected' : ''}`,
      ) as HTMLLabelElement
      presetLabel.htmlFor = `vf-scope-lang-${preset.id}`
      presetLabel.dataset.langCard = preset.id
      presetLabel.setAttribute('title', preset.hint)

      const hintId = `vf-scope-lang-hint-${preset.id}`
      const checkbox = el('input', undefined, 'vf-scopes-checkbox') as HTMLInputElement
      checkbox.type = 'checkbox'
      checkbox.name = 'language_presets'
      checkbox.id = `vf-scope-lang-${preset.id}`
      checkbox.value = preset.id
      checkbox.checked = checked
      checkbox.disabled = savingForm
      checkbox.setAttribute('aria-describedby', hintId)
      checkbox.dataset.focusKey = `scope-form-lang-${preset.id}`
      checkbox.addEventListener(
        'change',
        () => {
          const next = new Set(formDraft.language_presets)
          if (checkbox.checked) {
            next.add(preset.id)
          } else {
            next.delete(preset.id)
          }
          formDraft.language_presets = SCOPE_LANGUAGE_PRESETS.map((p) => p.id).filter((id) =>
            next.has(id),
          )
          formDirty = true
          renderPage()
        },
        { signal: rSignal },
      )

      const hintSr = el('span', ` (${preset.hint})`, 'vf-scopes-sr-only')
      hintSr.id = hintId
      presetLabel.append(checkbox, el('span', preset.label, 'vf-scopes-lang-name'), hintSr)
      langChips.append(presetLabel)
    }
    langFieldset.append(langLegend, langChips)

    // Include & Exclude Paths
    const pathsGrid = el('div', undefined, 'vf-scopes-two-col')

    const incField = el('div', undefined, 'vf-scopes-field')
    const incLabel = el('label', 'Include Paths', 'vf-scopes-label') as HTMLLabelElement
    incLabel.htmlFor = 'vf-scope-include-paths'
    const incInput = el('input', undefined, 'vf-scopes-input is-mono') as HTMLInputElement
    incInput.id = 'vf-scope-include-paths'
    incInput.name = 'include_paths'
    incInput.type = 'text'
    incInput.placeholder = 'src/**, services/**'
    incInput.value = formDraft.include_paths_text
    incInput.disabled = savingForm
    incInput.dataset.focusKey = 'scope-form-include'
    incInput.addEventListener(
      'input',
      () => {
        formDraft.include_paths_text = incInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    incField.append(incLabel, incInput)

    const excField = el('div', undefined, 'vf-scopes-field')
    const excLabel = el('label', 'Exclude Paths', 'vf-scopes-label') as HTMLLabelElement
    excLabel.htmlFor = 'vf-scope-exclude-paths'
    const excInput = el('input', undefined, 'vf-scopes-input is-mono') as HTMLInputElement
    excInput.id = 'vf-scope-exclude-paths'
    excInput.name = 'exclude_paths'
    excInput.type = 'text'
    excInput.placeholder = 'dist/**, **/*.generated.ts'
    excInput.value = formDraft.exclude_paths_text
    excInput.disabled = savingForm
    excInput.dataset.focusKey = 'scope-form-exclude'
    excInput.addEventListener(
      'input',
      () => {
        formDraft.exclude_paths_text = excInput.value
        formDirty = true
      },
      { signal: rSignal },
    )
    excField.append(excLabel, excInput)

    pathsGrid.append(incField, excField)

    // Custom Team Instructions
    const instrField = el('div', undefined, 'vf-scopes-field')
    const instrLabel = el(
      'label',
      'Custom Team Instructions',
      'vf-scopes-label',
    ) as HTMLLabelElement
    instrLabel.htmlFor = 'vf-scope-custom-instructions'
    const instrTextarea = el('textarea', undefined, 'vf-scopes-textarea') as HTMLTextAreaElement
    instrTextarea.id = 'vf-scope-custom-instructions'
    instrTextarea.name = 'custom_instructions'
    instrTextarea.rows = 3
    instrTextarea.placeholder =
      'e.g. Require parameterized queries for all Postgres calls and flag unauthenticated admin endpoints.'
    instrTextarea.value = formDraft.custom_instructions
    instrTextarea.disabled = savingForm
    instrTextarea.dataset.focusKey = 'scope-form-instructions'
    instrTextarea.addEventListener(
      'input',
      () => {
        formDraft.custom_instructions = instrTextarea.value
        formDirty = true
      },
      { signal: rSignal },
    )
    instrField.append(instrLabel, instrTextarea)

    // Footer: Enabled checkbox + Cancel / Submit
    const formFooter = el('div', undefined, 'vf-scopes-form-footer')

    const enabledRow = el('label', undefined, 'vf-scopes-enabled-row') as HTMLLabelElement
    enabledRow.htmlFor = 'vf-scope-enabled'
    const enabledCheck = el('input', undefined, 'vf-scopes-checkbox') as HTMLInputElement
    enabledCheck.type = 'checkbox'
    enabledCheck.id = 'vf-scope-enabled'
    enabledCheck.name = 'enabled'
    enabledCheck.checked = formDraft.enabled
    enabledCheck.disabled = savingForm
    enabledCheck.dataset.focusKey = 'scope-form-enabled'
    enabledCheck.addEventListener(
      'change',
      () => {
        formDraft.enabled = enabledCheck.checked
        formDirty = true
      },
      { signal: rSignal },
    )
    enabledRow.append(
      enabledCheck,
      el('span', 'Enable this review scope immediately on matching pull requests'),
    )

    const formActions = el('div', undefined, 'vf-scopes-form-actions')
    const cancelBtn = el(
      'button',
      isEditing ? 'Cancel Edit' : 'Cancel',
      'vf-scopes-btn vf-scopes-btn-secondary',
    ) as HTMLButtonElement
    cancelBtn.type = 'button'
    cancelBtn.disabled = savingForm
    cancelBtn.dataset.focusKey = 'scope-form-cancel'
    cancelBtn.addEventListener(
      'click',
      () => {
        if (savingForm) return
        resetFormDraft()
        formOpen = false
        formFeedback = null
        pendingFocusKey = 'scopes-new-rule'
        renderPage()
      },
      { signal: rSignal },
    )

    const submitLabel = savingForm
      ? 'Saving…'
      : isEditing
        ? 'Save Changes'
        : 'Create Scope'
    const submitBtn = el(
      'button',
      submitLabel,
      'vf-scopes-btn vf-scopes-btn-primary',
    ) as HTMLButtonElement
    submitBtn.type = 'submit'
    submitBtn.disabled = savingForm || editingBusy
    submitBtn.dataset.focusKey = 'scope-form-submit'

    formActions.append(cancelBtn, submitBtn)
    formFooter.append(enabledRow, formActions)

    form.append(
      topFieldsGrid,
      descField,
      profileFieldset,
      langFieldset,
      pathsGrid,
      instrField,
      formFooter,
    )

    panel.append(panelHead, feedbackBox, form)
    return panel
  }

  function buildYamlPreviewPanel(rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-scopes-panel vf-scopes-yaml-panel')
    panel.dataset.scopesYamlPanel = 'true'
    panel.hidden = viewMode !== 'yaml'

    const head = el('div', undefined, 'vf-scopes-yaml-head')
    const copyCol = el('div', undefined, 'vf-scopes-yaml-head-copy')
    copyCol.append(
      el('h2', 'veriforge.yaml Preview', 'vf-scopes-section-title'),
      el(
        'p',
        'Your Visual Editor rules mirror veriforge.yaml 1:1. Every scope change saved here updates this configuration immediately — copy it into any repository or manage it live from Veriforge.',
        'vf-scopes-section-sub',
      ),
    )

    const copyBtn = el(
      'button',
      copyingYaml ? 'Copying…' : 'Copy YAML',
      'vf-scopes-btn vf-scopes-btn-primary',
    ) as HTMLButtonElement
    copyBtn.type = 'button'
    copyBtn.disabled = copyingYaml
    copyBtn.dataset.focusKey = 'scopes-yaml-copy-btn'
    copyBtn.dataset.copyYaml = 'panel'
    copyBtn.addEventListener(
      'click',
      () => {
        void handleCopyYaml()
      },
      { signal: rSignal },
    )

    head.append(copyCol, copyBtn)

    const feedbackBox = buildFeedbackBanner(yamlFeedback, 'yaml')

    const pre = el('pre', undefined, 'vf-scopes-yaml-pre')
    pre.tabIndex = 0
    pre.setAttribute('tabindex', '0')
    pre.dataset.focusKey = 'scopes-yaml-pre'
    pre.dataset.yamlPreview = 'true'
    const code = el(
      'code',
      yamlPreview.trim() ? yamlPreview : '# No active review scopes configured yet.\n',
      'vf-scopes-yaml-code',
    )
    pre.append(code)

    const helperNote = el('p', undefined, 'vf-scopes-yaml-note')
    helperNote.textContent =
      'Tip: Switch back to Visual Editor anytime to edit presets or path globs without memorizing YAML keys.'

    panel.append(head, feedbackBox, pre, helperNote)
    return panel
  }

  function renderPage(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-scopes-root')
    root.dataset.scopesPage = 'true'
    root.dataset.scopesState = 'ready'
    root.dataset.viewMode = viewMode

    // Header
    const header = el('header', undefined, 'vf-scopes-header')
    const headerCopy = el('div', undefined, 'vf-scopes-header-copy')

    const titleRow = el('div', undefined, 'vf-scopes-title-row')
    const h1 = buildFocusableHeading('Review Rules & Repo Scopes', 'scopes-heading')
    const badge = el('span', undefined, 'vf-scopes-live-badge')
    const dot = el('span', undefined, 'vf-scopes-live-dot')
    dot.setAttribute('aria-hidden', 'true')
    badge.append(dot, 'Live · Tenant Isolated')
    titleRow.append(h1, badge)

    const subtitle = el(
      'p',
      'Group your repositories by language stack, path filters, and review strictness — without digging through 60 individual linter switches.',
      'vf-scopes-subtitle',
    )
    headerCopy.append(titleRow, subtitle)

    const headerControls = el('div', undefined, 'vf-scopes-header-controls')

    // Visual <-> YAML segmented switch
    const modeSwitch = el('div', undefined, 'vf-scopes-mode-switch')
    modeSwitch.setAttribute('role', 'group')
    modeSwitch.setAttribute('aria-label', 'Editor view mode')

    const visualBtn = el(
      'button',
      'Visual Editor',
      `vf-scopes-mode-btn${viewMode === 'visual' ? ' is-active' : ''}`,
    ) as HTMLButtonElement
    visualBtn.type = 'button'
    visualBtn.setAttribute('aria-pressed', viewMode === 'visual' ? 'true' : 'false')
    visualBtn.dataset.focusKey = 'scopes-mode-visual'
    visualBtn.dataset.modeToggle = 'visual'
    visualBtn.addEventListener(
      'click',
      () => {
        if (viewMode === 'visual') return
        viewMode = 'visual'
        renderPage()
      },
      { signal: rSignal },
    )

    const yamlBtn = el(
      'button',
      'YAML Preview',
      `vf-scopes-mode-btn${viewMode === 'yaml' ? ' is-active' : ''}`,
    ) as HTMLButtonElement
    yamlBtn.type = 'button'
    yamlBtn.setAttribute('aria-pressed', viewMode === 'yaml' ? 'true' : 'false')
    yamlBtn.dataset.focusKey = 'scopes-mode-yaml'
    yamlBtn.dataset.modeToggle = 'yaml'
    yamlBtn.addEventListener(
      'click',
      () => {
        if (viewMode === 'yaml') return
        viewMode = 'yaml'
        renderPage()
      },
      { signal: rSignal },
    )

    modeSwitch.append(visualBtn, yamlBtn)

    const toolbarCopyBtn = el(
      'button',
      copyingYaml ? 'Copying…' : 'Copy YAML',
      'vf-scopes-btn vf-scopes-btn-secondary',
    ) as HTMLButtonElement
    toolbarCopyBtn.type = 'button'
    toolbarCopyBtn.disabled = copyingYaml
    toolbarCopyBtn.dataset.focusKey = 'scopes-copy-yaml'
    toolbarCopyBtn.dataset.copyYaml = 'toolbar'
    toolbarCopyBtn.addEventListener(
      'click',
      () => {
        void handleCopyYaml()
      },
      { signal: rSignal },
    )

    const refreshBtn = el(
      'button',
      refreshing ? 'Refreshing…' : 'Refresh',
      'vf-scopes-btn vf-scopes-btn-secondary',
    ) as HTMLButtonElement
    refreshBtn.type = 'button'
    refreshBtn.disabled = refreshing || loading
    refreshBtn.dataset.focusKey = 'scopes-refresh'
    refreshBtn.addEventListener(
      'click',
      () => {
        void loadScopes(true)
      },
      { signal: rSignal },
    )

    const newScopeBtn = el(
      'button',
      '+ New Scope Rule',
      'vf-scopes-btn vf-scopes-btn-primary',
    ) as HTMLButtonElement
    newScopeBtn.type = 'button'
    newScopeBtn.disabled = savingForm
    newScopeBtn.dataset.newScope = 'true'
    newScopeBtn.dataset.focusKey = 'scopes-new-rule'
    newScopeBtn.setAttribute(
      'aria-expanded',
      formOpen && editingScopeId === null && viewMode === 'visual' ? 'true' : 'false',
    )
    newScopeBtn.addEventListener(
      'click',
      () => {
        if (savingForm) return
        if (formOpen && editingScopeId === null && viewMode === 'visual') {
          formOpen = false
          formFeedback = null
          renderPage()
          return
        }
        if (editingScopeId !== null) {
          resetFormDraft()
        }
        formOpen = true
        viewMode = 'visual'
        formFeedback = null
        pendingFocusKey = 'scope-form-name'
        shouldScrollForm = true
        renderPage()
      },
      { signal: rSignal },
    )

    headerControls.append(modeSwitch, toolbarCopyBtn, refreshBtn, newScopeBtn)
    header.append(headerCopy, headerControls)

    // Single Hairline-Divided Horizontal KPI Strip
    const activeCount = scopes.filter((s) => s.enabled).length
    const strictCount = scopes.filter((s) => s.review_profile === 'strict').length
    const uniquePresets = new Set<ScopeLanguagePreset>()
    for (const s of scopes) {
      for (const p of s.language_presets) uniquePresets.add(p)
    }

    const kpis = el('section', undefined, 'vf-scopes-kpis')
    kpis.setAttribute('aria-label', 'Scope summary')
    const kpiData: readonly { label: string; value: string; tone?: string }[] = [
      { label: 'Total Scopes', value: String(scopes.length) },
      { label: 'Active Scopes', value: String(activeCount), tone: 'ok' },
      { label: 'Language Presets', value: `${uniquePresets.size} / ${SCOPE_LANGUAGE_PRESETS.length}` },
      { label: 'Strict Profile', value: String(strictCount), tone: strictCount > 0 ? 'warn' : undefined },
    ]
    for (const item of kpiData) {
      const kpiCell = el('div', undefined, 'vf-scopes-kpi')
      kpiCell.append(
        el('span', item.label, 'vf-scopes-kpi-label'),
        el(
          'strong',
          item.value,
          item.tone ? `vf-scopes-kpi-value is-${item.tone}` : 'vf-scopes-kpi-value',
        ),
      )
      kpis.append(kpiCell)
    }

    // Toolbar copy feedback when in Visual mode (YAML panel displays its own banner in YAML mode)
    const toolbarFeedback = buildFeedbackBanner(
      viewMode === 'visual' ? yamlFeedback : null,
      'toolbar-yaml',
    )

    // Single Full-Width Column Visual Stack (toggleable form above + flat hairline list below)
    const visualStack = el('div', undefined, 'vf-scopes-visual-stack')
    visualStack.dataset.scopesVisualPanel = 'true'
    visualStack.hidden = viewMode !== 'visual'

    const formPanel = buildEditorForm(rSignal)

    const listSection = el('section', undefined, 'vf-scopes-list-section')
    const listHead = el('div', undefined, 'vf-scopes-list-head')
    listHead.append(
      el('h2', 'Configured Repo Scopes', 'vf-scopes-section-title'),
      el('span', `${scopes.length} ${scopes.length === 1 ? 'scope' : 'scopes'}`, 'vf-scopes-count-meta'),
    )
    const listFeedback = buildFeedbackBanner(scopesFeedback, 'scopes')

    listSection.append(listHead, listFeedback)

    if (scopes.length === 0) {
      const empty = el(
        'div',
        'No repository scopes yet. Click "+ New Scope Rule" above to target repos with language presets, path filters, and custom instructions.',
        'vf-scopes-empty',
      )
      listSection.append(empty)
    } else {
      const rowsWrap = el('div', undefined, 'vf-scopes-rows')
      for (const scope of scopes) {
        rowsWrap.append(buildScopeRow(scope, rSignal))
      }
      listSection.append(rowsWrap)
    }

    visualStack.append(formPanel, listSection)

    // YAML Preview Panel
    const yamlPanel = buildYamlPreviewPanel(rSignal)

    root.append(header, kpis, toolbarFeedback, visualStack, yamlPanel)
    container.replaceChildren(root)

    if (pendingFocusKey) {
      const focusKey = pendingFocusKey
      const doScroll = shouldScrollForm
      pendingFocusKey = null
      shouldScrollForm = false
      const target = findFocusableBySnapshot(container, { focusKey })
      if (target && typeof target.focus === 'function') {
        target.focus({ preventScroll: !doScroll })
      } else {
        restoreActiveFocus(container, focusSnapshot)
      }
      if (doScroll && typeof formPanel.scrollIntoView === 'function') {
        formPanel.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
      }
    } else {
      restoreActiveFocus(container, focusSnapshot)
    }
  }

  async function loadScopes(isRefresh: boolean): Promise<void> {
    if (signal.aborted) return
    loadEpoch += 1
    const requestEpoch = loadEpoch
    inFlightLoadEpoch = requestEpoch

    if (isRefresh && loaded) {
      refreshing = true
      renderPage()
    } else {
      loading = true
      renderLoading()
    }

    try {
      const raw = await requestScopesJson(
        fetchImpl,
        '/v1/me/scopes',
        { method: 'GET', signal },
        'Could not load repository review scopes.',
      )
      if (signal.aborted || requestEpoch !== loadEpoch || inFlightLoadEpoch !== requestEpoch) {
        return
      }
      const payload = parseScopesPayload(raw)
      scopes = [...payload.scopes]
      yamlPreview = payload.yaml_preview
      loaded = true
      loading = false
      refreshing = false
      inFlightLoadEpoch = null

      // Preserve user edits whenever formDirty is true; detach stale editingScopeId if removed remotely.
      if (editingScopeId) {
        const refreshed = scopes.find((item) => item.id === editingScopeId)
        if (!refreshed) {
          if (formDirty) {
            editingScopeId = null
            formOpen = true
            formFeedback = {
              tone: 'ok',
              message: 'The scope you were editing is no longer present. Your unsaved draft was kept as a new scope.',
            }
          } else {
            resetFormDraft()
            formOpen = false
          }
        } else if (!formDirty) {
          syncDraftFromScope(refreshed)
        }
      }

      renderPage()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch || inFlightLoadEpoch !== requestEpoch) {
        return
      }
      loading = false
      refreshing = false
      inFlightLoadEpoch = null
      const message =
        error instanceof ScopesApiError
          ? error.message
          : 'Could not load repository review scopes.'
      if (!loaded) {
        renderLoadError(message)
      } else {
        scopesFeedback = { tone: 'error', message }
        renderPage()
      }
    }
  }

  void loadScopes(false)

  return () => {
    options.signal?.removeEventListener('abort', handleExternalAbort)
    mountController.abort()
    container.replaceChildren()
  }
}
