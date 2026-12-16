export type HealthCheckState =
  | Readonly<{ kind: 'checking' }>
  | Readonly<{ kind: 'ok'; service: string; checkedAt: string }>
  | Readonly<{ kind: 'error'; message: string; checkedAt: string }>

export const HEALTH_PROBE_TIMEOUT_MS = 8_000

export async function probeServiceHealth(
  fetchImpl: typeof fetch = fetch,
  signal?: AbortSignal,
  timeoutMs = HEALTH_PROBE_TIMEOUT_MS,
): Promise<HealthCheckState> {
  const checkedAt = new Date().toISOString()
  const timeoutController = new AbortController()
  let timedOut = false
  const onParentAbort = (): void => timeoutController.abort()
  if (signal?.aborted) {
    return { kind: 'error', message: 'Health check cancelled.', checkedAt }
  }
  signal?.addEventListener('abort', onParentAbort, { once: true })
  const timer = globalThis.setTimeout(() => {
    timedOut = true
    timeoutController.abort()
  }, timeoutMs)

  try {
    const response = await fetchImpl('/healthz', {
      headers: { Accept: 'application/json' },
      signal: timeoutController.signal,
    })
    if (!response.ok) {
      return { kind: 'error', message: `Health endpoint returned HTTP ${response.status}.`, checkedAt }
    }
    let service = 'dashboard'
    try {
      const data = (await response.json()) as Record<string, unknown>
      if (typeof data?.service === 'string' && data.service.trim()) {
        service = data.service.trim()
      }
    } catch (parseError) {
      if (timeoutController.signal.aborted) {
        throw parseError
      }
      // Plain 200 OK is still healthy.
    }
    return { kind: 'ok', service, checkedAt }
  } catch (error) {
    if (timedOut) {
      return {
        kind: 'error',
        message: `Health probe timed out after ${Math.round(timeoutMs / 1000)}s.`,
        checkedAt,
      }
    }
    return {
      kind: 'error',
      message: error instanceof Error ? error.message : 'Unable to reach /healthz.',
      checkedAt,
    }
  } finally {
    globalThis.clearTimeout(timer)
    signal?.removeEventListener('abort', onParentAbort)
  }
}
