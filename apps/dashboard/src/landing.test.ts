/// <reference types="node" />
import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
const landingCss = readFileSync(new URL('./styles/landing.css', import.meta.url), 'utf-8')
const publicChromeCss = readFileSync(new URL('./styles/public-chrome.css', import.meta.url), 'utf-8')
import {
  ARCHITECTURE_TABS,
  buildDemoReviewRequest,
  DEMO_MAX_DIFF_CHARS,
  DEMO_SAMPLE_DIFF,
  DEMO_STALE_RESULT_MESSAGE,
  demoEmptyFindingsMessage,
  GITHUB_REPO_URL,
  HERO_SHOWCASE_TABS,
  INSTALL_COMMANDS,
  LANDING_FAQS,
  LANDING_INTEGRATIONS,
  LANDING_PRICING_TIERS,
  LANDING_PROOF_STATS,
  LANDING_STORY_BLOCKS,
  isDemoResultStale,
  mergeDemoReviewResults,
  mountLandingPage,
  normalizeDemoReviewPayload,
  ECOSYSTEM_TABS,
  PIPELINE_STEPS,
  PRICING_FACTS,
  PRODUCT_PILLARS,
  ROADMAP_MOCKUPS,
  routeForPath,
  runDemoReview,
  truncateNotFoundPath,
  VERIFIED_PROOF_METRICS,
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
    expect(routeForPath('/privacy')).toEqual({ page: 'privacy' })
    expect(routeForPath('/privacy/')).toEqual({ page: 'privacy' })
    expect(routeForPath('/support')).toEqual({ page: 'support' })
    expect(routeForPath('/support/')).toEqual({ page: 'support' })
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

  it('preserves dashboard, triage, automations, slack, analytics, review, verify, secure, workspace, missed-findings, and settings routes', () => {
    expect(routeForPath('/dashboard')).toEqual({ page: 'dashboard' })
    expect(routeForPath('/dashboard/')).toEqual({ page: 'dashboard' })
    expect(routeForPath('/triage')).toEqual({ page: 'triage' })
    expect(routeForPath('/triage/')).toEqual({ page: 'triage' })
    expect(routeForPath('/automations')).toEqual({ page: 'automations' })
    expect(routeForPath('/automations/')).toEqual({ page: 'automations' })
    expect(routeForPath('/slack')).toEqual({ page: 'slack' })
    expect(routeForPath('/slack/')).toEqual({ page: 'slack' })
    expect(routeForPath('/analytics')).toEqual({ page: 'analytics' })
    expect(routeForPath('/analytics/')).toEqual({ page: 'analytics' })
    expect(routeForPath('/review')).toEqual({ page: 'review' })
    expect(routeForPath('/review/')).toEqual({ page: 'review' })
    expect(routeForPath('/verify')).toEqual({ page: 'verify' })
    expect(routeForPath('/verify/')).toEqual({ page: 'verify' })
    expect(routeForPath('/secure')).toEqual({ page: 'secure' })
    expect(routeForPath('/secure/')).toEqual({ page: 'secure' })
    expect(routeForPath('/secure/attack-surface')).toEqual({ page: 'secure-attack-surface' })
    expect(routeForPath('/secure/attack-surface/')).toEqual({ page: 'secure-attack-surface' })
    expect(routeForPath('/secure/supply-chain')).toEqual({ page: 'secure-supply-chain' })
    expect(routeForPath('/secure/supply-chain/')).toEqual({ page: 'secure-supply-chain' })
    expect(routeForPath('/workspace')).toEqual({ page: 'workspace' })
    expect(routeForPath('/workspace/')).toEqual({ page: 'workspace' })
    expect(routeForPath('/missed-findings')).toEqual({ page: 'missed-findings' })
    expect(routeForPath('/missed-findings/')).toEqual({ page: 'missed-findings' })
    expect(routeForPath('/scopes')).toEqual({ page: 'scopes' })
    expect(routeForPath('/scopes/')).toEqual({ page: 'scopes' })
    expect(routeForPath('/settings')).toEqual({ page: 'settings' })
    expect(routeForPath('/settings/')).toEqual({ page: 'settings' })
    expect(routeForPath('/settings/billing')).toEqual({ page: 'settings-billing' })
    expect(routeForPath('/settings/billing/')).toEqual({ page: 'settings-billing' })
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


type StubListener = {
  type: string
  handler: (event: Record<string, unknown>) => void
}

class StubNode {
  parentNode: StubElement | null = null
  textValue = ''

  constructor(text = '') {
    this.textValue = text
  }

  get textContent(): string {
    return this.textValue
  }

  set textContent(v: string) {
    this.textValue = v
  }
}

class StubElement extends StubNode {
  tagName: string
  className = ''
  id = ''
  href = ''
  target = ''
  rel = ''
  type = ''
  name = ''
  value = ''
  htmlFor = ''
  spellcheck = false
  hidden = false
  open = false
  disabled = false
  tabIndex = 0
  children: StubNode[] = []
  attrs = new Map<string, string>()
  dataset: Record<string, string> = {}
  listeners: StubListener[] = []
  classListSet = new Set<string>()
  styleProps = new Map<string, string>()
  focused = false

  constructor(tag: string) {
    super('')
    this.tagName = tag.toUpperCase()
  }

  get isConnected(): boolean {
    return this.parentNode !== null
  }

  get style() {
    return {
      setProperty: (k: string, v: string) => {
        this.styleProps.set(k, v)
      },
    }
  }

  get classList() {
    return {
      add: (...names: string[]) => {
        for (const n of names) this.classListSet.add(n)
        this.syncClassName()
      },
      remove: (...names: string[]) => {
        for (const n of names) this.classListSet.delete(n)
        this.syncClassName()
      },
      toggle: (name: string, force?: boolean) => {
        const next = force ?? !this.classListSet.has(name)
        if (next) this.classListSet.add(name)
        else this.classListSet.delete(name)
        this.syncClassName()
        return next
      },
      contains: (name: string) => this.classListSet.has(name) || this.className.split(/\s+/).includes(name),
    }
  }

  private syncClassName(): void {
    const merged = new Set([...this.className.split(/\s+/).filter(Boolean), ...this.classListSet])
    this.className = Array.from(merged).join(' ')
  }

  override get textContent(): string {
    if (!this.children.length) return this.textValue
    return this.textValue + this.children.map((c) => c.textContent).join('')
  }

  override set textContent(v: string) {
    this.textValue = v
    this.children = []
  }

  setAttribute(name: string, value: string): void {
    this.attrs.set(name, value)
    if (name === 'id') this.id = value
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null
  }

  hasAttribute(name: string): boolean {
    return this.attrs.has(name)
  }

  append(...nodes: (StubNode | string)[]): void {
    for (const node of nodes) {
      const child = typeof node === 'string' ? new StubNode(node) : node
      child.parentNode = this
      this.children.push(child)
    }
  }

  prepend(...nodes: (StubNode | string)[]): void {
    const wrapped = nodes.map((node) => {
      const child = typeof node === 'string' ? new StubNode(node) : node
      child.parentNode = this
      return child
    })
    this.children.unshift(...wrapped)
  }

  replaceChildren(...nodes: (StubNode | string)[]): void {
    for (const child of this.children) child.parentNode = null
    this.children = []
    this.textValue = ''
    this.append(...nodes)
  }

  remove(): void {
    if (!this.parentNode) return
    const idx = this.parentNode.children.indexOf(this)
    if (idx >= 0) this.parentNode.children.splice(idx, 1)
    this.parentNode = null
  }

  querySelectorAll(selector: string): StubElement[] {
    if (selector === '[data-reveal]') {
      return findStubElements(this, (el) => 'reveal' in el.dataset)
    }
    return []
  }

  addEventListener(
    type: string,
    handler: (event: Record<string, unknown>) => void,
    options?: { signal?: AbortSignal },
  ): void {
    if (options?.signal?.aborted) return
    const entry: StubListener = { type, handler }
    this.listeners.push(entry)
    options?.signal?.addEventListener(
      'abort',
      () => {
        const idx = this.listeners.indexOf(entry)
        if (idx >= 0) this.listeners.splice(idx, 1)
      },
      { once: true },
    )
  }

  click(): void {
    const event = {
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      button: 0,
      preventDefault: () => {},
    }
    for (const l of [...this.listeners]) {
      if (l.type === 'click') l.handler(event)
    }
  }

  keydown(key: string): void {
    const event = { key, preventDefault: () => {} }
    for (const l of [...this.listeners]) {
      if (l.type === 'keydown') l.handler(event)
    }
  }

  submit(): void {
    const event = { preventDefault: () => {} }
    for (const l of [...this.listeners]) {
      if (l.type === 'submit') l.handler(event)
    }
  }

  focus(): void {
    this.focused = true
    if (typeof document !== 'undefined') {
      ;(document as unknown as { activeElement: unknown }).activeElement = this
    }
  }
}

function findStubElements(root: StubElement, predicate: (el: StubElement) => boolean): StubElement[] {
  const out: StubElement[] = []
  const visit = (node: StubNode): void => {
    if (!(node instanceof StubElement)) return
    if (predicate(node)) out.push(node)
    for (const child of node.children) visit(child)
  }
  visit(root)
  return out
}

function withLandingDom<T>(fn: (root: StubElement) => T): T {
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const store = new Map<string, string>()

  const root = new StubElement('div')
  const stubDocument = {
    title: '',
    activeElement: null as unknown,
    createElement: (tag: string) => new StubElement(tag),
    createElementNS: (_ns: string, tag: string) => new StubElement(tag),
    createTextNode: (text: string) => new StubNode(text),
    getElementById: (id: string) => findStubElements(root, (el) => el.id === id)[0] ?? null,
  }
  const stubWindow = {
    location: { pathname: '/', hash: '' },
    history: { pushState: () => {} },
    sessionStorage: {
      getItem: (key: string) => store.get(key) ?? null,
      setItem: (key: string, value: string) => {
        store.set(key, value)
      },
    },
    matchMedia: () => ({
      matches: true,
      addEventListener: () => {},
      removeEventListener: () => {},
    }),
    scrollTo: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    setTimeout: globalThis.setTimeout,
    clearTimeout: globalThis.clearTimeout,
  }

  ;(globalThis as unknown as { document: unknown }).document = stubDocument
  ;(globalThis as unknown as { window: unknown }).window = stubWindow
  try {
    return fn(root)
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = origDocument
    ;(globalThis as unknown as { window: unknown }).window = origWindow
  }
}


describe('true zero-code SaaS product homepage', () => {
  it('preserves legacy exported metadata alongside new SaaS homepage data structures', () => {
    expect(HERO_SHOWCASE_TABS).toHaveLength(4)
    expect(VERIFIED_PROOF_METRICS).toHaveLength(5)
    expect(PIPELINE_STEPS).toHaveLength(4)
    expect(PRODUCT_PILLARS).toHaveLength(4)
    expect(ARCHITECTURE_TABS).toHaveLength(5)
    expect(ECOSYSTEM_TABS).toHaveLength(5)
    expect(ROADMAP_MOCKUPS).toHaveLength(4)

    expect(LANDING_PROOF_STATS.map((s) => s.value)).toEqual(['$0', '100%', 'Live'])
    expect(LANDING_PROOF_STATS[2]?.bankTotal).toBe(true)
    expect(LANDING_STORY_BLOCKS.map((s) => s.eyebrow)).toEqual([
      'ZERO NOISE',
      'BUILT-IN SECURITY',
      'SELF-LEARNING MEMORY',
    ])
    expect(LANDING_INTEGRATIONS.map((i) => i.title)).toEqual([
      'GitHub App',
      'Web Review',
      'Local CLI',
      'MCP for AI Agents',
      'Open REST API',
    ])
    expect(LANDING_PRICING_TIERS.map((t) => `${t.name}:${t.price}:${t.ctaLabel}`)).toEqual([
      'Free:$0:Sign Up Free →',
      'Pro:$15:Join Pro Waitlist →',
      'Team:$30:Join Team Waitlist →',
    ])
    expect(LANDING_PRICING_TIERS.map((t) => t.ctaHref)).toEqual([
      '/signup?plan=free',
      '/signup?plan=pro',
      '/signup?plan=team',
    ])
    expect(routeForPath('/login')).toEqual({ page: 'login' })
    expect(routeForPath('/signup')).toEqual({ page: 'signup' })
    expect(LANDING_FAQS).toHaveLength(4)
  })

  it('renders strictly zero <pre> or <textarea> blocks and zero CLI/curl code clutter on the homepage', () => {
    withLandingDom((root) => {
      const navigated: string[] = []
      const cleanup = mountLandingPage(
        root as unknown as HTMLElement,
        { page: 'landing', notFound: false, pathname: '/' },
        { onNavigate: (path) => navigated.push(path) },
      )

      // 1. Strictly ZERO <pre> blocks and ZERO <textarea> diff walls
      expect(findStubElements(root, (el) => el.tagName === 'PRE')).toHaveLength(0)
      expect(findStubElements(root, (el) => el.tagName === 'TEXTAREA')).toHaveLength(0)
      expect(findStubElements(root, (el) => el.tagName === 'CODE')).toHaveLength(0)

      // Collect all visible text in <main> and ensure zero raw shell commands
      const main = findStubElements(root, (el) => el.tagName === 'MAIN')[0]!
      const collectText = (node: StubNode): string => {
        if (node instanceof StubElement) {
          if (node.children.length === 0) return node.textContent
          return node.children.map(collectText).filter(Boolean).join(' ')
        }
        return node.textContent
      }
      const mainText = collectText(main)
      expect(mainText).not.toMatch(/\bcurl\b/i)
      expect(mainText).not.toMatch(/\bnpx\b/i)
      expect(mainText).not.toMatch(/\bnpm install\b/i)
      expect(mainText).toContain('Merge faster.')
      expect(mainText).toContain('Never ship the same bug twice.')

      // Verify rotating headline word sits in a fixed-width inline-grid slot so surrounding text never shifts
      const rotatingSlot = findStubElements(root, (el) => el.className.includes('vf-hero-h1-slot'))[0]
      expect(rotatingSlot).toBeDefined()
      expect(new Set([rotatingSlot?.dataset.sizerA, rotatingSlot?.dataset.sizerB])).toEqual(
        new Set(['exploit', 'outage']),
      )
      expect(landingCss).toMatch(/\.vf-hero-h1-slot\s*\{[^}]*display:\s*inline-grid;/s)
      expect(landingCss).toContain('content: attr(data-sizer-a);')
      expect(landingCss).toContain('content: attr(data-sizer-b);')

      // 2. Verify ONE elevated Hero Product Preview card with 2 verified alerts
      const previewCard = findStubElements(root, (el) => el.className.includes('vf-hero-preview-card'))
      expect(previewCard).toHaveLength(1)
      const verifiedPills = findStubElements(previewCard[0]!, (el) => el.className.includes('vf-verified-pill'))
      expect(verifiedPills).toHaveLength(2)

      // 2b. Verify Hero secondary "Sign Up with GitHub ↗" link uses direct OAuth full-page navigation
      const ghSignUpLink = findStubElements(
        root,
        (el) => el.className.includes('vf-hero-secondary-link') && el.textContent === 'Sign Up with GitHub ↗',
      )[0]!
      expect(ghSignUpLink).toBeDefined()
      expect(ghSignUpLink.href).toBe('/v1/auth/github/start?plan=free&next=%2Fdashboard')
      expect(ghSignUpLink.target).toBe('')
      ghSignUpLink.click()
      expect(navigated).toEqual([])

      // 3. Verify Hero PLG PR URL form navigates cleanly to /review?pr=... or /review
      const prForm = findStubElements(root, (el) => el.id === 'vf-hero-pr-form')[0]!
      const prInput = findStubElements(prForm, (el) => el.tagName === 'INPUT')[0]!
      prForm.submit()
      expect(navigated).toEqual(['/review'])

      prInput.value = 'https://github.com/veriforgeai/veriforge/pull/107'
      prForm.submit()
      expect(navigated).toEqual([
        '/review',
        `/review?pr=${encodeURIComponent('https://github.com/veriforgeai/veriforge/pull/107')}`,
      ])

      // 4. Verify 3 editorial product story blocks + bespoke SVG visuals (security ring + growth chart)
      const storyRows = findStubElements(root, (el) => el.className.includes('vf-story-row'))
      expect(storyRows).toHaveLength(3)
      const securityRing = findStubElements(root, (el) => (el.getAttribute('class') ?? el.className).includes('vf-security-ring-svg'))
      const growthChart = findStubElements(root, (el) => (el.getAttribute('class') ?? el.className).includes('vf-growth-svg'))
      expect(securityRing).toHaveLength(1)
      expect(growthChart).toHaveLength(1)

      // 5. Verify 5 visual integration cards (no code)
      const integrationCards = findStubElements(
        root,
        (el) => el.className.includes('vf-integration-card') && el.tagName === 'A',
      )
      expect(integrationCards).toHaveLength(5)

      // 6. Verify 3 commercial pricing cards with Sign Up CTAs + 4 live dashboard feature pills
      const pricingCards = findStubElements(root, (el) => el.tagName === 'ARTICLE' && el.className.includes('vf-pricing-card'))
      expect(pricingCards).toHaveLength(3)
      const featuredCards = findStubElements(root, (el) => el.className.includes('is-featured'))
      expect(featuredCards).toHaveLength(1)
      const roadmapBars = findStubElements(root, (el) => el.className.includes('vf-roadmap-bar'))
      expect(roadmapBars).toHaveLength(1)
      expect(roadmapBars[0]?.getAttribute('aria-label')).toBe('Live dashboard features')
      expect(roadmapBars[0]?.textContent).toContain('Included in your Dashboard:')
      const roadmapPills = findStubElements(
        root,
        (el) => el.className.includes('vf-roadmap-pill') && el.tagName === 'A',
      )
      expect(roadmapPills).toHaveLength(4)
      expect(roadmapPills.map((p) => p.href)).toEqual(['/triage', '/automations', '/slack', '/analytics'])
      for (const pill of roadmapPills) {
        expect(pill.textContent).not.toContain('[Mockup]')
        const liveTag = findStubElements(
          pill,
          (el) => el.className.includes('vf-roadmap-tag') && el.className.includes('is-live'),
        )
        expect(liveTag).toHaveLength(1)
        expect(liveTag[0]?.textContent).toBe('Live')
      }

      // 7. Verify centered single-column 4-question FAQ + Final CTA card
      const faqItems = findStubElements(root, (el) => el.className.includes('vf-faq-item'))
      expect(faqItems).toHaveLength(4)
      const finalCta = findStubElements(root, (el) => el.className.includes('vf-final-cta-card'))
      expect(finalCta).toHaveLength(1)

      cleanup()
    })
  })

  it('strips trailing slashes on /docs/<slug>/ subpaths while rejecting empty /docs//', () => {
    expect(routeForPath('/docs/api-reference/')).toEqual({ page: 'docs', sectionId: 'api-reference' })
    expect(routeForPath('/docs/quickstart/')).toEqual({ page: 'docs', sectionId: 'getting-started' })
    expect(routeForPath('/docs//')).toEqual({ page: 'landing', notFound: true, pathname: '/docs//' })
  })

  it('guards stale cleanup so calling an older unmount never aborts a newer mount controller', () => {
    withLandingDom((root) => {
      const navigatedB: string[] = []
      const cleanupA = mountLandingPage(
        root as unknown as HTMLElement,
        { page: 'landing', notFound: false, pathname: '/' },
      )
      const cleanupB = mountLandingPage(
        root as unknown as HTMLElement,
        { page: 'landing', notFound: false, pathname: '/' },
        { onNavigate: (path) => navigatedB.push(path) },
      )

      // Calling stale cleanupA must NOT abort mount B's listeners
      cleanupA()

      const prForm = findStubElements(root, (el) => el.id === 'vf-hero-pr-form')[0]!
      const prInput = findStubElements(prForm, (el) => el.tagName === 'INPUT')[0]!
      prInput.value = 'https://github.com/owner/repo/pull/42'
      prForm.submit()
      expect(navigatedB).toEqual([`/review?pr=${encodeURIComponent('https://github.com/owner/repo/pull/42')}`])

      cleanupB()
    })
  })

  it('skips queued initial section scroll microtask if unmounted before it runs', async () => {
    const scrollCalls: unknown[] = []
    const origDocument = globalThis.document
    const origWindow = globalThis.window
    const root = new StubElement('div')
    const stubDocument = {
      title: '',
      activeElement: null as unknown,
      createElement: (tag: string) => new StubElement(tag),
      createElementNS: (_ns: string, tag: string) => new StubElement(tag),
      createTextNode: (text: string) => new StubNode(text),
      getElementById: (id: string) => {
        const match = findStubElements(root, (el) => el.id === id)[0] ?? null
        if (match) {
          ;(match as unknown as { scrollIntoView: (arg: unknown) => void }).scrollIntoView = (arg) => {
            scrollCalls.push(arg)
          }
        }
        return match
      },
    }
    const stubWindow = {
      location: { pathname: '/features', hash: '' },
      history: { pushState: () => {} },
      sessionStorage: { getItem: () => null, setItem: () => {} },
      matchMedia: () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }),
      scrollTo: (arg: unknown) => {
        scrollCalls.push(arg)
      },
      addEventListener: () => {},
      removeEventListener: () => {},
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
    }
    ;(globalThis as unknown as { document: unknown }).document = stubDocument
    ;(globalThis as unknown as { window: unknown }).window = stubWindow
    try {
      const cleanup = mountLandingPage(root as unknown as HTMLElement, {
        page: 'landing',
        notFound: false,
        pathname: '/pricing',
        section: 'pricing',
      })
      // Dispose immediately before the queued microtask executes
      cleanup()
      await Promise.resolve()
      await Promise.resolve()
      expect(scrollCalls).toHaveLength(0)
    } finally {
      ;(globalThis as unknown as { document: unknown }).document = origDocument
      ;(globalThis as unknown as { window: unknown }).window = origWindow
    }
  })

  it('enforces solid opaque sticky header (#050608), real focus-visible outlines, and [hidden] rules', () => {
    expect(landingCss).not.toContain('outline: none')
    expect(publicChromeCss).not.toContain('outline: none')
    expect(landingCss).toContain('outline: 2px solid')
    expect(landingCss).toContain('background: #050608;')
    expect(publicChromeCss).toContain('background: #050608;')
    expect(landingCss).toContain('.vf-landing-root [hidden]')
    expect(landingCss).toContain('.vf-landing-root .vf-landing-btn[hidden]')
    expect(landingCss).toContain('.vf-roadmap-tag.is-live')
    expect(landingCss).toMatch(/\.vf-pricing-badge\s*\{[^}]*white-space:\s*nowrap;[^}]*flex-shrink:\s*0;/s)
    expect(landingCss).toMatch(/@media \(max-width: 640px\)[\s\S]*?\.vf-hero-secondary-sep\s*\{[^}]*display:\s*none;/)
    expect(landingCss).not.toContain('.vf-landing-menu-btn')
    expect(publicChromeCss).toMatch(/\.vf-landing-menu-btn\s*\{[^}]*display:\s*none;/)
    expect(publicChromeCss).toMatch(/@media \(max-width: 1080px\)[\s\S]*?\.vf-landing-menu-btn\s*\{[^}]*display:\s*inline-flex !important;/)
    expect(landingCss).toMatch(/@media \(max-width: 1080px\)[\s\S]*?\.vf-landing-nav\s*\{[^}]*display:\s*none;/)
    expect(landingCss).toMatch(/\.vf-hero-secondary-link\s*\{[^}]*color:\s*rgba\(244, 244, 245, 0\.88\);/)
    expect(landingCss).toMatch(/\.vf-hero-secondary-link:hover\s*\{[^}]*color:\s*#34d399;/)
    expect(landingCss).toMatch(/\.vf-integration-card\s*\{[^}]*min-height:\s*0;[^}]*height:\s*auto;/s)
    expect(landingCss).not.toContain('#e88b48')
    expect(landingCss).not.toContain('#f2a365')
    expect(landingCss).not.toContain('232, 139, 72')

    const pricingCopy = JSON.stringify(LANDING_PRICING_TIERS)
    expect(pricingCopy.toLowerCase()).not.toContain('mockup')
    expect(pricingCopy).toContain('Live usage meters, spend alerts & Personal API Keys')
    expect(pricingCopy).toContain('View usage & API keys →')
    expect(pricingCopy).toContain('Live Triage, Automations, Slack Bot & Analytics included')
  })

  it('carries no hardcoded Bug Bank count in landing copy; live totals come from the API', () => {
    const allLandingCopy = JSON.stringify({
      HERO_SHOWCASE_TABS,
      VERIFIED_PROOF_METRICS,
      PIPELINE_STEPS,
      ARCHITECTURE_TABS,
      LANDING_PROOF_STATS,
      LANDING_PRICING_TIERS,
      LANDING_FAQS,
    })

    // A hardcoded count goes stale every curation wave and can disagree
    // with /v1/open/bank-stats; landing copy must stay count-free and let
    // the live API total render in the proof band and bank stats section.
    expect(allLandingCopy).not.toContain('6,518')
    expect(allLandingCopy).not.toContain('6518')
    expect(allLandingCopy).not.toContain('4,730')
    expect(allLandingCopy).not.toContain('2470+')
    expect(allLandingCopy.toLowerCase()).not.toContain('zero signup')
    expect(allLandingCopy.toLowerCase()).not.toContain('no account')

    withLandingDom((root) => {
      const cleanup = mountLandingPage(
        root as unknown as HTMLElement,
        { page: 'landing', notFound: false, pathname: '/' },
      )
      const main = findStubElements(root, (el) => el.tagName === 'MAIN')[0]!
      const proofNumbers = findStubElements(main, (el) => el.className.includes('vf-proof-number'))
      const bugBankStat = proofNumbers.find((el) => el.dataset.bankTotal !== undefined)
      expect(bugBankStat).toBeDefined()
      // Placeholder until /v1/open/bank-stats resolves; never a stale count.
      expect(bugBankStat!.textContent).toBe('Live')
      expect(bugBankStat!.dataset.countSuffix).toBeUndefined()

      const growthPill = findStubElements(main, (el) => el.className.includes('vf-growth-pill'))[0]!
      expect(growthPill).toBeDefined()
      expect(growthPill.textContent).toBe('Curated Patterns')

      const previewFooter = findStubElements(main, (el) => el.className.includes('vf-preview-footer'))[0]!
      expect(previewFooter.textContent).toContain('curated Bug Patterns Bank')
      expect(previewFooter.textContent).not.toContain('6518')

      cleanup()
    })
  })
})
