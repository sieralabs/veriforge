import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  evaluateGrowthCurvePoint,
  HERO_HEADLINE_SLIDES,
  mountLandingLivingUi,
  securityDashOffsetForPercent,
} from './landing-living-ui'

class FakeClassList {
  private readonly set = new Set<string>()
  add(...tokens: string[]): void {
    for (const t of tokens) this.set.add(t)
  }
  remove(...tokens: string[]): void {
    for (const t of tokens) this.set.delete(t)
  }
  toggle(token: string, force?: boolean): boolean {
    if (force === undefined) {
      if (this.set.has(token)) {
        this.set.delete(token)
        return false
      }
      this.set.add(token)
      return true
    }
    if (force) this.set.add(token)
    else this.set.delete(token)
    return force
  }
  contains(token: string): boolean {
    return this.set.has(token)
  }
}

class FakeElement {
  className = ''
  textContent = ''
  dataset: Record<string, string> = {}
  classList = new FakeClassList()
  children: FakeElement[] = []
  attrs = new Map<string, string>()
  style = {
    props: new Map<string, string>(),
    setProperty: (k: string, v: string) => {
      this.style.props.set(k, v)
    },
  }

  constructor(className = '') {
    this.className = className
    for (const token of className.split(/\s+/).filter(Boolean)) {
      this.classList.add(token)
    }
  }

  append(...nodes: unknown[]): void {
    for (const n of nodes) {
      if (n instanceof FakeElement) this.children.push(n)
      else if (n && typeof n === 'object' && 'textContent' in n) {
        this.textContent += String((n as { textContent: string }).textContent)
      }
    }
  }

  replaceChildren(...nodes: unknown[]): void {
    this.children = []
    this.textContent = ''
    this.append(...nodes)
  }

  setAttribute(name: string, value: string): void {
    this.attrs.set(name, value)
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null
  }

  addEventListener(): void {}

  querySelectorAll(selector: string): FakeElement[] {
    const parts = selector.split(',').map((s) => s.trim()).filter(Boolean)
    const out: FakeElement[] = []
    const walk = (node: FakeElement): void => {
      for (const child of node.children) {
        const matches = parts.some((sel) => {
          const classes = sel.split('.').filter(Boolean)
          return classes.length > 0 && classes.every((c) => child.classList.contains(c))
        })
        if (matches) out.push(child)
        walk(child)
      }
    }
    walk(this)
    return out
  }

  querySelector(selector: string): FakeElement | null {
    return this.querySelectorAll(selector)[0] ?? null
  }
}

function buildSecurityCardFixture(): {
  root: FakeElement
  stage: FakeElement
  score: FakeElement
  label: FakeElement
  progress: FakeElement
  marks: FakeElement[]
} {
  const root = new FakeElement('vf-landing-root')
  const stage = new FakeElement('vf-visual-stage vf-visual-security-card')
  const progress = new FakeElement('vf-security-ring-progress')
  const score = new FakeElement('vf-security-ring-score')
  const label = new FakeElement('vf-security-ring-label')
  const marks: FakeElement[] = []

  stage.append(progress, score, label)
  for (let i = 0; i < 3; i += 1) {
    const row = new FakeElement('vf-security-check-row')
    const mark = new FakeElement('vf-security-check-mark')
    row.append(mark)
    marks.push(mark)
    stage.append(row)
  }
  root.append(stage)
  return { root, stage, score, label, progress, marks }
}

describe('landing-living-ui', () => {
  const origWindow = globalThis.window
  const origDocument = globalThis.document

  afterEach(() => {
    vi.useRealTimers()
    ;(globalThis as Record<string, unknown>).window = origWindow
    ;(globalThis as Record<string, unknown>).document = origDocument
  })

  it('evaluates cubic Bezier growth curve endpoints accurately and clamps t', () => {
    expect(evaluateGrowthCurvePoint(0)).toEqual({ x: 14, y: 128 })
    expect(evaluateGrowthCurvePoint(-1)).toEqual({ x: 14, y: 128 })
    expect(evaluateGrowthCurvePoint(0.5)).toEqual({ x: 174, y: 82 })
    expect(evaluateGrowthCurvePoint(1)).toEqual({ x: 342, y: 22 })
    expect(evaluateGrowthCurvePoint(2)).toEqual({ x: 342, y: 22 })
  })

  it('computes SVG stroke-dashoffset accurately for security ring percentages', () => {
    expect(securityDashOffsetForPercent(0)).toBe(351.86)
    expect(securityDashOffsetForPercent(100)).toBe(0)
    expect(securityDashOffsetForPercent(98)).toBe(7.04)
    expect(securityDashOffsetForPercent(-10)).toBe(351.86)
    expect(securityDashOffsetForPercent(150)).toBe(0)
  })

  it('advances security ring telemetry logically and restores cleanly on abort', () => {
    vi.useFakeTimers()
    ;(globalThis as Record<string, unknown>).window = {
      matchMedia: () => ({ matches: false }),
    }
    ;(globalThis as Record<string, unknown>).document = {
      hidden: false,
      addEventListener: () => undefined,
      createElement: () => new FakeElement(),
      createTextNode: (t: string) => ({ textContent: t }),
    }

    const { root, stage, score, label, marks } = buildSecurityCardFixture()
    const controller = new AbortController()

    mountLandingLivingUi(root as unknown as ParentNode, controller.signal)

    // Initial paint is immediately in calm 98% Protected state
    expect(score.textContent).toBe('98%')
    expect(label.textContent).toBe('Protected')
    expect(marks.map((m) => m.textContent)).toEqual(['✓', '✓', '✓'])

    // After 700ms audit begins scanning
    vi.advanceTimersByTime(750)
    expect(stage.dataset.securityPhase).toBe('scanning')
    expect(label.textContent).toBe('Scanning…')
    expect(score.textContent).toBe('12%')

    // Progress through all 3 checks -> returns to 98% Protected
    vi.advanceTimersByTime(3500)
    expect(stage.dataset.securityPhase).toBe('protected')
    expect(score.textContent).toBe('98%')
    expect(label.textContent).toBe('Protected')
    expect(marks.map((m) => m.textContent)).toEqual(['✓', '✓', '✓'])

    // Abort stops all timers cleanly
    controller.abort()
    vi.advanceTimersByTime(10000)
    expect(stage.dataset.securityPhase).toBe('protected')
    expect(score.textContent).toBe('98%')
  })

  it('stays static in final verified state when prefers-reduced-motion is enabled', () => {
    vi.useFakeTimers()
    ;(globalThis as Record<string, unknown>).window = {
      matchMedia: (q: string) => ({ matches: q.includes('prefers-reduced-motion') }),
    }
    ;(globalThis as Record<string, unknown>).document = {
      hidden: false,
      addEventListener: () => undefined,
    }

    const { root, stage, score, label } = buildSecurityCardFixture()
    const controller = new AbortController()

    mountLandingLivingUi(root as unknown as ParentNode, controller.signal)
    vi.advanceTimersByTime(5000)

    expect(stage.dataset.securityPhase).toBe('protected')
    expect(score.textContent).toBe('98%')
    expect(label.textContent).toBe('Protected')
    controller.abort()
  })

  it('rotates hero capability headline and synced badge text cleanly and stops on abort', () => {
    vi.useFakeTimers()
    ;(globalThis as Record<string, unknown>).window = {
      matchMedia: () => ({ matches: false }),
    }
    ;(globalThis as Record<string, unknown>).document = {
      hidden: false,
      addEventListener: () => undefined,
    }

    const root = new FakeElement('vf-landing-root')
    const header = new FakeElement('vf-hero-header')
    const badgeText = new FakeElement('vf-hero-badge-text')
    const rotator = new FakeElement('vf-hero-h1-accent vf-hero-h1-rotator')
    header.append(badgeText, rotator)
    root.append(header)

    const controller = new AbortController()
    mountLandingLivingUi(root as unknown as ParentNode, controller.signal)

    expect(HERO_HEADLINE_SLIDES.length).toBeGreaterThanOrEqual(5)
    expect(rotator.textContent).toBe('Never ship the same bug twice.')
    expect(rotator.dataset.heroRotateIndex).toBe('0')
    expect(badgeText.textContent).toBe(HERO_HEADLINE_SLIDES[0]!.badge)

    // Advances to capability #2 (security)
    vi.advanceTimersByTime(2700)
    expect(rotator.textContent).toBe(HERO_HEADLINE_SLIDES[1]!.headline)
    expect(rotator.dataset.heroRotateIndex).toBe('1')
    expect(badgeText.textContent).toBe(HERO_HEADLINE_SLIDES[1]!.badge)

    // Advances to capability #3 (citation-verify)
    vi.advanceTimersByTime(3300)
    expect(rotator.textContent).toBe(HERO_HEADLINE_SLIDES[2]!.headline)
    expect(rotator.dataset.heroRotateIndex).toBe('2')

    // Abort halts further cycling cleanly
    controller.abort()
    vi.advanceTimersByTime(10000)
    expect(rotator.dataset.heroRotateIndex).toBe('2')
  })

  it('keeps hero headline static when prefers-reduced-motion is enabled', () => {
    vi.useFakeTimers()
    ;(globalThis as Record<string, unknown>).window = {
      matchMedia: (q: string) => ({ matches: q.includes('prefers-reduced-motion') }),
    }
    ;(globalThis as Record<string, unknown>).document = {
      hidden: false,
      addEventListener: () => undefined,
    }

    const root = new FakeElement('vf-landing-root')
    const rotator = new FakeElement('vf-hero-h1-accent vf-hero-h1-rotator')
    root.append(rotator)

    const controller = new AbortController()
    mountLandingLivingUi(root as unknown as ParentNode, controller.signal)
    vi.advanceTimersByTime(10000)

    expect(rotator.textContent).toBe('Never ship the same bug twice.')
    expect(rotator.dataset.heroRotateIndex).toBe('0')
    controller.abort()
  })
})
