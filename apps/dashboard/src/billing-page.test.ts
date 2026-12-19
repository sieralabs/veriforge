import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  getCachedAuthUser,
  resetAuthClientState,
  setCachedAuthUser,
} from './auth-client'
import {
  BillingApiError,
  buildApiKeyCurlCommand,
  computeUsagePercent,
  createDodoCheckoutSession,
  createDodoPortalSession,
  formatLastUsedLabel,
  formatMaskedKeyPrefix,
  mountBillingPage,
  parseApiKeysListResponse,
  parseBillingPayload,
  parseCreateApiKeyResponse,
  parseDeleteApiKeyResponse,
  truncateCodePoints,
  validateDodoRedirectUrl,
  type ApiKeyRecord,
  type BillingPayload,
} from './billing-page'

const billingCss = readFileSync(new URL('./styles/billing.css', import.meta.url), 'utf-8')
const billingPageSource = readFileSync(new URL('./billing-page.ts', import.meta.url), 'utf-8')

type FakeEvent = {
  type: string
  defaultPrevented: boolean
  preventDefault: () => void
}
type Listener = (event: FakeEvent) => void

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
  value = ''
  placeholder = ''
  htmlFor = ''
  autocomplete = ''
  hidden = false
  disabled = false
  checked = false
  noValidate = false
  open = false
  tabIndex = 0
  style: Record<string, string> = {}
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: Array<StubEl | StubText> = []
  private _text = ''
  private listeners = new Map<string, Set<Listener>>()
  private readonly onFocus?: (el: StubEl) => void

  constructor(tag: string, onFocus?: (el: StubEl) => void) {
    this.tagName = tag.toUpperCase()
    this.onFocus = onFocus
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
    if (name === 'id') this.id = value
    if (name === 'tabindex') this.tabIndex = Number(value)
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

  contains(target: unknown): boolean {
    if (target === this) return true
    for (const child of this.children) {
      if (child instanceof StubEl && child.contains(target)) return true
    }
    return false
  }

  focus(): void {
    this.onFocus?.(this)
  }

  addEventListener(type: string, listener: Listener, opts?: { signal?: AbortSignal }): void {
    if (opts?.signal?.aborted) return
    let set = this.listeners.get(type)
    if (!set) {
      set = new Set()
      this.listeners.set(type, set)
    }
    set.add(listener)
    opts?.signal?.addEventListener(
      'abort',
      () => {
        set?.delete(listener)
      },
      { once: true },
    )
  }

  dispatch(type: string): FakeEvent {
    const event: FakeEvent = {
      type,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true
      },
    }
    const set = this.listeners.get(type)
    if (set) {
      for (const fn of [...set]) fn(event)
    }
    return event
  }

  click(): void {
    if (this.disabled) return
    this.dispatch('click')
  }
}

function createFakeDom(): {
  container: StubEl
  getActiveElement: () => StubEl | null
  setActiveElement: (el: StubEl | null) => void
  restore: () => void
} {
  let activeElement: StubEl | null = null
  const onFocus = (el: StubEl): void => {
    activeElement = el
  }
  const prevDocument = (globalThis as Record<string, unknown>).document
  const fakeDoc = {
    createElement(tag: string): StubEl {
      return new StubEl(tag, onFocus)
    },
    get activeElement(): StubEl | null {
      return activeElement
    },
  }
  ;(globalThis as Record<string, unknown>).document = fakeDoc
  const container = new StubEl('div', onFocus)

  return {
    container,
    getActiveElement: () => activeElement,
    setActiveElement: (el: StubEl | null) => {
      activeElement = el
    },
    restore: () => {
      ;(globalThis as Record<string, unknown>).document = prevDocument
    },
  }
}

function walkElements(root: StubEl, predicate: (el: StubEl) => boolean): StubEl[] {
  const results: StubEl[] = []
  const visit = (node: StubEl): void => {
    if (predicate(node)) results.push(node)
    for (const child of node.children) {
      if (child instanceof StubEl) visit(child)
    }
  }
  visit(root)
  return results
}

function findFirst(root: StubEl, predicate: (el: StubEl) => boolean): StubEl | undefined {
  return walkElements(root, predicate)[0]
}

async function flushMicrotasks(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await Promise.resolve()
  }
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function makeBillingPayload(overrides: Partial<BillingPayload> = {}): BillingPayload {
  return {
    plan: 'free',
    plan_label: 'Free',
    monthly_price_usd: 0,
    usage: {
      reviews_used: 18,
      reviews_limit: 50,
      security_scans_used: 9,
      security_scans_limit: 10,
      api_keys_count: 1,
      api_keys_limit: 5,
      repositories_count: 2,
      repositories_limit: 3,
    },
    spend_alert: {
      enabled: true,
      monthly_cap_usd: 75,
      alert_at_80_pct: true,
      alert_email: 'ops@acme.dev',
    },
    invoices: [],
    ...overrides,
  }
}

function makeApiKey(overrides: Partial<ApiKeyRecord> = {}): ApiKeyRecord {
  return {
    id: 'key_01',
    name: 'Local CLI · MacBook',
    prefix: 'vf_live_9a2c',
    scopes: ['review', 'read'],
    created_at: '2026-12-01T10:00:00Z',
    ...overrides,
  }
}

type Deferred<T> = {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (err: unknown) => void
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (err: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const cleanups: Array<() => void> = []

afterEach(() => {
  while (cleanups.length > 0) {
    cleanups.pop()?.()
  }
  resetAuthClientState()
  vi.restoreAllMocks()
})

describe('billing-page pure helpers and runtime parsers', () => {
  it('clamps usage percentages safely to 0..100 with Number.isFinite guards', () => {
    expect(computeUsagePercent(0, 50)).toBe(0)
    expect(computeUsagePercent(18, 50)).toBe(36)
    expect(computeUsagePercent(40, 50)).toBe(80)
    expect(computeUsagePercent(120, 50)).toBe(100)
    expect(computeUsagePercent(-5, 50)).toBe(0)
    expect(computeUsagePercent(0, 0)).toBe(0)
    expect(computeUsagePercent(10, 0)).toBe(100)
    expect(computeUsagePercent(10, -5)).toBe(100)
    expect(computeUsagePercent(-5, 0)).toBe(0)
    expect(computeUsagePercent(Number.NaN, 50)).toBe(0)
    expect(computeUsagePercent(Number.POSITIVE_INFINITY, 50)).toBe(0)
    expect(computeUsagePercent(10, Number.POSITIVE_INFINITY)).toBe(0)
  })

  it('formats masked API key prefixes without duplicating mask bullets', () => {
    expect(formatMaskedKeyPrefix('vf_live_abcd')).toBe('vf_live_abcd••••')
    expect(formatMaskedKeyPrefix('vf_live_abcd••••')).toBe('vf_live_abcd••••')
    expect(formatMaskedKeyPrefix('   ')).toBe('vf_••••')
  })

  it('truncates error messages by Unicode code points without splitting surrogate pairs', () => {
    const longEmoji = '🔥'.repeat(260)
    const truncated = truncateCodePoints(longEmoji, 240)
    expect(Array.from(truncated)).toHaveLength(240)
    expect(truncated).toBe('🔥'.repeat(240))
    expect(truncateCodePoints('hello', 0)).toBe('')
  })

  it('builds shell-safe API key cURL commands and formats last_used_at labels cleanly', () => {
    const cmd = buildApiKeyCurlCommand('vf_live_abc123XYZ')
    expect(cmd).toContain('POST https://veriforge.sieralabs.com/v1/open/reviews')
    expect(cmd).toContain('-H "Authorization: Bearer vf_live_abc123XYZ"')
    expect(cmd).toContain('-H "Content-Type: application/json"')

    // Neutralizes shell metacharacters and strips newlines/control chars
    const escaped = buildApiKeyCurlCommand('vf_live_"$(id)`\\!evil\nrm -rf /')
    expect(escaped).not.toContain('\nrm -rf /')
    expect(escaped).toContain('\\"\\$(id)\\`\\\\"\'!\'"evilrm -rf /')

    expect(formatLastUsedLabel(undefined)).toBe('Never used')
    expect(formatLastUsedLabel('')).toBe('Never used')
    expect(formatLastUsedLabel('not-a-date')).toBe('Last used Unknown')
    const formatted = formatLastUsedLabel('2026-12-17T10:30:00Z')
    expect(formatted).toContain('Last used ')
    expect(formatted).toContain('2026')
  })

  it('validates BillingPayload strictly and rejects malformed server payloads', () => {
    const valid = parseBillingPayload(
      makeBillingPayload({
        invoices: [
          {
            id: 'inv_1',
            period: 'Nov 2026',
            amount_usd: 15,
            status: 'paid',
          },
        ],
      }),
    )
    expect(valid.plan).toBe('free')
    expect(valid.invoices).toHaveLength(1)

    expect(() => parseBillingPayload(null)).toThrow(BillingApiError)
    expect(() =>
      parseBillingPayload({ ...makeBillingPayload(), plan: 'enterprise_invalid' }),
    ).toThrow(BillingApiError)
    expect(() =>
      parseBillingPayload({
        ...makeBillingPayload(),
        usage: { ...makeBillingPayload().usage, reviews_used: Number.NaN },
      }),
    ).toThrow(BillingApiError)
    expect(() =>
      parseBillingPayload({ ...makeBillingPayload(), invoices: 'not-an-array' }),
    ).toThrow(BillingApiError)
  })

  it('validates API key list, create, and delete responses strictly', () => {
    const keys = parseApiKeysListResponse({ keys: [makeApiKey()] })
    expect(keys).toHaveLength(1)
    expect(keys[0]?.prefix).toBe('vf_live_9a2c')

    const created = parseCreateApiKeyResponse({
      key: makeApiKey({ id: 'key_new' }),
      secret: 'vf_live_9a2c_secret_value_123',
    })
    expect(created.secret).toBe('vf_live_9a2c_secret_value_123')

    expect(parseDeleteApiKeyResponse({ deleted: true })).toEqual({ deleted: true })
    expect(() => parseApiKeysListResponse({ keys: 'bad' })).toThrow(BillingApiError)
    expect(() => parseCreateApiKeyResponse({ key: makeApiKey(), secret: '' })).toThrow(
      BillingApiError,
    )
    expect(() => parseDeleteApiKeyResponse({ deleted: false })).toThrow(BillingApiError)
  })

  it('validates Dodo Payments redirect URLs strictly (HTTPS dodopayments.com subdomains only)', () => {
    expect(validateDodoRedirectUrl('https://dodopayments.com/pay/123')).toBe(
      'https://dodopayments.com/pay/123',
    )
    expect(validateDodoRedirectUrl('https://checkout.dodopayments.com/session/cs_123')).toBe(
      'https://checkout.dodopayments.com/session/cs_123',
    )
    expect(validateDodoRedirectUrl('https://test.checkout.dodopayments.com/session/cs_test')).toBe(
      'https://test.checkout.dodopayments.com/session/cs_test',
    )
    expect(validateDodoRedirectUrl('https://customer.dodopayments.com/portal/abc?t=1')).toBe(
      'https://customer.dodopayments.com/portal/abc?t=1',
    )

    const unsafeUrls = [
      '',
      '   ',
      'javascript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'http://checkout.dodopayments.com/session/cs_123',
      'https://evildodopayments.com/session/cs_123',
      'https://dodopayments.com.evil.com/session/cs_123',
      'https://dodopayments.com@evil.com/session/cs_123',
      'https://user:pass@checkout.dodopayments.com/session/cs_123',
      'https://checkout.dodopayments.com:8443/session/cs_123',
      'https://checkout.dodopayments.com./session/cs_123',
      'https://example.com/checkout',
      '/relative/path',
    ]
    for (const unsafe of unsafeUrls) {
      expect(() => validateDodoRedirectUrl(unsafe), `should reject ${unsafe}`).toThrow(
        BillingApiError,
      )
    }
  })

  it('creates Dodo checkout and portal sessions with credentials: include and strict URL validation', async () => {
    const calls: Array<{ url: string; init?: RequestInit }> = []
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      calls.push({ url, init })
      if (url === '/v1/me/billing/checkout') {
        return jsonResponse({
          session_id: 'cs_live_1',
          checkout_url: 'https://checkout.dodopayments.com/session/cs_live_1',
          plan: 'pro',
          mode: 'live',
        })
      }
      if (url === '/v1/me/billing/portal') {
        return jsonResponse({
          url: 'https://customer.dodopayments.com/portal/p_123',
        })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    }

    const checkout = await createDodoCheckoutSession('pro', { fetchImpl: fetchMock })
    expect(checkout).toEqual({
      session_id: 'cs_live_1',
      checkout_url: 'https://checkout.dodopayments.com/session/cs_live_1',
      plan: 'pro',
      mode: 'live',
    })

    const portal = await createDodoPortalSession({ fetchImpl: fetchMock })
    expect(portal).toEqual({ url: 'https://customer.dodopayments.com/portal/p_123' })

    expect(calls).toHaveLength(2)
    expect(calls[0]?.url).toBe('/v1/me/billing/checkout')
    expect(calls[0]?.init?.method).toBe('POST')
    expect(calls[0]?.init?.credentials).toBe('include')
    expect(JSON.parse(String(calls[0]?.init?.body))).toEqual({ plan: 'pro' })

    expect(calls[1]?.url).toBe('/v1/me/billing/portal')
    expect(calls[1]?.init?.method).toBe('POST')
    expect(calls[1]?.init?.credentials).toBe('include')
    expect(JSON.parse(String(calls[1]?.init?.body))).toEqual({})

    // Rejects untrusted redirect URL returned from server
    const badFetch: typeof fetch = async () =>
      jsonResponse({
        session_id: 'cs_bad',
        checkout_url: 'https://evil.example.com/phish',
        plan: 'team',
        mode: 'test',
      })
    await expect(createDodoCheckoutSession('team', { fetchImpl: badFetch })).rejects.toThrow(
      BillingApiError,
    )
  })
})

describe('mountBillingPage interactive flows', () => {
  it('loads live billing + API keys with same-origin JSON credentials and renders 4 usage meters', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const calls: Array<{ url: string; init?: RequestInit }> = []
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      calls.push({ url, init })
      if (url === '/v1/me/billing') return jsonResponse(makeBillingPayload())
      if (url === '/v1/me/api-keys') return jsonResponse({ keys: [makeApiKey()] })
      return jsonResponse({ error: 'Not found' }, 404)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)

    await flushMicrotasks()

    expect(calls.map((c) => c.url)).toEqual(['/v1/me/billing', '/v1/me/api-keys'])
    for (const call of calls) {
      expect(call.init?.credentials).toBe('same-origin')
      expect((call.init?.headers as Record<string, string>)['Content-Type']).toBe(
        'application/json',
      )
    }

    const h1 = findFirst(dom.container, (el) => el.tagName === 'H1')
    expect(h1?.textContent).toBe('Plan, Usage & Personal API Keys')
    expect(h1?.getAttribute('tabindex')).toBe('-1')
    // No orphaned Refresh button in normal header and no redundant Active · Free eyebrow above Plans
    expect(findFirst(dom.container, (el) => el.dataset.billingRefresh === 'true')).toBeUndefined()
    expect(dom.container.textContent).not.toContain('Active · Free')
    // Save Alert Settings uses standard consistent button class (no clashing amber outline)
    const saveSpendBtn = findFirst(dom.container, (el) => el.dataset.focusKey === 'billing-save-spend')
    expect(saveSpendBtn?.className).toBe('vf-billing-btn')
    expect(saveSpendBtn?.className).not.toContain('amber')

    const meters = walkElements(dom.container, (el) => Boolean(el.dataset.usageMeter))
    expect(meters).toHaveLength(4)

    // PR Reviews: 18 / 50 -> 36% emerald
    const reviewsMeter = findFirst(dom.container, (el) => el.dataset.usageMeter === 'reviews')
    expect(reviewsMeter?.textContent).toContain('18')
    expect(reviewsMeter?.textContent).toContain('/ 50')
    expect(reviewsMeter?.textContent).toContain('36%')
    const reviewsBar = findFirst(reviewsMeter!, (el) => el.getAttribute('role') === 'progressbar')
    expect(reviewsBar?.getAttribute('aria-valuenow')).toBe('36')

    // Security Scans: 9 / 10 -> 90% amber
    const scansMeter = findFirst(dom.container, (el) => el.dataset.usageMeter === 'security_scans')
    expect(scansMeter?.className).toContain('is-amber')
    expect(scansMeter?.textContent).toContain('90%')
  })

  it('switches plans via PATCH /v1/me/billing and syncs cached auth user plan', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    setCachedAuthUser(
      {
        id: 'usr_1',
        email: 'dev@acme.dev',
        display_name: 'Dev User',
        workspace_slug: 'acme',
        plan: 'free',
        created_at: '2026-01-01T00:00:00Z',
      },
      true,
    )

    const patchBodies: unknown[] = []
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(makeBillingPayload({ plan: 'free', plan_label: 'Free', monthly_price_usd: 0 }))
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({ keys: [] })
      }
      if (url === '/v1/me/billing' && method === 'PATCH') {
        patchBodies.push(JSON.parse(String(init?.body)))
        return jsonResponse(
          makeBillingPayload({
            plan: 'pro',
            plan_label: 'Pro',
            monthly_price_usd: 15,
            usage: {
              reviews_used: 18,
              reviews_limit: 500,
              security_scans_used: 9,
              security_scans_limit: 200,
              api_keys_count: 0,
              api_keys_limit: 25,
              repositories_count: 2,
              repositories_limit: 20,
            },
          }),
        )
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    const proBtn = findFirst(dom.container, (el) => el.dataset.planSwitch === 'pro')
    expect(proBtn).toBeDefined()
    expect(proBtn?.disabled).toBe(false)
    proBtn!.click()
    await flushMicrotasks()

    expect(patchBodies).toEqual([{ plan: 'pro' }])
    expect(getCachedAuthUser()?.plan).toBe('pro')

    const proCard = findFirst(dom.container, (el) => el.dataset.planCard === 'pro')
    expect(proCard?.className).toContain('is-active')
    const updatedProBtn = findFirst(dom.container, (el) => el.dataset.planSwitch === 'pro')
    expect(updatedProBtn?.disabled).toBe(true)
    expect(updatedProBtn?.textContent).toBe('Current Plan')

    const globalStatus = findFirst(dom.container, (el) => el.dataset.billingFeedback === 'global')
    expect(globalStatus?.hidden).toBe(false)
    expect(globalStatus?.getAttribute('aria-live')).toBe('polite')
    expect(globalStatus?.textContent).toContain('Switched to Pro ($15/mo).')
  })

  it('preserves unsaved spend alert draft edits across background refreshes and saves via PATCH', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    let billingGetCount = 0
    const patchBodies: unknown[] = []
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        billingGetCount += 1
        return jsonResponse(
          makeBillingPayload({
            usage: {
              ...makeBillingPayload().usage,
              reviews_used: billingGetCount === 1 ? 18 : 24,
            },
            spend_alert: {
              enabled: true,
              monthly_cap_usd: 75,
              alert_at_80_pct: true,
              alert_email: 'ops@acme.dev',
            },
          }),
        )
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({ keys: [] })
      }
      if (url === '/v1/me/billing' && method === 'PATCH') {
        const body = JSON.parse(String(init?.body)) as {
          spend_alert: {
            enabled: boolean
            monthly_cap_usd: number
            alert_at_80_pct: boolean
            alert_email: string
          }
        }
        patchBodies.push(body)
        return jsonResponse(
          makeBillingPayload({
            spend_alert: body.spend_alert,
          }),
        )
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      search: '?checkout=success&plan=pro',
      pollIntervalMs: 1,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    // Edit spend alert cap and email (marking draft dirty)
    const capInput = findFirst(dom.container, (el) => el.id === 'vf-billing-cap-usd')!
    const emailInput = findFirst(dom.container, (el) => el.id === 'vf-billing-alert-email')!
    capInput.value = '120'
    capInput.dispatch('input')
    emailInput.value = 'finance@acme.dev'
    emailInput.dispatch('input')

    const dirtyBadge = findFirst(dom.container, (el) => el.dataset.spendDirtyBadge === 'true')
    expect(dirtyBadge?.hidden).toBe(false)

    // Allow background checkout sync polling to complete (server still returns cap 75 & ops@acme.dev)
    await new Promise((resolve) => setTimeout(resolve, 35))
    await flushMicrotasks()

    // Also trigger manual Refresh status from the pending checkout banner
    const refreshBtn = findFirst(dom.container, (el) => el.dataset.billingRefresh === 'true')!
    expect(refreshBtn).toBeDefined()
    refreshBtn.click()
    await flushMicrotasks()

    expect(billingGetCount).toBeGreaterThanOrEqual(2)
    // Usage meter refreshed to 24
    const reviewsMeter = findFirst(dom.container, (el) => el.dataset.usageMeter === 'reviews')
    expect(reviewsMeter?.textContent).toContain('24')
    // Unsaved draft values preserved
    expect(findFirst(dom.container, (el) => el.id === 'vf-billing-cap-usd')?.value).toBe('120')
    expect(findFirst(dom.container, (el) => el.id === 'vf-billing-alert-email')?.value).toBe(
      'finance@acme.dev',
    )

    // Submit Spend Alert form
    const form = findFirst(dom.container, (el) => el.dataset.spendAlertForm === 'true')!
    form.dispatch('submit')
    await flushMicrotasks()

    expect(patchBodies).toEqual([
      {
        spend_alert: {
          enabled: true,
          monthly_cap_usd: 120,
          alert_at_80_pct: true,
          alert_email: 'finance@acme.dev',
        },
      },
    ])
    expect(
      findFirst(dom.container, (el) => el.dataset.spendDirtyBadge === 'true')?.hidden,
    ).toBe(true)
    const spendStatus = findFirst(dom.container, (el) => el.dataset.billingFeedback === 'spend-alert')
    expect(spendStatus?.hidden).toBe(false)
    expect(spendStatus?.getAttribute('aria-live')).toBe('polite')
  })

  it('creates an API key, displays one-time secret banner with copy + dismiss, and revokes with per-key lock', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const copiedTexts: string[] = []
    const prevNavigator = (globalThis as Record<string, unknown>).navigator
    Object.defineProperty(globalThis, 'navigator', {
      configurable: true,
      value: {
        clipboard: {
          writeText: async (text: string) => {
            copiedTexts.push(text)
          },
        },
      },
    })
    cleanups.push(() => {
      Object.defineProperty(globalThis, 'navigator', {
        configurable: true,
        value: prevNavigator,
      })
    })

    const deleteDeferred = createDeferred<Response>()
    let deleteCallCount = 0
    const postBodies: unknown[] = []

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(makeBillingPayload())
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({ keys: [makeApiKey()] })
      }
      if (url === '/v1/me/api-keys' && method === 'POST') {
        postBodies.push(JSON.parse(String(init?.body)))
        return jsonResponse(
          {
            key: makeApiKey({
              id: 'key_cli_2',
              name: 'CI Runner Key',
              prefix: 'vf_live_7f31',
              scopes: ['review', 'security'],
            }),
            secret: 'vf_live_7f31_super_secret_token_once',
          },
          201,
        )
      }
      if (url === '/v1/me/api-keys/key_cli_2' && method === 'DELETE') {
        deleteCallCount += 1
        return deleteDeferred.promise
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    // Uncheck 'read' scope and submit Create Key form
    const nameInput = findFirst(dom.container, (el) => el.id === 'vf-billing-key-name')!
    nameInput.value = 'CI Runner Key'
    nameInput.dispatch('input')

    const readScope = findFirst(dom.container, (el) => el.dataset.keyScope === 'read')!
    readScope.checked = false
    readScope.dispatch('change')

    const createForm = findFirst(dom.container, (el) => el.dataset.createKeyForm === 'true')!
    createForm.dispatch('submit')
    await flushMicrotasks()

    expect(postBodies).toEqual([{ name: 'CI Runner Key', scopes: ['review', 'security'] }])

    // One-time secret banner shown
    const secretBanner = findFirst(
      dom.container,
      (el) => el.dataset.oneTimeSecretBanner === 'true',
    )
    expect(secretBanner?.hidden).toBe(false)
    expect(secretBanner?.textContent).toContain('Shown once — save it now.')
    expect(secretBanner?.textContent).toContain('vf_live_7f31_super_secret_token_once')

    // Copy Key works
    const copyBtn = findFirst(dom.container, (el) => el.dataset.copySecret === 'true')!
    copyBtn.click()
    await flushMicrotasks()
    expect(copiedTexts).toEqual(['vf_live_7f31_super_secret_token_once'])
    expect(findFirst(dom.container, (el) => el.dataset.copySecret === 'true')?.textContent).toBe(
      'Copied!',
    )

    // Dismiss hides banner and clears secret from DOM
    const dismissBtn = findFirst(dom.container, (el) => el.dataset.dismissSecret === 'true')!
    dismissBtn.click()
    await flushMicrotasks()
    const dismissedBanner = findFirst(
      dom.container,
      (el) => el.dataset.oneTimeSecretBanner === 'true',
    )
    expect(dismissedBanner?.hidden).toBe(true)
    expect(dom.container.textContent).not.toContain('vf_live_7f31_super_secret_token_once')

    // Active key row has masked prefix and accessible aria-label on Revoke button
    const revokeBtn = findFirst(dom.container, (el) => el.dataset.revokeKeyId === 'key_cli_2')!
    expect(revokeBtn.getAttribute('aria-label')).toBe('Revoke API key: CI Runner Key')
    expect(dom.container.textContent).toContain('vf_live_7f31••••')

    // Focus Revoke button, click it -> disables button, prevents duplicate concurrent DELETE, and falls back focus to H1!
    dom.setActiveElement(revokeBtn)
    revokeBtn.click()
    // Second click on disabled button should do nothing
    const revokingBtn = findFirst(dom.container, (el) => el.dataset.revokeKeyId === 'key_cli_2')!
    expect(revokingBtn.disabled).toBe(true)
    expect(revokingBtn.textContent).toBe('Revoking…')
    revokingBtn.click()
    expect(deleteCallCount).toBe(1)

    // Focus fell back safely to <h1 tabindex="-1"> because Revoke button became disabled
    expect(dom.getActiveElement()?.tagName).toBe('H1')

    // Complete revocation
    deleteDeferred.resolve(jsonResponse({ deleted: true }, 200))
    await flushMicrotasks()

    expect(findFirst(dom.container, (el) => el.dataset.apiKeyRow === 'key_cli_2')).toBeUndefined()
    // Focus remains safely on H1 after the row is removed
    expect(dom.getActiveElement()?.tagName).toBe('H1')
  })

  it('guards against stale in-flight refresh via loadEpoch + inFlightLoadEpoch without sticking refreshing state', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    let billingGetCalls = 0
    const staleBillingRefresh = createDeferred<Response>()
    const staleKeysRefresh = createDeferred<Response>()

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        billingGetCalls += 1
        // 1 initial load + 3 fast checkout sync polls -> 5th call is the manual Refresh status click
        if (billingGetCalls <= 4) {
          return jsonResponse(makeBillingPayload({ plan: 'free', plan_label: 'Free', monthly_price_usd: 0 }))
        }
        return staleBillingRefresh.promise
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        if (billingGetCalls === 1) return jsonResponse({ keys: [makeApiKey()] })
        return staleKeysRefresh.promise
      }
      if (url === '/v1/me/billing' && method === 'PATCH') {
        return jsonResponse(makeBillingPayload({ plan: 'team', plan_label: 'Team', monthly_price_usd: 30 }))
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      search: '?checkout=success&plan=team',
      pollIntervalMs: 1,
    })
    cleanups.push(unmount)
    await new Promise((resolve) => setTimeout(resolve, 35))
    await flushMicrotasks()

    // Start background refresh (pending) from pending checkout banner
    const refreshBtn = findFirst(dom.container, (el) => el.dataset.billingRefresh === 'true')!
    refreshBtn.click()
    expect(
      findFirst(dom.container, (el) => el.dataset.billingRefresh === 'true')?.disabled,
    ).toBe(true)

    // While refresh is pending, switch plan to Team
    const teamBtn = findFirst(dom.container, (el) => el.dataset.planSwitch === 'team')!
    teamBtn.click()
    await flushMicrotasks()

    // Mutation superseded stale load and switched plan cleanly to Team
    expect(findFirst(dom.container, (el) => el.dataset.planCard === 'team')?.className).toContain(
      'is-active',
    )

    // Now resolve the stale refresh with old 'free' plan — must be ignored!
    staleBillingRefresh.resolve(
      jsonResponse(makeBillingPayload({ plan: 'free', plan_label: 'Free', monthly_price_usd: 0 })),
    )
    staleKeysRefresh.resolve(jsonResponse({ keys: [] }))
    await flushMicrotasks()

    expect(findFirst(dom.container, (el) => el.dataset.planCard === 'team')?.className).toContain(
      'is-active',
    )
    expect(findFirst(dom.container, (el) => el.dataset.planCard === 'free')?.className).not.toContain(
      'is-active',
    )
  })

  it('renders XSS payloads safely as literal text, truncates long Unicode errors, and cleans up on unmount', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const xssName = '<img src=x onerror=alert(1)>'
    const longUnicodeErr = `💥`.repeat(260)
    const externalController = new AbortController()
    let seenSignal: AbortSignal | undefined

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      seenSignal = init?.signal ?? undefined
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(makeBillingPayload())
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({ keys: [makeApiKey({ name: xssName })] })
      }
      if (url === '/v1/me/billing' && method === 'PATCH') {
        return jsonResponse({ error: longUnicodeErr }, 400)
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      signal: externalController.signal,
    })
    await flushMicrotasks()

    // Zero injected <img> tags; XSS payload rendered purely as textContent
    expect(walkElements(dom.container, (el) => el.tagName === 'IMG')).toHaveLength(0)
    expect(dom.container.textContent).toContain(xssName)

    // Trigger error with > 240 emoji code points -> truncated cleanly & aria-live="assertive"
    const proBtn = findFirst(dom.container, (el) => el.dataset.planSwitch === 'pro')!
    proBtn.click()
    await flushMicrotasks()

    const globalErr = findFirst(dom.container, (el) => el.dataset.billingFeedback === 'global')
    expect(globalErr?.hidden).toBe(false)
    expect(globalErr?.getAttribute('aria-live')).toBe('assertive')
    expect(globalErr?.getAttribute('role')).toBe('alert')
    expect(Array.from(globalErr?.textContent ?? '')).toHaveLength(240)

    // Unmount aborts signal and removes DOM children
    unmount()
    expect(seenSignal?.aborted).toBe(true)
    expect(dom.container.children).toHaveLength(0)
  })

  it('handles 401 load errors with Sign In navigation CTA', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const navigated: string[] = []
    const fetchMock: typeof fetch = async () => jsonResponse({ error: 'Unauthorized' }, 401)

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      onNavigate: (path) => navigated.push(path),
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    const errorPanel = findFirst(dom.container, (el) => el.dataset.billingState === 'error')
    expect(errorPanel?.getAttribute('aria-live')).toBe('assertive')
    const signInBtn = findFirst(dom.container, (el) => el.dataset.focusKey === 'billing-signin')
    expect(signInBtn).toBeDefined()
    signInBtn!.click()
    expect(navigated).toEqual(['/login?next=%2Fsettings%2Fbilling'])
  })

  it('formats missing or invalid API key created_at dates as Unknown', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const fetchMock: typeof fetch = async (input) => {
      const url = String(input)
      if (url === '/v1/me/billing') return jsonResponse(makeBillingPayload())
      if (url === '/v1/me/api-keys') {
        return jsonResponse({
          keys: [
            makeApiKey({ id: 'key_missing', name: 'Missing Date Key', created_at: '' }),
            makeApiKey({ id: 'key_invalid', name: 'Invalid Date Key', created_at: 'not-a-date' }),
          ],
        })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    const missingRow = findFirst(dom.container, (el) => el.dataset.apiKeyRow === 'key_missing')
    const invalidRow = findFirst(dom.container, (el) => el.dataset.apiKeyRow === 'key_invalid')
    expect(missingRow?.textContent).toContain('Created Unknown')
    expect(missingRow?.textContent).not.toContain('Just now')
    expect(invalidRow?.textContent).toContain('Created Unknown')
    expect(invalidRow?.textContent).not.toContain('not-a-date')
  })

  it('falls back to top-level parsed.message when parsed.error object lacks a message string', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') return jsonResponse(makeBillingPayload())
      if (url === '/v1/me/api-keys' && method === 'GET') return jsonResponse({ keys: [] })
      if (url === '/v1/me/billing' && method === 'PATCH') {
        return jsonResponse(
          { error: { code: 'plan_locked' }, message: 'Plan switch temporarily locked by admin.' },
          409,
        )
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    findFirst(dom.container, (el) => el.dataset.planSwitch === 'pro')!.click()
    await flushMicrotasks()

    const globalErr = findFirst(dom.container, (el) => el.dataset.billingFeedback === 'global')
    expect(globalErr?.hidden).toBe(false)
    expect(globalErr?.getAttribute('aria-live')).toBe('assertive')
    expect(globalErr?.textContent).toBe('Plan switch temporarily locked by admin.')
  })

  it('clears one-time API key secret and rendered DOM immediately when external AbortSignal aborts', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const externalController = new AbortController()
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') return jsonResponse(makeBillingPayload())
      if (url === '/v1/me/api-keys' && method === 'GET') return jsonResponse({ keys: [] })
      if (url === '/v1/me/api-keys' && method === 'POST') {
        return jsonResponse(
          {
            key: makeApiKey({ id: 'key_abort_1', name: 'Ephemeral CLI Key' }),
            secret: 'vf_live_ephemeral_one_time_secret_xyz',
          },
          201,
        )
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      signal: externalController.signal,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    const nameInput = findFirst(dom.container, (el) => el.id === 'vf-billing-key-name')!
    nameInput.value = 'Ephemeral CLI Key'
    nameInput.dispatch('input')
    findFirst(dom.container, (el) => el.dataset.createKeyForm === 'true')!.dispatch('submit')
    await flushMicrotasks()

    expect(dom.container.textContent).toContain('vf_live_ephemeral_one_time_secret_xyz')

    // Abort externally (without calling unmount yet) -> DOM & secret must clear immediately
    externalController.abort()
    expect(dom.container.children).toHaveLength(0)
    expect(dom.container.textContent).not.toContain('vf_live_ephemeral_one_time_secret_xyz')
  })

  it('prevents concurrent PATCH /v1/me/billing mutations between plan switch and spend alert save', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    let patchCalls = 0
    const firstPatch = createDeferred<Response>()
    const secondPatch = createDeferred<Response>()

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') return jsonResponse(makeBillingPayload())
      if (url === '/v1/me/api-keys' && method === 'GET') return jsonResponse({ keys: [] })
      if (url === '/v1/me/billing' && method === 'PATCH') {
        patchCalls += 1
        return patchCalls === 1 ? firstPatch.promise : secondPatch.promise
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    // 1. Start plan switch -> spend alert controls & submit must be disabled and blocked
    findFirst(dom.container, (el) => el.dataset.planSwitch === 'pro')!.click()
    expect(patchCalls).toBe(1)
    expect(findFirst(dom.container, (el) => el.id === 'vf-billing-cap-usd')?.disabled).toBe(true)
    expect(findFirst(dom.container, (el) => el.dataset.focusKey === 'billing-save-spend')?.disabled).toBe(true)

    findFirst(dom.container, (el) => el.dataset.spendAlertForm === 'true')!.dispatch('submit')
    expect(patchCalls).toBe(1)

    firstPatch.resolve(
      jsonResponse(makeBillingPayload({ plan: 'pro', plan_label: 'Pro', monthly_price_usd: 15 })),
    )
    await flushMicrotasks()

    // 2. Start spend alert save -> plan switch buttons must be disabled and blocked
    findFirst(dom.container, (el) => el.dataset.spendAlertForm === 'true')!.dispatch('submit')
    expect(patchCalls).toBe(2)
    expect(findFirst(dom.container, (el) => el.dataset.planSwitch === 'team')?.disabled).toBe(true)
    findFirst(dom.container, (el) => el.dataset.planSwitch === 'team')!.click()
    expect(patchCalls).toBe(2)

    secondPatch.resolve(
      jsonResponse(makeBillingPayload({ plan: 'pro', plan_label: 'Pro', monthly_price_usd: 15 })),
    )
    await flushMicrotasks()
    expect(findFirst(dom.container, (el) => el.dataset.planSwitch === 'team')?.disabled).toBe(false)
  })
  it('supports Copy cURL Command in one-time secret banner, collapsible Quick CLI/API Usage snippet, and Never used / last_used_at rendering', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const copiedTexts: string[] = []
    const prevNavigator = (globalThis as Record<string, unknown>).navigator
    Object.defineProperty(globalThis, 'navigator', {
      configurable: true,
      value: {
        clipboard: {
          writeText: async (text: string) => {
            copiedTexts.push(text)
          },
        },
      },
    })
    cleanups.push(() => {
      if (prevNavigator === undefined) {
        delete (globalThis as Record<string, unknown>).navigator
      } else {
        Object.defineProperty(globalThis, 'navigator', {
          configurable: true,
          value: prevNavigator,
        })
      }
    })

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(makeBillingPayload())
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({
          keys: [
            makeApiKey({
              id: 'key-used',
              name: 'CI Runner',
              prefix: 'vf_live_used12',
              last_used_at: '2026-12-17T10:15:00Z',
            }),
            makeApiKey({
              id: 'key-unused',
              name: 'Fresh Local Key',
              prefix: 'vf_live_new999',
            }),
          ],
        })
      }
      if (url === '/v1/me/api-keys' && method === 'POST') {
        return jsonResponse(
          {
            key: makeApiKey({
              id: 'key-created',
              name: 'Release Script',
              prefix: 'vf_live_rel123',
            }),
            secret: 'vf_live_rel123_supersecret',
          },
          201,
        )
      }
      return jsonResponse({ error: 'Not found' }, 404)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    // 1. Both used and unused API keys display clear last_used_at status
    const usedRow = findFirst(dom.container, (el) => el.dataset.apiKeyRow === 'key-used')!
    const unusedRow = findFirst(dom.container, (el) => el.dataset.apiKeyRow === 'key-unused')!
    const usedStatus = findFirst(usedRow, (el) => el.dataset.apiKeyLastUsed === 'used')
    const unusedStatus = findFirst(unusedRow, (el) => el.dataset.apiKeyLastUsed === 'never')
    expect(usedStatus?.textContent).toContain('Last used ')
    expect(usedStatus?.textContent).toContain('2026')
    expect(unusedStatus?.textContent).toBe('Never used')

    // 2. Quick CLI / API Usage collapsible <details> renders masked Bearer header & auto-update note
    const usageDetails = findFirst(dom.container, (el) => el.dataset.apiUsageDetails === 'true')!
    expect(usageDetails.tagName).toBe('DETAILS')
    expect(usageDetails.textContent).toContain('Quick CLI / API Usage')
    expect(usageDetails.textContent).toContain('vf_live_••••••••')
    expect(usageDetails.textContent).toContain('last_used_at')
    const snippetEl = findFirst(usageDetails, (el) => el.dataset.apiUsageSnippet === 'true')!
    expect(snippetEl.textContent).toContain('https://veriforge.sieralabs.com/v1/open/reviews')
    expect(snippetEl.textContent).toContain('-H "Authorization: Bearer vf_live_••••••••"')

    // 3. Create API key -> secret banner shows Copy cURL Command alongside Copy Key
    const nameInput = findFirst(dom.container, (el) => el.id === 'vf-billing-key-name')!
    nameInput.value = 'Release Script'
    nameInput.dispatch('input')
    findFirst(dom.container, (el) => el.dataset.createKeyForm === 'true')!.dispatch('submit')
    await flushMicrotasks()

    const secretBanner = findFirst(dom.container, (el) => el.dataset.oneTimeSecretBanner === 'true')!
    expect(secretBanner.hidden).toBe(false)
    expect(secretBanner.textContent).toContain('Dashboard, Analytics, and Triage')

    const copyCurlBtn = findFirst(secretBanner, (el) => el.dataset.copyCurl === 'true')!
    expect(copyCurlBtn.textContent).toBe('Copy cURL Command')
    copyCurlBtn.click()
    await flushMicrotasks()

    expect(copiedTexts).toHaveLength(1)
    expect(copiedTexts[0]).toContain('POST https://veriforge.sieralabs.com/v1/open/reviews')
    expect(copiedTexts[0]).toContain('-H "Authorization: Bearer vf_live_rel123_supersecret"')
    expect(
      findFirst(dom.container, (el) => el.dataset.copyCurl === 'true')?.textContent,
    ).toBe('Copied cURL!')
    // Static Quick CLI snippet never leaks the live secret
    expect(
      findFirst(dom.container, (el) => el.dataset.apiUsageSnippet === 'true')?.textContent,
    ).not.toContain('vf_live_rel123_supersecret')
  })

  it('starts Dodo Checkout with loading state, credentials: include, and rejects unsafe redirect URLs', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const redirectedUrls: string[] = []
    const checkoutDeferred = createDeferred<Response>()
    let checkoutCallCount = 0
    const checkoutRequests: Array<{ init?: RequestInit }> = []

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(
          makeBillingPayload({
            plan: 'free',
            plan_label: 'Free',
            monthly_price_usd: 0,
            provider: 'dodo',
            checkout_enabled: true,
            checkout_mode: 'test',
            portal_enabled: false,
            subscription_status: 'none',
          }),
        )
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({ keys: [] })
      }
      if (url === '/v1/me/billing/checkout' && method === 'POST') {
        checkoutCallCount += 1
        checkoutRequests.push({ init })
        if (checkoutCallCount === 1) {
          return checkoutDeferred.promise
        }
        return jsonResponse({
          session_id: 'cs_unsafe',
          checkout_url: 'javascript:alert(1)',
          plan: 'team',
          mode: 'test',
        })
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      onExternalRedirect: (url) => redirectedUrls.push(url),
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    // Subtle provider caption + subtle Test environment caption (no loud amber TEST MODE badge)
    expect(findFirst(dom.container, (el) => el.dataset.paymentProvider === 'dodo')?.textContent).toBe(
      'Billing powered by Dodo Payments',
    )
    expect(findFirst(dom.container, (el) => el.dataset.checkoutMode === 'test')?.textContent).toBe(
      'Test environment',
    )
    expect(dom.container.textContent).not.toContain('TEST MODE')
    expect(findFirst(dom.container, (el) => el.dataset.subscriptionStatus === 'free')?.textContent).toBe(
      'Free Tier',
    )
    expect(findFirst(dom.container, (el) => el.dataset.openPortal === 'true')).toBeUndefined()

    const proBtn = findFirst(dom.container, (el) => el.dataset.planCheckout === 'pro')!
    const teamBtn = findFirst(dom.container, (el) => el.dataset.planCheckout === 'team')!
    expect(proBtn.textContent).toBe('Upgrade to Pro ($15/mo)')
    expect(teamBtn.textContent).toBe('Upgrade to Team ($30/seat/mo)')

    // Click Upgrade to Pro -> shows loading state while pending
    proBtn.click()
    const loadingProBtn = findFirst(dom.container, (el) => el.dataset.planCheckout === 'pro')!
    expect(loadingProBtn.textContent).toBe('Redirecting to Dodo Checkout…')
    expect(loadingProBtn.disabled).toBe(true)

    checkoutDeferred.resolve(
      jsonResponse({
        session_id: 'cs_test_1',
        checkout_url: 'https://test.checkout.dodopayments.com/session/cs_test_1',
        plan: 'pro',
        mode: 'test',
      }),
    )
    await flushMicrotasks()

    expect(checkoutRequests[0]?.init?.credentials).toBe('include')
    expect(JSON.parse(String(checkoutRequests[0]?.init?.body))).toEqual({ plan: 'pro' })
    expect(redirectedUrls).toEqual(['https://test.checkout.dodopayments.com/session/cs_test_1'])

    // Checkout success re-renders button back to enabled idle state (no stuck disabled button)
    const restoredProBtn = findFirst(dom.container, (el) => el.dataset.planCheckout === 'pro')!
    expect(restoredProBtn.disabled).toBe(false)
    expect(restoredProBtn.textContent).toBe('Upgrade to Pro ($15/mo)')

    // Test unsafe redirect URL rejection directly
    findFirst(dom.container, (el) => el.dataset.planCheckout === 'team')!.click()
    await flushMicrotasks()

    // Must NOT redirect to javascript: URL and must surface assertive error banner
    expect(redirectedUrls).toEqual(['https://test.checkout.dodopayments.com/session/cs_test_1'])
    const globalErr = findFirst(dom.container, (el) => el.dataset.billingFeedback === 'global')
    expect(globalErr?.hidden).toBe(false)
    expect(globalErr?.getAttribute('role')).toBe('alert')
    expect(globalErr?.textContent).toContain('HTTPS')
  })

  it('opens Dodo Customer Portal when portal_enabled is true, routes Free downgrade to portal, and renders invoices table', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const redirectedUrls: string[] = []
    let portalCalls = 0
    const portalDeferred = createDeferred<Response>()

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(
          makeBillingPayload({
            plan: 'pro',
            plan_label: 'Pro',
            monthly_price_usd: 15,
            provider: 'dodo',
            checkout_enabled: true,
            checkout_mode: 'live',
            portal_enabled: true,
            subscription_status: 'active',
            current_period_end: '2027-01-17T00:00:00Z',
            invoices: [
              {
                id: 'inv_dodo_1',
                period: 'Dec 2026',
                amount_usd: 15,
                status: 'paid',
                issued_at: '2026-12-17T00:00:00Z',
              },
            ],
          }),
        )
      }
      if (url === '/v1/me/api-keys' && method === 'GET') {
        return jsonResponse({ keys: [] })
      }
      if (url === '/v1/me/billing/portal' && method === 'POST') {
        portalCalls += 1
        expect(init?.credentials).toBe('include')
        expect(JSON.parse(String(init?.body))).toEqual({})
        if (portalCalls === 1) return portalDeferred.promise
        return jsonResponse({ error: 'Portal temporarily unavailable.' }, 503)
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      onExternalRedirect: (url) => redirectedUrls.push(url),
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    // Live mode does NOT show TEST MODE badge
    expect(findFirst(dom.container, (el) => el.dataset.checkoutMode === 'test')).toBeUndefined()
    expect(findFirst(dom.container, (el) => el.dataset.subscriptionStatus === 'active')?.textContent).toBe(
      'Active',
    )
    expect(findFirst(dom.container, (el) => el.dataset.subscriptionRenewal === 'true')?.textContent).toContain(
      'Renews',
    )

    // Free plan button guides paid Dodo subscriber to Billing Portal
    const freePortalBtn = findFirst(dom.container, (el) => el.dataset.planPortalCancel === 'true')!
    expect(freePortalBtn.textContent).toBe('Manage / Cancel in Billing Portal ↗')

    // Invoices table renders real paid invoice row
    const invoiceTable = findFirst(dom.container, (el) => el.dataset.invoicesTable === 'true')!
    expect(invoiceTable.tagName).toBe('TABLE')
    const invRow = findFirst(invoiceTable, (el) => el.dataset.invoiceId === 'inv_dodo_1')!
    expect(invRow.textContent).toContain('Dec 2026')
    expect(invRow.textContent).toContain('$15')
    expect(invRow.textContent).toContain('Paid')

    // Click Manage Subscription & Invoices -> loading state -> redirect
    const portalBtn = findFirst(dom.container, (el) => el.dataset.openPortal === 'true')!
    expect(portalBtn.textContent).toBe('Manage Subscription & Invoices ↗')
    portalBtn.click()
    expect(
      findFirst(dom.container, (el) => el.dataset.openPortal === 'true')?.textContent,
    ).toBe('Opening Billing Portal…')

    portalDeferred.resolve(
      jsonResponse({ url: 'https://customer.dodopayments.com/portal/sess_live_99' }),
    )
    await flushMicrotasks()
    expect(redirectedUrls).toEqual(['https://customer.dodopayments.com/portal/sess_live_99'])

    // Portal success re-renders button back to enabled idle state
    const restoredPortalBtn = findFirst(dom.container, (el) => el.dataset.openPortal === 'true')!
    expect(restoredPortalBtn.disabled).toBe(false)
    expect(restoredPortalBtn.textContent).toBe('Manage Subscription & Invoices ↗')

    // Test inline error handling on portal failure directly
    restoredPortalBtn.click()
    await flushMicrotasks()

    const portalErr = findFirst(dom.container, (el) => el.dataset.billingFeedback === 'portal')
    expect(portalErr?.hidden).toBe(false)
    expect(portalErr?.getAttribute('role')).toBe('alert')
    expect(portalErr?.textContent).toBe('Portal temporarily unavailable.')
  })

  it('handles ?checkout=success&plan=pro with syncing banner, history.replaceState scrub, polling until active, and unmount abort safety', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const replacedUrls: string[] = []
    const prevWindow = (globalThis as Record<string, unknown>).window
    ;(globalThis as Record<string, unknown>).window = {
      location: {
        pathname: '/settings/billing',
        search: '?checkout=success&plan=pro&tab=overview',
        hash: '#plans',
        assign: () => {},
      },
      history: {
        state: { idx: 1 },
        replaceState: (_state: unknown, _title: string, url: string) => {
          replacedUrls.push(url)
        },
      },
    }
    cleanups.push(() => {
      ;(globalThis as Record<string, unknown>).window = prevWindow
    })

    let billingGetCount = 0
    const fetchMock: typeof fetch = async (input) => {
      const url = String(input)
      if (url === '/v1/me/billing') {
        billingGetCount += 1
        // 1st + 2nd calls still show free; 3rd call (2nd poll) reflects webhook activation!
        if (billingGetCount < 3) {
          return jsonResponse(
            makeBillingPayload({
              plan: 'free',
              plan_label: 'Free',
              monthly_price_usd: 0,
              checkout_enabled: true,
              subscription_status: 'none',
            }),
          )
        }
        return jsonResponse(
          makeBillingPayload({
            plan: 'pro',
            plan_label: 'Pro',
            monthly_price_usd: 15,
            checkout_enabled: true,
            portal_enabled: true,
            subscription_status: 'active',
          }),
        )
      }
      if (url === '/v1/me/api-keys') return jsonResponse({ keys: [] })
      return jsonResponse({ error: 'unexpected' }, 404)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      pollIntervalMs: 5,
    })
    cleanups.push(unmount)

    // Immediately scrubbed checkout & plan params while keeping tab=overview and #plans
    expect(replacedUrls).toEqual(['/settings/billing?tab=overview#plans'])

    // Syncing emerald banner shown immediately even during initial loading
    const initialBanner = findFirst(dom.container, (el) => el.dataset.checkoutBanner === 'true')!
    expect(initialBanner.dataset.checkoutBannerState).toBe('syncing')
    expect(initialBanner.textContent).toContain(
      'Payment received — syncing your Veriforge Pro subscription…',
    )

    // Wait for short poll cycles to complete
    await new Promise((resolve) => setTimeout(resolve, 60))
    await flushMicrotasks()

    expect(billingGetCount).toBe(3)
    const activeBanner = findFirst(dom.container, (el) => el.dataset.checkoutBanner === 'true')!
    expect(activeBanner.dataset.checkoutBannerState).toBe('active')
    expect(activeBanner.textContent).toContain('Veriforge Pro subscription is now active')

    // Dismissing checkout banner removes it and restores keyboard focus to H1
    const dismissBannerBtn = findFirst(
      activeBanner,
      (el) => el.dataset.dismissCheckoutBanner === 'true',
    )!
    dom.setActiveElement(dismissBannerBtn)
    dismissBannerBtn.click()
    expect(findFirst(dom.container, (el) => el.dataset.checkoutBanner === 'true')).toBeUndefined()
    expect(dom.getActiveElement()?.tagName).toBe('H1')

    // Verify unmount aborts pending checkout sync poll cleanly without firing extra fetches
    let abortedPollCount = 0
    const abortDom = createFakeDom()
    cleanups.push(abortDom.restore)
    const abortFetch: typeof fetch = async (input) => {
      const url = String(input)
      if (url === '/v1/me/billing') {
        abortedPollCount += 1
        return jsonResponse(makeBillingPayload({ plan: 'free', checkout_enabled: true }))
      }
      if (url === '/v1/me/api-keys') return jsonResponse({ keys: [] })
      return jsonResponse({ error: 'unexpected' }, 404)
    }
    const unmountAbort = mountBillingPage(abortDom.container as unknown as HTMLElement, {
      fetchImpl: abortFetch,
      search: '?checkout=success&plan=team',
      pollIntervalMs: 25,
    })
    await flushMicrotasks()
    expect(abortedPollCount).toBe(1)
    unmountAbort()
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(abortedPollCount).toBe(1)
  })

  it('highlights and focuses the target upgrade card for ?upgrade=team and preserves legacy PATCH when checkout_enabled is false', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const patchBodies: unknown[] = []
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url === '/v1/me/billing' && method === 'GET') {
        return jsonResponse(
          makeBillingPayload({
            plan: 'free',
            plan_label: 'Free',
            monthly_price_usd: 0,
            checkout_enabled: false,
            provider: 'manual',
          }),
        )
      }
      if (url === '/v1/me/api-keys' && method === 'GET') return jsonResponse({ keys: [] })
      if (url === '/v1/me/billing' && method === 'PATCH') {
        patchBodies.push(JSON.parse(String(init?.body)))
        return jsonResponse(
          makeBillingPayload({
            plan: 'team',
            plan_label: 'Team',
            monthly_price_usd: 30,
            checkout_enabled: false,
            provider: 'manual',
          }),
        )
      }
      return jsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      search: '?upgrade=team',
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    const teamCard = findFirst(dom.container, (el) => el.dataset.planCard === 'team')!
    expect(teamCard.className).toContain('is-upgrade-target')
    expect(teamCard.dataset.upgradeHighlight).toBe('true')
    expect(teamCard.textContent).toContain('Selected Upgrade')

    // Auto-focused the Team CTA button on initial load
    expect(dom.getActiveElement()?.dataset.planSwitch).toBe('team')

    // checkout_enabled: false keeps legacy PATCH /v1/me/billing behavior
    const teamBtn = findFirst(dom.container, (el) => el.dataset.planSwitch === 'team')!
    expect(teamBtn.textContent).toBe('Switch Plan')
    teamBtn.click()
    await flushMicrotasks()

    expect(patchBodies).toEqual([{ plan: 'team' }])
    expect(findFirst(dom.container, (el) => el.dataset.planCard === 'team')?.className).toContain(
      'is-active',
    )
  })

  it('switches left vertical sub-nav focused panes (Plans & Usage, Spend Alerts, API Keys, Invoices) and auto-selects Plans & Usage on ?upgrade=pro', async () => {
    const dom = createFakeDom()
    cleanups.push(dom.restore)

    const fetchMock: typeof fetch = async (input) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url === '/v1/me/billing') return jsonResponse(makeBillingPayload())
      if (url === '/v1/me/api-keys') return jsonResponse({ keys: [] })
      throw new Error(`Unexpected URL ${url}`)
    }

    const unmount = mountBillingPage(dom.container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
      search: '?tab=invoices&upgrade=pro',
    })
    cleanups.push(unmount)
    await flushMicrotasks()

    const split = findFirst(dom.container, (el) => el.className.includes('vf-ds-split'))
    expect(split).toBeDefined()
    const subnavBtns = walkElements(dom.container, (el) => Boolean(el.dataset.billingTab))
    expect(subnavBtns.map((b) => b.dataset.billingTab)).toEqual([
      'plans',
      'spend-alerts',
      'api-keys',
      'invoices',
    ])
    expect(subnavBtns.map((b) => b.textContent)).toEqual([
      'Plans & Usage',
      'Spend Alerts',
      'API Keys',
      'Invoices',
    ])

    const paneHidden = (id: string): boolean =>
      Boolean(findFirst(dom.container, (el) => el.dataset.billingPane === id)?.hidden)

    // ?upgrade=pro overrides ?tab=invoices to auto-select Plans & Usage
    expect(paneHidden('plans')).toBe(false)
    expect(paneHidden('spend-alerts')).toBe(true)
    expect(paneHidden('api-keys')).toBe(true)
    expect(paneHidden('invoices')).toBe(true)

    for (const tabId of ['spend-alerts', 'api-keys', 'invoices', 'plans'] as const) {
      const btn = findFirst(dom.container, (el) => el.dataset.billingTab === tabId)!
      btn.focus()
      btn.click()
      expect(dom.getActiveElement()?.dataset.focusKey).toBe(`billing-tab-${tabId}`)
      expect(paneHidden(tabId)).toBe(false)
      for (const otherId of ['plans', 'spend-alerts', 'api-keys', 'invoices'] as const) {
        if (otherId !== tabId) {
          expect(paneHidden(otherId)).toBe(true)
        }
      }
    }
  })
})

describe('billing-page static security, accessibility, and CSS audits', () => {
  it('never uses innerHTML, outerHTML, insertAdjacentHTML, web storage, or direct CSS imports', () => {
    expect(billingPageSource).not.toMatch(/\binnerHTML\b|\bouterHTML\b|\binsertAdjacentHTML\b/)
    expect(billingPageSource).not.toMatch(/\blocalStorage\b|\bsessionStorage\b/)
    expect(billingPageSource).not.toMatch(/import\s+['"][^'"]+\.css['"]/)
  })

  it('enforces top-level [hidden], Light/Dark semantic tokens, bordered tables, and :focus-visible in billing.css', () => {
    expect(billingCss).toMatch(/\[hidden\]\s*\{[^}]*display:\s*none\s*!important/s)
    expect(billingCss).toContain('color-scheme: inherit;')
    expect(billingCss).toContain('var(--bg-surface)')
    expect(billingCss).toContain('var(--border-subtle)')
    expect(billingCss).toContain('var(--text-primary)')
    expect(billingCss).toContain(':focus-visible')
    expect(billingCss).not.toContain('.vf-billing-btn-amber')
    expect(billingCss).not.toContain('color-scheme: dark')
    expect(billingCss).not.toMatch(/#09090b|#0d0d10|#111114|#f4f4f5|#a1a1aa|rgba\(255,\s*255,\s*255/i)
  })
})
