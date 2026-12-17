/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it } from 'vitest'
import {
  getCachedAuthUser,
  getCachedHasPassword,
  resetAuthClientState,
  setCachedAuthUser,
  type AuthUser,
} from './auth-client'
import { probeServiceHealth } from './health'
import { emailsMatchForDeletion, mountSettingsPage } from './settings-page'

const settingsCss = readFileSync(new URL('./styles/settings.css', import.meta.url), 'utf-8')

type FakeEvent = {
  type: string
  defaultPrevented: boolean
  preventDefault: () => void
}

type Listener = (event: FakeEvent) => void

function makeEvent(type: string): FakeEvent {
  const evt: FakeEvent = {
    type,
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
  download = ''
  htmlFor = ''
  placeholder = ''
  autocomplete = ''
  value = ''
  target = ''
  rel = ''
  hidden = false
  disabled = false
  required = false
  checked = false
  selected = false
  maxLength = 0
  noValidate = false
  style: Record<string, string> = {}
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

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, value)
    if (name === 'class') this.className = value
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  removeAttribute(name: string): void {
    this.attributes.delete(name)
  }

  append(...nodes: Array<StubEl | StubText | string>): void {
    for (const node of nodes) {
      this.children.push(typeof node === 'string' ? new StubText(node) : node)
    }
  }

  appendChild(node: StubEl | StubText): StubEl | StubText {
    this.children.push(node)
    return node
  }

  replaceChildren(...nodes: Array<StubEl | StubText | string>): void {
    this._text = ''
    this.children = []
    this.append(...nodes)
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

  const fakeBody = new StubEl('body')
  const fakeDoc = {
    title: '',
    body: fakeBody,
    createElement: (tag: string) => new StubEl(tag),
    createTextNode: (text: string) => new StubText(text),
    getElementById: () => null,
  }

  const fakeWin = {
    location: {
      pathname: '/settings',
      search: '',
      origin: 'https://veriforge.sieralabs.com',
      assign: () => {},
    },
    setTimeout: (cb: () => void, ms?: number) => setTimeout(cb, ms),
    clearTimeout: (id: ReturnType<typeof setTimeout>) => clearTimeout(id),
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
  return new Promise((resolve) => setTimeout(resolve, 15))
}

afterEach(() => {
  resetAuthClientState()
})

describe('settings-page health probe & capability matrix', () => {
  it('returns ok state when /healthz responds 200 with service name', async () => {
    const mockFetch = (async () =>
      new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })) as typeof fetch

    const result = await probeServiceHealth(mockFetch)
    expect(result.kind).toBe('ok')
    if (result.kind === 'ok') {
      expect(result.service).toBe('dashboard')
    }
  })

  it('returns error state when /healthz responds non-200 or throws', async () => {
    const statusFetch = (async () => new Response('down', { status: 503 })) as typeof fetch
    const statusResult = await probeServiceHealth(statusFetch)
    expect(statusResult.kind).toBe('error')
    if (statusResult.kind === 'error') {
      expect(statusResult.message).toContain('503')
    }

    const throwingFetch = (async () => {
      throw new Error('network offline')
    }) as typeof fetch
    const throwResult = await probeServiceHealth(throwingFetch)
    expect(throwResult.kind).toBe('error')
    if (throwResult.kind === 'error') {
      expect(throwResult.message).toBe('network offline')
    }
  })

  it('reports timeout when response body stalls after 200 headers', async () => {
    const stalledBodyFetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      const signal = init?.signal
      return {
        ok: true,
        status: 200,
        json: () =>
          new Promise((_resolve, reject) => {
            signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), {
              once: true,
            })
          }),
      } as unknown as Response
    }) as typeof fetch

    const result = await probeServiceHealth(stalledBodyFetch, undefined, 25)
    expect(result.kind).toBe('error')
    if (result.kind === 'error') {
      expect(result.message).toMatch(/timed out/i)
    }
  })

  it('omits stale Service Health & Capabilities sections and purges all raw API/developer jargon', async () => {
    await withFakeDom(async (root) => {
      const ghUser: AuthUser = {
        id: 'usr_clean',
        email: 'sieralabs@gmail.com',
        display_name: 'Siera Lab',
        workspace_slug: 'sieralab-080b',
        plan: 'free',
        created_at: '2026-12-01T00:00:00Z',
        github_login: 'sieralab',
        auth_provider: 'github',
      }
      setCachedAuthUser(ghUser, true, false)

      const mockFetch: typeof fetch = async () =>
        new Response(
          JSON.stringify({
            user: ghUser,
            summary: {
              total_reviews: 0,
              completed_reviews: 0,
              total_findings: 0,
              high_critical_findings: 0,
              repositories_count: 0,
            },
            reviews: [],
            repositories: [],
            preferences: {
              severity_threshold: 'medium',
              auto_review_prs: true,
              email_digest: false,
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, { fetchImpl: mockFetch })
      await flushMicrotasks()

      // Stale contradictory sections are completely gone
      expect(root.findAll((el) => el.dataset.settingsSection === 'health')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.settingsSection === 'capabilities')).toHaveLength(0)

      const text = root.textContent
      // Zero stale / internal jargon strings
      expect(text).not.toContain('Service Health & Quotas')
      expect(text).not.toContain('Live Capabilities & Scope')
      expect(text).not.toContain('GET /healthz')
      expect(text).not.toContain('stateless today')
      expect(text).not.toContain('Not available')
      expect(text).not.toContain('Tenant Isolated')
      expect(text).not.toContain('Edge OK')
      expect(text).not.toContain('Workspace tenant:')
      expect(text).not.toContain('Endpoint: GET /v1/me/account/export')
      expect(text).not.toContain('Webhook: POST /v1/webhooks/github-app')
      expect(text).not.toContain('JSON Snapshot')
      expect(text).not.toContain('GitHub-only (no password set)')
      expect(text).not.toContain('Open access pricing')

      // Clean human SaaS copy
      expect(text).toContain('Connected with GitHub (@sieralab)')
      expect(text).toContain('No password set')
      expect(text).toContain('Workspace export (JSON)')
      expect(text).toContain('GitHub App integration')
      expect(text).toContain('Install GitHub App ↗')

      // Clean text placeholders on password inputs (never •••••••• dots)
      const currentPw = root.findAll((el) => el.id === 'vf-settings-current-password')[0]!
      const newPw = root.findAll((el) => el.id === 'vf-settings-new-password')[0]!
      const confirmPw = root.findAll((el) => el.id === 'vf-settings-confirm-password')[0]!
      expect(currentPw.placeholder).toBe('Enter your current password')
      expect(newPw.placeholder).toBe('Enter a new password (min. 8 characters)')
      expect(confirmPw.placeholder).toBe('Re-enter your new password')
      expect(currentPw.placeholder).not.toContain('••••')
      expect(newPw.placeholder).not.toContain('••••')
      expect(confirmPw.placeholder).not.toContain('••••')

      cleanup()
    })
  })
})

describe('settings-page account security, export & deletion controls', () => {
  it('renders identity card and updates password when has_password is true', async () => {
    await withFakeDom(async (root) => {
      const emailUser: AuthUser = {
        id: 'usr_pw1',
        email: 'ada@veriforge.dev',
        display_name: 'Ada Lovelace',
        workspace_slug: 'ada-workspace',
        plan: 'pro',
        created_at: '2026-12-01T00:00:00Z',
        auth_provider: 'password',
      }
      setCachedAuthUser(emailUser, true, true)

      let passwordBody: Record<string, unknown> | undefined
      const mockFetch: typeof fetch = async (input, init) => {
        const url = String(input)
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/account/password') {
          expect(init?.method).toBe('POST')
          passwordBody = JSON.parse(String(init?.body)) as Record<string, unknown>
          return new Response(JSON.stringify({ ok: true, revoked_sessions: 3 }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        fetchImpl: mockFetch,
      })

      const identityCard = root.findAll((el) => el.dataset.settingsSection === 'identity')[0]!
      expect(identityCard.textContent).toContain('Ada Lovelace')
      expect(identityCard.textContent).toContain('ada@veriforge.dev')
      expect(identityCard.textContent).toContain('Email & Password')
      expect(identityCard.textContent).toContain('Password configured')

      const pwForm = root.findAll((el) => el.dataset.formKind === 'password-security')[0]!
      const currentPwInput = root.findAll((el) => el.id === 'vf-settings-current-password')[0]!
      const newPwInput = root.findAll((el) => el.id === 'vf-settings-new-password')[0]!
      const confirmPwInput = root.findAll((el) => el.id === 'vf-settings-confirm-password')[0]!
      const pwSubmitBtn = root.findAll((el) => el.dataset.action === 'submit-password')[0]!
      const pwCard = root.findAll((el) => el.dataset.settingsSection === 'password')[0]!
      const pwBanner = pwCard.findAll((el) => el.className.includes('vf-settings-banner'))[0]!

      expect(pwSubmitBtn.textContent).toBe('Update Password')

      // Missing current password is rejected client-side
      newPwInput.value = 'new-password-123'
      confirmPwInput.value = 'new-password-123'
      pwForm.submit()
      expect(pwBanner.hidden).toBe(false)
      expect(pwBanner.textContent).toMatch(/current password/i)
      expect(passwordBody).toBeUndefined()

      // Valid submission succeeds and reports revoked sessions
      currentPwInput.value = 'old-password-123'
      pwForm.submit()
      await flushMicrotasks()

      expect(passwordBody).toEqual({
        current_password: 'old-password-123',
        new_password: 'new-password-123',
      })
      expect(pwBanner.hidden).toBe(false)
      expect(pwBanner.textContent).toContain('Signed out 3 other active sessions')
      expect(currentPwInput.value).toBe('')
      expect(newPwInput.value).toBe('')
      expect(confirmPwInput.value).toBe('')

      cleanup()
    })
  })

  it('adapts password card for GitHub-only users (has_password: false) and sets initial password without current_password', async () => {
    await withFakeDom(async (root) => {
      const ghUser: AuthUser = {
        id: 'usr_gh_only',
        email: 'octo@veriforge.dev',
        display_name: 'Octocat',
        workspace_slug: 'octo-ws',
        plan: 'free',
        created_at: '2026-12-01T00:00:00Z',
        github_login: 'octocat',
        auth_provider: 'github',
      }
      // Deliberately omit cached has_password so settings hydrates it from /v1/auth/me
      setCachedAuthUser(ghUser, true)

      let passwordBody: Record<string, unknown> | undefined
      const mockFetch: typeof fetch = async (input, init) => {
        const url = String(input)
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/auth/me') {
          return new Response(
            JSON.stringify({ authenticated: true, user: ghUser, has_password: false }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url === '/v1/me/account/password') {
          passwordBody = JSON.parse(String(init?.body)) as Record<string, unknown>
          return new Response(JSON.stringify({ ok: true, revoked_sessions: 0 }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        fetchImpl: mockFetch,
      })
      await flushMicrotasks()

      const identityCard = root.findAll((el) => el.dataset.settingsSection === 'identity')[0]!
      expect(identityCard.textContent).toContain('Connected with GitHub (@octocat)')
      expect(identityCard.textContent).toContain('No password set')

      const pwSubmitBtn = root.findAll((el) => el.dataset.action === 'submit-password')[0]!
      expect(pwSubmitBtn.textContent).toBe('Set Password')

      const currentPwField = root.findAll(
        (el) => el.className.includes('vf-settings-field') && el.findAll((c) => c.id === 'vf-settings-current-password').length > 0,
      )[0]!
      expect(currentPwField.hidden).toBe(true)

      const pwForm = root.findAll((el) => el.dataset.formKind === 'password-security')[0]!
      const newPwInput = root.findAll((el) => el.id === 'vf-settings-new-password')[0]!
      const confirmPwInput = root.findAll((el) => el.id === 'vf-settings-confirm-password')[0]!
      newPwInput.value = 'first-password-99'
      confirmPwInput.value = 'first-password-99'
      pwForm.submit()
      await flushMicrotasks()

      expect(passwordBody).toEqual({ new_password: 'first-password-99' })
      expect(getCachedHasPassword()).toBe(true)
      expect(identityCard.textContent).toContain('Password configured')
      expect(pwSubmitBtn.textContent).toBe('Update Password')
      expect(currentPwField.hidden).toBe(false)

      cleanup()
    })
  })

  it('downloads workspace export JSON and shows confirmation status banner', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_exp',
        email: 'export@veriforge.dev',
        display_name: 'Exporter',
        workspace_slug: 'exp-ws',
        plan: 'team',
        created_at: '2026-12-01T00:00:00Z',
      }
      setCachedAuthUser(user, true, true)

      const downloads: Array<{ filename: string; text: string; contentType: string }> = []
      const snapshot = { schema_version: 1, account: { email: user.email }, reviews: [] }
      const mockFetch: typeof fetch = async (input) => {
        const url = String(input)
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/account/export') {
          return new Response(JSON.stringify(snapshot, null, 2), {
            status: 200,
            headers: {
              'Content-Type': 'application/json; charset=utf-8',
              'Content-Disposition': 'attachment; filename="veriforge-account-export.json"',
            },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        fetchImpl: mockFetch,
        triggerDownload: (filename, text, contentType) => {
          downloads.push({ filename, text, contentType })
        },
      })

      const exportBtn = root.findAll((el) => el.dataset.action === 'export-account')[0]!
      const exportCard = root.findAll((el) => el.dataset.settingsSection === 'export')[0]!
      const exportBanner = exportCard.findAll((el) => el.className.includes('vf-settings-banner'))[0]!

      exportBtn.click()
      await flushMicrotasks()

      expect(downloads).toHaveLength(1)
      expect(downloads[0]!.filename).toBe('veriforge-account-export.json')
      expect(JSON.parse(downloads[0]!.text)).toEqual(snapshot)
      expect(exportBanner.hidden).toBe(false)
      expect(exportBanner.textContent).toContain('Downloaded veriforge-account-export.json')

      cleanup()
    })
  })

  it('guards account deletion until exact email matches, calls DELETE /v1/me/account, clears auth state, and redirects to /', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_del_ui',
        email: 'owner@veriforge.dev',
        display_name: 'Owner',
        workspace_slug: 'owner-ws',
        plan: 'pro',
        created_at: '2026-12-01T00:00:00Z',
      }
      setCachedAuthUser(user, true, true)

      const navigated: string[] = []
      let deleteBody: Record<string, unknown> | undefined
      const mockFetch: typeof fetch = async (input, init) => {
        const url = String(input)
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/account') {
          expect(init?.method).toBe('DELETE')
          deleteBody = JSON.parse(String(init?.body)) as Record<string, unknown>
          return new Response(JSON.stringify({ deleted: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        fetchImpl: mockFetch,
        onNavigate: (path) => navigated.push(path),
      })

      const deleteForm = root.findAll((el) => el.dataset.formKind === 'delete-account')[0]!
      const deleteInput = root.findAll((el) => el.id === 'vf-settings-delete-email')[0]!
      const deleteBtn = root.findAll((el) => el.dataset.action === 'delete-account')[0]!
      const dangerCard = root.findAll((el) => el.dataset.settingsSection === 'danger-zone')[0]!
      const dangerBanner = dangerCard.findAll((el) => el.className.includes('vf-settings-banner'))[0]!

      // Initially disabled
      expect(deleteBtn.disabled).toBe(true)

      // Wrong email keeps button disabled and blocks submit
      deleteInput.value = 'wrong@veriforge.dev'
      deleteInput.dispatch('input')
      expect(deleteBtn.disabled).toBe(true)
      deleteForm.submit()
      expect(dangerBanner.hidden).toBe(false)
      expect(deleteBody).toBeUndefined()

      // Exact email (case-insensitive trimmed) enables button and deletes account
      deleteInput.value = '  OWNER@Veriforge.dev  '
      deleteInput.dispatch('input')
      expect(deleteBtn.disabled).toBe(false)
      deleteForm.submit()
      await flushMicrotasks()

      expect(deleteBody).toEqual({ confirm_email: 'owner@veriforge.dev' })
      expect(getCachedAuthUser()).toBeNull()
      expect(navigated).toEqual(['/'])

      cleanup()
    })
  })

  it('emailsMatchForDeletion and settings.css enforce strict email matching, Light/Dark semantic tokens, focused 720px pane, and [hidden] display:none', () => {
    expect(emailsMatchForDeletion('ada@veriforge.dev', 'ada@veriforge.dev')).toBe(true)
    expect(emailsMatchForDeletion(' ADA@Veriforge.dev ', 'ada@veriforge.dev')).toBe(true)
    expect(emailsMatchForDeletion('other@veriforge.dev', 'ada@veriforge.dev')).toBe(false)
    expect(emailsMatchForDeletion('', '')).toBe(false)

    expect(settingsCss).toContain('.vf-settings-pane')
    expect(settingsCss).toContain('max-width: 720px;')
    expect(settingsCss).toContain('.vf-settings-row')
    expect(settingsCss).toContain('.vf-settings-page [hidden]')
    expect(settingsCss).toContain('display: none !important;')
    expect(settingsCss).toContain('.vf-settings-danger-card')
    expect(settingsCss).not.toContain('border-left: 2px solid')
    expect(settingsCss).toContain('.vf-settings-danger-btn')
    expect(settingsCss).toContain('.vf-settings-danger-btn[hidden]')
    expect(settingsCss).toContain('.vf-settings-danger-section[hidden]')
    expect(settingsCss).toContain('.vf-settings-status-pill')
    expect(settingsCss).toContain('.vf-settings-pref-row')
    expect(settingsCss).toContain('.vf-settings-toggle-row')
    expect(settingsCss).toContain('.vf-settings-inline-link')
    expect(settingsCss).toContain('var(--bg-surface)')
    expect(settingsCss).toContain('var(--border-subtle)')
    expect(settingsCss).toContain('var(--text-primary)')
    expect(settingsCss).not.toContain('color-scheme: dark')
    expect(settingsCss).not.toMatch(/#09090b|#0d0d10|#111114|#f4f4f5|#a1a1aa|rgba\(255,\s*255,\s*255/i)
    expect(settingsCss).toContain('prefers-reduced-motion: reduce')
  })

  it('renders left vertical sub-nav (.vf-ds-split + .vf-ds-subnav) and switches focused settings panes cleanly', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_subnav',
        email: 'ada@veriforge.dev',
        display_name: 'Ada Subnav',
        workspace_slug: 'ada-subnav',
        plan: 'pro',
        created_at: '2026-10-01T00:00:00Z',
        auth_provider: 'password',
      }
      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        initialUser: user,
        initialHasPassword: true,
        initialPreferences: {
          severity_threshold: 'medium',
          auto_review_prs: true,
          email_digest: false,
        },
      })
      await flushMicrotasks()

      const split = root.findAll((el) => el.className.includes('vf-ds-split'))[0]
      expect(split).toBeDefined()
      const tabs = root.findAll((el) => Boolean(el.dataset.settingsTab))
      expect(tabs.map((t) => t.dataset.settingsTab)).toEqual([
        'identity',
        'preferences',
        'password',
        'danger',
      ])
      expect(tabs.map((t) => t.textContent)).toEqual([
        'Identity & GitHub',
        'Preferences',
        'Password',
        'Export & Danger Zone',
      ])

      const secHidden = (key: string): boolean =>
        Boolean(root.findAll((el) => el.dataset.settingsSection === key)[0]?.hidden)

      // Default tab: Identity & GitHub
      expect(secHidden('identity')).toBe(false)
      expect(secHidden('integrations')).toBe(false)
      expect(secHidden('preferences')).toBe(true)
      expect(secHidden('password')).toBe(true)
      expect(secHidden('export')).toBe(true)
      expect(secHidden('danger-zone')).toBe(true)

      // Switch to Preferences
      tabs.find((t) => t.dataset.settingsTab === 'preferences')!.click()
      expect(secHidden('preferences')).toBe(false)
      expect(secHidden('identity')).toBe(true)
      expect(secHidden('integrations')).toBe(true)

      // Switch to Password
      tabs.find((t) => t.dataset.settingsTab === 'password')!.click()
      expect(secHidden('password')).toBe(false)
      expect(secHidden('preferences')).toBe(true)

      // Switch to Export & Danger Zone
      tabs.find((t) => t.dataset.settingsTab === 'danger')!.click()
      expect(secHidden('export')).toBe(false)
      expect(secHidden('danger-zone')).toBe(false)
      expect(secHidden('password')).toBe(true)

      cleanup()
    })
  })

  it('loads and saves Workspace Preferences via PATCH /v1/me/preferences without plan dropdown, and links to /settings/billing', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_prefs',
        email: 'ada@veriforge.dev',
        display_name: 'Ada Original',
        workspace_slug: 'ada-ws',
        plan: 'pro',
        created_at: '2026-12-01T00:00:00Z',
        auth_provider: 'password',
      }
      setCachedAuthUser(user, true, true)

      const navigated: string[] = []
      let patchBody: Record<string, unknown> | undefined
      let userUpdatedCalls = 0
      const mockFetch: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/dashboard' && method === 'GET') {
          return new Response(
            JSON.stringify({
              user,
              summary: {
                total_reviews: 2,
                completed_reviews: 2,
                total_findings: 4,
                high_critical_findings: 1,
                repositories_count: 1,
              },
              reviews: [],
              repositories: [],
              preferences: {
                severity_threshold: 'high',
                auto_review_prs: false,
                email_digest: true,
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url === '/v1/me/preferences' && method === 'PATCH') {
          patchBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
          return new Response(
            JSON.stringify({
              user: { ...user, display_name: 'Ada Lovelace' },
              preferences: {
                severity_threshold: 'critical',
                auto_review_prs: true,
                email_digest: false,
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        fetchImpl: mockFetch,
        onNavigate: (path) => navigated.push(path),
        onUserUpdated: () => {
          userUpdatedCalls += 1
        },
      })
      await flushMicrotasks()

      // Account section order: identity -> preferences -> password -> export, with integrations and danger-zone below
      const accountSection = root.findAll((el) =>
        el.className.includes('vf-settings-account-section'),
      )[0]!
      const accountOrder = accountSection.children
        .filter((c): c is StubEl => c instanceof StubEl)
        .map((c) => c.dataset.settingsSection)
      expect(accountOrder).toEqual(['identity', 'preferences', 'password', 'export'])

      const allSectionOrder = root
        .findAll((el) => Boolean(el.dataset.settingsSection))
        .map((el) => el.dataset.settingsSection)
      expect(allSectionOrder).toEqual([
        'identity',
        'preferences',
        'password',
        'export',
        'integrations',
        'danger-zone',
      ])

      const prefsSection = root.findAll((el) => el.dataset.settingsSection === 'preferences')[0]!
      expect(prefsSection).toBeDefined()

      // No duplicate plan dropdown; shows clean "Manage plan & billing →" link
      expect(prefsSection.findAll((el) => el.name === 'plan')).toHaveLength(0)
      const billingLink = prefsSection.findAll((el) => el.dataset.action === 'manage-billing')[0]!
      expect(billingLink.textContent).toBe('Manage plan & billing →')
      expect(billingLink.href).toBe('/settings/billing')
      expect(prefsSection.textContent).toContain('Current plan: Pro')
      billingLink.click()
      expect(navigated).toEqual(['/settings/billing'])

      // Hydrated values from GET /v1/me/dashboard
      const nameInput = prefsSection.findAll((el) => el.id === 'vf-settings-display-name')[0]!
      const sevSelect = prefsSection.findAll((el) => el.id === 'vf-settings-severity')[0]!
      const autoCheck = prefsSection.findAll((el) => el.id === 'vf-settings-auto-review')[0]!
      const digestCheck = prefsSection.findAll((el) => el.id === 'vf-settings-email-digest')[0]!
      expect(nameInput.value).toBe('Ada Original')
      expect(sevSelect.value).toBe('high')
      expect(autoCheck.checked).toBe(false)
      expect(digestCheck.checked).toBe(true)

      // Update fields and submit -> PATCH /v1/me/preferences (without plan!)
      nameInput.value = 'Ada Lovelace'
      nameInput.dispatch('input')
      sevSelect.value = 'critical'
      sevSelect.dispatch('change')
      autoCheck.checked = true
      autoCheck.dispatch('change')
      digestCheck.checked = false
      digestCheck.dispatch('change')

      const prefsForm = prefsSection.findAll(
        (el) => el.dataset.formKind === 'workspace-preferences',
      )[0]!
      prefsForm.submit()
      await flushMicrotasks()

      expect(patchBody).toEqual({
        display_name: 'Ada Lovelace',
        preferences: {
          severity_threshold: 'critical',
          auto_review_prs: true,
          email_digest: false,
        },
      })
      expect(patchBody).not.toHaveProperty('plan')
      expect(userUpdatedCalls).toBe(1)

      const prefsBanner = prefsSection.findAll((el) =>
        el.className.includes('vf-settings-banner'),
      )[0]!
      expect(prefsBanner.hidden).toBe(false)
      expect(prefsBanner.getAttribute('role')).toBe('status')
      expect(prefsBanner.textContent).toContain('Preferences saved')

      // Identity row also reflects updated display name immediately
      const identityCard = root.findAll((el) => el.dataset.settingsSection === 'identity')[0]!
      expect(identityCard.textContent).toContain('Ada Lovelace')

      cleanup()
    })
  })

  it('preserves unsaved Workspace Preferences drafts across slow hydration and failed saves', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_draft',
        email: 'draft@veriforge.dev',
        display_name: 'Initial Name',
        workspace_slug: 'draft-ws',
        plan: 'free',
        created_at: '2026-12-01T00:00:00Z',
        auth_provider: 'password',
      }
      setCachedAuthUser(user, true, true)

      let resolveHydration!: (res: Response) => void
      let allowSave = false
      const mockFetch: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/dashboard' && method === 'GET') {
          return new Promise<Response>((resolve) => {
            resolveHydration = resolve
          })
        }
        if (url === '/v1/me/preferences' && method === 'PATCH') {
          if (!allowSave) {
            return new Response(JSON.stringify({ error: 'Temporary server error' }), {
              status: 500,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          return new Response(
            JSON.stringify({
              user: { ...user, display_name: 'Saved Draft Name' },
              preferences: {
                severity_threshold: 'high',
                auto_review_prs: true,
                email_digest: true,
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, {
        fetchImpl: mockFetch,
      })

      const prefsSection = root.findAll((el) => el.dataset.settingsSection === 'preferences')[0]!
      const nameInput = prefsSection.findAll((el) => el.id === 'vf-settings-display-name')[0]!
      const sevSelect = prefsSection.findAll((el) => el.id === 'vf-settings-severity')[0]!
      const digestCheck = prefsSection.findAll((el) => el.id === 'vf-settings-email-digest')[0]!
      const prefsForm = prefsSection.findAll(
        (el) => el.dataset.formKind === 'workspace-preferences',
      )[0]!
      const prefsBanner = prefsSection.findAll((el) =>
        el.className.includes('vf-settings-banner'),
      )[0]!

      // User types display name BEFORE slow hydration resolves
      nameInput.value = 'Draft Name'
      nameInput.dispatch('input')

      // Hydration resolves with server values -> dirty display name MUST survive while untouched severity hydrates
      resolveHydration(
        new Response(
          JSON.stringify({
            user,
            summary: {
              total_reviews: 0,
              completed_reviews: 0,
              total_findings: 0,
              high_critical_findings: 0,
              repositories_count: 0,
            },
            reviews: [],
            repositories: [],
            preferences: {
              severity_threshold: 'high',
              auto_review_prs: true,
              email_digest: false,
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
      )
      await flushMicrotasks()

      expect(nameInput.value).toBe('Draft Name')
      expect(sevSelect.value).toBe('high')

      // Client-side validation rejects cleared blank display name and >64 character display name
      nameInput.value = '   '
      nameInput.dispatch('input')
      prefsForm.submit()
      expect(prefsBanner.hidden).toBe(false)
      expect(prefsBanner.getAttribute('role')).toBe('alert')
      expect(prefsBanner.textContent).toContain('between 1 and 64 characters')

      nameInput.value = 'x'.repeat(65)
      nameInput.dispatch('input')
      prefsForm.submit()
      expect(prefsBanner.hidden).toBe(false)
      expect(prefsBanner.getAttribute('role')).toBe('alert')
      expect(prefsBanner.textContent).toContain('64 characters or fewer')

      // Failed PATCH preserves user's unsaved edits and shows alert banner
      nameInput.value = 'Draft Name'
      nameInput.dispatch('input')
      digestCheck.checked = true
      digestCheck.dispatch('change')
      prefsForm.submit()
      await flushMicrotasks()

      expect(prefsBanner.hidden).toBe(false)
      expect(prefsBanner.getAttribute('role')).toBe('alert')
      expect(prefsBanner.textContent).toContain('Temporary server error')
      expect(nameInput.value).toBe('Draft Name')
      expect(digestCheck.checked).toBe(true)

      // Retry succeeds and syncs server state
      allowSave = true
      prefsForm.submit()
      await flushMicrotasks()
      expect(prefsBanner.getAttribute('role')).toBe('status')
      expect(nameInput.value).toBe('Saved Draft Name')

      cleanup()
    })
  })

  it('sends only touched fields before hydration, retries failed hydration, handles Unicode runes, and guards logout during save', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_race',
        email: 'race@veriforge.dev',
        display_name: 'Race User',
        workspace_slug: 'race-ws',
        plan: 'pro',
        created_at: '2026-12-01T00:00:00Z',
        auth_provider: 'password',
      }
      setCachedAuthUser(user, true, true)

      let dashboardAttempts = 0
      const patchBodies: Array<Record<string, unknown>> = []
      const patchSignals: AbortSignal[] = []
      let resolveInFlightSave: ((res: Response) => void) | null = null
      let holdNextSave = false

      const mockFetch: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/healthz') {
          return new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/dashboard' && method === 'GET') {
          dashboardAttempts += 1
          if (dashboardAttempts === 1) {
            return new Response(JSON.stringify({ error: 'transient outage' }), {
              status: 503,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          return new Response(
            JSON.stringify({
              user,
              summary: {
                total_reviews: 1,
                completed_reviews: 1,
                total_findings: 0,
                high_critical_findings: 0,
                repositories_count: 1,
              },
              reviews: [],
              repositories: [],
              preferences: {
                severity_threshold: 'critical',
                auto_review_prs: false,
                email_digest: true,
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url === '/v1/me/preferences' && method === 'PATCH') {
          if (init?.signal) patchSignals.push(init.signal)
          const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
          patchBodies.push(body)
          if (holdNextSave) {
            return new Promise<Response>((resolve) => {
              resolveInFlightSave = resolve
            })
          }
          return new Response(
            JSON.stringify({
              user: { ...user, display_name: String(body.display_name ?? user.display_name) },
              preferences: {
                severity_threshold: 'critical',
                auto_review_prs: false,
                email_digest: true,
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, { fetchImpl: mockFetch })
      await flushMicrotasks()

      // First hydration failed (503), so form is NOT yet hydrated
      expect(dashboardAttempts).toBe(1)

      const prefsSection = root.findAll((el) => el.dataset.settingsSection === 'preferences')[0]!
      const nameInput = prefsSection.findAll((el) => el.id === 'vf-settings-display-name')[0]!
      const sevSelect = prefsSection.findAll((el) => el.id === 'vf-settings-severity')[0]!
      const prefsForm = prefsSection.findAll(
        (el) => el.dataset.formKind === 'workspace-preferences',
      )[0]!

      // No UTF-16 maxLength truncation attribute: 40 emoji (40 runes, 80 UTF-16 units) is allowed
      expect(nameInput.maxLength).toBe(0)
      const fortyEmoji = '🚀'.repeat(40)
      nameInput.value = fortyEmoji
      nameInput.dispatch('input')

      // Submitting before hydration only sends touched display_name (never clobbers untouched prefs!)
      prefsForm.submit()
      await flushMicrotasks()
      expect(patchBodies[0]).toEqual({ display_name: fortyEmoji })
      expect(patchBodies[0]).not.toHaveProperty('preferences')
      // Authoritative preferences from PATCH response hydrate the form cleanly
      expect(sevSelect.value).toBe('critical')

      // Logout while a save is in flight aborts request & never resurrects logged-out user
      holdNextSave = true
      nameInput.value = 'Stale User'
      nameInput.dispatch('input')
      prefsForm.submit()
      expect(patchSignals[patchSignals.length - 1]?.aborted).toBe(false)

      setCachedAuthUser(null, true)
      expect(patchSignals[patchSignals.length - 1]?.aborted).toBe(true)

      const accountSection = root.findAll((el) =>
        el.className.includes('vf-settings-account-section'),
      )[0]!
      const dangerSection = root.findAll((el) =>
        el.className.includes('vf-settings-danger-section'),
      )[0]!
      expect(accountSection.hidden).toBe(true)
      expect(dangerSection.hidden).toBe(true)

      // Even if an underlying transport resolves after logout, UI remains logged out
      ;(resolveInFlightSave as ((res: Response) => void) | null)?.(
        new Response(
          JSON.stringify({
            user: { ...user, display_name: 'Ghost User' },
            preferences: { severity_threshold: 'low', auto_review_prs: true, email_digest: false },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
      )
      await flushMicrotasks()
      expect(accountSection.hidden).toBe(true)

      // Signing back in retries hydration cleanly
      setCachedAuthUser(user, true, true)
      await flushMicrotasks()
      expect(dashboardAttempts).toBe(2)
      expect(accountSection.hidden).toBe(false)
      expect(sevSelect.value).toBe('critical')

      cleanup()
    })
  })

  it('renders horizontal hairline-divided settings rows without boxed card-grid clutter', async () => {
    await withFakeDom(async (root) => {
      const user: AuthUser = {
        id: 'usr_flat',
        email: 'flat@veriforge.dev',
        display_name: 'Flat Console',
        workspace_slug: 'flat-ws',
        plan: 'pro',
        created_at: '2026-12-01T00:00:00Z',
        auth_provider: 'password',
      }
      setCachedAuthUser(user, true, true)

      const mockFetch: typeof fetch = async () =>
        new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountSettingsPage(root as unknown as HTMLElement, { fetchImpl: mockFetch })
      await flushMicrotasks()

      expect(root.textContent).not.toContain('SETTINGS / GENERAL')
      const h1 = root.findAll((el) => el.tagName === 'H1')[0]!
      expect(h1.textContent).toBe('General')

      const rows = root.findAll((el) => el.className.split(/\s+/).includes('vf-settings-row'))
      expect(rows).toHaveLength(6)
      expect(root.findAll((el) => el.className.includes('vf-card-grid'))).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.settingsSection === 'preferences')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.settingsSection === 'integrations')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.settingsSection === 'danger-zone')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.settingsSection === 'health')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.settingsSection === 'capabilities')).toHaveLength(0)

      cleanup()
    })
  })
})
