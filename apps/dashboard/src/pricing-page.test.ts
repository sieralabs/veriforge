import { describe, expect, it } from 'vitest'
import { routeForPath } from './landing'
import { PRICING_COMPARISON_ROWS, PRICING_FAQS, PRICING_TIERS } from './pricing-page'


describe('pricing-page data and commercial tier guarantees', () => {
  it('exposes three stack-aligned SaaS tiers (Free $0, Pro $15, Team $49) with Sign Up CTAs', () => {
    expect(PRICING_TIERS.length).toBe(3)
    expect(PRICING_TIERS.map((tier) => tier.price)).toEqual(['$0', '$15', '$49'])
    expect(PRICING_TIERS.map((tier) => tier.ctaLabel)).toEqual([
      'Sign Up Free →',
      'Sign Up for Pro →',
      'Sign Up for Team →',
    ])
    for (const tier of PRICING_TIERS) {
      expect(tier.bullets.length).toBeGreaterThanOrEqual(5)
      if (tier.ctaExternal) {
        expect(tier.ctaHref).toMatch(/^https:\/\//)
      }
    }

    const hrefs = PRICING_TIERS.map((tier) => tier.ctaHref)
    expect(hrefs).toEqual(['/signup?plan=free', '/signup?plan=pro', '/signup?plan=team'])
    expect(routeForPath('/signup')).toEqual({ page: 'signup' })
    expect(routeForPath('/login')).toEqual({ page: 'login' })
    expect(routeForPath('/review')).toEqual({ page: 'review' })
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

  it('includes honest FAQ disclosure about Early Access billing mockup status', () => {
    expect(PRICING_FAQS.length).toBeGreaterThanOrEqual(5)
    const firstAnswer = PRICING_FAQS[0]?.answer ?? ''
    expect(firstAnswer).toContain('$0')
    expect(firstAnswer).toContain('$15')
    expect(firstAnswer).toContain('/settings/billing')
  })
})
