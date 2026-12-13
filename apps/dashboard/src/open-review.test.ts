import { describe, expect, it } from 'vitest'
import { isTerminalOpenStatus, normalizeGitHubPullRequestUrl, openReviewErrorMessage } from './open-review'

describe('normalizeGitHubPullRequestUrl', () => {
  it('canonicalizes a direct public pull request URL', () => {
    expect(normalizeGitHubPullRequestUrl(' https://github.com/sieralabs/veriforge/pull/58/ ')).toBe('https://github.com/sieralabs/veriforge/pull/58')
  })
  it('rejects non-pull shapes and non-public transport', () => {
    expect(() => normalizeGitHubPullRequestUrl('https://github.com/sieralabs/veriforge')).toThrow('pull request')
    expect(() => normalizeGitHubPullRequestUrl('http://github.com/sieralabs/veriforge/pull/58')).toThrow('https')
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
