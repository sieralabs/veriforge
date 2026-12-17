// Analytics styles are loaded statically via src/styles/analytics.css in src/main.ts.

const SVG_NS = 'http://www.w3.org/2000/svg'
const ANALYTICS_WINDOWS: readonly AnalyticsWindowDays[] = [7, 30, 90] as const
const MAX_DAILY_SERIES_POINTS = 366
const MAX_TOP_REPOSITORIES = 100
let chartGradientSeq = 0

export type AnalyticsWindowDays = 7 | 30 | 90
export type AnalyticsTabId = 'summary' | 'velocity' | 'severity' | 'repositories'

const ANALYTICS_TABS: readonly Readonly<{ id: AnalyticsTabId; label: string }>[] = [
  { id: 'summary', label: 'Summary' },
  { id: 'velocity', label: 'Velocity' },
  { id: 'severity', label: 'Severity & Issues' },
  { id: 'repositories', label: 'Repositories' },
] as const

export type AnalyticsKpis = Readonly<{
  total_reviews: number
  completed_reviews: number
  total_findings: number
  high_critical_findings: number
  citations_verified: number
  verification_rate_pct: number
  triage_resolved_count: number
  active_automations: number
  tracked_repos: number
}>

export type AnalyticsDailyPoint = Readonly<{
  date: string
  reviews: number
  findings: number
  high_critical: number
}>

export type AnalyticsRepoRow = Readonly<{
  repository: string
  reviews: number
  findings: number
  high_critical: number
}>

export type AnalyticsSeverityBreakdown = Readonly<{
  high_critical: number
  standard: number
}>

export type AnalyticsTriageBreakdown = Readonly<{
  open: number
  in_progress: number
  resolved: number
  dismissed: number
}>

export type AnalyticsPayload = Readonly<{
  window_days: AnalyticsWindowDays
  kpis: AnalyticsKpis
  daily_series: readonly AnalyticsDailyPoint[]
  top_repositories: readonly AnalyticsRepoRow[]
  severity_breakdown: AnalyticsSeverityBreakdown
  triage_breakdown: AnalyticsTriageBreakdown
}>

export type MountAnalyticsOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export class AnalyticsApiError extends Error {
  readonly status: number

  constructor(message: string, status: number) {
    super(message)
    this.name = 'AnalyticsApiError'
    this.status = status
  }
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function normalizeWindowDays(
  value: unknown,
  fallback: AnalyticsWindowDays = 30,
): AnalyticsWindowDays {
  if (value === 7 || value === 30 || value === 90) return value
  return fallback
}

function toNonNegativeInt(value: unknown, fallback = 0): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback
  return Math.max(0, Math.round(value))
}

function toClampedPct(value: unknown, fallback = 0): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback
  const clamped = Math.min(100, Math.max(0, value))
  return Math.round(clamped * 10) / 10
}

function safeFinite(value: number, fallback = 0): number {
  return Number.isFinite(value) ? value : fallback
}

function clamp(value: number, min: number, max: number): number {
  const finite = safeFinite(value, min)
  if (finite < min) return min
  if (finite > max) return max
  return finite
}

function fmtCoord(value: number): string {
  return safeFinite(value, 0).toFixed(2)
}

function safeRatioPct(part: number, total: number): number {
  if (!Number.isFinite(part) || !Number.isFinite(total) || total <= 0 || part <= 0) {
    return 0
  }
  const raw = (part / total) * 100
  if (!Number.isFinite(raw)) return 0
  return Math.min(100, Math.max(0, Math.round(raw * 10) / 10))
}

function formatPercent(value: number): string {
  const clamped = toClampedPct(value, 0)
  return Number.isInteger(clamped) ? String(clamped) : clamped.toFixed(1)
}

function ceilNiceValue(maxValue: number): number {
  if (!Number.isFinite(maxValue) || maxValue <= 0) return 4
  if (maxValue <= 4) return 4
  const magnitude = Math.pow(10, Math.floor(Math.log10(maxValue)))
  const normalized = maxValue / magnitude
  let niceFactor = 10
  if (normalized <= 1.2) niceFactor = 1.2
  else if (normalized <= 2) niceFactor = 2
  else if (normalized <= 4) niceFactor = 4
  else if (normalized <= 5) niceFactor = 5
  else if (normalized <= 8) niceFactor = 8
  const result = Math.ceil(niceFactor * magnitude)
  return Number.isFinite(result) && result >= 1 ? result : Math.max(4, Math.ceil(maxValue))
}

function truncateCodePoints(value: string, maxCodePoints: number): string {
  const chars = Array.from(value)
  return chars.length <= maxCodePoints ? value : chars.slice(0, maxCodePoints).join('')
}

function stripLoneSurrogates(value: string): string {
  let out = ''
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = i + 1 < value.length ? value.charCodeAt(i + 1) : 0
      if (next >= 0xdc00 && next <= 0xdfff) {
        out += value[i] + value[i + 1]
        i += 1
      }
      continue
    }
    if (code >= 0xdc00 && code <= 0xdfff) {
      continue
    }
    out += value[i]
  }
  return out
}

export function buildRepoReviewHref(repository: string): string {
  const cleaned = stripLoneSurrogates(repository.trim())
  if (!cleaned) return '/review'
  try {
    return `/review?repo=${encodeURIComponent(cleaned)}`
  } catch {
    return '/review'
  }
}

function formatShortDateLabel(rawDate: string): string {
  const trimmed = rawDate.trim()
  const isoMatch = /^(\d{4})-(\d{2})-(\d{2})/.exec(trimmed)
  if (isoMatch) {
    return `${isoMatch[2]}-${isoMatch[3]}`
  }
  return truncateCodePoints(trimmed, 10)
}

export function parseAnalyticsPayload(
  raw: unknown,
  fallbackDays: AnalyticsWindowDays = 30,
): AnalyticsPayload {
  if (!isPlainRecord(raw)) {
    throw new AnalyticsApiError('Received an invalid analytics response payload.', 502)
  }
  if (!isPlainRecord(raw.kpis)) {
    throw new AnalyticsApiError('Analytics response is missing required KPI metrics.', 502)
  }

  const rawKpis = raw.kpis
  const totalReviews = toNonNegativeInt(rawKpis.total_reviews)
  const completedReviews = toNonNegativeInt(rawKpis.completed_reviews)
  const totalFindings = toNonNegativeInt(rawKpis.total_findings)
  const highCriticalFindings = toNonNegativeInt(rawKpis.high_critical_findings)
  const citationsVerified = toNonNegativeInt(rawKpis.citations_verified)
  const verificationRatePct = toClampedPct(rawKpis.verification_rate_pct)
  const triageResolvedCount = toNonNegativeInt(rawKpis.triage_resolved_count)
  const activeAutomations = toNonNegativeInt(rawKpis.active_automations)
  const trackedRepos = toNonNegativeInt(rawKpis.tracked_repos)

  const kpis: AnalyticsKpis = {
    total_reviews: totalReviews,
    completed_reviews: completedReviews,
    total_findings: totalFindings,
    high_critical_findings: highCriticalFindings,
    citations_verified: citationsVerified,
    verification_rate_pct: verificationRatePct,
    triage_resolved_count: triageResolvedCount,
    active_automations: activeAutomations,
    tracked_repos: trackedRepos,
  }

  const dailySeries: AnalyticsDailyPoint[] = []
  if (Array.isArray(raw.daily_series)) {
    const limit = Math.min(raw.daily_series.length, MAX_DAILY_SERIES_POINTS)
    for (let i = 0; i < limit; i += 1) {
      const item = raw.daily_series[i]
      if (!isPlainRecord(item)) continue
      const dateStr = typeof item.date === 'string' ? item.date.trim() : ''
      if (!dateStr) continue
      dailySeries.push({
        date: truncateCodePoints(dateStr, 32),
        reviews: toNonNegativeInt(item.reviews),
        findings: toNonNegativeInt(item.findings),
        high_critical: toNonNegativeInt(item.high_critical),
      })
    }
  }

  const topRepositories: AnalyticsRepoRow[] = []
  if (Array.isArray(raw.top_repositories)) {
    const limit = Math.min(raw.top_repositories.length, MAX_TOP_REPOSITORIES)
    for (let i = 0; i < limit; i += 1) {
      const item = raw.top_repositories[i]
      if (!isPlainRecord(item)) continue
      const repoName = typeof item.repository === 'string' ? item.repository.trim() : ''
      if (!repoName) continue
      topRepositories.push({
        repository: truncateCodePoints(repoName, 200),
        reviews: toNonNegativeInt(item.reviews),
        findings: toNonNegativeInt(item.findings),
        high_critical: toNonNegativeInt(item.high_critical),
      })
    }
  }

  const rawSeverity = isPlainRecord(raw.severity_breakdown) ? raw.severity_breakdown : null
  const severityBreakdown: AnalyticsSeverityBreakdown = {
    high_critical: rawSeverity
      ? toNonNegativeInt(rawSeverity.high_critical)
      : highCriticalFindings,
    standard: rawSeverity
      ? toNonNegativeInt(rawSeverity.standard)
      : Math.max(0, totalFindings - highCriticalFindings),
  }

  const rawTriage = isPlainRecord(raw.triage_breakdown) ? raw.triage_breakdown : null
  const triageBreakdown: AnalyticsTriageBreakdown = {
    open: rawTriage ? toNonNegativeInt(rawTriage.open) : 0,
    in_progress: rawTriage ? toNonNegativeInt(rawTriage.in_progress) : 0,
    resolved: rawTriage ? toNonNegativeInt(rawTriage.resolved) : triageResolvedCount,
    dismissed: rawTriage ? toNonNegativeInt(rawTriage.dismissed) : 0,
  }

  return {
    window_days: normalizeWindowDays(raw.window_days, fallbackDays),
    kpis,
    daily_series: dailySeries,
    top_repositories: topRepositories,
    severity_breakdown: severityBreakdown,
    triage_breakdown: triageBreakdown,
  }
}

async function fetchAnalytics(
  days: AnalyticsWindowDays,
  options: Readonly<{ fetchImpl?: typeof fetch; signal?: AbortSignal }> = {},
): Promise<AnalyticsPayload> {
  const fetchFn = options.fetchImpl ?? globalThis.fetch
  const safeDays = normalizeWindowDays(days, 30)
  const response = await fetchFn(`/v1/me/analytics?days=${safeDays}`, {
    method: 'GET',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
    },
    signal: options.signal,
  })

  if (!response.ok) {
    let errorMessage = ''
    try {
      const body: unknown = await response.json()
      if (isPlainRecord(body)) {
        if (typeof body.error === 'string' && body.error.trim()) {
          errorMessage = body.error.trim()
        } else if (typeof body.message === 'string' && body.message.trim()) {
          errorMessage = body.message.trim()
        }
      }
    } catch {
      // Ignore non-JSON error body and fall back to status text.
    }
    if (!errorMessage) {
      if (response.status === 401) {
        errorMessage = 'Your session has expired. Sign in to view workspace analytics.'
      } else if (response.status === 403) {
        errorMessage = 'You do not have permission to view analytics for this workspace.'
      } else {
        errorMessage = `Unable to load analytics right now (HTTP ${response.status}).`
      }
    }
    throw new AnalyticsApiError(errorMessage, response.status)
  }

  let parsedBody: unknown
  try {
    parsedBody = await response.json()
  } catch {
    throw new AnalyticsApiError('Analytics endpoint returned malformed JSON.', 502)
  }
  return parseAnalyticsPayload(parsedBody, safeDays)
}

function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  text?: string,
  className?: string,
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  if (text !== undefined) node.textContent = text
  if (className) node.className = className
  return node
}

function svgEl<K extends keyof SVGElementTagNameMap>(
  tag: K,
  attrs: Record<string, string | number> = {},
  text?: string,
): SVGElementTagNameMap[K] {
  const node = document.createElementNS(SVG_NS, tag)
  for (const [key, rawVal] of Object.entries(attrs)) {
    const val = typeof rawVal === 'number' ? fmtCoord(rawVal) : rawVal
    node.setAttribute(key, val)
  }
  if (text !== undefined) {
    node.textContent = text
  }
  return node
}

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
}>

function readFocusKey(
  node: (Element & { dataset?: Record<string, string> }) | null | undefined,
): string | undefined {
  if (!node) return undefined
  const fromDataset = node.dataset?.focusKey?.trim()
  if (fromDataset) return fromDataset
  const fromAttr =
    typeof node.getAttribute === 'function'
      ? node.getAttribute('data-focus-key')?.trim()
      : undefined
  return fromAttr || undefined
}

function isFocusableTarget(node: HTMLElement | null): node is HTMLElement {
  if (!node || typeof node.focus !== 'function') return false
  if ('disabled' in node && Boolean((node as HTMLButtonElement).disabled)) return false
  if (typeof node.getAttribute === 'function' && node.getAttribute('aria-disabled') === 'true') {
    return false
  }
  let cursor: (HTMLElement & { parentElement?: HTMLElement | null }) | null = node
  while (cursor) {
    if (
      cursor.hidden === true ||
      (typeof cursor.getAttribute === 'function' && cursor.getAttribute('hidden') !== null)
    ) {
      return false
    }
    cursor = cursor.parentElement ?? null
  }
  return true
}

function captureActiveFocus(container: HTMLElement): FocusSnapshot | null {
  if (typeof document === 'undefined') return null
  const active = document.activeElement as
    | (HTMLElement & { dataset?: Record<string, string>; id?: string })
    | null
  if (!active) return null
  const isInside =
    typeof container.contains === 'function' ? container.contains(active) : active === container
  if (!isInside) return null
  const focusKey = readFocusKey(active)
  const id = typeof active.id === 'string' && active.id.trim() ? active.id.trim() : undefined
  if (!focusKey && !id) return null
  return { focusKey, id }
}

function findFocusableBySnapshot(root: HTMLElement, snapshot: FocusSnapshot): HTMLElement | null {
  if (typeof root.querySelector === 'function') {
    const escapeCss = (val: string): string =>
      typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
        ? CSS.escape(val)
        : val.replace(/["\\]/g, '\\$&')
    try {
      if (snapshot.focusKey) {
        const byKey = root.querySelector<HTMLElement>(
          `[data-focus-key="${escapeCss(snapshot.focusKey)}"]`,
        )
        if (byKey) return byKey
      }
      if (snapshot.id) {
        const byId = root.querySelector<HTMLElement>(`#${escapeCss(snapshot.id)}`)
        if (byId) return byId
      }
    } catch {
      // Fall through to safe tree walk if selector syntax is rejected.
    }
  }

  const walk = (node: unknown): HTMLElement | null => {
    if (!node || typeof node !== 'object') return null
    const candidate = node as HTMLElement & {
      dataset?: Record<string, string>
      children?: ArrayLike<unknown>
    }
    if (snapshot.focusKey && readFocusKey(candidate) === snapshot.focusKey) return candidate
    if (snapshot.id && candidate.id === snapshot.id) return candidate
    if (candidate.children) {
      for (let i = 0; i < candidate.children.length; i += 1) {
        const hit = walk(candidate.children[i])
        if (hit) return hit
      }
    }
    return null
  }
  return walk(root)
}

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return
  const target = findFocusableBySnapshot(root, snapshot)
  if (isFocusableTarget(target)) {
    target.focus({ preventScroll: true })
    return
  }
  const headingFallback = findFocusableBySnapshot(root, { focusKey: 'analytics-heading' })
  if (isFocusableTarget(headingFallback)) {
    headingFallback.focus({ preventScroll: true })
  }
}

export type BuildTrendChartOptions = Readonly<{
  onSelectPoint?: (point: AnalyticsDailyPoint, index: number) => void
  signal?: AbortSignal
}>

export function buildTrendChartSvg(
  series: readonly AnalyticsDailyPoint[],
  options: BuildTrendChartOptions = {},
): SVGSVGElement {
  const width = 720
  const height = 260
  const padTop = 20
  const padRight = 24
  const padBottom = 36
  const padLeft = 46
  const plotWidth = width - padLeft - padRight
  const plotHeight = height - padTop - padBottom

  const safeSeries: AnalyticsDailyPoint[] = []
  if (Array.isArray(series)) {
    for (const point of series) {
      if (!point || typeof point !== 'object') continue
      const date = typeof point.date === 'string' && point.date.trim() ? point.date.trim() : 'n/a'
      safeSeries.push({
        date,
        reviews: toNonNegativeInt(point.reviews),
        findings: toNonNegativeInt(point.findings),
        high_critical: toNonNegativeInt(point.high_critical),
      })
    }
  }

  let maxRaw = 0
  for (const point of safeSeries) {
    if (point.reviews > maxRaw) maxRaw = point.reviews
    if (point.findings > maxRaw) maxRaw = point.findings
    if (point.high_critical > maxRaw) maxRaw = point.high_critical
  }
  const yMax = ceilNiceValue(maxRaw)

  const svg = svgEl('svg', {
    class: 'vf-an-chart-svg',
    viewBox: `0 0 ${width} ${height}`,
    role: 'group',
    'aria-label': `Daily review and finding trend across ${safeSeries.length} day${safeSeries.length === 1 ? '' : 's'}`,
  })

  // Defs for subtle emerald bar gradient
  const gradientId = `vf-an-emerald-bar-grad-${++chartGradientSeq}`
  const defs = svgEl('defs')
  const barGradient = svgEl('linearGradient', {
    id: gradientId,
    x1: '0',
    y1: '0',
    x2: '0',
    y2: '1',
  })
  barGradient.append(
    svgEl('stop', { offset: '0%', class: 'vf-an-grad-stop-start', 'stop-opacity': '0.92' }),
    svgEl('stop', { offset: '100%', class: 'vf-an-grad-stop-end', 'stop-opacity': '0.28' }),
  )
  defs.append(barGradient)
  svg.append(defs)

  // Horizontal gridlines & Y-axis labels
  const gridGroup = svgEl('g', { class: 'vf-an-chart-grid' })
  const tickCount = 4
  for (let t = 0; t <= tickCount; t += 1) {
    const ratio = t / tickCount
    const yPos = clamp(padTop + plotHeight - ratio * plotHeight, padTop, padTop + plotHeight)
    const tickVal = Math.round(ratio * yMax)

    gridGroup.append(
      svgEl('line', {
        class: t === 0 ? 'vf-an-chart-axis-line' : 'vf-an-chart-grid-line',
        x1: fmtCoord(padLeft),
        y1: fmtCoord(yPos),
        x2: fmtCoord(padLeft + plotWidth),
        y2: fmtCoord(yPos),
        'stroke-width': '1',
        ...(t > 0 ? { 'stroke-dasharray': '3 4' } : {}),
      }),
      svgEl(
        'text',
        {
          class: 'vf-an-chart-axis-label',
          x: fmtCoord(padLeft - 8),
          y: fmtCoord(yPos + 4),
          'text-anchor': 'end',
          'font-size': '10.5',
        },
        String(tickVal),
      ),
    )
  }
  svg.append(gridGroup)

  const count = safeSeries.length
  if (count === 0) {
    return svg
  }

  const slotWidth = plotWidth / Math.max(1, count)
  const barWidth = clamp(slotWidth * 0.52, 4, 28)

  const barsGroup = svgEl('g', { class: 'vf-an-chart-bars' })
  const findingsCoords: Array<{ x: number; y: number; point: AnalyticsDailyPoint; index: number }> =
    []

  for (let i = 0; i < count; i += 1) {
    const point = safeSeries[i]
    const centerX = clamp(padLeft + slotWidth * (i + 0.5), padLeft, padLeft + plotWidth)

    const reviewRatio = clamp(point.reviews / yMax, 0, 1)
    const barHeight = clamp(reviewRatio * plotHeight, 0, plotHeight)
    const barY = clamp(padTop + plotHeight - barHeight, padTop, padTop + plotHeight)
    const barX = clamp(centerX - barWidth / 2, padLeft, padLeft + plotWidth - barWidth)

    if (barHeight > 0) {
      barsGroup.append(
        svgEl('rect', {
          x: fmtCoord(barX),
          y: fmtCoord(barY),
          width: fmtCoord(barWidth),
          height: fmtCoord(barHeight),
          rx: '3',
          fill: `url(#${gradientId})`,
          'data-series': 'reviews',
          'data-date': point.date,
        }),
      )
    }

    const findingRatio = clamp(point.findings / yMax, 0, 1)
    const findingY = clamp(padTop + plotHeight - findingRatio * plotHeight, padTop, padTop + plotHeight)
    findingsCoords.push({ x: centerX, y: findingY, point, index: i })
  }
  svg.append(barsGroup)

  // Findings amber line path
  if (findingsCoords.length >= 2) {
    const pathSegments = findingsCoords.map(
      (coord, idx) => `${idx === 0 ? 'M' : 'L'} ${fmtCoord(coord.x)} ${fmtCoord(coord.y)}`,
    )
    svg.append(
      svgEl('path', {
        class: 'vf-an-chart-findings-line',
        d: pathSegments.join(' '),
        fill: 'none',
        'stroke-width': '2.25',
        'stroke-linecap': 'round',
        'stroke-linejoin': 'round',
        'data-series': 'findings-line',
      }),
    )
  }

  // Findings amber points + crimson high/critical ring markers
  const pointsGroup = svgEl('g', { class: 'vf-an-chart-points' })
  const pointRadius = count > 45 ? 2.5 : 3.75
  for (const coord of findingsCoords) {
    pointsGroup.append(
      svgEl('circle', {
        class: 'vf-an-chart-findings-pt',
        cx: fmtCoord(coord.x),
        cy: fmtCoord(coord.y),
        r: fmtCoord(pointRadius),
        'stroke-width': '1.5',
        'data-series': 'findings-point',
        'data-date': coord.point.date,
      }),
    )
    if (coord.point.high_critical > 0) {
      const hcRatio = clamp(coord.point.high_critical / yMax, 0, 1)
      const hcY = clamp(padTop + plotHeight - hcRatio * plotHeight, padTop, padTop + plotHeight)
      pointsGroup.append(
        svgEl('circle', {
          class: 'vf-an-chart-hc-pt',
          cx: fmtCoord(coord.x),
          cy: fmtCoord(hcY),
          r: fmtCoord(Math.max(2.2, pointRadius - 0.6)),
          'stroke-width': '1.2',
          'data-series': 'high-critical-point',
          'data-date': coord.point.date,
        }),
      )
    }
  }
  svg.append(pointsGroup)

  // X-axis date labels (evenly sampled so labels never overlap)
  const xLabelsGroup = svgEl('g', { class: 'vf-an-chart-x-labels' })
  const maxLabels = 6
  const labelIndices = new Set<number>()
  if (count <= maxLabels) {
    for (let i = 0; i < count; i += 1) labelIndices.add(i)
  } else {
    const step = (count - 1) / (maxLabels - 1)
    for (let k = 0; k < maxLabels; k += 1) {
      labelIndices.add(Math.min(count - 1, Math.round(k * step)))
    }
  }

  for (const idx of labelIndices) {
    const coord = findingsCoords[idx]
    if (!coord) continue
    xLabelsGroup.append(
      svgEl(
        'text',
        {
          class: 'vf-an-chart-axis-label',
          x: fmtCoord(coord.x),
          y: fmtCoord(height - 10),
          'text-anchor': 'middle',
          'font-size': '10.5',
        },
        formatShortDateLabel(coord.point.date),
      ),
    )
  }
  svg.append(xLabelsGroup)

  // Interactive hover/focus columns for inspecting daily values
  const hitsGroup = svgEl('g', { class: 'vf-an-chart-hits' })
  for (let i = 0; i < count; i += 1) {
    const point = safeSeries[i]
    const hitX = clamp(padLeft + i * slotWidth, padLeft, padLeft + plotWidth)
    const hitW = clamp(slotWidth, 4, plotWidth)
    const hitRect = svgEl('rect', {
      class: 'vf-an-chart-hit',
      x: fmtCoord(hitX),
      y: fmtCoord(padTop),
      width: fmtCoord(hitW),
      height: fmtCoord(plotHeight),
      fill: 'transparent',
      tabindex: '0',
      role: 'button',
      'aria-label': `${point.date}: ${point.reviews} reviews, ${point.findings} findings, ${point.high_critical} high or critical`,
      'data-chart-day': point.date,
      'data-focus-key': `chart-day-${point.date}`,
    })

    if (options.onSelectPoint) {
      const notify = options.onSelectPoint
      const handleSelect = (): void => {
        notify(point, i)
      }
      hitRect.addEventListener('mouseenter', handleSelect, { signal: options.signal })
      hitRect.addEventListener('focus', handleSelect, { signal: options.signal })
      hitRect.addEventListener('click', handleSelect, { signal: options.signal })
    }
    hitsGroup.append(hitRect)
  }
  svg.append(hitsGroup)

  return svg
}

function buildBreakdownBarRow(
  label: string,
  count: number,
  total: number,
  toneClass: 'is-crimson' | 'is-amber' | 'is-emerald' | 'is-muted',
): HTMLElement {
  const safeCount = toNonNegativeInt(count)
  const pct = safeRatioPct(safeCount, total)
  const row = el('div', undefined, 'vf-an-bar-row')

  const meta = el('div', undefined, 'vf-an-bar-meta')
  meta.append(
    el('span', label, 'vf-an-bar-label'),
    el('span', `${safeCount.toLocaleString()} (${formatPercent(pct)}%)`, 'vf-an-bar-count'),
  )

  const track = el('div', undefined, 'vf-an-bar-track')
  track.setAttribute('role', 'progressbar')
  track.setAttribute('aria-label', label)
  track.setAttribute('aria-valuemin', '0')
  track.setAttribute('aria-valuemax', '100')
  track.setAttribute('aria-valuenow', String(Math.round(pct)))

  const fill = el('div', undefined, `vf-an-bar-fill ${toneClass}`)
  fill.style.width = `${formatPercent(pct)}%`
  track.append(fill)

  row.append(meta, track)
  return row
}

function hasAnyChartActivity(payload: AnalyticsPayload): boolean {
  if (payload.daily_series.length === 0) return false
  for (const point of payload.daily_series) {
    if (point.reviews > 0 || point.findings > 0 || point.high_critical > 0) {
      return true
    }
  }
  return payload.kpis.total_reviews > 0 || payload.kpis.total_findings > 0
}

export function sanitizeCsvCell(value: unknown): string {
  let raw = ''
  if (value !== null && value !== undefined) {
    try {
      raw = String(value)
    } catch {
      raw = ''
    }
  }
  const neutralized = /^[\t\r\n]|^\s*[=+\-@|%]/.test(raw) ? `'${raw}` : raw
  if (/[",\n\r]/.test(neutralized)) {
    return `"${neutralized.replace(/"/g, '""')}"`
  }
  return neutralized
}

function csvRow(cells: readonly unknown[]): string {
  return cells.map((cell) => sanitizeCsvCell(cell)).join(',')
}

export function buildAnalyticsCsv(payload: AnalyticsPayload): string {
  const kpis = isPlainRecord(payload?.kpis) ? payload.kpis : null
  const severity = isPlainRecord(payload?.severity_breakdown) ? payload.severity_breakdown : null
  const triage = isPlainRecord(payload?.triage_breakdown) ? payload.triage_breakdown : null
  const dailySeries = Array.isArray(payload?.daily_series)
    ? payload.daily_series.filter((pt) => isPlainRecord(pt))
    : []
  const topRepositories = Array.isArray(payload?.top_repositories)
    ? payload.top_repositories.filter((repo) => isPlainRecord(repo))
    : []
  const lines: string[] = [
    csvRow(['section', 'metric', 'value']),
    csvRow(['summary', 'window_days', payload?.window_days ?? 30]),
    csvRow(['summary', 'total_reviews', kpis?.total_reviews ?? 0]),
    csvRow(['summary', 'completed_reviews', kpis?.completed_reviews ?? 0]),
    csvRow(['summary', 'total_findings', kpis?.total_findings ?? 0]),
    csvRow(['summary', 'high_critical_findings', kpis?.high_critical_findings ?? 0]),
    csvRow(['summary', 'citations_verified', kpis?.citations_verified ?? 0]),
    csvRow(['summary', 'verification_rate_pct', kpis?.verification_rate_pct ?? 0]),
    csvRow(['summary', 'triage_resolved_count', kpis?.triage_resolved_count ?? 0]),
    csvRow(['summary', 'active_automations', kpis?.active_automations ?? 0]),
    csvRow(['summary', 'tracked_repos', kpis?.tracked_repos ?? 0]),
    '',
    csvRow(['severity', 'count']),
    csvRow(['high_critical', severity?.high_critical ?? 0]),
    csvRow(['standard', severity?.standard ?? 0]),
    '',
    csvRow(['triage_status', 'count']),
    csvRow(['open', triage?.open ?? 0]),
    csvRow(['in_progress', triage?.in_progress ?? 0]),
    csvRow(['resolved', triage?.resolved ?? 0]),
    csvRow(['dismissed', triage?.dismissed ?? 0]),
    '',
    csvRow(['date', 'reviews', 'findings', 'high_critical']),
    ...dailySeries.map((pt) =>
      csvRow([pt.date ?? '', pt.reviews ?? 0, pt.findings ?? 0, pt.high_critical ?? 0]),
    ),
    '',
    csvRow(['repository', 'reviews', 'findings', 'high_critical']),
    ...topRepositories.map((repo) =>
      csvRow([
        repo.repository ?? '',
        repo.reviews ?? 0,
        repo.findings ?? 0,
        repo.high_critical ?? 0,
      ]),
    ),
  ]
  return `${lines.join('\n')}\n`
}

export function buildAnalyticsJson(
  payload: AnalyticsPayload,
  exportedAt = new Date().toISOString(),
): string {
  return `${JSON.stringify({ exported_at: exportedAt, report: payload }, null, 2)}\n`
}

export function triggerAnalyticsDownload(
  filename: string,
  content: string,
  mimeType: string,
): boolean {
  if (
    typeof URL === 'undefined' ||
    typeof URL.createObjectURL !== 'function' ||
    !document.body ||
    typeof document.body.append !== 'function'
  ) {
    return false
  }
  let objectUrl: string | null = null
  let anchor: HTMLAnchorElement | null = null
  try {
    const blob = new Blob([content], { type: mimeType })
    objectUrl = URL.createObjectURL(blob)
    anchor = document.createElement('a') as HTMLAnchorElement
    if (typeof anchor.click !== 'function') {
      if (typeof URL.revokeObjectURL === 'function') {
        URL.revokeObjectURL(objectUrl)
      }
      return false
    }
    anchor.href = objectUrl
    anchor.download = filename
    anchor.hidden = true
    anchor.setAttribute('download', filename)
    document.body.append(anchor)
    anchor.click()
    if (typeof URL.revokeObjectURL === 'function') {
      const urlToRevoke = objectUrl
      globalThis.setTimeout(() => {
        URL.revokeObjectURL(urlToRevoke)
      }, 1000)
    }
    return true
  } catch {
    if (objectUrl && typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(objectUrl)
    }
    return false
  } finally {
    if (anchor && typeof anchor.remove === 'function') {
      anchor.remove()
    }
  }
}

export function mountAnalyticsPage(
  container: HTMLElement,
  options: MountAnalyticsOptions = {},
): () => void {
  const mountController = new AbortController()
  const mountSignal = mountController.signal

  if (options.signal?.aborted) {
    mountController.abort()
    return () => {
      // Already aborted prior to mount.
    }
  }

  let data: AnalyticsPayload | null = null
  let selectedDays: AnalyticsWindowDays = 30
  let activeTab: AnalyticsTabId = 'summary'
  let loadEpoch = 0
  let isRefreshing = false
  let inlineError: string | null = null
  let inlineStatus: string | null = null
  let renderController: AbortController | null = null
  let activeFetchController: AbortController | null = null

  const onExternalAbort = (): void => {
    mountController.abort()
  }
  if (options.signal) {
    options.signal.addEventListener('abort', onExternalAbort, { once: true })
  }

  // Register a single mount-level abort listener so re-renders never accumulate listeners.
  mountSignal.addEventListener(
    'abort',
    () => {
      renderController?.abort()
      activeFetchController?.abort()
    },
    { once: true },
  )

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function wireNavigationLink(link: HTMLAnchorElement, targetPath: string, rSignal: AbortSignal): void {
    link.href = targetPath
    link.addEventListener(
      'click',
      (event) => {
        if (!options.onNavigate) return
        event.preventDefault()
        options.onNavigate(targetPath)
      },
      { signal: rSignal },
    )
  }

  function buildHeader(): HTMLElement {
    const header = el('header', undefined, 'vf-an-header')

    const copy = el('div', undefined, 'vf-an-header-copy')
    const title = el('h1', 'Engineering & Security Analytics')
    title.tabIndex = -1
    title.setAttribute('tabindex', '-1')
    title.dataset.focusKey = 'analytics-heading'

    copy.append(
      title,
      el(
        'p',
        'Review velocity, citation verification accuracy, and finding remediation for your workspace.',
        'vf-an-subtitle',
      ),
    )

    header.append(copy)
    return header
  }

  function buildToolbar(rSignal: AbortSignal): HTMLElement {
    const toolbar = el('div', undefined, 'vf-an-toolbar')
    toolbar.setAttribute('role', 'toolbar')
    toolbar.setAttribute('aria-label', 'Analytics filters and export controls')

    const windowGroup = el('div', undefined, 'vf-an-window-group')
    windowGroup.setAttribute('role', 'group')
    windowGroup.setAttribute('aria-label', 'Analytics time window')

    for (const days of ANALYTICS_WINDOWS) {
      const isActive = selectedDays === days
      const btn = el(
        'button',
        `${days}d`,
        isActive ? 'vf-an-window-btn is-active' : 'vf-an-window-btn',
      ) as HTMLButtonElement
      btn.type = 'button'
      btn.dataset.windowDays = String(days)
      btn.dataset.focusKey = `analytics-window-${days}`
      btn.setAttribute('aria-label', `${days}d — Last ${days} days`)
      btn.setAttribute('aria-pressed', isActive ? 'true' : 'false')
      btn.addEventListener(
        'click',
        () => {
          void loadAnalytics(days)
        },
        { signal: rSignal },
      )
      windowGroup.append(btn)
    }

    const actions = el('div', undefined, 'vf-an-toolbar-actions')
    const exportGroup = el('div', undefined, 'vf-an-export-group')
    exportGroup.setAttribute('role', 'group')
    exportGroup.setAttribute('aria-label', 'Export analytics report')

    const exportCsvBtn = el(
      'button',
      'Export CSV',
      'vf-an-btn vf-an-btn-compact vf-an-export-btn',
    ) as HTMLButtonElement
    exportCsvBtn.type = 'button'
    exportCsvBtn.disabled = data === null || isRefreshing
    exportCsvBtn.dataset.action = 'export-csv'
    exportCsvBtn.dataset.focusKey = 'analytics-export-csv'
    exportCsvBtn.addEventListener(
      'click',
      () => {
        if (!data) return
        const filename = `veriforge-analytics-${data.window_days}d.csv`
        const csv = buildAnalyticsCsv(data)
        const ok = triggerAnalyticsDownload(filename, csv, 'text/csv;charset=utf-8')
        if (ok) {
          inlineError = null
          inlineStatus = `Exported ${filename}.`
        } else {
          inlineStatus = null
          inlineError = 'Could not start CSV download in this browser environment.'
        }
        renderAnalytics()
      },
      { signal: rSignal },
    )

    const exportJsonBtn = el(
      'button',
      'Export JSON',
      'vf-an-btn vf-an-btn-compact vf-an-export-btn',
    ) as HTMLButtonElement
    exportJsonBtn.type = 'button'
    exportJsonBtn.disabled = data === null || isRefreshing
    exportJsonBtn.dataset.action = 'export-json'
    exportJsonBtn.dataset.focusKey = 'analytics-export-json'
    exportJsonBtn.addEventListener(
      'click',
      () => {
        if (!data) return
        const filename = `veriforge-analytics-${data.window_days}d.json`
        const json = buildAnalyticsJson(data)
        const ok = triggerAnalyticsDownload(filename, json, 'application/json;charset=utf-8')
        if (ok) {
          inlineError = null
          inlineStatus = `Exported ${filename}.`
        } else {
          inlineStatus = null
          inlineError = 'Could not start JSON download in this browser environment.'
        }
        renderAnalytics()
      },
      { signal: rSignal },
    )

    exportGroup.append(exportCsvBtn, exportJsonBtn)

    const refreshBtn = el(
      'button',
      isRefreshing ? 'Refreshing…' : 'Refresh',
      'vf-an-btn vf-an-btn-compact vf-an-btn-ghost',
    ) as HTMLButtonElement
    refreshBtn.type = 'button'
    refreshBtn.disabled = isRefreshing
    refreshBtn.dataset.focusKey = 'analytics-refresh'
    refreshBtn.addEventListener(
      'click',
      () => {
        void loadAnalytics(selectedDays)
      },
      { signal: rSignal },
    )

    actions.append(exportGroup, refreshBtn)
    toolbar.append(windowGroup, actions)
    return toolbar
  }

  function renderLoading(): void {
    if (mountSignal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-analytics-root')
    root.dataset.windowDays = String(selectedDays)
    root.setAttribute('aria-busy', 'true')

    const header = buildHeader()
    const toolbar = buildToolbar(rSignal)
    const stateCard = el('section', undefined, 'vf-an-state-card')
    const copyWrap = el('div')
    copyWrap.append(
      el('h2', 'Loading workspace analytics…', 'vf-an-panel-title'),
      el(
        'p',
        `Aggregating review telemetry, verified citations, and repository trends for the last ${selectedDays} days.`,
        'vf-an-panel-desc',
      ),
    )
    stateCard.append(copyWrap)

    root.append(header, toolbar, stateCard)
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  function renderLoadError(error: unknown): void {
    if (mountSignal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-analytics-root')
    root.dataset.windowDays = String(selectedDays)

    const header = buildHeader()
    const toolbar = buildToolbar(rSignal)
    const stateCard = el('section', undefined, 'vf-an-state-card')
    stateCard.setAttribute('role', 'alert')

    const message =
      error instanceof AnalyticsApiError
        ? error.message
        : 'Could not load your analytics right now. Check your connection and try again.'

    const copyWrap = el('div')
    copyWrap.append(
      el('h2', 'Unable to load analytics', 'vf-an-panel-title'),
      el('p', message, 'vf-an-panel-desc'),
    )

    const actions = el('div', undefined, 'vf-an-state-actions')
    const retryBtn = el('button', 'Try again', 'vf-an-btn vf-an-btn-primary') as HTMLButtonElement
    retryBtn.type = 'button'
    retryBtn.dataset.focusKey = 'analytics-retry'
    retryBtn.addEventListener(
      'click',
      () => {
        void loadAnalytics(selectedDays)
      },
      { signal: rSignal },
    )
    actions.append(retryBtn)

    if (error instanceof AnalyticsApiError && error.status === 401) {
      const signInLink = el('a', 'Sign in', 'vf-an-btn') as HTMLAnchorElement
      signInLink.dataset.focusKey = 'analytics-signin'
      wireNavigationLink(signInLink, '/login?next=%2Fanalytics', rSignal)
      actions.append(signInLink)
    }

    stateCard.append(copyWrap, actions)
    root.append(header, toolbar, stateCard)
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  function buildPrimaryKpis(kpis: AnalyticsKpis): HTMLElement {
    const grid = el('section', undefined, 'vf-an-kpis')
    grid.setAttribute('aria-label', 'Primary analytics metrics')

    const hasReviews = kpis.total_reviews > 0
    const hasFindings = kpis.total_findings > 0
    const hasVerificationData = hasReviews && hasFindings
    const completionPct = safeRatioPct(kpis.completed_reviews, kpis.total_reviews)
    const triagePct = safeRatioPct(kpis.triage_resolved_count, kpis.total_findings)

    const cards: Array<{
      id: string
      label: string
      value: string
      hint: string
      tone?: 'is-emerald' | 'is-amber' | 'is-crimson' | 'is-muted'
    }> = [
      {
        id: 'total-reviews',
        label: 'Total Reviews',
        value: kpis.total_reviews.toLocaleString(),
        hint: hasReviews
          ? `${kpis.completed_reviews.toLocaleString()} completed (${formatPercent(completionPct)}%)`
          : 'No reviews in this window',
      },
      {
        id: 'findings-caught',
        label: 'Findings Caught',
        value: kpis.total_findings.toLocaleString(),
        hint: hasFindings
          ? `${kpis.high_critical_findings.toLocaleString()} high / critical severity`
          : 'No findings detected yet',
        tone: hasFindings ? 'is-amber' : undefined,
      },
      {
        id: 'verification-rate',
        label: 'Verification Rate',
        value: hasVerificationData ? `${formatPercent(kpis.verification_rate_pct)}%` : '—',
        hint: hasVerificationData
          ? `${kpis.citations_verified.toLocaleString()} citations verified`
          : hasReviews
            ? 'No findings to verify yet'
            : 'No reviews recorded yet',
        tone: hasVerificationData ? 'is-emerald' : 'is-muted',
      },
      {
        id: 'triage-resolved',
        label: 'Triage Resolved',
        value: kpis.triage_resolved_count.toLocaleString(),
        hint: hasFindings
          ? `${formatPercent(triagePct)}% of detected findings resolved`
          : 'No findings awaiting triage',
        tone: kpis.triage_resolved_count > 0 ? 'is-emerald' : undefined,
      },
    ]

    for (const cardDef of cards) {
      const card = el('article', undefined, 'vf-ds-card vf-an-kpi')
      card.dataset.kpi = cardDef.id
      card.append(
        el('span', cardDef.label, 'vf-an-kpi-label'),
        el(
          'span',
          cardDef.value,
          cardDef.tone ? `vf-an-kpi-value ${cardDef.tone}` : 'vf-an-kpi-value',
        ),
        el('span', cardDef.hint, 'vf-an-kpi-hint'),
      )
      grid.append(card)
    }

    return grid
  }

  function buildSecondaryStrip(kpis: AnalyticsKpis): HTMLElement {
    const strip = el('section', undefined, 'vf-ds-card vf-an-secondary-strip')
    strip.setAttribute('aria-label', 'Workspace operational metrics')

    const items: Array<{
      id: string
      label: string
      value: string
      dotClass: string
      valueClass?: string
    }> = [
      {
        id: 'active-automations',
        label: 'Active Automations',
        value: kpis.active_automations.toLocaleString(),
        dotClass: kpis.active_automations > 0 ? 'vf-an-stat-dot is-emerald' : 'vf-an-stat-dot',
        valueClass: kpis.active_automations > 0 ? 'vf-an-stat-value is-emerald' : 'vf-an-stat-value',
      },
      {
        id: 'tracked-repos',
        label: 'Tracked Repos',
        value: kpis.tracked_repos.toLocaleString(),
        dotClass: 'vf-an-stat-dot is-amber',
      },
      {
        id: 'high-critical',
        label: 'High / Critical',
        value: kpis.high_critical_findings.toLocaleString(),
        dotClass: kpis.high_critical_findings > 0 ? 'vf-an-stat-dot is-crimson' : 'vf-an-stat-dot',
        valueClass:
          kpis.high_critical_findings > 0 ? 'vf-an-stat-value is-crimson' : 'vf-an-stat-value',
      },
    ]

    for (const item of items) {
      const pill = el('div', undefined, 'vf-an-stat-pill')
      pill.dataset.secondaryStat = item.id
      const left = el('span', undefined, 'vf-an-stat-label-wrap')
      const dot = el('span', undefined, item.dotClass)
      dot.setAttribute('aria-hidden', 'true')
      left.append(dot, el('span', item.label, 'vf-an-stat-label'))
      pill.append(left, el('span', item.value, item.valueClass ?? 'vf-an-stat-value'))
      strip.append(pill)
    }

    return strip
  }

  function buildTrendPanel(payload: AnalyticsPayload, rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-ds-card vf-an-panel')
    panel.dataset.analyticsSection = 'trend'

    const head = el('div', undefined, 'vf-an-panel-head')
    const titleWrap = el('div')
    titleWrap.append(
      el('h2', 'Review & Finding Velocity', 'vf-an-panel-title'),
      el(
        'p',
        `Daily completed reviews and findings detected across the last ${payload.window_days} days.`,
        'vf-an-panel-desc',
      ),
    )

    const legend = el('div', undefined, 'vf-an-legend')
    const legendItems: Array<{ label: string; swatchClass: string }> = [
      { label: 'Reviews', swatchClass: 'vf-an-legend-swatch is-emerald' },
      { label: 'Findings', swatchClass: 'vf-an-legend-swatch is-amber' },
      { label: 'High / Critical', swatchClass: 'vf-an-legend-swatch is-crimson' },
    ]
    for (const item of legendItems) {
      const li = el('span', undefined, 'vf-an-legend-item')
      const swatch = el('span', undefined, item.swatchClass)
      swatch.setAttribute('aria-hidden', 'true')
      li.append(swatch, item.label)
      legend.append(li)
    }
    head.append(titleWrap, legend)
    panel.append(head)

    const hasActivity = hasAnyChartActivity(payload)

    const emptyBanner = el('div', undefined, 'vf-an-empty-banner')
    emptyBanner.dataset.analyticsEmptyChart = 'true'
    emptyBanner.hidden = hasActivity

    const emptyCopyWrap = el('div')
    emptyCopyWrap.append(
      el('p', 'No reviews recorded in this time window yet', 'vf-an-empty-title'),
      el(
        'p',
        `Run a pull request review to populate your ${payload.window_days}-day velocity chart and citation verification metrics.`,
        'vf-an-empty-copy',
      ),
    )
    const emptyCta = el('a', 'Launch a review →', 'vf-an-inline-cta') as HTMLAnchorElement
    emptyCta.dataset.focusKey = 'analytics-empty-launch'
    wireNavigationLink(emptyCta, '/review', rSignal)
    emptyBanner.append(emptyCopyWrap, emptyCta)
    panel.append(emptyBanner)

    const chartWrap = el('div', undefined, 'vf-an-chart-wrap')
    chartWrap.hidden = !hasActivity

    if (hasActivity) {
      const readout = el('div', undefined, 'vf-an-chart-readout')
      readout.dataset.chartReadout = 'true'
      readout.setAttribute('aria-live', 'polite')

      const dateNode = el('span', undefined, 'vf-an-chart-readout-date')
      const metricsNode = el('span', undefined, 'vf-an-chart-readout-metrics')
      readout.append(dateNode, metricsNode)

      const updateReadout = (point: AnalyticsDailyPoint): void => {
        dateNode.textContent = point.date
        metricsNode.textContent = `${point.reviews} reviews · ${point.findings} findings · ${point.high_critical} high/crit`
      }

      const defaultPoint =
        payload.daily_series[payload.daily_series.length - 1] ?? payload.daily_series[0]
      if (defaultPoint) {
        updateReadout(defaultPoint)
      }

      const svg = buildTrendChartSvg(payload.daily_series, {
        onSelectPoint: (point) => updateReadout(point),
        signal: rSignal,
      })

      chartWrap.append(svg, readout)
    }

    panel.append(chartWrap)
    return panel
  }

  function buildBreakdownCards(payload: AnalyticsPayload, rSignal: AbortSignal): HTMLElement {
    const grid = el('section', undefined, 'vf-an-breakdown-grid')
    grid.setAttribute('aria-label', 'Severity and triage distribution')

    // Severity breakdown column
    const severityPanel = el('article', undefined, 'vf-ds-card vf-an-breakdown-col')
    severityPanel.dataset.analyticsSection = 'severity'
    const sevHead = el('div', undefined, 'vf-an-panel-head')
    const sevCopy = el('div')
    sevCopy.append(
      el('h2', 'Severity Breakdown', 'vf-an-panel-title'),
      el('p', 'High & critical security risks versus standard review findings.', 'vf-an-panel-desc'),
    )
    sevHead.append(sevCopy)

    const sevTotal = payload.severity_breakdown.high_critical + payload.severity_breakdown.standard
    const sevBars = el('div', undefined, 'vf-an-bars')
    sevBars.append(
      buildBreakdownBarRow(
        'High / Critical',
        payload.severity_breakdown.high_critical,
        sevTotal,
        'is-crimson',
      ),
      buildBreakdownBarRow(
        'Standard',
        payload.severity_breakdown.standard,
        sevTotal,
        'is-amber',
      ),
    )

    severityPanel.append(sevHead, sevBars)
    if (sevTotal === 0) {
      const sevEmpty = el('div', undefined, 'vf-an-breakdown-empty')
      sevEmpty.dataset.severityEmpty = 'true'
      sevEmpty.append(
        el('p', 'No findings categorized in this window yet.', 'vf-an-breakdown-note'),
      )
      const launchInline = el(
        'a',
        'Launch a review →',
        'vf-an-inline-cta',
      ) as HTMLAnchorElement
      launchInline.dataset.focusKey = 'analytics-severity-empty-launch'
      wireNavigationLink(launchInline, '/review', rSignal)
      sevEmpty.append(launchInline)
      severityPanel.append(sevEmpty)
    }

    // Triage breakdown column
    const triagePanel = el('article', undefined, 'vf-ds-card vf-an-breakdown-col vf-an-breakdown-col-end')
    triagePanel.dataset.analyticsSection = 'triage'
    const triHead = el('div', undefined, 'vf-an-panel-head')
    const triCopy = el('div')
    triCopy.append(
      el('h2', 'Triage Distribution', 'vf-an-panel-title'),
      el('p', 'Remediation workflow state across tracked workspace findings.', 'vf-an-panel-desc'),
    )
    const viewIssuesLink = el('a', 'View Issues →', 'vf-an-section-link') as HTMLAnchorElement
    viewIssuesLink.dataset.focusKey = 'analytics-view-issues'
    wireNavigationLink(viewIssuesLink, '/triage', rSignal)
    triHead.append(triCopy, viewIssuesLink)

    const tb = payload.triage_breakdown
    const triageTotal = tb.open + tb.in_progress + tb.resolved + tb.dismissed
    const triBars = el('div', undefined, 'vf-an-bars')
    triBars.append(
      buildBreakdownBarRow('Open', tb.open, triageTotal, 'is-crimson'),
      buildBreakdownBarRow('In Progress', tb.in_progress, triageTotal, 'is-amber'),
      buildBreakdownBarRow('Resolved', tb.resolved, triageTotal, 'is-emerald'),
      buildBreakdownBarRow('Dismissed', tb.dismissed, triageTotal, 'is-muted'),
    )

    triagePanel.append(triHead, triBars)
    if (triageTotal === 0) {
      triagePanel.append(
        el('p', 'No triaged findings recorded in this window yet.', 'vf-an-breakdown-note'),
      )
    }

    grid.append(severityPanel, triagePanel)
    return grid
  }

  function buildTopRepositoriesPanel(payload: AnalyticsPayload, rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-ds-card vf-an-panel vf-an-panel-last')
    panel.dataset.analyticsSection = 'top-repositories'

    const head = el('div', undefined, 'vf-an-panel-head')
    const copy = el('div')
    copy.append(
      el('h2', 'Top Repositories', 'vf-an-panel-title'),
      el(
        'p',
        'Repositories ranked by review activity, findings surfaced, and critical risk volume.',
        'vf-an-panel-desc',
      ),
    )
    head.append(copy)
    panel.append(head)

    if (payload.top_repositories.length === 0) {
      const empty = el('div', undefined, 'vf-an-empty-banner')
      const emptyCopy = el('div')
      emptyCopy.append(
        el('p', 'No repository activity yet', 'vf-an-empty-title'),
        el(
          'p',
          'Start a PR review on any GitHub repository to track per-repo quality and risk trends.',
          'vf-an-empty-copy',
        ),
      )
      const launchLink = el(
        'a',
        'Launch a review →',
        'vf-an-inline-cta',
      ) as HTMLAnchorElement
      launchLink.dataset.focusKey = 'analytics-repos-empty-launch'
      wireNavigationLink(launchLink, '/review', rSignal)
      empty.append(emptyCopy, launchLink)
      panel.append(empty)
      return panel
    }

    const wrap = el('div', undefined, 'vf-ds-table-wrap vf-an-table-wrap')
    const table = el('table', undefined, 'vf-ds-table vf-an-table')

    const thead = el('thead')
    const headerRow = el('tr')
    for (const heading of [
      'Repository',
      'Reviews',
      'Total Findings',
      'High / Critical',
      'Action',
    ]) {
      headerRow.append(el('th', heading))
    }
    thead.append(headerRow)

    const tbody = el('tbody')
    payload.top_repositories.forEach((repo, index) => {
      const tr = el('tr')
      tr.dataset.repoRow = repo.repository

      const repoCell = el('td')
      repoCell.append(el('span', repo.repository, 'vf-an-repo-name'))

      const reviewsCell = el('td', repo.reviews.toLocaleString(), 'vf-an-num')
      const findingsCell = el('td', repo.findings.toLocaleString(), 'vf-an-num')

      const hcCell = el('td')
      const hcPill = el(
        'span',
        repo.high_critical.toLocaleString(),
        repo.high_critical > 0
          ? 'vf-an-severity-pill is-crimson'
          : 'vf-an-severity-pill is-zero',
      )
      hcCell.append(hcPill)

      const actionCell = el('td')
      const launchHref = buildRepoReviewHref(repo.repository)
      const actionLink = el('a', 'Launch review', 'vf-an-action-link') as HTMLAnchorElement
      actionLink.dataset.focusKey = `analytics-repo-launch-${index}`
      wireNavigationLink(actionLink, launchHref, rSignal)
      actionCell.append(actionLink)

      tr.append(repoCell, reviewsCell, findingsCell, hcCell, actionCell)
      tbody.append(tr)
    })

    table.append(thead, tbody)
    wrap.append(table)
    panel.append(wrap)
    return panel
  }

  function buildSubNav(rSignal: AbortSignal): HTMLElement {
    const nav = el('nav', undefined, 'vf-ds-subnav vf-an-subnav')
    nav.setAttribute('aria-label', 'Analytics sections')

    for (const tab of ANALYTICS_TABS) {
      const isActive = activeTab === tab.id
      const btn = el(
        'button',
        tab.label,
        isActive ? 'vf-ds-subnav-btn is-active' : 'vf-ds-subnav-btn',
      ) as HTMLButtonElement
      btn.type = 'button'
      btn.dataset.analyticsTab = tab.id
      btn.dataset.focusKey = `analytics-tab-${tab.id}`
      btn.setAttribute('aria-pressed', isActive ? 'true' : 'false')
      if (isActive) {
        btn.setAttribute('aria-current', 'page')
      }
      btn.addEventListener(
        'click',
        () => {
          if (activeTab === tab.id) return
          activeTab = tab.id
          renderAnalytics()
        },
        { signal: rSignal },
      )
      nav.append(btn)
    }

    return nav
  }

  function renderAnalytics(): void {
    if (!data || mountSignal.aborted) return
    const payload = data
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-analytics-root')
    root.dataset.windowDays = String(selectedDays)
    root.dataset.activeTab = activeTab
    if (isRefreshing) {
      root.setAttribute('aria-busy', 'true')
    }

    const header = buildHeader()
    const toolbar = buildToolbar(rSignal)

    const errorBanner = el('div', undefined, 'vf-an-banner is-error')
    errorBanner.setAttribute('role', 'alert')
    errorBanner.hidden = !inlineError
    if (inlineError) {
      errorBanner.append(el('span', inlineError))
    }

    const statusBanner = el('div', undefined, 'vf-an-banner is-ok')
    statusBanner.setAttribute('role', 'status')
    statusBanner.hidden = !inlineStatus
    if (inlineStatus) {
      statusBanner.append(el('span', inlineStatus))
    }

    const split = el('div', undefined, 'vf-ds-split vf-an-split')
    const subNav = buildSubNav(rSignal)
    const pane = el('div', undefined, 'vf-an-pane')

    const summaryPane = el('div', undefined, 'vf-an-tab-pane')
    summaryPane.dataset.analyticsPane = 'summary'
    summaryPane.hidden = activeTab !== 'summary'
    summaryPane.append(buildPrimaryKpis(payload.kpis), buildSecondaryStrip(payload.kpis))

    const velocityPane = el('div', undefined, 'vf-an-tab-pane')
    velocityPane.dataset.analyticsPane = 'velocity'
    velocityPane.hidden = activeTab !== 'velocity'
    velocityPane.append(buildTrendPanel(payload, rSignal))

    const severityPane = el('div', undefined, 'vf-an-tab-pane')
    severityPane.dataset.analyticsPane = 'severity'
    severityPane.hidden = activeTab !== 'severity'
    severityPane.append(buildBreakdownCards(payload, rSignal))

    const repositoriesPane = el('div', undefined, 'vf-an-tab-pane')
    repositoriesPane.dataset.analyticsPane = 'repositories'
    repositoriesPane.hidden = activeTab !== 'repositories'
    repositoriesPane.append(buildTopRepositoriesPanel(payload, rSignal))

    pane.append(summaryPane, velocityPane, severityPane, repositoriesPane)
    split.append(subNav, pane)

    root.append(header, toolbar, errorBanner, statusBanner, split)

    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  async function loadAnalytics(days: AnalyticsWindowDays): Promise<void> {
    if (mountSignal.aborted) return
    const normalizedDays = normalizeWindowDays(days, 30)
    selectedDays = normalizedDays
    const requestEpoch = ++loadEpoch

    activeFetchController?.abort()
    const fetchController = new AbortController()
    activeFetchController = fetchController

    inlineError = null
    inlineStatus = null
    if (data === null) {
      renderLoading()
    } else {
      isRefreshing = true
      renderAnalytics()
    }

    try {
      const payload = await fetchAnalytics(normalizedDays, {
        fetchImpl: options.fetchImpl,
        signal: fetchController.signal,
      })
      if (mountSignal.aborted || requestEpoch !== loadEpoch) return
      data = payload
      selectedDays = payload.window_days
      isRefreshing = false
      inlineError = null
      renderAnalytics()
    } catch (error) {
      if (mountSignal.aborted || requestEpoch !== loadEpoch) return
      isRefreshing = false
      if (data !== null) {
        selectedDays = data.window_days
        inlineError =
          error instanceof AnalyticsApiError
            ? error.message
            : 'Could not refresh analytics right now.'
        renderAnalytics()
        return
      }
      renderLoadError(error)
    }
  }

  void loadAnalytics(selectedDays)

  return () => {
    if (options.signal) {
      options.signal.removeEventListener('abort', onExternalAbort)
    }
    mountController.abort()
    renderController?.abort()
    activeFetchController?.abort()
  }
}
