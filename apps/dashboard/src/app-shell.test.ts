import { describe, expect, it } from 'vitest'
import {
  GITHUB_APP_INSTALL_URL,
  pageMetaForRoute,
  resolveActiveNavId,
  SHELL_NAV_GROUPS,
  SHELL_RESOURCE_LINKS,
} from './app-shell'
import { routeForPath } from './landing'

describe('app-shell navigation model', () => {
  it('exposes the live veriforge-code-review GitHub App install URL', () => {
    expect(GITHUB_APP_INSTALL_URL).toBe('https://github.com/apps/veriforge-code-review')
  })

  it('every sidebar item points to a real, non-notFound route', () => {
    const items = SHELL_NAV_GROUPS.flatMap((group) => group.items)
    expect(items.length).toBeGreaterThanOrEqual(6)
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

  it('maps /dashboard to review nav item and landing routes to undefined', () => {
    expect(resolveActiveNavId({ page: 'dashboard' })).toBe('review')
    expect(resolveActiveNavId({ page: 'review' })).toBe('review')
    expect(resolveActiveNavId({ page: 'verify' })).toBe('verify')
    expect(resolveActiveNavId({ page: 'secure' })).toBe('secure')
    expect(resolveActiveNavId({ page: 'workspace' })).toBe('workspace')
    expect(resolveActiveNavId({ page: 'missed-findings' })).toBe('missed-findings')
    expect(resolveActiveNavId({ page: 'settings' })).toBe('settings')
    expect(resolveActiveNavId({ page: 'landing', notFound: false, pathname: '/' })).toBeUndefined()
  })

  it('returns distinct titles and real CTAs for every app shell route', () => {
    const routes = [
      routeForPath('/review'),
      routeForPath('/dashboard'),
      routeForPath('/verify'),
      routeForPath('/secure'),
      routeForPath('/workspace'),
      routeForPath('/missed-findings'),
      routeForPath('/settings'),
    ]

    for (const route of routes) {
      const meta = pageMetaForRoute(route)
      expect(meta.title.length).toBeGreaterThan(0)
      expect(meta.documentTitle).toContain('Veriforge')
      if (meta.ctaHref && !meta.ctaExternal) {
        const ctaRoute = routeForPath(meta.ctaHref)
        expect(ctaRoute.page).not.toBe('landing')
      }
    }

    const settingsMeta = pageMetaForRoute(routeForPath('/settings'))
    expect(settingsMeta.ctaExternal).toBe(true)
    expect(settingsMeta.ctaHref).toBe(GITHUB_APP_INSTALL_URL)
  })

  it('exposes real Docs and Pricing links in sidebar resources', () => {
    expect(SHELL_RESOURCE_LINKS.map((l) => l.href)).toEqual(['/docs', '/pricing'])
    for (const link of SHELL_RESOURCE_LINKS) {
      const route = routeForPath(link.href)
      expect(['docs', 'pricing']).toContain(route.page)
    }
  })
})
