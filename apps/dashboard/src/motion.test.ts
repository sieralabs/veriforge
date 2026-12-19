import { describe, expect, it } from 'vitest'
import { formatAnimatedNumber, observeReveals, prefersReducedMotion } from './motion'

type FakeRevealElement = {
  classList: {
    contains: (name: string) => boolean
    add: (name: string) => void
  }
  dataset: Record<string, string | undefined>
  textContent: string
  top: number
  getBoundingClientRect: () => { top: number; bottom: number; left: number; right: number; width: number; height: number }
}

function makeFakeRevealEl(initialTop: number): FakeRevealElement {
  const classes = new Set<string>()
  const node: FakeRevealElement = {
    classList: {
      contains: (name: string) => classes.has(name),
      add: (name: string) => {
        classes.add(name)
      },
    },
    dataset: {},
    textContent: '',
    top: initialTop,
    getBoundingClientRect() {
      return {
        top: node.top,
        bottom: node.top + 120,
        left: 0,
        right: 300,
        width: 300,
        height: 120,
      }
    },
  }
  return node
}

describe('motion utilities', () => {
  it('formats animated numbers with locale separators and affixes', () => {
    expect(formatAnimatedNumber(2000000)).toBe('2,000,000')
    expect(formatAnimatedNumber(30, '', '/hr')).toBe('30/hr')
    expect(formatAnimatedNumber(0, '$')).toBe('$0')
    expect(formatAnimatedNumber(49.6)).toBe('50')
  })

  it('returns false for prefersReducedMotion in headless Node environment', () => {
    expect(prefersReducedMotion()).toBe(false)
  })

  it('reveals elements at or above viewport immediately and uses forgiving observer margins', () => {
    const origWindow = (globalThis as Record<string, unknown>).window
    const origIO = (globalThis as Record<string, unknown>).IntersectionObserver

    let capturedOptions: IntersectionObserverInit | undefined
    let capturedCallback: IntersectionObserverCallback | undefined
    const observed: unknown[] = []
    let disconnected = false
    const scrollListeners = new Set<() => void>()

    class StubIntersectionObserver {
      constructor(cb: IntersectionObserverCallback, opts?: IntersectionObserverInit) {
        capturedCallback = cb
        capturedOptions = opts
      }
      observe(target: unknown): void {
        observed.push(target)
      }
      unobserve(): void {}
      disconnect(): void {
        disconnected = true
      }
    }

    ;(globalThis as Record<string, unknown>).window = {
      innerHeight: 900,
      matchMedia: () => ({ matches: false }),
      addEventListener: (type: string, fn: () => void) => {
        if (type === 'scroll') scrollListeners.add(fn)
      },
      removeEventListener: (type: string, fn: () => void) => {
        if (type === 'scroll') scrollListeners.delete(fn)
      },
    }
    ;(globalThis as Record<string, unknown>).IntersectionObserver = StubIntersectionObserver

    try {
      const aboveFold = makeFakeRevealEl(420)
      const belowFold = makeFakeRevealEl(1400)
      const farBelow = makeFakeRevealEl(2200)
      const fakeRoot = {
        querySelectorAll: () => [aboveFold, belowFold, farBelow],
      } as unknown as ParentNode

      const controller = new AbortController()
      observeReveals(fakeRoot, controller.signal)

      // Above-fold element reveals immediately without waiting for IntersectionObserver
      expect(aboveFold.classList.contains('is-visible')).toBe(true)
      expect(belowFold.classList.contains('is-visible')).toBe(false)
      expect(farBelow.classList.contains('is-visible')).toBe(false)

      // Observer configured with threshold 0.01 and positive 80px bottom margin
      expect(capturedOptions).toEqual({
        threshold: 0.01,
        rootMargin: '0px 0px 80px 0px',
      })
      expect(observed).toEqual([belowFold, farBelow])

      // Fast-scroll past belowFold (isIntersecting: false, top < 0) STILL reveals it!
      belowFold.top = -240
      capturedCallback!(
        [
          {
            target: belowFold as unknown as Element,
            isIntersecting: false,
            boundingClientRect: belowFold.getBoundingClientRect() as DOMRectReadOnly,
          } as IntersectionObserverEntry,
        ],
        {} as IntersectionObserver,
      )
      expect(belowFold.classList.contains('is-visible')).toBe(true)

      // Scroll fallback reveals farBelow when scrolled into view
      farBelow.top = 700
      for (const listener of [...scrollListeners]) listener()
      expect(farBelow.classList.contains('is-visible')).toBe(true)
      expect(disconnected).toBe(true)
      expect(scrollListeners.size).toBe(0)

      controller.abort()
    } finally {
      ;(globalThis as Record<string, unknown>).window = origWindow
      ;(globalThis as Record<string, unknown>).IntersectionObserver = origIO
    }
  })
})
