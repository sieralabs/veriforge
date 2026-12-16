import {
  emptyFindingsMessage,
  findingBadges,
  isTerminalOpenStatus,
  mergePolledOpenReview,
  modelSummary,
  openReviewCoverageSummary,
  openReviewErrorMessage,
  type OpenReviewFinding,
  type OpenReviewResult,
} from './open-review'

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
  const severity = safeSeverityLabel(finding?.severity)
  const location = formatFindingLocation(finding, filename)
  const title = safeFindingTitle(finding?.title)
  const lines = [
    'Fix the following Veriforge review finding:',
    '',
    `- Severity: ${severity}`,
    `- Location: ${location}`,
    `- Finding: ${title}`,
  ]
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

export function buildMarkdownReport(result: WorkspaceReviewResult, sourceLabel: string): string {
  const findings = sanitizeFindings(result?.findings)
  const warnings = sanitizeWarnings(result?.warnings)
  const coverage = sanitizeCoverage(result?.coverage)
  const counts = countFindingsBySeverity(findings)
  const knownTotal = counts.critical + counts.high + counts.medium + counts.low + counts.info
  const unknownCount = findings.length - knownTotal
  const label = optionalTrimmedString(sourceLabel) ?? 'Workspace input'
  const jobId = optionalTrimmedString(result?.job_id) ?? 'unknown'
  const status = optionalTrimmedString(result?.status) ?? 'unknown'
  const filesReviewed =
    typeof result?.files_reviewed === 'number' && Number.isFinite(result.files_reviewed)
      ? Math.max(0, Math.trunc(result.files_reviewed))
      : 0
  const modelStatus = optionalTrimmedString(result?.model_status)
  const model = optionalTrimmedString(result?.model)
  const truncated = Boolean(result?.truncated)

  const lines = [
    '# Veriforge Workspace Review Report',
    '',
    `- Source: ${label}`,
    `- Job ID: ${jobId}`,
    `- Status: ${status}`,
    `- Files reviewed: ${filesReviewed}`,
    `- Model: ${modelSummary(modelStatus, model)}`,
    `- Truncated input: ${truncated ? 'yes' : 'no'}`,
  ]
  if (coverage) {
    lines.push(`- ${openReviewCoverageSummary(coverage)}`)
  }
  lines.push(
    '',
    '> Note: Submitted code was analyzed statically by the Veriforge review core and was never executed.',
    '',
    '## Summary',
    '',
    `- Total findings: ${findings.length}`,
    unknownCount > 0
      ? `- Severity counts: critical ${counts.critical}, high ${counts.high}, medium ${counts.medium}, low ${counts.low}, info ${counts.info}, unknown ${unknownCount}`
      : `- Severity counts: critical ${counts.critical}, high ${counts.high}, medium ${counts.medium}, low ${counts.low}, info ${counts.info}`,
  )
  if (warnings?.length) {
    lines.push('', '## Warnings', '')
    for (const warning of warnings) {
      lines.push(`- ${warning}`)
    }
  }
  lines.push('', '## Findings', '')
  if (status !== 'completed') {
    lines.push(`The review ended with status \`${status}\` before findings were returned.`)
  } else if (!findings.length) {
    lines.push(emptyFindingsMessage(modelStatus))
  } else {
    const sorted = sortFindingsBySeverity(findings)
    sorted.forEach((finding, index) => {
      const title = safeFindingTitle(finding.title)
      const severity = safeSeverityLabel(finding.severity)
      lines.push(`### ${index + 1}. [${severity.toUpperCase()}] ${title}`)
      lines.push('')
      lines.push(`- Severity: ${severity}`)
      lines.push(`- Location: ${formatFindingLocation(finding)}`)
      if (finding.citation_verified === true) {
        lines.push('- Citation: verified')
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

async function postOpenDiffReview(diff: string, signal: AbortSignal): Promise<WorkspaceReviewResult> {
  let response: Response
  try {
    response = await fetch('/v1/open/reviews', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ diff, wait: true, wait_seconds: 120 }),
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

export function mountWorkspacePage(root: HTMLElement): void {
  installWorkspaceStyle()

  const main = el('main', undefined, 'shell workspace-page')

  const header = el('header', undefined, 'page-header workspace-header')
  header.append(
    el('p', 'VERIFORGE / WORKSPACE'),
    el('h1', 'Paste code. Get verified findings.'),
    el(
      'p',
      'No account or API key required. Submitted code is analyzed by the Veriforge review core (chunking and citation verification) and is never executed. Do not paste secrets or code you are not authorized to submit. A per-IP rate limit applies.',
      'workspace-header-copy',
    ),
  )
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
    'Local files are read in your browser and sent only when you run a review.',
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
  const clearButton = el('button', 'Clear', 'secondary-button workspace-action-button') as HTMLButtonElement
  clearButton.type = 'button'
  actionRow.append(runButton, clearButton)

  editorPanel.append(editorTop, filenameRow, filePrivacyNote, editorWrap, statusBar, inlineError, actionRow)

  // Right pane: findings panel
  const findingsPanel = el('section', undefined, 'panel workspace-findings-panel')
  findingsPanel.setAttribute('aria-live', 'polite')

  grid.append(editorPanel, findingsPanel)
  main.append(header, grid)
  root.replaceChildren(main)

  // Mutable page state
  let mode: WorkspaceMode = 'code'
  const drafts: Record<WorkspaceMode, string> = { code: '', diff: '' }
  let renderedGutterLines = 1
  let running = false
  let activeRunToken = 0
  let activeAbortController: AbortController | undefined
  let activeFilter: SeverityFilter = 'all'
  let syncJumpAvailability: (() => void) | undefined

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
    findingsPanel.replaceChildren(
      el('h2', 'Findings', 'workspace-panel-heading'),
      el('p', 'Findings will appear here after you run a review.', 'workspace-empty-lead'),
      el(
        'p',
        'A run submits your code (wrapped as a new-file unified diff) or pasted diff to Veriforge. The review core chunks large inputs, analyzes code without executing it, and verifies quoted evidence against submitted lines before returning findings.',
        'muted',
      ),
    )
  }

  const mountRunningView = (
    initialStatus: string,
  ): Readonly<{ update: (statusMessage: string, jobId?: string) => void }> => {
    syncJumpAvailability = undefined
    let latestJobId: string | undefined
    const statusNode = el('p', initialStatus, 'muted')
    const jobNode = el('p', '', 'code-location')
    jobNode.hidden = true
    const stopButton = el('button', 'Stop waiting', 'secondary-button workspace-compact-button') as HTMLButtonElement
    stopButton.type = 'button'
    stopButton.addEventListener('click', () => {
      if (!running) return
      activeRunToken += 1
      activeAbortController?.abort()
      activeAbortController = undefined
      running = false
      runButton.disabled = false
      renderStoppedWaitingState(latestJobId)
    })
    findingsPanel.replaceChildren(
      el('h2', 'Review in progress', 'workspace-panel-heading'),
      statusNode,
      jobNode,
      stopButton,
    )
    return {
      update: (statusMessage: string, jobId?: string) => {
        latestJobId = jobId ?? latestJobId
        if (statusNode.textContent !== statusMessage) {
          statusNode.textContent = statusMessage
        }
        if (latestJobId) {
          const label = `Job ${latestJobId}`
          if (jobNode.textContent !== label) jobNode.textContent = label
          jobNode.hidden = false
        }
      },
    }
  }

  const renderStoppedWaitingState = (jobId?: string): void => {
    syncJumpAvailability = undefined
    findingsPanel.replaceChildren()
    findingsPanel.append(
      el('h2', 'Stopped waiting', 'workspace-panel-heading'),
      el(
        'p',
        jobId
          ? `Stopped polling for job ${jobId}. The server job was not cancelled and may still finish in the background.`
          : 'Stopped waiting in this browser tab. If the submission reached the server, that job was not cancelled and may still finish.',
        'muted',
      ),
    )
    if (jobId) {
      findingsPanel.append(el('p', `Job ${jobId}`, 'code-location'))
    }
  }

  const renderErrorState = (headingText: string, message: string, jobId?: string): void => {
    syncJumpAvailability = undefined
    findingsPanel.replaceChildren()
    findingsPanel.append(
      el('h2', headingText, 'workspace-panel-heading'),
      el('p', message, 'workspace-error-copy'),
    )
    if (jobId) {
      findingsPanel.append(el('p', `Job ${jobId}`, 'code-location'))
    }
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

  const renderCompletedResult = (
    result: WorkspaceReviewResult,
    snapshot: WorkspaceSnapshot,
    sourceLabel: string,
  ): void => {
    syncJumpAvailability = undefined
    findingsPanel.replaceChildren()
    const findings = sanitizeFindings(result.findings)
    const warnings = sanitizeWarnings(result.warnings)
    const coverage = sanitizeCoverage(result.coverage)

    const headerRow = el('div', undefined, 'workspace-result-header')
    headerRow.append(
      el('h2', result.status === 'completed' ? 'Findings' : `Review ${result.status}`, 'workspace-panel-heading'),
    )
    if (result.status === 'completed') {
      const downloadButton = el('button', 'Download report (.md)', 'secondary-button workspace-compact-button') as HTMLButtonElement
      downloadButton.type = 'button'
      downloadButton.addEventListener('click', () => {
        const markdown = buildMarkdownReport(result, sourceLabel)
        downloadMarkdownFile(safeReportFilename(result.job_id), markdown)
      })
      headerRow.append(downloadButton)
    }

    const fileWord = result.files_reviewed === 1 ? 'file' : 'files'
    const summaryParts = [
      `status ${result.status}`,
      `${result.files_reviewed} ${fileWord} reviewed`,
      `model ${modelSummary(result.model_status, result.model)}`,
    ]
    if (result.truncated) summaryParts.push('truncated input')
    summaryParts.push(`job ${result.job_id}`)

    const summary = el('div', undefined, 'workspace-result-summary')
    summary.append(headerRow, el('p', summaryParts.join(' · '), 'muted workspace-summary-meta'))
    if (coverage) {
      summary.append(el('p', openReviewCoverageSummary(coverage), 'open-coverage'))
    }
    findingsPanel.append(summary)

    if (warnings?.length) {
      const warningsBox = el('div', undefined, 'open-warnings')
      warnings.forEach((warning) => warningsBox.append(el('p', warning)))
      findingsPanel.append(warningsBox)
    }

    if (result.status !== 'completed') {
      findingsPanel.append(
        el(
          'p',
          result.status === 'failed'
            ? 'The review failed before findings were returned.'
            : 'The review was cancelled before findings were returned.',
          'muted',
        ),
      )
      return
    }

    if (!findings.length) {
      const emptyClass =
        result.model_status === 'reviewed' ? 'open-no-findings' : 'workspace-empty-nonreviewed'
      findingsPanel.append(el('p', emptyFindingsMessage(result.model_status), emptyClass))
      return
    }

    const counts = countFindingsBySeverity(findings)
    const knownTotal = WORKSPACE_SEVERITIES.reduce((sum, severity) => sum + counts[severity], 0)
    const unknownCount = findings.length - knownTotal
    const presentSeverities = WORKSPACE_SEVERITIES.filter((severity) => counts[severity] > 0)
    if (activeFilter !== 'all' && !presentSeverities.includes(activeFilter)) {
      activeFilter = 'all'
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
      'Input changed since this review; re-run to refresh line links.',
      'workspace-stale-notice',
    )
    staleNotice.hidden = true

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
          : 'Input changed since this review; re-run to refresh line links.'
      }
    }
    syncJumpAvailability = updateJumpAvailability

    const paintFilteredList = (): void => {
      filterButtons.forEach(({ button, value }) => {
        button.setAttribute('aria-pressed', String(activeFilter === value))
      })
      jumpButtons = []
      const visibleFindings = filterFindingsBySeverity(findings, activeFilter)
      list.replaceChildren(
        ...visibleFindings.map((finding) => renderFindingCard(finding, snapshot, jumpButtons)),
      )
      updateJumpAvailability()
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
    findingsPanel.append(staleNotice, filterBar, list)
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

  runButton.addEventListener('click', () => {
    if (running) return
    setInlineError('')
    const editorText = textarea.value
    if (editorText.length > MAX_WORKSPACE_CHARS) {
      setInlineError(
        `Input has ${editorText.length.toLocaleString('en-US')} characters, exceeding the ${MAX_WORKSPACE_CHARS.toLocaleString('en-US')}-character limit.`,
      )
      return
    }
    if (hasBinaryContent(editorText)) {
      setInlineError('Binary-looking content (NUL bytes) cannot be submitted for review.')
      return
    }

    let diffPayload: string
    let sourceLabel: string
    let submittedFilename: string | undefined

    if (mode === 'code') {
      try {
        const validFilename = validateWorkspaceFilename(filenameInput.value)
        filenameInput.value = validFilename
        diffPayload = codeToUnifiedDiff(validFilename, editorText)
        sourceLabel = validFilename
        submittedFilename = validFilename
      } catch (error) {
        setInlineError(error instanceof Error ? error.message : 'Check the filename and source code.')
        return
      }
    } else {
      const normalized = normalizeLineEndings(editorText)
      if (!normalized.trim()) {
        setInlineError('Paste a unified diff before running a review.')
        return
      }
      if (!looksLikeUnifiedDiff(normalized)) {
        setInlineError(
          'Input does not look like a unified diff. Expected a "diff --git " header, or a "--- "/"+++ " header pair with an "@@" hunk header.',
        )
        return
      }
      diffPayload = normalized
      sourceLabel = 'Unified diff'
      submittedFilename = undefined
    }

    const snapshot: WorkspaceSnapshot = {
      mode,
      filename: submittedFilename,
      text: editorText,
    }

    running = true
    runButton.disabled = true
    activeRunToken += 1
    const runToken = activeRunToken
    const controller = new AbortController()
    activeAbortController = controller
    activeFilter = 'all'

    const runningView = mountRunningView('Submitting review input to Veriforge…')

    void (async () => {
      let currentJobId: string | undefined
      try {
        let result = await postOpenDiffReview(diffPayload, controller.signal)
        if (runToken !== activeRunToken) return
        currentJobId = result.job_id

        while (!isTerminalOpenStatus(result.status)) {
          runningView.update(
            `Status: ${result.status}. Analysis can take a few minutes; keep this tab open or stop waiting.`,
            result.job_id,
          )
          await abortableSleep(POLL_INTERVAL_MS, controller.signal)
          if (runToken !== activeRunToken) return
          const polled = await getOpenReview(result.job_id, controller.signal)
          if (runToken !== activeRunToken) return
          result = assertOpenReviewResult(
            mergePolledOpenReview(result as OpenReviewResult, polled as OpenReviewResult),
          )
        }

        renderCompletedResult(result, snapshot, sourceLabel)
      } catch (error) {
        if (runToken !== activeRunToken || controller.signal.aborted) return
        const message =
          error instanceof Error ? error.message : 'The review service could not be reached.'
        renderErrorState(
          currentJobId ? 'Review did not finish' : 'Review could not start',
          message,
          currentJobId,
        )
      } finally {
        if (runToken === activeRunToken) {
          running = false
          runButton.disabled = false
          activeAbortController = undefined
        }
      }
    })()
  })

  updateEditorChrome()
  renderEmptyFindings()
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
