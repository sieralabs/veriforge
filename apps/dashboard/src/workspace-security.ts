export type SecuritySeverity = 'critical' | 'high' | 'medium' | 'low' | 'info'
export type SecurityFindingSource = 'dependency' | 'runtime'
export type DependencyManifestKind =
  | 'package.json'
  | 'go.mod'
  | 'Cargo.toml'
  | 'requirements.txt'
  | 'pom.xml'
  | 'build.gradle'
  | 'build.gradle.kts'
  | 'composer.json'
  | 'csproj'
  | 'packages.lock.json'
  | 'Gemfile.lock'
  | 'Pipfile.lock'
  | 'poetry.lock'
  | 'pnpm-lock.yaml'
  | 'yarn.lock'
export type DependencyEcosystem =
  | 'npm'
  | 'Go'
  | 'crates.io'
  | 'PyPI'
  | 'Maven'
  | 'Packagist'
  | 'NuGet'
  | 'RubyGems'

export const SUPPORTED_DEPENDENCY_MANIFESTS =
  'package.json, go.mod, Cargo.toml, requirements.txt, pom.xml, build.gradle(.kts), composer.json, *.csproj, packages.lock.json, Gemfile.lock, Pipfile.lock, poetry.lock, pnpm-lock.yaml, yarn.lock'
export type DependencyLookupStatus = 'ok' | 'failed' | 'skipped'
export type NonRegistrySourceKind = 'git' | 'http' | 'file' | 'link' | 'workspace'

export type SecurityFinding = Readonly<{
  severity: SecuritySeverity
  file?: string
  line?: number
  title: string
  evidence?: string
  validated?: boolean
  citation_verified?: boolean
  source: SecurityFindingSource
  ruleId: string
  remediation: string
  packageName?: string
  packageVersion?: string
  vulnerabilityId?: string
  referenceUrl?: string
}>

export type ParsedDependency = Readonly<{
  name: string
  versionSpec: string
  exactVersion?: string
  line: number
  section?: string
  isRangeMinimum?: boolean
  isUnpinned?: boolean
  nonRegistrySource?: NonRegistrySourceKind
  alias?: string
  replacedFrom?: string
  localReplaceTarget?: string
}>

export type DependencyCheckStatus = Readonly<{
  manifestKind?: DependencyManifestKind
  ecosystem?: DependencyEcosystem
  dependenciesFound: number
  queried: number
  vulnerablePackages: number
  lookup: DependencyLookupStatus
  notes: readonly string[]
}>

export type RuntimeScanInput =
  | Readonly<{ mode: 'code'; filename: string; text: string }>
  | Readonly<{ mode: 'diff'; text: string }>

export type RuntimeScanResult = Readonly<{
  findings: readonly SecurityFinding[]
  linesScanned: number
  truncated: boolean
  notes: readonly string[]
}>

export type SecurityCheckInput = RuntimeScanInput

export type SecurityCheckResult = Readonly<{
  findings: readonly SecurityFinding[]
  dependencyStatus: DependencyCheckStatus
  runtimeStatus: Readonly<{
    linesScanned: number
    findingsCount: number
    truncated: boolean
    notes: readonly string[]
  }>
  ran: boolean
}>

export type OsvQueryOptions = Readonly<{
  fetchImpl?: typeof fetch
  signal?: AbortSignal
  timeoutMs?: number
}>

export const OSV_QUERYBATCH_URL = 'https://api.osv.dev/v1/querybatch'
export const OSV_VULN_API_PREFIX = 'https://api.osv.dev/v1/vulns/'
export const OSV_ADVISORY_URL_PREFIX = 'https://osv.dev/vulnerability/'

export const MAX_OSV_QUERIED_DEPS = 200
export const OSV_BATCH_SIZE = 50
export const MAX_OSV_DETAIL_FETCHES = 50
export const OSV_DETAIL_CONCURRENCY = 5
export const OSV_TIMEOUT_MS = 15_000
export const MAX_RUNTIME_FINDINGS = 200
export const MAX_EVIDENCE_CHARS = 160

const UTF8_ENCODER = new TextEncoder()
const UTF8_DECODER = new TextDecoder('utf-8')
const DIFF_GIT_HEADER_PATTERN = /^diff --git ("a\/(?:\\.|[^\\"])*"|a\/.*) ("b\/(?:\\.|[^\\"])*"|b\/.*)$/
const UNIFIED_HUNK_HEADER_PATTERN = /^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@/

const NPM_DEP_SECTIONS = [
  'dependencies',
  'devDependencies',
  'optionalDependencies',
  'peerDependencies',
] as const

const NPM_INSTALL_SCRIPT_KEYS = ['preinstall', 'install', 'postinstall', 'prepare'] as const

const SEMVER_EXACT_PATTERN =
  /^\s*[=v]?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)\s*$/
const SEMVER_RANGE_MIN_PATTERN =
  /^\s*[\^~]\s*v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)\s*$/
const NPM_WILDCARD_PATTERN =
  /^(?:latest|next|canary|beta|alpha|\^|~|(?:[\^~]\s*)?(?:[xX*](?:\.[xX*]){0,2}|\d+\.[xX*](?:\.[xX*])?|\d+\.\d+\.[xX*])|>=?\s*0(?:\.0){0,2})$/
const GITHUB_SHORTHAND_PATTERN = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+(?:#.+)?$/

export function isSecurityFinding(value: unknown): value is SecurityFinding {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return false
  const record = value as Record<string, unknown>
  return (
    (record.source === 'dependency' || record.source === 'runtime') &&
    typeof record.ruleId === 'string' &&
    typeof record.remediation === 'string'
  )
}

export function buildOsvAdvisoryUrl(vulnerabilityId: string): string {
  const cleaned = vulnerabilityId.trim()
  return `${OSV_ADVISORY_URL_PREFIX}${encodeURIComponent(cleaned)}`
}

export function detectManifestKind(
  filename: string | undefined,
): Readonly<{ manifestKind: DependencyManifestKind; ecosystem: DependencyEcosystem }> | undefined {
  if (!filename) return undefined
  const trimmed = filename.trim()
  if (!trimmed) return undefined
  const slashIndex = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
  const base = slashIndex >= 0 ? trimmed.slice(slashIndex + 1) : trimmed
  switch (base) {
    case 'package.json':
      return { manifestKind: 'package.json', ecosystem: 'npm' }
    case 'go.mod':
      return { manifestKind: 'go.mod', ecosystem: 'Go' }
    case 'Cargo.toml':
      return { manifestKind: 'Cargo.toml', ecosystem: 'crates.io' }
    case 'requirements.txt':
      return { manifestKind: 'requirements.txt', ecosystem: 'PyPI' }
    case 'pom.xml':
      return { manifestKind: 'pom.xml', ecosystem: 'Maven' }
    case 'build.gradle':
      return { manifestKind: 'build.gradle', ecosystem: 'Maven' }
    case 'build.gradle.kts':
      return { manifestKind: 'build.gradle.kts', ecosystem: 'Maven' }
    case 'composer.json':
      return { manifestKind: 'composer.json', ecosystem: 'Packagist' }
    case 'packages.lock.json':
      return { manifestKind: 'packages.lock.json', ecosystem: 'NuGet' }
    case 'Gemfile.lock':
      return { manifestKind: 'Gemfile.lock', ecosystem: 'RubyGems' }
    case 'Pipfile.lock':
      return { manifestKind: 'Pipfile.lock', ecosystem: 'PyPI' }
    case 'poetry.lock':
      return { manifestKind: 'poetry.lock', ecosystem: 'PyPI' }
    case 'pnpm-lock.yaml':
      return { manifestKind: 'pnpm-lock.yaml', ecosystem: 'npm' }
    case 'yarn.lock':
      return { manifestKind: 'yarn.lock', ecosystem: 'npm' }
    default:
      if (base.toLowerCase().endsWith('.csproj')) {
        return { manifestKind: 'csproj', ecosystem: 'NuGet' }
      }
      return undefined
  }
}

function stripUtf8Bom(text: string): string {
  return text.startsWith('\uFEFF') ? text.slice(1) : text
}

function normalizeNewlines(text: string): string {
  return text.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
}

function truncateEvidence(raw: string, maxChars = MAX_EVIDENCE_CHARS): string {
  const trimmed = raw.trim()
  if (trimmed.length <= maxChars) return trimmed
  const codePoints = Array.from(trimmed)
  if (codePoints.length <= maxChars) return trimmed
  return `${codePoints.slice(0, Math.max(1, maxChars - 1)).join('')}…`
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

// ---------------------------------------------------------------------------
// Manifest parsers
// ---------------------------------------------------------------------------

function classifyNpmVersionSpec(rawSpec: string): Readonly<{
  exactVersion?: string
  isRangeMinimum?: boolean
  isUnpinned?: boolean
  nonRegistrySource?: NonRegistrySourceKind
}> {
  const spec = rawSpec.trim()
  if (!spec) {
    return { isUnpinned: true }
  }
  const lower = spec.toLowerCase()
  if (lower.startsWith('workspace:')) {
    return { nonRegistrySource: 'workspace' }
  }
  if (lower.startsWith('file:') || spec.startsWith('./') || spec.startsWith('../') || spec.startsWith('/')) {
    return { nonRegistrySource: 'file' }
  }
  if (lower.startsWith('link:') || lower.startsWith('portal:')) {
    return { nonRegistrySource: 'link' }
  }
  if (
    lower.startsWith('git+') ||
    lower.startsWith('git://') ||
    lower.startsWith('github:') ||
    lower.startsWith('gitlab:') ||
    lower.startsWith('bitbucket:') ||
    GITHUB_SHORTHAND_PATTERN.test(spec)
  ) {
    return { nonRegistrySource: 'git' }
  }
  if (lower.startsWith('http://') || lower.startsWith('https://')) {
    return { nonRegistrySource: 'http' }
  }
  if (lower.startsWith('npm:')) {
    // npm alias spec (npm:pkg@range) — do not guess version
    return {}
  }
  if (NPM_WILDCARD_PATTERN.test(spec)) {
    return { isUnpinned: true }
  }
  const exactMatch = SEMVER_EXACT_PATTERN.exec(spec)
  if (exactMatch) {
    return { exactVersion: exactMatch[1], isRangeMinimum: false }
  }
  const rangeMinMatch = SEMVER_RANGE_MIN_PATTERN.exec(spec)
  if (rangeMinMatch) {
    return { exactVersion: rangeMinMatch[1], isRangeMinimum: true }
  }
  return {}
}

const MAX_JSON_LINE_SCAN_CHARS = 512_000

/**
 * Single-pass linear scanner for top-level JSON object sections and their direct
 * child key line numbers. Handles both pretty-printed and minified single-line
 * package.json documents in O(N) time without per-key fallback rescans.
 */
function indexPackageJsonKeyLines(
  text: string,
  targetSections: ReadonlySet<string>,
): {
  sectionKeys: Map<string, Map<string, number>>
  anyKeyLine: Map<string, number>
} {
  const sectionKeys = new Map<string, Map<string, number>>()
  const anyKeyLine = new Map<string, number>()
  const limit = Math.min(text.length, MAX_JSON_LINE_SCAN_CHARS)

  type ContainerKind = '{' | '['
  const stack: ContainerKind[] = []
  let line = 1
  let activeTopSection: string | null = null
  let pendingKeyAtDepth1: string | null = null

  let i = 0
  while (i < limit) {
    const ch = text[i]!
    if (ch === '\n') {
      line += 1
      i += 1
      continue
    }
    if (ch === '"') {
      const start = i
      const keyLine = line
      i += 1
      let escaped = false
      while (i < limit) {
        const c = text[i]!
        if (c === '\n') {
          line += 1
        }
        if (escaped) {
          escaped = false
          i += 1
          continue
        }
        if (c === '\\') {
          escaped = true
          i += 1
          continue
        }
        if (c === '"') {
          i += 1
          break
        }
        i += 1
      }
      // Look ahead past whitespace to see if this string is an object property key (':').
      let look = i
      let lookLines = 0
      while (look < limit) {
        const wc = text[look]!
        if (wc === ' ' || wc === '\t' || wc === '\r') {
          look += 1
          continue
        }
        if (wc === '\n') {
          lookLines += 1
          look += 1
          continue
        }
        break
      }
      if (look < limit && text[look] === ':') {
        const rawLiteral = text.slice(start, i)
        let decoded: string
        try {
          decoded = JSON.parse(rawLiteral) as string
        } catch {
          decoded = rawLiteral.slice(1, -1)
        }
        if (!anyKeyLine.has(decoded)) {
          anyKeyLine.set(decoded, keyLine)
        }
        if (stack.length === 1 && stack[0] === '{') {
          pendingKeyAtDepth1 = decoded
        } else if (
          stack.length === 2 &&
          stack[0] === '{' &&
          stack[1] === '{' &&
          activeTopSection !== null
        ) {
          let map = sectionKeys.get(activeTopSection)
          if (!map) {
            map = new Map<string, number>()
            sectionKeys.set(activeTopSection, map)
          }
          if (!map.has(decoded)) {
            map.set(decoded, keyLine)
          }
        }
        line += lookLines
        i = look + 1
      }
      continue
    }
    if (ch === '{') {
      if (stack.length === 1 && pendingKeyAtDepth1 !== null && targetSections.has(pendingKeyAtDepth1)) {
        activeTopSection = pendingKeyAtDepth1
      }
      if (stack.length === 1) {
        pendingKeyAtDepth1 = null
      }
      stack.push('{')
      i += 1
      continue
    }
    if (ch === '[') {
      if (stack.length === 1) {
        pendingKeyAtDepth1 = null
      }
      stack.push('[')
      i += 1
      continue
    }
    if (ch === '}' || ch === ']') {
      stack.pop()
      if (stack.length < 2) {
        activeTopSection = null
      }
      i += 1
      continue
    }
    if (ch === ',' && stack.length === 1) {
      pendingKeyAtDepth1 = null
    }
    i += 1
  }
  return { sectionKeys, anyKeyLine }
}

type PackageJsonInstallScript = Readonly<{
  key: string
  command: string
  line: number
}>

type PackageJsonManifestParseResult = Readonly<{
  dependencies: readonly ParsedDependency[]
  installScripts: readonly PackageJsonInstallScript[]
  parseError?: string
}>

function sanitizePackageJsonParseError(error: unknown): string {
  const base = 'Invalid package.json JSON: could not parse manifest.'
  if (!(error instanceof Error) || typeof error.message !== 'string') {
    return base
  }
  const lineColMatch = /\bline\s+(\d+)\s+column\s+(\d+)\b/i.exec(error.message)
  if (lineColMatch) {
    const lineNum = Number.parseInt(lineColMatch[1]!, 10)
    const colNum = Number.parseInt(lineColMatch[2]!, 10)
    if (Number.isSafeInteger(lineNum) && Number.isSafeInteger(colNum) && lineNum > 0 && colNum > 0) {
      return `Invalid package.json JSON: could not parse manifest (line ${lineNum}, column ${colNum}).`
    }
  }
  const posMatch = /\bat\s+position\s+(\d+)\b/i.exec(error.message)
  if (posMatch) {
    const pos = Number.parseInt(posMatch[1]!, 10)
    if (Number.isSafeInteger(pos) && pos >= 0) {
      return `Invalid package.json JSON: could not parse manifest (position ${pos}).`
    }
  }
  return base
}

export function parsePackageJsonManifest(text: string): PackageJsonManifestParseResult {
  const cleanText = stripUtf8Bom(text)
  let parsed: unknown
  try {
    parsed = JSON.parse(cleanText)
  } catch (error) {
    return {
      dependencies: [],
      installScripts: [],
      parseError: sanitizePackageJsonParseError(error),
    }
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return {
      dependencies: [],
      installScripts: [],
      parseError: 'Invalid package.json: top-level JSON value must be an object.',
    }
  }

  const normalizedText = normalizeNewlines(cleanText)
  const indexedLines = indexPackageJsonKeyLines(
    normalizedText,
    new Set<string>([...NPM_DEP_SECTIONS, 'scripts']),
  )
  const record = parsed as Record<string, unknown>
  const dependencies: ParsedDependency[] = []

  // Per npm package.json semantics, optionalDependencies overrides same-named dependencies.
  const shadowedByOptional = new Set<string>()
  const rawOptional = record.optionalDependencies
  if (rawOptional !== null && typeof rawOptional === 'object' && !Array.isArray(rawOptional)) {
    for (const [optName, optVersion] of Object.entries(rawOptional as Record<string, unknown>)) {
      if (typeof optVersion === 'string') {
        shadowedByOptional.add(optName.toLowerCase())
      }
    }
  }

  for (const section of NPM_DEP_SECTIONS) {
    const rawSection = record[section]
    if (rawSection === null || typeof rawSection !== 'object' || Array.isArray(rawSection)) continue
    const sectionLines = indexedLines.sectionKeys.get(section)
    for (const [name, rawVersion] of Object.entries(rawSection as Record<string, unknown>)) {
      if (typeof rawVersion !== 'string') continue
      if (section === 'dependencies' && shadowedByOptional.has(name.toLowerCase())) continue
      const classified = classifyNpmVersionSpec(rawVersion)
      const line = sectionLines?.get(name) ?? indexedLines.anyKeyLine.get(name) ?? 1
      dependencies.push({
        name,
        versionSpec: rawVersion,
        ...(classified.exactVersion !== undefined ? { exactVersion: classified.exactVersion } : {}),
        ...(classified.isRangeMinimum ? { isRangeMinimum: true } : {}),
        ...(classified.isUnpinned ? { isUnpinned: true } : {}),
        ...(classified.nonRegistrySource ? { nonRegistrySource: classified.nonRegistrySource } : {}),
        line,
        section,
      })
    }
  }

  const installScripts: PackageJsonInstallScript[] = []
  const rawScripts = record.scripts
  if (rawScripts !== null && typeof rawScripts === 'object' && !Array.isArray(rawScripts)) {
    const scriptLines = indexedLines.sectionKeys.get('scripts')
    const scriptsObj = rawScripts as Record<string, unknown>
    for (const key of NPM_INSTALL_SCRIPT_KEYS) {
      const value = scriptsObj[key]
      if (typeof value === 'string' && value.trim().length > 0) {
        installScripts.push({
          key,
          command: value,
          line: scriptLines?.get(key) ?? indexedLines.anyKeyLine.get(key) ?? 1,
        })
      }
    }
  }

  return { dependencies, installScripts }
}

export function parsePackageJsonDependencies(text: string): ParsedDependency[] {
  return [...parsePackageJsonManifest(text).dependencies]
}

type GoModManifestParseResult = Readonly<{
  dependencies: readonly ParsedDependency[]
  skippedReplaceCount: number
  localReplaceCount: number
  moduleReplaceCount: number
  unmatchedReplaceCount: number
}>

type GoReplaceDirective =
  | Readonly<{
      kind: 'local'
      oldName: string
      oldVersion?: string
      targetPath: string
      line: number
    }>
  | Readonly<{
      kind: 'module'
      oldName: string
      oldVersion?: string
      newName: string
      newVersionSpec: string
      exactVersion?: string
      isUnpinned?: boolean
      line: number
    }>

function stripGoModComment(line: string): string {
  let inDouble = false
  let inBacktick = false
  let escaped = false
  for (let i = 0; i < line.length; i += 1) {
    const ch = line[i]!
    if (escaped) {
      escaped = false
      continue
    }
    if (ch === '\\' && inDouble) {
      escaped = true
      continue
    }
    if (ch === '"' && !inBacktick) {
      inDouble = !inDouble
      continue
    }
    if (ch === '`' && !inDouble) {
      inBacktick = !inBacktick
      continue
    }
    if (ch === '/' && i + 1 < line.length && line[i + 1] === '/' && !inDouble && !inBacktick) {
      return line.slice(0, i)
    }
  }
  return line
}

function unquoteSimple(token: string): string {
  if (token.length >= 2 && ((token.startsWith('"') && token.endsWith('"')) || (token.startsWith('`') && token.endsWith('`')))) {
    return token.slice(1, -1)
  }
  return token
}

function tokenizeGoModFields(raw: string): string[] {
  const tokens: string[] = []
  let i = 0
  while (i < raw.length) {
    while (i < raw.length && /\s/.test(raw[i]!)) i += 1
    if (i >= raw.length) break
    const ch = raw[i]!
    if (ch === '"' || ch === '`') {
      const quote = ch
      let end = i + 1
      let escaped = false
      while (end < raw.length) {
        const cur = raw[end]!
        if (escaped) {
          escaped = false
        } else if (cur === '\\' && quote === '"') {
          escaped = true
        } else if (cur === quote) {
          end += 1
          break
        }
        end += 1
      }
      tokens.push(unquoteSimple(raw.slice(i, end)))
      i = end
    } else {
      let end = i
      while (end < raw.length && !/\s/.test(raw[end]!)) end += 1
      tokens.push(raw.slice(i, end))
      i = end
    }
  }
  return tokens
}

function findGoReplaceArrowIndex(raw: string): number {
  let inDouble = false
  let inBacktick = false
  let escaped = false
  for (let i = 0; i < raw.length - 1; i += 1) {
    const ch = raw[i]!
    if (escaped) {
      escaped = false
      continue
    }
    if (ch === '\\' && inDouble) {
      escaped = true
      continue
    }
    if (ch === '"' && !inBacktick) {
      inDouble = !inDouble
      continue
    }
    if (ch === '`' && !inDouble) {
      inBacktick = !inBacktick
      continue
    }
    if (!inDouble && !inBacktick && ch === '=' && raw[i + 1] === '>') {
      return i
    }
  }
  return -1
}

function classifyGoVersionSpec(versionSpec: string): Readonly<{
  exactVersion?: string
  isUnpinned?: boolean
}> {
  const lower = versionSpec.toLowerCase()
  if (lower === 'latest' || lower === '*') {
    return { isUnpinned: true }
  }
  // OSV Go ecosystem expects versions without leading "v".
  const goVersionMatch = /^v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)$/.exec(versionSpec)
  return goVersionMatch ? { exactVersion: goVersionMatch[1] } : {}
}

function normalizeGoModVersionForMatch(versionSpec: string): string {
  const trimmed = versionSpec.trim()
  return trimmed.startsWith('v') ? trimmed.slice(1) : trimmed
}

function parseGoRequireEntry(raw: string, line: number, section: string): ParsedDependency | undefined {
  const trimmed = raw.trim()
  if (!trimmed) return undefined
  const parts = tokenizeGoModFields(trimmed)
  if (parts.length < 2) return undefined
  const name = parts[0]!
  const versionSpec = parts[1]!
  if (!name || !versionSpec) return undefined

  const classified = classifyGoVersionSpec(versionSpec)
  return {
    name,
    versionSpec,
    ...(classified.exactVersion !== undefined ? { exactVersion: classified.exactVersion } : {}),
    ...(classified.isUnpinned ? { isUnpinned: true } : {}),
    line,
    section,
  }
}

function parseGoReplaceEntry(raw: string, line: number): GoReplaceDirective | undefined {
  const arrowIndex = findGoReplaceArrowIndex(raw)
  if (arrowIndex < 0) return undefined
  const lhs = tokenizeGoModFields(raw.slice(0, arrowIndex).trim())
  const rhs = tokenizeGoModFields(raw.slice(arrowIndex + 2).trim())
  if (lhs.length < 1 || lhs.length > 2) return undefined
  const oldName = lhs[0]!
  const oldVersion = lhs[1]
  if (!oldName) return undefined

  if (rhs.length === 1) {
    const targetPath = rhs[0]!
    if (!targetPath) return undefined
    return { kind: 'local', oldName, ...(oldVersion ? { oldVersion } : {}), targetPath, line }
  }
  if (rhs.length === 2) {
    const newName = rhs[0]!
    const newVersionSpec = rhs[1]!
    if (!newName || !newVersionSpec) return undefined
    const classified = classifyGoVersionSpec(newVersionSpec)
    return {
      kind: 'module',
      oldName,
      ...(oldVersion ? { oldVersion } : {}),
      newName,
      newVersionSpec,
      ...(classified.exactVersion !== undefined ? { exactVersion: classified.exactVersion } : {}),
      ...(classified.isUnpinned ? { isUnpinned: true } : {}),
      line,
    }
  }
  return undefined
}

export function parseGoModManifest(text: string): GoModManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const requiredDeps: ParsedDependency[] = []
  const replaceDirectives: GoReplaceDirective[] = []
  let unparsedReplaceCount = 0
  let activeBlock: 'require' | 'replace' | 'other' | undefined

  const recordReplaceEntry = (entryText: string, lineNumber: number): void => {
    const parsedReplace = parseGoReplaceEntry(entryText, lineNumber)
    if (parsedReplace) {
      replaceDirectives.push(parsedReplace)
    } else {
      unparsedReplaceCount += 1
    }
  }

  for (let i = 0; i < lines.length; i += 1) {
    const cleaned = stripGoModComment(lines[i]!).trim()
    if (!cleaned) continue

    if (activeBlock) {
      const closesBlock = cleaned.endsWith(')')
      const entryText = closesBlock ? cleaned.slice(0, -1).trim() : cleaned
      if (entryText) {
        if (activeBlock === 'require') {
          const parsed = parseGoRequireEntry(entryText, i + 1, 'require')
          if (parsed) requiredDeps.push(parsed)
        } else if (activeBlock === 'replace') {
          recordReplaceEntry(entryText, i + 1)
        }
      }
      if (closesBlock) {
        activeBlock = undefined
      }
      continue
    }

    if (/^require\s*\(\s*$/.test(cleaned)) {
      activeBlock = 'require'
      continue
    }
    if (/^replace\s*\(\s*$/.test(cleaned)) {
      activeBlock = 'replace'
      continue
    }
    if (/^(?:exclude|retract|tool)\s*\(\s*$/.test(cleaned)) {
      activeBlock = 'other'
      continue
    }
    const singleReplace = /^replace\s+(.+)$/.exec(cleaned)
    if (singleReplace) {
      const inner = singleReplace[1]!.trim()
      if (inner.startsWith('(') && inner.endsWith(')')) {
        const innerBody = inner.slice(1, -1).trim()
        if (innerBody) recordReplaceEntry(innerBody, i + 1)
      } else {
        recordReplaceEntry(inner, i + 1)
      }
      continue
    }
    const singleRequire = /^require\s+(.+)$/.exec(cleaned)
    if (singleRequire) {
      const inner = singleRequire[1]!.trim()
      if (inner.startsWith('(') && inner.endsWith(')')) {
        const parsed = parseGoRequireEntry(inner.slice(1, -1), i + 1, 'require')
        if (parsed) requiredDeps.push(parsed)
      } else {
        const parsed = parseGoRequireEntry(inner, i + 1, 'require')
        if (parsed) requiredDeps.push(parsed)
      }
    }
  }

  const matchedReplaceIndices = new Set<number>()
  const dependencies: ParsedDependency[] = []
  let localReplaceCount = 0
  let moduleReplaceCount = 0

  // Pre-index replace directives once (O(M)) so lookup per required module is O(1).
  const exactReplaceIndex = new Map<string, number>()
  const unversionedReplaceIndex = new Map<string, number>()
  for (let idx = 0; idx < replaceDirectives.length; idx += 1) {
    const rep = replaceDirectives[idx]!
    if (rep.oldVersion !== undefined) {
      exactReplaceIndex.set(`${rep.oldName}\0${normalizeGoModVersionForMatch(rep.oldVersion)}`, idx)
    } else {
      unversionedReplaceIndex.set(rep.oldName, idx)
    }
  }

  for (const dep of requiredDeps) {
    const depNormVer = normalizeGoModVersionForMatch(dep.versionSpec)
    const exactMatchIdx = exactReplaceIndex.get(`${dep.name}\0${depNormVer}`)
    const matchIdx =
      exactMatchIdx !== undefined
        ? exactMatchIdx
        : (unversionedReplaceIndex.get(dep.name) ?? -1)
    if (matchIdx < 0) {
      dependencies.push(dep)
      continue
    }

    matchedReplaceIndices.add(matchIdx)
    const matched = replaceDirectives[matchIdx]!
    if (matched.kind === 'local') {
      localReplaceCount += 1
      dependencies.push({
        name: dep.name,
        versionSpec: matched.targetPath,
        nonRegistrySource: 'file',
        localReplaceTarget: matched.targetPath,
        line: dep.line,
        section: dep.section,
      })
    } else {
      moduleReplaceCount += 1
      dependencies.push({
        name: matched.newName,
        versionSpec: matched.newVersionSpec,
        ...(matched.exactVersion !== undefined ? { exactVersion: matched.exactVersion } : {}),
        ...(matched.isUnpinned ? { isUnpinned: true } : {}),
        replacedFrom: `${dep.name} ${dep.versionSpec}`,
        line: dep.line,
        section: dep.section,
      })
    }
  }

  const unmatchedReplaceCount = replaceDirectives.length - matchedReplaceIndices.size
  const skippedReplaceCount = localReplaceCount + unmatchedReplaceCount + unparsedReplaceCount

  return {
    dependencies,
    skippedReplaceCount,
    localReplaceCount,
    moduleReplaceCount,
    unmatchedReplaceCount,
  }
}

export function parseGoModDependencies(text: string): ParsedDependency[] {
  return [...parseGoModManifest(text).dependencies]
}

type CargoTomlManifestParseResult = Readonly<{
  dependencies: readonly ParsedDependency[]
  skippedComplexCount: number
}>

function stripTomlComment(line: string): string {
  let inDouble = false
  let inSingle = false
  let escaped = false
  for (let i = 0; i < line.length; i += 1) {
    const ch = line[i]!
    if (escaped) {
      escaped = false
      continue
    }
    if (ch === '\\' && inDouble) {
      escaped = true
      continue
    }
    if (ch === '"' && !inSingle) {
      inDouble = !inDouble
      continue
    }
    if (ch === "'" && !inDouble) {
      inSingle = !inSingle
      continue
    }
    if (ch === '#' && !inDouble && !inSingle) {
      return line.slice(0, i)
    }
  }
  return line
}

function classifyCargoVersionSpec(rawSpec: string): Readonly<{
  exactVersion?: string
  isRangeMinimum?: boolean
  isUnpinned?: boolean
}> {
  const spec = rawSpec.trim()
  if (!spec || spec === '*') {
    return { isUnpinned: true }
  }
  if (/^\d+\.(?:[xX*](?:\.[xX*])?|\d+\.[xX*])$/.test(spec)) {
    return { isUnpinned: true }
  }
  // Cargo "=x.y.z" is strictly pinned.
  const pinnedMatch = /^=\s*v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)$/.exec(spec)
  if (pinnedMatch) {
    return { exactVersion: pinnedMatch[1], isRangeMinimum: false }
  }
  // Cargo bare "x.y.z" defaults to caret semantics (^x.y.z); "^x.y.z" and "~x.y.z" are also ranges.
  const rangeMatch = /^[\^~]?\s*v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)$/.exec(spec)
  if (rangeMatch) {
    return { exactVersion: rangeMatch[1], isRangeMinimum: true }
  }
  return {}
}

const CARGO_DIRECT_SECTION_PATTERN = /^(?:dependencies|dev-dependencies|build-dependencies)$/
const CARGO_TARGET_SECTION_PATTERN =
  /^target\.(?:'[^'\r\n]+'|"[^"\r\n]+"|[A-Za-z0-9_.-]+)\.(?:dependencies|dev-dependencies|build-dependencies)$/
const CARGO_SUBTABLE_SECTION_PATTERN =
  /^(?:target\.(?:'[^'\r\n]+'|"[^"\r\n]+"|[A-Za-z0-9_.-]+)\.)?(?:dependencies|dev-dependencies|build-dependencies)\./

export function parseCargoTomlManifest(text: string): CargoTomlManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let skippedComplexCount = 0
  let currentSection: string | undefined

  for (let i = 0; i < lines.length; i += 1) {
    const cleaned = stripTomlComment(lines[i]!).trim()
    if (!cleaned) continue

    if (/^\[\[(.+)\]\]\s*$/.test(cleaned)) {
      currentSection = undefined
      continue
    }

    const sectionMatch = /^\[(.+)\]\s*$/.exec(cleaned)
    if (sectionMatch) {
      const header = sectionMatch[1]!.trim()
      if (CARGO_DIRECT_SECTION_PATTERN.test(header) || CARGO_TARGET_SECTION_PATTERN.test(header)) {
        currentSection = header
      } else {
        if (CARGO_SUBTABLE_SECTION_PATTERN.test(header)) {
          skippedComplexCount += 1
        }
        currentSection = undefined
      }
      continue
    }

    if (!currentSection) continue

    const simpleMatch = /^([A-Za-z0-9_-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')\s*$/.exec(cleaned)
    if (simpleMatch) {
      const name = simpleMatch[1]!
      const versionSpec = (simpleMatch[2] ?? simpleMatch[3])!
      const classified = classifyCargoVersionSpec(versionSpec)
      dependencies.push({
        name,
        versionSpec,
        ...(classified.exactVersion !== undefined ? { exactVersion: classified.exactVersion } : {}),
        ...(classified.isRangeMinimum ? { isRangeMinimum: true } : {}),
        ...(classified.isUnpinned ? { isUnpinned: true } : {}),
        line: i + 1,
        section: currentSection,
      })
      continue
    }

    const inlineTableMatch = /^([A-Za-z0-9_-]+)\s*=\s*\{(.+)\}\s*$/.exec(cleaned)
    if (inlineTableMatch) {
      const localAlias = inlineTableMatch[1]!
      const body = inlineTableMatch[2]!
      const packageMatch = /\bpackage\s*=\s*(?:"([^"]+)"|'([^']+)')/.exec(body)
      const explicitPackage = (packageMatch?.[1] ?? packageMatch?.[2])?.trim()
      const name = explicitPackage && explicitPackage.length > 0 ? explicitPackage : localAlias
      const alias = explicitPackage && explicitPackage.length > 0 && explicitPackage !== localAlias ? localAlias : undefined
      const gitMatch = /\bgit\s*=\s*(?:"([^"]+)"|'([^']+)')/.exec(body)
      const pathMatch = /\bpath\s*=\s*(?:"([^"]+)"|'([^']+)')/.exec(body)
      const workspaceMatch = /\bworkspace\s*=\s*true\b/.exec(body)
      const versionMatch = /\bversion\s*=\s*(?:"([^"]*)"|'([^']*)')/.exec(body)

      if (workspaceMatch) {
        dependencies.push({
          name,
          ...(alias ? { alias } : {}),
          versionSpec: 'workspace = true',
          nonRegistrySource: 'workspace',
          line: i + 1,
          section: currentSection,
        })
        continue
      }
      if (gitMatch) {
        const gitUrl = (gitMatch[1] ?? gitMatch[2])!
        dependencies.push({
          name,
          ...(alias ? { alias } : {}),
          versionSpec: `git:${gitUrl}`,
          nonRegistrySource: 'git',
          line: i + 1,
          section: currentSection,
        })
        continue
      }
      if (pathMatch) {
        const pathVal = (pathMatch[1] ?? pathMatch[2])!
        dependencies.push({
          name,
          ...(alias ? { alias } : {}),
          versionSpec: `path:${pathVal}`,
          nonRegistrySource: 'file',
          line: i + 1,
          section: currentSection,
        })
        continue
      }
      if (versionMatch) {
        const versionSpec = (versionMatch[1] ?? versionMatch[2])!
        const classified = classifyCargoVersionSpec(versionSpec)
        dependencies.push({
          name,
          ...(alias ? { alias } : {}),
          versionSpec,
          ...(classified.exactVersion !== undefined ? { exactVersion: classified.exactVersion } : {}),
          ...(classified.isRangeMinimum ? { isRangeMinimum: true } : {}),
          ...(classified.isUnpinned ? { isUnpinned: true } : {}),
          line: i + 1,
          section: currentSection,
        })
        continue
      }
      skippedComplexCount += 1
      continue
    }

    if (cleaned.includes('=')) {
      skippedComplexCount += 1
    }
  }

  return { dependencies, skippedComplexCount }
}

export function parseCargoTomlDependencies(text: string): ParsedDependency[] {
  return [...parseCargoTomlManifest(text).dependencies]
}

type RequirementsTxtParseResult = Readonly<{
  dependencies: readonly ParsedDependency[]
  skippedOptionLines: number
}>

export function parseRequirementsTxtManifest(text: string): RequirementsTxtParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let skippedOptionLines = 0

  for (let i = 0; i < lines.length; i += 1) {
    let raw = lines[i]!.trim()
    if (!raw || raw.startsWith('#')) continue
    if (raw.startsWith('-')) {
      skippedOptionLines += 1
      continue
    }

    // Strip trailing inline comments preceded by whitespace (keeps URL #egg= fragments intact).
    const commentIndex = raw.search(/\s+#/)
    if (commentIndex >= 0) {
      raw = raw.slice(0, commentIndex).trim()
    }
    if (!raw) continue

    // Strip trailing line-continuation backslash and inline pip options (e.g. --hash=sha256:...).
    raw = raw.replace(/\s*\\\s*$/, '').trim()
    raw = raw.replace(/\s+--[A-Za-z0-9_-]+(?:=\S+|\s+\S+)?/g, '').trim()
    if (!raw) continue

    // Strip environment markers (; python_version < "3.12").
    const markerIndex = raw.indexOf(';')
    if (markerIndex >= 0) {
      raw = raw.slice(0, markerIndex).trim()
    }
    if (!raw) continue

    const lower = raw.toLowerCase()
    if (
      lower.startsWith('git+') ||
      lower.startsWith('hg+') ||
      lower.startsWith('svn+') ||
      lower.startsWith('bzr+')
    ) {
      dependencies.push({
        name: raw,
        versionSpec: raw,
        nonRegistrySource: 'git',
        line: i + 1,
      })
      continue
    }
    if (lower.startsWith('http://') || lower.startsWith('https://')) {
      dependencies.push({
        name: raw,
        versionSpec: raw,
        nonRegistrySource: 'http',
        line: i + 1,
      })
      continue
    }
    if (lower.startsWith('file://') || raw.startsWith('./') || raw.startsWith('../') || raw.startsWith('/')) {
      dependencies.push({
        name: raw,
        versionSpec: raw,
        nonRegistrySource: 'file',
        line: i + 1,
      })
      continue
    }

    const directUrlMatch = /^([A-Za-z0-9][A-Za-z0-9._-]*)(?:\[[^\]]*\])?\s*@\s*(.+)$/.exec(raw)
    if (directUrlMatch) {
      const name = directUrlMatch[1]!
      const target = directUrlMatch[2]!.trim()
      const targetLower = target.toLowerCase()
      const source: NonRegistrySourceKind =
        targetLower.startsWith('git+') || targetLower.startsWith('hg+') || targetLower.startsWith('svn+')
          ? 'git'
          : targetLower.startsWith('file://')
            ? 'file'
            : 'http'
      dependencies.push({
        name,
        versionSpec: `@ ${target}`,
        nonRegistrySource: source,
        line: i + 1,
      })
      continue
    }

    const pkgMatch = /^([A-Za-z0-9][A-Za-z0-9._-]*)(?:\[[^\]]*\])?\s*(.*)$/.exec(raw)
    if (!pkgMatch) continue
    const name = pkgMatch[1]!
    const versionSpec = pkgMatch[2]!.trim()

    if (!versionSpec || versionSpec === '*') {
      dependencies.push({
        name,
        versionSpec,
        isUnpinned: true,
        line: i + 1,
      })
      continue
    }

    // Exact pin: ==1.2.3 or ===1.2.3 (without wildcards or comma-separated additional specifiers)
    const exactMatch = /^={2,3}\s*([0-9A-Za-z][0-9A-Za-z.+_-]*)$/.exec(versionSpec)
    if (exactMatch && !versionSpec.includes('*')) {
      dependencies.push({
        name,
        versionSpec,
        exactVersion: exactMatch[1]!,
        line: i + 1,
      })
      continue
    }

    if (versionSpec.includes('*')) {
      dependencies.push({
        name,
        versionSpec,
        isUnpinned: true,
        line: i + 1,
      })
      continue
    }

    // Range specifier (e.g. >=2.0,<3.0 or ~=1.4.2): parsed honestly, not exact.
    dependencies.push({
      name,
      versionSpec,
      line: i + 1,
    })
  }

  return { dependencies, skippedOptionLines }
}

export function parseRequirementsTxtDependencies(text: string): ParsedDependency[] {
  return [...parseRequirementsTxtManifest(text).dependencies]
}

// ---------------------------------------------------------------------------
// Additional ecosystem manifest parsers (Maven, Packagist, NuGet, RubyGems,
// PyPI lockfiles, npm lockfiles). Parsers never guess: unresolved variables,
// centrally managed versions, and dynamic selectors are counted as skipped or
// flagged unpinned instead of being queried against OSV.dev. Non-registry
// sources are labelled by kind only; source URLs (which may embed credentials)
// are never stored in dependency records or evidence.
// ---------------------------------------------------------------------------

export type EcosystemManifestParseResult = Readonly<{
  dependencies: readonly ParsedDependency[]
  skippedCount: number
  parseError?: string
}>

function lineNumberAt(text: string, index: number): number {
  let line = 1
  for (let i = 0; i < index && i < text.length; i += 1) {
    if (text[i] === '\n') line += 1
  }
  return line
}

function dedupeDependencies(dependencies: ParsedDependency[]): ParsedDependency[] {
  const seen = new Set<string>()
  const out: ParsedDependency[] = []
  for (const dep of dependencies) {
    const key = JSON.stringify([
      dep.name.toLowerCase(),
      dep.exactVersion ?? dep.versionSpec,
      dep.nonRegistrySource ?? '',
    ])
    if (seen.has(key)) continue
    seen.add(key)
    out.push(dep)
  }
  return out
}

type VersionClassification = Readonly<{
  exactVersion?: string
  isRangeMinimum?: boolean
  isUnpinned?: boolean
}>

// Maven/NuGet interval notation: [1.2.3] exact, [1.2,2.0) range minimum,
// (1.2,2.0] has no attainable minimum and is not queried.
function classifyIntervalVersion(spec: string): VersionClassification | undefined {
  const trimmed = spec.trim()
  const single = /^\[\s*([0-9][0-9A-Za-z.+-]*)\s*\]$/.exec(trimmed)
  if (single) return { exactVersion: single[1] }
  const interval = /^([[(])\s*([0-9][0-9A-Za-z.+-]*)?\s*,\s*([0-9][0-9A-Za-z.+-]*)?\s*([\])])$/.exec(trimmed)
  if (interval) {
    if (interval[1] === '[' && interval[2]) {
      return { exactVersion: interval[2], isRangeMinimum: true }
    }
    return {}
  }
  return undefined
}

function classifyMavenVersion(spec: string): VersionClassification {
  const trimmed = spec.trim()
  if (!trimmed || /^(?:LATEST|RELEASE)$/i.test(trimmed) || /-SNAPSHOT$/i.test(trimmed)) {
    return { isUnpinned: true }
  }
  const interval = classifyIntervalVersion(trimmed)
  if (interval) return interval
  if (/^[0-9][0-9A-Za-z.+-]*$/.test(trimmed)) return { exactVersion: trimmed }
  return {}
}

function stripXmlComments(text: string): string {
  return text.replace(/<!--[\s\S]*?-->/g, (match) => match.replace(/[^\n]/g, ' '))
}

function xmlChildText(block: string, tag: string): string | undefined {
  const match = new RegExp(`<${tag}>([^<]*)</${tag}>`).exec(block)
  return match ? match[1]!.trim() : undefined
}

function xmlProperties(text: string, containerTag: string): Map<string, string> {
  const properties = new Map<string, string>()
  const containerPattern = new RegExp(`<${containerTag}>([\\s\\S]*?)</${containerTag}>`, 'g')
  let container: RegExpExecArray | null
  while ((container = containerPattern.exec(text)) !== null) {
    const entryPattern = /<([A-Za-z0-9_.-]+)>([^<]*)<\/\1>/g
    let entry: RegExpExecArray | null
    while ((entry = entryPattern.exec(container[1]!)) !== null) {
      properties.set(entry[1]!, entry[2]!.trim())
    }
  }
  return properties
}

function resolveXmlProperties(
  value: string,
  properties: Map<string, string>,
  pattern: RegExp,
): string | undefined {
  let resolved = value
  for (let pass = 0; pass < 5; pass += 1) {
    let unresolved = false
    resolved = resolved.replace(pattern, (_full, name: string) => {
      const replacement = properties.get(name)
      if (replacement === undefined) {
        unresolved = true
        return _full
      }
      return replacement
    })
    if (unresolved) return undefined
    pattern.lastIndex = 0
    if (!pattern.test(resolved)) return resolved
    pattern.lastIndex = 0
  }
  return undefined
}

export function parsePomXmlManifest(text: string): EcosystemManifestParseResult {
  const clean = normalizeNewlines(stripUtf8Bom(stripXmlComments(text)))
  const properties = xmlProperties(clean, 'properties')
  const parentBlock = /<parent>([\s\S]*?)<\/parent>/.exec(clean)
  const parentVersion = parentBlock ? xmlChildText(parentBlock[1]!, 'version') : undefined
  if (parentVersion) properties.set('project.parent.version', parentVersion)

  // Ranges whose <dependency> entries are not project dependencies:
  // dependencyManagement only manages versions; plugin dependencies are
  // build tooling, not application dependencies.
  const excludedRanges: Array<readonly [number, number]> = []
  for (const tag of ['dependencyManagement', 'plugin']) {
    const pattern = new RegExp(`<${tag}>[\\s\\S]*?</${tag}>`, 'g')
    let match: RegExpExecArray | null
    while ((match = pattern.exec(clean)) !== null) {
      excludedRanges.push([match.index, match.index + match[0].length])
    }
  }

  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  const dependencyPattern = /<dependency>([\s\S]*?)<\/dependency>/g
  let match: RegExpExecArray | null
  while ((match = dependencyPattern.exec(clean)) !== null) {
    if (excludedRanges.some(([start, end]) => match!.index >= start && match!.index < end)) continue
    const block = match[1]!
    const groupId = xmlChildText(block, 'groupId')
    const artifactId = xmlChildText(block, 'artifactId')
    const rawVersion = xmlChildText(block, 'version')
    if (!groupId || !artifactId || !rawVersion) {
      // No version means a BOM/parent manages it; the resolved version is
      // not in this file, so it cannot be checked honestly.
      skippedCount += 1
      continue
    }
    const resolvedGroup = resolveXmlProperties(groupId, properties, /\$\{([^}]+)\}/g)
    const resolvedArtifact = resolveXmlProperties(artifactId, properties, /\$\{([^}]+)\}/g)
    const resolvedVersion = resolveXmlProperties(rawVersion, properties, /\$\{([^}]+)\}/g)
    if (!resolvedGroup || !resolvedArtifact || !resolvedVersion) {
      skippedCount += 1
      continue
    }
    dependencies.push({
      name: `${resolvedGroup}:${resolvedArtifact}`,
      versionSpec: resolvedVersion,
      ...classifyMavenVersion(resolvedVersion),
      line: lineNumberAt(clean, match.index),
      section: xmlChildText(block, 'scope') ?? 'compile',
    })
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

const GRADLE_CONFIGURATIONS = new Set([
  'implementation',
  'api',
  'compileOnly',
  'compileOnlyApi',
  'runtimeOnly',
  'testImplementation',
  'testCompileOnly',
  'testRuntimeOnly',
  'annotationProcessor',
  'kapt',
  'ksp',
  'classpath',
  'compile',
  'runtime',
  'testCompile',
  'testRuntime',
  'providedCompile',
  'providedRuntime',
  'developmentOnly',
  'productionRuntimeClasspath',
])

export function parseGradleManifest(text: string): EcosystemManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  let inBlockComment = false

  const pushCoordinate = (coordinate: string, line: number, section: string): void => {
    const parts = coordinate.split(':')
    if (parts.length < 2 || !parts[0] || !parts[1] || parts[0].includes('$') || parts[1].includes('$')) {
      skippedCount += 1
      return
    }
    const name = `${parts[0]}:${parts[1]}`
    const version = parts[2]?.trim()
    if (!version) {
      skippedCount += 1
      return
    }
    if (version.includes('$')) {
      skippedCount += 1
      return
    }
    if (version.endsWith('+') || /^latest\./i.test(version)) {
      dependencies.push({ name, versionSpec: version, isUnpinned: true, line, section })
      return
    }
    dependencies.push({ name, versionSpec: version, ...classifyMavenVersion(version), line, section })
  }

  for (let i = 0; i < lines.length; i += 1) {
    const rawLine = lines[i]!
    const trimmed = rawLine.trim()
    if (inBlockComment) {
      if (trimmed.includes('*/')) inBlockComment = false
      continue
    }
    if (trimmed.startsWith('/*')) {
      if (!trimmed.includes('*/', 2)) inBlockComment = true
      continue
    }
    if (!trimmed || trimmed.startsWith('//') || trimmed.startsWith('*')) continue

    // String notation: implementation 'g:a:v' / implementation("g:a:v")
    const stringMatch = /^([A-Za-z][A-Za-z0-9]*)\s*\(?\s*(['"])([^'"]+)\2/.exec(trimmed)
    if (stringMatch && GRADLE_CONFIGURATIONS.has(stringMatch[1]!)) {
      pushCoordinate(stringMatch[3]!.trim(), i + 1, stringMatch[1]!)
      continue
    }
    // Map notation (Groovy): implementation group: 'g', name: 'a', version: 'v'
    // Map notation (Kotlin): implementation(group = "g", name = "a", version = "v")
    const configMatch = /^([A-Za-z][A-Za-z0-9]*)\s*\(?\s*(?:group\s*[:=])/.exec(trimmed)
    if (configMatch && GRADLE_CONFIGURATIONS.has(configMatch[1]!)) {
      const field = (key: string): string | undefined =>
        new RegExp(`${key}\\s*[:=]\\s*(['"])([^'"]+)\\1`).exec(trimmed)?.[2]
      const group = field('group')
      const name = field('name')
      const version = field('version')
      if (group && name && version && !version.includes('$')) {
        pushCoordinate(`${group}:${name}:${version}`, i + 1, configMatch[1]!)
      } else {
        skippedCount += 1
      }
      continue
    }
    // Version-catalog / project references cannot be resolved from this file.
    if (/^[A-Za-z][A-Za-z0-9]*\s*(?:\(\s*)?(?:libs\.|project\s*\()/.test(trimmed)) {
      skippedCount += 1
    }
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

const COMPOSER_PLATFORM_PATTERN = /^(?:php(?:-64bit|-ipv6)?|ext-[a-z0-9-]+|lib-[a-z0-9-]+|composer(?:-plugin-api|-runtime-api)?)$/i

function classifyComposerVersion(spec: string): VersionClassification {
  const trimmed = spec.trim()
  if (!trimmed || trimmed === '*' || /^[xX*](?:\.[xX*]){0,2}$/.test(trimmed)) {
    return { isUnpinned: true }
  }
  if (/(?:^dev-|-dev$|@dev$)/i.test(trimmed)) return { isUnpinned: true }
  const rangeMin = /^[\^~]\s*v?(\d+(?:\.\d+){0,2})(?:-([0-9A-Za-z.-]+))?$/.exec(trimmed)
  if (rangeMin) {
    const parts = rangeMin[1]!.split('.')
    while (parts.length < 3) parts.push('0')
    const base = parts.join('.')
    return { exactVersion: rangeMin[2] ? `${base}-${rangeMin[2]}` : base, isRangeMinimum: true }
  }
  const exact = /^=?\s*v?(\d+(?:\.\d+){0,3})(?:-([0-9A-Za-z.-]+))?$/.exec(trimmed)
  if (exact) {
    const parts = exact[1]!.split('.')
    while (parts.length < 3) parts.push('0')
    const base = parts.join('.')
    return { exactVersion: exact[2] ? `${base}-${exact[2]}` : base }
  }
  if (/\.\*$/.test(trimmed) || /\.[xX]$/.test(trimmed)) return { isUnpinned: true }
  return {}
}

export function parseComposerJsonManifest(text: string): EcosystemManifestParseResult {
  let parsed: unknown
  try {
    parsed = JSON.parse(stripUtf8Bom(text))
  } catch {
    return { dependencies: [], skippedCount: 0, parseError: 'Invalid composer.json JSON: could not parse manifest.' }
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return { dependencies: [], skippedCount: 0, parseError: 'Invalid composer.json: top-level JSON value must be an object.' }
  }
  const record = parsed as Record<string, unknown>
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  for (const section of ['require', 'require-dev'] as const) {
    const entries = record[section]
    if (entries === null || typeof entries !== 'object' || Array.isArray(entries)) continue
    for (const [name, rawSpec] of Object.entries(entries as Record<string, unknown>)) {
      if (COMPOSER_PLATFORM_PATTERN.test(name)) continue
      if (typeof rawSpec !== 'string' || !name.includes('/')) {
        skippedCount += 1
        continue
      }
      const nameIndex = text.indexOf(JSON.stringify(name))
      dependencies.push({
        name,
        versionSpec: rawSpec,
        ...classifyComposerVersion(rawSpec),
        line: nameIndex >= 0 ? lineNumberAt(text, nameIndex) : 1,
        section,
      })
    }
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

function classifyNuGetVersion(spec: string): VersionClassification {
  const trimmed = spec.trim()
  if (!trimmed || trimmed.includes('*')) return { isUnpinned: true }
  const interval = classifyIntervalVersion(trimmed)
  if (interval) return interval
  if (/^[0-9][0-9A-Za-z.+-]*$/.test(trimmed)) return { exactVersion: trimmed }
  return {}
}

function xmlAttribute(tag: string, attribute: string): string | undefined {
  const match = new RegExp(`\\b${attribute}\\s*=\\s*(['"])([^'"]*)\\1`, 'i').exec(tag)
  return match ? match[2]!.trim() : undefined
}

export function parseCsprojManifest(text: string): EcosystemManifestParseResult {
  const clean = normalizeNewlines(stripUtf8Bom(stripXmlComments(text)))
  const properties = xmlProperties(clean, 'PropertyGroup')
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  const referencePattern = /<PackageReference\b([^>]*?)(?:\/>|>([\s\S]*?)<\/PackageReference>)/g
  let match: RegExpExecArray | null
  while ((match = referencePattern.exec(clean)) !== null) {
    const attributes = match[1]!
    const rawName = xmlAttribute(attributes, 'Include') ?? xmlAttribute(attributes, 'Update')
    const name = rawName ? resolveXmlProperties(rawName, properties, /\$\(([^)]+)\)/g) : undefined
    const rawVersion =
      xmlAttribute(attributes, 'VersionOverride') ??
      xmlAttribute(attributes, 'Version') ??
      (match[2] ? xmlChildText(match[2], 'Version') : undefined)
    if (!name || !rawVersion) {
      // Central Package Management keeps versions in Directory.Packages.props,
      // which is not part of this file.
      skippedCount += 1
      continue
    }
    const resolved = resolveXmlProperties(rawVersion, properties, /\$\(([^)]+)\)/g)
    if (!resolved) {
      skippedCount += 1
      continue
    }
    dependencies.push({
      name,
      versionSpec: resolved,
      ...classifyNuGetVersion(resolved),
      line: lineNumberAt(clean, match.index),
    })
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

export function parsePackagesLockManifest(text: string): EcosystemManifestParseResult {
  let parsed: unknown
  try {
    parsed = JSON.parse(stripUtf8Bom(text))
  } catch {
    return { dependencies: [], skippedCount: 0, parseError: 'Invalid packages.lock.json JSON: could not parse manifest.' }
  }
  const root = parsed as Record<string, unknown> | null
  const frameworks = root?.dependencies
  if (frameworks === null || typeof frameworks !== 'object' || Array.isArray(frameworks)) {
    return { dependencies: [], skippedCount: 0, parseError: 'Invalid packages.lock.json: missing "dependencies" object.' }
  }
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  for (const packages of Object.values(frameworks as Record<string, unknown>)) {
    if (packages === null || typeof packages !== 'object' || Array.isArray(packages)) continue
    for (const [name, rawEntry] of Object.entries(packages as Record<string, unknown>)) {
      const entry = rawEntry as Record<string, unknown> | null
      if (!entry || typeof entry !== 'object') {
        skippedCount += 1
        continue
      }
      if (entry.type === 'Project') continue
      const resolved = typeof entry.resolved === 'string' ? entry.resolved.trim() : ''
      if (!resolved) {
        skippedCount += 1
        continue
      }
      const nameIndex = text.indexOf(JSON.stringify(name))
      dependencies.push({
        name,
        versionSpec: resolved,
        exactVersion: resolved,
        line: nameIndex >= 0 ? lineNumberAt(text, nameIndex) : 1,
        section: typeof entry.type === 'string' ? entry.type : undefined,
      })
    }
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

const GEM_PLATFORM_SUFFIX_PATTERN =
  /-(?:x86_64|x64|arm64|aarch64|universal|i386|i686|powerpc64|sparc64)(?:-[a-z0-9_]+)*$|-(?:mingw32|mswin32|mswin64|java|ruby|darwin\d*|linux(?:-[a-z0-9_]+)?)$/i

export function parseGemfileLockManifest(text: string): EcosystemManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let section = ''
  let inSpecs = false
  for (let i = 0; i < lines.length; i += 1) {
    const raw = lines[i]!
    if (/^[A-Z][A-Z ]*$/.test(raw.trim()) && !raw.startsWith(' ')) {
      section = raw.trim()
      inSpecs = false
      continue
    }
    if (/^ {2}specs:\s*$/.test(raw)) {
      inSpecs = true
      continue
    }
    if (!inSpecs || !['GEM', 'GIT', 'PATH'].includes(section)) continue
    const specMatch = /^ {4}([A-Za-z0-9][A-Za-z0-9._-]*) \(([^)]+)\)\s*$/.exec(raw)
    if (!specMatch) continue
    const name = specMatch[1]!
    const rawVersion = specMatch[2]!.trim()
    if (section === 'GEM') {
      const version = rawVersion.replace(GEM_PLATFORM_SUFFIX_PATTERN, '')
      dependencies.push({ name, versionSpec: version, exactVersion: version, line: i + 1, section })
    } else {
      dependencies.push({
        name,
        versionSpec: rawVersion,
        nonRegistrySource: section === 'GIT' ? 'git' : 'file',
        line: i + 1,
        section,
      })
    }
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount: 0 }
}

export function parsePipfileLockManifest(text: string): EcosystemManifestParseResult {
  let parsed: unknown
  try {
    parsed = JSON.parse(stripUtf8Bom(text))
  } catch {
    return { dependencies: [], skippedCount: 0, parseError: 'Invalid Pipfile.lock JSON: could not parse manifest.' }
  }
  const root = parsed as Record<string, unknown> | null
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  for (const section of ['default', 'develop'] as const) {
    const entries = root?.[section]
    if (entries === null || typeof entries !== 'object' || Array.isArray(entries)) continue
    for (const [name, rawEntry] of Object.entries(entries as Record<string, unknown>)) {
      const entry = rawEntry as Record<string, unknown> | null
      if (!entry || typeof entry !== 'object') {
        skippedCount += 1
        continue
      }
      const nameIndex = text.indexOf(JSON.stringify(name))
      const line = nameIndex >= 0 ? lineNumberAt(text, nameIndex) : 1
      if (typeof entry.git === 'string' || typeof entry.hg === 'string' || typeof entry.svn === 'string') {
        dependencies.push({ name, versionSpec: 'git', nonRegistrySource: 'git', line, section })
        continue
      }
      if (typeof entry.file === 'string' || typeof entry.path === 'string') {
        dependencies.push({ name, versionSpec: 'file', nonRegistrySource: 'file', line, section })
        continue
      }
      const version = typeof entry.version === 'string' ? entry.version.trim() : ''
      const exact = /^={2,3}\s*([0-9A-Za-z][0-9A-Za-z.+_-]*)$/.exec(version)
      if (!exact) {
        skippedCount += 1
        continue
      }
      dependencies.push({ name, versionSpec: version, exactVersion: exact[1], line, section })
    }
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

export function parsePoetryLockManifest(text: string): EcosystemManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  let current: { name?: string; version?: string; line: number; sourceType?: string } | undefined
  let inSource = false

  const flush = (): void => {
    if (!current) return
    if (!current.name || !current.version) {
      skippedCount += 1
    } else if (current.sourceType && current.sourceType !== 'pypi' && current.sourceType !== 'legacy') {
      dependencies.push({
        name: current.name,
        versionSpec: current.version,
        nonRegistrySource:
          current.sourceType === 'git' ? 'git' : current.sourceType === 'directory' ? 'file' : 'http',
        line: current.line,
      })
    } else {
      dependencies.push({
        name: current.name,
        versionSpec: current.version,
        exactVersion: current.version,
        line: current.line,
      })
    }
    current = undefined
    inSource = false
  }

  for (let i = 0; i < lines.length; i += 1) {
    const trimmed = lines[i]!.trim()
    if (trimmed === '[[package]]') {
      flush()
      current = { line: i + 1 }
      continue
    }
    if (!current) continue
    if (trimmed === '[package.source]') {
      inSource = true
      continue
    }
    if (trimmed.startsWith('[')) {
      inSource = false
      continue
    }
    const fieldMatch = /^([A-Za-z0-9_-]+)\s*=\s*"([^"]*)"/.exec(trimmed)
    if (!fieldMatch) continue
    if (inSource && fieldMatch[1] === 'type') current.sourceType = fieldMatch[2]
    else if (!inSource && fieldMatch[1] === 'name' && current.name === undefined) current.name = fieldMatch[2]
    else if (!inSource && fieldMatch[1] === 'version' && current.version === undefined) {
      current.version = fieldMatch[2]
    }
  }
  flush()
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

function splitNpmLockKey(key: string): Readonly<{ name: string; version: string }> | undefined {
  let cleaned = key.trim().replace(/^['"]|['"]$/g, '')
  cleaned = cleaned.replace(/\([^)]*\)/g, '')
  if (cleaned.startsWith('/')) cleaned = cleaned.slice(1)
  const peerIndex = cleaned.indexOf('_')
  // pnpm v6 peer suffix: name@version_peer@version
  const atIndex = cleaned.lastIndexOf('@')
  if (atIndex > 0) {
    let version = cleaned.slice(atIndex + 1)
    const underscore = version.indexOf('_')
    if (underscore >= 0) version = version.slice(0, underscore)
    const name = cleaned.slice(0, atIndex)
    if (name && /^[0-9]/.test(version)) return { name, version }
    return undefined
  }
  void peerIndex
  // pnpm v5: name/version or @scope/name/version
  const slashParts = cleaned.split('/')
  const version = slashParts[slashParts.length - 1]!
  const name = slashParts.slice(0, -1).join('/')
  if (name && /^[0-9]/.test(version)) return { name, version }
  return undefined
}

export function parsePnpmLockManifest(text: string): EcosystemManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  let inPackageSection = false
  for (let i = 0; i < lines.length; i += 1) {
    const raw = lines[i]!
    if (/^[A-Za-z][A-Za-z0-9_-]*:/.test(raw)) {
      inPackageSection = /^(?:packages|snapshots):/.test(raw)
      continue
    }
    if (!inPackageSection) continue
    const keyMatch = /^ {2}('(?:[^']|'')+'|"(?:[^"]|\\")+"|\S[^:]*):\s*$/.exec(raw)
    if (!keyMatch) continue
    const parsedKey = splitNpmLockKey(keyMatch[1]!)
    if (!parsedKey) {
      skippedCount += 1
      continue
    }
    dependencies.push({
      name: parsedKey.name,
      versionSpec: parsedKey.version,
      exactVersion: parsedKey.version,
      line: i + 1,
    })
  }
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

function yarnHeaderName(header: string): string | undefined {
  const first = header.split(',')[0]!.trim().replace(/^['"]|['"]$/g, '')
  if (first.startsWith('@')) {
    const secondAt = first.indexOf('@', 1)
    return secondAt > 1 ? first.slice(0, secondAt) : undefined
  }
  const at = first.indexOf('@')
  return at > 0 ? first.slice(0, at) : undefined
}

export function parseYarnLockManifest(text: string): EcosystemManifestParseResult {
  const lines = normalizeNewlines(stripUtf8Bom(text)).split('\n')
  const dependencies: ParsedDependency[] = []
  let skippedCount = 0
  let headerName: string | undefined
  let headerLine = 1
  let resolution: string | undefined

  const flush = (version: string | undefined): void => {
    if (!headerName) return
    if (resolution && /@(?:workspace|link|portal|file):/.test(resolution)) {
      dependencies.push({
        name: headerName,
        versionSpec: resolution.includes('@workspace:') ? 'workspace' : 'file',
        nonRegistrySource: resolution.includes('@workspace:') ? 'workspace' : 'file',
        line: headerLine,
      })
    } else if (version && /^[0-9]/.test(version)) {
      dependencies.push({ name: headerName, versionSpec: version, exactVersion: version, line: headerLine })
    } else {
      skippedCount += 1
    }
    headerName = undefined
    resolution = undefined
  }

  let pendingVersion: string | undefined
  for (let i = 0; i < lines.length; i += 1) {
    const raw = lines[i]!
    if (!raw.trim() || raw.trim().startsWith('#')) continue
    if (!raw.startsWith(' ') && raw.trimEnd().endsWith(':')) {
      flush(pendingVersion)
      pendingVersion = undefined
      headerName = yarnHeaderName(raw.trimEnd().slice(0, -1))
      headerLine = i + 1
      continue
    }
    const versionMatch = /^ {2}version:?\s+['"]?([^'"\s]+)['"]?\s*$/.exec(raw)
    if (versionMatch) {
      pendingVersion = versionMatch[1]
      continue
    }
    const resolutionMatch = /^ {2}resolution:\s*['"]([^'"]+)['"]\s*$/.exec(raw)
    if (resolutionMatch) resolution = resolutionMatch[1]
  }
  flush(pendingVersion)
  return { dependencies: dedupeDependencies(dependencies), skippedCount }
}

// ---------------------------------------------------------------------------
// Deterministic manifest hygiene findings
// ---------------------------------------------------------------------------

function buildDependencyHygieneFindings(
  dependencies: readonly ParsedDependency[],
  filename: string,
): SecurityFinding[] {
  const findings: SecurityFinding[] = []
  for (const dep of dependencies) {
    const safeName = redactDependencyValue(dep.name)
    const safeVersionSpec = redactDependencyValue(dep.versionSpec)
    const safeAlias = dep.alias ? redactDependencyValue(dep.alias) : undefined
    const aliasSuffix = safeAlias ? ` (alias ${safeAlias})` : ''
    const replaceSuffix = dep.replacedFrom ? ` (replaces ${redactDependencyValue(dep.replacedFrom)})` : ''
    if (dep.localReplaceTarget) {
      findings.push({
        severity: 'medium',
        file: filename,
        line: dep.line,
        title: `Local go.mod replace for ${safeName} (replaced locally, not checked)`,
        evidence: truncateEvidence(`${safeName} => ${safeVersionSpec} (replaced locally, not checked)`),
        source: 'dependency',
        ruleId: 'dep-non-registry-source',
        packageName: safeName,
        packageVersion: safeVersionSpec,
        remediation: `Module ${safeName} is replaced locally by ${safeVersionSpec} and was not checked against OSV.dev. Ensure the local copy includes upstream security fixes or restore a pinned registry release.`,
      })
      continue
    }
    if (dep.isUnpinned) {
      findings.push({
        severity: 'medium',
        file: filename,
        line: dep.line,
        title: `Unpinned dependency version for ${safeName}${aliasSuffix}`,
        evidence: truncateEvidence(`${safeName}: ${safeVersionSpec || '(empty)'}${aliasSuffix}${replaceSuffix}`),
        source: 'dependency',
        ruleId: 'dep-unpinned-version',
        packageName: safeName,
        packageVersion: safeVersionSpec || undefined,
        remediation: `Pin ${safeName}${aliasSuffix} to a specific release version and commit a lockfile so builds are reproducible and vulnerability scanners can check the exact resolved release.`,
      })
      continue
    }
    if (dep.nonRegistrySource && dep.nonRegistrySource !== 'workspace') {
      findings.push({
        severity: 'medium',
        file: filename,
        line: dep.line,
        title: `Non-registry dependency source (${dep.nonRegistrySource}) for ${safeName}${aliasSuffix}`,
        evidence: truncateEvidence(`${safeName}: ${safeVersionSpec}${aliasSuffix}`),
        source: 'dependency',
        ruleId: 'dep-non-registry-source',
        packageName: safeName,
        packageVersion: safeVersionSpec,
        remediation: `Prefer a pinned release from the official package registry with lockfile integrity hashes. Non-registry ${dep.nonRegistrySource} sources bypass OSV vulnerability lookup and increase supply-chain risk.`,
      })
    }
  }
  return findings
}

function buildInstallScriptFindings(
  scripts: readonly PackageJsonInstallScript[],
  filename: string,
): SecurityFinding[] {
  return scripts.map((script) => ({
    severity: 'medium',
    file: filename,
    line: script.line,
    title: `Lifecycle install script "${script.key}" in package.json`,
    evidence: redactSecretEvidence(`"${script.key}": ${JSON.stringify(script.command)}`),
    source: 'runtime',
    ruleId: 'npm-install-script',
    remediation: `Audit the "${script.key}" script carefully or remove it if unnecessary. Run installs with --ignore-scripts in CI and untrusted environments to prevent arbitrary command execution during dependency installation.`,
  }))
}

// ---------------------------------------------------------------------------
// CVSS v3.0 / v3.1 base score calculation & OSV severity mapping
// ---------------------------------------------------------------------------

function cvssV3Roundup(input: number): number {
  const intInput = Math.round(input * 100000)
  if (intInput % 10000 === 0) {
    return intInput / 100000
  }
  return (Math.floor(intInput / 10000) + 1) / 10
}

/**
 * Compute official FIRST CVSS v3.0 / v3.1 Base Score (0.0 - 10.0) from a vector string.
 * Returns undefined if the vector is missing required base metrics or has invalid values.
 */
export function computeCvssV3BaseScore(vector: string): number | undefined {
  const trimmed = vector.trim()
  if (!trimmed.startsWith('CVSS:3.0/') && !trimmed.startsWith('CVSS:3.1/')) {
    return undefined
  }
  const metrics = new Map<string, string>()
  for (const part of trimmed.split('/').slice(1)) {
    const colon = part.indexOf(':')
    if (colon <= 0) continue
    metrics.set(part.slice(0, colon), part.slice(colon + 1))
  }

  const avTable: Record<string, number> = { N: 0.85, A: 0.62, L: 0.55, P: 0.2 }
  const acTable: Record<string, number> = { L: 0.77, H: 0.44 }
  const uiTable: Record<string, number> = { N: 0.85, R: 0.62 }
  const ciaTable: Record<string, number> = { N: 0.0, L: 0.22, H: 0.56 }

  const scope = metrics.get('S')
  if (scope !== 'U' && scope !== 'C') return undefined
  const scopeChanged = scope === 'C'

  const prTable: Record<string, number> = scopeChanged
    ? { N: 0.85, L: 0.68, H: 0.5 }
    : { N: 0.85, L: 0.62, H: 0.27 }

  const av = avTable[metrics.get('AV') ?? '']
  const ac = acTable[metrics.get('AC') ?? '']
  const pr = prTable[metrics.get('PR') ?? '']
  const ui = uiTable[metrics.get('UI') ?? '']
  const c = ciaTable[metrics.get('C') ?? '']
  const i = ciaTable[metrics.get('I') ?? '']
  const a = ciaTable[metrics.get('A') ?? '']

  if (
    av === undefined ||
    ac === undefined ||
    pr === undefined ||
    ui === undefined ||
    c === undefined ||
    i === undefined ||
    a === undefined
  ) {
    return undefined
  }

  const iss = 1 - (1 - c) * (1 - i) * (1 - a)
  const impact = scopeChanged
    ? 7.52 * (iss - 0.029) - 3.25 * Math.pow(iss - 0.02, 15)
    : 6.42 * iss

  if (impact <= 0) return 0.0

  const exploitability = 8.22 * av * ac * pr * ui
  const raw = scopeChanged
    ? Math.min(1.08 * (impact + exploitability), 10)
    : Math.min(impact + exploitability, 10)

  return cvssV3Roundup(raw)
}

function severityFromCvssScore(score: number): SecuritySeverity {
  if (score >= 9.0) return 'critical'
  if (score >= 7.0) return 'high'
  if (score >= 4.0) return 'medium'
  if (score > 0.0) return 'low'
  return 'info'
}

type OsvVulnDetail = Readonly<{
  id: string
  summary?: string
  details?: string
  database_specific?: Readonly<{ severity?: string }>
  severity?: readonly Readonly<{ type?: string; score?: string }>[]
  affected?: readonly Readonly<{
    package?: Readonly<{ name?: string; ecosystem?: string }>
    database_specific?: Readonly<{ severity?: string }>
    ranges?: readonly Readonly<{
      type?: string
      events?: readonly Readonly<{ introduced?: string; fixed?: string }>[]
    }>[]
  }>[]
}>

function mapDatabaseSpecificSeverity(raw: unknown): SecuritySeverity | undefined {
  if (typeof raw !== 'string') return undefined
  switch (raw.trim().toUpperCase()) {
    case 'CRITICAL':
      return 'critical'
    case 'HIGH':
      return 'high'
    case 'MODERATE':
    case 'MEDIUM':
      return 'medium'
    case 'LOW':
      return 'low'
    default:
      return undefined
  }
}

const SEVERITY_RANK: Record<SecuritySeverity, number> = {
  critical: 5,
  high: 4,
  medium: 3,
  low: 2,
  info: 1,
}

type OsvAffectedEntry = NonNullable<OsvVulnDetail['affected']>[number]

function matchesAffectedPackage(
  aff: OsvAffectedEntry | undefined,
  packageName: string,
  ecosystem: DependencyEcosystem,
  allowUnspecifiedPackage = true,
): boolean {
  const affPkg = aff?.package
  if (!affPkg) return allowUnspecifiedPackage
  if (affPkg.ecosystem && affPkg.ecosystem !== ecosystem) return false
  if (affPkg.name) {
    return normalizePackageKey(affPkg.name, ecosystem) === normalizePackageKey(packageName, ecosystem)
  }
  return true
}

/**
 * Map an OSV advisory to Veriforge severity:
 * 1. database_specific.severity (top-level or matching affected entry): CRITICAL/HIGH/MODERATE/LOW.
 * 2. CVSS_V3 vector via official FIRST CVSS v3.0/v3.1 base score formula (highest score wins).
 * 3. Honest fallback: 'high' with severityDefaulted=true when OSV omits severity metadata.
 */
export function mapOsvSeverity(
  vuln: OsvVulnDetail,
  target?: Readonly<{ packageName: string; ecosystem: DependencyEcosystem }>,
): Readonly<{
  severity: SecuritySeverity
  severityDefaulted: boolean
}> {
  const topDb = mapDatabaseSpecificSeverity(vuln.database_specific?.severity)
  if (topDb) return { severity: topDb, severityDefaulted: false }

  if (Array.isArray(vuln.affected)) {
    if (target) {
      let bestMatched: SecuritySeverity | undefined
      for (const aff of vuln.affected) {
        if (!matchesAffectedPackage(aff, target.packageName, target.ecosystem, false)) continue
        const affDb = mapDatabaseSpecificSeverity(aff?.database_specific?.severity)
        if (affDb && (bestMatched === undefined || SEVERITY_RANK[affDb] > SEVERITY_RANK[bestMatched])) {
          bestMatched = affDb
        }
      }
      if (bestMatched) return { severity: bestMatched, severityDefaulted: false }

      for (const aff of vuln.affected) {
        if (aff?.package) continue
        const affDb = mapDatabaseSpecificSeverity(aff?.database_specific?.severity)
        if (affDb) return { severity: affDb, severityDefaulted: false }
      }
    } else {
      for (const aff of vuln.affected) {
        const affDb = mapDatabaseSpecificSeverity(aff?.database_specific?.severity)
        if (affDb) return { severity: affDb, severityDefaulted: false }
      }
    }
  }

  let bestScore: number | undefined
  if (Array.isArray(vuln.severity)) {
    for (const entry of vuln.severity) {
      if (entry?.type === 'CVSS_V3' && typeof entry.score === 'string') {
        const computed = computeCvssV3BaseScore(entry.score)
        if (computed !== undefined && (bestScore === undefined || computed > bestScore)) {
          bestScore = computed
        }
      }
    }
  }
  if (bestScore !== undefined) {
    return { severity: severityFromCvssScore(bestScore), severityDefaulted: false }
  }

  return { severity: 'high', severityDefaulted: true }
}

type ParsedSimpleSemver = Readonly<{
  major: number
  minor: number
  patch: number
  prerelease: readonly string[]
}>

function parseSimpleSemver(version: string): ParsedSimpleSemver | undefined {
  const match =
    /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$/.exec(
      version.trim(),
    )
  if (!match) return undefined
  return {
    major: Number.parseInt(match[1]!, 10),
    minor: Number.parseInt(match[2]!, 10),
    patch: Number.parseInt(match[3]!, 10),
    prerelease: match[4] ? match[4].split('.') : [],
  }
}

function comparePrereleaseIdentifiers(a: string, b: string): number {
  const aNumeric = /^\d+$/.test(a)
  const bNumeric = /^\d+$/.test(b)
  if (aNumeric && bNumeric) {
    const aBig = BigInt(a)
    const bBig = BigInt(b)
    return aBig < bBig ? -1 : aBig > bBig ? 1 : 0
  }
  if (aNumeric !== bNumeric) {
    // SemVer 2.0.0 §11.4.3: numeric identifiers always have lower precedence than non-numeric.
    return aNumeric ? -1 : 1
  }
  return a < b ? -1 : a > b ? 1 : 0
}

function compareSimpleSemver(a: string, b: string): number | undefined {
  const pa = parseSimpleSemver(a)
  const pb = parseSimpleSemver(b)
  if (!pa || !pb) return undefined
  if (pa.major !== pb.major) return pa.major - pb.major
  if (pa.minor !== pb.minor) return pa.minor - pb.minor
  if (pa.patch !== pb.patch) return pa.patch - pb.patch

  const aPre = pa.prerelease
  const bPre = pb.prerelease
  if (aPre.length === 0 && bPre.length === 0) return 0
  if (aPre.length === 0) return 1
  if (bPre.length === 0) return -1

  const len = Math.min(aPre.length, bPre.length)
  for (let i = 0; i < len; i += 1) {
    const cmp = comparePrereleaseIdentifiers(aPre[i]!, bPre[i]!)
    if (cmp !== 0) return cmp
  }
  return aPre.length - bPre.length
}

function normalizePackageKey(name: string, ecosystem: DependencyEcosystem): string {
  if (ecosystem === 'PyPI') {
    // PEP 503 normalized package name
    return name.toLowerCase().replace(/[-_.]+/g, '-')
  }
  if (ecosystem === 'crates.io') {
    // crates.io treats '-' and '_' as equivalent and is case-insensitive
    return name.toLowerCase().replace(/_/g, '-')
  }
  if (ecosystem === 'npm' || ecosystem === 'NuGet' || ecosystem === 'Packagist' || ecosystem === 'RubyGems') {
    return name.toLowerCase()
  }
  return name
}

function pickFixedVersion(
  vuln: OsvVulnDetail,
  packageName: string,
  ecosystem: DependencyEcosystem,
  currentVersion: string,
): string | undefined {
  if (!Array.isArray(vuln.affected)) return undefined
  const fixedVersions: string[] = []

  for (const aff of vuln.affected) {
    if (!matchesAffectedPackage(aff, packageName, ecosystem)) continue
    if (!Array.isArray(aff?.ranges)) continue
    for (const range of aff.ranges) {
      if (range?.type === 'GIT') continue
      if (!Array.isArray(range?.events)) continue
      for (const event of range.events) {
        if (typeof event?.fixed === 'string' && event.fixed.trim()) {
          fixedVersions.push(event.fixed.trim())
        }
      }
    }
  }

  if (!fixedVersions.length) return undefined

  const currentParsed = parseSimpleSemver(currentVersion)
  const greaterCandidates: Array<{ version: string; isPrerelease: boolean }> = []
  for (const candidate of fixedVersions) {
    const cmpCurrent = compareSimpleSemver(candidate, currentVersion)
    if (cmpCurrent === undefined || cmpCurrent <= 0) continue
    const parsedCandidate = parseSimpleSemver(candidate)
    greaterCandidates.push({
      version: candidate,
      isPrerelease: (parsedCandidate?.prerelease.length ?? 0) > 0,
    })
  }
  if (!greaterCandidates.length) return undefined

  // When current version is stable and at least one stable fix exists, prefer stable fixes over prereleases.
  const currentIsStable = currentParsed !== undefined && currentParsed.prerelease.length === 0
  const stableCandidates = greaterCandidates.filter((c) => !c.isPrerelease)
  const pool = currentIsStable && stableCandidates.length > 0 ? stableCandidates : greaterCandidates

  let smallestGreater: string | undefined
  for (const { version } of pool) {
    if (
      smallestGreater === undefined ||
      (compareSimpleSemver(version, smallestGreater) ?? 1) < 0
    ) {
      smallestGreater = version
    }
  }
  return smallestGreater
}

// ---------------------------------------------------------------------------
// OSV.dev client
// ---------------------------------------------------------------------------

function createTimeoutController(
  externalSignal: AbortSignal | undefined,
  timeoutMs: number,
): Readonly<{ signal: AbortSignal; cleanup: () => void; timedOut: () => boolean }> {
  const controller = new AbortController()
  let didTimeout = false
  const timer = setTimeout(() => {
    didTimeout = true
    controller.abort()
  }, timeoutMs)

  const onExternalAbort = (): void => {
    controller.abort()
  }
  if (externalSignal) {
    if (externalSignal.aborted) {
      controller.abort()
    } else {
      externalSignal.addEventListener('abort', onExternalAbort, { once: true })
    }
  }

  return {
    signal: controller.signal,
    timedOut: () => didTimeout,
    cleanup: () => {
      clearTimeout(timer)
      if (externalSignal) {
        externalSignal.removeEventListener('abort', onExternalAbort)
      }
    },
  }
}

async function mapWithConcurrency<T, R>(
  items: readonly T[],
  concurrency: number,
  worker: (item: T) => Promise<R>,
): Promise<R[]> {
  const results = new Array<R>(items.length)
  let nextIndex = 0
  const runnerCount = Math.min(Math.max(1, concurrency), items.length)
  const runners = Array.from({ length: runnerCount }, async () => {
    while (nextIndex < items.length) {
      const current = nextIndex
      nextIndex += 1
      results[current] = await worker(items[current]!)
    }
  })
  await Promise.all(runners)
  return results
}

export async function queryOsvDependencies(
  dependencies: readonly ParsedDependency[],
  ecosystem: DependencyEcosystem,
  filename: string,
  options: OsvQueryOptions = {},
): Promise<
  Readonly<{
    findings: readonly SecurityFinding[]
    queried: number
    vulnerablePackages: number
    lookup: DependencyLookupStatus
    notes: readonly string[]
  }>
> {
  const fetchImpl = options.fetchImpl ?? globalThis.fetch
  const timeoutMs = options.timeoutMs ?? OSV_TIMEOUT_MS
  const notes: string[] = []

  // Collect dependencies with an exact or range-minimum version, deduping identical (name, version).
  const queryable: ParsedDependency[] = []
  const seenQueryKeys = new Set<string>()
  for (const dep of dependencies) {
    if (!dep.exactVersion) continue
    const key = JSON.stringify([normalizePackageKey(dep.name, ecosystem), dep.exactVersion])
    if (seenQueryKeys.has(key)) continue
    seenQueryKeys.add(key)
    queryable.push(dep)
  }

  if (!queryable.length) {
    notes.push('No pinned or single-minimum dependency versions were available to query against OSV.dev.')
    return { findings: [], queried: 0, vulnerablePackages: 0, lookup: 'skipped', notes }
  }

  const capped = queryable.slice(0, MAX_OSV_QUERIED_DEPS)
  if (queryable.length > MAX_OSV_QUERIED_DEPS) {
    notes.push(
      `Checked first ${MAX_OSV_QUERIED_DEPS} dependencies against OSV.dev; ${queryable.length - MAX_OSV_QUERIED_DEPS} additional dependencies were not checked.`,
    )
  }

  const hasRangeMinimum = capped.some((dep) => dep.isRangeMinimum)
  if (hasRangeMinimum) {
    notes.push(
      'Range declarations were checked at their minimum satisfying version; lockfile not provided, verify resolved versions.',
    )
  }

  const timeoutHandle = createTimeoutController(options.signal, timeoutMs)

  try {
    const depVulnPairs: Array<{ dep: ParsedDependency; id: string }> = []
    const uniqueIds: string[] = []
    const uniqueIdSet = new Set<string>()
    let answeredCount = 0
    let batchFailed = false
    let truncatedBatch = false
    let malformedEntryCount = 0

    for (let offset = 0; offset < capped.length; offset += OSV_BATCH_SIZE) {
      const chunk = capped.slice(offset, offset + OSV_BATCH_SIZE)
      let response: Response
      let payload: unknown
      try {
        response = await fetchImpl(OSV_QUERYBATCH_URL, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
          body: JSON.stringify({
            queries: chunk.map((dep) => ({
              package: { name: dep.name, ecosystem },
              version: dep.exactVersion,
            })),
          }),
          signal: timeoutHandle.signal,
        })
        if (!response.ok) {
          notes.push(`OSV.dev querybatch returned HTTP ${response.status}; dependency vulnerabilities could not be verified.`)
          batchFailed = true
          break
        }
        payload = await response.json()
      } catch (error) {
        if (options.signal?.aborted) {
          throw error
        }
        const reason = timeoutHandle.timedOut()
          ? `OSV.dev lookup timed out after ${Math.round(timeoutMs / 1000)}s`
          : 'OSV.dev lookup failed (network error or unreachable)'
        notes.push(`${reason}; deterministic static findings are still shown.`)
        batchFailed = true
        break
      }

      if (!payload || typeof payload !== 'object' || Array.isArray(payload)) {
        notes.push('OSV.dev returned an unexpected response format; dependency vulnerabilities could not be verified.')
        batchFailed = true
        break
      }
      const rawResults = (payload as { results?: unknown }).results
      if (!Array.isArray(rawResults)) {
        notes.push('OSV.dev returned an unexpected response format; dependency vulnerabilities could not be verified.')
        batchFailed = true
        break
      }

      if (rawResults.length < chunk.length) {
        batchFailed = true
        truncatedBatch = true
      }

      const limit = Math.min(chunk.length, rawResults.length)
      for (let i = 0; i < limit; i += 1) {
        const dep = chunk[i]!
        const resultEntry = rawResults[i]
        if (resultEntry === null || typeof resultEntry !== 'object' || Array.isArray(resultEntry)) {
          malformedEntryCount += 1
          batchFailed = true
          continue
        }
        const rawVulns = (resultEntry as { vulns?: unknown }).vulns
        if (rawVulns !== undefined && !Array.isArray(rawVulns)) {
          malformedEntryCount += 1
          batchFailed = true
          continue
        }
        let entryMalformed = false
        if (Array.isArray(rawVulns)) {
          for (const v of rawVulns) {
            if (
              v === null ||
              typeof v !== 'object' ||
              Array.isArray(v) ||
              typeof (v as { id?: unknown }).id !== 'string' ||
              !(v as { id: string }).id.trim()
            ) {
              entryMalformed = true
              continue
            }
            const id = (v as { id: string }).id.trim()
            depVulnPairs.push({ dep, id })
            if (!uniqueIdSet.has(id)) {
              uniqueIdSet.add(id)
              uniqueIds.push(id)
            }
          }
        }
        if (entryMalformed) {
          malformedEntryCount += 1
          batchFailed = true
        } else {
          answeredCount += 1
        }
      }

      if (truncatedBatch) {
        break
      }
    }

    if (truncatedBatch) {
      notes.push('OSV.dev returned fewer batch results than queried; missing dependencies could not be verified.')
    }
    if (malformedEntryCount > 0) {
      notes.push(
        `OSV.dev returned ${malformedEntryCount} malformed batch result entry/entries; affected dependencies could not be verified.`,
      )
    }
    if (batchFailed && answeredCount > 0) {
      notes.push(
        `Partial OSV.dev results: ${answeredCount} of ${capped.length} dependencies were answered before the failure; findings shown reflect answered dependencies only.`,
      )
    }

    const idsToFetch = uniqueIds.slice(0, MAX_OSV_DETAIL_FETCHES)
    const detailCappedCount = uniqueIds.length - idsToFetch.length
    if (detailCappedCount > 0) {
      notes.push(
        `Fetched OSV advisory details for the first ${MAX_OSV_DETAIL_FETCHES} of ${uniqueIds.length} unique vulnerabilities; ${detailCappedCount} additional advisories are listed at info severity without detail metadata.`,
      )
    }

    const detailsMap = new Map<string, OsvVulnDetail>()
    const detailFetchFailedIds = new Set<string>()

    if (idsToFetch.length > 0 && !timeoutHandle.timedOut() && !timeoutHandle.signal.aborted) {
      await mapWithConcurrency(idsToFetch, OSV_DETAIL_CONCURRENCY, async (id) => {
        try {
          const response = await fetchImpl(`${OSV_VULN_API_PREFIX}${encodeURIComponent(id)}`, {
            method: 'GET',
            headers: { Accept: 'application/json' },
            signal: timeoutHandle.signal,
          })
          if (!response.ok) {
            detailFetchFailedIds.add(id)
            return
          }
          const detail = (await response.json()) as OsvVulnDetail
          if (detail && typeof detail === 'object') {
            detailsMap.set(id, detail)
          } else {
            detailFetchFailedIds.add(id)
          }
        } catch (error) {
          if (options.signal?.aborted) {
            throw error
          }
          detailFetchFailedIds.add(id)
        }
      })
    } else if (idsToFetch.length > 0) {
      for (const id of idsToFetch) {
        detailFetchFailedIds.add(id)
      }
    }

    if (detailFetchFailedIds.size > 0) {
      notes.push(
        `Could not retrieve OSV advisory details for ${detailFetchFailedIds.size} vulnerability ID(s); they are listed at info severity with advisory links.`,
      )
    }

    const findings: SecurityFinding[] = []
    const dedupeKeys = new Set<string>()
    const vulnerablePackageSet = new Set<string>()

    for (const { dep, id } of depVulnPairs) {
      const pkgKey = normalizePackageKey(dep.name, ecosystem)
      const dedupeKey = JSON.stringify([pkgKey, dep.exactVersion, id])
      if (dedupeKeys.has(dedupeKey)) continue
      dedupeKeys.add(dedupeKey)
      vulnerablePackageSet.add(pkgKey)

      const safeName = redactDependencyValue(dep.name)
      const safeVersionSpec = redactDependencyValue(dep.versionSpec)
      const safeAlias = dep.alias ? redactDependencyValue(dep.alias) : undefined
      const safeReplacedFrom = dep.replacedFrom ? redactDependencyValue(dep.replacedFrom) : undefined
      const labelAnnotations = [
        safeAlias ? `alias ${safeAlias}` : '',
        safeReplacedFrom ? `replaces ${safeReplacedFrom}` : '',
      ]
        .filter(Boolean)
        .join(', ')
      const titleSuffix = labelAnnotations ? ` (${labelAnnotations})` : ''
      const evidenceSuffix = labelAnnotations ? ` (${labelAnnotations})` : ''
      const advisoryUrl = buildOsvAdvisoryUrl(id)
      const rangeNote = dep.isRangeMinimum
        ? ` Declared range "${safeVersionSpec}" resolves at or above ${dep.exactVersion}; lockfile not provided, verify resolved version.`
        : ''
      const replaceNote = safeReplacedFrom ? ` (via go.mod replace for ${safeReplacedFrom})` : ''
      const aliasNote = safeAlias ? ` (Cargo alias "${safeAlias}")` : ''
      const detail = detailsMap.get(id)

      if (!detail) {
        const reason = detailFetchFailedIds.has(id) ? 'details unavailable' : 'details not fetched (cap)'
        findings.push({
          severity: 'info',
          file: filename,
          line: dep.line,
          title: `${safeName}@${dep.exactVersion}${titleSuffix}: additional known vulnerability ${id}, ${reason}`,
          evidence: truncateEvidence(`${safeName}: ${safeVersionSpec}${evidenceSuffix}`),
          source: 'dependency',
          ruleId: 'osv-vulnerability',
          packageName: safeName,
          packageVersion: dep.exactVersion,
          vulnerabilityId: id,
          referenceUrl: advisoryUrl,
          remediation: `Inspect OSV advisory ${id} (${advisoryUrl}) and upgrade ${safeName}${aliasNote} to a non-affected version${replaceNote}.${rangeNote}`,
        })
        continue
      }

      const { severity, severityDefaulted } = mapOsvSeverity(detail, { packageName: dep.name, ecosystem })
      const summary =
        typeof detail.summary === 'string' && detail.summary.trim().length > 0
          ? truncateEvidence(detail.summary.trim(), 140)
          : id
      const fixedVersion = pickFixedVersion(detail, dep.name, ecosystem, dep.exactVersion!)
      const defaultNote = severityDefaulted
        ? ' Severity was not reported by OSV and defaulted to high pending advisory review.'
        : ''
      const remediation = fixedVersion
        ? `Upgrade ${safeName}${aliasNote} to ${fixedVersion} or later${replaceNote}. Advisory: ${advisoryUrl}.${rangeNote}${defaultNote}`
        : `Upgrade ${safeName}${aliasNote} to a version not affected per the OSV advisory${replaceNote}: ${advisoryUrl}.${rangeNote}${defaultNote}`

      findings.push({
        severity,
        file: filename,
        line: dep.line,
        title: `${safeName}@${dep.exactVersion}${titleSuffix}: ${summary}`,
        evidence: truncateEvidence(`${safeName}: ${safeVersionSpec}${evidenceSuffix}`),
        source: 'dependency',
        ruleId: 'osv-vulnerability',
        packageName: safeName,
        packageVersion: dep.exactVersion,
        vulnerabilityId: id,
        referenceUrl: advisoryUrl,
        remediation,
      })
    }

    return {
      findings,
      queried: answeredCount,
      vulnerablePackages: vulnerablePackageSet.size,
      lookup: batchFailed ? 'failed' : 'ok',
      notes,
    }
  } finally {
    timeoutHandle.cleanup()
  }
}

// ---------------------------------------------------------------------------
// Diff parsing helper (added lines only, mirrors workspace.ts path handling)
// ---------------------------------------------------------------------------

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

function unquoteGitPathLocal(path: string): string {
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
    if (ch === '"' || ch === '\n' || ch === '\r') return path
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
  if (token.startsWith(quotedPrefix)) return `"${token.slice(quotedPrefix.length)}`
  if (token.startsWith(prefix)) return token.slice(prefix.length)
  return undefined
}

function splitDiffGitPaths(line: string): Readonly<{ oldPath: string; newPath: string }> | undefined {
  const match = DIFF_GIT_HEADER_PATTERN.exec(line)
  if (!match) return undefined
  const oldToken = stripDiffGitPrefix(match[1]!, 'a/')
  const newToken = stripDiffGitPrefix(match[2]!, 'b/')
  if (oldToken === undefined || newToken === undefined) return undefined
  return {
    oldPath: unquoteGitPathLocal(oldToken),
    newPath: unquoteGitPathLocal(newToken),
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
    if (end < value.length) value = value.slice(0, end + 1)
  } else {
    const tabIndex = value.indexOf('\t')
    if (tabIndex >= 0) value = value.slice(0, tabIndex)
  }
  if (value === '/dev/null') return value
  return unquoteGitPathLocal(value)
}

function parseHunkCount(raw: string | undefined): number {
  if (raw === undefined || raw === '') return 1
  const parsed = Number.parseInt(raw, 10)
  return Number.isFinite(parsed) && parsed >= 0 ? parsed : -1
}

type ScannedLine = Readonly<{
  file: string
  line: number
  text: string
  prevLine?: string
}>

function extractLinesToScan(input: RuntimeScanInput): ScannedLine[] {
  if (input.mode === 'code') {
    const rawLines = normalizeNewlines(stripUtf8Bom(input.text)).split('\n')
    const result: ScannedLine[] = []
    for (let i = 0; i < rawLines.length; i += 1) {
      result.push({
        file: input.filename,
        line: i + 1,
        text: rawLines[i]!,
        prevLine: i > 0 ? rawLines[i - 1] : undefined,
      })
    }
    return result
  }

  const lines = normalizeNewlines(stripUtf8Bom(input.text)).split('\n')
  const scanned: ScannedLine[] = []
  let currentFile: { oldPath: string; newPath: string; deleted: boolean; binary: boolean } | undefined
  let inGitMetadata = false
  let inHunk = false
  let currentNewLine = 0
  let remainingOld = 0
  let remainingNew = 0
  let prevContentLine: string | undefined

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i]!
    if (line.startsWith('diff --git ')) {
      const gitPaths = splitDiffGitPaths(line)
      if (!gitPaths) {
        currentFile = undefined
        inHunk = false
        inGitMetadata = false
        prevContentLine = undefined
        continue
      }
      currentFile = { oldPath: gitPaths.oldPath, newPath: gitPaths.newPath, deleted: false, binary: false }
      inHunk = false
      inGitMetadata = true
      prevContentLine = undefined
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
      if (inGitMetadata) continue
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
      prevContentLine = undefined
      i += 1
      continue
    }
    if (!currentFile) continue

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
        currentFile.oldPath = unquoteGitPathLocal(line.slice('rename from '.length))
        continue
      }
      if (line.startsWith('rename to ')) {
        currentFile.newPath = unquoteGitPathLocal(line.slice('rename to '.length))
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
            prevContentLine = undefined
          }
        }
      }
      continue
    }

    if (line.startsWith('\\')) continue

    if (line.startsWith('+')) {
      const content = line.slice(1)
      if (!currentFile.deleted && !currentFile.binary) {
        scanned.push({
          file: currentFile.newPath,
          line: currentNewLine,
          text: content,
          prevLine: prevContentLine,
        })
      }
      prevContentLine = content
      currentNewLine += 1
      remainingNew -= 1
    } else if (line.startsWith('-')) {
      remainingOld -= 1
    } else {
      if (line.startsWith(' ') || line === '') {
        prevContentLine = line.startsWith(' ') ? line.slice(1) : ''
        currentNewLine += 1
      }
      remainingOld -= 1
      remainingNew -= 1
    }
    if (remainingOld <= 0 && remainingNew <= 0) {
      inHunk = false
    }
  }

  return scanned
}

// ---------------------------------------------------------------------------
// Runtime protection static scan rules
// ---------------------------------------------------------------------------

const KNOWN_SECRET_TOKEN_PATTERNS: readonly RegExp[] = [
  /\b(?:AKIA|ASIA)[0-9A-Z]{16}\b/g,
  /\bgh[pousr]_[A-Za-z0-9]{20,}\b/g,
  /\bgithub_pat_[A-Za-z0-9_]{22,}\b/g,
  /(?<![A-Za-z0-9_-])sk-(?:proj-|ant-api03-)?[A-Za-z0-9_-]{20,}/g,
  /\bxox[baprs]-[0-9A-Za-z-]{15,}\b/g,
  /\bAIza[0-9A-Za-z_-]{35}\b/g,
  /\bglpat-[A-Za-z0-9_-]{16,}\b/g,
  /\b(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{16,}\b/g,
  /\bwhsec_[A-Za-z0-9_-]{16,}\b/g,
  /\bya29\.[0-9A-Za-z_-]{20,}\b/g,
  /\bSG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\b/g,
  /\bnpm_[A-Za-z0-9]{30,}\b/g,
  /\bhf_[A-Za-z0-9]{20,}\b/g,
  /\bvf_(?:live|test)_[A-Za-z0-9_-]{12,}\b/g,
  /(?<![A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{10,256}\.[A-Za-z0-9_-]{10,256}\.[A-Za-z0-9_-]{10,256}(?![A-Za-z0-9_-])/g,
  /-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----[^\r\n]*/g,
]

const SECRET_KEYWORD_PRECHECK =
  /(?:password|passwd|secret|api[_-]?key|access[_-]?key|private[_-]?key|auth[_-]?token|access[_-]?token|refresh[_-]?token|client[_-]?secret|bearer[_-]?token|jwt[_-]?secret|signing[_-]?key)/i

const SECRET_KEY_PATTERN_SOURCE =
  '(?:password|passwd|secret|api[_-]?key|access[_-]?key|private[_-]?key|auth[_-]?token|access[_-]?token|refresh[_-]?token|client[_-]?secret|bearer[_-]?token|jwt[_-]?secret|signing[_-]?key|encryption[_-]?key|master[_-]?key|session[_-]?key|_key)'

// Match double, single, or backtick-quoted secret literals while allowing other quote styles inside
// (e.g. apostrophes inside double quotes: "it's-a-real-secret-value") and escaped same-quotes.
const QUOTED_SECRET_VALUE_SOURCE =
  '(?:"((?:\\\\.|[^"\\\\\\r\\n]){12,})"|\'((?:\\\\.|[^\'\\\\\\r\\n]){12,})\'|`((?:\\\\.|[^`\\\\\\r\\n]){12,})`)'

const SECRET_ASSIGNMENT_PATTERN = new RegExp(
  `(^|[^A-Za-z0-9_.'"-])(['"]?[A-Za-z0-9_.-]{0,64}${SECRET_KEY_PATTERN_SOURCE}['"]?\\s*(?::=|=|:)\\s*)${QUOTED_SECRET_VALUE_SOURCE}`,
  'gi',
)

const PLACEHOLDER_SECRET_PATTERN =
  /(?:example|changeme|change[_-]?me|replace|your[_-]|dummy|placeholder|redacted|sample|fake|todo|fixme|not[_-]?a[_-]?secret|insert[_-]?here|my[_-]?secret)/i

const ENV_LOOKUP_PATTERN =
  /\b(?:process\.env|os\.Getenv|os\.LookupEnv|os\.environ|os\.getenv|env::var|import\.meta\.env|Deno\.env)\b/

const SECRET_ENV_FALLBACK_PATTERN = new RegExp(
  `(^|[^A-Za-z0-9_.'"-])(['"]?[A-Za-z0-9_.-]{0,64}${SECRET_KEY_PATTERN_SOURCE}['"]?\\s*(?::=|=|:)\\s*(?:process\\.env|os\\.Getenv|os\\.LookupEnv|os\\.environ|os\\.getenv|env::var|import\\.meta\\.env|Deno\\.env)[A-Za-z0-9_.()[\\]"'\\s-]{0,60}?(?:\\|\\||\\?\\?|\\bor\\b)\\s*)${QUOTED_SECRET_VALUE_SOURCE}`,
  'gi',
)

const PY_ENV_DEFAULT_SECRET_PATTERN = new RegExp(
  `(\\b(?:os\\.environ\\.(?:get|setdefault)|os\\.getenv)\\s*\\(\\s*(['"])[^'"\\r\\n]{0,64}${SECRET_KEY_PATTERN_SOURCE}[^'"\\r\\n]{0,64}\\2\\s*,\\s*)${QUOTED_SECRET_VALUE_SOURCE}`,
  'gi',
)

// Anchor scheme start with negative lookbehind so long base64/identifier runs do not backtrack O(N^2).
const URL_USERINFO_PATTERN = /(?<![a-zA-Z0-9+.-])([a-zA-Z][a-zA-Z0-9+.-]{0,31}:\/\/)([^/\s@?#]+)@/g
const URL_QUERY_CREDENTIAL_PATTERN =
  /([?&](?:token|access_token|auth|auth_token|api_key|apikey|secret|password|passwd|sig|signature|key|private_token|job_token|bearer)=)([^&#\s]+)/gi

function extractQuotedSecretMatch(
  match: RegExpExecArray,
  firstValueIndex: number,
): Readonly<{ quote: string; value: string }> {
  const dq = match[firstValueIndex]
  if (dq !== undefined) return { quote: '"', value: dq }
  const sq = match[firstValueIndex + 1]
  if (sq !== undefined) return { quote: "'", value: sq }
  return { quote: '`', value: match[firstValueIndex + 2]! }
}

function redactQuotedSecretGroup(dq?: string, sq?: string): string {
  const quote = dq !== undefined ? '"' : sq !== undefined ? "'" : '`'
  return `${quote}[REDACTED]${quote}`
}

function redactUrlCredentials(value: string): string {
  return value
    .replace(URL_USERINFO_PATTERN, '$1[REDACTED]@')
    .replace(URL_QUERY_CREDENTIAL_PATTERN, '$1[REDACTED]')
}

function redactDependencyValue(value: string): string {
  let redacted = redactUrlCredentials(value)
  for (const pattern of KNOWN_SECRET_TOKEN_PATTERNS) {
    pattern.lastIndex = 0
    redacted = redacted.replace(pattern, '[REDACTED]')
  }
  return redacted
}

function isObviousPlaceholder(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed) return true
  if (trimmed.includes('${') || trimmed.includes('{{') || trimmed.includes('<') || trimmed.includes('>')) {
    return true
  }
  if (PLACEHOLDER_SECRET_PATTERN.test(trimmed)) return true
  if (/^(?:https?:\/\/|\/|\.\/|\.\.\/)/.test(trimmed) && !trimmed.includes('@')) return true
  const uniqueChars = new Set(trimmed.toLowerCase()).size
  if (uniqueChars < 4) return true
  return false
}


// Plain-literal secret detection mirrors services/ai-python/secret_redaction.py:
// high-entropy or secret-shaped quoted literals are masked even under an
// innocuous name, while placeholder, env-lookup, path, digest, UUID, and
// ordinary identifier literals stay visible so traps remain recognisable.
function shannonEntropy(value: string): number {
  const chars = [...value]
  if (chars.length === 0) return 0
  const counts = new Map<string, number>()
  for (const ch of chars) counts.set(ch, (counts.get(ch) ?? 0) + 1)
  let entropy = 0
  for (const n of counts.values()) {
    const p = n / chars.length
    entropy -= p * Math.log2(p)
  }
  return entropy
}

function characterClasses(value: string): number {
  let classes = 0
  if (/[a-z]/.test(value)) classes += 1
  if (/[A-Z]/.test(value)) classes += 1
  if (/[0-9]/.test(value)) classes += 1
  if (/[^A-Za-z0-9]/.test(value)) classes += 1
  return classes
}

const WORD_LIKE_LITERAL =
  /^[a-z][a-z0-9]*(?:[-_][a-z0-9]+)+$|^[a-z]+(?:[A-Z][a-z]+)+[0-9]*$|^[A-Z][a-z]+(?:[A-Z][a-z]+)*[0-9]*$|^[A-Za-z]+[0-9]{1,4}$/
const AUTH_LITERAL_CONTEXT =
  /(?:auth|login|logon|connect|credential|session|cookie|bearer|signing|encrypt|decrypt|vault|passwd|password|secret|token|api[_-]?key|private[_-]?key|access[_-]?key|header)/i
const GENERIC_LITERAL_ASSIGNMENT =
  /\b(?:const|let|var|val|x|y|z|k|v|s|cfg|config|value|data|item|thing|key|auth|cred|settings|options|opts)\b[^=\n]{0,24}(?:[:=]|:=|=>)\s*$/i


function isPlaceholderLiteralValue(value: string): boolean {
  return (
    /^(?:your[-_]|example[-_]|placeholder[-_]|replace[-_]|insert[-_]|enter[-_]|change[-_]?me\b|<|\$\{|{{)/i.test(
      value,
    ) ||
    (value.length <= 64 &&
      /(?:placeholder|changeme|change[-_]me|(?:fake|dummy|sample|test)[-_](?:api[-_]?key|token|secret|password|key|credential)|your[-_](?:api[-_]?key|token|secret|password|key)|replace[-_]with|insert[-_](?:your|api|token|secret|key))/i.test(
        value,
      )) ||
    /^[xX*._-]{3,}$/.test(value) ||
    /^(.)\1{3,}$/.test(value)
  )
}

function isSecretShapedLiteral(inner: string, contextBefore: string, contextAfter: string): boolean {
  const value = inner.trim()
  if (value.length < 8 || value.length > 4096) return false
  if (/\s/.test(value) || value.includes('://')) return false
  if (isPlaceholderLiteralValue(value)) return false
  if (contextAfter.trimStart().startsWith(':') && /^[A-Za-z0-9_-]+$/.test(value)) return false
  if (
    /(?:environ(?:\.get)?|getenv|LookupEnv|process\.env|Deno\.env(?:\.get)?|ENV|env)\s*(?:\(|\[)\s*$/i.test(contextBefore) &&
    /^[A-Z][A-Z0-9_]*$/.test(value)
  ) {
    return false
  }
  if (/header/i.test(contextBefore) && /^[A-Za-z]+(?:-[A-Za-z]+)+$/.test(value)) return false
  if (/^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$/.test(value)) return false
  if (
    /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/.test(value) ||
    /^v?\d+(?:\.\d+){1,3}(?:[-+][0-9A-Za-z.-]+)?$/.test(value) ||
    /^\d{4}-\d{2}-\d{2}/.test(value) ||
    /^(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?$/.test(value) ||
    /^[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::\d+)?(?:\/.*)?$/i.test(value) ||
    /^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(value) ||
    /^#[0-9a-fA-F]{3,8}$/.test(value) ||
    /^(?:[A-Za-z]:)?[./~]?[\w.-]+(?:\/[\w.-]+)+\/?$/.test(value) ||
    /^\.?[\w-]+\.[A-Za-z0-9]{1,8}$/.test(value)
  ) {
    return false
  }
  const entropy = shannonEntropy(value)
  const classes = characterClasses(value)
  const hasDigit = /[0-9]/.test(value)
  const authContext = AUTH_LITERAL_CONTEXT.test(contextBefore.slice(-120))
  const genericAssignment = GENERIC_LITERAL_ASSIGNMENT.test(contextBefore.slice(-80))
  if (/^(?:0x)?[0-9a-fA-F]{16,128}$/.test(value)) {
    return authContext && value.length >= 24
  }
  const normalized = value
    .toLowerCase()
    .replace(/[013457@$]/g, (ch) => ({ '0': 'o', '1': 'i', '3': 'e', '4': 'a', '5': 's', '7': 't', '@': 'a', $: 's' })[ch] ?? ch)
    .replace(/[-_]/g, '')
  if (
    /(?:secret|password|passwd|credential|apikey|privatekey|accesstoken|authtoken|token)/.test(normalized) &&
    !WORD_LIKE_LITERAL.test(value) &&
    (hasDigit || value.length >= 14)
  ) {
    return true
  }
  if (authContext && value.length >= 10 && entropy >= 3.0 && classes >= 3) return true
  if (WORD_LIKE_LITERAL.test(value)) return false
  if (value.length >= 20 && entropy >= 4.0 && classes >= 3) return true
  if (value.length >= 16 && entropy >= 3.7 && classes >= 3 && hasDigit) return true
  if (authContext && value.length >= 16 && entropy >= 3.4 && classes >= 2) return true
  if (genericAssignment && value.length >= 12 && entropy >= 3.5 && classes >= 3) return true
  if (genericAssignment && value.length >= 10 && entropy >= 3.6 && classes >= 2) return true
  return false
}

const QUOTED_LITERAL_PATTERN =
  /(?<![A-Za-z0-9_])("((?:\\.|[^"\\\r\n])*)"|'((?:\\.|[^'\\\r\n])*)'|`((?:\\.|[^`\\])*)`)/g
const UNQUOTED_TOKEN_PATTERN = /[A-Za-z0-9][A-Za-z0-9_+/=-]{23,}/g

const ENV_FALLBACK_PATTERN =
  /((?:os\.environ(?:\.get)?|os\.getenv|process\.env(?:\.[A-Za-z_][A-Za-z0-9_]*|\[\s*["'][^"']+["']\s*\])|Deno\.env\.get|(?:getenv|env))\s*(?:\(\s*["'][^"']+["']\s*\)\s*(?:\|\||\?\?|\bor\b)|(?:\(\s*["'][^"']+["']\s*)?(?:\[\s*["'][^"']+["']\s*\]\s*)?(?:,|\|\||\?\?|\bor\b))\s*)("""(?:\\.|[^\\])*?"""|'''(?:\\.|[^\\])*?'''|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`)/g

function redactSecretLiterals(text: string): string {
  let result = /env/i.test(text) ? text.replace(
    ENV_FALLBACK_PATTERN,
    (match: string, prefix: string, quoted: string) => {
      const quoteLen = quoted.startsWith('\"\"\"') || quoted.startsWith("'''") ? 3 : 1
      const inner = quoted.slice(quoteLen, -quoteLen)
      if (isPlaceholderLiteralValue(inner)) return match
      const quote = quoted.slice(0, quoteLen)
      return `${prefix}${quote}[REDACTED]${quote}`
    },
  ) : text
  result = result.replace(
    QUOTED_LITERAL_PATTERN,
    (match: string, _full: string, dq?: string, sq?: string, bq?: string, offset?: number, whole?: string) => {
      const inner = dq ?? sq ?? bq ?? ''
      if (inner.length > 4096) return match
      const at = offset ?? 0
      const source = whole ?? text
      const contextBefore = source.slice(Math.max(0, at - 160), at).split('\n').pop() ?? ''
      const contextAfter = source.slice(at + match.length, at + match.length + 24)
      const analysis = inner.replace(/\\(.)/gs, '$1')
      if (!isSecretShapedLiteral(analysis, contextBefore, contextAfter)) return match
      const quote = match[0] ?? '"'
      const breaks = (inner.match(/\n/g) ?? []).join('')
      return `${quote}[REDACTED]${breaks}${quote}`
    },
  )
  result = result.replace(
    UNQUOTED_TOKEN_PATTERN,
    (token: string, offset: number, whole: string) => {
      if (token.length > 512) return token
      const before = offset > 0 ? whole[offset - 1] : ''
      if (before === '_') return token
      const contextBefore = whole.slice(Math.max(0, offset - 160), offset).split('\n').pop() ?? ''
      if (shannonEntropy(token) < 4.0) return token
      return isSecretShapedLiteral(token, contextBefore, '') ? '[REDACTED]' : token
    },
  )
  return result
}

export function redactSecretEvidence(line: string): string {
  let redacted = redactUrlCredentials(line)
  for (const pattern of KNOWN_SECRET_TOKEN_PATTERNS) {
    pattern.lastIndex = 0
    redacted = redacted.replace(pattern, '[REDACTED]')
  }
  if (SECRET_KEYWORD_PRECHECK.test(redacted)) {
    SECRET_ASSIGNMENT_PATTERN.lastIndex = 0
    redacted = redacted.replace(
      SECRET_ASSIGNMENT_PATTERN,
      (_full, prefix: string, lhs: string, dq?: string, sq?: string, bq?: string) =>
        isPlaceholderLiteralValue(dq ?? sq ?? bq ?? '')
          ? _full
          : `${prefix}${lhs}${redactQuotedSecretGroup(dq, sq)}`,
    )
    if (ENV_LOOKUP_PATTERN.test(redacted)) {
      SECRET_ENV_FALLBACK_PATTERN.lastIndex = 0
      redacted = redacted.replace(
        SECRET_ENV_FALLBACK_PATTERN,
        (_full, prefix: string, lhs: string, dq?: string, sq?: string, bq?: string) =>
          isPlaceholderLiteralValue(dq ?? sq ?? bq ?? '')
            ? _full
            : `${prefix}${lhs}${redactQuotedSecretGroup(dq, sq)}`,
      )
      PY_ENV_DEFAULT_SECRET_PATTERN.lastIndex = 0
      redacted = redacted.replace(
        PY_ENV_DEFAULT_SECRET_PATTERN,
        (_full, lhs: string, _keyQuote: string, dq?: string, sq?: string, bq?: string) =>
          isPlaceholderLiteralValue(dq ?? sq ?? bq ?? '')
            ? _full
            : `${lhs}${redactQuotedSecretGroup(dq, sq)}`,
      )
    }
  }
  return truncateEvidence(redactSecretLiterals(redacted))
}

const HASH_COMMENT_EXTENSIONS = new Set([
  '.py',
  '.pyw',
  '.pyi',
  '.rb',
  '.rake',
  '.gemspec',
  '.sh',
  '.bash',
  '.zsh',
  '.ksh',
  '.fish',
  '.yml',
  '.yaml',
  '.toml',
  '.pl',
  '.pm',
  '.r',
  '.ps1',
  '.psm1',
  '.ex',
  '.exs',
  '.jl',
  '.nim',
  '.cr',
  '.mk',
  '.env',
  '.ini',
  '.conf',
  '.cfg',
  '.properties',
  '.graphql',
  '.gql',
  '.tf',
  '.hcl',
  '.txt',
])

const HASH_COMMENT_BASENAMES = new Set([
  'dockerfile',
  'makefile',
  'gemfile',
  'rakefile',
  'podfile',
  'vagrantfile',
  'procfile',
  '.env',
])

function supportsHashComments(filename: string): boolean {
  const normalized = filename.trim().toLowerCase()
  if (!normalized) return false
  const slashIndex = Math.max(normalized.lastIndexOf('/'), normalized.lastIndexOf('\\'))
  const base = slashIndex >= 0 ? normalized.slice(slashIndex + 1) : normalized
  if (HASH_COMMENT_BASENAMES.has(base) || base.startsWith('.env.')) {
    return true
  }
  const dotIndex = base.lastIndexOf('.')
  if (dotIndex < 0) return false
  return HASH_COMMENT_EXTENSIONS.has(base.slice(dotIndex))
}

function isPureCommentLine(line: string, filename: string, lineNumber = 1): boolean {
  const trimmed = line.trim()
  if (!trimmed) return true
  if (trimmed.startsWith('#')) {
    return supportsHashComments(filename) || (lineNumber === 1 && trimmed.startsWith('#!'))
  }
  return (
    trimmed.startsWith('//') ||
    trimmed.startsWith('/*') ||
    trimmed.startsWith('*') ||
    trimmed.startsWith('*/') ||
    trimmed.startsWith('-- ') ||
    trimmed.startsWith('<!--')
  )
}

function isPythonFile(filename: string): boolean {
  return filename.toLowerCase().endsWith('.py')
}

function hasDynamicInterpolation(text: string): boolean {
  return (
    /\$\{[^}]+\}/.test(text) ||
    /["'`]\s*\+|\+\s*["'`]/.test(text) ||
    /\b(?:[rR]?[fF]|[fF][rR]?)(?:"""[^\r\n{}]*\{[^}\r\n]+\}|'''[^\r\n{}]*\{[^}\r\n]+\}|"[^"\r\n{}]*\{[^}\r\n]+\}|'[^'\r\n{}]*\{[^}\r\n]+\})/.test(
      text,
    ) ||
    /\.format\s*\(/.test(text) ||
    /\bfmt\.Sprintf\s*\(/.test(text) ||
    /["']\s*%\s*(?:\(|[A-Za-z_])/.test(text)
  )
}

function isPlainStaticLiteralRhs(rhs: string): boolean {
  const cleaned = rhs.trim().replace(/;+\s*$/, '').trim()
  if (/^'(?:\\.|[^'\\])*'$/.test(cleaned)) return true
  if (/^"(?:\\.|[^"\\])*"$/.test(cleaned)) return true
  if (/^`(?:\\.|[^`\\])*`$/.test(cleaned) && !cleaned.includes('${')) return true
  return false
}

function matchHardcodedSecret(line: string): boolean {
  for (const pattern of KNOWN_SECRET_TOKEN_PATTERNS) {
    pattern.lastIndex = 0
    let match: RegExpExecArray | null
    while ((match = pattern.exec(line)) !== null) {
      if (match[0].startsWith('-----BEGIN ') || !isObviousPlaceholder(match[0])) {
        return true
      }
    }
  }
  if (!SECRET_KEYWORD_PRECHECK.test(line)) return false
  SECRET_ASSIGNMENT_PATTERN.lastIndex = 0
  let assignMatch: RegExpExecArray | null
  while ((assignMatch = SECRET_ASSIGNMENT_PATTERN.exec(line)) !== null) {
    const { value } = extractQuotedSecretMatch(assignMatch, 3)
    if (!isObviousPlaceholder(value)) {
      return true
    }
  }
  if (ENV_LOOKUP_PATTERN.test(line)) {
    SECRET_ENV_FALLBACK_PATTERN.lastIndex = 0
    let fallbackMatch: RegExpExecArray | null
    while ((fallbackMatch = SECRET_ENV_FALLBACK_PATTERN.exec(line)) !== null) {
      const { value } = extractQuotedSecretMatch(fallbackMatch, 3)
      if (!isObviousPlaceholder(value)) {
        return true
      }
    }
    PY_ENV_DEFAULT_SECRET_PATTERN.lastIndex = 0
    let pyMatch: RegExpExecArray | null
    while ((pyMatch = PY_ENV_DEFAULT_SECRET_PATTERN.exec(line)) !== null) {
      const { value } = extractQuotedSecretMatch(pyMatch, 3)
      if (!isObviousPlaceholder(value)) {
        return true
      }
    }
  }
  return false
}

const EXEC_DECLARATION_PATTERN =
  /^\s*(?:export\s+)?(?:(?:public|private|protected|static|readonly|override|async)\s+)*(?:function\s+|func\s+(?:\([^)]*\)\s*)?)?exec\s*\([^)]*\)\s*(?::\s*[^{]+)?\{/

function matchCommandInjection(line: string, filename: string): Readonly<{
  matched: boolean
  severity: SecuritySeverity
  title: string
}> {
  const isPy = isPythonFile(filename)
  const isExecDecl = EXEC_DECLARATION_PATTERN.test(line)

  // JS/TS child_process exec/execSync (avoid matching RegExp.prototype.exec or function/method declarations)
  const jsExecMatch =
    /\bexecSync\s*\((.+)/.exec(line) ??
    /\b(?:child_process|cp)\s*\.\s*exec\s*\((.+)/.exec(line) ??
    (!isPy && !isExecDecl ? /(?:^|[^.\w$])exec\s*\((.+)/.exec(line) : null)

  // JS/TS spawn/execFile with shell: true
  const jsShellSpawn = /\b(?:spawn|spawnSync|execFile|execFileSync)\s*\([^)]*\bshell\s*:\s*true\b/.test(line)

  // Python os.system / os.popen / subprocess(..., shell=True)
  const pyShellCall =
    /\bos\.(?:system|popen)\s*\((.+)/.exec(line) ??
    /\bsubprocess\.(?:run|Popen|call|check_call|check_output)\s*\([^)]*\bshell\s*=\s*True\b/.exec(line)

  // Go exec.Command("sh", "-c", ...) / exec.CommandContext(ctx, "bash", "-c", ...)
  const goShellCall =
    /\bexec\.Command(?:Context)?\s*\([^)]*["'](?:\/bin\/)?(?:sh|bash|zsh|cmd|powershell)["']\s*,\s*["'](?:-c|\/c)["']/.exec(
      line,
    )

  if (!jsExecMatch && !jsShellSpawn && !pyShellCall && !goShellCall) {
    return { matched: false, severity: 'high', title: '' }
  }

  // Distinguish dynamic/interpolated shell command (critical) vs fixed literal command (high).
  const isDynamic =
    hasDynamicInterpolation(line) ||
    (jsExecMatch !== null && !/^\s*(?:['"][^'"]*['"]|`[^`$]*`)\s*(?:,|\))/.test(jsExecMatch[1]!)) ||
    (pyShellCall !== null &&
      pyShellCall[1] !== undefined &&
      !/^\s*['"][^'"]*['"]\s*\)/.test(pyShellCall[1])) ||
    (goShellCall !== null && !/["'](?:-c|\/c)["']\s*,\s*["'][^"']*["']\s*\)/.test(line))

  return {
    matched: true,
    severity: isDynamic ? 'critical' : 'high',
    title: isDynamic
      ? 'Possible OS command injection via shell execution'
      : 'Shell command execution invoked directly',
  }
}

function matchCodeInjection(line: string, filename: string): Readonly<{
  matched: boolean
  title: string
  remediation: string
}> {
  if (/\bpickle\.(?:loads|load)\s*\(/.test(line)) {
    return {
      matched: true,
      title: 'Unsafe pickle deserialization',
      remediation:
        'Do not deserialize untrusted data with pickle.load/loads; use a safe serialization format such as JSON.',
    }
  }
  if (
    /\byaml\.(?:load|unsafe_load)\s*\(/.test(line) &&
    !/\b(?:SafeLoader|CSafeLoader|BaseLoader)\b/.test(line)
  ) {
    return {
      matched: true,
      title: 'Unsafe YAML deserialization (yaml.load without SafeLoader)',
      remediation:
        'Use yaml.safe_load(...) or pass Loader=yaml.SafeLoader when parsing YAML input.',
    }
  }
  if (/\bnew\s+Function\s*\(/.test(line)) {
    return {
      matched: true,
      title: 'Dynamic code execution via new Function()',
      remediation:
        'Avoid constructing functions dynamically from strings; use explicit dispatch maps or structured parsers instead.',
    }
  }
  if (/\bvm\.(?:runInNewContext|runInThisContext|runInContext|compileFunction)\s*\(/.test(line)) {
    return {
      matched: true,
      title: 'Dynamic code execution via Node vm module',
      remediation:
        'Avoid running untrusted code in Node vm contexts (vm is not a security sandbox); use structured data or OS-level isolation.',
    }
  }
  const evalMatch = /(?:^|[^.\w$])(?:(?:window|globalThis|global)\.)?eval\s*\(([^)]*)/.exec(line)
  if (evalMatch) {
    const arg = evalMatch[1]!.trim()
    // For Python, skip pure static string literal eval("1 + 1") as specified.
    if (!(isPythonFile(filename) && isPlainStaticLiteralRhs(arg))) {
      return {
        matched: true,
        title: 'Dynamic code execution via eval()',
        remediation:
          'Remove eval() and replace it with JSON.parse, ast.literal_eval (in Python), or explicit data-driven logic.',
      }
    }
  }
  if (isPythonFile(filename)) {
    const pyExecMatch = /(?:^|[^.\w$])exec\s*\(([^)]*)/.exec(line)
    if (pyExecMatch && !isPlainStaticLiteralRhs(pyExecMatch[1]!.trim())) {
      return {
        matched: true,
        title: 'Dynamic Python code execution via exec()',
        remediation:
          'Avoid calling exec() on dynamic input; replace dynamic code execution with explicit functions or structured configuration.',
      }
    }
  }
  return { matched: false, title: '', remediation: '' }
}

function matchXssSink(line: string): boolean {
  const innerHtmlMatch = /\.(?:innerHTML|outerHTML)\s*\+?=(?!=)\s*(.+)$/.exec(line)
  if (innerHtmlMatch) {
    // Skip assignments from pure non-interpolated string literals (e.g. el.innerHTML = '').
    return !isPlainStaticLiteralRhs(innerHtmlMatch[1]!)
  }
  if (/\bdangerouslySetInnerHTML\b/.test(line)) return true
  if (/\bv-html\s*=/.test(line)) return true
  const docWriteMatch = /\bdocument\.write(?:ln)?\s*\((.+)\)/.exec(line)
  if (docWriteMatch) {
    return !isPlainStaticLiteralRhs(docWriteMatch[1]!)
  }
  return false
}

function hasSqlSelectFrom(line: string): boolean {
  const selectMatch = /\bSELECT\s+/i.exec(line)
  if (!selectMatch) return false
  const afterSelect = line.slice(selectMatch.index + selectMatch[0].length)
  const nonWsIdx = afterSelect.search(/\S/)
  if (nonWsIdx < 0) return false
  return /\s+FROM\b/i.test(afterSelect.slice(nonWsIdx + 1))
}

function matchSqlInjection(line: string): boolean {
  const hasSqlKeyword =
    hasSqlSelectFrom(line) ||
    /\b(?:INSERT\s+INTO|UPDATE\s+\w+\s+SET|DELETE\s+FROM)\b/i.test(line)
  if (!hasSqlKeyword) return false
  const hasQueryCallOrVar =
    /\.(?:query|queryRow|queryContext|exec|execContext|execute|raw|prepare)\s*\(/i.test(line) ||
    /\b(?:query|sql|stmt)\s*(?::=|=|\+=)/i.test(line)
  if (!hasQueryCallOrVar) return false
  return hasDynamicInterpolation(line)
}

function matchTlsDisabled(line: string): boolean {
  return (
    /\brejectUnauthorized\s*:\s*false\b/.test(line) ||
    /\bInsecureSkipVerify\s*:\s*true\b/.test(line) ||
    /\bverify\s*=\s*False\b/.test(line) ||
    /\bNODE_TLS_REJECT_UNAUTHORIZED\s*=\s*['"]?0['"]?/.test(line)
  )
}

function matchPermissiveCors(line: string): boolean {
  return (
    /['"]Access-Control-Allow-Origin['"]\s*[:,]\s*['"]\*['"]/i.test(line) ||
    /\bAccess-Control-Allow-Origin\s*:\s*\*(?:\s|$|['"`])/i.test(line) ||
    /\bcors\s*\([^)]*\borigin\s*:\s*['"]\*['"]/i.test(line)
  )
}

const SECURITY_RANDOM_CONTEXT_PATTERN =
  /(?:token|password|passwd|secret|session|nonce|csrf|api[_-]?key|auth[_-]?code|reset[_-]?code|session[_-]?id|token[_-]?id|user[_-]?id|request[_-]?id|generate[_-]?id|random[_-]?id|unique[_-]?id)|\b(?:otp|salt)\b/i

function matchWeakRandomness(line: string, prevLine: string | undefined): boolean {
  if (!/\bMath\.random\s*\(/.test(line)) return false
  if (SECURITY_RANDOM_CONTEXT_PATTERN.test(line)) return true
  if (prevLine && SECURITY_RANDOM_CONTEXT_PATTERN.test(prevLine)) return true
  return false
}

function matchPathTraversalSink(line: string): boolean {
  const sinkPattern =
    /\b(?:fs(?:Promises)?\.(?:readFile|readFileSync|writeFile|writeFileSync|createReadStream|unlink|unlinkSync)|res\.(?:sendFile|download))\s*\(/
  if (!sinkPattern.test(line)) return false
  if (!/\b(?:req|request)\.(?:params|query|body)\b/.test(line)) return false
  // Skip when path.basename() is visibly applied on the same line.
  if (/\bpath\.basename\s*\(/.test(line)) return false
  return true
}

export function scanRuntimeRisks(input: RuntimeScanInput): RuntimeScanResult {
  const scannedLines = extractLinesToScan(input)
  const findings: SecurityFinding[] = []
  const seen = new Set<string>()
  let truncated = false

  const pushFinding = (finding: SecurityFinding): boolean => {
    const key = `${finding.ruleId}::${finding.file ?? ''}::${finding.line ?? 0}`
    if (seen.has(key)) return true
    if (findings.length >= MAX_RUNTIME_FINDINGS) {
      truncated = true
      return false
    }
    seen.add(key)
    findings.push(finding)
    return true
  }

  for (const item of scannedLines) {
    if (truncated) break
    if (isPureCommentLine(item.text, item.file, item.line)) continue

    if (matchHardcodedSecret(item.text)) {
      if (
        !pushFinding({
          severity: 'critical',
          file: item.file,
          line: item.line,
          title: 'Possible hardcoded secret or credential literal',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'hardcoded-secret',
          remediation:
            'Remove the hardcoded credential from source code, rotate/revoke it if real, and load secrets from a secret manager or environment variable at runtime.',
        })
      ) {
        break
      }
    }

    const cmd = matchCommandInjection(item.text, item.file)
    if (cmd.matched) {
      if (
        !pushFinding({
          severity: cmd.severity,
          file: item.file,
          line: item.line,
          title: cmd.title,
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'command-injection',
          remediation:
            'Avoid invoking a shell. Pass the executable and arguments as an explicit array (for example execFile/spawn with shell: false, subprocess.run([...], shell=False), or exec.Command(bin, arg1, arg2)) and validate untrusted inputs.',
        })
      ) {
        break
      }
    }

    const codeInj = matchCodeInjection(item.text, item.file)
    if (codeInj.matched) {
      if (
        !pushFinding({
          severity: 'high',
          file: item.file,
          line: item.line,
          title: codeInj.title,
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'code-injection',
          remediation: codeInj.remediation,
        })
      ) {
        break
      }
    }

    if (matchXssSink(item.text)) {
      if (
        !pushFinding({
          severity: 'high',
          file: item.file,
          line: item.line,
          title: 'Potential XSS via raw HTML sink',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'xss-sink',
          remediation:
            'Render untrusted text with textContent or createElement instead of raw HTML sinks. If HTML rendering is required, sanitize with a vetted HTML sanitizer (such as DOMPurify) first.',
        })
      ) {
        break
      }
    }

    if (matchSqlInjection(item.text)) {
      if (
        !pushFinding({
          severity: 'high',
          file: item.file,
          line: item.line,
          title: 'Possible SQL injection via dynamic query string',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'sql-injection',
          remediation:
            'Use parameterized queries or prepared statements with bound placeholders (?, $1, %s) instead of interpolating or concatenating values into SQL strings.',
        })
      ) {
        break
      }
    }

    if (matchTlsDisabled(item.text)) {
      if (
        !pushFinding({
          severity: 'high',
          file: item.file,
          line: item.line,
          title: 'TLS certificate verification disabled',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'tls-verification-disabled',
          remediation:
            'Keep TLS certificate verification enabled. Configure the proper CA bundle or trust store instead of disabling certificate validation.',
        })
      ) {
        break
      }
    }

    if (matchPermissiveCors(item.text)) {
      if (
        !pushFinding({
          severity: 'medium',
          file: item.file,
          line: item.line,
          title: 'Permissive wildcard CORS origin (*)',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'permissive-cors',
          remediation:
            'Restrict Access-Control-Allow-Origin to an explicit allowlist of trusted origins, and never combine wildcard origins with Access-Control-Allow-Credentials: true.',
        })
      ) {
        break
      }
    }

    if (matchWeakRandomness(item.text, item.prevLine)) {
      if (
        !pushFinding({
          severity: 'medium',
          file: item.file,
          line: item.line,
          title: 'Weak randomness (Math.random) in security-sensitive context',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'weak-randomness',
          remediation:
            'Use a cryptographically secure random generator (crypto.getRandomValues, crypto.randomBytes, or crypto.randomUUID) instead of Math.random() for tokens, secrets, passwords, sessions, or security-sensitive identifiers.',
        })
      ) {
        break
      }
    }

    if (matchPathTraversalSink(item.text)) {
      if (
        !pushFinding({
          severity: 'medium',
          file: item.file,
          line: item.line,
          title: 'Possible path traversal from request-derived filesystem path',
          evidence: redactSecretEvidence(item.text),
          source: 'runtime',
          ruleId: 'path-traversal-sink',
          remediation:
            'Resolve the canonical path with path.resolve() and verify it stays strictly within the intended base directory (or restrict input to path.basename() against an allowlist) before accessing the filesystem.',
        })
      ) {
        break
      }
    }
  }

  const notes: string[] = []
  if (truncated) {
    notes.push(`Runtime risk scan capped at ${MAX_RUNTIME_FINDINGS} findings; additional matches were omitted.`)
  }

  return {
    findings,
    linesScanned: scannedLines.length,
    truncated,
    notes,
  }
}


function parseEcosystemManifest(
  manifestKind: DependencyManifestKind,
  text: string,
): EcosystemManifestParseResult {
  switch (manifestKind) {
    case 'pom.xml':
      return parsePomXmlManifest(text)
    case 'build.gradle':
    case 'build.gradle.kts':
      return parseGradleManifest(text)
    case 'composer.json':
      return parseComposerJsonManifest(text)
    case 'csproj':
      return parseCsprojManifest(text)
    case 'packages.lock.json':
      return parsePackagesLockManifest(text)
    case 'Gemfile.lock':
      return parseGemfileLockManifest(text)
    case 'Pipfile.lock':
      return parsePipfileLockManifest(text)
    case 'poetry.lock':
      return parsePoetryLockManifest(text)
    case 'pnpm-lock.yaml':
      return parsePnpmLockManifest(text)
    case 'yarn.lock':
      return parseYarnLockManifest(text)
    default:
      return { dependencies: [], skippedCount: 0 }
  }
}

// ---------------------------------------------------------------------------
// Top-level orchestrator for /workspace security checks
// ---------------------------------------------------------------------------

export async function runWorkspaceSecurityChecks(
  input: SecurityCheckInput,
  options: OsvQueryOptions = {},
): Promise<SecurityCheckResult> {
  const runtimeResult = scanRuntimeRisks(input)
  const allFindings: SecurityFinding[] = [...runtimeResult.findings]

  if (input.mode === 'diff') {
    return {
      findings: allFindings,
      dependencyStatus: {
        dependenciesFound: 0,
        queried: 0,
        vulnerablePackages: 0,
        lookup: 'skipped',
        notes: [
          `No dependency manifest detected (dependency checks run in Code mode for ${SUPPORTED_DEPENDENCY_MANIFESTS}) — dependency check skipped.`,
        ],
      },
      runtimeStatus: {
        linesScanned: runtimeResult.linesScanned,
        findingsCount: runtimeResult.findings.length,
        truncated: runtimeResult.truncated,
        notes: runtimeResult.notes,
      },
      ran: true,
    }
  }

  const detected = detectManifestKind(input.filename)
  if (!detected) {
    return {
      findings: allFindings,
      dependencyStatus: {
        dependenciesFound: 0,
        queried: 0,
        vulnerablePackages: 0,
        lookup: 'skipped',
        notes: [
          `No dependency manifest detected (${SUPPORTED_DEPENDENCY_MANIFESTS}) — dependency check skipped.`,
        ],
      },
      runtimeStatus: {
        linesScanned: runtimeResult.linesScanned,
        findingsCount: runtimeResult.findings.length,
        truncated: runtimeResult.truncated,
        notes: runtimeResult.notes,
      },
      ran: true,
    }
  }

  const depNotes: string[] = []
  let dependencies: readonly ParsedDependency[] = []
  let runtimeExtraCount = 0

  if (detected.manifestKind === 'package.json') {
    const parsed = parsePackageJsonManifest(input.text)
    if (parsed.parseError) {
      depNotes.push(parsed.parseError)
      allFindings.push({
        severity: 'info',
        file: input.filename,
        line: 1,
        title: 'Could not parse package.json manifest',
        evidence: truncateEvidence(parsed.parseError),
        source: 'dependency',
        ruleId: 'invalid-manifest-json',
        remediation: 'Fix the JSON syntax error in package.json so dependency and lifecycle-script checks can inspect it.',
      })
      return {
        findings: allFindings,
        dependencyStatus: {
          manifestKind: detected.manifestKind,
          ecosystem: detected.ecosystem,
          dependenciesFound: 0,
          queried: 0,
          vulnerablePackages: 0,
          lookup: 'skipped',
          notes: depNotes,
        },
        runtimeStatus: {
          linesScanned: runtimeResult.linesScanned,
          findingsCount: runtimeResult.findings.length,
          truncated: runtimeResult.truncated,
          notes: runtimeResult.notes,
        },
        ran: true,
      }
    }
    dependencies = parsed.dependencies
    const scriptFindings = buildInstallScriptFindings(parsed.installScripts, input.filename)
    allFindings.push(...scriptFindings)
    runtimeExtraCount = scriptFindings.length
  } else if (detected.manifestKind === 'go.mod') {
    const parsed = parseGoModManifest(input.text)
    dependencies = parsed.dependencies
    if (parsed.localReplaceCount > 0) {
      depNotes.push(
        `Skipped OSV.dev lookup for ${parsed.localReplaceCount} go.mod module(s) replaced locally (not checked).`,
      )
    }
    if (parsed.moduleReplaceCount > 0) {
      depNotes.push(
        `Applied ${parsed.moduleReplaceCount} go.mod module replacement(s); OSV.dev was queried for the replacement module@version.`,
      )
    }
    if (parsed.unmatchedReplaceCount > 0) {
      depNotes.push(
        `Skipped ${parsed.unmatchedReplaceCount} unmatched go.mod replace directive(s) that did not match a required module.`,
      )
    }
  } else if (detected.manifestKind === 'Cargo.toml') {
    const parsed = parseCargoTomlManifest(input.text)
    dependencies = parsed.dependencies
    if (parsed.skippedComplexCount > 0) {
      depNotes.push(
        `Skipped ${parsed.skippedComplexCount} complex Cargo.toml dependency entry/entries (only simple version strings and single-line inline tables are parsed).`,
      )
    }
  } else if (detected.manifestKind === 'requirements.txt') {
    const parsed = parseRequirementsTxtManifest(input.text)
    dependencies = parsed.dependencies
    if (parsed.skippedOptionLines > 0) {
      depNotes.push(`Skipped ${parsed.skippedOptionLines} pip option line(s) in requirements.txt.`)
    }
  } else {
    const parsed = parseEcosystemManifest(detected.manifestKind, input.text)
    dependencies = parsed.dependencies
    if (parsed.parseError) {
      depNotes.push(parsed.parseError)
      allFindings.push({
        severity: 'info',
        file: input.filename,
        line: 1,
        title: `Could not parse ${detected.manifestKind} manifest`,
        evidence: truncateEvidence(parsed.parseError),
        source: 'dependency',
        ruleId: 'invalid-manifest',
        remediation: `Fix the syntax error in ${detected.manifestKind} so dependency checks can inspect it.`,
      })
    }
    if (parsed.skippedCount > 0) {
      depNotes.push(
        `Skipped ${parsed.skippedCount} ${detected.manifestKind} dependency entry/entries that could not be resolved from this file alone (managed, variable, catalog, or unrecognized entries were not checked).`,
      )
    }
  }

  const workspaceDepCount = dependencies.filter((dep) => dep.nonRegistrySource === 'workspace').length
  if (workspaceDepCount > 0) {
    depNotes.push(`Skipped ${workspaceDepCount} local workspace dependency reference(s) from OSV.dev lookup.`)
  }

  const hygieneFindings = buildDependencyHygieneFindings(dependencies, input.filename)
  allFindings.push(...hygieneFindings)

  const osvResult = await queryOsvDependencies(dependencies, detected.ecosystem, input.filename, options)
  allFindings.push(...osvResult.findings)
  depNotes.push(...osvResult.notes)

  return {
    findings: allFindings,
    dependencyStatus: {
      manifestKind: detected.manifestKind,
      ecosystem: detected.ecosystem,
      dependenciesFound: dependencies.length,
      queried: osvResult.queried,
      vulnerablePackages: osvResult.vulnerablePackages,
      lookup: osvResult.lookup,
      notes: depNotes,
    },
    runtimeStatus: {
      linesScanned: runtimeResult.linesScanned,
      findingsCount: runtimeResult.findings.length + runtimeExtraCount,
      truncated: runtimeResult.truncated,
      notes: runtimeResult.notes,
    },
    ran: true,
  }
}
