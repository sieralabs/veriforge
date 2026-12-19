/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it } from 'vitest'
import { resetAuthClientState, type AuthUser } from './auth-client'
import {
  mountAuthGate,
  mountAuthPage,
  mountForgotPasswordPage,
  mountResetPasswordPage,
  validateAuthForm,
} from './auth-page'

const authCss = readFileSync(new URL('./styles/auth.css', import.meta.url), 'utf-8')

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

type Listener = (event: FakeEvent) => void

function makeEvent(type: string): FakeEvent {
  const evt: FakeEvent = {
    type,
    button: 0,
    metaKey: false,
    ctrlKey: false,
    shiftKey: false,
    altKey: false,
    defaultPrevented: false,
    preventDefault() {
      evt.defaultPrevented = true
    },
  }
  return evt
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
  private listeners = new Map<string, Set<Listener>>()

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
      if (typeof n === 'string') this.children.push(new StubText(n))
      else this.children.push(n)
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

  addEventListener(type: string, listener: Listener, opts?: { signal?: AbortSignal }): void {
    if (opts?.signal?.aborted) return
    let set = this.listeners.get(type)
    if (!set) {
      set = new Set()
      this.listeners.set(type, set)
    }
    set.add(listener)
    opts?.signal?.addEventListener('abort', () => set?.delete(listener))
  }

  dispatch(type: string): FakeEvent {
    const evt = makeEvent(type)
    for (const listener of this.listeners.get(type) ?? []) {
      listener(evt)
    }
    return evt
  }

  click(): FakeEvent {
    return this.dispatch('click')
  }

  submit(): FakeEvent {
    return this.dispatch('submit')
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

async function withFakeDom<T>(fn: (root: StubEl) => Promise<T> | T): Promise<T> {
  const origDoc = globalThis.document
  const origWin = globalThis.window

  const fakeDoc = {
    title: '',
    activeElement: null,
    createElement: (tag: string) => new StubEl(tag),
    createElementNS: (_ns: string, tag: string) => new StubEl(tag),
    createTextNode: (text: string) => new StubText(text),
  }

  const fakeWin = {
    location: { search: '', pathname: '/login', origin: 'https://veriforge.sieralabs.com' },
    history: { replaceState: () => {} },
    addEventListener: () => {},
    sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  }

  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  ;(globalThis as unknown as { window: unknown }).window = fakeWin

  const root = new StubEl('div')
  try {
    return await fn(root)
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = origDoc
    ;(globalThis as unknown as { window: unknown }).window = origWin
  }
}

function flushMicrotasks(): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, 10))
}

afterEach(() => {
  resetAuthClientState()
})

describe('auth-page validation, rendering, and submission', () => {
  it('validates email format and password minimum length on signup', () => {
    expect(validateAuthForm('signup', { email: 'not-an-email', password: 'password123' })).toEqual({
      ok: false,
      error: 'Enter a valid email address.',
    })
    expect(validateAuthForm('signup', { email: 'ada@dev.io', password: 'short' })).toEqual({
      ok: false,
      error: 'Password must be at least 8 characters long.',
    })
    expect(validateAuthForm('login', { email: 'Ada@Dev.IO', password: 'pw' })).toEqual({
      ok: true,
      email: 'ada@dev.io',
      password: 'pw',
    })
  })

  it('pre-selects ?plan=pro on /signup, submits to /v1/auth/signup, and redirects to safe ?next=', async () => {
    await withFakeDom(async (root) => {
      const capturedBodies: string[] = []
      const authDone: Array<{ user: AuthUser; next: string }> = []
      const fetchMock: typeof fetch = async (input, init) => {
        if (String(input) === '/v1/auth/signup') {
          capturedBodies.push(String(init?.body ?? ''))
          return new Response(
            JSON.stringify({
              user: {
                id: 'usr_1',
                email: 'ada@veriforge.dev',
                display_name: 'Ada Lovelace',
                workspace_slug: 'ada-lovelace',
                plan: 'pro',
                created_at: '2026-12-17T10:00:00Z',
              },
            }),
            { status: 201, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'signup',
        search: '?plan=pro&next=%2Fworkspace',
        probeHealth: false,
        fetchImpl: fetchMock,
        onAuthenticated: (user, next) => authDone.push({ user, next }),
      })

      const proBtn = root.findAll((el) => el.dataset.planOption === 'pro')[0]!
      expect(proBtn.getAttribute('aria-checked')).toBe('true')

      const nameInput = root.findAll((el) => el.id === 'vf-auth-display-name')[0]!
      const emailInput = root.findAll((el) => el.id === 'vf-auth-email')[0]!
      const passInput = root.findAll((el) => el.id === 'vf-auth-password')[0]!
      const form = root.findAll((el) => el.tagName === 'FORM')[0]!

      nameInput.value = 'Ada Lovelace'
      emailInput.value = 'ada@veriforge.dev'
      passInput.value = 'supersecure123'
      form.submit()

      await flushMicrotasks()

      expect(capturedBodies).toHaveLength(1)
      expect(JSON.parse(capturedBodies[0]!)).toEqual({
        email: 'ada@veriforge.dev',
        password: 'supersecure123',
        display_name: 'Ada Lovelace',
        plan: 'pro',
      })
      expect(authDone).toHaveLength(1)
      expect(authDone[0]!.next).toBe('/workspace')

      cleanup()
    })
  })

  it('rejects evil ?next= redirects and renders 401/409 errors safely without XSS', async () => {
    await withFakeDom(async (root) => {
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify({ error: '<img src=x onerror=alert(1)> Wrong password' }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'login',
        search: '?next=https://evil.com/steal',
        probeHealth: false,
        fetchImpl: fetchMock,
      })

      // Unsafe next falls back to /dashboard so no external next hint is rendered
      const nextHint = root.findAll((el) => el.className.includes('vf-auth-next-hint'))[0]!
      expect(nextHint.hidden).toBe(true)

      const emailInput = root.findAll((el) => el.id === 'vf-auth-email')[0]!
      const passInput = root.findAll((el) => el.id === 'vf-auth-password')[0]!
      const form = root.findAll((el) => el.tagName === 'FORM')[0]!

      emailInput.value = 'ada@veriforge.dev'
      passInput.value = 'wrongpass'
      form.submit()

      await flushMicrotasks()

      const errBanner = root.findAll((el) => el.className.includes('vf-auth-error'))[0]!
      expect(errBanner.hidden).toBe(false)
      expect(errBanner.textContent).toBe('<img src=x onerror=alert(1)> Wrong password')
      // Ensure NO injected IMG child element exists (strict textContent safety)
      expect(errBanner.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)

      cleanup()
    })
  })

  it('supports explicit next (preserving query params like /review?pr=...) and notice banner on full-page mountAuthPage', async () => {
    await withFakeDom(async (root) => {
      const target = '/review?pr=https%3A%2F%2Fgithub.com%2Fveriforgeai%2Fveriforge%2Fpull%2F107'
      let authedTarget = ''
      const mockFetch: typeof fetch = async (input) => {
        if (String(input) === '/v1/auth/providers') {
          return new Response(JSON.stringify({ github: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response(
          JSON.stringify({
            user: {
              id: 'usr_next_1',
              email: 'ada@veriforge.dev',
              display_name: 'Ada Lovelace',
              workspace_slug: 'ada',
              plan: 'free',
              created_at: '2026-12-17T10:00:00Z',
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }

      const cleanup = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'login',
        next: target,
        notice: 'Sign in to open PR Review.',
        probeHealth: false,
        fetchImpl: mockFetch,
        onAuthenticated: (_user, nextPath) => {
          authedTarget = nextPath
        },
      })

      const noticeEl = root.findAll((el) => el.className.includes('vf-auth-notice'))[0]!
      expect(noticeEl.hidden).toBe(false)
      expect(noticeEl.textContent).toBe('Sign in to open PR Review.')

      const nextHint = root.findAll((el) => el.className.includes('vf-auth-next-hint'))[0]!
      expect(nextHint.hidden).toBe(false)
      expect(nextHint.textContent).toContain(target)

      const ghLink = root.findAll((el) => el.dataset.authProvider === 'github')[0]!
      expect(ghLink.href).toBe(`/v1/auth/github/start?plan=free&next=${encodeURIComponent(target)}`)

      // Card footer links to /docs instead of a circular /review link
      const footerLinks = root
        .findAll((el) => el.className.includes('vf-auth-card-footer'))[0]!
        .findAll((el) => el.tagName === 'A')
      expect(footerLinks.map((a) => a.href)).toEqual(['/docs', '/'])

      const emailInput = root.findAll((el) => el.id === 'vf-auth-email')[0]!
      const pwInput = root.findAll((el) => el.id === 'vf-auth-password')[0]!
      const form = root.findAll((el) => el.tagName === 'FORM')[0]!
      emailInput.value = 'ada@veriforge.dev'
      pwInput.value = 'supersecret123'
      form.submit()
      await flushMicrotasks()

      expect(authedTarget).toBe(target)
      cleanup()
    })
  })

  it('renders protected route Auth Gate with safe login/signup ?next= links and public PLG link', async () => {
    await withFakeDom((root) => {
      const navigated: string[] = []
      const cleanup = mountAuthGate(root as unknown as HTMLElement, {
        targetPath: '/verify',
        routeTitle: 'Verify Code',
        onNavigate: (p) => navigated.push(p),
      })

      const links = root.findAll((el) => el.tagName === 'A')
      const hrefs = links.map((a) => a.href)
      expect(hrefs).toContain('/v1/auth/github/start?plan=free&next=%2Fverify')
      expect(hrefs).toContain('/login?next=%2Fverify')
      expect(hrefs).toContain('/signup?plan=free&next=%2Fverify')
      expect(hrefs).toContain('/review')

      const githubLink = links.find((a) => a.dataset.authProvider === 'github')!
      expect(githubLink.textContent).toContain('Continue with GitHub')
      expect(githubLink.findAll((el) => el.tagName === 'SVG')).toHaveLength(1)
      // Clicking Continue with GitHub uses direct browser navigation, not SPA intercept
      githubLink.click()
      expect(navigated).toEqual([])

      const signInLink = links.find((a) => a.href === '/login?next=%2Fverify')!
      signInLink.click()
      expect(navigated).toEqual(['/login?next=%2Fverify'])

      cleanup()
    })
  })

  it('renders Continue with GitHub on /login and /signup, updates href on plan selection, and shows OAuth ?error= safely', async () => {
    await withFakeDom(async (root) => {
      const providersEnabledFetch: typeof fetch = async (input) => {
        if (String(input) === '/v1/auth/providers') {
          return new Response(JSON.stringify({ github: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'signup',
        search: '?plan=pro&next=%2Fworkspace&error=github_cancelled',
        probeHealth: false,
        fetchImpl: providersEnabledFetch,
      })

      const ghBtn = root.findAll((el) => el.dataset.authProvider === 'github')[0]!
      expect(ghBtn.textContent).toContain('Continue with GitHub')
      expect(ghBtn.findAll((el) => el.tagName === 'SVG')).toHaveLength(1)
      expect(ghBtn.href).toBe('/v1/auth/github/start?plan=pro&next=%2Fworkspace')

      const divider = root.findAll((el) => el.className.includes('vf-auth-divider'))[0]!
      expect(divider.textContent).toContain('or continue with email')

      const errBanner = root.findAll((el) => el.className.includes('vf-auth-error'))[0]!
      expect(errBanner.hidden).toBe(false)
      expect(errBanner.textContent).toBe(
        'GitHub sign-in was cancelled. You can try again or continue with email.',
      )
      expect(errBanner.findAll((el) => el.tagName === 'IMG' || el.tagName === 'SCRIPT')).toHaveLength(0)

      // Switching plan tier dynamically updates the GitHub OAuth start href
      const teamBtn = root.findAll((el) => el.dataset.planOption === 'team')[0]!
      teamBtn.click()
      expect(ghBtn.href).toBe('/v1/auth/github/start?plan=team&next=%2Fworkspace')

      const freeBtn = root.findAll((el) => el.dataset.planOption === 'free')[0]!
      freeBtn.click()
      expect(ghBtn.href).toBe('/v1/auth/github/start?plan=free&next=%2Fworkspace')

      await flushMicrotasks()
      expect(ghBtn.getAttribute('aria-disabled')).toBeNull()
      const ghNote = root.findAll((el) => el.className.includes('vf-auth-github-note'))[0]!
      expect(ghNote.hidden).toBe(true)

      cleanup()
    })
  })

  it('gracefully disables Continue with GitHub and shows helper note when /v1/auth/providers returns { github: false }', async () => {
    await withFakeDom(async (root) => {
      const providersDisabledFetch: typeof fetch = async (input) => {
        if (String(input) === '/v1/auth/providers') {
          return new Response(JSON.stringify({ github: false }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'login',
        search: '?error=%3Cimg%20src%3Dx%20onerror%3Dalert(1)%3E',
        probeHealth: false,
        fetchImpl: providersDisabledFetch,
      })

      // Unknown / injected error code maps safely to fixed fallback string
      const errBanner = root.findAll((el) => el.className.includes('vf-auth-error'))[0]!
      expect(errBanner.hidden).toBe(false)
      expect(errBanner.textContent).toBe('GitHub sign-in could not be completed. Please try again.')

      // Immediately visible for zero layout shift
      const ghBtn = root.findAll((el) => el.dataset.authProvider === 'github')[0]!
      expect(ghBtn.hidden).toBe(false)

      await flushMicrotasks()
      expect(ghBtn.getAttribute('aria-disabled')).toBe('true')
      expect(ghBtn.classList.contains('is-disabled')).toBe(true)
      const ghNote = root.findAll((el) => el.className.includes('vf-auth-github-note'))[0]!
      expect(ghNote.hidden).toBe(false)

      const clickEvt = ghBtn.click()
      expect(clickEvt.defaultPrevented).toBe(true)

      cleanup()
    })
  })

  it('enforces [hidden] display:none !important, compact above-the-fold framing, emerald ambient glow, and :focus-visible outlines in auth.css', () => {
    expect(authCss).toContain('.vf-auth-root [hidden]')
    expect(authCss).toContain('.vf-auth-gate-wrap [hidden]')
    expect(authCss).toContain('.vf-user-dash [hidden]')
    expect(authCss).toContain('.vf-auth-github-btn')
    expect(authCss).toContain('.vf-auth-divider')
    expect(authCss).toContain('.vf-avatar-img')
    expect(authCss).toContain('.vf-auth-github-btn:focus-visible')
    expect(authCss).toContain('display: none !important;')
    expect(authCss).toContain(':focus-visible')
    expect(authCss).not.toContain('outline: none')
    expect(authCss).toMatch(/\.vf-auth-main\s*\{[^}]*radial-gradient\([^)]*rgba\(52, 211, 153,/s)
    expect(authCss).toMatch(/\.vf-auth-card\s*\{[^}]*padding:\s*20px 24px;[^}]*gap:\s*12px;/s)
    expect(authCss).toMatch(/\.vf-auth-form\s*\{[^}]*gap:\s*11px;/s)
    expect(authCss).toContain('.vf-auth-brand-badge')
  })

  it('renders the Veriforge brand logo inside the auth card and avoids contradictory no-account wording on the auth gate', async () => {
    await withFakeDom(async (root) => {
      const cleanupAuth = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'login',
        notice: 'Sign in to open PR Review.',
        probeHealth: false,
        fetchImpl: async () =>
          new Response(JSON.stringify({ github: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
      })

      const brandBadge = root.findAll((el) => el.className.includes('vf-auth-brand-badge'))[0]!
      expect(brandBadge).toBeDefined()
      expect(brandBadge.textContent).toContain('Veriforge')
      expect(brandBadge.findAll((el) => el.tagName === 'SVG')).toHaveLength(1)

      const submitBtn = root.findAll((el) => el.className.includes('vf-auth-submit'))[0]!
      expect(submitBtn.textContent).toBe('Sign In')
      cleanupAuth()

      const cleanupGate = mountAuthGate(root as unknown as HTMLElement, {
        targetPath: '/review',
        routeTitle: 'PR Review',
      })
      const gateText = root.textContent.toLowerCase()
      expect(gateText).not.toContain('without an account')
      expect(gateText).not.toContain('zero signup')
      cleanupGate()
    })
  })


  it('renders Forgot password? link on /login and hides it in /signup mode', async () => {
    await withFakeDom(async (root) => {
      const navigated: string[] = []
      const providersFetch: typeof fetch = async () =>
        new Response(JSON.stringify({ github: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountAuthPage(root as unknown as HTMLElement, {
        mode: 'login',
        probeHealth: false,
        fetchImpl: providersFetch,
        onNavigate: (path) => navigated.push(path),
      })

      const forgotLink = root.findAll((el) => el.dataset.authAction === 'forgot-password')[0]!
      expect(forgotLink).toBeDefined()
      expect(forgotLink.hidden).toBe(false)
      expect(forgotLink.href).toBe('/forgot-password')

      forgotLink.click()
      expect(navigated).toEqual(['/forgot-password'])

      const signupTab = root.findAll((el) => el.dataset.authMode === 'signup')[0]!
      signupTab.click()
      expect(forgotLink.hidden).toBe(true)

      cleanup()
    })
  })

  it('renders /forgot-password, validates email, and shows neutral reset confirmation', async () => {
    await withFakeDom(async (root) => {
      const navigated: string[] = []
      let seenBody: Record<string, unknown> | undefined
      const mockFetch: typeof fetch = async (input, init) => {
        expect(String(input)).toBe('/v1/auth/password-reset/request')
        expect(init?.method).toBe('POST')
        seenBody = JSON.parse(String(init?.body)) as Record<string, unknown>
        return new Response(
          JSON.stringify({
            ok: true,
            message: 'If an account matches that email, a reset link has been sent.',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }

      const cleanup = mountForgotPasswordPage(root as unknown as HTMLElement, {
        probeHealth: false,
        fetchImpl: mockFetch,
        onNavigate: (path) => navigated.push(path),
      })

      const form = root.findAll((el) => el.tagName === 'FORM')[0]!
      const emailInput = root.findAll((el) => el.id === 'vf-forgot-email')[0]!
      const errBanner = root.findAll((el) => el.className.includes('vf-auth-error'))[0]!
      const okBanner = root.findAll((el) => el.className.includes('vf-auth-success'))[0]!

      // Invalid email shows validation error without hitting network
      emailInput.value = 'invalid'
      form.submit()
      expect(errBanner.hidden).toBe(false)
      expect(seenBody).toBeUndefined()

      // Valid email submits and displays neutral confirmation
      emailInput.value = '  Ada@Veriforge.dev '
      form.submit()
      await flushMicrotasks()

      expect(seenBody).toEqual({ email: 'ada@veriforge.dev' })
      expect(errBanner.hidden).toBe(true)
      expect(okBanner.hidden).toBe(false)
      expect(okBanner.textContent).toContain('If an account matches that email')

      const returnLink = root.findAll((el) => el.tagName === 'A' && el.textContent === 'Return to Sign In')[0]!
      returnLink.click()
      expect(navigated).toEqual(['/login'])

      cleanup()
    })
  })

  it('/reset-password reads ?token=, immediately scrubs it from browser URL, validates passwords, and confirms reset', async () => {
    await withFakeDom(async (root) => {
      const replaceCalls: string[] = []
      const win = globalThis.window as unknown as {
        location: { search: string; pathname: string; hash?: string }
        history: { replaceState: (_s: unknown, _t: string, url: string) => void }
      }
      win.location.pathname = '/reset-password'
      win.location.search = '?token=secret-reset-token-123&source=email'
      win.location.hash = ''
      win.history.replaceState = (_s, _t, url) => {
        replaceCalls.push(url)
        const parsed = new URL(url, 'https://veriforge.sieralabs.com')
        win.location.pathname = parsed.pathname
        win.location.search = parsed.search
        win.location.hash = parsed.hash
      }

      const navigated: string[] = []
      let confirmBody: Record<string, unknown> | undefined
      const mockFetch: typeof fetch = async (input, init) => {
        expect(String(input)).toBe('/v1/auth/password-reset/confirm')
        expect(init?.method).toBe('POST')
        confirmBody = JSON.parse(String(init?.body)) as Record<string, unknown>
        return new Response(JSON.stringify({ ok: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }

      const cleanup = mountResetPasswordPage(root as unknown as HTMLElement, {
        probeHealth: false,
        fetchImpl: mockFetch,
        onNavigate: (path) => navigated.push(path),
      })

      // Token must be scrubbed immediately from browser URL bar while preserving other query params
      expect(replaceCalls).toEqual(['/reset-password?source=email'])
      expect(win.location.search).toBe('?source=email')

      const tokenField = root.findAll((el) => el.id === 'vf-reset-token')[0]!
      expect(tokenField).toBeDefined()
      const tokenPill = root.findAll((el) => el.className.includes('vf-auth-token-pill'))[0]!
      expect(tokenPill.hidden).toBe(false)

      const form = root.findAll((el) => el.tagName === 'FORM')[0]!
      const newPw = root.findAll((el) => el.id === 'vf-reset-new-password')[0]!
      const confirmPw = root.findAll((el) => el.id === 'vf-reset-confirm-password')[0]!
      const errBanner = root.findAll((el) => el.className.includes('vf-auth-error'))[0]!
      const okBanner = root.findAll((el) => el.className.includes('vf-auth-success'))[0]!

      // Short password blocked client-side
      newPw.value = 'short'
      confirmPw.value = 'short'
      form.submit()
      expect(errBanner.hidden).toBe(false)
      expect(errBanner.textContent).toMatch(/at least 8/i)
      expect(confirmBody).toBeUndefined()

      // Mismatch blocked client-side
      newPw.value = 'strong-password-1'
      confirmPw.value = 'strong-password-2'
      form.submit()
      expect(errBanner.hidden).toBe(false)
      expect(errBanner.textContent).toMatch(/do not match/i)
      expect(confirmBody).toBeUndefined()

      // Matching strong password submits with in-memory token
      confirmPw.value = 'strong-password-1'
      form.submit()
      await flushMicrotasks()

      expect(confirmBody).toEqual({
        token: 'secret-reset-token-123',
        new_password: 'strong-password-1',
      })
      expect(errBanner.hidden).toBe(true)
      expect(okBanner.hidden).toBe(false)
      expect(form.hidden).toBe(true)
      expect(newPw.value).toBe('')
      expect(confirmPw.value).toBe('')

      const signInBtn = root.findAll((el) => el.tagName === 'A' && el.textContent === 'Sign In with New Password')[0]!
      signInBtn.click()
      expect(navigated).toEqual(['/login'])

      cleanup()
    })
  })

  it('/reset-password shows manual token input when no ?token= query param is present', async () => {
    await withFakeDom(async (root) => {
      let confirmBody: Record<string, unknown> | undefined
      const mockFetch: typeof fetch = async (_input, init) => {
        confirmBody = JSON.parse(String(init?.body)) as Record<string, unknown>
        return new Response(JSON.stringify({ ok: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }

      const cleanup = mountResetPasswordPage(root as unknown as HTMLElement, {
        search: '',
        probeHealth: false,
        fetchImpl: mockFetch,
      })

      const tokenPill = root.findAll((el) => el.className.includes('vf-auth-token-pill'))[0]!
      expect(tokenPill.hidden).toBe(true)

      const form = root.findAll((el) => el.tagName === 'FORM')[0]!
      const tokenInput = root.findAll((el) => el.id === 'vf-reset-token')[0]!
      const newPw = root.findAll((el) => el.id === 'vf-reset-new-password')[0]!
      const confirmPw = root.findAll((el) => el.id === 'vf-reset-confirm-password')[0]!
      const errBanner = root.findAll((el) => el.className.includes('vf-auth-error'))[0]!

      // Missing token shows inline error
      newPw.value = 'manual-pass-1234'
      confirmPw.value = 'manual-pass-1234'
      form.submit()
      expect(errBanner.hidden).toBe(false)
      expect(confirmBody).toBeUndefined()

      // Filling token succeeds
      tokenInput.value = 'manual-tok-xyz'
      form.submit()
      await flushMicrotasks()

      expect(confirmBody).toEqual({
        token: 'manual-tok-xyz',
        new_password: 'manual-pass-1234',
      })
      cleanup()
    })
  })
})
