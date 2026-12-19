/// <reference types="node" />
import { afterEach, describe, expect, it, vi } from 'vitest'
import { readFileSync } from 'node:fs'

const docsCssRaw = readFileSync(new URL('./styles/docs.css', import.meta.url), 'utf8')
import {
  DOCS_ALL_NAV_ITEMS,
  DOCS_API_ENDPOINTS,
  DOCS_ARCHITECTURE_ROWS,
  DOCS_FAQS,
  DOCS_FEATURE_STATUS_ROWS,
  DOCS_INTEGRATION_MODES,
  DOCS_LIMITATIONS,
  DOCS_NAV_GROUPS,
  DOCS_OVERVIEW_CARDS,
  DOCS_PRODUCT_TABS,
  DOCS_QUICKSTART_TABS,
  DOCS_ROADMAP_NAV_ITEM,
  DOCS_RUNTIME_RULES,
  DOCS_SECTION_ANCHORS,
  DOCS_SECTION_IDS,
  DOCS_TOC_ITEMS,
  buildDocsPageMarkdown,
  filterDocsNavGroups,
  filterDocsSections,
  getDocsContextualToc,
  getDocsPagination,
  mountDocsPage,
  resolveDocsSectionSlug,
} from './docs-page'

type ListenerEntry = {
  type: string
  fn: (event: MockEvent) => void
}

type MockEvent = {
  type: string
  key?: string
  ctrlKey?: boolean
  metaKey?: boolean
  shiftKey?: boolean
  altKey?: boolean
  button?: number
  target?: unknown
  defaultPrevented: boolean
  preventDefault: () => void
}

function createMockEvent(type: string, init: Partial<MockEvent> = {}): MockEvent {
  const ev: MockEvent = {
    type,
    button: 0,
    defaultPrevented: false,
    preventDefault() {
      ev.defaultPrevented = true
    },
    ...init,
  }
  return ev
}

class FakeNode {
  parentElement: FakeElement | null = null
  textContentValue = ''

  get textContent(): string {
    return this.textContentValue
  }

  set textContent(val: string) {
    this.textContentValue = val ?? ''
  }
}

class FakeClassList {
  private readonly host: FakeElement
  constructor(host: FakeElement) {
    this.host = host
  }
  private tokens(): string[] {
    return this.host.className.split(/\s+/).filter(Boolean)
  }
  add(...names: string[]): void {
    const set = new Set(this.tokens())
    for (const n of names) if (n) set.add(n)
    this.host.className = Array.from(set).join(' ')
  }
  remove(...names: string[]): void {
    const drop = new Set(names)
    this.host.className = this.tokens()
      .filter((t) => !drop.has(t))
      .join(' ')
  }
  contains(name: string): boolean {
    return this.tokens().includes(name)
  }
  toggle(name: string, force?: boolean): boolean {
    const has = this.contains(name)
    const next = force !== undefined ? force : !has
    if (next) this.add(name)
    else this.remove(name)
    return next
  }
}

class FakeElement extends FakeNode {
  tagName: string
  id = ''
  className = ''
  href = ''
  target = ''
  rel = ''
  type = ''
  value = ''
  placeholder = ''
  hidden = false
  open = false
  tabIndex = 0
  focused = false
  isConnected = true
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: FakeNode[] = []
  classList: FakeClassList
  private listeners: ListenerEntry[] = []

  constructor(tagName: string) {
    super()
    this.tagName = tagName.toUpperCase()
    this.classList = new FakeClassList(this)
  }

  override get textContent(): string {
    if (this.children.length === 0) return this.textContentValue
    return this.children.map((c) => c.textContent).join('')
  }

  override set textContent(val: string) {
    this.children = []
    this.textContentValue = val ?? ''
  }

  get firstElementChild(): FakeElement | null {
    for (const child of this.children) {
      if (child instanceof FakeElement) return child
    }
    return null
  }

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, String(value))
    if (name === 'class') this.className = String(value)
    if (name === 'id') this.id = String(value)
  }

  getAttribute(name: string): string | null {
    if (name === 'class') return this.className
    if (name === 'id') return this.id
    return this.attributes.get(name) ?? null
  }

  removeAttribute(name: string): void {
    this.attributes.delete(name)
  }

  append(...nodes: Array<FakeNode | string>): void {
    for (const n of nodes) {
      if (typeof n === 'string') {
        const txt = new FakeNode()
        txt.textContent = n
        txt.parentElement = this
        this.children.push(txt)
      } else {
        n.parentElement = this
        this.children.push(n)
      }
    }
  }

  replaceChildren(...nodes: Array<FakeNode | string>): void {
    this.children = []
    this.textContentValue = ''
    this.append(...nodes)
  }

  remove(): void {
    if (!this.parentElement) return
    const idx = this.parentElement.children.indexOf(this)
    if (idx >= 0) this.parentElement.children.splice(idx, 1)
    this.parentElement = null
  }

  addEventListener(
    type: string,
    fn: (event: MockEvent) => void,
    options?: { signal?: AbortSignal; once?: boolean },
  ): void {
    if (options?.signal?.aborted) return
    const entry: ListenerEntry = { type, fn }
    this.listeners.push(entry)
    options?.signal?.addEventListener(
      'abort',
      () => {
        const idx = this.listeners.indexOf(entry)
        if (idx >= 0) this.listeners.splice(idx, 1)
      },
      { once: true },
    )
  }

  dispatchEvent(ev: MockEvent): void {
    for (const entry of [...this.listeners]) {
      if (entry.type === ev.type) entry.fn(ev)
    }
  }

  click(): void {
    this.dispatchEvent(createMockEvent('click', { target: this }))
  }

  focus(_options?: { preventScroll?: boolean }): void {
    this.focused = true
  }

  blur(): void {
    this.focused = false
  }

  select(): void {
    // no-op for tests
  }

  scrollIntoView(): void {
    // no-op for tests
  }

  getBoundingClientRect(): { top: number; left: number; width: number; height: number } {
    return { top: 0, left: 0, width: 100, height: 100 }
  }

  matchesSelector(selector: string): boolean {
    if (selector.startsWith('.')) {
      return this.classList.contains(selector.slice(1))
    }
    const attrMatch = /^\[([a-zA-Z0-9-]+)(?:=["']?([^"'\]]+)["']?)?\]$/.exec(selector)
    if (attrMatch) {
      const attrName = attrMatch[1]!
      const expected = attrMatch[2]
      const actual = attrName.startsWith('data-')
        ? this.dataset[
            attrName
              .slice(5)
              .replace(/-([a-z])/g, (_, ch: string) => ch.toUpperCase())
          ]
        : this.getAttribute(attrName) ?? undefined
      return expected === undefined ? actual !== undefined : actual === expected
    }
    return this.tagName.toLowerCase() === selector.toLowerCase()
  }

  querySelectorAll(selector: string): FakeElement[] {
    const matches: FakeElement[] = []
    const walk = (node: FakeElement): void => {
      for (const child of node.children) {
        if (child instanceof FakeElement) {
          if (child.matchesSelector(selector)) matches.push(child)
          walk(child)
        }
      }
    }
    walk(this)
    return matches
  }

  querySelector(selector: string): FakeElement | null {
    return this.querySelectorAll(selector)[0] ?? null
  }
}

function installMockDom() {
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const origNavigator = globalThis.navigator

  const body = new FakeElement('body')
  const root = new FakeElement('div')
  root.id = 'app'
  body.append(root)

  const winListeners: ListenerEntry[] = []

  const fakeDoc = {
    title: '',
    body,
    createElement(tag: string) {
      return new FakeElement(tag)
    },
    createElementNS(_ns: string, tag: string) {
      return new FakeElement(tag)
    },
    createTextNode(text: string) {
      const n = new FakeNode()
      n.textContent = text
      return n
    },
    getElementById(id: string): FakeElement | null {
      const walk = (node: FakeElement): FakeElement | null => {
        if (node.id === id) return node
        for (const child of node.children) {
          if (child instanceof FakeElement) {
            const found = walk(child)
            if (found) return found
          }
        }
        return null
      }
      return walk(body)
    },
  }

  let rafSeq = 0
  const pendingRafs = new Map<number, ReturnType<typeof setTimeout>>()

  const fakeWin = {
    scrollY: 0,
    location: { pathname: '/docs', hash: '' },
    history: {
      replaceState: vi.fn((_s: unknown, _t: string, url?: string) => {
        if (typeof url === 'string') {
          const [p, h] = url.split('#')
          fakeWin.location.pathname = p ?? '/docs'
          fakeWin.location.hash = h ? `#${h}` : ''
        }
      }),
    },
    matchMedia: () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }),
    setTimeout: globalThis.setTimeout.bind(globalThis),
    clearTimeout: globalThis.clearTimeout.bind(globalThis),
    requestAnimationFrame: (cb: () => void) => {
      const id = ++rafSeq
      const timer = globalThis.setTimeout(() => {
        pendingRafs.delete(id)
        cb()
      }, 0)
      pendingRafs.set(id, timer)
      return id
    },
    cancelAnimationFrame: (id: number) => {
      const timer = pendingRafs.get(id)
      if (timer !== undefined) {
        globalThis.clearTimeout(timer)
        pendingRafs.delete(id)
      }
    },
    addEventListener(
      type: string,
      fn: (event: MockEvent) => void,
      options?: { signal?: AbortSignal },
    ) {
      if (options?.signal?.aborted) return
      const entry: ListenerEntry = { type, fn }
      winListeners.push(entry)
      options?.signal?.addEventListener(
        'abort',
        () => {
          const idx = winListeners.indexOf(entry)
          if (idx >= 0) winListeners.splice(idx, 1)
        },
        { once: true },
      )
    },
    dispatchEvent(ev: MockEvent) {
      for (const entry of [...winListeners]) {
        if (entry.type === ev.type) entry.fn(ev)
      }
    },
  }

  const writeText = vi.fn().mockResolvedValue(undefined)

  Object.defineProperty(globalThis, 'document', { value: fakeDoc, configurable: true })
  Object.defineProperty(globalThis, 'window', { value: fakeWin, configurable: true })
  Object.defineProperty(globalThis, 'navigator', {
    value: { clipboard: { writeText } },
    configurable: true,
  })

  return {
    root,
    fakeDoc,
    fakeWin,
    writeText,
    restore() {
      for (const timer of pendingRafs.values()) globalThis.clearTimeout(timer)
      pendingRafs.clear()
      Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true })
      Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
      Object.defineProperty(globalThis, 'navigator', { value: origNavigator, configurable: true })
    },
  }
}

let activeRestore: (() => void) | undefined

afterEach(() => {
  activeRestore?.()
  activeRestore = undefined
})

describe('docs-page structure, filtering, and verified Veriforge facts', () => {
  it('defines 10 uniquely numbered sections across 4 navigation groups', () => {
    expect(DOCS_NAV_GROUPS.length).toBe(4)
    expect(DOCS_SECTION_IDS.length).toBe(10)
    expect(new Set(DOCS_SECTION_IDS).size).toBe(10)

    const nums = DOCS_NAV_GROUPS.flatMap((g) => g.items.map((i) => i.num))
    expect(nums).toEqual(['01', '02', '03', '04', '05', '06', '07', '08', '09', '10'])
  })

  it('resolves exact section IDs and friendly subpath aliases', () => {
    expect(resolveDocsSectionSlug('api-reference')).toBe('api-reference')
    expect(resolveDocsSectionSlug('/api/')).toBe('api-reference')
    expect(resolveDocsSectionSlug('quickstart')).toBe('getting-started')
    expect(resolveDocsSectionSlug('cli')).toBe('cli-sdk-mcp')
    expect(resolveDocsSectionSlug('sandbox')).toBe('workspace-security')
    expect(resolveDocsSectionSlug('limitations')).toBe('limitations')
    expect(resolveDocsSectionSlug('roadmap-mockups')).toBe('roadmap-mockups')
    expect(resolveDocsSectionSlug('mockups')).toBe('roadmap-mockups')
    expect(resolveDocsSectionSlug('unknown-section')).toBeUndefined()
    expect(resolveDocsSectionSlug('toString')).toBeUndefined()
    expect(resolveDocsSectionSlug('constructor')).toBeUndefined()
    expect(resolveDocsSectionSlug('__proto__')).toBeUndefined()
    expect(getDocsContextualToc('toString')).toEqual(DOCS_SECTION_ANCHORS.overview)
    expect(getDocsContextualToc('constructor')).toEqual(DOCS_SECTION_ANCHORS.overview)
    expect(getDocsContextualToc('__proto__')).toEqual(DOCS_SECTION_ANCHORS.overview)
  })

  it('filters sidebar sections by label, number, and keywords', () => {
    expect(filterDocsNavGroups('').length).toBe(DOCS_NAV_GROUPS.length)
    const osvMatches = filterDocsNavGroups('osv')
    expect(osvMatches.flatMap((g) => g.items.map((i) => i.id))).toEqual(['workspace-security'])
    const bugBankMatches = filterDocsNavGroups('bug bank')
    expect(bugBankMatches.flatMap((g) => g.items.map((i) => i.id))).toEqual([
      'how-review-works',
      'limitations',
    ])
    expect(filterDocsNavGroups('zzzz-no-match')).toEqual([])
  })

  it('documents all 5 real services, 9 runtime security rules, real API endpoints, and honest limitations', () => {
    expect(DOCS_ARCHITECTURE_ROWS.length).toBe(5)
    expect(DOCS_RUNTIME_RULES.length).toBe(9)
    expect(DOCS_API_ENDPOINTS.some((e) => e.path === '/v1/open/reviews')).toBe(true)
    expect(DOCS_API_ENDPOINTS.some((e) => e.path === '/v1/open/coding/run')).toBe(true)
    expect(DOCS_API_ENDPOINTS.some((e) => e.path === '/v1/webhooks/github-app')).toBe(true)
    expect(DOCS_LIMITATIONS.length).toBeGreaterThanOrEqual(6)
    expect(DOCS_FAQS.length).toBeGreaterThanOrEqual(6)

    const limText = JSON.stringify(DOCS_LIMITATIONS)
    expect(limText).toContain('6,518 seed entries (2 adjudicated Markdown + 6,457 promoted public PR-review patterns + 59 adjudicated bug-report patterns')
    expect(limText).not.toContain('6518')
    expect(limText).not.toContain('4,730')
    expect(limText).toContain('qwen3-embedding-8b')
    expect(limText).toContain('0g-embed+hybrid')
    expect(limText).toContain('384-dimensional HashedNGramEmbedder')
    expect(limText).toContain('allow_internet_access=False')
    expect(limText).not.toContain('stateless with no login')
    expect(limText).toContain('vf_live_')

    const docsSource = readFileSync(new URL('./docs-page.ts', import.meta.url), 'utf8')
    expect(docsSource).not.toMatch(/\b2911\+?\b/)
    expect(docsSource).not.toContain('4,730')
    expect(docsSource).toContain('6,518')
    expect(docsSource).toContain('12 files / 384 KiB')

    const faqText = JSON.stringify(DOCS_FAQS)
    expect(faqText).toContain('.veriforge.yml')
    expect(faqText).toContain('2,000,000')
    expect(faqText).toContain('vf_live_')
  })
})

describe('Veriforge 3-column docs portal data & helpers', () => {
  it('defines all 10 product category tabs and filters sections accurately', () => {
    expect(DOCS_PRODUCT_TABS.map((t) => t.label)).toEqual([
      'All Docs',
      'Quickstart',
      'PR Review',
      'Verify & Citations',
      'Secure',
      'CLI, SDK & MCP',
      'API',
      'GitHub App',
      'Bug Bank & Eval',
      'Self-Hosting',
    ])
    expect(filterDocsSections('', 'all').length).toBe(DOCS_ALL_NAV_ITEMS.length)
    expect(filterDocsSections('', 'secure')).toEqual(['workspace-security'])
    expect(filterDocsSections('', 'api')).toEqual(['api-reference'])
    expect(filterDocsSections('capabilities', 'all')).toEqual(['roadmap-mockups'])
    expect(filterDocsSections('slack bot', 'self-hosting')).toEqual(['roadmap-mockups'])
  })

  it('defines 4 quickstart code tabs, overview product cards, integration modes, and live feature status rows', () => {
    expect(DOCS_QUICKSTART_TABS.map((t) => t.label)).toEqual([
      'CLI (npx)',
      'HTTP API (curl)',
      'TypeScript SDK',
      'MCP Server',
    ])
    expect(DOCS_OVERVIEW_CARDS.some((c) => c.featured && c.title === 'Open PR Review')).toBe(true)
    expect(DOCS_OVERVIEW_CARDS.length).toBe(6)

    expect(DOCS_INTEGRATION_MODES.length).toBe(5)
    expect(DOCS_INTEGRATION_MODES.map((m) => m.mode)).toEqual([
      'Web UI (/review)',
      'Local CLI',
      'GitHub App',
      'Open HTTP API',
      'MCP Server',
    ])

    expect(DOCS_ROADMAP_NAV_ITEM.badge).toBe('Live')
    expect(DOCS_ROADMAP_NAV_ITEM.label).toBe('Dashboard Capabilities')
    const mockupRows = DOCS_FEATURE_STATUS_ROWS.filter((r) => r.status === 'Mockup')
    const liveRows = DOCS_FEATURE_STATUS_ROWS.filter((r) => r.status === 'Live')
    expect(mockupRows.length).toBe(0)
    expect(liveRows.length).toBe(16)
    const liveJoined = liveRows.map((r) => `${r.feature} ${r.surface}`).join(' ')
    for (const view of [
      'Triage',
      'Automations',
      'Slack Bot',
      'Analytics',
      'Scopes',
      'Attack Surface',
      'Supply Chain',
      '/settings/billing',
    ]) {
      expect(liveJoined).toContain(view)
    }
  })

  it('generates On this page TOC entries, pagination neighbors, and clean Markdown summary', () => {
    expect(DOCS_TOC_ITEMS.length).toBe(DOCS_ALL_NAV_ITEMS.length)
    expect(DOCS_TOC_ITEMS.at(-1)).toEqual({
      id: 'roadmap-mockups',
      num: '11',
      label: 'Dashboard Capabilities',
      badge: 'Live',
    })

    const firstPage = getDocsPagination('overview')
    expect(firstPage.prev).toBeUndefined()
    expect(firstPage.next?.id).toBe('getting-started')

    const lastPage = getDocsPagination('roadmap-mockups')
    expect(lastPage.prev?.id).toBe('faq')
    expect(lastPage.next).toBeUndefined()

    const md = buildDocsPageMarkdown({ categoryId: 'api', sectionId: 'api-reference' })
    expect(md).toContain('# Veriforge Documentation')
    expect(md).toContain('Scope: API · Section 06 (API Reference)')
    expect(md).toContain('npx -y @sieralabsveriforge/cli@0.1.0')
    expect(md).toContain('Live Dashboard Workspace: Triage, Automations, Slack Bot')
  })
})

describe('mountDocsPage interactive DOM behavior', () => {
  it('supports product category tabs, tabbed quickstart switcher, Copy page, search, TOC, Live capabilities badge, and feedback widget', async () => {
    const dom = installMockDom()
    activeRestore = dom.restore

    const dispose = mountDocsPage(dom.root as unknown as HTMLElement, {
      probeHealth: false,
      onNavigate: vi.fn(),
    })

    // 1. Product category tabs render and filter sections
    const catTabs = dom.root.querySelectorAll('.vf-docs-category-tab')
    expect(catTabs.length).toBe(10)
    const apiTab = catTabs.find((b) => b.dataset.categoryId === 'api')!
    apiTab.click()
    expect(apiTab.classList.contains('is-active')).toBe(true)
    expect(apiTab.getAttribute('aria-selected')).toBe('true')

    const apiSection = dom.fakeDoc.getElementById('api-reference')!
    const overviewSection = dom.fakeDoc.getElementById('overview')!
    expect(apiSection.hidden).toBe(false)
    expect(overviewSection.hidden).toBe(true)

    // Reset back to All Docs
    const allTab = catTabs.find((b) => b.dataset.categoryId === 'all')!
    allTab.click()
    expect(overviewSection.hidden).toBe(false)

    // 2. Interactive tabbed quickstart code switcher
    const qsTabs = dom.root.querySelectorAll('.vf-docs-code-tab')
    const qsPanels = dom.root.querySelectorAll('.vf-docs-code-panel')
    expect(qsTabs.length).toBe(4)
    expect(qsPanels[0]?.hidden).toBe(false)
    expect(qsPanels[2]?.hidden).toBe(true)

    const sdkTab = qsTabs.find((b) => b.dataset.quickstartTab === 'sdk')!
    sdkTab.click()
    expect(sdkTab.getAttribute('aria-selected')).toBe('true')
    expect(qsPanels.find((p) => p.dataset.quickstartPanel === 'sdk')?.hidden).toBe(false)
    expect(qsPanels.find((p) => p.dataset.quickstartPanel === 'cli')?.hidden).toBe(true)

    // 3. Copy page button copies clean Markdown summary
    const copyPageBtn = dom.root.querySelector('[data-action="copy-page"]')!
    copyPageBtn.click()
    await Promise.resolve()
    expect(dom.writeText).toHaveBeenCalledTimes(1)
    expect(String(dom.writeText.mock.calls[0]?.[0])).toContain('# Veriforge Documentation')

    // 4. Search input live filtering + Ctrl+K focus + Escape clear
    const searchInput = dom.root.querySelector('.vf-docs-global-search-input')!
    dom.fakeWin.dispatchEvent(createMockEvent('keydown', { key: 'k', ctrlKey: true }))
    expect(searchInput.focused).toBe(true)

    searchInput.value = 'slack bot'
    searchInput.dispatchEvent(createMockEvent('input', { target: searchInput }))
    const roadmapSection = dom.fakeDoc.getElementById('roadmap-mockups')!
    expect(roadmapSection.hidden).toBe(false)
    expect(apiSection.hidden).toBe(true)

    searchInput.dispatchEvent(createMockEvent('keydown', { key: 'Escape', target: searchInput }))
    expect(searchInput.value).toBe('')
    expect(apiSection.hidden).toBe(false)

    // 5. Right "On this page" TOC shows contextual sub-anchors (de-duplicated from left sidebar)
    const rightToc = dom.root.querySelector('.vf-docs-toc')!
    const sidebar = dom.root.querySelector('.vf-docs-sidebar')!
    // Step 4 left activeSection on roadmap-mockups; right TOC shows only its contextual anchor
    expect(rightToc.dataset.activeSection).toBe('roadmap-mockups')
    const roadmapSidebarLink = sidebar.querySelector('[data-section-id="roadmap-mockups"]')!
    expect(roadmapSidebarLink.textContent).toContain('Dashboard Capabilities')
    expect(roadmapSidebarLink.textContent).toContain('Live')
    expect(roadmapSidebarLink.classList.contains('is-active')).toBe(true)
    const roadmapTocLinks = rightToc.querySelectorAll('.vf-docs-toc-link')
    expect(roadmapTocLinks.map((l) => l.dataset.tocAnchorId)).toEqual(['capabilities-matrix'])
    expect(roadmapTocLinks[0]?.classList.contains('is-active')).toBe(true)

    // Clicking Overview in left sidebar switches contextual right TOC to Overview's sub-anchors
    const overviewSidebarLink = sidebar.querySelector('[data-section-id="overview"]')!
    overviewSidebarLink.click()
    expect(overviewSidebarLink.classList.contains('is-active')).toBe(true)
    expect(rightToc.dataset.activeSection).toBe('overview')
    const overviewTocLinks = rightToc.querySelectorAll('.vf-docs-toc-link')
    expect(overviewTocLinks.length).toBe(DOCS_SECTION_ANCHORS.overview!.length)
    expect(overviewTocLinks.length).toBeLessThan(DOCS_ALL_NAV_ITEMS.length)
    expect(overviewTocLinks.map((l) => l.dataset.tocAnchorId)).toEqual(
      getDocsContextualToc('overview').map((a) => a.id),
    )

    // 6. Zero stale mockup pills remain; live pills render for Dashboard Capabilities
    const mockupPills = dom.root.querySelectorAll('.is-mockup')
    expect(mockupPills.length).toBe(0)
    const livePills = dom.root.querySelectorAll('.is-live')
    expect(livePills.length).toBeGreaterThanOrEqual(16)

    // 7. Feedback widget ("Was this page helpful?") stateful acknowledgment
    const yesBtn = dom.root.querySelector('[data-feedback="yes"]')!
    const noBtn = dom.root.querySelector('[data-feedback="no"]')!
    const ack = dom.root.querySelector('.vf-docs-feedback-ack')!
    expect(ack.hidden).toBe(true)

    yesBtn.click()
    expect(yesBtn.getAttribute('aria-pressed')).toBe('true')
    expect(noBtn.getAttribute('aria-pressed')).toBe('false')
    expect(ack.hidden).toBe(false)
    expect(ack.textContent).toContain('Thanks')

    noBtn.click()
    expect(yesBtn.getAttribute('aria-pressed')).toBe('false')
    expect(noBtn.getAttribute('aria-pressed')).toBe('true')
    expect(ack.textContent).toContain('GitHub')

    // 8. Clean AbortController teardown removes window keydown listener
    dispose()
    searchInput.focused = false
    dom.fakeWin.dispatchEvent(createMockEvent('keydown', { key: 'k', ctrlKey: true }))
    expect(searchInput.focused).toBe(false)
  })
})

describe('PR review regressions: CSS [hidden]/content, pagination edge cases, slug resolution, focus & ARIA', () => {
  it('defines valid stepper content and explicit [hidden] rules in styles/docs.css', () => {
    expect(docsCssRaw).not.toMatch(/content:\s*;/)
    expect(docsCssRaw).toContain("content: '';")
    expect(docsCssRaw).toContain('.vf-docs-root [hidden]')
    expect(docsCssRaw).toContain('.vf-docs-shell [hidden]')
    for (const selector of [
      '.vf-docs-section[hidden]',
      '.vf-docs-empty-card[hidden]',
      '.vf-docs-filter-banner[hidden]',
      '.vf-docs-page-card[hidden]',
      '.vf-docs-search-clear[hidden]',
      '.vf-docs-nav-group[hidden]',
      '.vf-docs-mobile-drawer[hidden]',
    ]) {
      expect(docsCssRaw).toContain(selector)
    }
  })

  it('handles empty visibleSectionIds and unknown activeSectionId in getDocsPagination', () => {
    expect(getDocsPagination('overview', [])).toEqual({})
    expect(getDocsPagination('unknown', ['not-a-real-section'])).toEqual({})
    expect(getDocsPagination('unknown-section')).toEqual({ next: DOCS_ALL_NAV_ITEMS[0] })
    expect(getDocsPagination('unknown-section', ['api-reference', 'github-app'])).toEqual({
      next: DOCS_ALL_NAV_ITEMS.find((i) => i.id === 'api-reference'),
    })
  })

  it('resolves options.sectionId aliases and rejects invalid slugs cleanly', () => {
    const dom = installMockDom()
    activeRestore = dom.restore

    const disposeAlias = mountDocsPage(dom.root as unknown as HTMLElement, {
      sectionId: 'quickstart',
      probeHealth: false,
    })
    const gsNav = dom.root.querySelector('.vf-docs-sidebar')!.querySelector('[data-section-id="getting-started"]')!
    expect(gsNav.classList.contains('is-active')).toBe(true)
    expect(dom.root.querySelector('.vf-docs-toc')!.dataset.activeSection).toBe('getting-started')
    disposeAlias()

    const disposeInvalid = mountDocsPage(dom.root as unknown as HTMLElement, {
      sectionId: '__proto__',
      probeHealth: false,
    })
    const overviewNav = dom.root.querySelector('.vf-docs-sidebar')!.querySelector('[data-section-id="overview"]')!
    expect(overviewNav.classList.contains('is-active')).toBe(true)
    expect(dom.root.querySelector('.vf-docs-toc')!.dataset.activeSection).toBe('overview')
    disposeInvalid()
  })

  it('preserves visible target on category switch under active search, updates URL hash, and supports tablist ARIA/keyboard nav', () => {
    const dom = installMockDom()
    activeRestore = dom.restore

    const dispose = mountDocsPage(dom.root as unknown as HTMLElement, {
      probeHealth: false,
    })

    const contentPanel = dom.root.querySelector('.vf-docs-content')!
    expect(contentPanel.id).toBe('vf-docs-content-panel')

    const catTabs = dom.root.querySelectorAll('.vf-docs-category-tab')
    for (const tab of catTabs) {
      expect(tab.getAttribute('aria-controls')).toBe('vf-docs-content-panel')
    }

    // ArrowRight & End keyboard navigation on category tabs
    const allTab = catTabs[0]!
    expect(allTab.tabIndex).toBe(0)
    expect(catTabs[1]!.tabIndex).toBe(-1)

    allTab.dispatchEvent(createMockEvent('keydown', { key: 'ArrowRight', target: allTab }))
    expect(catTabs[1]!.getAttribute('aria-selected')).toBe('true')
    expect(catTabs[1]!.tabIndex).toBe(0)
    expect(catTabs[1]!.focused).toBe(true)
    expect(dom.fakeWin.location.hash).toBe('#getting-started')

    catTabs[1]!.dispatchEvent(createMockEvent('keydown', { key: 'End', target: catTabs[1]! }))
    const lastTab = catTabs[catTabs.length - 1]!
    expect(lastTab.getAttribute('aria-selected')).toBe('true')
    expect(dom.fakeWin.location.hash).toBe('#configuration')

    // Filter with search so overview is hidden, then click All Docs: active section stays visible (roadmap-mockups)
    const searchInput = dom.root.querySelector('.vf-docs-global-search-input')!
    searchInput.value = 'slack bot'
    searchInput.dispatchEvent(createMockEvent('input', { target: searchInput }))

    allTab.click()
    const sidebarEl = dom.root.querySelector('.vf-docs-sidebar')!
    const overviewNav = sidebarEl.querySelector('[data-section-id="overview"]')!
    const roadmapNav = sidebarEl.querySelector('[data-section-id="roadmap-mockups"]')!
    expect(overviewNav.classList.contains('is-active')).toBe(false)
    expect(roadmapNav.classList.contains('is-active')).toBe(true)
    expect(dom.root.querySelector('.vf-docs-toc')!.dataset.activeSection).toBe('roadmap-mockups')

    // Mobile toggle aria-controls + focus transfer out of hidden mobile drawer on link activation
    const mobileToggle = dom.root.querySelector('.vf-docs-mobile-toggle')!
    const mobileDrawer = dom.root.querySelector('.vf-docs-mobile-drawer')!
    expect(mobileDrawer.id).toBe('vf-docs-mobile-drawer')
    expect(mobileToggle.getAttribute('aria-controls')).toBe('vf-docs-mobile-drawer')

    // Clear search and open mobile drawer, then click a mobile nav link
    searchInput.value = ''
    searchInput.dispatchEvent(createMockEvent('input', { target: searchInput }))
    mobileToggle.click()
    expect(mobileDrawer.hidden).toBe(false)

    const mobileApiLink = mobileDrawer.querySelector('[data-section-id="api-reference"]')!
    mobileApiLink.click()
    expect(mobileDrawer.hidden).toBe(true)
    const apiHeading = dom.fakeDoc.getElementById('api-reference')!.querySelector('h2')!
    expect(apiHeading.getAttribute('tabindex')).toBe('-1')
    expect(apiHeading.focused).toBe(true)

    dispose()
  })

  it('enforces non-occluded docs subbar, emerald accent unification, scrollable tablist & tables, sidebar bottom padding, and mobile search polish in docs.css', () => {
    const css = readFileSync(new URL('./styles/docs.css', import.meta.url), 'utf8')
    expect(css).toContain('#34d399')
    expect(css).not.toContain('232, 139, 72')
    expect(css).toMatch(/\.vf-docs-subbar\s*\{[^}]*position:\s*relative;/s)
    expect(css).toMatch(/\.vf-docs-section\s*\{[^}]*scroll-margin-top:\s*132px;/s)
    expect(css).toMatch(/\.vf-docs-category-tabs\s*\{[^}]*overflow-x:\s*auto;/s)
    expect(css).toMatch(/\.vf-docs-category-tab\s*\{[^}]*flex-shrink:\s*0;[^}]*white-space:\s*nowrap;/s)
    expect(css).toMatch(/\.vf-docs-table-wrap\s*\{[^}]*overflow-x:\s*auto;[^}]*max-width:\s*100%;/s)
    expect(css).toMatch(/\.vf-docs-table\s*\{[^}]*min-width:\s*560px;/s)
    expect(css).toMatch(/\.vf-docs-table td code[\s\S]*?white-space:\s*nowrap;/)
    expect(css).toMatch(/\.vf-docs-sidebar\s*\{[^}]*padding-bottom:\s*32px;/s)
    expect(css).toContain('-webkit-search-cancel-button')
    expect(css).toMatch(/@media \(max-width: 768px\)\s*\{[\s\S]*?\.vf-docs-search-kbd\s*\{[^}]*display:\s*none;/)
    expect(css).not.toMatch(/:focus-visible\s*\{[^}]*outline:\s*none/s)
    expect(css).toMatch(/\.vf-docs-category-tab:focus-visible\s*\{[^}]*outline:\s*2px solid/s)
    expect(css).toMatch(/\.vf-docs-copy-page-btn:focus-visible\s*\{[^}]*outline:\s*2px solid/s)
    expect(css).toMatch(/\.vf-docs-code-tab:focus-visible\s*\{[^}]*outline:\s*2px solid/s)
    expect(css).toMatch(/^\[hidden\],/m)
    expect(css).toMatch(/\.vf-docs-copy-page-btn\[hidden\][\s\S]*?display:\s*none\s*!important;/s)
  })
})
