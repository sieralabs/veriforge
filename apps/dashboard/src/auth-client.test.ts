import { afterEach, describe, expect, it } from 'vitest'
import {
  addUserRepository,
  AuthApiError,
  buildAuthHref,
  deleteUserRepository,
  deleteUserReview,
  fetchAuthMe,
  fetchMyDashboard,
  getCachedAuthUser,
  isAuthBootstrapped,
  loginAccount,
  logoutAccount,
  normalizePlan,
  planDisplayLabel,
  resetAuthClientState,
  sanitizeNextPath,
  setCachedAuthUser,
  signupAccount,
  subscribeAuthState,
  syncUserReview,
  updateUserPreferences,
  userInitials,
  type AuthUser,
} from './auth-client'
import {
  getSessionReviewsStorageKey,
  loadSessionReviews,
  setActiveReviewStorageUser,
  upsertSessionReview,
  type SessionReviewEntry,
  type StorageLike,
} from './session-reviews'

function makeUser(overrides: Partial<AuthUser> = {}): AuthUser {
  return {
    id: 'usr_alice_01',
    email: 'alice@veriforge.dev',
    display_name: 'Alice Chen',
    workspace_slug: 'alice-chen',
    plan: 'pro',
    created_at: '2026-12-17T10:00:00Z',
    ...overrides,
  }
}

function makeReview(jobId: string, repo = 'veriforgeai/veriforge'): SessionReviewEntry {
  return {
    job_id: jobId,
    kind: 'pr',
    repository: repo,
    pull_request: 107,
    pull_request_url: `https://github.com/${repo}/pull/107`,
    mode: 'review',
    status: 'completed',
    findings_count: 3,
    high_critical_count: 1,
    citations_verified: 3,
    recorded_at: '2026-12-17T10:10:00Z',
  }
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function createMemoryStorage(): StorageLike & { keys: () => string[] } {
  const map = new Map<string, string>()
  return {
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => {
      map.set(key, value)
    },
    removeItem: (key) => {
      map.delete(key)
    },
    keys: () => Array.from(map.keys()),
  }
}

afterEach(() => {
  resetAuthClientState()
})

describe('auth-client helpers and redirect safety', () => {
  it('strictly sanitizes ?next= redirect targets to prevent open redirects', () => {
    expect(sanitizeNextPath('/dashboard')).toBe('/dashboard')
    expect(sanitizeNextPath('/verify?mode=security#top')).toBe('/verify?mode=security#top')
    expect(sanitizeNextPath('/workspace')).toBe('/workspace')

    // Reject external, protocol-relative, backslash, javascript, control chars, and auth loops
    expect(sanitizeNextPath('https://evil.com/phish')).toBe('/dashboard')
    expect(sanitizeNextPath('http://evil.com')).toBe('/dashboard')
    expect(sanitizeNextPath('//evil.com/path')).toBe('/dashboard')
    expect(sanitizeNextPath('///evil.com')).toBe('/dashboard')
    expect(sanitizeNextPath('/\\evil.com')).toBe('/dashboard')
    expect(sanitizeNextPath('javascript:alert(1)')).toBe('/dashboard')
    expect(sanitizeNextPath('data:text/html,<h1>x</h1>')).toBe('/dashboard')
    expect(sanitizeNextPath('/dashboard\r\nSet-Cookie: a=1')).toBe('/dashboard')
    expect(sanitizeNextPath('/login')).toBe('/dashboard')
    expect(sanitizeNextPath('/signup?plan=pro')).toBe('/dashboard')
    expect(sanitizeNextPath('')).toBe('/dashboard')
    expect(sanitizeNextPath(null)).toBe('/dashboard')
    expect(sanitizeNextPath(undefined, '/review')).toBe('/review')
  })

  it('builds safe auth hrefs and formats plan labels & user initials', () => {
    expect(buildAuthHref('signup', { plan: 'pro', next: '/workspace' })).toBe(
      '/signup?plan=pro&next=%2Fworkspace',
    )
    expect(buildAuthHref('login', { next: 'https://evil.com' })).toBe('/login')
    expect(normalizePlan('TEAM')).toBe('team')
    expect(normalizePlan('unknown')).toBe('free')
    expect(planDisplayLabel('free')).toBe('Free')
    expect(planDisplayLabel('pro')).toBe('Pro')
    expect(planDisplayLabel('team')).toBe('Team')
    expect(userInitials({ display_name: 'Alice Chen', email: 'a@b.dev' })).toBe('AC')
    expect(userInitials({ display_name: '', email: 'zara@b.dev' })).toBe('ZA')
    // Unicode code-point safety: non-BMP emoji must never split surrogate pairs
    expect(userInitials({ display_name: '🚀 Alice', email: 'a@b.dev' })).toBe('🚀A')
    expect(userInitials({ display_name: '🔥✨', email: 'a@b.dev' })).toBe('🔥✨')
  })

  it('notifies subscribers when email or workspace_slug changes', () => {
    const events: Array<string | null> = []
    const unsub = subscribeAuthState((u) => events.push(u ? `${u.email}|${u.workspace_slug}` : null))
    setCachedAuthUser(makeUser({ email: 'one@dev.io', workspace_slug: 'slug-one' }))
    setCachedAuthUser(makeUser({ email: 'two@dev.io', workspace_slug: 'slug-one' }))
    setCachedAuthUser(makeUser({ email: 'two@dev.io', workspace_slug: 'slug-two' }))
    expect(events).toEqual(['one@dev.io|slug-one', 'two@dev.io|slug-one', 'two@dev.io|slug-two'])
    unsub()
  })

  it('validates decoded JSON responses at runtime instead of blindly casting', async () => {
    const badMe: typeof fetch = async () => jsonResponse({ wrong: true }, 200)
    await expect(fetchAuthMe({ fetchImpl: badMe })).rejects.toMatchObject({
      name: 'AuthApiError',
      code: 'invalid_response',
    })

    const badUser: typeof fetch = async () => jsonResponse({ user: { id: '' } }, 200)
    await expect(
      loginAccount({ email: 'a@b.dev', password: 'password123' }, { fetchImpl: badUser }),
    ).rejects.toMatchObject({
      name: 'AuthApiError',
      code: 'invalid_response',
    })

    const badDashboard: typeof fetch = async () =>
      jsonResponse({ user: makeUser(), summary: {}, reviews: 'not-array', repositories: [] }, 200)
    await expect(fetchMyDashboard({ fetchImpl: badDashboard })).rejects.toMatchObject({
      name: 'AuthApiError',
      code: 'invalid_response',
    })
  })
})

describe('auth-client API contract and error handling', () => {
  it('handles signup, login, me, and logout with credentials: same-origin and state caching', async () => {
    const calls: Array<{ url: string; method: string; credentials?: RequestCredentials; body?: string }> = []
    const alice = makeUser()
    const observed: Array<string | null> = []
    const unsubscribe = subscribeAuthState((u) => observed.push(u?.id ?? null))

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      calls.push({
        url,
        method: init?.method ?? 'GET',
        credentials: init?.credentials,
        body: typeof init?.body === 'string' ? init.body : undefined,
      })
      if (url === '/v1/auth/signup') return jsonResponse({ user: alice }, 201)
      if (url === '/v1/auth/me') return jsonResponse({ authenticated: true, user: alice }, 200)
      if (url === '/v1/auth/logout') return jsonResponse({ ok: true }, 200)
      if (url === '/v1/auth/login') return jsonResponse({ user: alice }, 200)
      return jsonResponse({ error: 'not found' }, 404)
    }

    const signedUp = await signupAccount(
      { email: alice.email, password: 'strongpassword123', display_name: 'Alice Chen', plan: 'pro' },
      { fetchImpl: fetchMock },
    )
    expect(signedUp.id).toBe(alice.id)
    expect(getCachedAuthUser()?.email).toBe(alice.email)
    expect(isAuthBootstrapped()).toBe(true)

    const session = await fetchAuthMe({ fetchImpl: fetchMock })
    expect(session).toEqual({ authenticated: true, user: alice })

    const loggedOut = await logoutAccount({ fetchImpl: fetchMock })
    expect(loggedOut).toEqual({ ok: true })
    expect(getCachedAuthUser()).toBeNull()

    const loggedIn = await loginAccount(
      { email: alice.email, password: 'strongpassword123' },
      { fetchImpl: fetchMock },
    )
    expect(loggedIn.id).toBe(alice.id)
    expect(observed).toEqual([alice.id, null, alice.id])
    expect(calls.every((call) => call.credentials === 'same-origin')).toBe(true)
    unsubscribe()
  })

  it('handles dashboard, reviews, repositories, and preferences endpoints', async () => {
    const alice = makeUser()
    const review = makeReview('open-111')
    const repo = {
      id: 'repo_1',
      full_name: 'veriforgeai/veriforge',
      default_branch: 'main',
      auto_review: true,
      added_at: '2026-12-17T10:15:00Z',
    }
    const prefs = {
      severity_threshold: 'high' as const,
      auto_review_prs: true,
      email_digest: false,
    }

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/dashboard' && method === 'GET') {
        return jsonResponse({
          user: alice,
          summary: {
            total_reviews: 1,
            completed_reviews: 1,
            total_findings: 3,
            high_critical_findings: 1,
            repositories_count: 1,
          },
          reviews: [review],
          repositories: [repo],
          preferences: prefs,
        })
      }
      if (url === '/v1/me/reviews' && method === 'POST') {
        return jsonResponse({ review }, 200)
      }
      if (url === '/v1/me/reviews/open-111' && method === 'DELETE') {
        return jsonResponse({ deleted: true }, 200)
      }
      if (url === '/v1/me/repositories' && method === 'POST') {
        return jsonResponse({ repository: repo }, 201)
      }
      if (url === '/v1/me/repositories/repo_1' && method === 'DELETE') {
        return jsonResponse({ deleted: true }, 200)
      }
      if (url === '/v1/me/preferences' && method === 'PATCH') {
        const updatedUser = makeUser({ display_name: 'Alice Updated', plan: 'team' })
        return jsonResponse({ user: updatedUser, preferences: prefs }, 200)
      }
      return jsonResponse({ error: 'unexpected route' }, 404)
    }

    const dash = await fetchMyDashboard({ fetchImpl: fetchMock })
    expect(dash.summary.total_reviews).toBe(1)
    expect(dash.repositories).toHaveLength(1)

    expect(await syncUserReview(review, { fetchImpl: fetchMock })).toEqual(review)
    expect(await deleteUserReview('open-111', { fetchImpl: fetchMock })).toEqual({ deleted: true })
    expect(await addUserRepository({ full_name: 'veriforgeai/veriforge' }, { fetchImpl: fetchMock })).toEqual(repo)
    expect(await deleteUserRepository('repo_1', { fetchImpl: fetchMock })).toEqual({ deleted: true })

    const patched = await updateUserPreferences(
      { display_name: 'Alice Updated', plan: 'team', preferences: { severity_threshold: 'high' } },
      { fetchImpl: fetchMock },
    )
    expect(patched.user.display_name).toBe('Alice Updated')
    expect(getCachedAuthUser()?.plan).toBe('team')
  })

  it('surfaces structured AuthApiError on 401, 409, and network failures', async () => {
    const conflictFetch: typeof fetch = async () =>
      jsonResponse({ error: 'Email already registered', code: 'email_exists' }, 409)

    await expect(
      signupAccount({ email: 'dup@dev.io', password: 'password123' }, { fetchImpl: conflictFetch }),
    ).rejects.toMatchObject({
      name: 'AuthApiError',
      status: 409,
      code: 'email_exists',
      message: 'Email already registered',
    })

    const unauthFetch: typeof fetch = async () => new Response('', { status: 401 })
    await expect(
      loginAccount({ email: 'a@b.dev', password: 'wrongpassword' }, { fetchImpl: unauthFetch }),
    ).rejects.toBeInstanceOf(AuthApiError)

    // fetchAuthMe treats 401 cleanly as unauthenticated
    const session = await fetchAuthMe({ fetchImpl: unauthFetch })
    expect(session).toEqual({ authenticated: false, user: null })

    const offlineFetch: typeof fetch = async () => {
      throw new TypeError('Failed to fetch')
    }
    await expect(
      loginAccount({ email: 'a@b.dev', password: 'password123' }, { fetchImpl: offlineFetch }),
    ).rejects.toMatchObject({ status: 0, code: 'network_error' })
  })
})

describe('per-user sessionStorage review isolation', () => {
  it('scopes sessionStorage keys per authenticated userId and prevents cross-user leakage', () => {
    const storage = createMemoryStorage()

    setCachedAuthUser(makeUser({ id: 'user_alpha' }))
    expect(getSessionReviewsStorageKey()).toBe('veriforge.session.reviews.v1.user_alpha')
    upsertSessionReview(makeReview('open-alpha-1', 'alpha/repo'), storage)
    expect(loadSessionReviews(storage).map((r) => r.job_id)).toEqual(['open-alpha-1'])

    // Switch to another user on the same browser: must NEVER see user_alpha reviews
    setCachedAuthUser(makeUser({ id: 'user_beta', email: 'beta@dev.io' }))
    expect(getSessionReviewsStorageKey()).toBe('veriforge.session.reviews.v1.user_beta')
    expect(loadSessionReviews(storage)).toEqual([])

    upsertSessionReview(makeReview('open-beta-1', 'beta/repo'), storage)
    expect(loadSessionReviews(storage).map((r) => r.job_id)).toEqual(['open-beta-1'])

    // Log out -> anonymous bucket is also isolated from both authenticated users
    setCachedAuthUser(null)
    expect(getSessionReviewsStorageKey()).toBe('veriforge.session.reviews.v1')
    expect(loadSessionReviews(storage)).toEqual([])

    // Verify storage holds strictly distinct keys per user
    expect(storage.keys().sort()).toEqual([
      'veriforge.session.reviews.v1.user_alpha',
      'veriforge.session.reviews.v1.user_beta',
    ])

    // Explicit helper works directly too
    setActiveReviewStorageUser('user_alpha')
    expect(loadSessionReviews(storage).map((r) => r.job_id)).toEqual(['open-alpha-1'])
  })
})
