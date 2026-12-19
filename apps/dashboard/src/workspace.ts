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
import { markOnboardingMilestone } from './onboarding'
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
  STARTER_SNIPPETS,
  type FindingSourceFilter,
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
    complete: cov.complete === true,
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
    return 'No dependency manifest detected (package.json, go.mod, Cargo.toml, requirements.txt, pom.xml, build.gradle(.kts), composer.json, *.csproj, packages.lock.json, Gemfile.lock, Pipfile.lock, poetry.lock, pnpm-lock.yaml, yarn.lock) — dependency check skipped.'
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

export type DeepScanSeverity = 'critical' | 'high' | 'medium' | 'low'
export type DeepScanStatus = 'open' | 'in_progress' | 'resolved' | 'dismissed'

export type DeepScanFindingRow = Readonly<{
  id: string
  title: string
  category: string
  cwe?: string
  status: DeepScanStatus
  ageIso?: string
  repository: string
  location?: string
  impact: string
  severity: DeepScanSeverity
  source: 'triage' | 'session-review' | 'session-security'
  evidence?: string
  remediation?: string
  advisoryId?: string
  pullRequestUrl?: string
  jobId?: string
}>

export type MountWorkspaceOptions = Readonly<{
  focus?: WorkspaceFocus
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
}>

const DEEP_SCAN_SEVERITY_LABELS: Record<DeepScanSeverity, string> = {
  critical: 'Critical',
  high: 'High',
  medium: 'Medium',
  low: 'Low',
}

const DEEP_SCAN_SEVERITY_BARS: Record<DeepScanSeverity, number> = {
  low: 1,
  medium: 2,
  high: 3,
  critical: 4,
}

const DEEP_SCAN_SEVERITY_RANK: Record<DeepScanSeverity, number> = {
  critical: 0,
  high: 1,
  medium: 2,
  low: 3,
}

const DEEP_SCAN_STATUS_LABELS: Record<DeepScanStatus, string> = {
  open: 'Open',
  in_progress: 'In Progress',
  resolved: 'Resolved',
  dismissed: 'Dismissed',
}

const DEEP_SCAN_STATUS_ORDER: Record<DeepScanStatus, number> = {
  open: 0,
  in_progress: 1,
  resolved: 2,
  dismissed: 3,
}

const VALID_DEEP_SCAN_STATUSES = new Set<string>(['open', 'in_progress', 'resolved', 'dismissed'])
const EXPLICIT_CWE_PATTERN = /\b(CWE-\d{1,5})\b/i

type SecurityMetaRule = Readonly<{
  pattern: RegExp
  category: string
  cwe: string
  defaultImpact: string
}>

const SECURITY_META_RULES: readonly SecurityMetaRule[] = [
  {
    pattern: /\b(sql\s*injection|sqli|unsanitized\s+sql|query\s+concatenation)\b/i,
    category: 'SQL Injection',
    cwe: 'CWE-89',
    defaultImpact: 'Allows arbitrary database read or modification via unsanitized query input.',
  },
  {
    pattern: /\b(path\s*traversal|directory\s*traversal|dot-dot|filepath\.join|\.\.\/)\b/i,
    category: 'Path Traversal',
    cwe: 'CWE-22',
    defaultImpact: 'Allows reading or overwriting files outside the intended root directory.',
  },
  {
    pattern: /\b(command\s*injection|os\s*command|shell\s*exec|execsync|child_process|subprocess|popen)\b/i,
    category: 'Command Injection',
    cwe: 'CWE-78',
    defaultImpact: 'Enables arbitrary OS command execution in the server runtime.',
  },
  {
    pattern: /\b(xss|cross-site\s*scripting|innerhtml|dangerouslysetinnerhtml|dom\s*injection)\b/i,
    category: 'Cross-Site Scripting',
    cwe: 'CWE-79',
    defaultImpact: 'Allows attacker-controlled script execution inside user browser sessions.',
  },
  {
    pattern: /\b(hardcoded\s*(secret|password|key|token|credential)|secret\s*leak|api\s*key\s*exposed|private\s*key)\b/i,
    category: 'Hardcoded Secret',
    cwe: 'CWE-798',
    defaultImpact: 'Exposes static credentials that grant unauthorized system or API access.',
  },
  {
    pattern: /\b(ssrf|server-side\s*request\s*forgery|metadata\s*endpoint)\b/i,
    category: 'SSRF',
    cwe: 'CWE-918',
    defaultImpact: 'Allows pivoting outbound server requests to internal services or metadata hosts.',
  },
  {
    pattern: /\b(prototype\s*pollution|__proto__|constructor\.prototype)\b/i,
    category: 'Prototype Pollution',
    cwe: 'CWE-1321',
    defaultImpact: 'Allows mutating object prototypes to bypass security guards or corrupt runtime state.',
  },
  {
    pattern: /\b(auth(?:entication|orization)?\s*bypass|idor|broken\s*access|privilege\s*escalation|csrf|jwt\s*(?:none|bypass|verify)|missing\s*auth)\b/i,
    category: 'Access Control',
    cwe: 'CWE-287',
    defaultImpact: 'Permits unauthorized access or privilege escalation across tenant boundaries.',
  },
  {
    pattern: /\b(code\s*injection|eval\s*\(|new\s+function|deserialization|pickle\.loads|yaml\.load)\b/i,
    category: 'Code Injection',
    cwe: 'CWE-94',
    defaultImpact: 'Allows untrusted input to execute arbitrary code inside the application.',
  },
  {
    pattern: /\b(open\s*redirect|unvalidated\s*redirect)\b/i,
    category: 'Open Redirect',
    cwe: 'CWE-601',
    defaultImpact: 'Redirects authenticated users to attacker-controlled phishing destinations.',
  },
  {
    pattern: /\b(weak\s*(crypto|hash|cipher)|md5|sha-?1|math\.random|insecure\s*random|tls\s*verify)\b/i,
    category: 'Weak Cryptography',
    cwe: 'CWE-327',
    defaultImpact: 'Weakens confidentiality or integrity guarantees against practical attacks.',
  },
  {
    pattern: /\b(redos|catastrophic\s*backtracking|regex\s*dos)\b/i,
    category: 'ReDoS',
    cwe: 'CWE-1333',
    defaultImpact: 'Allows crafted inputs to stall event loops and cause denial of service.',
  },
  {
    pattern: /\b(cve-\d|ghsa-|osv|vulnerable\s*(package|dependency)|supply\s*chain|dependency)\b/i,
    category: 'Supply Chain',
    cwe: 'CWE-1395',
    defaultImpact: 'Inherits a known vulnerability from a third-party dependency version.',
  },
  {
    pattern: /\b(information\s*(exposure|disclosure|leak)|sensitive\s*data|pii|stack\s*trace|data\s*exposure|leak)\b/i,
    category: 'Data Exposure',
    cwe: 'CWE-200',
    defaultImpact: 'Exposes sensitive internal state, secrets, or user data to unauthorized callers.',
  },
]

export function normalizeDeepScanSeverity(raw: unknown): DeepScanSeverity {
  const label = safeSeverityLabel(raw)
  if (label === 'critical' || label === 'high' || label === 'medium' || label === 'low') {
    return label
  }
  return 'low'
}

export function inferDeepScanMeta(input: {
  title: string
  notes?: string
  evidence?: string
  ruleId?: string
  advisoryId?: string
  source?: string
}): Readonly<{ category: string; cwe?: string; defaultImpact: string }> {
  const combined = [input.title, input.notes, input.evidence, input.ruleId, input.advisoryId]
    .filter((part): part is string => typeof part === 'string' && part.trim().length > 0)
    .join(' ')

  const explicitMatch = EXPLICIT_CWE_PATTERN.exec(combined)
  const explicitCwe = explicitMatch ? explicitMatch[1]!.toUpperCase() : undefined

  for (const rule of SECURITY_META_RULES) {
    if (rule.pattern.test(combined)) {
      return {
        category: rule.category,
        cwe: explicitCwe ?? rule.cwe,
        defaultImpact: rule.defaultImpact,
      }
    }
  }

  if (input.source === 'dependency' || input.advisoryId) {
    return {
      category: 'Supply Chain',
      cwe: explicitCwe ?? 'CWE-1395',
      defaultImpact: 'Inherits a known vulnerability from a third-party dependency version.',
    }
  }

  return {
    category: 'Security Risk',
    ...(explicitCwe ? { cwe: explicitCwe } : {}),
    defaultImpact: 'Potential security weakness requiring verification and remediation.',
  }
}

export function formatRelativeAge(iso: string | undefined, nowMs: number = Date.now()): string {
  if (!iso) return '—'
  const parsedMs = Date.parse(iso)
  if (!Number.isFinite(parsedMs)) return '—'
  const diffSec = Math.max(0, Math.floor((nowMs - parsedMs) / 1000))
  if (diffSec < 60) return 'Just now'
  const diffMin = Math.floor(diffSec / 60)
  if (diffMin < 60) return `${diffMin}m ago`
  const diffHours = Math.floor(diffMin / 60)
  if (diffHours < 24) return `${diffHours}h ago`
  const diffDays = Math.floor(diffHours / 24)
  if (diffDays < 30) return `${diffDays}d ago`
  if (diffDays < 365) return `${Math.min(11, Math.floor(diffDays / 30))}mo ago`
  const diffYears = Math.max(1, Math.floor(diffDays / 365))
  return `${diffYears}y ago`
}

function conciseImpactLine(raw: string | undefined, fallback: string): string {
  if (!raw) return fallback
  const firstLine = raw
    .split(/[\r\n]+/)
    .map((line) => line.trim())
    .find((line) => line.length > 0)
  if (!firstLine) return fallback
  const chars = Array.from(firstLine)
  return chars.length > 180 ? `${chars.slice(0, 179).join('')}…` : firstLine
}

function isSafeHttpsGitHubUrl(raw: unknown): raw is string {
  if (typeof raw !== 'string') return false
  const trimmed = raw.trim()
  if (!trimmed.startsWith('https://github.com/')) return false
  try {
    const parsed = new URL(trimmed)
    return parsed.protocol === 'https:' && parsed.hostname === 'github.com'
  } catch {
    return false
  }
}

export function parseDeepScanTriageRows(payload: unknown): DeepScanFindingRow[] {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return []
  const record = payload as Record<string, unknown>
  if (!Array.isArray(record.items)) return []

  const rows: DeepScanFindingRow[] = []
  for (const rawItem of record.items) {
    if (!rawItem || typeof rawItem !== 'object' || Array.isArray(rawItem)) continue
    const item = rawItem as Record<string, unknown>
    const id = optionalTrimmedString(item.id)
    const title = optionalTrimmedString(item.title)
    if (!id || !title) continue

    const repository = optionalTrimmedString(item.repository) ?? 'Workspace'
    const rawStatus = optionalTrimmedString(item.status)?.toLowerCase() ?? 'open'
    const status: DeepScanStatus = VALID_DEEP_SCAN_STATUSES.has(rawStatus)
      ? (rawStatus as DeepScanStatus)
      : 'open'
    const notes = optionalTrimmedString(item.notes)
    const pullRequest = optionalTrimmedString(item.pull_request)
    const pullRequestUrl = isSafeHttpsGitHubUrl(item.pull_request_url)
      ? item.pull_request_url.trim()
      : undefined
    const jobId = optionalTrimmedString(item.job_id)
    const ageIso = optionalTrimmedString(item.updated_at) ?? optionalTrimmedString(item.created_at)
    const severity = normalizeDeepScanSeverity(item.severity)
    const meta = inferDeepScanMeta({ title, notes })

    rows.push({
      id,
      title,
      category: meta.category,
      ...(meta.cwe ? { cwe: meta.cwe } : {}),
      status,
      ...(ageIso ? { ageIso } : {}),
      repository,
      ...(pullRequest ? { location: pullRequest } : {}),
      impact: conciseImpactLine(notes, meta.defaultImpact),
      severity,
      source: 'triage',
      ...(notes ? { evidence: notes } : {}),
      ...(pullRequestUrl ? { pullRequestUrl } : {}),
      ...(jobId ? { jobId } : {}),
    })
  }
  return rows
}

export function parseConnectedRepositories(payload: unknown): string[] {
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return []
  const record = payload as Record<string, unknown>
  if (!Array.isArray(record.repositories)) return []
  const repos = new Set<string>()
  for (const entry of record.repositories) {
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue
    const fullName = optionalTrimmedString((entry as Record<string, unknown>).full_name)
    if (fullName) repos.add(fullName)
  }
  return Array.from(repos).sort((a, b) => a.localeCompare(b))
}

export function deepScanRowsFromWorkspaceFindings(
  findings: readonly WorkspaceFinding[],
  source: 'session-review' | 'session-security',
  repository: string,
  nowIso: string = new Date().toISOString(),
): DeepScanFindingRow[] {
  const repoLabel = optionalTrimmedString(repository) ?? 'Local snippet'
  return findings.map((finding, index) => {
    const title = safeFindingTitle(finding.title)
    const sec = isSecurityFinding(finding) ? finding : undefined
    const meta = inferDeepScanMeta({
      title,
      evidence: finding.evidence,
      notes: sec?.remediation,
      ruleId: sec?.ruleId,
      advisoryId: sec?.vulnerabilityId,
      source: sec?.source,
    })
    const location = formatFindingLocation(finding)
    return {
      id: `${source}:${index}:${title}:${location}`,
      title,
      category: meta.category,
      ...(meta.cwe ? { cwe: meta.cwe } : {}),
      status: 'open',
      ageIso: nowIso,
      repository: repoLabel,
      ...(location !== 'Location not reported' ? { location } : {}),
      impact: conciseImpactLine(sec?.remediation ?? finding.evidence, meta.defaultImpact),
      severity: normalizeDeepScanSeverity(finding.severity),
      source,
      ...(optionalTrimmedString(finding.evidence) ? { evidence: finding.evidence } : {}),
      ...(sec?.remediation ? { remediation: sec.remediation } : {}),
      ...(sec?.vulnerabilityId ? { advisoryId: sec.vulnerabilityId } : {}),
    }
  })
}

export function filterDeepScanRows(
  rows: readonly DeepScanFindingRow[],
  repoFilter: string,
  searchQuery: string,
): DeepScanFindingRow[] {
  const repo = repoFilter.trim().toLowerCase()
  const query = searchQuery.trim().toLowerCase()

  const filtered = rows.filter((row) => {
    if (repo && row.repository.toLowerCase() !== repo) return false
    if (!query) return true
    const haystack = [
      row.title,
      row.category,
      row.cwe ?? '',
      row.repository,
      row.location ?? '',
      row.impact,
      DEEP_SCAN_STATUS_LABELS[row.status],
      row.advisoryId ?? '',
    ]
      .join(' ')
      .toLowerCase()
    return haystack.includes(query)
  })

  return filtered.sort((a, b) => {
    const statusDiff = DEEP_SCAN_STATUS_ORDER[a.status] - DEEP_SCAN_STATUS_ORDER[b.status]
    if (statusDiff !== 0) return statusDiff
    const sevDiff = DEEP_SCAN_SEVERITY_RANK[a.severity] - DEEP_SCAN_SEVERITY_RANK[b.severity]
    if (sevDiff !== 0) return sevDiff
    const aMs = a.ageIso ? Date.parse(a.ageIso) : 0
    const bMs = b.ageIso ? Date.parse(b.ageIso) : 0
    if (Number.isFinite(aMs) && Number.isFinite(bMs) && bMs !== aMs) {
      return bMs - aMs
    }
    return a.title.localeCompare(b.title)
  })
}

export function buildDeepScanFixPrompt(row: DeepScanFindingRow): string {
  const locationParts = [row.repository, row.location].filter(Boolean).join(' · ')
  const extraEvidence = [
    row.cwe ? `CWE: ${row.cwe} (${row.category})` : `Category: ${row.category}`,
    `Impact: ${row.impact}`,
    row.evidence ? `\n${row.evidence}` : '',
    row.remediation ? `\nSuggested remediation: ${row.remediation}` : '',
  ]
    .filter(Boolean)
    .join('\n')
  return buildFixPrompt(
    {
      severity: row.severity,
      title: row.title,
      file: locationParts || undefined,
      evidence: extraEvidence,
    },
    row.repository,
  )
}

function buildDeepScanSeverityMeter(severity: DeepScanSeverity): HTMLElement {
  const meter = el('span', undefined, `vf-ds-sev-meter is-${severity}`)
  meter.dataset.severity = severity
  meter.setAttribute('aria-label', `Severity: ${DEEP_SCAN_SEVERITY_LABELS[severity]}`)
  const bars = el('span', undefined, 'vf-ds-sev-bars')
  bars.setAttribute('aria-hidden', 'true')
  const filled = DEEP_SCAN_SEVERITY_BARS[severity]
  for (let i = 0; i < 4; i += 1) {
    bars.append(el('span', undefined, i < filled ? 'vf-ds-sev-bar is-filled' : 'vf-ds-sev-bar'))
  }
  meter.append(bars, el('span', DEEP_SCAN_SEVERITY_LABELS[severity], 'vf-ds-sev-label'))
  return meter
}

const WORKSPACE_TABS: ReadonlyArray<{ id: WorkbenchTab; label: string; description: string }> = [
  {
    id: 'agent',
    label: 'Coding Agent',
    description: 'Multi-file project editor, AI edits with diff preview, and Isolated Sandbox',
  },
  {
    id: 'verify',
    label: 'Verify Code',
    description: 'Line-verified code and diff review with coverage summary and report export',
  },
  {
    id: 'secure',
    label: 'Deep Scan',
    description: 'Dependency Advisories, static runtime rules, and Security Scan',
  },
]

const SOURCE_FILTER_LABELS: Record<FindingSourceFilter, string> = {
  all: 'All',
  'review-core': 'Security Scan',
  dependency: 'Dependency Advisories',
  runtime: 'Runtime',
}

function walkSubtree(root: unknown, visit: (node: HTMLElement) => void): void {
  if (!root || typeof root !== 'object') return
  const stack: unknown[] = [root]
  while (stack.length > 0) {
    const current = stack.pop()
    if (!current || typeof current !== 'object') continue
    const node = current as HTMLElement & { children?: ArrayLike<unknown> }
    if (typeof node.tagName === 'string') {
      visit(node)
    }
    if (node.children) {
      for (let i = node.children.length - 1; i >= 0; i -= 1) {
        stack.push(node.children[i])
      }
    }
  }
}

function sanitizeCodingAgentLabels(container: HTMLElement, signal: AbortSignal): void {
  const applyCleanCopy = (): void => {
    let isSandboxMode = false
    walkSubtree(container, (node) => {
      const cls = node.className || ''
      if (cls.includes('vf-execute-mode-btn') && node.textContent?.trim() === 'Sandbox Execute') {
        isSandboxMode = node.getAttribute?.('aria-pressed') === 'true'
      }
    })
    walkSubtree(container, (node) => {
      const cls = node.className || ''
      if (cls.includes('coding-disclosure-strip')) {
        node.textContent =
          'Files stay local to this session until you send a prompt or run in the Isolated Sandbox (10s limit, no network). Secret-like files are blocked.'
      } else if (cls.includes('vf-execute-mode-hint')) {
        node.textContent = isSandboxMode
          ? 'Isolated Sandbox runs the selected Python or Node entrypoint (10s limit, no network).'
          : 'Plan & Edit previews proposed file diffs before applying changes.'
      } else if (cls.includes('coding-panel-title') && node.textContent?.includes('browser memory')) {
        node.textContent = 'Project files'
      } else if (cls.includes('coding-sub-heading') && node.textContent?.includes('E2B')) {
        node.textContent = 'Isolated Sandbox'
      }
    })
  }

  applyCleanCopy()
  container.addEventListener(
    'click',
    () => {
      applyCleanCopy()
    },
    { signal },
  )
}

export function mountWorkspacePage(
  root: HTMLElement,
  options: MountWorkspaceOptions = {},
): () => void {
  installWorkspaceStyle()
  installWorkbenchStyle()

  const mountController = new AbortController()
  const focus: WorkspaceFocus = options.focus ?? 'all'
  let activeTab: WorkbenchTab = defaultTabForFocus(focus)
  const effectiveReviewMode = (): OpenReviewMode =>
    activeTab === 'secure' || focus === 'secure' ? 'security' : 'review'

  const main = el('div', undefined, 'shell workspace-page')

  const headerCopyByFocus: Record<WorkspaceFocus, { title: string; copy: string }> = {
    all: {
      title: 'Coding Agent',
      copy: 'Edit multi-file projects with diff previews and run code in an isolated sandbox.',
    },
    verify: {
      title: 'Verify Code',
      copy: 'Paste source code or a unified diff for line-verified findings, fix prompts, and Markdown reports.',
    },
    secure: {
      title: 'Deep Scan',
      copy: 'Review repository security findings, inspect severity and impact, or paste a snippet for an immediate scan.',
    },
  }
  const activeHeaderCopy = headerCopyByFocus[focus]

  const header = el('header', undefined, 'page-header workspace-header')
  header.append(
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

  // Horizontal sub-tabs (shown on unified /workspace)
  const tabBar = el('div', undefined, 'vf-workbench-tabs')
  tabBar.setAttribute('role', 'tablist')
  tabBar.setAttribute('aria-label', 'Workspace mode')
  const tabButtons = new Map<WorkbenchTab, HTMLButtonElement>()
  if (focus === 'all') {
    for (const tab of WORKSPACE_TABS) {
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

  const editorToolsRight = el('div', undefined, 'workspace-toolbar-right')

  const sampleCodeButton = el('button', 'Sample code', 'workspace-sample-btn') as HTMLButtonElement
  sampleCodeButton.type = 'button'
  sampleCodeButton.dataset.sampleAction = 'security-code'

  const sampleManifestButton = el('button', 'Sample manifest', 'workspace-sample-btn') as HTMLButtonElement
  sampleManifestButton.type = 'button'
  sampleManifestButton.dataset.sampleAction = 'dependency-manifest'

  const openFileButton = el('button', 'Open file', 'secondary-button workspace-compact-button') as HTMLButtonElement
  openFileButton.type = 'button'

  const hiddenFileInput = el('input') as HTMLInputElement
  hiddenFileInput.type = 'file'
  hiddenFileInput.hidden = true
  hiddenFileInput.tabIndex = -1
  hiddenFileInput.setAttribute('aria-hidden', 'true')

  editorToolsRight.append(sampleCodeButton, sampleManifestButton, openFileButton, hiddenFileInput)
  editorTop.append(modeGroup, editorToolsRight)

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
    '',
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
  statusBar.append(countMeta, filePrivacyNote)

  const inlineError = el('p', '', 'workspace-inline-error')
  inlineError.setAttribute('role', 'alert')
  inlineError.hidden = true

  const actionRow = el('div', undefined, 'workspace-actions')
  const runButton = el('button', 'Verify Code', 'primary-button workspace-action-button') as HTMLButtonElement
  runButton.type = 'button'
  const securityButton = el('button', 'Security checks', 'secondary-button workspace-action-button') as HTMLButtonElement
  securityButton.type = 'button'
  const clearButton = el('button', 'Clear', 'secondary-button workspace-action-button') as HTMLButtonElement
  clearButton.type = 'button'
  actionRow.append(runButton, securityButton, clearButton)

  editorPanel.append(editorTop, filenameRow, editorWrap, statusBar, inlineError, actionRow)

  // Right pane: findings panel
  const findingsPanel = el('section', undefined, 'panel workspace-findings-panel')
  findingsPanel.setAttribute('aria-live', 'polite')

  grid.append(editorPanel, findingsPanel)
  let disposeCodingAgent: (() => void) | undefined
  let codingAgentBridge: CodingAgentBridge | undefined
  const codingContainer = el('div', undefined, 'workspace-coding-host')
  const activeTimers = new Set<number>()
  const scheduleTimer = (fn: () => void, ms: number): number => {
    const id = window.setTimeout(() => {
      activeTimers.delete(id)
      fn()
    }, ms)
    activeTimers.add(id)
    return id
  }

  // /secure Repository Deep Scan Findings Table state & DOM
  let snippetWorkbenchOpen = focus !== 'secure'
  let secureLoading = focus === 'secure'
  let secureLoadEpoch = 0
  let secureRepoFilter = ''
  let secureSearchQuery = ''
  let secureConnectedRepos: string[] = []
  let secureTriageRows: DeepScanFindingRow[] = []
  let secureSessionReviewRows: DeepScanFindingRow[] = []
  let secureSessionSecurityRows: DeepScanFindingRow[] = []
  let activeDrawerState:
    | Readonly<{ mode: 'reproduce'; row: DeepScanFindingRow }>
    | Readonly<{ mode: 'fix-fallback'; row: DeepScanFindingRow; promptText: string }>
    | null = null
  let drawerReturnFocusKey: string | undefined

  let secureSection: HTMLElement | undefined
  let secureRepoSelect: HTMLSelectElement | undefined
  let secureSearchInput: HTMLInputElement | undefined
  let securePasteSnippetBtn: HTMLButtonElement | undefined
  let secureRunDeepScanBtn: HTMLButtonElement | undefined
  let secureStatusBanner: HTMLParagraphElement | undefined
  let secureTableBody: HTMLTableSectionElement | undefined
  let secureDrawer: HTMLElement | undefined

  const findSecureFocusTarget = (rootEl: HTMLElement | undefined, focusKey: string): HTMLElement | null => {
    if (!rootEl || !focusKey) return null
    let hit: HTMLElement | null = null
    walkSubtree(rootEl, (node) => {
      if (!hit && node.dataset?.focusKey === focusKey && !node.hidden && !(node as HTMLButtonElement).disabled) {
        hit = node
      }
    })
    return hit
  }

  const captureSecureTableFocusKey = (): string | undefined => {
    if (typeof document === 'undefined' || !secureTableBody) return undefined
    const active = document.activeElement as
      | (HTMLElement & { dataset?: Record<string, string> })
      | null
    if (!active) return undefined
    const isInside =
      active === secureTableBody ||
      (typeof secureTableBody.contains === 'function' && secureTableBody.contains(active))
    if (!isInside) return undefined
    return active.dataset?.focusKey?.trim() || undefined
  }

  const focusSecureTarget = (focusKey: string | undefined, fallback?: HTMLElement): void => {
    if (focusKey) {
      const target = findSecureFocusTarget(secureSection, focusKey)
      if (target && typeof target.focus === 'function') {
        target.focus({ preventScroll: true })
        return
      }
    }
    const fb = fallback ?? secureSection
    if (fb && typeof fb.focus === 'function') {
      fb.focus({ preventScroll: true })
    }
  }

  const getAllSecureRows = (): DeepScanFindingRow[] => [
    ...secureSessionReviewRows,
    ...secureSessionSecurityRows,
    ...secureTriageRows,
  ]

  const setSecureStatus = (message: string, warn = false): void => {
    if (secureStatusBanner) {
      secureStatusBanner.textContent = message
      secureStatusBanner.className = warn
        ? 'vf-secure-status-banner is-warn'
        : 'vf-secure-status-banner'
      secureStatusBanner.hidden = !message
    }
  }

  const syncSnippetWorkbenchVisibility = (): void => {
    if (focus !== 'secure') return
    grid.hidden = !snippetWorkbenchOpen
    if (securePasteSnippetBtn) {
      securePasteSnippetBtn.setAttribute('aria-expanded', String(snippetWorkbenchOpen))
    }
  }

  const syncSecureRepoOptions = (): void => {
    if (!secureRepoSelect) return
    const allRepos = new Set<string>(secureConnectedRepos)
    for (const row of getAllSecureRows()) {
      if (row.repository && row.repository !== 'Workspace' && row.repository !== 'Local snippet') {
        allRepos.add(row.repository)
      }
    }
    const sortedRepos = Array.from(allRepos).sort((a, b) => a.localeCompare(b))
    const allOpt = el('option', 'All repositories') as HTMLOptionElement
    allOpt.value = ''
    const optionsList: HTMLOptionElement[] = [allOpt]
    for (const repo of sortedRepos) {
      const opt = el('option', repo) as HTMLOptionElement
      opt.value = repo
      optionsList.push(opt)
    }
    if (secureRepoFilter && !sortedRepos.includes(secureRepoFilter)) {
      secureRepoFilter = ''
    }
    secureRepoSelect.replaceChildren(...optionsList)
    secureRepoSelect.value = secureRepoFilter
  }

  const renderSecureDrawer = (moveFocusIntoDrawer = false): void => {
    if (!secureDrawer) return
    if (!activeDrawerState) {
      secureDrawer.hidden = true
      secureDrawer.replaceChildren()
      return
    }
    secureDrawer.hidden = false
    const { row } = activeDrawerState
    const head = el('div', undefined, 'vf-secure-drawer-head')
    const headCopy = el('div')
    const headingText =
      activeDrawerState.mode === 'reproduce'
        ? `Reproduce: ${row.title}`
        : `Fix Prompt: ${row.title}`
    headCopy.append(el('h3', headingText))
    const metaParts = [row.repository, row.location, row.cwe, row.category].filter(Boolean)
    headCopy.append(el('p', metaParts.join(' · '), 'vf-secure-drawer-meta'))

    const closeBtn = el(
      'button',
      'Close',
      'vf-ds-btn vf-ds-btn-outline vf-secure-action-btn',
    ) as HTMLButtonElement
    closeBtn.type = 'button'
    closeBtn.dataset.action = 'close-secure-drawer'
    closeBtn.dataset.focusKey = 'secure-drawer-close'
    closeBtn.addEventListener('click', () => {
      const returnKey = drawerReturnFocusKey
      drawerReturnFocusKey = undefined
      activeDrawerState = null
      renderSecureDrawer(false)
      renderSecureFindingsTable(false)
      focusSecureTarget(returnKey, secureSection)
    })
    head.append(headCopy, closeBtn)

    const nodes: HTMLElement[] = [head]
    let drawerInitialFocus: HTMLElement = closeBtn
    if (activeDrawerState.mode === 'reproduce') {
      nodes.push(el('p', row.impact, 'vf-secure-drawer-body'))
      if (row.evidence) {
        const pre = el('pre', undefined, 'vf-secure-drawer-pre')
        pre.append(el('code', row.evidence))
        nodes.push(pre)
      }
      const actions = el('div', undefined, 'vf-secure-drawer-actions')
      if (options.onNavigate) {
        const verifyBtn = el(
          'button',
          'Open in Verify Code',
          'vf-ds-btn vf-ds-btn-primary vf-secure-action-btn',
        ) as HTMLButtonElement
        verifyBtn.type = 'button'
        verifyBtn.dataset.action = 'drawer-open-verify'
        verifyBtn.addEventListener('click', () => {
          options.onNavigate?.('/verify')
        })
        actions.append(verifyBtn)
      }
      const loadSnippetBtn = el(
        'button',
        'Load in snippet workbench',
        'vf-ds-btn vf-ds-btn-outline vf-secure-action-btn',
      ) as HTMLButtonElement
      loadSnippetBtn.type = 'button'
      loadSnippetBtn.dataset.action = 'drawer-load-snippet'
      loadSnippetBtn.addEventListener('click', () => {
        snippetWorkbenchOpen = true
        syncSnippetWorkbenchVisibility()
        const destinationCodeDraft = mode === 'code' ? textarea.value : drafts.code
        setMode('code')
        if (row.evidence && !destinationCodeDraft.trim()) {
          textarea.value = row.evidence
          drafts.code = row.evidence
          updateEditorChrome()
        } else if (row.evidence && destinationCodeDraft.trim()) {
          setSecureStatus('Opened snippet workbench with your existing Code draft preserved.')
        }
        textarea.focus()
      })
      actions.append(loadSnippetBtn)
      nodes.push(actions)
    } else {
      nodes.push(
        el(
          'p',
          'Clipboard access was unavailable. Select and copy the AI fix prompt below, or open Coding Agent.',
          'vf-secure-drawer-body',
        ),
      )
      const promptBox = el('textarea', undefined, 'workspace-copy-textarea') as HTMLTextAreaElement
      promptBox.readOnly = true
      promptBox.rows = 7
      promptBox.value = activeDrawerState.promptText
      promptBox.setAttribute('aria-label', 'Deep scan fix prompt')
      nodes.push(promptBox)
      drawerInitialFocus = promptBox

      if (options.onNavigate) {
        const actions = el('div', undefined, 'vf-secure-drawer-actions')
        const openAgentBtn = el(
          'button',
          'Open in Coding Agent',
          'vf-ds-btn vf-ds-btn-primary vf-secure-action-btn',
        ) as HTMLButtonElement
        openAgentBtn.type = 'button'
        openAgentBtn.dataset.action = 'drawer-open-workspace'
        openAgentBtn.addEventListener('click', () => {
          options.onNavigate?.('/workspace')
        })
        actions.append(openAgentBtn)
        nodes.push(actions)
      }
    }

    secureDrawer.replaceChildren(...nodes)
    if (moveFocusIntoDrawer && typeof drawerInitialFocus.focus === 'function') {
      drawerInitialFocus.focus({ preventScroll: true })
    }
  }

  const renderSecureFindingsTable = (preserveTableFocus = true): void => {
    if (!secureTableBody) return
    const previousFocusKey = preserveTableFocus ? captureSecureTableFocusKey() : undefined
    const allRows = getAllSecureRows()
    const visibleRows = filterDeepScanRows(allRows, secureRepoFilter, secureSearchQuery)

    if (secureLoading && allRows.length === 0) {
      const tr = el('tr')
      const td = el('td', undefined, 'vf-secure-empty-cell') as HTMLTableCellElement
      td.colSpan = 4
      td.setAttribute('colspan', '4')
      const box = el('div', undefined, 'vf-secure-empty-box')
      box.append(el('p', 'Loading deep scan findings…'))
      td.append(box)
      tr.append(td)
      secureTableBody.replaceChildren(tr)
      return
    }

    if (visibleRows.length === 0) {
      const tr = el('tr')
      const td = el('td', undefined, 'vf-secure-empty-cell') as HTMLTableCellElement
      td.colSpan = 4
      td.setAttribute('colspan', '4')
      const box = el('div', undefined, 'vf-secure-empty-box')
      if (allRows.length > 0 && (secureRepoFilter || secureSearchQuery.trim())) {
        box.append(
          el('h3', 'No findings match the current filters'),
          el('p', 'Adjust the repository selector or search query to view all deep scan findings.'),
        )
        const clearFilterBtn = el(
          'button',
          'Clear filters',
          'vf-ds-btn vf-ds-btn-outline vf-secure-action-btn',
        ) as HTMLButtonElement
        clearFilterBtn.type = 'button'
        clearFilterBtn.dataset.action = 'clear-secure-filters'
        clearFilterBtn.dataset.focusKey = 'secure-clear-filters'
        clearFilterBtn.addEventListener('click', () => {
          secureRepoFilter = ''
          secureSearchQuery = ''
          if (secureRepoSelect) secureRepoSelect.value = ''
          if (secureSearchInput) secureSearchInput.value = ''
          renderSecureFindingsTable(false)
          focusSecureTarget(undefined, secureSearchInput ?? secureRepoSelect ?? secureSection)
        })
        box.append(clearFilterBtn)
      } else {
        box.append(
          el('h3', 'No deep scan findings yet'),
          el(
            'p',
            'Paste a source file or dependency manifest for an immediate deep scan, or connect repositories to surface findings here.',
          ),
        )
        const openSnippetBtn = el(
          'button',
          'Paste snippet',
          'vf-ds-btn vf-ds-btn-outline vf-secure-action-btn',
        ) as HTMLButtonElement
        openSnippetBtn.type = 'button'
        openSnippetBtn.dataset.action = 'empty-open-snippet'
        openSnippetBtn.dataset.focusKey = 'secure-empty-open-snippet'
        openSnippetBtn.addEventListener('click', () => {
          snippetWorkbenchOpen = true
          syncSnippetWorkbenchVisibility()
          textarea.focus()
        })
        box.append(openSnippetBtn)
      }
      td.append(box)
      tr.append(td)
      secureTableBody.replaceChildren(tr)
      if (previousFocusKey) {
        focusSecureTarget(previousFocusKey, secureSection)
      }
      return
    }

    const rowNodes = visibleRows.map((row) => {
      const tr = el('tr')
      tr.dataset.findingId = row.id
      tr.dataset.severity = row.severity
      tr.dataset.status = row.status

      // Col 1: Finding (Title + Category + CWE badge + Repo + Status pill + Relative age)
      const findingTd = el('td')
      const findingCell = el('div', undefined, 'vf-secure-finding-cell')
      findingCell.append(el('span', row.title, 'vf-secure-finding-title'))

      const meta = el('div', undefined, 'vf-secure-finding-meta')
      meta.append(el('span', row.category, 'vf-secure-finding-category'))
      if (row.cwe) {
        meta.append(el('span', row.cwe, 'vf-secure-cwe-badge'))
      }
      meta.append(el('span', row.repository, 'vf-secure-finding-repo'))
      const statusClass =
        row.status === 'in_progress' ? 'is-in-progress' : `is-${row.status}`
      meta.append(
        el('span', DEEP_SCAN_STATUS_LABELS[row.status], `vf-secure-status-pill ${statusClass}`),
      )
      const ageEl = el('time', formatRelativeAge(row.ageIso), 'vf-secure-age')
      if (row.ageIso) {
        ageEl.setAttribute('datetime', row.ageIso)
      }
      meta.append(ageEl)
      findingCell.append(meta)
      findingTd.append(findingCell)

      // Col 2: Impact
      const impactTd = el('td', undefined, 'vf-secure-impact-cell')
      const impactSpan = el('span', row.impact, 'vf-secure-impact-text')
      impactSpan.title = row.impact
      impactTd.append(impactSpan)

      // Col 3: Severity (4-bar .vf-ds-sev-meter)
      const sevTd = el('td', undefined, 'vf-secure-severity-cell')
      sevTd.append(buildDeepScanSeverityMeter(row.severity))

      // Col 4: Actions (▷ Reproduce & ✦ Fix)
      const actionsTd = el('td', undefined, 'vf-secure-actions-col')
      const actionsGroup = el('div', undefined, 'vf-secure-actions-group')

      const isReproducing =
        activeDrawerState?.mode === 'reproduce' && activeDrawerState.row.id === row.id
      const reproduceFocusKey = `secure-reproduce:${row.id}`
      const reproduceBtn = el(
        'button',
        '▷ Reproduce',
        'vf-ds-btn vf-ds-btn-outline vf-secure-action-btn',
      ) as HTMLButtonElement
      reproduceBtn.type = 'button'
      reproduceBtn.dataset.action = 'reproduce-finding'
      reproduceBtn.dataset.findingId = row.id
      reproduceBtn.dataset.focusKey = reproduceFocusKey
      reproduceBtn.setAttribute('aria-expanded', String(isReproducing))
      reproduceBtn.addEventListener('click', () => {
        if (activeDrawerState?.mode === 'reproduce' && activeDrawerState.row.id === row.id) {
          drawerReturnFocusKey = undefined
          activeDrawerState = null
          renderSecureDrawer(false)
          renderSecureFindingsTable(false)
          focusSecureTarget(reproduceFocusKey, secureSection)
        } else {
          drawerReturnFocusKey = reproduceFocusKey
          activeDrawerState = { mode: 'reproduce', row }
          renderSecureFindingsTable(false)
          renderSecureDrawer(true)
        }
      })

      const fixFocusKey = `secure-fix:${row.id}`
      const fixBtn = el(
        'button',
        '✦ Fix',
        'vf-ds-btn vf-ds-btn-outline vf-secure-action-btn',
      ) as HTMLButtonElement
      fixBtn.type = 'button'
      fixBtn.dataset.action = 'fix-finding'
      fixBtn.dataset.findingId = row.id
      fixBtn.dataset.focusKey = fixFocusKey
      fixBtn.addEventListener('click', () => {
        const promptText = buildDeepScanFixPrompt(row)
        const openFallbackDrawer = (): void => {
          drawerReturnFocusKey = fixFocusKey
          activeDrawerState = { mode: 'fix-fallback', row, promptText }
          renderSecureFindingsTable(false)
          renderSecureDrawer(true)
        }
        const clip = typeof navigator !== 'undefined' ? navigator.clipboard : undefined
        if (!clip || typeof clip.writeText !== 'function') {
          openFallbackDrawer()
          return
        }
        void clip
          .writeText(promptText)
          .then(() => {
            if (mountController.signal.aborted) return
            fixBtn.textContent = '✓ Copied'
            setSecureStatus(`Copied AI fix prompt for "${row.title}" to clipboard.`)
            scheduleTimer(() => {
              if (!mountController.signal.aborted) {
                fixBtn.textContent = '✦ Fix'
              }
            }, 2000)
          })
          .catch(() => {
            if (!mountController.signal.aborted) {
              openFallbackDrawer()
            }
          })
      })

      actionsGroup.append(reproduceBtn, fixBtn)
      actionsTd.append(actionsGroup)

      tr.append(findingTd, impactTd, sevTd, actionsTd)
      return tr
    })

    secureTableBody.replaceChildren(...rowNodes)
    if (previousFocusKey) {
      focusSecureTarget(previousFocusKey, secureSection)
    }
  }

  const loadSecureFindingsData = async (isManualRefresh = false): Promise<void> => {
    if (focus !== 'secure' || mountController.signal.aborted) return
    const fetchFn =
      options.fetchImpl ??
      (typeof globalThis.fetch === 'function' ? globalThis.fetch.bind(globalThis) : undefined)
    if (!fetchFn) {
      secureLoading = false
      renderSecureFindingsTable()
      return
    }

    const epoch = ++secureLoadEpoch
    secureLoading = true
    if (isManualRefresh) {
      setSecureStatus(
        secureRepoFilter
          ? `Refreshing deep scan findings for ${secureRepoFilter}…`
          : 'Refreshing deep scan findings…',
      )
    }
    renderSecureFindingsTable()

    const fetchJsonQuiet = async (url: string): Promise<{ ok: boolean; status: number; data: unknown }> => {
      try {
        const res = await fetchFn(url, {
          method: 'GET',
          credentials: 'same-origin',
          headers: { Accept: 'application/json' },
          signal: mountController.signal,
        })
        const data = await readJson(res)
        return { ok: res.ok, status: res.status, data }
      } catch {
        return { ok: false, status: 0, data: null }
      }
    }

    const [triageRes, dashRes] = await Promise.all([
      fetchJsonQuiet('/v1/me/triage'),
      fetchJsonQuiet('/v1/me/dashboard'),
    ])

    if (mountController.signal.aborted || epoch !== secureLoadEpoch) return
    secureLoading = false

    if (dashRes.ok) {
      secureConnectedRepos = parseConnectedRepositories(dashRes.data)
    }
    if (triageRes.ok) {
      secureTriageRows = parseDeepScanTriageRows(triageRes.data)
      if (isManualRefresh) {
        setSecureStatus(
          secureRepoFilter
            ? `Findings refreshed for ${secureRepoFilter}. Paste a snippet below to run an immediate ad-hoc deep scan.`
            : 'Deep scan findings refreshed. Paste a snippet below to run an immediate ad-hoc deep scan.',
        )
      } else {
        setSecureStatus('')
      }
    } else if (triageRes.status !== 401 && triageRes.status !== 403) {
      setSecureStatus(
        triageRes.status >= 400
          ? `Could not load workspace findings (HTTP ${triageRes.status}). Use the inline snippet workbench below to run a local Deep Scan.`
          : 'Could not reach Veriforge to load workspace findings. Use the inline snippet workbench below to run a local Deep Scan.',
        true,
      )
    } else if (isManualRefresh) {
      setSecureStatus(
        'Could not refresh workspace findings. Use the inline snippet workbench below to run a local Deep Scan.',
        true,
      )
    }

    syncSecureRepoOptions()
    renderSecureFindingsTable()
  }

  if (focus === 'secure') {
    secureSection = el('section', undefined, 'vf-secure-section')
    secureSection.dataset.role = 'secure-findings-section'
    secureSection.tabIndex = -1
    secureSection.setAttribute('tabindex', '-1')

    const toolbar = el('div', undefined, 'vf-ds-toolbar vf-secure-toolbar')
    toolbar.dataset.role = 'secure-toolbar'

    const leftControls = el('div', undefined, 'vf-secure-toolbar-left')
    secureRepoSelect = el('select', undefined, 'vf-select vf-secure-repo-select') as HTMLSelectElement
    secureRepoSelect.dataset.role = 'secure-repo-select'
    secureRepoSelect.setAttribute('aria-label', 'Filter by repository')
    const defaultRepoOpt = el('option', 'All repositories') as HTMLOptionElement
    defaultRepoOpt.value = ''
    secureRepoSelect.append(defaultRepoOpt)
    secureRepoSelect.addEventListener('change', () => {
      secureRepoFilter = secureRepoSelect?.value ?? ''
      renderSecureFindingsTable()
    })

    secureSearchInput = el('input', undefined, 'vf-input vf-secure-search-input') as HTMLInputElement
    secureSearchInput.type = 'search'
    secureSearchInput.placeholder = 'Search findings, CWE, or repo…'
    secureSearchInput.dataset.role = 'secure-search-input'
    secureSearchInput.setAttribute('aria-label', 'Search deep scan findings')
    secureSearchInput.addEventListener('input', () => {
      secureSearchQuery = secureSearchInput?.value ?? ''
      renderSecureFindingsTable()
    })

    leftControls.append(secureRepoSelect, secureSearchInput)

    const rightControls = el('div', undefined, 'vf-secure-toolbar-right')
    securePasteSnippetBtn = el(
      'button',
      'Paste snippet',
      'vf-ds-btn vf-ds-btn-outline vf-secure-toggle-snippet',
    ) as HTMLButtonElement
    securePasteSnippetBtn.type = 'button'
    securePasteSnippetBtn.dataset.action = 'toggle-snippet-workbench'
    securePasteSnippetBtn.setAttribute('aria-expanded', 'false')
    securePasteSnippetBtn.addEventListener('click', () => {
      snippetWorkbenchOpen = !snippetWorkbenchOpen
      syncSnippetWorkbenchVisibility()
      if (snippetWorkbenchOpen) {
        textarea.focus()
      }
    })

    secureRunDeepScanBtn = el(
      'button',
      'Run deep scan',
      'vf-ds-btn vf-ds-btn-primary',
    ) as HTMLButtonElement
    secureRunDeepScanBtn.type = 'button'
    secureRunDeepScanBtn.dataset.action = 'run-deep-scan'
    secureRunDeepScanBtn.addEventListener('click', () => {
      if (snippetWorkbenchOpen && textarea.value.trim().length > 0) {
        runButton.click()
        return
      }
      snippetWorkbenchOpen = true
      syncSnippetWorkbenchVisibility()
      void loadSecureFindingsData(true)
      textarea.focus()
    })

    rightControls.append(securePasteSnippetBtn, secureRunDeepScanBtn)
    toolbar.append(leftControls, rightControls)

    secureStatusBanner = el('p', '', 'vf-secure-status-banner') as HTMLParagraphElement
    secureStatusBanner.setAttribute('role', 'status')
    secureStatusBanner.setAttribute('aria-live', 'polite')
    secureStatusBanner.dataset.role = 'secure-status-banner'
    secureStatusBanner.hidden = true

    const tableWrap = el('div', undefined, 'vf-ds-table-wrap')
    const table = el('table', undefined, 'vf-ds-table vf-secure-table')
    table.dataset.role = 'secure-findings-table'

    const thead = el('thead')
    const headRow = el('tr')
    const columns: ReadonlyArray<{ label: string; className?: string }> = [
      { label: 'Finding' },
      { label: 'Impact' },
      { label: 'Severity' },
      { label: 'Actions', className: 'vf-secure-actions-col' },
    ]
    for (const col of columns) {
      const th = el('th', col.label, col.className)
      th.setAttribute('scope', 'col')
      headRow.append(th)
    }
    thead.append(headRow)

    secureTableBody = el('tbody') as HTMLTableSectionElement
    table.append(thead, secureTableBody)
    tableWrap.append(table)

    secureDrawer = el('section', undefined, 'vf-secure-drawer')
    secureDrawer.dataset.role = 'secure-finding-drawer'
    secureDrawer.setAttribute('aria-live', 'polite')
    secureDrawer.tabIndex = -1
    secureDrawer.setAttribute('tabindex', '-1')
    secureDrawer.hidden = true

    secureSection.append(toolbar, secureStatusBanner, tableWrap, secureDrawer)
    grid.classList.add('vf-secure-workbench-wrap')
  }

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
        setWorkbenchNotice(`Loaded ${file.path} into Deep Scan and running Security checks…`)
        securityButton.click()
      },
    })
    sanitizeCodingAgentLabels(codingContainer, mountController.signal)
    main.append(header, tabBar, workbenchNotice, codingContainer, grid)
  } else if (focus === 'secure' && secureSection) {
    main.append(header, workbenchNotice, secureSection, grid)
  } else {
    main.append(header, workbenchNotice, grid)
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
    scanRepository: string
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
    const isSecurityMode = effectiveReviewMode() === 'security'
    if (focus === 'all') {
      const showAgent = activeTab === 'agent'
      codingContainer.hidden = !showAgent
      grid.hidden = showAgent
      tabButtons.forEach((btn, id) => {
        btn.setAttribute('aria-selected', String(id === activeTab))
      })
    }
    runButton.textContent = isSecurityMode ? 'Run Deep Scan' : 'Verify Code'
    securityButton.hidden = !isSecurityMode
    sampleCodeButton.hidden = !isSecurityMode
    sampleManifestButton.hidden = !isSecurityMode
    filePrivacyNote.textContent = isSecurityMode
      ? 'Local files stay private until scanned. Dependency checks send only manifest package names and versions.'
      : 'Local files are read locally before submission. Avoid pasting secrets or credentials.'
    if (!currentView) {
      renderEmptyFindings()
    }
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

  sampleCodeButton.addEventListener('click', () => {
    setMode('code')
    filenameInput.value = STARTER_SNIPPETS.securityAuditCode.filename
    textarea.value = STARTER_SNIPPETS.securityAuditCode.content
    drafts.code = textarea.value
    setInlineError('')
    updateEditorChrome()
    textarea.focus()
  })

  sampleManifestButton.addEventListener('click', () => {
    setMode('code')
    filenameInput.value = STARTER_SNIPPETS.dependencyManifest.filename
    textarea.value = STARTER_SNIPPETS.dependencyManifest.content
    drafts.code = textarea.value
    setInlineError('')
    updateEditorChrome()
    textarea.focus()
  })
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

  const captureFindingsFocus = (): { focusKey?: string } | null => {
    if (typeof document === 'undefined') return null
    const active = document.activeElement as
      | (HTMLElement & { dataset?: Record<string, string> })
      | null
    if (!active) return null
    const isInside =
      active === findingsPanel ||
      (typeof findingsPanel.contains === 'function' && findingsPanel.contains(active))
    if (!isInside) return null
    return { focusKey: active.dataset?.focusKey?.trim() || undefined }
  }

  const findFindingsFocusTarget = (focusKey: string): HTMLElement | null => {
    const walk = (node: unknown): HTMLElement | null => {
      if (!node || typeof node !== 'object') return null
      const candidate = node as HTMLElement & {
        children?: ArrayLike<unknown>
        dataset?: Record<string, string>
      }
      if (candidate.dataset?.focusKey === focusKey) return candidate
      if (candidate.children) {
        for (let i = 0; i < candidate.children.length; i += 1) {
          const hit = walk(candidate.children[i])
          if (hit) return hit
        }
      }
      return null
    }
    return walk(findingsPanel)
  }

  const restoreFindingsFocus = (captured: { focusKey?: string } | null): void => {
    if (!captured) return
    if (captured.focusKey) {
      const target = findFindingsFocusTarget(captured.focusKey)
      const isDisabled =
        target !== null &&
        (Boolean((target as HTMLButtonElement).disabled) ||
          target.hidden === true ||
          target.getAttribute?.('aria-disabled') === 'true')
      if (target && !isDisabled && typeof target.focus === 'function') {
        target.focus({ preventScroll: true })
        return
      }
    }
    findingsPanel.tabIndex = -1
    findingsPanel.setAttribute('tabindex', '-1')
    if (typeof findingsPanel.focus === 'function') {
      findingsPanel.focus({ preventScroll: true })
    }
  }

  const renderEmptyFindings = (): void => {
    const previousFocus = captureFindingsFocus()
    try {
      syncJumpAvailability = undefined
      liveReviewStatusNode = undefined
      liveReviewJobNode = undefined
      const isSecurityMode = effectiveReviewMode() === 'security'
      findingsPanel.replaceChildren(
        el('h2', 'Findings', 'workspace-panel-heading'),
        el(
          'p',
          isSecurityMode
            ? 'Findings will appear here after you run a Deep Scan or Security checks.'
            : 'Findings will appear here after you verify code or a unified diff.',
          'workspace-empty-lead',
        ),
        el(
          'p',
          isSecurityMode
            ? 'Run Deep Scan for full security analysis, or use Security checks to run deterministic runtime rules and Dependency Advisories locally.'
            : 'Verify Code checks your pasted file or unified diff and returns line-verified findings with fix prompts and Markdown export.',
          'muted',
        ),
      )
    } finally {
      restoreFindingsFocus(previousFocus)
    }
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

  const buildFindingBaseKey = (finding: WorkspaceFinding): string => {
    const findingSource = isSecurityFinding(finding) ? finding.source : 'review-core'
    return `${findingSource}|${optionalTrimmedString(finding.file) ?? ''}|${safeLineNumber(finding.line) ?? ''}|${safeFindingTitle(finding.title)}`
  }

  const renderFindingCard = (
    finding: WorkspaceFinding,
    snapshot: WorkspaceSnapshot,
    jumpButtons: HTMLButtonElement[],
    findingKey: string,
  ): HTMLElement => {
    const article = el('article', undefined, 'finding workspace-finding')
    article.dataset.findingKey = findingKey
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
      jumpButton.dataset.focusKey = `finding-jump:${findingKey}`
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
        advisoryLink.dataset.focusKey = `finding-advisory:${findingKey}`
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
    copyButton.dataset.focusKey = `finding-copy:${findingKey}`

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
          if (mountController.signal.aborted) return
          fallbackWrap.hidden = true
          copyButton.textContent = 'Copied fix prompt'
          if (resetTimer !== undefined) {
            window.clearTimeout(resetTimer)
            activeTimers.delete(resetTimer)
          }
          resetTimer = scheduleTimer(() => {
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
    const previousFocus = captureFindingsFocus()
    try {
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
      sendToAgentBtn.dataset.focusKey = 'workspace-send-to-agent'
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
      downloadButton.dataset.focusKey = 'workspace-download-report'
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
      stopButton.dataset.focusKey = 'workspace-stop-waiting'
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
      const skeleton = el('div', undefined, 'vf-skeleton-stack')
      skeleton.setAttribute('aria-hidden', 'true')
      skeleton.append(
        el('div', undefined, 'vf-skeleton vf-skeleton-line is-medium'),
        el('div', undefined, 'vf-skeleton vf-skeleton-line is-short'),
      )
      runningBox.append(statusNode, jobNode, skeleton, stopButton)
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
        const keyCounts = new Map<string, number>()
        list.replaceChildren(
          ...visibleFindings.map((finding) => {
            const baseKey = buildFindingBaseKey(finding)
            const occurrence = keyCounts.get(baseKey) ?? 0
            keyCounts.set(baseKey, occurrence + 1)
            return renderFindingCard(finding, snapshot, jumpButtons, `${baseKey}#${occurrence}`)
          }),
        )
      }
      updateJumpAvailability()
    }

    for (const sourceOpt of FINDING_SOURCE_FILTERS) {
      const count = filterFindingsBySource(findings, sourceOpt.id).length
      if (sourceOpt.id !== 'all' && count === 0) continue
      const label =
        sourceOpt.id === 'review-core' && effectiveReviewMode() !== 'security'
          ? 'Code Review'
          : SOURCE_FILTER_LABELS[sourceOpt.id]
      const btn = el('button', `${label} (${count})`, 'vf-source-filter-pill') as HTMLButtonElement
      btn.type = 'button'
      btn.dataset.focusKey = `workspace-source-filter:${sourceOpt.id}`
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
      button.dataset.focusKey = `workspace-severity-filter:${value}`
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
    } finally {
      restoreFindingsFocus(previousFocus)
    }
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
          if (securityResult.ran) {
            markOnboardingMilestone('securityOrSandboxRun')
          }
          if (focus === 'secure') {
            secureSessionSecurityRows = deepScanRowsFromWorkspaceFindings(
              securityResult.findings,
              'session-security',
              currentView.scanRepository,
            )
            syncSecureRepoOptions()
            renderSecureFindingsTable()
          }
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
      scanRepository: secureRepoFilter || prepared.sourceLabel || 'Local snippet',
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
      scanRepository: secureRepoFilter || prepared.sourceLabel || 'Local snippet',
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
          if (result.status === 'completed') {
            markOnboardingMilestone('reviewCompleted')
          }
          currentView.reviewState = { kind: 'completed', result }
          if (focus === 'secure' && result.status === 'completed') {
            secureSessionReviewRows = deepScanRowsFromWorkspaceFindings(
              sanitizeFindings(result.findings),
              'session-review',
              currentView.scanRepository,
            )
            syncSecureRepoOptions()
            renderSecureFindingsTable()
          }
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
  if (focus === 'secure') {
    syncSnippetWorkbenchVisibility()
    renderSecureFindingsTable()
    void loadSecureFindingsData(false)
  }

  return () => {
    mountController.abort()
    for (const id of activeTimers) {
      window.clearTimeout(id)
    }
    activeTimers.clear()
    activeRunToken += 1
    activeReviewController?.abort()
    activeSecurityController?.abort()
    disposeCodingAgent?.()
  }
}

function installWorkspaceStyle(): void {
  // Workspace styles are loaded statically via src/styles/workspace.css in src/main.ts.
}
