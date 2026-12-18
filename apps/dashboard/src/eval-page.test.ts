import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import evalResultsRaw from './eval-results.json?raw'
import {
  buildEvalHeadlineStats,
  buildFullN58TableRows,
  buildRetrievalUpgradeTableRows,
  buildRound4TableRows,
  computeStrictPrecision,
  EVAL_RESULTS,
  formatCount,
  formatLatencyPairMs,
  formatPercent,
  formatRatio,
  formatRound4Note,
  formatUsdPerReview,
} from './eval-page'
import { routeForPath } from './landing'
import { isPublicNavActive, PUBLIC_FOOTER_COLUMNS, PUBLIC_NAV_ITEMS } from './public-chrome'

describe('eval-results.json verified snapshot and invariants', () => {
  it('contains no held-out entry identifiers (no vb- substring)', () => {
    expect(evalResultsRaw.toLowerCase()).not.toContain('vb-')
    expect(JSON.stringify(EVAL_RESULTS).toLowerCase()).not.toContain('vb-')
  })

  it('records dated snapshot metadata without claiming live updates', () => {
    expect(EVAL_RESULTS.snapshot.dated_snapshot).toBe(true)
    expect(EVAL_RESULTS.snapshot.live_updating).toBe(false)
    expect(EVAL_RESULTS.snapshot.audit_date_label).toBe('16 Dec 2026 (UTC)')
    expect(EVAL_RESULTS.snapshot.model).toBe('muse-ember-1.1')
    expect(EVAL_RESULTS.snapshot.commit).toBe('e2ad6f2')
    expect(EVAL_RESULTS.snapshot.pr_range).toBe('PRs #100-#102')
    expect(EVAL_RESULTS.snapshot.temperature).toBe(0)
  })

  it('matches verified PR #92 first-catch recall figures and derived percentages', () => {
    const { pr92_first_catch: pr92 } = EVAL_RESULTS
    expect(pr92.pr_number).toBe(92)
    expect(pr92.total_findings).toBe(6)
    expect(pr92.bug_bank_enabled_for_first_catch).toBe(false)
    expect(pr92.runs).toHaveLength(4)

    const byId = new Map(pr92.runs.map((run) => [run.id, run]))
    const before = byId.get('before')!
    const rawDiff = byId.get('after-raw-diff')!
    const cli = byId.get('after-cli-context')!
    const live = byId.get('live-prod-retest')!

    expect(formatRatio(before.caught, before.total)).toBe('0/6')
    expect(formatPercent(before.caught, before.total)).toBe('0%')

    expect(formatRatio(rawDiff.caught, rawDiff.total)).toBe('5/6')
    expect(formatPercent(rawDiff.caught, rawDiff.total)).toBe('83.3%')

    expect(formatRatio(cli.caught, cli.total)).toBe('6/6')
    expect(formatPercent(cli.caught, cli.total)).toBe('100%')
    expect(cli.citations_verified).toBe(17)
    expect(cli.citations_dropped).toBe(0)

    expect(formatRatio(live.caught, live.total)).toBe('6/6')
    expect(formatPercent(live.caught, live.total)).toBe('100%')
    expect(live.bug_bank_hints_injected).toBe(0)
  })

  it('matches verified stratified n=12 held-out replay figures including both after runs', () => {
    const { held_out_replay: replay } = EVAL_RESULTS
    expect(replay.sample_size).toBe(12)
    expect(replay.bug_bank_enabled).toBe(false)
    expect(replay.temperature).toBe(0)

    const langTotal = replay.per_language.reduce((sum, item) => sum + item.count, 0)
    expect(langTotal).toBe(12)
    expect(replay.per_language).toEqual([
      { language: 'Go', count: 3 },
      { language: 'TypeScript', count: 3 },
      { language: 'Python', count: 3 },
      { language: 'Rust', count: 3 },
    ])

    const byId = new Map(replay.runs.map((run) => [run.id, run]))
    const before = byId.get('before')!
    const run1 = byId.get('after-run-1')!
    const run2 = byId.get('after-run-2')!

    expect(formatRatio(before.caught, before.total)).toBe('7/12')
    expect(formatPercent(before.caught, before.total)).toBe('58.3%')

    expect(formatRatio(run1.caught, run1.total)).toBe('10/12')
    expect(formatPercent(run1.caught, run1.total)).toBe('83.3%')

    expect(formatRatio(run2.caught, run2.total)).toBe('8/12')
    expect(formatPercent(run2.caught, run2.total)).toBe('66.7%')
    expect(run2.regressions_on_before_caught).toBe(0)
  })

  it('matches verified ts-round4 held-out and Round 4 per-language fixture sets', () => {
    const { ts_round4_held_out: ts, round4_fixtures: round4 } = EVAL_RESULTS
    expect(ts.planted_bugs).toBe(8)
    expect(ts.clean_traps).toBe(6)
    expect(ts.bug_bank_enabled).toBe(false)

    const byId = new Map(ts.runs.map((run) => [run.id, run]))
    const before = byId.get('before')!
    const run1 = byId.get('after-run-1')!
    const run2 = byId.get('after-run-2')!

    expect(before).toMatchObject({ bugs_caught: 8, bugs_total: 8, traps_clean: 6, traps_total: 6, false_positives: 0 })
    expect(run1).toMatchObject({ bugs_caught: 8, bugs_total: 8, traps_clean: 6, traps_total: 6, false_positives: 0 })
    expect(run2).toMatchObject({
      bugs_caught: 8,
      bugs_total: 8,
      traps_clean: 5,
      traps_total: 6,
      false_positives: 1,
      low_false_positives: 1,
      medium_plus_false_positives: 0,
    })

    const run2Precision = computeStrictPrecision(run2.bugs_caught, run2.false_positives)
    expect(run2Precision).toEqual({ numerator: 8, denominator: 9, percent: '88.9%' })

    const langs = new Map(round4.languages.map((item) => [item.language, item]))
    expect(langs.get('TypeScript')).toMatchObject({
      bugs_caught_strict: 8,
      bugs_caught_best_evidence: 8,
      bugs_total: 8,
      traps_clean: 6,
      traps_total: 6,
    })
    expect(langs.get('Go')).toMatchObject({
      bugs_caught_strict: 8,
      bugs_caught_best_evidence: 8,
      bugs_total: 8,
      traps_clean: 6,
      traps_total: 6,
    })
    expect(langs.get('Rust')).toMatchObject({
      bugs_caught_strict: 7,
      bugs_caught_best_evidence: 8,
      bugs_total: 8,
      traps_clean: 6,
      traps_total: 6,
    })
  })

  it('matches aggregate dataset and production bug bank counts with strict split', () => {
    const { measurement_dataset: ds, production_bug_bank: bank } = EVAL_RESULTS.dataset_counts
    expect(ds.total_entries).toBe(64)
    expect(ds.confirmed).toBe(58)
    expect(ds.candidate).toBe(6)
    expect(ds.confirmed + ds.candidate).toBe(ds.total_entries)
    expect(ds.injected_into_prompts).toBe(false)
    expect(ds.contents_published).toBe(false)

    const langSum = ds.by_language.reduce((sum, item) => sum + item.count, 0)
    expect(langSum).toBe(64)
    expect(ds.by_language).toEqual([
      { language: 'Go', count: 23 },
      { language: 'TypeScript', count: 21 },
      { language: 'Rust', count: 10 },
      { language: 'Python', count: 10 },
    ])

    expect(bank.indexed_entries).toBe(5073)
    expect(bank.embedded_seed).toBe(5073)
    expect(bank.promoted_public_pr_review).toBe(5012)
    expect(bank.adjudicated_pr92_misses).toBe(0)
    expect(bank.embedded_seed - bank.promoted_public_pr_review).toBe(61)
    expect(bank.embedded_seed + bank.adjudicated_pr92_misses).toBe(bank.indexed_entries)
    expect(bank.max_hints_injected_per_review).toBe(5)
  })

  it('derives headline stat cards directly from JSON numbers without wrapping primary stats', () => {
    const stats = buildEvalHeadlineStats(EVAL_RESULTS)
    expect(stats).toHaveLength(4)
    expect(stats[0]?.value).toBe('6/6')
    expect(stats[0]?.sub).toContain('100%')
    expect(stats[1]?.value).toBe('7/12 → 10/12')
    expect(stats[1]?.sub).toContain('8/12')
    expect(stats[1]?.sub).toContain('58.3%')
    expect(stats[1]?.sub).toContain('83.3%')
    expect(stats[1]?.sub).toContain('66.7%')
    expect(stats[2]?.value).toBe('8/8')
    expect(stats[2]?.sub).toContain('88.9%')
    expect(stats[3]?.value).toBe('58')
  })

  it('includes an honest Python scope row in Round 4 table and comma-formats 5,073 without +', () => {
    const rows = buildRound4TableRows(EVAL_RESULTS)
    expect(rows).toHaveLength(4)
    expect(rows.map((r) => r.cells[0])).toEqual(['TypeScript', 'Go', 'Rust', 'Python'])

    const pythonRow = rows[3]!
    expect(pythonRow.className).toBe('is-scope-note')
    expect(pythonRow.cells[1]).toBe('Held-out suite')
    expect(pythonRow.cells[2]).toBe('Held-out suite')
    expect(pythonRow.cells[3]).toContain('Section 02')
    expect(pythonRow.cells[3]).toContain('held-out replay')
    expect(pythonRow.cells[3]).toContain('3 Python entries')

    expect(formatCount(EVAL_RESULTS.dataset_counts.production_bug_bank.indexed_entries)).toBe('5,073')
    expect(formatCount(EVAL_RESULTS.dataset_counts.production_bug_bank.promoted_public_pr_review)).toBe('5,012')
  })

  it('enforces unified emerald accents and non-wrapping metric & table cells in eval.css', () => {
    const css = readFileSync(new URL('./styles/eval.css', import.meta.url), 'utf8')
    expect(css).toContain('#34d399')
    expect(css).not.toContain('232, 139, 72')
    expect(css).toMatch(/\.vf-eval-stat-value\s*\{[^}]*white-space:\s*nowrap;/s)
    expect(css).toMatch(/\.vf-eval-table-wrap\s*\{[^}]*overflow-x:\s*auto;[^}]*max-width:\s*100%;/s)
    expect(css).toMatch(/\.vf-eval-table thead th\s*\{[^}]*white-space:\s*nowrap;/s)
    expect(css).toMatch(/\.vf-eval-table td\.vf-eval-td-nowrap\s*\{[^}]*white-space:\s*nowrap;/s)
  })
})

describe('/eval routing and public chrome wiring', () => {
  it('resolves /eval and /eval/ routes and marks /eval active in nav', () => {
    expect(routeForPath('/eval')).toEqual({ page: 'eval' })
    expect(routeForPath('/eval/')).toEqual({ page: 'eval' })
    expect(isPublicNavActive('/eval', '/eval')).toBe(true)
    expect(isPublicNavActive('/eval/', '/eval')).toBe(true)
    expect(isPublicNavActive('/pricing', '/eval')).toBe(false)
  })

  it('includes Eval before GitHub in public nav and Evaluation Results in Resources footer', () => {
    const evalIndex = PUBLIC_NAV_ITEMS.findIndex((item) => item.href === '/eval')
    const githubIndex = PUBLIC_NAV_ITEMS.findIndex((item) => item.label === 'GitHub')
    expect(evalIndex).toBeGreaterThan(-1)
    expect(PUBLIC_NAV_ITEMS[evalIndex]).toEqual({ label: 'Eval', href: '/eval' })
    expect(evalIndex).toBeLessThan(githubIndex)

    const resourcesCol = PUBLIC_FOOTER_COLUMNS.find((col) => col.heading === 'Resources')
    expect(resourcesCol).toBeDefined()
    expect(resourcesCol!.links).toContainEqual({
      label: 'Evaluation Results',
      href: '/eval',
    })
  })
})

describe('retrieval upgrade benchmark (A/B/B+Hybrid/C/D)', () => {
  it('publishes honest A/B/B+Hybrid/C/D configs with Config B and B+Hybrid turned ON', () => {
    const rb = EVAL_RESULTS.retrieval_upgrade_benchmark
    expect(rb).toBeDefined()
    expect(rb!.held_out_isolated).toBe(true)
    expect(rb!.held_out_bugs).toBe(12)
    expect(rb!.clean_traps).toBe(4)
    expect(rb!.configs.map((c) => c.id)).toEqual(['A', 'B', 'B+Hybrid', 'C', 'D'])

    const hybridCfg = rb!.configs.find((c) => c.id === 'B+Hybrid')
    expect(hybridCfg).toBeDefined()
    expect(hybridCfg!.recall_at_5_hits).toBe(6)
    expect(hybridCfg!.recall_at_5_total).toBe(12)
    expect(hybridCfg!.retrieval_p50_ms).toBe(3006)
    expect(hybridCfg!.retrieval_p95_ms).toBe(5354)
    expect(hybridCfg!.list_cost_per_review_usd).toBe(0.000005)
    expect(hybridCfg!.production_flag).toBe('ON')
    expect(hybridCfg!.flag_name).toBe('VERIFORGE_BUGBANK_HYBRID_RERANK_ENABLED')

    const rows = buildRetrievalUpgradeTableRows(rb!)
    expect(rows).toHaveLength(5)
    expect(rows[0]!.cells[1]).toBe('3/12 (25%)')
    expect(rows[1]!.cells[1]).toBe('7/12 (58.3%)')
    expect(rows[1]!.className).toBe('is-highlighted')
    expect(rows[1]!.cells[7]).toContain('ON')
    expect(rows[2]!.cells[1]).toBe('6/12 (50%)')
    expect(rows[2]!.className).toBe('is-highlighted')
    expect(rows[2]!.cells[3]).toBe('— (retrieval eval)')
    expect(rows[2]!.cells[7]).toContain('ON')
    expect(rows[2]!.cells[7]).toContain('0g-embed+hybrid')
    expect(rows[3]!.cells[7]).toContain('OFF')
    expect(rows[4]!.cells[7]).toContain('OFF')
    expect(formatUsdPerReview(0.000005)).toBe('$0.000005')
    expect(formatUsdPerReview(0.145519)).toBe('$0.1455')
    expect(formatLatencyPairMs(3005, 5353)).toBe('3.0s / 5.4s')
    expect(formatLatencyPairMs(3006, 5354)).toBe('3.0s / 5.4s')
    expect(formatLatencyPairMs(2.4, 7.8)).toBe('2.4ms / 7.8ms')

    const n58 = rb!.full_n58_retrieval_check
    expect(n58).toBeDefined()
    expect(n58!.held_out_isolated).toBe(true)
    expect(n58!.indexed_bank).toBe(4730)
    expect(n58!.sample_size).toBe(58)
    expect(n58!.recall_at_25_upper_bound_hits).toBe(44)
    expect(n58!.recall_at_25_upper_bound_total).toBe(58)
    expect(n58!.per_language.reduce((sum, l) => sum + l.count, 0)).toBe(58)
    expect(n58!.configs.map((c) => c.id)).toEqual(['A', 'B', 'B+Hybrid'])

    const n58Rows = buildFullN58TableRows(n58!)
    expect(n58Rows).toHaveLength(3)
    expect(n58Rows[0]!.cells[1]).toBe('17/58 (29.3%)')
    expect(n58Rows[0]!.cells[2]).toBe('48/58 (82.8%)')
    expect(n58Rows[0]!.cells[4]).toBe('2.4ms / 7.8ms')
    expect(n58Rows[1]!.cells[1]).toBe('26/58 (44.8%)')
    expect(n58Rows[1]!.cells[2]).toBe('57/58 (98.3%)')
    expect(n58Rows[2]!.className).toBe('is-highlighted')
    expect(n58Rows[2]!.cells[1]).toContain('29/58 (50%)')
    expect(n58Rows[2]!.cells[1]).toContain('+20.7 pts vs A')
    expect(n58Rows[2]!.cells[1]).toContain('+5.2 pts vs B')
    expect(n58Rows[2]!.cells[1]).toContain('0 regressions')
    expect(n58Rows[2]!.cells[5]).toContain('Go 10/21')
    expect(n58Rows[2]!.cells[5]).toContain('Python 6/8')
    expect(n58Rows[2]!.cells[5]).toContain('Rust 2/10')
    expect(n58Rows[2]!.cells[5]).toContain('TypeScript 11/19')
  })
})

describe('formatRound4Note honesty', () => {
  it('does not claim complete success for imperfect future data', () => {
    const note = formatRound4Note(
      {
        language: 'Go',
        bugs_caught_strict: 6,
        bugs_caught_best_evidence: 6,
        bugs_total: 8,
        traps_clean: 5,
        traps_total: 6,
      },
      EVAL_RESULTS,
    )
    expect(note).toBe('6/8 planted bugs caught; 5/6 clean traps clean')
  })
})
