import { describe, expect, it } from 'vitest'
import { validateCodingPath } from './coding-agent'
import { parsePackageJsonManifest, scanRuntimeRisks } from './workspace-security'
import {
  buildAuditFixPrompt,
  defaultTabForFocus,
  filterFindingsBySource,
  FINDING_SOURCE_FILTERS,
  normalizeSourceBucket,
  QUICK_START_CARDS,
  STARTER_SNIPPETS,
  WORKBENCH_TABS,
} from './workspace-workbench'

describe('workspace-workbench', () => {
  it('maps focus routes to the expected initial workbench tab', () => {
    expect(defaultTabForFocus('all')).toBe('agent')
    expect(defaultTabForFocus('verify')).toBe('verify')
    expect(defaultTabForFocus('secure')).toBe('secure')
  })

  it('defines valid tabs, quick-start cards, and source filters with no duplicates', () => {
    const tabIds = new Set(WORKBENCH_TABS.map((tab) => tab.id))
    expect(tabIds.size).toBe(WORKBENCH_TABS.length)
    expect(tabIds.has('agent')).toBe(true)
    expect(tabIds.has('verify')).toBe(true)
    expect(tabIds.has('secure')).toBe(true)

    const cardIds = new Set<string>()
    for (const card of QUICK_START_CARDS) {
      expect(cardIds.has(card.id)).toBe(false)
      cardIds.add(card.id)
      expect(tabIds.has(card.targetTab)).toBe(true)
    }

    expect(FINDING_SOURCE_FILTERS.map((f) => f.id)).toEqual([
      'all',
      'review-core',
      'dependency',
      'runtime',
    ])
  })

  it('filters findings cleanly by source bucket', () => {
    const items = [
      { id: '1', source: 'review-core' },
      { id: '2', source: 'dependency' },
      { id: '3', source: 'runtime' },
      { id: '4' },
    ]
    expect(normalizeSourceBucket(undefined)).toBe('review-core')
    expect(filterFindingsBySource(items, 'all')).toHaveLength(4)
    expect(filterFindingsBySource(items, 'review-core').map((i) => i.id)).toEqual(['1', '4'])
    expect(filterFindingsBySource(items, 'dependency').map((i) => i.id)).toEqual(['2'])
    expect(filterFindingsBySource(items, 'runtime').map((i) => i.id)).toEqual(['3'])
  })

  it('builds a concise coding agent fix prompt from real findings', () => {
    const emptyPrompt = buildAuditFixPrompt('handler.js', [])
    expect(emptyPrompt).toContain('handler.js')

    const populated = buildAuditFixPrompt('handler.js', [
      { severity: 'high', title: 'Command injection', line: 4, remediation: 'Use execFileSync with argument array.' },
      { severity: 'medium', title: 'Missing timeout', line: 4 },
    ])
    expect(populated).toContain('handler.js')
    expect(populated).toContain('[HIGH] Command injection (line 4)')
    expect(populated).toContain('Use execFileSync with argument array.')
    expect(populated).toContain('[MEDIUM] Missing timeout (line 4)')
  })

  it('starter snippets are valid inputs for real Veriforge engines', () => {
    expect(validateCodingPath(STARTER_SNIPPETS.pythonSandbox.path)).toBe('main.py')

    const parsedManifest = parsePackageJsonManifest(STARTER_SNIPPETS.dependencyManifest.content)
    expect(parsedManifest.dependencies.length).toBeGreaterThanOrEqual(2)

    const runtimeResult = scanRuntimeRisks({
      mode: 'code',
      filename: STARTER_SNIPPETS.securityAuditCode.filename,
      text: STARTER_SNIPPETS.securityAuditCode.content,
    })
    expect(runtimeResult.findings.some((f) => f.ruleId === 'command-injection')).toBe(true)
  })
})
