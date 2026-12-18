// Veriforge Live Security Intelligence Pages
// Exports mountAttackSurfacePage (/secure/attack-surface) and mountSupplyChainPage (/secure/supply-chain).
// Note: Styles live in ./styles/security-intel.css and are wired at the app entrypoint.

export type SurfaceLane = 'entry_points' | 'auth_controls' | 'data_sinks' | 'secrets_config'
export type SurfaceRisk = 'critical' | 'high' | 'medium' | 'low'
export type SurfaceSource = 'auto' | 'custom'

export type SurfacePoint = Readonly<{
  id: string
  lane: SurfaceLane
  title: string
  repository: string
  path: string
  risk: SurfaceRisk
  verified: boolean
  notes?: string
  source: SurfaceSource
  updated_at: string
}>

export type SurfaceKpis = Readonly<{
  verified_pct: number
  mapped_points: number
  high_critical_findings: number
  monitored_repos: number
}>

export type SurfaceLanesMap = Readonly<{
  entry_points: readonly SurfacePoint[]
  auth_controls: readonly SurfacePoint[]
  data_sinks: readonly SurfacePoint[]
  secrets_config: readonly SurfacePoint[]
}>

export type AttackSurfacePayload = Readonly<{
  kpis: SurfaceKpis
  lanes: SurfaceLanesMap
}>

export type CreateSurfacePointInput = Readonly<{
  lane: SurfaceLane
  title: string
  repository: string
  path: string
  risk?: SurfaceRisk
  verified?: boolean
  notes?: string
}>

export type SupplyChainEcosystem = 'npm' | 'go' | 'pypi' | 'cargo'
export type SupplyChainStatus = 'flagged' | 'clean'
export type SupplyChainSeverity = 'critical' | 'high' | 'medium' | 'low' | 'none'

export type SupplyChainItem = Readonly<{
  id: string
  ecosystem: SupplyChainEcosystem
  package_name: string
  version: string
  repository: string
  status: SupplyChainStatus
  severity: SupplyChainSeverity
  advisory_id?: string
  summary: string
  checked_at: string
}>

export type SupplyChainSummary = Readonly<{
  total_packages: number
  flagged_count: number
  clean_count: number
  last_checked_at: string | null
}>

export type SupplyChainPayload = Readonly<{
  items: readonly SupplyChainItem[]
  summary: SupplyChainSummary
}>

export type CreateSupplyChainInput = Readonly<{
  ecosystem: SupplyChainEcosystem
  package_name: string
  version: string
  repository: string
}>

export type MountSecurityIntelOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  signal?: AbortSignal
}>

export class SecurityIntelApiError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'SecurityIntelApiError'
    this.status = status
    this.code = code
  }
}

export const SURFACE_LANES: readonly SurfaceLane[] = [
  'entry_points',
  'auth_controls',
  'data_sinks',
  'secrets_config',
] as const

export const SURFACE_RISKS: readonly SurfaceRisk[] = [
  'critical',
  'high',
  'medium',
  'low',
] as const

export const SUPPLY_CHAIN_ECOSYSTEMS: readonly SupplyChainEcosystem[] = [
  'npm',
  'go',
  'pypi',
  'cargo',
] as const

export const SECURITY_EXPORT_LINKS = [
  {
    format: 'sarif',
    label: 'Export SARIF',
    href: '/v1/me/security/export?format=sarif',
    filename: 'veriforge-security.sarif.json',
  },
  {
    format: 'json',
    label: 'Export JSON',
    href: '/v1/me/security/export?format=json',
    filename: 'veriforge-security.json',
  },
  {
    format: 'csv',
    label: 'Export CSV',
    href: '/v1/me/security/export?format=csv',
    filename: 'veriforge-security.csv',
  },
] as const

const VALID_SURFACE_LANES = new Set<string>(SURFACE_LANES)
const VALID_SURFACE_RISKS = new Set<string>(SURFACE_RISKS)
const VALID_SURFACE_SOURCES = new Set<string>(['auto', 'custom'])
const VALID_ECOSYSTEMS = new Set<string>(SUPPLY_CHAIN_ECOSYSTEMS)
const VALID_SC_STATUSES = new Set<string>(['flagged', 'clean'])
const VALID_SC_SEVERITIES = new Set<string>(['critical', 'high', 'medium', 'low', 'none'])

const RISK_ORDER: Record<SurfaceRisk, number> = {
  critical: 0,
  high: 1,
  medium: 2,
  low: 3,
}

const SC_SEVERITY_ORDER: Record<SupplyChainSeverity, number> = {
  critical: 0,
  high: 1,
  medium: 2,
  low: 3,
  none: 4,
}

const LANE_META: Record<SurfaceLane, Readonly<{ label: string; description: string }>> = {
  entry_points: {
    label: 'Entry Points',
    description: 'External HTTP routes, webhook handlers, and public ingress boundaries.',
  },
  auth_controls: {
    label: 'Access Controls',
    description: 'Authentication middleware, session guards, and workspace authorization checks.',
  },
  data_sinks: {
    label: 'Data Sinks',
    description: 'Database queries, storage writes, command runners, and outbound egress.',
  },
  secrets_config: {
    label: 'Secrets & Config',
    description: 'Signing keys, OAuth tokens, environment bindings, and runtime secrets.',
  },
}

const RISK_LABELS: Record<SurfaceRisk, string> = {
  critical: 'Critical',
  high: 'High',
  medium: 'Medium',
  low: 'Low',
}

const RISK_BAR_COUNTS: Record<SurfaceRisk, number> = {
  low: 1,
  medium: 2,
  high: 3,
  critical: 4,
}

/* -------------------------------------------------------------------------- */
/* Pure Validation, Clamping, Truncation & Parsing Helpers                    */
/* -------------------------------------------------------------------------- */

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function readNonEmptyString(value: unknown): string | null {
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  return trimmed.length > 0 ? trimmed : null
}

function readOptionalTrimmedString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  return trimmed.length > 0 ? trimmed : undefined
}

export function truncateCodePoints(value: string, maxLength: number): string {
  if (maxLength <= 0) return ''
  const chars = Array.from(value)
  if (chars.length <= maxLength) return value
  return chars.slice(0, maxLength).join('')
}

function truncateWithEllipsis(value: string, maxLength: number): string {
  if (maxLength <= 0) return ''
  const chars = Array.from(value)
  if (chars.length <= maxLength) return value
  if (maxLength === 1) return '…'
  return `${chars.slice(0, maxLength - 1).join('')}…`
}

export function clampPercentage(value: unknown): number | null {
  if (typeof value !== 'number' || !Number.isFinite(value)) return null
  return Math.min(100, Math.max(0, Math.round(value)))
}

export function clampNonNegativeInt(value: unknown): number | null {
  if (typeof value !== 'number' || !Number.isFinite(value)) return null
  return Math.min(Number.MAX_SAFE_INTEGER, Math.max(0, Math.floor(value)))
}

function isSurfaceLane(value: unknown): value is SurfaceLane {
  return typeof value === 'string' && VALID_SURFACE_LANES.has(value)
}

function isSurfaceRisk(value: unknown): value is SurfaceRisk {
  return typeof value === 'string' && VALID_SURFACE_RISKS.has(value)
}

function isSurfaceSource(value: unknown): value is SurfaceSource {
  return typeof value === 'string' && VALID_SURFACE_SOURCES.has(value)
}

function isSupplyChainEcosystem(value: unknown): value is SupplyChainEcosystem {
  return typeof value === 'string' && VALID_ECOSYSTEMS.has(value)
}

function isSupplyChainStatus(value: unknown): value is SupplyChainStatus {
  return typeof value === 'string' && VALID_SC_STATUSES.has(value)
}

function isSupplyChainSeverity(value: unknown): value is SupplyChainSeverity {
  return typeof value === 'string' && VALID_SC_SEVERITIES.has(value)
}

export function parseSurfacePoint(raw: unknown): SurfacePoint | null {
  if (!isRecord(raw)) return null
  const id = readNonEmptyString(raw.id)
  const title = readNonEmptyString(raw.title)
  const repository = readNonEmptyString(raw.repository)
  const path = readNonEmptyString(raw.path)
  const updatedAt = readNonEmptyString(raw.updated_at)

  if (!id || !title || !repository || !path || !updatedAt) return null
  if (!isSurfaceLane(raw.lane)) return null
  if (!isSurfaceRisk(raw.risk)) return null
  if (typeof raw.verified !== 'boolean') return null
  if (!isSurfaceSource(raw.source)) return null

  const notes = readOptionalTrimmedString(raw.notes)

  return {
    id,
    lane: raw.lane,
    title: truncateCodePoints(title, 200),
    repository: truncateCodePoints(repository, 160),
    path: truncateCodePoints(path, 320),
    risk: raw.risk,
    verified: raw.verified,
    ...(notes ? { notes: truncateCodePoints(notes, 600) } : {}),
    source: raw.source,
    updated_at: updatedAt,
  }
}

export function parseAttackSurfacePayload(raw: unknown): AttackSurfacePayload {
  if (!isRecord(raw) || !isRecord(raw.kpis) || !isRecord(raw.lanes)) {
    throw new SecurityIntelApiError('Invalid attack surface payload received from server.', 502)
  }

  const verifiedPct = clampPercentage(raw.kpis.verified_pct)
  const mappedPoints = clampNonNegativeInt(raw.kpis.mapped_points)
  const highCritical = clampNonNegativeInt(raw.kpis.high_critical_findings)
  const monitoredRepos = clampNonNegativeInt(raw.kpis.monitored_repos)

  if (
    verifiedPct === null ||
    mappedPoints === null ||
    highCritical === null ||
    monitoredRepos === null
  ) {
    throw new SecurityIntelApiError('Invalid attack surface KPI metrics received from server.', 502)
  }

  const parsedLanes: Record<SurfaceLane, SurfacePoint[]> = {
    entry_points: [],
    auth_controls: [],
    data_sinks: [],
    secrets_config: [],
  }

  for (const laneKey of SURFACE_LANES) {
    const rawList = raw.lanes[laneKey]
    if (!Array.isArray(rawList)) {
      throw new SecurityIntelApiError(
        `Invalid attack surface lane "${laneKey}" received from server.`,
        502,
      )
    }
    for (const entry of rawList) {
      const point = parseSurfacePoint(entry)
      if (point && point.lane === laneKey) {
        parsedLanes[laneKey].push(point)
      }
    }
  }

  return {
    kpis: {
      verified_pct: verifiedPct,
      mapped_points: mappedPoints,
      high_critical_findings: highCritical,
      monitored_repos: monitoredRepos,
    },
    lanes: parsedLanes,
  }
}

export function computeSurfaceKpis(lanes: SurfaceLanesMap): SurfaceKpis {
  const allPoints: SurfacePoint[] = []
  for (const laneKey of SURFACE_LANES) {
    for (const point of lanes[laneKey]) {
      allPoints.push(point)
    }
  }
  const mapped = allPoints.length
  let verifiedCount = 0
  let highCritical = 0
  const repos = new Set<string>()
  for (const point of allPoints) {
    if (point.verified) verifiedCount += 1
    if (point.risk === 'critical' || point.risk === 'high') highCritical += 1
    const repoKey = point.repository.trim().toLowerCase()
    if (repoKey) repos.add(repoKey)
  }
  const verifiedPct =
    mapped === 0 ? 0 : Math.min(100, Math.max(0, Math.round((verifiedCount / mapped) * 100)))
  return {
    verified_pct: verifiedPct,
    mapped_points: mapped,
    high_critical_findings: highCritical,
    monitored_repos: repos.size,
  }
}

export function filterAndSortLanePoints(
  points: readonly SurfacePoint[],
  focusMode: boolean,
): SurfacePoint[] {
  const filtered = focusMode
    ? points.filter((p) => p.risk === 'critical' || p.risk === 'high')
    : [...points]
  return filtered.sort((a, b) => {
    const riskDiff = RISK_ORDER[a.risk] - RISK_ORDER[b.risk]
    if (riskDiff !== 0) return riskDiff
    if (a.verified !== b.verified) return a.verified ? 1 : -1
    return a.title.localeCompare(b.title)
  })
}

export function parseSupplyChainItem(raw: unknown): SupplyChainItem | null {
  if (!isRecord(raw)) return null
  const id = readNonEmptyString(raw.id)
  const packageName = readNonEmptyString(raw.package_name)
  const version = readNonEmptyString(raw.version)
  const repository = readNonEmptyString(raw.repository)
  const checkedAt = readNonEmptyString(raw.checked_at)

  if (!id || !packageName || !version || !repository || !checkedAt) return null
  if (!isSupplyChainEcosystem(raw.ecosystem)) return null
  if (!isSupplyChainStatus(raw.status)) return null
  if (!isSupplyChainSeverity(raw.severity)) return null
  if (typeof raw.summary !== 'string') return null

  const advisoryId = readOptionalTrimmedString(raw.advisory_id)

  return {
    id,
    ecosystem: raw.ecosystem,
    package_name: truncateCodePoints(packageName, 180),
    version: truncateCodePoints(version, 80),
    repository: truncateCodePoints(repository, 160),
    status: raw.status,
    severity: raw.severity,
    ...(advisoryId ? { advisory_id: truncateCodePoints(advisoryId, 80) } : {}),
    summary: truncateCodePoints(raw.summary.trim(), 500),
    checked_at: checkedAt,
  }
}

export function parseSupplyChainPayload(raw: unknown): SupplyChainPayload {
  if (!isRecord(raw) || !Array.isArray(raw.items) || !isRecord(raw.summary)) {
    throw new SecurityIntelApiError('Invalid supply chain payload received from server.', 502)
  }

  const totalPackages = clampNonNegativeInt(raw.summary.total_packages)
  const flaggedCount = clampNonNegativeInt(raw.summary.flagged_count)
  const cleanCount = clampNonNegativeInt(raw.summary.clean_count)

  if (totalPackages === null || flaggedCount === null || cleanCount === null) {
    throw new SecurityIntelApiError('Invalid supply chain summary received from server.', 502)
  }

  const lastCheckedAt = readNonEmptyString(raw.summary.last_checked_at)

  const items: SupplyChainItem[] = []
  for (const entry of raw.items) {
    const parsed = parseSupplyChainItem(entry)
    if (parsed) items.push(parsed)
  }

  return {
    items,
    summary: {
      total_packages: totalPackages,
      flagged_count: flaggedCount,
      clean_count: cleanCount,
      last_checked_at: lastCheckedAt,
    },
  }
}

export function computeSupplyChainSummary(
  items: readonly SupplyChainItem[],
  fallbackLastCheckedAt: string | null = null,
): SupplyChainSummary {
  let flagged = 0
  let clean = 0
  let latestIso: string | null = fallbackLastCheckedAt
  let latestMs = latestIso ? Date.parse(latestIso) : Number.NaN

  for (const item of items) {
    if (item.status === 'flagged') flagged += 1
    else clean += 1
    const ms = Date.parse(item.checked_at)
    if (Number.isFinite(ms) && (!Number.isFinite(latestMs) || ms > latestMs)) {
      latestMs = ms
      latestIso = item.checked_at
    } else if (!latestIso && item.checked_at) {
      latestIso = item.checked_at
    }
  }

  return {
    total_packages: items.length,
    flagged_count: flagged,
    clean_count: clean,
    last_checked_at: latestIso,
  }
}

export function filterSupplyChainItems(
  items: readonly SupplyChainItem[],
  focusFlaggedOnly: boolean,
): SupplyChainItem[] {
  const filtered = focusFlaggedOnly ? items.filter((item) => item.status === 'flagged') : [...items]
  return filtered.sort((a, b) => {
    if (a.status !== b.status) return a.status === 'flagged' ? -1 : 1
    const sevDiff = SC_SEVERITY_ORDER[a.severity] - SC_SEVERITY_ORDER[b.severity]
    if (sevDiff !== 0) return sevDiff
    return a.package_name.localeCompare(b.package_name)
  })
}

/* -------------------------------------------------------------------------- */
/* Network Helpers                                                            */
/* -------------------------------------------------------------------------- */

async function readJsonSafe(response: Response): Promise<unknown> {
  const text = await response.text()
  if (!text.trim()) return null
  try {
    return JSON.parse(text) as unknown
  } catch {
    return null
  }
}

function extractApiError(response: Response, body: unknown, fallback: string): SecurityIntelApiError {
  if (isRecord(body)) {
    const rawMsg =
      typeof body.error === 'string'
        ? body.error
        : typeof body.message === 'string'
          ? body.message
          : ''
    const code = typeof body.code === 'string' ? body.code : undefined
    const cleaned = truncateCodePoints(rawMsg.trim(), 240)
    if (cleaned) {
      return new SecurityIntelApiError(cleaned, response.status, code)
    }
  }
  return new SecurityIntelApiError(fallback, response.status)
}

async function requestSecurityJson(
  fetchImpl: typeof fetch,
  url: string,
  init: { method: 'GET' | 'POST' | 'DELETE'; body?: unknown; signal: AbortSignal },
  fallbackError: string,
): Promise<unknown> {
  const headers: Record<string, string> = {
    Accept: 'application/json',
  }
  let encodedBody: string | undefined
  if (init.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    encodedBody = JSON.stringify(init.body)
  }

  let response: Response
  try {
    response = await fetchImpl(url, {
      method: init.method,
      credentials: 'same-origin',
      headers,
      body: encodedBody,
      signal: init.signal,
    })
  } catch (error) {
    if (init.signal.aborted) {
      throw error
    }
    throw new SecurityIntelApiError(fallbackError, 0)
  }

  const parsed = await readJsonSafe(response)
  if (!response.ok) {
    throw extractApiError(response, parsed, fallbackError)
  }
  return parsed
}

/* -------------------------------------------------------------------------- */
/* DOM & Safe Tree-Walk Focus Helpers                                         */
/* -------------------------------------------------------------------------- */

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

function formatDate(iso: string | null | undefined): string {
  if (!iso) return 'Not yet checked'
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return 'Unknown'
  return new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(parsed)
}

type FocusSnapshot = Readonly<{
  focusKey?: string
  id?: string
  fallbackKeys: readonly string[]
}>

function captureActiveFocus(container: HTMLElement): FocusSnapshot | null {
  if (typeof document === 'undefined') return null
  const active = document.activeElement as
    | (HTMLElement & { dataset?: Record<string, string>; id?: string })
    | null
  if (!active) return null
  const isInside =
    typeof container.contains === 'function' ? container.contains(active) : active === container
  if (!isInside) return null

  const focusKey = active.dataset?.focusKey?.trim() || undefined
  const id = typeof active.id === 'string' && active.id.trim() ? active.id.trim() : undefined
  const fallbackRaw = active.dataset?.focusFallback?.trim() || ''
  const fallbackKeys = fallbackRaw
    ? fallbackRaw
        .split(',')
        .map((part) => part.trim())
        .filter(Boolean)
    : []

  if (!focusKey && !id && fallbackKeys.length === 0) {
    return { fallbackKeys: [] }
  }
  return { focusKey, id, fallbackKeys }
}

function walkTreeFind(
  root: unknown,
  predicate: (node: HTMLElement) => boolean,
): HTMLElement | null {
  if (!root || typeof root !== 'object') return null
  const stack: unknown[] = [root]
  while (stack.length > 0) {
    const current = stack.pop()
    if (!current || typeof current !== 'object') continue
    const candidate = current as HTMLElement & { children?: ArrayLike<unknown> }
    if (typeof candidate.tagName === 'string' && predicate(candidate)) {
      return candidate
    }
    if (candidate.children && candidate.children.length > 0) {
      for (let i = candidate.children.length - 1; i >= 0; i -= 1) {
        stack.push(candidate.children[i])
      }
    }
  }
  return null
}

function isElementHiddenOrAriaHidden(node: unknown): boolean {
  if (!node || typeof node !== 'object') return false
  const candidate = node as HTMLElement & {
    getAttribute?: (name: string) => string | null
    hasAttribute?: (name: string) => boolean
  }
  if (candidate.hidden === true) return true
  if (typeof candidate.hasAttribute === 'function' && candidate.hasAttribute('hidden')) return true
  if (
    typeof candidate.getAttribute === 'function' &&
    candidate.getAttribute('aria-hidden') === 'true'
  ) {
    return true
  }
  return false
}

export function isFocusableTarget(target: HTMLElement | null): target is HTMLElement {
  if (!target) return false
  if (typeof target.hasAttribute === 'function' && target.hasAttribute('disabled')) return false
  if ((target as HTMLButtonElement).disabled === true) return false
  if (typeof target.focus !== 'function') return false
  let current: unknown = target
  while (current && typeof current === 'object') {
    if (isElementHiddenOrAriaHidden(current)) return false
    const node = current as { parentElement?: unknown; parentNode?: unknown }
    current = node.parentElement ?? node.parentNode ?? null
  }
  return true
}

function restoreActiveFocus(root: HTMLElement, snapshot: FocusSnapshot | null): void {
  if (!snapshot) return

  if (snapshot.focusKey) {
    const byKey = walkTreeFind(root, (node) => node.dataset?.focusKey === snapshot.focusKey)
    if (isFocusableTarget(byKey)) {
      byKey.focus({ preventScroll: true })
      return
    }
  }

  if (snapshot.id) {
    const byId = walkTreeFind(root, (node) => node.id === snapshot.id)
    if (isFocusableTarget(byId)) {
      byId.focus({ preventScroll: true })
      return
    }
  }

  for (const fallbackKey of snapshot.fallbackKeys) {
    const fallbackNode = walkTreeFind(root, (node) => node.dataset?.focusKey === fallbackKey)
    if (isFocusableTarget(fallbackNode)) {
      fallbackNode.focus({ preventScroll: true })
      return
    }
  }

  const headingFallback = walkTreeFind(root, (node) => node.tagName === 'H1')
  if (isFocusableTarget(headingFallback)) {
    headingFallback.focus({ preventScroll: true })
  }
}

function buildExportLinksGroup(prefix: string): HTMLElement {
  const group = el('div', undefined, 'vf-sec-export-group')
  group.setAttribute('role', 'group')
  group.setAttribute('aria-label', 'Export security report')
  group.dataset.role = 'export-links'

  const label = el('span', 'Export', 'vf-sec-export-label')
  label.setAttribute('aria-hidden', 'true')
  group.append(label)

  for (const item of SECURITY_EXPORT_LINKS) {
    const shortLabel = item.format.toUpperCase()
    const link = el('a', shortLabel, 'vf-sec-export-link') as HTMLAnchorElement
    link.href = item.href
    link.setAttribute('href', item.href)
    link.download = item.filename
    link.setAttribute('download', item.filename)
    link.setAttribute('aria-label', item.label)
    link.title = item.label
    link.dataset.exportFormat = item.format
    link.dataset.focusKey = `${prefix}-export-${item.format}`
    group.append(link)
  }

  return group
}

function buildDsSeverityMeter(severity: SurfaceRisk): HTMLElement {
  const meter = el('span', undefined, `vf-ds-sev-meter is-${severity}`)
  meter.dataset.severity = severity
  meter.setAttribute('aria-label', `Severity: ${RISK_LABELS[severity]}`)
  const bars = el('span', undefined, 'vf-ds-sev-bars')
  bars.setAttribute('aria-hidden', 'true')
  const filledCount = RISK_BAR_COUNTS[severity]
  for (let i = 0; i < 4; i += 1) {
    bars.append(
      el('span', undefined, i < filledCount ? 'vf-ds-sev-bar is-filled' : 'vf-ds-sev-bar'),
    )
  }
  meter.append(bars, el('span', RISK_LABELS[severity], 'vf-ds-sev-label'))
  return meter
}

function buildCsvExportLink(prefix: string): HTMLAnchorElement {
  const csv = SECURITY_EXPORT_LINKS.find((item) => item.format === 'csv') ?? {
    format: 'csv' as const,
    label: 'Export CSV',
    href: '/v1/me/security/export?format=csv',
    filename: 'veriforge-security.csv',
  }
  const link = el('a', 'Export CSV', 'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-export-single') as HTMLAnchorElement
  link.href = csv.href
  link.setAttribute('href', csv.href)
  link.download = csv.filename
  link.setAttribute('download', csv.filename)
  link.setAttribute('aria-label', csv.label)
  link.title = csv.label
  link.dataset.exportFormat = csv.format
  link.dataset.focusKey = `${prefix}-export-csv`
  return link
}

export function formatSurfacePointLocation(point: Pick<SurfacePoint, 'path' | 'source'>): string {
  const raw = point.path.trim()
  if (/^triage(?:\/|$)/i.test(raw) || /^trg_[a-zA-Z0-9_-]+$/i.test(raw)) {
    return 'Linked to issue'
  }
  if (/^reviews(?:\/|$)/i.test(raw) || /^open-[a-zA-Z0-9_-]+$/i.test(raw)) {
    return 'Linked to review'
  }
  if (/^srf_[a-zA-Z0-9_-]+$/i.test(raw)) {
    return point.source === 'custom' ? 'Manual' : 'Unmapped'
  }
  const prMatch = /^pull\/(\d+)(?:\/|$)/i.exec(raw)
  if (prMatch) {
    return `PR #${prMatch[1]}`
  }
  return raw || (point.source === 'custom' ? 'Manual' : 'Unmapped')
}

function buildLiveRegion(
  kind: 'status' | 'error',
  message: string | null,
  roleName: string,
): HTMLElement {
  const isError = kind === 'error'
  const banner = el(
    'div',
    message ?? '',
    isError ? 'vf-sec-feedback is-error' : 'vf-sec-feedback is-ok',
  )
  banner.setAttribute('role', isError ? 'alert' : 'status')
  banner.setAttribute('aria-live', isError ? 'assertive' : 'polite')
  banner.dataset.role = roleName
  banner.hidden = !message
  if (!message) {
    banner.setAttribute('hidden', '')
  }
  return banner
}

/* -------------------------------------------------------------------------- */
/* 1. Attack Surface Map Page (/secure/attack-surface)                        */
/* -------------------------------------------------------------------------- */

type SurfaceFormDraft = {
  lane: SurfaceLane
  title: string
  repository: string
  path: string
  risk: SurfaceRisk
  verified: boolean
  notes: string
}

function createInitialSurfaceDraft(): SurfaceFormDraft {
  return {
    lane: 'entry_points',
    title: '',
    repository: '',
    path: '',
    risk: 'high',
    verified: false,
    notes: '',
  }
}

export function mountAttackSurfacePage(
  container: HTMLElement,
  options: MountSecurityIntelOptions = {},
): () => void {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const mountController = new AbortController()
  const signal = mountController.signal
  let renderController: AbortController | null = null
  let mountedRoot: HTMLElement | null = null

  const onExternalAbort = (): void => {
    mountController.abort()
    renderController?.abort()
  }

  if (options.signal?.aborted) {
    mountController.abort()
  } else {
    options.signal?.addEventListener('abort', onExternalAbort, { once: true })
  }

  let loaded = false
  let loading = false
  let loadEpoch = 0
  let inFlightLoadEpoch: number | null = null
  let loadError: string | null = null
  let statusMessage: string | null = null
  let errorMessage: string | null = null

  let focusMode = false
  let isCreateFormOpen = false
  let creating = false
  let createError: string | null = null
  const deletingIds = new Set<string>()
  let draft: SurfaceFormDraft = createInitialSurfaceDraft()

  let kpis: SurfaceKpis = {
    verified_pct: 0,
    mapped_points: 0,
    high_critical_findings: 0,
    monitored_repos: 0,
  }
  let lanes: Record<SurfaceLane, SurfacePoint[]> = {
    entry_points: [],
    auth_controls: [],
    data_sinks: [],
    secrets_config: [],
  }

  function supersedeActiveLoads(): void {
    loadEpoch += 1
    inFlightLoadEpoch = null
    loading = false
  }

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function buildHeader(rSignal: AbortSignal): HTMLElement {
    const header = el('header', undefined, 'vf-sec-header')
    const copy = el('div', undefined, 'vf-sec-header-copy')
    const titleRow = el('div', undefined, 'vf-sec-title-row')
    const heading = el('h1', 'Attack Surface Map')
    heading.tabIndex = -1
    heading.setAttribute('tabindex', '-1')
    heading.dataset.focusKey = 'attack-surface-heading'
    titleRow.append(heading)

    const subtitle = el(
      'p',
      'Map of entry points, access controls, data sinks, and secrets across your repositories.',
      'vf-sec-subtitle',
    )
    copy.append(titleRow, subtitle)

    const actions = el('div', undefined, 'vf-sec-header-actions')
    const exportGroup = buildExportLinksGroup('surface')

    const addToggleBtn = el(
      'button',
      isCreateFormOpen ? 'Close Form' : '+ Add Entry Point',
      'vf-ds-btn vf-ds-btn-primary vf-sec-btn vf-sec-btn-primary',
    ) as HTMLButtonElement
    addToggleBtn.type = 'button'
    addToggleBtn.setAttribute('aria-expanded', isCreateFormOpen ? 'true' : 'false')
    addToggleBtn.dataset.action = 'toggle-create-form'
    addToggleBtn.dataset.focusKey = 'surface-toggle-create'
    addToggleBtn.addEventListener(
      'click',
      () => {
        isCreateFormOpen = !isCreateFormOpen
        createError = null
        render()
      },
      { signal: rSignal },
    )

    actions.append(exportGroup, addToggleBtn)
    header.append(copy, actions)
    return header
  }

  function buildSurfaceFilterRow(rSignal: AbortSignal): HTMLElement | null {
    const totalMapped = SURFACE_LANES.reduce((acc, key) => acc + lanes[key].length, 0)
    if (totalMapped === 0 && !focusMode) return null

    const row = el('div', undefined, 'vf-ds-toolbar vf-sec-filter-row')
    row.dataset.role = 'surface-filter-row'

    const focusBtn = el(
      'button',
      focusMode ? 'High & Critical only' : 'Focus: High & Critical',
      'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm vf-sec-btn-focus',
    ) as HTMLButtonElement
    focusBtn.type = 'button'
    focusBtn.setAttribute('aria-pressed', focusMode ? 'true' : 'false')
    focusBtn.dataset.action = 'toggle-focus-mode'
    focusBtn.dataset.focusKey = 'surface-focus-mode'
    focusBtn.addEventListener(
      'click',
      () => {
        focusMode = !focusMode
        statusMessage = focusMode
          ? 'Focus Mode enabled: prioritizing High & Critical attack surface risks.'
          : 'Focus Mode disabled: showing all mapped attack surface points.'
        errorMessage = null
        render()
      },
      { signal: rSignal },
    )

    row.append(focusBtn)
    return row
  }

  function buildKpiGrid(): HTMLElement {
    const grid = el('section', undefined, 'vf-sec-kpis vf-sec-kpis-4')
    grid.setAttribute('aria-label', 'Attack surface key metrics')
    grid.dataset.role = 'surface-kpis'

    const verifiedCard = el('article', undefined, 'vf-sec-kpi')
    verifiedCard.dataset.kpi = 'verified-pct'
    const meter = el('div', undefined, 'vf-sec-meter')
    const meterFill = el('div', undefined, 'vf-sec-meter-fill')
    if (meterFill.style) {
      meterFill.style.width = `${kpis.verified_pct}%`
    }
    meter.append(meterFill)
    verifiedCard.append(
      el('span', 'Verified Coverage %', 'vf-sec-kpi-label'),
      el('strong', `${kpis.verified_pct}%`, 'vf-sec-kpi-value is-ok'),
      meter,
    )

    const mappedCard = el('article', undefined, 'vf-sec-kpi')
    mappedCard.dataset.kpi = 'mapped-points'
    mappedCard.append(
      el('span', 'Mapped Points', 'vf-sec-kpi-label'),
      el('strong', String(kpis.mapped_points), 'vf-sec-kpi-value'),
      el('span', 'Across 4 security swimlanes', 'vf-sec-kpi-meta'),
    )

    const highCritCard = el('article', undefined, 'vf-sec-kpi')
    highCritCard.dataset.kpi = 'high-critical'
    highCritCard.append(
      el('span', 'High / Critical', 'vf-sec-kpi-label'),
      el(
        'strong',
        String(kpis.high_critical_findings),
        kpis.high_critical_findings > 0 ? 'vf-sec-kpi-value is-danger' : 'vf-sec-kpi-value is-ok',
      ),
      el(
        'span',
        kpis.high_critical_findings > 0 ? 'Prioritize in Focus Mode' : 'No elevated risks',
        'vf-sec-kpi-meta',
      ),
    )

    const reposCard = el('article', undefined, 'vf-sec-kpi')
    reposCard.dataset.kpi = 'monitored-repos'
    reposCard.append(
      el('span', 'Monitored Repos', 'vf-sec-kpi-label'),
      el('strong', String(kpis.monitored_repos), 'vf-sec-kpi-value'),
      el('span', 'Across your workspace', 'vf-sec-kpi-meta'),
    )

    grid.append(verifiedCard, mappedCard, highCritCard, reposCard)
    return grid
  }

  function buildCreateFormPanel(rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-sec-panel vf-sec-inline-form')
    panel.dataset.role = 'surface-create-panel'
    panel.hidden = !isCreateFormOpen
    if (!isCreateFormOpen) {
      panel.setAttribute('hidden', '')
    }

    const head = el('div', undefined, 'vf-sec-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'Add Attack Surface Entry Point'),
      el(
        'p',
        'Register a custom endpoint, guard, data sink, or secret boundary for continuous verification.',
      ),
    )
    head.append(headCopy)

    const form = el('form', undefined, 'vf-sec-form') as HTMLFormElement
    form.noValidate = true
    form.dataset.role = 'surface-create-form'

    const formErrorEl = buildLiveRegion('error', createError, 'surface-create-error')
    const fieldsGrid = el('div', undefined, 'vf-sec-form-grid')

    // Lane
    const laneField = el('div', undefined, 'vf-sec-field')
    const laneLabel = el('label', 'Lane', 'vf-sec-label') as HTMLLabelElement
    laneLabel.htmlFor = 'vf-surface-lane'
    const laneSelect = el('select', undefined, 'vf-sec-select') as HTMLSelectElement
    laneSelect.id = 'vf-surface-lane'
    laneSelect.name = 'lane'
    laneSelect.disabled = creating
    laneSelect.dataset.focusKey = 'surface-input-lane'
    for (const laneKey of SURFACE_LANES) {
      const opt = el('option', LANE_META[laneKey].label) as HTMLOptionElement
      opt.value = laneKey
      opt.selected = draft.lane === laneKey
      laneSelect.append(opt)
    }
    laneSelect.value = draft.lane
    laneSelect.addEventListener(
      'change',
      () => {
        if (isSurfaceLane(laneSelect.value)) draft.lane = laneSelect.value
      },
      { signal: rSignal },
    )
    laneField.append(laneLabel, laneSelect)

    // Risk Level
    const riskField = el('div', undefined, 'vf-sec-field')
    const riskLabel = el('label', 'Risk Level', 'vf-sec-label') as HTMLLabelElement
    riskLabel.htmlFor = 'vf-surface-risk'
    const riskSelect = el('select', undefined, 'vf-sec-select') as HTMLSelectElement
    riskSelect.id = 'vf-surface-risk'
    riskSelect.name = 'risk'
    riskSelect.disabled = creating
    riskSelect.dataset.focusKey = 'surface-input-risk'
    for (const riskKey of SURFACE_RISKS) {
      const opt = el('option', RISK_LABELS[riskKey]) as HTMLOptionElement
      opt.value = riskKey
      opt.selected = draft.risk === riskKey
      riskSelect.append(opt)
    }
    riskSelect.value = draft.risk
    riskSelect.addEventListener(
      'change',
      () => {
        if (isSurfaceRisk(riskSelect.value)) draft.risk = riskSelect.value
      },
      { signal: rSignal },
    )
    riskField.append(riskLabel, riskSelect)

    // Title
    const titleField = el('div', undefined, 'vf-sec-field')
    const titleLabel = el('label', 'Title', 'vf-sec-label') as HTMLLabelElement
    titleLabel.htmlFor = 'vf-surface-title'
    const titleInput = el('input', undefined, 'vf-sec-input') as HTMLInputElement
    titleInput.id = 'vf-surface-title'
    titleInput.name = 'title'
    titleInput.type = 'text'
    titleInput.placeholder = 'e.g. GitHub Webhook Receiver'
    titleInput.value = draft.title
    titleInput.disabled = creating
    titleInput.dataset.focusKey = 'surface-input-title'
    titleInput.addEventListener(
      'input',
      () => {
        draft.title = titleInput.value
      },
      { signal: rSignal },
    )
    titleField.append(titleLabel, titleInput)

    // Repository
    const repoField = el('div', undefined, 'vf-sec-field')
    const repoLabel = el('label', 'Repository', 'vf-sec-label') as HTMLLabelElement
    repoLabel.htmlFor = 'vf-surface-repository'
    const repoInput = el('input', undefined, 'vf-sec-input') as HTMLInputElement
    repoInput.id = 'vf-surface-repository'
    repoInput.name = 'repository'
    repoInput.type = 'text'
    repoInput.placeholder = 'e.g. acme/payments-api'
    repoInput.value = draft.repository
    repoInput.disabled = creating
    repoInput.dataset.focusKey = 'surface-input-repository'
    repoInput.addEventListener(
      'input',
      () => {
        draft.repository = repoInput.value
      },
      { signal: rSignal },
    )
    repoField.append(repoLabel, repoInput)

    // File / Route Path
    const pathField = el('div', undefined, 'vf-sec-field')
    const pathLabel = el('label', 'File / Route Path', 'vf-sec-label') as HTMLLabelElement
    pathLabel.htmlFor = 'vf-surface-path'
    const pathInput = el('input', undefined, 'vf-sec-input') as HTMLInputElement
    pathInput.id = 'vf-surface-path'
    pathInput.name = 'path'
    pathInput.type = 'text'
    pathInput.placeholder = 'e.g. src/routes/webhooks.ts'
    pathInput.value = draft.path
    pathInput.disabled = creating
    pathInput.dataset.focusKey = 'surface-input-path'
    pathInput.addEventListener(
      'input',
      () => {
        draft.path = pathInput.value
      },
      { signal: rSignal },
    )
    pathField.append(pathLabel, pathInput)

    // Verified toggle
    const verifiedField = el('div', undefined, 'vf-sec-field')
    const verifiedTitle = el('span', 'Verification State', 'vf-sec-label')
    const verifiedLabel = el('label', undefined, 'vf-sec-checkbox-row') as HTMLLabelElement
    verifiedLabel.htmlFor = 'vf-surface-verified'
    const verifiedInput = el('input', undefined, 'vf-sec-checkbox') as HTMLInputElement
    verifiedInput.id = 'vf-surface-verified'
    verifiedInput.name = 'verified'
    verifiedInput.type = 'checkbox'
    verifiedInput.checked = draft.verified
    verifiedInput.disabled = creating
    verifiedInput.dataset.focusKey = 'surface-input-verified'
    verifiedInput.addEventListener(
      'change',
      () => {
        draft.verified = verifiedInput.checked
      },
      { signal: rSignal },
    )
    verifiedLabel.append(verifiedInput, 'Verified control in place')
    verifiedField.append(verifiedTitle, verifiedLabel)

    // Notes
    const notesField = el('div', undefined, 'vf-sec-field vf-sec-field-full')
    const notesLabel = el('label', 'Notes (optional)', 'vf-sec-label') as HTMLLabelElement
    notesLabel.htmlFor = 'vf-surface-notes'
    const notesInput = el('textarea', undefined, 'vf-sec-textarea') as HTMLTextAreaElement
    notesInput.id = 'vf-surface-notes'
    notesInput.name = 'notes'
    notesInput.placeholder = 'Optional verification details, threat context, or mitigation link'
    notesInput.value = draft.notes
    notesInput.disabled = creating
    notesInput.dataset.focusKey = 'surface-input-notes'
    notesInput.addEventListener(
      'input',
      () => {
        draft.notes = notesInput.value
      },
      { signal: rSignal },
    )
    notesField.append(notesLabel, notesInput)

    fieldsGrid.append(
      laneField,
      riskField,
      titleField,
      repoField,
      pathField,
      verifiedField,
      notesField,
    )

    const actions = el('div', undefined, 'vf-sec-form-actions')
    const cancelBtn = el('button', 'Cancel', 'vf-ds-btn vf-ds-btn-outline vf-sec-btn') as HTMLButtonElement
    cancelBtn.type = 'button'
    cancelBtn.disabled = creating
    cancelBtn.dataset.action = 'cancel-create-surface'
    cancelBtn.dataset.focusKey = 'surface-cancel-create'
    cancelBtn.dataset.focusFallback = 'surface-toggle-create,attack-surface-heading'
    cancelBtn.addEventListener(
      'click',
      () => {
        isCreateFormOpen = false
        createError = null
        render()
      },
      { signal: rSignal },
    )

    const submitBtn = el(
      'button',
      creating ? 'Adding…' : 'Add Entry Point',
      'vf-ds-btn vf-ds-btn-primary vf-sec-btn vf-sec-btn-primary',
    ) as HTMLButtonElement
    submitBtn.type = 'submit'
    submitBtn.disabled = creating
    submitBtn.dataset.action = 'submit-create-surface'
    submitBtn.dataset.focusKey = 'surface-submit-create'
    submitBtn.dataset.focusFallback = 'surface-toggle-create,attack-surface-heading'

    actions.append(cancelBtn, submitBtn)
    form.append(formErrorEl, fieldsGrid, actions)

    form.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        void handleCreateSurfacePoint()
      },
      { signal: rSignal },
    )

    panel.append(head, form)
    return panel
  }

  function buildPointCard(point: SurfacePoint, rSignal: AbortSignal): HTMLElement {
    const row = el('article', undefined, 'vf-sec-point-card')
    row.dataset.pointId = point.id
    row.dataset.risk = point.risk
    row.dataset.source = point.source

    const main = el('div', undefined, 'vf-sec-point-main')
    const headline = el('div', undefined, 'vf-sec-point-headline')
    const sevMeter = buildDsSeverityMeter(point.risk)
    const title = el('h3', truncateWithEllipsis(point.title, 140), 'vf-sec-point-title')
    headline.append(sevMeter, title)

    const meta = el('div', undefined, 'vf-sec-point-meta')
    const locationLabel = formatSurfacePointLocation(point)
    meta.append(
      el('span', locationLabel, 'vf-sec-meta-path'),
      el('span', '·', 'vf-sec-meta-sep'),
      el('span', point.repository, 'vf-sec-meta-repo'),
    )
    if (point.source === 'custom') {
      meta.append(el('span', '·', 'vf-sec-meta-sep'), el('span', 'Manual', 'vf-sec-meta-origin'))
    }
    const timeEl = el('time', `Updated ${formatDate(point.updated_at)}`, 'vf-sec-time')
    timeEl.setAttribute('datetime', point.updated_at)
    meta.append(el('span', '·', 'vf-sec-meta-sep'), timeEl)

    main.append(headline, meta)

    if (point.notes) {
      main.append(el('p', truncateWithEllipsis(point.notes, 280), 'vf-sec-point-notes'))
    }

    const aside = el('div', undefined, 'vf-sec-point-aside')
    const statusPill = el(
      'span',
      point.verified ? 'Verified' : 'Unverified',
      point.verified ? 'vf-sec-pill vf-sec-status-verified' : 'vf-sec-pill vf-sec-status-unverified',
    )
    aside.append(statusPill)

    if (point.source === 'custom') {
      const isDeleting = deletingIds.has(point.id)
      const removeBtn = el(
        'button',
        isDeleting ? 'Removing…' : 'Remove',
        'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm vf-sec-btn-danger',
      ) as HTMLButtonElement
      removeBtn.type = 'button'
      removeBtn.disabled = isDeleting
      removeBtn.dataset.action = 'delete-surface-point'
      removeBtn.dataset.pointId = point.id
      removeBtn.dataset.focusKey = `surface-delete-${point.id}`
      removeBtn.dataset.focusFallback = `surface-lane-${point.lane},attack-surface-heading`
      removeBtn.setAttribute(
        'aria-label',
        `Remove custom surface point ${point.title} in ${point.repository}`,
      )
      removeBtn.addEventListener(
        'click',
        () => {
          void handleDeleteSurfacePoint(point)
        },
        { signal: rSignal },
      )
      aside.append(removeBtn)
    }

    row.append(main, aside)
    return row
  }

  function buildSwimlanes(rSignal: AbortSignal): HTMLElement {
    const grid = el('section', undefined, 'vf-sec-swimlanes')
    grid.setAttribute('aria-label', 'Security swimlane map')
    grid.dataset.role = 'surface-swimlanes'
    grid.dataset.focusMode = focusMode ? 'true' : 'false'

    for (const laneKey of SURFACE_LANES) {
      const laneEl = el('section', undefined, 'vf-sec-lane')
      laneEl.dataset.lane = laneKey
      laneEl.tabIndex = -1
      laneEl.setAttribute('tabindex', '-1')
      laneEl.dataset.focusKey = `surface-lane-${laneKey}`

      const allLanePoints = lanes[laneKey]
      const visiblePoints = filterAndSortLanePoints(allLanePoints, focusMode)

      const head = el('div', undefined, 'vf-sec-lane-head')
      const headCopy = el('div')
      headCopy.append(
        el('h2', LANE_META[laneKey].label, 'vf-sec-lane-title'),
        el('p', LANE_META[laneKey].description, 'vf-sec-lane-desc'),
      )
      const countText = focusMode
        ? `${visiblePoints.length} / ${allLanePoints.length}`
        : String(allLanePoints.length)
      const countPill = el('span', countText, 'vf-sec-lane-count')
      head.append(headCopy, countPill)
      laneEl.append(head)

      if (visiblePoints.length === 0) {
        const empty = el('div', undefined, 'vf-sec-empty')
        if (focusMode && allLanePoints.length > 0) {
          empty.append(
            el(
              'span',
              `No High or Critical points in ${LANE_META[laneKey].label} (${allLanePoints.length} medium/low hidden by Focus Mode).`,
            ),
          )
        } else {
          empty.append(el('span', `No points mapped in ${LANE_META[laneKey].label} yet.`))
        }
        laneEl.append(empty)
      } else {
        const list = el('div', undefined, 'vf-ds-table-wrap vf-sec-lane-list')
        for (const point of visiblePoints) {
          list.append(buildPointCard(point, rSignal))
        }
        laneEl.append(list)
      }

      grid.append(laneEl)
    }

    return grid
  }

  function render(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, focusMode ? 'vf-sec-root is-focus-mode' : 'vf-sec-root')
    root.dataset.page = 'attack-surface'
    root.dataset.focusMode = focusMode ? 'true' : 'false'

    root.append(buildHeader(rSignal))

    if (loading && !loaded) {
      const loadingPanel = el('section', undefined, 'vf-sec-panel')
      loadingPanel.dataset.state = 'loading'
      loadingPanel.setAttribute('aria-busy', 'true')
      const head = el('div', undefined, 'vf-sec-panel-head')
      const copy = el('div')
      copy.append(
        el('h2', 'Loading attack surface map…'),
        el('p', 'Fetching your repositories, entry points, and verification coverage.'),
      )
      head.append(copy)
      loadingPanel.append(head)
      root.append(loadingPanel)
      mountedRoot = root
      container.replaceChildren(root)
      restoreActiveFocus(root, focusSnapshot)
      return
    }

    if (loadError && !loaded) {
      const errorPanel = el('section', undefined, 'vf-sec-panel')
      errorPanel.dataset.state = 'error'
      const head = el('div', undefined, 'vf-sec-panel-head')
      const copy = el('div')
      const errHeading = el('h2', 'Unable to load attack surface map')
      const errMsg = el('p', loadError)
      errMsg.setAttribute('role', 'alert')
      errMsg.setAttribute('aria-live', 'assertive')
      copy.append(errHeading, errMsg)
      const retryBtn = el(
        'button',
        'Try again',
        'vf-ds-btn vf-ds-btn-primary vf-sec-btn vf-sec-btn-primary',
      ) as HTMLButtonElement
      retryBtn.type = 'button'
      retryBtn.dataset.action = 'retry-load'
      retryBtn.dataset.focusKey = 'surface-retry'
      retryBtn.addEventListener(
        'click',
        () => {
          void loadSurface()
        },
        { signal: rSignal },
      )
      head.append(copy, retryBtn)
      errorPanel.append(head)
      root.append(errorPanel)
      mountedRoot = root
      container.replaceChildren(root)
      restoreActiveFocus(root, focusSnapshot)
      return
    }

    root.append(buildKpiGrid())
    root.append(buildLiveRegion('error', errorMessage, 'surface-error-banner'))
    root.append(buildLiveRegion('status', statusMessage, 'surface-status-banner'))

    if (focusMode) {
      const focusBar = el('div', undefined, 'vf-sec-focus-bar')
      focusBar.dataset.role = 'surface-focus-bar'
      const totalMapped = SURFACE_LANES.reduce((acc, key) => acc + lanes[key].length, 0)
      const highCritVisible = SURFACE_LANES.reduce(
        (acc, key) => acc + filterAndSortLanePoints(lanes[key], true).length,
        0,
      )
      const hiddenCount = Math.max(0, totalMapped - highCritVisible)
      focusBar.append(
        el(
          'span',
          `Focus Mode active: showing ${highCritVisible} High & Critical point${highCritVisible === 1 ? '' : 's'} (${hiddenCount} lower-risk hidden).`,
        ),
      )
      const exitBtn = el(
        'button',
        'Show All Points',
        'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm',
      ) as HTMLButtonElement
      exitBtn.type = 'button'
      exitBtn.dataset.action = 'exit-focus-mode'
      exitBtn.dataset.focusKey = 'surface-exit-focus'
      exitBtn.dataset.focusFallback = 'surface-focus-mode,attack-surface-heading'
      exitBtn.addEventListener(
        'click',
        () => {
          focusMode = false
          statusMessage = 'Focus Mode disabled: showing all mapped attack surface points.'
          render()
        },
        { signal: rSignal },
      )
      focusBar.append(exitBtn)
      root.append(focusBar)
    }

    root.append(buildCreateFormPanel(rSignal))
    const filterRow = buildSurfaceFilterRow(rSignal)
    if (filterRow) {
      root.append(filterRow)
    }
    root.append(buildSwimlanes(rSignal))

    mountedRoot = root
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  async function loadSurface(): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++loadEpoch
    inFlightLoadEpoch = requestEpoch
    loadError = null
    loading = true
    render()

    try {
      const raw = await requestSecurityJson(
        fetchImpl,
        '/v1/me/security/surface',
        { method: 'GET', signal },
        'Could not load attack surface map right now.',
      )
      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
        }
        return
      }
      const payload = parseAttackSurfacePayload(raw)
      inFlightLoadEpoch = null
      loading = false
      kpis = payload.kpis
      lanes = {
        entry_points: [...payload.lanes.entry_points],
        auth_controls: [...payload.lanes.auth_controls],
        data_sinks: [...payload.lanes.data_sinks],
        secrets_config: [...payload.lanes.secrets_config],
      }
      loaded = true
      loadError = null
      errorMessage = null
      render()
    } catch (error) {
      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
        }
        return
      }
      inFlightLoadEpoch = null
      loading = false
      const message =
        error instanceof SecurityIntelApiError
          ? error.message
          : 'Could not load attack surface map right now.'
      if (!loaded) {
        loadError = message
      } else {
        errorMessage = message
      }
      render()
    } finally {
      if (inFlightLoadEpoch === requestEpoch) {
        inFlightLoadEpoch = null
        loading = false
      }
    }
  }

  async function handleCreateSurfacePoint(): Promise<void> {
    if (signal.aborted || creating) return

    const title = draft.title.trim()
    const repository = draft.repository.trim()
    const path = draft.path.trim()
    const notes = draft.notes.trim()

    if (!title) {
      createError = 'Please enter a title for this surface endpoint.'
      render()
      return
    }
    if (!repository) {
      createError = 'Please enter a repository (e.g. org/repo).'
      render()
      return
    }
    if (!path) {
      createError = 'Please enter a file or route path.'
      render()
      return
    }

    creating = true
    createError = null
    errorMessage = null
    render()

    const payload: CreateSurfacePointInput = {
      lane: draft.lane,
      title,
      repository,
      path,
      risk: draft.risk,
      verified: draft.verified,
      ...(notes ? { notes } : {}),
    }

    try {
      const raw = await requestSecurityJson(
        fetchImpl,
        '/v1/me/security/surface',
        { method: 'POST', body: payload, signal },
        'Could not map surface endpoint right now.',
      )
      if (signal.aborted) return
      if (!isRecord(raw)) {
        throw new SecurityIntelApiError('Invalid surface point response from server.', 502)
      }
      const created = parseSurfacePoint(raw.point)
      if (!created) {
        throw new SecurityIntelApiError('Invalid surface point response from server.', 502)
      }

      supersedeActiveLoads()
      lanes[created.lane] = [created, ...lanes[created.lane].filter((p) => p.id !== created.id)]
      kpis = computeSurfaceKpis(lanes)
      loaded = true
      creating = false
      createError = null
      isCreateFormOpen = false
      draft = createInitialSurfaceDraft()
      statusMessage = `Mapped "${created.title}" into ${LANE_META[created.lane].label}.`
      errorMessage = null
      render()
    } catch (error) {
      if (signal.aborted) return
      creating = false
      createError =
        error instanceof SecurityIntelApiError
          ? error.message
          : 'Could not map surface endpoint right now.'
      render()
    }
  }

  async function handleDeleteSurfacePoint(point: SurfacePoint): Promise<void> {
    if (signal.aborted || deletingIds.has(point.id)) return
    deletingIds.add(point.id)
    errorMessage = null
    render()

    try {
      const raw = await requestSecurityJson(
        fetchImpl,
        `/v1/me/security/surface/${encodeURIComponent(point.id)}`,
        { method: 'DELETE', signal },
        'Could not remove custom surface point right now.',
      )
      if (signal.aborted) return
      if (!isRecord(raw) || raw.deleted !== true) {
        throw new SecurityIntelApiError('Invalid delete confirmation from server.', 502)
      }

      supersedeActiveLoads()
      deletingIds.delete(point.id)
      lanes[point.lane] = lanes[point.lane].filter((item) => item.id !== point.id)
      kpis = computeSurfaceKpis(lanes)
      statusMessage = `Removed "${point.title}" from ${LANE_META[point.lane].label}.`
      errorMessage = null
      render()
    } catch (error) {
      if (signal.aborted) return
      deletingIds.delete(point.id)
      errorMessage =
        error instanceof SecurityIntelApiError
          ? error.message
          : 'Could not remove custom surface point right now.'
      render()
    }
  }

  void loadSurface()

  return () => {
    options.signal?.removeEventListener('abort', onExternalAbort)
    mountController.abort()
    renderController?.abort()
    if (
      mountedRoot &&
      (typeof container.contains !== 'function' || container.contains(mountedRoot))
    ) {
      container.replaceChildren()
    }
    mountedRoot = null
  }
}

/* -------------------------------------------------------------------------- */
/* 2. Supply Chain Protection Page (/secure/supply-chain)                     */
/* -------------------------------------------------------------------------- */

type SupplyChainFormDraft = {
  ecosystem: SupplyChainEcosystem
  package_name: string
  version: string
  repository: string
}

function createInitialSupplyChainDraft(): SupplyChainFormDraft {
  return {
    ecosystem: 'npm',
    package_name: '',
    version: '',
    repository: '',
  }
}

export function mountSupplyChainPage(
  container: HTMLElement,
  options: MountSecurityIntelOptions = {},
): () => void {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis)
  const mountController = new AbortController()
  const signal = mountController.signal
  let renderController: AbortController | null = null
  let mountedRoot: HTMLElement | null = null

  const onExternalAbort = (): void => {
    mountController.abort()
    renderController?.abort()
  }

  if (options.signal?.aborted) {
    mountController.abort()
  } else {
    options.signal?.addEventListener('abort', onExternalAbort, { once: true })
  }

  let loaded = false
  let loading = false
  let loadEpoch = 0
  let inFlightLoadEpoch: number | null = null
  let loadError: string | null = null
  let statusMessage: string | null = null
  let errorMessage: string | null = null

  let focusFlaggedOnly = false
  let isCheckFormOpen = false
  let checking = false
  let formError: string | null = null
  const deletingIds = new Set<string>()
  let draft: SupplyChainFormDraft = createInitialSupplyChainDraft()

  let items: SupplyChainItem[] = []
  let summary: SupplyChainSummary = {
    total_packages: 0,
    flagged_count: 0,
    clean_count: 0,
    last_checked_at: null,
  }

  function supersedeActiveLoads(): void {
    loadEpoch += 1
    inFlightLoadEpoch = null
    loading = false
  }

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    return renderController.signal
  }

  function buildHeader(rSignal: AbortSignal): HTMLElement {
    const header = el('header', undefined, 'vf-sec-header')
    const copy = el('div', undefined, 'vf-sec-header-copy')
    const titleRow = el('div', undefined, 'vf-sec-title-row')
    const heading = el('h1', 'Supply Chain & Dependency Protection')
    heading.tabIndex = -1
    heading.setAttribute('tabindex', '-1')
    heading.dataset.focusKey = 'supply-chain-heading'
    titleRow.append(heading)

    const subtitle = el(
      'p',
      'Vulnerability and malicious package screening across npm, Go, PyPI, and Cargo dependencies.',
      'vf-sec-subtitle',
    )
    copy.append(titleRow, subtitle)

    const actions = el('div', undefined, 'vf-sec-header-actions')
    const exportCsvLink = buildCsvExportLink('sc')

    const trackToggleBtn = el(
      'button',
      isCheckFormOpen ? 'Close Form' : '+ Track Package',
      'vf-ds-btn vf-ds-btn-primary vf-sec-btn vf-sec-btn-primary',
    ) as HTMLButtonElement
    trackToggleBtn.type = 'button'
    trackToggleBtn.setAttribute('aria-expanded', isCheckFormOpen ? 'true' : 'false')
    trackToggleBtn.dataset.action = 'toggle-check-form'
    trackToggleBtn.dataset.focusKey = 'sc-toggle-check'
    trackToggleBtn.addEventListener(
      'click',
      () => {
        isCheckFormOpen = !isCheckFormOpen
        formError = null
        render()
      },
      { signal: rSignal },
    )

    actions.append(exportCsvLink, trackToggleBtn)
    header.append(copy, actions)
    return header
  }

  function buildKpiGrid(): HTMLElement {
    const grid = el('section', undefined, 'vf-sec-kpis vf-sec-kpis-3')
    grid.setAttribute('aria-label', 'Supply chain key metrics')
    grid.dataset.role = 'sc-kpis'

    const totalCard = el('article', undefined, 'vf-sec-kpi')
    totalCard.dataset.kpi = 'tracked-packages'
    totalCard.append(
      el('span', 'Tracked Packages', 'vf-sec-kpi-label'),
      el('strong', String(summary.total_packages), 'vf-sec-kpi-value'),
      el('span', `Last checked: ${formatDate(summary.last_checked_at)}`, 'vf-sec-kpi-meta'),
    )

    const flaggedCard = el('article', undefined, 'vf-sec-kpi')
    flaggedCard.dataset.kpi = 'flagged-risks'
    flaggedCard.append(
      el('span', 'Flagged Risks', 'vf-sec-kpi-label'),
      el(
        'strong',
        String(summary.flagged_count),
        summary.flagged_count > 0 ? 'vf-sec-kpi-value is-danger' : 'vf-sec-kpi-value is-ok',
      ),
      el(
        'span',
        summary.flagged_count > 0 ? 'Requires remediation or upgrade' : 'Zero active advisories',
        'vf-sec-kpi-meta',
      ),
    )

    const cleanCard = el('article', undefined, 'vf-sec-kpi')
    cleanCard.dataset.kpi = 'verified-clean'
    cleanCard.append(
      el('span', 'Verified Clean', 'vf-sec-kpi-label'),
      el('strong', String(summary.clean_count), 'vf-sec-kpi-value is-ok'),
      el('span', 'Cleared vulnerability & malware checks', 'vf-sec-kpi-meta'),
    )

    grid.append(totalCard, flaggedCard, cleanCard)
    return grid
  }

  function buildCheckPackagePanel(rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-sec-panel vf-sec-inline-form')
    panel.dataset.role = 'sc-check-panel'
    panel.hidden = !isCheckFormOpen
    if (!isCheckFormOpen) {
      panel.setAttribute('hidden', '')
    }

    const head = el('div', undefined, 'vf-sec-panel-head')
    const headCopy = el('div')
    headCopy.append(
      el('h2', 'Track & Check Package'),
      el(
        'p',
        'Instant vulnerability & malware check: screen any package version against live advisory feeds and malicious package indicators.',
        'vf-sec-helper-note',
      ),
    )
    head.append(headCopy)

    const form = el('form', undefined, 'vf-sec-form') as HTMLFormElement
    form.noValidate = true
    form.dataset.role = 'sc-check-form'

    const formErrorEl = buildLiveRegion('error', formError, 'sc-check-error')
    const grid = el('div', undefined, 'vf-sec-form-grid vf-sec-form-grid-4')

    // Ecosystem
    const ecoField = el('div', undefined, 'vf-sec-field')
    const ecoLabel = el('label', 'Ecosystem', 'vf-sec-label') as HTMLLabelElement
    ecoLabel.htmlFor = 'vf-sc-ecosystem'
    const ecoSelect = el('select', undefined, 'vf-sec-select') as HTMLSelectElement
    ecoSelect.id = 'vf-sc-ecosystem'
    ecoSelect.name = 'ecosystem'
    ecoSelect.disabled = checking
    ecoSelect.dataset.focusKey = 'sc-input-ecosystem'
    for (const eco of SUPPLY_CHAIN_ECOSYSTEMS) {
      const opt = el('option', eco) as HTMLOptionElement
      opt.value = eco
      opt.selected = draft.ecosystem === eco
      ecoSelect.append(opt)
    }
    ecoSelect.value = draft.ecosystem
    ecoSelect.addEventListener(
      'change',
      () => {
        if (isSupplyChainEcosystem(ecoSelect.value)) draft.ecosystem = ecoSelect.value
      },
      { signal: rSignal },
    )
    ecoField.append(ecoLabel, ecoSelect)

    // Package Name
    const pkgField = el('div', undefined, 'vf-sec-field')
    const pkgLabel = el('label', 'Package Name', 'vf-sec-label') as HTMLLabelElement
    pkgLabel.htmlFor = 'vf-sc-package'
    const pkgInput = el('input', undefined, 'vf-sec-input') as HTMLInputElement
    pkgInput.id = 'vf-sc-package'
    pkgInput.name = 'package_name'
    pkgInput.type = 'text'
    pkgInput.placeholder = 'e.g. lodash'
    pkgInput.value = draft.package_name
    pkgInput.disabled = checking
    pkgInput.dataset.focusKey = 'sc-input-package'
    pkgInput.addEventListener(
      'input',
      () => {
        draft.package_name = pkgInput.value
      },
      { signal: rSignal },
    )
    pkgField.append(pkgLabel, pkgInput)

    // Version
    const verField = el('div', undefined, 'vf-sec-field')
    const verLabel = el('label', 'Version', 'vf-sec-label') as HTMLLabelElement
    verLabel.htmlFor = 'vf-sc-version'
    const verInput = el('input', undefined, 'vf-sec-input') as HTMLInputElement
    verInput.id = 'vf-sc-version'
    verInput.name = 'version'
    verInput.type = 'text'
    verInput.placeholder = 'e.g. 4.17.20'
    verInput.value = draft.version
    verInput.disabled = checking
    verInput.dataset.focusKey = 'sc-input-version'
    verInput.addEventListener(
      'input',
      () => {
        draft.version = verInput.value
      },
      { signal: rSignal },
    )
    verField.append(verLabel, verInput)

    // Repository
    const repoField = el('div', undefined, 'vf-sec-field')
    const repoLabel = el('label', 'Repository', 'vf-sec-label') as HTMLLabelElement
    repoLabel.htmlFor = 'vf-sc-repository'
    const repoInput = el('input', undefined, 'vf-sec-input') as HTMLInputElement
    repoInput.id = 'vf-sc-repository'
    repoInput.name = 'repository'
    repoInput.type = 'text'
    repoInput.placeholder = 'e.g. acme/web-app'
    repoInput.value = draft.repository
    repoInput.disabled = checking
    repoInput.dataset.focusKey = 'sc-input-repository'
    repoInput.addEventListener(
      'input',
      () => {
        draft.repository = repoInput.value
      },
      { signal: rSignal },
    )
    repoField.append(repoLabel, repoInput)

    grid.append(ecoField, pkgField, verField, repoField)

    const actions = el('div', undefined, 'vf-sec-form-actions')
    const cancelBtn = el('button', 'Cancel', 'vf-ds-btn vf-ds-btn-outline vf-sec-btn') as HTMLButtonElement
    cancelBtn.type = 'button'
    cancelBtn.disabled = checking
    cancelBtn.dataset.action = 'cancel-check-package'
    cancelBtn.dataset.focusKey = 'sc-cancel-check'
    cancelBtn.dataset.focusFallback = 'sc-toggle-check,supply-chain-heading'
    cancelBtn.addEventListener(
      'click',
      () => {
        isCheckFormOpen = false
        formError = null
        render()
      },
      { signal: rSignal },
    )

    const submitBtn = el(
      'button',
      checking ? 'Checking…' : 'Track & Check',
      'vf-ds-btn vf-ds-btn-primary vf-sec-btn vf-sec-btn-primary',
    ) as HTMLButtonElement
    submitBtn.type = 'submit'
    submitBtn.disabled = checking
    submitBtn.dataset.action = 'submit-check-package'
    submitBtn.dataset.focusKey = 'sc-submit-check'
    submitBtn.dataset.focusFallback = 'sc-toggle-check,supply-chain-heading'
    actions.append(cancelBtn, submitBtn)

    form.append(formErrorEl, grid, actions)
    form.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        void handleCheckPackage()
      },
      { signal: rSignal },
    )

    panel.append(head, form)
    return panel
  }

  function buildPackageTablePanel(rSignal: AbortSignal): HTMLElement {
    const panel = el('section', undefined, 'vf-sec-panel vf-sec-table-section')
    panel.dataset.role = 'sc-table-panel'
    panel.tabIndex = -1
    panel.setAttribute('tabindex', '-1')
    panel.dataset.focusKey = 'sc-table-panel'

    const visibleItems = filterSupplyChainItems(items, focusFlaggedOnly)

    const head = el('div', undefined, 'vf-ds-toolbar vf-sec-panel-head')
    const headCopy = el('div')
    const title = el('h2', 'Tracked Dependencies')
    const subtitleText = focusFlaggedOnly
      ? `Showing ${visibleItems.length} flagged of ${items.length} tracked packages.`
      : `${items.length} tracked package${items.length === 1 ? '' : 's'} monitored in your workspace.`
    headCopy.append(title, el('p', subtitleText))
    head.append(headCopy)

    if (items.length > 0) {
      const focusBtn = el(
        'button',
        focusFlaggedOnly ? 'Flagged only' : 'Filter: Flagged only',
        'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm vf-sec-btn-focus',
      ) as HTMLButtonElement
      focusBtn.type = 'button'
      focusBtn.setAttribute('aria-pressed', focusFlaggedOnly ? 'true' : 'false')
      focusBtn.setAttribute('aria-label', 'Toggle Focus Mode between Flagged Only and All packages')
      focusBtn.dataset.action = 'toggle-focus-mode'
      focusBtn.dataset.focusKey = 'sc-focus-mode'
      focusBtn.addEventListener(
        'click',
        () => {
          focusFlaggedOnly = !focusFlaggedOnly
          statusMessage = focusFlaggedOnly
            ? 'Focus Mode enabled: showing flagged supply chain risks only.'
            : 'Focus Mode disabled: showing all tracked packages.'
          errorMessage = null
          render()
        },
        { signal: rSignal },
      )
      head.append(focusBtn)
    }

    panel.append(head)

    if (visibleItems.length === 0) {
      const empty = el('div', undefined, 'vf-sec-empty')
      if (focusFlaggedOnly && items.length > 0) {
        empty.dataset.emptyState = 'filtered-empty'
        empty.append(
          el(
            'span',
            'No flagged packages detected. All tracked dependencies currently pass vulnerability & malware checks.',
          ),
        )
        const showAllBtn = el(
          'button',
          'Show All Packages',
          'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm',
        ) as HTMLButtonElement
        showAllBtn.type = 'button'
        showAllBtn.dataset.action = 'exit-focus-mode'
        showAllBtn.dataset.focusKey = 'sc-empty-exit-focus'
        showAllBtn.dataset.focusFallback = 'sc-focus-mode,supply-chain-heading'
        showAllBtn.addEventListener(
          'click',
          () => {
            focusFlaggedOnly = false
            statusMessage = 'Focus Mode disabled: showing all tracked packages.'
            render()
          },
          { signal: rSignal },
        )
        empty.append(showAllBtn)
      } else {
        empty.dataset.emptyState = 'list-empty'
        empty.append(
          el(
            'span',
            'No packages tracked yet. Use "+ Track Package" above to run an instant vulnerability & malware check.',
          ),
        )
      }
      panel.append(empty)
      return panel
    }

    const wrap = el('div', undefined, 'vf-ds-table-wrap vf-sec-table-wrap')
    const table = el('table', undefined, 'vf-ds-table vf-sec-table')
    table.dataset.role = 'sc-table'

    const thead = el('thead')
    const headRow = el('tr')
    for (const label of ['Package & Version', 'Ecosystem', 'Repository', 'Status / Advisories', 'Actions']) {
      const th = el('th', label)
      th.setAttribute('scope', 'col')
      headRow.append(th)
    }
    thead.append(headRow)

    const tbody = el('tbody')
    for (const item of visibleItems) {
      const row = el('tr')
      row.dataset.itemId = item.id
      row.dataset.status = item.status
      row.dataset.ecosystem = item.ecosystem

      // Package & Version + checked timestamp
      const pkgTd = el('td')
      const pkgCell = el('div', undefined, 'vf-sec-pkg-cell')
      pkgCell.append(el('code', `${item.package_name}@${item.version}`, 'vf-sec-code'))
      const timeEl = el('time', `Checked ${formatDate(item.checked_at)}`, 'vf-sec-time')
      timeEl.setAttribute('datetime', item.checked_at)
      pkgCell.append(timeEl)
      pkgTd.append(pkgCell)

      // Ecosystem
      const ecoTd = el('td')
      ecoTd.append(el('span', item.ecosystem, 'vf-sec-pill vf-sec-eco-pill'))

      // Repository
      const repoTd = el('td')
      repoTd.append(el('code', item.repository, 'vf-sec-code vf-sec-code-repo'))

      // Status / Advisories + summary
      const statusTd = el('td')
      const statusCell = el('div', undefined, 'vf-sec-summary-cell')
      const statusBadges = el('div', undefined, 'vf-sec-badges')
      if (item.status === 'flagged') {
        statusBadges.append(el('span', 'Flagged', 'vf-sec-pill vf-sec-status-flagged'))
        if (item.severity !== 'none') {
          statusBadges.append(buildDsSeverityMeter(item.severity))
        }
        if (item.advisory_id) {
          statusBadges.append(el('span', item.advisory_id, 'vf-sec-pill vf-sec-advisory-pill'))
        }
      } else {
        statusBadges.append(el('span', 'Clean', 'vf-sec-pill vf-sec-status-clean'))
      }
      statusCell.append(
        statusBadges,
        el(
          'span',
          item.summary
            ? truncateWithEllipsis(item.summary, 240)
            : item.status === 'clean'
              ? 'No known advisories or malicious indicators detected.'
              : 'Flagged for security review.',
          'vf-sec-summary-text',
        ),
      )
      statusTd.append(statusCell)

      // Actions
      const actionsTd = el('td', undefined, 'vf-sec-actions-cell')
      const isDeleting = deletingIds.has(item.id)
      const removeBtn = el(
        'button',
        isDeleting ? 'Removing…' : 'Remove',
        'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm vf-sec-btn-danger',
      ) as HTMLButtonElement
      removeBtn.type = 'button'
      removeBtn.disabled = isDeleting
      removeBtn.dataset.action = 'delete-supply-chain-item'
      removeBtn.dataset.itemId = item.id
      removeBtn.dataset.focusKey = `sc-delete-${item.id}`
      removeBtn.dataset.focusFallback = 'sc-table-panel,supply-chain-heading'
      removeBtn.setAttribute(
        'aria-label',
        `Remove package ${item.package_name}@${item.version} from ${item.repository}`,
      )
      removeBtn.addEventListener(
        'click',
        () => {
          void handleDeleteSupplyChainItem(item)
        },
        { signal: rSignal },
      )
      actionsTd.append(removeBtn)

      row.append(pkgTd, ecoTd, repoTd, statusTd, actionsTd)
      tbody.append(row)
    }

    table.append(thead, tbody)
    wrap.append(table)
    panel.append(wrap)
    return panel
  }

  function render(): void {
    if (signal.aborted) return
    const focusSnapshot = captureActiveFocus(container)
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, focusFlaggedOnly ? 'vf-sec-root is-focus-mode' : 'vf-sec-root')
    root.dataset.page = 'supply-chain'
    root.dataset.focusMode = focusFlaggedOnly ? 'true' : 'false'

    root.append(buildHeader(rSignal))

    if (loading && !loaded) {
      const loadingPanel = el('section', undefined, 'vf-sec-panel')
      loadingPanel.dataset.state = 'loading'
      loadingPanel.setAttribute('aria-busy', 'true')
      const head = el('div', undefined, 'vf-sec-panel-head')
      const copy = el('div')
      copy.append(
        el('h2', 'Loading supply chain inventory…'),
        el('p', 'Fetching tracked dependencies, advisory findings, and verification status.'),
      )
      head.append(copy)
      loadingPanel.append(head)
      root.append(loadingPanel)
      mountedRoot = root
      container.replaceChildren(root)
      restoreActiveFocus(root, focusSnapshot)
      return
    }

    if (loadError && !loaded) {
      const errorPanel = el('section', undefined, 'vf-sec-panel')
      errorPanel.dataset.state = 'error'
      const head = el('div', undefined, 'vf-sec-panel-head')
      const copy = el('div')
      const errHeading = el('h2', 'Unable to load supply chain inventory')
      const errMsg = el('p', loadError)
      errMsg.setAttribute('role', 'alert')
      errMsg.setAttribute('aria-live', 'assertive')
      copy.append(errHeading, errMsg)
      const retryBtn = el(
        'button',
        'Try again',
        'vf-ds-btn vf-ds-btn-primary vf-sec-btn vf-sec-btn-primary',
      ) as HTMLButtonElement
      retryBtn.type = 'button'
      retryBtn.dataset.action = 'retry-load'
      retryBtn.dataset.focusKey = 'sc-retry'
      retryBtn.addEventListener(
        'click',
        () => {
          void loadSupplyChain()
        },
        { signal: rSignal },
      )
      head.append(copy, retryBtn)
      errorPanel.append(head)
      root.append(errorPanel)
      mountedRoot = root
      container.replaceChildren(root)
      restoreActiveFocus(root, focusSnapshot)
      return
    }

    if (items.length > 0 || summary.total_packages > 0) {
      root.append(buildKpiGrid())
    }
    root.append(buildLiveRegion('error', errorMessage, 'sc-error-banner'))
    root.append(buildLiveRegion('status', statusMessage, 'sc-status-banner'))

    if (focusFlaggedOnly) {
      const focusBar = el('div', undefined, 'vf-sec-focus-bar')
      focusBar.dataset.role = 'sc-focus-bar'
      const flaggedCount = items.filter((item) => item.status === 'flagged').length
      const cleanHidden = Math.max(0, items.length - flaggedCount)
      focusBar.append(
        el(
          'span',
          `Focus Mode active: showing ${flaggedCount} flagged package${flaggedCount === 1 ? '' : 's'} (${cleanHidden} clean hidden).`,
        ),
      )
      const exitBtn = el(
        'button',
        'Show All Packages',
        'vf-ds-btn vf-ds-btn-outline vf-sec-btn vf-sec-btn-sm',
      ) as HTMLButtonElement
      exitBtn.type = 'button'
      exitBtn.dataset.action = 'exit-focus-mode'
      exitBtn.dataset.focusKey = 'sc-exit-focus'
      exitBtn.dataset.focusFallback = 'sc-focus-mode,supply-chain-heading'
      exitBtn.addEventListener(
        'click',
        () => {
          focusFlaggedOnly = false
          statusMessage = 'Focus Mode disabled: showing all tracked packages.'
          render()
        },
        { signal: rSignal },
      )
      focusBar.append(exitBtn)
      root.append(focusBar)
    }

    root.append(buildCheckPackagePanel(rSignal))
    root.append(buildPackageTablePanel(rSignal))

    mountedRoot = root
    container.replaceChildren(root)
    restoreActiveFocus(root, focusSnapshot)
  }

  async function loadSupplyChain(): Promise<void> {
    if (signal.aborted) return
    const requestEpoch = ++loadEpoch
    inFlightLoadEpoch = requestEpoch
    loadError = null
    loading = true
    render()

    try {
      const raw = await requestSecurityJson(
        fetchImpl,
        '/v1/me/security/supply-chain',
        { method: 'GET', signal },
        'Could not load supply chain inventory right now.',
      )
      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
        }
        return
      }
      const payload = parseSupplyChainPayload(raw)
      inFlightLoadEpoch = null
      loading = false
      items = [...payload.items]
      summary = payload.summary
      loaded = true
      loadError = null
      errorMessage = null
      render()
    } catch (error) {
      if (signal.aborted) return
      if (requestEpoch !== loadEpoch) {
        if (inFlightLoadEpoch === null) {
          loading = false
        }
        return
      }
      inFlightLoadEpoch = null
      loading = false
      const message =
        error instanceof SecurityIntelApiError
          ? error.message
          : 'Could not load supply chain inventory right now.'
      if (!loaded) {
        loadError = message
      } else {
        errorMessage = message
      }
      render()
    } finally {
      if (inFlightLoadEpoch === requestEpoch) {
        inFlightLoadEpoch = null
        loading = false
      }
    }
  }

  async function handleCheckPackage(): Promise<void> {
    if (signal.aborted || checking) return

    const packageName = draft.package_name.trim()
    const version = draft.version.trim()
    const repository = draft.repository.trim()

    if (!packageName) {
      formError = 'Please enter a package name to check.'
      render()
      return
    }
    if (!version) {
      formError = 'Please enter a package version (e.g. 4.17.20).'
      render()
      return
    }
    if (!repository) {
      formError = 'Please enter a repository (e.g. org/repo).'
      render()
      return
    }

    checking = true
    formError = null
    errorMessage = null
    render()

    const payload: CreateSupplyChainInput = {
      ecosystem: draft.ecosystem,
      package_name: packageName,
      version,
      repository,
    }

    try {
      const raw = await requestSecurityJson(
        fetchImpl,
        '/v1/me/security/supply-chain',
        { method: 'POST', body: payload, signal },
        'Could not check package right now.',
      )
      if (signal.aborted) return
      if (!isRecord(raw)) {
        throw new SecurityIntelApiError('Invalid package check response from server.', 502)
      }
      const created = parseSupplyChainItem(raw.item)
      if (!created) {
        throw new SecurityIntelApiError('Invalid package check response from server.', 502)
      }

      supersedeActiveLoads()
      items = [created, ...items.filter((existing) => existing.id !== created.id)]
      summary = computeSupplyChainSummary(items, created.checked_at)
      loaded = true
      checking = false
      formError = null
      isCheckFormOpen = false
      draft = createInitialSupplyChainDraft()
      statusMessage =
        created.status === 'flagged'
          ? `Flagged ${created.package_name}@${created.version}${created.advisory_id ? ` (${created.advisory_id})` : ''}.`
          : `Verified ${created.package_name}@${created.version} clean.`
      errorMessage = null
      render()
    } catch (error) {
      if (signal.aborted) return
      checking = false
      formError =
        error instanceof SecurityIntelApiError
          ? error.message
          : 'Could not check package right now.'
      render()
    }
  }

  async function handleDeleteSupplyChainItem(item: SupplyChainItem): Promise<void> {
    if (signal.aborted || deletingIds.has(item.id)) return
    deletingIds.add(item.id)
    errorMessage = null
    render()

    try {
      const raw = await requestSecurityJson(
        fetchImpl,
        `/v1/me/security/supply-chain/${encodeURIComponent(item.id)}`,
        { method: 'DELETE', signal },
        'Could not remove tracked package right now.',
      )
      if (signal.aborted) return
      if (!isRecord(raw) || raw.deleted !== true) {
        throw new SecurityIntelApiError('Invalid delete confirmation from server.', 502)
      }

      supersedeActiveLoads()
      deletingIds.delete(item.id)
      items = items.filter((existing) => existing.id !== item.id)
      summary = computeSupplyChainSummary(items, summary.last_checked_at)
      statusMessage = `Removed ${item.package_name}@${item.version} from ${item.repository}.`
      errorMessage = null
      render()
    } catch (error) {
      if (signal.aborted) return
      deletingIds.delete(item.id)
      errorMessage =
        error instanceof SecurityIntelApiError
          ? error.message
          : 'Could not remove tracked package right now.'
      render()
    }
  }

  void loadSupplyChain()

  return () => {
    options.signal?.removeEventListener('abort', onExternalAbort)
    mountController.abort()
    renderController?.abort()
    if (
      mountedRoot &&
      (typeof container.contains !== 'function' || container.contains(mountedRoot))
    ) {
      container.replaceChildren()
    }
    mountedRoot = null
  }
}
