/** Pure TypeScript configuration and deterministic lattice builder for the Three.js hero backdrop. */

export type HeroSceneMode = 'webgl' | 'fallback'
export type HeroQualityTier = 'high' | 'medium' | 'low'

export type HeroEnvironment = Readonly<{
  hasWindow: boolean
  hasWebGL: boolean
  prefersReducedMotion: boolean
  saveData: boolean
  viewportWidth: number
  coarsePointer: boolean
  hardwareConcurrency: number
}>

export type HeroQualityProfile = Readonly<{
  tier: HeroQualityTier
  cols: number
  rows: number
  filamentCount: number
  maxDpr: number
  antialias: boolean
}>

export type HeroPalette = Readonly<{
  lineBaseHex: number
  lineCrestHex: number
  sweepHex: number
  nodeNeutralHex: number
  nodeAccentHex: number
  nodeAnchorHex: number
}>

export const DEFAULT_HERO_PALETTE: HeroPalette = {
  lineBaseHex: 0x343c48,
  lineCrestHex: 0x8290a5,
  sweepHex: 0xf4f4f5,
  nodeNeutralHex: 0xcbd5e1,
  nodeAccentHex: 0xf29a56,
  nodeAnchorHex: 0xffffff,
}

export type LatticeGeometryData = Readonly<{
  gridLinePositions: Float32Array
  gridLineRadial: Float32Array
  nodePositions: Float32Array
  nodeMeta: Float32Array
  filamentPositions: Float32Array
  filamentFade: Float32Array
  filamentRadial: Float32Array
}>

export function decideHeroSceneMode(env: HeroEnvironment): HeroSceneMode {
  if (!env.hasWindow || !env.hasWebGL || env.prefersReducedMotion || env.saveData) {
    return 'fallback'
  }
  return 'webgl'
}

export function resolveHeroQuality(env: HeroEnvironment): HeroQualityProfile {
  if (env.viewportWidth < 768 || env.coarsePointer) {
    return {
      tier: 'low',
      cols: 18,
      rows: 12,
      filamentCount: 8,
      maxDpr: 1.5,
      antialias: false,
    }
  }
  if (env.viewportWidth < 1024 || env.hardwareConcurrency <= 4) {
    return {
      tier: 'medium',
      cols: 26,
      rows: 16,
      filamentCount: 12,
      maxDpr: 1.5,
      antialias: true,
    }
  }
  return {
    tier: 'high',
    cols: 36,
    rows: 22,
    filamentCount: 18,
    maxDpr: 2,
    antialias: true,
  }
}

export function clampFrameDeltaSeconds(deltaMs: number): number {
  if (!Number.isFinite(deltaMs) || deltaMs <= 0) return 0
  return Math.min(deltaMs / 1000, 0.05)
}

export function stepDampedParallax(
  currentX: number,
  currentY: number,
  targetX: number,
  targetY: number,
  dtSeconds: number,
  lambda = 3.2,
): readonly [number, number] {
  const dt = Math.max(0, Math.min(dtSeconds, 0.05))
  const alpha = 1 - Math.exp(-lambda * dt)
  return [currentX + (targetX - currentX) * alpha, currentY + (targetY - currentY) * alpha]
}

function mulberry32(seed: number): () => number {
  let state = seed >>> 0
  return () => {
    state = (state + 0x6d2b79f5) >>> 0
    let t = Math.imul(state ^ (state >>> 15), 1 | state)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

export function buildLatticeGeometryData(
  profile: HeroQualityProfile,
  seed = 1337,
): LatticeGeometryData {
  const { cols, rows, filamentCount } = profile
  const rand = mulberry32(seed)

  const width = 16.5
  const depth = 11.2
  const halfW = width * 0.5
  const halfD = depth * 0.5
  const maxRadius = Math.hypot(halfW, halfD)

  const nodeCount = cols * rows
  const nodePositions = new Float32Array(nodeCount * 3)
  const nodeMeta = new Float32Array(nodeCount * 3)

  const xs = new Float32Array(cols)
  const zs = new Float32Array(rows)
  for (let c = 0; c < cols; c++) {
    xs[c] = cols === 1 ? 0 : (c / (cols - 1) - 0.5) * width
  }
  for (let r = 0; r < rows; r++) {
    zs[r] = rows === 1 ? 0 : (r / (rows - 1) - 0.5) * depth
  }

  let nIdx = 0
  const interiorCandidates: Array<{ x: number; z: number; radial: number }> = []
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      const x = xs[c]
      const z = zs[r]
      const radial = Math.min(1, Math.hypot(x, z) / maxRadius)

      nodePositions[nIdx * 3] = x
      nodePositions[nIdx * 3 + 1] = 0
      nodePositions[nIdx * 3 + 2] = z

      const phase = rand() * Math.PI * 2
      const kindRoll = rand()
      // ~92% graphite/titanium neutral, ~6% Forge Copper accent, ~2% bright anchor
      const kind = kindRoll > 0.98 ? 2 : kindRoll > 0.92 ? 1 : 0
      const sizeScale = kind === 2 ? 1.0 : kind === 1 ? 0.85 : 0.35 + rand() * 0.5

      nodeMeta[nIdx * 3] = phase
      nodeMeta[nIdx * 3 + 1] = kind
      nodeMeta[nIdx * 3 + 2] = sizeScale

      if (radial < 0.62) {
        interiorCandidates.push({ x, z, radial })
      }
      nIdx++
    }
  }

  const horizontalSegments = rows * Math.max(0, cols - 1)
  const verticalSegments = cols * Math.max(0, rows - 1)
  const totalSegments = horizontalSegments + verticalSegments
  const gridLinePositions = new Float32Array(totalSegments * 2 * 3)
  const gridLineRadial = new Float32Array(totalSegments * 2)

  let seg = 0
  const pushSegment = (ax: number, az: number, bx: number, bz: number): void => {
    const pOff = seg * 6
    gridLinePositions[pOff] = ax
    gridLinePositions[pOff + 1] = 0
    gridLinePositions[pOff + 2] = az
    gridLinePositions[pOff + 3] = bx
    gridLinePositions[pOff + 4] = 0
    gridLinePositions[pOff + 5] = bz

    const rOff = seg * 2
    gridLineRadial[rOff] = Math.min(1, Math.hypot(ax, az) / maxRadius)
    gridLineRadial[rOff + 1] = Math.min(1, Math.hypot(bx, bz) / maxRadius)
    seg++
  }

  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols - 1; c++) {
      pushSegment(xs[c], zs[r], xs[c + 1], zs[r])
    }
  }
  for (let c = 0; c < cols; c++) {
    for (let r = 0; r < rows - 1; r++) {
      pushSegment(xs[c], zs[r], xs[c], zs[r + 1])
    }
  }

  // Pick evenly spaced deterministic datum drop filaments from interior vertices
  const actualFilaments = Math.min(filamentCount, interiorCandidates.length)
  const filamentPositions = new Float32Array(actualFilaments * 2 * 3)
  const filamentFade = new Float32Array(actualFilaments * 2)
  const filamentRadial = new Float32Array(actualFilaments * 2)

  for (let i = 0; i < actualFilaments; i++) {
    const pickIdx = Math.floor(((i + 0.5) / actualFilaments) * interiorCandidates.length)
    const pt = interiorCandidates[Math.min(pickIdx, interiorCandidates.length - 1)]
    const pOff = i * 6
    filamentPositions[pOff] = pt.x
    filamentPositions[pOff + 1] = 0
    filamentPositions[pOff + 2] = pt.z
    filamentPositions[pOff + 3] = pt.x
    filamentPositions[pOff + 4] = -1.35
    filamentPositions[pOff + 5] = pt.z

    filamentFade[i * 2] = 1
    filamentFade[i * 2 + 1] = 0
    filamentRadial[i * 2] = pt.radial
    filamentRadial[i * 2 + 1] = pt.radial
  }

  return {
    gridLinePositions,
    gridLineRadial,
    nodePositions,
    nodeMeta,
    filamentPositions,
    filamentFade,
    filamentRadial,
  }
}
