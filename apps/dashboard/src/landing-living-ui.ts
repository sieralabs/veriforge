import { animate } from 'motion'
import { prefersReducedMotion } from './motion'

const SECURITY_RING_CIRCUMFERENCE = 351.86

type ActiveAnimation = {
  stop?: () => void
  cancel?: () => void
}

function canUseDomMotion(target: Element | null | undefined): target is Element {
  if (!target || prefersReducedMotion()) return false
  return typeof Element !== 'undefined' && target instanceof Element && typeof target.animate === 'function'
}

function stopAnimation(handle: ActiveAnimation | null | undefined): void {
  if (!handle) return
  try {
    if (typeof handle.stop === 'function') {
      handle.stop()
    } else if (typeof handle.cancel === 'function') {
      handle.cancel()
    }
  } catch {
    // Ignore already-stopped animations.
  }
}

export function evaluateGrowthCurvePoint(tRaw: number): Readonly<{ x: number; y: number }> {
  const safeT = Number.isFinite(tRaw) ? tRaw : 0
  const t = Math.max(0, Math.min(1, safeT))
  // Exact piecewise cubic Bezier matching the growth SVG path:
  // Segment 1 (0..0.5): M 14 128 C 76 122, 118 104, 174 82
  // Segment 2 (0.5..1): C 232 60, 280 42, 342 22
  const seg1 = t <= 0.5
  const u = seg1 ? t * 2 : (t - 0.5) * 2
  const inv = 1 - u
  const p0 = seg1 ? [14, 128] : [174, 82]
  const p1 = seg1 ? [76, 122] : [232, 60]
  const p2 = seg1 ? [118, 104] : [280, 42]
  const p3 = seg1 ? [174, 82] : [342, 22]

  const x =
    inv * inv * inv * p0[0] +
    3 * inv * inv * u * p1[0] +
    3 * inv * u * u * p2[0] +
    u * u * u * p3[0]
  const y =
    inv * inv * inv * p0[1] +
    3 * inv * inv * u * p1[1] +
    3 * inv * u * u * p2[1] +
    u * u * u * p3[1]

  return { x, y }
}

export function securityDashOffsetForPercent(percent: number): number {
  const safePct = Number.isFinite(percent) ? percent : 0
  const clamped = Math.max(0, Math.min(100, safePct))
  return Number((SECURITY_RING_CIRCUMFERENCE * (1 - clamped / 100)).toFixed(2))
}

function createViewportLoop(
  element: Element,
  signal: AbortSignal,
  onVisibilityChange: (visible: boolean) => void,
): void {
  if (signal.aborted) {
    onVisibilityChange(false)
    return
  }
  let inView = true
  let docVisible = typeof document === 'undefined' ? true : !document.hidden

  const emit = (): void => {
    onVisibilityChange(!signal.aborted && inView && docVisible)
  }

  let io: IntersectionObserver | undefined
  if (typeof IntersectionObserver === 'function') {
    io = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          inView = entry.isIntersecting
        }
        emit()
      },
      { threshold: 0.05, rootMargin: '60px 0px' },
    )
    io.observe(element)
  }

  const onVis = (): void => {
    docVisible = !document.hidden
    emit()
  }
  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('visibilitychange', onVis, { signal })
  }

  signal.addEventListener(
    'abort',
    () => {
      io?.disconnect()
      onVisibilityChange(false)
    },
    { once: true },
  )

  emit()
}

/* ---------- 1. Hero Spring Entrance via Motion ---------- */
function runHeroMotionEntrance(root: ParentNode, signal: AbortSignal): void {
  if (prefersReducedMotion()) return
  const selectors = [
    '.vf-hero-badge',
    '.vf-hero-header h1',
    '.vf-hero-subtitle',
    '.vf-hero-plg-form',
    '.vf-hero-secondary-links',
    '.vf-hero-preview-shell',
  ]
  const handles: ActiveAnimation[] = []

  selectors.forEach((selector, index) => {
    const node = root.querySelector(selector)
    if (!canUseDomMotion(node)) return
    try {
      const handle = animate(
        node,
        { opacity: [0, 1], y: [18, 0] },
        {
          duration: 0.62,
          delay: index * 0.065,
          ease: [0.16, 1, 0.3, 1],
        },
      ) as unknown as ActiveAnimation
      handles.push(handle)
    } catch {
      // Fallback to CSS visible state if browser rejects animation.
    }
  })

  signal.addEventListener(
    'abort',
    () => {
      for (const h of handles) stopAnimation(h)
    },
    { once: true },
  )
}


export type HeroHeadlineSlide = Readonly<{
  headline: string
  badge: string
  capability: string
}>

export const HERO_HEADLINE_SLIDES: readonly HeroHeadlineSlide[] = [
  {
    headline: 'Never ship the same bug twice.',
    badge: 'AI Code Review That Proves Every Finding',
    capability: 'bug-bank',
  },
  {
    headline: 'Catch security leaks before merge.',
    badge: 'Real-Time Security & Secret Scanning',
    capability: 'security',
  },
  {
    headline: 'Verify every alert against real code.',
    badge: 'Zero-Noise Citation-Verified Reviews',
    capability: 'citation-verify',
  },
  {
    headline: 'Give every engineer a private dashboard.',
    badge: '1 User = 1 Isolated Personal Workspace',
    capability: 'isolated-dashboard',
  },
  {
    headline: 'Prove fixes before production breaks.',
    badge: 'Automated Sandbox Verification & Proof',
    capability: 'sandbox-verify',
  },
] as const

/* ---------- 1b. Hero Kinetic Rotating Capability Headline ---------- */
function mountHeroHeadlineRotator(root: ParentNode, signal: AbortSignal): void {
  const rotator = root.querySelector<HTMLElement>('.vf-hero-h1-rotator')
  if (!rotator) return

  const badgeText = root.querySelector<HTMLElement>('.vf-hero-badge-text')
  const hoverHost = root.querySelector<HTMLElement>('.vf-hero-header') ?? rotator

  const applySlide = (index: number): void => {
    const safeIndex = ((index % HERO_HEADLINE_SLIDES.length) + HERO_HEADLINE_SLIDES.length) % HERO_HEADLINE_SLIDES.length
    const slide = HERO_HEADLINE_SLIDES[safeIndex]!
    rotator.textContent = slide.headline
    rotator.dataset.heroRotateIndex = String(safeIndex)
    rotator.dataset.heroCapability = slide.capability
    if (badgeText) {
      badgeText.textContent = slide.badge
    }
  }

  applySlide(0)
  if (prefersReducedMotion()) return

  let currentIdx = 0
  let running = false
  let pausedByHover = false
  let holdTimer: ReturnType<typeof globalThis.setTimeout> | undefined
  let swapTimer: ReturnType<typeof globalThis.setTimeout> | undefined
  const activeAnims: ActiveAnimation[] = []

  const clearTimersAndAnims = (): void => {
    if (holdTimer !== undefined) {
      globalThis.clearTimeout(holdTimer)
      holdTimer = undefined
    }
    if (swapTimer !== undefined) {
      globalThis.clearTimeout(swapTimer)
      swapTimer = undefined
    }
    while (activeAnims.length) stopAnimation(activeAnims.pop())
  }

  hoverHost.addEventListener(
    'pointerenter',
    () => {
      pausedByHover = true
    },
    { passive: true, signal },
  )
  hoverHost.addEventListener(
    'pointerleave',
    () => {
      pausedByHover = false
    },
    { passive: true, signal },
  )

  const scheduleNext = (delayMs: number): void => {
    if (!running || signal.aborted) return
    holdTimer = globalThis.setTimeout(() => {
      holdTimer = undefined
      if (!running || signal.aborted) return
      if (pausedByHover) {
        scheduleNext(900)
        return
      }

      while (activeAnims.length) stopAnimation(activeAnims.pop())
      const nextIdx = (currentIdx + 1) % HERO_HEADLINE_SLIDES.length
      const hasDomMotion = canUseDomMotion(rotator)

      if (hasDomMotion) {
        try {
          activeAnims.push(
            animate(
              rotator,
              { opacity: [1, 0], y: [0, -14], filter: ['blur(0px)', 'blur(6px)'] },
              { duration: 0.28, ease: [0.4, 0, 1, 1] },
            ) as unknown as ActiveAnimation,
          )
        } catch {
          // Fallback to instant text swap
        }
      }
      if (badgeText && canUseDomMotion(badgeText)) {
        try {
          activeAnims.push(
            animate(
              badgeText,
              { opacity: [1, 0], y: [0, -5] },
              { duration: 0.24, ease: 'easeIn' },
            ) as unknown as ActiveAnimation,
          )
        } catch {
          // Ignore in stub DOM
        }
      }

      swapTimer = globalThis.setTimeout(() => {
        swapTimer = undefined
        if (!running || signal.aborted) return
        currentIdx = nextIdx
        applySlide(currentIdx)

        if (canUseDomMotion(rotator)) {
          try {
            activeAnims.push(
              animate(
                rotator,
                { opacity: [0, 1], y: [16, 0], filter: ['blur(6px)', 'blur(0px)'] },
                { duration: 0.46, ease: [0.16, 1, 0.3, 1] },
              ) as unknown as ActiveAnimation,
            )
          } catch {
            // Ignore in stub DOM
          }
        }
        if (badgeText && canUseDomMotion(badgeText)) {
          try {
            activeAnims.push(
              animate(
                badgeText,
                { opacity: [0, 1], y: [5, 0] },
                { duration: 0.38, ease: [0.16, 1, 0.3, 1] },
              ) as unknown as ActiveAnimation,
            )
          } catch {
            // Ignore in stub DOM
          }
        }

        scheduleNext(3200)
      }, hasDomMotion ? 270 : 0)
    }, delayMs)
  }

  createViewportLoop(rotator, signal, (visible) => {
    if (visible && !running) {
      running = true
      scheduleNext(2600)
    } else if (!visible && running) {
      running = false
      clearTimersAndAnims()
    }
  })
}

/* ---------- 2. Hero PR #107 Live Verification Pipeline ---------- */
function mountHeroPreviewLiveEngine(root: ParentNode, signal: AbortSignal): void {
  const card = root.querySelector<HTMLElement>('.vf-hero-preview-card')
  if (!card) return

  const readyPill = card.querySelector<HTMLElement>('.vf-preview-ready-pill')
  const statValues = Array.from(card.querySelectorAll<HTMLElement>('.vf-preview-stat-value'))
  const alertRows = Array.from(card.querySelectorAll<HTMLElement>('.vf-preview-alert'))
  const alertPills = Array.from(card.querySelectorAll<HTMLElement>('.vf-verified-pill'))
  if (!readyPill || statValues.length < 3 || alertRows.length < 2 || alertPills.length < 2) return

  let scanBeam = card.querySelector<HTMLElement>('.vf-card-scan-beam')
  if (!scanBeam) {
    scanBeam = document.createElement('div')
    scanBeam.className = 'vf-card-scan-beam'
    scanBeam.setAttribute('aria-hidden', 'true')
    card.append(scanBeam)
  }

  const setReadyText = (text: string, mode: 'scanning' | 'ready'): void => {
    const dot = readyPill.querySelector('.vf-preview-ready-dot')
    readyPill.classList.toggle('is-scanning', mode === 'scanning')
    readyPill.replaceChildren()
    if (dot) readyPill.append(dot)
    readyPill.append(document.createTextNode(text))
  }

  const applyFinalState = (): void => {
    card.dataset.livePhase = 'ready'
    setReadyText('Ready to review · 14s', 'ready')
    statValues[0].textContent = '2'
    statValues[1].textContent = '0'
    statValues[2].textContent = '100%'
    for (const row of alertRows) {
      row.classList.remove('is-pending', 'is-active-scan')
      row.classList.add('is-verified')
    }
    for (const pill of alertPills) {
      pill.textContent = 'Verified ✓'
      pill.classList.remove('is-checking')
    }
  }

  applyFinalState()
  if (prefersReducedMotion()) return

  let timerId: ReturnType<typeof globalThis.setTimeout> | undefined
  let running = false
  let stepIndex = 0
  let activeBeamAnim: ActiveAnimation | null = null
  const popAnims: ActiveAnimation[] = []

  const clearScheduled = (): void => {
    if (timerId !== undefined) {
      globalThis.clearTimeout(timerId)
      timerId = undefined
    }
    stopAnimation(activeBeamAnim)
    activeBeamAnim = null
    while (popAnims.length) stopAnimation(popAnims.pop())
  }

  const popBadge = (el: HTMLElement): void => {
    if (!canUseDomMotion(el)) return
    try {
      popAnims.push(
        animate(el, { scale: [0.84, 1.09, 1], opacity: [0.55, 1, 1] }, { duration: 0.42, ease: [0.16, 1, 0.3, 1] }) as unknown as ActiveAnimation,
      )
    } catch {
      // No-op in non-WAAPI environments.
    }
  }

  const sweepBeam = (durationSec: number): void => {
    if (!scanBeam || !canUseDomMotion(scanBeam)) return
    stopAnimation(activeBeamAnim)
    try {
      activeBeamAnim = animate(
        scanBeam,
        { opacity: [0, 0.9, 0.85, 0], y: ['-12%', '108%'] },
        { duration: durationSec, ease: 'easeInOut' },
      ) as unknown as ActiveAnimation
    } catch {
      activeBeamAnim = null
    }
  }

  const runNextStep = (): void => {
    if (!running || signal.aborted) return

    if (stepIndex === 0) {
      while (popAnims.length) stopAnimation(popAnims.pop())
      // Phase 0: Scanning diff
      card.dataset.livePhase = 'scanning'
      setReadyText('Scanning PR diff · 3 files', 'scanning')
      statValues[0].textContent = '0'
      statValues[1].textContent = '0'
      statValues[2].textContent = '0%'
      alertRows.forEach((row) => {
        row.classList.add('is-pending')
        row.classList.remove('is-verified', 'is-active-scan')
      })
      alertPills.forEach((pill) => {
        pill.textContent = 'Checking…'
        pill.classList.add('is-checking')
      })
      sweepBeam(1.25)
      stepIndex = 1
      timerId = globalThis.setTimeout(runNextStep, 1250)
      return
    }

    if (stepIndex === 1) {
      // Phase 1: Finding 1 verified
      card.dataset.livePhase = 'verifying-1'
      setReadyText('Verifying citations · 1/2', 'scanning')
      statValues[0].textContent = '1'
      statValues[1].textContent = '0'
      statValues[2].textContent = '50%'
      alertRows[0].classList.remove('is-pending')
      alertRows[0].classList.add('is-verified', 'is-active-scan')
      alertPills[0].textContent = 'Verified ✓'
      alertPills[0].classList.remove('is-checking')
      popBadge(alertPills[0])
      popBadge(statValues[0])
      stepIndex = 2
      timerId = globalThis.setTimeout(runNextStep, 1050)
      return
    }

    if (stepIndex === 2) {
      // Phase 2: Finding 2 verified
      card.dataset.livePhase = 'verifying-2'
      setReadyText('Verifying citations · 2/2', 'scanning')
      statValues[0].textContent = '2'
      statValues[1].textContent = '0'
      statValues[2].textContent = '100%'
      alertRows[0].classList.remove('is-active-scan')
      alertRows[1].classList.remove('is-pending')
      alertRows[1].classList.add('is-verified', 'is-active-scan')
      alertPills[1].textContent = 'Verified ✓'
      alertPills[1].classList.remove('is-checking')
      popBadge(alertPills[1])
      popBadge(statValues[2])
      stepIndex = 3
      timerId = globalThis.setTimeout(runNextStep, 950)
      return
    }

    // Phase 3: Calm verified showcase hold
    applyFinalState()
    popBadge(readyPill)
    stepIndex = 0
    timerId = globalThis.setTimeout(runNextStep, 4600)
  }

  createViewportLoop(card, signal, (visible) => {
    if (visible && !running) {
      running = true
      stepIndex = 0
      timerId = globalThis.setTimeout(runNextStep, 1800)
    } else if (!visible && running) {
      running = false
      clearScheduled()
      applyFinalState()
    }
  })
}

/* ---------- 3. Story 1: Zero-Noise Signal Filter Engine ---------- */
function mountNoiseFilterEngine(root: ParentNode, signal: AbortSignal): void {
  const stage = root.querySelector<HTMLElement>('.vf-visual-noise-compare')
  if (!stage || prefersReducedMotion()) return

  const mutedBars = Array.from(stage.querySelectorAll<HTMLElement>('.vf-noise-bar.is-muted'))
  const cleanBar = stage.querySelector<HTMLElement>('.vf-noise-bar.is-clean')
  const afterCard = stage.querySelector<HTMLElement>('.vf-noise-card.is-after')
  const fixedBadge = stage.querySelector<HTMLElement>('.vf-noise-badge.is-fixed')
  if (!mutedBars.length || !cleanBar || !afterCard) return

  let timerId: ReturnType<typeof globalThis.setTimeout> | undefined
  let running = false
  const anims: ActiveAnimation[] = []

  const stopAll = (): void => {
    if (timerId !== undefined) {
      globalThis.clearTimeout(timerId)
      timerId = undefined
    }
    while (anims.length) stopAnimation(anims.pop())
    afterCard.classList.remove('is-filtering')
  }

  const runCycle = (): void => {
    if (!running || signal.aborted) return
    while (anims.length) stopAnimation(anims.pop())

    // Step A: Chatter pulse across noisy bot bars
    mutedBars.forEach((bar, i) => {
      if (!canUseDomMotion(bar)) return
      try {
        anims.push(
          animate(
            bar,
            { opacity: [0.35, 0.95, 0.28], scaleX: [0.88, 1, 0.72] },
            { duration: 0.95, delay: i * 0.08, ease: 'easeInOut' },
          ) as unknown as ActiveAnimation,
        )
      } catch {
        // Ignore in stub DOM
      }
    })

    // Step B: Veriforge filters signal into 1 crisp emerald verified bar
    timerId = globalThis.setTimeout(() => {
      if (!running || signal.aborted) return
      afterCard.classList.add('is-filtering')
      if (canUseDomMotion(cleanBar)) {
        try {
          anims.push(
            animate(
              cleanBar,
              { scaleX: [0.14, 1], opacity: [0.55, 1] },
              { duration: 0.78, ease: [0.16, 1, 0.3, 1] },
            ) as unknown as ActiveAnimation,
          )
        } catch {
          // Ignore in stub DOM
        }
      }
      if (fixedBadge && canUseDomMotion(fixedBadge)) {
        try {
          anims.push(
            animate(
              fixedBadge,
              { scale: [0.9, 1.08, 1] },
              { duration: 0.45, delay: 0.32, ease: [0.16, 1, 0.3, 1] },
            ) as unknown as ActiveAnimation,
          )
        } catch {
          // Ignore in stub DOM
        }
      }

      timerId = globalThis.setTimeout(() => {
        afterCard.classList.remove('is-filtering')
        timerId = globalThis.setTimeout(runCycle, 2600)
      }, 1150)
    }, 850)
  }

  createViewportLoop(stage, signal, (visible) => {
    if (visible && !running) {
      running = true
      timerId = globalThis.setTimeout(runCycle, 500)
    } else if (!visible && running) {
      running = false
      stopAll()
    }
  })
}

/* ---------- 4. Story 2: Living 98% Security Telemetry Ring ---------- */
function mountSecurityRingEngine(root: ParentNode, signal: AbortSignal): void {
  const stage = root.querySelector<HTMLElement>('.vf-visual-security-card')
  if (!stage) return

  const progressCircle = stage.querySelector<SVGElement>('.vf-security-ring-progress')
  const scoreEl = stage.querySelector<HTMLElement>('.vf-security-ring-score')
  const labelEl = stage.querySelector<HTMLElement>('.vf-security-ring-label')
  const checkRows = Array.from(stage.querySelectorAll<HTMLElement>('.vf-security-check-row'))
  const checkMarks = Array.from(stage.querySelectorAll<HTMLElement>('.vf-security-check-mark'))
  if (!progressCircle || !scoreEl || !labelEl || checkRows.length < 3 || checkMarks.length < 3) return

  const setRingPercent = (pct: number): void => {
    const rounded = Math.round(Math.max(0, Math.min(100, pct)))
    scoreEl.textContent = `${rounded}%`
    progressCircle.setAttribute('stroke-dashoffset', String(securityDashOffsetForPercent(pct)))
  }

  const applyFinalProtected = (): void => {
    stage.dataset.securityPhase = 'protected'
    setRingPercent(98)
    labelEl.textContent = 'Protected'
    labelEl.classList.remove('is-scanning')
    checkRows.forEach((row, i) => {
      row.classList.remove('is-scanning', 'is-queued')
      row.classList.add('is-passed')
      const mark = checkMarks[i]
      if (mark) mark.textContent = '✓'
    })
  }

  applyFinalProtected()
  if (prefersReducedMotion()) return

  let timerId: ReturnType<typeof globalThis.setTimeout> | undefined
  let running = false
  let currentPct = 98
  let numAnim: ActiveAnimation | null = null
  const popAnims: ActiveAnimation[] = []

  const stopAll = (): void => {
    if (timerId !== undefined) {
      globalThis.clearTimeout(timerId)
      timerId = undefined
    }
    stopAnimation(numAnim)
    numAnim = null
    while (popAnims.length) stopAnimation(popAnims.pop())
  }

  const animateRingTo = (targetPct: number, durationSec: number): void => {
    stopAnimation(numAnim)
    const startPct = currentPct
    if (typeof requestAnimationFrame !== 'function') {
      currentPct = targetPct
      setRingPercent(targetPct)
      return
    }
    try {
      numAnim = animate(startPct, targetPct, {
        duration: durationSec,
        ease: [0.22, 1, 0.36, 1],
        onUpdate: (latest: number) => {
          currentPct = latest
          setRingPercent(latest)
        },
      }) as unknown as ActiveAnimation
    } catch {
      currentPct = targetPct
      setRingPercent(targetPct)
    }
  }

  const popMark = (el: HTMLElement): void => {
    if (!canUseDomMotion(el)) return
    try {
      popAnims.push(
        animate(el, { scale: [0.65, 1.2, 1] }, { duration: 0.42, ease: [0.16, 1, 0.3, 1] }) as unknown as ActiveAnimation,
      )
    } catch {
      // Ignore in stub DOM
    }
  }

  const runSecurityAuditCycle = (): void => {
    if (!running || signal.aborted) return

    // Reset into live scan telemetry sweep
    stage.dataset.securityPhase = 'scanning'
    labelEl.textContent = 'Scanning…'
    labelEl.classList.add('is-scanning')
    currentPct = 12
    setRingPercent(12)

    while (popAnims.length) stopAnimation(popAnims.pop())
    checkRows.forEach((row, i) => {
      row.classList.remove('is-passed', 'is-scanning')
      row.classList.add('is-queued')
      const mark = checkMarks[i]
      if (mark) mark.textContent = '•'
    })

    const phases: readonly { rowIndex: number; targetPct: number; delayMs: number }[] = [
      { rowIndex: 0, targetPct: 36, delayMs: 260 },
      { rowIndex: 1, targetPct: 68, delayMs: 1120 },
      { rowIndex: 2, targetPct: 98, delayMs: 1980 },
    ]

    const scheduleStep = (idx: number): void => {
      if (!running || signal.aborted) return
      const step = phases[idx]
      if (!step) {
        applyFinalProtected()
        if (canUseDomMotion(scoreEl)) {
          try {
            popAnims.push(
              animate(scoreEl, { scale: [0.92, 1.07, 1] }, { duration: 0.45, ease: [0.16, 1, 0.3, 1] }) as unknown as ActiveAnimation,
            )
          } catch {
            // Ignore in stub DOM
          }
        }
        timerId = globalThis.setTimeout(runSecurityAuditCycle, 4400)
        return
      }

      const row = checkRows[step.rowIndex]
      const mark = checkMarks[step.rowIndex]
      row.classList.remove('is-queued')
      row.classList.add('is-scanning')
      mark.textContent = '◌'
      animateRingTo(step.targetPct, 0.72)

      timerId = globalThis.setTimeout(() => {
        if (!running || signal.aborted) return
        row.classList.remove('is-scanning')
        row.classList.add('is-passed')
        mark.textContent = '✓'
        popMark(mark)
        timerId = globalThis.setTimeout(() => scheduleStep(idx + 1), 320)
      }, 640)
    }

    timerId = globalThis.setTimeout(() => scheduleStep(0), 280)
  }

  createViewportLoop(stage, signal, (visible) => {
    if (visible && !running) {
      running = true
      timerId = globalThis.setTimeout(runSecurityAuditCycle, 700)
    } else if (!visible && running) {
      running = false
      stopAll()
      applyFinalProtected()
    }
  })
}

/* ---------- 5. Story 3: Living Self-Learning Team Memory Curve ---------- */
function mountGrowthMemoryEngine(root: ParentNode, signal: AbortSignal): void {
  const stage = root.querySelector<HTMLElement>('.vf-visual-growth-card')
  if (!stage) return

  const curvePath = stage.querySelector<SVGElement>('.vf-growth-curve-path')
  const tracerDot = stage.querySelector<SVGElement>('.vf-growth-tracer-dot')
  const peakRipple = stage.querySelector<SVGElement>('.vf-growth-peak-ripple')
  const pill = stage.querySelector<HTMLElement>('.vf-growth-pill')
  const nodes = Array.from(stage.querySelectorAll<HTMLElement>('.vf-growth-node'))
  if (!curvePath || !tracerDot || !nodes.length) return

  const initialPillText = pill?.textContent?.trim() || '557+ Learned Patterns'
  const pillNumMatch = /^([0-9]+)/.exec(initialPillText)
  const targetPatternCount = pillNumMatch ? Number(pillNumMatch[1]) : 557
  const startPatternCount = Math.max(0, targetPatternCount - 60)

  const applyFinalCurve = (): void => {
    curvePath.setAttribute('stroke-dashoffset', '0')
    tracerDot.setAttribute('cx', '342')
    tracerDot.setAttribute('cy', '22')
    nodes.forEach((n) => n.classList.add('is-active'))
    if (pill) pill.textContent = initialPillText
  }

  applyFinalCurve()
  if (prefersReducedMotion()) return

  let timerId: ReturnType<typeof globalThis.setTimeout> | undefined
  let running = false
  let curveAnim: ActiveAnimation | null = null
  const extraAnims: ActiveAnimation[] = []

  const stopAll = (): void => {
    if (timerId !== undefined) {
      globalThis.clearTimeout(timerId)
      timerId = undefined
    }
    stopAnimation(curveAnim)
    curveAnim = null
    while (extraAnims.length) stopAnimation(extraAnims.pop())
  }

  const runGrowthCycle = (): void => {
    if (!running || signal.aborted) return
    stopAnimation(curveAnim)
    while (extraAnims.length) stopAnimation(extraAnims.pop())
    nodes.forEach((n) => n.classList.remove('is-active'))

    if (typeof requestAnimationFrame !== 'function') {
      applyFinalCurve()
      return
    }
    try {
      curveAnim = animate(0, 1, {
        duration: 2.35,
        ease: [0.25, 0.9, 0.3, 1],
        onUpdate: (progress: number) => {
          curvePath.setAttribute('stroke-dashoffset', String(Number(((1 - progress) * 100).toFixed(2))))
          const pt = evaluateGrowthCurvePoint(progress)
          tracerDot.setAttribute('cx', pt.x.toFixed(1))
          tracerDot.setAttribute('cy', pt.y.toFixed(1))

          if (nodes[0]) nodes[0].classList.toggle('is-active', progress >= 0.18)
          if (nodes[1]) nodes[1].classList.toggle('is-active', progress >= 0.56)
          if (nodes[2]) nodes[2].classList.toggle('is-active', progress >= 0.92)

          if (pill) {
            const count = Math.round(startPatternCount + progress * (targetPatternCount - startPatternCount))
            pill.textContent = `${count}+ Learned Patterns`
          }
        },
        onComplete: () => {
          if (!running || signal.aborted) return
          applyFinalCurve()
          if (peakRipple && canUseDomMotion(peakRipple)) {
            try {
              extraAnims.push(
                animate(
                  peakRipple,
                  { scale: [0.7, 2.3], opacity: [0.75, 0] },
                  { duration: 0.95, ease: 'easeOut' },
                ) as unknown as ActiveAnimation,
              )
            } catch {
              // Ignore in stub DOM
            }
          }
          if (pill && canUseDomMotion(pill)) {
            try {
              extraAnims.push(
                animate(pill, { scale: [0.95, 1.06, 1] }, { duration: 0.42, ease: [0.16, 1, 0.3, 1] }) as unknown as ActiveAnimation,
              )
            } catch {
              // Ignore in stub DOM
            }
          }
          timerId = globalThis.setTimeout(runGrowthCycle, 3900)
        },
      }) as unknown as ActiveAnimation
    } catch {
      applyFinalCurve()
    }
  }

  createViewportLoop(stage, signal, (visible) => {
    if (visible && !running) {
      running = true
      timerId = globalThis.setTimeout(runGrowthCycle, 650)
    } else if (!visible && running) {
      running = false
      stopAll()
      applyFinalCurve()
    }
  })
}

/* ---------- 6. Section 4: Sequential Workflow Pipeline Pulse ---------- */
function mountWorkflowPulseEngine(root: ParentNode, signal: AbortSignal): void {
  const section = root.querySelector<HTMLElement>('.vf-workflow-section')
  if (!section || prefersReducedMotion()) return

  const cards = Array.from(section.querySelectorAll<HTMLElement>('.vf-integration-card'))
  if (!cards.length) return

  let activeIdx = 0
  let pausedByHover = false
  let running = false
  let timerId: ReturnType<typeof globalThis.setTimeout> | undefined
  const cardAnims: ActiveAnimation[] = []

  const setActive = (idx: number): void => {
    while (cardAnims.length) stopAnimation(cardAnims.pop())
    cards.forEach((card, i) => {
      const isCurrent = i === idx
      card.classList.toggle('is-live-pulse', isCurrent)
      if (isCurrent && canUseDomMotion(card)) {
        try {
          cardAnims.push(
            animate(card, { y: [0, -3, 0] }, { duration: 0.55, ease: [0.16, 1, 0.3, 1] }) as unknown as ActiveAnimation,
          )
        } catch {
          // Ignore in stub DOM
        }
      }
    })
  }

  cards.forEach((card, i) => {
    card.addEventListener(
      'pointerenter',
      () => {
        pausedByHover = true
        activeIdx = i
        setActive(i)
      },
      { passive: true, signal },
    )
    card.addEventListener(
      'pointerleave',
      () => {
        pausedByHover = false
      },
      { passive: true, signal },
    )
  })

  const tick = (): void => {
    if (!running || signal.aborted) return
    if (!pausedByHover) {
      setActive(activeIdx)
      activeIdx = (activeIdx + 1) % cards.length
    }
    timerId = globalThis.setTimeout(tick, 1350)
  }

  createViewportLoop(section, signal, (visible) => {
    if (visible && !running) {
      running = true
      timerId = globalThis.setTimeout(tick, 450)
    } else if (!visible && running) {
      running = false
      if (timerId !== undefined) {
        globalThis.clearTimeout(timerId)
        timerId = undefined
      }
      while (cardAnims.length) stopAnimation(cardAnims.pop())
      cards.forEach((c) => c.classList.remove('is-live-pulse'))
    }
  })
}

/* ---------- 7. Interactive Pointer Holographic Spotlight ---------- */
function mountPointerSpotlight(root: ParentNode, signal: AbortSignal): void {
  if (prefersReducedMotion()) return
  const targets = Array.from(
    root.querySelectorAll<HTMLElement>(
      '.vf-visual-stage, .vf-hero-preview-card, .vf-pricing-card, .vf-integration-card',
    ),
  )
  for (const el of targets) {
    el.addEventListener(
      'pointermove',
      (event: PointerEvent) => {
        if (event.pointerType === 'touch' || typeof el.getBoundingClientRect !== 'function') return
        const rect = el.getBoundingClientRect()
        if (!rect || rect.width <= 0 || rect.height <= 0) return
        const x = ((event.clientX - rect.left) / rect.width) * 100
        const y = ((event.clientY - rect.top) / rect.height) * 100
        el.style.setProperty('--vf-mx', `${x.toFixed(1)}%`)
        el.style.setProperty('--vf-my', `${y.toFixed(1)}%`)
      },
      { passive: true, signal },
    )
  }
}

export function mountLandingLivingUi(root: ParentNode, signal: AbortSignal): void {
  if (typeof root.querySelector !== 'function' || typeof root.querySelectorAll !== 'function') {
    return
  }
  runHeroMotionEntrance(root, signal)
  mountHeroHeadlineRotator(root, signal)
  mountHeroPreviewLiveEngine(root, signal)
  mountNoiseFilterEngine(root, signal)
  mountSecurityRingEngine(root, signal)
  mountGrowthMemoryEngine(root, signal)
  mountWorkflowPulseEngine(root, signal)
  mountPointerSpotlight(root, signal)
}
