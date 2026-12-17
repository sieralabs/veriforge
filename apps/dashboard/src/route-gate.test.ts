import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  createAsyncRouteLoader,
  resolveAppRoute,
  type MountAppShellOptions,
  type ShellRoute,
} from './app-shell'
import {
  deleteAccount,
  getCachedAuthUser,
  logoutAccount,
  resetAuthClientState,
  setCachedAuthUser,
  type AuthUser,
} from './auth-client'
import { mountAuthPage } from './auth-page'
import {
  loadOnboardingState,
  markOnboardingMilestone,
  ONBOARDING_STORAGE_KEY,
  resetOnboardingState,
} from './onboarding'
import {
  isProtectedPathname,
  mountProtectedShellRoute,
  performSignOut,
  PROTECTED_SHELL_PAGES,
  shouldRemountAfterAuthBootstrap,
} from './route-gate'
import {
  clearAllSessionReviews,
  getSessionReviewsStorageKey,
  loadSessionReviews,
  SESSION_REVIEWS_STORAGE_KEY,
  upsertSessionReview,
  type SessionReviewEntry,
} from './session-reviews'

type FakeEvent = {
  type: string
  button: number
  metaKey: boolean
  ctrlKey: boolean
  shiftKey: boolean
  altKey: boolean
  defaultPrevented: boolean
  preventDefault: () => void
}

class StubText {
  textValue: string
  constructor(text: string) {
    this.textValue = text
  }
  get textContent(): string {
    return this.textValue
  }
}

class StubEl {
  readonly tagName: string
  className = ''
  id = ''
  name = ''
  type = ''
  href = ''
  htmlFor = ''
  placeholder = ''
  autocomplete = ''
  value = ''
  target = ''
  rel = ''
  hidden = false
  disabled = false
  required = false
  noValidate = false
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: Array<StubEl | StubText> = []
  private _text = ''
  private listeners = new Map<string, Set<(e: FakeEvent) => void>>()

  constructor(tag: string) {
    this.tagName = tag.toUpperCase()
  }

  get textContent(): string {
    if (this.children.length === 0) return this._text
    return this._text + this.children.map((c) => c.textContent).join('')
  }

  set textContent(val: string) {
    this._text = val
    this.children = []
  }

  readonly classList = {
    add: (...names: string[]) => {
      const set = new Set(this.className.split(/\s+/).filter(Boolean))
      for (const n of names) set.add(n)
      this.className = Array.from(set).join(' ')
    },
    remove: (...names: string[]) => {
      const set = new Set(this.className.split(/\s+/).filter(Boolean))
      for (const n of names) set.delete(n)
      this.className = Array.from(set).join(' ')
    },
    toggle: (name: string, force?: boolean) => {
      const set = new Set(this.className.split(/\s+/).filter(Boolean))
      const next = force !== undefined ? force : !set.has(name)
      if (next) set.add(name)
      else set.delete(name)
      this.className = Array.from(set).join(' ')
      return next
    },
    contains: (name: string) => this.className.split(/\s+/).includes(name),
  }

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, value)
    if (name === 'id') this.id = value
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  removeAttribute(name: string): void {
    this.attributes.delete(name)
  }

  append(...nodes: Array<StubEl | StubText | string>): void {
    for (const n of nodes) {
      this.children.push(typeof n === 'string' ? new StubText(n) : n)
    }
  }

  replaceChildren(...nodes: Array<StubEl | StubText | string>): void {
    this.children = []
    this._text = ''
    this.append(...nodes)
  }

  focus(): void {}
  remove(): void {}
  contains(): boolean {
    return false
  }

  addEventListener(
    type: string,
    listener: (e: FakeEvent) => void,
    opts?: { signal?: AbortSignal },
  ): void {
    if (opts?.signal?.aborted) return
    let set = this.listeners.get(type)
    if (!set) {
      set = new Set()
      this.listeners.set(type, set)
    }
    set.add(listener)
    opts?.signal?.addEventListener('abort', () => set?.delete(listener))
  }

  findAll(predicate: (el: StubEl) => boolean): StubEl[] {
    const out: StubEl[] = []
    const walk = (node: StubEl): void => {
      if (predicate(node)) out.push(node)
      for (const child of node.children) {
        if (child instanceof StubEl) walk(child)
      }
    }
    walk(this)
    return out
  }
}

class MemoryWebStorage {
  private readonly store = new Map<string, string>()

  get length(): number {
    return this.store.size
  }

  key(index: number): string | null {
    return Array.from(this.store.keys())[index] ?? null
  }

  getItem(key: string): string | null {
    return this.store.get(key) ?? null
  }

  setItem(key: string, value: string): void {
    this.store.set(key, value)
  }

  removeItem(key: string): void {
    this.store.delete(key)
  }

  clear(): void {
    this.store.clear()
  }
}

async function flushMicrotasks(): Promise<void> {
  await Promise.resolve()
  await Promise.resolve()
  await Promise.resolve()
}

async function withFakeDom<T>(
  fn: (ctx: {
    root: StubEl
    sessionStorage: MemoryWebStorage
    localStorage: MemoryWebStorage
  }) => Promise<T> | T,
): Promise<T> {
  const origDoc = globalThis.document
  const origWin = globalThis.window
  const sessionStorage = new MemoryWebStorage()
  const localStorage = new MemoryWebStorage()

  const fakeDoc = {
    title: '',
    activeElement: null,
    createElement: (tag: string) => new StubEl(tag),
    createElementNS: (_ns: string, tag: string) => new StubEl(tag),
    createTextNode: (text: string) => new StubText(text),
  }

  const fakeWin = {
    location: {
      origin: 'https://veriforge.sieralabs.com',
      pathname: '/review',
      search: '',
      hash: '',
    },
    history: {
      replaceState: () => {},
      pushState: () => {},
    },
    sessionStorage,
    localStorage,
    addEventListener: () => {},
    removeEventListener: () => {},
  }

  Object.defineProperty(globalThis, 'document', { value: fakeDoc, configurable: true })
  Object.defineProperty(globalThis, 'window', { value: fakeWin, configurable: true })

  try {
    return await fn({ root: new StubEl('div'), sessionStorage, localStorage })
  } finally {
    Object.defineProperty(globalThis, 'document', { value: origDoc, configurable: true })
    Object.defineProperty(globalThis, 'window', { value: origWin, configurable: true })
  }
}

const SAMPLE_USER: AuthUser = {
  id: 'usr_isolated_1',
  email: 'ada@veriforge.dev',
  display_name: 'Ada Lovelace',
  workspace_slug: 'ada',
  plan: 'free',
  created_at: '2026-12-17T10:00:00Z',
}

const SAMPLE_REVIEW_ENTRY: SessionReviewEntry = {
  job_id: 'open-0123456789abcdef01234567',
  kind: 'pr',
  repository: 'veriforgeai/veriforge',
  pull_request: 147,
  mode: 'review',
  status: 'completed',
  findings_count: 2,
  high_critical_count: 1,
  citations_verified: 2,
  recorded_at: '2026-12-17T12:00:00Z',
}

const ALL_15_PROTECTED_PATHS = [
  '/dashboard',
  '/triage',
  '/review',
  '/verify',
  '/secure',
  '/secure/attack-surface',
  '/secure/supply-chain',
  '/workspace',
  '/automations',
  '/slack',
  '/analytics',
  '/scopes',
  '/settings',
  '/settings/billing',
  '/missed-findings',
] as const

afterEach(() => {
  resetAuthClientState()
  clearAllSessionReviews()
  resetOnboardingState()
})

describe('strict dashboard auth gate & shell isolation', () => {
  it('classifies all 15 app shell routes (including /review) as strictly protected and excludes public/auth routes', () => {
    expect(PROTECTED_SHELL_PAGES.size).toBe(15)
    for (const path of ALL_15_PROTECTED_PATHS) {
      expect(isProtectedPathname(path)).toBe(true)
      expect(shouldRemountAfterAuthBootstrap(path, null)).toBe(true)
      expect(shouldRemountAfterAuthBootstrap(path, SAMPLE_USER)).toBe(true)
    }

    for (const publicPath of ['/', '/pricing', '/docs', '/eval', '/login', '/signup', '/forgot-password', '/reset-password']) {
      expect(isProtectedPathname(publicPath)).toBe(false)
    }
    expect(shouldRemountAfterAuthBootstrap('/login', null)).toBe(false)
    expect(shouldRemountAfterAuthBootstrap('/login', SAMPLE_USER)).toBe(true)
    expect(shouldRemountAfterAuthBootstrap('/signup', SAMPLE_USER)).toBe(true)
  })

  it('renders minimal full-page dark loading state with ZERO app shell chrome while !isAuthBootstrapped()', async () => {
    await withFakeDom(({ root }) => {
      const routeLoader = createAsyncRouteLoader()
      const mountShellSpy = vi.fn((_r: HTMLElement, _opts: MountAppShellOptions) => () => {})

      for (const path of ['/review', '/dashboard', '/triage', '/verify', '/secure', '/workspace', '/settings', '/settings/billing']) {
        const { token } = routeLoader.beginNavigation()
        const route = resolveAppRoute(path)
        const decision = mountProtectedShellRoute({
          root: root as unknown as HTMLElement,
          route,
          currentTarget: path,
          token,
          routeLoader,
          onNavigate: () => {},
          onSignOut: () => {},
          onAuthenticated: () => {},
          loadShellRouteModule: async () => () => undefined,
          mountShell: mountShellSpy,
        })

        expect(decision).toBe('checking')
        expect(mountShellSpy).not.toHaveBeenCalled()
        expect(root.findAll((el) => el.className.includes('vf-sidebar'))).toHaveLength(0)
        expect(root.findAll((el) => el.className.includes('vf-topbar'))).toHaveLength(0)
        expect(root.findAll((el) => el.className.includes('vf-cmd-palette'))).toHaveLength(0)
        expect(root.findAll((el) => el.className.includes('vf-auth-checking-page'))).toHaveLength(1)
        expect(root.textContent).toContain('Checking your workspace session')
      }
    })
  })

  it('NEVER mounts app shell for unauthenticated users across protected routes (including /review?pr=...) and renders full-page login preserving next', async () => {
    await withFakeDom(async ({ root }) => {
      setCachedAuthUser(null, true)
      const routeLoader = createAsyncRouteLoader()
      const mountShellSpy = vi.fn((_r: HTMLElement, _opts: MountAppShellOptions) => () => {})
      const loadRouteSpy = vi.fn(async () => () => undefined)
      const mockProvidersFetch: typeof fetch = async () =>
        new Response(JSON.stringify({ github: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const targets = [
        '/review',
        '/review?pr=https%3A%2F%2Fgithub.com%2Fveriforgeai%2Fveriforge%2Fpull%2F107',
        '/dashboard',
        '/triage',
        '/verify',
        '/secure',
        '/workspace',
        '/settings',
        '/settings/billing',
      ]

      for (const target of targets) {
        const pathname = target.split('?')[0]!
        const route = resolveAppRoute(pathname)
        const { token } = routeLoader.beginNavigation()

        const decision = mountProtectedShellRoute({
          root: root as unknown as HTMLElement,
          route,
          currentTarget: target,
          token,
          routeLoader,
          onNavigate: () => {},
          onSignOut: () => {},
          onAuthenticated: () => {},
          loadShellRouteModule: loadRouteSpy,
          loadAuthPageModule: async () => ({
            mountAuthPage: (r, opts) =>
              mountAuthPage(r, { ...opts, fetchImpl: mockProvidersFetch, probeHealth: false }),
          }),
          mountShell: mountShellSpy,
        })

        expect(decision).toBe('auth-page')
        await flushMicrotasks()

        expect(mountShellSpy).not.toHaveBeenCalled()
        expect(loadRouteSpy).not.toHaveBeenCalled()
        expect(root.findAll((el) => el.className.includes('vf-sidebar'))).toHaveLength(0)
        expect(root.findAll((el) => el.className.includes('vf-topbar'))).toHaveLength(0)
        expect(root.findAll((el) => el.className.includes('vf-cmd-palette'))).toHaveLength(0)
        expect(root.findAll((el) => el.className.includes('vf-auth-root'))).toHaveLength(1)

        const notice = root.findAll((el) => el.className.includes('vf-auth-notice'))[0]!
        expect(notice.hidden).toBe(false)
        expect(notice.textContent).toMatch(/^Sign in to open .+\.$/)

        const ghLink = root.findAll((el) => el.dataset.authProvider === 'github')[0]!
        expect(ghLink.href).toBe(
          `/v1/auth/github/start?plan=free&next=${encodeURIComponent(target)}`,
        )

        if (target !== '/dashboard') {
          const nextHint = root.findAll((el) => el.className.includes('vf-auth-next-hint'))[0]!
          expect(nextHint.hidden).toBe(false)
          expect(nextHint.textContent).toContain(target)
        }
      }

      routeLoader.beginNavigation()
    })
  })

  it('mounts app shell and loads route module once authenticated', async () => {
    await withFakeDom(async ({ root }) => {
      setCachedAuthUser(SAMPLE_USER, true)
      const routeLoader = createAsyncRouteLoader()
      const { token } = routeLoader.beginNavigation()
      let shellMountedRoute: ShellRoute | undefined
      let routeLoaded = false
      let shellCleanedUp = false

      const decision = mountProtectedShellRoute({
        root: root as unknown as HTMLElement,
        route: resolveAppRoute('/review'),
        currentTarget: '/review?pr=https://github.com/veriforgeai/veriforge/pull/107',
        token,
        routeLoader,
        onNavigate: () => {},
        onSignOut: () => {},
        onAuthenticated: () => {},
        loadShellRouteModule: async () => () => {
          routeLoaded = true
          return undefined
        },
        mountShell: (_r, opts) => {
          shellMountedRoute = opts.route
          opts.mountContent(root as unknown as HTMLElement)
          return () => {
            shellCleanedUp = true
          }
        },
      })

      expect(decision).toBe('shell')
      await flushMicrotasks()
      expect(shellMountedRoute).toEqual({ page: 'review' })
      expect(routeLoaded).toBe(true)

      routeLoader.beginNavigation()
      expect(shellCleanedUp).toBe(true)
    })
  })

  it('clears session reviews and onboarding storage on logout, failed logout, and account deletion', async () => {
    await withFakeDom(async ({ sessionStorage, localStorage }) => {
      // 1. Seed signed-in user state in sessionStorage & localStorage
      setCachedAuthUser(SAMPLE_USER, true, true)
      upsertSessionReview(SAMPLE_REVIEW_ENTRY)
      sessionStorage.setItem(SESSION_REVIEWS_STORAGE_KEY, JSON.stringify([SAMPLE_REVIEW_ENTRY]))
      markOnboardingMilestone('edgeVerified')

      const userKey = getSessionReviewsStorageKey(SAMPLE_USER.id)
      expect(sessionStorage.getItem(userKey)).not.toBeNull()
      expect(localStorage.getItem(ONBOARDING_STORAGE_KEY)).not.toBeNull()

      // Logout via logoutAccount() clears everything
      const okLogoutFetch: typeof fetch = async () =>
        new Response(JSON.stringify({ ok: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      await logoutAccount({ fetchImpl: okLogoutFetch })
      expect(sessionStorage.getItem(userKey)).toBeNull()
      expect(sessionStorage.getItem(SESSION_REVIEWS_STORAGE_KEY)).toBeNull()
      expect(localStorage.getItem(ONBOARDING_STORAGE_KEY)).toBeNull()
      expect(loadSessionReviews(undefined, SAMPLE_USER.id)).toEqual([])
      expect(loadOnboardingState().edgeVerified).toBe(false)

      // 2. Seed again and verify performSignOut clears even when logout network request fails
      setCachedAuthUser(SAMPLE_USER, true, true)
      upsertSessionReview(SAMPLE_REVIEW_ENTRY)
      markOnboardingMilestone('reviewCompleted')
      const navigated: string[] = []
      await performSignOut({
        logoutImpl: async () => {
          throw new Error('network down')
        },
        onNavigate: (path) => navigated.push(path),
      })
      expect(navigated).toEqual(['/login'])
      expect(getCachedAuthUser()).toBeNull()
      expect(sessionStorage.getItem(userKey)).toBeNull()
      expect(localStorage.getItem(ONBOARDING_STORAGE_KEY)).toBeNull()
      expect(loadSessionReviews(undefined, SAMPLE_USER.id)).toEqual([])
      expect(loadOnboardingState().reviewCompleted).toBe(false)

      // 2b. Verify performSignOut clears cached auth user & storage even when custom logoutImpl resolves without clearing cache
      setCachedAuthUser(SAMPLE_USER, true, true)
      upsertSessionReview(SAMPLE_REVIEW_ENTRY)
      markOnboardingMilestone('githubAppOrCliOpened')
      await performSignOut({
        logoutImpl: async () => ({ ok: true }),
        onNavigate: () => {},
      })
      expect(getCachedAuthUser()).toBeNull()
      expect(sessionStorage.getItem(userKey)).toBeNull()
      expect(localStorage.getItem(ONBOARDING_STORAGE_KEY)).toBeNull()

      // 3. Seed again and verify deleteAccount() clears everything
      setCachedAuthUser(SAMPLE_USER, true, true)
      upsertSessionReview(SAMPLE_REVIEW_ENTRY)
      markOnboardingMilestone('securityOrSandboxRun')
      const okDeleteFetch: typeof fetch = async () =>
        new Response(JSON.stringify({ deleted: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      await deleteAccount(SAMPLE_USER.email, { fetchImpl: okDeleteFetch })
      expect(sessionStorage.getItem(userKey)).toBeNull()
      expect(sessionStorage.getItem(SESSION_REVIEWS_STORAGE_KEY)).toBeNull()
      expect(localStorage.getItem(ONBOARDING_STORAGE_KEY)).toBeNull()
      expect(loadSessionReviews(undefined, SAMPLE_USER.id)).toEqual([])
      expect(loadOnboardingState().securityOrSandboxRun).toBe(false)
    })
  })
})
