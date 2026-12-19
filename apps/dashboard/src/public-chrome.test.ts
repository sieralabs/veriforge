/// <reference types="node" />
import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
const publicChromeCss = readFileSync(new URL('./styles/public-chrome.css', import.meta.url), 'utf-8')
const publicChromeSource = readFileSync(new URL('./public-chrome.ts', import.meta.url), 'utf-8')
import { resetAuthClientState, setCachedAuthUser } from './auth-client'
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
  hidden = false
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

  contains(target: unknown): boolean {
    if (target === this) return true
    for (const child of this.children) {
      if (child === target) return true
      if (child instanceof StubElement && child.contains(target)) return true
    }
    return false
  }

  focus(): void {
    this.focused = true
    if (typeof document !== 'undefined') {
      ;(document as unknown as { activeElement: unknown }).activeElement = this
    }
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

type StubDomContext = {
  store: Map<string, string>
  doc: { activeElement: unknown }
  dispatchWindowKeydown: (key: string) => void
  triggerMediaChange: (matches: boolean) => void
}

function withStubDom<T>(fn: (store: Map<string, string>, ctx: StubDomContext) => T): T {
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const store = new Map<string, string>()
  const windowListeners: Array<{ type: string; handler: (e: Record<string, unknown>) => void }> = []
  const mediaListeners: Array<(e: { matches: boolean }) => void> = []

  const stubDocument = {
    activeElement: null as unknown,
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
    matchMedia: () => ({
      matches: true,
      addEventListener: (_type: string, handler: (e: { matches: boolean }) => void, opts?: { signal?: AbortSignal }) => {
        if (opts?.signal?.aborted) return
        mediaListeners.push(handler)
        opts?.signal?.addEventListener('abort', () => {
          const i = mediaListeners.indexOf(handler)
          if (i >= 0) mediaListeners.splice(i, 1)
        }, { once: true })
      },
    }),
    addEventListener: (type: string, handler: (e: Record<string, unknown>) => void, opts?: { signal?: AbortSignal }) => {
      if (opts?.signal?.aborted) return
      const entry = { type, handler }
      windowListeners.push(entry)
      opts?.signal?.addEventListener('abort', () => {
        const i = windowListeners.indexOf(entry)
        if (i >= 0) windowListeners.splice(i, 1)
      }, { once: true })
    },
    removeEventListener: () => {},
  }

  ;(globalThis as unknown as { document: unknown }).document = stubDocument
  ;(globalThis as unknown as { window: unknown }).window = stubWindow
  try {
    return fn(store, {
      store,
      doc: stubDocument,
      dispatchWindowKeydown: (key: string) => {
        for (const l of [...windowListeners]) {
          if (l.type === 'keydown') l.handler({ key })
        }
      },
      triggerMediaChange: (matches: boolean) => {
        for (const h of [...mediaListeners]) h({ matches })
      },
    })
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

  it('does not render the stale open-access facts line in the footer', () => {
    expect(publicChromeSource).not.toContain('req/hr/IP')
    expect(publicChromeSource).not.toContain('vf-site-footer-meta')
    expect(publicChromeCss).not.toContain('.vf-site-footer-meta')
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
    expect(hrefs).toContain('/privacy')
    expect(hrefs).toContain('/support')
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

  it('renders a dismissible top announcement bar linking to /signup?next=/review and remembers dismissal in sessionStorage', () => {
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
      expect(barLink!.href).toBe('/signup?next=/review')
      expect(barLink!.textContent).toBe(ANNOUNCEMENT_BAR.fullText)
      barLink!.click()
      expect(navigated).toEqual(['/signup?next=/review'])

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

  it('renders right-aligned GitHub link and auth-aware Start Free / Open Review pill CTA in sticky navbar', () => {
    withStubDom(() => {
      resetAuthClientState()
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
      expect(primaryCta!.href).toBe('/signup')
      expect(primaryCta!.textContent).toBe('Start Free →')
      primaryCta!.click()
      expect(navigated).toEqual(['/signup'])

      // Reactively switches to Open Review -> /review once auth state hydrates
      setCachedAuthUser(
        {
          id: 'usr_cta_1',
          email: 'ada@veriforge.dev',
          display_name: 'Ada Lovelace',
          workspace_slug: 'ada',
          plan: 'free',
          created_at: '2026-12-17T10:00:00Z',
        },
        true,
      )
      expect(primaryCta!.href).toBe('/review')
      expect(primaryCta!.textContent).toBe('Open Review →')
      primaryCta!.click()
      expect(navigated).toEqual(['/signup', '/review'])

      controller.abort()
      resetAuthClientState()
    })
  })

  it('moves focus to brand link when dismissing the announcement bar', () => {
    withStubDom((_store, ctx) => {
      const controller = new AbortController()
      const header = createPublicHeader({
        activePath: '/',
        signal: controller.signal,
      }) as unknown as StubElement

      const brand = findElements(header, (node) => node.className.includes('vf-landing-brand'))[0]!
      const dismissBtn = findElements(header, (node) => node.className.includes('vf-announcement-dismiss'))[0]!
      dismissBtn.focus()
      expect(ctx.doc.activeElement).toBe(dismissBtn)

      dismissBtn.click()
      expect(brand.focused).toBe(true)
      expect(ctx.doc.activeElement).toBe(brand)
      controller.abort()
    })
  })

  it('restores keyboard focus when closing mobile menu via Escape, menu link click, or desktop resize', () => {
    withStubDom((_store, ctx) => {
      const controller = new AbortController()
      const navigated: string[] = []
      const header = createPublicHeader({
        activePath: '/',
        signal: controller.signal,
        onNavigate: (path) => navigated.push(path),
      }) as unknown as StubElement

      const brand = findElements(header, (node) => node.className.includes('vf-landing-brand'))[0]!
      const menuBtn = findElements(header, (node) => node.className.includes('vf-landing-menu-btn'))[0]!
      const mobileMenu = findElements(header, (node) => node.id === 'vf-public-mobile-nav')[0]!
      const mobileLinks = findElements(mobileMenu, (node) => node.tagName === 'A')
      expect(mobileMenu.hidden).toBe(true)

      // Open menu, focus a link inside it, press Escape -> focus restores to menuBtn
      menuBtn.click()
      expect(mobileMenu.hidden).toBe(false)
      mobileLinks[0]!.focus()
      ctx.dispatchWindowKeydown('Escape')
      expect(mobileMenu.hidden).toBe(true)
      expect(ctx.doc.activeElement).toBe(menuBtn)

      // Open menu, focus a link inside it, click the link -> closes menu and restores focus to menuBtn
      menuBtn.click()
      mobileLinks[0]!.focus()
      mobileLinks[0]!.click()
      expect(navigated).toEqual(['/review'])
      expect(mobileMenu.hidden).toBe(true)
      expect(ctx.doc.activeElement).toBe(menuBtn)

      // Open menu, focus a link inside it, resize to desktop (!matches) -> moves focus to brand
      menuBtn.click()
      mobileLinks[1]!.focus()
      ctx.triggerMediaChange(false)
      expect(mobileMenu.hidden).toBe(true)
      expect(ctx.doc.activeElement).toBe(brand)

      controller.abort()
    })
  })

  it('enforces real focus-visible outlines and [hidden] display:none overrides in public-chrome.css', () => {
    expect(publicChromeCss).not.toContain('outline: none')
    expect(publicChromeCss).toContain(':focus-visible')
    expect(publicChromeCss).toContain('outline: 2px solid')
    expect(publicChromeCss).toContain('.vf-announcement-bar[hidden]')
    expect(publicChromeCss).toContain('.vf-landing-mobile-menu[hidden]')
    expect(publicChromeCss).toContain('rgba(5, 6, 8, 0.94)')
    expect(publicChromeCss).toContain('backdrop-filter: blur(18px)')
  })

  it('shows Sign In when unauthenticated and My Dashboard when authenticated in the public header', () => {
    withStubDom(() => {
      const controller = new AbortController()
      const navigated: string[] = []

      const anonHeader = createPublicHeader({
        activePath: '/',
        signal: controller.signal,
        authUser: null,
        onNavigate: (path) => navigated.push(path),
      }) as unknown as StubElement
      const anonAuth = findElements(anonHeader, (node) => node.className.includes('vf-landing-nav-auth'))[0]!
      const anonCta = findElements(anonHeader, (node) => node.className.includes('vf-landing-nav-cta'))[0]!
      const anonMobileCta = findElements(anonHeader, (node) => node.className.includes('is-primary'))[0]!
      expect(anonAuth.textContent).toBe('Sign In')
      expect(anonAuth.href).toBe('/login')
      expect(anonCta.textContent).toBe('Start Free →')
      expect(anonCta.href).toBe('/signup')
      expect(anonMobileCta.textContent).toBe('Start Free →')
      expect(anonMobileCta.href).toBe('/signup')
      anonAuth.click()
      anonCta.click()

      const authedHeader = createPublicHeader({
        activePath: '/',
        signal: controller.signal,
        authUser: {
          id: 'usr_1',
          email: 'ada@veriforge.dev',
          display_name: 'Ada Lovelace',
          workspace_slug: 'ada',
          plan: 'free',
          created_at: '2026-12-17T10:00:00Z',
        },
        onNavigate: (path) => navigated.push(path),
      }) as unknown as StubElement
      const authedLink = findElements(authedHeader, (node) => node.className.includes('vf-landing-nav-auth'))[0]!
      const authedCta = findElements(authedHeader, (node) => node.className.includes('vf-landing-nav-cta'))[0]!
      const authedMobileCta = findElements(authedHeader, (node) => node.className.includes('is-primary'))[0]!
      expect(authedLink.textContent).toBe('My Dashboard')
      expect(authedLink.href).toBe('/dashboard')
      expect(authedCta.textContent).toBe('Open Review →')
      expect(authedCta.href).toBe('/review')
      expect(authedMobileCta.textContent).toBe('Open Review →')
      expect(authedMobileCta.href).toBe('/review')
      authedLink.click()
      authedCta.click()

      expect(navigated).toEqual(['/login', '/signup', '/dashboard', '/review'])
      controller.abort()
    })
  })

  it('keeps visible navigation and footer labels free of raw route suffixes', () => {
    const allLabels = [
      ...PUBLIC_NAV_ITEMS.map((item) => item.label),
      ...PUBLIC_FOOTER_COLUMNS.flatMap((col) => col.links.map((link) => link.label)),
    ]
    for (const label of allLabels) {
      expect(label).not.toMatch(/\(\/[a-z]/i)
    }
  })

  it('keeps announcement fallback count-free; banner numbers come only from bank-stats API totals', () => {
    expect(ANNOUNCEMENT_BAR.body).toContain('Curated Bug Patterns Bank + Security Patterns Bank')
    expect(ANNOUNCEMENT_BAR.fullText).toContain('Curated Bug Patterns Bank + Security Patterns Bank')
    expect(ANNOUNCEMENT_BAR.body).not.toMatch(/\d/)
    expect(ANNOUNCEMENT_BAR.fullText).not.toMatch(/\d/)
    expect(ANNOUNCEMENT_BAR.fullText).not.toContain('4,730')
    expect(ANNOUNCEMENT_BAR.fullText.toLowerCase()).not.toContain('zero signup')
    expect(ANNOUNCEMENT_BAR.fullText.toLowerCase()).not.toContain('no account')
  })

  it('switches to hamburger menu by 1080px, wraps announcement bar cleanly at 640px, and keeps unified emerald accents', () => {
    expect(publicChromeCss).toMatch(/@media \(max-width: 1080px\)[\s\S]*?\.vf-landing-menu-btn\s*\{[^}]*display:\s*inline-flex !important;/s)
    expect(publicChromeCss).toMatch(/@media \(max-width: 1080px\)[\s\S]*?\.vf-landing-menu-btn\s*\{[^}]*width:\s*40px;[^}]*height:\s*40px;[^}]*flex-shrink:\s*0;/s)
    expect(publicChromeCss).toMatch(/@media \(max-width: 640px\)[\s\S]*?\.vf-announcement-bar \.vf-announcement-inner\s*\{[^}]*padding:\s*8px 36px 8px 14px;/s)
    expect(publicChromeCss).toMatch(/@media \(max-width: 640px\)[\s\S]*?\.vf-announcement-link\s*\{[^}]*white-space:\s*normal;[^}]*line-height:\s*1\.4;/s)
    expect(publicChromeCss).toMatch(/\.vf-landing-menu-btn\[hidden\][\s\S]*?display:\s*none !important;/)
    expect(publicChromeCss).not.toContain('232, 139, 72')
    expect(publicChromeCss).not.toContain('#e88b48')
  })
})
