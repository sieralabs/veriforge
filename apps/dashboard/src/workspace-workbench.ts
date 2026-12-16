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
    description: 'Check package.json, go.mod, Cargo.toml, or requirements.txt directly against OSV advisories.',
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
  if (document.querySelector('style[data-veriforge-workbench]')) return
  const style = document.createElement('style')
  style.dataset.veriforgeWorkbench = ''
  style.textContent = `
.vf-workbench-tabs {
  display: flex;
  align-items: center;
  gap: 6px;
  border-bottom: 1px solid var(--vf-border, #e2e8f0);
  margin: 18px 0 18px;
  overflow-x: auto;
  padding-bottom: 1px;
}
.vf-workbench-tab {
  position: relative;
  border: 0;
  background: transparent;
  color: var(--vf-text-muted, #64748b);
  font-size: 0.88rem;
  font-weight: 600;
  padding: 10px 14px;
  cursor: pointer;
  white-space: nowrap;
  border-radius: 8px 8px 0 0;
  transition: color 120ms ease, background-color 120ms ease;
}
.vf-workbench-tab:hover {
  color: var(--vf-text, #0f172a);
  background: var(--vf-surface-subtle, #f1f5f9);
}
.vf-workbench-tab[aria-selected="true"] {
  color: var(--vf-accent-hover, #0f766e);
}
.vf-workbench-tab[aria-selected="true"]::after {
  content: "";
  position: absolute;
  left: 10px;
  right: 10px;
  bottom: -1px;
  height: 2px;
  border-radius: 2px;
  background: var(--vf-accent, #0d9488);
}
.vf-workbench-tab:focus-visible {
  outline: 2px solid var(--vf-accent, #0d9488);
  outline-offset: -2px;
}

.vf-quickstart-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(225px, 1fr));
  gap: 12px;
  margin: 0 0 20px;
}
.vf-quickstart-card {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 8px;
  text-align: left;
  background: var(--vf-surface, #ffffff);
  border: 1px solid var(--vf-border, #e2e8f0);
  border-radius: 12px;
  padding: 15px 16px;
  cursor: pointer;
  box-shadow: var(--vf-shadow-sm, 0 1px 2px rgba(15, 23, 42, 0.04));
  transition: border-color 120ms ease, box-shadow 120ms ease, transform 120ms ease;
}
.vf-quickstart-card:hover {
  border-color: var(--vf-accent, #0d9488);
  box-shadow: var(--vf-shadow-md, 0 4px 14px rgba(15, 23, 42, 0.06));
}
.vf-quickstart-card:focus-visible {
  outline: 2px solid var(--vf-accent, #0d9488);
  outline-offset: 2px;
}
.vf-quickstart-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
}
.vf-quickstart-title {
  font-size: 0.92rem;
  font-weight: 700;
  color: var(--vf-text, #0f172a);
}
.vf-quickstart-badge {
  font-size: 0.68rem;
  font-weight: 700;
  color: var(--vf-accent-hover, #0f766e);
  background: var(--vf-accent-soft, #f0fdfa);
  border: 1px solid var(--vf-accent-border, #99f6e4);
  border-radius: 999px;
  padding: 2px 7px;
  white-space: nowrap;
}
.vf-quickstart-desc {
  margin: 0;
  font-size: 0.8rem;
  line-height: 1.45;
  color: var(--vf-text-muted, #64748b);
}
.vf-quickstart-cta {
  margin-top: auto;
  padding-top: 4px;
  font-size: 0.78rem;
  font-weight: 600;
  color: var(--vf-accent-hover, #0f766e);
}

.vf-workbench-notice {
  margin: 0 0 14px;
  padding: 10px 14px;
  border-radius: 9px;
  border: 1px solid var(--vf-accent-border, #99f6e4);
  background: var(--vf-accent-soft, #f0fdfa);
  color: var(--vf-accent-hover, #0f766e);
  font-size: 0.83rem;
  line-height: 1.45;
}

.vf-execute-mode-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 12px 14px;
  margin-bottom: 16px;
  border-radius: 10px;
  border: 1px solid var(--vf-border, #e2e8f0);
  background: var(--vf-surface, #ffffff);
}
.vf-execute-mode-group {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.vf-execute-mode-btn {
  border: 1px solid var(--vf-border, #e2e8f0);
  background: var(--vf-surface-muted, #f8fafc);
  color: var(--vf-text-secondary, #334155);
  border-radius: 8px;
  padding: 6px 12px;
  font-size: 0.8rem;
  font-weight: 600;
  cursor: pointer;
}
.vf-execute-mode-btn:hover:not(:disabled) {
  border-color: var(--vf-accent, #0d9488);
  color: var(--vf-text, #0f172a);
}
.vf-execute-mode-btn[aria-pressed="true"] {
  background: var(--vf-primary, #111827);
  border-color: var(--vf-primary, #111827);
  color: #ffffff;
}
.vf-execute-mode-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.vf-execute-mode-hint {
  margin: 0;
  font-size: 0.78rem;
  color: var(--vf-text-muted, #64748b);
}

.vf-source-filter-bar {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin: 0 0 10px;
}
.vf-source-filter-pill {
  background: var(--vf-surface, #ffffff);
  border: 1px solid var(--vf-border, #e2e8f0);
  border-radius: 999px;
  color: var(--vf-text-secondary, #334155);
  cursor: pointer;
  font-size: 0.74rem;
  font-weight: 600;
  padding: 5px 11px;
}
.vf-source-filter-pill[aria-pressed="true"] {
  background: var(--vf-primary, #111827);
  border-color: var(--vf-primary, #111827);
  color: #ffffff;
}
.vf-source-filter-pill:focus-visible {
  outline: 2px solid var(--vf-accent, #0d9488);
  outline-offset: 2px;
}

.vf-app-shell .coding-agent-section.vf-agent-primary {
  margin-top: 0;
  padding-top: 0;
  border-top: 0;
}

@media (max-width: 650px) {
  .vf-quickstart-grid { grid-template-columns: minmax(0, 1fr); }
}
`
  document.head.appendChild(style)
}
