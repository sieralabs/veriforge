import { describe, expect, it } from 'vitest'
import {
  categoriesWithRemainder,
  formatAcceptanceRate,
  formatBankCount,
  isValidOutcomeBankAggregate,
  outcomeDispositionRows,
  provenanceLabel,
  sourceLabel,
  topBreakdownEntries,
  topCategories,
  type BankAggregate,
  type OutcomeBankAggregate,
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
    expect(
      provenanceLabel({ ...sec, by_author_kind: { unknown: 6194 } }),
    ).toBe('6,194 author not recorded')
  })

  it('category rows reconcile to total with remainder', () => {
    const rows = categoriesWithRemainder(sec, 2)
    expect(rows).toEqual([
      ['auth', 81],
      ['injection', 76],
      ['other categories', 463],
    ])
    expect(rows.reduce((s, [, n]) => s + n, 0)).toBe(sec.total)
  })

  it('labels sources', () => {
    expect(sourceLabel(sec)).toBe('616 GHSA advisories · 4 review comments')
    expect(
      sourceLabel({
        ...sec,
        by_source_type: {
          'public-github-pr-review-comment': 6133,
          'veriforge-bug-report': 59,
          'adjudicated-missed-finding-review': 2,
        },
      }),
    ).toBe('6,133 GitHub PR reviews · 59 bug reports · 2 missed-finding reviews')
  })

  it('formats Outcome Bank acceptance rate and top breakdowns', () => {
    const out: OutcomeBankAggregate = {
      bank: 'outcome',
      available: true,
      total: 45,
      decided_total: 45,
      acceptance_rate: 0.8444,
      by_outcome: { accepted: 0, fixed: 38, rejected: 0, false_positive: 7, ignored: 0 },
      by_category: { security: 13, 'api-contract': 12, 'data-integrity': 9, 'error-handling': 8 },
      by_language: { TypeScript: 23, Go: 18, Python: 4 },
      by_source: { seed_dogfood: 45 },
      weighted_patterns: 0,
      weights_enabled: false,
    }
    expect(formatAcceptanceRate(out)).toBe('84.4%')
    expect(formatAcceptanceRate({ ...out, decided_total: 0, acceptance_rate: 0 })).toBe('—')
    expect(formatAcceptanceRate({ ...out, acceptance_rate: Number.NaN })).toBe('—')
    expect(isValidOutcomeBankAggregate(out)).toBe(true)
    expect(isValidOutcomeBankAggregate({ total: 5 })).toBe(false)
    expect(isValidOutcomeBankAggregate({ ...out, by_outcome: null })).toBe(false)
    // Zero dispositions are hidden; nonzero ones appear in fixed order.
    expect(outcomeDispositionRows(out)).toEqual([
      ['Fixed', '38'],
      ['False positive', '7'],
    ])
    expect(
      outcomeDispositionRows({
        ...out,
        by_outcome: { accepted: 2, fixed: 38, rejected: 1, false_positive: 7, ignored: 3 },
      }),
    ).toEqual([
      ['Fixed', '38'],
      ['Accepted', '2'],
      ['False positive', '7'],
      ['Rejected', '1'],
      ['Ignored', '3'],
    ])
    expect(topBreakdownEntries(out.by_language, 2)).toEqual([
      ['TypeScript', 23],
      ['Go', 18],
    ])
  })
})
