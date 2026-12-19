export type WorkbenchTab = 'agent' | 'verify' | 'secure'
export type QuickStartId = 'security-audit' | 'sandbox-fix' | 'dependency-scan' | 'verify-diff'
export type FindingSourceFilter = 'all' | 'review-core' | 'dependency' | 'runtime'

export type WorkbenchTabDef = Readonly<{
  id: WorkbenchTab
  label: string
  description: string
}>

export type QuickStartCardDef = Readonly<{
  id: QuickStartId
  title: string
  badge: string
  description: string
  actionLabel: string
  targetTab: WorkbenchTab
}>

export const WORKBENCH_TABS: readonly WorkbenchTabDef[] = [
  {
    id: 'agent',
    label: 'Coding Agent & Sandbox',
    description: 'Multi-file project, AI edits with diff preview, and isolated E2B execution',
  },
  {
    id: 'verify',
    label: 'Verify Code & Diff',
    description: 'Citation-verified review core with coverage metadata and report export',
  },
  {
    id: 'secure',
    label: 'Security Audit',
    description: 'Live OSV.dev dependency lookup, 9 static runtime rules, and security-mode review',
  },
] as const

export const QUICK_START_CARDS: readonly QuickStartCardDef[] = [
  {
    id: 'security-audit',
    title: 'Security Audit',
    badge: 'OSV + Runtime + AI',
    description: 'Scan source code for injection, secret leaks, weak TLS/CORS, and run security-mode review.',
    actionLabel: 'Start security audit',
    targetTab: 'secure',
  },
  {
    id: 'sandbox-fix',
    title: 'Sandbox Fix & Run',
    badge: 'E2B Cloud',
    description: 'Edit Python or Node files with the coding agent, preview diffs, and run in an isolated sandbox.',
    actionLabel: 'Open coding sandbox',
    targetTab: 'agent',
  },
  {
    id: 'dependency-scan',
    title: 'Dependency Scan',
    badge: 'api.osv.dev',
    description: 'Check npm, Go, crates.io, PyPI, Maven, Packagist, NuGet, or RubyGems manifests and lockfiles directly against OSV advisories.',
    actionLabel: 'Scan manifest',
    targetTab: 'secure',
  },
  {
    id: 'verify-diff',
    title: 'Citation-Verified Review',
    badge: '/v1/open/reviews',
    description: 'Paste code or a unified diff to get verified line citations, fix prompt, and Markdown report.',
    actionLabel: 'Verify code or diff',
    targetTab: 'verify',
  },
] as const

export const FINDING_SOURCE_FILTERS: readonly Readonly<{
  id: FindingSourceFilter
  label: string
}>[] = [
  { id: 'all', label: 'Source | All' },
  { id: 'review-core', label: 'Source | Review Core' },
  { id: 'dependency', label: 'Source | OSV Deps' },
  { id: 'runtime', label: 'Source | Runtime' },
] as const

export const STARTER_SNIPPETS = {
  pythonSandbox: {
    path: 'main.py',
    content: [
      'def parse_positive_int(raw: str) -> int:',
      '    value = int(raw.strip())',
      '    if value <= 0:',
      '        raise ValueError("value must be positive")',
      '    return value',
      '',
      'if __name__ == "__main__":',
      '    for sample in ["42", " 7 "]:',
      '        print(sample, "->", parse_positive_int(sample))',
      '',
    ].join('\n'),
    prompt: 'Review main.py for edge cases (empty strings, non-numeric input, floats), add unit assertions, and propose a sandbox run.',
  },
  dependencyManifest: {
    filename: 'package.json',
    content: JSON.stringify(
      {
        name: 'veriforge-dependency-check-sample',
        version: '0.1.0',
        dependencies: {
          lodash: '4.17.20',
          minimist: '1.2.5',
        },
      },
      null,
      2,
    ),
  },
  securityAuditCode: {
    filename: 'handler.js',
    content: [
      'import { execSync } from "node:child_process"',
      '',
      'export function runDiagnostics(targetHost) {',
      '  return execSync(`ping -c 1 ${targetHost}`, { encoding: "utf8" })',
      '}',
      '',
    ].join('\n'),
  },
} as const

export function defaultTabForFocus(focus: 'all' | 'verify' | 'secure'): WorkbenchTab {
  if (focus === 'verify') return 'verify'
  if (focus === 'secure') return 'secure'
  return 'agent'
}

export function normalizeSourceBucket(source: string | undefined): Exclude<FindingSourceFilter, 'all'> {
  if (source === 'dependency') return 'dependency'
  if (source === 'runtime') return 'runtime'
  return 'review-core'
}

export function filterFindingsBySource<T extends object>(
  findings: readonly T[],
  sourceFilter: FindingSourceFilter,
): T[] {
  if (sourceFilter === 'all') return [...findings]
  return findings.filter((item) => {
    const source = 'source' in item && typeof item.source === 'string' ? item.source : undefined
    return normalizeSourceBucket(source) === sourceFilter
  })
}

export function buildAuditFixPrompt(
  filename: string,
  findings: readonly Readonly<{ severity: string; title: string; line?: number; remediation?: string }>[],
): string {
  const safeName = filename.trim() || 'the active file'
  if (!findings.length) {
    return `Review ${safeName} for bugs, security risks, and missing edge-case handling, and propose minimal fixes.`
  }
  const topFindings = findings.slice(0, 8)
  const lines = [
    `Fix the following verified findings in ${safeName} with minimal, safe edits:`,
    '',
    ...topFindings.map((item, idx) => {
      const severity = (item.severity || 'info').trim().toUpperCase() || 'INFO'
      const loc = item.line ? ` (line ${item.line})` : ''
      const fix = item.remediation ? ` — ${item.remediation}` : ''
      return `${idx + 1}. [${severity}] ${item.title}${loc}${fix}`
    }),
  ]
  if (findings.length > topFindings.length) {
    lines.push('', `Plus ${findings.length - topFindings.length} additional findings.`)
  }
  return lines.join('\n')
}

export function installWorkbenchStyle(): void {
  // Workbench styles are loaded statically via src/styles/workspace.css in src/main.ts.
}
