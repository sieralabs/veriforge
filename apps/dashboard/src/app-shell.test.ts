import { describe, expect, it } from 'vitest'
import {
  buildCommandPaletteItems,
  filterCommandPaletteItems,
  GITHUB_APP_INSTALL_URL,
  pageMetaForRoute,
  readSidebarCollapsed,
  resolveActiveNavId,
  resolveSubTabs,
  SHELL_NAV_GROUPS,
  SHELL_RESOURCE_LINKS,
  SIDEBAR_COLLAPSE_STORAGE_KEY,
  writeSidebarCollapsed,
} from './app-shell'
import { routeForPath } from './landing'
import { matchMockupRoute, MOCKUP_PAGE_IDS } from './mockup-views'

describe('app-shell navigation model', () => {
  it('exposes the live veriforge-code-review GitHub App install URL', () => {
    expect(GITHUB_APP_INSTALL_URL).toBe('https://github.com/apps/veriforge-code-review')
  })

  it('matches the exact CodeRabbit sidebar menu order with explicit Mockup classification', () => {
    const items = SHELL_NAV_GROUPS.flatMap((group) => group.items)
    expect(items.map((item) => ({ id: item.id, label: item.label, href: item.href, isMockup: Boolean(item.isMockup) }))).toEqual([
      { id: 'triage', label: 'Triage', href: '/triage', isMockup: true },
      { id: 'review', label: 'Review', href: '/review', isMockup: false },
      { id: 'verify', label: 'Verify', href: '/verify', isMockup: false },
      { id: 'secure', label: 'Secure', href: '/secure', isMockup: false },
      { id: 'workspace', label: 'Coding Agent', href: '/workspace', isMockup: false },
      { id: 'automations', label: 'Automations', href: '/automations', isMockup: true },
      { id: 'slack', label: 'Slack Bot', href: '/slack', isMockup: true },
      { id: 'missed-findings', label: 'Learnings & Bug Bank', href: '/missed-findings', isMockup: false },
      { id: 'analytics', label: 'Analytics', href: '/analytics', isMockup: true },
      { id: 'scopes', label: 'Scopes', href: '/scopes', isMockup: true },
      { id: 'settings', label: 'Organization Settings', href: '/settings', isMockup: false },
    ])
  })

  it('every sidebar item points to a valid live or mockup route with unique ids and hrefs', () => {
    const items = SHELL_NAV_GROUPS.flatMap((group) => group.items)
    const seenIds = new Set<string>()
    const seenHrefs = new Set<string>()

    for (const item of items) {
      expect(seenIds.has(item.id)).toBe(false)
      expect(seenHrefs.has(item.href)).toBe(false)
      seenIds.add(item.id)
      seenHrefs.add(item.href)

      if (item.isMockup) {
        const mockupId = matchMockupRoute(item.href)
        expect(mockupId).toBeDefined()
        expect(resolveActiveNavId({ page: mockupId!, mockup: true })).toBe(item.id)
      } else {
        const route = routeForPath(item.href)
        expect(route.page).not.toBe('landing')
        expect(resolveActiveNavId(route)).toBe(item.id)
      }
    }
  })

  it('maps live routes, mockup sub-routes, and landing routes to expected active nav ids', () => {
    expect(resolveActiveNavId({ page: 'dashboard' })).toBe('review')
    expect(resolveActiveNavId({ page: 'review' })).toBe('review')
    expect(resolveActiveNavId({ page: 'verify' })).toBe('verify')
    expect(resolveActiveNavId({ page: 'secure' })).toBe('secure')
    expect(resolveActiveNavId({ page: 'secure-attack-surface', mockup: true })).toBe('secure')
    expect(resolveActiveNavId({ page: 'secure-supply-chain', mockup: true })).toBe('secure')
    expect(resolveActiveNavId({ page: 'workspace' })).toBe('workspace')
    expect(resolveActiveNavId({ page: 'missed-findings' })).toBe('missed-findings')
    expect(resolveActiveNavId({ page: 'settings' })).toBe('settings')
    expect(resolveActiveNavId({ page: 'settings-billing', mockup: true })).toBe('settings')
    expect(resolveActiveNavId({ page: 'triage', mockup: true })).toBe('triage')
    expect(resolveActiveNavId({ page: 'automations', mockup: true })).toBe('automations')
    expect(resolveActiveNavId({ page: 'slack', mockup: true })).toBe('slack')
    expect(resolveActiveNavId({ page: 'analytics', mockup: true })).toBe('analytics')
    expect(resolveActiveNavId({ page: 'scopes', mockup: true })).toBe('scopes')
    expect(resolveActiveNavId({ page: 'landing', notFound: false, pathname: '/' })).toBeUndefined()
  })

  it('provides horizontal sub-tabs on Secure and Organization Settings routes', () => {
    const secureTabs = resolveSubTabs({ page: 'secure' })
    expect(secureTabs.map((t) => ({ label: t.label, href: t.href, isMockup: Boolean(t.isMockup), isActive: t.isActive }))).toEqual([
      { label: 'Security Audit', href: '/secure', isMockup: false, isActive: true },
      { label: 'Attack Surface', href: '/secure/attack-surface', isMockup: true, isActive: false },
      { label: 'Supply Chain Protection', href: '/secure/supply-chain', isMockup: true, isActive: false },
      { label: 'PR Security Reviews', href: '/review', isMockup: false, isActive: false },
    ])

    const attackTabs = resolveSubTabs({ page: 'secure-attack-surface', mockup: true })
    expect(attackTabs.find((t) => t.isActive)?.href).toBe('/secure/attack-surface')

    const supplyTabs = resolveSubTabs({ page: 'secure-supply-chain', mockup: true })
    expect(supplyTabs.find((t) => t.isActive)?.href).toBe('/secure/supply-chain')

    const settingsTabs = resolveSubTabs({ page: 'settings' })
    expect(settingsTabs.map((t) => ({ label: t.label, href: t.href, isMockup: Boolean(t.isMockup), isActive: t.isActive }))).toEqual([
      { label: 'Settings & Integrations', href: '/settings', isMockup: false, isActive: true },
      { label: 'Billing & Usage', href: '/settings/billing', isMockup: true, isActive: false },
    ])

    const billingTabs = resolveSubTabs({ page: 'settings-billing', mockup: true })
    expect(billingTabs.find((t) => t.isActive)?.href).toBe('/settings/billing')

    expect(resolveSubTabs({ page: 'review' })).toEqual([])
    expect(resolveSubTabs({ page: 'workspace' })).toEqual([])
  })

  it('returns distinct titles and real CTAs for every live and mockup app shell route', () => {
    const liveRoutes = [
      routeForPath('/review'),
      routeForPath('/dashboard'),
      routeForPath('/verify'),
      routeForPath('/secure'),
      routeForPath('/workspace'),
      routeForPath('/missed-findings'),
      routeForPath('/settings'),
    ]

    for (const route of liveRoutes) {
      const meta = pageMetaForRoute(route)
      expect(meta.title.length).toBeGreaterThan(0)
      expect(meta.documentTitle).toContain('Veriforge')
      expect(meta.isMockup).toBeUndefined()
      if (meta.ctaHref && !meta.ctaExternal) {
        const ctaRoute = routeForPath(meta.ctaHref)
        expect(ctaRoute.page).not.toBe('landing')
      }
    }

    for (const pageId of MOCKUP_PAGE_IDS) {
      const meta = pageMetaForRoute({ page: pageId, mockup: true })
      expect(meta.isMockup).toBe(true)
      expect(meta.documentTitle).toContain('Mockup')
      expect(meta.ctaHref).toBeDefined()
      expect(routeForPath(meta.ctaHref!).page).not.toBe('landing')
    }

    const settingsMeta = pageMetaForRoute(routeForPath('/settings'))
    expect(settingsMeta.ctaExternal).toBe(true)
    expect(settingsMeta.ctaHref).toBe(GITHUB_APP_INSTALL_URL)
  })

  it('exposes real Docs, Pricing, and Eval links in sidebar resources', () => {
    expect(SHELL_RESOURCE_LINKS.map((l) => l.href)).toEqual(['/docs', '/pricing', '/eval'])
    for (const link of SHELL_RESOURCE_LINKS) {
      const route = routeForPath(link.href)
      expect(['docs', 'pricing', 'eval']).toContain(route.page)
    }
  })

  it('builds and filters Ctrl+K command palette items including live, mockup, resources, and sidebar toggle', () => {
    const items = buildCommandPaletteItems(false)
    expect(items.some((item) => item.href === '/review' && !item.isMockup)).toBe(true)
    expect(items.some((item) => item.href === '/triage' && item.isMockup)).toBe(true)
    expect(items.some((item) => item.href === '/secure/attack-surface' && item.isMockup)).toBe(true)
    expect(items.some((item) => item.href === '/secure/supply-chain' && item.isMockup)).toBe(true)
    expect(items.some((item) => item.href === '/settings/billing' && item.isMockup)).toBe(true)
    expect(items.some((item) => item.href === '/docs')).toBe(true)
    expect(items.some((item) => item.href === '/eval')).toBe(true)
    expect(items.some((item) => item.href === '/pricing')).toBe(true)
    expect(items.some((item) => item.action === 'toggle-sidebar' && item.label === 'Collapse Sidebar')).toBe(true)

    const collapsedItems = buildCommandPaletteItems(true)
    expect(collapsedItems.some((item) => item.action === 'toggle-sidebar' && item.label === 'Expand Sidebar')).toBe(true)

    const mockupMatches = filterCommandPaletteItems(items, 'mockup')
    expect(mockupMatches.length).toBe(8)
    expect(mockupMatches.every((item) => item.isMockup === true)).toBe(true)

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
})
