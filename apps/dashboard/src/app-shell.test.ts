/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  buildCommandPaletteItems,
  createAsyncRouteLoader,
  DASHBOARD_THEME_STORAGE_KEY,
  filterCommandPaletteItems,
  GITHUB_APP_INSTALL_URL,
  mountAppShell,
  pageMetaForRoute,
  readDashboardTheme,
  readSidebarCollapsed,
  resolveActiveNavId,
  resolveAppRoute,
  resolveSubTabs,
  ROUTE_LOADER_DELAY_MS,
  SHELL_NAV_GROUPS,
  SHELL_RESOURCE_LINKS,
  SIDEBAR_COLLAPSE_STORAGE_KEY,
  writeDashboardTheme,
  writeSidebarCollapsed,
} from './app-shell'
import { resetAuthClientState, setCachedAuthUser } from './auth-client'
import { routeForPath } from './landing'

type Listener = (event: FakeEvent) => void

type FakeEvent = {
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
  stopPropagation: () => void
}

function makeEvent(type: string, init: Partial<FakeEvent> = {}): FakeEvent {
  const evt: FakeEvent = {
    type,
    button: 0,
    defaultPrevented: false,
    preventDefault() {
      evt.defaultPrevented = true
    },
    stopPropagation() {},
    ...init,
  }
  return evt
}

class FakeElement {
  readonly tagName: string
  className = ''
  id = ''
  href = ''
  src = ''
  alt = ''
  width = 0
  height = 0
  referrerPolicy = ''
  loading = ''
  decoding = ''
  type = ''
  title = ''
  placeholder = ''
  autocomplete = ''
  value = ''
  target = ''
  rel = ''
  tabIndex = 0
  hidden = false
  disabled = false
  inert = false
  style: Record<string, string> = {}
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: FakeElement[] = []
  scrollIntoViewCalls: unknown[] = []
  private _text = ''
  private listeners = new Map<string, Set<Listener>>()
  private readonly onFocus: (el: FakeElement) => void
  private readonly onBlur?: (el: FakeElement) => void

  constructor(tag: string, onFocus: (el: FakeElement) => void, onBlur?: (el: FakeElement) => void) {
    this.tagName = tag.toUpperCase()
    this.onFocus = onFocus
    this.onBlur = onBlur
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
      const has = set.has(name)
      const next = force !== undefined ? force : !has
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

  append(...nodes: (FakeElement | string)[]): void {
    for (const node of nodes) {
      if (typeof node === 'string') {
        this._text += node
      } else {
        this.children.push(node)
      }
    }
  }

  replaceChildren(...nodes: (FakeElement | string)[]): void {
    this.children = []
    this._text = ''
    this.append(...nodes)
  }

  contains(other: unknown): boolean {
    if (other === this) return true
    return this.children.some((child) => child.contains(other))
  }

  focus(): void {
    this.onFocus(this)
  }

  blur(): void {
    this.onBlur?.(this)
  }

  scrollIntoView(opts?: unknown): void {
    this.scrollIntoViewCalls.push(opts)
  }

  addEventListener(type: string, listener: Listener, options?: { signal?: AbortSignal }): void {
    if (options?.signal?.aborted) return
    let bucket = this.listeners.get(type)
    if (!bucket) {
      bucket = new Set()
      this.listeners.set(type, bucket)
    }
    bucket.add(listener)
    options?.signal?.addEventListener('abort', () => {
      bucket?.delete(listener)
    })
  }

  dispatchEvent(event: FakeEvent): void {
    const evt = { ...event, target: event.target ?? this }
    for (const listener of this.listeners.get(event.type) ?? []) {
      listener(evt)
    }
  }

  findAll(predicate: (el: FakeElement) => boolean): FakeElement[] {
    const out: FakeElement[] = []
    const walk = (node: FakeElement): void => {
      if (predicate(node)) out.push(node)
      for (const child of node.children) walk(child)
    }
    walk(this)
    return out
  }
}

function withInteractiveFakeDom<T>(
  fn: (env: {
    root: FakeElement
    getActiveElement: () => FakeElement | null
    dispatchWindowKey: (init: Partial<FakeEvent>) => FakeEvent
    setMobileViewport: (matches: boolean) => void
  }) => T,
  options: { initialMobileViewport?: boolean } = {},
): T {
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const origHTMLElement = globalThis.HTMLElement

  const docListeners = new Map<string, Set<Listener>>()
  const winListeners = new Map<string, Set<Listener>>()
  const mediaListeners = new Set<Listener>()
  const mobileMedia = {
    matches: options.initialMobileViewport ?? false,
    addEventListener: (type: string, listener: Listener, opts?: { signal?: AbortSignal }) => {
      if (type !== 'change' || opts?.signal?.aborted) return
      mediaListeners.add(listener)
      opts?.signal?.addEventListener('abort', () => mediaListeners.delete(listener))
    },
  }

  const fakeDoc = {
    title: '',
    activeElement: null as FakeElement | null,
    createElement: (tag: string) =>
      new FakeElement(
        tag,
        (focused) => {
          fakeDoc.activeElement = focused
        },
        (blurred) => {
          if (fakeDoc.activeElement === blurred) {
            fakeDoc.activeElement = null
          }
        },
      ),
    createElementNS: (_ns: string, tag: string) =>
      new FakeElement(
        tag,
        (focused) => {
          fakeDoc.activeElement = focused
        },
        (blurred) => {
          if (fakeDoc.activeElement === blurred) {
            fakeDoc.activeElement = null
          }
        },
      ),
    addEventListener: (type: string, listener: Listener, opts?: { signal?: AbortSignal }) => {
      if (opts?.signal?.aborted) return
      let bucket = docListeners.get(type)
      if (!bucket) {
        bucket = new Set()
        docListeners.set(type, bucket)
      }
      bucket.add(listener)
      opts?.signal?.addEventListener('abort', () => bucket?.delete(listener))
    },
  }

  const fakeWin = {
    matchMedia: () => mobileMedia,
    addEventListener: (type: string, listener: Listener, opts?: { signal?: AbortSignal }) => {
      if (opts?.signal?.aborted) return
      let bucket = winListeners.get(type)
      if (!bucket) {
        bucket = new Set()
        winListeners.set(type, bucket)
      }
      bucket.add(listener)
      opts?.signal?.addEventListener('abort', () => bucket?.delete(listener))
    },
  }

  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  ;(globalThis as unknown as { window: unknown }).window = fakeWin
  ;(globalThis as unknown as { HTMLElement: unknown }).HTMLElement = FakeElement

  const root = fakeDoc.createElement('div')
  const dispatchWindowKey = (init: Partial<FakeEvent>): FakeEvent => {
    const evt = makeEvent('keydown', init)
    for (const listener of winListeners.get('keydown') ?? []) {
      listener(evt)
    }
    return evt
  }
  const setMobileViewport = (matches: boolean): void => {
    mobileMedia.matches = matches
    const evt = makeEvent('change')
    for (const listener of mediaListeners) {
      listener(evt)
    }
  }

  const restore = (): void => {
    ;(globalThis as unknown as { document: unknown }).document = origDocument
    ;(globalThis as unknown as { window: unknown }).window = origWindow
    ;(globalThis as unknown as { HTMLElement: unknown }).HTMLElement = origHTMLElement
  }

  try {
    const result = fn({
      root,
      getActiveElement: () => fakeDoc.activeElement,
      dispatchWindowKey,
      setMobileViewport,
    })
    if (result && typeof (result as unknown as PromiseLike<unknown>).then === 'function') {
      return Promise.resolve(result).finally(restore) as unknown as T
    }
    restore()
    return result
  } catch (error) {
    restore()
    throw error
  }
}

describe('app-shell navigation model', () => {
  it('exposes the live veriforge-code-review GitHub App install URL', () => {
    expect(GITHUB_APP_INSTALL_URL).toBe('https://github.com/apps/veriforge-code-review')
  })

  it('exposes the 8-item primary sidebar + Scopes & Organization settings bottom group with 100% live routes', () => {
    const primaryGroup = SHELL_NAV_GROUPS.find((group) => group.section === 'primary')
    const secondaryGroup = SHELL_NAV_GROUPS.find((group) => group.section === 'secondary')

    expect(primaryGroup?.items.map((item) => ({ id: item.id, label: item.label, href: item.href }))).toEqual([
      { id: 'triage', label: 'Triage', href: '/triage' },
      { id: 'review', label: 'Review', href: '/review' },
      { id: 'verify', label: 'Verify', href: '/verify' },
      { id: 'secure', label: 'Secure', href: '/secure' },
      { id: 'workspace', label: 'Coding Agent', href: '/workspace' },
      { id: 'automations', label: 'Automations', href: '/automations' },
      { id: 'slack', label: 'Slack Bot', href: '/slack' },
      { id: 'analytics', label: 'Analytics', href: '/analytics' },
    ])

    expect(secondaryGroup?.items.map((item) => ({ id: item.id, label: item.label, href: item.href }))).toEqual([
      { id: 'scopes', label: 'Scopes', href: '/scopes' },
      { id: 'settings', label: 'Organization settings', href: '/settings' },
    ])
  })

  it('every sidebar item points to a valid live route with unique ids and hrefs', () => {
    const items = SHELL_NAV_GROUPS.flatMap((group) => group.items)
    const seenIds = new Set<string>()
    const seenHrefs = new Set<string>()

    for (const item of items) {
      expect(seenIds.has(item.id)).toBe(false)
      expect(seenHrefs.has(item.href)).toBe(false)
      seenIds.add(item.id)
      seenHrefs.add(item.href)

      const route = routeForPath(item.href)
      expect(route.page).not.toBe('landing')
      expect(resolveActiveNavId(route)).toBe(item.id)
    }
  })

  it('maps all live routes, sub-routes, and landing routes to expected parent active nav ids', () => {
    expect(resolveActiveNavId({ page: 'triage' })).toBe('triage')
    expect(resolveActiveNavId({ page: 'review' })).toBe('review')
    expect(resolveActiveNavId({ page: 'missed-findings' })).toBe('review')
    expect(resolveActiveNavId({ page: 'verify' })).toBe('verify')
    expect(resolveActiveNavId({ page: 'dashboard' })).toBe('secure')
    expect(resolveActiveNavId({ page: 'secure' })).toBe('secure')
    expect(resolveActiveNavId({ page: 'secure-attack-surface' })).toBe('secure')
    expect(resolveActiveNavId({ page: 'secure-supply-chain' })).toBe('secure')
    expect(resolveActiveNavId({ page: 'workspace' })).toBe('workspace')
    expect(resolveActiveNavId({ page: 'automations' })).toBe('automations')
    expect(resolveActiveNavId({ page: 'slack' })).toBe('slack')
    expect(resolveActiveNavId({ page: 'analytics' })).toBe('analytics')
    expect(resolveActiveNavId({ page: 'scopes' })).toBe('scopes')
    expect(resolveActiveNavId({ page: 'settings' })).toBe('settings')
    expect(resolveActiveNavId({ page: 'settings-billing' })).toBe('settings')
    expect(resolveActiveNavId({ page: 'login' })).toBeUndefined()
    expect(resolveActiveNavId({ page: 'signup' })).toBeUndefined()
    expect(resolveActiveNavId({ page: 'landing', notFound: false, pathname: '/' })).toBeUndefined()
  })

  it('provides unified 5-tab Secure subbar and 2-tab Organization settings subbar across hub routes', () => {
    const expectedSecureTabs = [
      { label: 'Repositories', href: '/dashboard' },
      { label: 'Attack surface', href: '/secure/attack-surface' },
      { label: 'Deep Scan Findings', href: '/secure' },
      { label: 'Supply Chain Protection', href: '/secure/supply-chain' },
      { label: 'PR security reviews', href: '/review' },
    ]
    const secureRoutes = [
      { page: 'dashboard' as const, activeHref: '/dashboard' },
      { page: 'secure-attack-surface' as const, activeHref: '/secure/attack-surface' },
      { page: 'secure' as const, activeHref: '/secure' },
      { page: 'secure-supply-chain' as const, activeHref: '/secure/supply-chain' },
    ]
    for (const { page, activeHref } of secureRoutes) {
      const tabs = resolveSubTabs({ page })
      expect(tabs.map((t) => ({ label: t.label, href: t.href }))).toEqual(expectedSecureTabs)
      expect(tabs.filter((t) => t.isActive).map((t) => t.href)).toEqual([activeHref])
    }

    const expectedSettingsTabs = [
      { label: 'General', href: '/settings' },
      { label: 'Billing & API Keys', href: '/settings/billing' },
    ]
    const settingsRoutes = [
      { page: 'settings' as const, activeHref: '/settings' },
      { page: 'settings-billing' as const, activeHref: '/settings/billing' },
    ]
    for (const { page, activeHref } of settingsRoutes) {
      const tabs = resolveSubTabs({ page })
      expect(tabs.map((t) => ({ label: t.label, href: t.href }))).toEqual(expectedSettingsTabs)
      expect(tabs.filter((t) => t.isActive).map((t) => t.href)).toEqual([activeHref])
    }

    expect(resolveSubTabs({ page: 'triage' })).toEqual([])
    expect(resolveSubTabs({ page: 'review' })).toEqual([])
    expect(resolveSubTabs({ page: 'missed-findings' })).toEqual([])
    expect(resolveSubTabs({ page: 'verify' })).toEqual([])
    expect(resolveSubTabs({ page: 'workspace' })).toEqual([])
    expect(resolveSubTabs({ page: 'automations' })).toEqual([])
    expect(resolveSubTabs({ page: 'slack' })).toEqual([])
    expect(resolveSubTabs({ page: 'analytics' })).toEqual([])
    expect(resolveSubTabs({ page: 'scopes' })).toEqual([])
  })

  it('mounts 8 primary sidebar items + 3 bottom items with active parent highlighting and hub sub-tabs', () => {
    withInteractiveFakeDom(({ root }) => {
      const navigated: string[] = []

      // 1. Secure route (/secure) highlights Secure parent & renders 5 Secure sub-tabs
      const disposeSecure = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'secure' },
        onNavigate: (path) => navigated.push(path),
        mountContent: () => {},
      })

      const groups = root.findAll((el) => el.classList.contains('vf-nav-group'))
      expect(groups).toHaveLength(2)
      const primaryItems = groups[0]!.findAll((el) => el.classList.contains('vf-nav-item'))
      const utilityItems = groups[1]!.findAll((el) => el.classList.contains('vf-nav-item'))
      expect(primaryItems.map((el) => el.textContent)).toEqual([
        'Triage',
        'Review',
        'Verify',
        'Secure',
        'Coding Agent',
        'Automations',
        'Slack Bot',
        'Analytics',
      ])
      expect(groups[1]!.classList.contains('is-secondary')).toBe(true)
      expect(utilityItems.map((el) => el.textContent)).toEqual(['Scopes', 'Organization settings', 'Quick Docs'])

      const activeNav = root.findAll((el) => el.classList.contains('vf-nav-item') && el.classList.contains('is-active'))
      expect(activeNav).toHaveLength(1)
      expect(activeNav[0]!.dataset.navId).toBe('secure')
      expect(activeNav[0]!.getAttribute('aria-current')).toBe('page')

      const secSubTabs = root.findAll((el) => el.classList.contains('vf-subtab'))
      expect(secSubTabs.map((el) => el.textContent)).toEqual([
        'Repositories',
        'Attack surface',
        'Deep Scan Findings',
        'Supply Chain Protection',
        'PR security reviews',
      ])
      expect(secSubTabs.filter((el) => el.classList.contains('is-active')).map((el) => el.textContent)).toEqual([
        'Deep Scan Findings',
      ])
      secSubTabs[1]!.dispatchEvent(makeEvent('click'))
      expect(navigated).toEqual(['/secure/attack-surface'])
      disposeSecure()

      // 2. Organization settings billing route (/settings/billing) highlights Organization settings & renders 2 sub-tabs
      const disposeBilling = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'settings-billing' },
        onNavigate: (path) => navigated.push(path),
        mountContent: () => {},
      })

      const settingsActiveNav = root.findAll(
        (el) => el.classList.contains('vf-nav-item') && el.classList.contains('is-active'),
      )
      expect(settingsActiveNav).toHaveLength(1)
      expect(settingsActiveNav[0]!.dataset.navId).toBe('settings')

      const settingsSubTabs = root.findAll((el) => el.classList.contains('vf-subtab'))
      expect(settingsSubTabs.map((el) => el.textContent)).toEqual(['General', 'Billing & API Keys'])
      expect(settingsSubTabs.filter((el) => el.classList.contains('is-active')).map((el) => el.textContent)).toEqual([
        'Billing & API Keys',
      ])
      settingsSubTabs[0]!.dispatchEvent(makeEvent('click'))
      expect(navigated).toEqual(['/secure/attack-surface', '/settings'])
      disposeBilling()

      // 3. Missed Findings highlights Review parent cleanly without sub-tabs
      const disposeMissed = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'missed-findings' },
        onNavigate: (path) => navigated.push(path),
        mountContent: () => {},
      })
      const reviewActiveNav = root.findAll(
        (el) => el.classList.contains('vf-nav-item') && el.classList.contains('is-active'),
      )
      expect(reviewActiveNav).toHaveLength(1)
      expect(reviewActiveNav[0]!.dataset.navId).toBe('review')
      expect(root.findAll((el) => el.classList.contains('vf-subtab'))).toHaveLength(0)
      disposeMissed()
    })
  })

  it('returns clean hierarchical breadcrumbs and titles for every live app shell route with zero competing topbar CTAs', () => {
    const liveRoutes = [
      routeForPath('/review'),
      routeForPath('/dashboard'),
      routeForPath('/triage'),
      routeForPath('/automations'),
      routeForPath('/slack'),
      routeForPath('/analytics'),
      routeForPath('/verify'),
      routeForPath('/secure'),
      routeForPath('/secure/attack-surface'),
      routeForPath('/secure/supply-chain'),
      routeForPath('/workspace'),
      routeForPath('/missed-findings'),
      routeForPath('/scopes'),
      routeForPath('/settings'),
      routeForPath('/settings/billing'),
    ]

    for (const route of liveRoutes) {
      const meta = pageMetaForRoute(route)
      expect(meta.title.length).toBeGreaterThan(0)
      expect(meta.documentTitle).toContain('Veriforge')
      expect(meta.documentTitle.toLowerCase()).not.toContain('mockup')
      expect(meta).not.toHaveProperty('ctaLabel')
      expect(meta).not.toHaveProperty('ctaHref')
    }

    expect(pageMetaForRoute({ page: 'dashboard' })).toMatchObject({ eyebrow: 'Secure', title: 'Repositories' })
    expect(pageMetaForRoute({ page: 'secure' })).toMatchObject({ eyebrow: 'Secure', title: 'Deep Scan Findings' })
    expect(pageMetaForRoute({ page: 'verify' })).toMatchObject({ eyebrow: 'Workspace', title: 'Verify' })
    expect(pageMetaForRoute({ page: 'secure-attack-surface' })).toMatchObject({
      eyebrow: 'Secure',
      title: 'Attack surface',
    })
    expect(pageMetaForRoute({ page: 'secure-supply-chain' })).toMatchObject({
      eyebrow: 'Secure',
      title: 'Supply Chain Protection',
    })
    expect(pageMetaForRoute({ page: 'settings' })).toMatchObject({
      eyebrow: 'Organization settings',
      title: 'General',
    })
    expect(pageMetaForRoute({ page: 'scopes' })).toMatchObject({ eyebrow: 'Organization', title: 'Scopes' })
    expect(pageMetaForRoute({ page: 'automations' })).toMatchObject({ eyebrow: 'Workspace', title: 'Automations' })
    expect(pageMetaForRoute({ page: 'slack' })).toMatchObject({ eyebrow: 'Workspace', title: 'Slack Bot' })
    expect(pageMetaForRoute({ page: 'settings-billing' })).toMatchObject({
      eyebrow: 'Organization settings',
      title: 'Billing & API Keys',
    })
  })

  it('exposes real Docs, Pricing, and Eval links in sidebar resources', () => {
    expect(SHELL_RESOURCE_LINKS.map((l) => l.href)).toEqual(['/docs', '/pricing', '/eval'])
    for (const link of SHELL_RESOURCE_LINKS) {
      const route = routeForPath(link.href)
      expect(['docs', 'pricing', 'eval']).toContain(route.page)
    }
  })

  it('builds and filters Ctrl+K command palette items with 100% reachability for every sub-route and action', () => {
    const items = buildCommandPaletteItems(false)
    const requiredRouteTargets: ReadonlyArray<Readonly<{ query: string; href: string }>> = [
      { query: 'overview', href: '/dashboard' },
      { query: 'pr reviews', href: '/review' },
      { query: 'issues', href: '/triage' },
      { query: 'triage', href: '/triage' },
      { query: 'deep scan', href: '/secure' },
      { query: 'deep scan findings', href: '/secure' },
      { query: 'verify code', href: '/verify' },
      { query: 'attack surface', href: '/secure/attack-surface' },
      { query: 'supply chain', href: '/secure/supply-chain' },
      { query: 'coding agent', href: '/workspace' },
      { query: 'analytics', href: '/analytics' },
      { query: 'settings', href: '/settings' },
      { query: 'review rules', href: '/scopes' },
      { query: 'scopes', href: '/scopes' },
      { query: 'automations', href: '/automations' },
      { query: 'slack bot', href: '/slack' },
      { query: 'billing', href: '/settings/billing' },
      { query: 'missed findings', href: '/missed-findings' },
    ]

    for (const { query, href } of requiredRouteTargets) {
      const matches = filterCommandPaletteItems(items, query)
      expect(matches.some((item) => item.href === href)).toBe(true)
    }

    expect(items.some((item) => item.action === 'open-quick-docs' && item.label === 'Quick Docs')).toBe(true)
    expect(filterCommandPaletteItems(items, 'quick docs').map((item) => item.action)).toEqual(['open-quick-docs'])
    expect(items.some((item) => item.href === '/docs')).toBe(true)
    expect(items.some((item) => item.href === '/eval')).toBe(true)
    expect(items.some((item) => item.href === '/pricing')).toBe(true)
    expect(items.some((item) => item.action === 'toggle-sidebar' && item.label === 'Collapse Sidebar')).toBe(true)

    const collapsedItems = buildCommandPaletteItems(true)
    expect(collapsedItems.some((item) => item.action === 'toggle-sidebar' && item.label === 'Expand Sidebar')).toBe(true)
    expect(items.some((item) => item.action === 'toggle-theme' && item.label === 'Switch to Dark Mode')).toBe(true)
    const darkItems = buildCommandPaletteItems(false, 'dark')
    expect(darkItems.some((item) => item.action === 'toggle-theme' && item.label === 'Switch to Light Mode')).toBe(true)

    const mockupMatches = filterCommandPaletteItems(items, 'mockup')
    expect(mockupMatches).toHaveLength(0)

    const scopeMatches = filterCommandPaletteItems(items, 'scopes')
    expect(scopeMatches.map((item) => item.href)).toEqual(['/scopes'])

    const slackMatches = filterCommandPaletteItems(items, 'slack')
    expect(slackMatches.map((item) => item.href)).toEqual(['/slack'])

    const collapseMatches = filterCommandPaletteItems(items, 'collapse sidebar')
    expect(collapseMatches.map((item) => item.action)).toEqual(['toggle-sidebar'])
  })

  it('persists and reads sidebar collapse state safely even when localStorage throws', () => {
    const store = new Map<string, string>()
    const memoryStorage = {
      getItem: (key: string) => store.get(key) ?? null,
      setItem: (key: string, value: string) => {
        store.set(key, value)
      },
    }

    expect(readSidebarCollapsed(memoryStorage)).toBe(false)
    writeSidebarCollapsed(true, memoryStorage)
    expect(store.get(SIDEBAR_COLLAPSE_STORAGE_KEY)).toBe('1')
    expect(readSidebarCollapsed(memoryStorage)).toBe(true)
    writeSidebarCollapsed(false, memoryStorage)
    expect(readSidebarCollapsed(memoryStorage)).toBe(false)

    const throwingStorage = {
      getItem: () => {
        throw new Error('denied')
      },
      setItem: () => {
        throw new Error('denied')
      },
    }
    expect(readSidebarCollapsed(throwingStorage)).toBe(false)
    expect(() => writeSidebarCollapsed(true, throwingStorage)).not.toThrow()
  })

  it('explicitly enforces [hidden] display:none guards, accessible focus styles, and zero mockup pills in shell.css', () => {
    const shellCss = readFileSync(fileURLToPath(new URL('./styles/shell.css', import.meta.url)), 'utf8')

    // [hidden] guards for modal backdrop, quick docs drawer, org popover, route status, and buttons
    expect(shellCss).toMatch(/\.vf-cmdk-backdrop\[hidden\]\s*\{[^}]*display:\s*none;/s)
    expect(shellCss).toMatch(/\.vf-docs-drawer-backdrop\[hidden\]\s*\{[^}]*display:\s*none;/s)
    expect(shellCss).toMatch(/\.vf-org-popover\[hidden\]\s*\{[^}]*display:\s*none;/s)
    expect(shellCss).toMatch(/\.vf-sidebar-search-btn\[hidden\]\s*\{[^}]*display:\s*none;/s)
    expect(shellCss).toContain('.vf-icon-button[hidden]')
    expect(shellCss).toContain('.vf-route-status[hidden]')

    // Unified Veriforge Emerald tokens & flat hairline canvas (zero stray orange accent)
    const tokensCss = readFileSync(fileURLToPath(new URL('./styles/tokens.css', import.meta.url)), 'utf8')
    expect(tokensCss).toContain('--bg-canvas: #09090b;')
    expect(tokensCss).toContain('--border-subtle: rgba(255, 255, 255, 0.06);')
    expect(tokensCss).toContain('--accent: #10b981;')
    expect(tokensCss).toContain('--accent-bright: #34d399;')
    expect(tokensCss).toContain('--sidebar-width: 240px;')
    expect(tokensCss).not.toContain('#e88b48')

    // Zero outline: none suppression without visible focus indicator
    expect(shellCss).not.toMatch(/outline\s*:\s*none/i)

    // Zero dead mockup badge styles remain
    expect(shellCss).not.toContain('vf-mockup-pill')
    expect(shellCss).not.toContain('is-mockup')

    // Nav group label uses accessible --text-secondary contrast
    expect(shellCss).toMatch(/\.vf-nav-group-label\s*\{[^}]*color:\s*var\(--text-secondary\)/s)

    // Horizontal subbar tabs scroll cleanly on narrow viewports with white-space: nowrap & accent underline
    expect(shellCss).toMatch(/\.vf-subtabs-bar[^{]*\{[^}]*overflow-x:\s*auto;/s)
    expect(shellCss).toMatch(/\.vf-subtab\s*\{[^}]*white-space:\s*nowrap;/s)
    expect(shellCss).toMatch(/\.vf-subtab\.is-active::after\s*\{[^}]*background:\s*var\(--accent\);/s)
    expect(shellCss).toContain('.vf-subtabs-bar[hidden]')

    // Wave 1: Public :root remains Dark Obsidian while .vf-app-shell defines Light (default) + Dark tokens
    expect(tokensCss).toMatch(/:root\s*\{[^}]*color-scheme:\s*dark;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='light'\]\s*\{[^}]*--bg-canvas:\s*#f5f6f8;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='light'\]\s*\{[^}]*--bg-surface:\s*#ffffff;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='light'\]\s*\{[^}]*--cta-primary-bg:\s*#111827;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='light'\]\s*\{[^}]*color-scheme:\s*light;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='dark'\]\s*\{[^}]*--bg-canvas:\s*#09090b;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='dark'\]\s*\{[^}]*--bg-surface:\s*#111114;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='dark'\]\s*\{[^}]*--cta-primary-bg:\s*#10b981;/s)
    expect(tokensCss).toMatch(/\.vf-app-shell\[data-theme='dark'\]\s*\{[^}]*color-scheme:\s*dark;/s)

    // Wave 1: Framed rounded white sheet shell geometry on desktop & full-bleed on mobile
    expect(shellCss).toMatch(/\.vf-shell-body,\s*\.vf-main-sheet\s*\{[^}]*border-radius:\s*12px;[^}]*overflow:\s*clip;/s)
    expect(shellCss).toContain('.vf-theme-toggle[hidden]')
    expect(shellCss).toContain('.vf-app-shell.is-theme-switching')
    expect(shellCss).toContain('transition: none !important;')

    // Guard against CDN MIME poisoning: missing /assets/* files must return 404, never index.html
    const nginxConf = readFileSync(fileURLToPath(new URL('../nginx.conf', import.meta.url)), 'utf8')
    expect(nginxConf).toMatch(/location\s+\^~\s+\/assets\/\s*\{[^}]*try_files\s+\$uri\s+=404;/s)

    // Wave 1: Shared design system primitives & theme-inheriting select controls in components.css
    const componentsCss = readFileSync(fileURLToPath(new URL('./styles/components.css', import.meta.url)), 'utf8')
    expect(componentsCss).toMatch(/\.vf-app-shell select[^{]*\{[^}]*color-scheme:\s*inherit;/s)
    for (const selector of [
      '.vf-ds-split',
      '.vf-ds-subnav',
      '.vf-ds-subnav-btn',
      '.vf-ds-toolbar',
      '.vf-ds-table-wrap',
      '.vf-ds-table',
      '.vf-ds-sev-meter',
      '.vf-ds-sev-bar',
      '.vf-ds-btn',
      '.vf-ds-btn-primary',
      '.vf-ds-btn-outline',
      '.vf-ds-card',
    ]) {
      expect(componentsCss).toContain(selector)
    }
  })

  it('defaults dashboard shell to data-theme="light", toggles Light <-> Dark instantaneously, and persists via localStorage', () => {
    const store = new Map<string, string>()
    const memoryStorage = {
      getItem: (key: string) => store.get(key) ?? null,
      setItem: (key: string, value: string) => {
        store.set(key, value)
      },
    }

    expect(DASHBOARD_THEME_STORAGE_KEY).toBe('veriforge.dashboard.theme')
    expect(readDashboardTheme(memoryStorage)).toBe('light')
    store.set(DASHBOARD_THEME_STORAGE_KEY, 'invalid')
    expect(readDashboardTheme(memoryStorage)).toBe('light')
    writeDashboardTheme('dark', memoryStorage)
    expect(store.get(DASHBOARD_THEME_STORAGE_KEY)).toBe('dark')
    expect(readDashboardTheme(memoryStorage)).toBe('dark')
    writeDashboardTheme('light', memoryStorage)
    expect(readDashboardTheme(memoryStorage)).toBe('light')

    const throwingStorage = {
      getItem: () => {
        throw new Error('denied')
      },
      setItem: () => {
        throw new Error('denied')
      },
    }
    expect(readDashboardTheme(throwingStorage)).toBe('light')
    expect(() => writeDashboardTheme('dark', throwingStorage)).not.toThrow()

    const origLocalStorage = globalThis.localStorage
    store.clear()
    ;(globalThis as unknown as { localStorage: unknown }).localStorage = memoryStorage
    try {
      withInteractiveFakeDom(({ root }) => {
        // 1. Fresh mount with no saved preference defaults to data-theme="light"
        const disposeFirst = mountAppShell(root as unknown as HTMLElement, {
          route: { page: 'dashboard' },
          onNavigate: () => {},
          mountContent: () => {},
        })
        const shell1 = root.findAll((el) => el.classList.contains('vf-app-shell'))[0]!
        const toggleBtn1 = root.findAll((el) => el.classList.contains('vf-theme-toggle'))[0]!
        expect(shell1.dataset.theme).toBe('light')
        expect(shell1.getAttribute('data-theme')).toBe('light')
        expect(toggleBtn1.getAttribute('aria-label')).toBe('Switch to dark mode')
        expect(toggleBtn1.title).toBe('Switch to dark mode')

        // 2. Click toggles instantaneously to dark, suppresses transitions during the switch frame, and persists to localStorage
        const origRaf = globalThis.requestAnimationFrame
        const origCancelRaf = globalThis.cancelAnimationFrame
        const rafQueue = new Map<number, FrameRequestCallback>()
        let nextRafId = 1
        ;(globalThis as unknown as { requestAnimationFrame: typeof requestAnimationFrame }).requestAnimationFrame = (
          cb: FrameRequestCallback,
        ) => {
          const id = nextRafId++
          rafQueue.set(id, cb)
          return id
        }
        ;(globalThis as unknown as { cancelAnimationFrame: typeof cancelAnimationFrame }).cancelAnimationFrame = (
          id: number,
        ) => {
          rafQueue.delete(id)
        }
        try {
          toggleBtn1.dispatchEvent(makeEvent('click'))
          expect(shell1.dataset.theme).toBe('dark')
          expect(shell1.getAttribute('data-theme')).toBe('dark')
          expect(shell1.classList.contains('is-theme-switching')).toBe(true)
          expect(toggleBtn1.getAttribute('aria-label')).toBe('Switch to light mode')
          expect(toggleBtn1.title).toBe('Switch to light mode')
          expect(store.get(DASHBOARD_THEME_STORAGE_KEY)).toBe('dark')

          // Flush both animation frames -> transition suppression cleanly clears
          for (let step = 0; step < 2; step++) {
            const pending = [...rafQueue.entries()]
            rafQueue.clear()
            for (const [, cb] of pending) cb(0)
          }
          expect(shell1.classList.contains('is-theme-switching')).toBe(false)
        } finally {
          ;(globalThis as unknown as { requestAnimationFrame: typeof requestAnimationFrame }).requestAnimationFrame = origRaf
          ;(globalThis as unknown as { cancelAnimationFrame: typeof cancelAnimationFrame }).cancelAnimationFrame =
            origCancelRaf
        }
        disposeFirst()

        // 3. Re-mounting picks up persisted 'dark' preference and can toggle back to 'light'
        const disposeSecond = mountAppShell(root as unknown as HTMLElement, {
          route: { page: 'secure' },
          onNavigate: () => {},
          mountContent: () => {},
        })
        const shell2 = root.findAll((el) => el.classList.contains('vf-app-shell'))[0]!
        const toggleBtn2 = root.findAll((el) => el.classList.contains('vf-theme-toggle'))[0]!
        expect(shell2.dataset.theme).toBe('dark')
        expect(toggleBtn2.getAttribute('aria-label')).toBe('Switch to light mode')

        toggleBtn2.dispatchEvent(makeEvent('click'))
        expect(shell2.dataset.theme).toBe('light')
        expect(toggleBtn2.getAttribute('aria-label')).toBe('Switch to dark mode')
        expect(store.get(DASHBOARD_THEME_STORAGE_KEY)).toBe('light')
        disposeSecond()
      })
    } finally {
      ;(globalThis as unknown as { localStorage: unknown }).localStorage = origLocalStorage
    }
  })

  it('traps Tab/Shift+Tab inside command palette, scrolls active option into view, and restores focus on toggle & mobile nav', () => {
    withInteractiveFakeDom(({ root, getActiveElement, dispatchWindowKey }) => {
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'review' },
        onNavigate: () => {},
        mountContent: () => {},
      })

      const paletteInput = root.findAll((el) => el.classList.contains('vf-cmdk-input'))[0]!
      const paletteCloseBtn = root.findAll((el) => el.classList.contains('vf-cmdk-close'))[0]!
      const collapseBtn = root.findAll((el) => el.classList.contains('vf-sidebar-collapse-btn'))[0]!
      const menuBtn = root.findAll((el) => el.classList.contains('vf-mobile-menu-btn'))[0]!
      const mainEl = root.findAll((el) => el.id === 'vf-main-content')[0]!

      // Open command palette via Ctrl+K -> focuses input
      dispatchWindowKey({ key: 'k', ctrlKey: true })
      expect(getActiveElement()).toBe(paletteInput)

      // Tab cycles forward within dialog (input -> close button -> input)
      const tab1 = dispatchWindowKey({ key: 'Tab' })
      expect(tab1.defaultPrevented).toBe(true)
      expect(getActiveElement()).toBe(paletteCloseBtn)

      const tab2 = dispatchWindowKey({ key: 'Tab' })
      expect(tab2.defaultPrevented).toBe(true)
      expect(getActiveElement()).toBe(paletteInput)

      // Shift+Tab cycles backward within dialog (input -> close button)
      const shiftTab = dispatchWindowKey({ key: 'Tab', shiftKey: true })
      expect(shiftTab.defaultPrevented).toBe(true)
      expect(getActiveElement()).toBe(paletteCloseBtn)

      // ArrowDown scrolls active palette option into view
      paletteInput.focus()
      paletteInput.dispatchEvent(makeEvent('keydown', { key: 'ArrowDown' }))
      const options = root.findAll((el) => el.classList.contains('vf-cmdk-option'))
      expect(options[1]?.scrollIntoViewCalls).toEqual([{ block: 'nearest' }])

      // Executing Collapse Sidebar action restores focus cleanly to collapseBtn
      paletteInput.value = 'collapse sidebar'
      paletteInput.dispatchEvent(makeEvent('input'))
      paletteInput.dispatchEvent(makeEvent('keydown', { key: 'Enter' }))
      expect(getActiveElement()).toBe(collapseBtn)

      // Opening mobile drawer and clicking a nav link moves focus cleanly to #vf-main-content
      menuBtn.dispatchEvent(makeEvent('click'))
      const secureLink = root.findAll((el) => el.dataset.navId === 'secure')[0]!
      secureLink.dispatchEvent(makeEvent('click'))
      expect(getActiveElement()).toBe(mainEl)

      dispose()
    })
  })

  it('renders compact 2-line user footer, clean plan copy, zero Edge OK/CTA noise, and working Sign out button', () => {
    withInteractiveFakeDom(({ root }) => {
      let signedOut = false
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'dashboard' },
        user: {
          id: 'usr_99',
          email: 'ada@veriforge.dev',
          display_name: 'Ada Lovelace',
          workspace_slug: 'ada-workspace',
          plan: 'pro',
          created_at: '2026-12-17T10:00:00Z',
        },
        onNavigate: () => {},
        onSignOut: () => {
          signedOut = true
        },
        mountContent: () => {},
      })

      const orgSub = root.findAll((el) => el.classList.contains('vf-org-sub'))[0]!
      expect(orgSub.textContent).toBe('Pro plan')

      const avatar = root.findAll((el) => el.classList.contains('vf-sidebar-avatar'))[0]!
      expect(avatar.textContent).toBe('AL')
      const userCard = root.findAll((el) => el.classList.contains('vf-sidebar-user'))[0]!
      expect(userCard.textContent).toContain('Ada Lovelace')
      expect(userCard.textContent).toContain('ada@veriforge.dev')
      expect(userCard.textContent).toContain('Pro')
      expect(userCard.textContent).not.toContain('ada-workspace')
      expect(root.findAll((el) => el.classList.contains('vf-sidebar-user-slug-row'))).toHaveLength(0)

      // Topbar is calm: zero Edge OK badge, zero redundant per-page CTA, and zero duplicate Ctrl K trigger (sidebar owns Search Ctrl K)
      expect(root.findAll((el) => el.classList.contains('vf-topbar-status'))).toHaveLength(0)
      expect(root.findAll((el) => el.classList.contains('vf-topbar-cta'))).toHaveLength(0)
      expect(root.findAll((el) => el.classList.contains('vf-topbar-cmdk'))).toHaveLength(0)
      const sidebarSearchBtn = root.findAll((el) => el.classList.contains('vf-sidebar-search-btn'))[0]!
      expect(sidebarSearchBtn).toBeDefined()
      expect(sidebarSearchBtn.textContent).toContain('Ctrl K')
      const paletteBackdrop = root.findAll((el) => el.classList.contains('vf-cmdk-backdrop'))[0]!
      expect(paletteBackdrop.hidden).toBe(true)
      sidebarSearchBtn.dispatchEvent(makeEvent('click'))
      expect(paletteBackdrop.hidden).toBe(false)

      // Zero internal jargon anywhere in mounted shell
      const fullText = root.textContent
      expect(fullText).not.toContain('Tenant Isolated')
      expect(fullText).not.toContain('Tenant isolated')
      expect(fullText).not.toContain('Personal Tenant')
      expect(fullText).not.toContain('Plan · Isolated')
      expect(fullText).not.toContain('Edge OK')
      expect(fullText).not.toContain('New PR Review')

      const signOutBtn = root.findAll((el) => el.classList.contains('vf-sidebar-signout'))[0]!
      expect(signOutBtn.textContent).toBe('Sign out')
      const signOutLabel = root.findAll((el) => el.classList.contains('vf-sidebar-signout-label'))[0]!
      expect(signOutLabel.classList.contains('vf-sr-only')).toBe(true)
      signOutBtn.dispatchEvent(makeEvent('click'))
      expect(signedOut).toBe(true)

      dispose()
    })
  })

  it('recovers cleanly when onSignOut rejects without leaving Sign out disabled or unhandled', async () => {
    await withInteractiveFakeDom(async ({ root }) => {
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'dashboard' },
        user: {
          id: 'usr_99',
          email: 'ada@veriforge.dev',
          display_name: 'Ada Lovelace',
          workspace_slug: 'ada-workspace',
          plan: 'pro',
          created_at: '2026-12-17T10:00:00Z',
        },
        onNavigate: () => {},
        onSignOut: () => Promise.reject(new Error('network down')),
        mountContent: () => {},
      })

      const signOutBtn = root.findAll((el) => el.classList.contains('vf-sidebar-signout'))[0]!
      signOutBtn.dispatchEvent(makeEvent('click'))
      expect(signOutBtn.disabled).toBe(true)

      await new Promise((resolve) => setTimeout(resolve, 15))
      expect(signOutBtn.disabled).toBe(false)
      expect(signOutBtn.textContent).toBe('Sign out')

      const shellCss = readFileSync(fileURLToPath(new URL('./styles/shell.css', import.meta.url)), 'utf-8')
      expect(shellCss).toContain('var(--bg-surface')
      expect(shellCss).toContain('.vf-shell-user-card [hidden]')
      expect(shellCss).toContain('.vf-avatar-img')
      expect(shellCss).toContain('display: none !important;')
      expect(shellCss).not.toContain('.vf-topbar-status')
      expect(shellCss).not.toContain('.vf-topbar-cta')
      expect(shellCss).not.toContain('.vf-topbar-cmdk')
      expect(shellCss).toContain('.vf-sr-only')

      dispose()
    })
  })

  it('renders https:// circular avatar with automatic initials fallback on image error and omits noisy footer slug/github lines', () => {
    withInteractiveFakeDom(({ root }) => {
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'dashboard' },
        user: {
          id: 'usr_gh_99',
          email: 'ada@veriforge.dev',
          display_name: 'Ada Lovelace',
          workspace_slug: 'ada-workspace',
          plan: 'free',
          created_at: '2026-12-17T10:00:00Z',
          github_login: 'adalovelace',
          avatar_url: 'https://avatars.githubusercontent.com/u/99?v=4',
          auth_provider: 'github',
        },
        onNavigate: () => {},
        mountContent: () => {},
      })

      // Workspace switcher shows clean workspace slug + "Free plan" (never "Free Plan · Isolated")
      expect(root.findAll((el) => el.classList.contains('vf-org-name'))[0]!.textContent).toBe('ada-workspace')
      expect(root.findAll((el) => el.classList.contains('vf-org-sub'))[0]!.textContent).toBe('Free plan')

      // Footer card keeps 2 clean lines (display name + Free pill / email) without repeating slug or @github
      const userCard = root.findAll((el) => el.classList.contains('vf-sidebar-user'))[0]!
      expect(userCard.textContent).not.toContain('@adalovelace')
      expect(userCard.textContent).not.toContain('ada-workspace')

      const avatar = root.findAll((el) => el.classList.contains('vf-sidebar-avatar'))[0]!
      const img = avatar.findAll((el) => el.tagName === 'IMG')[0]!
      expect(img).toBeDefined()
      expect(img.classList.contains('vf-avatar-img')).toBe(true)
      expect(img.src).toBe('https://avatars.githubusercontent.com/u/99?v=4')
      expect(img.alt).toBe('')
      expect(img.width).toBe(32)
      expect(img.height).toBe(32)
      expect(img.referrerPolicy).toBe('no-referrer')

      // Image error falls back cleanly to initials
      img.dispatchEvent(makeEvent('error'))
      expect(avatar.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      expect(avatar.textContent).toBe('AL')

      dispose()
    })
  })

  it('drops non-https avatar_url in sidebar footer and falls back to initials safely', () => {
    withInteractiveFakeDom(({ root }) => {
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'dashboard' },
        user: {
          id: 'usr_gh_100',
          email: 'ada@veriforge.dev',
          display_name: 'Ada Lovelace',
          workspace_slug: 'ada-workspace',
          plan: 'free',
          created_at: '2026-12-17T10:00:00Z',
          avatar_url: 'javascript:alert(1)',
        },
        onNavigate: () => {},
        mountContent: () => {},
      })

      const avatar = root.findAll((el) => el.classList.contains('vf-sidebar-avatar'))[0]!
      expect(avatar.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      expect(avatar.textContent).toBe('AL')

      dispose()
    })
  })

  it('renders zero empty <img src=""> nodes when avatar_url is empty or missing', () => {
    withInteractiveFakeDom(({ root }) => {
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'dashboard' },
        user: {
          id: 'usr_empty_avatar',
          email: 'siera@veriforge.dev',
          display_name: 'Siera Lab',
          workspace_slug: 'sieralab',
          plan: 'free',
          created_at: '2026-12-17T10:00:00Z',
          avatar_url: '',
        },
        onNavigate: () => {},
        mountContent: () => {},
      })

      expect(root.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      const avatar = root.findAll((el) => el.classList.contains('vf-sidebar-avatar'))[0]!
      expect(avatar.textContent).toBe('SL')
      dispose()
    })
  })

  it('renders subtle Loading workspace state before auth hydration with zero logged-out flicker, then transitions cleanly', () => {
    resetAuthClientState()
    try {
      withInteractiveFakeDom(({ root }) => {
        const dispose = mountAppShell(root as unknown as HTMLElement, {
          route: { page: 'review' },
          onNavigate: () => {},
          mountContent: () => {},
        })

        // Before /v1/auth/me resolves: neutral loading state, never Open Workspace / Sign In flash
        expect(root.textContent).toContain('Loading workspace…')
        expect(root.textContent).not.toContain('Open Workspace')
        expect(root.textContent).not.toContain('Sign In / Create Dashboard')

        // Resolving as authenticated user renders workspace directly
        setCachedAuthUser(
          {
            id: 'usr_hydrated',
            email: 'ada@veriforge.dev',
            display_name: 'Ada Lovelace',
            workspace_slug: 'ada-workspace',
            plan: 'pro',
            created_at: '2026-12-17T10:00:00Z',
          },
          true,
        )
        expect(root.textContent).toContain('ada-workspace')
        expect(root.textContent).not.toContain('Loading workspace…')

        // Resolving as logged-out user after reset transitions to Open Workspace + Sign In
        dispose()
      })

      resetAuthClientState()
      withInteractiveFakeDom(({ root }) => {
        const dispose = mountAppShell(root as unknown as HTMLElement, {
          route: { page: 'review' },
          onNavigate: () => {},
          mountContent: () => {},
        })
        expect(root.textContent).toContain('Loading workspace…')
        setCachedAuthUser(null, true)
        expect(root.textContent).toContain('Open Workspace')
        expect(root.textContent).toContain('Sign In / Create Dashboard')
        dispose()
      })
    } finally {
      resetAuthClientState()
    }
  })

  it('enforces 100% solid opaque topbar background in shell.css with zero semi-transparent bleed-through', () => {
    const shellCss = readFileSync(fileURLToPath(new URL('./styles/shell.css', import.meta.url)), 'utf-8')
    const topbarMatch = shellCss.match(/\.vf-topbar\s*\{[^}]*\}/)
    expect(topbarMatch).not.toBeNull()
    expect(topbarMatch![0]).toContain('background: var(--bg-surface);')
    expect(topbarMatch![0]).not.toContain('backdrop-filter')
    expect(topbarMatch![0]).not.toContain('var(--bg-glass)')
    expect(shellCss).toContain('.vf-sidebar-auth-loading[hidden]')
  })

  it('awaits async callbacks in withInteractiveFakeDom before restoring globals', async () => {
    const beforeDoc = globalThis.document
    let seenInsideAfterAwait = false
    await withInteractiveFakeDom(async ({ root }) => {
      await Promise.resolve()
      seenInsideAfterAwait = globalThis.document !== beforeDoc && root.tagName === 'DIV'
    })
    expect(seenInsideAfterAwait).toBe(true)
    expect(globalThis.document).toBe(beforeDoc)
  })

  it('moves focus off the hidden close button when mobile nav auto-closes on viewport widen', () => {
    withInteractiveFakeDom(
      ({ root, getActiveElement, setMobileViewport }) => {
        const dispose = mountAppShell(root as unknown as HTMLElement, {
          route: { page: 'review' },
          onNavigate: () => {},
          mountContent: () => {},
        })

        const menuBtn = root.findAll((el) => el.classList.contains('vf-mobile-menu-btn'))[0]!
        const closeNavBtn = root.findAll((el) => el.classList.contains('vf-sidebar-close'))[0]!
        const main = root.findAll((el) => el.id === 'vf-main-content')[0]!

        // Open mobile nav -> focus moves to closeNavBtn
        menuBtn.dispatchEvent(makeEvent('click'))
        expect(getActiveElement()).toBe(closeNavBtn)

        // Widen viewport to desktop -> auto-closes mobile nav without trapping focus on hidden close button
        setMobileViewport(false)
        expect(getActiveElement()).not.toBe(closeNavBtn)
        expect(getActiveElement()).toBe(main)

        dispose()
      },
      { initialMobileViewport: true },
    )
  })

  it('opens and closes the in-dashboard Quick Docs slide-over drawer with Escape without navigating away', () => {
    withInteractiveFakeDom(({ root, getActiveElement, dispatchWindowKey }) => {
      const navigated: string[] = []
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'dashboard' },
        onNavigate: (path) => navigated.push(path),
        mountContent: () => {},
      })

      const quickDocsBtn = root.findAll((el) => el.dataset.action === 'open-quick-docs')[0]!
      const docsBackdrop = root.findAll((el) => el.dataset.quickDocsBackdrop === 'true')[0]!
      const docsDrawer = root.findAll((el) => el.dataset.quickDocsDrawer === 'true')[0]!
      const docsCloseBtn = root.findAll((el) => el.dataset.action === 'close-quick-docs')[0]!
      const fullDocsLink = root.findAll((el) => el.dataset.action === 'open-full-docs')[0]!

      expect(quickDocsBtn).toBeDefined()
      expect(docsBackdrop.hidden).toBe(true)
      expect(docsDrawer.getAttribute('role')).toBe('dialog')

      // Clicking Quick Docs opens the slide-over drawer inside the shell without ejecting user to /docs
      quickDocsBtn.focus()
      quickDocsBtn.dispatchEvent(makeEvent('click'))
      expect(navigated).toEqual([])
      expect(docsBackdrop.hidden).toBe(false)
      expect(quickDocsBtn.getAttribute('aria-expanded')).toBe('true')
      expect(getActiveElement()).toBe(docsCloseBtn)
      expect(docsDrawer.textContent).toContain('Quick Reference & CLI')
      expect(docsDrawer.textContent).toContain('Open full Docs')

      // Shift+Tab wraps cleanly inside the modal Quick Docs drawer
      const shiftTabEvt = dispatchWindowKey({ key: 'Tab', shiftKey: true })
      expect(shiftTabEvt.defaultPrevented).toBe(true)
      expect(getActiveElement()).toBe(fullDocsLink)

      // Pressing Escape closes the drawer cleanly and restores focus to the trigger button
      const escEvt = dispatchWindowKey({ key: 'Escape' })
      expect(escEvt.defaultPrevented).toBe(true)
      expect(docsBackdrop.hidden).toBe(true)
      expect(quickDocsBtn.getAttribute('aria-expanded')).toBe('false')
      expect(getActiveElement()).toBe(quickDocsBtn)
      expect(navigated).toEqual([])

      // Re-open and test Ctrl+K <-> Quick Docs focus handoff (never focuses hidden overlay controls)
      quickDocsBtn.focus()
      quickDocsBtn.dispatchEvent(makeEvent('click'))
      expect(docsBackdrop.hidden).toBe(false)
      dispatchWindowKey({ key: 'k', ctrlKey: true })
      expect(docsBackdrop.hidden).toBe(true)
      dispatchWindowKey({ key: 'Escape' })
      expect(getActiveElement()).toBe(quickDocsBtn)

      // Re-open and click "Open full Docs ↗" -> closes drawer, moves focus off hidden link, and navigates to /docs
      const mainEl = root.findAll((el) => el.id === 'vf-main-content')[0]!
      quickDocsBtn.dispatchEvent(makeEvent('click'))
      expect(docsBackdrop.hidden).toBe(false)
      fullDocsLink.focus()
      fullDocsLink.dispatchEvent(makeEvent('click'))
      expect(docsBackdrop.hidden).toBe(true)
      expect(getActiveElement()).toBe(mainEl)
      expect(navigated).toEqual(['/docs'])

      dispose()
    })
  })
})

describe('resolveAppRoute parity and zero-mockup shell rendering', () => {
  it('matches routeForPath identically for every app route, docs slug, alias, and 404', () => {
    const samplePaths = [
      '/',
      '/pricing',
      '/pricing/',
      '/eval',
      '/eval/',
      '/privacy',
      '/privacy/',
      '/support',
      '/support/',
      '/docs',
      '/docs/',
      '/docs/overview',
      '/docs/api-reference',
      '/docs/api-reference/',
      '/docs/quickstart',
      '/docs/cli',
      '/docs/sandbox',
      '/docs/capabilities',
      '/docs/nonexistent',
      '/docs//',
      '/dashboard',
      '/triage',
      '/automations',
      '/slack',
      '/analytics',
      '/review',
      '/verify',
      '/secure',
      '/secure/attack-surface',
      '/secure/supply-chain',
      '/workspace',
      '/missed-findings',
      '/scopes',
      '/settings',
      '/settings/billing',
      '/login',
      '/signup',
      '/does-not-exist',
    ]
    for (const samplePath of samplePaths) {
      expect(resolveAppRoute(samplePath)).toEqual(routeForPath(samplePath))
    }
  })

  it('resolves /forgot-password and /reset-password as public auth routes with metadata', () => {
    expect(resolveAppRoute('/forgot-password')).toEqual({ page: 'forgot-password' })
    expect(resolveAppRoute('/forgot-password/')).toEqual({ page: 'forgot-password' })
    expect(resolveAppRoute('/reset-password')).toEqual({ page: 'reset-password' })
    expect(resolveAppRoute('/reset-password/')).toEqual({ page: 'reset-password' })

    expect(resolveActiveNavId({ page: 'forgot-password' })).toBeUndefined()
    expect(resolveActiveNavId({ page: 'reset-password' })).toBeUndefined()

    const forgotMeta = pageMetaForRoute({ page: 'forgot-password' })
    expect(forgotMeta.title).toContain('Reset Password')
    expect(forgotMeta.documentTitle).toContain('Veriforge')

    const resetMeta = pageMetaForRoute({ page: 'reset-password' })
    expect(resetMeta.title).toContain('Choose New Password')
    expect(resetMeta.documentTitle).toContain('Veriforge')
  })

  it('renders zero mockup pills or dataset.mockup attributes anywhere in the mounted app shell', () => {
    withInteractiveFakeDom(({ root }) => {
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'secure' },
        onNavigate: () => {},
        mountContent: () => {},
      })

      expect(root.findAll((el) => el.classList.contains('vf-mockup-pill'))).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.mockup !== undefined)).toHaveLength(0)
      expect(root.textContent.toLowerCase()).not.toContain('[mockup]')
      dispose()
    })
  })
})

describe('createAsyncRouteLoader (code-split route mounting & race-condition guard)', () => {
  function createFakeTimers() {
    let nextId = 1
    const scheduled = new Map<number, { cb: () => void; ms: number }>()
    const setTimeoutFn = (cb: () => void, ms: number) => {
      const id = nextId++
      scheduled.set(id, { cb, ms })
      return id as unknown as ReturnType<typeof setTimeout>
    }
    const clearTimeoutFn = (handle: ReturnType<typeof setTimeout>) => {
      scheduled.delete(handle as unknown as number)
    }
    const flushAll = () => {
      const entries = Array.from(scheduled.entries())
      scheduled.clear()
      for (const [, entry] of entries) entry.cb()
    }
    return { scheduled, setTimeoutFn, clearTimeoutFn, flushAll }
  }

  function createDeferred<T>() {
    let resolve!: (value: T) => void
    let reject!: (reason?: unknown) => void
    const promise = new Promise<T>((res, rej) => {
      resolve = res
      reject = rej
    })
    return { promise, resolve, reject }
  }

  it('mounts fast async routes without flashing the delayed loading state and runs cleanup on dispose', async () => {
    await withInteractiveFakeDom(async ({ root }) => {
      const timers = createFakeTimers()
      const loader = createAsyncRouteLoader({
        setTimeoutFn: timers.setTimeoutFn,
        clearTimeoutFn: timers.clearTimeoutFn,
      })

      let mounted = false
      let cleanedUp = false
      let onMountedCalled = false

      const ok = await loader.navigate({
        container: root as unknown as HTMLElement,
        label: 'Analytics',
        load: async () => () => {
          mounted = true
          const marker = document.createElement('div')
          marker.className = 'vf-analytics-view'
          marker.textContent = 'Analytics Ready'
          ;(root as unknown as HTMLElement).replaceChildren(marker)
          return () => {
            cleanedUp = true
          }
        },
        onMounted: () => {
          onMountedCalled = true
        },
      })

      expect(ok).toBe(true)
      expect(mounted).toBe(true)
      expect(onMountedCalled).toBe(true)
      expect(timers.scheduled.size).toBe(0)
      expect(root.findAll((el) => el.dataset.routeState === 'loading')).toHaveLength(0)
      expect(root.textContent).toContain('Analytics Ready')

      loader.dispose()
      expect(cleanedUp).toBe(true)
    })
  })

  it('shows minimal dark-mode loading state only after 120ms delay and replaces it once chunk resolves', async () => {
    await withInteractiveFakeDom(async ({ root }) => {
      const timers = createFakeTimers()
      const loader = createAsyncRouteLoader({
        setTimeoutFn: timers.setTimeoutFn,
        clearTimeoutFn: timers.clearTimeoutFn,
      })
      const deferred = createDeferred<() => void>()

      const navPromise = loader.navigate({
        container: root as unknown as HTMLElement,
        label: 'Documentation',
        fullPage: true,
        load: () => deferred.promise,
      })

      // Before 120ms threshold: no loading flash yet
      expect(timers.scheduled.size).toBe(1)
      expect(Array.from(timers.scheduled.values())[0]?.ms).toBe(ROUTE_LOADER_DELAY_MS)
      expect(root.findAll((el) => el.dataset.routeState === 'loading')).toHaveLength(0)

      // After 120ms delay: loading card renders
      timers.flushAll()
      const loadingNodes = root.findAll((el) => el.dataset.routeState === 'loading')
      expect(loadingNodes).toHaveLength(1)
      expect(loadingNodes[0]?.classList.contains('vf-route-status--page')).toBe(true)
      expect(loadingNodes[0]?.getAttribute('role')).toBe('status')
      expect(root.textContent).toContain('Loading Documentation…')

      // Chunk resolves -> replaces loading card cleanly
      deferred.resolve(() => {
        const ready = document.createElement('main')
        ready.textContent = 'Docs Loaded'
        ;(root as unknown as HTMLElement).replaceChildren(ready)
      })
      expect(await navPromise).toBe(true)
      expect(root.findAll((el) => el.dataset.routeState === 'loading')).toHaveLength(0)
      expect(root.textContent).toContain('Docs Loaded')

      loader.dispose()
    })
  })

  it('cancels stale dynamic imports on rapid navigation via navToken + AbortController so stale chunks never mount', async () => {
    await withInteractiveFakeDom(async ({ root }) => {
      const timers = createFakeTimers()
      const loader = createAsyncRouteLoader({
        setTimeoutFn: timers.setTimeoutFn,
        clearTimeoutFn: timers.clearTimeoutFn,
      })

      const slowChunkA = createDeferred<() => () => void>()
      const fastChunkB = createDeferred<() => () => void>()
      let signalA: AbortSignal | undefined
      let signalB: AbortSignal | undefined
      let routeAMounted = false
      let routeBMounted = false
      let routeBCleanedUp = false

      const navA = loader.navigate({
        container: root as unknown as HTMLElement,
        label: 'Triage',
        load: (signal) => {
          signalA = signal
          return slowChunkA.promise
        },
      })
      const tokenA = loader.currentToken()

      // User rapidly clicks Route B before Route A chunk arrives
      const navB = loader.navigate({
        container: root as unknown as HTMLElement,
        label: 'Billing',
        load: (signal) => {
          signalB = signal
          return fastChunkB.promise
        },
      })
      const tokenB = loader.currentToken()

      expect(tokenB).toBeGreaterThan(tokenA)
      expect(signalA?.aborted).toBe(true)
      expect(signalB?.aborted).toBe(false)

      // Route B resolves and mounts
      fastChunkB.resolve(() => {
        routeBMounted = true
        const node = document.createElement('section')
        node.textContent = 'Billing Live'
        ;(root as unknown as HTMLElement).replaceChildren(node)
        return () => {
          routeBCleanedUp = true
        }
      })
      expect(await navB).toBe(true)
      expect(routeBMounted).toBe(true)
      expect(root.textContent).toContain('Billing Live')

      // Stale Route A chunk finally resolves late -> MUST be completely ignored
      slowChunkA.resolve(() => {
        routeAMounted = true
        const stale = document.createElement('section')
        stale.textContent = 'STALE TRIAGE'
        ;(root as unknown as HTMLElement).replaceChildren(stale)
        return () => {}
      })
      expect(await navA).toBe(false)
      expect(routeAMounted).toBe(false)
      expect(root.textContent).toContain('Billing Live')
      expect(root.textContent).not.toContain('STALE TRIAGE')

      loader.dispose()
      expect(routeBCleanedUp).toBe(true)
    })
  })

  it('ignores stale chunk rejections and recovers cleanly via Retry button on active load failure', async () => {
    await withInteractiveFakeDom(async ({ root }) => {
      const timers = createFakeTimers()
      const loader = createAsyncRouteLoader({
        setTimeoutFn: timers.setTimeoutFn,
        clearTimeoutFn: timers.clearTimeoutFn,
      })

      // 1. Stale rejection must NOT overwrite the newer active route
      const staleFail = createDeferred<() => void>()
      const staleNav = loader.navigate({
        container: root as unknown as HTMLElement,
        label: 'Scopes',
        load: () => staleFail.promise,
      })

      let attempts = 0
      const activeNav = loader.navigate({
        container: root as unknown as HTMLElement,
        label: 'Slack Bot',
        load: async () => {
          attempts += 1
          if (attempts === 1) {
            throw new Error('ChunkLoadError')
          }
          return () => {
            const okNode = document.createElement('section')
            okNode.textContent = 'Slack Bot Recovered'
            ;(root as unknown as HTMLElement).replaceChildren(okNode)
          }
        },
      })

      // First attempt fails -> error state with Retry button renders
      expect(await activeNav).toBe(false)
      const errorNodes = root.findAll((el) => el.dataset.routeState === 'error')
      expect(errorNodes).toHaveLength(1)
      expect(errorNodes[0]?.getAttribute('role')).toBe('alert')
      expect(root.textContent).toContain('Could not load Slack Bot')

      // Reject stale previous navigation -> must remain ignored
      staleFail.reject(new Error('Old chunk failed'))
      expect(await staleNav).toBe(false)
      expect(root.textContent).toContain('Could not load Slack Bot')

      // Click Retry -> second attempt succeeds and mounts route
      const retryButtons = root.findAll((el) => el.classList.contains('vf-route-retry-btn'))
      expect(retryButtons).toHaveLength(1)
      retryButtons[0]!.dispatchEvent(makeEvent('click'))
      await Promise.resolve()
      await Promise.resolve()

      expect(attempts).toBe(2)
      expect(root.findAll((el) => el.dataset.routeState === 'error')).toHaveLength(0)
      expect(root.textContent).toContain('Slack Bot Recovered')

      loader.dispose()
    })
  })

  it('disposes shell and async inner page cleanups in LIFO order when navigating away', async () => {
    await withInteractiveFakeDom(async ({ root }) => {
      const timers = createFakeTimers()
      const loader = createAsyncRouteLoader({
        setTimeoutFn: timers.setTimeoutFn,
        clearTimeoutFn: timers.clearTimeoutFn,
      })

      const cleanupOrder: string[] = []
      const { token } = loader.beginNavigation()
      let mountPromise: Promise<boolean> | undefined

      const shellCleanup = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'triage' },
        onNavigate: () => {},
        mountContent: (container) => {
          mountPromise = loader.loadInto(token, {
            container,
            label: 'Triage',
            load: async () => () => {
              const panel = document.createElement('div')
              panel.textContent = 'Triage Inner View'
              container.replaceChildren(panel)
              return () => {
                cleanupOrder.push('page')
              }
            },
          })
          return undefined
        },
      })
      loader.registerCleanup(token, () => {
        cleanupOrder.push('shell')
        shellCleanup()
      })

      expect(await mountPromise).toBe(true)
      expect(root.textContent).toContain('Triage Inner View')

      loader.beginNavigation()
      expect(cleanupOrder).toEqual(['page', 'shell'])
      loader.dispose()
    })
  })
})
