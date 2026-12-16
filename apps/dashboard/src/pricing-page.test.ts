import { describe, expect, it } from 'vitest'
import { routeForPath } from './landing'
import { PRICING_COMPARISON_ROWS, PRICING_FAQS, PRICING_TIERS } from './pricing-page'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL, PRICING_FACTS } from './site-config'

describe('pricing-page data and honesty guarantees', () => {
  it('exposes three honest $0 access modes backed by real CTAs', () => {
    expect(PRICING_TIERS.length).toBe(3)
    for (const tier of PRICING_TIERS) {
      expect(tier.price).toBe(PRICING_FACTS.priceLabel)
      expect(tier.bullets.length).toBeGreaterThanOrEqual(5)
      if (tier.ctaExternal) {
        expect(tier.ctaHref).toMatch(/^https:\/\//)
      } else {
        const route = routeForPath(tier.ctaHref)
        expect(route.page === 'landing' && route.notFound).toBe(false)
      }
      if (tier.secondaryCtaHref) {
        const route = routeForPath(tier.secondaryCtaHref)
        expect(route.page === 'landing' && route.notFound).toBe(false)
      }
    }

    const hrefs = PRICING_TIERS.map((tier) => tier.ctaHref)
    expect(hrefs).toContain('/review')
    expect(hrefs).toContain(GITHUB_APP_INSTALL_URL)
    expect(hrefs).toContain(GITHUB_REPO_URL)
  })

  it('keeps comparison table aligned with verified backend limits', () => {
    expect(PRICING_COMPARISON_ROWS.length).toBeGreaterThanOrEqual(8)
    const joined = JSON.stringify(PRICING_COMPARISON_ROWS)
    expect(joined).toContain('30 req / hr / IP')
    expect(joined).toContain('20 reviews / hr / installation')
    expect(joined).toContain('2,000,000 chars')
    expect(joined).toContain('50 files')
    expect(joined).toContain('20 chunks')
    expect(joined).toContain('10s cap')
  })

  it('includes honest FAQ items stating no paid plan or checkout exists today', () => {
    expect(PRICING_FAQS.length).toBeGreaterThanOrEqual(5)
    const firstAnswer = PRICING_FAQS[0]?.answer ?? ''
    expect(firstAnswer).toContain('no paid plan')
    expect(firstAnswer).toContain('$0')
  })
})
