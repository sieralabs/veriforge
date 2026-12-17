import './styles/user-dashboard.css'

import {
  addUserRepository,
  AuthApiError,
  deleteUserRepository,
  deleteUserReview,
  fetchMyDashboard,
  normalizePlan,
  normalizeSeverityThreshold,
  planDisplayLabel,
  sanitizeAvatarUrl,
  sanitizeGitHubLogin,
  updateUserPreferences,
  userInitials,
  type AuthPlan,
  type SeverityThreshold,
  type UserDashboardPayload,
  type UserRepository,
  type UserReviewRecord,
} from './auth-client'

const GITHUB_OWNER_PATTERN = /^[A-Za-z0-9](?:[A-Za-z0-9]|-(?=[A-Za-z0-9])){0,38}$/
const GITHUB_REPO_PATTERN = /^[A-Za-z0-9._-]{1,100}$/
const GITHUB_PR_URL_PATTERN =
  /^https:\/\/github\.com\/([A-Za-z0-9](?:[A-Za-z0-9]|-(?=[A-Za-z0-9])){0,38})\/([A-Za-z0-9._-]{1,100})\/pull\/[1-9][0-9]*\/?$/
const BRANCH_FORBIDDEN_CHARS = /[\u0000-\u0020\u007F~^:?*[\\\s]/

function isValidRepoSegment(repo: string): boolean {
  if (!GITHUB_REPO_PATTERN.test(repo)) return false
  if (repo === '.' || repo === '..') return false
  if (repo.startsWith('.') || repo.endsWith('.')) return false
  return true
}

export function isValidRepoFullName(value: string): boolean {
  const trimmed = value.trim()
  const parts = trimmed.split('/')
  if (parts.length !== 2) return false
  const [owner, repo] = parts
  if (!owner || !repo) return false
  if (!GITHUB_OWNER_PATTERN.test(owner)) return false
  return isValidRepoSegment(repo)
}

export function isValidGitHubPrUrl(value: string): boolean {
  const trimmed = value.trim()
  const match = GITHUB_PR_URL_PATTERN.exec(trimmed)
  if (!match) return false
  const repo = match[2]
  return Boolean(repo && isValidRepoSegment(repo))
}

export function isValidGitBranchName(value: string): boolean {
  if (/[\u0000-\u001F\u007F]/.test(value)) return false
  const trimmed = value.trim()
  if (!trimmed || trimmed.length > 120) return false
  if (trimmed === '@') return false
  if (BRANCH_FORBIDDEN_CHARS.test(trimmed)) return false
  if (trimmed.startsWith('-') || trimmed.startsWith('/') || trimmed.endsWith('/')) return false
  if (trimmed.includes('..') || trimmed.includes('//') || trimmed.includes('@{')) return false
  for (const segment of trimmed.split('/')) {
    if (
      !segment ||
      segment.startsWith('.') ||
      segment.endsWith('.') ||
      segment.endsWith('.lock')
    ) {
      return false
    }
  }
  return true
}

function isSafeHttpsGitHubUrl(raw: string | undefined): raw is string {
  if (!raw) return false
  return isValidGitHubPrUrl(raw)
}

export type GitHubRepoPickerItem = Readonly<{
  full_name: string
  description: string
  default_branch: string
  language: string
  stargazers_count: number
  private: boolean
  html_url: string
  updated_at: string
  already_connected: boolean
}>

export type GitHubRepoPickerResponse = Readonly<{
  owner: string
  github_linked: boolean
  github_app_install_url: string
  repositories: readonly GitHubRepoPickerItem[]
}>

export type FetchGitHubReposOptions = Readonly<{
  owner?: string
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

const MAX_PICKER_ERROR_CHARS = 240
const MAX_PICKER_DESC_CHARS = 140

function stripControlChars(value: string): string {
  return value.replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F]/g, '')
}

function truncateCodePoints(value: string, maxChars: number): string {
  if (!Number.isFinite(maxChars)) return ''
  const limit = Math.trunc(maxChars)
  if (limit <= 0) return ''
  const chars = Array.from(value)
  if (chars.length <= limit) return value
  if (limit === 1) return '…'
  return `${chars.slice(0, limit - 1).join('').trimEnd()}…`
}

export function isValidGitHubOwner(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed || trimmed.length > 39) return false
  return GITHUB_OWNER_PATTERN.test(trimmed)
}

export function sanitizeGitHubAppInstallUrl(raw: unknown): string | undefined {
  if (typeof raw !== 'string') return undefined
  const trimmed = raw.trim()
  if (!trimmed || /[\u0000-\u001F\u007F]/.test(trimmed)) return undefined
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'https:') return undefined
    if (parsed.hostname.toLowerCase() !== 'github.com') return undefined
    if (parsed.username || parsed.password || parsed.port) return undefined
    if (!parsed.pathname.startsWith('/') || parsed.pathname.length <= 1) return undefined
    return parsed.toString()
  } catch {
    return undefined
  }
}

export function truncatePickerDescription(raw: string, maxCodePoints = MAX_PICKER_DESC_CHARS): string {
  const normalized = stripControlChars(raw).replace(/\s+/g, ' ').trim()
  if (!normalized) return ''
  return truncateCodePoints(normalized, maxCodePoints)
}

function sanitizeGitHubRepoHtmlUrl(raw: unknown): string {
  const safe = sanitizeGitHubAppInstallUrl(raw)
  return safe ?? ''
}

function sanitizePlainPickerError(raw: string): string {
  const cleaned = stripControlChars(raw).replace(/\s+/g, ' ').trim()
  if (!cleaned) return ''
  if (
    /^(?:<!doctype\b|<\?xml\b)/i.test(cleaned) ||
    /<\/?(?:html|head|body|title|h[1-6]|p|div|section|main|script|style)\b[^>]*>/i.test(cleaned)
  ) {
    return ''
  }
  return truncateCodePoints(cleaned, MAX_PICKER_ERROR_CHARS)
}

function isAbortError(error: unknown): boolean {
  return (
    (typeof DOMException !== 'undefined' &&
      error instanceof DOMException &&
      error.name === 'AbortError') ||
    (error instanceof Error && error.name === 'AbortError')
  )
}

export function parseGitHubRepoPickerResponse(
  raw: unknown,
  status = 502,
): GitHubRepoPickerResponse {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new AuthApiError(
      'Received an invalid GitHub repository payload from Veriforge.',
      status,
      'invalid_response',
    )
  }
  const obj = raw as Record<string, unknown>
  if (!Array.isArray(obj.repositories)) {
    throw new AuthApiError(
      'GitHub repository response is missing repositories list.',
      status,
      'invalid_response',
    )
  }

  const rawOwner = typeof obj.owner === 'string' ? stripControlChars(obj.owner).trim() : ''
  const owner = rawOwner && isValidGitHubOwner(rawOwner) ? rawOwner : ''
  const githubLinked = obj.github_linked === true
  const githubAppInstallUrl = sanitizeGitHubAppInstallUrl(obj.github_app_install_url) ?? ''

  const repositories: GitHubRepoPickerItem[] = []
  for (const entry of obj.repositories) {
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue
    const item = entry as Record<string, unknown>
    const fullName = typeof item.full_name === 'string' ? item.full_name.trim() : ''
    if (!isValidRepoFullName(fullName)) continue

    const rawBranch = typeof item.default_branch === 'string' ? item.default_branch.trim() : ''
    if (rawBranch && !isValidGitBranchName(rawBranch)) continue
    const defaultBranch = rawBranch || 'main'
    const description =
      typeof item.description === 'string'
        ? stripControlChars(item.description).replace(/\s+/g, ' ').trim()
        : ''
    const language =
      typeof item.language === 'string'
        ? truncateCodePoints(stripControlChars(item.language).trim(), 48)
        : ''
    const stargazersCount =
      typeof item.stargazers_count === 'number' &&
      Number.isFinite(item.stargazers_count) &&
      item.stargazers_count >= 0
        ? Math.trunc(item.stargazers_count)
        : 0
    const updatedAt = typeof item.updated_at === 'string' ? stripControlChars(item.updated_at).trim() : ''

    repositories.push({
      full_name: fullName,
      description,
      default_branch: defaultBranch,
      language,
      stargazers_count: stargazersCount,
      private: item.private === true,
      html_url: sanitizeGitHubRepoHtmlUrl(item.html_url),
      updated_at: updatedAt,
      already_connected: item.already_connected === true,
    })
  }

  return {
    owner,
    github_linked: githubLinked,
    github_app_install_url: githubAppInstallUrl,
    repositories,
  }
}

async function parsePickerErrorBody(
  response: Response,
): Promise<{ message: string; code?: string }> {
  let rawMessage = ''
  let code: string | undefined
  try {
    const text = await response.text()
    if (text) {
      try {
        const rawParsed: unknown = JSON.parse(text)
        if (rawParsed && typeof rawParsed === 'object' && !Array.isArray(rawParsed)) {
          const parsed = rawParsed as Record<string, unknown>
          if (typeof parsed.error === 'string' && parsed.error.trim()) {
            rawMessage = sanitizePlainPickerError(parsed.error)
          } else if (
            parsed.error &&
            typeof parsed.error === 'object' &&
            !Array.isArray(parsed.error) &&
            typeof (parsed.error as Record<string, unknown>).message === 'string'
          ) {
            rawMessage = sanitizePlainPickerError(
              String((parsed.error as Record<string, unknown>).message),
            )
          } else if (typeof parsed.message === 'string' && parsed.message.trim()) {
            rawMessage = sanitizePlainPickerError(parsed.message)
          }
          if (typeof parsed.code === 'string' && parsed.code.trim()) {
            code = parsed.code.trim()
          }
        }
      } catch {
        const contentType = response.headers?.get?.('content-type')?.toLowerCase() ?? ''
        rawMessage = contentType.includes('text/html') ? '' : sanitizePlainPickerError(text)
      }
    }
  } catch {
    // Ignore error body read failures.
  }

  if (rawMessage) return { message: rawMessage, code }
  if (response.status === 400) {
    return { message: 'Invalid GitHub username or organization.', code: code ?? 'invalid_owner' }
  }
  if (response.status === 401) {
    return { message: 'Your session has expired. Please sign in again.', code: code ?? 'unauthorized' }
  }
  if (response.status === 404) {
    return { message: 'GitHub user or organization not found.', code: code ?? 'not_found' }
  }
  if (response.status === 429) {
    return {
      message: 'GitHub rate limit exceeded. Please wait a moment and try again.',
      code: code ?? 'rate_limited',
    }
  }
  if (response.status === 502 || response.status === 503 || response.status === 504) {
    return {
      message: 'Could not reach GitHub right now. Please try again shortly.',
      code: code ?? 'upstream_error',
    }
  }
  return {
    message: `Could not load GitHub repositories (HTTP ${response.status}).`,
    code,
  }
}

export async function fetchGitHubRepos(
  options: FetchGitHubReposOptions = {},
): Promise<GitHubRepoPickerResponse> {
  const fetchFn = options.fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  if (!fetchFn) {
    throw new AuthApiError('Network client is unavailable in this environment.', 0, 'no_fetch')
  }

  const trimmedOwner = typeof options.owner === 'string' ? options.owner.trim() : ''
  if (trimmedOwner && !isValidGitHubOwner(trimmedOwner)) {
    throw new AuthApiError(
      'Enter a valid GitHub username or organization (letters, numbers, and single hyphens, max 39 chars).',
      400,
      'invalid_owner',
    )
  }

  const url = trimmedOwner
    ? `/v1/me/github/repos?owner=${encodeURIComponent(trimmedOwner)}`
    : '/v1/me/github/repos'

  let response: Response
  try {
    response = await fetchFn(url, {
      method: 'GET',
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
      ...(options.signal ? { signal: options.signal } : {}),
    })
  } catch (error) {
    if (isAbortError(error)) {
      throw error
    }
    throw new AuthApiError(
      'Could not reach Veriforge to load GitHub repositories.',
      0,
      'network_error',
    )
  }

  if (!response.ok) {
    const parsed = await parsePickerErrorBody(response)
    throw new AuthApiError(parsed.message, response.status, parsed.code)
  }

  let body: unknown
  try {
    body = await response.json()
  } catch {
    throw new AuthApiError(
      'Received an invalid JSON response from GitHub repository picker.',
      response.status,
      'invalid_json',
    )
  }

  return parseGitHubRepoPickerResponse(body, response.status)
}

function formatDate(iso: string | undefined): string {
  if (!iso) return 'Just now'
  const date = new Date(iso)
  if (Number.isNaN(date.valueOf())) return 'Just now'
  return new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(date)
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

export function formatReviewMode(mode: unknown): string {
  if (typeof mode !== 'string') return 'REVIEW'
  const cleaned = mode.replace(/[\u0000-\u001F\u007F]/g, '').trim()
  if (!cleaned || !/^[A-Za-z0-9_-]{1,32}$/.test(cleaned)) return 'REVIEW'
  return cleaned.toUpperCase()
}

function statusPillClass(status: string): string {
  if (status === 'completed') return 'vf-ud-status-pill is-completed'
  if (status === 'failed' || status === 'cancelled') return 'vf-ud-status-pill is-failed'
  return 'vf-ud-status-pill is-pending'
}

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
  sectionKey?: string
}>

function findEnclosingFocusSection(container: HTMLElement, target: unknown): string | undefined {
  let found: string | undefined
  const walk = (node: unknown, currentSection: string | undefined): boolean => {
    if (!node || typeof node !== 'object') return false
    const elNode = node as HTMLElement & { children?: ArrayLike<unknown>; dataset?: Record<string, string> }
    const nextSection = elNode.dataset?.focusSection?.trim() || currentSection
    if (elNode === target) {
      found = nextSection
      return true
    }
    if (elNode.children) {
      for (let i = 0; i < elNode.children.length; i += 1) {
        if (walk(elNode.children[i], nextSection)) return true
      }
    }
    return false
  }
  walk(container, undefined)
  return found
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
  const sectionKey = findEnclosingFocusSection(container, active)
  if (!focusKey && !id && !sectionKey) return null
  return { focusKey, id, sectionKey }
}

function isEnabledFocusable(node: HTMLElement | null): node is HTMLElement {
  if (!node || typeof node.focus !== 'function') return false
  if (node.hidden) return false
  const maybeDisableable = node as HTMLElement & { disabled?: boolean }
  if (maybeDisableable.disabled) return false
  if (node.getAttribute?.('aria-disabled') === 'true') return false
  return true
}

function findFocusableBySnapshot(root: HTMLElement, snapshot: FocusSnapshot): HTMLElement | null {
  if (typeof root.querySelector === 'function') {
    const escapeCss = (val: string): string =>
      typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
        ? CSS.escape(val)
        : val.replace(/["\\]/g, '\\$&')
    if (snapshot.focusKey) {
      const byKey = root.querySelector<HTMLElement>(`[data-focus-key="${escapeCss(snapshot.focusKey)}"]`)
      if (byKey) return byKey
    }
    if (snapshot.id) {
      const byId = root.querySelector<HTMLElement>(`#${escapeCss(snapshot.id)}`)
      if (byId) return byId
    }
  }
  const walk = (node: unknown): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as HTMLElement & { children?: ArrayLike<unknown> }
    if (snapshot.focusKey && candidate.dataset?.focusKey === snapshot.focusKey) return candidate
    if (snapshot.id && candidate.id === snapshot.id) return candidate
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

function findFocusSectionContainer(root: HTMLElement, sectionKey: string | undefined): HTMLElement | null {
  if (!sectionKey) return null
  const walk = (node: unknown): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as HTMLElement & { children?: ArrayLike<unknown>; dataset?: Record<string, string> }
    if (candidate.dataset?.focusSection === sectionKey) return candidate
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

function findFirstEnabledButton(scope: HTMLElement, exclude: HTMLElement | null): HTMLElement | null {
  const walk = (node: unknown): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as HTMLElement & { children?: ArrayLike<unknown> }
    if (
      candidate !== exclude &&
      candidate.tagName === 'BUTTON' &&
      isEnabledFocusable(candidate)
    ) {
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
  return walk(scope)
}

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return
  const target = findFocusableBySnapshot(root, snapshot)
  if (isEnabledFocusable(target)) {
    target.focus({ preventScroll: true })
    return
  }
  const section = findFocusSectionContainer(root, snapshot.sectionKey)
  const fallbackButton = findFirstEnabledButton(section ?? root, target)
  if (fallbackButton) {
    fallbackButton.focus({ preventScroll: true })
    return
  }
  const fallbackContainer = section ?? root
  if (typeof fallbackContainer.focus === 'function') {
    fallbackContainer.tabIndex = -1
    fallbackContainer.setAttribute?.('tabindex', '-1')
    fallbackContainer.focus({ preventScroll: true })
  }
}

export type MountUserDashboardOptions = Readonly<{
  onNavigate?: (path: string) => void
  onUnauthorized?: () => void
  onUserUpdated?: () => void
  fetchImpl?: typeof fetch
}>

export function mountUserDashboardPage(
  container: HTMLElement,
  options: MountUserDashboardOptions = {},
): () => void {
  const controller = new AbortController()
  const { signal } = controller

  let data: UserDashboardPayload | null = null
  let loadEpoch = 0
  type PrefsDraft = {
    displayName: string
    plan: AuthPlan
    severityThreshold: SeverityThreshold
    autoReviewPrs: boolean
    emailDigest: boolean
  }
  let launcherFeedback: { tone: 'error'; message: string } | null = null
  let launcherDraft = ''
  let repoNameDraft = ''
  let repoBranchDraft = 'main'
  let repoDraftRevision = 0
  let prefsDraft: PrefsDraft | null = null
  let prefsDirty = false
  let prefsDraftRevision = 0
  let repoFeedback: { tone: 'ok' | 'error'; message: string } | null = null
  let reviewFeedback: { tone: 'ok' | 'error'; message: string } | null = null
  let prefsFeedback: { tone: 'ok' | 'error'; message: string } | null = null
  let busyRepo = false
  let busyPrefs = false
  let deletingReviewId: string | null = null
  let deletingRepoId: string | null = null
  let quickStartCollapsed = false
  let quickStartDismissed = false
  let renderController: AbortController | null = null
  let pickerListController: AbortController | null = null
  let pickerFetchController: AbortController | null = null

  let pickerOpen = false
  let pickerLoading = false
  let pickerLoaded = false
  let pickerOwnerDraft = ''
  let pickerOwnerTouched = false
  let pickerLoadedOwner = ''
  let pickerFilterDraft = ''
  let pickerGithubLinked = false
  let pickerAppInstallUrl = ''
  let pickerRepos: GitHubRepoPickerItem[] = []
  let pickerError: string | null = null
  let pickerLoadEpoch = 0
  const connectingPickerRepos = new Set<string>()
  const justConnectedPickerRepos = new Set<string>()

  // Register a single mount-level abort listener so re-renders never accumulate listeners.
  signal.addEventListener(
    'abort',
    () => {
      renderController?.abort()
      pickerListController?.abort()
      pickerFetchController?.abort()
    },
    { once: true },
  )

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    pickerListController?.abort()
    pickerListController = null
    renderController = new AbortController()
    return renderController.signal
  }

  function renderLoading(): void {
    resetRenderListeners()
    const root = el('div', undefined, 'vf-ud-root vf-user-dash')
    const panel = el('section', undefined, 'vf-ud-panel')
    const head = el('div', undefined, 'vf-ud-panel-head')
    const copyWrap = el('div')
    copyWrap.append(
      el('h2', 'Loading your isolated dashboard…'),
      el('p', 'Fetching your personal review history, tracked repositories, and workspace preferences.'),
    )
    head.append(copyWrap)
    panel.append(head)
    root.append(panel)
    container.replaceChildren(root)
  }

  function renderLoadError(error: unknown): void {
    const rSignal = resetRenderListeners()
    const root = el('div', undefined, 'vf-ud-root vf-user-dash')
    const panel = el('section', undefined, 'vf-ud-panel')
    const head = el('div', undefined, 'vf-ud-panel-head')
    const copyWrap = el('div')
    const message =
      error instanceof AuthApiError
        ? error.message
        : 'Could not load your personal dashboard right now.'
    copyWrap.append(el('h2', 'Unable to load personal dashboard'), el('p', message))
    const retryBtn = el('button', 'Try again', 'vf-ud-btn vf-ud-btn-primary') as HTMLButtonElement
    retryBtn.type = 'button'
    retryBtn.dataset.focusKey = 'dashboard-retry'
    retryBtn.addEventListener('click', () => void loadDashboard(), { signal: rSignal })
    head.append(copyWrap, retryBtn)
    panel.append(head)
    root.append(panel)
    container.replaceChildren(root)
  }

  function renderDashboard(): void {
    if (!data || signal.aborted) return
    const payload = data
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const safeUser = payload.user
    const rawEmail = typeof safeUser?.email === 'string' ? safeUser.email.trim() : ''
    const rawDisplayName =
      typeof safeUser?.display_name === 'string' ? safeUser.display_name.trim() : ''
    const displayName = rawDisplayName || rawEmail.split('@')[0]?.trim() || 'My'
    const workspaceSlug =
      typeof safeUser?.workspace_slug === 'string' && safeUser.workspace_slug.trim()
        ? safeUser.workspace_slug.trim()
        : 'personal'
    const safePlan: AuthPlan = normalizePlan(safeUser?.plan)
    const safeReviews: readonly UserReviewRecord[] = Array.isArray(payload.reviews)
      ? payload.reviews
      : []
    const safeRepos: readonly UserRepository[] = Array.isArray(payload.repositories)
      ? payload.repositories
      : []
    const safeSummary = {
      total_reviews:
        typeof payload.summary?.total_reviews === 'number'
          ? payload.summary.total_reviews
          : safeReviews.length,
      completed_reviews:
        typeof payload.summary?.completed_reviews === 'number'
          ? payload.summary.completed_reviews
          : safeReviews.filter((r) => r.status === 'completed').length,
      total_findings:
        typeof payload.summary?.total_findings === 'number' ? payload.summary.total_findings : 0,
      high_critical_findings:
        typeof payload.summary?.high_critical_findings === 'number'
          ? payload.summary.high_critical_findings
          : 0,
      repositories_count:
        typeof payload.summary?.repositories_count === 'number'
          ? payload.summary.repositories_count
          : safeRepos.length,
    }
    const safePrefs = {
      severity_threshold: normalizeSeverityThreshold(payload.preferences?.severity_threshold),
      auto_review_prs:
        typeof payload.preferences?.auto_review_prs === 'boolean'
          ? payload.preferences.auto_review_prs
          : true,
      email_digest:
        typeof payload.preferences?.email_digest === 'boolean'
          ? payload.preferences.email_digest
          : false,
    }

    const root = el('div', undefined, 'vf-ud-root vf-user-dash')
    root.dataset.workspaceSlug = workspaceSlug

    // 1. Personal Workspace Header
    const header = el('header', undefined, 'vf-ud-header')
    const identity = el('div', undefined, 'vf-ud-identity')
    const titleRow = el('div', undefined, 'vf-ud-title-row')
    const initials = userInitials({ display_name: rawDisplayName, email: rawEmail })
    const avatar = el('span', undefined, 'vf-ud-avatar')
    avatar.setAttribute('aria-hidden', 'true')
    const safeAvatarUrl = sanitizeAvatarUrl(safeUser?.avatar_url)
    if (safeAvatarUrl) {
      const img = document.createElement('img')
      img.className = 'vf-avatar-img'
      img.alt = ''
      img.width = 32
      img.height = 32
      img.referrerPolicy = 'no-referrer'
      img.decoding = 'async'
      img.setAttribute('alt', '')
      img.setAttribute('width', '32')
      img.setAttribute('height', '32')
      img.setAttribute('referrerpolicy', 'no-referrer')
      const fallbackToInitials = () => {
        if (typeof img.remove === 'function') img.remove()
        avatar.textContent = initials
      }
      img.addEventListener('error', fallbackToInitials, { once: true, signal: rSignal })
      img.src = safeAvatarUrl
      img.setAttribute('src', safeAvatarUrl)
      avatar.append(img)
      if (img.complete === true && img.naturalWidth === 0) {
        fallbackToInitials()
      }
    } else {
      avatar.textContent = initials
    }
    const h1 = el('h1', `${displayName}'s Dashboard`)
    const planPill = el('span', planDisplayLabel(safePlan), `vf-plan-pill is-${safePlan}`)
    titleRow.append(avatar, h1, planPill)

    const metaRow = el('div', undefined, 'vf-ud-meta-row')
    const slugBadge = el('span', workspaceSlug, 'vf-ud-slug-badge')
    metaRow.append(slugBadge)
    const safeGithubLogin = sanitizeGitHubLogin(safeUser?.github_login)
    if (safeGithubLogin) {
      metaRow.append(el('span', `@${safeGithubLogin}`, 'vf-ud-github-badge'))
    }
    const emailText = el('span', rawEmail || 'Personal account')
    const tenantBadge = el('span', undefined, 'vf-auth-isolation-pill')
    const tenantDot = el('span', undefined, 'vf-auth-isolation-dot')
    tenantDot.setAttribute('aria-hidden', 'true')
    tenantBadge.append(
      tenantDot,
      document.createTextNode('Isolated tenant · Only you can see this dashboard'),
    )
    metaRow.append(emailText, tenantBadge)
    identity.append(titleRow, metaRow)
    header.append(identity)

    // 2. Single Hairline-Divided Horizontal KPI Strip
    const kpis = el('section', undefined, 'vf-ud-kpis')
    kpis.dataset.kpiStrip = 'true'
    kpis.setAttribute('aria-label', 'Personal workspace metrics')
    const kpiDefs = [
      {
        label: 'Reviews Run',
        value: String(safeSummary.total_reviews),
        hint: `${safeSummary.completed_reviews} completed`,
        tone: '',
      },
      {
        label: 'Open Findings',
        value: String(safeSummary.total_findings),
        hint: `${safeSummary.high_critical_findings} high/critical`,
        tone: safeSummary.high_critical_findings > 0 ? 'is-amber' : 'is-emerald',
      },
      {
        label: 'Repositories',
        value: String(safeSummary.repositories_count),
        hint: 'Tracked in workspace',
        tone: '',
      },
      {
        label: 'Current Plan',
        value: planDisplayLabel(safePlan),
        hint: 'Isolated personal tenant',
        tone: 'is-emerald',
      },
    ] as const
    for (const item of kpiDefs) {
      const card = el('article', undefined, 'vf-ud-kpi')
      card.append(
        el('span', item.label, 'vf-ud-kpi-label'),
        el('strong', item.value, `vf-ud-kpi-value${item.tone ? ` ${item.tone}` : ''}`),
        el('span', item.hint, 'vf-ud-kpi-hint'),
      )
      kpis.append(card)
    }

    // 3. Clean Inline Quick PR Review Action Bar
    const launcherPanel = el('section', undefined, 'vf-ud-launcher-bar')
    launcherPanel.dataset.focusSection = 'launcher'
    launcherPanel.setAttribute('aria-label', 'Quick PR review launcher')
    const launcherCopy = el('div', undefined, 'vf-ud-launcher-copy')
    launcherCopy.append(
      el('h2', 'Run a PR Review'),
      el('p', 'Paste a public GitHub pull request URL — results sync straight into your workspace.'),
    )

    const launcherForm = el('form', undefined, 'vf-ud-launcher-form') as HTMLFormElement
    launcherForm.noValidate = true
    const launcherInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    launcherInput.id = 'vf-ud-launcher-pr'
    launcherInput.dataset.focusKey = 'launcher-pr-input'
    launcherInput.type = 'url'
    launcherInput.name = 'pr_url'
    launcherInput.value = launcherDraft
    launcherInput.placeholder = 'Paste GitHub PR URL (https://github.com/owner/repo/pull/123)'
    launcherInput.setAttribute('aria-label', 'GitHub pull request URL')
    launcherInput.addEventListener(
      'input',
      () => {
        launcherDraft = launcherInput.value
      },
      { signal: rSignal },
    )
    const launcherBtn = el(
      'button',
      'Run Review',
      'vf-ud-btn vf-ud-btn-primary',
    ) as HTMLButtonElement
    launcherBtn.type = 'submit'
    launcherBtn.dataset.focusKey = 'launcher-submit'
    launcherForm.append(launcherInput, launcherBtn)
    launcherForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        const rawUrl = launcherInput.value.trim()
        launcherDraft = rawUrl
        if (!rawUrl) {
          launcherFeedback = null
          options.onNavigate?.('/review')
          return
        }
        if (!isValidGitHubPrUrl(rawUrl)) {
          launcherFeedback = {
            tone: 'error',
            message:
              'Enter a valid public GitHub pull request URL (e.g. https://github.com/owner/repo/pull/123).',
          }
          renderDashboard()
          return
        }
        launcherFeedback = null
        launcherDraft = ''
        options.onNavigate?.(`/review?pr=${encodeURIComponent(rawUrl)}`)
      },
      { signal: rSignal },
    )
    const launcherRow = el('div', undefined, 'vf-ud-launcher-row')
    launcherRow.append(launcherCopy, launcherForm)
    launcherPanel.append(launcherRow)
    if (launcherFeedback) {
      const fb = el('div', launcherFeedback.message, 'vf-ud-feedback is-error')
      fb.setAttribute('role', 'alert')
      launcherPanel.append(fb)
    }

    // 3-5. Full-width single-column sections stack: Repositories -> Review History -> Preferences
    const sections = el('div', undefined, 'vf-ud-sections')
    sections.dataset.layout = 'single-column'

    // 3. My Repositories Panel
    const reposPanel = el('section', undefined, 'vf-ud-panel')
    reposPanel.dataset.section = 'repos'
    reposPanel.dataset.focusSection = 'repos'
    reposPanel.setAttribute('aria-label', 'My repositories')
    const reposHead = el('div', undefined, 'vf-ud-panel-head')
    const reposHeadText = el('div')
    reposHeadText.append(
      el('h2', 'My Repositories'),
      el('p', 'Track GitHub repositories in owner/repo format for your personal workspace.'),
    )
    const importToggleBtn = el(
      'button',
      pickerOpen ? 'Hide GitHub Picker' : 'Import from GitHub',
      pickerOpen ? 'vf-ud-btn is-active' : 'vf-ud-btn vf-ud-btn-github',
    ) as HTMLButtonElement
    importToggleBtn.type = 'button'
    importToggleBtn.dataset.focusKey = 'github-picker-toggle'
    importToggleBtn.dataset.githubPickerToggle = 'true'
    importToggleBtn.setAttribute('aria-expanded', pickerOpen ? 'true' : 'false')
    importToggleBtn.setAttribute('aria-controls', 'vf-ud-github-picker')
    importToggleBtn.addEventListener(
      'click',
      () => {
        pickerOpen = !pickerOpen
        if (pickerOpen) {
          pickerError = null
          if (!pickerLoaded && !pickerLoading) {
            void loadGitHubRepos()
            return
          }
          renderDashboard()
        } else {
          pickerLoadEpoch += 1
          pickerFetchController?.abort()
          pickerFetchController = null
          pickerLoading = false
          renderDashboard()
        }
      },
      { signal: rSignal },
    )
    reposHead.append(reposHeadText, importToggleBtn)

    const repoForm = el('form', undefined, 'vf-ud-repo-form') as HTMLFormElement
    repoForm.id = 'repo-form'
    repoForm.noValidate = true
    const repoInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    repoInput.id = 'vf-ud-repo-name'
    repoInput.dataset.focusKey = 'repo-name-input'
    repoInput.type = 'text'
    repoInput.name = 'full_name'
    repoInput.value = repoNameDraft
    repoInput.placeholder = 'owner/repo'
    repoInput.setAttribute('aria-label', 'Repository owner/repo')
    repoInput.addEventListener(
      'input',
      () => {
        repoNameDraft = repoInput.value
        repoDraftRevision += 1
      },
      { signal: rSignal },
    )
    const branchInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    branchInput.id = 'vf-ud-repo-branch'
    branchInput.dataset.focusKey = 'repo-branch-input'
    branchInput.type = 'text'
    branchInput.name = 'default_branch'
    branchInput.value = repoBranchDraft
    branchInput.placeholder = 'main'
    branchInput.setAttribute('aria-label', 'Default branch')
    branchInput.addEventListener(
      'input',
      () => {
        repoBranchDraft = branchInput.value
        repoDraftRevision += 1
      },
      { signal: rSignal },
    )
    const addRepoBtn = el(
      'button',
      busyRepo ? 'Adding…' : 'Add Repo',
      'vf-ud-btn vf-ud-btn-primary',
    ) as HTMLButtonElement
    addRepoBtn.type = 'submit'
    addRepoBtn.dataset.focusKey = 'repo-add-btn'
    addRepoBtn.disabled = busyRepo
    repoForm.append(repoInput, branchInput, addRepoBtn)
    repoForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        if (busyRepo) return
        repoNameDraft = repoInput.value
        repoBranchDraft = branchInput.value
        const fullName = repoInput.value.trim()
        const defaultBranch = branchInput.value.trim() || 'main'
        if (!isValidRepoFullName(fullName)) {
          repoFeedback = {
            tone: 'error',
            message: 'Enter a valid repository in owner/repo format (e.g. veriforgeai/veriforge).',
          }
          renderDashboard()
          return
        }
        if (!isValidGitBranchName(defaultBranch)) {
          repoFeedback = {
            tone: 'error',
            message:
              'Enter a valid git branch name (max 120 chars, no spaces, "..", "@{", bare "@", leading "-"/"/", or dot-prefixed/".lock" segments).',
          }
          renderDashboard()
          return
        }
        const submitRevision = repoDraftRevision
        busyRepo = true
        repoFeedback = null
        renderDashboard()
        void addUserRepository(
          { full_name: fullName, default_branch: defaultBranch, auto_review: true },
          { fetchImpl: options.fetchImpl, signal },
        )
          .then(() => {
            if (signal.aborted) return
            busyRepo = false
            if (repoDraftRevision === submitRevision) {
              repoNameDraft = ''
              repoBranchDraft = 'main'
            }
            repoFeedback = { tone: 'ok', message: `Added ${fullName} to your workspace.` }
            return loadDashboard(true)
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            busyRepo = false
            repoFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not add repository.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )

    reposPanel.append(reposHead, repoForm)
    if (repoFeedback) {
      const fb = el('div', repoFeedback.message, `vf-ud-feedback is-${repoFeedback.tone}`)
      fb.setAttribute('role', repoFeedback.tone === 'error' ? 'alert' : 'status')
      reposPanel.append(fb)
    }

    reposPanel.append(buildGitHubPickerSection(safeRepos, rSignal))

    if (safeRepos.length === 0) {
      reposPanel.append(
        el(
          'div',
          'No repositories tracked yet. Add an owner/repo above to track it in your personal dashboard.',
          'vf-ud-empty',
        ),
      )
    } else {
      const repoList = el('div', undefined, 'vf-ud-list')
      for (const repo of safeRepos) {
        repoList.append(buildRepoRow(repo, rSignal))
      }
      reposPanel.append(repoList)
    }

    // 4. My Review History Panel
    const reviewsPanel = el('section', undefined, 'vf-ud-panel')
    reviewsPanel.dataset.section = 'reviews'
    reviewsPanel.dataset.focusSection = 'reviews'
    reviewsPanel.setAttribute('aria-label', 'My review history')
    const reviewsHead = el('div', undefined, 'vf-ud-panel-head')
    const reviewsHeadText = el('div')
    reviewsHeadText.append(
      el('h2', 'My Review History'),
      el('p', 'Reviews run while signed in are stored privately inside your tenant.'),
    )
    reviewsHead.append(reviewsHeadText)
    reviewsPanel.append(reviewsHead)

    if (reviewFeedback) {
      const fb = el('div', reviewFeedback.message, `vf-ud-feedback is-${reviewFeedback.tone}`)
      fb.setAttribute('role', reviewFeedback.tone === 'error' ? 'alert' : 'status')
      reviewsPanel.append(fb)
    }

    if (safeReviews.length === 0) {
      reviewsPanel.append(
        el(
          'div',
          'No personal reviews yet. Launch a public PR review above and it will appear here automatically.',
          'vf-ud-empty',
        ),
      )
    } else {
      const reviewList = el('div', undefined, 'vf-ud-list')
      for (const review of safeReviews) {
        reviewList.append(buildReviewRow(review, rSignal))
      }
      reviewsPanel.append(reviewList)
    }

    // 5. Workspace Preferences Panel (2-column label-on-left / control-on-right matching /settings)
    const prefsPanel = el('section', undefined, 'vf-ud-panel')
    prefsPanel.dataset.section = 'prefs'
    prefsPanel.dataset.focusSection = 'prefs'
    prefsPanel.setAttribute('aria-label', 'Workspace preferences')
    const prefsHead = el('div', undefined, 'vf-ud-panel-head')
    const prefsHeadText = el('div')
    prefsHeadText.append(
      el('h2', 'Workspace Preferences'),
      el('p', 'Customize your display profile, plan tier, and alert thresholds.'),
    )
    prefsHead.append(prefsHeadText)

    const effectiveDisplayName = prefsDirty && prefsDraft ? prefsDraft.displayName : rawDisplayName
    const effectivePlan = prefsDirty && prefsDraft ? prefsDraft.plan : safePlan
    const effectiveSeverity =
      prefsDirty && prefsDraft ? prefsDraft.severityThreshold : safePrefs.severity_threshold
    const effectiveAutoReview =
      prefsDirty && prefsDraft ? prefsDraft.autoReviewPrs : safePrefs.auto_review_prs
    const effectiveEmailDigest =
      prefsDirty && prefsDraft ? prefsDraft.emailDigest : safePrefs.email_digest

    const prefsForm = el('form', undefined, 'vf-ud-prefs-form') as HTMLFormElement

    const nameRow = el('div', undefined, 'vf-ud-pref-row')
    const nameLabelWrap = el('div', undefined, 'vf-ud-pref-label')
    const nameLabel = el('label', 'Display name', 'vf-ud-pref-title') as HTMLLabelElement
    nameLabel.htmlFor = 'vf-ud-display-name'
    nameLabelWrap.append(
      nameLabel,
      el('span', 'Shown on your personal dashboard header and activity.', 'vf-ud-pref-desc'),
    )
    const nameControl = el('div', undefined, 'vf-ud-pref-control')
    const nameInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    nameInput.id = 'vf-ud-display-name'
    nameInput.dataset.focusKey = 'prefs-display-name'
    nameInput.name = 'display_name'
    nameInput.type = 'text'
    nameInput.value = effectiveDisplayName
    nameControl.append(nameInput)
    nameRow.append(nameLabelWrap, nameControl)

    const planRow = el('div', undefined, 'vf-ud-pref-row')
    const planLabelWrap = el('div', undefined, 'vf-ud-pref-label')
    const planLabel = el('label', 'Plan tier', 'vf-ud-pref-title') as HTMLLabelElement
    planLabel.htmlFor = 'vf-ud-plan'
    planLabelWrap.append(
      planLabel,
      el('span', 'Controls personal workspace quotas and collaboration limits.', 'vf-ud-pref-desc'),
    )
    const planControl = el('div', undefined, 'vf-ud-pref-control')
    const planSelect = el('select', undefined, 'vf-ud-select') as HTMLSelectElement
    planSelect.id = 'vf-ud-plan'
    planSelect.dataset.focusKey = 'prefs-plan'
    planSelect.name = 'plan'
    for (const [val, label] of [
      ['free', 'Free ($0)'],
      ['pro', 'Pro ($15/seat/mo)'],
      ['team', 'Team ($49/team/mo)'],
    ] as const) {
      const opt = el('option', label) as HTMLOptionElement
      opt.value = val
      if (effectivePlan === val) opt.selected = true
      planSelect.append(opt)
    }
    planSelect.value = effectivePlan
    planControl.append(planSelect)
    planRow.append(planLabelWrap, planControl)

    const sevRow = el('div', undefined, 'vf-ud-pref-row')
    const sevLabelWrap = el('div', undefined, 'vf-ud-pref-label')
    const sevLabel = el('label', 'Severity threshold', 'vf-ud-pref-title') as HTMLLabelElement
    sevLabel.htmlFor = 'vf-ud-severity'
    sevLabelWrap.append(
      sevLabel,
      el('span', 'Minimum finding severity highlighted in review summaries.', 'vf-ud-pref-desc'),
    )
    const sevControl = el('div', undefined, 'vf-ud-pref-control')
    const sevSelect = el('select', undefined, 'vf-ud-select') as HTMLSelectElement
    sevSelect.id = 'vf-ud-severity'
    sevSelect.dataset.focusKey = 'prefs-severity'
    sevSelect.name = 'severity_threshold'
    for (const [val, label] of [
      ['low', 'Low & above'],
      ['medium', 'Medium & above'],
      ['high', 'High & Critical'],
      ['critical', 'Critical only'],
    ] as const) {
      const opt = el('option', label) as HTMLOptionElement
      opt.value = val
      if (effectiveSeverity === val) opt.selected = true
      sevSelect.append(opt)
    }
    sevSelect.value = effectiveSeverity
    sevControl.append(sevSelect)
    sevRow.append(sevLabelWrap, sevControl)

    const autoRow = el('label', undefined, 'vf-ud-pref-row vf-ud-toggle-row') as HTMLLabelElement
    const autoLabelWrap = el('span', undefined, 'vf-ud-pref-label')
    autoLabelWrap.append(
      el('span', 'Auto-review incoming pull requests', 'vf-ud-pref-title'),
      el('span', 'Trigger verified reviews automatically when pull requests open.', 'vf-ud-pref-desc'),
    )
    const autoControl = el('span', undefined, 'vf-ud-pref-control')
    const autoState = el('span', effectiveAutoReview ? 'Enabled' : 'Disabled', 'vf-ud-toggle-state')
    const autoCheck = el('input') as HTMLInputElement
    autoCheck.id = 'vf-ud-auto-review'
    autoCheck.type = 'checkbox'
    autoCheck.name = 'auto_review_prs'
    autoCheck.dataset.focusKey = 'prefs-auto-review'
    autoCheck.checked = effectiveAutoReview
    autoControl.append(autoState, autoCheck)
    autoRow.append(autoLabelWrap, autoControl)

    const digestRow = el('label', undefined, 'vf-ud-pref-row vf-ud-toggle-row') as HTMLLabelElement
    const digestLabelWrap = el('span', undefined, 'vf-ud-pref-label')
    digestLabelWrap.append(
      el('span', 'Weekly findings email digest', 'vf-ud-pref-title'),
      el('span', 'Receive a weekly summary of verified findings across tracked repos.', 'vf-ud-pref-desc'),
    )
    const digestControl = el('span', undefined, 'vf-ud-pref-control')
    const digestState = el('span', effectiveEmailDigest ? 'Enabled' : 'Disabled', 'vf-ud-toggle-state')
    const digestCheck = el('input') as HTMLInputElement
    digestCheck.id = 'vf-ud-email-digest'
    digestCheck.type = 'checkbox'
    digestCheck.name = 'email_digest'
    digestCheck.dataset.focusKey = 'prefs-email-digest'
    digestCheck.checked = effectiveEmailDigest
    digestControl.append(digestState, digestCheck)
    digestRow.append(digestLabelWrap, digestControl)

    const syncPrefsDraft = (): void => {
      prefsDirty = true
      prefsDraftRevision += 1
      autoState.textContent = autoCheck.checked ? 'Enabled' : 'Disabled'
      digestState.textContent = digestCheck.checked ? 'Enabled' : 'Disabled'
      prefsDraft = {
        displayName: nameInput.value,
        plan: normalizePlan(planSelect.value),
        severityThreshold: normalizeSeverityThreshold(sevSelect.value),
        autoReviewPrs: autoCheck.checked,
        emailDigest: digestCheck.checked,
      }
    }
    nameInput.addEventListener('input', syncPrefsDraft, { signal: rSignal })
    planSelect.addEventListener('change', syncPrefsDraft, { signal: rSignal })
    sevSelect.addEventListener('change', syncPrefsDraft, { signal: rSignal })
    autoCheck.addEventListener('change', syncPrefsDraft, { signal: rSignal })
    digestCheck.addEventListener('change', syncPrefsDraft, { signal: rSignal })

    const savePrefsBtn = el(
      'button',
      busyPrefs ? 'Saving preferences…' : 'Save Preferences',
      'vf-ud-btn vf-ud-btn-primary',
    ) as HTMLButtonElement
    savePrefsBtn.type = 'submit'
    savePrefsBtn.dataset.focusKey = 'prefs-save-btn'
    savePrefsBtn.disabled = busyPrefs

    const prefsActions = el('div', undefined, 'vf-ud-prefs-actions')
    prefsActions.append(savePrefsBtn)

    prefsForm.append(nameRow, planRow, sevRow, autoRow, digestRow, prefsActions)
    prefsForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        if (busyPrefs) return
        syncPrefsDraft()
        const submitRevision = prefsDraftRevision
        const nextName = nameInput.value.trim()
        const nextPlan: AuthPlan = normalizePlan(planSelect.value)
        const nextSeverity: SeverityThreshold = normalizeSeverityThreshold(sevSelect.value)
        busyPrefs = true
        prefsFeedback = null
        renderDashboard()

        void updateUserPreferences(
          {
            ...(nextName ? { display_name: nextName } : {}),
            plan: nextPlan,
            preferences: {
              severity_threshold: nextSeverity,
              auto_review_prs: autoCheck.checked,
              email_digest: digestCheck.checked,
            },
          },
          { fetchImpl: options.fetchImpl, signal },
        )
          .then((updated) => {
            if (signal.aborted) return
            busyPrefs = false
            if (prefsDraftRevision === submitRevision) {
              prefsDirty = false
              prefsDraft = null
            }
            if (data) {
              data = {
                ...data,
                user: updated.user,
                preferences: updated.preferences,
              }
            }
            prefsFeedback = { tone: 'ok', message: 'Preferences saved to your isolated workspace.' }
            options.onUserUpdated?.()
            renderDashboard()
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            busyPrefs = false
            prefsFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not save preferences.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )

    prefsPanel.append(prefsHead, prefsForm)
    if (prefsFeedback) {
      const fb = el('div', prefsFeedback.message, `vf-ud-feedback is-${prefsFeedback.tone}`)
      fb.setAttribute('role', prefsFeedback.tone === 'error' ? 'alert' : 'status')
      prefsPanel.append(fb)
    }

    sections.append(reposPanel, reviewsPanel, prefsPanel)

    // Optional Collapsible / Dismissible 3-Step Onboarding Strip (shown when 0 reviews OR 0 repositories)
    const hasRepos = safeRepos.length > 0
    const hasReviews = safeReviews.length > 0
    const showQuickStart = (!hasRepos || !hasReviews) && !quickStartDismissed

    const children: HTMLElement[] = [header, kpis, launcherPanel]
    if (showQuickStart) {
      const quickStart = el(
        'section',
        undefined,
        quickStartCollapsed ? 'vf-ud-quickstart is-collapsed' : 'vf-ud-quickstart',
      )
      quickStart.dataset.section = 'quick-start'
      quickStart.dataset.focusSection = 'quick-start'
      quickStart.setAttribute('aria-label', 'Quick Start · 3 Steps')

      const qsHead = el('div', undefined, 'vf-ud-quickstart-head')
      const qsTitleGroup = el('div', undefined, 'vf-ud-quickstart-title-wrap')
      const completedCore = (hasRepos ? 1 : 0) + (hasReviews ? 1 : 0)
      const progressBadge = el(
        'span',
        `${completedCore}/2 core steps complete`,
        'vf-ud-quickstart-progress',
      )
      qsTitleGroup.append(el('h2', 'Quick Start · 3 Steps'), progressBadge)

      const qsControls = el('div', undefined, 'vf-ud-quickstart-controls')
      const toggleQsBtn = el(
        'button',
        quickStartCollapsed ? 'Show steps' : 'Hide steps',
        'vf-ud-quickstart-ctrl',
      ) as HTMLButtonElement
      toggleQsBtn.type = 'button'
      toggleQsBtn.dataset.action = 'toggle-quickstart'
      toggleQsBtn.dataset.focusKey = 'qs-toggle'
      toggleQsBtn.setAttribute('aria-expanded', quickStartCollapsed ? 'false' : 'true')
      toggleQsBtn.addEventListener(
        'click',
        () => {
          quickStartCollapsed = !quickStartCollapsed
          renderDashboard()
        },
        { signal: rSignal },
      )
      const dismissQsBtn = el('button', 'Dismiss', 'vf-ud-quickstart-ctrl') as HTMLButtonElement
      dismissQsBtn.type = 'button'
      dismissQsBtn.dataset.action = 'dismiss-quickstart'
      dismissQsBtn.dataset.focusKey = 'qs-dismiss'
      dismissQsBtn.setAttribute('aria-label', 'Dismiss quick start checklist')
      dismissQsBtn.addEventListener(
        'click',
        () => {
          quickStartDismissed = true
          renderDashboard()
        },
        { signal: rSignal },
      )
      qsControls.append(toggleQsBtn, dismissQsBtn)
      qsHead.append(qsTitleGroup, qsControls)

      const stepList = el('ol', undefined, 'vf-ud-quickstart-list')
      stepList.hidden = quickStartCollapsed

      // Step 1: Track a repository
      const step1 = el(
        'li',
        undefined,
        hasRepos ? 'vf-ud-quickstart-step is-done' : 'vf-ud-quickstart-step',
      )
      step1.dataset.step = 'track-repo'
      step1.dataset.done = hasRepos ? 'true' : 'false'
      const step1Check = el('span', hasRepos ? '✓' : '1', 'vf-ud-quickstart-check')
      step1Check.setAttribute('aria-hidden', 'true')
      const step1Body = el('div', undefined, 'vf-ud-quickstart-body')
      step1Body.append(
        el('strong', 'Track a repository'),
        el(
          'span',
          hasRepos
            ? 'Repository connected to your workspace.'
            : 'Add an owner/repo below to scope findings and rules.',
          'vf-ud-quickstart-desc',
        ),
      )
      const step1Link = el(
        'a',
        hasRepos ? 'Manage repos →' : 'Add repository →',
        'vf-ud-quickstart-link',
      ) as HTMLAnchorElement
      step1Link.href = '#repo-form'
      step1Link.dataset.focusKey = 'qs-track-repo'
      step1Link.addEventListener(
        'click',
        (evt) => {
          const mouseEvt = evt as MouseEvent
          if (mouseEvt.metaKey || mouseEvt.ctrlKey || mouseEvt.shiftKey || mouseEvt.altKey) return
          evt.preventDefault()
          if (typeof repoForm.scrollIntoView === 'function') {
            repoForm.scrollIntoView({ behavior: 'smooth', block: 'center' })
          }
          repoInput.focus()
        },
        { signal: rSignal },
      )
      step1Body.append(step1Link)
      step1.append(step1Check, step1Body)

      // Step 2: Run your first verified PR review
      const step2 = el(
        'li',
        undefined,
        hasReviews ? 'vf-ud-quickstart-step is-done' : 'vf-ud-quickstart-step',
      )
      step2.dataset.step = 'first-review'
      step2.dataset.done = hasReviews ? 'true' : 'false'
      const step2Check = el('span', hasReviews ? '✓' : '2', 'vf-ud-quickstart-check')
      step2Check.setAttribute('aria-hidden', 'true')
      const step2Body = el('div', undefined, 'vf-ud-quickstart-body')
      step2Body.append(
        el('strong', 'Run your first verified PR review'),
        el(
          'span',
          hasReviews
            ? 'First verified PR review recorded in your workspace.'
            : 'Submit any public GitHub PR for citation-verified findings.',
          'vf-ud-quickstart-desc',
        ),
      )
      const step2Link = el(
        'a',
        hasReviews ? 'View PR Review →' : 'Open PR Review →',
        'vf-ud-quickstart-link',
      ) as HTMLAnchorElement
      step2Link.href = '/review'
      step2Link.dataset.focusKey = 'qs-run-review'
      step2Link.addEventListener(
        'click',
        (evt) => {
          const mouseEvt = evt as MouseEvent
          if (mouseEvt.metaKey || mouseEvt.ctrlKey || mouseEvt.shiftKey || mouseEvt.altKey) return
          if (!options.onNavigate) return
          evt.preventDefault()
          options.onNavigate('/review')
        },
        { signal: rSignal },
      )
      step2Body.append(step2Link)
      step2.append(step2Check, step2Body)

      // Step 3: Configure review rules or API key
      const step3 = el('li', undefined, 'vf-ud-quickstart-step')
      step3.dataset.step = 'configure-rules'
      step3.dataset.done = 'false'
      const step3Check = el('span', '3', 'vf-ud-quickstart-check')
      step3Check.setAttribute('aria-hidden', 'true')
      const step3Body = el('div', undefined, 'vf-ud-quickstart-body')
      step3Body.append(
        el('strong', 'Configure review rules or API key'),
        el(
          'span',
          'Customize path allowlists, YAML policies, or create a scoped CLI/CI API key.',
          'vf-ud-quickstart-desc',
        ),
      )
      const step3Links = el('div', undefined, 'vf-ud-quickstart-links')
      const scopesLink = el('a', 'Review Rules →', 'vf-ud-quickstart-link') as HTMLAnchorElement
      scopesLink.href = '/scopes'
      scopesLink.dataset.focusKey = 'qs-scopes'
      scopesLink.addEventListener(
        'click',
        (evt) => {
          const mouseEvt = evt as MouseEvent
          if (mouseEvt.metaKey || mouseEvt.ctrlKey || mouseEvt.shiftKey || mouseEvt.altKey) return
          if (!options.onNavigate) return
          evt.preventDefault()
          options.onNavigate('/scopes')
        },
        { signal: rSignal },
      )
      const billingLink = el('a', 'API Keys & Plan →', 'vf-ud-quickstart-link') as HTMLAnchorElement
      billingLink.href = '/settings/billing'
      billingLink.dataset.focusKey = 'qs-billing'
      billingLink.addEventListener(
        'click',
        (evt) => {
          const mouseEvt = evt as MouseEvent
          if (mouseEvt.metaKey || mouseEvt.ctrlKey || mouseEvt.shiftKey || mouseEvt.altKey) return
          if (!options.onNavigate) return
          evt.preventDefault()
          options.onNavigate('/settings/billing')
        },
        { signal: rSignal },
      )
      step3Links.append(scopesLink, billingLink)
      step3Body.append(step3Links)
      step3.append(step3Check, step3Body)

      stepList.append(step1, step2, step3)
      quickStart.append(qsHead, stepList)
      children.push(quickStart)
    }

    children.push(sections)
    root.append(...children)
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  function buildReviewRow(review: UserReviewRecord, rSignal: AbortSignal): HTMLElement {
    const item = el('article', undefined, 'vf-ud-item')
    item.dataset.reviewJobId = review.job_id

    const main = el('div', undefined, 'vf-ud-item-main')
    const titleLabel =
      review.pull_request !== undefined
        ? `${review.repository} · PR #${review.pull_request}`
        : review.repository
    main.append(el('span', titleLabel, 'vf-ud-item-title'))

    const meta = el('div', undefined, 'vf-ud-item-meta')
    meta.append(
      el('span', review.status, statusPillClass(review.status)),
      el('span', `${review.findings_count} findings · ${review.high_critical_count} high/crit`),
      el('span', formatReviewMode(review.mode)),
      el('span', formatDate(review.recorded_at)),
    )
    main.append(meta)

    const actions = el('div', undefined, 'vf-ud-item-actions')
    if (isSafeHttpsGitHubUrl(review.pull_request_url)) {
      const prUrl = review.pull_request_url
      const rerunBtn = el('button', 'Re-run', 'vf-ud-btn') as HTMLButtonElement
      rerunBtn.type = 'button'
      rerunBtn.dataset.focusKey = `rerun-review-${review.job_id}`
      rerunBtn.addEventListener(
        'click',
        () => {
          options.onNavigate?.(`/review?pr=${encodeURIComponent(prUrl)}`)
        },
        { signal: rSignal },
      )
      actions.append(rerunBtn)
    }

    const delBtn = el(
      'button',
      deletingReviewId === review.job_id ? 'Deleting…' : 'Delete',
      'vf-ud-btn vf-ud-btn-danger',
    ) as HTMLButtonElement
    delBtn.type = 'button'
    delBtn.dataset.deleteReview = review.job_id
    delBtn.dataset.focusKey = `delete-review-${review.job_id}`
    delBtn.disabled = deletingReviewId === review.job_id
    delBtn.addEventListener(
      'click',
      () => {
        if (deletingReviewId) return
        deletingReviewId = review.job_id
        reviewFeedback = null
        renderDashboard()
        void deleteUserReview(review.job_id, { fetchImpl: options.fetchImpl, signal })
          .then(() => {
            if (signal.aborted) return
            deletingReviewId = null
            reviewFeedback = { tone: 'ok', message: 'Review removed from your dashboard.' }
            return loadDashboard(true)
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            deletingReviewId = null
            reviewFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not delete review.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )
    actions.append(delBtn)

    item.append(main, actions)
    return item
  }

  function buildRepoRow(repo: UserRepository, rSignal: AbortSignal): HTMLElement {
    const item = el('article', undefined, 'vf-ud-item')
    item.dataset.repoId = repo.id

    const main = el('div', undefined, 'vf-ud-item-main')
    main.append(el('span', repo.full_name, 'vf-ud-item-title'))
    const meta = el('div', undefined, 'vf-ud-item-meta')
    meta.append(
      el('span', `branch: ${repo.default_branch}`),
      el('span', repo.auto_review ? 'Auto-review ON' : 'Manual review'),
    )
    main.append(meta)

    const actions = el('div', undefined, 'vf-ud-item-actions')
    const delBtn = el(
      'button',
      deletingRepoId === repo.id ? 'Removing…' : 'Remove',
      'vf-ud-btn vf-ud-btn-danger',
    ) as HTMLButtonElement
    delBtn.type = 'button'
    delBtn.dataset.deleteRepo = repo.id
    delBtn.dataset.focusKey = `delete-repo-${repo.id}`
    delBtn.disabled = deletingRepoId === repo.id
    delBtn.addEventListener(
      'click',
      () => {
        if (deletingRepoId) return
        deletingRepoId = repo.id
        repoFeedback = null
        renderDashboard()
        void deleteUserRepository(repo.id, { fetchImpl: options.fetchImpl, signal })
          .then(() => {
            if (signal.aborted) return
            deletingRepoId = null
            const removedKey = repo.full_name.trim().toLowerCase()
            justConnectedPickerRepos.delete(removedKey)
            if (pickerRepos.some((item) => item.full_name.trim().toLowerCase() === removedKey)) {
              pickerRepos = pickerRepos.map((item) =>
                item.full_name.trim().toLowerCase() === removedKey
                  ? { ...item, already_connected: false }
                  : item,
              )
            }
            repoFeedback = { tone: 'ok', message: `Removed ${repo.full_name}.` }
            return loadDashboard(true)
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            deletingRepoId = null
            repoFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not remove repository.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )
    actions.append(delBtn)

    item.append(main, actions)
    return item
  }

  function renderPickerRepoList(
    listEl: HTMLElement,
    countEl: HTMLElement | null,
    connectedRepoNames: ReadonlySet<string>,
  ): void {
    pickerListController?.abort()
    pickerListController = new AbortController()
    const listSignal = pickerListController.signal

    if (pickerLoading) {
      if (countEl) countEl.textContent = ''
      const loadingEl = el('div', 'Loading GitHub repositories…', 'vf-ud-picker-state')
      loadingEl.setAttribute('role', 'status')
      listEl.replaceChildren(loadingEl)
      return
    }

    if (!pickerLoaded) {
      if (countEl) countEl.textContent = ''
      if (pickerError) {
        listEl.replaceChildren()
      } else {
        listEl.replaceChildren(
          el(
            'div',
            'Enter a GitHub username or organization above and click Load repos to browse public repositories.',
            'vf-ud-picker-state',
          ),
        )
      }
      return
    }

    if (pickerRepos.length === 0) {
      if (countEl) countEl.textContent = ''
      const emptyMsg =
        !pickerLoadedOwner && !pickerGithubLinked
          ? 'Enter a GitHub username or organization above and click Load repos to browse public repositories.'
          : pickerLoadedOwner
            ? `No public repositories found for @${pickerLoadedOwner}.`
            : 'No GitHub repositories found.'
      listEl.replaceChildren(el('div', emptyMsg, 'vf-ud-picker-state'))
      return
    }

    const query = pickerFilterDraft.trim().toLowerCase()
    const filtered = query
      ? pickerRepos.filter((item) => {
          const haystack = `${item.full_name} ${item.description} ${item.language} ${item.default_branch}`.toLowerCase()
          return haystack.includes(query)
        })
      : pickerRepos

    if (countEl) {
      countEl.textContent =
        pickerRepos.length > 0
          ? query
            ? `${filtered.length} of ${pickerRepos.length}`
            : `${pickerRepos.length} repos`
          : ''
    }

    if (filtered.length === 0) {
      listEl.replaceChildren(
        el('div', `No repositories match "${pickerFilterDraft.trim()}".`, 'vf-ud-picker-state'),
      )
      return
    }

    const rows: HTMLElement[] = []
    for (const item of filtered) {
      const normalizedKey = item.full_name.trim().toLowerCase()
      const isConnected =
        item.already_connected ||
        connectedRepoNames.has(normalizedKey) ||
        justConnectedPickerRepos.has(normalizedKey)
      const isConnecting = connectingPickerRepos.has(normalizedKey)

      const row = el('article', undefined, 'vf-ud-picker-row')
      row.dataset.pickerRepo = item.full_name

      const main = el('div', undefined, 'vf-ud-picker-row-main')
      const headLine = el('div', undefined, 'vf-ud-picker-row-head')
      headLine.append(el('span', item.full_name, 'vf-ud-picker-repo-name'))
      if (item.private) {
        headLine.append(el('span', 'Private', 'vf-ud-picker-badge is-private'))
      }
      main.append(headLine)

      const truncatedDesc = truncatePickerDescription(item.description)
      if (truncatedDesc) {
        main.append(el('p', truncatedDesc, 'vf-ud-picker-desc'))
      }

      const meta = el('div', undefined, 'vf-ud-picker-meta')
      if (item.language) {
        meta.append(el('span', item.language, 'vf-ud-picker-badge is-lang'))
      }
      meta.append(
        el('span', `★ ${item.stargazers_count}`, 'vf-ud-picker-stat'),
        el('span', `branch: ${item.default_branch}`, 'vf-ud-picker-branch'),
      )
      main.append(meta)

      const actions = el('div', undefined, 'vf-ud-picker-row-actions')
      if (isConnected) {
        const badge = el('span', 'Connected', 'vf-ud-picker-connected')
        badge.dataset.pickerConnected = item.full_name
        actions.append(badge)
      } else {
        const connectBtn = el(
          'button',
          isConnecting ? 'Connecting…' : '+ Connect',
          'vf-ud-btn vf-ud-btn-primary vf-ud-picker-connect-btn',
        ) as HTMLButtonElement
        connectBtn.type = 'button'
        connectBtn.disabled = isConnecting
        connectBtn.dataset.pickerConnect = item.full_name
        connectBtn.dataset.focusKey = `picker-connect-${item.full_name}`
        connectBtn.setAttribute('aria-label', `Connect ${item.full_name}`)
        connectBtn.addEventListener(
          'click',
          () => {
            void handleConnectPickerRepo(item)
          },
          { signal: listSignal },
        )
        actions.append(connectBtn)
      }

      row.append(main, actions)
      rows.push(row)
    }

    listEl.replaceChildren(...rows)
  }

  function buildGitHubPickerSection(
    safeRepos: readonly UserRepository[],
    rSignal: AbortSignal,
  ): HTMLElement {
    const picker = el('div', undefined, 'vf-ud-picker')
    picker.id = 'vf-ud-github-picker'
    picker.dataset.githubPicker = 'true'
    picker.setAttribute('role', 'region')
    picker.setAttribute('aria-label', 'Import repositories from GitHub')
    picker.hidden = !pickerOpen
    if (!pickerOpen) {
      return picker
    }

    const head = el('div', undefined, 'vf-ud-picker-head')
    const headCopy = el('div', undefined, 'vf-ud-picker-head-copy')
    const subtitle =
      pickerLoadedOwner
        ? pickerGithubLinked
          ? `Showing GitHub repositories for @${pickerLoadedOwner}. Connect any repo in 1 click.`
          : `Showing public GitHub repositories for @${pickerLoadedOwner}. Connect any repo in 1 click.`
        : 'Enter any GitHub username or organization to browse and connect repositories in 1 click.'
    headCopy.append(
      el('h3', 'Import from GitHub', 'vf-ud-picker-title'),
      el('p', subtitle, 'vf-ud-picker-subtitle'),
    )
    head.append(headCopy)

    const safeInstallUrl = sanitizeGitHubAppInstallUrl(pickerAppInstallUrl)
    if (safeInstallUrl) {
      const appLink = el(
        'a',
        'Auto-review PRs with GitHub App ↗',
        'vf-ud-picker-app-link',
      ) as HTMLAnchorElement
      appLink.href = safeInstallUrl
      appLink.target = '_blank'
      appLink.rel = 'noopener noreferrer'
      appLink.setAttribute('href', safeInstallUrl)
      appLink.setAttribute('target', '_blank')
      appLink.setAttribute('rel', 'noopener noreferrer')
      appLink.dataset.githubAppLink = 'true'
      appLink.dataset.focusKey = 'github-picker-app-link'
      head.append(appLink)
    }

    const ownerForm = el('form', undefined, 'vf-ud-picker-owner-form') as HTMLFormElement
    ownerForm.noValidate = true
    ownerForm.dataset.githubPickerOwnerForm = 'true'
    const ownerInput = el(
      'input',
      undefined,
      'vf-ud-input vf-ud-picker-input',
    ) as HTMLInputElement
    ownerInput.id = 'vf-ud-picker-owner'
    ownerInput.type = 'text'
    ownerInput.name = 'owner'
    ownerInput.value = pickerOwnerDraft
    ownerInput.placeholder = 'GitHub username or org'
    ownerInput.setAttribute('aria-label', 'GitHub username or org')
    ownerInput.dataset.focusKey = 'github-picker-owner-input'
    ownerInput.dataset.githubPickerOwner = 'true'
    ownerInput.addEventListener(
      'input',
      () => {
        pickerOwnerDraft = ownerInput.value
        pickerOwnerTouched = true
      },
      { signal: rSignal },
    )

    const loadBtn = el(
      'button',
      pickerLoading ? 'Loading…' : 'Load repos',
      'vf-ud-btn vf-ud-btn-primary',
    ) as HTMLButtonElement
    loadBtn.type = 'submit'
    loadBtn.disabled = pickerLoading
    loadBtn.dataset.focusKey = 'github-picker-load-btn'
    loadBtn.dataset.githubPickerLoad = 'true'
    ownerForm.append(ownerInput, loadBtn)
    ownerForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        if (pickerLoading) return
        pickerOwnerDraft = ownerInput.value
        pickerOwnerTouched = true
        const trimmedOwner = ownerInput.value.trim()
        if (!trimmedOwner) {
          if (pickerGithubLinked) {
            void loadGitHubRepos()
            return
          }
          pickerError = 'Enter a GitHub username or organization to load repositories.'
          renderDashboard()
          return
        }
        if (!isValidGitHubOwner(trimmedOwner)) {
          pickerError =
            'Enter a valid GitHub username or organization (letters, numbers, and single hyphens, max 39 chars).'
          renderDashboard()
          return
        }
        void loadGitHubRepos(trimmedOwner)
      },
      { signal: rSignal },
    )

    picker.append(head, ownerForm)

    if (pickerError) {
      const errEl = el('div', pickerError, 'vf-ud-feedback is-error')
      errEl.setAttribute('role', 'alert')
      errEl.dataset.githubPickerError = 'true'
      picker.append(errEl)
    }

    const connectedRepoNames = new Set(
      safeRepos.map((repo) => repo.full_name.trim().toLowerCase()),
    )

    const listEl = el('div', undefined, 'vf-ud-picker-list')
    listEl.dataset.githubPickerList = 'true'

    let countEl: HTMLElement | null = null
    if (pickerRepos.length > 0 || pickerFilterDraft.length > 0) {
      const filterRow = el('div', undefined, 'vf-ud-picker-filter-row')
      const filterInput = el(
        'input',
        undefined,
        'vf-ud-input vf-ud-picker-input',
      ) as HTMLInputElement
      filterInput.id = 'vf-ud-picker-filter'
      filterInput.type = 'search'
      filterInput.name = 'repo_filter'
      filterInput.value = pickerFilterDraft
      filterInput.placeholder = 'Filter repositories...'
      filterInput.setAttribute('aria-label', 'Filter repositories')
      filterInput.dataset.focusKey = 'github-picker-filter-input'
      filterInput.dataset.githubPickerFilter = 'true'

      countEl = el('span', '', 'vf-ud-picker-count')
      countEl.dataset.githubPickerCount = 'true'

      filterInput.addEventListener(
        'input',
        () => {
          pickerFilterDraft = filterInput.value
          renderPickerRepoList(listEl, countEl, connectedRepoNames)
        },
        { signal: rSignal },
      )

      filterRow.append(filterInput, countEl)
      picker.append(filterRow)
    }

    renderPickerRepoList(listEl, countEl, connectedRepoNames)
    picker.append(listEl)
    return picker
  }

  async function loadGitHubRepos(ownerOverride?: string): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++pickerLoadEpoch
    pickerFetchController?.abort()
    const fetchController = new AbortController()
    pickerFetchController = fetchController

    pickerLoading = true
    pickerError = null
    renderDashboard()

    try {
      const response = await fetchGitHubRepos({
        ...(ownerOverride !== undefined ? { owner: ownerOverride } : {}),
        fetchImpl: options.fetchImpl,
        signal: fetchController.signal,
      })
      if (signal.aborted || requestEpoch !== pickerLoadEpoch) return
      pickerFetchController = null
      pickerLoading = false
      pickerLoaded = true
      pickerError = null
      pickerRepos = [...response.repositories]
      pickerGithubLinked = response.github_linked
      pickerLoadedOwner = response.owner
      pickerAppInstallUrl = response.github_app_install_url
      if (!pickerOwnerTouched && response.owner) {
        pickerOwnerDraft = response.owner
      }
      renderDashboard()
    } catch (error) {
      if (signal.aborted || requestEpoch !== pickerLoadEpoch) return
      if (isAbortError(error)) return
      pickerFetchController = null
      pickerLoading = false
      if (error instanceof AuthApiError && error.status === 401 && options.onUnauthorized) {
        options.onUnauthorized()
        return
      }
      pickerError =
        error instanceof AuthApiError
          ? error.message
          : 'Could not load GitHub repositories right now.'
      renderDashboard()
    }
  }

  async function handleConnectPickerRepo(item: GitHubRepoPickerItem): Promise<void> {
    if (signal.aborted) return
    const normalizedKey = item.full_name.trim().toLowerCase()
    if (connectingPickerRepos.has(normalizedKey)) return

    if (!isValidRepoFullName(item.full_name)) {
      pickerError = `Repository name "${item.full_name}" is invalid.`
      renderDashboard()
      return
    }
    const defaultBranch = item.default_branch.trim()
    if (!isValidGitBranchName(defaultBranch)) {
      pickerError = `Repository "${item.full_name}" has an invalid default branch name.`
      renderDashboard()
      return
    }

    connectingPickerRepos.add(normalizedKey)
    pickerError = null
    repoFeedback = null
    renderDashboard()

    try {
      await addUserRepository(
        { full_name: item.full_name, default_branch: defaultBranch, auto_review: true },
        { fetchImpl: options.fetchImpl, signal },
      )
      if (signal.aborted) return
      connectingPickerRepos.delete(normalizedKey)
      justConnectedPickerRepos.add(normalizedKey)
      pickerRepos = pickerRepos.map((repo) =>
        repo.full_name.trim().toLowerCase() === normalizedKey
          ? { ...repo, already_connected: true }
          : repo,
      )
      repoFeedback = { tone: 'ok', message: `Added ${item.full_name} to your workspace.` }
      renderDashboard()
      void loadDashboard(true)
    } catch (error) {
      if (signal.aborted) return
      connectingPickerRepos.delete(normalizedKey)
      if (error instanceof AuthApiError && error.status === 401 && options.onUnauthorized) {
        options.onUnauthorized()
        return
      }
      pickerError =
        error instanceof AuthApiError
          ? error.message
          : `Could not connect ${item.full_name}.`
      renderDashboard()
    }
  }

  async function loadDashboard(silent = false): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++loadEpoch
    if (!silent) renderLoading()
    try {
      const payload = await fetchMyDashboard({ fetchImpl: options.fetchImpl, signal })
      if (signal.aborted || requestEpoch !== loadEpoch) return
      data = payload
      if (!prefsDirty) {
        prefsDraft = null
      }
      renderDashboard()
    } catch (error) {
      if (signal.aborted || requestEpoch !== loadEpoch) return
      if (error instanceof AuthApiError && error.status === 401 && options.onUnauthorized) {
        options.onUnauthorized()
        return
      }
      renderLoadError(error)
    }
  }

  void loadDashboard()

  return () => {
    controller.abort()
    renderController?.abort()
    pickerListController?.abort()
    pickerFetchController?.abort()
  }
}
