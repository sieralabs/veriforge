import { describe, expect, it } from 'vitest'
import { assertOpenReviewPayload, emptyFindingsMessage, findingBadges, isSafeHttpUrl, isTerminalOpenStatus, mergePolledOpenReview, modelSummary, normalizeGitHubPullRequestUrl, normalizeOpenReviewMode, openReviewCoverageSummary, openReviewErrorMessage, type OpenReviewCoverage, type OpenReviewResult } from './open-review'

describe('normalizeGitHubPullRequestUrl', () => {
  it('canonicalizes a direct public pull request URL', () => {
    expect(normalizeGitHubPullRequestUrl(' https://github.com/sieralabs/veriforge/pull/58/ ')).toBe('https://github.com/sieralabs/veriforge/pull/58')
  })
  it('normalizes copied URLs with tracking parameters and scheme-less input', () => {
    expect(normalizeGitHubPullRequestUrl('github.com/sieralabs/veriforge/pull/58')).toBe('https://github.com/sieralabs/veriforge/pull/58')
    expect(normalizeGitHubPullRequestUrl('https://github.com/sieralabs/veriforge/pull/58?utm_source=x#files')).toBe('https://github.com/sieralabs/veriforge/pull/58')
  })
  it('rejects non-pull shapes and non-public transport', () => {
    expect(() => normalizeGitHubPullRequestUrl('https://github.com/sieralabs/veriforge')).toThrow('pull request')
    expect(() => normalizeGitHubPullRequestUrl('http://github.com/sieralabs/veriforge/pull/58')).toThrow('github.com')
    expect(() => normalizeGitHubPullRequestUrl('https://example.com/sieralabs/veriforge/pull/58')).toThrow('github.com')
  })
})

describe('open review state helpers', () => {
  it('recognizes terminal states', () => {
    expect(isTerminalOpenStatus('completed')).toBe(true)
    expect(isTerminalOpenStatus('failed')).toBe(true)
    expect(isTerminalOpenStatus('queued')).toBe(false)
  })
  it('surfaces structured service errors and rate-limit guidance', () => {
    expect(openReviewErrorMessage(400, { error: { message: 'invalid shape' } }, null)).toBe('invalid shape')
    expect(openReviewErrorMessage(429, undefined, '42')).toContain('42 seconds')
  })
})

describe('mergePolledOpenReview', () => {
  const base: OpenReviewResult = { job_id: 'open-0123456789abcdef01234567', status: 'queued', findings: [], repository: 'o/r', pull_request_url: 'https://github.com/o/r/pull/1', commit_sha: 'abcdef1', mode: 'review', files_reviewed: 3, truncated: true, warnings: ['truncated'], rate_limit: { limit: 30, remaining: 29, reset_at: '2026-01-01T00:00:00Z' } }
  const completeCoverage: OpenReviewCoverage = { chunks_total: 1, chunks_reviewed: 1, chunks_failed: 0, files_total: 3, files_reviewed: 3, complete: true, failed_chunks: [] }
  it('preserves submission coverage metadata missing from polling', () => {
    const merged = mergePolledOpenReview(base, { ...base, status: 'completed', truncated: false, warnings: undefined, files_reviewed: 0 })
    expect(merged.truncated).toBe(true)
    expect(merged.warnings).toEqual(['truncated'])
    expect(merged.files_reviewed).toBe(3)
  })
  it('keeps submitted coverage when a polled response omits it', () => {
    const submitted = { ...base, status: 'running' as const, coverage: completeCoverage }
    const merged = mergePolledOpenReview(submitted, { ...base, status: 'completed' })
    expect(merged.coverage).toEqual(completeCoverage)
  })
  it('prefers coverage from the polled response when present', () => {
    const submitted = { ...base, status: 'running' as const, coverage: { ...completeCoverage, complete: false } }
    const polledCoverage: OpenReviewCoverage = { chunks_total: 2, chunks_reviewed: 2, chunks_failed: 0, files_total: 5, files_reviewed: 5, complete: true, failed_chunks: [] }
    const merged = mergePolledOpenReview(submitted, { ...base, status: 'completed', coverage: polledCoverage })
    expect(merged.coverage).toEqual(polledCoverage)
  })
  it('still merges when neither response has coverage', () => {
    const merged = mergePolledOpenReview(base, { ...base, status: 'completed' })
    expect(merged.coverage).toBeUndefined()
  })
})

describe('openReviewCoverageSummary', () => {
  it('renders a complete single-chunk coverage line', () => {
    const coverage: OpenReviewCoverage = { chunks_total: 1, chunks_reviewed: 1, chunks_failed: 0, files_total: 4, files_reviewed: 4, complete: true, failed_chunks: [] }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 1/1 chunks reviewed · 4/4 files reviewed · complete')
  })
  it('renders an incomplete coverage line', () => {
    const coverage: OpenReviewCoverage = { chunks_total: 1, chunks_reviewed: 1, chunks_failed: 0, files_total: 4, files_reviewed: 2, complete: false, failed_chunks: [] }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 1/1 chunks reviewed · 2/4 files reviewed · incomplete')
  })
  it('lists failed chunk indexes when present', () => {
    const coverage: OpenReviewCoverage = { chunks_total: 3, chunks_reviewed: 2, chunks_failed: 2, files_total: 4, files_reviewed: 4, complete: false, failed_chunks: [2] }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 2/3 chunks reviewed · 4/4 files reviewed · failed chunks 2 · incomplete')
  })
})

describe('emptyFindingsMessage', () => {
  it('distinguishes skipped, failed, and reviewed empty results', () => {
    expect(emptyFindingsMessage('skipped')).toContain('skipped')
    expect(emptyFindingsMessage('failed')).toContain('failed')
    expect(emptyFindingsMessage('reviewed')).toContain('No findings')
  })
})

describe('modelSummary', () => {
  it('shows the model name next to the model status when present', () => {
    expect(modelSummary('reviewed', 'muse-ember-1.1+muse-spark-contributor')).toBe('reviewed (muse-ember-1.1+muse-spark-contributor)')
    expect(modelSummary('skipped', undefined)).toBe('skipped')
    expect(modelSummary(undefined, undefined)).toBe('not reported')
  })
})

describe('openReviewCoverageSummary with citation counts', () => {
  const base: OpenReviewCoverage = { chunks_total: 1, chunks_reviewed: 1, chunks_failed: 0, files_total: 4, files_reviewed: 4, complete: true, failed_chunks: [] }
  it('omits the citation part when verification did not run', () => {
    expect(openReviewCoverageSummary(base)).toBe('Coverage: 1/1 chunks reviewed · 4/4 files reviewed · complete')
  })
  it('reports citations verified and dropped when present', () => {
    const coverage: OpenReviewCoverage = { ...base, citations_verified: 3, citations_dropped: 1 }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 1/1 chunks reviewed · 4/4 files reviewed · citations verified 3, dropped 1 · complete')
  })
  it('reports a zero drop count when only verified is present', () => {
    const coverage: OpenReviewCoverage = { ...base, citations_verified: 2 }
    expect(openReviewCoverageSummary(coverage)).toContain('citations verified 2, dropped 0')
  })
  it('reports explicit zero counts, distinguishing checked-empty from not-run', () => {
    const coverage: OpenReviewCoverage = { ...base, citations_verified: 0, citations_dropped: 0 }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 1/1 chunks reviewed · 4/4 files reviewed · citations verified 0, dropped 0 · complete')
  })
})

describe('findingBadges', () => {
  it('marks findings whose citation was verified', () => {
    expect(findingBadges({ severity: 'high', title: 't', citation_verified: true })).toEqual(['high', 'citation verified'])
  })
  it('keeps unverified findings unmarked', () => {
    expect(findingBadges({ severity: 'low', title: 't' })).toEqual(['low'])
    expect(findingBadges({ severity: 'low', title: 't', citation_verified: false })).toEqual(['low'])
  })
})

describe('normalizeOpenReviewMode', () => {
  it('accepts review, security, and qa modes and defaults unknown inputs to review', () => {
    expect(normalizeOpenReviewMode('review')).toBe('review')
    expect(normalizeOpenReviewMode('security')).toBe('security')
    expect(normalizeOpenReviewMode('qa')).toBe('qa')
    expect(normalizeOpenReviewMode('other')).toBe('review')
    expect(normalizeOpenReviewMode(undefined)).toBe('review')
  })
})

describe('assertOpenReviewPayload and isSafeHttpUrl', () => {
  it('validates https pull request URLs and rejects javascript/http schemes', () => {
    expect(isSafeHttpUrl('https://github.com/veriforgeai/veriforge/pull/89')).toBe(true)
    expect(isSafeHttpUrl('javascript:alert(1)')).toBe(false)
    expect(isSafeHttpUrl('http://github.com/veriforgeai/veriforge/pull/89')).toBe(false)
    expect(isSafeHttpUrl(undefined)).toBe(false)
  })

  it('validates open review payload shape and rejects malformed payloads', () => {
    expect(() => assertOpenReviewPayload(null)).toThrow()
    expect(() => assertOpenReviewPayload({ status: 'completed' })).toThrow(/job_id/)
    expect(() => assertOpenReviewPayload({ job_id: 'open-1', status: 'bogus' })).toThrow(/status/)
    const parsed = assertOpenReviewPayload({ job_id: 'open-1', status: 'queued' })
    expect(parsed.job_id).toBe('open-1')
    expect(parsed.findings).toEqual([])
    expect(parsed.mode).toBe('review')
  })
})
