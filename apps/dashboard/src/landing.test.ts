import { describe, expect, it } from 'vitest'
import {
  buildDemoReviewRequest,
  DEMO_MAX_DIFF_CHARS,
  DEMO_SAMPLE_DIFF,
  DEMO_STALE_RESULT_MESSAGE,
  demoEmptyFindingsMessage,
  GITHUB_REPO_URL,
  INSTALL_COMMANDS,
  isDemoResultStale,
  mergeDemoReviewResults,
  normalizeDemoReviewPayload,
  PRICING_FACTS,
  routeForPath,
  runDemoReview,
  truncateNotFoundPath,
  type DemoReviewResult,
} from './landing'

function jsonResponse(body: unknown, status = 200, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  })
}

describe('routeForPath', () => {
  it('routes root to landing, pricing to pricing, and docs/subpaths to docs', () => {
    expect(routeForPath('/')).toEqual({ page: 'landing', notFound: false, pathname: '/' })
    expect(routeForPath('/pricing')).toEqual({ page: 'pricing' })
    expect(routeForPath('/pricing/')).toEqual({ page: 'pricing' })
    expect(routeForPath('/docs')).toEqual({ page: 'docs' })
    expect(routeForPath('/docs/')).toEqual({ page: 'docs' })
    expect(routeForPath('/docs/api-reference')).toEqual({ page: 'docs', sectionId: 'api-reference' })
    expect(routeForPath('/docs/quickstart')).toEqual({ page: 'docs', sectionId: 'getting-started' })
    expect(routeForPath('/docs/nonexistent')).toEqual({
      page: 'landing',
      notFound: true,
      pathname: '/docs/nonexistent',
    })
  })

  it('preserves dashboard, review, verify, secure, workspace, missed-findings, and settings routes', () => {
    expect(routeForPath('/dashboard')).toEqual({ page: 'dashboard' })
    expect(routeForPath('/dashboard/')).toEqual({ page: 'dashboard' })
    expect(routeForPath('/review')).toEqual({ page: 'review' })
    expect(routeForPath('/review/')).toEqual({ page: 'review' })
    expect(routeForPath('/verify')).toEqual({ page: 'verify' })
    expect(routeForPath('/verify/')).toEqual({ page: 'verify' })
    expect(routeForPath('/secure')).toEqual({ page: 'secure' })
    expect(routeForPath('/secure/')).toEqual({ page: 'secure' })
    expect(routeForPath('/workspace')).toEqual({ page: 'workspace' })
    expect(routeForPath('/workspace/')).toEqual({ page: 'workspace' })
    expect(routeForPath('/missed-findings')).toEqual({ page: 'missed-findings' })
    expect(routeForPath('/missed-findings/')).toEqual({ page: 'missed-findings' })
    expect(routeForPath('/settings')).toEqual({ page: 'settings' })
    expect(routeForPath('/settings/')).toEqual({ page: 'settings' })
  })

  it('routes unknown paths to landing with notFound set rather than dashboard', () => {
    expect(routeForPath('/nonexistent')).toEqual({
      page: 'landing',
      notFound: true,
      pathname: '/nonexistent',
    })
    expect(routeForPath('/pricing/enterprise')).toEqual({
      page: 'landing',
      notFound: true,
      pathname: '/pricing/enterprise',
    })
    expect(routeForPath('/dashboard/settings')).toEqual({
      page: 'landing',
      notFound: true,
      pathname: '/dashboard/settings',
    })
  })
})

describe('buildDemoReviewRequest', () => {
  it('builds a non-waiting diff request and preserves leading diff context spaces', () => {
    const diff = ' context line\n-old\n+new\n'
    const result = buildDemoReviewRequest(diff)
    expect(result).toEqual({ ok: true, request: { diff, wait: false } })
  })

  it('strips a single leading UTF-8 BOM and rejects BOM-only diffs', () => {
    const diff = '--- a/file.ts\n+++ b/file.ts\n@@ -1 +1 @@\n-a\n+b\n'
    expect(buildDemoReviewRequest(`\uFEFF${diff}`)).toEqual({
      ok: true,
      request: { diff, wait: false },
    })
    expect(buildDemoReviewRequest(`\uFEFF\uFEFF${diff}`)).toEqual({
      ok: true,
      request: { diff: `\uFEFF${diff}`, wait: false },
    })
    expect(buildDemoReviewRequest('\uFEFF')).toMatchObject({ ok: false })
  })

  it('rejects empty and whitespace-only input', () => {
    expect(buildDemoReviewRequest('')).toMatchObject({ ok: false })
    expect(buildDemoReviewRequest('   \n\t  ')).toMatchObject({ ok: false })
  })

  it('rejects binary NUL bytes and oversized diffs above 500,000 characters', () => {
    expect(buildDemoReviewRequest('a\0b')).toMatchObject({ ok: false })
    expect(buildDemoReviewRequest('x'.repeat(DEMO_MAX_DIFF_CHARS))).toMatchObject({ ok: true })
    const oversized = buildDemoReviewRequest('x'.repeat(DEMO_MAX_DIFF_CHARS + 1))
    expect(oversized.ok).toBe(false)
    if (!oversized.ok) {
      expect(oversized.error).toContain('500,000')
    }
  })

  it('ships a syntactically valid unified diff sample with exact hunk counts', () => {
    const lines = DEMO_SAMPLE_DIFF.trimEnd().split('\n')
    expect(lines[0]).toMatch(/^diff --git a\/.+ b\/.+$/)
    expect(lines[1]).toMatch(/^--- a\/.+$/)
    expect(lines[2]).toMatch(/^\+\+\+ b\/.+$/)
    const hunkMatch = /^@@ -\d+,(\d+) \+\d+,(\d+) @@/.exec(lines[3] ?? '')
    expect(hunkMatch).not.toBeNull()
    const body = lines.slice(4)
    const oldCount = body.filter((line) => line.startsWith(' ') || line.startsWith('-')).length
    const newCount = body.filter((line) => line.startsWith(' ') || line.startsWith('+')).length
    expect(oldCount).toBe(Number(hunkMatch![1]))
    expect(newCount).toBe(Number(hunkMatch![2]))
  })
})

describe('normalizeDemoReviewPayload', () => {
  it('preserves well-formed results including citation_verified, coverage, and rate_limit', () => {
    const normalized = normalizeDemoReviewPayload({
      job_id: 'open-1234',
      status: 'completed',
      model_status: 'reviewed',
      model: 'veriforge-model',
      files_reviewed: 1,
      truncated: false,
      warnings: ['  trimmed warning  ', 42, '', null],
      rate_limit: { limit: 30, remaining: 29, reset_at: '2026-12-16T08:00:00Z' },
      coverage: {
        chunks_total: 1,
        chunks_reviewed: 1,
        chunks_failed: 0,
        files_total: 1,
        files_reviewed: 1,
        complete: true,
        failed_chunks: [],
        citations_verified: 1,
        citations_dropped: 0,
      },
      findings: [
        {
          severity: 'HIGH',
          title: 'SQL injection via string concatenation',
          file: 'internal/users/store.go',
          line: 9,
          evidence: 'email is concatenated directly into SQL query string.',
          citation_verified: true,
        },
      ],
    })

    expect(normalized).toEqual({
      job_id: 'open-1234',
      status: 'completed',
      model_status: 'reviewed',
      model: 'veriforge-model',
      files_reviewed: 1,
      truncated: false,
      warnings: ['trimmed warning'],
      rate_limit: { limit: 30, remaining: 29, reset_at: '2026-12-16T08:00:00Z' },
      coverage: {
        chunks_total: 1,
        chunks_reviewed: 1,
        chunks_failed: 0,
        files_total: 1,
        files_reviewed: 1,
        complete: true,
        failed_chunks: [],
        citations_verified: 1,
        citations_dropped: 0,
      },
      findings: [
        {
          severity: 'high',
          title: 'SQL injection via string concatenation',
          file: 'internal/users/store.go',
          line: 9,
          evidence: 'email is concatenated directly into SQL query string.',
          citation_verified: true,
        },
      ],
    })
  })

  it('drops malformed findings and never fabricates missing fields', () => {
    const normalized = normalizeDemoReviewPayload({
      job_id: 'open-5678',
      status: 'completed',
      findings: [
        null,
        'not-an-object',
        [],
        { severity: 'high' },
        { severity: 'high', title: '   ' },
        { severity: 'bogus', title: 'Unknown severity' },
        { title: 'Missing severity' },
        {
          severity: 'medium',
          title: 'Unchecked scan error',
          file: 'internal/users/store.go',
          line: 0,
          citation_verified: 'yes',
        },
      ],
    })

    expect(normalized).not.toBeNull()
    expect(normalized!.findings).toEqual([
      {
        severity: 'medium',
        title: 'Unchecked scan error',
        file: 'internal/users/store.go',
      },
    ])
  })

  it('handles non-object payloads and invalid envelopes defensively', () => {
    expect(normalizeDemoReviewPayload(null)).toBeNull()
    expect(normalizeDemoReviewPayload(undefined)).toBeNull()
    expect(normalizeDemoReviewPayload('oops')).toBeNull()
    expect(normalizeDemoReviewPayload(123)).toBeNull()
    expect(normalizeDemoReviewPayload([])).toBeNull()
    expect(normalizeDemoReviewPayload({ status: 'completed' })).toBeNull()
    expect(normalizeDemoReviewPayload({ job_id: 'open-1', status: 'weird' })).toBeNull()
  })

  it('filters warnings strictly to non-empty strings, ignores malformed coverage, and rejects non-integer counts', () => {
    const normalized = normalizeDemoReviewPayload({
      job_id: 'open-9999',
      status: 'completed',
      files_reviewed: 1.5,
      warnings: [123, {}, null, '   ', 'kept'],
      coverage: {
        chunks_total: 1.5,
        chunks_reviewed: 1,
        chunks_failed: 0,
        files_total: 1,
        files_reviewed: 1,
        complete: true,
        failed_chunks: [],
      },
      rate_limit: { limit: 30, remaining: 2.5 },
      findings: 'not-an-array',
    })
    expect(normalized).toEqual({
      job_id: 'open-9999',
      status: 'completed',
      findings: [],
      truncated: false,
      warnings: ['kept'],
    })
  })
})

describe('mergeDemoReviewResults and demoEmptyFindingsMessage', () => {
  it('retains initial warnings, truncation, coverage, and rate_limit across polls', () => {
    const initial: DemoReviewResult = {
      job_id: 'open-1',
      status: 'queued',
      findings: [],
      files_reviewed: 2,
      truncated: true,
      warnings: ['truncated input'],
      rate_limit: { limit: 30, remaining: 28 },
    }
    const polled: DemoReviewResult = {
      job_id: 'open-1',
      status: 'completed',
      findings: [],
      model_status: 'reviewed',
      truncated: false,
    }
    expect(mergeDemoReviewResults(initial, polled)).toEqual({
      job_id: 'open-1',
      status: 'completed',
      findings: [],
      model_status: 'reviewed',
      files_reviewed: 2,
      truncated: true,
      warnings: ['truncated input'],
      rate_limit: { limit: 30, remaining: 28 },
    })
  })

  it('preserves explicit zero files_reviewed when previous omitted it', () => {
    const initial: DemoReviewResult = {
      job_id: 'open-2',
      status: 'queued',
      findings: [],
      truncated: false,
    }
    const polled: DemoReviewResult = {
      job_id: 'open-2',
      status: 'completed',
      findings: [],
      files_reviewed: 0,
      truncated: false,
    }
    expect(mergeDemoReviewResults(initial, polled).files_reviewed).toBe(0)
  })

  it('accepts an explicit zero files_reviewed from a newer payload over an earlier positive count', () => {
    const initial: DemoReviewResult = {
      job_id: 'open-2b',
      status: 'queued',
      findings: [],
      files_reviewed: 2,
      truncated: false,
    }
    const polled: DemoReviewResult = {
      job_id: 'open-2b',
      status: 'completed',
      findings: [],
      files_reviewed: 0,
      truncated: false,
    }
    expect(mergeDemoReviewResults(initial, polled).files_reviewed).toBe(0)
  })

  it('distinguishes empty findings messages by model_status without claiming clean', () => {
    expect(demoEmptyFindingsMessage('skipped')).toContain('skipped')
    expect(demoEmptyFindingsMessage('failed')).toContain('failed')
    expect(demoEmptyFindingsMessage('reviewed')).toContain('No findings')
    expect(demoEmptyFindingsMessage('partial')).toContain('partial')
    expect(demoEmptyFindingsMessage(undefined)).toContain('not reported')
    for (const status of ['skipped', 'failed', 'reviewed', 'partial', undefined]) {
      expect(demoEmptyFindingsMessage(status).toLowerCase()).not.toContain('clean')
    }
  })
})

describe('verified install commands and pricing facts', () => {
  it('exports exact verified CLI, SDK, MCP, and API commands', () => {
    expect(INSTALL_COMMANDS.cliNpx).toBe('npx -y @sieralabsveriforge/cli review')
    expect(INSTALL_COMMANDS.cliGlobal).toBe('npm install -g @sieralabsveriforge/cli')
    expect(INSTALL_COMMANDS.cliBinary).toBe('veriforge')
    expect(INSTALL_COMMANDS.sdk).toBe('npm install @sieralabsveriforge/sdk')
    expect(INSTALL_COMMANDS.mcpNpx).toBe('npx -y @sieralabsveriforge/mcp')
    expect(INSTALL_COMMANDS.mcpBinary).toBe('veriforge-mcp')
    expect(INSTALL_COMMANDS.apiEndpoint).toBe('https://veriforge.sieralabs.com/v1/open/reviews')
    expect(INSTALL_COMMANDS.apiSubmitCurl).toContain('https://veriforge.sieralabs.com/v1/open/reviews')
    expect(INSTALL_COMMANDS.apiSubmitCurl).toContain('"wait":false')
    expect(INSTALL_COMMANDS.apiPollCurl).toContain('/v1/open/reviews/{job_id}')
    expect(GITHUB_REPO_URL).toBe('https://github.com/veriforgeai/veriforge')
  })

  it('exports honest open-access pricing and limit facts', () => {
    expect(PRICING_FACTS.priceLabel).toBe('$0')
    expect(PRICING_FACTS.reviewsPerHourPerIp).toBe(30)
    expect(PRICING_FACTS.maxFiles).toBe(50)
    expect(PRICING_FACTS.maxCharacters).toBe(2_000_000)
    expect(PRICING_FACTS.maxChunkCharacters).toBe(400_000)
    expect(PRICING_FACTS.maxChunks).toBe(20)
  })
})

describe('runDemoReview polling client', () => {
  it('POSTs {diff, wait:false} and polls until terminal status using mocked fetch', async () => {
    const calls: Array<{ url: string; method: string; body?: string }> = []
    const progressStatuses: string[] = []
    let now = 1_000

    const fetchFn: typeof fetch = async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      calls.push({ url, method, body: typeof init?.body === 'string' ? init.body : undefined })
      if (method === 'POST') {
        return jsonResponse({
          job_id: 'open-abc',
          status: 'queued',
          findings: [],
          files_reviewed: 1,
          truncated: false,
          rate_limit: { limit: 30, remaining: 29, reset_at: '2026-12-16T08:00:00Z' },
        })
      }
      if (calls.length === 2) {
        return jsonResponse({
          job_id: 'open-abc',
          status: 'running',
          findings: [],
          truncated: false,
        })
      }
      return jsonResponse({
        job_id: 'open-abc',
        status: 'completed',
        model_status: 'reviewed',
        model: 'test-model',
        truncated: false,
        coverage: {
          chunks_total: 1,
          chunks_reviewed: 1,
          chunks_failed: 0,
          files_total: 1,
          files_reviewed: 1,
          complete: true,
          failed_chunks: [],
          citations_verified: 1,
          citations_dropped: 0,
        },
        findings: [
          {
            severity: 'high',
            title: 'SQL string concatenation',
            file: 'internal/users/store.go',
            line: 9,
            citation_verified: true,
          },
        ],
      })
    }

    const result = await runDemoReview(
      { diff: DEMO_SAMPLE_DIFF, wait: false },
      {
        fetchFn,
        nowFn: () => now,
        sleepFn: async (ms) => {
          now += ms
        },
        onProgress: (item) => progressStatuses.push(item.status),
      },
    )

    expect(calls).toHaveLength(3)
    expect(calls[0]).toEqual({
      url: '/v1/open/reviews',
      method: 'POST',
      body: JSON.stringify({ diff: DEMO_SAMPLE_DIFF, wait: false }),
    })
    expect(calls[1]?.url).toBe('/v1/open/reviews/open-abc')
    expect(calls[2]?.url).toBe('/v1/open/reviews/open-abc')
    expect(progressStatuses).toEqual(['queued', 'running', 'completed'])
    expect(result.findings).toHaveLength(1)
    expect(result.rate_limit?.remaining).toBe(29)
    expect(result.coverage?.citations_verified).toBe(1)
  })

  it('surfaces HTTP 429 rate-limit messages with Retry-After', async () => {
    const fetchFn: typeof fetch = async () =>
      jsonResponse({ error: { message: 'too many requests' } }, 429, { 'Retry-After': '45' })

    await expect(
      runDemoReview({ diff: DEMO_SAMPLE_DIFF, wait: false }, { fetchFn }),
    ).rejects.toThrow('45 seconds')
  })

  it('surfaces network failures and invalid JSON responses honestly', async () => {
    const failingFetch: typeof fetch = async () => {
      throw new TypeError('Failed to fetch')
    }
    await expect(
      runDemoReview({ diff: DEMO_SAMPLE_DIFF, wait: false }, { fetchFn: failingFetch }),
    ).rejects.toThrow('Could not reach the review service')

    const malformedFetch: typeof fetch = async () => jsonResponse({ unexpected: true })
    await expect(
      runDemoReview({ diff: DEMO_SAMPLE_DIFF, wait: false }, { fetchFn: malformedFetch }),
    ).rejects.toThrow('unexpected response')
  })

  it('stops polling with an honest message after the client timeout elapses', async () => {
    let now = 0
    const fetchFn: typeof fetch = async () =>
      jsonResponse({ job_id: 'open-slow', status: 'running', findings: [], truncated: false })

    await expect(
      runDemoReview(
        { diff: DEMO_SAMPLE_DIFF, wait: false },
        {
          fetchFn,
          nowFn: () => now,
          sleepFn: async (ms) => {
            now += ms
          },
          pollIntervalMs: 3_000,
          timeoutMs: 9_000,
        },
      ),
    ).rejects.toThrow(/9 seconds.*open-slow/)
  })

  it('rejects mismatched job_id on poll responses and adapts non-JSON 5xx wording for diffs', async () => {
    let callCount = 0
    const mismatchedFetch: typeof fetch = async () => {
      callCount += 1
      return callCount === 1
        ? jsonResponse({ job_id: 'open-expected', status: 'queued', findings: [], truncated: false })
        : jsonResponse({ job_id: 'open-other', status: 'completed', findings: [], truncated: false })
    }
    await expect(
      runDemoReview(
        { diff: DEMO_SAMPLE_DIFF, wait: false },
        { fetchFn: mismatchedFetch, sleepFn: async () => {} },
      ),
    ).rejects.toThrow('unexpected poll response')

    const badGatewayFetch: typeof fetch = async () =>
      new Response('Bad Gateway', { status: 502, headers: { 'Content-Type': 'text/plain' } })
    await expect(
      runDemoReview({ diff: DEMO_SAMPLE_DIFF, wait: false }, { fetchFn: badGatewayFetch }),
    ).rejects.toThrow('prepare this diff')
  })

  it('aborts hung fetch requests when timeoutMs elapses', async () => {
    const hangingFetch: typeof fetch = (_input, init) =>
      new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => {
          reject(new DOMException('Aborted', 'AbortError'))
        })
      })

    await expect(
      runDemoReview(
        { diff: DEMO_SAMPLE_DIFF, wait: false },
        { fetchFn: hangingFetch, timeoutMs: 25 },
      ),
    ).rejects.toThrow('timed out')
  })

  it('times out when response.json() hangs until abort on POST or poll GET', async () => {
    const stalledPostFetch: typeof fetch = (_input, init) =>
      Promise.resolve({
        ok: true,
        status: 200,
        headers: new Headers(),
        json: () =>
          new Promise((_resolve, reject) => {
            init?.signal?.addEventListener('abort', () => {
              reject(new DOMException('Aborted', 'AbortError'))
            })
          }),
      } as unknown as Response)

    await expect(
      runDemoReview(
        { diff: DEMO_SAMPLE_DIFF, wait: false },
        { fetchFn: stalledPostFetch, timeoutMs: 25 },
      ),
    ).rejects.toThrow('timed out')

    let callCount = 0
    const stalledPollFetch: typeof fetch = (_input, init) => {
      callCount += 1
      if (callCount === 1) {
        return Promise.resolve(
          jsonResponse({ job_id: 'open-stalled', status: 'queued', findings: [], truncated: false }),
        )
      }
      return Promise.resolve({
        ok: true,
        status: 200,
        headers: new Headers(),
        json: () =>
          new Promise((_resolve, reject) => {
            init?.signal?.addEventListener('abort', () => {
              reject(new DOMException('Aborted', 'AbortError'))
            })
          }),
      } as unknown as Response)
    }

    await expect(
      runDemoReview(
        { diff: DEMO_SAMPLE_DIFF, wait: false },
        { fetchFn: stalledPollFetch, pollIntervalMs: 5, timeoutMs: 30 },
      ),
    ).rejects.toThrow('timed out')
  })

  it('rejects dot-segment, slash, and whitespace job_id values before polling', async () => {
    for (const badJobId of ['.', '..', 'open/1', '../etc', 'open 1', ' open-1', 'open\t1']) {
      let calls = 0
      const fetchFn: typeof fetch = async () => {
        calls += 1
        return jsonResponse({
          job_id: badJobId,
          status: 'queued',
          findings: [],
          truncated: false,
        })
      }

      await expect(
        runDemoReview(
          { diff: DEMO_SAMPLE_DIFF, wait: false },
          { fetchFn, sleepFn: async () => {} },
        ),
      ).rejects.toThrow('invalid job ID')
      expect(calls).toBe(1)
    }
  })
})

describe('truncateNotFoundPath', () => {
  it('truncates by Unicode code points without splitting surrogate pairs', () => {
    const exactlyMaxCodePoints = `/${'🚀'.repeat(159)}`
    expect(Array.from(exactlyMaxCodePoints).length).toBe(160)
    expect(truncateNotFoundPath(exactlyMaxCodePoints)).toBe(exactlyMaxCodePoints)

    const straddlingPair = `/${'a'.repeat(155)}🚀${'b'.repeat(10)}`
    const truncatedStraddling = truncateNotFoundPath(straddlingPair)
    expect(truncatedStraddling).toBe(`/${'a'.repeat(155)}🚀…`)
    expect(Array.from(truncatedStraddling).length).toBe(158)
    expect(() => encodeURIComponent(truncatedStraddling)).not.toThrow()

    const boundaryPair = `/${'a'.repeat(156)}🚀${'b'.repeat(10)}`
    const truncatedBoundary = truncateNotFoundPath(boundaryPair)
    expect(truncatedBoundary).toBe(`/${'a'.repeat(156)}…`)
    expect(Array.from(truncatedBoundary).length).toBe(158)
    expect(() => encodeURIComponent(truncatedBoundary)).not.toThrow()
  })
})

describe('isDemoResultStale', () => {
  it('returns false when no result is displayed yet', () => {
    expect(isDemoResultStale(null, DEMO_SAMPLE_DIFF)).toBe(false)
    expect(isDemoResultStale(undefined, DEMO_SAMPLE_DIFF)).toBe(false)
    expect(isDemoResultStale(null, '')).toBe(false)
    expect(isDemoResultStale(undefined, 'diff --git a/x b/x\n')).toBe(false)
  })

  it('returns false when the current diff matches the submitted snapshot', () => {
    expect(isDemoResultStale(DEMO_SAMPLE_DIFF, DEMO_SAMPLE_DIFF)).toBe(false)
    const bomDiff = `\uFEFF${DEMO_SAMPLE_DIFF}`
    expect(isDemoResultStale(bomDiff, bomDiff)).toBe(false)
  })

  it('returns true when the current diff diverges from the submitted snapshot', () => {
    expect(isDemoResultStale(DEMO_SAMPLE_DIFF, `${DEMO_SAMPLE_DIFF}\n`)).toBe(true)
    expect(isDemoResultStale(DEMO_SAMPLE_DIFF, DEMO_SAMPLE_DIFF.replace('email', 'userEmail'))).toBe(true)
    expect(isDemoResultStale(DEMO_SAMPLE_DIFF, '')).toBe(true)
  })

  it('returns false again when the textarea is reverted to the exact submitted snapshot', () => {
    const submitted = DEMO_SAMPLE_DIFF
    const edited = `${submitted}\n+// temporary edit\n`
    expect(isDemoResultStale(submitted, edited)).toBe(true)
    const reverted = edited.slice(0, submitted.length)
    expect(isDemoResultStale(submitted, reverted)).toBe(false)
  })

  it('exports a clear stale notice message for the results panel', () => {
    expect(DEMO_STALE_RESULT_MESSAGE).toContain('previous diff')
    expect(DEMO_STALE_RESULT_MESSAGE).toContain('current diff')
  })
})
