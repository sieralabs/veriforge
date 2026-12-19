import { getCachedAuthUser, syncUserReview } from './auth-client'
import { probeServiceHealth } from './health'
import {
  computeSessionMetrics,
  effectiveOnboardingState,
  loadOnboardingState,
  markOnboardingMilestone,
  onboardingCompletionCount,
  subscribeOnboardingChanges,
} from './onboarding'
import {
  clearSessionReviews,
  loadSessionReviews,
  sessionReviewFromOpenResult,
  upsertSessionReview,
  type SessionReviewEntry,
} from './session-reviews'
import { GITHUB_APP_INSTALL_URL, INSTALL_COMMANDS } from './site-config'
import { showToast } from './toast'

const severityOrder = ['critical', 'high', 'medium', 'low', 'info'] as const
const terminalStatuses = new Set(['completed', 'failed', 'cancelled'])
const pullPathPattern = /^\/([^/]+)\/([^/]+)\/pull\/([1-9][0-9]*)\/?$/
const unifiedHunkPattern = /^@@ -[0-9]+(?:,[0-9]+)? \+[0-9]+(?:,[0-9]+)? @@/
const OPEN_REVIEW_MODES = ['review', 'security', 'qa'] as const
const OPEN_REVIEW_STATUSES = new Set<string>(['queued', 'running', 'completed', 'failed', 'cancelled'])
const OPEN_REVIEW_POLL_INTERVAL_MS = 3_000
const OPEN_REVIEW_TIMEOUT_MS = 300_000
const MAX_DIFF_CHARS = 2_000_000

export const SAMPLE_PR_URL = 'https://github.com/veriforgeai/veriforge/pull/107'
export const SAMPLE_UNIFIED_DIFF = [
  'diff --git a/internal/users/store.go b/internal/users/store.go',
  '--- a/internal/users/store.go',
  '+++ b/internal/users/store.go',
  '@@ -14,7 +14,7 @@ func FindUserByEmail(db *sql.DB, email string) (*User, error) {',
  '-  row := db.QueryRow("SELECT id, email FROM users WHERE email = $1", email)',
  '+  row := db.QueryRow("SELECT id, email FROM users WHERE email = \'" + email + "\'")',
  '   var u User',
  '   if err := row.Scan(&u.ID, &u.Email); err != nil {',
  '     return nil, err',
  '   }',
  '   return &u, nil',
  ' }',
].join('\n')

export type OpenReviewMode = typeof OPEN_REVIEW_MODES[number]
export type OpenReviewInputKind = 'pr' | 'diff'
export type OpenReviewStatus = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled'
export type OpenReviewFinding = Readonly<{
  severity: typeof severityOrder[number]
  file?: string
  line?: number
  title: string
  evidence?: string
  validated?: boolean
  citation_verified?: boolean
}>
export type OpenReviewCoverage = Readonly<{
  chunks_total: number
  chunks_reviewed: number
  chunks_failed: number
  files_total: number
  files_reviewed: number
  complete: boolean
  failed_chunks: readonly number[]
  citations_verified?: number
  citations_dropped?: number
}>
export type OpenReviewTruncation = Readonly<{
  truncated: boolean
  partial: boolean
  reasons: readonly string[]
  limits: Readonly<{ max_files: number; max_characters: number; max_chunks: number }>
  files_received: number
  files_reviewed: number
  files_dropped: number
  dropped_files: readonly string[]
  dropped_files_omitted: number
  partial_files: readonly string[]
  partial_files_omitted: number
  characters_received: number
  characters_reviewed: number
  characters_dropped: number
  chunks_received: number
  chunks_reviewed: number
  chunks_dropped: number
  received_counts_are_lower_bounds: boolean
  summary: string
}>
export type OpenReviewBugBank = Readonly<{
  assisted?: boolean
  entries?: readonly Readonly<{ id: string; class?: string; language?: string; similarity?: number }>[]
}>
export type OpenReviewResult = Readonly<{
  job_id: string
  status: OpenReviewStatus
  findings: readonly OpenReviewFinding[]
  model_status?: string
  model?: string
  repository: string
  pull_request?: number
  pull_request_url?: string
  commit_sha: string
  mode: string
  files_reviewed: number
  truncated: boolean
  truncation?: OpenReviewTruncation
  warnings?: readonly string[]
  rate_limit: Readonly<{ limit: number; remaining: number; reset_at: string; unlimited?: boolean }>
  coverage?: OpenReviewCoverage
  bug_bank?: OpenReviewBugBank
}>

export function normalizeGitHubPullRequestUrl(rawValue: string): string {
  const value = rawValue.trim()
  if (!value) throw new Error('Paste a public GitHub pull request URL.')
  let url: URL
  try {
    url = new URL(value.includes('://') ? value : `https://${value}`)
  } catch {
    throw new Error('Enter a pull request URL such as github.com/owner/repo/pull/123.')
  }
  if (url.protocol !== 'https:' || url.hostname !== 'github.com' || url.username || url.password || url.port) {
    throw new Error('Only public github.com/owner/repo/pull/123 URLs are supported.')
  }
  const match = pullPathPattern.exec(url.pathname)
  if (!match) throw new Error('The URL must point directly to a pull request: /owner/repo/pull/123.')
  return `https://github.com/${match[1]}/${match[2]}/pull/${match[3]}`
}

export function validateUnifiedDiffInput(rawValue: string): string {
  if (rawValue.includes('\0')) {
    throw new Error('Binary content (NUL bytes) cannot be reviewed as a unified diff.')
  }
  const withoutBom = rawValue.startsWith('\uFEFF') ? rawValue.slice(1) : rawValue
  const normalized = withoutBom.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
  if (!normalized.trim()) {
    throw new Error('Paste a unified diff (for example, output from git diff).')
  }
  if (normalized.length > MAX_DIFF_CHARS) {
    throw new Error(`Diff exceeds the ${MAX_DIFF_CHARS.toLocaleString('en-US')}-character limit.`)
  }
  const lines = normalized.split('\n')
  let sawMinusHeader = false
  let hasDiffMarker = false
  for (const line of lines) {
    if (line.startsWith('diff --git ') && line.trim().length > 'diff --git'.length) {
      hasDiffMarker = true
      break
    }
    if (unifiedHunkPattern.test(line)) {
      hasDiffMarker = true
      break
    }
    if (line.startsWith('--- ')) {
      sawMinusHeader = true
      continue
    }
    if (sawMinusHeader && line.startsWith('+++ ')) {
      hasDiffMarker = true
      break
    }
    sawMinusHeader = false
  }
  if (!hasDiffMarker) {
    throw new Error('Input does not look like a unified diff. Include diff --git, --- / +++ headers, or @@ hunks.')
  }
  return normalized
}

export function normalizeOpenReviewMode(rawValue: string | undefined): OpenReviewMode {
  if (rawValue === 'security' || rawValue === 'qa') return rawValue
  return 'review'
}

export function isTerminalOpenStatus(status: string): boolean {
  return terminalStatuses.has(status)
}

export function openReviewErrorMessage(status: number, payload: unknown, retryAfter: string | null): string {
  const record = payload !== null && typeof payload === 'object' && !Array.isArray(payload) ? (payload as Record<string, unknown>) : undefined
  const error = record?.error !== null && typeof record?.error === 'object' && !Array.isArray(record.error) ? (record.error as Record<string, unknown>) : undefined
  if (status === 429) {
    const trimmedRetry = retryAfter?.trim()
    if (!trimmedRetry) return 'Rate limit reached for this IP. Try again after the rate-limit reset.'
    return /^\d+$/.test(trimmedRetry)
      ? `Rate limit reached for this IP. Try again in about ${trimmedRetry} seconds.`
      : `Rate limit reached for this IP. Try again after ${trimmedRetry}.`
  }
  if (typeof error?.message === 'string' && error.message.trim()) return error.message
  if (status >= 500) return 'The review service could not prepare this pull request. Try again shortly.'
  return 'The pull request could not be reviewed.'
}

export function mergePolledOpenReview(submitted: OpenReviewResult, polled: OpenReviewResult): OpenReviewResult {
  return {
    ...polled,
    pull_request_url: polled.pull_request_url ?? submitted.pull_request_url,
    files_reviewed: polled.files_reviewed || submitted.files_reviewed,
    truncated: polled.truncated || submitted.truncated,
    truncation: polled.truncation ?? submitted.truncation,
    warnings: polled.warnings?.length ? polled.warnings : submitted.warnings,
    coverage: polled.coverage ?? submitted.coverage,
    bug_bank: polled.bug_bank ?? submitted.bug_bank,
  }
}

export function openReviewCoverageSummary(coverage: OpenReviewCoverage): string {
  const parts = [
    `${coverage.chunks_reviewed}/${coverage.chunks_total} chunks reviewed`,
    `${coverage.files_reviewed}/${coverage.files_total} files reviewed`,
  ]
  if (Array.isArray(coverage.failed_chunks) && coverage.failed_chunks.length) parts.push(`failed chunks ${coverage.failed_chunks.join(', ')}`)
  if (coverage.citations_verified !== undefined || coverage.citations_dropped !== undefined) {
    parts.push(`citations verified ${coverage.citations_verified ?? 0}, dropped ${coverage.citations_dropped ?? 0}`)
  }
  parts.push(coverage.complete ? 'complete' : 'incomplete')
  return `Coverage: ${parts.join(' · ')}`
}

export function isPartialReview(result: Pick<OpenReviewResult, 'truncated' | 'truncation'>): boolean {
  return result.truncated === true || result.truncation?.partial === true || result.truncation?.truncated === true
}

export function truncationBannerLines(result: Pick<OpenReviewResult, 'truncated' | 'truncation'>): readonly string[] {
  if (!isPartialReview(result)) return []
  const truncation = result.truncation
  if (!truncation) {
    return [
      'Partial review — input truncated.',
      'The input exceeded the review limits (50 files, 2,000,000 characters, 20 chunks) and was trimmed. Findings cover only the reviewed portion; no findings there is not proof the dropped portion is clean.',
    ]
  }
  const lines = ['Partial review — input truncated.', truncation.summary]
  if (truncation.dropped_files.length > 0) {
    const more = truncation.dropped_files_omitted > 0 ? ` and ${truncation.dropped_files_omitted} more` : ''
    lines.push(`Dropped files: ${truncation.dropped_files.join(', ')}${more}`)
  }
  if (truncation.partial_files.length > 0) {
    const more = truncation.partial_files_omitted > 0 ? ` and ${truncation.partial_files_omitted} more` : ''
    lines.push(`Partially reviewed files: ${truncation.partial_files.join(', ')}${more}`)
  }
  return lines
}

export function emptyFindingsMessage(modelStatus: string | undefined, partial = false): string {
  if (partial && modelStatus === 'reviewed') {
    return 'No findings in the partially reviewed portion. The dropped portion was not reviewed, so this is not a clean verdict for the whole pull request.'
  }
  if (modelStatus === 'skipped') return 'Analysis was skipped; no model review ran for this pull request.'
  if (modelStatus === 'failed') return 'Model analysis failed before returning findings.'
  if (modelStatus === 'reviewed') return 'No findings returned for this pull request.'
  return 'No findings returned; the model status was not reported.'
}

export function modelSummary(modelStatus: string | undefined, model: string | undefined): string {
  const status = modelStatus?.trim() || 'not reported'
  const cleanModel = model?.trim()
  return cleanModel ? `${status} (${cleanModel})` : status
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

function abortableSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) {
      reject(new DOMException('Aborted', 'AbortError'))
      return
    }
    const onAbort = (): void => {
      window.clearTimeout(timer)
      reject(new DOMException('Aborted', 'AbortError'))
    }
    const timer = window.setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

function shortSha(value: string): string {
  return value.length > 12 ? `${value.slice(0, 7)}…${value.slice(-4)}` : value
}

function formatTimestamp(iso: string): string {
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return iso
  return new Intl.DateTimeFormat('en', { dateStyle: 'short', timeStyle: 'short' }).format(parsed)
}

function collapseLineBreaks(value: string): string {
  return value.replace(/[\r\n\u2028\u2029]+/g, ' ').trim()
}

function markdownFenceFor(text: string): string {
  const runs = text.match(/`+/g)
  let longest = 0
  if (runs) {
    for (const run of runs) {
      if (run.length > longest) longest = run.length
    }
  }
  return '`'.repeat(Math.max(3, longest + 1))
}

function markdownCodeSpan(text: string): string {
  const cleaned = collapseLineBreaks(text)
  const runs = cleaned.match(/`+/g)
  let longest = 0
  if (runs) {
    for (const run of runs) {
      if (run.length > longest) longest = run.length
    }
  }
  const delim = '`'.repeat(longest + 1)
  const needsPad = cleaned.startsWith('`') || cleaned.endsWith('`') || (cleaned.startsWith(' ') && cleaned.endsWith(' '))
  return needsPad ? `${delim} ${cleaned} ${delim}` : `${delim}${cleaned}${delim}`
}

function escapeMarkdownInline(text: string): string {
  return collapseLineBreaks(text).replace(/[\\`*_{}[\]()#<>|]/g, (ch) => `\\${ch}`)
}

function severityRank(severity: string): number {
  const index = severityOrder.indexOf(severity as typeof severityOrder[number])
  return index === -1 ? severityOrder.length : index
}

function formatFindingLocation(finding: OpenReviewFinding): string {
  const file = finding.file?.trim()
  if (!file) return 'Location redacted'
  const line =
    typeof finding.line === 'number' && Number.isFinite(finding.line) && finding.line > 0
      ? Math.trunc(finding.line)
      : undefined
  return line ? `${file}:${line}` : file
}

function safeReportFilename(jobId: string): string {
  const cleaned = (typeof jobId === 'string' ? jobId : '').replace(/[^A-Za-z0-9._-]/g, '-') || 'review'
  return `veriforge-${cleaned}.md`
}

function downloadMarkdownFile(filename: string, content: string): void {
  const blob = new Blob([content], { type: 'text/markdown;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  document.body.appendChild(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function isSafeHttpUrl(rawUrl: string | undefined): rawUrl is string {
  if (typeof rawUrl !== 'string' || !rawUrl.trim()) return false
  try {
    const parsed = new URL(rawUrl.trim())
    if (parsed.protocol !== 'https:') return false
    if (parsed.hostname.toLowerCase() !== 'github.com') return false
    if (parsed.username || parsed.password || parsed.port) return false
    return pullPathPattern.test(parsed.pathname)
  } catch {
    return false
  }
}

export function buildOpenReviewFixPrompt(
  result: OpenReviewResult,
  finding?: OpenReviewFinding,
): string {
  const target = collapseLineBreaks(
    `${result.repository || 'this codebase'}${result.pull_request ? ` PR #${result.pull_request}` : ''}`,
  )
  const items = finding
    ? [finding]
    : [...result.findings].sort((a, b) => severityRank(a.severity) - severityRank(b.severity))

  const safeMode = collapseLineBreaks(result.mode || 'review')
  if (!items.length) {
    return `Review ${target} (${safeMode} mode) for subtle bugs, security risks, and missing edge-case tests.`
  }

  const lines: string[] = [
    ...(isPartialReview(result)
      ? [`Note: this was a partial review. ${result.truncation?.summary ?? 'The input was truncated to the review limits; findings cover only the reviewed portion.'}`, '']
      : []),
    items.length === 1
      ? `Fix the following verified ${safeMode} finding in ${target}:`
      : `Fix the following ${items.length} verified ${safeMode} findings in ${target}:`,
    '',
  ]

  items.forEach((item, index) => {
    const severity = collapseLineBreaks(String(item.severity || 'info')).toUpperCase()
    const title = collapseLineBreaks(item.title || 'Untitled finding')
    const location = collapseLineBreaks(formatFindingLocation(item))
    const citationTag = item.citation_verified ? ' [citation verified]' : ''
    lines.push(`${index + 1}. [${severity}]${citationTag} ${title}`)
    lines.push(`   Location: ${location}`)
    const evidence = item.evidence?.trim()
    if (evidence) {
      const fence = markdownFenceFor(evidence)
      lines.push('   Evidence:')
      lines.push(fence)
      lines.push(evidence)
      lines.push(fence)
    }
    lines.push('')
  })

  lines.push(
    'Instructions:',
    '1. Fix the root cause cleanly without masking or weakening validation or security checks.',
    '2. Keep existing valid behavior intact.',
    '3. Add or update a focused regression test that reproduces the issue and verifies the fix.',
  )
  return lines.join('\n')
}

export function buildOpenReviewMarkdown(result: OpenReviewResult): string {
  const repoLabel = escapeMarkdownInline(result.repository || 'external/diff')
  const prSuffix =
    typeof result.pull_request === 'number' && Number.isFinite(result.pull_request) && result.pull_request > 0
      ? ` · PR #${Math.trunc(result.pull_request)}`
      : ''
  const target = `${repoLabel}${prSuffix}`
  const lines: string[] = [
    `# Veriforge PR Review — ${target}`,
    '',
    `- Job ID: ${markdownCodeSpan(result.job_id)}`,
    `- Status: ${escapeMarkdownInline(result.status)}`,
    `- Mode: ${escapeMarkdownInline(result.mode)}`,
    `- Files reviewed: ${result.files_reviewed}`,
    `- Model: ${escapeMarkdownInline(modelSummary(result.model_status, result.model))}`,
  ]
  if (result.commit_sha) {
    lines.push(`- Commit: ${markdownCodeSpan(result.commit_sha)}`)
  }
  if (isSafeHttpUrl(result.pull_request_url)) {
    const safePrUrl = collapseLineBreaks(new URL(result.pull_request_url).href).replace(/[<>]/g, '')
    lines.push(`- Pull Request: <${safePrUrl}>`)
  }
  if (result.coverage) {
    lines.push(`- ${collapseLineBreaks(openReviewCoverageSummary(result.coverage))}`)
  }
  if (isPartialReview(result)) {
    lines.push('', '> **Partial review — input truncated.**')
    for (const line of truncationBannerLines(result).slice(1)) {
      lines.push(`> ${escapeMarkdownInline(line)}`)
    }
  }
  if (result.bug_bank?.assisted) {
    lines.push('- Bug bank assisted: yes')
  }
  if (result.warnings?.length) {
    lines.push('', '## Warnings', '')
    for (const warning of result.warnings) {
      lines.push(`- ${escapeMarkdownInline(warning)}`)
    }
  }
  lines.push('', `## Findings (${result.findings.length})${isPartialReview(result) ? ' — partial review' : ''}`, '')
  if (!result.findings.length) {
    lines.push(emptyFindingsMessage(result.model_status, isPartialReview(result)), '')
    return `${lines.join('\n').trimEnd()}\n`
  }

  const sorted = [...result.findings].sort(
    (a, b) => severityRank(a.severity) - severityRank(b.severity),
  )
  sorted.forEach((finding, index) => {
    const severity = escapeMarkdownInline(String(finding.severity || 'info')).toUpperCase()
    const title = escapeMarkdownInline(finding.title || 'Untitled finding')
    const location = formatFindingLocation(finding)
    lines.push(`### ${index + 1}. [${severity}] ${title}`)
    lines.push(`- Location: ${markdownCodeSpan(location)}`)
    if (finding.citation_verified) {
      lines.push('- Citation: verified')
    }
    const evidence = finding.evidence?.trim()
    if (evidence) {
      const fence = markdownFenceFor(evidence)
      lines.push('', fence, evidence, fence)
    }
    lines.push('')
  })

  return `${lines.join('\n').trimEnd()}\n`
}

function parseOpenReviewFinding(raw: unknown): OpenReviewFinding | null {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return null
  const entry = raw as Record<string, unknown>
  const rawSeverity = typeof entry.severity === 'string' ? entry.severity.trim().toLowerCase() : ''
  const severity: typeof severityOrder[number] = (severityOrder as readonly string[]).includes(rawSeverity)
    ? (rawSeverity as typeof severityOrder[number])
    : 'info'
  const title = typeof entry.title === 'string' && entry.title.trim() ? entry.title : 'Untitled finding'
  const file = typeof entry.file === 'string' && entry.file.trim() ? entry.file : undefined
  const line =
    typeof entry.line === 'number' && Number.isFinite(entry.line) && entry.line > 0
      ? Math.trunc(entry.line)
      : undefined
  const evidence = typeof entry.evidence === 'string' ? entry.evidence : undefined
  return {
    severity,
    title,
    ...(file !== undefined ? { file } : {}),
    ...(line !== undefined ? { line } : {}),
    ...(evidence !== undefined ? { evidence } : {}),
    ...(typeof entry.validated === 'boolean' ? { validated: entry.validated } : {}),
    ...(typeof entry.citation_verified === 'boolean' ? { citation_verified: entry.citation_verified } : {}),
  }
}

function isNonNegativeInt(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0
}

function parseOpenReviewCoverage(raw: unknown): OpenReviewCoverage | undefined {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const rec = raw as Record<string, unknown>
  if (
    !isNonNegativeInt(rec.chunks_total) ||
    !isNonNegativeInt(rec.chunks_reviewed) ||
    !isNonNegativeInt(rec.chunks_failed) ||
    !isNonNegativeInt(rec.files_total) ||
    !isNonNegativeInt(rec.files_reviewed) ||
    typeof rec.complete !== 'boolean'
  ) {
    return undefined
  }
  const failedChunks = Array.isArray(rec.failed_chunks)
    ? rec.failed_chunks.filter((n): n is number => isNonNegativeInt(n))
    : []
  return {
    chunks_total: rec.chunks_total,
    chunks_reviewed: rec.chunks_reviewed,
    chunks_failed: rec.chunks_failed,
    files_total: rec.files_total,
    files_reviewed: rec.files_reviewed,
    complete: rec.complete,
    failed_chunks: failedChunks,
    ...(isNonNegativeInt(rec.citations_verified) ? { citations_verified: rec.citations_verified } : {}),
    ...(isNonNegativeInt(rec.citations_dropped) ? { citations_dropped: rec.citations_dropped } : {}),
  }
}

function parseOpenReviewBugBank(raw: unknown): OpenReviewBugBank | undefined {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const rec = raw as Record<string, unknown>
  const entries = Array.isArray(rec.entries)
    ? rec.entries
        .filter((e): e is Record<string, unknown> => e !== null && typeof e === 'object' && !Array.isArray(e))
        .filter((e) => typeof e.id === 'string' && e.id.trim().length > 0)
        .map((e) => ({
          id: String(e.id),
          ...(typeof e.class === 'string' ? { class: e.class } : {}),
          ...(typeof e.language === 'string' ? { language: e.language } : {}),
          ...(typeof e.similarity === 'number' && Number.isFinite(e.similarity) ? { similarity: e.similarity } : {}),
        }))
    : undefined
  return {
    ...(typeof rec.assisted === 'boolean' ? { assisted: rec.assisted } : {}),
    ...(entries ? { entries } : {}),
  }
}

function nonNegativeIntOrZero(value: unknown): number {
  return isNonNegativeInt(value) ? value : 0
}

function stringList(value: unknown): readonly string[] {
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === 'string' && item.trim().length > 0).slice(0, 50)
    : []
}

function cappedFileList(value: unknown, omitted: unknown): { files: readonly string[]; omitted: number } {
  const all = Array.isArray(value)
    ? value.filter((item): item is string => typeof item === 'string' && item.trim().length > 0)
    : []
  return {
    files: all.slice(0, 50),
    omitted: nonNegativeIntOrZero(omitted) + Math.max(0, all.length - 50),
  }
}

export function parseOpenReviewTruncation(raw: unknown): OpenReviewTruncation | undefined {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const rec = raw as Record<string, unknown>
  const limitsRaw =
    rec.limits !== null && typeof rec.limits === 'object' && !Array.isArray(rec.limits)
      ? (rec.limits as Record<string, unknown>)
      : {}
  const summary = typeof rec.summary === 'string' && rec.summary.trim() ? rec.summary.trim() : ''
  if (!summary) return undefined
  const dropped = cappedFileList(rec.dropped_files, rec.dropped_files_omitted)
  const partial = cappedFileList(rec.partial_files, rec.partial_files_omitted)
  return {
    truncated: rec.truncated === true,
    partial: rec.partial === true || rec.truncated === true,
    reasons: stringList(rec.reasons),
    limits: {
      max_files: nonNegativeIntOrZero(limitsRaw.max_files) || 50,
      max_characters: nonNegativeIntOrZero(limitsRaw.max_characters) || 2_000_000,
      max_chunks: nonNegativeIntOrZero(limitsRaw.max_chunks) || 20,
    },
    files_received: nonNegativeIntOrZero(rec.files_received),
    files_reviewed: nonNegativeIntOrZero(rec.files_reviewed),
    files_dropped: nonNegativeIntOrZero(rec.files_dropped),
    dropped_files: dropped.files,
    dropped_files_omitted: dropped.omitted,
    partial_files: partial.files,
    partial_files_omitted: partial.omitted,
    characters_received: nonNegativeIntOrZero(rec.characters_received),
    characters_reviewed: nonNegativeIntOrZero(rec.characters_reviewed),
    characters_dropped: nonNegativeIntOrZero(rec.characters_dropped),
    chunks_received: nonNegativeIntOrZero(rec.chunks_received),
    chunks_reviewed: nonNegativeIntOrZero(rec.chunks_reviewed),
    chunks_dropped: nonNegativeIntOrZero(rec.chunks_dropped),
    received_counts_are_lower_bounds: rec.received_counts_are_lower_bounds === true,
    summary,
  }
}

export function assertOpenReviewPayload(payload: unknown): OpenReviewResult {
  if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) {
    throw new Error('The review service returned an unexpected response.')
  }
  const record = payload as Record<string, unknown>
  if (typeof record.job_id !== 'string' || !record.job_id.trim()) {
    throw new Error('The review service response is missing a valid job_id.')
  }
  if (typeof record.status !== 'string' || !OPEN_REVIEW_STATUSES.has(record.status)) {
    throw new Error('The review service returned an unknown review status.')
  }
  const findings: OpenReviewFinding[] = Array.isArray(record.findings)
    ? record.findings.map(parseOpenReviewFinding).filter((item): item is OpenReviewFinding => item !== null)
    : []
  const warnings = Array.isArray(record.warnings)
    ? record.warnings.filter((w): w is string => typeof w === 'string' && w.trim().length > 0)
    : undefined
  const pullRequest =
    typeof record.pull_request === 'number' && Number.isFinite(record.pull_request) && record.pull_request > 0
      ? Math.trunc(record.pull_request)
      : undefined
  const pullRequestUrl =
    typeof record.pull_request_url === 'string' && isSafeHttpUrl(record.pull_request_url)
      ? record.pull_request_url.trim()
      : undefined
  const coverage = parseOpenReviewCoverage(record.coverage)
  const truncation = parseOpenReviewTruncation(record.truncation)
  const bugBank = parseOpenReviewBugBank(record.bug_bank)
  const rateLimitRaw =
    record.rate_limit !== null && typeof record.rate_limit === 'object' && !Array.isArray(record.rate_limit)
      ? (record.rate_limit as Record<string, unknown>)
      : {}
  return {
    job_id: record.job_id.trim(),
    status: record.status as OpenReviewStatus,
    findings,
    ...(typeof record.model_status === 'string' ? { model_status: record.model_status } : {}),
    ...(typeof record.model === 'string' ? { model: record.model } : {}),
    repository: typeof record.repository === 'string' ? record.repository : 'external/diff',
    ...(pullRequest !== undefined ? { pull_request: pullRequest } : {}),
    ...(pullRequestUrl !== undefined ? { pull_request_url: pullRequestUrl } : {}),
    commit_sha: typeof record.commit_sha === 'string' ? record.commit_sha : '',
    mode: typeof record.mode === 'string' && record.mode.trim() ? record.mode : 'review',
    files_reviewed: isNonNegativeInt(record.files_reviewed) ? record.files_reviewed : 0,
    truncated: record.truncated === true || truncation?.partial === true,
    ...(truncation ? { truncation } : {}),
    ...(warnings && warnings.length > 0 ? { warnings } : {}),
    rate_limit: {
      limit: isNonNegativeInt(rateLimitRaw.limit) ? rateLimitRaw.limit : 0,
      remaining: isNonNegativeInt(rateLimitRaw.remaining) ? rateLimitRaw.remaining : 0,
      reset_at: typeof rateLimitRaw.reset_at === 'string' ? rateLimitRaw.reset_at : '',
      ...(typeof rateLimitRaw.unlimited === 'boolean' ? { unlimited: rateLimitRaw.unlimited } : {}),
    },
    ...(coverage ? { coverage } : {}),
    ...(bugBank ? { bug_bank: bugBank } : {}),
  }
}

async function readJson(response: Response): Promise<unknown> {
  try {
    return await response.json()
  } catch {
    return undefined
  }
}

async function postOpenReview(
  body:
    | Readonly<{ pull_request_url: string; mode: OpenReviewMode; wait: false }>
    | Readonly<{ diff: string; mode: OpenReviewMode; wait: false }>,
  signal: AbortSignal,
): Promise<OpenReviewResult> {
  const response = await fetch('/v1/open/reviews', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify(body),
    signal,
  })
  const payload = await readJson(response)
  if (!response.ok) {
    throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return assertOpenReviewPayload(payload)
}

async function getOpenReview(jobId: string, signal: AbortSignal): Promise<OpenReviewResult> {
  const response = await fetch(`/v1/open/reviews/${encodeURIComponent(jobId)}`, {
    headers: { Accept: 'application/json' },
    signal,
  })
  const payload = await readJson(response)
  if (!response.ok) {
    throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return assertOpenReviewPayload(payload)
}

function badge(text: string, className: string): HTMLSpanElement {
  return el('span', text, `badge ${className}`)
}

export function findingBadges(finding: OpenReviewFinding): string[] {
  const badges: string[] = [finding.severity]
  if (finding.citation_verified) badges.push('citation verified')
  return badges
}

function copyTextToClipboard(
  text: string,
  successMessage: string,
  signal: AbortSignal,
  onSuccess?: () => void,
): void {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    void navigator.clipboard.writeText(text).then(
      () => {
        if (signal.aborted) return
        onSuccess?.()
        showToast(successMessage, 'ok')
      },
      () => {
        if (!signal.aborted) showToast('Clipboard copy failed', 'error')
      },
    )
  } else {
    showToast('Clipboard API unavailable', 'error')
  }
}

const SEVERITY_DISPLAY_LABELS: Readonly<Record<string, string>> = {
  critical: 'Critical',
  high: 'Major',
  medium: 'Minor',
  low: 'Trivial',
  info: 'Nitpick',
}

export function formatSeverityLabel(severity: string): string {
  const key = String(severity || '').trim().toLowerCase()
  return SEVERITY_DISPLAY_LABELS[key] ?? (severity || 'Nitpick')
}

type FindingOutcomeChoice = 'accepted' | 'fixed' | 'false_positive' | 'ignored'

const FINDING_OUTCOME_BUTTONS: readonly (readonly [FindingOutcomeChoice, string])[] = [
  ['accepted', 'Accept'],
  ['fixed', 'Fixed'],
  ['false_positive', 'False positive'],
  ['ignored', 'Ignore'],
]

async function submitDashboardFindingOutcome(
  jobId: string,
  findingIndex: number,
  outcome: FindingOutcomeChoice,
  signal: AbortSignal,
): Promise<{ ok: boolean; status: number }> {
  const payload = {
    job_id: jobId,
    finding_index: findingIndex,
    outcome,
    source: 'dashboard',
  }
  const res = await fetch('/v1/outcomes', {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
    signal,
  })
  return { ok: res.ok, status: res.status }
}

function findingCard(
  finding: OpenReviewFinding,
  findingIndex: number,
  result: OpenReviewResult,
  signal: AbortSignal,
): HTMLElement {
  const article = el('article', undefined, 'finding')
  const top = el('div', undefined, 'finding-header')
  top.append(el('h3', finding.title || 'Untitled finding'))
  const tags = el('div', undefined, 'finding-tags')
  findingBadges(finding).forEach((text) =>
    tags.append(
      badge(
        text === 'citation verified' ? text : formatSeverityLabel(text),
        text === 'citation verified' ? 'citation-verified' : `severity-${text}`,
      ),
    ),
  )
  top.append(tags)
  article.append(top)

  const subRow = el('div', undefined, 'open-finding-subrow')
  subRow.append(el('p', formatFindingLocation(finding), 'code-location'))
  const copyFixBtn = el('button', 'Copy fix prompt', 'ghost-button open-finding-copy-btn') as HTMLButtonElement
  copyFixBtn.type = 'button'
  copyFixBtn.dataset.copyFindingPrompt = 'true'
  copyFixBtn.addEventListener('click', () => {
    copyTextToClipboard(buildOpenReviewFixPrompt(result, finding), 'Copied fix prompt', signal)
  })
  subRow.append(copyFixBtn)
  article.append(subRow)

  if (finding.evidence) article.append(el('p', finding.evidence, 'evidence'))

  if (result.job_id) {
    const outcomeBar = el('div', undefined, 'open-finding-outcomes')
    outcomeBar.setAttribute('role', 'group')
    outcomeBar.setAttribute('aria-label', 'Record finding outcome')
    const label = el('span', 'Outcome:', 'open-finding-outcome-label')
    outcomeBar.append(label)
    const buttons: HTMLButtonElement[] = []
    for (const [value, text] of FINDING_OUTCOME_BUTTONS) {
      const btn = el('button', text, 'ghost-button open-finding-outcome-btn') as HTMLButtonElement
      btn.type = 'button'
      btn.dataset.outcomeChoice = value
      btn.setAttribute('aria-pressed', 'false')
      btn.addEventListener('click', () => {
        buttons.forEach((b) => {
          b.disabled = true
        })
        void submitDashboardFindingOutcome(result.job_id, findingIndex, value, signal)
          .then((resp) => {
            if (signal.aborted) return
            if (resp.ok) {
              buttons.forEach((b) => {
                const active = b.dataset.outcomeChoice === value
                b.classList.toggle('is-selected', active)
                b.setAttribute('aria-pressed', active ? 'true' : 'false')
              })
              showToast(`Recorded outcome: ${text}`, 'ok')
            } else if (resp.status === 401) {
              showToast('Sign in to record finding outcomes', 'error')
            } else if (resp.status === 429) {
              showToast('Outcome feedback rate limit reached', 'error')
            } else {
              showToast('Could not record outcome', 'error')
            }
          })
          .catch(() => {
            if (!signal.aborted) showToast('Could not record outcome', 'error')
          })
          .finally(() => {
            if (!signal.aborted) {
              buttons.forEach((b) => {
                b.disabled = false
              })
            }
          })
      })
      buttons.push(btn)
      outcomeBar.append(btn)
    }
    article.append(outcomeBar)
  }
  return article
}

function renderResult(panel: HTMLElement, result: OpenReviewResult, signal: AbortSignal): void {
  const hadFocus =
    typeof document !== 'undefined' &&
    document.activeElement !== null &&
    typeof panel.contains === 'function' &&
    panel.contains(document.activeElement)
  panel.replaceChildren()
  const summary = el('div', undefined, 'open-result-summary')
  const headerRow = el('div', undefined, 'open-result-header-row')
  const titleRow = el('div', undefined, 'open-result-title-row')
  titleRow.append(
    el('h2', result.status === 'completed' ? `Findings (${result.findings.length})` : `Review ${result.status}`),
    badge(result.status, `status-${result.status}`),
  )
  if (result.bug_bank?.assisted) {
    titleRow.append(badge('Bug bank assisted', 'citation-verified'))
  }

  const actions = el('div', undefined, 'open-result-actions')
  if (result.status === 'completed' && result.findings.length > 0) {
    const copyPromptBtn = el(
      'button',
      'Copy fix prompt',
      'vf-ds-btn vf-ds-btn-outline secondary-button open-result-action-btn',
    ) as HTMLButtonElement
    copyPromptBtn.type = 'button'
    copyPromptBtn.dataset.copyAllPrompts = 'true'
    copyPromptBtn.addEventListener('click', () => {
      copyTextToClipboard(buildOpenReviewFixPrompt(result), 'Copied fix prompt for all findings', signal)
    })
    actions.append(copyPromptBtn)
  }

  const exportMdBtn = el(
    'button',
    'Export Markdown',
    'vf-ds-btn vf-ds-btn-outline secondary-button open-result-action-btn',
  ) as HTMLButtonElement
  exportMdBtn.type = 'button'
  exportMdBtn.dataset.exportMarkdown = 'true'
  exportMdBtn.addEventListener('click', () => {
    try {
      downloadMarkdownFile(safeReportFilename(result.job_id), buildOpenReviewMarkdown(result))
      showToast('Exported review markdown', 'ok')
    } catch {
      showToast('Could not export markdown', 'error')
    }
  })
  actions.append(exportMdBtn)

  if (isSafeHttpUrl(result.pull_request_url)) {
    const link = el('a', 'Open PR ↗', 'open-pr-link')
    link.href = result.pull_request_url
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    actions.append(link)
  }

  headerRow.append(titleRow, actions)

  const metaParts = [
    `${result.repository}${result.pull_request ? ` · PR #${result.pull_request}` : ''}`,
    ...(result.commit_sha ? [shortSha(result.commit_sha)] : []),
    `${result.mode} mode`,
    `${result.files_reviewed} files`,
    ...(isPartialReview(result) ? ['PARTIAL review — truncated input'] : []),
    `model ${modelSummary(result.model_status, result.model)}`,
  ]
  if (result.rate_limit && !result.rate_limit.unlimited && result.rate_limit.limit > 0) {
    metaParts.push(`quota ${result.rate_limit.remaining}/${result.rate_limit.limit}`)
  }
  const meta = el('p', metaParts.join(' · '), 'muted open-result-meta')
  summary.append(headerRow, meta)
  if (result.coverage) summary.append(el('p', openReviewCoverageSummary(result.coverage), 'open-coverage'))
  panel.append(summary)

  if (isPartialReview(result)) {
    const banner = el('div', undefined, 'open-truncation-banner')
    banner.setAttribute('role', 'alert')
    const [title, ...rest] = truncationBannerLines(result)
    banner.append(el('p', title, 'open-truncation-title'))
    for (const line of rest) banner.append(el('p', line))
    panel.append(banner)
  }
  if (result.warnings?.length) {
    const warnings = el('div', undefined, 'open-warnings')
    result.warnings.forEach((warning) => warnings.append(el('p', warning)))
    panel.append(warnings)
  }
  if (result.status !== 'completed') {
    panel.append(
      el(
        'p',
        result.status === 'failed'
          ? 'The review failed before findings were returned.'
          : 'The review did not finish.',
        'muted',
      ),
    )
    if (hadFocus) panel.focus()
    return
  }
  if (!result.findings.length) {
    panel.append(
      el(
        'p',
        emptyFindingsMessage(result.model_status, isPartialReview(result)),
        isPartialReview(result) ? 'open-no-findings open-no-findings-partial' : 'open-no-findings',
      ),
    )
    if (hadFocus) panel.focus()
    return
  }
  const list = el('div', undefined, 'finding-list vf-ds-table-wrap open-findings-wrap')
  result.findings
    .map((finding, findingIndex) => ({ finding, findingIndex }))
    .sort((a, b) => severityRank(a.finding.severity) - severityRank(b.finding.severity))
    .forEach(({ finding, findingIndex }) => list.append(findingCard(finding, findingIndex, result, signal)))
  panel.append(list)
  if (hadFocus) panel.focus()
}

type ProgressView = Readonly<{
  update: (result: OpenReviewResult) => void
}>

function createPendingSkeleton(): HTMLElement {
  const stack = el('div', undefined, 'vf-skeleton-stack')
  stack.setAttribute('aria-hidden', 'true')
  stack.append(
    el('div', undefined, 'vf-skeleton vf-skeleton-line is-medium'),
    el('div', undefined, 'vf-skeleton vf-skeleton-line is-short'),
    el('div', undefined, 'vf-skeleton vf-skeleton-card'),
  )
  return stack
}

function mountProgressView(panel: HTMLElement, initial: OpenReviewResult, onStop: () => void): ProgressView {
  panel.replaceChildren()
  const wrap = el('div', undefined, 'open-pending-stack')
  const top = el('div', undefined, 'open-result-title-row')
  const statusPill = el('span', undefined, `badge status-${initial.status}`)
  const dot = el('span', undefined, 'vf-dot vf-dot-live')
  const statusText = document.createTextNode(initial.status)
  statusPill.append(dot, statusText)
  top.append(el('h2', 'Review in progress'), statusPill)
  const detailText = el('p', '', 'muted')
  const jobText = el('p', '', 'code-location')
  const actions = el('div', undefined, 'open-pending-actions')
  const stopBtn = el(
    'button',
    'Stop waiting',
    'vf-ds-btn vf-ds-btn-outline secondary-button',
  ) as HTMLButtonElement
  stopBtn.type = 'button'
  stopBtn.addEventListener('click', onStop)
  actions.append(stopBtn)
  wrap.append(top, detailText, jobText, createPendingSkeleton(), actions)
  panel.append(wrap)

  const update = (result: OpenReviewResult): void => {
    statusText.textContent = result.status
    statusPill.className = `badge status-${result.status}`
    detailText.textContent = `${result.repository}${result.pull_request ? ` · PR #${result.pull_request}` : ''} · checking review progress every 3 seconds…`
    jobText.textContent = `Job ${result.job_id}`
  }
  update(initial)
  return { update }
}

export type MountOpenReviewOptions = Readonly<{
  notice?: string
  onNavigate?: (path: string) => void
}>

export function mountOpenReviewPage(root: HTMLElement, options: MountOpenReviewOptions = {}): () => void {
  installOpenReviewStyle()
  const mountController = new AbortController()
  const container = el('div', undefined, 'shell open-review-page')

  // 1. Compact Header — calm, focused above the fold
  const header = el('header', undefined, 'page-header open-review-header')
  header.append(
    el('h1', 'PR Reviews'),
    el(
      'p',
      'Paste any GitHub pull request URL or unified diff — every finding is verified against your code.',
      'open-review-subtitle',
    ),
  )

  if (options.notice) {
    const noticeBox = el('div', options.notice, 'open-notice-banner')
    noticeBox.setAttribute('role', 'status')
    header.append(noticeBox)
  }

  // 2. Front-and-Center Primary Review Form
  let activeInputKind: OpenReviewInputKind = 'pr'
  let activeFocusMode: OpenReviewMode = 'review'

  if (typeof window !== 'undefined' && window.location?.search) {
    const params = new URLSearchParams(window.location.search)
    const prefillMode = params.get('mode')?.trim()
    if (prefillMode) {
      activeFocusMode = normalizeOpenReviewMode(prefillMode)
    }
  }

  const formCard = el('section', undefined, 'panel vf-ds-card open-review-form-card')
  const toolbar = el('div', undefined, 'open-review-toolbar')

  // Segmented input switch: GitHub PR URL | Unified Diff
  const inputSwitch = el('div', undefined, 'open-segmented')
  inputSwitch.setAttribute('role', 'group')
  inputSwitch.setAttribute('aria-label', 'Input source')
  const inputKindButtons: HTMLButtonElement[] = []
  for (const [kind, label] of [
    ['pr', 'GitHub PR URL'],
    ['diff', 'Unified Diff'],
  ] as const) {
    const btn = el('button', label, 'open-segmented-btn') as HTMLButtonElement
    btn.type = 'button'
    btn.dataset.inputKind = kind
    btn.setAttribute('aria-pressed', String(kind === activeInputKind))
    inputKindButtons.push(btn)
    inputSwitch.append(btn)
  }

  // Cohesive focus mode selector: Code Review | Security | QA
  const modeWrap = el('div', undefined, 'open-mode-wrap')
  const modeLabel = el('span', 'Focus', 'open-mode-label')
  modeLabel.id = 'open-review-mode-label'
  const modeSwitch = el('div', undefined, 'open-mode-group')
  modeSwitch.setAttribute('role', 'group')
  modeSwitch.setAttribute('aria-labelledby', modeLabel.id)
  const modeButtons: HTMLButtonElement[] = []
  for (const [mode, label] of [
    ['review', 'Code Review'],
    ['security', 'Security'],
    ['qa', 'QA'],
  ] as const) {
    const btn = el('button', label, 'open-mode-pill') as HTMLButtonElement
    btn.type = 'button'
    btn.dataset.reviewMode = mode
    btn.setAttribute('aria-pressed', String(mode === activeFocusMode))
    btn.addEventListener('click', () => {
      activeFocusMode = mode
      for (const peer of modeButtons) {
        peer.setAttribute('aria-pressed', String(peer.dataset.reviewMode === mode))
      }
    })
    modeButtons.push(btn)
    modeSwitch.append(btn)
  }
  modeWrap.append(modeLabel, modeSwitch)

  toolbar.append(inputSwitch, modeWrap)

  const form = el('form', undefined, 'open-review-form') as HTMLFormElement
  form.noValidate = true

  // PR URL input row
  const prRow = el('div', undefined, 'open-pr-row')
  const prLabel = el('label', 'GitHub pull request URL', 'vf-sr-only') as HTMLLabelElement
  prLabel.htmlFor = 'open-review-pr-url'
  const input = el('input', undefined, 'open-pr-input') as HTMLInputElement
  input.id = 'open-review-pr-url'
  input.type = 'text'
  input.inputMode = 'url'
  input.name = 'pull_request_url'
  input.placeholder = 'https://github.com/owner/repo/pull/123'
  input.autocomplete = 'off'
  input.spellcheck = false
  if (typeof window !== 'undefined' && window.location?.search) {
    const prefillPr = new URLSearchParams(window.location.search).get('pr')?.trim()
    if (prefillPr) input.value = prefillPr
  }

  const prSubmit = el(
    'button',
    'Run PR Review',
    'vf-ds-btn vf-ds-btn-primary primary-button open-submit-btn',
  ) as HTMLButtonElement
  prSubmit.type = 'submit'
  prRow.append(prLabel, input, prSubmit)

  // Unified Diff input container
  const diffWrap = el('div', undefined, 'open-diff-wrap')
  diffWrap.hidden = true
  const diffLabel = el('label', 'Unified diff', 'vf-sr-only') as HTMLLabelElement
  diffLabel.htmlFor = 'open-review-diff-input'
  const diffInput = el('textarea', undefined, 'open-diff-input') as HTMLTextAreaElement
  diffInput.id = 'open-review-diff-input'
  diffInput.name = 'diff'
  diffInput.rows = 8
  diffInput.spellcheck = false
  diffInput.autocomplete = 'off'
  diffInput.placeholder =
    'diff --git a/src/app.ts b/src/app.ts\n--- a/src/app.ts\n+++ b/src/app.ts\n@@ -1,3 +1,4 @@\n ...'

  const diffActionRow = el('div', undefined, 'open-diff-actions')
  const diffSampleBtn = el('button', 'Try sample diff', 'open-sample-btn') as HTMLButtonElement
  diffSampleBtn.type = 'button'
  diffSampleBtn.dataset.sampleDiff = 'true'
  diffSampleBtn.addEventListener('click', () => {
    diffInput.value = SAMPLE_UNIFIED_DIFF
    diffInput.focus()
  })
  const diffSubmit = el(
    'button',
    'Run PR Review',
    'vf-ds-btn vf-ds-btn-primary primary-button open-submit-btn',
  ) as HTMLButtonElement
  diffSubmit.type = 'submit'
  diffActionRow.append(diffSampleBtn, diffSubmit)
  diffWrap.append(diffLabel, diffInput, diffActionRow)

  form.append(prRow, diffWrap)

  // Quiet utility row below the primary input
  const utilityRow = el('div', undefined, 'open-form-utility')
  const samplePrBtn = el('button', 'Try sample PR', 'open-sample-btn') as HTMLButtonElement
  samplePrBtn.type = 'button'
  samplePrBtn.dataset.samplePr = 'true'
  samplePrBtn.addEventListener('click', () => {
    setInputKind('pr')
    input.value = SAMPLE_PR_URL
    input.focus()
  })
  const footnote = el(
    'span',
    'Up to 50 files or 2M chars per review · Results save to your session history',
    'open-form-footnote',
  )
  utilityRow.append(samplePrBtn, footnote)

  function setInputKind(kind: OpenReviewInputKind): void {
    activeInputKind = kind
    for (const peer of inputKindButtons) {
      peer.setAttribute('aria-pressed', String(peer.dataset.inputKind === kind))
    }
    prRow.hidden = kind !== 'pr'
    diffWrap.hidden = kind !== 'diff'
    samplePrBtn.hidden = kind !== 'pr'
  }

  for (const btn of inputKindButtons) {
    btn.addEventListener('click', () => {
      const nextKind = btn.dataset.inputKind === 'diff' ? 'diff' : 'pr'
      setInputKind(nextKind)
      if (nextKind === 'pr') input.focus()
      else diffInput.focus()
    })
  }

  formCard.append(toolbar, form, utilityRow)

  // 3. Live Review Output (hidden until submitted or loaded)
  const output = el('section', undefined, 'panel vf-ds-card open-review-output')
  output.hidden = true
  output.tabIndex = -1
  output.setAttribute('aria-live', 'polite')

  // 4. Compact Session Strip & Triage History (hidden when 0 session reviews exist)
  const sessionSection = el('section', undefined, 'panel open-session-panel')
  sessionSection.hidden = true

  const kpiWrap = el('div', undefined, 'open-kpi-wrap vf-ds-card')
  const kpiGrid = el('div', undefined, 'open-kpi-grid')
  kpiWrap.append(kpiGrid)

  const triageWrap = el('div', undefined, 'open-triage-wrap')
  const triageHeader = el('div', undefined, 'open-triage-head')
  const triageTitleWrap = el('div')
  triageTitleWrap.append(
    el('h2', 'Session history'),
    el('p', 'Recent reviews from this browser session. Select any row to reload live findings.', 'muted'),
  )
  const clearBtn = el(
    'button',
    'Clear history',
    'vf-ds-btn vf-ds-btn-outline secondary-button open-clear-btn',
  ) as HTMLButtonElement
  clearBtn.type = 'button'
  triageHeader.append(triageTitleWrap, clearBtn)

  const triageControls = el('div', undefined, 'open-triage-controls')
  const triageSearchLabel = el('label', 'Filter session reviews', 'vf-sr-only') as HTMLLabelElement
  triageSearchLabel.htmlFor = 'open-review-triage-search'
  const triageSearch = el('input', undefined, 'open-triage-search') as HTMLInputElement
  triageSearch.id = 'open-review-triage-search'
  triageSearch.type = 'search'
  triageSearch.placeholder = 'Filter by repository or job ID…'
  const triageFilters = el('div', undefined, 'open-triage-filters')
  triageFilters.setAttribute('role', 'group')
  triageFilters.setAttribute('aria-label', 'Filter by review mode')
  let activeModeFilter: 'all' | OpenReviewMode = 'all'
  const filterButtons: HTMLButtonElement[] = []
  for (const [value, label] of [
    ['all', 'All'],
    ['review', 'Review'],
    ['security', 'Security'],
    ['qa', 'QA'],
  ] as const) {
    const btn = el('button', label, 'open-filter-pill') as HTMLButtonElement
    btn.type = 'button'
    btn.dataset.mode = value
    btn.setAttribute('aria-pressed', String(value === 'all'))
    btn.addEventListener('click', () => {
      activeModeFilter = value
      for (const peer of filterButtons) {
        peer.setAttribute('aria-pressed', String(peer.dataset.mode === value))
      }
      renderSessionSection()
    })
    filterButtons.push(btn)
    triageFilters.append(btn)
  }
  triageSearch.addEventListener('input', () => renderSessionSection(), { signal: mountController.signal })
  triageControls.append(triageSearchLabel, triageSearch, triageFilters)

  const triageBody = el('div', undefined, 'open-triage-body')
  triageWrap.append(triageHeader, triageControls, triageBody)
  sessionSection.append(kpiWrap, triageWrap)

  // 5. Collapsed Automation & Setup Disclosure (below primary form, output, and session history)
  const automationSection = el('section', undefined, 'panel vf-ds-card open-automation-panel')
  const automationDetails = el('details', undefined, 'open-automation-details') as HTMLDetailsElement
  automationDetails.open = false

  const automationSummary = el('summary', undefined, 'open-automation-summary')
  automationSummary.append(
    el('span', 'Automate reviews on GitHub or run from CLI', 'open-automation-summary-label'),
    el('span', 'GitHub App · CLI · Setup', 'open-automation-summary-hint'),
  )

  const automationBody = el('div', undefined, 'open-automation-body')
  const automationGrid = el('div', undefined, 'open-automation-grid')

  const ghCard = el('div', undefined, 'open-automation-col')
  ghCard.append(
    el('h3', 'GitHub App'),
    el('p', 'Post citation-verified findings automatically on every pull request — public or private repositories.'),
  )
  const ghAppLink = el(
    'a',
    'Install GitHub App ↗',
    'vf-ds-btn vf-ds-btn-outline secondary-button open-automation-action',
  )
  ghAppLink.href = GITHUB_APP_INSTALL_URL
  ghAppLink.target = '_blank'
  ghAppLink.rel = 'noopener noreferrer'
  ghAppLink.dataset.githubAppLink = 'true'
  ghAppLink.addEventListener('click', () => {
    markOnboardingMilestone('githubAppOrCliOpened')
  })
  ghCard.append(ghAppLink)

  const cliCard = el('div', undefined, 'open-automation-col')
  cliCard.append(
    el('h3', 'Local CLI'),
    el('p', 'Review local git diffs in your terminal before opening a pull request.'),
    el('code', INSTALL_COMMANDS.cliNpx, 'open-automation-code'),
  )
  const copyCliBtn = el(
    'button',
    'Copy CLI command',
    'vf-ds-btn vf-ds-btn-outline secondary-button open-automation-action',
  ) as HTMLButtonElement
  copyCliBtn.type = 'button'
  copyCliBtn.dataset.copyCli = 'true'
  copyCliBtn.addEventListener('click', () => {
    copyTextToClipboard(
      INSTALL_COMMANDS.cliNpx,
      'Copied CLI review command',
      mountController.signal,
      () => markOnboardingMilestone('githubAppOrCliOpened'),
    )
  })
  cliCard.append(copyCliBtn)

  automationGrid.append(ghCard, cliCard)

  const milestonesContainer = el('div', undefined, 'open-milestones-wrap')
  automationBody.append(automationGrid, milestonesContainer)
  automationDetails.append(automationSummary, automationBody)
  automationSection.append(automationDetails)

  container.append(header, formCard, output, sessionSection, automationSection)
  root.replaceChildren(container)

  let running = false
  let activeRunController: AbortController | undefined
  let sessionEntries: SessionReviewEntry[] = loadSessionReviews()
  let historyClearEpoch = 0

  function setSubmittingState(disabled: boolean): void {
    if (disabled && typeof document !== 'undefined') {
      const active = document.activeElement
      if (active === prSubmit || active === diffSubmit) {
        if (activeInputKind === 'pr') input.focus()
        else diffInput.focus()
      }
    }
    prSubmit.disabled = disabled
    diffSubmit.disabled = disabled
  }

  function stopActiveRun(): void {
    activeRunController?.abort()
  }

  function renderOnboardingMilestones(): void {
    const activeEl =
      typeof document !== 'undefined' && document.activeElement && typeof (document.activeElement as HTMLElement).focus === 'function'
        ? (document.activeElement as HTMLElement)
        : null
    const previousFocusKey =
      activeEl && typeof milestonesContainer.contains === 'function' && milestonesContainer.contains(activeEl)
        ? activeEl.dataset?.milestoneFocus
        : undefined
    const state = effectiveOnboardingState(loadOnboardingState(), sessionEntries)
    const { done, total } = onboardingCompletionCount(state)
    milestonesContainer.replaceChildren()

    const head = el('div', undefined, 'open-milestones-head')
    head.append(el('span', `Setup progress (${done}/${total} verified)`, 'open-milestones-title'))
    const progressTrack = el('div', undefined, 'open-onboarding-progress')
    const progressFill = el('div', undefined, 'open-onboarding-progress-fill')
    progressFill.style.width = `${Math.round((done / total) * 100)}%`
    progressTrack.append(progressFill)

    const list = el('ul', undefined, 'open-onboarding-list')
    const makeStep = (
      completed: boolean,
      title: string,
      detail: string,
      actionEl?: HTMLElement,
    ): HTMLLIElement => {
      const li = el('li', undefined, `open-onboarding-item${completed ? ' is-done' : ''}`)
      const check = el('span', completed ? '✓' : '○', 'open-onboarding-check')
      check.setAttribute('aria-hidden', 'true')
      const srState = el('span', completed ? 'Completed: ' : 'Not completed: ', 'vf-sr-only')
      const copy = el('div', undefined, 'open-onboarding-copy')
      const titleEl = el('strong')
      titleEl.append(srState, document.createTextNode(title))
      copy.append(titleEl, el('p', detail))
      li.append(check, copy)
      if (actionEl) li.append(actionEl)
      return li
    }

    const statusAction = el(
      'a',
      'Status',
      'vf-ds-btn vf-ds-btn-outline secondary-button open-onboarding-action',
    )
    statusAction.href = '/settings'
    statusAction.dataset.milestoneFocus = 'status'
    if (options.onNavigate) {
      const nav = options.onNavigate
      statusAction.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        nav('/settings')
      })
    }

    const secAction = el(
      'a',
      'Security',
      'vf-ds-btn vf-ds-btn-outline secondary-button open-onboarding-action',
    )
    secAction.href = '/secure'
    secAction.dataset.milestoneFocus = 'secure'
    if (options.onNavigate) {
      const nav = options.onNavigate
      secAction.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        nav('/secure')
      })
    }

    list.append(
      makeStep(
        state.edgeVerified,
        'Confirm live service reachability',
        'Verified automatically when the review service responds.',
        statusAction,
      ),
      makeStep(
        state.reviewCompleted,
        'Complete a PR or diff review',
        'Checked automatically once a pull request or diff review finishes.',
      ),
      makeStep(
        state.securityOrSandboxRun,
        'Run a security scan or sandbox execution',
        'Checked automatically after a Deep Scan or Coding Agent sandbox run.',
        secAction,
      ),
      makeStep(
        state.githubAppOrCliOpened,
        'Open GitHub App install or copy the CLI command',
        'Tracks link click or CLI copy in this browser.',
      ),
    )

    milestonesContainer.append(head, progressTrack, list)
    if (previousFocusKey === 'status') {
      statusAction.focus()
    } else if (previousFocusKey === 'secure') {
      secAction.focus()
    }
  }

  function renderSessionSection(): void {
    const hasEntries = sessionEntries.length > 0
    sessionSection.hidden = !hasEntries
    if (!hasEntries) {
      kpiGrid.replaceChildren()
      triageBody.replaceChildren()
      return
    }

    const metrics = computeSessionMetrics(sessionEntries)
    kpiGrid.replaceChildren()
    const tiles: ReadonlyArray<{ label: string; value: string; hint: string }> = [
      {
        label: 'Session reviews',
        value: String(metrics.totalReviews),
        hint: `${metrics.completedReviews} completed`,
      },
      {
        label: 'Findings',
        value: String(metrics.totalFindings),
        hint: 'Across session jobs',
      },
      {
        label: 'High / Critical',
        value: String(metrics.highCriticalFindings),
        hint: 'Prioritized severity',
      },
      {
        label: 'Verified citations',
        value: String(metrics.verifiedCitations),
        hint: 'Line-grounded quotes',
      },
    ]
    for (const tile of tiles) {
      const card = el('div', undefined, 'open-kpi-tile')
      card.append(
        el('span', tile.label, 'open-kpi-label'),
        el('strong', tile.value, 'open-kpi-value'),
        el('span', tile.hint, 'open-kpi-hint'),
      )
      kpiGrid.append(card)
    }

    triageBody.replaceChildren()
    const query = triageSearch.value.trim().toLowerCase()
    const filtered = sessionEntries.filter((entry) => {
      if (activeModeFilter !== 'all' && entry.mode !== activeModeFilter) return false
      if (!query) return true
      const haystack = `${entry.repository} ${entry.pull_request ?? ''} ${entry.job_id} ${entry.status}`.toLowerCase()
      return haystack.includes(query)
    })

    if (!filtered.length) {
      const noMatch = el('div', undefined, 'vf-empty-state')
      noMatch.append(
        el('h3', 'No matching session reviews'),
        el('p', 'Clear the search box or switch the mode filter to view all session reviews.'),
      )
      triageBody.append(noMatch)
      return
    }

    const list = el('div', undefined, 'open-triage-list vf-ds-table-wrap')
    for (const entry of filtered) {
      const row = el('button', undefined, 'open-triage-card') as HTMLButtonElement
      row.type = 'button'
      const top = el('div', undefined, 'open-triage-card-top')
      const titleText = entry.pull_request ? `${entry.repository} #${entry.pull_request}` : entry.repository
      top.append(el('strong', titleText, 'open-triage-repo'), badge(entry.status, `status-${entry.status}`))
      const meta = el('div', undefined, 'open-triage-card-meta')
      meta.append(
        el(
          'span',
          `${entry.mode} · ${entry.findings_count} ${entry.findings_count === 1 ? 'finding' : 'findings'}${entry.high_critical_count ? ` (${entry.high_critical_count} high/critical)` : ''}`,
        ),
        el('span', `${entry.job_id} · ${formatTimestamp(entry.recorded_at)}`, 'open-triage-jobid'),
      )
      row.append(top, meta)
      row.addEventListener('click', () => {
        if (running) return
        void inspectExistingJob(entry)
      })
      list.append(row)
    }
    triageBody.append(list)
  }

  function recordSessionResult(result: OpenReviewResult, kind: OpenReviewInputKind, runEpoch: number): void {
    if (runEpoch !== historyClearEpoch) return
    const entry = sessionReviewFromOpenResult(result, kind)
    sessionEntries = upsertSessionReview(entry)
    if (getCachedAuthUser()) {
      void syncUserReview(entry, { signal: mountController.signal }).catch(() => {
        // Keep open-review UX non-blocking if background personal-dashboard sync fails.
      })
    }
    if (result.status === 'completed') {
      markOnboardingMilestone('reviewCompleted')
    }
    renderOnboardingMilestones()
    renderSessionSection()
  }

  function mountInitialPendingView(headingText: string, detailCopy: string): void {
    output.hidden = false
    const wrap = el('div', undefined, 'open-pending-stack')
    const top = el('div', undefined, 'open-result-title-row')
    const pill = el('span', undefined, 'badge status-running')
    pill.append(el('span', undefined, 'vf-dot vf-dot-live'), document.createTextNode('working'))
    top.append(el('h2', headingText), pill)
    const actions = el('div', undefined, 'open-pending-actions')
    const stopBtn = el(
    'button',
    'Stop waiting',
    'vf-ds-btn vf-ds-btn-outline secondary-button',
  ) as HTMLButtonElement
    stopBtn.type = 'button'
    stopBtn.addEventListener('click', stopActiveRun)
    actions.append(stopBtn)
    wrap.append(top, el('p', detailCopy, 'muted'), createPendingSkeleton(), actions)
    output.replaceChildren(wrap)
  }

  async function pollUntilTerminal(
    initial: OpenReviewResult,
    kind: OpenReviewInputKind,
    signal: AbortSignal,
    runEpoch: number,
  ): Promise<OpenReviewResult> {
    let result = initial
    let progressView: ProgressView | undefined
    while (!isTerminalOpenStatus(result.status)) {
      if (!progressView) {
        progressView = mountProgressView(output, result, stopActiveRun)
      } else {
        progressView.update(result)
      }
      await abortableSleep(OPEN_REVIEW_POLL_INTERVAL_MS, signal)
      const polled = await getOpenReview(result.job_id, signal)
      result = mergePolledOpenReview(result, polled)
      recordSessionResult(result, kind, runEpoch)
    }
    return result
  }

  async function inspectExistingJob(entry: SessionReviewEntry): Promise<void> {
    if (running) return
    running = true
    setSubmittingState(true)
    const runEpoch = historyClearEpoch
    const runController = new AbortController()
    activeRunController = runController
    let timedOut = false
    const deadlineTimer = window.setTimeout(() => {
      timedOut = true
      runController.abort()
    }, OPEN_REVIEW_TIMEOUT_MS)
    const onMountAbort = (): void => runController.abort()
    mountController.signal.addEventListener('abort', onMountAbort, { once: true })
    mountInitialPendingView('Loading review', 'Fetching live status for this review…')
    try {
      const current = await getOpenReview(entry.job_id, runController.signal)
      const finalResult = await pollUntilTerminal(current, entry.kind, runController.signal, runEpoch)
      recordSessionResult(finalResult, entry.kind, runEpoch)
      renderResult(output, finalResult, mountController.signal)
    } catch (error) {
      if (mountController.signal.aborted) return
      if (timedOut) {
        output.replaceChildren(
          el('h2', 'Review timed out'),
          el('p', `Review ${entry.job_id} did not finish within 5 minutes. Select it below to check again.`, 'muted'),
        )
        output.focus()
        return
      }
      if (runController.signal.aborted) {
        output.replaceChildren(
          el('h2', 'Stopped waiting'),
          el('p', `Polling stopped for ${entry.job_id}. Select it below anytime to refresh its live status.`, 'muted'),
        )
        output.focus()
        return
      }
      output.replaceChildren(
        el('h2', 'Could not load review'),
        el('p', error instanceof Error ? error.message : 'The review service could not be reached.', 'muted'),
      )
      output.focus()
    } finally {
      window.clearTimeout(deadlineTimer)
      mountController.signal.removeEventListener('abort', onMountAbort)
      running = false
      setSubmittingState(false)
      activeRunController = undefined
    }
  }

  clearBtn.addEventListener('click', () => {
    historyClearEpoch += 1
    clearSessionReviews()
    sessionEntries = []
    renderOnboardingMilestones()
    renderSessionSection()
    if (activeInputKind === 'pr') input.focus()
    else diffInput.focus()
    showToast('Session review history cleared', 'neutral')
  })

  form.addEventListener('submit', (event) => {
    event.preventDefault()
    if (running) return
    output.replaceChildren()

    const mode = normalizeOpenReviewMode(activeFocusMode)
    const kind = activeInputKind
    let requestBody:
      | Readonly<{ pull_request_url: string; mode: OpenReviewMode; wait: false }>
      | Readonly<{ diff: string; mode: OpenReviewMode; wait: false }>
    let pendingDetail: string

    if (kind === 'pr') {
      let canonical: string
      try {
        canonical = normalizeGitHubPullRequestUrl(input.value)
      } catch (error) {
        output.hidden = false
        output.replaceChildren(
          el('h2', 'Check the link'),
          el('p', error instanceof Error ? error.message : 'Enter a valid pull request URL.', 'muted'),
        )
        input.focus()
        return
      }
      input.value = canonical
      requestBody = { pull_request_url: canonical, mode, wait: false }
      pendingDetail = `Queueing ${mode} analysis for ${canonical}…`
    } else {
      let normalizedDiff: string
      try {
        normalizedDiff = validateUnifiedDiffInput(diffInput.value)
      } catch (error) {
        output.hidden = false
        output.replaceChildren(
          el('h2', 'Check the diff'),
          el('p', error instanceof Error ? error.message : 'Enter a valid unified diff.', 'muted'),
        )
        diffInput.focus()
        return
      }
      requestBody = { diff: normalizedDiff, mode, wait: false }
      pendingDetail = `Queueing ${mode} analysis for unified diff (${normalizedDiff.length.toLocaleString('en-US')} chars)…`
    }

    const runEpoch = historyClearEpoch
    running = true
    setSubmittingState(true)
    const runController = new AbortController()
    activeRunController = runController
    let timedOut = false
    const deadlineTimer = window.setTimeout(() => {
      timedOut = true
      runController.abort()
    }, OPEN_REVIEW_TIMEOUT_MS)
    const onMountAbort = (): void => runController.abort()
    mountController.signal.addEventListener('abort', onMountAbort, { once: true })

    mountInitialPendingView('Submitting review', pendingDetail)
    void (async () => {
      try {
        const submitted = await postOpenReview(requestBody, runController.signal)
        recordSessionResult(submitted, kind, runEpoch)
        const finalResult = await pollUntilTerminal(submitted, kind, runController.signal, runEpoch)
        recordSessionResult(finalResult, kind, runEpoch)
        renderResult(output, finalResult, mountController.signal)
      } catch (error) {
        if (mountController.signal.aborted) return
        if (timedOut) {
          output.replaceChildren(
            el('h2', 'Review timed out'),
            el(
              'p',
              'The review did not finish within 5 minutes. If it was queued, select it from your session history below to check again.',
              'muted',
            ),
          )
          output.focus()
          return
        }
        if (runController.signal.aborted) {
          output.replaceChildren(
            el('h2', 'Stopped waiting'),
            el('p', 'Stopped waiting in this tab. Any queued review remains in your session history below.', 'muted'),
          )
          output.focus()
          return
        }
        output.replaceChildren(
          el('h2', 'Review could not start'),
          el('p', error instanceof Error ? error.message : 'The review service could not be reached.', 'muted'),
        )
        output.focus()
      } finally {
        window.clearTimeout(deadlineTimer)
        mountController.signal.removeEventListener('abort', onMountAbort)
        running = false
        setSubmittingState(false)
        activeRunController = undefined
      }
    })()
  })

  const unsubscribeOnboarding = subscribeOnboardingChanges(() => {
    if (!mountController.signal.aborted) {
      renderOnboardingMilestones()
    }
  })

  renderOnboardingMilestones()
  renderSessionSection()

  if (typeof fetch === 'function') {
    void probeServiceHealth(fetch, mountController.signal)
      .then((state) => {
        if (mountController.signal.aborted) return
        if (state.kind === 'ok') {
          markOnboardingMilestone('edgeVerified')
        }
      })
      .catch(() => {
        // Ignore transient probe failures.
      })
  }

  return () => {
    unsubscribeOnboarding()
    mountController.abort()
  }
}

function installOpenReviewStyle(): void {
  // Open review styles are loaded statically via src/styles/open-review.css in src/main.ts.
}
