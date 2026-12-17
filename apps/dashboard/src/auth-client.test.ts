import { afterEach, describe, expect, it } from 'vitest'
import {
  addUserRepository,
  AuthApiError,
  buildAuthHref,
  buildGitHubAuthStartUrl,
  changeAccountPassword,
  confirmPasswordReset,
  deleteAccount,
  deleteUserRepository,
  deleteUserReview,
  describeOAuthError,
  fetchAuthMe,
  fetchAuthProviders,
  exportAccountData,
  fetchMyDashboard,
  getCachedAuthUser,
  getCachedHasPassword,
  isAuthBootstrapped,
  isAuthHydrated,
  isAuthLoading,
  loginAccount,
  logoutAccount,
  normalizePlan,
  parseAuthUser,
  planDisplayLabel,
  requestPasswordReset,
  resetAuthClientState,
  sanitizeGitHubLogin,
  sanitizeNextPath,
  setCachedAuthUser,
  signupAccount,
  subscribeAuthState,
  syncUserReview,
  updateUserPreferences,
  userInitials,
  validateEmailAddress,
  validateNewPasswordPair,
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

describe('GitHub OAuth helpers, provider discovery, and user parsing', () => {
  it('buildGitHubAuthStartUrl encodes plan and sanitizes malicious ?next= targets', () => {
    expect(buildGitHubAuthStartUrl()).toBe('/v1/auth/github/start?plan=free&next=%2Fdashboard')
    expect(buildGitHubAuthStartUrl({ plan: 'pro', next: '/workspace?tab=1' })).toBe(
      '/v1/auth/github/start?plan=pro&next=%2Fworkspace%3Ftab%3D1',
    )
    expect(buildGitHubAuthStartUrl({ plan: 'team', next: 'https://evil.com/phish' })).toBe(
      '/v1/auth/github/start?plan=team&next=%2Fdashboard',
    )
    expect(buildGitHubAuthStartUrl({ plan: 'free', next: '//evil.com/x' })).toBe(
      '/v1/auth/github/start?plan=free&next=%2Fdashboard',
    )
    expect(buildGitHubAuthStartUrl({ plan: 'free', next: 'javascript:alert(1)' })).toBe(
      '/v1/auth/github/start?plan=free&next=%2Fdashboard',
    )
    expect(buildGitHubAuthStartUrl({ plan: 'free', next: '/login' })).toBe(
      '/v1/auth/github/start?plan=free&next=%2Fdashboard',
    )
    expect(
      buildGitHubAuthStartUrl({ plan: 'enterprise' as unknown as 'free', next: '/verify' }),
    ).toBe('/v1/auth/github/start?plan=free&next=%2Fverify')
  })

  it('describeOAuthError maps every OAuth error code cleanly and prevents reflected text injection', () => {
    expect(describeOAuthError(null)).toBeNull()
    expect(describeOAuthError(undefined)).toBeNull()
    expect(describeOAuthError('')).toBeNull()
    expect(describeOAuthError('   ')).toBeNull()
    expect(describeOAuthError('github_not_configured')).toBe(
      'GitHub sign-in is not configured on this deployment yet. Use email & password below.',
    )
    expect(describeOAuthError('github_cancelled')).toBe(
      'GitHub sign-in was cancelled. You can try again or continue with email.',
    )
    expect(describeOAuthError('GITHUB_STATE_INVALID')).toBe(
      'Your GitHub sign-in session expired. Please click Continue with GitHub again.',
    )
    expect(describeOAuthError('github_email_unverified')).toBe(
      'Your GitHub account needs a verified email address to sign in.',
    )
    expect(describeOAuthError('github_auth_failed')).toBe(
      'GitHub sign-in could not be completed. Please try again.',
    )
    expect(describeOAuthError('<script>alert(1)</script>')).toBe(
      'GitHub sign-in could not be completed. Please try again.',
    )
  })

  it('parseAuthUser accepts https:// avatar_url and drops javascript:, http://, data:, and credentialed URLs', () => {
    const valid = parseAuthUser({
      id: 'usr_gh_1',
      email: 'octo@github.dev',
      display_name: 'The Octocat',
      workspace_slug: 'octocat',
      plan: 'pro',
      created_at: '2026-12-17T10:00:00Z',
      github_login: '@octocat',
      avatar_url: 'https://avatars.githubusercontent.com/u/583231?v=4',
      auth_provider: 'github',
    })
    expect(valid.github_login).toBe('octocat')
    expect(valid.avatar_url).toBe('https://avatars.githubusercontent.com/u/583231?v=4')
    expect(valid.auth_provider).toBe('github')

    for (const badAvatar of [
      'javascript:alert(1)',
      'http://avatars.githubusercontent.com/u/1',
      'data:image/svg+xml,<svg/>',
      '//avatars.githubusercontent.com/u/1',
      'https://user:pass@evil.com/a.png',
      'https://evil.com/a.png\r\nX-Injected: 1',
    ]) {
      const parsed = parseAuthUser({
        id: 'usr_gh_bad',
        email: 'bad@github.dev',
        display_name: 'Bad',
        workspace_slug: 'bad',
        plan: 'free',
        created_at: '2026-12-17T10:00:00Z',
        avatar_url: badAvatar,
        auth_provider: 'unknown-provider',
      })
      expect(parsed.avatar_url).toBeUndefined()
      expect(parsed.auth_provider).toBeUndefined()
    }
  })

  it('fetchAuthProviders returns provider flag and gracefully falls back to { github: false } on failure', async () => {
    const enabledFetch: typeof fetch = async (input) => {
      expect(String(input)).toBe('/v1/auth/providers')
      return jsonResponse({ github: true }, 200)
    }
    expect(await fetchAuthProviders(enabledFetch)).toEqual({ github: true })

    const disabledFetch: typeof fetch = async () => jsonResponse({ github: false }, 200)
    expect(await fetchAuthProviders(disabledFetch)).toEqual({ github: false })

    const serverErrFetch: typeof fetch = async () => new Response('boom', { status: 500 })
    expect(await fetchAuthProviders(serverErrFetch)).toEqual({ github: false })

    const networkErrFetch: typeof fetch = async () => {
      throw new TypeError('Failed to fetch')
    }
    expect(await fetchAuthProviders(networkErrFetch)).toEqual({ github: false })
  })

  it('notifies subscribers when github_login or avatar_url changes', () => {
    const events: string[] = []
    const unsub = subscribeAuthState((u) => {
      events.push(`${u?.github_login ?? ''}|${u?.avatar_url ?? ''}`)
    })
    setCachedAuthUser(makeUser())
    setCachedAuthUser(makeUser({ github_login: 'alice-gh' }))
    setCachedAuthUser(
      makeUser({
        github_login: 'alice-gh',
        avatar_url: 'https://avatars.githubusercontent.com/u/1?v=4',
      }),
    )
    expect(events).toEqual([
      '|',
      'alice-gh|',
      'alice-gh|https://avatars.githubusercontent.com/u/1?v=4',
    ])
    unsub()
  })

  it('tracks hydration state via isAuthHydrated/isAuthLoading and notifies subscribers when unauthenticated bootstrap resolves', () => {
    expect(isAuthHydrated()).toBe(false)
    expect(isAuthLoading()).toBe(true)

    const states: Array<{ hydrated: boolean; userId: string | null }> = []
    const unsub = subscribeAuthState((u) => {
      states.push({ hydrated: isAuthHydrated(), userId: u?.id ?? null })
    })

    setCachedAuthUser(null, true)
    expect(isAuthHydrated()).toBe(true)
    expect(isAuthLoading()).toBe(false)
    expect(states).toEqual([{ hydrated: true, userId: null }])

    unsub()
  })

  it('sanitizeGitHubLogin enforces strict GitHub username rules and rejects invalid inputs', () => {
    expect(sanitizeGitHubLogin('octocat')).toBe('octocat')
    expect(sanitizeGitHubLogin('  @octo-cat-1  ')).toBe('octo-cat-1')
    expect(sanitizeGitHubLogin('a')).toBe('a')
    expect(sanitizeGitHubLogin('a'.repeat(39))).toBe('a'.repeat(39))

    for (const invalid of [
      '',
      '   ',
      '@',
      '-leading',
      'trailing-',
      'double--hyphen',
      'has space',
      'owner/repo',
      'ctrl\nchar',
      '<img src=x onerror=alert(1)>',
      'a'.repeat(40),
      null,
      123,
    ]) {
      expect(sanitizeGitHubLogin(invalid)).toBeUndefined()
    }
  })

  it('sanitizes and bounds non-JSON AuthApiError bodies and ignores HTML error pages', async () => {
    const htmlFetch: typeof fetch = async () =>
      new Response('<!DOCTYPE html><html><head><title>502 Bad Gateway</title></head><body><h1>502</h1></body></html>', {
        status: 502,
        headers: { 'Content-Type': 'text/html' },
      })

    await expect(fetchAuthMe({ fetchImpl: htmlFetch })).rejects.toMatchObject({
      name: 'AuthApiError',
      status: 502,
      message: 'Request failed with status 502.',
    })

    const hugePlainText = ` Gateway\r\n\t  error: ${'x'.repeat(500)}`
    const plainFetch: typeof fetch = async () =>
      new Response(hugePlainText, {
        status: 503,
        headers: { 'Content-Type': 'text/plain' },
      })

    try {
      await fetchAuthMe({ fetchImpl: plainFetch })
      expect.unreachable('expected fetchAuthMe to reject')
    } catch (err) {
      expect(err).toBeInstanceOf(AuthApiError)
      const apiErr = err as AuthApiError
      expect(apiErr.status).toBe(503)
      expect(apiErr.message.length).toBeLessThanOrEqual(240)
      expect(apiErr.message).not.toMatch(/[\u0000-\u001F\u007F]/)
      expect(apiErr.message.startsWith('Gateway error: ')).toBe(true)
      expect(apiErr.message.endsWith('…')).toBe(true)
    }
  })

  it('fetchAuthProviders rethrows AbortError instead of returning { github: false }', async () => {
    const controller = new AbortController()
    const abortErr = new DOMException('The operation was aborted.', 'AbortError')
    const abortingFetch: typeof fetch = async (_url, init) => {
      expect(init?.signal).toBe(controller.signal)
      controller.abort()
      throw abortErr
    }
    await expect(fetchAuthProviders(abortingFetch, controller.signal)).rejects.toBe(abortErr)
  })


  it('fetchAuthMe preserves has_password boolean for email and GitHub-only accounts', async () => {
    const emailUser: AuthUser = {
      id: 'usr_email',
      email: 'ada@veriforge.dev',
      display_name: 'Ada',
      workspace_slug: 'ada-ws',
      plan: 'pro',
      created_at: '2026-12-01T00:00:00Z',
      auth_provider: 'password',
    }
    const emailFetch: typeof fetch = async () =>
      new Response(JSON.stringify({ authenticated: true, user: emailUser, has_password: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })

    const me1 = await fetchAuthMe({ fetchImpl: emailFetch })
    expect(me1.authenticated).toBe(true)
    expect(me1.has_password).toBe(true)
    expect(getCachedHasPassword()).toBe(true)

    const ghUser: AuthUser = {
      id: 'usr_gh',
      email: 'octo@veriforge.dev',
      display_name: 'Octo',
      workspace_slug: 'octo-ws',
      plan: 'free',
      created_at: '2026-12-01T00:00:00Z',
      github_login: 'octocat',
      auth_provider: 'github',
    }
    const ghFetch: typeof fetch = async () =>
      new Response(JSON.stringify({ authenticated: true, user: ghUser, has_password: false }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })

    const me2 = await fetchAuthMe({ fetchImpl: ghFetch })
    expect(me2.authenticated).toBe(true)
    expect(me2.has_password).toBe(false)
    expect(getCachedHasPassword()).toBe(false)

    const unauthFetch: typeof fetch = async () =>
      new Response(JSON.stringify({ authenticated: false, user: null }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    const me3 = await fetchAuthMe({ fetchImpl: unauthFetch })
    expect(me3.authenticated).toBe(false)
    expect(me3.has_password).toBeUndefined()
    expect(getCachedHasPassword()).toBeUndefined()
  })

  it('sanitizeNextPath rejects /forgot-password and /reset-password redirect loops', () => {
    expect(sanitizeNextPath('/forgot-password')).toBe('/dashboard')
    expect(sanitizeNextPath('/reset-password?token=secret')).toBe('/dashboard')
    expect(sanitizeNextPath('/settings')).toBe('/settings')
  })

  it('changeAccountPassword supports both password updates and GitHub-only password setup', async () => {
    const ghUser: AuthUser = {
      id: 'usr_gh2',
      email: 'gh@veriforge.dev',
      display_name: 'GH User',
      workspace_slug: 'gh-ws',
      plan: 'free',
      created_at: '2026-12-01T00:00:00Z',
      github_login: 'ghuser',
      auth_provider: 'github',
    }
    setCachedAuthUser(ghUser, true, false)
    expect(getCachedHasPassword()).toBe(false)

    const seenBodies: Array<Record<string, unknown>> = []
    const mockFetch: typeof fetch = async (input, init) => {
      expect(String(input)).toBe('/v1/me/account/password')
      expect(init?.method).toBe('POST')
      seenBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>)
      return new Response(JSON.stringify({ ok: true, revoked_sessions: 2 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }

    const firstSet = await changeAccountPassword(
      { new_password: 'new-strong-pass-1' },
      { fetchImpl: mockFetch },
    )
    expect(firstSet).toEqual({ ok: true, revoked_sessions: 2 })
    expect(seenBodies[0]).toEqual({ new_password: 'new-strong-pass-1' })
    expect(getCachedHasPassword()).toBe(true)

    const updated = await changeAccountPassword(
      { current_password: 'new-strong-pass-1', new_password: 'newer-strong-pass-2' },
      { fetchImpl: mockFetch },
    )
    expect(updated).toEqual({ ok: true, revoked_sessions: 2 })
    expect(seenBodies[1]).toEqual({
      current_password: 'new-strong-pass-1',
      new_password: 'newer-strong-pass-2',
    })
  })

  it('requestPasswordReset and confirmPasswordReset call expected endpoints and clear session on confirm', async () => {
    const user: AuthUser = {
      id: 'usr_reset',
      email: 'reset@veriforge.dev',
      display_name: 'Resetter',
      workspace_slug: 'reset-ws',
      plan: 'free',
      created_at: '2026-12-01T00:00:00Z',
    }
    setCachedAuthUser(user, true, true)

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input)
      const body = JSON.parse(String(init?.body)) as Record<string, unknown>
      if (url === '/v1/auth/password-reset/request') {
        expect(body).toEqual({ email: 'reset@veriforge.dev' })
        return new Response(
          JSON.stringify({
            ok: true,
            message: 'If an account matches that email, a reset link has been sent.',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (url === '/v1/auth/password-reset/confirm') {
        expect(body).toEqual({ token: 'tok_abc123', new_password: 'reset-pass-999' })
        return new Response(JSON.stringify({ ok: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return new Response('not found', { status: 404 })
    }

    const reqRes = await requestPasswordReset('  RESET@Veriforge.dev  ', { fetchImpl: mockFetch })
    expect(reqRes.ok).toBe(true)
    expect(reqRes.message).toContain('If an account matches that email')

    const confirmRes = await confirmPasswordReset(
      { token: '  tok_abc123  ', new_password: 'reset-pass-999' },
      { fetchImpl: mockFetch },
    )
    expect(confirmRes).toEqual({ ok: true })
    expect(getCachedAuthUser()).toBeNull()
    expect(getCachedHasPassword()).toBeUndefined()
  })

  it('exportAccountData downloads JSON, sanitizes unsafe filenames, and rethrows AbortError', async () => {
    const snapshot = { schema_version: 1, account: { email: 'ada@veriforge.dev' }, reviews: [] }
    const goodFetch: typeof fetch = async (input, init) => {
      expect(String(input)).toBe('/v1/me/account/export')
      expect(init?.method).toBe('GET')
      return new Response(JSON.stringify(snapshot), {
        status: 200,
        headers: {
          'Content-Type': 'application/json; charset=utf-8',
          'Content-Disposition': 'attachment; filename="veriforge-account-export.json"',
        },
      })
    }

    const exported = await exportAccountData({ fetchImpl: goodFetch })
    expect(exported.filename).toBe('veriforge-account-export.json')
    expect(exported.data).toEqual(snapshot)
    expect(exported.bytes).toBeGreaterThan(20)

    // Path traversal or non-json filename falls back to safe default
    const traversalFetch: typeof fetch = async () =>
      new Response(JSON.stringify(snapshot), {
        status: 200,
        headers: {
          'Content-Type': 'application/json',
          'Content-Disposition': 'attachment; filename="../../evil.html"',
        },
      })
    const safeFallback = await exportAccountData({ fetchImpl: traversalFetch })
    expect(safeFallback.filename).toBe('veriforge-account-export.json')

    // Rethrows AbortError cleanly
    const controller = new AbortController()
    const abortErr = new DOMException('Aborted', 'AbortError')
    const abortFetch: typeof fetch = async () => {
      controller.abort()
      throw abortErr
    }
    await expect(
      exportAccountData({ fetchImpl: abortFetch, signal: controller.signal }),
    ).rejects.toBe(abortErr)
  })

  it('deleteAccount sends confirm_email, clears cached auth state, and validates response', async () => {
    const user: AuthUser = {
      id: 'usr_del',
      email: 'delete-me@veriforge.dev',
      display_name: 'Del',
      workspace_slug: 'del-ws',
      plan: 'free',
      created_at: '2026-12-01T00:00:00Z',
    }
    setCachedAuthUser(user, true, true)

    const delFetch: typeof fetch = async (input, init) => {
      expect(String(input)).toBe('/v1/me/account')
      expect(init?.method).toBe('DELETE')
      expect(JSON.parse(String(init?.body))).toEqual({
        confirm_email: 'delete-me@veriforge.dev',
      })
      return new Response(JSON.stringify({ deleted: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }

    const res = await deleteAccount('  delete-me@veriforge.dev ', { fetchImpl: delFetch })
    expect(res).toEqual({ deleted: true })
    expect(getCachedAuthUser()).toBeNull()
    expect(getCachedHasPassword()).toBeUndefined()
  })

  it('validateEmailAddress and validateNewPasswordPair enforce password policy bounds', () => {
    expect(validateEmailAddress('not-an-email').ok).toBe(false)
    expect(validateEmailAddress('  Ada@Veriforge.dev ' )).toEqual({
      ok: true,
      email: 'ada@veriforge.dev',
    })

    expect(validateNewPasswordPair('short', 'short').ok).toBe(false)
    expect(validateNewPasswordPair('a'.repeat(129), 'a'.repeat(129)).ok).toBe(false)
    expect(validateNewPasswordPair('validpass1', 'validpass2').ok).toBe(false)
    expect(validateNewPasswordPair('validpass1', 'validpass1')).toEqual({
      ok: true,
      password: 'validpass1',
    })
  })
})
