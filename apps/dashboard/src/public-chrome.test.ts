import { describe, expect, it } from 'vitest'
import { routeForPath } from './landing'
import { isPublicNavActive, PUBLIC_FOOTER_COLUMNS, PUBLIC_NAV_ITEMS } from './public-chrome'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL, NPM_PACKAGE_URLS, SIERA_LABS_URL } from './site-config'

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
