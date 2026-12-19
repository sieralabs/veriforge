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

const REVEAL_ROOT_MARGIN_PX = 80

function currentViewportHeight(): number {
  if (typeof window !== 'undefined' && typeof window.innerHeight === 'number' && window.innerHeight > 0) {
    return window.innerHeight
  }
  return 900
}

function isAtOrAboveRevealFold(el: HTMLElement): boolean {
  if (typeof el.getBoundingClientRect !== 'function') return false
  const rect = el.getBoundingClientRect()
  if (!rect || !Number.isFinite(rect.top)) return false
  return rect.top <= currentViewportHeight() + REVEAL_ROOT_MARGIN_PX
}

export function observeReveals(root: ParentNode, signal?: AbortSignal): () => void {
  const targets = Array.from(root.querySelectorAll<HTMLElement>('[data-reveal]'))
  if (!targets.length) return () => undefined

  const revealElement = (el: HTMLElement): void => {
    if (el.classList.contains('is-visible')) return
    el.classList.add('is-visible')
    const rawCount = el.dataset?.countTarget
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

  const remaining = new Set<HTMLElement>()
  for (const el of targets) {
    if (isAtOrAboveRevealFold(el)) {
      revealElement(el)
    } else {
      remaining.add(el)
    }
  }

  if (!remaining.size) {
    return () => undefined
  }

  let scrollRafId = 0
  let cleanedUp = false

  const cleanup = (): void => {
    if (cleanedUp) return
    cleanedUp = true
    observer.disconnect()
    if (scrollRafId && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(scrollRafId)
      scrollRafId = 0
    }
    if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
      window.removeEventListener('scroll', onScroll)
      window.removeEventListener('resize', onScroll)
    }
  }

  const markRevealed = (el: HTMLElement): void => {
    revealElement(el)
    observer.unobserve(el)
    remaining.delete(el)
    if (!remaining.size) {
      cleanup()
    }
  }

  const observer = new IntersectionObserver(
    (entries) => {
      const foldY = currentViewportHeight() + REVEAL_ROOT_MARGIN_PX
      for (const entry of entries) {
        const target = entry.target as HTMLElement
        if (!remaining.has(target)) continue
        const top = entry.boundingClientRect?.top
        if (entry.isIntersecting || (typeof top === 'number' && top <= foldY)) {
          markRevealed(target)
        }
      }
    },
    { threshold: 0.01, rootMargin: `0px 0px ${REVEAL_ROOT_MARGIN_PX}px 0px` },
  )

  const checkRemaining = (): void => {
    scrollRafId = 0
    if (cleanedUp || signal?.aborted) return
    for (const el of Array.from(remaining)) {
      if (isAtOrAboveRevealFold(el)) {
        markRevealed(el)
      }
    }
  }

  const onScroll = (): void => {
    if (cleanedUp || !remaining.size) return
    if (typeof requestAnimationFrame === 'function') {
      if (!scrollRafId) {
        scrollRafId = requestAnimationFrame(checkRemaining)
      }
    } else {
      checkRemaining()
    }
  }

  for (const el of remaining) {
    observer.observe(el)
  }

  if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
    window.addEventListener('scroll', onScroll, { passive: true })
    window.addEventListener('resize', onScroll, { passive: true })
  }

  signal?.addEventListener('abort', cleanup, { once: true })
  return cleanup
}
