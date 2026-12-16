import {
  BufferAttribute,
  BufferGeometry,
  Color,
  Group,
  LineSegments,
  NormalBlending,
  PerspectiveCamera,
  Points,
  Scene,
  ShaderMaterial,
  WebGLRenderer,
} from 'three'
import {
  buildLatticeGeometryData,
  clampFrameDeltaSeconds,
  DEFAULT_HERO_PALETTE,
  stepDampedParallax,
} from './hero-scene-config'
import type { HeroSceneHandle, HeroSceneMountOptions } from './hero-scene-loader'

const LATTICE_ELEVATION_GLSL = `
float latticeElevation(vec2 xz, float t) {
  float r2 = dot(xz, xz);
  float dome = 0.56 * exp(-r2 * 0.036);
  float w1 = sin(xz.x * 0.42 + t * 0.45) * cos(xz.y * 0.36 - t * 0.32) * 0.22;
  float w2 = sin((xz.x - xz.y) * 0.28 + t * 0.24) * 0.14;
  return dome + w1 + w2;
}

float sweepFactor(vec2 xz, float t) {
  float cycle = fract(t / 9.5);
  float scanPos = mix(-10.5, 10.5, cycle);
  float diag = xz.x * 0.72 + xz.y * 0.69;
  float edge = smoothstep(0.0, 0.12, cycle) * (1.0 - smoothstep(0.86, 1.0, cycle));
  return exp(-pow((diag - scanPos) * 1.45, 2.0)) * edge;
}
`

const GRID_VERTEX_SHADER = `
uniform float uTime;
attribute float aRadial;
varying float vElev;
varying float vRadial;
varying float vSweep;
${LATTICE_ELEVATION_GLSL}
void main() {
  vec3 pos = position;
  float elev = latticeElevation(pos.xz, uTime);
  pos.y = elev;
  vElev = elev;
  vRadial = aRadial;
  vSweep = sweepFactor(pos.xz, uTime);
  gl_Position = projectionMatrix * modelViewMatrix * vec4(pos, 1.0);
}
`

const GRID_FRAGMENT_SHADER = `
uniform vec3 uLineBase;
uniform vec3 uLineCrest;
uniform vec3 uSweepColor;
varying float vElev;
varying float vRadial;
varying float vSweep;
void main() {
  float elevMix = clamp((vElev + 0.30) * 0.95, 0.0, 1.0);
  vec3 col = mix(uLineBase, uLineCrest, elevMix);
  col = mix(col, uSweepColor, vSweep * 0.72);
  float edgeFade = 1.0 - smoothstep(0.48, 1.0, vRadial);
  float alpha = (0.28 + 0.34 * elevMix + 0.34 * vSweep) * edgeFade;
  gl_FragColor = vec4(col, alpha);
}
`

const NODE_VERTEX_SHADER = `
uniform float uTime;
uniform float uPixelRatio;
attribute vec3 aMeta;
varying float vPhase;
varying float vKind;
varying float vRadial;
varying float vSweep;
${LATTICE_ELEVATION_GLSL}
void main() {
  vec3 pos = position;
  pos.y = latticeElevation(pos.xz, uTime);
  vPhase = aMeta.x;
  vKind = aMeta.y;
  vRadial = clamp(length(pos.xz) / 9.95, 0.0, 1.0);
  vSweep = sweepFactor(pos.xz, uTime);
  vec4 mvPosition = modelViewMatrix * vec4(pos, 1.0);
  float kindBoost = vKind > 0.5 ? 1.55 : 1.0;
  float baseSize = (2.6 + aMeta.z * 1.85 + vSweep * 1.5) * kindBoost;
  gl_PointSize = clamp(baseSize * uPixelRatio * (10.5 / max(-mvPosition.z, 1.0)), 1.8, 10.5 * uPixelRatio);
  gl_Position = projectionMatrix * mvPosition;
}
`

const NODE_FRAGMENT_SHADER = `
uniform float uTime;
uniform vec3 uNodeNeutral;
uniform vec3 uNodeAccent;
uniform vec3 uNodeAnchor;
varying float vPhase;
varying float vKind;
varying float vRadial;
varying float vSweep;
void main() {
  float d = length(gl_PointCoord - vec2(0.5));
  float disc = 1.0 - smoothstep(0.22, 0.5, d);
  if (disc <= 0.01) discard;
  vec3 col = vKind > 1.5 ? uNodeAnchor : (vKind > 0.5 ? uNodeAccent : uNodeNeutral);
  float pulse = 0.80 + 0.20 * sin(uTime * 1.0 + vPhase);
  float baseAlpha = vKind > 1.5 ? 0.90 : (vKind > 0.5 ? 0.88 : 0.58);
  float edgeFade = 1.0 - smoothstep(0.52, 1.0, vRadial);
  float alpha = disc * (baseAlpha * pulse + vSweep * 0.34) * edgeFade;
  gl_FragColor = vec4(col, alpha);
}
`

const FILAMENT_VERTEX_SHADER = `
uniform float uTime;
attribute float aFade;
attribute float aRadial;
varying float vFade;
varying float vRadial;
${LATTICE_ELEVATION_GLSL}
void main() {
  vec3 pos = position;
  if (aFade > 0.5) {
    pos.y = latticeElevation(pos.xz, uTime);
  }
  vFade = aFade;
  vRadial = aRadial;
  gl_Position = projectionMatrix * modelViewMatrix * vec4(pos, 1.0);
}
`

const FILAMENT_FRAGMENT_SHADER = `
uniform vec3 uLineCrest;
varying float vFade;
varying float vRadial;
void main() {
  float edgeFade = 1.0 - smoothstep(0.52, 1.0, vRadial);
  gl_FragColor = vec4(uLineCrest, vFade * 0.26 * edgeFade);
}
`

export function mountHeroWebGLScene(
  host: HTMLElement,
  options: HeroSceneMountOptions,
): HeroSceneHandle | null {
  const palette = options.palette ?? DEFAULT_HERO_PALETTE
  const canvas = document.createElement('canvas')
  canvas.className = 'vf-hero-canvas'
  canvas.setAttribute('aria-hidden', 'true')

  let renderer: WebGLRenderer
  try {
    renderer = new WebGLRenderer({
      canvas,
      alpha: true,
      antialias: options.quality.antialias,
      powerPreference: 'default',
      depth: false,
      stencil: false,
      preserveDrawingBuffer: false,
    })
  } catch {
    return null
  }

  renderer.setClearColor(0x000000, 0)

  // Insert canvas before scrim so readability scrim always sits above WebGL lines
  const scrim = host.querySelector('.vf-hero-bg-scrim')
  if (scrim) {
    host.insertBefore(canvas, scrim)
  } else {
    host.append(canvas)
  }

  const scene = new Scene()
  const camera = new PerspectiveCamera(38, 16 / 9, 0.1, 60)
  camera.position.set(0, 2.25, 9.6)
  camera.lookAt(0, -0.15, 0)

  const latticeGroup = new Group()
  latticeGroup.rotation.set(-0.66, -0.2, 0.08)
  scene.add(latticeGroup)

  const data = buildLatticeGeometryData(options.quality)
  const sharedTime = { value: 0 }
  const sharedPixelRatio = { value: Math.min(window.devicePixelRatio || 1, options.quality.maxDpr) }

  // Layer 1: Topological wireframe lattice
  const gridGeom = new BufferGeometry()
  gridGeom.setAttribute('position', new BufferAttribute(data.gridLinePositions, 3))
  gridGeom.setAttribute('aRadial', new BufferAttribute(data.gridLineRadial, 1))
  const gridMat = new ShaderMaterial({
    vertexShader: GRID_VERTEX_SHADER,
    fragmentShader: GRID_FRAGMENT_SHADER,
    uniforms: {
      uTime: sharedTime,
      uLineBase: { value: new Color(palette.lineBaseHex) },
      uLineCrest: { value: new Color(palette.lineCrestHex) },
      uSweepColor: { value: new Color(palette.sweepHex) },
    },
    transparent: true,
    depthWrite: false,
    blending: NormalBlending,
  })
  latticeGroup.add(new LineSegments(gridGeom, gridMat))

  // Layer 2: Metallic node matrix
  const nodeGeom = new BufferGeometry()
  nodeGeom.setAttribute('position', new BufferAttribute(data.nodePositions, 3))
  nodeGeom.setAttribute('aMeta', new BufferAttribute(data.nodeMeta, 3))
  const nodeMat = new ShaderMaterial({
    vertexShader: NODE_VERTEX_SHADER,
    fragmentShader: NODE_FRAGMENT_SHADER,
    uniforms: {
      uTime: sharedTime,
      uPixelRatio: sharedPixelRatio,
      uNodeNeutral: { value: new Color(palette.nodeNeutralHex) },
      uNodeAccent: { value: new Color(palette.nodeAccentHex) },
      uNodeAnchor: { value: new Color(palette.nodeAnchorHex) },
    },
    transparent: true,
    depthWrite: false,
    blending: NormalBlending,
  })
  latticeGroup.add(new Points(nodeGeom, nodeMat))

  // Layer 3: Datum drop filaments
  const filamentGeom = new BufferGeometry()
  filamentGeom.setAttribute('position', new BufferAttribute(data.filamentPositions, 3))
  filamentGeom.setAttribute('aFade', new BufferAttribute(data.filamentFade, 1))
  filamentGeom.setAttribute('aRadial', new BufferAttribute(data.filamentRadial, 1))
  const filamentMat = new ShaderMaterial({
    vertexShader: FILAMENT_VERTEX_SHADER,
    fragmentShader: FILAMENT_FRAGMENT_SHADER,
    uniforms: {
      uTime: sharedTime,
      uLineCrest: { value: new Color(palette.lineCrestHex) },
    },
    transparent: true,
    depthWrite: false,
    blending: NormalBlending,
  })
  latticeGroup.add(new LineSegments(filamentGeom, filamentMat))

  const localController = new AbortController()
  const { signal: localSignal } = localController

  let inViewport = true
  let docVisible = typeof document === 'undefined' ? true : !document.hidden
  let reducedMotion =
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches
  let contextLost = false
  let disposed = false
  let rafId = 0
  let lastFrameMs = 0

  let baseFocalX = 1.85
  let targetPointerX = 0
  let targetPointerY = 0
  let smoothPointerX = 0
  let smoothPointerY = 0

  const renderSingleFrame = (): void => {
    if (disposed || contextLost) return
    latticeGroup.position.x = baseFocalX + smoothPointerX * 0.42
    latticeGroup.position.y = smoothPointerY * 0.28
    latticeGroup.rotation.y = -0.2 + smoothPointerX * 0.032
    latticeGroup.rotation.x = -0.66 - smoothPointerY * 0.026
    renderer.render(scene, camera)
  }

  const updateSize = (): void => {
    if (disposed) return
    const rect = host.getBoundingClientRect()
    const width = Math.floor(rect.width)
    const height = Math.floor(rect.height)
    if (width < 2 || height < 2) return

    const dpr = Math.min(window.devicePixelRatio || 1, options.quality.maxDpr)
    sharedPixelRatio.value = dpr
    renderer.setPixelRatio(dpr)
    renderer.setSize(width, height, false)

    const aspect = width / height
    camera.aspect = aspect
    camera.position.z = aspect >= 1.0 ? 9.6 : 11.4
    camera.updateProjectionMatrix()
    baseFocalX = aspect >= 1.0 ? 1.85 : 0.0
    renderSingleFrame()
  }

  const stopLoop = (): void => {
    if (rafId) {
      cancelAnimationFrame(rafId)
      rafId = 0
    }
  }

  const tick = (nowMs: number): void => {
    if (disposed) return
    const dt = lastFrameMs > 0 ? clampFrameDeltaSeconds(nowMs - lastFrameMs) : 0
    lastFrameMs = nowMs
    sharedTime.value += dt * 0.55

    const [nx, ny] = stepDampedParallax(
      smoothPointerX,
      smoothPointerY,
      targetPointerX,
      targetPointerY,
      dt,
    )
    smoothPointerX = nx
    smoothPointerY = ny

    renderSingleFrame()
    rafId = requestAnimationFrame(tick)
  }

  const syncRunState = (): void => {
    const shouldAnimate = inViewport && docVisible && !reducedMotion && !contextLost && !disposed
    if (shouldAnimate) {
      if (!rafId) {
        lastFrameMs = performance.now()
        rafId = requestAnimationFrame(tick)
      }
    } else {
      stopLoop()
    }
  }

  window.addEventListener(
    'pointermove',
    (event) => {
      if (event.pointerType === 'touch') return
      const w = window.innerWidth || 1
      const h = window.innerHeight || 1
      targetPointerX = Math.max(-1, Math.min(1, (event.clientX / w) * 2 - 1))
      targetPointerY = Math.max(-1, Math.min(1, -((event.clientY / h) * 2 - 1)))
    },
    { passive: true, signal: localSignal },
  )

  const resetPointer = (): void => {
    targetPointerX = 0
    targetPointerY = 0
  }
  window.addEventListener('pointerleave', resetPointer, { passive: true, signal: localSignal })
  window.addEventListener('blur', resetPointer, { passive: true, signal: localSignal })

  document.addEventListener(
    'visibilitychange',
    () => {
      docVisible = !document.hidden
      syncRunState()
    },
    { signal: localSignal },
  )

  if (typeof window.matchMedia === 'function') {
    const rmQuery = window.matchMedia('(prefers-reduced-motion: reduce)')
    rmQuery.addEventListener(
      'change',
      (event) => {
        reducedMotion = event.matches
        if (reducedMotion) {
          targetPointerX = 0
          targetPointerY = 0
          smoothPointerX = 0
          smoothPointerY = 0
          renderSingleFrame()
        }
        syncRunState()
      },
      { signal: localSignal },
    )
  }

  canvas.addEventListener(
    'webglcontextlost',
    (event) => {
      event.preventDefault()
      contextLost = true
      stopLoop()
      options.onFallback?.()
    },
    { signal: localSignal },
  )

  canvas.addEventListener(
    'webglcontextrestored',
    () => {
      contextLost = false
      options.onRestore?.()
      updateSize()
      syncRunState()
    },
    { signal: localSignal },
  )

  let resizeObserver: ResizeObserver | undefined
  if (typeof ResizeObserver === 'function') {
    resizeObserver = new ResizeObserver(() => updateSize())
    resizeObserver.observe(host)
  } else {
    window.addEventListener('resize', updateSize, { passive: true, signal: localSignal })
  }

  let intersectionObserver: IntersectionObserver | undefined
  if (typeof IntersectionObserver === 'function') {
    intersectionObserver = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          inViewport = entry.isIntersecting
        }
        syncRunState()
      },
      { threshold: 0, rootMargin: '80px 0px' },
    )
    intersectionObserver.observe(host)
  }

  updateSize()
  syncRunState()

  const dispose = (): void => {
    if (disposed) return
    disposed = true
    stopLoop()
    localController.abort()
    resizeObserver?.disconnect()
    intersectionObserver?.disconnect()
    gridGeom.dispose()
    gridMat.dispose()
    nodeGeom.dispose()
    nodeMat.dispose()
    filamentGeom.dispose()
    filamentMat.dispose()
    renderer.renderLists.dispose()
    renderer.dispose()
    if (!contextLost) {
      try {
        renderer.forceContextLoss()
      } catch {
        // Ignore if context was already released by the browser.
      }
    }
    canvas.remove()
  }

  options.signal.addEventListener('abort', dispose, { once: true })

  return { dispose }
}
