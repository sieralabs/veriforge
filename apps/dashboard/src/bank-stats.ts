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

export type BankStats = Readonly<{
  bug_bank: BankAggregate
  security_bank: BankAggregate
  generated_at: string
}>

export const BANK_STATS_URL = '/v1/open/bank-stats'

let cached: Promise<BankStats | null> | null = null

export function fetchBankStats(signal?: AbortSignal): Promise<BankStats | null> {
  if (!cached) {
    cached = (async () => {
      try {
        const res = await fetch(BANK_STATS_URL, { signal })
        if (!res.ok) return null
        const data = (await res.json()) as BankStats
        if (!data || typeof data !== 'object' || !data.bug_bank || !data.security_bank) return null
        return data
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

export function formatBankCount(n: number): string {
  return n.toLocaleString('en-US')
}

export function topCategories(
  agg: BankAggregate,
  limit = 8,
): readonly (readonly [string, number])[] {
  return Object.entries(agg.by_category)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .slice(0, limit)
}

export function provenanceLabel(agg: BankAggregate): string {
  const human = agg.by_author_kind.human ?? 0
  const bot = agg.by_author_kind.bot ?? 0
  if (bot === 0) return `${formatBankCount(human)} human`
  if (human === 0) return `${formatBankCount(bot)} bot`
  return `${formatBankCount(human)} human · ${formatBankCount(bot)} bot`
}
