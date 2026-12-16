import { describe, expect, it } from 'vitest'
import { CAPABILITY_MATRIX, probeServiceHealth } from './settings-page'

describe('settings-page health probe & capability matrix', () => {
  it('returns ok state when /healthz responds 200 with service name', async () => {
    const mockFetch = (async () =>
      new Response(JSON.stringify({ service: 'dashboard', status: 'ok' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })) as typeof fetch

    const result = await probeServiceHealth(mockFetch)
    expect(result.kind).toBe('ok')
    if (result.kind === 'ok') {
      expect(result.service).toBe('dashboard')
    }
  })

  it('returns error state when /healthz responds non-200 or throws', async () => {
    const statusFetch = (async () => new Response('down', { status: 503 })) as typeof fetch
    const statusResult = await probeServiceHealth(statusFetch)
    expect(statusResult.kind).toBe('error')
    if (statusResult.kind === 'error') {
      expect(statusResult.message).toContain('503')
    }

    const throwingFetch = (async () => {
      throw new Error('network offline')
    }) as typeof fetch
    const throwResult = await probeServiceHealth(throwingFetch)
    expect(throwResult.kind).toBe('error')
    if (throwResult.kind === 'error') {
      expect(throwResult.message).toBe('network offline')
    }
  })

  it('reports timeout when response body stalls after 200 headers', async () => {
    const stalledBodyFetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      const signal = init?.signal
      return {
        ok: true,
        status: 200,
        json: () =>
          new Promise((_resolve, reject) => {
            signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), {
              once: true,
            })
          }),
      } as unknown as Response
    }) as typeof fetch

    const result = await probeServiceHealth(stalledBodyFetch, undefined, 25)
    expect(result.kind).toBe('error')
    if (result.kind === 'error') {
      expect(result.message).toMatch(/timed out/i)
    }
  })

  it('honestly separates live, operator-token, and unavailable capabilities', () => {
    expect(CAPABILITY_MATRIX.some((row) => row.status === 'live')).toBe(true)
    expect(CAPABILITY_MATRIX.some((row) => row.status === 'auth-required')).toBe(true)
    expect(CAPABILITY_MATRIX.some((row) => row.status === 'unavailable')).toBe(true)
  })
})
