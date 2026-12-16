/** Shared motion utilities with strict prefers-reduced-motion compliance. */

export function prefersReducedMotion(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches
  )
}

export function formatAnimatedNumber(value: number, prefix = '', suffix = ''): string {
  return `${prefix}${Math.round(value).toLocaleString('en-US')}${suffix}`
}

export type AnimateCounterOptions = Readonly<{
  prefix?: string
  suffix?: string
  durationMs?: number
  signal?: AbortSignal
}>

export function animateCounter(
  element: HTMLElement,
  target: number,
  options: AnimateCounterOptions = {},
): void {
  const prefix = options.prefix ?? ''
  const suffix = options.suffix ?? ''
  const durationMs = options.durationMs ?? 540

  if (
    !Number.isFinite(target) ||
    target <= 0 ||
    prefersReducedMotion() ||
    typeof requestAnimationFrame !== 'function'
  ) {
    element.textContent = formatAnimatedNumber(target, prefix, suffix)
    return
  }

  let rafId = 0
  const startedAt = typeof performance !== 'undefined' ? performance.now() : Date.now()
  const signal = options.signal

  const stop = (): void => {
    if (rafId) {
      cancelAnimationFrame(rafId)
      rafId = 0
    }
  }

  if (signal?.aborted) {
    element.textContent = formatAnimatedNumber(target, prefix, suffix)
    return
  }
  signal?.addEventListener('abort', stop, { once: true })

  const step = (now: number): void => {
    if (signal?.aborted) return
    const progress = Math.min(1, Math.max(0, (now - startedAt) / durationMs))
    const eased = 1 - Math.pow(1 - progress, 3)
    element.textContent = formatAnimatedNumber(target * eased, prefix, suffix)
    if (progress < 1) {
      rafId = requestAnimationFrame(step)
    } else {
      rafId = 0
      element.textContent = formatAnimatedNumber(target, prefix, suffix)
    }
  }

  element.textContent = formatAnimatedNumber(0, prefix, suffix)
  rafId = requestAnimationFrame(step)
}

export function observeReveals(root: ParentNode, signal?: AbortSignal): () => void {
  const targets = Array.from(root.querySelectorAll<HTMLElement>('[data-reveal]'))
  if (!targets.length) return () => undefined

  const revealElement = (el: HTMLElement): void => {
    if (el.classList.contains('is-visible')) return
    el.classList.add('is-visible')
    const rawCount = el.dataset.countTarget
    if (rawCount !== undefined) {
      const parsed = Number(rawCount)
      if (Number.isFinite(parsed)) {
        animateCounter(el, parsed, {
          prefix: el.dataset.countPrefix ?? '',
          suffix: el.dataset.countSuffix ?? '',
          signal,
        })
      }
    }
  }

  if (prefersReducedMotion() || typeof IntersectionObserver !== 'function') {
    for (const el of targets) revealElement(el)
    return () => undefined
  }

  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting && entry.target instanceof HTMLElement) {
          revealElement(entry.target)
          observer.unobserve(entry.target)
        }
      }
    },
    { threshold: 0.08, rootMargin: '0px 0px -32px 0px' },
  )

  for (const el of targets) {
    observer.observe(el)
  }

  const cleanup = (): void => {
    observer.disconnect()
  }
  signal?.addEventListener('abort', cleanup, { once: true })
  return cleanup
}
