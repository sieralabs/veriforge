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
import {
  CAPABILITY_MATRIX,
  emailsMatchForDeletion,
  mountSettingsPage,
  probeServiceHealth,
} from './settings-page'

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

  it('honestly separates live, operator-token, and unavailable capabilities', () => {
    expect(CAPABILITY_MATRIX.some((row) => row.status === 'live')).toBe(true)
    expect(CAPABILITY_MATRIX.some((row) => row.status === 'auth-required')).toBe(true)
    expect(CAPABILITY_MATRIX.some((row) => row.status === 'unavailable')).toBe(true)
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
      expect(identityCard.textContent).toContain('GitHub @octocat')
      expect(identityCard.textContent).toContain('GitHub-only (no password set)')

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

  it('emailsMatchForDeletion and settings.css enforce strict email matching, flat horizontal rows, and [hidden] display:none', () => {
    expect(emailsMatchForDeletion('ada@veriforge.dev', 'ada@veriforge.dev')).toBe(true)
    expect(emailsMatchForDeletion(' ADA@Veriforge.dev ', 'ada@veriforge.dev')).toBe(true)
    expect(emailsMatchForDeletion('other@veriforge.dev', 'ada@veriforge.dev')).toBe(false)
    expect(emailsMatchForDeletion('', '')).toBe(false)

    expect(settingsCss).toContain('.vf-settings-row')
    expect(settingsCss).toContain('grid-template-columns: minmax(220px, 310px) minmax(0, 1fr);')
    expect(settingsCss).toContain('.vf-settings-page [hidden]')
    expect(settingsCss).toContain('display: none !important;')
    expect(settingsCss).toContain('.vf-settings-danger-card')
    expect(settingsCss).toContain('.vf-settings-danger-btn')
    expect(settingsCss).toContain('.vf-settings-danger-btn[hidden]')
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

      const rows = root.findAll((el) => el.className.includes('vf-settings-row'))
      expect(rows.length).toBeGreaterThanOrEqual(6)
      expect(root.findAll((el) => el.className.includes('vf-card-grid'))).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.settingsSection === 'integrations')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.settingsSection === 'health')).toHaveLength(1)

      cleanup()
    })
  })
})
