import { describe, expect, it } from 'vitest'
import { routeForPath } from './landing'
import {
  ANNOUNCEMENT_BAR,
  ANNOUNCEMENT_STORAGE_KEY,
  createPublicHeader,
  dismissAnnouncement,
  isAnnouncementDismissed,
  isPublicNavActive,
  PUBLIC_FOOTER_COLUMNS,
  PUBLIC_NAV_ITEMS,
} from './public-chrome'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL, NPM_PACKAGE_URLS, SIERA_LABS_URL } from './site-config'

type ListenerEntry = {
  type: string
  handler: (event: Record<string, unknown>) => void
}

class StubNode {
  parentNode: StubElement | null = null
  textValue = ''

  constructor(text = '') {
    this.textValue = text
  }

  get textContent(): string {
    return this.textValue
  }

  set textContent(v: string) {
    this.textValue = v
  }
}

class StubElement extends StubNode {
  tagName: string
  className = ''
  id = ''
  href = ''
  target = ''
  rel = ''
  type = ''
  tabIndex = 0
  children: StubNode[] = []
  attrs = new Map<string, string>()
  listeners: ListenerEntry[] = []
  classListSet = new Set<string>()
  focused = false

  constructor(tag: string) {
    super('')
    this.tagName = tag.toUpperCase()
  }

  get classList() {
    return {
      add: (...names: string[]) => {
        for (const n of names) this.classListSet.add(n)
        this.syncClassName()
      },
      remove: (...names: string[]) => {
        for (const n of names) this.classListSet.delete(n)
        this.syncClassName()
      },
      toggle: (name: string, force?: boolean) => {
        const next = force ?? !this.classListSet.has(name)
        if (next) this.classListSet.add(name)
        else this.classListSet.delete(name)
        this.syncClassName()
        return next
      },
      contains: (name: string) => this.classListSet.has(name) || this.className.split(/\s+/).includes(name),
    }
  }

  private syncClassName(): void {
    const merged = new Set([...this.className.split(/\s+/).filter(Boolean), ...this.classListSet])
    this.className = Array.from(merged).join(' ')
  }

  override get textContent(): string {
    if (!this.children.length) return this.textValue
    return this.textValue + this.children.map((c) => c.textContent).join('')
  }

  override set textContent(v: string) {
    this.textValue = v
    this.children = []
  }

  setAttribute(name: string, value: string): void {
    this.attrs.set(name, value)
    if (name === 'id') this.id = value
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null
  }

  append(...nodes: (StubNode | string)[]): void {
    for (const node of nodes) {
      const child = typeof node === 'string' ? new StubNode(node) : node
      child.parentNode = this
      this.children.push(child)
    }
  }

  replaceChildren(...nodes: (StubNode | string)[]): void {
    for (const child of this.children) child.parentNode = null
    this.children = []
    this.textValue = ''
    this.append(...nodes)
  }

  remove(): void {
    if (!this.parentNode) return
    const idx = this.parentNode.children.indexOf(this)
    if (idx >= 0) this.parentNode.children.splice(idx, 1)
    this.parentNode = null
  }

  addEventListener(
    type: string,
    handler: (event: Record<string, unknown>) => void,
    options?: { signal?: AbortSignal },
  ): void {
    if (options?.signal?.aborted) return
    const entry: ListenerEntry = { type, handler }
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

  click(): void {
    const event = {
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      button: 0,
      preventDefault: () => {},
    }
    for (const l of [...this.listeners]) {
      if (l.type === 'click') l.handler(event)
    }
  }

  focus(): void {
    this.focused = true
  }
}

function findElements(root: StubElement, predicate: (el: StubElement) => boolean): StubElement[] {
  const out: StubElement[] = []
  const visit = (node: StubNode): void => {
    if (!(node instanceof StubElement)) return
    if (predicate(node)) out.push(node)
    for (const child of node.children) visit(child)
  }
  visit(root)
  return out
}

function withStubDom<T>(fn: (store: Map<string, string>) => T): T {
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const store = new Map<string, string>()

  const stubDocument = {
    createElement: (tag: string) => new StubElement(tag),
    createElementNS: (_ns: string, tag: string) => new StubElement(tag),
    createTextNode: (text: string) => new StubNode(text),
  }
  const stubWindow = {
    sessionStorage: {
      getItem: (key: string) => store.get(key) ?? null,
      setItem: (key: string, value: string) => {
        store.set(key, value)
      },
    },
    addEventListener: () => {},
    removeEventListener: () => {},
  }

  ;(globalThis as unknown as { document: unknown }).document = stubDocument
  ;(globalThis as unknown as { window: unknown }).window = stubWindow
  try {
    return fn(store)
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = origDocument
    ;(globalThis as unknown as { window: unknown }).window = origWindow
  }
}

describe('public-chrome navigation and SaaS footer data', () => {
  it('resolves active nav paths including trailing slashes and /docs subpaths', () => {
    expect(isPublicNavActive('/pricing', '/pricing')).toBe(true)
    expect(isPublicNavActive('/pricing/', '/pricing')).toBe(true)
    expect(isPublicNavActive('/docs', '/docs')).toBe(true)
    expect(isPublicNavActive('/docs/api', '/docs')).toBe(true)
    expect(isPublicNavActive('/review', '/pricing')).toBe(false)
    expect(isPublicNavActive(undefined, '/pricing')).toBe(false)
  })

  it('ensures every public nav item points to a valid route or external URL', () => {
    const labels = PUBLIC_NAV_ITEMS.map((item) => item.label)
    expect(labels).toContain('Reviews')
    expect(labels).toContain('Docs')
    expect(labels).toContain('Pricing')
    expect(labels).toContain('GitHub')

    for (const item of PUBLIC_NAV_ITEMS) {
      if (item.external) {
        expect(item.href).toMatch(/^https:\/\//)
        continue
      }
      const route = routeForPath(item.href)
      expect(route.page === 'landing' && route.notFound).toBe(false)
    }
  })

  it('defines a complete 3-column SaaS footer with zero dead links', () => {
    expect(PUBLIC_FOOTER_COLUMNS.map((col) => col.heading)).toEqual([
      'Product',
      'Resources',
      'Company & Status',
    ])

    const allLinks = PUBLIC_FOOTER_COLUMNS.flatMap((col) => col.links)
    const hrefs = allLinks.map((link) => link.href)

    expect(hrefs).toContain('/review')
    expect(hrefs).toContain('/verify')
    expect(hrefs).toContain('/secure')
    expect(hrefs).toContain('/workspace')
    expect(hrefs).toContain('/missed-findings')
    expect(hrefs).toContain('/docs')
    expect(hrefs).toContain('/docs#limitations')
    expect(hrefs).toContain('/pricing')
    expect(hrefs).toContain('/settings')
    expect(hrefs).toContain('/healthz')
    expect(hrefs).toContain(GITHUB_REPO_URL)
    expect(hrefs).toContain(GITHUB_APP_INSTALL_URL)
    expect(hrefs).toContain(SIERA_LABS_URL)
    expect(hrefs).toContain(NPM_PACKAGE_URLS.cli)
    expect(hrefs).toContain(NPM_PACKAGE_URLS.sdk)
    expect(hrefs).toContain(NPM_PACKAGE_URLS.mcp)

    for (const link of allLinks) {
      if (link.external) {
        expect(link.href).toMatch(/^https:\/\//)
        continue
      }
      if (link.direct) {
        expect(link.href).toBe('/healthz')
        continue
      }
      const pathOnly = link.href.split('#', 1)[0] ?? '/'
      const route = routeForPath(pathOnly)
      expect(route.page === 'landing' && route.notFound).toBe(false)
    }
  })
})

describe('public-chrome announcement bar and polished sticky navbar', () => {
  it('safely handles unavailable or throwing sessionStorage', () => {
    expect(isAnnouncementDismissed(null)).toBe(false)
    expect(dismissAnnouncement(null)).toBe(false)

    const throwingStorage = {
      getItem: () => {
        throw new Error('SecurityError')
      },
      setItem: () => {
        throw new Error('QuotaExceededError')
      },
    }
    expect(isAnnouncementDismissed(throwingStorage)).toBe(false)
    expect(dismissAnnouncement(throwingStorage)).toBe(false)
  })

  it('renders a dismissible top announcement bar linking to /review and remembers dismissal in sessionStorage', () => {
    withStubDom((store) => {
      const controller = new AbortController()
      const navigated: string[] = []
      const header = createPublicHeader({
        activePath: '/',
        signal: controller.signal,
        onNavigate: (path) => navigated.push(path),
      }) as unknown as StubElement

      const bars = findElements(header, (node) => node.className.includes('vf-announcement-bar'))
      expect(bars).toHaveLength(1)

      const barLink = findElements(bars[0]!, (node) => node.tagName === 'A')[0]
      expect(barLink).toBeDefined()
      expect(barLink!.href).toBe('/review')
      expect(barLink!.textContent).toBe(ANNOUNCEMENT_BAR.fullText)
      barLink!.click()
      expect(navigated).toEqual(['/review'])

      const dismissBtn = findElements(bars[0]!, (node) => node.className.includes('vf-announcement-dismiss'))[0]
      expect(dismissBtn).toBeDefined()
      dismissBtn!.click()

      expect(store.get(ANNOUNCEMENT_STORAGE_KEY)).toBe('1')
      expect(findElements(header, (node) => node.className.includes('vf-announcement-bar'))).toHaveLength(0)

      // Subsequent header mounts respect the dismissed state in sessionStorage
      const secondHeader = createPublicHeader({
        activePath: '/docs',
        signal: controller.signal,
      }) as unknown as StubElement
      expect(findElements(secondHeader, (node) => node.className.includes('vf-announcement-bar'))).toHaveLength(0)

      controller.abort()
    })
  })

  it('renders right-aligned GitHub link and Try Free Review pill CTA in sticky navbar', () => {
    withStubDom(() => {
      const controller = new AbortController()
      const navigated: string[] = []
      const header = createPublicHeader({
        activePath: '/',
        signal: controller.signal,
        onNavigate: (path) => navigated.push(path),
      }) as unknown as StubElement

      const actions = findElements(header, (node) => node.className.includes('vf-landing-nav-actions'))[0]
      expect(actions).toBeDefined()

      const ghLink = findElements(actions!, (node) => node.className.includes('vf-landing-nav-github'))[0]
      expect(ghLink).toBeDefined()
      expect(ghLink!.href).toBe(GITHUB_REPO_URL)
      expect(ghLink!.target).toBe('_blank')
      expect(ghLink!.textContent).toContain('GitHub')

      const primaryCta = findElements(actions!, (node) => node.className.includes('vf-landing-nav-cta'))[0]
      expect(primaryCta).toBeDefined()
      expect(primaryCta!.href).toBe('/review')
      expect(primaryCta!.textContent).toBe('Try Free Review →')
      primaryCta!.click()
      expect(navigated).toEqual(['/review'])

      controller.abort()
    })
  })
})
