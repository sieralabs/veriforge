import { describe, expect, it, vi } from 'vitest'
import {
  compareMissedTimestamps,
  loadMissedComparison,
  mergeMissedAdjudicationAck,
  mergeMissedExportAck,
  missedAckApplies,
  pruneMissedActionErrors,
  missedActionPath,
  missedComparisonQuery,
  missedPullRequestNumber,
  normalizeMissedComparison,
  postMissedAdjudication,
  postMissedExport,
  type MissedAuth,
  type MissedItem,
} from './missed-findings'

const auth: MissedAuth = { token: 'owner-token', tenant: 'open' }

const payload = {
  job_id: 'open-0123456789abcdef01234567',
  repository: 'org/repo',
  pull_request: 58,
  commit_sha: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
  recording_revision: 'rev-1',
  generated_at: '2026-01-01T00:00:00Z',
  counts: { matched: 1, veriforge_only: 1, coderabbit_only: 1 },
  items: [
    { id: 'coderabbit-9', classification: 'coderabbit_only', status: 'candidate', repository: 'org/repo', pull_request: 58, file: 'main.go', line: 40, severity: 'unknown', title: 'Race condition', summary: 'Race condition', same_head: true, similarity: 0, adjudicated_by: 'owner-1', adjudicated_at: '2026-01-01T00:00:00Z' },
  ],
}

function jsonResponse(status: number, body: unknown): Response {
  return { ok: status >= 200 && status < 300, status, json: async () => body } as Response
}

describe('normalizeMissedComparison', () => {
  it('accepts a well-formed comparison', () => {
    const comparison = normalizeMissedComparison(payload)
    expect(comparison.counts.coderabbit_only).toBe(1)
    expect(comparison.items[0]?.status).toBe('candidate')
    expect(comparison.recording_revision).toBe('rev-1')
    expect(comparison.items[0]?.adjudicated_by).toBe('owner-1')
    expect(comparison.items[0]?.adjudicated_at).toBe('2026-01-01T00:00:00Z')
  })
  it('rejects unknown classifications, statuses, and counts', () => {
    expect(() => normalizeMissedComparison({ ...payload, items: [{ ...payload.items[0], classification: 'other' }] })).toThrow('classification')
    expect(() => normalizeMissedComparison({ ...payload, items: [{ ...payload.items[0], status: 'done' }] })).toThrow('status')
    expect(() => normalizeMissedComparison({ ...payload, counts: { matched: -1, veriforge_only: 0, coderabbit_only: 0 } })).toThrow('matched count')
  })
  it('accepts a finding with no file location and incomplete input statuses', () => {
    const comparison = normalizeMissedComparison({
      ...payload,
      model_status: 'skipped',
      comparator_status: 'failed',
      complete: false,
      items: [{ ...payload.items[0], file: '' }],
    })
    expect(comparison.items[0]?.file).toBe('')
    expect(comparison.complete).toBe(false)
    expect(comparison.model_status).toBe('skipped')
    expect(comparison.comparator_status).toBe('failed')
  })
})

describe('missed request helpers', () => {
  it('builds pull request and job queries', () => {
    expect(missedComparisonQuery({ repository: 'org/repo', pullRequest: 58 })).toBe('repository=org%2Frepo&pull_request=58')
    expect(missedComparisonQuery({ jobId: 'open-abc', repository: 'org/repo', pullRequest: 58 })).toBe('job_id=open-abc')
  })
  it('rejects malformed pull request numbers instead of truncating them', () => {
    expect(missedPullRequestNumber('58')).toBe(58)
    expect(missedPullRequestNumber(' 58 ')).toBe(58)
    expect(missedPullRequestNumber('58abc')).toBeUndefined()
    expect(missedPullRequestNumber('')).toBeUndefined()
    expect(missedPullRequestNumber('0')).toBeUndefined()
    expect(missedPullRequestNumber('-3')).toBeUndefined()
    expect(missedPullRequestNumber('5.5')).toBeUndefined()
  })
  it('encodes action paths', () => {
    expect(missedActionPath('coderabbit-9', 'export')).toBe('/v1/missed-findings/coderabbit-9/export')
    expect(missedActionPath('a/b', 'adjudicate')).toBe('/v1/missed-findings/a%2Fb/adjudicate')
  })
})

describe('missed API client', () => {
  it('loads a comparison with bearer and tenant headers', async () => {
    const fetchImpl = vi.fn(async () => jsonResponse(200, payload)) as unknown as typeof fetch
    const comparison = await loadMissedComparison(fetchImpl, 'repository=org%2Frepo&pull_request=58', auth)
    expect(comparison.job_id).toBe(payload.job_id)
    const [url, init] = (fetchImpl as unknown as ReturnType<typeof vi.fn>).mock.calls[0] as [string, RequestInit]
    expect(url).toBe('/v1/missed-findings?repository=org%2Frepo&pull_request=58')
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer owner-token')
    expect((init.headers as Record<string, string>)['X-Veriforge-Tenant']).toBe('open')
  })
  it('adjudicates and exports with the job id body', async () => {
    const fetchImpl = vi.fn(async (url: string) =>
      url.endsWith('/adjudicate')
        ? jsonResponse(200, { ...payload.items[0], status: 'confirmed' })
        : jsonResponse(201, { entry_id: 'entry-1', status: 'exported' }),
    ) as unknown as typeof fetch
    const item = await postMissedAdjudication(fetchImpl, 'coderabbit-9', 'open-0123456789abcdef01234567', 'confirmed', auth, 'rev-1')
    expect(item.status).toBe('confirmed')
    const exported = await postMissedExport(fetchImpl, 'coderabbit-9', 'open-0123456789abcdef01234567', auth, 'rev-1')
    expect(exported).toEqual({ entry_id: 'entry-1', status: 'exported' })
    const calls = (fetchImpl as unknown as ReturnType<typeof vi.fn>).mock.calls as [string, RequestInit][]
    expect(JSON.parse(String(calls[0]?.[1].body))).toEqual({ job_id: 'open-0123456789abcdef01234567', status: 'confirmed', recording_revision: 'rev-1' })
    expect(JSON.parse(String(calls[1]?.[1].body))).toEqual({ job_id: 'open-0123456789abcdef01234567', recording_revision: 'rev-1' })
  })
  it('compares timestamps below millisecond precision', () => {
    expect(compareMissedTimestamps('2026-01-01T00:00:00.123100Z', '2026-01-01T00:00:00.123900Z')).toBeLessThan(0)
    expect(compareMissedTimestamps('2026-01-01T00:00:00.123900Z', '2026-01-01T00:00:00.123100Z')).toBeGreaterThan(0)
    expect(compareMissedTimestamps('2026-01-01T00:00:00.123Z', '2026-01-01T00:00:00.123000Z')).toBe(0)
    expect(compareMissedTimestamps('2026-01-01T00:00:01Z', '2026-01-01T00:00:00.999999999Z')).toBeGreaterThan(0)
    // Equal at millisecond precision but newer below it: the newer
    // acknowledgment must win instead of being discarded as stale.
    const base: MissedItem = {
      id: 'coderabbit-9', classification: 'coderabbit_only', status: 'false_positive', repository: 'org/repo',
      file: 'main.go', severity: 'unknown', title: 'Race condition', same_head: true, similarity: 0,
      adjudicated_at: '2026-01-01T00:00:00.123100Z',
    }
    const newer: MissedItem = { ...base, status: 'confirmed', adjudicated_at: '2026-01-01T00:00:00.123900Z' }
    expect(mergeMissedAdjudicationAck(base, newer).status).toBe('confirmed')
  })
  it('prunes action errors only when the recording revision changes', () => {
    const errors = new Map([['open-job|rev-1|open-job:coderabbit-9', 'boom'], ['other-job|rev-1|other-job:coderabbit-9', 'keep']])
    pruneMissedActionErrors(errors, 'open-job', 'rev-1', 'rev-1')
    expect(errors.size).toBe(2)
    pruneMissedActionErrors(errors, 'open-job', 'rev-1', 'rev-2')
    expect(errors.get('open-job|rev-1|open-job:coderabbit-9')).toBeUndefined()
    // Keys carry the producing revision, so a stale-revision error is
    // filtered by the render prefix even before pruning runs.
    expect(errors.get('other-job|rev-1|other-job:coderabbit-9')).toBe('keep')
  })
  it('orders acknowledgments by decision version over timestamps', () => {
    const base: MissedItem = {
      id: 'coderabbit-9', classification: 'coderabbit_only', status: 'false_positive', repository: 'org/repo',
      file: 'main.go', severity: 'unknown', title: 'Race condition', same_head: true, similarity: 0,
      adjudicated_at: '2026-01-02T00:00:00Z', adjudicated_seq: 2,
    }
    // Clock moved backward: the newer commit (seq 3) carries an earlier
    // timestamp and must still win.
    const newerBySeq: MissedItem = { ...base, status: 'confirmed', adjudicated_at: '2026-01-01T00:00:00Z', adjudicated_seq: 3 }
    expect(mergeMissedAdjudicationAck(base, newerBySeq).status).toBe('confirmed')
    const olderBySeq: MissedItem = { ...base, status: 'confirmed', adjudicated_at: '2026-01-03T00:00:00Z', adjudicated_seq: 1 }
    expect(mergeMissedAdjudicationAck(base, olderBySeq).status).toBe('false_positive')
    // A legacy decision without a version counts as version zero.
    const legacy: MissedItem = { ...base, adjudicated_seq: undefined }
    expect(mergeMissedAdjudicationAck(legacy, newerBySeq).status).toBe('confirmed')
    expect(mergeMissedAdjudicationAck(base, { ...newerBySeq, adjudicated_seq: undefined, adjudicated_at: '2026-01-03T00:00:00Z' }).status).toBe('false_positive')
  })
  it('rejects acknowledgments from a different recording revision', () => {
    expect(missedAckApplies('rev-1', 'rev-1')).toBe(true)
    expect(missedAckApplies('rev-1', 'rev-2')).toBe(false)
    expect(missedAckApplies('', undefined)).toBe(true)
    expect(missedAckApplies('rev-1', undefined)).toBe(false)
  })
  it('merges action acknowledgments without reverting newer decisions', () => {
    const base: MissedItem = {
      id: 'coderabbit-9', classification: 'coderabbit_only', status: 'false_positive', repository: 'org/repo',
      file: 'main.go', severity: 'unknown', title: 'Race condition', same_head: true, similarity: 0,
      adjudicated_by: 'owner-2', adjudicated_at: '2026-01-02T00:00:00Z',
    }
    // A delayed export ack adds only its marker to the newer decision.
    expect(mergeMissedExportAck(base, 'entry-1')).toEqual({ ...base, exported_entry_id: 'entry-1' })
    // A delayed adjudication snapshot older than the displayed decision
    // must not replace it or its export marker.
    const staleResult: MissedItem = { ...base, status: 'confirmed', adjudicated_by: 'owner-1', adjudicated_at: '2026-01-01T00:00:00Z' }
    expect(mergeMissedAdjudicationAck(base, staleResult).status).toBe('false_positive')
    const staleWithMarker: MissedItem = { ...staleResult, exported_entry_id: 'entry-old' }
    const displayed: MissedItem = { ...base, exported_entry_id: 'entry-new' }
    expect(mergeMissedAdjudicationAck(displayed, staleWithMarker).exported_entry_id).toBe('entry-new')
    expect(mergeMissedAdjudicationAck(base, staleWithMarker).exported_entry_id).toBe('entry-old')
    // A newer adjudication response wins, keeping any export marker the
    // displayed item already carried.
    const withMarker: MissedItem = { ...base, exported_entry_id: 'entry-9' }
    const newerResult: MissedItem = { ...staleResult, adjudicated_at: '2026-01-03T00:00:00Z' }
    const merged = mergeMissedAdjudicationAck(withMarker, newerResult)
    expect(merged.status).toBe('confirmed')
    expect(merged.exported_entry_id).toBe('entry-9')
  })
  it('surfaces service error messages', async () => {
    const fetchImpl = vi.fn(async () => jsonResponse(403, { error: { message: 'nope' } })) as unknown as typeof fetch
    await expect(loadMissedComparison(fetchImpl, 'job_id=open-x', auth)).rejects.toThrow('nope')
  })
})
