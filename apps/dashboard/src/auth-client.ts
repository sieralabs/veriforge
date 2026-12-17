import { resetOnboardingState } from './onboarding'
import {
  clearAllSessionReviews,
  normalizeSessionReviewEntry,
  setActiveReviewStorageUser,
  type SessionReviewEntry,
} from './session-reviews'

export type AuthPlan = 'free' | 'pro' | 'team'
export type AuthProvider = 'password' | 'github'
export type SeverityThreshold = 'low' | 'medium' | 'high' | 'critical'

export type AuthUser = Readonly<{
  id: string
  email: string
  display_name: string
  workspace_slug: string
  plan: AuthPlan
  created_at: string
  github_login?: string
  avatar_url?: string
  auth_provider?: AuthProvider
}>

export type AuthProviders = Readonly<{
  github: boolean
}>

export type AuthSessionState = Readonly<{
  authenticated: boolean
  user: AuthUser | null
  has_password?: boolean
}>

export type DashboardSummary = Readonly<{
  total_reviews: number
  completed_reviews: number
  total_findings: number
  high_critical_findings: number
  repositories_count: number
}>

export type UserReviewRecord = SessionReviewEntry

export type UserRepository = Readonly<{
  id: string
  full_name: string
  default_branch: string
  auto_review: boolean
  added_at: string
}>

export type UserPreferences = Readonly<{
  severity_threshold: SeverityThreshold
  auto_review_prs: boolean
  email_digest: boolean
}>

export type UserDashboardPayload = Readonly<{
  user: AuthUser
  summary: DashboardSummary
  reviews: readonly UserReviewRecord[]
  repositories: readonly UserRepository[]
  preferences: UserPreferences
}>

export type SignupPayload = Readonly<{
  email: string
  password: string
  display_name?: string
  plan?: AuthPlan
}>

export type LoginPayload = Readonly<{
  email: string
  password: string
}>

export type AddRepositoryPayload = Readonly<{
  full_name: string
  default_branch?: string
  auto_review?: boolean
}>

export type UpdatePreferencesPayload = Readonly<{
  display_name?: string
  plan?: AuthPlan
  preferences?: Partial<UserPreferences>
}>

export type ChangePasswordPayload = Readonly<{
  current_password?: string
  new_password: string
}>

export type ChangePasswordResult = Readonly<{
  ok: boolean
  revoked_sessions: number
}>

export type PasswordResetRequestResult = Readonly<{
  ok: boolean
  message: string
}>

export type ConfirmPasswordResetPayload = Readonly<{
  token: string
  new_password: string
}>

export type ConfirmPasswordResetResult = Readonly<{
  ok: boolean
}>

export type AccountExportResult = Readonly<{
  filename: string
  contentType: string
  text: string
  bytes: number
  data: Record<string, unknown>
}>

export type DeleteAccountResult = Readonly<{
  deleted: boolean
}>

export type AuthRequestOptions = Readonly<{
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export class AuthApiError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'AuthApiError'
    this.status = status
    this.code = code
  }
}

const VALID_PLANS: ReadonlySet<string> = new Set<AuthPlan>(['free', 'pro', 'team'])
const VALID_THRESHOLDS: ReadonlySet<string> = new Set<SeverityThreshold>([
  'low',
  'medium',
  'high',
  'critical',
])

export function normalizePlan(raw: unknown): AuthPlan {
  const normalized = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  return VALID_PLANS.has(normalized) ? (normalized as AuthPlan) : 'free'
}

export function normalizeSeverityThreshold(raw: unknown): SeverityThreshold {
  const normalized = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  return VALID_THRESHOLDS.has(normalized) ? (normalized as SeverityThreshold) : 'medium'
}

export function planDisplayLabel(plan: AuthPlan): string {
  if (plan === 'pro') return 'Pro'
  if (plan === 'team') return 'Team'
  return 'Free'
}

export function userInitials(user: Pick<AuthUser, 'display_name' | 'email'>): string {
  const displayName = typeof user.display_name === 'string' ? user.display_name.trim() : ''
  const emailLocal =
    typeof user.email === 'string' ? (user.email.split('@')[0]?.trim() ?? '') : ''
  const source = displayName || emailLocal || 'VF'
  const parts = source.split(/[\s._-]+/).filter(Boolean)
  if (parts.length >= 2) {
    const first = Array.from(parts[0]!)[0] ?? ''
    const second = Array.from(parts[1]!)[0] ?? ''
    const combined = `${first}${second}`.toUpperCase()
    if (combined) return combined
  }
  return Array.from(source).slice(0, 2).join('').toUpperCase() || 'VF'
}

export function sanitizeNextPath(
  raw: string | null | undefined,
  fallback = '/dashboard',
): string {
  if (typeof raw !== 'string') return fallback
  const trimmed = raw.trim()
  if (!trimmed) return fallback
  // Reject control chars, backslashes, protocol-relative URLs, or non-root paths.
  if (/[\u0000-\u001F\u007F\\]/.test(trimmed)) return fallback
  if (!trimmed.startsWith('/') || trimmed.startsWith('//')) return fallback

  try {
    const parsed = new URL(trimmed, 'https://veriforge.local')
    if (parsed.origin !== 'https://veriforge.local') return fallback
    if (!parsed.pathname.startsWith('/') || parsed.pathname.startsWith('//')) return fallback
    const cleanPath = parsed.pathname.replace(/\/+$/, '') || '/'
    if (
      cleanPath === '/login' ||
      cleanPath === '/signup' ||
      cleanPath === '/forgot-password' ||
      cleanPath === '/reset-password'
    ) {
      return fallback
    }
    return `${parsed.pathname}${parsed.search}${parsed.hash}`
  } catch {
    return fallback
  }
}

export function buildAuthHref(
  mode: 'login' | 'signup',
  opts: Readonly<{ next?: string; plan?: AuthPlan }> = {},
): string {
  const params = new URLSearchParams()
  if (mode === 'signup' && opts.plan && VALID_PLANS.has(opts.plan)) {
    params.set('plan', opts.plan)
  }
  if (opts.next) {
    const safeNext = sanitizeNextPath(opts.next, '')
    if (safeNext) params.set('next', safeNext)
  }
  const query = params.toString()
  return query ? `/${mode}?${query}` : `/${mode}`
}

export function buildGitHubAuthStartUrl(
  options: Readonly<{ plan?: AuthPlan; next?: string }> = {},
): string {
  const plan = normalizePlan(options.plan)
  const next = sanitizeNextPath(options.next, '/dashboard')
  const params = new URLSearchParams()
  params.set('plan', plan)
  params.set('next', next)
  return `/v1/auth/github/start?${params.toString()}`
}

export function describeOAuthError(code: string | null | undefined): string | null {
  if (typeof code !== 'string') return null
  const normalized = code.trim().toLowerCase()
  if (!normalized) return null
  switch (normalized) {
    case 'github_not_configured':
      return 'GitHub sign-in is not configured on this deployment yet. Use email & password below.'
    case 'github_cancelled':
      return 'GitHub sign-in was cancelled. You can try again or continue with email.'
    case 'github_state_invalid':
      return 'Your GitHub sign-in session expired. Please click Continue with GitHub again.'
    case 'github_email_unverified':
      return 'Your GitHub account needs a verified email address to sign in.'
    case 'github_auth_failed':
    default:
      return 'GitHub sign-in could not be completed. Please try again.'
  }
}

export function sanitizeAvatarUrl(raw: unknown): string | undefined {
  if (typeof raw !== 'string') return undefined
  const trimmed = raw.trim()
  if (!trimmed || trimmed.length > 2048) return undefined
  if (/[\u0000-\u001F\u007F\s]/.test(trimmed)) return undefined
  if (!trimmed.toLowerCase().startsWith('https://')) return undefined
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'https:' || !parsed.hostname) return undefined
    if (parsed.username || parsed.password) return undefined
    return parsed.toString()
  } catch {
    return undefined
  }
}

const GITHUB_LOGIN_PATTERN = /^[A-Za-z0-9](?:[A-Za-z0-9]|-(?=[A-Za-z0-9])){0,38}$/
const MAX_PLAIN_ERROR_LENGTH = 240

export function sanitizeGitHubLogin(raw: unknown): string | undefined {
  if (typeof raw !== 'string') return undefined
  const cleaned = raw.trim().replace(/^@+/, '')
  if (!cleaned || !GITHUB_LOGIN_PATTERN.test(cleaned)) return undefined
  return cleaned
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function nonNegInt(value: unknown, fallback = 0): number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 ? value : fallback
}

export function parseAuthUser(raw: unknown, status = 502): AuthUser {
  if (!isRecord(raw)) {
    throw new AuthApiError('Invalid user profile returned by server.', status, 'invalid_response')
  }
  const id = typeof raw.id === 'string' ? raw.id.trim() : ''
  const email = typeof raw.email === 'string' ? raw.email.trim() : ''
  if (!id || !email) {
    throw new AuthApiError('User profile is missing required identity fields.', status, 'invalid_response')
  }
  const githubLogin = sanitizeGitHubLogin(raw.github_login)
  const avatarUrl = sanitizeAvatarUrl(raw.avatar_url)
  const authProvider: AuthProvider | undefined =
    raw.auth_provider === 'github' || raw.auth_provider === 'password'
      ? raw.auth_provider
      : undefined

  return {
    id,
    email,
    display_name: typeof raw.display_name === 'string' ? raw.display_name : '',
    workspace_slug: typeof raw.workspace_slug === 'string' ? raw.workspace_slug.trim() : '',
    plan: normalizePlan(raw.plan),
    created_at: typeof raw.created_at === 'string' ? raw.created_at : '',
    ...(githubLogin ? { github_login: githubLogin } : {}),
    ...(avatarUrl ? { avatar_url: avatarUrl } : {}),
    ...(authProvider ? { auth_provider: authProvider } : {}),
  }
}

export function parseDashboardSummary(raw: unknown, status = 502): DashboardSummary {
  if (!isRecord(raw)) {
    throw new AuthApiError('Invalid dashboard summary returned by server.', status, 'invalid_response')
  }
  return {
    total_reviews: nonNegInt(raw.total_reviews),
    completed_reviews: nonNegInt(raw.completed_reviews),
    total_findings: nonNegInt(raw.total_findings),
    high_critical_findings: nonNegInt(raw.high_critical_findings),
    repositories_count: nonNegInt(raw.repositories_count),
  }
}

export function parseUserRepository(raw: unknown, status = 502): UserRepository {
  if (!isRecord(raw)) {
    throw new AuthApiError('Invalid repository object returned by server.', status, 'invalid_response')
  }
  const id = typeof raw.id === 'string' ? raw.id.trim() : ''
  const fullName = typeof raw.full_name === 'string' ? raw.full_name.trim() : ''
  if (!id || !fullName) {
    throw new AuthApiError('Repository record is missing required fields.', status, 'invalid_response')
  }
  const defaultBranch =
    typeof raw.default_branch === 'string' && raw.default_branch.trim()
      ? raw.default_branch.trim()
      : 'main'
  return {
    id,
    full_name: fullName,
    default_branch: defaultBranch,
    auto_review: typeof raw.auto_review === 'boolean' ? raw.auto_review : true,
    added_at: typeof raw.added_at === 'string' ? raw.added_at : '',
  }
}

export function parseUserPreferences(raw: unknown, status = 502): UserPreferences {
  if (!isRecord(raw)) {
    throw new AuthApiError('Invalid workspace preferences returned by server.', status, 'invalid_response')
  }
  return {
    severity_threshold: normalizeSeverityThreshold(raw.severity_threshold),
    auto_review_prs: typeof raw.auto_review_prs === 'boolean' ? raw.auto_review_prs : true,
    email_digest: typeof raw.email_digest === 'boolean' ? raw.email_digest : false,
  }
}

export function parseUserDashboardPayload(raw: unknown, status = 502): UserDashboardPayload {
  if (!isRecord(raw)) {
    throw new AuthApiError('Invalid dashboard payload returned by server.', status, 'invalid_response')
  }
  const user = parseAuthUser(raw.user, status)
  const summary = parseDashboardSummary(raw.summary, status)
  if (!Array.isArray(raw.reviews) || !Array.isArray(raw.repositories)) {
    throw new AuthApiError(
      'Dashboard payload is missing valid reviews or repositories collections.',
      status,
      'invalid_response',
    )
  }
  const reviews: UserReviewRecord[] = []
  for (const item of raw.reviews) {
    const normalized = normalizeSessionReviewEntry(item)
    if (normalized) reviews.push(normalized)
  }
  const repositories: UserRepository[] = []
  for (const item of raw.repositories) {
    repositories.push(parseUserRepository(item, status))
  }
  const preferences = parseUserPreferences(raw.preferences, status)
  return { user, summary, reviews, repositories, preferences }
}

type AuthListener = (user: AuthUser | null) => void

let cachedAuthUser: AuthUser | null = null
let cachedHasPassword: boolean | undefined = undefined
let authBootstrapped = false
const authListeners = new Set<AuthListener>()

export function getCachedAuthUser(): AuthUser | null {
  return cachedAuthUser
}

export function getCachedHasPassword(): boolean | undefined {
  return cachedHasPassword
}

export function setCachedHasPassword(hasPassword: boolean | undefined): void {
  const nextHasPassword = cachedAuthUser ? hasPassword : undefined
  if (cachedHasPassword === nextHasPassword) return
  cachedHasPassword = nextHasPassword
  for (const listener of authListeners) {
    try {
      listener(cachedAuthUser)
    } catch {
      // Ignore subscriber errors so auth state stays consistent.
    }
  }
}

export function isAuthBootstrapped(): boolean {
  return authBootstrapped
}

export function isAuthHydrated(): boolean {
  return authBootstrapped
}

export function isAuthLoading(): boolean {
  return !authBootstrapped
}

export function setCachedAuthUser(
  user: AuthUser | null,
  bootstrapped = true,
  hasPassword?: boolean,
): void {
  const prev = cachedAuthUser
  const prevHasPassword = cachedHasPassword
  const prevBootstrapped = authBootstrapped
  const nextHasPassword =
    user === null
      ? undefined
      : typeof hasPassword === 'boolean'
        ? hasPassword
        : prev?.id !== user.id
          ? undefined
          : cachedHasPassword

  const changed =
    prevBootstrapped !== bootstrapped ||
    prevHasPassword !== nextHasPassword ||
    (prev?.id ?? null) !== (user?.id ?? null) ||
    (prev?.email ?? null) !== (user?.email ?? null) ||
    (prev?.display_name ?? null) !== (user?.display_name ?? null) ||
    (prev?.workspace_slug ?? null) !== (user?.workspace_slug ?? null) ||
    (prev?.plan ?? null) !== (user?.plan ?? null) ||
    (prev?.github_login ?? null) !== (user?.github_login ?? null) ||
    (prev?.avatar_url ?? null) !== (user?.avatar_url ?? null) ||
    (prev?.auth_provider ?? null) !== (user?.auth_provider ?? null)

  cachedAuthUser = user
  cachedHasPassword = nextHasPassword
  authBootstrapped = bootstrapped
  setActiveReviewStorageUser(user?.id)

  if (changed) {
    for (const listener of authListeners) {
      try {
        listener(cachedAuthUser)
      } catch {
        // Ignore subscriber errors so auth state stays consistent.
      }
    }
  }
}

export function subscribeAuthState(listener: AuthListener): () => void {
  authListeners.add(listener)
  return () => {
    authListeners.delete(listener)
  }
}

export function clearBrowserWorkspaceState(): void {
  clearAllSessionReviews()
  resetOnboardingState()
}

export function resetAuthClientState(): void {
  cachedAuthUser = null
  cachedHasPassword = undefined
  authBootstrapped = false
  setActiveReviewStorageUser(undefined)
  authListeners.clear()
}

function isAbortError(error: unknown, signal?: AbortSignal): boolean {
  return Boolean(
    signal?.aborted ||
      (error instanceof DOMException && error.name === 'AbortError') ||
      (typeof error === 'object' &&
        error !== null &&
        (error as { name?: unknown }).name === 'AbortError'),
  )
}

const DEFAULT_EXPORT_FILENAME = 'veriforge-account-export.json'
const SAFE_EXPORT_FILENAME_PATTERN = /^[A-Za-z0-9._-]{1,120}\.json$/

function sanitizeExportFilename(contentDisposition: string | null | undefined): string {
  if (typeof contentDisposition !== 'string' || !contentDisposition.trim()) {
    return DEFAULT_EXPORT_FILENAME
  }
  const quoted = /filename="([^"]+)"/i.exec(contentDisposition)
  const bare = !quoted ? /filename=([^;\s]+)/i.exec(contentDisposition) : null
  const candidate = (quoted?.[1] ?? bare?.[1] ?? '').trim()
  if (
    !candidate ||
    candidate.includes('..') ||
    candidate.includes('/') ||
    candidate.includes('\\') ||
    !SAFE_EXPORT_FILENAME_PATTERN.test(candidate)
  ) {
    return DEFAULT_EXPORT_FILENAME
  }
  return candidate
}

function resolveFetch(fetchImpl?: typeof fetch): typeof fetch {
  const fn = fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  if (!fn) {
    throw new AuthApiError('Network client is unavailable in this environment.', 0, 'no_fetch')
  }
  return fn
}

function sanitizePlainErrorText(text: string): string {
  const cleaned = text
    .replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F]/g, '')
    .replace(/\s+/g, ' ')
    .trim()
  if (!cleaned) return ''
  if (
    /^(?:<!doctype\b|<\?xml\b)/i.test(cleaned) ||
    /<\/?(?:html|head|body|title|h[1-6]|p|div|section|main|script|style)\b[^>]*>/i.test(cleaned)
  ) {
    return ''
  }
  const chars = Array.from(cleaned)
  if (chars.length > MAX_PLAIN_ERROR_LENGTH) {
    return `${chars.slice(0, MAX_PLAIN_ERROR_LENGTH - 1).join('').trimEnd()}…`
  }
  return cleaned
}

async function parseErrorBody(response: Response): Promise<{ message: string; code?: string }> {
  let rawMessage = ''
  let code: string | undefined
  try {
    const text = await response.text()
    if (text) {
      try {
        const parsed = JSON.parse(text) as Record<string, unknown>
        if (typeof parsed.error === 'string' && parsed.error.trim()) {
          rawMessage = parsed.error.trim()
        } else if (typeof parsed.message === 'string' && parsed.message.trim()) {
          rawMessage = parsed.message.trim()
        }
        if (typeof parsed.code === 'string' && parsed.code.trim()) {
          code = parsed.code.trim()
        }
      } catch {
        const contentType = response.headers?.get?.('content-type')?.toLowerCase() ?? ''
        rawMessage = contentType.includes('text/html') ? '' : sanitizePlainErrorText(text)
      }
    }
  } catch {
    // Ignore body read failures.
  }

  if (rawMessage) return { message: rawMessage, code }
  if (response.status === 401) {
    return { message: 'Invalid email or password, or your session has expired.', code: code ?? 'unauthorized' }
  }
  if (response.status === 409) {
    return { message: 'An account with this email already exists.', code: code ?? 'conflict' }
  }
  if (response.status === 429) {
    return { message: 'Too many requests. Please wait a moment and try again.', code: code ?? 'rate_limited' }
  }
  return {
    message: `Request failed with status ${response.status}.`,
    code,
  }
}

async function requestJson(
  url: string,
  init: Readonly<{ method: string; body?: unknown }>,
  options: AuthRequestOptions = {},
): Promise<{ status: number; data: unknown }> {
  const fetchFn = resolveFetch(options.fetchImpl)
  const headers: Record<string, string> = {
    Accept: 'application/json',
  }
  let bodyStr: string | undefined
  if (init.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    bodyStr = JSON.stringify(init.body)
  }

  let response: Response
  try {
    response = await fetchFn(url, {
      method: init.method,
      credentials: 'same-origin',
      headers,
      ...(bodyStr !== undefined ? { body: bodyStr } : {}),
      ...(options.signal ? { signal: options.signal } : {}),
    })
  } catch (error) {
    if (isAbortError(error, options.signal)) {
      throw error
    }
    throw new AuthApiError('Could not reach Veriforge authentication service.', 0, 'network_error')
  }

  if (!response.ok) {
    const parsed = await parseErrorBody(response)
    throw new AuthApiError(parsed.message, response.status, parsed.code)
  }

  try {
    const data: unknown = await response.json()
    return { status: response.status, data }
  } catch {
    throw new AuthApiError('Received an invalid JSON response from Veriforge.', response.status, 'invalid_json')
  }
}

export async function fetchAuthProviders(
  fetchImpl?: typeof fetch,
  signal?: AbortSignal,
): Promise<AuthProviders> {
  const fn = fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  if (!fn) {
    return { github: false }
  }
  try {
    const response = await fn('/v1/auth/providers', {
      method: 'GET',
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
      ...(signal ? { signal } : {}),
    })
    if (!response.ok) {
      return { github: false }
    }
    const data: unknown = await response.json()
    if (!isRecord(data)) {
      return { github: false }
    }
    return { github: data.github === true }
  } catch (error) {
    const isAbortError =
      signal?.aborted ||
      (typeof error === 'object' && error !== null && (error as { name?: unknown }).name === 'AbortError')
    if (isAbortError) {
      throw error
    }
    return { github: false }
  }
}

export async function fetchAuthMe(options: AuthRequestOptions = {}): Promise<AuthSessionState> {
  try {
    const { status, data } = await requestJson('/v1/auth/me', { method: 'GET' }, options)
    if (!isRecord(data) || typeof data.authenticated !== 'boolean') {
      throw new AuthApiError('Invalid authentication session payload.', status, 'invalid_response')
    }
    const user = data.authenticated && data.user !== null && data.user !== undefined
      ? parseAuthUser(data.user, status)
      : null
    const hasPassword =
      user && typeof data.has_password === 'boolean' ? data.has_password : undefined
    setCachedAuthUser(user, true, hasPassword)
    return {
      authenticated: Boolean(user),
      user,
      ...(typeof hasPassword === 'boolean' ? { has_password: hasPassword } : {}),
    }
  } catch (error) {
    if (error instanceof AuthApiError && error.status === 401) {
      setCachedAuthUser(null, true)
      return { authenticated: false, user: null }
    }
    throw error
  }
}

export async function signupAccount(
  payload: SignupPayload,
  options: AuthRequestOptions = {},
): Promise<AuthUser> {
  const { status, data } = await requestJson(
    '/v1/auth/signup',
    { method: 'POST', body: payload },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid signup response.', status, 'invalid_response')
  }
  const user = parseAuthUser(data.user, status)
  setCachedAuthUser(user, true, true)
  return user
}

export async function loginAccount(
  payload: LoginPayload,
  options: AuthRequestOptions = {},
): Promise<AuthUser> {
  const { status, data } = await requestJson(
    '/v1/auth/login',
    { method: 'POST', body: payload },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid login response.', status, 'invalid_response')
  }
  const user = parseAuthUser(data.user, status)
  setCachedAuthUser(user, true, true)
  return user
}

export async function logoutAccount(
  options: AuthRequestOptions = {},
): Promise<Readonly<{ ok: boolean }>> {
  try {
    const { status, data } = await requestJson('/v1/auth/logout', { method: 'POST' }, options)
    if (!isRecord(data)) {
      throw new AuthApiError('Invalid logout response.', status, 'invalid_response')
    }
    clearBrowserWorkspaceState()
    setCachedAuthUser(null, true)
    return { ok: data.ok !== false }
  } catch (error) {
    if (error instanceof AuthApiError && error.status === 401) {
      clearBrowserWorkspaceState()
      setCachedAuthUser(null, true)
      return { ok: true }
    }
    throw error
  }
}

export async function fetchMyDashboard(
  options: AuthRequestOptions = {},
): Promise<UserDashboardPayload> {
  const { status, data } = await requestJson('/v1/me/dashboard', { method: 'GET' }, options)
  const payload = parseUserDashboardPayload(data, status)
  setCachedAuthUser(payload.user, true)
  return payload
}

export async function syncUserReview(
  review: UserReviewRecord,
  options: AuthRequestOptions = {},
): Promise<UserReviewRecord> {
  const { status, data } = await requestJson(
    '/v1/me/reviews',
    { method: 'POST', body: review },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid review sync response.', status, 'invalid_response')
  }
  const normalized = normalizeSessionReviewEntry(data.review)
  if (!normalized) {
    throw new AuthApiError('Server returned an invalid review record.', status, 'invalid_response')
  }
  return normalized
}

export async function deleteUserReview(
  jobId: string,
  options: AuthRequestOptions = {},
): Promise<Readonly<{ deleted: boolean }>> {
  const { status, data } = await requestJson(
    `/v1/me/reviews/${encodeURIComponent(jobId)}`,
    { method: 'DELETE' },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid delete review response.', status, 'invalid_response')
  }
  return { deleted: data.deleted !== false }
}

export async function addUserRepository(
  payload: AddRepositoryPayload,
  options: AuthRequestOptions = {},
): Promise<UserRepository> {
  const { status, data } = await requestJson(
    '/v1/me/repositories',
    { method: 'POST', body: payload },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid add repository response.', status, 'invalid_response')
  }
  return parseUserRepository(data.repository, status)
}

export async function deleteUserRepository(
  repoId: string,
  options: AuthRequestOptions = {},
): Promise<Readonly<{ deleted: boolean }>> {
  const { status, data } = await requestJson(
    `/v1/me/repositories/${encodeURIComponent(repoId)}`,
    { method: 'DELETE' },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid delete repository response.', status, 'invalid_response')
  }
  return { deleted: data.deleted !== false }
}

export async function updateUserPreferences(
  payload: UpdatePreferencesPayload,
  options: AuthRequestOptions = {},
): Promise<Readonly<{ user: AuthUser; preferences: UserPreferences }>> {
  const { status, data } = await requestJson(
    '/v1/me/preferences',
    { method: 'PATCH', body: payload },
    options,
  )
  if (!isRecord(data)) {
    throw new AuthApiError('Invalid preferences update response.', status, 'invalid_response')
  }
  const user = parseAuthUser(data.user, status)
  const preferences = parseUserPreferences(data.preferences, status)
  setCachedAuthUser(user, true)
  return { user, preferences }
}

const DEFAULT_PASSWORD_RESET_MESSAGE =
  'If an account matches that email, a reset link has been sent.'

export async function changeAccountPassword(
  payload: ChangePasswordPayload,
  options: AuthRequestOptions = {},
): Promise<ChangePasswordResult> {
  const body: { current_password?: string; new_password: string } = {
    new_password: payload.new_password,
  }
  if (typeof payload.current_password === 'string' && payload.current_password.length > 0) {
    body.current_password = payload.current_password
  }
  const { status, data } = await requestJson(
    '/v1/me/account/password',
    { method: 'POST', body },
    options,
  )
  if (!isRecord(data) || data.ok !== true) {
    throw new AuthApiError('Invalid password update response.', status, 'invalid_response')
  }
  if (cachedAuthUser) {
    setCachedAuthUser(cachedAuthUser, authBootstrapped, true)
  }
  return {
    ok: true,
    revoked_sessions: nonNegInt(data.revoked_sessions),
  }
}

export async function requestPasswordReset(
  email: string,
  options: AuthRequestOptions = {},
): Promise<PasswordResetRequestResult> {
  const { status, data } = await requestJson(
    '/v1/auth/password-reset/request',
    { method: 'POST', body: { email: email.trim().toLowerCase() } },
    options,
  )
  if (!isRecord(data) || data.ok !== true) {
    throw new AuthApiError(
      'Invalid password reset request response.',
      status,
      'invalid_response',
    )
  }
  const message =
    typeof data.message === 'string' && data.message.trim()
      ? data.message.trim()
      : DEFAULT_PASSWORD_RESET_MESSAGE
  return { ok: true, message }
}

export async function confirmPasswordReset(
  payload: ConfirmPasswordResetPayload,
  options: AuthRequestOptions = {},
): Promise<ConfirmPasswordResetResult> {
  const { status, data } = await requestJson(
    '/v1/auth/password-reset/confirm',
    {
      method: 'POST',
      body: {
        token: payload.token.trim(),
        new_password: payload.new_password,
      },
    },
    options,
  )
  if (!isRecord(data) || data.ok !== true) {
    throw new AuthApiError(
      'Invalid password reset confirmation response.',
      status,
      'invalid_response',
    )
  }
  clearBrowserWorkspaceState()
  setCachedAuthUser(null, true)
  return { ok: true }
}

export async function exportAccountData(
  options: AuthRequestOptions = {},
): Promise<AccountExportResult> {
  const fetchFn = resolveFetch(options.fetchImpl)
  let response: Response
  try {
    response = await fetchFn('/v1/me/account/export', {
      method: 'GET',
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
      ...(options.signal ? { signal: options.signal } : {}),
    })
  } catch (error) {
    if (isAbortError(error, options.signal)) {
      throw error
    }
    throw new AuthApiError(
      'Could not reach Veriforge account export service.',
      0,
      'network_error',
    )
  }

  if (!response.ok) {
    const parsed = await parseErrorBody(response)
    throw new AuthApiError(parsed.message, response.status, parsed.code)
  }

  let text: string
  try {
    text = await response.text()
  } catch (error) {
    if (isAbortError(error, options.signal)) {
      throw error
    }
    throw new AuthApiError(
      'Failed to read account export payload.',
      response.status,
      'invalid_response',
    )
  }

  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    throw new AuthApiError(
      'Received an invalid JSON account export from Veriforge.',
      response.status,
      'invalid_json',
    )
  }
  if (!isRecord(parsed)) {
    throw new AuthApiError(
      'Received a malformed account export snapshot from Veriforge.',
      response.status,
      'invalid_response',
    )
  }

  const filename = sanitizeExportFilename(response.headers?.get?.('content-disposition'))
  const contentType =
    response.headers?.get?.('content-type') ?? 'application/json; charset=utf-8'
  const bytes = new TextEncoder().encode(text).byteLength
  return {
    filename,
    contentType,
    text,
    bytes,
    data: parsed,
  }
}

export async function deleteAccount(
  confirmEmail: string,
  options: AuthRequestOptions = {},
): Promise<DeleteAccountResult> {
  const { status, data } = await requestJson(
    '/v1/me/account',
    { method: 'DELETE', body: { confirm_email: confirmEmail.trim().toLowerCase() } },
    options,
  )
  if (!isRecord(data) || data.deleted !== true) {
    throw new AuthApiError('Invalid account deletion response.', status, 'invalid_response')
  }
  clearBrowserWorkspaceState()
  setCachedAuthUser(null, true)
  return { deleted: true }
}

const ACCOUNT_EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/
const MIN_PASSWORD_RUNES = 8
const MAX_PASSWORD_RUNES = 128
const MAX_PASSWORD_BYTES = 512

export type EmailValidationResult =
  | Readonly<{ ok: true; email: string }>
  | Readonly<{ ok: false; error: string }>

export function validateEmailAddress(raw: string): EmailValidationResult {
  const email = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (!email || !ACCOUNT_EMAIL_PATTERN.test(email)) {
    return { ok: false, error: 'Enter a valid email address.' }
  }
  return { ok: true, email }
}

export type PasswordPairValidationResult =
  | Readonly<{ ok: true; password: string }>
  | Readonly<{ ok: false; error: string }>

export function validateNewPasswordPair(
  newPassword: string,
  confirmPassword: string,
): PasswordPairValidationResult {
  if (typeof newPassword !== 'string' || !newPassword) {
    return { ok: false, error: 'Enter a new password.' }
  }
  if (typeof confirmPassword !== 'string') {
    return { ok: false, error: 'New password and confirmation do not match.' }
  }
  const runeCount = Array.from(newPassword).length
  const byteCount = new TextEncoder().encode(newPassword).byteLength
  if (runeCount < MIN_PASSWORD_RUNES) {
    return { ok: false, error: 'Password must be at least 8 characters long.' }
  }
  if (runeCount > MAX_PASSWORD_RUNES || byteCount > MAX_PASSWORD_BYTES) {
    return { ok: false, error: 'Password must be 128 characters or fewer.' }
  }
  if (newPassword !== confirmPassword) {
    return { ok: false, error: 'New password and confirmation do not match.' }
  }
  return { ok: true, password: newPassword }
}
