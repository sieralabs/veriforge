// Aggregate-only bank statistics for the public UI.
//
// The platform serves counts only (totals, category/provenance aggregates,
// wave counts, index coverage, timestamp) at /v1/open/bank-stats. Pattern
// contents of either bank are never published; the security bank itself
// stays in a private repository and only its signed aggregate snapshot
// reaches the platform.

export type BankWaveStat = Readonly<{
  wave: number
  curated: number
  total_after: number
}>

export type BankAggregate = Readonly<{
  bank: string
  total: number
  by_category: Readonly<Record<string, number>>
  by_author_kind: Readonly<Record<string, number>>
  by_source_type?: Readonly<Record<string, number>>
  indexed: number
  index_total: number
  coverage: string
  waves?: readonly BankWaveStat[]
  wave_count: number
  updated_at?: string
  available: boolean
}>

export type OutcomeRetentionPolicy = Readonly<{
  raw_retention_days: number
  aggregate_retention_months: number
}>

export type OutcomeBankAggregate = Readonly<{
  bank: string
  available: boolean
  total: number
  decided_total: number
  acceptance_rate: number
  by_outcome: Readonly<Record<string, number>>
  by_category: Readonly<Record<string, number>>
  by_language: Readonly<Record<string, number>>
  by_source: Readonly<Record<string, number>>
  weighted_patterns: number
  weights_enabled: boolean
  retention_policy?: OutcomeRetentionPolicy
  updated_at?: string
}>

export type BankStats = Readonly<{
  bug_bank: BankAggregate
  security_bank: BankAggregate
  outcome_bank?: OutcomeBankAggregate
  generated_at: string
}>

export const BANK_STATS_URL = '/v1/open/bank-stats'
export const OUTCOME_STATS_URL = '/v1/open/outcome-stats'

let cached: Promise<BankStats | null> | null = null

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isCountRecord(value: unknown): value is Record<string, number> {
  if (!isPlainRecord(value)) return false
  return Object.values(value).every((v) => typeof v === 'number' && Number.isFinite(v) && v >= 0)
}

function isValidBankAggregate(data: unknown): data is BankAggregate {
  if (!isPlainRecord(data)) return false
  return (
    typeof data.bank === 'string' &&
    typeof data.available === 'boolean' &&
    typeof data.total === 'number' &&
    Number.isFinite(data.total) &&
    data.total >= 0 &&
    isPlainRecord(data.by_category) &&
    isPlainRecord(data.by_author_kind)
  )
}

export function isValidOutcomeBankAggregate(data: unknown): data is OutcomeBankAggregate {
  if (!isPlainRecord(data)) return false
  const rp = data.retention_policy
  const retentionValid =
    rp === undefined ||
    (isPlainRecord(rp) &&
      typeof rp.raw_retention_days === 'number' &&
      Number.isFinite(rp.raw_retention_days) &&
      rp.raw_retention_days >= 0 &&
      typeof rp.aggregate_retention_months === 'number' &&
      Number.isFinite(rp.aggregate_retention_months) &&
      rp.aggregate_retention_months >= 0)
  return (
    typeof data.bank === 'string' &&
    typeof data.available === 'boolean' &&
    typeof data.total === 'number' &&
    Number.isFinite(data.total) &&
    data.total >= 0 &&
    typeof data.decided_total === 'number' &&
    Number.isFinite(data.decided_total) &&
    data.decided_total >= 0 &&
    typeof data.acceptance_rate === 'number' &&
    Number.isFinite(data.acceptance_rate) &&
    typeof data.weights_enabled === 'boolean' &&
    typeof data.weighted_patterns === 'number' &&
    Number.isFinite(data.weighted_patterns) &&
    data.weighted_patterns >= 0 &&
    isCountRecord(data.by_outcome) &&
    isCountRecord(data.by_category) &&
    isCountRecord(data.by_language) &&
    isCountRecord(data.by_source) &&
    retentionValid &&
    (data.updated_at === undefined || typeof data.updated_at === 'string')
  )
}

export function fetchBankStats(signal?: AbortSignal): Promise<BankStats | null> {
  if (!cached) {
    cached = (async () => {
      try {
        const res = await fetch(BANK_STATS_URL, { signal })
        if (!res.ok) return null
        const raw: unknown = await res.json()
        if (!isPlainRecord(raw) || !isValidBankAggregate(raw.bug_bank) || !isValidBankAggregate(raw.security_bank)) {
          return null
        }
        const outcomeBank = isValidOutcomeBankAggregate(raw.outcome_bank) ? raw.outcome_bank : undefined
        return {
          bug_bank: raw.bug_bank,
          security_bank: raw.security_bank,
          ...(outcomeBank ? { outcome_bank: outcomeBank } : {}),
          generated_at: typeof raw.generated_at === 'string' ? raw.generated_at : '',
        }
      } catch {
        return null
      }
    })()
    // Do not cache failures across page views.
    void cached.then((v) => {
      if (v === null) cached = null
    })
  }
  return cached
}

export async function fetchOutcomeStats(signal?: AbortSignal): Promise<OutcomeBankAggregate | null> {
  try {
    const res = await fetch(OUTCOME_STATS_URL, { signal })
    if (!res.ok) return null
    const data: unknown = await res.json()
    if (!isValidOutcomeBankAggregate(data)) return null
    return data
  } catch {
    return null
  }
}

export function formatAcceptanceRate(agg: OutcomeBankAggregate): string {
  if (
    !agg.available ||
    !Number.isFinite(agg.decided_total) ||
    agg.decided_total <= 0 ||
    !Number.isFinite(agg.acceptance_rate)
  ) {
    return '—'
  }
  const pct = Math.max(0, Math.min(100, agg.acceptance_rate * 100))
  return `${pct.toFixed(1)}%`
}

// Outcome disposition rows for public cards. Zero-count dispositions are
// omitted so early aggregates do not render confusing pairs such as
// "Fixed / Accepted 39 / 0"; a disposition appears once it is nonzero.
const OUTCOME_LABELS: readonly (readonly [string, string])[] = [
  ['fixed', 'Fixed'],
  ['accepted', 'Accepted'],
  ['false_positive', 'False positive'],
  ['rejected', 'Rejected'],
  ['ignored', 'Ignored'],
]

export function outcomeDispositionRows(
  agg: OutcomeBankAggregate,
): readonly (readonly [string, string])[] {
  const byOutcome = agg.by_outcome ?? {}
  return OUTCOME_LABELS.flatMap(([key, label]) => {
    const n = byOutcome[key] ?? 0
    return n > 0 ? [[label, formatBankCount(n)] as const] : []
  })
}

export function topBreakdownEntries(
  counts: Readonly<Record<string, number>> | undefined,
  limit = 4,
): readonly (readonly [string, number])[] {
  if (!counts) return []
  return Object.entries(counts)
    .filter(([, n]) => typeof n === 'number' && n > 0)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .slice(0, limit)
}

export function formatBankCount(n: number): string {
  return n.toLocaleString('en-US')
}

export function topCategories(
  agg: BankAggregate,
  limit = 8,
): readonly (readonly [string, number])[] {
  return Object.entries(agg.by_category)
    .filter(([, n]) => n > 0)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .slice(0, limit)
}

export function provenanceLabel(agg: BankAggregate): string {
  const human = agg.by_author_kind.human ?? 0
  const bot = agg.by_author_kind.bot ?? 0
  const unknown = agg.by_author_kind.unknown ?? 0
  const parts: string[] = []
  if (human > 0) parts.push(`${formatBankCount(human)} human`)
  if (bot > 0) parts.push(`${formatBankCount(bot)} bot`)
  if (unknown > 0) parts.push(`${formatBankCount(unknown)} author not recorded`)
  return parts.join(' · ')
}

// Short human-readable labels for raw source slugs, so the Sources row
// stays within two lines on mobile. Unknown slugs fall back to a
// de-hyphenated form rather than leaking internal naming.
const SOURCE_LABELS: Readonly<Record<string, string>> = {
  'public-github-pr-review-comment': 'GitHub PR reviews',
  'veriforge-bug-report': 'bug reports',
  'adjudicated-missed-finding-review': 'missed-finding reviews',
  ghsa: 'GHSA advisories',
  'review-comment': 'review comments',
}

export function sourceLabel(agg: BankAggregate): string {
  if (!agg.by_source_type) return ''
  return Object.entries(agg.by_source_type)
    .sort((a, b) => b[1] - a[1])
    .map(([k, v]) => `${formatBankCount(v)} ${SOURCE_LABELS[k] ?? k.replaceAll('-', ' ')}`)
    .join(' · ')
}

// Top categories plus an explicit remainder so the rows sum to the total.
export function categoriesWithRemainder(
  agg: BankAggregate,
  limit = 6,
): readonly (readonly [string, number])[] {
  const top = topCategories(agg, limit)
  const shown = top.reduce((sum, [, n]) => sum + n, 0)
  const rest = agg.total - shown
  return rest > 0 ? [...top, ['other categories', rest] as const] : top
}
