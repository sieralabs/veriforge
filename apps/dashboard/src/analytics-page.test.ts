import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  AnalyticsApiError,
  buildAnalyticsCsv,
  buildAnalyticsJson,
  buildRepoReviewHref,
  buildTrendChartSvg,
  mountAnalyticsPage,
  parseAnalyticsPayload,
  sanitizeCsvCell,
  triggerAnalyticsDownload,
  type AnalyticsDailyPoint,
  type AnalyticsPayload,
} from './analytics-page'

const analyticsCss = readFileSync(new URL('./styles/analytics.css', import.meta.url), 'utf-8')
const analyticsSource = readFileSync(new URL('./analytics-page.ts', import.meta.url), 'utf-8')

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
  readonly namespaceURI: string
  className = ''
  id = ''
  type = ''
  href = ''
  tabIndex = 0
  hidden = false
  disabled = false
  parentElement: StubEl | null = null
  dataset: Record<string, string> = {}
  style: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: Array<StubEl | StubText> = []
  private _text = ''
  private listeners = new Map<string, Set<Listener>>()
  private readonly onFocus?: (el: StubEl) => void

  constructor(
    tag: string,
    namespaceURI = 'http://www.w3.org/1999/xhtml',
    onFocus?: (el: StubEl) => void,
  ) {
    this.tagName = namespaceURI === 'http://www.w3.org/2000/svg' ? tag : tag.toUpperCase()
    this.namespaceURI = namespaceURI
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
    if (name === 'class') this.className = value
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  append(...nodes: Array<StubEl | StubText | string>): void {
    for (const n of nodes) {
      if (typeof n === 'string') {
        this.children.push(new StubText(n))
      } else {
        if (n instanceof StubEl) n.parentElement = this
        this.children.push(n)
      }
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
    opts?.signal?.addEventListener('abort', () => set?.delete(listener))
  }

  download = ''
  clicked = false
  removed = false

  click(): void {
    this.clicked = true
    this.dispatch('click')
  }

  remove(): void {
    this.removed = true
    if (this.parentElement) {
      this.parentElement.children = this.parentElement.children.filter((c) => c !== this)
      this.parentElement = null
    }
  }

  dispatch(type: string): FakeEvent {
    const evt: FakeEvent = {
      type,
      defaultPrevented: false,
      preventDefault() {
        evt.defaultPrevented = true
      },
    }
    for (const fn of [...(this.listeners.get(type) ?? [])]) {
      fn(evt)
    }
    return evt
  }
}

function findAll(root: StubEl, predicate: (el: StubEl) => boolean): StubEl[] {
  const out: StubEl[] = []
  const walk = (node: StubEl): void => {
    if (predicate(node)) out.push(node)
    for (const child of node.children) {
      if (child instanceof StubEl) walk(child)
    }
  }
  walk(root)
  return out
}

function installStubDom(): {
  container: StubEl
  getActiveElement: () => StubEl | null
  setActiveElement: (el: StubEl | null) => void
  restore: () => void
} {
  const origDoc = globalThis.document
  let activeElement: StubEl | null = null
  const onFocus = (el: StubEl): void => {
    activeElement = el
  }

  const body = new StubEl('body', 'http://www.w3.org/1999/xhtml', onFocus)
  const createdElements: StubEl[] = []
  const fakeDoc = {
    body,
    createdElements,
    get activeElement(): StubEl | null {
      return activeElement
    },
    createElement(tag: string): StubEl {
      const node = new StubEl(tag, 'http://www.w3.org/1999/xhtml', onFocus)
      createdElements.push(node)
      return node
    },
    createElementNS(ns: string, tag: string): StubEl {
      const node = new StubEl(tag, ns, onFocus)
      createdElements.push(node)
      return node
    },
  }
  Object.defineProperty(globalThis, 'document', {
    configurable: true,
    writable: true,
    value: fakeDoc,
  })

  const container = new StubEl('div', 'http://www.w3.org/1999/xhtml', onFocus)
  return {
    container,
    getActiveElement: () => activeElement,
    setActiveElement: (el) => {
      activeElement = el
    },
    restore: () => {
      Object.defineProperty(globalThis, 'document', {
        configurable: true,
        writable: true,
        value: origDoc,
      })
    },
  }
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

async function flushMicrotasks(turns = 8): Promise<void> {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve()
  }
}

function samplePayload(overrides: Partial<AnalyticsPayload> = {}): AnalyticsPayload {
  return {
    window_days: 30,
    kpis: {
      total_reviews: 42,
      completed_reviews: 40,
      total_findings: 128,
      high_critical_findings: 14,
      citations_verified: 119,
      verification_rate_pct: 93.0,
      triage_resolved_count: 86,
      active_automations: 4,
      tracked_repos: 7,
    },
    daily_series: [
      { date: '2026-11-20', reviews: 5, findings: 12, high_critical: 2 },
      { date: '2026-11-21', reviews: 8, findings: 19, high_critical: 3 },
      { date: '2026-11-22', reviews: 6, findings: 9, high_critical: 0 },
      { date: '2026-11-23', reviews: 11, findings: 24, high_critical: 4 },
    ],
    top_repositories: [
      { repository: 'veriforgeai/core-gateway', reviews: 18, findings: 54, high_critical: 7 },
      { repository: 'veriforgeai/dashboard-web', reviews: 12, findings: 31, high_critical: 0 },
    ],
    severity_breakdown: {
      high_critical: 14,
      standard: 114,
    },
    triage_breakdown: {
      open: 18,
      in_progress: 14,
      resolved: 86,
      dismissed: 10,
    },
    ...overrides,
  }
}

let activeRestore: (() => void) | null = null
afterEach(() => {
  activeRestore?.()
  activeRestore = null
})

describe('parseAnalyticsPayload runtime validation', () => {
  it('rejects non-object and missing-kpis payloads with AnalyticsApiError', () => {
    expect(() => parseAnalyticsPayload(null)).toThrow(AnalyticsApiError)
    expect(() => parseAnalyticsPayload([])).toThrow(AnalyticsApiError)
    expect(() => parseAnalyticsPayload('invalid')).toThrow(AnalyticsApiError)
    expect(() => parseAnalyticsPayload({ window_days: 30 })).toThrow(AnalyticsApiError)
  })

  it('clamps non-finite, negative, and out-of-range numeric values safely', () => {
    const parsed = parseAnalyticsPayload(
      {
        window_days: 999,
        kpis: {
          total_reviews: -5,
          completed_reviews: Number.NaN,
          total_findings: Number.POSITIVE_INFINITY,
          high_critical_findings: 3.6,
          citations_verified: '12',
          verification_rate_pct: 142.8,
          triage_resolved_count: -1,
          active_automations: 2,
          tracked_repos: 5,
        },
        daily_series: [
          null,
          { date: '', reviews: 5, findings: 2, high_critical: 1 },
          {
            date: '2026-12-01',
            reviews: Number.NaN,
            findings: Number.POSITIVE_INFINITY,
            high_critical: -3,
          },
        ],
        top_repositories: [
          'bad-entry',
          { repository: 'acme/api', reviews: -2, findings: Number.NaN, high_critical: 1 },
        ],
      },
      7,
    )

    expect(parsed.window_days).toBe(7)
    expect(parsed.kpis.total_reviews).toBe(0)
    expect(parsed.kpis.completed_reviews).toBe(0)
    expect(parsed.kpis.total_findings).toBe(0)
    expect(parsed.kpis.high_critical_findings).toBe(4)
    expect(parsed.kpis.citations_verified).toBe(0)
    expect(parsed.kpis.verification_rate_pct).toBe(100)
    expect(parsed.daily_series).toEqual([
      { date: '2026-12-01', reviews: 0, findings: 0, high_critical: 0 },
    ])
    expect(parsed.top_repositories).toEqual([
      { repository: 'acme/api', reviews: 0, findings: 0, high_critical: 1 },
    ])
  })
})

describe('mountAnalyticsPage', () => {
  it('fetches with same-origin credentials and renders KPIs, breakdowns, chart, and top repos', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    const calls: Array<{ url: string; credentials?: RequestCredentials }> = []
    const navigated: string[] = []
    const fetchImpl: typeof fetch = async (input, init) => {
      calls.push({ url: String(input), credentials: init?.credentials })
      return jsonResponse(samplePayload())
    }

    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl,
      onNavigate: (path) => navigated.push(path),
    })

    await flushMicrotasks()

    expect(calls).toEqual([{ url: '/v1/me/analytics?days=30', credentials: 'same-origin' }])
    expect(dom.container.textContent).toContain('Engineering & Security Analytics')
    expect(dom.container.textContent).not.toContain('Live · Tenant Isolated')
    expect(dom.container.textContent).not.toMatch(/tenant/i)
    expect(dom.container.textContent).not.toContain('Open Triage')

    // Clean toolbar window buttons (7d | 30d | 90d)
    const windowBtns = findAll(
      dom.container,
      (el) => el.tagName === 'BUTTON' && Boolean(el.dataset.windowDays),
    )
    expect(windowBtns.map((btn) => btn.textContent)).toEqual(['7d', '30d', '90d'])

    // View Issues link in Triage Distribution navigates to /triage
    const viewIssuesLink = findAll(
      dom.container,
      (el) => el.dataset.focusKey === 'analytics-view-issues',
    )[0]
    expect(viewIssuesLink?.textContent).toContain('View Issues')
    expect(viewIssuesLink?.href).toBe('/triage')

    // Primary KPI cards
    const kpiCards = findAll(dom.container, (el) => Boolean(el.dataset.kpi))
    expect(kpiCards).toHaveLength(4)
    expect(kpiCards[0]?.textContent).toContain('42')
    expect(kpiCards[1]?.textContent).toContain('128')
    expect(kpiCards[2]?.textContent).toContain('93%')
    expect(kpiCards[3]?.textContent).toContain('86')

    // Secondary strip
    const secondaryStats = findAll(dom.container, (el) => Boolean(el.dataset.secondaryStat))
    expect(secondaryStats).toHaveLength(3)
    expect(secondaryStats[0]?.textContent).toContain('Active Automations')
    expect(secondaryStats[0]?.textContent).toContain('4')
    expect(secondaryStats[1]?.textContent).toContain('Tracked Repos')
    expect(secondaryStats[1]?.textContent).toContain('7')
    expect(secondaryStats[2]?.textContent).toContain('High / Critical')
    expect(secondaryStats[2]?.textContent).toContain('14')

    // Breakdown progress bars
    const progressBars = findAll(dom.container, (el) => el.getAttribute('role') === 'progressbar')
    expect(progressBars).toHaveLength(6) // 2 severity + 4 triage
    for (const bar of progressBars) {
      const fill = bar.children[0] as StubEl | undefined
      expect(fill?.style.width).toMatch(/^\d+(?:\.\d+)?%$/)
      expect(fill?.style.width).not.toContain('NaN')
    }

    // SVG chart uses createElementNS and updates interactive readout
    const svg = findAll(dom.container, (el) => el.tagName === 'svg')[0]
    expect(svg).toBeDefined()
    expect(svg?.namespaceURI).toBe('http://www.w3.org/2000/svg')
    expect(svg?.getAttribute('role')).toBe('group')
    expect(svg?.getAttribute('aria-label')).toContain('4 days')

    const hits = findAll(dom.container, (el) => Boolean(el.getAttribute('data-chart-day')))
    expect(hits).toHaveLength(4)
    expect(hits[1]?.getAttribute('data-focus-key')).toBe('chart-day-2026-11-21')
    hits[1]?.dispatch('mouseenter')
    const readout = findAll(dom.container, (el) => el.dataset.chartReadout === 'true')[0]
    expect(readout?.textContent).toContain('2026-11-21')
    expect(readout?.textContent).toContain('8 reviews')
    expect(readout?.textContent).toContain('19 findings')

    // Top repositories table + quick launch link
    const launchLinks = findAll(dom.container, (el) => el.className.includes('vf-an-action-link'))
    expect(launchLinks).toHaveLength(2)
    expect(launchLinks[0]?.href).toBe('/review?repo=veriforgeai%2Fcore-gateway')
    const evt = launchLinks[0]?.dispatch('click')
    expect(evt?.defaultPrevented).toBe(true)
    expect(navigated).toEqual(['/review?repo=veriforgeai%2Fcore-gateway'])

    cleanup()
  })

  it('switches 7d / 30d / 90d windows and preserves focus via data-focus-key', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    const urls: string[] = []
    const fetchImpl: typeof fetch = async (input) => {
      const url = String(input)
      urls.push(url)
      if (url.includes('days=7')) {
        return jsonResponse(
          samplePayload({
            window_days: 7,
            kpis: { ...samplePayload().kpis, total_reviews: 9 },
          }),
        )
      }
      if (url.includes('days=90')) {
        return jsonResponse(
          samplePayload({
            window_days: 90,
            kpis: { ...samplePayload().kpis, total_reviews: 155 },
          }),
        )
      }
      return jsonResponse(samplePayload({ window_days: 30 }))
    }

    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, { fetchImpl })
    await flushMicrotasks()

    const btn7 = findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '7')[0]
    expect(btn7).toBeDefined()
    btn7?.focus()
    expect(dom.getActiveElement()?.dataset.focusKey).toBe('analytics-window-7')

    btn7?.dispatch('click')
    await flushMicrotasks()

    expect(urls).toEqual(['/v1/me/analytics?days=30', '/v1/me/analytics?days=7'])
    expect(dom.container.textContent).toContain('9')
    expect(dom.getActiveElement()?.dataset.focusKey).toBe('analytics-window-7')

    const btn7After = findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '7')[0]
    expect(btn7After?.getAttribute('aria-pressed')).toBe('true')

    const btn90 = findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '90')[0]
    btn90?.focus()
    btn90?.dispatch('click')
    await flushMicrotasks()

    expect(urls).toEqual([
      '/v1/me/analytics?days=30',
      '/v1/me/analytics?days=7',
      '/v1/me/analytics?days=90',
    ])
    expect(dom.container.textContent).toContain('155')
    expect(dom.getActiveElement()?.dataset.focusKey).toBe('analytics-window-90')

    cleanup()
  })

  it('guards against out-of-order responses with loadEpoch when switching windows rapidly', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    let resolve7!: (res: Response) => void
    let resolve90!: (res: Response) => void
    let reject30Stale!: (err: unknown) => void
    let callCount = 0

    const fetchImpl: typeof fetch = async (input) => {
      callCount += 1
      const url = String(input)
      if (callCount === 1) {
        return jsonResponse(
          samplePayload({
            window_days: 30,
            kpis: { ...samplePayload().kpis, total_reviews: 30 },
          }),
        )
      }
      if (url.includes('days=7')) {
        return new Promise<Response>((resolve) => {
          resolve7 = resolve
        })
      }
      if (url.includes('days=90')) {
        return new Promise<Response>((resolve) => {
          resolve90 = resolve
        })
      }
      return new Promise<Response>((_resolve, reject) => {
        reject30Stale = reject
      })
    }

    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, { fetchImpl })
    await flushMicrotasks()

    // Click 7d (slow), then 30d (will reject late), then 90d (resolves first!)
    findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '7')[0]?.dispatch('click')
    findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '30')[0]?.dispatch('click')
    findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '90')[0]?.dispatch('click')

    // Latest request (90d) resolves first
    resolve90(
      jsonResponse(
        samplePayload({
          window_days: 90,
          kpis: { ...samplePayload().kpis, total_reviews: 999 },
        }),
      ),
    )
    await flushMicrotasks()

    expect(dom.container.textContent).toContain('999')
    const rootAfter90 = dom.container.children[0] as StubEl
    expect(rootAfter90.dataset.windowDays).toBe('90')

    // Now stale 7d resolves AND stale 30d rejects — both must be ignored!
    resolve7(
      jsonResponse(
        samplePayload({
          window_days: 7,
          kpis: { ...samplePayload().kpis, total_reviews: 111 },
        }),
      ),
    )
    reject30Stale(new Error('stale network failure'))
    await flushMicrotasks()

    const totalReviewsCard = findAll(dom.container, (el) => el.dataset.kpi === 'total-reviews')[0]
    expect(totalReviewsCard?.textContent).toContain('999')
    expect(totalReviewsCard?.textContent).not.toContain('111')
    const alerts = findAll(
      dom.container,
      (el) => el.getAttribute('role') === 'alert' && !el.hidden,
    )
    expect(alerts).toHaveLength(0)

    cleanup()
  })

  it('shows clean empty-state banner on zero reviews and never emits NaN or Infinity in SVG attributes', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    const zeroPayload: AnalyticsPayload = {
      window_days: 30,
      kpis: {
        total_reviews: 0,
        completed_reviews: 0,
        total_findings: 0,
        high_critical_findings: 0,
        citations_verified: 0,
        verification_rate_pct: 0,
        triage_resolved_count: 0,
        active_automations: 0,
        tracked_repos: 0,
      },
      daily_series: [],
      top_repositories: [],
      severity_breakdown: { high_critical: 0, standard: 0 },
      triage_breakdown: { open: 0, in_progress: 0, resolved: 0, dismissed: 0 },
    }

    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl: async () => jsonResponse(zeroPayload),
    })
    await flushMicrotasks()

    const emptyBanner = findAll(
      dom.container,
      (el) => el.dataset.analyticsEmptyChart === 'true',
    )[0]
    expect(emptyBanner).toBeDefined()
    expect(emptyBanner?.hidden).toBe(false)
    expect(dom.container.textContent).toContain('No reviews recorded in this time window yet')
    expect(dom.container.textContent).not.toContain('NaN')

    // Severity Breakdown empty-state places "Launch a review →" inline beneath the empty text
    const severityEmpty = findAll(
      dom.container,
      (el) => el.dataset.severityEmpty === 'true',
    )[0]
    expect(severityEmpty).toBeDefined()
    expect(severityEmpty?.textContent).toContain('No findings categorized in this window yet.')
    expect(severityEmpty?.textContent).toContain('Launch a review →')

    // Directly test buildTrendChartSvg across empty, single-point, zero, and hostile NaN/Infinity inputs
    const edgeSeriesList: Array<readonly AnalyticsDailyPoint[]> = [
      [],
      [{ date: '2026-12-01', reviews: 0, findings: 0, high_critical: 0 }],
      [{ date: '2026-12-01', reviews: 3, findings: 7, high_critical: 2 }],
      [
        {
          date: '2026-12-01',
          reviews: Number.NaN,
          findings: Number.POSITIVE_INFINITY,
          high_critical: Number.NEGATIVE_INFINITY,
        },
        {
          date: '2026-12-02',
          reviews: -50,
          findings: 0,
          high_critical: Number.NaN,
        },
      ],
    ]

    for (const series of edgeSeriesList) {
      const svg = buildTrendChartSvg(series) as unknown as StubEl
      const allSvgNodes = findAll(svg, () => true)
      for (const node of allSvgNodes) {
        expect(node.namespaceURI).toBe('http://www.w3.org/2000/svg')
        for (const [attrName, attrVal] of node.attributes.entries()) {
          expect(attrVal, `${node.tagName}@${attrName}`).not.toContain('NaN')
          expect(attrVal, `${node.tagName}@${attrName}`).not.toContain('Infinity')
          expect(attrVal, `${node.tagName}@${attrName}`).not.toContain('undefined')
        }
      }
    }

    cleanup()
  })

  it('displays Verification Rate as muted "—" (not 100% emerald) when total_reviews === 0 or total_findings === 0', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    const zeroReviewsWith100Pct: AnalyticsPayload = {
      window_days: 30,
      kpis: {
        total_reviews: 0,
        completed_reviews: 0,
        total_findings: 0,
        high_critical_findings: 0,
        citations_verified: 0,
        verification_rate_pct: 100,
        triage_resolved_count: 0,
        active_automations: 0,
        tracked_repos: 0,
      },
      daily_series: [],
      top_repositories: [],
      severity_breakdown: { high_critical: 0, standard: 0 },
      triage_breakdown: { open: 0, in_progress: 0, resolved: 0, dismissed: 0 },
    }

    const reviewsWithZeroFindings: AnalyticsPayload = {
      ...zeroReviewsWith100Pct,
      kpis: {
        ...zeroReviewsWith100Pct.kpis,
        total_reviews: 5,
        completed_reviews: 5,
        total_findings: 0,
        verification_rate_pct: 100,
      },
    }

    let call = 0
    const navigated: string[] = []
    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      onNavigate: (path) => navigated.push(path),
      fetchImpl: async () => {
        call += 1
        return jsonResponse(call === 1 ? zeroReviewsWith100Pct : reviewsWithZeroFindings)
      },
    })
    await flushMicrotasks()

    const verifyCard0 = findAll(dom.container, (el) => el.dataset.kpi === 'verification-rate')[0]
    const verifyVal0 = findAll(verifyCard0!, (el) => el.className.includes('vf-an-kpi-value'))[0]
    expect(verifyVal0?.textContent).toBe('—')
    expect(verifyVal0?.className).toContain('is-muted')
    expect(verifyVal0?.className).not.toContain('is-emerald')
    expect(verifyCard0?.textContent).not.toContain('100%')

    // Inline CTA beneath Severity Breakdown empty text navigates to /review
    const sevLaunch = findAll(
      dom.container,
      (el) => el.dataset.focusKey === 'analytics-severity-empty-launch',
    )[0]
    expect(sevLaunch?.href).toBe('/review')
    sevLaunch?.dispatch('click')
    expect(navigated).toEqual(['/review'])

    // Switch window -> 5 reviews, 0 findings, backend still sends 100%: must still render "—" in muted neutral
    findAll(dom.container, (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '7')[0]?.dispatch('click')
    await flushMicrotasks()

    const verifyCardZeroFindings = findAll(
      dom.container,
      (el) => el.dataset.kpi === 'verification-rate',
    )[0]
    const verifyValZeroFindings = findAll(
      verifyCardZeroFindings!,
      (el) => el.className.includes('vf-an-kpi-value'),
    )[0]
    expect(verifyValZeroFindings?.textContent).toBe('—')
    expect(verifyValZeroFindings?.className).toContain('is-muted')
    expect(verifyValZeroFindings?.className).not.toContain('is-emerald')
    expect(verifyCardZeroFindings?.textContent).not.toContain('100%')

    cleanup()
  })

  it('prevents XSS injection in repository names and dates, and contains zero innerHTML usage', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    // Source audit: zero innerHTML / outerHTML / insertAdjacentHTML
    expect(analyticsSource).not.toContain('innerHTML')
    expect(analyticsSource).not.toContain('outerHTML')
    expect(analyticsSource).not.toContain('insertAdjacentHTML')

    const hostileRepo = '<img src=x onerror=alert(1)>'
    const hostileJsRepo = 'javascript:alert(1)'
    const hostileDate = '<script>alert(1)</script>'

    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl: async () =>
        jsonResponse(
          samplePayload({
            daily_series: [{ date: hostileDate, reviews: 2, findings: 3, high_critical: 1 }],
            top_repositories: [
              { repository: hostileRepo, reviews: 2, findings: 3, high_critical: 1 },
              { repository: hostileJsRepo, reviews: 1, findings: 1, high_critical: 0 },
            ],
          }),
        ),
    })
    await flushMicrotasks()

    expect(findAll(dom.container, (el) => el.tagName === 'SCRIPT')).toHaveLength(0)
    expect(findAll(dom.container, (el) => el.tagName === 'IMG')).toHaveLength(0)
    expect(dom.container.textContent).toContain(hostileRepo)

    const links = findAll(dom.container, (el) => el.className.includes('vf-an-action-link'))
    expect(links).toHaveLength(2)
    for (const link of links) {
      expect(link.href.startsWith('/review?repo=')).toBe(true)
      expect(link.href.startsWith('javascript:')).toBe(false)
    }

    cleanup()
  })

  it('handles external AbortSignal cleanly with a single mount-level listener and renders error retry state', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    // Pre-aborted external signal should skip fetch completely
    const preAborted = new AbortController()
    preAborted.abort()
    let preAbortedFetchCalled = false
    const noopCleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      signal: preAborted.signal,
      fetchImpl: async () => {
        preAbortedFetchCalled = true
        return jsonResponse(samplePayload())
      },
    })
    await flushMicrotasks()
    expect(preAbortedFetchCalled).toBe(false)
    noopCleanup()

    // Error state on 401 renders retry & sign-in controls, then succeeds on retry
    const extController = new AbortController()
    let addListenerCount = 0
    const origAdd = extController.signal.addEventListener.bind(extController.signal)
    extController.signal.addEventListener = ((
      ...args: Parameters<AbortSignal['addEventListener']>
    ) => {
      addListenerCount += 1
      return origAdd(...args)
    }) as AbortSignal['addEventListener']

    let attempt = 0
    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      signal: extController.signal,
      fetchImpl: async () => {
        attempt += 1
        if (attempt === 1) {
          return jsonResponse({ error: 'Authentication required.' }, 401)
        }
        return jsonResponse(samplePayload())
      },
    })
    await flushMicrotasks()

    expect(addListenerCount).toBe(1)
    expect(dom.container.textContent).toContain('Unable to load analytics')
    expect(dom.container.textContent).toContain('Authentication required.')

    const retryBtn = findAll(dom.container, (el) => el.dataset.focusKey === 'analytics-retry')[0]
    const signInLink = findAll(dom.container, (el) => el.dataset.focusKey === 'analytics-signin')[0]
    expect(retryBtn).toBeDefined()
    expect(signInLink?.href).toBe('/login?next=%2Fanalytics')

    retryBtn?.dispatch('click')
    await flushMicrotasks()

    // Still only 1 external abort listener registered across multiple renders!
    expect(addListenerCount).toBe(1)
    expect(dom.container.textContent).toContain('42')

    extController.abort()
    cleanup()
  })

  it('retains previous data, reverts active window pill, and shows inline alert when a window switch fails', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    let call = 0
    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl: async () => {
        call += 1
        if (call === 1) return jsonResponse(samplePayload({ window_days: 30 }))
        return jsonResponse({ error: 'Upstream analytics store unavailable.' }, 503)
      },
    })
    await flushMicrotasks()

    const btn90 = findAll(
      dom.container,
      (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '90',
    )[0]
    btn90?.dispatch('click')
    await flushMicrotasks()

    // Inline alert is visible while previous 30-day data remains rendered
    const alerts = findAll(
      dom.container,
      (el) => el.getAttribute('role') === 'alert' && !el.hidden,
    )
    expect(alerts).toHaveLength(1)
    expect(alerts[0]?.textContent).toContain('Upstream analytics store unavailable.')

    const btn30After = findAll(
      dom.container,
      (el) => el.tagName === 'BUTTON' && el.dataset.windowDays === '30',
    )[0]
    expect(btn30After?.getAttribute('aria-pressed')).toBe('true')
    expect(dom.container.textContent).toContain('42')

    cleanup()
  })

  it('truncates repository names by Unicode code points without splitting surrogate pairs and guards encodeURIComponent against lone surrogates', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    // 199 ASCII chars + 1 emoji (2 UTF-16 code units) + trailing char => 200 code points keeps emoji intact
    const emojiRepo = 'a'.repeat(199) + '🚀' + 'z'
    const parsed = parseAnalyticsPayload({
      window_days: 30,
      kpis: samplePayload().kpis,
      top_repositories: [{ repository: emojiRepo, reviews: 3, findings: 1, high_critical: 0 }],
    })
    expect(Array.from(parsed.top_repositories[0]!.repository)).toHaveLength(200)
    expect(parsed.top_repositories[0]!.repository.endsWith('🚀')).toBe(true)

    // Lone surrogates never throw URIError
    expect(buildRepoReviewHref('acme/repo-\uD800')).toBe('/review?repo=acme%2Frepo-')
    expect(buildRepoReviewHref('\uD800\uDC00')).toBe('/review?repo=%F0%90%80%80')
    expect(buildRepoReviewHref('\uD800')).toBe('/review')
    expect(buildRepoReviewHref('\uDC00')).toBe('/review')

    // Rendering a payload containing a lone surrogate repo name succeeds cleanly
    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl: async () =>
        jsonResponse(
          samplePayload({
            top_repositories: [
              { repository: 'acme/broken-\uD800-name', reviews: 1, findings: 0, high_critical: 0 },
              { repository: '\uD800', reviews: 1, findings: 0, high_critical: 0 },
            ],
          }),
        ),
    })
    await flushMicrotasks()

    const links = findAll(dom.container, (el) => el.className.includes('vf-an-action-link'))
    expect(links).toHaveLength(2)
    expect(links[0]?.href).toBe('/review?repo=acme%2Fbroken--name')
    expect(links[1]?.href).toBe('/review')

    cleanup()
  })

  it('falls back focus to heading h1 when refreshBtn is disabled during refresh and restores focus on SVG chart day hits', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    let resolveRefresh!: (res: Response) => void
    let call = 0
    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl: async () => {
        call += 1
        if (call === 1) return jsonResponse(samplePayload())
        return new Promise<Response>((resolve) => {
          resolveRefresh = resolve
        })
      },
    })
    await flushMicrotasks()

    // 1. Switch to Velocity tab, focus an SVG chart hit rect, trigger Refresh, verify focus restores to that hit rect
    const velocityTabBtn = findAll(
      dom.container,
      (el) => el.dataset.analyticsTab === 'velocity',
    )[0]
    expect(velocityTabBtn).toBeDefined()
    velocityTabBtn?.dispatch('click')

    const hitRect = findAll(
      dom.container,
      (el) => el.getAttribute('data-focus-key') === 'chart-day-2026-11-21',
    )[0]
    expect(hitRect).toBeDefined()
    hitRect?.focus()
    expect(dom.getActiveElement()?.getAttribute('data-focus-key')).toBe('chart-day-2026-11-21')

    const refreshBtn = findAll(
      dom.container,
      (el) => el.dataset.focusKey === 'analytics-refresh',
    )[0]
    refreshBtn?.dispatch('click')
    // Re-rendered with isRefreshing = true; SVG hit rect is still enabled/visible so focus restores to it
    expect(dom.getActiveElement()?.getAttribute('data-focus-key')).toBe('chart-day-2026-11-21')

    resolveRefresh(jsonResponse(samplePayload()))
    await flushMicrotasks()

    // 2. Focus refreshBtn and click it: during refresh, refreshBtn becomes disabled so focus falls back to <h1 tabindex="-1">
    const refreshBtn2 = findAll(
      dom.container,
      (el) => el.dataset.focusKey === 'analytics-refresh',
    )[0]
    expect(refreshBtn2).toBeDefined()
    refreshBtn2?.focus()
    expect(dom.getActiveElement()?.dataset.focusKey).toBe('analytics-refresh')

    refreshBtn2?.dispatch('click')
    const activeDuringRefresh = dom.getActiveElement()
    expect(activeDuringRefresh?.tagName).toBe('H1')
    expect(activeDuringRefresh?.getAttribute('tabindex')).toBe('-1')
    expect(activeDuringRefresh?.dataset.focusKey).toBe('analytics-heading')

    resolveRefresh(jsonResponse(samplePayload()))
    await flushMicrotasks()

    cleanup()
  })

  it('switches left vertical sub-nav focused panes (Summary, Velocity, Severity & Issues, Repositories) and preserves focus', async () => {
    const dom = installStubDom()
    activeRestore = dom.restore

    const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, {
      fetchImpl: async () => jsonResponse(samplePayload()),
    })
    await flushMicrotasks()

    const split = findAll(dom.container, (el) => el.className.includes('vf-ds-split'))[0]
    expect(split).toBeDefined()
    const subnavBtns = findAll(dom.container, (el) => Boolean(el.dataset.analyticsTab))
    expect(subnavBtns.map((b) => b.dataset.analyticsTab)).toEqual([
      'summary',
      'velocity',
      'severity',
      'repositories',
    ])
    expect(subnavBtns.map((b) => b.textContent)).toEqual([
      'Summary',
      'Velocity',
      'Severity & Issues',
      'Repositories',
    ])

    const getPaneHidden = (id: string): boolean =>
      Boolean(findAll(dom.container, (el) => el.dataset.analyticsPane === id)[0]?.hidden)

    expect(getPaneHidden('summary')).toBe(false)
    expect(getPaneHidden('velocity')).toBe(true)
    expect(getPaneHidden('severity')).toBe(true)
    expect(getPaneHidden('repositories')).toBe(true)

    for (const tabId of ['velocity', 'severity', 'repositories', 'summary'] as const) {
      const btn = findAll(dom.container, (el) => el.dataset.analyticsTab === tabId)[0]!
      btn.focus()
      btn.dispatch('click')
      expect(dom.getActiveElement()?.dataset.focusKey).toBe(`analytics-tab-${tabId}`)
      expect(getPaneHidden(tabId)).toBe(false)
      for (const otherId of ['summary', 'velocity', 'severity', 'repositories'] as const) {
        if (otherId !== tabId) {
          expect(getPaneHidden(otherId)).toBe(true)
        }
      }
    }

    cleanup()
  })

  it('enforces [hidden] display:none !important, :focus-visible outlines, and Light/Dark semantic tokens in analytics.css', () => {
    expect(analyticsCss).toMatch(/\.vf-an-header h1:focus-visible,[\s\S]*?outline:\s*2px solid var\(--accent-bright\);/m)
    expect(analyticsCss).not.toMatch(/\.vf-an-header h1:focus-visible,\s*\.vf-an-export-group/)
    expect(analyticsCss).toMatch(/(?:^|\n)\[hidden\]\s*\{\s*display:\s*none\s*!important;/m)
    expect(analyticsCss).toContain('.vf-analytics-root [hidden]')
    expect(analyticsCss).toContain('display: none !important;')
    expect(analyticsCss).toContain(':focus-visible')
    expect(analyticsCss).toContain('var(--bg-surface)')
    expect(analyticsCss).toContain('var(--border-subtle)')
    expect(analyticsCss).toContain('var(--text-primary)')
    expect(analyticsCss).not.toContain('color-scheme: dark')
    expect(analyticsCss).not.toMatch(/#09090b|#0d0d10|#111114|#f4f4f5|#a1a1aa|rgba\(255,\s*255,\s*255/i)
    expect(analyticsCss).not.toContain('outline: none')
    expect(analyticsCss).not.toMatch(/content:\s*;/)
  })

  it('sanitizes CSV formula-injection payloads (including null-prototype objects) and exports CSV / JSON reports with deferred URL.revokeObjectURL', async () => {
    // Formula injection neutralization (=, +, -, @, |, %, \t, \r, \n, leading whitespace) and null-prototype safety
    expect(sanitizeCsvCell('=CMD()')).toBe("'=CMD()")
    expect(sanitizeCsvCell('+1+1')).toBe("'+1+1")
    expect(sanitizeCsvCell('-2+3')).toBe("'-2+3")
    expect(sanitizeCsvCell('@SUM(A1:A2)')).toBe("'@SUM(A1:A2)")
    expect(sanitizeCsvCell('|calc')).toBe("'|calc")
    expect(sanitizeCsvCell('%00')).toBe("'%00")
    expect(sanitizeCsvCell('  =1+1')).toBe("'  =1+1")
    expect(sanitizeCsvCell('\t=1')).toBe("'\t=1")
    expect(sanitizeCsvCell('\r=1')).toBe(`"'\r=1"`)
    expect(sanitizeCsvCell('\n=1')).toBe(`"'\n=1"`)
    expect(sanitizeCsvCell(Object.create(null))).toBe('')
    expect(sanitizeCsvCell('veriforge/api,core')).toBe('"veriforge/api,core"')
    expect(sanitizeCsvCell('veriforge/api')).toBe('veriforge/api')

    // Array guards on malformed daily_series / top_repositories
    const malformedPayload = {
      ...samplePayload({ window_days: 7 }),
      daily_series: null,
      top_repositories: undefined,
    } as unknown as AnalyticsPayload
    expect(() => buildAnalyticsCsv(malformedPayload)).not.toThrow()
    expect(buildAnalyticsCsv(malformedPayload)).toContain('summary,window_days,7')

    const payloadWithFormula: AnalyticsPayload = {
      ...samplePayload({ window_days: 7 }),
      top_repositories: [
        { repository: '=HYPERLINK("https://evil.example")', reviews: 4, findings: 9, high_critical: 2 },
      ],
    }
    const csv = buildAnalyticsCsv(payloadWithFormula)
    expect(csv).toContain('summary,window_days,7')
    expect(csv).toContain(`"'=HYPERLINK(""https://evil.example"")",4,9,2`)

    const json = buildAnalyticsJson(payloadWithFormula, '2026-12-17T00:00:00Z')
    const parsed = JSON.parse(json) as { exported_at: string; report: AnalyticsPayload }
    expect(parsed.exported_at).toBe('2026-12-17T00:00:00Z')
    expect(parsed.report.window_days).toBe(7)

    // Mounted Export CSV and Export JSON buttons trigger Blob download + deferred URL.revokeObjectURL
    vi.useFakeTimers()
    const dom = installStubDom()
    activeRestore = dom.restore
    const origCreateObjectUrl = URL.createObjectURL
    const origRevokeObjectUrl = URL.revokeObjectURL
    const createdBlobs: Blob[] = []
    const revokedUrls: string[] = []
    let urlSeq = 0
    URL.createObjectURL = ((blob: Blob) => {
      createdBlobs.push(blob)
      return `blob:veriforge-test-${++urlSeq}`
    }) as typeof URL.createObjectURL
    URL.revokeObjectURL = ((url: string) => {
      revokedUrls.push(url)
    }) as typeof URL.revokeObjectURL

    try {
      const fetchImpl: typeof fetch = async () => jsonResponse(payloadWithFormula)
      const cleanup = mountAnalyticsPage(dom.container as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      const exportCsvBtn = findAll(dom.container, (el) => el.dataset.action === 'export-csv')[0]
      expect(exportCsvBtn).toBeDefined()
      expect(exportCsvBtn?.disabled).toBe(false)

      exportCsvBtn?.dispatch('click')
      expect(dom.container.textContent).toContain('Exported veriforge-analytics-7d.csv.')

      // Re-query JSON button after re-render
      const exportJsonBtn = findAll(dom.container, (el) => el.dataset.action === 'export-json')[0]
      expect(exportJsonBtn).toBeDefined()
      exportJsonBtn?.dispatch('click')
      expect(dom.container.textContent).toContain('Exported veriforge-analytics-7d.json.')

      expect(createdBlobs).toHaveLength(2)
      expect(createdBlobs[0]?.type).toContain('text/csv')
      expect(createdBlobs[1]?.type).toContain('application/json')

      // Deferred revocation: not revoked synchronously before 1000ms
      expect(revokedUrls).toEqual([])
      vi.advanceTimersByTime(1000)
      expect(revokedUrls).toEqual(['blob:veriforge-test-1', 'blob:veriforge-test-2'])

      const docWithTracking = globalThis.document as unknown as {
        body: StubEl | null
        createdElements: StubEl[]
      }
      const downloadAnchors = docWithTracking.createdElements.filter(
        (el) => el.tagName === 'A' && el.download.startsWith('veriforge-analytics-'),
      )
      expect(downloadAnchors.map((a) => a.download)).toEqual([
        'veriforge-analytics-7d.csv',
        'veriforge-analytics-7d.json',
      ])
      expect(downloadAnchors.every((a) => a.clicked && a.removed)).toBe(true)

      // When document.body is unavailable, triggerAnalyticsDownload returns false and button shows inline error
      docWithTracking.body = null
      expect(triggerAnalyticsDownload('test.csv', 'a,b', 'text/csv')).toBe(false)
      const csvBtnAfter = findAll(dom.container, (el) => el.dataset.action === 'export-csv')[0]
      csvBtnAfter?.dispatch('click')
      expect(dom.container.textContent).toContain('Could not start CSV download')

      cleanup()
    } finally {
      vi.useRealTimers()
      URL.createObjectURL = origCreateObjectUrl
      URL.revokeObjectURL = origRevokeObjectUrl
    }
  })
})
