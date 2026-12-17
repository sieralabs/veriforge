import { setActiveReviewStorageUser, type SessionReviewEntry } from './session-reviews'

export type AuthPlan = 'free' | 'pro' | 'team'
export type SeverityThreshold = 'low' | 'medium' | 'high' | 'critical'

export type AuthUser = Readonly<{
  id: string
  email: string
  display_name: string
  workspace_slug: string
  plan: AuthPlan
  created_at: string
}>

export type AuthSessionState = Readonly<{
  authenticated: boolean
  user: AuthUser | null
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

export function normalizePlan(raw: string | null | undefined): AuthPlan {
  const normalized = raw?.trim().toLowerCase() ?? ''
  return VALID_PLANS.has(normalized) ? (normalized as AuthPlan) : 'free'
}

export function normalizeSeverityThreshold(raw: string | null | undefined): SeverityThreshold {
  const normalized = raw?.trim().toLowerCase() ?? ''
  return VALID_THRESHOLDS.has(normalized) ? (normalized as SeverityThreshold) : 'medium'
}

export function planDisplayLabel(plan: AuthPlan): string {
  if (plan === 'pro') return 'Pro'
  if (plan === 'team') return 'Team'
  return 'Free'
}

export function userInitials(user: Pick<AuthUser, 'display_name' | 'email'>): string {
  const source = user.display_name.trim() || user.email.split('@')[0]?.trim() || 'VF'
  const parts = source.split(/[\s._-]+/).filter(Boolean)
  if (parts.length >= 2) {
    return `${parts[0]![0] ?? ''}${parts[1]![0] ?? ''}`.toUpperCase()
  }
  return source.slice(0, 2).toUpperCase()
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
    if (cleanPath === '/login' || cleanPath === '/signup') return fallback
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

type AuthListener = (user: AuthUser | null) => void

let cachedAuthUser: AuthUser | null = null
let authBootstrapped = false
const authListeners = new Set<AuthListener>()

export function getCachedAuthUser(): AuthUser | null {
  return cachedAuthUser
}

export function isAuthBootstrapped(): boolean {
  return authBootstrapped
}

export function setCachedAuthUser(user: AuthUser | null, bootstrapped = true): void {
  const prevId = cachedAuthUser?.id ?? null
  const prevName = cachedAuthUser?.display_name ?? null
  const prevPlan = cachedAuthUser?.plan ?? null
  cachedAuthUser = user
  authBootstrapped = bootstrapped
  setActiveReviewStorageUser(user?.id)

  if (
    prevId !== (user?.id ?? null) ||
    prevName !== (user?.display_name ?? null) ||
    prevPlan !== (user?.plan ?? null)
  ) {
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

export function resetAuthClientState(): void {
  cachedAuthUser = null
  authBootstrapped = false
  setActiveReviewStorageUser(undefined)
  authListeners.clear()
}

function resolveFetch(fetchImpl?: typeof fetch): typeof fetch {
  const fn = fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  if (!fn) {
    throw new AuthApiError('Network client is unavailable in this environment.', 0, 'no_fetch')
  }
  return fn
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
        rawMessage = text.trim()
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

async function requestJson<T>(
  url: string,
  init: Readonly<{ method: string; body?: unknown }>,
  options: AuthRequestOptions = {},
): Promise<T> {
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
    if (error instanceof DOMException && error.name === 'AbortError') {
      throw error
    }
    throw new AuthApiError('Could not reach Veriforge authentication service.', 0, 'network_error')
  }

  if (!response.ok) {
    const parsed = await parseErrorBody(response)
    throw new AuthApiError(parsed.message, response.status, parsed.code)
  }

  try {
    return (await response.json()) as T
  } catch {
    throw new AuthApiError('Received an invalid JSON response from Veriforge.', response.status, 'invalid_json')
  }
}

export async function fetchAuthMe(options: AuthRequestOptions = {}): Promise<AuthSessionState> {
  try {
    const data = await requestJson<{ authenticated?: boolean; user?: AuthUser | null }>(
      '/v1/auth/me',
      { method: 'GET' },
      options,
    )
    const user = data.authenticated && data.user ? data.user : null
    setCachedAuthUser(user, true)
    return { authenticated: Boolean(user), user }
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
  const data = await requestJson<{ user: AuthUser }>(
    '/v1/auth/signup',
    { method: 'POST', body: payload },
    options,
  )
  setCachedAuthUser(data.user, true)
  return data.user
}

export async function loginAccount(
  payload: LoginPayload,
  options: AuthRequestOptions = {},
): Promise<AuthUser> {
  const data = await requestJson<{ user: AuthUser }>(
    '/v1/auth/login',
    { method: 'POST', body: payload },
    options,
  )
  setCachedAuthUser(data.user, true)
  return data.user
}

export async function logoutAccount(
  options: AuthRequestOptions = {},
): Promise<Readonly<{ ok: boolean }>> {
  try {
    const data = await requestJson<{ ok?: boolean }>('/v1/auth/logout', { method: 'POST' }, options)
    setCachedAuthUser(null, true)
    return { ok: data.ok !== false }
  } catch (error) {
    if (error instanceof AuthApiError && error.status === 401) {
      setCachedAuthUser(null, true)
      return { ok: true }
    }
    throw error
  }
}

export async function fetchMyDashboard(
  options: AuthRequestOptions = {},
): Promise<UserDashboardPayload> {
  const data = await requestJson<UserDashboardPayload>('/v1/me/dashboard', { method: 'GET' }, options)
  if (data.user) {
    setCachedAuthUser(data.user, true)
  }
  return data
}

export async function syncUserReview(
  review: UserReviewRecord,
  options: AuthRequestOptions = {},
): Promise<UserReviewRecord> {
  const data = await requestJson<{ review: UserReviewRecord }>(
    '/v1/me/reviews',
    { method: 'POST', body: review },
    options,
  )
  return data.review
}

export async function deleteUserReview(
  jobId: string,
  options: AuthRequestOptions = {},
): Promise<Readonly<{ deleted: boolean }>> {
  const data = await requestJson<{ deleted?: boolean }>(
    `/v1/me/reviews/${encodeURIComponent(jobId)}`,
    { method: 'DELETE' },
    options,
  )
  return { deleted: data.deleted !== false }
}

export async function addUserRepository(
  payload: AddRepositoryPayload,
  options: AuthRequestOptions = {},
): Promise<UserRepository> {
  const data = await requestJson<{ repository: UserRepository }>(
    '/v1/me/repositories',
    { method: 'POST', body: payload },
    options,
  )
  return data.repository
}

export async function deleteUserRepository(
  repoId: string,
  options: AuthRequestOptions = {},
): Promise<Readonly<{ deleted: boolean }>> {
  const data = await requestJson<{ deleted?: boolean }>(
    `/v1/me/repositories/${encodeURIComponent(repoId)}`,
    { method: 'DELETE' },
    options,
  )
  return { deleted: data.deleted !== false }
}

export async function updateUserPreferences(
  payload: UpdatePreferencesPayload,
  options: AuthRequestOptions = {},
): Promise<Readonly<{ user: AuthUser; preferences: UserPreferences }>> {
  const data = await requestJson<{ user: AuthUser; preferences: UserPreferences }>(
    '/v1/me/preferences',
    { method: 'PATCH', body: payload },
    options,
  )
  if (data.user) {
    setCachedAuthUser(data.user, true)
  }
  return data
}
