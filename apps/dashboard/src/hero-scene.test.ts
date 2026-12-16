import { describe, expect, it, vi } from 'vitest'
import {
  buildLatticeGeometryData,
  clampFrameDeltaSeconds,
  decideHeroSceneMode,
  resolveHeroQuality,
  stepDampedParallax,
  type HeroEnvironment,
} from './hero-scene-config'
import { mountHeroBackdrop, type HeroSceneModule } from './hero-scene-loader'

const desktopEnv: HeroEnvironment = {
  hasWindow: true,
  hasWebGL: true,
  prefersReducedMotion: false,
  saveData: false,
  viewportWidth: 1440,
  coarsePointer: false,
  hardwareConcurrency: 8,
}

describe('hero-scene-config', () => {
  it('falls back when reduced motion, save-data, or WebGL is unavailable', () => {
    expect(decideHeroSceneMode(desktopEnv)).toBe('webgl')
    expect(decideHeroSceneMode({ ...desktopEnv, prefersReducedMotion: true })).toBe('fallback')
    expect(decideHeroSceneMode({ ...desktopEnv, saveData: true })).toBe('fallback')
    expect(decideHeroSceneMode({ ...desktopEnv, hasWebGL: false })).toBe('fallback')
    expect(decideHeroSceneMode({ ...desktopEnv, hasWindow: false })).toBe('fallback')
  })

  it('resolves mobile, tablet, and desktop quality tiers safely', () => {
    const mobile = resolveHeroQuality({ ...desktopEnv, viewportWidth: 390, coarsePointer: true })
    expect(mobile.tier).toBe('low')
    expect(mobile.cols * mobile.rows).toBe(216)
    expect(mobile.antialias).toBe(false)
    expect(mobile.maxDpr).toBe(1.5)

    const tablet = resolveHeroQuality({ ...desktopEnv, viewportWidth: 900, hardwareConcurrency: 4 })
    expect(tablet.tier).toBe('medium')
    expect(tablet.cols * tablet.rows).toBe(416)
    expect(tablet.maxDpr).toBe(1.5)

    const desktop = resolveHeroQuality(desktopEnv)
    expect(desktop.tier).toBe('high')
    expect(desktop.cols * desktop.rows).toBe(792)
    expect(desktop.antialias).toBe(true)
    expect(desktop.maxDpr).toBe(2)
  })

  it('builds deterministic finite lattice geometry with bounded accent ratio', () => {
    const profile = resolveHeroQuality(desktopEnv)
    const a = buildLatticeGeometryData(profile, 1337)
    const b = buildLatticeGeometryData(profile, 1337)

    expect(a.nodePositions.length).toBe(profile.cols * profile.rows * 3)
    expect(a.nodeMeta.length).toBe(profile.cols * profile.rows * 3)
    expect(a.filamentPositions.length).toBe(profile.filamentCount * 2 * 3)
    expect(Array.from(a.gridLinePositions)).toEqual(Array.from(b.gridLinePositions))

    for (const v of a.gridLinePositions) expect(Number.isFinite(v)).toBe(true)
    for (const v of a.nodePositions) expect(Number.isFinite(v)).toBe(true)
    for (const v of a.filamentPositions) expect(Number.isFinite(v)).toBe(true)

    let accentCount = 0
    const totalNodes = profile.cols * profile.rows
    for (let i = 0; i < totalNodes; i++) {
      if (a.nodeMeta[i * 3 + 1] === 1) accentCount++
    }
    expect(accentCount / totalNodes).toBeLessThanOrEqual(0.1)
  })

  it('clamps frame delta and monotonically damps parallax', () => {
    expect(clampFrameDeltaSeconds(-5)).toBe(0)
    expect(clampFrameDeltaSeconds(Number.NaN)).toBe(0)
    expect(clampFrameDeltaSeconds(500)).toBe(0.05)
    expect(clampFrameDeltaSeconds(16)).toBeCloseTo(0.016)

    const [x1, y1] = stepDampedParallax(0, 0, 1, -1, 0.016)
    expect(x1).toBeGreaterThan(0)
    expect(x1).toBeLessThan(1)
    expect(y1).toBeLessThan(0)
    expect(y1).toBeGreaterThan(-1)
  })
})

type StubElement = {
  className: string
  dataset: Record<string, string>
  isConnected: boolean
  attributes: Record<string, string>
  children: StubElement[]
  setAttribute: (k: string, v: string) => void
  append: (...nodes: StubElement[]) => void
  prepend: (node: StubElement) => void
}

function createStubHost(): {
  section: HTMLElement
  prepended: () => StubElement | undefined
} {
  let firstChild: StubElement | undefined
  const makeStub = (): StubElement => ({
    className: '',
    dataset: {},
    isConnected: true,
    attributes: {},
    children: [],
    setAttribute(k, v) {
      this.attributes[k] = v
    },
    append(...nodes) {
      this.children.push(...nodes)
    },
    prepend(node) {
      firstChild = node
      this.children.unshift(node)
    },
  })

  const origDocument = globalThis.document
  ;(globalThis as unknown as { document: { createElement: () => StubElement } }).document = {
    createElement: () => makeStub(),
  }
  const section = makeStub() as unknown as HTMLElement
  ;(section as unknown as { __restore?: () => void }).__restore = () => {
    ;(globalThis as unknown as { document: Document }).document = origDocument
  }
  return { section, prepended: () => firstChild }
}

describe('hero-scene-loader', () => {
  it('skips lazy import when prefers-reduced-motion or WebGL is disabled', () => {
    const stub = createStubHost()
    const loadScene = vi.fn<() => Promise<HeroSceneModule>>()
    const controller = new AbortController()
    try {
      mountHeroBackdrop(stub.section, {
        signal: controller.signal,
        readEnvironment: () => ({ ...desktopEnv, prefersReducedMotion: true }),
        loadScene,
        scheduleIdle: (fn) => fn(),
      })
      expect(stub.prepended()?.dataset.heroRenderer).toBe('fallback')
      expect(loadScene).not.toHaveBeenCalled()
    } finally {
      ;(stub.section as unknown as { __restore?: () => void }).__restore?.()
    }
  })

  it('prevents mounting when aborted before dynamic import resolves', async () => {
    const stub = createStubHost()
    const controller = new AbortController()
    let resolveLoad!: (mod: HeroSceneModule) => void
    const mountHeroWebGLScene = vi.fn()
    try {
      mountHeroBackdrop(stub.section, {
        signal: controller.signal,
        readEnvironment: () => desktopEnv,
        scheduleIdle: (fn) => fn(),
        loadScene: () =>
          new Promise<HeroSceneModule>((resolve) => {
            resolveLoad = resolve
          }),
      })
      controller.abort()
      resolveLoad({ mountHeroWebGLScene })
      await Promise.resolve()
      await Promise.resolve()
      expect(mountHeroWebGLScene).not.toHaveBeenCalled()
      expect(stub.prepended()?.dataset.heroRenderer).toBe('fallback')
    } finally {
      ;(stub.section as unknown as { __restore?: () => void }).__restore?.()
    }
  })

  it('activates webgl renderer and disposes once on cleanup', async () => {
    const stub = createStubHost()
    const controller = new AbortController()
    const dispose = vi.fn()
    try {
      const cleanup = mountHeroBackdrop(stub.section, {
        signal: controller.signal,
        readEnvironment: () => desktopEnv,
        scheduleIdle: (fn) => fn(),
        loadScene: async () => ({
          mountHeroWebGLScene: () => ({ dispose }),
        }),
      })
      await Promise.resolve()
      await Promise.resolve()
      expect(stub.prepended()?.dataset.heroRenderer).toBe('webgl')
      cleanup()
      controller.abort()
      expect(dispose).toHaveBeenCalledTimes(1)
      expect(stub.prepended()?.dataset.heroRenderer).toBe('fallback')
    } finally {
      ;(stub.section as unknown as { __restore?: () => void }).__restore?.()
    }
  })

  it('stays cleanly on fallback when dynamic import rejects', async () => {
    const stub = createStubHost()
    const controller = new AbortController()
    try {
      mountHeroBackdrop(stub.section, {
        signal: controller.signal,
        readEnvironment: () => desktopEnv,
        scheduleIdle: (fn) => fn(),
        loadScene: async () => {
          throw new Error('chunk failed')
        },
      })
      await Promise.resolve()
      await Promise.resolve()
      expect(stub.prepended()?.dataset.heroRenderer).toBe('fallback')
    } finally {
      ;(stub.section as unknown as { __restore?: () => void }).__restore?.()
    }
  })
})
