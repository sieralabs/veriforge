import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const DASHBOARD_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..')

function readDashboardText(relativePath: string): string {
  return readFileSync(resolve(DASHBOARD_ROOT, relativePath), 'utf-8')
}

function getMetaContent(html: string, attrName: 'name' | 'property', key: string): string | null {
  const metaTags = html.match(/<meta\b[^>]*>/gi) ?? []
  const keyPattern = new RegExp(`\\b${attrName}\\s*=\\s*"${key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}"`, 'i')
  for (const tag of metaTags) {
    if (!keyPattern.test(tag)) continue
    const contentMatch = tag.match(/\bcontent\s*=\s*"([^"]*)"/i)
    if (contentMatch) return contentMatch[1]
  }
  return null
}

describe('SEO, OpenGraph, crawler, and social preview assets', () => {
  const EXPECTED_TITLE = 'Veriforge — AI Code Review That Proves Every Finding'
  const EXPECTED_DESC =
    'Veriforge reviews every pull request, verifies every alert against your real code, and learns from every bug your team catches. Start free in seconds.'
  const CANONICAL_URL = 'https://veriforge.sieralabs.com/'
  const OG_IMAGE_URL = 'https://veriforge.sieralabs.com/og-image.png'

  it('includes canonical, OpenGraph, Twitter Card, and JSON-LD metadata in index.html', () => {
    const html = readDashboardText('index.html')

    const titleMatch = html.match(/<title>([^<]+)<\/title>/i)
    expect(titleMatch?.[1]?.trim()).toBe(EXPECTED_TITLE)
    expect(getMetaContent(html, 'name', 'description')).toBe(EXPECTED_DESC)

    expect(html).toMatch(/<link\s+rel="canonical"\s+href="https:\/\/veriforge\.sieralabs\.com\/"\s*\/>/i)

    expect(getMetaContent(html, 'property', 'og:type')).toBe('website')
    expect(getMetaContent(html, 'property', 'og:site_name')).toBe('Veriforge')
    expect(getMetaContent(html, 'property', 'og:url')).toBe(CANONICAL_URL)
    expect(getMetaContent(html, 'property', 'og:title')).toBe(EXPECTED_TITLE)
    expect(getMetaContent(html, 'property', 'og:description')).toBe(EXPECTED_DESC)
    expect(getMetaContent(html, 'property', 'og:image')).toBe(OG_IMAGE_URL)
    expect(getMetaContent(html, 'property', 'og:image:width')).toBe('1200')
    expect(getMetaContent(html, 'property', 'og:image:height')).toBe('630')
    expect(getMetaContent(html, 'property', 'og:image:alt')).toBeTruthy()

    expect(getMetaContent(html, 'name', 'twitter:card')).toBe('summary_large_image')
    expect(getMetaContent(html, 'name', 'twitter:title')).toBe(EXPECTED_TITLE)
    expect(getMetaContent(html, 'name', 'twitter:description')).toBe(EXPECTED_DESC)
    expect(getMetaContent(html, 'name', 'twitter:image')).toBe(OG_IMAGE_URL)

    const ldMatch = html.match(/<script\s+type="application\/ld\+json">([\s\S]*?)<\/script>/i)
    expect(ldMatch?.[1]).toBeTruthy()

    const schema = JSON.parse(ldMatch![1]) as {
      '@context'?: string
      '@type'?: string
      name?: string
      url?: string
      description?: string
      applicationCategory?: string
      offers?: { '@type'?: string; price?: string; priceCurrency?: string }
    }
    expect(schema['@context']).toBe('https://schema.org')
    expect(schema['@type']).toBe('SoftwareApplication')
    expect(schema.name).toBe('Veriforge')
    expect(schema.url).toBe(CANONICAL_URL)
    expect(schema.description).toBe(EXPECTED_DESC)
    expect(schema.applicationCategory).toBe('DeveloperApplication')
    expect(schema.offers?.['@type']).toBe('Offer')
    expect(schema.offers?.price).toBe('0')
    expect(schema.offers?.priceCurrency).toBe('USD')
  })

  it('publishes robots.txt allowing public pages, blocking private routes, and referencing sitemap.xml', () => {
    const robots = readDashboardText('public/robots.txt')
    const lines = robots
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean)

    expect(lines).toContain('User-agent: *')

    for (const route of ['/', '/pricing', '/docs', '/review', '/verify', '/secure', '/workspace']) {
      expect(lines).toContain(`Allow: ${route}`)
    }

    for (const route of [
      '/dashboard',
      '/triage',
      '/automations',
      '/slack',
      '/analytics',
      '/scopes',
      '/settings',
      '/v1/',
    ]) {
      expect(lines).toContain(`Disallow: ${route}`)
    }

    expect(lines).toContain('Sitemap: https://veriforge.sieralabs.com/sitemap.xml')
  })

  it('publishes a valid sitemap.xml containing public Veriforge URLs and excluding private routes', () => {
    const sitemap = readDashboardText('public/sitemap.xml')

    expect(sitemap.startsWith('<?xml version="1.0" encoding="UTF-8"?>')).toBe(true)
    expect(sitemap).toContain('<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">')
    expect(sitemap.trim().endsWith('</urlset>')).toBe(true)

    const urlBlocks = sitemap.match(/<url>[\s\S]*?<\/url>/g) ?? []
    expect(urlBlocks.length).toBeGreaterThanOrEqual(7)

    const locs: string[] = []
    for (const block of urlBlocks) {
      const locMatch = block.match(/<loc>(https:\/\/veriforge\.sieralabs\.com[^<]*)<\/loc>/)
      expect(locMatch?.[1]).toBeTruthy()
      locs.push(locMatch![1])

      const priorityMatch = block.match(/<priority>(\d(?:\.\d+)?)<\/priority>/)
      expect(priorityMatch?.[1]).toBeTruthy()
      const priority = Number(priorityMatch![1])
      expect(priority).toBeGreaterThanOrEqual(0)
      expect(priority).toBeLessThanOrEqual(1)
    }

    for (const expectedLoc of [
      'https://veriforge.sieralabs.com/',
      'https://veriforge.sieralabs.com/pricing',
      'https://veriforge.sieralabs.com/docs',
      'https://veriforge.sieralabs.com/review',
      'https://veriforge.sieralabs.com/verify',
      'https://veriforge.sieralabs.com/secure',
      'https://veriforge.sieralabs.com/workspace',
    ]) {
      expect(locs).toContain(expectedLoc)
    }

    for (const forbidden of [
      '/dashboard',
      '/triage',
      '/automations',
      '/slack',
      '/analytics',
      '/scopes',
      '/settings',
      '/v1/',
    ]) {
      expect(locs.some((loc) => loc.includes(forbidden))).toBe(false)
    }
  })

  it('ships a valid 1200x630 PNG social preview card under 180 KB', () => {
    const png = readFileSync(resolve(DASHBOARD_ROOT, 'public/og-image.png'))

    expect(png.byteLength).toBeGreaterThan(1_000)
    expect(png.byteLength).toBeLessThan(180_000)

    // PNG 8-byte signature: 89 50 4E 47 0D 0A 1A 0A
    expect(Array.from(png.subarray(0, 8))).toEqual([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])

    // IHDR chunk immediately follows the signature (length=13 at 8..12, type="IHDR" at 12..16)
    expect(png.readUInt32BE(8)).toBe(13)
    expect(png.subarray(12, 16).toString('ascii')).toBe('IHDR')
    expect(png.readUInt32BE(16)).toBe(1200)
    expect(png.readUInt32BE(20)).toBe(630)
  })

  it('configures nginx.conf to serve robots.txt, sitemap.xml, and og-image.png directly with MIME types and cache headers', () => {
    const nginx = readDashboardText('nginx.conf')

    const expectedBlocks = [
      { path: '/robots.txt', mime: 'text/plain' },
      { path: '/sitemap.xml', mime: 'application/xml' },
      { path: '/og-image.png', mime: 'image/png' },
    ] as const

    for (const { path, mime } of expectedBlocks) {
      const escaped = path.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
      const blockMatch = nginx.match(new RegExp(`location\\s*=\\s*${escaped}\\s*\\{([\\s\\S]*?)\\n\\s*\\}`, 'm'))
      expect(blockMatch?.[1], `missing exact location block for ${path}`).toBeTruthy()
      const block = blockMatch![1]
      expect(block).toContain(mime)
      expect(block).toContain('Cache-Control')
      expect(block).toContain('try_files $uri =404;')
      expect(block).not.toContain('/index.html')
    }
  })
})
