import { mountCodingAgent, type CodingAgentBridge } from './coding-agent'
import {
  emptyFindingsMessage,
  findingBadges,
  isTerminalOpenStatus,
  mergePolledOpenReview,
  modelSummary,
  openReviewCoverageSummary,
  openReviewErrorMessage,
  type OpenReviewFinding,
  type OpenReviewMode,
  type OpenReviewResult,
} from './open-review'
import { sessionReviewFromOpenResult, upsertSessionReview } from './session-reviews'
import {
  buildOsvAdvisoryUrl,
  isSecurityFinding,
  runWorkspaceSecurityChecks,
  type SecurityCheckInput,
  type SecurityCheckResult,
} from './workspace-security'
import {
  buildAuditFixPrompt,
  defaultTabForFocus,
  filterFindingsBySource,
  FINDING_SOURCE_FILTERS,
  installWorkbenchStyle,
  QUICK_START_CARDS,
  STARTER_SNIPPETS,
  WORKBENCH_TABS,
  type FindingSourceFilter,
  type QuickStartId,
  type WorkbenchTab,
} from './workspace-workbench'

export const MAX_WORKSPACE_CHARS = 2_000_000
export const DEFAULT_WORKSPACE_FILENAME = 'snippet.go'
export const WORKSPACE_SEVERITIES = ['critical', 'high', 'medium', 'low', 'info'] as const

export type WorkspaceSeverity = typeof WORKSPACE_SEVERITIES[number]
export type WorkspaceMode = 'code' | 'diff'
export type SeverityFilter = 'all' | WorkspaceSeverity
export type SeverityCounts = Readonly<Record<WorkspaceSeverity, number>>
export type TextRange = Readonly<{ start: number; end: number; line: number }>
export type WorkspaceSnapshot = Readonly<{
  mode: WorkspaceMode
  filename?: string
  text: string
}>
export type WorkspaceFinding = Omit<OpenReviewFinding, 'severity'> & Readonly<{ severity: string }>
export type WorkspaceReviewResult = Omit<OpenReviewResult, 'findings'> &
  Readonly<{ findings: readonly WorkspaceFinding[] }>

const POLL_INTERVAL_MS = 3000
const FILENAME_MAX_LENGTH = 512
const FILENAME_ALLOWED_PATTERN = /^[A-Za-z0-9._/-]+$/
const CONTROL_CHAR_PATTERN = /[\x00-\x1f\x7f]/
const UNIFIED_HUNK_HEADER_PATTERN = /^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@/
const DIFF_GIT_HEADER_PATTERN = /^diff --git ("a\/(?:\\.|[^\\"])*"|a\/.*) ("b\/(?:\\.|[^\\"])*"|b\/.*)$/
const UTF8_ENCODER = new TextEncoder()
const UTF8_DECODER = new TextDecoder('utf-8')

const CODE_PLACEHOLDER = 'Paste source code here, or use "Open file" to load a local text file…'
const DIFF_PLACEHOLDER = [
  'diff --git a/src/example.go b/src/example.go',
  '--- a/src/example.go',
  '+++ b/src/example.go',
  '@@ -1,3 +1,4 @@',
  ' package example',
  '+// Paste a unified diff here',
].join('\n')

export function validateWorkspaceFilename(rawName: string): string {
  if (CONTROL_CHAR_PATTERN.test(rawName)) {
    throw new Error('Filename must not contain control characters or line breaks.')
  }
  const name = rawName.trim()
  if (!name) {
    throw new Error('Enter a filename such as src/main.go.')
  }
  if (name.length > FILENAME_MAX_LENGTH) {
    throw new Error(`Filename must be ${FILENAME_MAX_LENGTH} characters or fewer.`)
  }
  if (name.includes('\\')) {
    throw new Error('Filename must use forward slashes (/), not backslashes.')
  }
  if (name.startsWith('/')) {
    throw new Error('Filename must be a relative path, not an absolute path.')
  }
  if (name.endsWith('/')) {
    throw new Error('Filename must not end with a slash.')
  }
  if (name.startsWith('./')) {
    throw new Error('Filename must not start with "./".')
  }
  if (!FILENAME_ALLOWED_PATTERN.test(name)) {
    throw new Error('Filename may contain only letters, digits, ".", "_", "-", and "/".')
  }
  const segments = name.split('/')
  for (const segment of segments) {
    if (segment === '' || segment === '.' || segment === '..') {
      throw new Error('Filename must not contain empty, ".", or ".." path segments.')
    }
  }
  return name
}

export function normalizeLineEndings(text: string): string {
  return text.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
}

export function hasBinaryContent(text: string): boolean {
  return text.includes('\0')
}

export function codeToUnifiedDiff(filename: string, code: string): string {
  const validFilename = validateWorkspaceFilename(filename)
  if (hasBinaryContent(code)) {
    throw new Error('Binary-looking content (NUL bytes) cannot be reviewed as text source code.')
  }
  const normalized = normalizeLineEndings(code)
  if (!normalized.trim()) {
    throw new Error('Paste or open non-empty code before running a review.')
  }
  const hasTrailingNewline = normalized.endsWith('\n')
  const bodyText = hasTrailingNewline ? normalized.slice(0, -1) : normalized
  const lines = bodyText.split('\n')
  const diffLines = [
    `diff --git a/${validFilename} b/${validFilename}`,
    'new file mode 100644',
    '--- /dev/null',
    `+++ b/${validFilename}`,
    `@@ -0,0 +1,${lines.length} @@`,
    ...lines.map((line) => `+${line}`),
  ]
  if (!hasTrailingNewline) {
    diffLines.push('\\ No newline at end of file')
  }
  return `${diffLines.join('\n')}\n`
}

export function looksLikeUnifiedDiff(text: string): boolean {
  const normalized = normalizeLineEndings(text)
  if (!normalized.trim()) return false
  const lines = normalized.split('\n')
  let sawHeaderPair = false
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i]!
    if (line.startsWith('diff --git ') && line.trim().length > 'diff --git'.length) {
      return true
    }
    if (line.startsWith('--- ') && i + 1 < lines.length && lines[i + 1]!.startsWith('+++ ')) {
      sawHeaderPair = true
      i += 1
      continue
    }
    if (sawHeaderPair && UNIFIED_HUNK_HEADER_PATTERN.test(line)) {
      return true
    }
  }
  return false
}

function optionalTrimmedString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  return trimmed || undefined
}

function collapseMarkdownNewlines(value: string): string {
  return value.replace(/[\r\n\u2028\u2029]+/g, ' ').trim()
}

function isWorkspaceSeverity(value: string): value is WorkspaceSeverity {
  return WORKSPACE_SEVERITIES.includes(value as WorkspaceSeverity)
}

export function safeSeverityLabel(severity: unknown): string {
  const trimmed = optionalTrimmedString(severity)
  if (!trimmed) return 'unknown'
  const normalized = trimmed.toLowerCase()
  return isWorkspaceSeverity(normalized) ? normalized : trimmed
}

function safeFindingTitle(title: unknown): string {
  return optionalTrimmedString(title) ?? 'Untitled finding'
}

function safeLineNumber(line: unknown): number | undefined {
  if (typeof line !== 'number' || !Number.isFinite(line) || line < 1) return undefined
  return Math.trunc(line)
}

export function sanitizeWarnings(warnings: unknown): string[] | undefined {
  if (!Array.isArray(warnings)) return undefined
  const filtered = warnings
    .filter((item): item is string => typeof item === 'string' && item.trim().length > 0)
    .map((item) => item.trim())
  return filtered.length ? filtered : undefined
}

function sanitizeFindings(raw: unknown): WorkspaceFinding[] {
  if (!Array.isArray(raw)) return []
  const sanitized: WorkspaceFinding[] = []
  for (const entry of raw) {
    if (entry === null || typeof entry !== 'object' || Array.isArray(entry)) continue
    const item = entry as Record<string, unknown>
    const file = optionalTrimmedString(item.file)
    const line = safeLineNumber(item.line)
    const evidence =
      typeof item.evidence === 'string' && item.evidence.trim().length > 0 ? item.evidence : undefined
    sanitized.push({
      severity: safeSeverityLabel(item.severity),
      title: safeFindingTitle(item.title),
      ...(file !== undefined ? { file } : {}),
      ...(line !== undefined ? { line } : {}),
      ...(evidence !== undefined ? { evidence } : {}),
      ...(typeof item.validated === 'boolean' ? { validated: item.validated } : {}),
      ...(typeof item.citation_verified === 'boolean' ? { citation_verified: item.citation_verified } : {}),
    })
  }
  return sanitized
}

function sanitizeCoverage(raw: unknown): OpenReviewResult['coverage'] {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const cov = raw as Record<string, unknown>
  const finiteOrZero = (value: unknown): number =>
    typeof value === 'number' && Number.isFinite(value) ? value : 0
  const optionalFinite = (value: unknown): number | undefined =>
    typeof value === 'number' && Number.isFinite(value) ? value : undefined
  const failedChunks = Array.isArray(cov.failed_chunks)
    ? cov.failed_chunks.filter((n): n is number => typeof n === 'number' && Number.isFinite(n))
    : []
  const citationsVerified = optionalFinite(cov.citations_verified)
  const citationsDropped = optionalFinite(cov.citations_dropped)
  return {
    chunks_total: finiteOrZero(cov.chunks_total),
    chunks_reviewed: finiteOrZero(cov.chunks_reviewed),
    chunks_failed: finiteOrZero(cov.chunks_failed),
    files_total: finiteOrZero(cov.files_total),
    files_reviewed: finiteOrZero(cov.files_reviewed),
    complete: Boolean(cov.complete),
    failed_chunks: failedChunks,
    ...(citationsVerified !== undefined ? { citations_verified: citationsVerified } : {}),
    ...(citationsDropped !== undefined ? { citations_dropped: citationsDropped } : {}),
  }
}

export function countFindingsBySeverity(findings: readonly WorkspaceFinding[]): SeverityCounts {
  const counts: Record<WorkspaceSeverity, number> = {
    critical: 0,
    high: 0,
    medium: 0,
    low: 0,
    info: 0,
  }
  if (!Array.isArray(findings)) return counts
  for (const finding of findings) {
    if (!finding || typeof finding !== 'object') continue
    const severity = safeSeverityLabel(finding.severity)
    if (isWorkspaceSeverity(severity)) {
      counts[severity] += 1
    }
  }
  return counts
}

export function severityRank(severity: unknown): number {
  const index = WORKSPACE_SEVERITIES.indexOf(safeSeverityLabel(severity) as WorkspaceSeverity)
  return index === -1 ? WORKSPACE_SEVERITIES.length : index
}

export function sortFindingsBySeverity<T extends WorkspaceFinding>(findings: readonly T[]): T[] {
  if (!Array.isArray(findings)) return []
  return [...findings].sort((a, b) => severityRank(a?.severity) - severityRank(b?.severity))
}

export function filterFindingsBySeverity<T extends WorkspaceFinding>(
  findings: readonly T[],
  filter: SeverityFilter,
): T[] {
  const sorted = sortFindingsBySeverity(findings)
  if (filter === 'all') return sorted
  return sorted.filter((finding) => safeSeverityLabel(finding?.severity) === filter)
}

export function lineRangeForLine(text: string, targetLine: number): TextRange {
  if (!text.length) return { start: 0, end: 0, line: 1 }
  const spans: Array<{ start: number; end: number }> = []
  let lineStart = 0
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i]
    if (ch === '\n') {
      const lineEnd = i > lineStart && text[i - 1] === '\r' ? i - 1 : i
      spans.push({ start: lineStart, end: lineEnd })
      lineStart = i + 1
    } else if (ch === '\r' && text[i + 1] !== '\n') {
      spans.push({ start: lineStart, end: i })
      lineStart = i + 1
    }
  }
  spans.push({ start: lineStart, end: text.length })

  const requested = Number.isFinite(targetLine) ? Math.trunc(targetLine) : 1
  const clampedLine = Math.min(Math.max(requested, 1), spans.length)
  const span = spans[clampedLine - 1]!
  return { start: span.start, end: span.end, line: clampedLine }
}

function pushCodePointUtf8(bytes: number[], cp: number): void {
  for (const b of UTF8_ENCODER.encode(String.fromCodePoint(cp))) {
    bytes.push(b)
  }
}

function parseHexCodePoint(hex: string): number | undefined {
  if (!/^[0-9a-fA-F]+$/.test(hex)) return undefined
  const cp = Number.parseInt(hex, 16)
  if (cp > 0x10ffff || (cp >= 0xd800 && cp <= 0xdfff)) return undefined
  return cp
}

/** Decode a Git C-style quoted path (including UTF-8 octal byte escapes). */
export function unquoteGitPath(path: string): string {
  if (path.length < 2 || !path.startsWith('"') || !path.endsWith('"')) {
    return path
  }
  const simpleEscapes: Record<string, number> = {
    a: 0x07,
    b: 0x08,
    f: 0x0c,
    n: 0x0a,
    r: 0x0d,
    t: 0x09,
    v: 0x0b,
    '\\': 0x5c,
    '"': 0x22,
  }
  const bytes: number[] = []
  for (let i = 1; i < path.length - 1; i += 1) {
    const ch = path[i]!
    if (ch === '"' || ch === '\n' || ch === '\r') {
      return path
    }
    if (ch !== '\\') {
      const cp = path.codePointAt(i)!
      pushCodePointUtf8(bytes, cp)
      if (cp > 0xffff) i += 1
      continue
    }
    i += 1
    if (i >= path.length - 1) return path
    const esc = path[i]!
    const mapped = simpleEscapes[esc]
    if (mapped !== undefined) {
      bytes.push(mapped)
      continue
    }
    if (esc === 'x') {
      const hex = path.slice(i + 1, i + 3)
      if (i + 2 >= path.length - 1 || !/^[0-9a-fA-F]{2}$/.test(hex)) return path
      bytes.push(Number.parseInt(hex, 16))
      i += 2
      continue
    }
    if (esc === 'u' || esc === 'U') {
      const width = esc === 'u' ? 4 : 8
      if (i + width >= path.length - 1) return path
      const cp = parseHexCodePoint(path.slice(i + 1, i + 1 + width))
      if (cp === undefined) return path
      pushCodePointUtf8(bytes, cp)
      i += width
      continue
    }
    if (esc >= '0' && esc <= '7') {
      const oct = path.slice(i, i + 3)
      if (i + 2 >= path.length - 1 || !/^[0-7]{3}$/.test(oct)) return path
      const val = Number.parseInt(oct, 8)
      if (val > 255) return path
      bytes.push(val)
      i += 2
      continue
    }
    return path
  }
  return UTF8_DECODER.decode(new Uint8Array(bytes))
}

function stripDiffGitPrefix(token: string, prefix: string): string | undefined {
  const quotedPrefix = `"${prefix}`
  if (token.startsWith(quotedPrefix)) {
    return `"${token.slice(quotedPrefix.length)}`
  }
  if (token.startsWith(prefix)) {
    return token.slice(prefix.length)
  }
  return undefined
}

function splitDiffGitPaths(line: string): Readonly<{ oldPath: string; newPath: string }> | undefined {
  const match = DIFF_GIT_HEADER_PATTERN.exec(line)
  if (!match) return undefined
  const oldToken = stripDiffGitPrefix(match[1]!, 'a/')
  const newToken = stripDiffGitPrefix(match[2]!, 'b/')
  if (oldToken === undefined || newToken === undefined) return undefined
  return {
    oldPath: unquoteGitPath(oldToken),
    newPath: unquoteGitPath(newToken),
  }
}

function plainDiffPath(rawValue: string): string {
  let value = rawValue.endsWith('\r') ? rawValue.slice(0, -1) : rawValue
  if (value.startsWith('"')) {
    let end = 1
    let escaped = false
    while (end < value.length) {
      if (escaped) {
        escaped = false
      } else if (value[end] === '\\') {
        escaped = true
      } else if (value[end] === '"') {
        break
      }
      end += 1
    }
    if (end < value.length) {
      value = value.slice(0, end + 1)
    }
  } else {
    const tabIndex = value.indexOf('\t')
    if (tabIndex >= 0) {
      value = value.slice(0, tabIndex)
    }
  }
  if (value === '/dev/null') return value
  return unquoteGitPath(value)
}

function parseHunkCount(raw: string | undefined): number {
  if (raw === undefined || raw === '') return 1
  const parsed = Number.parseInt(raw, 10)
  return Number.isFinite(parsed) && parsed >= 0 ? parsed : -1
}

export function findDiffLineRange(
  diffText: string,
  file: string | undefined,
  targetLine: number | undefined,
): TextRange | undefined {
  if (!diffText.length || typeof targetLine !== 'number' || !Number.isInteger(targetLine) || targetLine < 1) {
    return undefined
  }
  const targetFile = optionalTrimmedString(file)
  const lines = normalizeLineEndings(diffText).split('\n')
  let currentFile: { oldPath: string; newPath: string; deleted: boolean; binary: boolean } | undefined
  let inGitMetadata = false
  let inHunk = false
  let currentNewLine = 0
  let remainingOld = 0
  let remainingNew = 0

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i]!
    if (line.startsWith('diff --git ')) {
      const gitPaths = splitDiffGitPaths(line)
      if (!gitPaths) {
        currentFile = undefined
        inHunk = false
        inGitMetadata = false
        continue
      }
      currentFile = { oldPath: gitPaths.oldPath, newPath: gitPaths.newPath, deleted: false, binary: false }
      inHunk = false
      inGitMetadata = true
      continue
    }
    if (!inHunk && line.startsWith('--- ') && i + 1 < lines.length && lines[i + 1]!.startsWith('+++ ')) {
      let oldPath = plainDiffPath(line.slice(4))
      let newPath = plainDiffPath(lines[i + 1]!.slice(4))
      if (currentFile && inGitMetadata) {
        if (oldPath.startsWith('a/')) oldPath = oldPath.slice(2)
        if (newPath.startsWith('b/')) newPath = newPath.slice(2)
        currentFile.oldPath = oldPath
        currentFile.newPath = newPath
        currentFile.deleted = newPath === '/dev/null'
        inGitMetadata = false
        i += 1
        continue
      }
      if (inGitMetadata) {
        continue
      }
      const oldUsesGitPrefix = oldPath.startsWith('a/')
      const newUsesGitPrefix = newPath.startsWith('b/')
      if ((oldUsesGitPrefix || oldPath === '/dev/null') && newUsesGitPrefix) {
        newPath = newPath.slice(2)
      }
      if ((newUsesGitPrefix || newPath === '/dev/null') && oldUsesGitPrefix) {
        oldPath = oldPath.slice(2)
      }
      if (oldPath === '' || newPath === '') {
        currentFile = undefined
        continue
      }
      currentFile = { oldPath, newPath, deleted: newPath === '/dev/null', binary: false }
      inHunk = false
      inGitMetadata = false
      i += 1
      continue
    }
    if (!currentFile) {
      continue
    }
    if (!inHunk) {
      if (line.startsWith('deleted file mode')) {
        currentFile.deleted = true
        continue
      }
      if (line.startsWith('Binary files ') || line === 'GIT binary patch') {
        currentFile.binary = true
        continue
      }
      if (line.startsWith('rename from ')) {
        currentFile.oldPath = unquoteGitPath(line.slice('rename from '.length))
        continue
      }
      if (line.startsWith('rename to ')) {
        currentFile.newPath = unquoteGitPath(line.slice('rename to '.length))
        continue
      }
      if (line.startsWith('@@ ')) {
        const hunkMatch = UNIFIED_HUNK_HEADER_PATTERN.exec(line)
        if (hunkMatch) {
          const nextStart = Number.parseInt(hunkMatch[3]!, 10)
          const oldCount = parseHunkCount(hunkMatch[2])
          const newCount = parseHunkCount(hunkMatch[4])
          if (Number.isFinite(nextStart) && oldCount >= 0 && newCount >= 0) {
            currentNewLine = nextStart
            remainingOld = oldCount
            remainingNew = newCount
            inHunk = remainingOld > 0 || remainingNew > 0
            inGitMetadata = false
          }
        }
      }
      continue
    }

    if (line.startsWith('\\')) {
      continue
    }
    const fileMatchable = !currentFile.deleted && !currentFile.binary && (!targetFile || currentFile.newPath === targetFile)
    if (line.startsWith('+')) {
      if (fileMatchable && currentNewLine === targetLine) {
        return lineRangeForLine(diffText, i + 1)
      }
      currentNewLine += 1
      remainingNew -= 1
    } else if (line.startsWith('-')) {
      remainingOld -= 1
    } else {
      if ((line.startsWith(' ') || line === '') && fileMatchable && currentNewLine === targetLine) {
        return lineRangeForLine(diffText, i + 1)
      }
      if (line.startsWith(' ') || line === '') {
        currentNewLine += 1
      }
      remainingOld -= 1
      remainingNew -= 1
    }
    if (remainingOld <= 0 && remainingNew <= 0) {
      inHunk = false
    }
  }
  return undefined
}

/** Return true when the live editor state still matches the reviewed snapshot. */
export function isSnapshotCurrent(snapshot: WorkspaceSnapshot, current: WorkspaceSnapshot): boolean {
  if (snapshot.mode !== current.mode) return false
  if (snapshot.text !== current.text) return false
  if (snapshot.mode === 'code' && snapshot.filename !== current.filename) return false
  return true
}

/** Resolve a jump target only when the current editor state matches the submitted snapshot. */
export function resolveFindingJumpRange(
  snapshot: WorkspaceSnapshot,
  current: WorkspaceSnapshot,
  finding: WorkspaceFinding,
): TextRange | undefined {
  if (!isSnapshotCurrent(snapshot, current)) return undefined
  const line = safeLineNumber(finding.line)
  if (snapshot.mode === 'code') {
    if (line === undefined) return undefined
    return lineRangeForLine(snapshot.text, line)
  }
  return findDiffLineRange(snapshot.text, optionalTrimmedString(finding.file), line)
}

/** Strictly decode raw file bytes as UTF-8 and enforce NUL-byte and length guards. */
export function decodeUtf8FileBytes(bytes: ArrayBuffer | Uint8Array): string {
  const view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes)
  let text: string
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(view)
  } catch {
    throw new Error('Selected file is not valid UTF-8; convert the file to UTF-8 and retry.')
  }
  if (hasBinaryContent(text)) {
    throw new Error('Binary-looking file rejected (contains NUL bytes). Open a plain-text source file.')
  }
  if (text.length > MAX_WORKSPACE_CHARS) {
    throw new Error(
      `Selected file has ${text.length.toLocaleString('en-US')} characters, exceeding the ${MAX_WORKSPACE_CHARS.toLocaleString('en-US')}-character limit.`,
    )
  }
  return text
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

function formatFindingLocation(finding: WorkspaceFinding | undefined, fallbackFilename?: string): string {
  const file = optionalTrimmedString(finding?.file) ?? optionalTrimmedString(fallbackFilename)
  const line = safeLineNumber(finding?.line)
  if (file) {
    return `${file}${line !== undefined ? `:${line}` : ''}`
  }
  if (line !== undefined) {
    return `line ${line}`
  }
  return 'Location not reported'
}

export function buildFixPrompt(finding: WorkspaceFinding, filename?: string): string {
  const severity = collapseMarkdownNewlines(safeSeverityLabel(finding?.severity))
  const location = collapseMarkdownNewlines(formatFindingLocation(finding, filename))
  const title = collapseMarkdownNewlines(safeFindingTitle(finding?.title))
  const lines = [
    'Fix the following Veriforge review finding:',
    '',
    `- Severity: ${severity}`,
    `- Location: ${location}`,
    `- Finding: ${title}`,
  ]
  if (isSecurityFinding(finding)) {
    const sourceText = finding.source === 'dependency' ? 'Dependency check' : 'Runtime check'
    lines.push(`- Source: ${sourceText} (${collapseMarkdownNewlines(finding.ruleId)})`)
    if (finding.packageName) {
      const pkgName = collapseMarkdownNewlines(finding.packageName)
      const pkgVer = finding.packageVersion ? collapseMarkdownNewlines(finding.packageVersion) : ''
      lines.push(`- Package: ${pkgName}${pkgVer ? `@${pkgVer}` : ''}`)
    }
    if (finding.vulnerabilityId) {
      const vulnId = collapseMarkdownNewlines(finding.vulnerabilityId)
      lines.push(`- Advisory: ${vulnId} (${buildOsvAdvisoryUrl(vulnId)})`)
    }
    const remediation = optionalTrimmedString(finding.remediation)
    if (remediation) {
      lines.push(`- Remediation: ${collapseMarkdownNewlines(remediation)}`)
    }
  }
  const evidence = optionalTrimmedString(finding?.evidence)
  if (evidence) {
    const fence = markdownFenceFor(evidence)
    lines.push('', 'Quoted evidence:', fence, evidence, fence)
  }
  lines.push(
    '',
    'Instructions:',
    '1. Fix the root cause rather than masking or silencing the symptom.',
    '2. Keep existing intended behavior intact for valid inputs.',
    '3. Add or adjust a focused regression test that fails before the fix and passes after.',
    '4. Do not weaken security checks, validation, or error handling.',
  )
  return lines.join('\n')
}

function formatDependencyStatusSummary(securityResult: SecurityCheckResult): string {
  const dep = securityResult.dependencyStatus
  if (!dep.manifestKind) {
    return 'No dependency manifest detected (package.json, go.mod, Cargo.toml, requirements.txt) — dependency check skipped.'
  }
  const pkgWord = dep.vulnerablePackages === 1 ? 'package' : 'packages'
  return `Dependencies (${dep.manifestKind} / ${dep.ecosystem}): ${dep.dependenciesFound} found, ${dep.queried} queried via OSV.dev, ${dep.vulnerablePackages} vulnerable ${pkgWord} — OSV lookup ${dep.lookup}.`
}

function formatRuntimeStatusSummary(securityResult: SecurityCheckResult): string {
  const rt = securityResult.runtimeStatus
  const lineWord = rt.linesScanned === 1 ? 'line' : 'lines'
  const findingWord = rt.findingsCount === 1 ? 'finding' : 'findings'
  return `Runtime checks: scanned ${rt.linesScanned} ${lineWord} (${rt.findingsCount} ${findingWord}${rt.truncated ? ', capped' : ''}).`
}

function emptySecurityFindingsMessage(securityResult: SecurityCheckResult): string {
  if (securityResult.dependencyStatus.lookup === 'failed') {
    return 'No static findings from deterministic checks. OSV.dev dependency lookup failed, so dependency vulnerabilities could not be verified.'
  }
  return 'No dependency or runtime findings from deterministic checks. Deterministic checks can miss issues and do not guarantee the code is secure.'
}

export function buildMarkdownReport(
  result: WorkspaceReviewResult | undefined,
  sourceLabel: string,
  securityResult?: SecurityCheckResult,
  reviewStatusNote?: string,
): string {
  const hasReviewResult = result !== undefined
  const rawStatus = hasReviewResult ? (optionalTrimmedString(result?.status) ?? 'unknown') : undefined
  const status = rawStatus ? collapseMarkdownNewlines(rawStatus) : undefined
  const reviewFindings =
    hasReviewResult && status === 'completed' ? sanitizeFindings(result?.findings) : []
  const securityFindings = securityResult ? [...securityResult.findings] : []
  const findings: WorkspaceFinding[] = [...reviewFindings, ...securityFindings]
  const warnings = hasReviewResult ? sanitizeWarnings(result?.warnings) : undefined
  const coverage = hasReviewResult ? sanitizeCoverage(result?.coverage) : undefined
  const counts = countFindingsBySeverity(findings)
  const knownTotal = counts.critical + counts.high + counts.medium + counts.low + counts.info
  const unknownCount = findings.length - knownTotal
  const label = collapseMarkdownNewlines(optionalTrimmedString(sourceLabel) ?? 'Workspace input')

  const lines = ['# Veriforge Workspace Review Report', '', `- Source: ${label}`]

  if (hasReviewResult) {
    const jobId = collapseMarkdownNewlines(optionalTrimmedString(result?.job_id) ?? 'unknown')
    const filesReviewed =
      typeof result?.files_reviewed === 'number' && Number.isFinite(result.files_reviewed)
        ? Math.max(0, Math.trunc(result.files_reviewed))
        : 0
    const modelStatus = optionalTrimmedString(result?.model_status)
    const model = optionalTrimmedString(result?.model)
    const truncated = Boolean(result?.truncated)
    lines.push(
      `- Job ID: ${jobId}`,
      `- Status: ${collapseMarkdownNewlines(status ?? 'unknown')}`,
      `- Files reviewed: ${filesReviewed}`,
      `- Model: ${collapseMarkdownNewlines(modelSummary(modelStatus, model))}`,
      `- Truncated input: ${truncated ? 'yes' : 'no'}`,
    )
    if (coverage) {
      lines.push(`- ${openReviewCoverageSummary(coverage)}`)
    }
  } else if (optionalTrimmedString(reviewStatusNote)) {
    lines.push(`- Review core: ${collapseMarkdownNewlines(optionalTrimmedString(reviewStatusNote)!)}`)
  } else {
    lines.push('- Mode: Security checks only (client-side runtime scan + OSV.dev dependency lookup)')
  }

  lines.push(
    '',
    securityResult
      ? '> Note: Submitted code was analyzed statically and was never executed. Only manifest package names and versions (not source code) are sent to OSV.dev from the browser.'
      : '> Note: Submitted code was analyzed statically by the Veriforge review core and was never executed.',
    '',
    '## Summary',
    '',
    `- Total findings: ${findings.length}`,
    unknownCount > 0
      ? `- Severity counts: critical ${counts.critical}, high ${counts.high}, medium ${counts.medium}, low ${counts.low}, info ${counts.info}, unknown ${unknownCount}`
      : `- Severity counts: critical ${counts.critical}, high ${counts.high}, medium ${counts.medium}, low ${counts.low}, info ${counts.info}`,
  )

  if (securityResult) {
    lines.push(
      '',
      '## Security checks status',
      '',
      `- ${formatDependencyStatusSummary(securityResult)}`,
      `- ${formatRuntimeStatusSummary(securityResult)}`,
    )
    for (const note of [...securityResult.dependencyStatus.notes, ...securityResult.runtimeStatus.notes]) {
      lines.push(`- Note: ${collapseMarkdownNewlines(note)}`)
    }
    lines.push(
      '- Disclaimer: Deterministic checks can miss issues and can false-positive; review-core findings remain primary.',
    )
  }

  if (warnings?.length) {
    lines.push('', '## Warnings', '')
    for (const warning of warnings) {
      lines.push(`- ${collapseMarkdownNewlines(warning)}`)
    }
  }

  lines.push('', '## Findings', '')
  if (hasReviewResult && status !== 'completed' && !findings.length) {
    lines.push(`The review ended with status \`${status}\` before findings were returned.`)
  } else if (!findings.length) {
    if (hasReviewResult) {
      lines.push(emptyFindingsMessage(optionalTrimmedString(result?.model_status)))
      if (securityResult) {
        lines.push('', emptySecurityFindingsMessage(securityResult))
      }
    } else if (securityResult) {
      lines.push(emptySecurityFindingsMessage(securityResult))
    }
  } else {
    if (hasReviewResult && status !== 'completed') {
      lines.push(
        `The review core ended with status \`${status}\` before returning findings; deterministic security findings are listed below.`,
        '',
      )
    }
    const sorted = sortFindingsBySeverity(findings)
    sorted.forEach((finding, index) => {
      const title = collapseMarkdownNewlines(safeFindingTitle(finding.title))
      const severity = collapseMarkdownNewlines(safeSeverityLabel(finding.severity))
      lines.push(`### ${index + 1}. [${severity.toUpperCase()}] ${title}`)
      lines.push('')
      lines.push(`- Severity: ${severity}`)
      if (securityResult) {
        if (isSecurityFinding(finding)) {
          const sourceText = finding.source === 'dependency' ? 'Dependency check' : 'Runtime check'
          lines.push(`- Source: ${sourceText} (${collapseMarkdownNewlines(finding.ruleId)})`)
        } else {
          lines.push('- Source: Review core')
        }
      }
      lines.push(`- Location: ${collapseMarkdownNewlines(formatFindingLocation(finding))}`)
      if (finding.citation_verified === true) {
        lines.push('- Citation: verified')
      }
      if (isSecurityFinding(finding)) {
        if (finding.vulnerabilityId) {
          const vulnId = collapseMarkdownNewlines(finding.vulnerabilityId)
          lines.push(`- Advisory: ${vulnId} (${buildOsvAdvisoryUrl(vulnId)})`)
        }
        const remediation = optionalTrimmedString(finding.remediation)
        if (remediation) {
          lines.push(`- Remediation: ${collapseMarkdownNewlines(remediation)}`)
        }
      }
      const evidence = optionalTrimmedString(finding.evidence)
      if (evidence) {
        const fence = markdownFenceFor(evidence)
        lines.push('', fence, evidence, fence)
      }
      lines.push('')
    })
  }
  return `${lines.join('\n').trimEnd()}\n`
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

function badge(text: string, className: string): HTMLSpanElement {
  return el('span', text, `badge ${className}`)
}

async function readJson(response: Response): Promise<unknown> {
  try {
    return await response.json()
  } catch {
    return undefined
  }
}

export function assertOpenReviewResult(payload: unknown): WorkspaceReviewResult {
  if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) {
    throw new Error('The review service returned an unexpected response.')
  }
  const record = payload as Record<string, unknown>
  const jobId = optionalTrimmedString(record.job_id)
  const status = optionalTrimmedString(record.status)
  if (!jobId || !status) {
    throw new Error('The review service returned an incomplete response.')
  }
  const findings = sanitizeFindings(record.findings)
  const warnings = sanitizeWarnings(record.warnings)
  const coverage = sanitizeCoverage(record.coverage)
  const filesReviewed =
    typeof record.files_reviewed === 'number' && Number.isFinite(record.files_reviewed) && record.files_reviewed >= 0
      ? Math.trunc(record.files_reviewed)
      : 0
  const truncated = typeof record.truncated === 'boolean' ? record.truncated : false
  const modelStatus = optionalTrimmedString(record.model_status)
  const model = optionalTrimmedString(record.model)

  return {
    ...(record as unknown as WorkspaceReviewResult),
    job_id: jobId,
    status: status as OpenReviewResult['status'],
    findings,
    files_reviewed: filesReviewed,
    truncated,
    model_status: modelStatus,
    model,
    warnings,
    coverage,
  }
}

async function postOpenDiffReview(
  diff: string,
  signal: AbortSignal,
  mode: OpenReviewMode = 'review',
): Promise<WorkspaceReviewResult> {
  let response: Response
  try {
    response = await fetch('/v1/open/reviews', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ diff, mode, wait: false }),
      signal,
    })
  } catch (error) {
    if (signal.aborted) throw error
    throw new Error('The review service could not be reached. Check your connection and try again.')
  }
  const payload = await readJson(response)
  if (!response.ok) {
    throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return assertOpenReviewResult(payload)
}

async function getOpenReview(jobId: string, signal: AbortSignal): Promise<WorkspaceReviewResult> {
  let response: Response
  try {
    response = await fetch(`/v1/open/reviews/${encodeURIComponent(jobId)}`, {
      headers: { Accept: 'application/json' },
      signal,
    })
  } catch (error) {
    if (signal.aborted) throw error
    throw new Error('Lost connection while polling the review service. Try again shortly.')
  }
  const payload = await readJson(response)
  if (!response.ok) {
    throw new Error(openReviewErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return assertOpenReviewResult(payload)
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

export function countLines(text: string): number {
  if (!text.length) return 1
  let lines = 1
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i]
    if (ch === '\n') {
      lines += 1
    } else if (ch === '\r' && text[i + 1] !== '\n') {
      lines += 1
    }
  }
  return lines
}

function scrollEditorToLine(editor: HTMLTextAreaElement, gutter: HTMLElement, lineNumber: number): void {
  const computed = window.getComputedStyle(editor)
  const parsedLineHeight = Number.parseFloat(computed.lineHeight)
  const lineHeight = Number.isFinite(parsedLineHeight) && parsedLineHeight > 0 ? parsedLineHeight : 20
  const parsedPaddingTop = Number.parseFloat(computed.paddingTop)
  const paddingTop = Number.isFinite(parsedPaddingTop) ? parsedPaddingTop : 14
  const targetTop = Math.max(0, paddingTop + (lineNumber - 1) * lineHeight - editor.clientHeight / 3)
  editor.scrollTop = targetTop
  gutter.scrollTop = editor.scrollTop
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

function safeReportFilename(jobId: string): string {
  const cleaned = (typeof jobId === 'string' ? jobId : '').replace(/[^A-Za-z0-9._-]/g, '-') || 'review'
  return `veriforge-${cleaned}.md`
}

export type WorkspaceFocus = 'all' | 'verify' | 'secure'

export type MountWorkspaceOptions = Readonly<{
  focus?: WorkspaceFocus
  onNavigate?: (path: string) => void
}>

export function mountWorkspacePage(
  root: HTMLElement,
  options: MountWorkspaceOptions = {},
): () => void {
  installWorkspaceStyle()
  installWorkbenchStyle()

  const focus: WorkspaceFocus = options.focus ?? 'all'
  let activeTab: WorkbenchTab = defaultTabForFocus(focus)
  const effectiveReviewMode = (): OpenReviewMode =>
    activeTab === 'secure' || focus === 'secure' ? 'security' : 'review'

  const main = el('div', undefined, 'shell workspace-page')

  const headerCopyByFocus: Record<WorkspaceFocus, { eyebrow: string; title: string; copy: string }> = {
    all: {
      eyebrow: 'VERIFORGE / WORKSPACE',
      title: 'Coding Agent, Security Audit & E2B Sandbox',
      copy: 'Switch seamlessly between the multi-file Coding Agent with isolated E2B execution, citation-verified Code & Diff Review, and OSV + runtime Security Audit. Every control runs against live Veriforge endpoints or browser engines.',
    },
    verify: {
      eyebrow: 'VERIFORGE / VERIFY CODE',
      title: 'Verify code & unified diffs',
      copy: 'Paste source code or a unified diff to get citation-verified findings, explicit chunk and file coverage, a local fix prompt, and a downloadable Markdown report. Do not paste secrets or unauthorized code.',
    },
    secure: {
      eyebrow: 'VERIFORGE / SECURITY AUDIT',
      title: 'Dependency audit, runtime scan & security review',
      copy: 'Run client-side OSV.dev vulnerability checks on package.json, go.mod, Cargo.toml, or requirements.txt alongside 9 deterministic runtime security rules, or submit code for AI security-mode review (mode: security).',
    },
  }
  const activeHeaderCopy = headerCopyByFocus[focus]

  const header = el('header', undefined, 'page-header workspace-header')
  header.append(
    el('p', activeHeaderCopy.eyebrow),
    el('h1', activeHeaderCopy.title),
    el('p', activeHeaderCopy.copy, 'workspace-header-copy'),
  )

  const workbenchNotice = el('p', '', 'vf-workbench-notice')
  workbenchNotice.setAttribute('role', 'status')
  workbenchNotice.hidden = true

  const setWorkbenchNotice = (message: string): void => {
    workbenchNotice.textContent = message
    workbenchNotice.hidden = !message
  }

  // CodeRabbit-style horizontal sub-tabs (shown on unified /workspace)
  const tabBar = el('div', undefined, 'vf-workbench-tabs')
  tabBar.setAttribute('role', 'tablist')
  tabBar.setAttribute('aria-label', 'Workspace mode')
  const tabButtons = new Map<WorkbenchTab, HTMLButtonElement>()
  if (focus === 'all') {
    for (const tab of WORKBENCH_TABS) {
      const btn = el('button', tab.label, 'vf-workbench-tab') as HTMLButtonElement
      btn.type = 'button'
      btn.setAttribute('role', 'tab')
      btn.setAttribute('aria-selected', String(tab.id === activeTab))
      btn.title = tab.description
      btn.addEventListener('click', () => {
        setActiveTab(tab.id)
      })
      tabButtons.set(tab.id, btn)
      tabBar.append(btn)
    }
  } else {
    tabBar.hidden = true
  }

  // SecVibe-style Quick-Start Action Cards (100% wired to real Veriforge engines)
  const quickStartGrid = el('div', undefined, 'vf-quickstart-grid')
  quickStartGrid.setAttribute('aria-label', 'Quick start actions')
  for (const card of QUICK_START_CARDS) {
    const btn = el('button', undefined, 'vf-quickstart-card') as HTMLButtonElement
    btn.type = 'button'
    btn.dataset.quickStart = card.id
    const top = el('div', undefined, 'vf-quickstart-top')
    top.append(
      el('span', card.title, 'vf-quickstart-title'),
      el('span', card.badge, 'vf-quickstart-badge'),
    )
    btn.append(
      top,
      el('p', card.description, 'vf-quickstart-desc'),
      el('span', `${card.actionLabel} →`, 'vf-quickstart-cta'),
    )
    btn.addEventListener('click', () => {
      handleQuickStart(card.id)
    })
    quickStartGrid.append(btn)
  }
  const navRow = el('div', undefined, 'workspace-nav')
  const prLink = el('a', 'Review a public GitHub PR (/review)', 'open-entry-link workspace-nav-link')
  prLink.href = '/review'
  navRow.append(prLink)
  header.append(navRow)

  const grid = el('div', undefined, 'workspace-grid')

  // Left pane: editor panel
  const editorPanel = el('section', undefined, 'panel workspace-editor-panel')
  const editorTop = el('div', undefined, 'workspace-toolbar')
  const modeGroup = el('div', undefined, 'workspace-mode-group')
  modeGroup.setAttribute('role', 'group')
  modeGroup.setAttribute('aria-label', 'Input mode')

  const codeModeButton = el('button', 'Code', 'workspace-mode-button') as HTMLButtonElement
  codeModeButton.type = 'button'
  codeModeButton.setAttribute('aria-pressed', 'true')

  const diffModeButton = el('button', 'Unified diff', 'workspace-mode-button') as HTMLButtonElement
  diffModeButton.type = 'button'
  diffModeButton.setAttribute('aria-pressed', 'false')

  modeGroup.append(codeModeButton, diffModeButton)

  const openFileButton = el('button', 'Open file', 'secondary-button workspace-compact-button') as HTMLButtonElement
  openFileButton.type = 'button'

  const hiddenFileInput = el('input') as HTMLInputElement
  hiddenFileInput.type = 'file'
  hiddenFileInput.hidden = true
  hiddenFileInput.tabIndex = -1
  hiddenFileInput.setAttribute('aria-hidden', 'true')

  editorTop.append(modeGroup, openFileButton, hiddenFileInput)

  const filenameRow = el('div', undefined, 'workspace-filename-row')
  const filenameLabel = el('label', 'Filename', 'workspace-field-label') as HTMLLabelElement
  const filenameInputId = 'workspace-filename-input'
  filenameLabel.htmlFor = filenameInputId
  const filenameInput = el('input', undefined, 'workspace-filename-input') as HTMLInputElement
  filenameInput.id = filenameInputId
  filenameInput.type = 'text'
  filenameInput.value = DEFAULT_WORKSPACE_FILENAME
  filenameInput.placeholder = 'src/main.go'
  filenameInput.autocomplete = 'off'
  filenameInput.spellcheck = false
  filenameRow.append(filenameLabel, filenameInput)

  const filePrivacyNote = el(
    'p',
    'Local files are read in your browser. Review runs send code to Veriforge; security checks inspect code locally and send only manifest package names/versions to OSV.dev.',
    'muted workspace-privacy-note',
  )

  const editorWrap = el('div', undefined, 'workspace-editor-wrap')
  const gutter = el('div', '1', 'workspace-gutter')
  gutter.setAttribute('aria-hidden', 'true')

  const textarea = el('textarea', undefined, 'workspace-textarea') as HTMLTextAreaElement
  textarea.placeholder = CODE_PLACEHOLDER
  textarea.spellcheck = false
  textarea.autocomplete = 'off'
  textarea.setAttribute('autocapitalize', 'off')
  textarea.setAttribute('aria-label', 'Code or unified diff editor')
  textarea.wrap = 'off'

  editorWrap.append(gutter, textarea)

  const statusBar = el('div', undefined, 'workspace-editor-meta')
  const countMeta = el('span', `1 line · 0 / ${MAX_WORKSPACE_CHARS.toLocaleString('en-US')} chars`, 'muted')
  statusBar.append(countMeta)

  const inlineError = el('p', '', 'workspace-inline-error')
  inlineError.setAttribute('role', 'alert')
  inlineError.hidden = true

  const actionRow = el('div', undefined, 'workspace-actions')
  const runButton = el('button', 'Run review', 'primary-button workspace-action-button') as HTMLButtonElement
  runButton.type = 'button'
  const securityButton = el('button', 'Security checks', 'secondary-button workspace-action-button') as HTMLButtonElement
  securityButton.type = 'button'
  const clearButton = el('button', 'Clear', 'secondary-button workspace-action-button') as HTMLButtonElement
  clearButton.type = 'button'
  actionRow.append(runButton, securityButton, clearButton)

  editorPanel.append(editorTop, filenameRow, filePrivacyNote, editorWrap, statusBar, inlineError, actionRow)

  // Right pane: findings panel
  const findingsPanel = el('section', undefined, 'panel workspace-findings-panel')
  findingsPanel.setAttribute('aria-live', 'polite')

  grid.append(editorPanel, findingsPanel)
  let disposeCodingAgent: (() => void) | undefined
  let codingAgentBridge: CodingAgentBridge | undefined
  const codingContainer = el('div', undefined, 'workspace-coding-host')
  if (focus === 'all') {
    disposeCodingAgent = mountCodingAgent(codingContainer, {
      primary: true,
      onReady: (bridge) => {
        codingAgentBridge = bridge
      },
      onAuditActiveFile: (file) => {
        setActiveTab('secure')
        setMode('code')
        filenameInput.value = file.path
        textarea.value = file.content
        drafts.code = file.content
        updateEditorChrome()
        setWorkbenchNotice(`Loaded ${file.path} from Coding Agent and running live OSV + runtime security checks…`)
        securityButton.click()
      },
    })
    main.append(header, tabBar, quickStartGrid, workbenchNotice, codingContainer, grid)
  } else {
    main.append(header, quickStartGrid, workbenchNotice, grid)
  }
  root.replaceChildren(main)

  type ReviewRunState =
    | Readonly<{ kind: 'not_requested' }>
    | Readonly<{ kind: 'running'; statusMessage: string; jobId?: string }>
    | Readonly<{ kind: 'stopped'; jobId?: string }>
    | Readonly<{ kind: 'error'; heading: string; message: string; jobId?: string }>
    | Readonly<{ kind: 'completed'; result: WorkspaceReviewResult }>

  type SecurityRunState =
    | Readonly<{ kind: 'not_requested' }>
    | Readonly<{ kind: 'running' }>
    | Readonly<{ kind: 'completed'; result: SecurityCheckResult }>

  type WorkspaceRunViewState = {
    snapshot: WorkspaceSnapshot
    sourceLabel: string
    reviewState: ReviewRunState
    securityState: SecurityRunState
  }

  // Mutable page state
  let mode: WorkspaceMode = 'code'
  const drafts: Record<WorkspaceMode, string> = { code: '', diff: '' }
  let renderedGutterLines = 1
  let reviewRunning = false
  let securityRunning = false
  let activeRunToken = 0
  let activeReviewController: AbortController | undefined
  let activeSecurityController: AbortController | undefined
  let activeFilter: SeverityFilter = 'all'
  let activeSourceFilter: FindingSourceFilter = 'all'
  let syncJumpAvailability: (() => void) | undefined

  function syncWorkbenchVisibility(): void {
    if (focus === 'all') {
      const showAgent = activeTab === 'agent'
      codingContainer.hidden = !showAgent
      grid.hidden = showAgent
      tabButtons.forEach((btn, id) => {
        btn.setAttribute('aria-selected', String(id === activeTab))
      })
    }
    runButton.textContent = effectiveReviewMode() === 'security' ? 'Run security review' : 'Run review'
  }

  function setActiveTab(nextTab: WorkbenchTab): void {
    if (focus !== 'all') {
      if (nextTab === 'agent') {
        options.onNavigate?.('/workspace')
        return
      }
      if (nextTab === 'verify' && focus !== 'verify') {
        options.onNavigate?.('/verify')
        return
      }
      if (nextTab === 'secure' && focus !== 'secure') {
        options.onNavigate?.('/secure')
        return
      }
      return
    }
    activeTab = nextTab
    syncWorkbenchVisibility()
  }

  function handleQuickStart(id: QuickStartId): void {
    if (id === 'sandbox-fix') {
      if (focus !== 'all' && options.onNavigate) {
        options.onNavigate('/workspace')
        return
      }
      if (focus !== 'all') return
      setActiveTab('agent')
      const seeded = codingAgentBridge?.seedFileIfEmpty(
        STARTER_SNIPPETS.pythonSandbox.path,
        STARTER_SNIPPETS.pythonSandbox.content,
      )
      const active = codingAgentBridge?.getActiveFile()
      const prompt = seeded
        ? STARTER_SNIPPETS.pythonSandbox.prompt
        : `Review ${active?.path ?? 'the active file'} for bugs or edge cases, propose minimal edits, and suggest an E2B sandbox run.`
      codingAgentBridge?.prefillPrompt(prompt, true)
      setWorkbenchNotice(
        seeded
          ? 'Loaded starter snippet main.py into browser memory. Send the turn to the Coding Agent or click Run in sandbox.'
          : `Prefilled Coding Agent prompt for ${active?.path ?? 'your project'}. Review and click Send turn or Run in sandbox.`,
      )
      return
    }

    if (id === 'dependency-scan') {
      if (focus === 'all') setActiveTab('secure')
      setMode('code')
      const loadedSample = !textarea.value.trim()
      if (loadedSample) {
        filenameInput.value = STARTER_SNIPPETS.dependencyManifest.filename
        textarea.value = STARTER_SNIPPETS.dependencyManifest.content
        drafts.code = textarea.value
        updateEditorChrome()
      }
      if (securityButton.disabled) {
        setWorkbenchNotice('A review or security check is already running. Wait for it to finish before starting a dependency scan.')
        return
      }
      setWorkbenchNotice(
        loadedSample
          ? 'Loaded sample package.json manifest and querying live api.osv.dev…'
          : 'Running live OSV.dev dependency lookup and runtime security checks on current editor input…',
      )
      securityButton.click()
      return
    }

    if (id === 'security-audit') {
      if (focus === 'all') setActiveTab('secure')
      setMode('code')
      const loadedSample = !textarea.value.trim()
      if (loadedSample) {
        filenameInput.value = STARTER_SNIPPETS.securityAuditCode.filename
        textarea.value = STARTER_SNIPPETS.securityAuditCode.content
        drafts.code = textarea.value
        updateEditorChrome()
      }
      if (securityButton.disabled) {
        setWorkbenchNotice('A review or security check is already running. Wait for it to finish before starting a security audit.')
        return
      }
      setWorkbenchNotice(
        loadedSample
          ? 'Loaded sample handler.js and running deterministic runtime security checks (no quota used)…'
          : 'Running deterministic runtime security checks and OSV lookup on current editor input…',
      )
      securityButton.click()
      return
    }

    if (id === 'verify-diff') {
      if (focus === 'secure' && options.onNavigate) {
        options.onNavigate('/verify')
        return
      }
      if (focus === 'all') setActiveTab('verify')
      setWorkbenchNotice('Paste source code or a unified diff below and click Run review for citation-verified findings.')
      textarea.focus()
    }
  }
  let currentView: WorkspaceRunViewState | undefined
  let liveReviewStatusNode: HTMLParagraphElement | undefined
  let liveReviewJobNode: HTMLParagraphElement | undefined

  const syncActionButtons = (): void => {
    runButton.disabled = reviewRunning
    securityButton.disabled = securityRunning || reviewRunning
  }

  const currentSnapshot = (): WorkspaceSnapshot => ({
    mode,
    filename: mode === 'code' ? filenameInput.value : undefined,
    text: textarea.value,
  })

  const setInlineError = (message: string): void => {
    inlineError.textContent = message
    inlineError.hidden = !message
  }

  const updateEditorChrome = (): void => {
    const value = textarea.value
    const lines = countLines(value)
    if (lines !== renderedGutterLines) {
      const nums = new Array<string>(lines)
      for (let i = 0; i < lines; i += 1) {
        nums[i] = String(i + 1)
      }
      gutter.textContent = nums.join('\n')
      renderedGutterLines = lines
    }
    const lineLabel = lines === 1 ? '1 line' : `${lines.toLocaleString('en-US')} lines`
    countMeta.textContent = `${lineLabel} · ${value.length.toLocaleString('en-US')} / ${MAX_WORKSPACE_CHARS.toLocaleString('en-US')} chars`
    gutter.scrollTop = textarea.scrollTop
  }

  const setMode = (nextMode: WorkspaceMode): void => {
    if (nextMode === mode) return
    drafts[mode] = textarea.value
    mode = nextMode
    codeModeButton.setAttribute('aria-pressed', String(mode === 'code'))
    diffModeButton.setAttribute('aria-pressed', String(mode === 'diff'))
    const isCode = mode === 'code'
    filenameRow.hidden = !isCode
    filenameInput.disabled = !isCode
    openFileButton.hidden = !isCode
    filePrivacyNote.hidden = !isCode
    textarea.placeholder = isCode ? CODE_PLACEHOLDER : DIFF_PLACEHOLDER
    textarea.value = drafts[mode]
    textarea.scrollTop = 0
    setInlineError('')
    syncJumpAvailability?.()
    updateEditorChrome()
  }

  const jumpToFinding = (finding: WorkspaceFinding, snapshot: WorkspaceSnapshot): void => {
    const currentState = currentSnapshot()
    if (!isSnapshotCurrent(snapshot, currentState)) {
      syncJumpAvailability?.()
      return
    }
    const range = resolveFindingJumpRange(snapshot, currentState, finding)
    if (range) {
      textarea.focus()
      textarea.setSelectionRange(range.start, range.end)
      scrollEditorToLine(textarea, gutter, range.line)
      window.requestAnimationFrame(() => scrollEditorToLine(textarea, gutter, range.line))
      return
    }
    textarea.focus()
  }

  const renderEmptyFindings = (): void => {
    syncJumpAvailability = undefined
    liveReviewStatusNode = undefined
    liveReviewJobNode = undefined
    findingsPanel.replaceChildren(
      el('h2', 'Findings', 'workspace-panel-heading'),
      el('p', 'Findings will appear here after you run a review or security checks.', 'workspace-empty-lead'),
      el(
        'p',
        'Run review submits your code (wrapped as a new-file unified diff) or pasted diff to Veriforge and runs client-side security checks in parallel. Security checks runs deterministic runtime rules and OSV.dev manifest lookup directly from your browser without using review quota.',
        'muted',
      ),
    )
  }

  const renderSecurityStatusBox = (securityState: SecurityRunState): HTMLElement | undefined => {
    if (securityState.kind === 'not_requested') return undefined
    const box = el('div', undefined, 'workspace-security-status')
    if (securityState.kind === 'running') {
      box.append(el('p', 'Running deterministic runtime checks and OSV.dev dependency lookup…', 'muted'))
      return box
    }
    const { result } = securityState
    const depClass =
      result.dependencyStatus.lookup === 'failed' ? 'workspace-security-status-failed' : ''
    box.append(el('p', formatDependencyStatusSummary(result), depClass))
    box.append(el('p', formatRuntimeStatusSummary(result)))

    const combinedNotes = [...result.dependencyStatus.notes, ...result.runtimeStatus.notes].filter(
      (note) =>
        result.dependencyStatus.manifestKind !== undefined ||
        !note.startsWith('No dependency manifest detected'),
    )
    if (combinedNotes.length > 0) {
      const notesList = el('ul', undefined, 'workspace-security-notes')
      for (const note of combinedNotes) {
        notesList.append(el('li', note))
      }
      box.append(notesList)
    }

    box.append(
      el(
        'p',
        'Deterministic checks can miss issues and can false-positive — review-core findings remain primary.',
        'workspace-security-disclaimer',
      ),
    )
    return box
  }

  const renderFindingCard = (
    finding: WorkspaceFinding,
    snapshot: WorkspaceSnapshot,
    jumpButtons: HTMLButtonElement[],
  ): HTMLElement => {
    const article = el('article', undefined, 'finding workspace-finding')
    const top = el('div', undefined, 'finding-header')
    top.append(el('h3', safeFindingTitle(finding.title)))
    const tags = el('div', undefined, 'finding-tags')
    if (isSecurityFinding(finding)) {
      tags.append(
        badge(
          finding.source === 'dependency' ? 'Dependency' : 'Runtime',
          finding.source === 'dependency' ? 'source-dependency' : 'source-runtime',
        ),
      )
    } else {
      tags.append(badge('Review core', 'source-review-core'))
    }
    const safeSeverity = safeSeverityLabel(finding.severity)
    findingBadges({
      ...finding,
      severity: safeSeverity as OpenReviewFinding['severity'],
    }).forEach((text) => {
      tags.append(badge(text, text === 'citation verified' ? 'citation-verified' : `severity-${text}`))
    })
    top.append(tags)
    article.append(top)

    const file = optionalTrimmedString(finding.file)
    const line = safeLineNumber(finding.line)
    if (file || line !== undefined) {
      const locLabel = formatFindingLocation(finding)
      const jumpButton = el('button', locLabel, 'workspace-jump-button') as HTMLButtonElement
      jumpButton.type = 'button'
      jumpButton.title = 'Jump to line in editor'
      jumpButton.addEventListener('click', () => jumpToFinding(finding, snapshot))
      jumpButtons.push(jumpButton)
      article.append(jumpButton)
    } else {
      article.append(el('p', 'Location not reported', 'code-location'))
    }

    const evidence =
      typeof finding.evidence === 'string' && finding.evidence.trim().length > 0 ? finding.evidence : undefined
    if (evidence) {
      const pre = el('pre', undefined, 'workspace-evidence')
      pre.append(el('code', evidence))
      article.append(pre)
    }

    if (isSecurityFinding(finding)) {
      const remediationBlock = el('p', undefined, 'workspace-security-remediation')
      remediationBlock.append(el('strong', 'Remediation: '), document.createTextNode(finding.remediation))
      article.append(remediationBlock)

      if (finding.vulnerabilityId) {
        const advisoryLink = el('a', `OSV advisory: ${finding.vulnerabilityId}`, 'workspace-advisory-link')
        advisoryLink.href = buildOsvAdvisoryUrl(finding.vulnerabilityId)
        advisoryLink.target = '_blank'
        advisoryLink.rel = 'noopener noreferrer'
        article.append(advisoryLink)
      }
    }

    const remediation = el('div', undefined, 'workspace-remediation')
    const remediationNote = el(
      'span',
      'Prompt built locally from this finding (no model-authored patch).',
      'muted workspace-remediation-note',
    )
    const copyButton = el('button', 'Copy fix prompt', 'secondary-button workspace-compact-button') as HTMLButtonElement
    copyButton.type = 'button'

    const fallbackWrap = el('div', undefined, 'workspace-copy-fallback')
    fallbackWrap.hidden = true
    const fallbackNote = el('p', 'Clipboard access was unavailable. Select and copy the fix prompt below.', 'muted')
    const fallbackBox = el('textarea', undefined, 'workspace-copy-textarea') as HTMLTextAreaElement
    fallbackBox.readOnly = true
    fallbackBox.rows = 7
    fallbackBox.setAttribute('aria-label', 'Fix prompt text')
    fallbackWrap.append(fallbackNote, fallbackBox)

    let resetTimer: number | undefined
    copyButton.addEventListener('click', () => {
      const promptText = buildFixPrompt(finding, snapshot.mode === 'code' ? snapshot.filename : undefined)
      const showFallback = (): void => {
        fallbackBox.value = promptText
        fallbackWrap.hidden = false
        fallbackBox.focus()
        fallbackBox.select()
      }
      if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') {
        showFallback()
        return
      }
      void navigator.clipboard
        .writeText(promptText)
        .then(() => {
          fallbackWrap.hidden = true
          copyButton.textContent = 'Copied fix prompt'
          if (resetTimer !== undefined) window.clearTimeout(resetTimer)
          resetTimer = window.setTimeout(() => {
            copyButton.textContent = 'Copy fix prompt'
            resetTimer = undefined
          }, 2000)
        })
        .catch(() => {
          showFallback()
        })
    })

    remediation.append(copyButton, remediationNote)
    article.append(remediation, fallbackWrap)
    return article
  }

  const updateLiveReviewBanner = (statusMessage: string, jobId?: string): void => {
    if (currentView && currentView.reviewState.kind === 'running') {
      currentView.reviewState = {
        kind: 'running',
        statusMessage,
        jobId: jobId ?? currentView.reviewState.jobId,
      }
    }
    if (liveReviewStatusNode && liveReviewStatusNode.textContent !== statusMessage) {
      liveReviewStatusNode.textContent = statusMessage
    }
    const effectiveJobId = jobId ?? (currentView?.reviewState.kind === 'running' ? currentView.reviewState.jobId : undefined)
    if (liveReviewJobNode && effectiveJobId) {
      const label = `Job ${effectiveJobId}`
      if (liveReviewJobNode.textContent !== label) liveReviewJobNode.textContent = label
      liveReviewJobNode.hidden = false
    }
  }

  const renderWorkspaceView = (view: WorkspaceRunViewState): void => {
    syncJumpAvailability = undefined
    liveReviewStatusNode = undefined
    liveReviewJobNode = undefined
    findingsPanel.replaceChildren()

    const { snapshot, sourceLabel, reviewState, securityState } = view
    const completedReview =
      reviewState.kind === 'completed' ? reviewState.result : undefined
    const completedSecurity =
      securityState.kind === 'completed' ? securityState.result : undefined

    const reviewFindings =
      completedReview && completedReview.status === 'completed'
        ? sanitizeFindings(completedReview.findings)
        : []
    const securityFindings = completedSecurity ? [...completedSecurity.findings] : []
    const findings: WorkspaceFinding[] = [...reviewFindings, ...securityFindings]

    const headerRow = el('div', undefined, 'workspace-result-header')
    let headingText = 'Findings'
    if (reviewState.kind === 'running') {
      headingText = completedSecurity ? 'Findings (review in progress)' : 'Review in progress'
    } else if (reviewState.kind === 'stopped' && !completedSecurity) {
      headingText = 'Stopped waiting'
    } else if (reviewState.kind === 'error' && !completedSecurity) {
      headingText = reviewState.heading
    } else if (completedReview && completedReview.status !== 'completed') {
      headingText = `Review ${completedReview.status}`
    } else if (reviewState.kind === 'not_requested') {
      headingText = securityState.kind === 'running' ? 'Running security checks' : 'Security checks'
    }
    headerRow.append(el('h2', headingText, 'workspace-panel-heading'))

    const canSendToAgent = focus === 'all' && codingAgentBridge !== undefined && findings.length > 0
    if (canSendToAgent) {
      const sendToAgentBtn = el('button', 'Fix in Coding Agent', 'secondary-button workspace-compact-button') as HTMLButtonElement
      sendToAgentBtn.type = 'button'
      sendToAgentBtn.addEventListener('click', () => {
        if (!codingAgentBridge) return
        const targetPath = snapshot.mode === 'code' ? (snapshot.filename?.trim() || DEFAULT_WORKSPACE_FILENAME) : 'changes.diff'
        try {
          codingAgentBridge.upsertFile(targetPath, snapshot.text)
        } catch {
          // If filename violates coding-agent path policy (e.g. secret-like name), keep prompt-only handoff.
        }
        const prompt = buildAuditFixPrompt(
          targetPath,
          findings.map((item) => ({
            severity: item.severity,
            title: item.title,
            line: item.line,
            remediation: isSecurityFinding(item) ? item.remediation : undefined,
          })),
        )
        setActiveTab('agent')
        codingAgentBridge.prefillPrompt(prompt, true)
        setWorkbenchNotice(`Prepared Coding Agent fix prompt with ${findings.length} verified findings for ${targetPath}.`)
      })
      headerRow.append(sendToAgentBtn)
    }

    const canDownload =
      (completedReview !== undefined && completedReview.status === 'completed') ||
      completedSecurity !== undefined
    if (canDownload) {
      const downloadButton = el('button', 'Download report (.md)', 'secondary-button workspace-compact-button') as HTMLButtonElement
      downloadButton.type = 'button'
      downloadButton.addEventListener('click', () => {
        const reviewNote =
          reviewState.kind === 'running'
            ? `In progress${reviewState.jobId ? ` (job ${reviewState.jobId})` : ''}; only completed security findings are included.`
            : reviewState.kind === 'stopped'
              ? `Stopped waiting${reviewState.jobId ? ` (job ${reviewState.jobId})` : ''}; only completed security findings are included.`
              : reviewState.kind === 'error'
                ? `${reviewState.heading} (${reviewState.message}); only completed security findings are included.`
                : undefined
        const markdown = buildMarkdownReport(completedReview, sourceLabel, completedSecurity, reviewNote)
        const reportName = completedReview
          ? safeReportFilename(completedReview.job_id)
          : safeReportFilename(`security-${sourceLabel}`)
        downloadMarkdownFile(reportName, markdown)
      })
      headerRow.append(downloadButton)
    }

    const summary = el('div', undefined, 'workspace-result-summary')
    summary.append(headerRow)

    if (completedReview) {
      const fileWord = completedReview.files_reviewed === 1 ? 'file' : 'files'
      const summaryParts = [
        `status ${completedReview.status}`,
        `${completedReview.files_reviewed} ${fileWord} reviewed`,
        `model ${modelSummary(completedReview.model_status, completedReview.model)}`,
      ]
      if (completedReview.truncated) summaryParts.push('truncated input')
      summaryParts.push(`job ${completedReview.job_id}`)
      summary.append(el('p', summaryParts.join(' · '), 'muted workspace-summary-meta'))
      const coverage = sanitizeCoverage(completedReview.coverage)
      if (coverage) {
        summary.append(el('p', openReviewCoverageSummary(coverage), 'open-coverage'))
      }
    }
    findingsPanel.append(summary)

    if (reviewState.kind === 'running') {
      const runningBox = el('div', undefined, 'workspace-running-box')
      const statusNode = el('p', reviewState.statusMessage, 'muted')
      const jobNode = el('p', reviewState.jobId ? `Job ${reviewState.jobId}` : '', 'code-location')
      jobNode.hidden = !reviewState.jobId
      liveReviewStatusNode = statusNode
      liveReviewJobNode = jobNode
      const stopButton = el('button', 'Stop waiting', 'secondary-button workspace-compact-button') as HTMLButtonElement
      stopButton.type = 'button'
      stopButton.addEventListener('click', () => {
        if (!reviewRunning) return
        const latestJobId =
          currentView?.reviewState.kind === 'running' ? currentView.reviewState.jobId : reviewState.jobId
        activeReviewController?.abort()
        activeReviewController = undefined
        reviewRunning = false
        syncActionButtons()
        if (currentView) {
          currentView.reviewState = { kind: 'stopped', jobId: latestJobId }
          renderWorkspaceView(currentView)
        }
      })
      runningBox.append(statusNode, jobNode, stopButton)
      findingsPanel.append(runningBox)
    } else if (reviewState.kind === 'stopped') {
      const stoppedBox = el('div', undefined, 'workspace-running-box')
      stoppedBox.append(
        el(
          'p',
          reviewState.jobId
            ? `Stopped polling for job ${reviewState.jobId}. The server job was not cancelled and may still finish in the background.`
            : 'Stopped waiting in this browser tab. If the submission reached the server, that job was not cancelled and may still finish.',
          'muted',
        ),
      )
      if (reviewState.jobId) {
        stoppedBox.append(el('p', `Job ${reviewState.jobId}`, 'code-location'))
      }
      findingsPanel.append(stoppedBox)
    } else if (reviewState.kind === 'error') {
      const errorBox = el('div', undefined, 'workspace-running-box')
      if (completedSecurity) {
        errorBox.append(el('p', `${reviewState.heading}: ${reviewState.message}`, 'workspace-error-copy'))
      } else {
        errorBox.append(el('p', reviewState.message, 'workspace-error-copy'))
      }
      if (reviewState.jobId) {
        errorBox.append(el('p', `Job ${reviewState.jobId}`, 'code-location'))
      }
      findingsPanel.append(errorBox)
    }

    if (completedReview) {
      const warnings = sanitizeWarnings(completedReview.warnings)
      if (warnings?.length) {
        const warningsBox = el('div', undefined, 'open-warnings')
        warnings.forEach((warning) => warningsBox.append(el('p', warning)))
        findingsPanel.append(warningsBox)
      }
      if (completedReview.status !== 'completed') {
        findingsPanel.append(
          el(
            'p',
            completedReview.status === 'failed'
              ? 'The review failed before findings were returned.'
              : 'The review was cancelled before findings were returned.',
            'muted',
          ),
        )
      }
    }

    const securityStatusBox = renderSecurityStatusBox(securityState)
    if (securityStatusBox) {
      findingsPanel.append(securityStatusBox)
    }

    const hasSettledFindingsSource =
      (completedReview !== undefined && completedReview.status === 'completed') ||
      completedSecurity !== undefined

    if (!hasSettledFindingsSource) {
      return
    }

    if (!findings.length) {
      if (completedReview && completedReview.status === 'completed') {
        const emptyClass =
          completedReview.model_status === 'reviewed' ? 'open-no-findings' : 'workspace-empty-nonreviewed'
        findingsPanel.append(el('p', emptyFindingsMessage(completedReview.model_status), emptyClass))
      }
      if (completedSecurity) {
        const secEmptyClass =
          completedSecurity.dependencyStatus.lookup === 'failed'
            ? 'workspace-empty-nonreviewed'
            : 'muted'
        findingsPanel.append(el('p', emptySecurityFindingsMessage(completedSecurity), secEmptyClass))
      }
      return
    }

    const counts = countFindingsBySeverity(findings)
    const knownTotal = WORKSPACE_SEVERITIES.reduce((sum, severity) => sum + counts[severity], 0)
    const unknownCount = findings.length - knownTotal
    const presentSeverities = WORKSPACE_SEVERITIES.filter((severity) => counts[severity] > 0)
    if (activeFilter !== 'all' && !presentSeverities.includes(activeFilter)) {
      activeFilter = 'all'
    }
    if (
      activeSourceFilter !== 'all' &&
      filterFindingsBySource(findings, activeSourceFilter).length === 0
    ) {
      activeSourceFilter = 'all'
    }

    const chipRow = el('div', undefined, 'workspace-severity-chips')
    presentSeverities.forEach((severity) => {
      chipRow.append(badge(`${counts[severity]} ${severity}`, `severity-${severity}`))
    })
    if (unknownCount > 0) {
      chipRow.append(badge(`${unknownCount} unknown`, 'severity-unknown'))
    }
    findingsPanel.append(chipRow)

    const staleNotice = el(
      'p',
      'Input changed since this run; re-run to refresh line links.',
      'workspace-stale-notice',
    )
    staleNotice.hidden = true

    const sourceBar = el('div', undefined, 'vf-source-filter-bar')
    sourceBar.setAttribute('role', 'group')
    sourceBar.setAttribute('aria-label', 'Filter findings by source')
    const sourceButtons: Array<{ button: HTMLButtonElement; value: FindingSourceFilter }> = []

    const filterBar = el('div', undefined, 'workspace-filter-bar')
    filterBar.setAttribute('role', 'group')
    filterBar.setAttribute('aria-label', 'Filter findings by severity')

    const list = el('div', undefined, 'finding-list')
    const filterButtons: Array<{ button: HTMLButtonElement; value: SeverityFilter }> = []
    let jumpButtons: HTMLButtonElement[] = []

    const updateJumpAvailability = (): void => {
      const current = isSnapshotCurrent(snapshot, currentSnapshot())
      staleNotice.hidden = current
      for (const button of jumpButtons) {
        button.disabled = !current
        button.setAttribute('aria-disabled', String(!current))
        button.title = current
          ? 'Jump to line in editor'
          : 'Input changed since this run; re-run to refresh line links.'
      }
    }
    syncJumpAvailability = updateJumpAvailability

    const paintFilteredList = (): void => {
      sourceButtons.forEach(({ button, value }) => {
        button.setAttribute('aria-pressed', String(activeSourceFilter === value))
      })
      filterButtons.forEach(({ button, value }) => {
        button.setAttribute('aria-pressed', String(activeFilter === value))
      })
      jumpButtons = []
      const bySource = filterFindingsBySource(findings, activeSourceFilter)
      const visibleFindings = filterFindingsBySeverity(bySource, activeFilter)
      if (!visibleFindings.length) {
        list.replaceChildren(el('p', 'No findings match the current source and severity filters.', 'muted'))
      } else {
        list.replaceChildren(
          ...visibleFindings.map((finding) => renderFindingCard(finding, snapshot, jumpButtons)),
        )
      }
      updateJumpAvailability()
    }

    for (const sourceOpt of FINDING_SOURCE_FILTERS) {
      const count = filterFindingsBySource(findings, sourceOpt.id).length
      if (sourceOpt.id !== 'all' && count === 0) continue
      const btn = el('button', `${sourceOpt.label} (${count})`, 'vf-source-filter-pill') as HTMLButtonElement
      btn.type = 'button'
      btn.setAttribute('aria-pressed', String(activeSourceFilter === sourceOpt.id))
      btn.addEventListener('click', () => {
        if (activeSourceFilter === sourceOpt.id) return
        activeSourceFilter = sourceOpt.id
        paintFilteredList()
      })
      sourceButtons.push({ button: btn, value: sourceOpt.id })
      sourceBar.append(btn)
    }

    const makeFilterButton = (label: string, value: SeverityFilter): HTMLButtonElement => {
      const button = el('button', label, 'workspace-filter-button') as HTMLButtonElement
      button.type = 'button'
      button.setAttribute('aria-pressed', String(activeFilter === value))
      button.addEventListener('click', () => {
        if (activeFilter === value) return
        activeFilter = value
        paintFilteredList()
      })
      filterButtons.push({ button, value })
      return button
    }

    filterBar.append(makeFilterButton(`All (${findings.length})`, 'all'))
    presentSeverities.forEach((severity) => {
      const label = `${severity[0]!.toUpperCase()}${severity.slice(1)} (${counts[severity]})`
      filterBar.append(makeFilterButton(label, severity))
    })
    if (sourceButtons.length > 1) {
      findingsPanel.append(staleNotice, sourceBar, filterBar, list)
    } else {
      findingsPanel.append(staleNotice, filterBar, list)
    }
    paintFilteredList()
  }

  // Event listeners
  codeModeButton.addEventListener('click', () => setMode('code'))
  diffModeButton.addEventListener('click', () => setMode('diff'))

  textarea.addEventListener('input', () => {
    drafts[mode] = textarea.value
    setInlineError('')
    syncJumpAvailability?.()
    updateEditorChrome()
  })

  textarea.addEventListener('scroll', () => {
    gutter.scrollTop = textarea.scrollTop
  })

  textarea.addEventListener('keydown', (event) => {
    if (event.key === 'Tab' && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey) {
      event.preventDefault()
      const start = textarea.selectionStart
      const end = textarea.selectionEnd
      const scrollTop = textarea.scrollTop
      const scrollLeft = textarea.scrollLeft
      textarea.value = `${textarea.value.slice(0, start)}  ${textarea.value.slice(end)}`
      textarea.selectionStart = start + 2
      textarea.selectionEnd = start + 2
      textarea.scrollTop = scrollTop
      textarea.scrollLeft = scrollLeft
      drafts[mode] = textarea.value
      setInlineError('')
      syncJumpAvailability?.()
      updateEditorChrome()
    }
  })

  filenameInput.addEventListener('input', () => {
    setInlineError('')
    syncJumpAvailability?.()
  })

  openFileButton.addEventListener('click', () => {
    hiddenFileInput.click()
  })

  hiddenFileInput.addEventListener('change', () => {
    const file = hiddenFileInput.files?.[0]
    hiddenFileInput.value = ''
    if (!file) return
    if (file.size > MAX_WORKSPACE_CHARS * 4) {
      setInlineError(
        `Selected file exceeds the ${MAX_WORKSPACE_CHARS.toLocaleString('en-US')}-character workspace limit.`,
      )
      return
    }
    void file.arrayBuffer().then(
      (buffer) => {
        try {
          const text = decodeUtf8FileBytes(buffer)
          setMode('code')
          filenameInput.value = file.name
          textarea.value = text
          drafts.code = text
          setInlineError('')
          syncJumpAvailability?.()
          updateEditorChrome()
        } catch (error) {
          setInlineError(error instanceof Error ? error.message : 'Could not decode the selected local file.')
        }
      },
      () => {
        setInlineError('Could not read the selected local file.')
      },
    )
  })

  clearButton.addEventListener('click', () => {
    textarea.value = ''
    drafts[mode] = ''
    setInlineError('')
    syncJumpAvailability?.()
    updateEditorChrome()
    textarea.focus()
  })

  const prepareSubmission = ():
    | Readonly<{
        snapshot: WorkspaceSnapshot
        sourceLabel: string
        diffPayload: string
        securityInput: SecurityCheckInput
      }>
    | undefined => {
    setInlineError('')
    const editorText = textarea.value
    if (editorText.length > MAX_WORKSPACE_CHARS) {
      setInlineError(
        `Input has ${editorText.length.toLocaleString('en-US')} characters, exceeding the ${MAX_WORKSPACE_CHARS.toLocaleString('en-US')}-character limit.`,
      )
      return undefined
    }
    if (hasBinaryContent(editorText)) {
      setInlineError('Binary-looking content (NUL bytes) cannot be analyzed as text source code.')
      return undefined
    }

    if (mode === 'code') {
      try {
        const validFilename = validateWorkspaceFilename(filenameInput.value)
        filenameInput.value = validFilename
        const diffPayload = codeToUnifiedDiff(validFilename, editorText)
        return {
          snapshot: { mode: 'code', filename: validFilename, text: editorText },
          sourceLabel: validFilename,
          diffPayload,
          securityInput: { mode: 'code', filename: validFilename, text: editorText },
        }
      } catch (error) {
        setInlineError(error instanceof Error ? error.message : 'Check the filename and source code.')
        return undefined
      }
    }

    const normalized = normalizeLineEndings(editorText)
    if (!normalized.trim()) {
      setInlineError('Paste a unified diff before running checks.')
      return undefined
    }
    if (!looksLikeUnifiedDiff(normalized)) {
      setInlineError(
        'Input does not look like a unified diff. Expected a "diff --git " header, or a "--- "/"+++ " header pair with an "@@" hunk header.',
      )
      return undefined
    }
    return {
      snapshot: { mode: 'diff', filename: undefined, text: editorText },
      sourceLabel: 'Unified diff',
      diffPayload: normalized,
      securityInput: { mode: 'diff', text: normalized },
    }
  }

  const startSecurityCheckTask = (
    runToken: number,
    securityInput: SecurityCheckInput,
    securityController: AbortController,
  ): void => {
    void (async () => {
      try {
        const securityResult = await runWorkspaceSecurityChecks(securityInput, {
          signal: securityController.signal,
        })
        if (runToken !== activeRunToken || securityController.signal.aborted) return
        if (currentView) {
          currentView.securityState = { kind: 'completed', result: securityResult }
          renderWorkspaceView(currentView)
        }
      } catch {
        if (runToken !== activeRunToken || securityController.signal.aborted) return
        if (currentView) {
          currentView.securityState = {
            kind: 'completed',
            result: {
              findings: [],
              dependencyStatus: {
                dependenciesFound: 0,
                queried: 0,
                vulnerablePackages: 0,
                lookup: 'failed',
                notes: ['Security check failed unexpectedly in the browser.'],
              },
              runtimeStatus: { linesScanned: 0, findingsCount: 0, truncated: false, notes: [] },
              ran: true,
            },
          }
          renderWorkspaceView(currentView)
        }
      } finally {
        if (runToken === activeRunToken) {
          securityRunning = false
          activeSecurityController = undefined
          syncActionButtons()
        }
      }
    })()
  }

  securityButton.addEventListener('click', () => {
    if (securityRunning || reviewRunning) return
    const prepared = prepareSubmission()
    if (!prepared) return

    activeRunToken += 1
    const runToken = activeRunToken
    activeReviewController?.abort()
    activeSecurityController?.abort()
    activeReviewController = undefined
    const securityController = new AbortController()
    activeSecurityController = securityController
    securityRunning = true
    activeFilter = 'all'
    activeSourceFilter = 'all'
    syncActionButtons()

    currentView = {
      snapshot: prepared.snapshot,
      sourceLabel: prepared.sourceLabel,
      reviewState: { kind: 'not_requested' },
      securityState: { kind: 'running' },
    }
    renderWorkspaceView(currentView)
    startSecurityCheckTask(runToken, prepared.securityInput, securityController)
  })

  runButton.addEventListener('click', () => {
    if (reviewRunning) return
    const prepared = prepareSubmission()
    if (!prepared) return

    activeRunToken += 1
    const runToken = activeRunToken
    activeReviewController?.abort()
    activeSecurityController?.abort()
    const reviewController = new AbortController()
    const securityController = new AbortController()
    activeReviewController = reviewController
    activeSecurityController = securityController
    reviewRunning = true
    securityRunning = true
    activeFilter = 'all'
    activeSourceFilter = 'all'
    syncActionButtons()

    currentView = {
      snapshot: prepared.snapshot,
      sourceLabel: prepared.sourceLabel,
      reviewState: { kind: 'running', statusMessage: 'Submitting review input to Veriforge…' },
      securityState: { kind: 'running' },
    }
    renderWorkspaceView(currentView)

    // Launch deterministic runtime + OSV dependency checks in parallel with review core.
    startSecurityCheckTask(runToken, prepared.securityInput, securityController)

    void (async () => {
      let currentJobId: string | undefined
      try {
        let result = await postOpenDiffReview(prepared.diffPayload, reviewController.signal, effectiveReviewMode())
        if (runToken !== activeRunToken || reviewController.signal.aborted) return
        currentJobId = result.job_id

        while (!isTerminalOpenStatus(result.status)) {
          updateLiveReviewBanner(
            `Status: ${result.status}. Analysis can take a few minutes; keep this tab open or stop waiting.`,
            result.job_id,
          )
          await abortableSleep(POLL_INTERVAL_MS, reviewController.signal)
          if (runToken !== activeRunToken || reviewController.signal.aborted) return
          const polled = await getOpenReview(result.job_id, reviewController.signal)
          if (runToken !== activeRunToken || reviewController.signal.aborted) return
          result = assertOpenReviewResult(
            mergePolledOpenReview(result as OpenReviewResult, polled as OpenReviewResult),
          )
        }

        if (currentView && runToken === activeRunToken) {
          upsertSessionReview(sessionReviewFromOpenResult(result as OpenReviewResult, 'diff'))
          currentView.reviewState = { kind: 'completed', result }
          renderWorkspaceView(currentView)
        }
      } catch (error) {
        if (runToken !== activeRunToken || reviewController.signal.aborted) return
        const message =
          error instanceof Error ? error.message : 'The review service could not be reached.'
        if (currentView) {
          currentView.reviewState = {
            kind: 'error',
            heading: currentJobId ? 'Review did not finish' : 'Review could not start',
            message,
            jobId: currentJobId,
          }
          renderWorkspaceView(currentView)
        }
      } finally {
        if (runToken === activeRunToken) {
          reviewRunning = false
          activeReviewController = undefined
          syncActionButtons()
        }
      }
    })()
  })

  updateEditorChrome()
  renderEmptyFindings()
  syncWorkbenchVisibility()

  return () => {
    activeRunToken += 1
    activeReviewController?.abort()
    activeSecurityController?.abort()
    disposeCodingAgent?.()
  }
}

function installWorkspaceStyle(): void {
  if (document.querySelector('style[data-veriforge-workspace]')) return
  const style = document.createElement('style')
  style.dataset.veriforgeWorkspace = ''
  style.textContent = [
    '.workspace-page.shell{max-width:1360px}',
    '.workspace-page [hidden]{display:none!important}',
    '.workspace-page .workspace-header{max-width:860px}',
    '.workspace-page .page-header h1{font-size:clamp(2.1rem,5.5vw,4.2rem);line-height:.96;letter-spacing:-.05em;margin:0 0 18px}',
    '.workspace-page .workspace-header-copy{color:#93a4ba;font-size:1rem;line-height:1.6;max-width:740px;margin:0}',
    '.workspace-page .workspace-nav{display:flex;flex-wrap:wrap;gap:14px;margin-top:14px}',
    '.workspace-page .workspace-nav-link{margin-top:0;font-size:.9rem}',
    '.workspace-page .workspace-grid{display:grid;grid-template-columns:minmax(0,1.15fr) minmax(0,1fr);gap:20px;align-items:start;margin-top:24px}',
    '.workspace-page .workspace-editor-panel,.workspace-page .workspace-findings-panel{margin-top:0;min-width:0;max-width:100%}',
    '.workspace-page .workspace-toolbar{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:10px;margin-bottom:14px}',
    '.workspace-page .workspace-mode-group{display:inline-flex;background:#0a0e17;border:1px solid #263449;border-radius:8px;padding:3px;gap:4px}',
    '.workspace-page .workspace-mode-button{background:transparent;border:0;border-radius:6px;color:#93a4ba;cursor:pointer;font-size:.82rem;font-weight:700;padding:7px 12px}',
    '.workspace-page .workspace-mode-button[aria-pressed="true"]{background:#1c2d42;color:#79d7c5}',
    '.workspace-page .workspace-compact-button{margin:0;padding:7px 12px;font-size:.8rem}',
    '.workspace-page .workspace-filename-row{display:flex;flex-wrap:wrap;align-items:center;gap:8px;margin-bottom:8px}',
    '.workspace-page .workspace-field-label{color:#93a4ba;font-size:.78rem;font-weight:700}',
    '.workspace-page .workspace-filename-input{flex:1 1 200px;min-width:0;background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font:.86rem ui-monospace,monospace;padding:9px 12px}',
    '.workspace-page .workspace-filename-input:focus,.workspace-page .workspace-textarea:focus,.workspace-page .workspace-copy-textarea:focus{border-color:#79d7c5;outline:2px solid #173c3a}',
    '.workspace-page .workspace-privacy-note{margin:0 0 12px}',
    '.workspace-page .workspace-editor-wrap{display:flex;min-width:0;max-width:100%;height:460px;background:#0a0e17;border:1px solid #355272;border-radius:10px;overflow:hidden}',
    '.workspace-page .workspace-editor-wrap:focus-within{border-color:#79d7c5;outline:2px solid #173c3a}',
    '.workspace-page .workspace-gutter{flex-shrink:0;margin:0;padding:14px 10px 32px 8px;min-width:46px;max-width:72px;background:#0d1422;border-right:1px solid #223044;color:#62758f;font:13px/20px ui-monospace,SFMono-Regular,Menlo,monospace;text-align:right;user-select:none;overflow:hidden;white-space:pre;border-radius:0}',
    '.workspace-page .workspace-textarea{flex:1 1 auto;min-width:0;width:100%;height:100%;margin:0;padding:14px 12px;background:transparent;border:0;color:#e8edf5;font:13px/20px ui-monospace,SFMono-Regular,Menlo,monospace;resize:none;overflow:auto;white-space:pre;tab-size:2}',
    '.workspace-page .workspace-textarea:focus{outline:none}',
    '.workspace-page .workspace-editor-meta{display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:8px;margin-top:8px}',
    '.workspace-page .workspace-inline-error{color:#ff9b9b;background:#482424;border:1px solid #7a3434;border-radius:8px;font-size:.84rem;line-height:1.45;margin:12px 0 0;padding:10px 12px;overflow-wrap:anywhere}',
    '.workspace-page .workspace-actions{display:flex;flex-wrap:wrap;gap:10px;margin-top:14px}',
    '.workspace-page .workspace-action-button{margin:0}',
    '.workspace-page .workspace-action-button:disabled{cursor:wait;opacity:.55}',
    '.workspace-page .workspace-panel-heading{font-size:1.35rem;margin:0}',
    '.workspace-page .workspace-empty-lead{color:#d5dfec;font-size:.96rem;margin:12px 0 6px}',
    '.workspace-page .workspace-error-copy{color:#ff9b9b;line-height:1.5;margin:12px 0 0;overflow-wrap:anywhere}',
    '.workspace-page .workspace-result-header{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:10px}',
    '.workspace-page .workspace-summary-meta{margin:8px 0 0;overflow-wrap:anywhere;line-height:1.5}',
    '.workspace-page .open-coverage{color:#93a4ba;font-size:.82rem;margin:8px 0 0;overflow-wrap:anywhere}',
    '.workspace-page .open-warnings{border:1px solid #5c4d25;border-radius:8px;color:#f6cd74;margin:14px 0;padding:10px 14px;overflow-wrap:anywhere}',
    '.workspace-page .open-warnings p{margin:4px 0;font-size:.84rem}',
    '.workspace-page .open-no-findings{color:#78e2b4;margin:16px 0 0}',
    '.workspace-page .workspace-empty-nonreviewed{color:#f6cd74;margin:16px 0 0}',
    '.workspace-page .workspace-severity-chips{display:flex;flex-wrap:wrap;gap:6px;margin:16px 0 10px}',
    '.workspace-page .workspace-stale-notice{border:1px solid #5c4d25;background:#262012;border-radius:8px;color:#f6cd74;font-size:.82rem;line-height:1.45;margin:0 0 12px;padding:8px 12px}',
    '.workspace-page .workspace-filter-bar{display:flex;flex-wrap:wrap;gap:6px;margin:0 0 14px}',
    '.workspace-page .workspace-filter-button{background:#0a0e17;border:1px solid #2a3a50;border-radius:999px;color:#93a4ba;cursor:pointer;font-size:.76rem;font-weight:700;padding:6px 11px}',
    '.workspace-page .workspace-filter-button[aria-pressed="true"]{background:#1c2d42;border-color:#79d7c5;color:#e8edf5}',
    '.workspace-page .finding-list{grid-template-columns:minmax(0,1fr)}',
    '.workspace-page .finding h3{min-width:0;overflow-wrap:anywhere}',
    '.workspace-page .workspace-finding{min-width:0;max-width:100%}',
    '.workspace-page .badge.citation-verified{border:1px solid #2c5c4d;color:#78e2b4;background:#12362d}',
    '.workspace-page .badge.severity-unknown{color:#b6c2d1;background:#273346}',
    '.workspace-page .badge.source-review-core{color:#91b8ff;background:#182c50;border:1px solid #2b4a80}',
    '.workspace-page .badge.source-dependency{color:#d8b8ff;background:#30214a;border:1px solid #4e3775}',
    '.workspace-page .badge.source-runtime{color:#79d7c5;background:#12362d;border:1px solid #2c5c4d}',
    '.workspace-page .workspace-running-box{border:1px solid #2a3a50;background:#0d1524;border-radius:10px;padding:12px 14px;margin:12px 0;min-width:0;max-width:100%}',
    '.workspace-page .workspace-running-box p{margin:4px 0;overflow-wrap:anywhere}',
    '.workspace-page .workspace-security-status{border:1px solid #263449;background:#0d1524;border-radius:10px;padding:12px 14px;margin:12px 0;min-width:0;max-width:100%}',
    '.workspace-page .workspace-security-status p{margin:4px 0;font-size:.82rem;line-height:1.45;color:#cbd6e4;overflow-wrap:anywhere}',
    '.workspace-page .workspace-security-status .workspace-security-status-failed{color:#f6cd74}',
    '.workspace-page .workspace-security-notes{margin:6px 0 0;padding-left:18px;color:#93a4ba;font-size:.8rem;line-height:1.45;overflow-wrap:anywhere}',
    '.workspace-page .workspace-security-notes li{margin:2px 0}',
    '.workspace-page .workspace-security-status .workspace-security-disclaimer{color:#8292a8;font-size:.76rem;margin-top:8px}',
    '.workspace-page .workspace-security-remediation{margin:10px 0 0;padding:10px 12px;background:#0d1524;border:1px solid #223044;border-radius:8px;font-size:.82rem;line-height:1.45;color:#d5dfec;overflow-wrap:anywhere}',
    '.workspace-page .workspace-advisory-link{display:inline-block;margin-top:8px;color:#79d7c5;font:.78rem ui-monospace,monospace;text-decoration:underline;overflow-wrap:anywhere}',
    '.workspace-page .workspace-advisory-link:hover{color:#aef0e4}',
    '.workspace-page .workspace-jump-button{background:none;border:0;color:#79d7c5;cursor:pointer;font:.78rem ui-monospace,monospace;margin:10px 0 0;padding:0;text-align:left;text-decoration:underline;overflow-wrap:anywhere}',
    '.workspace-page .workspace-jump-button:hover:not(:disabled){color:#aef0e4}',
    '.workspace-page .workspace-jump-button:disabled{color:#6f8198;cursor:not-allowed;opacity:.7;text-decoration:none}',
    '.workspace-page .panel pre.workspace-evidence{margin:10px 0 0;padding:12px;font:.78rem/1.45 ui-monospace,SFMono-Regular,Menlo,monospace;overflow-x:auto;white-space:pre-wrap;overflow-wrap:anywhere;border:1px solid #223044}',
    '.workspace-page .workspace-remediation{display:flex;flex-wrap:wrap;align-items:center;gap:10px;margin-top:12px}',
    '.workspace-page .workspace-remediation-note{margin:0}',
    '.workspace-page .workspace-copy-fallback{margin-top:10px}',
    '.workspace-page .workspace-copy-textarea{width:100%;min-width:0;background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font:.76rem/1.45 ui-monospace,monospace;margin-top:6px;padding:10px;resize:vertical}',
    '@media(max-width:960px){.workspace-page .workspace-grid{grid-template-columns:minmax(0,1fr)}.workspace-page .workspace-editor-wrap{height:340px}}',
    '@media(max-width:650px){.workspace-page .workspace-editor-panel,.workspace-page .workspace-findings-panel{padding:16px}.workspace-page .workspace-gutter{min-width:38px;padding:12px 6px 30px}.workspace-page .workspace-textarea{padding:12px 10px}}',
  ].join('')
  document.head.appendChild(style)
}
