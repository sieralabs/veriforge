import { describe, expect, it, vi } from 'vitest'
import { AdapterError, DASHBOARD_ADAPTER_CONTRACT_VERSION, createConfiguredAdapter, createHttpAdapter, normalizeJob } from './adapter'

const job = { contract_version: DASHBOARD_ADAPTER_CONTRACT_VERSION, job_id: 'job_1', repository: 'org/repo', commit_sha: 'abcdef1', mode: 'review', status: 'running', findings: [], logs: [], provenance: [] }

describe('dashboard adapter contract', () => {
  it('normalizes retrying/recovering lifecycle and evidence fields', () => {
    const normalized = normalizeJob({ ...job, status: 'recovering', recovery: { attempt: 2, max_attempts: 3, reason: 'worker retry' }, findings: [{ severity: 'high', title: 'Unsafe input', validated: true, evidence: 'trace' }], reproduction: { status: 'available', command: 'inspect', expected: 'blocked' } })
    expect(normalized.status).toBe('recovering')
    expect(normalized.recovery?.attempt).toBe(2)
    expect(normalized.findings[0].evidence).toBe('trace')
    expect(normalized.reproduction?.status).toBe('available')
  })

  it('fails closed for missing version and malformed nested fields', () => {
    expect(() => normalizeJob({ ...job, contract_version: 'dashboard-adapter/v0' })).toThrowError(AdapterError)
    expect(() => normalizeJob({ ...job, findings: [{ severity: 'unknown', title: 'drop me', validated: false }] })).toThrowError(AdapterError)
    expect(() => normalizeJob({ ...job, logs: [{ level: 'info', message: 'missing timestamp' }] })).toThrowError(AdapterError)
    expect(() => normalizeJob({ ...job, recovery: { attempt: 1, max_attempts: '3' } })).toThrowError(AdapterError)
    expect(() => normalizeJob({ ...job, recovery: { attempt: 1, max_attempts: 1.5 } })).toThrowError(AdapterError)
  })

  it('sends an injected token without exposing it in errors', async () => {
    const fetchImpl = vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify([job]), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    const adapter = createHttpAdapter({ baseUrl: 'https://api.example.test', listPath: '/reviews', fetchImpl, getAccessToken: () => 'secret-token' })
    await adapter.listJobs()
    const request = fetchImpl.mock.calls[0][1] as RequestInit
    expect(new Headers(request.headers).get('Authorization')).toBe('Bearer secret-token')
    expect(JSON.stringify(fetchImpl.mock.calls)).not.toContain('AdapterError')
  })

  it('rejects bearer authentication over plaintext HTTP before network access', async () => {
    const fetchImpl = vi.fn<typeof fetch>()
    const adapter = createHttpAdapter({ baseUrl: 'http://api.example.test', listPath: '/reviews', fetchImpl, getAccessToken: () => 'secret-token' })
    await expect(adapter.listJobs()).rejects.toMatchObject({ code: 'invalid_response' })
    expect(fetchImpl).not.toHaveBeenCalled()
  })

  it('rejects a request URL that escapes the configured service origin', async () => {
    const fetchImpl = vi.fn<typeof fetch>()
    const adapter = createHttpAdapter({ baseUrl: 'https://api.example.test', listPath: '@evil.example.test/reviews', fetchImpl })
    await expect(adapter.listJobs()).rejects.toMatchObject({ code: 'invalid_response' })
    expect(fetchImpl).not.toHaveBeenCalled()
  })

  it('rejects relative service base URLs before network access', async () => {
    const fetchImpl = vi.fn<typeof fetch>()
    expect(() => createHttpAdapter({ baseUrl: '/api', listPath: '/reviews', fetchImpl })).toThrowError(AdapterError)
    expect(fetchImpl).not.toHaveBeenCalled()
  })

  it('passes the list abort signal to the fetch implementation', async () => {
    const fetchImpl = vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify([job]), { status: 200 }))
    const adapter = createHttpAdapter({ baseUrl: 'https://api.example.test', listPath: '/reviews', fetchImpl })
    const controller = new AbortController()
    await adapter.listJobs(controller.signal)
    expect((fetchImpl.mock.calls[0][1] as RequestInit).signal).toBe(controller.signal)
  })

  it('blocks redirects instead of following a different service origin', async () => {
    const fetchImpl = vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify([job]), { status: 200 }))
    const adapter = createHttpAdapter({ baseUrl: 'https://api.example.test', listPath: '/reviews', fetchImpl })
    await adapter.listJobs()
    expect((fetchImpl.mock.calls[0][1] as RequestInit).redirect).toBe('error')
  })

  it('maps auth failures to a safe adapter error', async () => {
    const fetchImpl = vi.fn<typeof fetch>().mockResolvedValue(new Response('unauthorized', { status: 401 }))
    await expect(createHttpAdapter({ baseUrl: 'https://api.example.test', listPath: '/reviews', fetchImpl }).listJobs()).rejects.toMatchObject({ code: 'auth_required', message: 'Sign-in is required to view review jobs.' })
  })

  it('exposes only explicitly configured optional capabilities', () => {
    const fetchImpl = vi.fn<typeof fetch>()
    const adapter = createHttpAdapter({ baseUrl: 'https://api.example.test', listPath: '/reviews', cancelPath: (id) => `/reviews/${id}/cancel`, retryPath: (id) => `/reviews/${id}/retry`, logsPath: (id) => `/reviews/${id}/logs`, fetchImpl })
    expect(adapter.capabilities).toMatchObject({ list: true, cancel: true, retry: true, logs: true })
    expect(adapter.capabilities).not.toHaveProperty('reproduction')
    expect(adapter.getReproduction).toBeUndefined()
  })

  it('does not invent a list endpoint when live config omits one', async () => {
    const adapter = createConfiguredAdapter({ VITE_VERIFORGE_DASHBOARD_ADAPTER: 'live', VITE_VERIFORGE_API_BASE_URL: 'https://api.example.test' })
    await expect(adapter.listJobs()).rejects.toMatchObject({ code: 'contract_unwired' })
  })

  it('defers an absent live base URL to the visible adapter error path', async () => {
    const adapter = createConfiguredAdapter({ VITE_VERIFORGE_DASHBOARD_ADAPTER: 'live' })
    expect(adapter.source).toBe('http')
    await expect(adapter.listJobs()).rejects.toMatchObject({ code: 'contract_unwired', message: 'Live dashboard service configuration is not available until its backend contract is published.' })
  })

  it('keeps demo mode opt-in to live configuration', async () => {
    const configured = createConfiguredAdapter({ VITE_VERIFORGE_DASHBOARD_ADAPTER: undefined })
    expect(configured.source).toBe('demo')
    expect((await configured.listJobs())[0].contract_version).toBe(DASHBOARD_ADAPTER_CONTRACT_VERSION)
  })
})
