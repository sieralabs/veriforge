import { describe, expect, it } from 'vitest'
import {
  DOCS_API_ENDPOINTS,
  DOCS_ARCHITECTURE_ROWS,
  DOCS_FAQS,
  DOCS_LIMITATIONS,
  DOCS_NAV_GROUPS,
  DOCS_RUNTIME_RULES,
  DOCS_SECTION_IDS,
  filterDocsNavGroups,
  resolveDocsSectionSlug,
} from './docs-page'

describe('docs-page structure, filtering, and verified Veriforge facts', () => {
  it('defines 10 uniquely numbered sections across 4 navigation groups', () => {
    expect(DOCS_NAV_GROUPS.length).toBe(4)
    expect(DOCS_SECTION_IDS.length).toBe(10)
    expect(new Set(DOCS_SECTION_IDS).size).toBe(10)

    const nums = DOCS_NAV_GROUPS.flatMap((g) => g.items.map((i) => i.num))
    expect(nums).toEqual(['01', '02', '03', '04', '05', '06', '07', '08', '09', '10'])
  })

  it('resolves exact section IDs and friendly subpath aliases', () => {
    expect(resolveDocsSectionSlug('api-reference')).toBe('api-reference')
    expect(resolveDocsSectionSlug('/api/')).toBe('api-reference')
    expect(resolveDocsSectionSlug('quickstart')).toBe('getting-started')
    expect(resolveDocsSectionSlug('cli')).toBe('cli-sdk-mcp')
    expect(resolveDocsSectionSlug('sandbox')).toBe('workspace-security')
    expect(resolveDocsSectionSlug('limitations')).toBe('limitations')
    expect(resolveDocsSectionSlug('unknown-section')).toBeUndefined()
    expect(resolveDocsSectionSlug('toString')).toBeUndefined()
    expect(resolveDocsSectionSlug('constructor')).toBeUndefined()
    expect(resolveDocsSectionSlug('__proto__')).toBeUndefined()
  })

  it('filters sidebar sections by label, number, and keywords', () => {
    expect(filterDocsNavGroups('').length).toBe(DOCS_NAV_GROUPS.length)
    const osvMatches = filterDocsNavGroups('osv')
    expect(osvMatches.flatMap((g) => g.items.map((i) => i.id))).toEqual(['workspace-security'])
    const bugBankMatches = filterDocsNavGroups('bug bank')
    expect(bugBankMatches.flatMap((g) => g.items.map((i) => i.id))).toEqual([
      'how-review-works',
      'limitations',
    ])
    expect(filterDocsNavGroups('zzzz-no-match')).toEqual([])
  })

  it('documents all 5 real services, 9 runtime security rules, real API endpoints, and honest limitations', () => {
    expect(DOCS_ARCHITECTURE_ROWS.length).toBe(5)
    expect(DOCS_RUNTIME_RULES.length).toBe(9)
    expect(DOCS_API_ENDPOINTS.some((e) => e.path === '/v1/open/reviews')).toBe(true)
    expect(DOCS_API_ENDPOINTS.some((e) => e.path === '/v1/open/coding/run')).toBe(true)
    expect(DOCS_API_ENDPOINTS.some((e) => e.path === '/v1/webhooks/github-app')).toBe(true)
    expect(DOCS_LIMITATIONS.length).toBeGreaterThanOrEqual(6)
    expect(DOCS_FAQS.length).toBeGreaterThanOrEqual(6)

    const limText = JSON.stringify(DOCS_LIMITATIONS)
    expect(limText).toContain('362 seed entries (2 adjudicated Markdown + 360 promoted public PR-review patterns')
    expect(limText).toContain('384-dimensional HashedNGramEmbedder')
    expect(limText).toContain('allow_internet_access=False')

    const faqText = JSON.stringify(DOCS_FAQS)
    expect(faqText).toContain('.veriforge.yml')
    expect(faqText).toContain('2,000,000')
  })
})
