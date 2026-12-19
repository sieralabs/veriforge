import { describe, expect, it } from 'vitest'
import {
  formatBankCount,
  provenanceLabel,
  topCategories,
  type BankAggregate,
} from './bank-stats'

const sec: BankAggregate = {
  bank: 'security',
  total: 620,
  by_category: { injection: 76, auth: 81, xss: 32 },
  by_author_kind: { human: 620 },
  by_source_type: { ghsa: 616, 'review-comment': 4 },
  indexed: 620,
  index_total: 620,
  coverage: '620/620',
  wave_count: 13,
  available: true,
}

describe('bank stats helpers', () => {
  it('comma-formats counts', () => {
    expect(formatBankCount(6194)).toBe('6,194')
    expect(formatBankCount(620)).toBe('620')
  })

  it('sorts categories by count desc', () => {
    expect(topCategories(sec, 2)).toEqual([
      ['auth', 81],
      ['injection', 76],
    ])
  })

  it('labels provenance', () => {
    expect(provenanceLabel(sec)).toBe('620 human')
    expect(
      provenanceLabel({ ...sec, by_author_kind: { human: 100, bot: 23 } }),
    ).toBe('100 human · 23 bot')
  })
})
