import { describe, expect, it } from 'vitest'
import { emptyFindingsMessage, isTerminalOpenStatus, mergePolledOpenReview, normalizeGitHubPullRequestUrl, openReviewErrorMessage, type OpenReviewResult } from './open-review'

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
  it('preserves submission coverage metadata missing from polling', () => {
    const merged = mergePolledOpenReview(base, { ...base, status: 'completed', truncated: false, warnings: undefined, files_reviewed: 0 })
    expect(merged.truncated).toBe(true)
    expect(merged.warnings).toEqual(['truncated'])
    expect(merged.files_reviewed).toBe(3)
  })
})

describe('emptyFindingsMessage', () => {
  it('distinguishes skipped, failed, and reviewed empty results', () => {
    expect(emptyFindingsMessage('skipped')).toContain('skipped')
    expect(emptyFindingsMessage('failed')).toContain('failed')
    expect(emptyFindingsMessage('reviewed')).toContain('No findings')
  })
})
