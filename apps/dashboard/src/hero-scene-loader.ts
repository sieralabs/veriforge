import {
  decideHeroSceneMode,
  resolveHeroQuality,
  type HeroEnvironment,
  type HeroPalette,
  type HeroQualityProfile,
} from './hero-scene-config'

export type HeroSceneHandle = Readonly<{
  dispose: () => void
}>

export type HeroSceneMountOptions = Readonly<{
  quality: HeroQualityProfile
  palette?: HeroPalette
  signal: AbortSignal
  onFallback?: () => void
  onRestore?: () => void
}>

export type HeroSceneModule = Readonly<{
  mountHeroWebGLScene: (host: HTMLElement, options: HeroSceneMountOptions) => HeroSceneHandle | null
}>

export type MountHeroBackdropOptions = Readonly<{
  signal: AbortSignal
  palette?: HeroPalette
  loadScene?: () => Promise<HeroSceneModule>
  readEnvironment?: () => HeroEnvironment
  scheduleIdle?: (fn: () => void, signal: AbortSignal) => void
}>

export function readBrowserHeroEnvironment(): HeroEnvironment {
  if (typeof window === 'undefined') {
    return {
      hasWindow: false,
      hasWebGL: false,
      prefersReducedMotion: false,
      saveData: false,
      viewportWidth: 0,
      coarsePointer: false,
      hardwareConcurrency: 4,
    }
  }

  const prefersReducedMotion =
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches
  const coarsePointer =
    typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches
  const nav = navigator as Navigator & { connection?: { saveData?: boolean } }
  const saveData = Boolean(nav.connection?.saveData)
  const hasWebGL = typeof globalThis.WebGLRenderingContext === 'function'

  return {
    hasWindow: true,
    hasWebGL,
    prefersReducedMotion,
    saveData,
    viewportWidth: window.innerWidth || 1280,
    coarsePointer,
    hardwareConcurrency: typeof navigator.hardwareConcurrency === 'number' ? navigator.hardwareConcurrency : 4,
  }
}

function defaultScheduleIdle(fn: () => void, signal: AbortSignal): void {
  if (signal.aborted) return
  type IdleWindow = Window & {
    requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => number
    cancelIdleCallback?: (id: number) => void
  }
  const win = window as IdleWindow
  if (typeof win.requestIdleCallback === 'function') {
    const idleId = win.requestIdleCallback(() => {
      if (!signal.aborted) fn()
    }, { timeout: 350 })
    signal.addEventListener(
      'abort',
      () => {
        win.cancelIdleCallback?.(idleId)
      },
      { once: true },
    )
    return
  }
  const timer = window.setTimeout(() => {
    if (!signal.aborted) fn()
  }, 120)
  signal.addEventListener(
    'abort',
    () => {
      window.clearTimeout(timer)
    },
    { once: true },
  )
}

export function mountHeroBackdrop(
  heroSection: HTMLElement,
  options: MountHeroBackdropOptions,
): () => void {
  const { signal } = options
  const bgHost = document.createElement('div')
  bgHost.className = 'vf-hero-bg'
  bgHost.setAttribute('aria-hidden', 'true')
  bgHost.dataset.heroRenderer = 'fallback'

  const gridLayer = document.createElement('div')
  gridLayer.className = 'vf-hero-bg-grid'
  const scrimLayer = document.createElement('div')
  scrimLayer.className = 'vf-hero-bg-scrim'
  bgHost.append(gridLayer, scrimLayer)
  heroSection.prepend(bgHost)

  let handle: HeroSceneHandle | null = null
  let cleanedUp = false

  const cleanup = (): void => {
    if (cleanedUp) return
    cleanedUp = true
    handle?.dispose()
    handle = null
    bgHost.dataset.heroRenderer = 'fallback'
    if (typeof bgHost.remove === 'function') {
      bgHost.remove()
    }
  }
  signal.addEventListener('abort', cleanup, { once: true })

  const env = (options.readEnvironment ?? readBrowserHeroEnvironment)()
  if (decideHeroSceneMode(env) !== 'webgl') {
    return cleanup
  }

  const quality = resolveHeroQuality(env)
  const loadScene = options.loadScene ?? (() => import('./hero-scene'))
  const scheduleIdle = options.scheduleIdle ?? defaultScheduleIdle

  scheduleIdle(() => {
    if (signal.aborted || cleanedUp || !bgHost.isConnected) return
    void (async () => {
      try {
        const mod = await loadScene()
        if (signal.aborted || cleanedUp || !bgHost.isConnected) return
        const mounted = mod.mountHeroWebGLScene(bgHost, {
          quality,
          palette: options.palette,
          signal,
          onFallback: () => {
            bgHost.dataset.heroRenderer = 'fallback'
          },
          onRestore: () => {
            if (!cleanedUp && !signal.aborted) {
              bgHost.dataset.heroRenderer = 'webgl'
            }
          },
        })
        if (signal.aborted || cleanedUp) {
          mounted?.dispose()
          return
        }
        if (mounted) {
          handle = mounted
          bgHost.dataset.heroRenderer = 'webgl'
        } else {
          bgHost.dataset.heroRenderer = 'fallback'
        }
      } catch {
        bgHost.dataset.heroRenderer = 'fallback'
      }
    })()
  }, signal)

  return cleanup
}
