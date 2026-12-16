import { describe, expect, it } from 'vitest'
import { formatAnimatedNumber, prefersReducedMotion } from './motion'

describe('motion utilities', () => {
  it('formats animated numbers with locale separators and affixes', () => {
    expect(formatAnimatedNumber(2000000)).toBe('2,000,000')
    expect(formatAnimatedNumber(30, '', '/hr')).toBe('30/hr')
    expect(formatAnimatedNumber(0, '$')).toBe('$0')
    expect(formatAnimatedNumber(49.6)).toBe('50')
  })

  it('returns false for prefersReducedMotion in headless Node environment', () => {
    expect(prefersReducedMotion()).toBe(false)
  })
})
