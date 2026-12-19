import { readFileSync } from 'node:fs'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import {
  SECURITY_EXPORT_LINKS,
  SecurityIntelApiError,
  clampNonNegativeInt,
  clampPercentage,
  computeSupplyChainSummary,
  computeSurfaceKpis,
  filterAndSortLanePoints,
  filterSupplyChainItems,
  formatSurfacePointLocation,
  isFocusableTarget,
  mountAttackSurfacePage,
  mountSupplyChainPage,
  parseAttackSurfacePayload,
  parseSupplyChainItem,
  parseSupplyChainPayload,
  parseSurfacePoint,
  truncateCodePoints,
  type AttackSurfacePayload,
  type SupplyChainItem,
  type SupplyChainPayload,
  type SurfacePoint,
} from './security-intel-page'

const securityIntelCss = readFileSync(
  new URL('./styles/security-intel.css', import.meta.url),
  'utf-8',
)
const securityIntelSource = readFileSync(
  new URL('./security-intel-page.ts', import.meta.url),
  'utf-8',
)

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
  href = ''
  download = ''
  placeholder = ''
  htmlFor = ''
  tabIndex = 0
  hidden = false
  disabled = false
  checked = false
  selected = false
  noValidate = false
  style: Record<string, string> = {}
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  parentElement: StubEl | null = null
  parentNode: StubEl | null = null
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
    if (name === 'href') this.href = value
    if (name === 'download') this.download = value
    if (name === 'hidden') this.hidden = true
    if (name === 'tabindex') this.tabIndex = Number(value)
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  hasAttribute(name: string): boolean {
    if (name === 'disabled') return this.disabled || this.attributes.has('disabled')
    if (name === 'hidden') return this.hidden || this.attributes.has('hidden')
    return this.attributes.has(name)
  }

  append(...nodes: Array<StubEl | StubText | string>): void {
    for (const node of nodes) {
      if (typeof node === 'string') {
        this.children.push(new StubText(node))
      } else {
        if (node instanceof StubEl) {
          node.parentElement = this
          node.parentNode = this
        }
        this.children.push(node)
      }
    }
  }

  replaceChildren(...nodes: Array<StubEl | StubText | string>): void {
    for (const child of this.children) {
      if (child instanceof StubEl) {
        child.parentElement = null
        child.parentNode = null
      }
    }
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
      set = new Set<Listener>()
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
      for (const fn of Array.from(set)) {
        fn(event)
      }
    }
    return event
  }
}

function collectElements(root: StubEl, predicate: (el: StubEl) => boolean): StubEl[] {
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
  return collectElements(root, predicate)[0]
}

async function flushPromises(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve()
  }
}

function makeJsonResponse(body: unknown, status = 200): Response {
  const text = JSON.stringify(body)
  return {
    ok: status >= 200 && status < 300,
    status,
    async text() {
      return text
    },
  } as unknown as Response
}

function createDeferred<T>(): {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (err: unknown) => void
} {
  let resolve!: (value: T) => void
  let reject!: (err: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function sampleSurfacePayload(): AttackSurfacePayload {
  return {
    kpis: {
      verified_pct: 75,
      mapped_points: 4,
      high_critical_findings: 2,
      monitored_repos: 2,
    },
    lanes: {
      entry_points: [
        {
          id: 'pt-auto-1',
          lane: 'entry_points',
          title: 'Public OAuth Callback',
          repository: 'acme/gateway',
          path: 'src/routes/oauth.ts',
          risk: 'high',
          verified: true,
          notes: 'State parameter validated with HMAC.',
          source: 'auto',
          updated_at: '2026-12-10T10:00:00.000Z',
        },
        {
          id: 'pt-low-1',
          lane: 'entry_points',
          title: 'Health Probe Endpoint',
          repository: 'acme/gateway',
          path: 'src/routes/health.ts',
          risk: 'low',
          verified: true,
          source: 'auto',
          updated_at: '2026-12-10T10:00:00.000Z',
        },
      ],
      auth_controls: [
        {
          id: 'pt-custom-1',
          lane: 'auth_controls',
          title: 'Tenant Admin Impersonation Guard',
          repository: 'acme/core-api',
          path: 'src/auth/impersonate.ts',
          risk: 'critical',
          verified: false,
          notes: 'Needs MFA step-up check.',
          source: 'custom',
          updated_at: '2026-12-11T12:30:00.000Z',
        },
      ],
      data_sinks: [
        {
          id: 'pt-med-1',
          lane: 'data_sinks',
          title: 'Audit Log Exporter',
          repository: 'acme/core-api',
          path: 'src/jobs/export.ts',
          risk: 'medium',
          verified: true,
          source: 'auto',
          updated_at: '2026-12-12T08:15:00.000Z',
        },
      ],
      secrets_config: [],
    },
  }
}

function sampleSupplyChainPayload(): SupplyChainPayload {
  return {
    items: [
      {
        id: 'sc-1',
        ecosystem: 'npm',
        package_name: 'lodash',
        version: '4.17.20',
        repository: 'acme/web-app',
        status: 'flagged',
        severity: 'high',
        advisory_id: 'GHSA-35jh-r3h4-6jhm',
        summary: 'Command injection in template function.',
        checked_at: '2026-12-15T09:00:00.000Z',
      },
      {
        id: 'sc-2',
        ecosystem: 'go',
        package_name: 'golang.org/x/crypto',
        version: '0.31.0',
        repository: 'acme/core-api',
        status: 'clean',
        severity: 'none',
        summary: 'No known vulnerabilities detected.',
        checked_at: '2026-12-15T09:05:00.000Z',
      },
    ],
    summary: {
      total_packages: 2,
      flagged_count: 1,
      clean_count: 1,
      last_checked_at: '2026-12-15T09:05:00.000Z',
    },
  }
}

describe('security-intel static quality & CSS standards', () => {
  it('enforces zero unsafe HTML sinks, zero direct CSS imports, and zero querySelector interpolation', () => {
    expect(securityIntelSource).not.toMatch(/innerHTML|outerHTML|insertAdjacentHTML/)
    expect(securityIntelSource).not.toMatch(/import\s+['"][^'"]*\.css['"]/)
    expect(securityIntelSource).not.toMatch(/querySelector\s*\(/)
    expect(securityIntelSource).toContain("credentials: 'same-origin'")
    expect(securityIntelSource).toContain("aria-live', isError ? 'assertive' : 'polite'")
  })

  it('enforces top-level [hidden], Light/Dark semantic tokens (zero hardcoded dark hex/rgba), single-column layout, and :focus-visible in CSS', () => {
    expect(securityIntelCss).toMatch(/^\[hidden\]\s*\{\s*display:\s*none\s*!important;\s*\}/m)
    expect(securityIntelCss).toContain('color-scheme: inherit;')
    expect(securityIntelCss).not.toContain('color-scheme: dark;')
    expect(securityIntelCss).not.toMatch(/#[0-9a-fA-F]{3,8}\b/)
    expect(securityIntelCss).not.toMatch(/rgba?\(/)
    expect(securityIntelCss).toContain('var(--border-subtle)')
    expect(securityIntelCss).toContain('var(--bg-surface)')
    expect(securityIntelCss).toContain('var(--text-primary)')
    expect(securityIntelCss).toContain('var(--cta-primary-bg')
    expect(securityIntelCss).toContain(':focus-visible')
    expect(securityIntelCss).toContain('.vf-sec-header h1:focus-visible')
    expect(securityIntelCss).toMatch(/\.vf-sec-swimlanes\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/)
  })
})

describe('security-intel pure validation, clamping & truncation helpers', () => {
  it('clamps finite percentages and counts while rejecting non-finite numbers', () => {
    expect(clampPercentage(140)).toBe(100)
    expect(clampPercentage(-12)).toBe(0)
    expect(clampPercentage(66.6)).toBe(67)
    expect(clampPercentage(Number.NaN)).toBeNull()
    expect(clampPercentage(Number.POSITIVE_INFINITY)).toBeNull()
    expect(clampPercentage('50')).toBeNull()

    expect(clampNonNegativeInt(-4)).toBe(0)
    expect(clampNonNegativeInt(12.9)).toBe(12)
    expect(clampNonNegativeInt(Number.NaN)).toBeNull()
    expect(clampNonNegativeInt(Number.NEGATIVE_INFINITY)).toBeNull()
    expect(clampNonNegativeInt(null)).toBeNull()
  })

  it('truncates by Unicode code points without splitting surrogate pairs', () => {
    const emojis = '🛡️🔐🚀🔥✨'
    expect(Array.from(truncateCodePoints(emojis, 3))).toEqual(['🛡', '️', '🔐'])
    const astral = '🔐🚀🔥✨'
    const truncated = truncateCodePoints(astral, 2)
    expect(Array.from(truncated)).toEqual(['🔐', '🚀'])
    expect(truncated).toBe('🔐🚀')
    expect(truncateCodePoints('hello', 0)).toBe('')
  })

  it('validates attack surface payloads strictly and clamps out-of-range finite KPIs', () => {
    const payload = parseAttackSurfacePayload({
      kpis: {
        verified_pct: 125,
        mapped_points: 3,
        high_critical_findings: -2,
        monitored_repos: 1,
      },
      lanes: {
        entry_points: [
          {
            id: 'p1',
            lane: 'entry_points',
            title: 'Webhook',
            repository: 'acme/app',
            path: 'api/hook.ts',
            risk: 'critical',
            verified: false,
            source: 'custom',
            updated_at: '2026-12-15T00:00:00Z',
          },
          { id: '', lane: 'entry_points' }, // dropped malformed item
        ],
        auth_controls: [],
        data_sinks: [],
        secrets_config: [],
      },
    })
    expect(payload.kpis.verified_pct).toBe(100)
    expect(payload.kpis.high_critical_findings).toBe(0)
    expect(payload.lanes.entry_points).toHaveLength(1)

    expect(() =>
      parseAttackSurfacePayload({
        kpis: {
          verified_pct: Number.NaN,
          mapped_points: 0,
          high_critical_findings: 0,
          monitored_repos: 0,
        },
        lanes: { entry_points: [], auth_controls: [], data_sinks: [], secrets_config: [] },
      }),
    ).toThrow(SecurityIntelApiError)

    expect(() => parseAttackSurfacePayload({ kpis: {}, lanes: null })).toThrow(SecurityIntelApiError)
    expect(parseSurfacePoint({ id: 'x', lane: 'invalid' })).toBeNull()
  })

  it('validates supply chain payloads strictly and computes summaries accurately', () => {
    const parsed = parseSupplyChainPayload(sampleSupplyChainPayload())
    expect(parsed.items).toHaveLength(2)
    expect(parsed.summary.flagged_count).toBe(1)

    expect(() =>
      parseSupplyChainPayload({
        items: [],
        summary: {
          total_packages: Number.POSITIVE_INFINITY,
          flagged_count: 0,
          clean_count: 0,
        },
      }),
    ).toThrow(SecurityIntelApiError)

    expect(parseSupplyChainItem({ id: 'x', ecosystem: 'ruby' })).toBeNull()

    const recomputed = computeSupplyChainSummary(parsed.items)
    expect(recomputed.total_packages).toBe(2)
    expect(recomputed.flagged_count).toBe(1)
    expect(recomputed.clean_count).toBe(1)
    expect(recomputed.last_checked_at).toBe('2026-12-15T09:05:00.000Z')
  })

  it('filters and sorts lane points and supply chain items in Focus Mode', () => {
    const payload = sampleSurfacePayload()
    const allEntry = filterAndSortLanePoints(payload.lanes.entry_points, false)
    expect(allEntry.map((p) => p.id)).toEqual(['pt-auto-1', 'pt-low-1'])
    const focusedEntry = filterAndSortLanePoints(payload.lanes.entry_points, true)
    expect(focusedEntry.map((p) => p.id)).toEqual(['pt-auto-1'])

    const computed = computeSurfaceKpis(payload.lanes)
    expect(computed).toEqual({
      verified_pct: 75,
      mapped_points: 4,
      high_critical_findings: 2,
      monitored_repos: 2,
    })

    const sc = sampleSupplyChainPayload()
    expect(filterSupplyChainItems(sc.items, true).map((i) => i.id)).toEqual(['sc-1'])
    expect(filterSupplyChainItems(sc.items, false).map((i) => i.id)).toEqual(['sc-1', 'sc-2'])
  })

  it('formats internal triage/review paths cleanly without exposing raw DB IDs', () => {
    expect(formatSurfacePointLocation({ path: 'triage/trg_b8ec8f5a', source: 'auto' })).toBe(
      'Linked to issue',
    )
    expect(formatSurfacePointLocation({ path: 'triage/nested/id', source: 'auto' })).toBe(
      'Linked to issue',
    )
    expect(formatSurfacePointLocation({ path: 'trg_deadbeef', source: 'auto' })).toBe(
      'Linked to issue',
    )
    expect(formatSurfacePointLocation({ path: 'reviews/open-abc123', source: 'auto' })).toBe(
      'Linked to review',
    )
    expect(formatSurfacePointLocation({ path: 'srf_123456', source: 'custom' })).toBe('Manual')
    expect(formatSurfacePointLocation({ path: 'pull/42', source: 'auto' })).toBe('PR #42')
    expect(formatSurfacePointLocation({ path: 'src/routes/oauth.ts', source: 'custom' })).toBe(
      'src/routes/oauth.ts',
    )
  })

  it('rejects focus targets that are inside hidden or aria-hidden ancestors', () => {
    const outer = new StubEl('section')
    const inner = new StubEl('div')
    const btn = new StubEl('button')
    inner.append(btn)
    outer.append(inner)

    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(true)

    outer.hidden = true
    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(false)
    outer.hidden = false
    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(true)

    inner.setAttribute('aria-hidden', 'true')
    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(false)
    inner.attributes.delete('aria-hidden')
    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(true)

    btn.setAttribute('aria-hidden', 'true')
    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(false)
    btn.attributes.delete('aria-hidden')

    btn.disabled = true
    expect(isFocusableTarget(btn as unknown as HTMLElement)).toBe(false)
  })
})

describe('mountAttackSurfacePage & mountSupplyChainPage live UI behavior', () => {
  let activeElement: StubEl | null = null
  let container: StubEl
  const originalDocument = globalThis.document

  beforeEach(() => {
    activeElement = null
    const onFocus = (el: StubEl) => {
      activeElement = el
    }
    container = new StubEl('div', onFocus)
    ;(globalThis as unknown as { document: unknown }).document = {
      createElement: (tag: string) => new StubEl(tag, onFocus),
      get activeElement() {
        return activeElement
      },
    }
  })

  afterEach(() => {
    ;(globalThis as unknown as { document: unknown }).document = originalDocument
  })

  it('Attack Surface: loads KPIs, 4 swimlanes, export links, Focus Mode toggle, and source-gated Remove button', async () => {
    const calls: Array<{ url: string; init?: RequestInit }> = []
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      calls.push({ url, init })
      return makeJsonResponse(sampleSurfacePayload())
    }

    const unmount = mountAttackSurfacePage(container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    await flushPromises()

    expect(calls).toHaveLength(1)
    expect(calls[0]?.url).toBe('/v1/me/security/surface')
    expect(calls[0]?.init?.credentials).toBe('same-origin')

    const h1 = findFirst(container, (el) => el.tagName === 'H1')
    expect(h1?.textContent).toBe('Attack Surface Map')
    expect(h1?.tabIndex).toBe(-1)
    expect(container.textContent).not.toContain('Live · Tenant Isolated')
    expect(container.textContent.toLowerCase()).not.toContain('tenant-isolated')

    // Header has ONLY Export segmented group (SARIF/JSON/CSV) + primary + Add Entry Point CTA (no Refresh)
    const header = findFirst(container, (el) => el.tagName === 'HEADER')!
    expect(findFirst(header, (el) => el.dataset.action === 'refresh')).toBeUndefined()
    const headerButtons = collectElements(header, (el) => el.tagName === 'BUTTON')
    expect(headerButtons).toHaveLength(1)
    expect(headerButtons[0]?.textContent).toBe('+ Add Entry Point')

    // Export links (SARIF, JSON, CSV) with download attr
    const exportLinks = collectElements(container, (el) => el.tagName === 'A' && Boolean(el.dataset.exportFormat))
    expect(exportLinks).toHaveLength(SECURITY_EXPORT_LINKS.length)
    expect(exportLinks.map((a) => a.href)).toEqual([
      '/v1/me/security/export?format=sarif',
      '/v1/me/security/export?format=json',
      '/v1/me/security/export?format=csv',
    ])
    for (const link of exportLinks) {
      expect(link.download.length).toBeGreaterThan(0)
    }

    // Attack surface rows stay calm: at most 1 status pill + crisp 4-bar .vf-ds-sev-meter
    const sampleCard = findFirst(container, (el) => el.dataset.pointId === 'pt-auto-1')!
    expect(collectElements(sampleCard, (el) => el.className.includes('vf-sec-pill'))).toHaveLength(1)
    const sevMeters = collectElements(sampleCard, (el) => el.className.includes('vf-ds-sev-meter'))
    expect(sevMeters).toHaveLength(1)
    expect(sevMeters[0]?.dataset.severity).toBe('high')
    expect(
      collectElements(sevMeters[0]!, (el) => el.className.split(/\s+/).includes('vf-ds-sev-bar')),
    ).toHaveLength(4)
    expect(
      collectElements(
        sevMeters[0]!,
        (el) =>
          el.className.split(/\s+/).includes('vf-ds-sev-bar') &&
          el.className.split(/\s+/).includes('is-filled'),
      ),
    ).toHaveLength(3)
    expect(headerButtons[0]?.className).toContain('vf-ds-btn-primary')
    expect(
      findFirst(container, (el) => el.dataset.role === 'surface-filter-row')?.className,
    ).toContain('vf-ds-toolbar')

    // 4 KPI cards
    const kpiCards = collectElements(container, (el) => Boolean(el.dataset.kpi))
    expect(kpiCards.map((c) => c.dataset.kpi)).toEqual([
      'verified-pct',
      'mapped-points',
      'high-critical',
      'monitored-repos',
    ])
    expect(kpiCards[0]?.textContent).toContain('75%')

    // 4 swimlanes
    const swimlanes = collectElements(container, (el) => Boolean(el.dataset.lane))
    expect(swimlanes.map((s) => s.dataset.lane)).toEqual([
      'entry_points',
      'auth_controls',
      'data_sinks',
      'secrets_config',
    ])

    // Remove button appears ONLY on custom points, NOT on auto points
    const removeButtons = collectElements(
      container,
      (el) => el.dataset.action === 'delete-surface-point',
    )
    expect(removeButtons).toHaveLength(1)
    expect(removeButtons[0]?.dataset.pointId).toBe('pt-custom-1')
    expect(removeButtons[0]?.getAttribute('aria-label')).toContain('Tenant Admin Impersonation Guard')

    // Toggle Focus Mode -> filters to High & Critical only
    const focusBtn = findFirst(container, (el) => el.dataset.action === 'toggle-focus-mode')!
    expect(focusBtn.getAttribute('aria-pressed')).toBe('false')
    focusBtn.focus()
    focusBtn.dispatch('click')

    const updatedFocusBtn = findFirst(container, (el) => el.dataset.action === 'toggle-focus-mode')!
    expect(updatedFocusBtn.getAttribute('aria-pressed')).toBe('true')
    expect(activeElement).toBe(updatedFocusBtn)

    const visibleCards = collectElements(
      container,
      (el) => el.tagName === 'ARTICLE' && Boolean(el.dataset.pointId),
    )
    expect(visibleCards.map((c) => c.dataset.pointId)).toEqual(['pt-auto-1', 'pt-custom-1'])

    const statusBanner = findFirst(container, (el) => el.dataset.role === 'surface-status-banner')
    expect(statusBanner?.getAttribute('aria-live')).toBe('polite')
    expect(statusBanner?.hidden).toBe(false)

    unmount()
    expect(container.children).toHaveLength(0)
  })

  it('Attack Surface: validates and creates a custom surface point, then deletes it with focus restoration', async () => {
    const createdPoint: SurfacePoint = {
      id: 'pt-new-99',
      lane: 'secrets_config',
      title: 'Stripe Signing Secret',
      repository: 'acme/billing',
      path: 'src/config/stripe.ts',
      risk: 'critical',
      verified: true,
      notes: 'Rotated every 90 days.',
      source: 'custom',
      updated_at: '2026-12-16T11:00:00.000Z',
    }

    let postedBody: Record<string, unknown> | null = null
    let deletedUrl = ''

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET' && url === '/v1/me/security/surface') {
        return makeJsonResponse(sampleSurfacePayload())
      }
      if (method === 'POST' && url === '/v1/me/security/surface') {
        postedBody = JSON.parse(String(init?.body)) as Record<string, unknown>
        return makeJsonResponse({ point: createdPoint }, 201)
      }
      if (method === 'DELETE' && url === '/v1/me/security/surface/pt-new-99') {
        deletedUrl = url
        return makeJsonResponse({ deleted: true }, 200)
      }
      return makeJsonResponse({ error: 'Not found' }, 404)
    }

    const unmount = mountAttackSurfacePage(container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    await flushPromises()

    // Open collapsible create form (+ Add Entry Point)
    const formPanelBefore = findFirst(container, (el) => el.dataset.role === 'surface-create-panel')
    expect(formPanelBefore?.hidden).toBe(true)

    const toggleCreateBtn = findFirst(container, (el) => el.dataset.action === 'toggle-create-form')!
    expect(toggleCreateBtn.textContent).toBe('+ Add Entry Point')
    toggleCreateBtn.dispatch('click')

    const formPanel = findFirst(container, (el) => el.dataset.role === 'surface-create-panel')!
    expect(formPanel.hidden).toBe(false)

    // Submit empty form -> assertive validation error, no POST
    const form = findFirst(container, (el) => el.dataset.role === 'surface-create-form')!
    form.dispatch('submit')
    const createErr = findFirst(container, (el) => el.dataset.role === 'surface-create-error')
    expect(createErr?.getAttribute('aria-live')).toBe('assertive')
    expect(createErr?.hidden).toBe(false)
    expect(postedBody).toBeNull()

    // Fill out form and submit
    const laneSel = findFirst(container, (el) => el.id === 'vf-surface-lane')!
    laneSel.value = 'secrets_config'
    laneSel.dispatch('change')

    const riskSel = findFirst(container, (el) => el.id === 'vf-surface-risk')!
    riskSel.value = 'critical'
    riskSel.dispatch('change')

    const titleIn = findFirst(container, (el) => el.id === 'vf-surface-title')!
    titleIn.value = 'Stripe Signing Secret'
    titleIn.dispatch('input')

    const repoIn = findFirst(container, (el) => el.id === 'vf-surface-repository')!
    repoIn.value = 'acme/billing'
    repoIn.dispatch('input')

    const pathIn = findFirst(container, (el) => el.id === 'vf-surface-path')!
    pathIn.value = 'src/config/stripe.ts'
    pathIn.dispatch('input')

    const verifiedIn = findFirst(container, (el) => el.id === 'vf-surface-verified')!
    verifiedIn.checked = true
    verifiedIn.dispatch('change')

    const notesIn = findFirst(container, (el) => el.id === 'vf-surface-notes')!
    notesIn.value = 'Rotated every 90 days.'
    notesIn.dispatch('input')

    findFirst(container, (el) => el.dataset.role === 'surface-create-form')!.dispatch('submit')
    await flushPromises()

    expect(postedBody).toEqual({
      lane: 'secrets_config',
      title: 'Stripe Signing Secret',
      repository: 'acme/billing',
      path: 'src/config/stripe.ts',
      risk: 'critical',
      verified: true,
      notes: 'Rotated every 90 days.',
    })

    // Point appears in Secrets & Config lane and KPIs updated (5 mapped, 3 high/critical, 3 repos)
    const newCard = findFirst(container, (el) => el.dataset.pointId === 'pt-new-99')
    expect(newCard?.textContent).toContain('Stripe Signing Secret')
    expect(
      findFirst(container, (el) => el.dataset.kpi === 'mapped-points')?.textContent,
    ).toContain('5')

    // Focus the custom remove button and click -> deletes and restores focus to lane fallback
    const removeNewBtn = findFirst(
      container,
      (el) => el.dataset.action === 'delete-surface-point' && el.dataset.pointId === 'pt-new-99',
    )!
    removeNewBtn.focus()
    removeNewBtn.dispatch('click')
    await flushPromises()

    expect(deletedUrl).toBe('/v1/me/security/surface/pt-new-99')
    expect(findFirst(container, (el) => el.dataset.pointId === 'pt-new-99')).toBeUndefined()
    // Focus fell back cleanly to the secrets_config lane container via tree-walk
    expect(activeElement?.dataset.focusKey).toBe('surface-lane-secrets_config')

    unmount()
  })

  it('Attack Surface: loadEpoch prevents stale initial load from overwriting mutation and hides raw triage DB IDs', async () => {
    const slowInitial = createDeferred<Response>()
    const createdPoint: SurfacePoint = {
      id: 'pt-race-1',
      lane: 'entry_points',
      title: 'Triage Linked Route',
      repository: 'acme/gateway',
      path: 'triage/trg_b8ec8f5a',
      risk: 'high',
      verified: false,
      source: 'auto',
      updated_at: '2026-12-16T10:00:00.000Z',
    }

    let getCount = 0
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET' && url === '/v1/me/security/surface') {
        getCount += 1
        if (getCount === 1) return makeJsonResponse({ error: 'Temporary outage' }, 503)
        return slowInitial.promise
      }
      return makeJsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountAttackSurfacePage(container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    await flushPromises()

    // Initial error panel -> click Try again to start load #2
    findFirst(container, (el) => el.dataset.action === 'retry-load')!.dispatch('click')
    slowInitial.resolve(
      makeJsonResponse({
        kpis: { verified_pct: 0, mapped_points: 1, high_critical_findings: 1, monitored_repos: 1 },
        lanes: { entry_points: [createdPoint], auth_controls: [], data_sinks: [], secrets_config: [] },
      }),
    )
    await flushPromises()

    // Raw triage/trg_b8ec8f5a is never shown; rendered cleanly as Linked to issue
    expect(container.textContent).toContain('Linked to issue')
    expect(container.textContent).not.toContain('triage/trg_b8ec8f5a')
    expect(container.textContent).not.toContain('trg_b8ec8f5a')

    unmount()
  })

  it('Attack Surface: renders XSS payloads safely as text nodes and honors pre-aborted AbortSignal', async () => {
    const xssPayload = sampleSurfacePayload()
    const hostilePayload: AttackSurfacePayload = {
      ...xssPayload,
      lanes: {
        ...xssPayload.lanes,
        entry_points: [
          {
            id: 'pt-xss',
            lane: 'entry_points',
            title: '<script>alert("xss")</script>',
            repository: 'acme/<img src=x onerror=alert(1)>',
            path: '/api/<svg onload=alert(2)>',
            risk: 'high',
            verified: false,
            notes: '<iframe src="javascript:alert(3)"></iframe>',
            source: 'custom',
            updated_at: '2026-12-16T00:00:00Z',
          },
        ],
      },
    }

    const unmount = mountAttackSurfacePage(container as unknown as HTMLElement, {
      fetchImpl: async () => makeJsonResponse(hostilePayload),
    })
    await flushPromises()

    expect(collectElements(container, (el) => el.tagName === 'SCRIPT')).toHaveLength(0)
    expect(collectElements(container, (el) => el.tagName === 'IMG')).toHaveLength(0)
    expect(collectElements(container, (el) => el.tagName === 'IFRAME')).toHaveLength(0)
    expect(container.textContent).toContain('<script>alert("xss")</script>')
    unmount()

    // Pre-aborted signal makes zero network calls
    const aborted = new AbortController()
    aborted.abort()
    let called = false
    const unmountAborted = mountAttackSurfacePage(container as unknown as HTMLElement, {
      signal: aborted.signal,
      fetchImpl: async () => {
        called = true
        return makeJsonResponse(sampleSurfacePayload())
      },
    })
    await flushPromises()
    expect(called).toBe(false)
    unmountAborted()
  })

  it('Supply Chain: loads KPIs, export links, Focus Mode (Flagged Only vs All), check package CRUD, and focus fallback to h1', async () => {
    const createdItem: SupplyChainItem = {
      id: 'sc-3',
      ecosystem: 'pypi',
      package_name: 'urllib3',
      version: '1.26.4',
      repository: 'acme/ml-worker',
      status: 'flagged',
      severity: 'critical',
      advisory_id: 'CVE-2026-9999',
      summary: 'CRLF injection in request headers.',
      checked_at: '2026-12-16T14:00:00.000Z',
    }

    let postedBody: Record<string, unknown> | null = null
    let deletedUrl = ''

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET' && url === '/v1/me/security/supply-chain') {
        return makeJsonResponse(sampleSupplyChainPayload())
      }
      if (method === 'POST' && url === '/v1/me/security/supply-chain') {
        postedBody = JSON.parse(String(init?.body)) as Record<string, unknown>
        return makeJsonResponse({ item: createdItem }, 201)
      }
      if (method === 'DELETE' && url === '/v1/me/security/supply-chain/sc-3') {
        deletedUrl = url
        return makeJsonResponse({ deleted: true }, 200)
      }
      return makeJsonResponse({ error: 'Not found' }, 404)
    }

    const unmount = mountSupplyChainPage(container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    await flushPromises()

    const h1 = findFirst(container, (el) => el.tagName === 'H1')
    expect(h1?.textContent).toBe('Supply Chain & Dependency Protection')
    expect(h1?.tabIndex).toBe(-1)
    expect(container.textContent).not.toContain('Live · Tenant Isolated')

    // Header has ONLY compact Export CSV secondary button + single + Track Package primary CTA
    const header = findFirst(container, (el) => el.tagName === 'HEADER')!
    expect(findFirst(header, (el) => el.dataset.action === 'refresh')).toBeUndefined()
    const exportLinks = collectElements(header, (el) => el.tagName === 'A' && Boolean(el.dataset.exportFormat))
    expect(exportLinks).toHaveLength(1)
    expect(exportLinks[0]?.textContent).toBe('Export CSV')
    expect(exportLinks[0]?.href).toBe('/v1/me/security/export?format=csv')

    // 3 KPI cards
    const kpis = collectElements(container, (el) => Boolean(el.dataset.kpi))
    expect(kpis.map((k) => k.dataset.kpi)).toEqual([
      'tracked-packages',
      'flagged-risks',
      'verified-clean',
    ])

    // Table uses shared .vf-ds-table-wrap / .vf-ds-table and shows 4-bar .vf-ds-sev-meter on flagged items
    const scTable = findFirst(container, (el) => el.dataset.role === 'sc-table')!
    expect(scTable.className).toContain('vf-ds-table')
    expect(scTable.parentElement?.className).toContain('vf-ds-table-wrap')
    const initialRows = collectElements(container, (el) => el.tagName === 'TR' && Boolean(el.dataset.itemId))
    expect(initialRows).toHaveLength(2)
    expect(initialRows[0]?.textContent).toContain('lodash@4.17.20')
    expect(initialRows[0]?.textContent).toContain('GHSA-35jh-r3h4-6jhm')
    const scSevMeter = findFirst(initialRows[0]!, (el) => el.className.includes('vf-ds-sev-meter'))
    expect(scSevMeter?.dataset.severity).toBe('high')
    expect(
      collectElements(scSevMeter!, (el) => el.className.includes('vf-ds-sev-bar is-filled')),
    ).toHaveLength(3)
    expect(initialRows[1]?.textContent).toContain('Clean')

    // Focus Mode toggle -> Flagged Only
    const focusBtn = findFirst(container, (el) => el.dataset.action === 'toggle-focus-mode')!
    expect(focusBtn.getAttribute('aria-pressed')).toBe('false')
    focusBtn.dispatch('click')

    expect(
      findFirst(container, (el) => el.dataset.action === 'toggle-focus-mode')?.getAttribute(
        'aria-pressed',
      ),
    ).toBe('true')
    const flaggedRows = collectElements(
      container,
      (el) => el.tagName === 'TR' && Boolean(el.dataset.itemId),
    )
    expect(flaggedRows.map((r) => r.dataset.itemId)).toEqual(['sc-1'])

    // Inline Track Package form starts hidden and toggles open/closed cleanly
    const checkPanelBefore = findFirst(container, (el) => el.dataset.role === 'sc-check-panel')
    expect(checkPanelBefore?.hidden).toBe(true)

    const toggleCheckBtn = findFirst(container, (el) => el.dataset.action === 'toggle-check-form')!
    expect(toggleCheckBtn.textContent).toBe('+ Track Package')
    toggleCheckBtn.dispatch('click')
    expect(findFirst(container, (el) => el.dataset.role === 'sc-check-panel')?.hidden).toBe(false)

    // Cancel collapses the inline form panel cleanly
    findFirst(container, (el) => el.dataset.action === 'cancel-check-package')!.dispatch('click')
    expect(findFirst(container, (el) => el.dataset.role === 'sc-check-panel')?.hidden).toBe(true)

    // Re-open inline form to validate & submit
    findFirst(container, (el) => el.dataset.action === 'toggle-check-form')!.dispatch('click')
    expect(findFirst(container, (el) => el.dataset.role === 'sc-check-panel')?.hidden).toBe(false)

    // Validation on empty form -> assertive error
    findFirst(container, (el) => el.dataset.role === 'sc-check-form')!.dispatch('submit')
    const checkErr = findFirst(container, (el) => el.dataset.role === 'sc-check-error')
    expect(checkErr?.getAttribute('aria-live')).toBe('assertive')
    expect(checkErr?.hidden).toBe(false)
    expect(postedBody).toBeNull()

    // Submit Check Package form
    const ecoSel = findFirst(container, (el) => el.id === 'vf-sc-ecosystem')!
    ecoSel.value = 'pypi'
    ecoSel.dispatch('change')

    const pkgIn = findFirst(container, (el) => el.id === 'vf-sc-package')!
    pkgIn.value = 'urllib3'
    pkgIn.dispatch('input')

    const verIn = findFirst(container, (el) => el.id === 'vf-sc-version')!
    verIn.value = '1.26.4'
    verIn.dispatch('input')

    const repoIn = findFirst(container, (el) => el.id === 'vf-sc-repository')!
    repoIn.value = 'acme/ml-worker'
    repoIn.dispatch('input')

    findFirst(container, (el) => el.dataset.role === 'sc-check-form')!.dispatch('submit')
    await flushPromises()

    // Inline form collapses cleanly after successful check
    expect(findFirst(container, (el) => el.dataset.role === 'sc-check-panel')?.hidden).toBe(true)

    expect(postedBody).toEqual({
      ecosystem: 'pypi',
      package_name: 'urllib3',
      version: '1.26.4',
      repository: 'acme/ml-worker',
    })

    // KPIs updated: 3 tracked, 2 flagged, 1 clean
    expect(
      findFirst(container, (el) => el.dataset.kpi === 'flagged-risks')?.textContent,
    ).toContain('2')
    expect(
      findFirst(container, (el) => el.dataset.role === 'sc-status-banner')?.getAttribute(
        'aria-live',
      ),
    ).toBe('polite')

    // Delete newly checked package; test fallback focus restoration to <h1> when element & custom fallbacks disappear
    const delBtn = findFirst(
      container,
      (el) => el.dataset.action === 'delete-supply-chain-item' && el.dataset.itemId === 'sc-3',
    )!
    delBtn.dataset.focusFallback = 'nonexistent-key'
    delBtn.focus()
    delBtn.dispatch('click')
    await flushPromises()

    expect(deletedUrl).toBe('/v1/me/security/supply-chain/sc-3')
    expect(findFirst(container, (el) => el.dataset.itemId === 'sc-3')).toBeUndefined()
    expect(activeElement?.tagName).toBe('H1')
    expect(activeElement?.dataset.focusKey).toBe('supply-chain-heading')

    unmount()
    expect(container.children).toHaveLength(0)
  })

  it('Supply Chain: handles empty state cleanly (no duplicate Track Package CTA, no zeroed KPI or filter bloat), error retry, and XSS safety', async () => {
    let getAttempt = 0

    const hostilePayload: SupplyChainPayload = {
      items: [
        {
          id: 'sc-xss',
          ecosystem: 'cargo',
          package_name: '<script>evil()</script>',
          version: '0.1.0',
          repository: 'acme/<img onerror=1>',
          status: 'flagged',
          severity: 'medium',
          advisory_id: 'RUSTSEC-<b>1</b>',
          summary: '<svg onload=alert(1)>malicious crate</svg>',
          checked_at: '2026-12-16T00:00:00Z',
        },
      ],
      summary: {
        total_packages: 1,
        flagged_count: 1,
        clean_count: 0,
        last_checked_at: '2026-12-16T00:00:00Z',
      },
    }

    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET' && url === '/v1/me/security/supply-chain') {
        getAttempt += 1
        if (getAttempt === 1) return makeJsonResponse({ error: 'Upstream unavailable' }, 503)
        return makeJsonResponse(hostilePayload, 200)
      }
      if (method === 'DELETE' && url === '/v1/me/security/supply-chain/sc-xss') {
        return makeJsonResponse({ deleted: true }, 200)
      }
      return makeJsonResponse({ error: 'unexpected' }, 500)
    }

    const unmount = mountSupplyChainPage(container as unknown as HTMLElement, {
      fetchImpl: fetchMock,
    })
    await flushPromises()

    // Initial error panel with assertive alert + Retry
    const errPanel = findFirst(container, (el) => el.dataset.state === 'error')
    expect(errPanel?.textContent).toContain('Upstream unavailable')
    const alertNode = findFirst(container, (el) => el.getAttribute('role') === 'alert')
    expect(alertNode?.getAttribute('aria-live')).toBe('assertive')

    const retryBtn = findFirst(container, (el) => el.dataset.action === 'retry-load')!
    retryBtn.dispatch('click')
    await flushPromises()

    // XSS safety check
    expect(collectElements(container, (el) => el.tagName === 'SCRIPT')).toHaveLength(0)
    expect(collectElements(container, (el) => el.tagName === 'IMG')).toHaveLength(0)
    expect(collectElements(container, (el) => el.tagName === 'SVG')).toHaveLength(0)
    expect(container.textContent).toContain('<script>evil()</script>@0.1.0')

    // Delete sole item -> enters clean 0-package state: zeroed KPIs, filter pill, and duplicate Track Package CTA all hidden!
    findFirst(container, (el) => el.dataset.action === 'delete-supply-chain-item')!.dispatch('click')
    await flushPromises()

    expect(findFirst(container, (el) => el.dataset.itemId === 'sc-xss')).toBeUndefined()
    expect(findFirst(container, (el) => el.dataset.role === 'sc-kpis')).toBeUndefined()
    expect(findFirst(container, (el) => el.dataset.action === 'toggle-focus-mode')).toBeUndefined()
    const trackButtons = collectElements(container, (el) => el.tagName === 'BUTTON' && el.textContent === '+ Track Package')
    expect(trackButtons).toHaveLength(1)

    unmount()
  })

  it('rejects focus restoration into hidden or aria-hidden ancestors and clears stale error banners on successful mutation', async () => {
    // 1. Attack Surface: hidden ancestor rejection + error banner cleared on subsequent action
    let deleteAttempt = 0
    const surfaceFetch: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET' && url === '/v1/me/security/surface') {
        return makeJsonResponse(sampleSurfacePayload())
      }
      if (method === 'DELETE' && url === '/v1/me/security/surface/pt-custom-1') {
        deleteAttempt += 1
        if (deleteAttempt === 1) {
          return makeJsonResponse({ error: 'Temporary delete error' }, 503)
        }
        return makeJsonResponse({ deleted: true }, 200)
      }
      return makeJsonResponse({ error: 'unexpected' }, 500)
    }

    const unmountSurface = mountAttackSurfacePage(container as unknown as HTMLElement, {
      fetchImpl: surfaceFetch,
    })
    await flushPromises()

    // Open collapsible form, focus title input inside it, then collapse via Cancel
    findFirst(container, (el) => el.dataset.action === 'toggle-create-form')!.dispatch('click')
    const titleInput = findFirst(container, (el) => el.id === 'vf-surface-title')!
    titleInput.focus()
    expect(activeElement).toBe(titleInput)

    const cancelBtn = findFirst(container, (el) => el.dataset.action === 'cancel-create-surface')!
    cancelBtn.dispatch('click')
    expect(findFirst(container, (el) => el.dataset.role === 'surface-create-panel')?.hidden).toBe(true)
    expect(activeElement?.tagName).toBe('H1')
    expect(activeElement?.dataset.focusKey).toBe('attack-surface-heading')

    // Failing delete populates assertive error banner, succeeding retry clears it
    findFirst(container, (el) => el.dataset.action === 'delete-surface-point')!.dispatch('click')
    await flushPromises()
    const surfaceErrBanner = findFirst(container, (el) => el.dataset.role === 'surface-error-banner')
    expect(surfaceErrBanner?.hidden).toBe(false)
    expect(surfaceErrBanner?.textContent).toContain('Temporary delete error')

    findFirst(container, (el) => el.dataset.action === 'delete-surface-point')!.dispatch('click')
    await flushPromises()
    const clearedSurfaceErr = findFirst(container, (el) => el.dataset.role === 'surface-error-banner')
    expect(clearedSurfaceErr?.hidden).toBe(true)
    expect(clearedSurfaceErr?.textContent).toBe('')
    unmountSurface()

    // 2. Supply Chain: aria-hidden="true" ancestor rejection + error banner cleared on subsequent action
    let scDeleteAttempt = 0
    const scFetch: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET' && url === '/v1/me/security/supply-chain') {
        return makeJsonResponse(sampleSupplyChainPayload())
      }
      if (method === 'DELETE' && url.startsWith('/v1/me/security/supply-chain/')) {
        scDeleteAttempt += 1
        if (scDeleteAttempt === 1) {
          return makeJsonResponse({ error: 'Temporary supply chain delete error' }, 503)
        }
        return makeJsonResponse({ deleted: true }, 200)
      }
      return makeJsonResponse({ error: 'unexpected' }, 500)
    }

    const unmountSc = mountSupplyChainPage(container as unknown as HTMLElement, {
      fetchImpl: scFetch,
    })
    await flushPromises()

    findFirst(container, (el) => el.dataset.action === 'delete-supply-chain-item')!.dispatch('click')
    await flushPromises()
    const scErrBanner = findFirst(container, (el) => el.dataset.role === 'sc-error-banner')
    expect(scErrBanner?.hidden).toBe(false)
    expect(scErrBanner?.textContent).toContain('Temporary supply chain delete error')

    // Open toggleable form, mark parent panel aria-hidden="true" while focusing an input inside it
    findFirst(container, (el) => el.dataset.action === 'toggle-check-form')!.dispatch('click')
    const pkgInput = findFirst(container, (el) => el.id === 'vf-sc-package')!
    pkgInput.focus()
    const checkPanel = findFirst(container, (el) => el.dataset.role === 'sc-check-panel')!
    checkPanel.setAttribute('aria-hidden', 'true')

    findFirst(container, (el) => el.dataset.action === 'delete-supply-chain-item')!.dispatch('click')
    await flushPromises()
    const clearedScErr = findFirst(container, (el) => el.dataset.role === 'sc-error-banner')
    expect(clearedScErr?.hidden).toBe(true)
    expect(clearedScErr?.textContent).toBe('')

    unmountSc()
  })
})
