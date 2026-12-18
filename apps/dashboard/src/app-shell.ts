import {
  getCachedAuthUser,
  isAuthHydrated,
  logoutAccount,
  normalizePlan,
  planDisplayLabel,
  sanitizeAvatarUrl,
  subscribeAuthState,
  userInitials,
  type AuthUser,
} from './auth-client'
import { createBrandMark } from './brand-mark'
import type { AppRoute } from './landing'
import { markOnboardingMilestone } from './onboarding'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL, INSTALL_COMMANDS } from './site-config'
import { showToast } from './toast'

export { GITHUB_APP_INSTALL_URL }

export const SIDEBAR_COLLAPSE_STORAGE_KEY = 'veriforge.sidebar.collapsed'
export const DASHBOARD_THEME_STORAGE_KEY = 'veriforge.dashboard.theme'

export type DashboardTheme = 'light' | 'dark'

export type ShellRoute =
  | AppRoute
  | Readonly<{ page: 'forgot-password' }>
  | Readonly<{ page: 'reset-password' }>

export type ShellNavId =
  | 'triage'
  | 'review'
  | 'verify'
  | 'secure'
  | 'workspace'
  | 'automations'
  | 'slack'
  | 'analytics'
  | 'scopes'
  | 'settings'

export type ShellIconName =
  | 'dashboard'
  | 'triage'
  | 'review'
  | 'verify'
  | 'secure'
  | 'workspace'
  | 'automations'
  | 'slack'
  | 'bugbank'
  | 'analytics'
  | 'scopes'
  | 'settings'
  | 'github'
  | 'menu'
  | 'close'
  | 'external'
  | 'docs'
  | 'pricing'
  | 'eval'
  | 'search'
  | 'collapse'
  | 'expand'
  | 'chevron-down'
  | 'logout'
  | 'sun'
  | 'moon'

export type ShellNavItem = Readonly<{
  id: ShellNavId
  label: string
  href: string
  description: string
  icon: ShellIconName
}>

export type ShellNavGroup = Readonly<{
  label: string
  dividerBefore?: boolean
  hideLabel?: boolean
  section?: 'primary' | 'secondary'
  items: readonly ShellNavItem[]
}>

export type ShellResourceLink = Readonly<{
  label: string
  href: string
  icon: 'docs' | 'pricing' | 'eval'
}>

export type ShellSubTab = Readonly<{
  id: string
  label: string
  href: string
  isActive: boolean
}>

export type CommandPaletteItem = Readonly<{
  id: string
  label: string
  description: string
  section: 'Workspace' | 'Security & Settings' | 'Resources' | 'Actions'
  keywords: readonly string[]
  href?: string
  action?: 'toggle-sidebar' | 'open-quick-docs' | 'toggle-theme'
}>

export type QuickDocSnippet = Readonly<{
  id: string
  title: string
  description: string
  command: string
}>

export const QUICK_DOCS_SNIPPETS: readonly QuickDocSnippet[] = [
  {
    id: 'cli-npx',
    title: 'Run PR & Diff Review (npx)',
    description: 'Zero-install CLI review against staged or branch diffs.',
    command: INSTALL_COMMANDS.cliNpx,
  },
  {
    id: 'cli-global',
    title: 'Install Global CLI',
    description: 'Install the `veriforge` binary globally via npm.',
    command: INSTALL_COMMANDS.cliGlobal,
  },
  {
    id: 'mcp-stdio',
    title: 'MCP Server (stdio)',
    description: 'Attach citation-verified code review to any MCP-compatible IDE.',
    command: INSTALL_COMMANDS.mcpNpx,
  },
  {
    id: 'sdk-ts',
    title: 'TypeScript SDK',
    description: 'Embed Veriforge reviews directly inside CI pipelines or services.',
    command: INSTALL_COMMANDS.sdk,
  },
  {
    id: 'open-api',
    title: 'Open Review API (curl)',
    description: 'Submit unified diffs directly to POST /v1/open/reviews with no API key.',
    command: INSTALL_COMMANDS.apiSubmitCurl,
  },
] as const

export const SHELL_RESOURCE_LINKS: readonly ShellResourceLink[] = [
  { label: 'Documentation', href: '/docs', icon: 'docs' },
  { label: 'Pricing & Limits', href: '/pricing', icon: 'pricing' },
  { label: 'Eval Benchmarks', href: '/eval', icon: 'eval' },
] as const

export const SHELL_NAV_GROUPS: readonly ShellNavGroup[] = [
  {
    label: 'Workspace',
    section: 'primary',
    hideLabel: true,
    items: [
      {
        id: 'triage',
        label: 'Triage',
        href: '/triage',
        description: 'Cross-repo PR & finding risk triage queue with P0–P2 prioritization',
        icon: 'triage',
      },
      {
        id: 'review',
        label: 'Review',
        href: '/review',
        description: 'GitHub pull request reviews, session history, and missed findings',
        icon: 'review',
      },
      {
        id: 'verify',
        label: 'Verify',
        href: '/verify',
        description: 'Paste code or unified diffs for deterministic citation-verified review',
        icon: 'verify',
      },
      {
        id: 'secure',
        label: 'Secure',
        href: '/secure',
        description: 'Deep scan findings, attack surface mapping, and supply chain protection',
        icon: 'secure',
      },
      {
        id: 'workspace',
        label: 'Coding Agent',
        href: '/workspace',
        description: 'Multi-file editor, AI coding turns, and E2B cloud sandbox',
        icon: 'workspace',
      },
      {
        id: 'automations',
        label: 'Automations',
        href: '/automations',
        description: 'Declarative review gates, alert triggers, and automated PR workflows',
        icon: 'automations',
      },
      {
        id: 'slack',
        label: 'Slack Bot',
        href: '/slack',
        description: 'Route real-time Veriforge review alerts and test webhook deliveries to Slack',
        icon: 'slack',
      },
      {
        id: 'analytics',
        label: 'Analytics',
        href: '/analytics',
        description: 'Personal review velocity, security coverage, and finding trends',
        icon: 'analytics',
      },
    ],
  },
  {
    label: 'Organization',
    section: 'secondary',
    hideLabel: true,
    items: [
      {
        id: 'scopes',
        label: 'Scopes',
        href: '/scopes',
        description: 'Repository review scopes, glob filters, language presets, and YAML policies',
        icon: 'scopes',
      },
      {
        id: 'settings',
        label: 'Organization settings',
        href: '/settings',
        description: 'Account security, workspace preferences, billing, API keys, and GitHub App setup',
        icon: 'settings',
      },
    ],
  },
] as const

export type PageMeta = Readonly<{
  eyebrow: string
  title: string
  subtitle: string
  documentTitle: string
}>

export function resolveActiveNavId(route: ShellRoute): ShellNavId | undefined {
  switch (route.page) {
    case 'triage':
      return 'triage'
    case 'review':
    case 'missed-findings':
      return 'review'
    case 'verify':
      return 'verify'
    case 'dashboard':
    case 'secure':
    case 'secure-attack-surface':
    case 'secure-supply-chain':
      return 'secure'
    case 'workspace':
      return 'workspace'
    case 'automations':
      return 'automations'
    case 'slack':
      return 'slack'
    case 'analytics':
      return 'analytics'
    case 'scopes':
      return 'scopes'
    case 'settings':
    case 'settings-billing':
      return 'settings'
    case 'landing':
    case 'pricing':
    case 'docs':
    case 'eval':
    case 'privacy':
    case 'support':
    case 'login':
    case 'signup':
    case 'forgot-password':
    case 'reset-password':
      return undefined
  }
}

export function resolveSubTabs(route: ShellRoute): readonly ShellSubTab[] {
  if (
    route.page === 'dashboard' ||
    route.page === 'secure' ||
    route.page === 'secure-attack-surface' ||
    route.page === 'secure-supply-chain'
  ) {
    return [
      {
        id: 'secure-repositories',
        label: 'Repositories',
        href: '/dashboard',
        isActive: route.page === 'dashboard',
      },
      {
        id: 'secure-attack-surface',
        label: 'Attack surface',
        href: '/secure/attack-surface',
        isActive: route.page === 'secure-attack-surface',
      },
      {
        id: 'secure-deep-scan',
        label: 'Deep Scan Findings',
        href: '/secure',
        isActive: route.page === 'secure',
      },
      {
        id: 'secure-supply-chain',
        label: 'Supply Chain Protection',
        href: '/secure/supply-chain',
        isActive: route.page === 'secure-supply-chain',
      },
      {
        id: 'secure-pr-reviews',
        label: 'PR security reviews',
        href: '/review',
        isActive: false,
      },
    ]
  }

  if (route.page === 'settings' || route.page === 'settings-billing') {
    return [
      {
        id: 'settings-general',
        label: 'General',
        href: '/settings',
        isActive: route.page === 'settings',
      },
      {
        id: 'settings-billing',
        label: 'Billing & API Keys',
        href: '/settings/billing',
        isActive: route.page === 'settings-billing',
      },
    ]
  }

  return []
}

export function pageMetaForRoute(route: ShellRoute): PageMeta {
  switch (route.page) {
    case 'review':
      return {
        eyebrow: 'Workspace',
        title: 'Review',
        subtitle: 'Submit a public GitHub pull request or inspect reviews from this browser session.',
        documentTitle: 'Review — Veriforge',
      }
    case 'dashboard':
      return {
        eyebrow: 'Secure',
        title: 'Repositories',
        subtitle: 'Your tracked repositories, GitHub importer, and personal review history.',
        documentTitle: 'Repositories — Veriforge',
      }
    case 'triage':
      return {
        eyebrow: 'Workspace',
        title: 'Triage',
        subtitle: 'Prioritize cross-repo pull requests and citation-verified P0–P2 findings.',
        documentTitle: 'Triage — Veriforge',
      }
    case 'automations':
      return {
        eyebrow: 'Workspace',
        title: 'Automations',
        subtitle: 'Configure declarative review gates, alert triggers, and automated ticket sync.',
        documentTitle: 'Automations — Veriforge',
      }
    case 'slack':
      return {
        eyebrow: 'Workspace',
        title: 'Slack Bot',
        subtitle: 'Route real-time Veriforge review alerts and test webhook deliveries to Slack.',
        documentTitle: 'Slack Bot — Veriforge',
      }
    case 'analytics':
      return {
        eyebrow: 'Workspace',
        title: 'Analytics',
        subtitle: 'Track review throughput, finding resolution rates, and security trends across windows.',
        documentTitle: 'Analytics — Veriforge',
      }
    case 'verify':
      return {
        eyebrow: 'Workspace',
        title: 'Verify',
        subtitle: 'Paste code or a unified diff for deterministic citation-verified review.',
        documentTitle: 'Verify — Veriforge',
      }
    case 'secure':
      return {
        eyebrow: 'Secure',
        title: 'Deep Scan Findings',
        subtitle: 'OSV.dev dependency lookups, static runtime checks, and security-mode review.',
        documentTitle: 'Deep Scan Findings — Veriforge',
      }
    case 'secure-attack-surface':
      return {
        eyebrow: 'Secure',
        title: 'Attack surface',
        subtitle: 'Map HTTP entry points, auth controls, data sinks, and secret configs across tracked repositories.',
        documentTitle: 'Attack surface — Veriforge',
      }
    case 'secure-supply-chain':
      return {
        eyebrow: 'Secure',
        title: 'Supply Chain Protection',
        subtitle: 'Monitor package advisories, lockfile vulnerability coverage, and dependency remediation posture.',
        documentTitle: 'Supply Chain Protection — Veriforge',
      }
    case 'workspace':
      return {
        eyebrow: 'Workspace',
        title: 'Coding Agent',
        subtitle: 'Review code, iterate with the coding agent, and execute in a cloud sandbox.',
        documentTitle: 'Coding Agent — Veriforge',
      }
    case 'missed-findings':
      return {
        eyebrow: 'Review',
        title: 'Missed Findings',
        subtitle: 'Operator adjudication comparing recorded Veriforge reviews and promoting confirmed bugs.',
        documentTitle: 'Missed Findings — Veriforge',
      }
    case 'scopes':
      return {
        eyebrow: 'Organization',
        title: 'Scopes',
        subtitle: 'Configure repository review scopes, glob filters, language presets, and YAML verification policies.',
        documentTitle: 'Scopes — Veriforge',
      }
    case 'settings':
      return {
        eyebrow: 'Organization settings',
        title: 'General',
        subtitle: 'Manage account security, workspace preferences, GitHub App integration, CLI/MCP setup, and exports.',
        documentTitle: 'Organization settings — Veriforge',
      }
    case 'settings-billing':
      return {
        eyebrow: 'Organization settings',
        title: 'Billing & API Keys',
        subtitle: 'Manage your workspace plan, monthly review usage, spend alerts, and scoped API keys.',
        documentTitle: 'Billing & API Keys — Veriforge',
      }
    case 'pricing':
      return {
        eyebrow: 'Pricing',
        title: 'Pricing & Limits',
        subtitle: 'Transparent free open access, GitHub App limits, and self-hosting options.',
        documentTitle: 'Pricing & Limits — Veriforge',
      }
    case 'eval':
      return {
        eyebrow: 'Evaluation',
        title: 'Evaluation Results',
        subtitle: 'Dated snapshot measurements: first-catch recall, held-out replay, and round 4 fixture sets.',
        documentTitle: 'Evaluation Results — Veriforge',
      }
    case 'privacy':
      return {
        eyebrow: 'Privacy & Trust',
        title: 'Privacy & Data Handling',
        subtitle: 'Minimal GitHub App permissions, secret masking, zero customer code in shared memory, and data deletion.',
        documentTitle: 'Privacy & Data Handling — Veriforge',
      }
    case 'support':
      return {
        eyebrow: 'Support',
        title: 'Support & Troubleshooting',
        subtitle: 'Quick-start guides, GitHub App & CLI diagnostics, missed-finding reporting, and direct contact.',
        documentTitle: 'Support & Troubleshooting — Veriforge',
      }
    case 'docs':
      return {
        eyebrow: 'Documentation',
        title: 'Veriforge Documentation',
        subtitle: 'Technical handbook covering review methodology, API reference, CLI/SDK/MCP, and honest limitations.',
        documentTitle: 'Documentation — Veriforge',
      }
    case 'login':
      return {
        eyebrow: 'Account',
        title: 'Sign In',
        subtitle: 'Sign in to access your isolated personal dashboard.',
        documentTitle: 'Sign In — Veriforge',
      }
    case 'signup':
      return {
        eyebrow: 'Account',
        title: 'Create Account',
        subtitle: 'Create your isolated personal Veriforge dashboard.',
        documentTitle: 'Create Personal Dashboard — Veriforge',
      }
    case 'forgot-password':
      return {
        eyebrow: 'Account',
        title: 'Reset Password',
        subtitle: 'Request a one-time password reset link for your Veriforge account.',
        documentTitle: 'Reset Password — Veriforge',
      }
    case 'reset-password':
      return {
        eyebrow: 'Account',
        title: 'Choose New Password',
        subtitle: 'Set a new password for your isolated Veriforge account.',
        documentTitle: 'Choose New Password — Veriforge',
      }
    case 'landing':
      return {
        eyebrow: 'Veriforge',
        title: 'Open Code Review',
        subtitle: 'Verified findings, security audits, and isolated sandbox execution with no API key.',
        documentTitle: 'Veriforge — open code review, no API key',
      }
  }
}

export function buildCommandPaletteItems(
  sidebarCollapsed: boolean,
  theme: DashboardTheme = 'light',
): readonly CommandPaletteItem[] {
  const workspaceItems: CommandPaletteItem[] = [
    {
      id: 'nav-triage',
      label: 'Triage',
      description: 'Cross-repo PR & finding risk triage queue with P0–P2 prioritization',
      section: 'Workspace',
      keywords: ['triage', 'issues', 'queue', 'findings', 'p0', 'p1', 'p2', 'live'],
      href: '/triage',
    },
    {
      id: 'nav-review',
      label: 'Review',
      description: 'Submit a public GitHub pull request or inspect session reviews',
      section: 'Workspace',
      keywords: ['review', 'pr', 'pr reviews', 'pr security reviews', 'pull request', 'github', 'live'],
      href: '/review',
    },
    {
      id: 'sub-verify',
      label: 'Verify',
      description: 'Paste diffs or source files for deterministic citation-verified findings',
      section: 'Workspace',
      keywords: ['verify', 'verify code', 'diff', 'paste', 'citation', 'security', 'live'],
      href: '/verify',
    },
    {
      id: 'nav-workspace',
      label: 'Coding Agent',
      description: 'Multi-file editor, AI coding turns, and E2B cloud sandbox',
      section: 'Workspace',
      keywords: ['workspace', 'coding', 'agent', 'sandbox', 'e2b', 'editor', 'live'],
      href: '/workspace',
    },
    {
      id: 'sub-automations',
      label: 'Automations',
      description: 'Declarative review gates, alert triggers, and automated PR workflows',
      section: 'Workspace',
      keywords: ['automations', 'workflows', 'gates', 'triggers', 'settings', 'live'],
      href: '/automations',
    },
    {
      id: 'sub-slack',
      label: 'Slack Bot',
      description: 'Slack webhook integration, alert routing, and live delivery logs',
      section: 'Workspace',
      keywords: ['slack', 'bot', 'alerts', 'webhook', 'notifications', 'settings', 'live'],
      href: '/slack',
    },
    {
      id: 'nav-analytics',
      label: 'Analytics',
      description: 'Personal review velocity, security coverage, and finding trends',
      section: 'Workspace',
      keywords: ['analytics', 'metrics', 'velocity', 'trends', 'coverage', 'live'],
      href: '/analytics',
    },
    {
      id: 'nav-missed-findings',
      label: 'Missed Findings',
      description: 'Compare recorded reviews and adjudicate confirmed production bug bank entries',
      section: 'Workspace',
      keywords: ['missed', 'findings', 'bug', 'bank', 'learnings', 'adjudicate', 'live'],
      href: '/missed-findings',
    },
  ]

  const securityAndSettingsItems: CommandPaletteItem[] = [
    {
      id: 'nav-dashboard',
      label: 'Repositories',
      description: 'Tracked repositories, GitHub importer, and personal review history',
      section: 'Security & Settings',
      keywords: ['repositories', 'repos', 'dashboard', 'overview', 'home', 'personal', 'secure', 'live'],
      href: '/dashboard',
    },
    {
      id: 'sub-attack-surface',
      label: 'Attack surface',
      description: 'Map HTTP entry points, auth controls, data sinks, and secret configs across tracked repositories',
      section: 'Security & Settings',
      keywords: ['attack', 'surface', 'secure', 'security', 'matrix', 'live'],
      href: '/secure/attack-surface',
    },
    {
      id: 'nav-secure',
      label: 'Deep Scan Findings',
      description: 'Security audit: OSV.dev dependency lookups, static runtime rules, and deep scan findings',
      section: 'Security & Settings',
      keywords: ['secure', 'security', 'deep', 'scan', 'findings', 'deep scan', 'deep scan findings', 'audit', 'osv', 'live'],
      href: '/secure',
    },
    {
      id: 'sub-supply-chain',
      label: 'Supply Chain Protection',
      description: 'Monitor package advisories, lockfile vulnerability coverage, and dependency remediation posture',
      section: 'Security & Settings',
      keywords: ['supply', 'chain', 'protection', 'sca', 'sbom', 'osv', 'license', 'security', 'live'],
      href: '/secure/supply-chain',
    },
    {
      id: 'sub-scopes',
      label: 'Scopes',
      description: 'Repository review scopes, path allowlists, language presets, and YAML policies',
      section: 'Security & Settings',
      keywords: ['scopes', 'rules', 'review rules', 'policies', 'yaml', 'settings', 'live'],
      href: '/scopes',
    },
    {
      id: 'nav-settings',
      label: 'Organization settings',
      description: 'Account security, workspace preferences, GitHub App integration, and CLI/MCP setup',
      section: 'Security & Settings',
      keywords: ['settings', 'organization settings', 'general', 'security', 'password', 'export', 'organization', 'github', 'live'],
      href: '/settings',
    },
    {
      id: 'sub-billing',
      label: 'Billing & API Keys',
      description: 'Manage your workspace plan, monthly review usage, spend alerts, and scoped API keys',
      section: 'Security & Settings',
      keywords: ['billing', 'usage', 'invoices', 'quota', 'plan', 'api', 'keys', 'settings', 'live'],
      href: '/settings/billing',
    },
  ]

  const resourceItems: CommandPaletteItem[] = [
    {
      id: 'action-quick-docs',
      label: 'Quick Docs',
      description: 'Open the Quick Reference & CLI slide-over drawer without leaving the dashboard',
      section: 'Resources',
      keywords: ['quick', 'docs', 'quick docs', 'cli', 'mcp', 'sdk', 'api', 'drawer', 'reference'],
      action: 'open-quick-docs',
    },
    {
      id: 'res-docs',
      label: 'Full Documentation',
      description: 'Review methodology, API reference, CLI, SDK, and MCP guides',
      section: 'Resources',
      keywords: ['docs', 'documentation', 'handbook', 'api', 'cli', 'mcp'],
      href: '/docs',
    },
    {
      id: 'res-eval',
      label: 'Eval Benchmarks',
      description: 'Measured first-catch recall, held-out replay, and language lane scores',
      section: 'Resources',
      keywords: ['eval', 'benchmarks', 'recall', 'metrics', 'scores'],
      href: '/eval',
    },
    {
      id: 'res-pricing',
      label: 'Pricing & Limits',
      description: 'Free open-access quotas, GitHub App limits, and self-hosting',
      section: 'Resources',
      keywords: ['pricing', 'limits', 'free', 'quotas'],
      href: '/pricing',
    },
    {
      id: 'res-home',
      label: 'Home / Landing',
      description: 'Return to Veriforge public landing page',
      section: 'Resources',
      keywords: ['home', 'landing', 'public'],
      href: '/',
    },
  ]

  const actionItems: CommandPaletteItem[] = [
    {
      id: 'action-toggle-sidebar',
      label: sidebarCollapsed ? 'Expand Sidebar' : 'Collapse Sidebar',
      description: sidebarCollapsed
        ? 'Restore full navigation labels in the left sidebar'
        : 'Switch the left sidebar to compact icon rail mode',
      section: 'Actions',
      keywords: ['collapse', 'expand', 'sidebar', 'rail', 'layout', 'toggle'],
      action: 'toggle-sidebar',
    },
    {
      id: 'action-toggle-theme',
      label: theme === 'dark' ? 'Switch to Light Mode' : 'Switch to Dark Mode',
      description:
        theme === 'dark'
          ? 'Switch the dashboard workspace to crisp light mode'
          : 'Switch the dashboard workspace to obsidian dark mode',
      section: 'Actions',
      keywords: ['theme', 'dark', 'light', 'mode', 'appearance', 'toggle'],
      action: 'toggle-theme',
    },
  ]

  return [...workspaceItems, ...securityAndSettingsItems, ...resourceItems, ...actionItems]
}

export function filterCommandPaletteItems(
  items: readonly CommandPaletteItem[],
  query: string,
): readonly CommandPaletteItem[] {
  const normalized = query.trim().toLowerCase()
  if (!normalized) return items
  const tokens = normalized.split(/\s+/).filter(Boolean)
  return items.filter((item) => {
    const haystack = [
      item.label,
      item.description,
      item.section,
      item.href ?? '',
      ...item.keywords,
    ]
      .join(' ')
      .toLowerCase()
    return tokens.every((token) => haystack.includes(token))
  })
}

export function readSidebarCollapsed(storage?: Pick<Storage, 'getItem'>): boolean {
  try {
    const target = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    return target?.getItem(SIDEBAR_COLLAPSE_STORAGE_KEY) === '1'
  } catch {
    return false
  }
}

export function writeSidebarCollapsed(
  collapsed: boolean,
  storage?: Pick<Storage, 'setItem'>,
): void {
  try {
    const target = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    target?.setItem(SIDEBAR_COLLAPSE_STORAGE_KEY, collapsed ? '1' : '0')
  } catch {
    // Ignore storage quota or private-mode access errors.
  }
}

export function readDashboardTheme(storage?: Pick<Storage, 'getItem'>): DashboardTheme {
  try {
    const target = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    return target?.getItem(DASHBOARD_THEME_STORAGE_KEY) === 'dark' ? 'dark' : 'light'
  } catch {
    return 'light'
  }
}

export function writeDashboardTheme(
  theme: DashboardTheme,
  storage?: Pick<Storage, 'setItem'>,
): void {
  try {
    const target = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    target?.setItem(DASHBOARD_THEME_STORAGE_KEY, theme)
  } catch {
    // Ignore storage quota or private-mode access errors.
  }
}

export function isPlainPrimaryClick(event: MouseEvent): boolean {
  return !(event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0)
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

const SVG_NS = 'http://www.w3.org/2000/svg'

function createIcon(name: ShellIconName): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 20 20')
  svg.setAttribute('width', '16')
  svg.setAttribute('height', '16')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '1.75')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  svg.setAttribute('aria-hidden', 'true')
  svg.classList.add('vf-icon')

  const addPath = (d: string): void => {
    const path = document.createElementNS(SVG_NS, 'path')
    path.setAttribute('d', d)
    svg.append(path)
  }

  switch (name) {
    case 'dashboard':
      addPath('M3.5 4h5.5v5.5H3.5zM11 4h5.5v3.5H11zM11 9.5h5.5V16H11zM3.5 11.5h5.5V16H3.5z')
      break
    case 'triage':
      addPath('M3.5 5h13M5.5 10h9M7.5 15h5')
      break
    case 'review':
      addPath('M4 5h12M4 10h8M4 15h6M14 11l2 2 3-4')
      break
    case 'verify':
      addPath('M7 6L3 10l4 4M13 6l4 4-4 4M11 4l-2 12')
      break
    case 'secure':
      addPath('M10 2.5l6 2.5v4.5c0 3.7-2.6 6.8-6 8-3.4-1.2-6-4.3-6-8V5l6-2.5z')
      addPath('M7.5 10.2l1.8 1.8 3.4-3.6')
      break
    case 'workspace':
      addPath('M3.5 4.5h13a1 1 0 011 1v9a1 1 0 01-1 1h-13a1 1 0 01-1-1v-9a1 1 0 011-1z')
      addPath('M7 8.5l2 1.8-2 1.8M11 12.1h2.5')
      break
    case 'automations':
      addPath('M11 2.5L5.5 10.5h4.5L9 17.5l5.5-8H10l1-7z')
      break
    case 'slack':
      addPath('M7 4.5v11M13 4.5v11M4.5 7h11M4.5 13h11')
      break
    case 'bugbank':
      addPath('M4 15.5h12M6 12.5v-3M10 12.5v-6M14 12.5v-8')
      break
    case 'analytics':
      addPath('M3.5 15.5h13M5.5 13l3-3.5 3 2.5 3.5-5.5')
      break
    case 'scopes':
      addPath('M10 3.5a6.5 6.5 0 100 13 6.5 6.5 0 000-13z')
      addPath('M10 7.5a2.5 2.5 0 100 5 2.5 2.5 0 000-5z')
      break
    case 'settings':
      addPath('M4 6h12M4 14h12')
      addPath('M7.5 4.5v3M12.5 12.5v3')
      break
    case 'github':
      addPath('M10 3a7 7 0 00-2.2 13.6c.4.1.5-.2.5-.4v-1.4c-2 .4-2.5-.9-2.5-.9-.3-.8-.8-1-.8-1-.7-.5.1-.5.1-.5.7.1 1.1.8 1.1.8.6 1.1 1.7.8 2.1.6.1-.5.3-.8.5-1-1.6-.2-3.3-.8-3.3-3.6 0-.8.3-1.4.8-1.9-.1-.2-.3-.9.1-1.9 0 0 .6-.2 2 .7a6.8 6.8 0 013.6 0c1.4-.9 2-.7 2-.7.4 1 .2 1.7.1 1.9.5.5.8 1.1.8 1.9 0 2.8-1.7 3.4-3.3 3.6.3.2.5.7.5 1.4v2.1c0 .2.1.5.5.4A7 7 0 0010 3z')
      break
    case 'menu':
      addPath('M3.5 5.5h13M3.5 10h13M3.5 14.5h13')
      break
    case 'close':
      addPath('M5 5l10 10M15 5L5 15')
      break
    case 'external':
      addPath('M11 4h5v5M16 4l-7 7M14 11v4a1 1 0 01-1 1H5a1 1 0 01-1-1V7a1 1 0 011-1h4')
      break
    case 'docs':
      addPath('M5 3.5h10a1.5 1.5 0 011.5 1.5v11.5l-3.25-2-3.25 2-3.25-2-3.25 2V5A1.5 1.5 0 015 3.5z')
      addPath('M7.5 7.5h5M7.5 10.5h3.5')
      break
    case 'pricing':
      addPath('M10 3v14')
      addPath('M13.5 6.2c0-1.3-1.57-2.2-3.5-2.2s-3.5.9-3.5 2.2 1.57 2.2 3.5 2.2 3.5.9 3.5 2.2-1.57 2.2-3.5 2.2-3.5-.9-3.5-2.2')
      break
    case 'eval':
      addPath('M4 15.5h12M6 12v-3.5M10 12V6M14 12V4.5')
      break
    case 'search':
      addPath('M9 3.5a5.5 5.5 0 100 11 5.5 5.5 0 000-11zM13.2 13.2L16.5 16.5')
      break
    case 'collapse':
      addPath('M4 4.5h12a1 1 0 011 1v9a1 1 0 01-1 1H4a1 1 0 01-1-1v-9a1 1 0 011-1z')
      addPath('M8 4.5v11M13 8l-2 2 2 2')
      break
    case 'expand':
      addPath('M4 4.5h12a1 1 0 011 1v9a1 1 0 01-1 1H4a1 1 0 01-1-1v-9a1 1 0 011-1z')
      addPath('M8 4.5v11M11 8l2 2-2 2')
      break
    case 'chevron-down':
      addPath('M6 8l4 4 4-4')
      break
    case 'logout':
      addPath('M12.5 6l4 4-4 4M16 10H8M8.5 16H5a1.5 1.5 0 01-1.5-1.5v-9A1.5 1.5 0 015 4h3.5')
      break
    case 'sun':
      addPath('M10 6.75a3.25 3.25 0 100 6.5 3.25 3.25 0 000-6.5z')
      addPath('M10 2.5v1.75M10 15.75v1.75M4.7 4.7l1.24 1.24M14.06 14.06l1.24 1.24M2.5 10h1.75M15.75 10h1.75M4.7 15.3l1.24-1.24M14.06 5.94l1.24-1.24')
      break
    case 'moon':
      addPath('M15.8 11.9A6 6 0 018.1 4.2a6.25 6.25 0 107.7 7.7z')
      break
  }

  return svg
}

export function installAppShellStyles(): void {
  // Design system and shell styles are loaded statically via Vite CSS imports in src/main.ts.
}

export type MountAppShellOptions = Readonly<{
  route: ShellRoute
  onNavigate: (path: string) => void
  mountContent: (container: HTMLElement) => void | (() => void)
  user?: AuthUser | null
  onSignOut?: () => void | Promise<void>
}>

export function mountAppShell(root: HTMLElement, options: MountAppShellOptions): () => void {
  installAppShellStyles()

  const meta = pageMetaForRoute(options.route)
  const activeNavId = resolveActiveNavId(options.route)
  const subTabs = resolveSubTabs(options.route)
  document.title = meta.documentTitle

  const controller = new AbortController()
  const { signal } = controller

  let sidebarCollapsed = readSidebarCollapsed()
  let dashboardTheme: DashboardTheme = readDashboardTheme()

  const shell = el('div', undefined, 'vf-app-shell')
  shell.dataset.routePage = options.route.page
  shell.dataset.theme = dashboardTheme
  shell.setAttribute('data-theme', dashboardTheme)

  const skipLink = el('a', 'Skip to main content', 'vf-skip-link')
  skipLink.href = '#vf-main-content'

  const backdrop = el('div', undefined, 'vf-sidebar-backdrop')
  backdrop.hidden = true

  // Left sidebar — calm, flat, unified developer navigation
  const sidebar = el('aside', undefined, 'vf-sidebar')
  sidebar.id = 'vf-sidebar-nav'
  sidebar.setAttribute('aria-label', 'Workspace navigation')

  // Compact workspace identity row at top + Collapse toggle
  const sidebarHeader = el('div', undefined, 'vf-sidebar-header')

  const orgWrap = el('div', undefined, 'vf-org-switcher-wrap')
  const orgButton = el('button', undefined, 'vf-org-switcher') as HTMLButtonElement
  orgButton.type = 'button'
  orgButton.setAttribute('aria-haspopup', 'menu')
  orgButton.setAttribute('aria-expanded', 'false')
  orgButton.title = 'veriforgeai — Open Workspace'

  const orgNameEl = el('span', 'veriforgeai', 'vf-org-name')
  const orgSubEl = el('span', 'Open Workspace', 'vf-org-sub')
  const orgMeta = el('span', undefined, 'vf-org-meta')
  orgMeta.append(orgNameEl, orgSubEl)
  const orgChevron = createIcon('chevron-down')
  orgChevron.classList.add('vf-org-chevron')
  orgButton.append(createBrandMark(), orgMeta, orgChevron)

  const orgPopover = el('div', undefined, 'vf-org-popover')
  orgPopover.setAttribute('role', 'menu')
  orgPopover.hidden = true

  const orgActiveName = el('strong', 'veriforgeai')
  const orgActiveSub = el('span', 'Open Workspace · Active', 'vf-org-popover-sub')
  const orgActiveRow = el('div', undefined, 'vf-org-popover-active')
  orgActiveRow.append(orgActiveName, orgActiveSub)

  const orgReposItem = el('a', 'Repositories', 'vf-org-popover-item')
  orgReposItem.href = '/dashboard'
  orgReposItem.setAttribute('role', 'menuitem')
  orgReposItem.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeOrgPopover()
      closeMobileNav('main')
      options.onNavigate('/dashboard')
    },
    { signal },
  )

  const orgSettingsItem = el('a', 'Organization settings', 'vf-org-popover-item')
  orgSettingsItem.href = '/settings'
  orgSettingsItem.setAttribute('role', 'menuitem')
  orgSettingsItem.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeOrgPopover()
      closeMobileNav('main')
      options.onNavigate('/settings')
    },
    { signal },
  )

  const orgBillingItem = el('a', 'Billing & API Keys', 'vf-org-popover-item')
  orgBillingItem.href = '/settings/billing'
  orgBillingItem.setAttribute('role', 'menuitem')
  orgBillingItem.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeOrgPopover()
      closeMobileNav('main')
      options.onNavigate('/settings/billing')
    },
    { signal },
  )

  const orgHomeItem = el('a', 'Landing Page', 'vf-org-popover-item')
  orgHomeItem.href = '/'
  orgHomeItem.setAttribute('role', 'menuitem')
  orgHomeItem.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeOrgPopover()
      closeMobileNav('main')
      options.onNavigate('/')
    },
    { signal },
  )

  const orgGhItem = el('a', 'Install GitHub App', 'vf-org-popover-item')
  orgGhItem.href = GITHUB_APP_INSTALL_URL
  orgGhItem.target = '_blank'
  orgGhItem.rel = 'noopener noreferrer'
  orgGhItem.setAttribute('role', 'menuitem')
  orgGhItem.addEventListener(
    'click',
    () => {
      markOnboardingMilestone('githubAppOrCliOpened')
    },
    { signal },
  )
  orgGhItem.append(createIcon('external'))

  orgPopover.append(orgActiveRow, orgReposItem, orgSettingsItem, orgBillingItem, orgHomeItem, orgGhItem)
  orgWrap.append(orgButton, orgPopover)

  let orgOpen = false
  function closeOrgPopover(): void {
    if (!orgOpen) return
    orgOpen = false
    orgPopover.hidden = true
    orgButton.setAttribute('aria-expanded', 'false')
  }
  orgButton.addEventListener(
    'click',
    (event) => {
      event.stopPropagation()
      orgOpen = !orgOpen
      orgPopover.hidden = !orgOpen
      orgButton.setAttribute('aria-expanded', orgOpen ? 'true' : 'false')
    },
    { signal },
  )
  document.addEventListener(
    'click',
    (event) => {
      if (orgOpen && !orgWrap.contains(event.target as Node)) {
        closeOrgPopover()
      }
    },
    { signal },
  )

  const collapseBtn = el('button', undefined, 'vf-icon-button vf-sidebar-collapse-btn') as HTMLButtonElement
  collapseBtn.type = 'button'
  collapseBtn.setAttribute('aria-controls', 'vf-sidebar-nav')

  const closeNavBtn = el('button', undefined, 'vf-icon-button vf-sidebar-close') as HTMLButtonElement
  closeNavBtn.type = 'button'
  closeNavBtn.setAttribute('aria-label', 'Close navigation menu')
  closeNavBtn.append(createIcon('close'))

  sidebarHeader.append(orgWrap, collapseBtn, closeNavBtn)

  // Slim Search Ctrl K pill button
  const searchWrap = el('div', undefined, 'vf-sidebar-search-wrap')
  const searchTrigger = el('button', undefined, 'vf-sidebar-search-btn') as HTMLButtonElement
  searchTrigger.type = 'button'
  searchTrigger.setAttribute('aria-label', 'Search navigation and commands (Ctrl+K)')
  searchTrigger.setAttribute('aria-keyshortcuts', 'Control+K Meta+K')
  searchTrigger.title = 'Search (Ctrl K)'
  searchTrigger.append(
    createIcon('search'),
    el('span', 'Search', 'vf-sidebar-search-label'),
    el('kbd', 'Ctrl K', 'vf-kbd'),
  )
  searchWrap.append(searchTrigger)

  const nav = el('nav', undefined, 'vf-sidebar-nav')
  nav.setAttribute('aria-label', 'Primary')

  // Quick Docs button + compact Theme Toggle button (injected into compact bottom utility group)
  const quickDocsBtn = el('button', undefined, 'vf-nav-item vf-nav-action') as HTMLButtonElement
  quickDocsBtn.type = 'button'
  quickDocsBtn.dataset.action = 'open-quick-docs'
  quickDocsBtn.title = 'Quick Docs'
  quickDocsBtn.setAttribute('aria-haspopup', 'dialog')
  quickDocsBtn.setAttribute('aria-expanded', 'false')
  quickDocsBtn.setAttribute('aria-controls', 'vf-quick-docs-drawer')
  quickDocsBtn.append(createIcon('docs'), el('span', 'Quick Docs', 'vf-nav-item-label'))

  const themeToggleBtn = el('button', undefined, 'vf-icon-button vf-theme-toggle') as HTMLButtonElement
  themeToggleBtn.type = 'button'
  themeToggleBtn.dataset.action = 'toggle-theme'

  function syncThemeUi(): void {
    shell.dataset.theme = dashboardTheme
    shell.setAttribute('data-theme', dashboardTheme)
    const label = dashboardTheme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'
    themeToggleBtn.setAttribute('aria-label', label)
    themeToggleBtn.title = label
    themeToggleBtn.replaceChildren(createIcon(dashboardTheme === 'dark' ? 'sun' : 'moon'))
  }

  let themeSwitchRaf: number | null = null

  function cancelThemeSwitchRaf(): void {
    if (themeSwitchRaf !== null) {
      if (typeof cancelAnimationFrame === 'function') {
        cancelAnimationFrame(themeSwitchRaf)
      }
      themeSwitchRaf = null
    }
  }

  signal.addEventListener(
    'abort',
    () => {
      cancelThemeSwitchRaf()
      shell.classList.remove('is-theme-switching')
    },
    { once: true },
  )

  function toggleDashboardTheme(): void {
    cancelThemeSwitchRaf()
    shell.classList.add('is-theme-switching')
    dashboardTheme = dashboardTheme === 'dark' ? 'light' : 'dark'
    writeDashboardTheme(dashboardTheme)
    syncThemeUi()
    // Flush style & layout while transitions are suppressed so surfaces and text flip on the same frame
    void shell.offsetHeight
    if (typeof requestAnimationFrame === 'function') {
      themeSwitchRaf = requestAnimationFrame(() => {
        themeSwitchRaf = requestAnimationFrame(() => {
          themeSwitchRaf = null
          shell.classList.remove('is-theme-switching')
        })
      })
    } else {
      shell.classList.remove('is-theme-switching')
    }
  }

  themeToggleBtn.addEventListener('click', toggleDashboardTheme, { signal })
  syncThemeUi()

  for (const group of SHELL_NAV_GROUPS) {
    const groupWrap = el('div', undefined, 'vf-nav-group')
    if (group.dividerBefore) groupWrap.classList.add('has-divider-before')
    if (group.section === 'secondary') groupWrap.classList.add('is-secondary')

    if (!group.hideLabel) {
      groupWrap.append(el('p', group.label, 'vf-nav-group-label'))
    }

    const list = el('ul', undefined, 'vf-nav-list')
    list.setAttribute('aria-label', group.label)

    for (const item of group.items) {
      const li = el('li')
      const link = el('a', undefined, 'vf-nav-item')
      link.href = item.href
      link.dataset.navId = item.id
      link.title = item.label
      if (item.id === activeNavId) {
        link.classList.add('is-active')
        link.setAttribute('aria-current', 'page')
      }
      link.append(createIcon(item.icon), el('span', item.label, 'vf-nav-item-label'))
      link.addEventListener(
        'click',
        (event) => {
          if (!isPlainPrimaryClick(event)) return
          event.preventDefault()
          closeMobileNav('main')
          options.onNavigate(item.href)
        },
        { signal },
      )
      li.append(link)
      list.append(li)
    }

    if (group.section === 'secondary') {
      const docsLi = el('li', undefined, 'vf-nav-utility-row')
      docsLi.append(quickDocsBtn, themeToggleBtn)
      list.append(docsLi)
    }

    groupWrap.append(list)
    nav.append(groupWrap)
  }

  const sidebarFooter = el('div', undefined, 'vf-sidebar-footer')
  const userCardSlot = el('div', undefined, 'vf-sidebar-account-slot')
  let signingOut = false
  let accountRenderController: AbortController | null = null
  signal.addEventListener(
    'abort',
    () => {
      accountRenderController?.abort()
    },
    { once: true },
  )

  function renderAccountArea(activeUser: AuthUser | null, hydrated: boolean): void {
    accountRenderController?.abort()
    accountRenderController = new AbortController()
    const accountSignal = accountRenderController.signal

    if (activeUser) {
      const rawSlug =
        typeof activeUser.workspace_slug === 'string' ? activeUser.workspace_slug.trim() : ''
      const rawUserEmail = typeof activeUser.email === 'string' ? activeUser.email.trim() : ''
      const workspaceName = rawSlug || 'personal'
      const safePlan = normalizePlan(activeUser.plan)
      const planText = `${planDisplayLabel(safePlan)} plan`
      orgNameEl.textContent = workspaceName
      orgSubEl.textContent = planText
      orgButton.title = `${workspaceName} — ${planText}`
      orgActiveName.textContent = rawSlug || rawUserEmail || 'personal'
      orgActiveSub.textContent = planText
    } else if (!hydrated) {
      orgNameEl.textContent = 'Veriforge'
      orgSubEl.textContent = 'Loading workspace…'
      orgButton.title = 'Loading workspace…'
      orgActiveName.textContent = 'Veriforge'
      orgActiveSub.textContent = 'Loading workspace…'

      const loadingPill = el('div', undefined, 'vf-sidebar-auth-loading')
      loadingPill.setAttribute('role', 'status')
      loadingPill.setAttribute('aria-live', 'polite')
      const loadingDot = el('span', undefined, 'vf-sidebar-auth-loading-dot')
      loadingDot.setAttribute('aria-hidden', 'true')
      loadingPill.append(loadingDot, el('span', 'Loading workspace…', 'vf-sidebar-auth-loading-label'))
      userCardSlot.replaceChildren(loadingPill)
      return
    } else {
      orgNameEl.textContent = 'veriforgeai'
      orgSubEl.textContent = 'Open Workspace'
      orgButton.title = 'veriforgeai — Open Workspace'
      orgActiveName.textContent = 'veriforgeai'
      orgActiveSub.textContent = 'Open Workspace · Active'
    }

    if (!activeUser) {
      const signInPrompt = el('a', 'Sign In / Create Dashboard', 'vf-sidebar-signin-link')
      signInPrompt.href = '/login'
      signInPrompt.addEventListener(
        'click',
        (event) => {
          if (!isPlainPrimaryClick(event)) return
          event.preventDefault()
          closeMobileNav('main')
          options.onNavigate('/login')
        },
        { signal: accountSignal },
      )
      userCardSlot.replaceChildren(signInPrompt)
      return
    }

    const card = el('div', undefined, 'vf-sidebar-user')
    const topRow = el('div', undefined, 'vf-sidebar-user-top')
    const initials = userInitials(activeUser)
    const avatar = el('span', undefined, 'vf-sidebar-avatar')
    avatar.setAttribute('aria-hidden', 'true')
    const safeAvatarUrl = sanitizeAvatarUrl(activeUser.avatar_url)
    if (safeAvatarUrl) {
      const img = document.createElement('img')
      img.className = 'vf-avatar-img'
      img.alt = ''
      img.width = 32
      img.height = 32
      img.referrerPolicy = 'no-referrer'
      img.decoding = 'async'
      img.setAttribute('alt', '')
      img.setAttribute('width', '32')
      img.setAttribute('height', '32')
      img.setAttribute('referrerpolicy', 'no-referrer')
      const fallbackToInitials = () => {
        if (typeof img.remove === 'function') img.remove()
        avatar.textContent = initials
      }
      img.addEventListener('error', fallbackToInitials, { once: true, signal: accountSignal })
      img.src = safeAvatarUrl
      img.setAttribute('src', safeAvatarUrl)
      avatar.append(img)
      if (img.complete === true && img.naturalWidth === 0) {
        fallbackToInitials()
      }
    } else {
      avatar.textContent = initials
    }

    const info = el('div', undefined, 'vf-sidebar-user-meta')
    const nameRow = el('div', undefined, 'vf-sidebar-user-name-row')
    const identityGroup = el('div', undefined, 'vf-sidebar-user-identity')
    const rawName = typeof activeUser.display_name === 'string' ? activeUser.display_name.trim() : ''
    const rawEmail = typeof activeUser.email === 'string' ? activeUser.email.trim() : ''
    const displayName = rawName || rawEmail.split('@')[0]?.trim() || 'User'
    const safePlan = normalizePlan(activeUser.plan)
    identityGroup.append(
      el('span', displayName, 'vf-sidebar-user-name'),
      el('span', planDisplayLabel(safePlan), `vf-plan-pill vf-sidebar-plan-pill is-${safePlan}`),
    )

    const signOutBtn = el('button', undefined, 'vf-sidebar-signout') as HTMLButtonElement
    signOutBtn.type = 'button'
    signOutBtn.disabled = signingOut
    signOutBtn.setAttribute('aria-label', 'Sign out')
    signOutBtn.title = 'Sign out'
    const signOutLabel = el('span', signingOut ? 'Signing out…' : 'Sign out', 'vf-sr-only vf-sidebar-signout-label')
    signOutBtn.append(createIcon('logout'), signOutLabel)
    signOutBtn.addEventListener(
      'click',
      () => {
        if (signingOut) return
        signingOut = true
        signOutBtn.disabled = true
        signOutLabel.textContent = 'Signing out…'
        let action: Promise<unknown>
        if (options.onSignOut) {
          try {
            action = Promise.resolve(options.onSignOut())
          } catch (error) {
            action = Promise.reject(error)
          }
        } else {
          action = logoutAccount().then(() => {
            options.onNavigate('/login')
          })
        }
        void action
          .catch(() => {
            // Swallow sign-out failure cleanly after resetting button interactivity so no unhandled rejection leaks.
          })
          .finally(() => {
            signingOut = false
            if (!signal.aborted) {
              signOutBtn.disabled = false
              signOutLabel.textContent = 'Sign out'
            }
          })
      },
      { signal: accountSignal },
    )

    nameRow.append(identityGroup)
    const emailEl = el('span', rawEmail, 'vf-sidebar-user-email')
    info.append(nameRow, emailEl)
    topRow.append(avatar, info, signOutBtn)

    card.append(topRow)
    userCardSlot.replaceChildren(card)
  }

  const initialUser = options.user !== undefined ? options.user : getCachedAuthUser()
  const initialHydrated = options.user !== undefined ? true : isAuthHydrated()
  renderAccountArea(initialUser, initialHydrated)
  if (options.user === undefined) {
    const unsubAuth = subscribeAuthState((nextUser) => {
      if (!signal.aborted) renderAccountArea(nextUser, isAuthHydrated())
    })
    signal.addEventListener('abort', unsubAuth, { once: true })
  }

  sidebarFooter.append(userCardSlot)
  sidebar.append(sidebarHeader, searchWrap, nav, sidebarFooter)

  function syncSidebarCollapseUi(): void {
    shell.classList.toggle('is-sidebar-collapsed', sidebarCollapsed)
    shell.dataset.sidebarCollapsed = sidebarCollapsed ? 'true' : 'false'
    collapseBtn.setAttribute('aria-expanded', sidebarCollapsed ? 'false' : 'true')
    const label = sidebarCollapsed ? 'Expand sidebar' : 'Collapse sidebar'
    collapseBtn.setAttribute('aria-label', label)
    collapseBtn.title = label
    collapseBtn.replaceChildren(createIcon(sidebarCollapsed ? 'expand' : 'collapse'))
  }

  function toggleSidebarCollapse(): void {
    sidebarCollapsed = !sidebarCollapsed
    writeSidebarCollapsed(sidebarCollapsed)
    syncSidebarCollapseUi()
  }

  collapseBtn.addEventListener('click', toggleSidebarCollapse, { signal })
  syncSidebarCollapseUi()

  // Right column: framed rounded white sheet with topbar + optional sub-tabs + main content
  const workspaceCol = el('div', undefined, 'vf-shell-body vf-main-sheet')

  const topbar = el('header', undefined, 'vf-topbar')
  const topbarLeft = el('div', undefined, 'vf-topbar-left')

  const menuBtn = el('button', undefined, 'vf-icon-button vf-mobile-menu-btn') as HTMLButtonElement
  menuBtn.type = 'button'
  menuBtn.setAttribute('aria-label', 'Open navigation menu')
  menuBtn.setAttribute('aria-controls', 'vf-sidebar-nav')
  menuBtn.setAttribute('aria-expanded', 'false')
  menuBtn.append(createIcon('menu'))

  const titleGroup = el('div', undefined, 'vf-topbar-title-group')
  const breadcrumb = el('span', meta.eyebrow, 'vf-topbar-eyebrow')
  const topbarTitle = el('span', meta.title, 'vf-topbar-title')
  titleGroup.append(breadcrumb, topbarTitle)

  topbarLeft.append(menuBtn, titleGroup)

  topbar.append(topbarLeft)
  workspaceCol.append(topbar)

  // Horizontal sub-tab strip for unified Security & Settings hubs
  if (subTabs.length > 0) {
    const subTabsNav = el('nav', undefined, 'vf-subtabs-bar vf-subbar')
    subTabsNav.setAttribute(
      'aria-label',
      activeNavId === 'secure'
        ? 'Security views'
        : activeNavId === 'settings'
          ? 'Settings views'
          : 'Section views',
    )
    const subTabsList = el('div', undefined, 'vf-subtabs-list')
    for (const tab of subTabs) {
      const tabLink = el('a', undefined, 'vf-subtab')
      tabLink.href = tab.href
      tabLink.dataset.subtabId = tab.id
      if (tab.isActive) {
        tabLink.classList.add('is-active')
        tabLink.setAttribute('aria-current', 'page')
      }
      tabLink.append(el('span', tab.label))
      tabLink.addEventListener(
        'click',
        (event) => {
          if (!isPlainPrimaryClick(event)) return
          event.preventDefault()
          options.onNavigate(tab.href)
        },
        { signal },
      )
      subTabsList.append(tabLink)
    }
    subTabsNav.append(subTabsList)
    workspaceCol.append(subTabsNav)
  }

  const main = el('main', undefined, 'vf-shell-main vf-content')
  main.id = 'vf-main-content'
  main.tabIndex = -1

  workspaceCol.append(main)

  // In-Dashboard Quick Reference & CLI Slide-Over Drawer
  const docsBackdrop = el('div', undefined, 'vf-docs-drawer-backdrop')
  docsBackdrop.dataset.quickDocsBackdrop = 'true'
  docsBackdrop.hidden = true

  const docsDrawer = el('aside', undefined, 'vf-docs-drawer')
  docsDrawer.id = 'vf-quick-docs-drawer'
  docsDrawer.dataset.quickDocsDrawer = 'true'
  docsDrawer.setAttribute('role', 'dialog')
  docsDrawer.setAttribute('aria-modal', 'true')
  docsDrawer.setAttribute('aria-label', 'Quick Reference & CLI')

  const docsHeader = el('div', undefined, 'vf-docs-drawer-head')
  const docsTitleWrap = el('div', undefined, 'vf-docs-drawer-title-wrap')
  docsTitleWrap.append(
    el('h2', 'Quick Reference & CLI', 'vf-docs-drawer-title'),
    el('p', 'Copy CLI, MCP, SDK, and Open API commands without leaving your workspace.', 'vf-docs-drawer-subtitle'),
  )
  const docsCloseBtn = el('button', undefined, 'vf-icon-button vf-docs-drawer-close') as HTMLButtonElement
  docsCloseBtn.type = 'button'
  docsCloseBtn.dataset.action = 'close-quick-docs'
  docsCloseBtn.setAttribute('aria-label', 'Close Quick Docs drawer')
  docsCloseBtn.append(createIcon('close'))
  docsHeader.append(docsTitleWrap, docsCloseBtn)

  const docsBody = el('div', undefined, 'vf-docs-drawer-body')
  const docsFocusableControls: HTMLElement[] = [docsCloseBtn]
  for (const snippet of QUICK_DOCS_SNIPPETS) {
    const section = el('div', undefined, 'vf-docs-drawer-item')
    const rowHead = el('div', undefined, 'vf-docs-drawer-item-head')
    rowHead.append(el('span', snippet.title, 'vf-docs-drawer-item-title'))

    const copyBtn = el('button', 'Copy', 'vf-docs-copy-btn') as HTMLButtonElement
    copyBtn.type = 'button'
    copyBtn.dataset.copySnippet = snippet.id
    copyBtn.setAttribute('aria-label', `Copy ${snippet.title}`)
    docsFocusableControls.push(copyBtn)
    let resetTimer: ReturnType<typeof setTimeout> | undefined
    signal.addEventListener(
      'abort',
      () => {
        if (resetTimer !== undefined) {
          clearTimeout(resetTimer)
          resetTimer = undefined
        }
      },
      { once: true },
    )
    copyBtn.addEventListener(
      'click',
      () => {
        void (async () => {
          try {
            if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
              await navigator.clipboard.writeText(snippet.command)
              if (signal.aborted) return
              copyBtn.textContent = 'Copied'
              markOnboardingMilestone('githubAppOrCliOpened')
              showToast(`${snippet.title} copied`, 'ok')
              if (resetTimer !== undefined) clearTimeout(resetTimer)
              resetTimer = setTimeout(() => {
                resetTimer = undefined
                if (!signal.aborted) copyBtn.textContent = 'Copy'
              }, 1600)
              return
            }
          } catch {
            // Fall through to feedback message
          }
          if (signal.aborted) return
          copyBtn.textContent = 'Select'
          showToast('Clipboard unavailable — select command to copy', 'error')
          if (resetTimer !== undefined) clearTimeout(resetTimer)
          resetTimer = setTimeout(() => {
            resetTimer = undefined
            if (!signal.aborted) copyBtn.textContent = 'Copy'
          }, 1600)
        })()
      },
      { signal },
    )
    rowHead.append(copyBtn)

    const desc = el('p', snippet.description, 'vf-docs-drawer-item-desc')
    const codeBlock = el('pre', snippet.command, 'vf-docs-drawer-pre')
    section.append(rowHead, desc, codeBlock)
    docsBody.append(section)
  }

  const docsShortcutsSection = el('div', undefined, 'vf-docs-drawer-item')
  docsShortcutsSection.append(
    el('span', 'Shortcuts & Integrations', 'vf-docs-drawer-item-title'),
    el('p', 'Press Ctrl+K anywhere to jump between views, review rules, security scans, or billing.', 'vf-docs-drawer-item-desc'),
  )
  const docsQuickLinks = el('div', undefined, 'vf-docs-drawer-quicklinks')
  const drawerGhLink = el('a', 'Install GitHub App ↗', 'vf-docs-drawer-inline-link')
  drawerGhLink.href = GITHUB_APP_INSTALL_URL
  drawerGhLink.target = '_blank'
  drawerGhLink.rel = 'noopener noreferrer'
  drawerGhLink.addEventListener(
    'click',
    () => {
      markOnboardingMilestone('githubAppOrCliOpened')
    },
    { signal },
  )
  const drawerRepoLink = el('a', 'GitHub Repo ↗', 'vf-docs-drawer-inline-link')
  drawerRepoLink.href = GITHUB_REPO_URL
  drawerRepoLink.target = '_blank'
  drawerRepoLink.rel = 'noopener noreferrer'
  const drawerPricingLink = el('a', 'Pricing & Limits', 'vf-docs-drawer-inline-link')
  drawerPricingLink.href = '/pricing'
  drawerPricingLink.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeQuickDocs('main')
      options.onNavigate('/pricing')
    },
    { signal },
  )
  const drawerEvalLink = el('a', 'Eval Benchmarks', 'vf-docs-drawer-inline-link')
  drawerEvalLink.href = '/eval'
  drawerEvalLink.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeQuickDocs('main')
      options.onNavigate('/eval')
    },
    { signal },
  )
  docsQuickLinks.append(drawerGhLink, drawerRepoLink, drawerPricingLink, drawerEvalLink)
  docsShortcutsSection.append(docsQuickLinks)
  docsBody.append(docsShortcutsSection)

  const docsFooter = el('div', undefined, 'vf-docs-drawer-footer')
  const fullDocsLink = el('a', 'Open full Docs ↗', 'vf-docs-drawer-full-link')
  fullDocsLink.href = '/docs'
  fullDocsLink.dataset.action = 'open-full-docs'
  fullDocsLink.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeQuickDocs('main')
      options.onNavigate('/docs')
    },
    { signal },
  )
  docsFooter.append(fullDocsLink, el('span', 'Esc to close', 'vf-docs-drawer-hint'))
  docsFocusableControls.push(drawerGhLink, drawerRepoLink, drawerPricingLink, drawerEvalLink, fullDocsLink)

  docsDrawer.append(docsHeader, docsBody, docsFooter)
  docsBackdrop.append(docsDrawer)

  let quickDocsOpen = false
  let docsPreviouslyFocused: HTMLElement | null = null

  function resolveSafeFocusReturn(candidate: HTMLElement | null): HTMLElement | null {
    if (!candidate || candidate.hidden) return null
    if (
      typeof document !== 'undefined' &&
      (candidate === document.body || candidate === document.documentElement)
    ) {
      return null
    }
    if ('isConnected' in candidate && candidate.isConnected === false) return null
    if ((candidate as HTMLElement & { disabled?: boolean }).disabled) return null
    if (
      (typeof docsBackdrop.contains === 'function' && docsBackdrop.contains(candidate)) ||
      (typeof paletteBackdrop.contains === 'function' && paletteBackdrop.contains(candidate)) ||
      (typeof orgPopover.contains === 'function' && orgPopover.contains(candidate)) ||
      (sidebar.inert && typeof sidebar.contains === 'function' && sidebar.contains(candidate))
    ) {
      return null
    }
    let ancestor: HTMLElement | null = candidate.parentElement ?? null
    while (ancestor) {
      if (ancestor.hidden || ancestor.inert || ancestor.getAttribute?.('aria-hidden') === 'true') {
        return null
      }
      ancestor = ancestor.parentElement ?? null
    }
    return candidate
  }

  function openQuickDocs(priorFocusOverride?: HTMLElement | null): void {
    if (quickDocsOpen) return
    const capturedFocus = resolveSafeFocusReturn(
      priorFocusOverride ??
        (paletteOpen ? previouslyFocused : null) ??
        (document.activeElement instanceof HTMLElement ? document.activeElement : null),
    )
    closeOrgPopover()
    closePalette(false)
    closeMobileNav('none')
    docsPreviouslyFocused = capturedFocus
    quickDocsOpen = true
    docsBackdrop.hidden = false
    quickDocsBtn.setAttribute('aria-expanded', 'true')
    quickDocsBtn.classList.add('is-active')
    docsCloseBtn.focus()
  }

  function closeQuickDocs(focusMode: 'restore' | 'main' | 'none' = 'restore'): void {
    if (!quickDocsOpen) return
    quickDocsOpen = false
    docsBackdrop.hidden = true
    quickDocsBtn.setAttribute('aria-expanded', 'false')
    quickDocsBtn.classList.remove('is-active')
    if (focusMode === 'restore') {
      const target =
        resolveSafeFocusReturn(docsPreviouslyFocused) ??
        (sidebar.inert ? menuBtn : quickDocsBtn)
      target.focus()
    } else if (focusMode === 'main') {
      main.focus()
    }
    docsPreviouslyFocused = null
  }

  quickDocsBtn.addEventListener(
    'click',
    () => {
      if (quickDocsOpen) closeQuickDocs('restore')
      else openQuickDocs()
    },
    { signal },
  )
  docsCloseBtn.addEventListener('click', () => closeQuickDocs('restore'), { signal })
  docsBackdrop.addEventListener(
    'click',
    (event) => {
      if (event.target === docsBackdrop) {
        closeQuickDocs('restore')
      }
    },
    { signal },
  )

  // Command Palette Modal (Ctrl+K / Cmd+K)
  const paletteBackdrop = el('div', undefined, 'vf-cmdk-backdrop')
  paletteBackdrop.hidden = true

  const paletteDialog = el('div', undefined, 'vf-cmdk-dialog')
  paletteDialog.setAttribute('role', 'dialog')
  paletteDialog.setAttribute('aria-modal', 'true')
  paletteDialog.setAttribute('aria-label', 'Command palette')

  const paletteHeader = el('div', undefined, 'vf-cmdk-input-row')
  const paletteInput = el('input', undefined, 'vf-cmdk-input') as HTMLInputElement
  paletteInput.type = 'search'
  paletteInput.placeholder = 'Jump to a page, scope, docs, or action…'
  paletteInput.setAttribute('role', 'combobox')
  paletteInput.setAttribute('aria-expanded', 'true')
  paletteInput.setAttribute('aria-controls', 'vf-cmdk-list')
  paletteInput.setAttribute('aria-autocomplete', 'list')
  paletteInput.autocomplete = 'off'

  const paletteCloseBtn = el('button', 'Esc', 'vf-cmdk-close') as HTMLButtonElement
  paletteCloseBtn.type = 'button'
  paletteCloseBtn.setAttribute('aria-label', 'Close command palette')
  paletteCloseBtn.addEventListener('click', () => closePalette(true), { signal })
  paletteHeader.append(createIcon('search'), paletteInput, paletteCloseBtn)

  const paletteList = el('ul', undefined, 'vf-cmdk-list')
  paletteList.id = 'vf-cmdk-list'
  paletteList.setAttribute('role', 'listbox')

  const paletteFooter = el('div', undefined, 'vf-cmdk-footer')
  paletteFooter.append(
    el('span', '↑↓ navigate · Enter select · Esc close'),
    el('span', 'Jump to any workspace view or action'),
  )

  paletteDialog.append(paletteHeader, paletteList, paletteFooter)
  paletteBackdrop.append(paletteDialog)

  let paletteOpen = false
  let paletteItems: readonly CommandPaletteItem[] = []
  let paletteActiveIndex = 0
  let previouslyFocused: HTMLElement | null = null

  function executePaletteItem(item: CommandPaletteItem): void {
    if (item.action === 'toggle-sidebar') {
      closePalette(false)
      toggleSidebarCollapse()
      if (mobileMedia?.matches) {
        menuBtn.focus()
      } else {
        collapseBtn.focus()
      }
      return
    }
    if (item.action === 'toggle-theme') {
      closePalette(false)
      toggleDashboardTheme()
      if (mobileMedia?.matches && sidebar.inert) {
        menuBtn.focus()
      } else {
        themeToggleBtn.focus()
      }
      return
    }
    if (item.action === 'open-quick-docs') {
      const handoffFocus = resolveSafeFocusReturn(previouslyFocused)
      closePalette(false)
      openQuickDocs(handoffFocus)
      return
    }
    closePalette(false)
    if (item.href) {
      closeMobileNav('main')
      options.onNavigate(item.href)
    }
  }

  function renderPaletteList(): void {
    paletteItems = filterCommandPaletteItems(
      buildCommandPaletteItems(sidebarCollapsed, dashboardTheme),
      paletteInput.value,
    )
    if (paletteActiveIndex >= paletteItems.length) {
      paletteActiveIndex = 0
    }
    paletteList.replaceChildren()

    if (paletteItems.length === 0) {
      const empty = el('li', 'No matching routes or actions.', 'vf-cmdk-empty')
      paletteList.append(empty)
      paletteInput.removeAttribute('aria-activedescendant')
      return
    }

    paletteItems.forEach((item, index) => {
      const li = el('li', undefined, 'vf-cmdk-option')
      li.id = `vf-cmdk-opt-${item.id}`
      li.setAttribute('role', 'option')
      const isSelected = index === paletteActiveIndex
      li.setAttribute('aria-selected', isSelected ? 'true' : 'false')
      li.classList.toggle('is-selected', isSelected)

      const left = el('div', undefined, 'vf-cmdk-option-copy')
      const titleRow = el('div', undefined, 'vf-cmdk-option-title')
      titleRow.append(el('span', item.label, 'vf-cmdk-option-label'))
      left.append(titleRow, el('span', item.description, 'vf-cmdk-option-desc'))

      const right = el('div', undefined, 'vf-cmdk-option-meta')
      right.append(el('span', item.section, 'vf-cmdk-option-section'))
      if (item.href) {
        right.append(el('span', item.href, 'vf-cmdk-option-path'))
      }

      li.append(left, right)
      li.addEventListener(
        'mouseenter',
        () => {
          paletteActiveIndex = index
          syncPaletteSelection()
        },
        { signal },
      )
      li.addEventListener(
        'click',
        () => {
          executePaletteItem(item)
        },
        { signal },
      )
      paletteList.append(li)
    })

    const activeItem = paletteItems[paletteActiveIndex]
    if (activeItem) {
      paletteInput.setAttribute('aria-activedescendant', `vf-cmdk-opt-${activeItem.id}`)
    }
  }

  function syncPaletteSelection(): void {
    const children = Array.from(paletteList.children)
    children.forEach((child, idx) => {
      const selected = idx === paletteActiveIndex
      child.classList.toggle('is-selected', selected)
      child.setAttribute('aria-selected', selected ? 'true' : 'false')
    })
    const activeChild = children[paletteActiveIndex] as HTMLElement | undefined
    activeChild?.scrollIntoView?.({ block: 'nearest' })
    const activeItem = paletteItems[paletteActiveIndex]
    if (activeItem) {
      paletteInput.setAttribute('aria-activedescendant', `vf-cmdk-opt-${activeItem.id}`)
    }
  }

  function openPalette(): void {
    if (paletteOpen) return
    const capturedFocus = resolveSafeFocusReturn(
      (quickDocsOpen ? docsPreviouslyFocused : null) ??
        (document.activeElement instanceof HTMLElement ? document.activeElement : null),
    )
    closeOrgPopover()
    closeQuickDocs('none')
    previouslyFocused = capturedFocus
    paletteOpen = true
    paletteBackdrop.hidden = false
    paletteInput.value = ''
    paletteActiveIndex = 0
    renderPaletteList()
    paletteInput.focus()
  }

  function closePalette(restoreFocus = true): void {
    if (!paletteOpen) return
    paletteOpen = false
    paletteBackdrop.hidden = true
    if (restoreFocus) {
      const target = resolveSafeFocusReturn(previouslyFocused)
      if (target) {
        target.focus()
      } else {
        main.focus()
      }
    }
    previouslyFocused = null
  }

  searchTrigger.addEventListener('click', openPalette, { signal })
  paletteBackdrop.addEventListener(
    'click',
    (event) => {
      if (event.target === paletteBackdrop) {
        closePalette(true)
      }
    },
    { signal },
  )
  paletteInput.addEventListener(
    'input',
    () => {
      paletteActiveIndex = 0
      renderPaletteList()
    },
    { signal },
  )
  paletteInput.addEventListener(
    'keydown',
    (event) => {
      if (event.key === 'ArrowDown') {
        event.preventDefault()
        if (paletteItems.length > 0) {
          paletteActiveIndex = (paletteActiveIndex + 1) % paletteItems.length
          syncPaletteSelection()
        }
      } else if (event.key === 'ArrowUp') {
        event.preventDefault()
        if (paletteItems.length > 0) {
          paletteActiveIndex = (paletteActiveIndex - 1 + paletteItems.length) % paletteItems.length
          syncPaletteSelection()
        }
      } else if (event.key === 'Enter') {
        event.preventDefault()
        const selected = paletteItems[paletteActiveIndex]
        if (selected) executePaletteItem(selected)
      }
    },
    { signal },
  )

  shell.append(skipLink, backdrop, sidebar, workspaceCol, docsBackdrop, paletteBackdrop)
  root.replaceChildren(shell)

  let mobileOpen = false
  const mobileMedia =
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(max-width: 900px)')
      : undefined

  function syncSidebarInteractivity(): void {
    const isMobileViewport = mobileMedia ? mobileMedia.matches : false
    const hiddenFromKeyboard = isMobileViewport && !mobileOpen
    sidebar.inert = hiddenFromKeyboard
    if (hiddenFromKeyboard) {
      sidebar.setAttribute('aria-hidden', 'true')
    } else {
      sidebar.removeAttribute('aria-hidden')
    }
  }

  function openMobileNav(): void {
    mobileOpen = true
    sidebar.classList.add('is-open')
    backdrop.hidden = false
    menuBtn.setAttribute('aria-expanded', 'true')
    syncSidebarInteractivity()
    closeNavBtn.focus()
  }

  function closeMobileNav(focusTarget: 'none' | 'trigger' | 'main' = 'main'): void {
    if (!mobileOpen) return
    mobileOpen = false
    sidebar.classList.remove('is-open')
    backdrop.hidden = true
    menuBtn.setAttribute('aria-expanded', 'false')
    syncSidebarInteractivity()
    if (focusTarget === 'trigger') {
      menuBtn.focus()
    } else if (focusTarget === 'main') {
      main.focus()
    } else if (focusTarget === 'none' && typeof document !== 'undefined') {
      const active = document.activeElement as HTMLElement | null
      const activeInMobileDrawer =
        active !== null &&
        (active === closeNavBtn ||
          active === sidebar ||
          (typeof sidebar.contains === 'function' && sidebar.contains(active)))
      if (activeInMobileDrawer) {
        if (typeof active.blur === 'function') {
          active.blur()
        }
        if (typeof main.focus === 'function') {
          main.tabIndex = -1
          main.setAttribute('tabindex', '-1')
          main.focus()
        }
      }
    }
  }

  syncSidebarInteractivity()
  if (mobileMedia) {
    const onViewportChange = (): void => {
      if (!mobileMedia.matches && mobileOpen) {
        closeMobileNav('none')
      } else {
        syncSidebarInteractivity()
      }
    }
    mobileMedia.addEventListener('change', onViewportChange, { signal })
  }

  menuBtn.addEventListener(
    'click',
    () => {
      if (mobileOpen) closeMobileNav('trigger')
      else openMobileNav()
    },
    { signal },
  )

  closeNavBtn.addEventListener('click', () => closeMobileNav('trigger'), { signal })
  backdrop.addEventListener('click', () => closeMobileNav('trigger'), { signal })

  window.addEventListener(
    'keydown',
    (event) => {
      if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        if (paletteOpen) closePalette(true)
        else openPalette()
        return
      }
      if (paletteOpen && event.key === 'Tab') {
        event.preventDefault()
        const focusables: HTMLElement[] = [paletteInput, paletteCloseBtn]
        const currentIdx = focusables.indexOf(document.activeElement as HTMLElement)
        if (event.shiftKey) {
          const prevIdx = currentIdx <= 0 ? focusables.length - 1 : currentIdx - 1
          focusables[prevIdx]?.focus()
        } else {
          const nextIdx = currentIdx < 0 || currentIdx >= focusables.length - 1 ? 0 : currentIdx + 1
          focusables[nextIdx]?.focus()
        }
        return
      }
      if (quickDocsOpen && event.key === 'Tab') {
        event.preventDefault()
        const focusables = docsFocusableControls.filter((node) => !node.hidden)
        const currentIdx = focusables.indexOf(document.activeElement as HTMLElement)
        if (event.shiftKey) {
          const prevIdx = currentIdx <= 0 ? focusables.length - 1 : currentIdx - 1
          focusables[prevIdx]?.focus()
        } else {
          const nextIdx = currentIdx < 0 || currentIdx >= focusables.length - 1 ? 0 : currentIdx + 1
          focusables[nextIdx]?.focus()
        }
        return
      }
      if (event.key === 'Escape') {
        if (paletteOpen) {
          event.preventDefault()
          closePalette(true)
        } else if (quickDocsOpen) {
          event.preventDefault()
          closeQuickDocs('restore')
        } else if (orgOpen) {
          closeOrgPopover()
          orgButton.focus()
        } else if (mobileOpen) {
          closeMobileNav('trigger')
        }
      }
    },
    { signal },
  )

  let contentCleanup: void | (() => void)
  try {
    contentCleanup = options.mountContent(main)
  } catch (error) {
    controller.abort()
    throw error
  }

  return () => {
    controller.abort()
    if (typeof contentCleanup === 'function') {
      contentCleanup()
    }
  }
}

const DOCS_SECTION_ID_SET: ReadonlySet<string> = new Set([
  'overview',
  'getting-started',
  'how-review-works',
  'workspace-security',
  'cli-sdk-mcp',
  'api-reference',
  'github-app',
  'configuration',
  'limitations',
  'faq',
  'roadmap-mockups',
])

const DOCS_SECTION_ALIAS_MAP: ReadonlyMap<string, string> = new Map<string, string>([
  ['quickstart', 'getting-started'],
  ['methodology', 'how-review-works'],
  ['review', 'how-review-works'],
  ['citations', 'how-review-works'],
  ['bug-bank', 'how-review-works'],
  ['eval', 'how-review-works'],
  ['sandbox', 'workspace-security'],
  ['security', 'workspace-security'],
  ['secure', 'workspace-security'],
  ['cli', 'cli-sdk-mcp'],
  ['sdk', 'cli-sdk-mcp'],
  ['mcp', 'cli-sdk-mcp'],
  ['api', 'api-reference'],
  ['github', 'github-app'],
  ['config', 'configuration'],
  ['self-hosting', 'configuration'],
  ['roadmap', 'roadmap-mockups'],
  ['mockups', 'roadmap-mockups'],
  ['capabilities', 'roadmap-mockups'],
  ['dashboard-capabilities', 'roadmap-mockups'],
])

function resolveDocsSlugLightweight(slug: string | undefined): string | undefined {
  if (!slug) return undefined
  const clean = slug.trim().toLowerCase().replace(/^\/+|\/+$/g, '')
  if (!clean) return undefined
  if (DOCS_SECTION_ID_SET.has(clean)) return clean
  return DOCS_SECTION_ALIAS_MAP.get(clean)
}

/**
 * Lightweight pathname matcher used by the main entrypoint so static route
 * matching does not pull `landing.ts` or `docs-page.ts` into the entry bundle.
 */
export function resolveAppRoute(pathname: string): ShellRoute {
  if (pathname === '/') return { page: 'landing', notFound: false, pathname }
  if (pathname === '/pricing' || pathname === '/pricing/') return { page: 'pricing' }
  if (pathname === '/eval' || pathname === '/eval/') return { page: 'eval' }
  if (pathname === '/privacy' || pathname === '/privacy/') return { page: 'privacy' }
  if (pathname === '/support' || pathname === '/support/') return { page: 'support' }
  if (pathname === '/docs' || pathname === '/docs/') return { page: 'docs' }
  if (pathname.startsWith('/docs/')) {
    // Preserve exact parity with landing.ts routeForPath: empty trailing-slash slugs like "/docs//" return 404.
    const slug = pathname.slice('/docs/'.length).replace(/\/+$/, '')
    const sectionId = resolveDocsSlugLightweight(slug)
    if (sectionId) return { page: 'docs', sectionId }
    return { page: 'landing', notFound: true, pathname }
  }
  if (pathname === '/dashboard' || pathname === '/dashboard/') return { page: 'dashboard' }
  if (pathname === '/triage' || pathname === '/triage/') return { page: 'triage' }
  if (pathname === '/automations' || pathname === '/automations/') return { page: 'automations' }
  if (pathname === '/slack' || pathname === '/slack/') return { page: 'slack' }
  if (pathname === '/analytics' || pathname === '/analytics/') return { page: 'analytics' }
  if (pathname === '/review' || pathname === '/review/') return { page: 'review' }
  if (pathname === '/verify' || pathname === '/verify/') return { page: 'verify' }
  if (pathname === '/secure' || pathname === '/secure/') return { page: 'secure' }
  if (pathname === '/secure/attack-surface' || pathname === '/secure/attack-surface/') {
    return { page: 'secure-attack-surface' }
  }
  if (pathname === '/secure/supply-chain' || pathname === '/secure/supply-chain/') {
    return { page: 'secure-supply-chain' }
  }
  if (pathname === '/workspace' || pathname === '/workspace/') return { page: 'workspace' }
  if (pathname === '/missed-findings' || pathname === '/missed-findings/') {
    return { page: 'missed-findings' }
  }
  if (pathname === '/scopes' || pathname === '/scopes/') return { page: 'scopes' }
  if (pathname === '/settings' || pathname === '/settings/') return { page: 'settings' }
  if (pathname === '/settings/billing' || pathname === '/settings/billing/') {
    return { page: 'settings-billing' }
  }
  if (pathname === '/login' || pathname === '/login/') return { page: 'login' }
  if (pathname === '/signup' || pathname === '/signup/') return { page: 'signup' }
  if (pathname === '/forgot-password' || pathname === '/forgot-password/') {
    return { page: 'forgot-password' }
  }
  if (pathname === '/reset-password' || pathname === '/reset-password/') {
    return { page: 'reset-password' }
  }
  return { page: 'landing', notFound: true, pathname }
}

export const ROUTE_LOADER_DELAY_MS = 120

export type AsyncRouteCleanup = void | (() => void)

export type AsyncRouteLoadOptions = Readonly<{
  container: HTMLElement
  label: string
  fullPage?: boolean
  load: (signal: AbortSignal) => Promise<() => AsyncRouteCleanup>
  onMounted?: () => void
}>

export type AsyncRouteLoaderHooks = Readonly<{
  delayMs?: number
  setTimeoutFn?: (callback: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimeoutFn?: (handle: ReturnType<typeof setTimeout>) => void
}>

export type AsyncRouteLoader = Readonly<{
  beginNavigation: () => { token: number; signal: AbortSignal }
  registerCleanup: (token: number, cleanup: (() => void) | undefined) => void
  loadInto: (token: number, options: AsyncRouteLoadOptions) => Promise<boolean>
  navigate: (options: AsyncRouteLoadOptions) => Promise<boolean>
  currentToken: () => number
  dispose: () => void
}>

function renderRouteLoadingState(container: HTMLElement, label: string, fullPage: boolean): void {
  const wrap = el('div', undefined, fullPage ? 'vf-route-status vf-route-status--page' : 'vf-route-status')
  wrap.setAttribute('role', 'status')
  wrap.setAttribute('aria-live', 'polite')
  wrap.dataset.routeState = 'loading'

  const card = el('div', undefined, 'vf-route-status-card')
  const row = el('div', undefined, 'vf-route-status-row')
  const spinner = el('span', undefined, 'vf-route-spinner')
  spinner.setAttribute('aria-hidden', 'true')
  row.append(spinner, el('span', `Loading ${label}…`))
  card.append(row)
  wrap.append(card)
  container.replaceChildren(wrap)
}

function renderRouteErrorState(
  container: HTMLElement,
  label: string,
  fullPage: boolean,
  signal: AbortSignal,
  onRetry: () => void,
): void {
  const wrap = el('div', undefined, fullPage ? 'vf-route-status vf-route-status--page' : 'vf-route-status')
  wrap.setAttribute('role', 'alert')
  wrap.dataset.routeState = 'error'

  const card = el('section', undefined, 'vf-route-status-card')
  const title = el('h2', `Could not load ${label}`, 'vf-route-status-title')
  const desc = el(
    'p',
    'The view module failed to download. Check your connection or try loading again.',
    'vf-route-status-desc',
  )
  const retryBtn = el('button', 'Retry', 'vf-route-retry-btn')
  retryBtn.type = 'button'
  let retrying = false
  retryBtn.addEventListener(
    'click',
    () => {
      if (retrying) return
      retrying = true
      retryBtn.setAttribute('aria-disabled', 'true')
      onRetry()
    },
    { signal },
  )

  card.append(title, desc, retryBtn)
  wrap.append(card)
  container.replaceChildren(wrap)
}

export function createAsyncRouteLoader(hooks: AsyncRouteLoaderHooks = {}): AsyncRouteLoader {
  const delayMs = hooks.delayMs ?? ROUTE_LOADER_DELAY_MS
  const setTimeoutFn =
    hooks.setTimeoutFn ?? ((cb: () => void, ms: number) => globalThis.setTimeout(cb, ms))
  const clearTimeoutFn =
    hooks.clearTimeoutFn ?? ((handle: ReturnType<typeof setTimeout>) => globalThis.clearTimeout(handle))

  let navToken = 0
  let activeController: AbortController | undefined
  let activeCleanups: (() => void)[] = []
  let loadingTimer: ReturnType<typeof setTimeout> | undefined

  const clearLoadingTimer = (): void => {
    if (loadingTimer !== undefined) {
      clearTimeoutFn(loadingTimer)
      loadingTimer = undefined
    }
  }

  const safeRunCleanup = (cleanup: (() => void) | undefined): void => {
    if (!cleanup) return
    try {
      cleanup()
    } catch {
      // Isolate faulty route cleanup so outer shell teardown and next navigation still complete.
    }
  }

  const runCleanups = (): void => {
    const cleanups = activeCleanups
    activeCleanups = []
    for (let i = cleanups.length - 1; i >= 0; i -= 1) {
      safeRunCleanup(cleanups[i])
    }
  }

  const isCurrent = (token: number, signal: AbortSignal): boolean =>
    token === navToken && !signal.aborted

  const beginNavigation = (): { token: number; signal: AbortSignal } => {
    navToken += 1
    clearLoadingTimer()
    activeController?.abort()
    runCleanups()
    const controller = new AbortController()
    activeController = controller
    return { token: navToken, signal: controller.signal }
  }

  const registerCleanup = (token: number, cleanup: (() => void) | undefined): void => {
    if (!cleanup) return
    if (token !== navToken || activeController?.signal.aborted) {
      safeRunCleanup(cleanup)
      return
    }
    activeCleanups.push(cleanup)
  }

  const loadInto = (token: number, options: AsyncRouteLoadOptions): Promise<boolean> => {
    const controller = activeController
    if (!controller || !isCurrent(token, controller.signal)) {
      return Promise.resolve(false)
    }
    const { signal } = controller
    const fullPage = Boolean(options.fullPage)
    let attemptSeq = 0

    const attemptLoad = async (): Promise<boolean> => {
      if (!isCurrent(token, signal)) return false
      const myAttempt = ++attemptSeq
      clearLoadingTimer()

      const myTimer = setTimeoutFn(() => {
        if (loadingTimer === myTimer) loadingTimer = undefined
        if (!isCurrent(token, signal) || attemptSeq !== myAttempt) return
        renderRouteLoadingState(options.container, options.label, fullPage)
      }, delayMs)
      loadingTimer = myTimer

      try {
        const mountFn = await options.load(signal)
        if (loadingTimer === myTimer) clearLoadingTimer()
        if (!isCurrent(token, signal) || attemptSeq !== myAttempt) {
          return false
        }
        const cleanup = mountFn()
        if (!isCurrent(token, signal) || attemptSeq !== myAttempt) {
          if (typeof cleanup === 'function') safeRunCleanup(cleanup)
          return false
        }
        if (typeof cleanup === 'function') {
          activeCleanups.push(cleanup)
        }
        try {
          options.onMounted?.()
        } catch {
          // Post-mount hooks (e.g. hash scrolling) must not tear down an already-mounted view.
        }
        return true
      } catch {
        if (loadingTimer === myTimer) clearLoadingTimer()
        if (!isCurrent(token, signal) || attemptSeq !== myAttempt) {
          return false
        }
        renderRouteErrorState(options.container, options.label, fullPage, signal, () => {
          if (!isCurrent(token, signal) || attemptSeq !== myAttempt) return
          void attemptLoad()
        })
        return false
      }
    }

    return attemptLoad()
  }

  const navigate = (options: AsyncRouteLoadOptions): Promise<boolean> => {
    const { token } = beginNavigation()
    return loadInto(token, options)
  }

  const dispose = (): void => {
    navToken += 1
    clearLoadingTimer()
    activeController?.abort()
    activeController = undefined
    runCleanups()
  }

  return {
    beginNavigation,
    registerCleanup,
    loadInto,
    navigate,
    currentToken: () => navToken,
    dispose,
  }
}
