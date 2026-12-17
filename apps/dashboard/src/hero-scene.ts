import {
  AdditiveBlending,
  BufferAttribute,
  BufferGeometry,
  Color,
  EdgesGeometry,
  Group,
  IcosahedronGeometry,
  LineBasicMaterial,
  LineLoop,
  LineSegments,
  NormalBlending,
  OctahedronGeometry,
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
  float dome = 0.62 * exp(-r2 * 0.032);
  float w1 = sin(xz.x * 0.44 + t * 0.52) * cos(xz.y * 0.38 - t * 0.36) * 0.24;
  float w2 = sin((xz.x - xz.y) * 0.30 + t * 0.28) * 0.16;
  return dome + w1 + w2;
}

float sweepFactor(vec2 xz, float t) {
  float cycle = fract(t / 7.5);
  float scanPos = mix(-10.5, 10.5, cycle);
  float diag = xz.x * 0.72 + xz.y * 0.69;
  float edge = smoothstep(0.0, 0.12, cycle) * (1.0 - smoothstep(0.86, 1.0, cycle));
  return exp(-pow((diag - scanPos) * 1.35, 2.0)) * edge;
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
  col = mix(col, uSweepColor, vSweep * 0.85);
  float edgeFade = 1.0 - smoothstep(0.45, 1.0, vRadial);
  float alpha = (0.34 + 0.36 * elevMix + 0.42 * vSweep) * edgeFade;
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
  float kindBoost = vKind > 0.5 ? 1.65 : 1.0;
  float baseSize = (2.8 + aMeta.z * 2.0 + vSweep * 1.9) * kindBoost;
  gl_PointSize = clamp(baseSize * uPixelRatio * (10.8 / max(-mvPosition.z, 1.0)), 2.0, 11.5 * uPixelRatio);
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
  float disc = 1.0 - smoothstep(0.20, 0.5, d);
  if (disc <= 0.01) discard;
  vec3 col = vKind > 1.5 ? uNodeAnchor : (vKind > 0.5 ? uNodeAccent : uNodeNeutral);
  float pulse = 0.78 + 0.22 * sin(uTime * 1.3 + vPhase);
  float baseAlpha = vKind > 1.5 ? 0.94 : (vKind > 0.5 ? 0.92 : 0.62);
  float edgeFade = 1.0 - smoothstep(0.50, 1.0, vRadial);
  float alpha = disc * (baseAlpha * pulse + vSweep * 0.40) * edgeFade;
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
  gl_FragColor = vec4(uLineCrest, vFade * 0.30 * edgeFade);
}
`

const SPARK_VERTEX_SHADER = `
uniform float uTime;
uniform float uPixelRatio;
attribute vec3 aSeed;
varying float vKind;
varying float vAlpha;
void main() {
  vec3 pos = position;
  float speed = 0.14 + aSeed.x * 0.18;
  float yCycle = fract((pos.y + 3.0) / 6.8 + uTime * speed * 0.12);
  pos.y = mix(-2.6, 4.2, yCycle);
  pos.x += sin(uTime * 0.55 + aSeed.y * 6.2831) * 0.28;
  pos.z += cos(uTime * 0.42 + aSeed.z * 6.2831) * 0.24;
  vKind = aSeed.z;
  float verticalFade = smoothstep(0.0, 0.18, yCycle) * (1.0 - smoothstep(0.78, 1.0, yCycle));
  vAlpha = verticalFade * (0.45 + 0.55 * sin(uTime * 1.8 + aSeed.y * 12.0));
  vec4 mvPosition = modelViewMatrix * vec4(pos, 1.0);
  gl_PointSize = clamp((2.4 + aSeed.x * 2.6) * uPixelRatio * (11.0 / max(-mvPosition.z, 1.0)), 1.8, 9.0 * uPixelRatio);
  gl_Position = projectionMatrix * mvPosition;
}
`

const SPARK_FRAGMENT_SHADER = `
uniform vec3 uSparkPrimary;
uniform vec3 uSparkSecondary;
varying float vKind;
varying float vAlpha;
void main() {
  float d = length(gl_PointCoord - vec2(0.5));
  float glow = exp(-d * d * 14.0);
  if (glow <= 0.02) discard;
  vec3 col = vKind > 0.72 ? uSparkSecondary : uSparkPrimary;
  gl_FragColor = vec4(col, glow * clamp(vAlpha, 0.0, 1.0) * 0.78);
}
`

function buildOrbitRingGeometry(radius: number, segments: number): BufferGeometry {
  const positions = new Float32Array(segments * 3)
  for (let i = 0; i < segments; i += 1) {
    const theta = (i / segments) * Math.PI * 2
    positions[i * 3] = Math.cos(theta) * radius
    positions[i * 3 + 1] = 0
    positions[i * 3 + 2] = Math.sin(theta) * radius
  }
  const geom = new BufferGeometry()
  geom.setAttribute('position', new BufferAttribute(positions, 3))
  return geom
}

function buildSparkFieldGeometry(count: number): BufferGeometry {
  const positions = new Float32Array(count * 3)
  const seeds = new Float32Array(count * 3)
  let s = 20260717
  const rand = (): number => {
    s = (s * 1664525 + 1013904223) >>> 0
    return s / 0xffffffff
  }
  for (let i = 0; i < count; i += 1) {
    positions[i * 3] = (rand() - 0.5) * 14.5
    positions[i * 3 + 1] = (rand() - 0.5) * 6.5
    positions[i * 3 + 2] = (rand() - 0.5) * 7.5 - 1.2
    seeds[i * 3] = rand()
    seeds[i * 3 + 1] = rand()
    seeds[i * 3 + 2] = rand()
  }
  const geom = new BufferGeometry()
  geom.setAttribute('position', new BufferAttribute(positions, 3))
  geom.setAttribute('aSeed', new BufferAttribute(seeds, 3))
  return geom
}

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
  camera.position.set(0, 2.05, 9.8)
  camera.lookAt(0, -0.05, 0)

  const latticeGroup = new Group()
  latticeGroup.rotation.set(-0.62, -0.14, 0.04)
  latticeGroup.position.set(0, -0.95, 0)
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

  // Layer 4: Futuristic 3D Holographic Verification Core + Counter-Rotating Telemetry Rings
  const coreGroup = new Group()
  coreGroup.position.set(0, 1.05, -1.6)
  scene.add(coreGroup)

  const outerIco = new IcosahedronGeometry(1.65, 1)
  const outerCoreGeom = new EdgesGeometry(outerIco)
  outerIco.dispose()
  const outerCoreMat = new LineBasicMaterial({
    color: new Color(palette.sweepHex),
    transparent: true,
    opacity: 0.24,
    blending: AdditiveBlending,
    depthWrite: false,
  })
  const outerCoreMesh = new LineSegments(outerCoreGeom, outerCoreMat)
  coreGroup.add(outerCoreMesh)

  const innerOct = new OctahedronGeometry(0.92, 0)
  const innerCoreGeom = new EdgesGeometry(innerOct)
  innerOct.dispose()
  const innerCoreMat = new LineBasicMaterial({
    color: new Color(palette.nodeAccentHex),
    transparent: true,
    opacity: 0.34,
    blending: AdditiveBlending,
    depthWrite: false,
  })
  const innerCoreMesh = new LineSegments(innerCoreGeom, innerCoreMat)
  coreGroup.add(innerCoreMesh)

  const ringSegments = options.quality.tier === 'low' ? 48 : 84
  const ring1Geom = buildOrbitRingGeometry(2.38, ringSegments)
  const ring1Mat = new LineBasicMaterial({
    color: new Color(palette.sweepHex),
    transparent: true,
    opacity: 0.28,
    blending: AdditiveBlending,
    depthWrite: false,
  })
  const ring1 = new LineLoop(ring1Geom, ring1Mat)
  ring1.rotation.set(0.95, 0.24, 0.18)
  coreGroup.add(ring1)

  const ring2Geom = buildOrbitRingGeometry(2.96, ringSegments)
  const ring2Mat = new LineBasicMaterial({
    color: new Color(palette.nodeAccentHex),
    transparent: true,
    opacity: 0.22,
    blending: AdditiveBlending,
    depthWrite: false,
  })
  const ring2 = new LineLoop(ring2Geom, ring2Mat)
  ring2.rotation.set(-0.72, -0.35, 0.42)
  coreGroup.add(ring2)

  // Layer 5: Rising Holographic Particle Field
  const sparkCount = options.quality.tier === 'high' ? 92 : options.quality.tier === 'medium' ? 64 : 40
  const sparkGeom = buildSparkFieldGeometry(sparkCount)
  const sparkMat = new ShaderMaterial({
    vertexShader: SPARK_VERTEX_SHADER,
    fragmentShader: SPARK_FRAGMENT_SHADER,
    uniforms: {
      uTime: sharedTime,
      uPixelRatio: sharedPixelRatio,
      uSparkPrimary: { value: new Color(palette.sweepHex) },
      uSparkSecondary: { value: new Color(palette.nodeAccentHex) },
    },
    transparent: true,
    depthWrite: false,
    blending: AdditiveBlending,
  })
  const sparkPoints = new Points(sparkGeom, sparkMat)
  scene.add(sparkPoints)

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

  let baseFocalX = 0
  let targetPointerX = 0
  let targetPointerY = 0
  let smoothPointerX = 0
  let smoothPointerY = 0

  const renderSingleFrame = (): void => {
    if (disposed || contextLost) return
    const t = sharedTime.value
    latticeGroup.position.x = baseFocalX + smoothPointerX * 0.48
    latticeGroup.position.y = -0.95 + smoothPointerY * 0.26
    latticeGroup.rotation.y = -0.14 + smoothPointerX * 0.08
    latticeGroup.rotation.x = -0.62 - smoothPointerY * 0.05

    const breath = 1 + Math.sin(t * 0.85) * 0.035
    coreGroup.position.x = smoothPointerX * 0.62
    coreGroup.position.y = 1.05 + smoothPointerY * 0.38 + Math.sin(t * 0.65) * 0.14
    outerCoreMesh.rotation.y = t * 0.22 + smoothPointerX * 0.35
    outerCoreMesh.rotation.x = t * 0.13 - smoothPointerY * 0.25
    outerCoreMesh.scale.setScalar(breath)

    innerCoreMesh.rotation.y = -t * 0.42
    innerCoreMesh.rotation.z = t * 0.28

    ring1.rotation.y = t * 0.32
    ring1.rotation.z = 0.18 + Math.sin(t * 0.45) * 0.12
    ring2.rotation.y = -t * 0.24
    ring2.rotation.x = -0.72 + Math.cos(t * 0.38) * 0.10

    renderer.render(scene, camera)
  }

  const updateSize = (): void => {
    if (disposed) return
    const rect = host.getBoundingClientRect()
    const width = Math.max(1, Math.round(rect.width || host.clientWidth || window.innerWidth || 1280))
    const height = Math.max(1, Math.round(rect.height || host.clientHeight || 680))
    const dpr = Math.min(window.devicePixelRatio || 1, options.quality.maxDpr)
    sharedPixelRatio.value = dpr
    renderer.setPixelRatio(dpr)
    renderer.setSize(width, height, false)
    camera.aspect = width / height
    camera.updateProjectionMatrix()
    baseFocalX = 0
    renderSingleFrame()
  }

  const stopLoop = (): void => {
    if (rafId) {
      cancelAnimationFrame(rafId)
      rafId = 0
    }
  }

  const tick = (nowMs: number): void => {
    if (disposed || contextLost) return
    const dt = lastFrameMs ? clampFrameDeltaSeconds(nowMs - lastFrameMs) : 0
    lastFrameMs = nowMs
    sharedTime.value += dt * 0.68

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
    outerCoreGeom.dispose()
    outerCoreMat.dispose()
    innerCoreGeom.dispose()
    innerCoreMat.dispose()
    ring1Geom.dispose()
    ring1Mat.dispose()
    ring2Geom.dispose()
    ring2Mat.dispose()
    sparkGeom.dispose()
    sparkMat.dispose()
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
