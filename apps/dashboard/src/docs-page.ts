import { probeServiceHealth } from './health'
import { observeReveals, prefersReducedMotion } from './motion'
import { createPublicFooter, createPublicHeader } from './public-chrome'
import {
  GITHUB_APP_INSTALL_URL,
  GITHUB_REPO_URL,
  INSTALL_COMMANDS,
  PRICING_FACTS,
} from './site-config'
import { showToast } from './toast'

export type DocsNavItem = Readonly<{
  id: string
  num: string
  label: string
  keywords: string
  badge?: 'Live' | 'Mockup'
}>

export type DocsNavGroup = Readonly<{
  heading: string
  items: readonly DocsNavItem[]
}>

export type DocsProductTab = Readonly<{
  id: string
  label: string
  sectionIds: readonly string[]
  targetSectionId: string
}>

export type DocsQuickstartTab = Readonly<{
  id: 'cli' | 'http' | 'sdk' | 'mcp'
  label: string
  codeLabel: string
  copyLabel: string
  code: string
}>

export type DocsOverviewCard = Readonly<{
  title: string
  description: string
  href: string
  routeLabel: string
  badge: 'Live' | 'Mockup'
  icon: DocsIconKind
  featured?: boolean
  sectionId?: string
  secondaryHref?: string
  secondaryLabel?: string
  secondarySectionId?: string
}>

export type DocsIntegrationModeRow = Readonly<{
  mode: string
  auth: string
  limits: string
  bestFor: string
  status: 'Live'
}>

export type DocsFeatureStatusRow = Readonly<{
  feature: string
  surface: string
  status: 'Live' | 'Mockup'
  notes: string
}>

export type DocsApiRow = Readonly<{
  method: 'GET' | 'POST'
  path: string
  access: string
  summary: string
}>

export type DocsRuntimeRule = Readonly<{
  id: string
  severity: string
  scope: string
  description: string
}>

export type DocsLimitation = Readonly<{
  title: string
  body: string
}>

export type DocsFaqItem = Readonly<{
  question: string
  answer: string
}>

export type DocsTocItem = Readonly<{
  id: string
  num: string
  label: string
  badge?: 'Live' | 'Mockup'
}>

export type DocsSubAnchor = Readonly<{
  id: string
  label: string
}>

export type DocsIconKind =
  | 'rocket'
  | 'review'
  | 'eval'
  | 'github'
  | 'search'
  | 'copy'
  | 'verify'
  | 'shield'
  | 'terminal'
  | 'database'
  | 'layers'
  | 'info'
  | 'tip'
  | 'warning'
  | 'chevron'
  | 'list'
  | 'thumb-up'
  | 'thumb-down'

export const DOCS_NAV_GROUPS: readonly DocsNavGroup[] = [
  {
    heading: 'Start Here',
    items: [
      { id: 'overview', num: '01', label: 'Overview', keywords: 'architecture services summary open access' },
      {
        id: 'getting-started',
        num: '02',
        label: 'Getting Started',
        keywords: 'quickstart github app install cli npx curl no-key stepper',
      },
    ],
  },
  {
    heading: 'Core Products',
    items: [
      {
        id: 'how-review-works',
        num: '03',
        label: 'How Review Works',
        keywords: 'chunking 2m 400k 200k 50 files citation verification coverage bug bank missed findings eval',
      },
      {
        id: 'workspace-security',
        num: '04',
        label: 'Workspace & Security',
        keywords: 'e2b sandbox coding agent python node osv dependencies runtime rules 9 rules sca',
      },
    ],
  },
  {
    heading: 'Developer Tools',
    items: [
      {
        id: 'cli-sdk-mcp',
        num: '05',
        label: 'CLI, SDK & MCP',
        keywords: 'npm @sieralabsveriforge cli sdk mcp 0.1.0 stdio tools flags exit codes',
      },
      {
        id: 'api-reference',
        num: '06',
        label: 'API Reference',
        keywords: 'http rest endpoints open reviews coding turns run rate limit 30 hour cloudflare',
      },
      {
        id: 'github-app',
        num: '07',
        label: 'GitHub App',
        keywords: 'veriforge-code-review webhook pull_request 20 hour private repos idempotent',
      },
    ],
  },
  {
    heading: 'Operations & Trust',
    items: [
      {
        id: 'configuration',
        num: '08',
        label: 'Configuration & Self-Hosting',
        keywords: 'env vars docker compose limits no veriforge.yml fail-closed auth',
      },
      {
        id: 'limitations',
        num: '09',
        label: 'Honest Limitations',
        keywords: 'gaps non-claims redaction seed entries bug bank heuristic no oauth billing',
      },
      {
        id: 'faq',
        num: '10',
        label: 'Common Questions (FAQ)',
        keywords: 'questions pricing privacy security citations chunking',
      },
    ],
  },
] as const

export const DOCS_ROADMAP_NAV_ITEM: DocsNavItem = {
  id: 'roadmap-mockups',
  num: '11',
  label: 'Dashboard Capabilities',
  badge: 'Live',
  keywords:
    'dashboard capabilities workspace live features triage automations slack bot analytics scopes review rules attack surface supply chain billing api keys roadmap',
} as const

export const DOCS_SECTION_IDS: readonly string[] = DOCS_NAV_GROUPS.flatMap((group) =>
  group.items.map((item) => item.id),
)

export const DOCS_ALL_NAV_ITEMS: readonly DocsNavItem[] = [
  ...DOCS_NAV_GROUPS.flatMap((group) => group.items),
  DOCS_ROADMAP_NAV_ITEM,
]

export const DOCS_TOC_ITEMS: readonly DocsTocItem[] = DOCS_ALL_NAV_ITEMS.map((item) => ({
  id: item.id,
  num: item.num,
  label: item.label,
  ...(item.badge ? { badge: item.badge } : {}),
}))

export const DOCS_SECTION_ANCHORS: Readonly<Record<string, readonly DocsSubAnchor[]>> = {
  overview: [
    { id: 'overview-surfaces', label: 'Core platform surfaces' },
    { id: 'overview-guarantees', label: 'Verification guarantees' },
    { id: 'overview-architecture', label: '5-service architecture' },
  ],
  'getting-started': [
    { id: 'getting-started-workflow', label: '4-step setup workflow' },
    { id: 'getting-started-modes', label: 'Integration modes' },
  ],
  'how-review-works': [
    { id: 'how-review-pipeline', label: 'Chunking & citations' },
    { id: 'how-review-eval', label: 'CLI recall & provenance' },
  ],
  'workspace-security': [
    { id: 'workspace-sandbox', label: 'E2B sandbox & OSV scan' },
    { id: 'workspace-runtime-rules', label: '9 static runtime rules' },
  ],
  'cli-sdk-mcp': [
    { id: 'pkg-cli', label: 'CLI (@sieralabsveriforge/cli)' },
    { id: 'pkg-sdk', label: 'TypeScript SDK' },
    { id: 'pkg-mcp', label: 'Stdio MCP server' },
  ],
  'api-reference': [
    { id: 'api-endpoints', label: 'Endpoints & rate limits' },
    { id: 'api-payloads', label: 'Request & response JSON' },
  ],
  'github-app': [
    { id: 'github-app-events', label: 'Webhook events & privacy' },
    { id: 'github-app-install', label: 'Install & repository docs' },
  ],
  configuration: [
    { id: 'config-env-vars', label: 'Environment variables' },
    { id: 'config-self-hosting', label: 'Deployment references' },
  ],
  limitations: [
    { id: 'limitations-scope', label: 'Known system boundaries' },
  ],
  faq: [
    { id: 'faq-answers', label: 'Common technical questions' },
  ],
  'roadmap-mockups': [
    { id: 'capabilities-matrix', label: 'Live production matrix' },
  ],
} as const

export function getDocsContextualToc(sectionId: string): readonly DocsSubAnchor[] {
  if (Object.prototype.hasOwnProperty.call(DOCS_SECTION_ANCHORS, sectionId)) {
    return DOCS_SECTION_ANCHORS[sectionId] ?? []
  }
  return DOCS_SECTION_ANCHORS.overview ?? []
}

export const DOCS_PRODUCT_TABS: readonly DocsProductTab[] = [
  {
    id: 'all',
    label: 'All Docs',
    sectionIds: DOCS_ALL_NAV_ITEMS.map((item) => item.id),
    targetSectionId: 'overview',
  },
  {
    id: 'quickstart',
    label: 'Quickstart',
    sectionIds: ['overview', 'getting-started'],
    targetSectionId: 'getting-started',
  },
  {
    id: 'pr-review',
    label: 'PR Review',
    sectionIds: ['how-review-works'],
    targetSectionId: 'how-review-works',
  },
  {
    id: 'verify-citations',
    label: 'Verify & Citations',
    sectionIds: ['overview', 'how-review-works'],
    targetSectionId: 'how-review-works',
  },
  {
    id: 'secure',
    label: 'Secure',
    sectionIds: ['workspace-security'],
    targetSectionId: 'workspace-security',
  },
  {
    id: 'cli-sdk-mcp',
    label: 'CLI, SDK & MCP',
    sectionIds: ['cli-sdk-mcp'],
    targetSectionId: 'cli-sdk-mcp',
  },
  {
    id: 'api',
    label: 'API',
    sectionIds: ['api-reference'],
    targetSectionId: 'api-reference',
  },
  {
    id: 'github-app',
    label: 'GitHub App',
    sectionIds: ['github-app'],
    targetSectionId: 'github-app',
  },
  {
    id: 'bug-bank-eval',
    label: 'Bug Bank & Eval',
    sectionIds: ['how-review-works', 'limitations'],
    targetSectionId: 'how-review-works',
  },
  {
    id: 'self-hosting',
    label: 'Self-Hosting',
    sectionIds: ['configuration', 'limitations', 'roadmap-mockups', 'faq'],
    targetSectionId: 'configuration',
  },
] as const

export const DOCS_OVERVIEW_CARDS: readonly DocsOverviewCard[] = [
  {
    title: 'Open PR Review',
    description:
      'Submit any public GitHub PR URL or unified diff for deterministic citation-verified code review. Explicit chunk & file coverage disclosed on every run — $0 Free tier with a free GitHub or email account, no credit card required.',
    href: '/review',
    routeLabel: '/review',
    badge: 'Live',
    icon: 'review',
    featured: true,
    secondaryHref: '/docs#how-review-works',
    secondaryLabel: 'How verification works',
    secondarySectionId: 'how-review-works',
  },
  {
    title: 'Citation Verification',
    description:
      'Paste raw diffs or source files at /verify. Every finding quote is checked verbatim against submitted lines (±5 line drift repair); ungrounded findings are dropped.',
    href: '/verify',
    routeLabel: '/verify',
    badge: 'Live',
    icon: 'verify',
  },
  {
    title: 'Security Gateway & SCA',
    description:
      'Browser-local OSV.dev dependency scanning across npm, Go, Rust, and Python manifests plus 9 deterministic static runtime security rules at 0 server quota.',
    href: '/secure',
    routeLabel: '/secure',
    badge: 'Live',
    icon: 'shield',
  },
  {
    title: 'Coding Agent & Sandbox',
    description:
      'Stateless multi-file coding turns paired with ephemeral no-internet E2B Python 3.11 / Node 20 execution (10s cap, immediate teardown).',
    href: '/workspace',
    routeLabel: '/workspace',
    badge: 'Live',
    icon: 'terminal',
  },
  {
    title: 'Self-Learning Bug Bank',
    description:
      '8,142 curated seed patterns retrieved via 0G qwen3-embedding-8b (4096-dim) + zero-cost IDF-BM25 Hybrid RRF (fail-open to local 384-dim HashedNGramEmbedder), plus operator missed-finding adjudication & promotion.',
    href: '/missed-findings',
    routeLabel: '/missed-findings',
    badge: 'Live',
    icon: 'database',
  },
  {
    title: 'CLI · SDK · MCP',
    description:
      'Published @sieralabsveriforge/*@0.1.0 packages for local git diff CI gating, programmatic TypeScript calls, and stdio MCP agent tools.',
    href: '/docs#cli-sdk-mcp',
    routeLabel: '#cli-sdk-mcp',
    badge: 'Live',
    icon: 'layers',
    sectionId: 'cli-sdk-mcp',
  },
] as const

export const DOCS_QUICKSTART_TABS: readonly DocsQuickstartTab[] = [
  {
    id: 'cli',
    label: 'CLI (npx)',
    codeLabel: 'bash · @sieralabsveriforge/cli@0.1.0',
    copyLabel: 'Copy CLI quickstart commands',
    code: [
      '# Review local uncommitted changes against https://veriforge.sieralabs.com',
      'npx -y @sieralabsveriforge/cli@0.1.0 review',
      '',
      '# Gate CI on staged or branch changes (exit code 1 if findings >= high)',
      'npx -y @sieralabsveriforge/cli@0.1.0 review --base origin/main --fail-on high',
    ].join('\n'),
  },
  {
    id: 'http',
    label: 'HTTP API (curl)',
    codeLabel: 'bash · Open HTTP API (submit + poll)',
    copyLabel: 'Copy Open HTTP API curl commands',
    code: [
      INSTALL_COMMANDS.apiSubmitCurl,
      '',
      '# Poll job status (GET polling consumes 0 rate-limit quota)',
      INSTALL_COMMANDS.apiPollCurl,
    ].join('\n'),
  },
  {
    id: 'sdk',
    label: 'TypeScript SDK',
    codeLabel: 'typescript · @sieralabsveriforge/sdk@0.1.0',
    copyLabel: 'Copy TypeScript SDK quickstart',
    code: [
      'npm install @sieralabsveriforge/sdk@0.1.0',
      '',
      'import { VeriforgeClient } from "@sieralabsveriforge/sdk";',
      'const client = new VeriforgeClient();',
      'const job = await client.submitDiffReview(unifiedDiff, { wait: false });',
      'const result = await client.getOpenReview(job.job_id);',
    ].join('\n'),
  },
  {
    id: 'mcp',
    label: 'MCP Server',
    codeLabel: 'json · @sieralabsveriforge/mcp@0.1.0 (stdio)',
    copyLabel: 'Copy MCP server JSON configuration',
    code: JSON.stringify(
      {
        mcpServers: {
          veriforge: {
            command: 'npx',
            args: ['-y', '@sieralabsveriforge/mcp@0.1.0'],
          },
        },
      },
      null,
      2,
    ),
  },
] as const

export const DOCS_INTEGRATION_MODES: readonly DocsIntegrationModeRow[] = [
  {
    mode: 'Web UI (/review)',
    auth: 'Free GitHub or Email account ($0, no card)',
    limits: '30 req/hr/IP · 50 files · 2M chars',
    bestFor: 'Isolated per-user PR inspection, citation audit, and workspace history without installing anything.',
    status: 'Live',
  },
  {
    mode: 'Local CLI',
    auth: 'Open default or Personal API Key (vf_live_...)',
    limits: '30 req/hr/IP · 1 MiB/file · 4 MiB total',
    bestFor: 'Pre-commit checks, local branch diffs with full repo context, and CI exit-code gating (--fail-on).',
    status: 'Live',
  },
  {
    mode: 'GitHub App',
    auth: 'GitHub App installation (HMAC-SHA256)',
    limits: '20 reviews/hr/installation · 4 workers',
    bestFor: 'Zero-config idempotent inline PR comments on selected public or private repositories.',
    status: 'Live',
  },
  {
    mode: 'Open HTTP API',
    auth: 'Open /v1/open/* or Personal API Key / Bearer',
    limits: '30 POST/hr/IP · 8 MiB body · 0 quota GET polls',
    bestFor: 'Custom bots, CI scripts, and internal tooling submitting PR URLs, diffs, or sandbox runs.',
    status: 'Live',
  },
  {
    mode: 'MCP Server',
    auth: 'Local stdio transport (optional API key)',
    limits: 'Shares 30 req/hr/IP · wait_seconds 1..900',
    bestFor: 'Giving AI coding agents citation-verified review tools over stdio.',
    status: 'Live',
  },
] as const

export const DOCS_FEATURE_STATUS_ROWS: readonly DocsFeatureStatusRow[] = [
  {
    feature: 'Open PR Review & Diff Chunking',
    surface: '/review · POST /v1/open/reviews',
    status: 'Live',
    notes: 'Up to 50 files, 2,000,000 chars, 20 chunks, deterministic citation verification, explicit coverage.',
  },
  {
    feature: 'Citation Verification Surface',
    surface: '/verify',
    status: 'Live',
    notes: 'Verbatim quote & ±5 line drift check against dispatched code; unverified findings dropped.',
  },
  {
    feature: 'Client-Side OSV & 9 Runtime Rules',
    surface: '/secure · /workspace',
    status: 'Live',
    notes: 'Local manifest parsing + api.osv.dev/v1/querybatch + 9 static browser rules (0 server quota).',
  },
  {
    feature: 'Coding Agent & E2B Cloud Sandbox',
    surface: '/workspace · /v1/open/coding/*',
    status: 'Live',
    notes: 'Stateless turns + isolated no-internet Python 3.11 / Node 20 sandbox (10s timeout, Unix socket broker).',
  },
  {
    feature: 'Self-Learning Bug Bank & Adjudication',
    surface: '/missed-findings · /v1/missed-findings',
    status: 'Live',
    notes: '8,142 curated seed patterns + 0G qwen3-embedding-8b + IDF-BM25 Hybrid RRF (fail-open to 384-dim HashedNGramEmbedder) + operator verdict/export workflow.',
  },
  {
    feature: 'Eval Benchmarks Snapshot',
    surface: '/eval',
    status: 'Live',
    notes: 'Dated reproducible recall & precision audit (PR #92 6/6 catch, stratified n=12 held-out replay).',
  },
  {
    feature: 'CLI, TypeScript SDK & Stdio MCP',
    surface: '@sieralabsveriforge/*@0.1.0',
    status: 'Live',
    notes: 'Published on npm; defaults to https://veriforge.sieralabs.com with HTTPS enforcement.',
  },
  {
    feature: 'GitHub App Automated PR Reviews',
    surface: 'veriforge-code-review',
    status: 'Live',
    notes: 'Handles pull_request webhooks with bounded PR head SHA repo context (up to 12 files / 384 KiB, secret-masked, fail-open to diff-only), single marker-tracked comment, and private-repo privacy.',
  },
  {
    feature: 'Triage Queue',
    surface: '/triage',
    status: 'Live',
    notes: 'Cross-repo finding inbox with assignment, status transitions, severity filters, and per-tenant persistence.',
  },
  {
    feature: 'Automations & Rules Engine',
    surface: '/automations',
    status: 'Live',
    notes: 'Event-driven remediation pipelines with repository filters, dry-run checks, and persisted execution logs.',
  },
  {
    feature: 'Slack Bot Alerts',
    surface: '/slack',
    status: 'Live',
    notes: 'Workspace Slack webhook routing, channel rules, severity thresholds, and live test alert delivery.',
  },
  {
    feature: 'Team Analytics',
    surface: '/analytics',
    status: 'Live',
    notes: 'Persisted review throughput, catch-rate trends, repository health rollups, and severity breakdowns.',
  },
  {
    feature: 'Review Rules & Scopes',
    surface: '/scopes',
    status: 'Live',
    notes: 'Org-level repository allowlists, path filters, and custom review policy enforcement.',
  },
  {
    feature: 'Attack Surface Map',
    surface: '/secure/attack-surface',
    status: 'Live',
    notes: 'External endpoint and exposed asset inventory backed by persisted workspace security scans.',
  },
  {
    feature: 'Supply Chain Graph',
    surface: '/secure/supply-chain',
    status: 'Live',
    notes: 'Dependency risk inventory, lockfile vulnerability tracking, and OSV.dev advisory correlation.',
  },
  {
    feature: 'Plan, Usage & API Keys',
    surface: '/settings/billing',
    status: 'Live',
    notes: 'Live monthly review usage meters, spend alert thresholds, and scoped Personal API Key management.',
  },
] as const

const DOCS_SECTION_ALIASES: ReadonlyMap<string, string> = new Map<string, string>([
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
  ['roadmap-mockups', 'roadmap-mockups'],
  ['capabilities', 'roadmap-mockups'],
  ['dashboard-capabilities', 'roadmap-mockups'],
])

export function resolveDocsSectionSlug(slug: string | undefined): string | undefined {
  if (!slug) return undefined
  const clean = slug.trim().toLowerCase().replace(/^\/+|\/+$/g, '')
  if (!clean) return undefined
  if (DOCS_SECTION_IDS.includes(clean)) return clean
  return DOCS_SECTION_ALIASES.get(clean)
}

export function filterDocsNavGroups(query: string): readonly DocsNavGroup[] {
  const needle = query.trim().toLowerCase()
  if (!needle) return DOCS_NAV_GROUPS
  const result: DocsNavGroup[] = []
  for (const group of DOCS_NAV_GROUPS) {
    const items = group.items.filter(
      (item) =>
        item.label.toLowerCase().includes(needle) ||
        item.num.includes(needle) ||
        item.keywords.toLowerCase().includes(needle),
    )
    if (items.length > 0) {
      result.push({ heading: group.heading, items })
    }
  }
  return result
}

export function filterDocsSections(query: string, activeCategoryId = 'all'): readonly string[] {
  const category = DOCS_PRODUCT_TABS.find((tab) => tab.id === activeCategoryId)
  const allowedIds = new Set(
    category ? category.sectionIds : DOCS_ALL_NAV_ITEMS.map((item) => item.id),
  )
  const needle = query.trim().toLowerCase()
  const matched: string[] = []
  for (const item of DOCS_ALL_NAV_ITEMS) {
    if (!allowedIds.has(item.id)) continue
    if (!needle) {
      matched.push(item.id)
      continue
    }
    const haystack = `${item.num} ${item.label} ${item.keywords} ${item.badge ?? ''}`.toLowerCase()
    if (haystack.includes(needle)) {
      matched.push(item.id)
    }
  }
  return matched
}

export type DocsPaginationState = Readonly<{
  prev?: DocsNavItem
  next?: DocsNavItem
}>

export function getDocsPagination(
  activeSectionId: string,
  visibleSectionIds?: readonly string[],
): DocsPaginationState {
  if (visibleSectionIds !== undefined && visibleSectionIds.length === 0) {
    return {}
  }
  const pool =
    visibleSectionIds !== undefined
      ? DOCS_ALL_NAV_ITEMS.filter((item) => visibleSectionIds.includes(item.id))
      : DOCS_ALL_NAV_ITEMS
  if (pool.length === 0) {
    return {}
  }
  const index = pool.findIndex((item) => item.id === activeSectionId)
  if (index === -1) {
    return { next: pool[0] }
  }
  return {
    ...(index > 0 ? { prev: pool[index - 1] } : {}),
    ...(index < pool.length - 1 ? { next: pool[index + 1] } : {}),
  }
}

export function buildDocsPageMarkdown(options: Readonly<{ categoryId?: string; sectionId?: string }> = {}): string {
  const activeTab = DOCS_PRODUCT_TABS.find((tab) => tab.id === (options.categoryId ?? 'all')) ?? DOCS_PRODUCT_TABS[0]
  const activeNav = options.sectionId
    ? DOCS_ALL_NAV_ITEMS.find((item) => item.id === options.sectionId)
    : undefined

  const lines: string[] = [
    '# Veriforge Documentation',
    '',
    `> Scope: ${activeTab.label}${activeNav ? ` · Section ${activeNav.num} (${activeNav.label})` : ''}`,
    `> Access: ${PRICING_FACTS.priceLabel} Open Access — ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP, up to ${PRICING_FACTS.maxFiles} files / ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars.`,
    '',
    '## Quickstart',
    '```bash',
    'npx -y @sieralabsveriforge/cli@0.1.0 review --base origin/main --fail-on high',
    '```',
    '',
    '## Open HTTP API',
    '```bash',
    INSTALL_COMMANDS.apiSubmitCurl,
    INSTALL_COMMANDS.apiPollCurl,
    '```',
    '',
    '## Core Sections',
  ]

  for (const id of activeTab.sectionIds) {
    const item = DOCS_ALL_NAV_ITEMS.find((entry) => entry.id === id)
    if (!item) continue
    const badgeText = item.badge ? ` [${item.badge}]` : ''
    lines.push(`- ${item.num} ${item.label}${badgeText}: https://veriforge.sieralabs.com/docs#${item.id}`)
  }

  lines.push(
    '',
    '## Live Production Surfaces & Dashboard Capabilities',
    '- Core Open Surfaces: /review, /verify, /secure, /workspace, /missed-findings, /eval, @sieralabsveriforge/*@0.1.0, GitHub App',
    '- Live Dashboard Workspace: Triage, Automations, Slack Bot, Analytics, Review Rules, Attack Surface, Supply Chain, Plan & API Keys',
    '',
    `Source: ${GITHUB_REPO_URL}`,
  )
  return lines.join('\n')
}

export const DOCS_ARCHITECTURE_ROWS: readonly Readonly<{
  service: string
  runtime: string
  interface: string
  role: string
}>[] = [
  {
    service: 'platform-go',
    runtime: 'Go (:8080)',
    interface: 'HTTP API (proxied via nginx)',
    role: 'Job orchestration, rate limiting, diff chunking, deterministic citation verification, Bug Bank retrieval, GitHub App webhook.',
  },
  {
    service: 'ai-python',
    runtime: 'Python (:8090)',
    interface: 'Internal HTTP only',
    role: 'Stateless model adapter (default muse-ember-1.1, 300s timeout) for review analysis (/v1/analyze) and coding turns (/v1/code).',
  },
  {
    service: 'security-rust',
    runtime: 'Rust (:8091)',
    interface: 'Internal HTTP (Bearer)',
    role: 'Intent validation for 9 allowlisted commands (/v1/validate, never executes) and a 21-rule deterministic pattern scan (/v1/scan: path traversal plus injection, auth, access-control, XSS, deserialization, SSRF, crypto, and DoS rules).',
  },
  {
    service: 'sandbox-runner',
    runtime: 'Python (Unix socket)',
    interface: '/run/veriforge-sandbox/runner.sock',
    role: 'Isolated E2B broker holding E2B_API_KEY; no TCP listener, read-only rootfs, cap_drop: [ALL], fresh per-run teardown.',
  },
  {
    service: 'dashboard',
    runtime: 'TypeScript + Vite + nginx',
    interface: 'Public HTTPS (:8081)',
    role: 'SPA routes (/, /review, /verify, /secure, /workspace, /missed-findings, /eval, /settings, /docs, /pricing) + browser-local OSV/runtime security scanner.',
  },
] as const

export const DOCS_API_ENDPOINTS: readonly DocsApiRow[] = [
  {
    method: 'GET',
    path: '/healthz',
    access: 'Public (nginx edge)',
    summary: 'Returns {"service":"dashboard","status":"ok"} to confirm edge reachability.',
  },
  {
    method: 'POST',
    path: '/v1/open/reviews',
    access: 'Public · 30 req/hr/IP · 8 MiB max',
    summary: 'Submit {"pull_request_url"} or {"diff"} with optional mode (review | security | qa) and wait flag.',
  },
  {
    method: 'GET',
    path: '/v1/open/reviews/{job_id}',
    access: 'Public · 0 quota consumed',
    summary: 'Poll open review status, verified findings, coverage metadata, rate_limit, warnings, and bug_bank metadata.',
  },
  {
    method: 'POST',
    path: '/v1/open/coding/turns',
    access: 'Public · shared 30/hr/IP · 2 MiB max',
    summary: 'Queue a stateless Coding Agent turn (message, files <= 50, history <= 20); returns 202 with code-<32hex> job ID.',
  },
  {
    method: 'GET',
    path: '/v1/open/coding/turns/{job_id}',
    access: 'Public · 0 quota consumed',
    summary: 'Poll Coding Agent turn reply, plan, discovered_files, proposed writes, and run proposal.',
  },
  {
    method: 'POST',
    path: '/v1/open/coding/run',
    access: 'Public · shared 30/hr/IP',
    summary: 'Execute Python (.py) or Node (.js/.mjs) files in a fresh no-internet E2B sandbox (10s timeout, 64 KiB/stream).',
  },
  {
    method: 'POST',
    path: '/v1/webhooks/github-app',
    access: 'GitHub HMAC-SHA256 · 1 MiB max',
    summary: 'Receives pull_request events for veriforge-code-review (20 reviews/hr/installation, 4 workers, queue 32).',
  },
  {
    method: 'GET',
    path: '/v1/missed-findings',
    access: 'Bearer + X-Veriforge-Tenant',
    summary: 'Operator comparison of recorded Veriforge findings vs external bot review comments for a job or PR.',
  },
  {
    method: 'POST',
    path: '/v1/missed-findings/{item_id}/adjudicate',
    access: 'Owner / Operator Bearer',
    summary: 'Record candidate, confirmed, or false_positive verdict bound to recording_revision.',
  },
  {
    method: 'POST',
    path: '/v1/missed-findings/{item_id}/export',
    access: 'Owner / Operator Bearer',
    summary: 'Promote an eligible confirmed miss into the eval dataset / production Bug Bank.',
  },
] as const

export const DOCS_RUNTIME_RULES: readonly DocsRuntimeRule[] = [
  { id: 'hardcoded-secret', severity: 'Critical', scope: 'Source files', description: 'Detects high-signal API keys, tokens, and private key headers committed in code.' },
  { id: 'command-injection', severity: 'High', scope: 'JS/TS/Py/Go', description: 'Flags shell execution sinks (exec, spawn with shell, os.system, subprocess shell=True) with interpolated input.' },
  { id: 'code-injection', severity: 'High', scope: 'JS/TS/Py', description: 'Flags dynamic evaluation sinks such as eval(), new Function(), and exec().' },
  { id: 'xss-sink', severity: 'High', scope: 'JS/TS/HTML', description: 'Flags unsanitized innerHTML, outerHTML, document.write, and dangerouslySetInnerHTML assignments.' },
  { id: 'sql-injection', severity: 'Critical', scope: 'JS/TS/Py/Go', description: 'Flags string concatenation or template interpolation inside SQL query calls.' },
  { id: 'tls-verification-disabled', severity: 'High', scope: 'JS/TS/Py/Go', description: 'Flags InsecureSkipVerify: true, rejectUnauthorized: false, and verify=False.' },
  { id: 'permissive-cors', severity: 'Medium', scope: 'Server config', description: 'Flags wildcard Access-Control-Allow-Origin paired with credentials or overly open policies.' },
  { id: 'weak-randomness', severity: 'Medium', scope: 'Auth/crypto', description: 'Flags Math.random() or non-cryptographic PRNGs near token, secret, or session generation.' },
  { id: 'path-traversal-sink', severity: 'High', scope: 'File I/O', description: 'Flags dynamic file path construction in read/write sinks without containment checks.' },
] as const

export const DOCS_LIMITATIONS: readonly DocsLimitation[] = [
  {
    title: 'Model reviews are opt-in and empty findings never prove code is safe',
    body: 'Self-hosted deployments without VERIFORGE_AI_MODEL_API_KEY skip model analysis and report model_status: "skipped". Even when model_status is "reviewed", zero findings only means no issues were cited within the reviewed chunks — never a formal proof of correctness or security.',
  },
  {
    title: 'Secret redaction is shape-based — never submit real secrets',
    body: 'Pre-dispatch redaction masks recognized token patterns, Bearer headers, and secret-named assignments, and secret-shaped plain string literals (high-entropy or secret-bearing values under any name), while preserving placeholder and environment-lookup traps. A low-entropy passphrase with spaces under an innocuous name, a short PIN-like literal, or a secret split across concatenated fragments cannot be recognised by shape alone. Treat every open review or coding turn as untrusted external transit and keep secrets out of diffs.',
  },
  {
    title: 'Per-user isolated dashboards with no shared multi-seat org switcher today',
    body: 'Veriforge provides per-user isolated dashboards with GitHub OAuth or email/password sign-in and personal API keys (vf_live_...) for CLI, SDK, and HTTP API access. Browser session reviews are scoped per signed-in user and cleared on sign-out, while multi-seat organization switchers and cross-user analytics are not yet available.',
  },
  {
    title: 'Production Bug Bank ships with 8,142 seed entries and hybrid neural+BM25 retrieval (fail-open to local n-grams)',
    body: 'Production retrieval runs 0G qwen3-embedding-8b (4096-dim) paired with zero-cost in-process IDF-BM25 Hybrid RRF reranking (<1ms, $0 marginal cost, source=0g-embed+hybrid), with automatic fail-open to a local deterministic 384-dimensional HashedNGramEmbedder (0.25 similarity floor, 5-entry / 750-token cap) on timeout, transport error, or monthly budget cap. The repository embeds 8,142 seed entries (2 adjudicated Markdown + 8,081 promoted public PR-review patterns + 59 adjudicated bug-report patterns across TypeScript, JavaScript, Python, Go, and Rust); no public API exposes the live production bank entry count today.',
  },
  {
    title: 'Browser runtime checks and Rust /v1/scan are heuristic',
    body: 'The 9 browser runtime rules in /secure and /workspace and the 21 Rust gateway rules behind POST /v1/scan (path traversal plus 20 rules across injection, auth, access control, XSS, deserialization, SSRF, crypto misuse, and denial of service) match syntactic sinks and configuration shapes rather than performing full inter-procedural dataflow or taint analysis; neither is a SAST replacement and an empty result is not proof that source is safe. Likewise, dependency scanning queries OSV.dev by manifest name/version only and does not analyze transitive lockfiles unless pinned.',
  },
  {
    title: 'Process-local rate limits and E2B stdlib-only runtime',
    body: 'Open-access rate limits (30/hr/IP) and GitHub App limits (20/hr/installation) are in-memory per process unless persistent state paths are configured. The E2B sandbox runs Python 3.11 and Node 20 standard libraries only with allow_internet_access=False (no pip/npm installs at runtime).',
  },
] as const

export const DOCS_FAQS: readonly DocsFaqItem[] = [
  {
    question: 'Do I need an account or API key to use Veriforge?',
    answer:
      'Interactive dashboard routes (/dashboard, /review, /verify, /secure, /workspace, /settings, and more) require signing in with GitHub or email/password to keep your workspace isolated. Once signed in, you can also mint personal API keys (vf_live_...) in your dashboard for CLI, SDK, MCP, and CI API automation.',
  },
  {
    question: 'Why are some model findings dropped during citation verification?',
    answer:
      'After the model returns candidate findings, platform-go deterministically checks each finding’s quoted evidence against the exact dispatched file lines (minimum 8 runes, or >= 3 runes for an exact full line, with ±5 line drift repair). Any finding whose quote cannot be grounded in submitted code is dropped before display and counted in coverage.citations_dropped.',
  },
  {
    question: 'What happens when a PR or diff exceeds 400,000 characters?',
    answer:
      'Platform-go accepts up to 50 files and 2,000,000 characters total (8 MiB HTTP body). Any input above 200,000 characters per file or 400,000 characters total is automatically split into up to 20 chunks (<= 400,000 characters each) with up to 20 lines of leading overlap at blank or closing-brace boundaries, analyzed with up to 4 concurrent calls.',
  },
  {
    question: 'Does my source code get sent to OSV.dev during a security audit?',
    answer:
      'No. In /secure and /workspace, your browser parses package.json, go.mod, Cargo.toml, requirements.txt, pom.xml, build.gradle(.kts), composer.json, *.csproj, packages.lock.json, Gemfile.lock, Pipfile.lock, poetry.lock, pnpm-lock.yaml, yarn.lock locally and sends only package names and version strings to https://api.osv.dev/v1/querybatch (up to 200 dependencies). Entries that cannot be resolved from the file alone (BOM- or centrally managed versions, unresolved variables, version catalogs) are reported as skipped, never guessed. The 9 static runtime security rules execute entirely inside your browser.',
  },
  {
    question: 'How does the E2B sandbox isolate untrusted code?',
    answer:
      'POST /v1/open/coding/run delegates over an internal Unix socket (/run/veriforge-sandbox/runner.sock) to a read-only broker with all Linux capabilities dropped. Each run boots a fresh ephemeral E2B sandbox with allow_internet_access=False, enforces a 10-second command timeout, retains 64 KiB per stdout/stderr stream (1 MiB combined hard abort), and destroys the sandbox immediately in a finally block.',
  },
  {
    question: 'Is there a .veriforge.yml configuration file?',
    answer:
      'No. Veriforge does not read a .veriforge.yml or .veriforge.yaml file from repositories. All service behavior, rate limits, auth modes, Bug Bank directories, and model endpoints are configured fail-closed via environment variables on the host.',
  },
] as const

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

const ICON_PATHS: Readonly<Record<DocsIconKind, readonly string[]>> = {
  rocket: ['M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z', 'M12 15l-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2z'],
  review: ['M18 18m-3 0a3 3 0 1 0 6 0a3 3 0 1 0 -6 0', 'M6 6m-3 0a3 3 0 1 0 6 0a3 3 0 1 0 -6 0', 'M13 6h3a2 2 0 0 1 2 2v7', 'M6 9v12'],
  eval: ['M3 3v18h18', 'M18 9l-5 5-4-4-3 3'],
  github: ['M9 19c-4.3 1.4-4.3-2.5-6-3m12 5v-3.5c0-1 .1-1.4-.5-2 2.8-.3 5.5-1.4 5.5-6a4.6 4.6 0 0 0-1.3-3.2 4.2 4.2 0 0 0-.1-3.2s-1.1-.3-3.5 1.3a12.3 12.3 0 0 0-6.2 0C6.5 2.8 5.4 3.1 5.4 3.1a4.2 4.2 0 0 0-.1 3.2A4.6 4.6 0 0 0 4 9.5c0 4.6 2.7 5.7 5.5 6-.6.6-.6 1.2-.5 2V21'],
  search: ['M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16z', 'M21 21l-4.35-4.35'],
  copy: ['M9 9h11a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2z', 'M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1'],
  verify: ['M9 12l2 2 4-4', 'M12 22c5.523 0 10-4.477 10-10S17.523 2 12 2 2 6.477 2 12s4.477 10 10 10z'],
  shield: ['M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z', 'M9 12l2 2 4-4'],
  terminal: ['M4 17l6-5-6-5', 'M12 19h8'],
  database: ['M12 5c-4.97 0-9 1.34-9 3s4.03 3 9 3 9-1.34 9-3-4.03-3-9-3z', 'M3 8v8c0 1.66 4.03 3 9 3s9-1.34 9-3V8', 'M3 12c0 1.66 4.03 3 9 3s9-1.34 9-3'],
  layers: ['M12 2L2 7l10 5 10-5-10-5z', 'M2 17l10 5 10-5', 'M2 12l10 5 10-5'],
  info: ['M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20z', 'M12 16v-4', 'M12 8h.01'],
  tip: ['M9 18h6', 'M10 22h4', 'M12 2a7 7 0 0 0-4 12.7V17h8v-2.3A7 7 0 0 0 12 2z'],
  warning: ['M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z', 'M12 9v4', 'M12 17h.01'],
  chevron: ['M9 6l6 6-6 6'],
  list: ['M4 6h16', 'M4 12h12', 'M4 18h8'],
  'thumb-up': ['M7 10v12', 'M15 5.88L14 10h5.83a2 2 0 0 1 1.92 2.56l-2.33 8A2 2 0 0 1 17.5 22H4a2 2 0 0 1-2-2v-8a2 2 0 0 1 2-2h2.76a2 2 0 0 0 1.79-1.11L12 2a3.13 3.13 0 0 1 3 3.88z'],
  'thumb-down': ['M17 14V2', 'M9 18.12L10 14H4.17a2 2 0 0 1-1.92-2.56l2.33-8A2 2 0 0 1 6.5 2H20a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2h-2.76a2 2 0 0 0-1.79 1.11L12 22a3.13 3.13 0 0 1-3-3.88z'],
}

function createSvgIcon(kind: DocsIconKind, className = 'vf-docs-icon'): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '1.8')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  svg.setAttribute('aria-hidden', 'true')
  svg.setAttribute('class', className)
  for (const d of ICON_PATHS[kind]) {
    const path = document.createElementNS(SVG_NS, 'path')
    path.setAttribute('d', d)
    svg.append(path)
  }
  return svg
}

function createStatusPill(status: 'Live' | 'Mockup'): HTMLSpanElement {
  const pill = el(
    'span',
    status,
    `vf-docs-pill ${status === 'Live' ? 'is-live' : 'is-mockup'}`,
  )
  return pill
}

function attachInternalLink(
  link: HTMLAnchorElement,
  href: string,
  onNavigate?: (path: string) => void,
  signal?: AbortSignal,
): void {
  link.href = href
  if (!onNavigate) return
  link.addEventListener(
    'click',
    (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate(href)
    },
    signal ? { signal } : undefined,
  )
}

function createCopyButton(
  getText: () => string,
  idleLabel: string,
  copyAriaLabel: string,
  toastSuccessMessage: string,
  signal: AbortSignal,
  className = 'vf-docs-copy-btn',
  withIcon = false,
): HTMLButtonElement {
  const btn = el('button', undefined, className) as HTMLButtonElement
  btn.type = 'button'
  btn.setAttribute('aria-label', copyAriaLabel)

  const labelSpan = el('span', idleLabel)
  if (withIcon) {
    btn.append(createSvgIcon('copy', 'vf-docs-icon vf-docs-icon-xs'), labelSpan)
  } else {
    btn.append(labelSpan)
  }

  let resetTimer: number | undefined
  signal.addEventListener(
    'abort',
    () => {
      if (resetTimer !== undefined) {
        window.clearTimeout(resetTimer)
        resetTimer = undefined
      }
    },
    { once: true },
  )
  btn.addEventListener(
    'click',
    () => {
      const payload = getText()
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        void navigator.clipboard.writeText(payload).then(
          () => {
            if (signal.aborted) return
            labelSpan.textContent = 'Copied ✓'
            btn.classList.add('is-copied')
            showToast(toastSuccessMessage, 'ok')
            if (resetTimer !== undefined) window.clearTimeout(resetTimer)
            resetTimer = window.setTimeout(() => {
              labelSpan.textContent = idleLabel
              btn.classList.remove('is-copied')
              resetTimer = undefined
            }, 1600)
          },
          () => {
            if (!signal.aborted) showToast('Clipboard copy failed', 'error')
          },
        )
      } else {
        showToast('Clipboard API unavailable', 'error')
      }
    },
    { signal },
  )
  return btn
}

function createCodeCard(
  label: string,
  code: string,
  copyLabel: string,
  signal: AbortSignal,
): HTMLElement {
  const wrap = el('div', undefined, 'vf-docs-pre')
  const bar = el('div', undefined, 'vf-docs-pre-head')
  bar.append(
    el('span', label, 'vf-docs-pre-label'),
    createCopyButton(() => code, 'Copy', copyLabel, 'Copied to clipboard', signal),
  )
  const pre = el('pre', undefined, 'vf-docs-pre-body')
  pre.append(el('code', code))
  wrap.append(bar, pre)
  return wrap
}

function createCallout(
  tone: 'info' | 'tip' | 'warning',
  title: string,
  body: string,
): HTMLElement {
  const box = el('aside', undefined, `vf-docs-callout is-${tone}`)
  box.setAttribute('role', 'note')
  const head = el('div', undefined, 'vf-docs-callout-head')
  const iconKind: DocsIconKind = tone === 'info' ? 'info' : tone === 'tip' ? 'tip' : 'warning'
  const badgeText = tone === 'info' ? 'INFO' : tone === 'tip' ? 'TIP' : 'WARNING'
  head.append(
    createSvgIcon(iconKind, 'vf-docs-icon vf-docs-callout-icon'),
    el('span', badgeText, 'vf-docs-callout-tag'),
    el('strong', title, 'vf-docs-callout-title'),
  )
  box.append(head, el('p', body, 'vf-docs-callout-body'))
  return box
}

function createSection(
  id: string,
  num: string,
  kickerTitle: string,
  heading: string,
  lead?: string,
  badge?: 'Live' | 'Mockup',
): HTMLElement {
  const section = el('section', undefined, 'vf-docs-section')
  section.id = id
  section.dataset.sectionId = id
  const eyebrowRow = el('div', undefined, 'vf-docs-eyebrow-row')
  eyebrowRow.append(el('p', `${num} / ${kickerTitle.toUpperCase()}`, 'vf-docs-eyebrow'))
  if (badge) {
    eyebrowRow.append(createStatusPill(badge))
  }
  section.append(eyebrowRow, el('h2', heading))
  if (lead) {
    section.append(el('p', lead, 'vf-docs-lead'))
  }
  return section
}

export type MountDocsOptions = Readonly<{
  sectionId?: string
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  probeHealth?: boolean
}>

export function mountDocsPage(root: HTMLElement, options: MountDocsOptions = {}): () => void {
  document.title = 'Documentation — Veriforge'

  const controller = new AbortController()
  const { signal } = controller

  const wrapper = el('div', undefined, 'vf-landing-root vf-docs-root')
  const header = createPublicHeader({
    activePath: '/docs',
    signal,
    onNavigate: options.onNavigate,
  })

  // State shared across product tabs, search, sidebar, content, right TOC, and pagination
  let activeCategoryId = 'all'
  let activeSearchQuery = ''
  let activeSectionId = DOCS_SECTION_IDS[0] ?? 'overview'
  let closeMobileDrawer: (() => void) | undefined

  const sidebarLinks = new Map<string, HTMLAnchorElement[]>()
  const sectionNodes = new Map<string, HTMLElement>()
  const categoryTabButtons = new Map<string, HTMLButtonElement>()
  const searchInputs: HTMLInputElement[] = []
  const navListsContainers: HTMLElement[] = []

  let rightTocAside: HTMLElement | undefined
  let tocGuideLabel: HTMLElement | undefined
  let tocListEl: HTMLUListElement | undefined
  let tocAnchorLinks: HTMLAnchorElement[] = []

  const isTypingElement = (target: EventTarget | null): boolean => {
    if (!target || typeof target !== 'object') return false
    const node = target as { tagName?: string; isContentEditable?: boolean }
    const tag = (node.tagName ?? '').toUpperCase()
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || Boolean(node.isContentEditable)
  }

  // Top Documentation Utility Bar (Product Category Tabs + Search docs Ctrl K)
  const subbar = el('div', undefined, 'vf-docs-subbar')
  const subbarInner = el('div', undefined, 'vf-docs-container vf-docs-subbar-inner')

  const categoryBar = el('div', undefined, 'vf-docs-category-tabs')
  categoryBar.setAttribute('role', 'tablist')
  categoryBar.setAttribute('aria-label', 'Documentation product categories')

  const topSearchWrap = el('div', undefined, 'vf-docs-global-search')
  topSearchWrap.append(createSvgIcon('search', 'vf-docs-icon vf-docs-search-icon'))
  const topSearchInput = el('input', undefined, 'vf-docs-global-search-input') as HTMLInputElement
  topSearchInput.type = 'search'
  topSearchInput.placeholder = 'Search docs...'
  topSearchInput.setAttribute('aria-label', 'Search documentation')
  topSearchInput.setAttribute('autocomplete', 'off')

  const topSearchClear = el('button', '×', 'vf-docs-search-clear') as HTMLButtonElement
  topSearchClear.type = 'button'
  topSearchClear.setAttribute('aria-label', 'Clear documentation search')
  topSearchClear.hidden = true

  const topSearchKbd = el('kbd', 'Ctrl K', 'vf-docs-search-kbd')
  topSearchWrap.append(topSearchInput, topSearchClear, topSearchKbd)
  searchInputs.push(topSearchInput)

  subbarInner.append(categoryBar, topSearchWrap)
  subbar.append(subbarInner)

  const main = el('main', undefined, 'vf-landing-main vf-docs-main')
  const container = el('div', undefined, 'vf-docs-container')
  const shell = el('div', undefined, 'vf-docs-shell')

  // Pagination & Filter status nodes (updated dynamically)
  const filterStatusStrip = el('div', undefined, 'vf-docs-filter-banner')
  filterStatusStrip.hidden = true
  const filterStatusText = el('span', '', 'vf-docs-filter-banner-text')
  const filterResetBtn = el('button', 'Show all docs', 'vf-docs-filter-reset') as HTMLButtonElement
  filterResetBtn.type = 'button'
  filterStatusStrip.append(filterStatusText, filterResetBtn)

  const emptyResultsCard = el('div', undefined, 'vf-docs-empty-card')
  emptyResultsCard.hidden = true
  const emptyResultsTitle = el('h3', 'No matching documentation sections')
  const emptyResultsBody = el(
    'p',
    'Try searching for citation, chunking, osv, e2b, cli, mcp, github app, or triage.',
  )
  const emptyClearBtn = el('button', 'Clear search & filters', 'vf-landing-btn vf-landing-btn-secondary') as HTMLButtonElement
  emptyClearBtn.type = 'button'
  emptyResultsCard.append(emptyResultsTitle, emptyResultsBody, emptyClearBtn)

  const prevLink = el('a', undefined, 'vf-docs-page-card is-prev') as HTMLAnchorElement
  const nextLink = el('a', undefined, 'vf-docs-page-card is-next') as HTMLAnchorElement

  const updatePagination = (currentId: string): void => {
    const visibleIds = filterDocsSections(activeSearchQuery, activeCategoryId)
    const { prev, next } = getDocsPagination(currentId, visibleIds)

    if (prev) {
      prevLink.hidden = false
      prevLink.href = `/docs#${prev.id}`
      prevLink.dataset.sectionId = prev.id
      prevLink.replaceChildren(
        el('span', '← Previous', 'vf-docs-page-dir'),
        el('strong', `${prev.num} · ${prev.label}`, 'vf-docs-page-title'),
      )
    } else {
      prevLink.hidden = true
      prevLink.dataset.sectionId = ''
    }

    if (next) {
      nextLink.hidden = false
      nextLink.href = `/docs#${next.id}`
      nextLink.dataset.sectionId = next.id
      nextLink.replaceChildren(
        el('span', 'Next →', 'vf-docs-page-dir'),
        el('strong', `${next.num} · ${next.label}`, 'vf-docs-page-title'),
      )
    } else {
      nextLink.hidden = true
      nextLink.dataset.sectionId = ''
    }
  }

  const setActiveTocAnchor = (anchorId: string): void => {
    for (const link of tocAnchorLinks) {
      const isActive = link.dataset.tocAnchorId === anchorId
      link.classList.toggle('is-active', isActive)
      if (isActive) {
        link.setAttribute('aria-current', 'location')
      } else {
        link.removeAttribute('aria-current')
      }
    }
  }

  const renderContextualToc = (sectionId: string): void => {
    if (!tocListEl) return
    const activeItem = DOCS_ALL_NAV_ITEMS.find((item) => item.id === sectionId)
    if (rightTocAside) {
      rightTocAside.dataset.activeSection = sectionId
    }
    if (tocGuideLabel) {
      tocGuideLabel.textContent = activeItem ? `${activeItem.num} · ${activeItem.label}` : sectionId
    }
    const anchors = getDocsContextualToc(sectionId)
    tocAnchorLinks = []
    const items: HTMLLIElement[] = []
    anchors.forEach((anchor, idx) => {
      const li = el('li')
      const a = el('a', undefined, `vf-docs-toc-link${idx === 0 ? ' is-active' : ''}`) as HTMLAnchorElement
      a.href = `/docs#${anchor.id}`
      a.dataset.tocAnchorId = anchor.id
      a.dataset.tocParentSection = sectionId
      if (idx === 0) {
        a.setAttribute('aria-current', 'location')
      }
      a.append(el('span', anchor.label, 'vf-docs-toc-label'))
      a.addEventListener(
        'click',
        (event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
          event.preventDefault()
          setActiveTocAnchor(anchor.id)
          const target = document.getElementById(anchor.id) ?? sectionNodes.get(sectionId)
          if (target && typeof target.scrollIntoView === 'function') {
            target.scrollIntoView({
              behavior: prefersReducedMotion() ? 'auto' : 'smooth',
              block: 'start',
            })
          }
          if (typeof window !== 'undefined' && window.history?.replaceState) {
            window.history.replaceState(null, '', `/docs#${anchor.id}`)
          }
        },
        { signal },
      )
      tocAnchorLinks.push(a)
      li.append(a)
      items.push(li)
    })
    tocListEl.replaceChildren(...items)
  }

  const setActiveSection = (id: string): void => {
    activeSectionId = id
    for (const [secId, links] of sidebarLinks.entries()) {
      for (const link of links) {
        link.classList.toggle('is-active', secId === id)
        if (secId === id) {
          link.setAttribute('aria-current', 'location')
        } else {
          link.removeAttribute('aria-current')
        }
      }
    }
    renderContextualToc(id)
    updatePagination(id)
  }

  const applyFilterState = (): void => {
    const visibleIds = filterDocsSections(activeSearchQuery, activeCategoryId)
    const visibleSet = new Set(visibleIds)

    for (const [id, node] of sectionNodes.entries()) {
      node.hidden = !visibleSet.has(id)
    }

    // Update sidebar visibility: search filters sidebar items; category tab keeps full nav reachable while marking category scope
    const needle = activeSearchQuery.trim().toLowerCase()
    for (const host of navListsContainers) {
      let visibleCount = 0
      for (const groupNode of Array.from(host.querySelectorAll<HTMLElement>('.vf-docs-nav-group'))) {
        let groupVisible = 0
        for (const li of Array.from(groupNode.querySelectorAll<HTMLElement>('li'))) {
          const matched = !needle || (li.dataset.keywords ?? '').includes(needle)
          li.hidden = !matched
          if (matched) groupVisible += 1
        }
        groupNode.hidden = groupVisible === 0
        visibleCount += groupVisible
      }
      const notice = host.querySelector<HTMLElement>('.vf-docs-filter-empty')
      if (notice) notice.hidden = visibleCount > 0
    }

    for (const [tabId, btn] of categoryTabButtons.entries()) {
      const selected = tabId === activeCategoryId
      btn.classList.toggle('is-active', selected)
      btn.setAttribute('aria-selected', String(selected))
      btn.tabIndex = selected ? 0 : -1
    }

    topSearchClear.hidden = !activeSearchQuery.trim()
    topSearchKbd.hidden = Boolean(activeSearchQuery.trim())

    const hasActiveFilter = activeCategoryId !== 'all' || Boolean(needle)
    if (hasActiveFilter) {
      const tabLabel = DOCS_PRODUCT_TABS.find((t) => t.id === activeCategoryId)?.label ?? 'All Docs'
      const parts: string[] = []
      if (activeCategoryId !== 'all') parts.push(`Category: ${tabLabel}`)
      if (needle) parts.push(`Query: "${activeSearchQuery.trim()}"`)
      parts.push(`${visibleIds.length} of ${DOCS_ALL_NAV_ITEMS.length} sections`)
      filterStatusText.textContent = parts.join(' · ')
      filterStatusStrip.hidden = false
    } else {
      filterStatusStrip.hidden = true
    }

    emptyResultsCard.hidden = visibleIds.length > 0

    if (visibleIds.length > 0 && !visibleSet.has(activeSectionId)) {
      setActiveSection(visibleIds[0]!)
    } else {
      updatePagination(activeSectionId)
    }
  }

  const scrollToSection = (sectionId: string, pushHash = true): void => {
    const visibleSet = new Set(filterDocsSections(activeSearchQuery, activeCategoryId))
    if (!visibleSet.has(sectionId)) {
      activeCategoryId = 'all'
      if (activeSearchQuery.trim()) {
        activeSearchQuery = ''
        for (const inp of searchInputs) inp.value = ''
      }
      applyFilterState()
    }
    setActiveSection(sectionId)
    const target = sectionNodes.get(sectionId) ?? document.getElementById(sectionId)
    if (!target) return
    if (pushHash && typeof window !== 'undefined' && window.history?.replaceState) {
      const nextUrl = `/docs#${sectionId}`
      if (`${window.location.pathname}${window.location.hash}` !== nextUrl) {
        window.history.replaceState(null, '', nextUrl)
      }
    }
    if (typeof target.scrollIntoView === 'function') {
      target.scrollIntoView({
        behavior: prefersReducedMotion() ? 'auto' : 'smooth',
        block: 'start',
      })
    }
  }

  const resetAllFilters = (): void => {
    activeCategoryId = 'all'
    activeSearchQuery = ''
    for (const inp of searchInputs) inp.value = ''
    applyFilterState()
  }

  filterResetBtn.addEventListener('click', resetAllFilters, { signal })
  emptyClearBtn.addEventListener('click', resetAllFilters, { signal })

  const DOCS_CONTENT_PANEL_ID = 'vf-docs-content-panel'

  const focusSectionTarget = (sectionId: string, fallbackEl?: HTMLElement): void => {
    const target = sectionNodes.get(sectionId) ?? document.getElementById(sectionId)
    if (target && !target.hidden) {
      const heading = target.querySelector<HTMLElement>('h2') ?? target
      heading.setAttribute('tabindex', '-1')
      heading.focus?.({ preventScroll: true })
      return
    }
    fallbackEl?.focus?.()
  }

  const activateCategoryTab = (tab: DocsProductTab): void => {
    activeCategoryId = tab.id
    applyFilterState()
    const visibleAfterTab = filterDocsSections(activeSearchQuery, activeCategoryId)
    if (visibleAfterTab.length === 0) {
      if (tab.id === 'all' && typeof window !== 'undefined' && window.history?.replaceState) {
        window.history.replaceState(null, '', '/docs')
      }
      return
    }
    const targetId = visibleAfterTab.includes(tab.targetSectionId)
      ? tab.targetSectionId
      : visibleAfterTab[0]!
    setActiveSection(targetId)
    if (typeof window !== 'undefined' && window.history?.replaceState) {
      const nextUrl = tab.id === 'all' && targetId === tab.targetSectionId ? '/docs' : `/docs#${targetId}`
      if (`${window.location.pathname}${window.location.hash}` !== nextUrl) {
        window.history.replaceState(null, '', nextUrl)
      }
    }
    if (tab.id !== 'all') {
      const target = sectionNodes.get(targetId) ?? document.getElementById(targetId)
      if (target && typeof target.scrollIntoView === 'function') {
        target.scrollIntoView({
          behavior: prefersReducedMotion() ? 'auto' : 'smooth',
          block: 'start',
        })
      }
    }
  }

  // Populate Product Category Tabs (WAI-ARIA tablist with roving tabindex + arrow/Home/End navigation)
  DOCS_PRODUCT_TABS.forEach((tab, tabIndex) => {
    const btn = el('button', tab.label, `vf-docs-category-tab${tab.id === 'all' ? ' is-active' : ''}`) as HTMLButtonElement
    btn.type = 'button'
    btn.id = `vf-docs-cat-tab-${tab.id}`
    btn.setAttribute('role', 'tab')
    btn.setAttribute('aria-selected', String(tab.id === 'all'))
    btn.setAttribute('aria-controls', DOCS_CONTENT_PANEL_ID)
    btn.tabIndex = tab.id === 'all' ? 0 : -1
    btn.dataset.categoryId = tab.id
    btn.addEventListener('click', () => activateCategoryTab(tab), { signal })
    btn.addEventListener(
      'keydown',
      (event) => {
        let nextIdx: number | undefined
        if (event.key === 'ArrowRight') {
          nextIdx = (tabIndex + 1) % DOCS_PRODUCT_TABS.length
        } else if (event.key === 'ArrowLeft') {
          nextIdx = (tabIndex - 1 + DOCS_PRODUCT_TABS.length) % DOCS_PRODUCT_TABS.length
        } else if (event.key === 'Home') {
          nextIdx = 0
        } else if (event.key === 'End') {
          nextIdx = DOCS_PRODUCT_TABS.length - 1
        }
        if (nextIdx === undefined) return
        event.preventDefault()
        const nextTab = DOCS_PRODUCT_TABS[nextIdx]
        if (nextTab) {
          activateCategoryTab(nextTab)
          categoryTabButtons.get(nextTab.id)?.focus?.()
        }
      },
      { signal },
    )
    categoryTabButtons.set(tab.id, btn)
    categoryBar.append(btn)
  })

  const syncSearchValue = (value: string, source?: HTMLInputElement): void => {
    activeSearchQuery = value
    for (const peer of searchInputs) {
      if (peer !== source && peer.value !== value) peer.value = value
    }
    applyFilterState()
  }

  topSearchInput.addEventListener(
    'input',
    () => syncSearchValue(topSearchInput.value, topSearchInput),
    { signal },
  )
  topSearchClear.addEventListener(
    'click',
    () => {
      syncSearchValue('')
      topSearchInput.focus()
    },
    { signal },
  )
  topSearchInput.addEventListener(
    'keydown',
    (event) => {
      if (event.key === 'Escape') {
        if (activeSearchQuery) {
          event.preventDefault()
          syncSearchValue('')
        }
        topSearchInput.blur()
      }
    },
    { signal },
  )

  // Global Ctrl+K / Cmd+K / "/" search shortcut
  if (typeof window !== 'undefined') {
    window.addEventListener(
      'keydown',
      (event) => {
        if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
          event.preventDefault()
          topSearchInput.focus()
          topSearchInput.select?.()
          return
        }
        if (event.key === '/' && !event.ctrlKey && !event.metaKey && !event.altKey && !isTypingElement(event.target)) {
          event.preventDefault()
          topSearchInput.focus()
          topSearchInput.select?.()
        }
      },
      { signal },
    )
  }

  // Build Left Sticky Sidebar + Mobile Collapsible TOC Drawer
  const buildNavContent = (isMobile: boolean): HTMLElement => {
    const box = el('div', undefined, 'vf-docs-nav-inner')

    // Pinned Quick Links at top of sidebar
    const pinnedWrap = el('div', undefined, 'vf-docs-pinned-links')
    const pinnedItems: ReadonlyArray<{
      label: string
      route?: string
      href: string
      icon: DocsIconKind
      sectionId?: string
      external?: boolean
    }> = [
      { label: 'Quickstart', href: '/docs#getting-started', icon: 'rocket', sectionId: 'getting-started' },
      { label: 'Try Live PR Review', route: '/review', href: '/review', icon: 'review' },
      { label: 'Eval Benchmarks', route: '/eval', href: '/eval', icon: 'eval' },
      { label: 'GitHub Repo', route: '↗', href: GITHUB_REPO_URL, icon: 'github', external: true },
    ]
    for (const item of pinnedItems) {
      const a = el('a', undefined, 'vf-docs-pinned-link')
      if (item.external) {
        a.href = item.href
        a.target = '_blank'
        a.rel = 'noopener noreferrer'
      } else if (item.sectionId) {
        a.href = item.href
        a.addEventListener(
          'click',
          (event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
            event.preventDefault()
            if (isMobile) closeMobileDrawer?.()
            scrollToSection(item.sectionId!, true)
            if (isMobile) focusSectionTarget(item.sectionId!, mobileToggle)
          },
          { signal },
        )
      } else {
        attachInternalLink(a, item.href, options.onNavigate, signal)
      }
      const left = el('span', undefined, 'vf-docs-pinned-left')
      left.append(createSvgIcon(item.icon, 'vf-docs-icon vf-docs-icon-sm'), el('span', item.label))
      a.append(left)
      if (item.route) {
        a.append(el('span', item.route, 'vf-docs-side-route'))
      }
      pinnedWrap.append(a)
    }
    box.append(pinnedWrap)

    if (isMobile) {
      const mobileSearchWrap = el('div', undefined, 'vf-docs-filter-wrap')
      const mobileSearchInput = el('input', undefined, 'vf-docs-filter-input') as HTMLInputElement
      mobileSearchInput.type = 'search'
      mobileSearchInput.placeholder = 'Search docs...'
      mobileSearchInput.setAttribute('aria-label', 'Filter documentation sections')
      mobileSearchInput.addEventListener(
        'input',
        () => syncSearchValue(mobileSearchInput.value, mobileSearchInput),
        { signal },
      )
      mobileSearchWrap.append(mobileSearchInput)
      searchInputs.push(mobileSearchInput)
      box.append(mobileSearchWrap)
    }

    const groupsWrap = el('div', undefined, 'vf-docs-nav-groups')
    navListsContainers.push(groupsWrap)

    const emptyNotice = el('p', 'No sections match that filter.', 'vf-docs-filter-empty')
    emptyNotice.hidden = true

    const renderNavListItem = (item: DocsNavItem): HTMLLIElement => {
      const li = el('li')
      li.dataset.keywords = `${item.num} ${item.label} ${item.keywords} ${item.badge ?? ''}`.toLowerCase()
      const a = el('a', undefined, 'vf-docs-nav-link')
      a.href = `/docs#${item.id}`
      a.dataset.sectionId = item.id
      const mainText = el('span', undefined, 'vf-docs-nav-label-wrap')
      mainText.append(el('span', item.num, 'vf-docs-nav-num'), el('span', item.label, 'vf-docs-nav-text'))
      a.append(mainText)
      if (item.badge) {
        a.append(createStatusPill(item.badge))
      }
      a.addEventListener(
        'click',
        (event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
          event.preventDefault()
          if (isMobile) closeMobileDrawer?.()
          scrollToSection(item.id, true)
          if (isMobile) focusSectionTarget(item.id, mobileToggle)
        },
        { signal },
      )
      const bucket = sidebarLinks.get(item.id) ?? []
      bucket.push(a)
      sidebarLinks.set(item.id, bucket)
      li.append(a)
      return li
    }

    DOCS_NAV_GROUPS.forEach((group, groupIndex) => {
      const groupEl = el('details', undefined, 'vf-docs-nav-group') as HTMLDetailsElement
      groupEl.open = true
      const summary = el('summary', undefined, 'vf-docs-nav-heading')
      summary.append(
        el('span', group.heading),
        createSvgIcon('chevron', 'vf-docs-icon vf-docs-nav-chevron'),
      )
      const ul = el('ul', undefined, 'vf-docs-nav-list')
      for (const item of group.items) {
        ul.append(renderNavListItem(item))
      }
      // Append Dashboard Capabilities [Live] entry inside Operations & Trust
      if (groupIndex === DOCS_NAV_GROUPS.length - 1) {
        ul.append(renderNavListItem(DOCS_ROADMAP_NAV_ITEM))
      }
      groupEl.append(summary, ul)
      groupsWrap.append(groupEl)
    })
    groupsWrap.append(emptyNotice)

    const sideLinks = el('div', undefined, 'vf-docs-side-links')
    const quickLinks: ReadonlyArray<{ label: string; route: string; href: string; external?: boolean; direct?: boolean }> = [
      { label: 'Workspace', route: '/workspace', href: '/workspace' },
      { label: 'Pricing', route: '/pricing', href: '/pricing' },
      { label: 'Health', route: '/healthz', href: '/healthz', direct: true },
      { label: 'GitHub App', route: '↗', href: GITHUB_APP_INSTALL_URL, external: true },
    ]
    for (const ql of quickLinks) {
      const a = el('a', undefined, 'vf-docs-side-link')
      if (ql.external || ql.direct) {
        a.href = ql.href
        a.target = '_blank'
        a.rel = 'noopener noreferrer'
      } else {
        attachInternalLink(a, ql.href, options.onNavigate, signal)
      }
      a.append(el('span', ql.label), el('span', ql.route, 'vf-docs-side-route'))
      sideLinks.append(a)
    }

    box.append(groupsWrap, sideLinks)
    return box
  }

  const mobileToc = el('div', undefined, 'vf-docs-mobile-toc')
  const mobileToggle = el('button', undefined, 'vf-docs-mobile-toggle') as HTMLButtonElement
  mobileToggle.type = 'button'
  mobileToggle.setAttribute('aria-expanded', 'false')
  const mobileDrawer = el('div', undefined, 'vf-docs-mobile-drawer')
  mobileDrawer.id = 'vf-docs-mobile-drawer'
  mobileToggle.setAttribute('aria-controls', mobileDrawer.id)
  mobileToggle.append(el('span', 'On this handbook'), el('span', 'Sections ▾', 'vf-docs-mobile-caret'))

  const sidebar = el('aside', undefined, 'vf-docs-sidebar')
  sidebar.setAttribute('aria-label', 'Documentation sections')
  sidebar.append(buildNavContent(false))

  mobileDrawer.hidden = true
  mobileDrawer.append(buildNavContent(true))
  closeMobileDrawer = () => {
    mobileDrawer.hidden = true
    mobileToggle.setAttribute('aria-expanded', 'false')
  }
  mobileToggle.addEventListener(
    'click',
    () => {
      const nextOpen = mobileDrawer.hidden
      mobileDrawer.hidden = !nextOpen
      mobileToggle.setAttribute('aria-expanded', String(nextOpen))
    },
    { signal },
  )
  mobileToc.append(mobileToggle, mobileDrawer)

  // Center Documentation Column
  const content = el('div', undefined, 'vf-docs-content')
  content.id = DOCS_CONTENT_PANEL_ID

  // Article Hero Header with Copy Page button
  const heroCard = el('header', undefined, 'vf-docs-hero')
  const heroTopRow = el('div', undefined, 'vf-docs-hero-top')
  const badgesRow = el('div', undefined, 'vf-docs-badges')
  badgesRow.append(el('span', 'Technical Handbook', 'vf-docs-badge'))
  const liveBadge = el(
    'span',
    `CHECKING /healthz · ${PRICING_FACTS.priceLabel} Open Access · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP`,
    'vf-docs-badge is-live',
  )
  badgesRow.append(liveBadge)

  const copyPageBtn = createCopyButton(
    () => buildDocsPageMarkdown({ categoryId: activeCategoryId, sectionId: activeSectionId }),
    'Copy page',
    'Copy Markdown summary of this documentation page',
    'Copied Markdown summary to clipboard',
    signal,
    'vf-docs-copy-page-btn',
    true,
  )
  copyPageBtn.dataset.action = 'copy-page'

  heroTopRow.append(badgesRow, copyPageBtn)

  heroCard.append(
    heroTopRow,
    el('h1', 'Veriforge Documentation'),
    el(
      'p',
      'Plain-English engineering documentation for Veriforge: deterministic citation verification, chunked diff coverage, client-side OSV security audits, isolated E2B coding sandboxes, and exact service limits — with every live workspace capability documented up front.',
      'vf-docs-hero-lead',
    ),
  )

  content.append(heroCard, filterStatusStrip, emptyResultsCard)

  // 01 / Overview (Product Cards Grid + KPIs + Architecture Table)
  const s01 = createSection(
    'overview',
    '01',
    'Overview',
    'What Veriforge verifies',
    'Veriforge is an open code verification platform built around three concrete guarantees: every finding is checked against submitted code lines, every response discloses exact chunk and file coverage, and Free ($0) workspaces start with a free GitHub or email account (no credit card).',
  )

  // Featured Full-Width Card + 2-Column Product Cards Grid
  const productGridWrap = el('div', undefined, 'vf-docs-product-grid-wrap')
  productGridWrap.id = 'overview-surfaces'
  const featuredCardData = DOCS_OVERVIEW_CARDS.find((c) => c.featured)
  if (featuredCardData) {
    const featCard = el('article', undefined, 'vf-docs-product-card is-featured')
    const featHead = el('div', undefined, 'vf-docs-product-card-head')
    const featTitleGroup = el('div', undefined, 'vf-docs-product-card-title')
    featTitleGroup.append(
      el('span', undefined, 'vf-docs-product-icon-wrap'),
      el('h3', featuredCardData.title),
      createStatusPill(featuredCardData.badge),
    )
    featTitleGroup.firstElementChild?.append(createSvgIcon(featuredCardData.icon, 'vf-docs-icon'))
    featHead.append(featTitleGroup, el('span', featuredCardData.routeLabel, 'vf-docs-side-route'))

    const featActions = el('div', undefined, 'vf-docs-inline-actions')
    const primaryLink = el('a', 'Open PR Review →', 'vf-landing-btn vf-landing-btn-primary')
    attachInternalLink(primaryLink, featuredCardData.href, options.onNavigate, signal)
    featActions.append(primaryLink)

    if (featuredCardData.secondaryHref && featuredCardData.secondaryLabel) {
      const secLink = el('a', featuredCardData.secondaryLabel, 'vf-landing-btn vf-landing-btn-secondary')
      secLink.href = featuredCardData.secondaryHref
      if (featuredCardData.secondarySectionId) {
        secLink.addEventListener(
          'click',
          (event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
            event.preventDefault()
            scrollToSection(featuredCardData.secondarySectionId!, true)
          },
          { signal },
        )
      }
      featActions.append(secLink)
    }

    featCard.append(featHead, el('p', featuredCardData.description), featActions)
    productGridWrap.append(featCard)
  }

  const productGrid = el('div', undefined, 'vf-docs-product-grid')
  for (const cardData of DOCS_OVERVIEW_CARDS.filter((c) => !c.featured)) {
    const cardLink = el('a', undefined, 'vf-docs-product-card')
    if (cardData.sectionId) {
      cardLink.href = cardData.href
      cardLink.addEventListener(
        'click',
        (event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
          event.preventDefault()
          scrollToSection(cardData.sectionId!, true)
        },
        { signal },
      )
    } else {
      attachInternalLink(cardLink, cardData.href, options.onNavigate, signal)
    }
    const cardHead = el('div', undefined, 'vf-docs-product-card-head')
    const titleGroup = el('div', undefined, 'vf-docs-product-card-title')
    const iconBox = el('span', undefined, 'vf-docs-product-icon-wrap')
    iconBox.append(createSvgIcon(cardData.icon, 'vf-docs-icon'))
    titleGroup.append(iconBox, el('h3', cardData.title))
    cardHead.append(titleGroup, createStatusPill(cardData.badge))
    const cardFoot = el('div', undefined, 'vf-docs-product-card-foot')
    cardFoot.append(el('span', cardData.routeLabel, 'vf-docs-side-route'), el('span', 'Open →', 'vf-docs-product-arrow'))
    cardLink.append(cardHead, el('p', cardData.description), cardFoot)
    productGrid.append(cardLink)
  }
  productGridWrap.append(productGrid)
  s01.append(productGridWrap)

  const kpiGrid = el('div', undefined, 'vf-docs-kpis')
  kpiGrid.id = 'overview-guarantees'
  const kpis: ReadonlyArray<{ title: string; body: string }> = [
    {
      title: 'Citation-Verified Findings',
      body: 'Quoted evidence is checked deterministically against dispatched lines; ungrounded findings are dropped and counted in coverage.citations_dropped.',
    },
    {
      title: 'Explicit Coverage & Model Status',
      body: 'Every response reports chunks_reviewed, files_reviewed, truncated, and model_status so partial or skipped runs never look like a clean pass.',
    },
    {
      title: 'Free Plan ($0, No Credit Card)',
      body: `${PRICING_FACTS.reviewsPerHourPerIp} requests/hour/IP across public PR reviews, coding turns, and E2B sandbox runs. Browser OSV security checks consume 0 server quota.`,
    },
  ]
  for (const kpi of kpis) {
    const c = el('article', undefined, 'vf-docs-kpi-card')
    c.append(el('h3', kpi.title), el('p', kpi.body))
    kpiGrid.append(c)
  }
  s01.append(kpiGrid)

  const archWrap = el('div', undefined, 'vf-docs-table-wrap')
  archWrap.id = 'overview-architecture'
  const archTable = el('table', undefined, 'vf-docs-table')
  const archHead = el('thead')
  const archHeadRow = el('tr')
  for (const col of ['Service', 'Runtime', 'Interface', 'Responsibility']) {
    archHeadRow.append(el('th', col))
  }
  archHead.append(archHeadRow)
  const archBody = el('tbody')
  for (const row of DOCS_ARCHITECTURE_ROWS) {
    const tr = el('tr')
    const c0 = el('td')
    c0.dataset.label = 'Service'
    c0.append(el('code', row.service, 'vf-docs-inline-code'))
    const c1 = el('td', row.runtime)
    c1.dataset.label = 'Runtime'
    const c2 = el('td', row.interface)
    c2.dataset.label = 'Interface'
    const c3 = el('td', row.role)
    c3.dataset.label = 'Responsibility'
    tr.append(c0, c1, c2, c3)
    archBody.append(tr)
  }
  archTable.append(archHead, archBody)
  archWrap.append(archTable)
  s01.append(archWrap)
  sectionNodes.set('overview', s01)
  content.append(s01)

  // 02 / Getting Started (Numbered 1 -> 4 Stepper + Interactive Tabbed Code Switcher + Integration Modes Comparison Table)
  const s02 = createSection(
    'getting-started',
    '02',
    'Getting Started',
    'Run your first citation-verified review in 60 seconds',
    'Follow the 4-step workflow below using the hosted web dashboard (free GitHub/Email account, no credit card), local CLI, Open HTTP API, TypeScript SDK, or stdio MCP server.',
  )

  const stepper = el('ol', undefined, 'vf-docs-stepper')
  stepper.id = 'getting-started-workflow'

  // Step 1
  const st1 = el('li', undefined, 'vf-docs-step-item')
  st1.append(el('span', '1', 'vf-docs-step-num'))
  const st1Body = el('div', undefined, 'vf-docs-step-body')
  st1Body.append(
    el('h3', 'Pick your entry surface'),
    el(
      'p',
      'Sign in free at /review (public GitHub PR URLs) or /verify (raw unified diffs) for an isolated browser workspace, or run directly from your terminal and CI with the CLI or Personal API Key.',
    ),
  )
  const st1Actions = el('div', undefined, 'vf-docs-inline-actions')
  const openRev = el('a', 'Try Live PR Review (/review)', 'vf-landing-btn vf-landing-btn-primary')
  attachInternalLink(openRev, '/review', options.onNavigate, signal)
  const openVer = el('a', 'Open /verify', 'vf-landing-btn vf-landing-btn-secondary')
  attachInternalLink(openVer, '/verify', options.onNavigate, signal)
  const installGhQuick = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-secondary')
  installGhQuick.href = GITHUB_APP_INSTALL_URL
  installGhQuick.target = '_blank'
  installGhQuick.rel = 'noopener noreferrer'
  st1Actions.append(openRev, openVer, installGhQuick)
  st1Body.append(st1Actions)
  st1.append(st1Body)

  // Step 2 (with interactive Tabbed Code Switcher: CLI | HTTP API | TypeScript SDK | MCP Server)
  const st2 = el('li', undefined, 'vf-docs-step-item')
  st2.append(el('span', '2', 'vf-docs-step-num'))
  const st2Body = el('div', undefined, 'vf-docs-step-body')
  st2Body.append(
    el('h3', 'Submit a diff or pull request'),
    el(
      'p',
      'Switch between CLI, raw curl, TypeScript SDK, and stdio MCP below. All clients default to https://veriforge.sieralabs.com.',
    ),
  )

  const codeTabsWrap = el('div', undefined, 'vf-docs-code-tabs')
  const codeTabBar = el('div', undefined, 'vf-docs-code-tablist')
  codeTabBar.setAttribute('role', 'tablist')
  codeTabBar.setAttribute('aria-label', 'Quickstart code examples')
  const codeTabPanelsWrap = el('div', undefined, 'vf-docs-code-panels')

  const quickstartButtons = new Map<string, HTMLButtonElement>()
  const quickstartPanels = new Map<string, HTMLElement>()

  const selectQuickstartTab = (tabId: string): void => {
    for (const [id, btn] of quickstartButtons.entries()) {
      const active = id === tabId
      btn.classList.toggle('is-active', active)
      btn.setAttribute('aria-selected', String(active))
      btn.tabIndex = active ? 0 : -1
    }
    for (const [id, panel] of quickstartPanels.entries()) {
      panel.hidden = id !== tabId
    }
  }

  DOCS_QUICKSTART_TABS.forEach((tab, idx) => {
    const btn = el(
      'button',
      tab.label,
      `vf-docs-code-tab${idx === 0 ? ' is-active' : ''}`,
    ) as HTMLButtonElement
    btn.type = 'button'
    btn.id = `vf-qs-tab-${tab.id}`
    btn.setAttribute('role', 'tab')
    btn.setAttribute('aria-selected', String(idx === 0))
    btn.setAttribute('aria-controls', `vf-qs-panel-${tab.id}`)
    btn.dataset.quickstartTab = tab.id
    btn.tabIndex = idx === 0 ? 0 : -1
    btn.addEventListener('click', () => selectQuickstartTab(tab.id), { signal })
    btn.addEventListener(
      'keydown',
      (event) => {
        if (event.key !== 'ArrowRight' && event.key !== 'ArrowLeft') return
        event.preventDefault()
        const delta = event.key === 'ArrowRight' ? 1 : -1
        const nextIdx = (idx + delta + DOCS_QUICKSTART_TABS.length) % DOCS_QUICKSTART_TABS.length
        const nextTab = DOCS_QUICKSTART_TABS[nextIdx]
        if (nextTab) {
          selectQuickstartTab(nextTab.id)
          quickstartButtons.get(nextTab.id)?.focus()
        }
      },
      { signal },
    )
    quickstartButtons.set(tab.id, btn)
    codeTabBar.append(btn)

    const panel = el('div', undefined, 'vf-docs-code-panel')
    panel.id = `vf-qs-panel-${tab.id}`
    panel.setAttribute('role', 'tabpanel')
    panel.setAttribute('aria-labelledby', btn.id)
    panel.dataset.quickstartPanel = tab.id
    panel.hidden = idx !== 0
    panel.append(createCodeCard(tab.codeLabel, tab.code, tab.copyLabel, signal))
    quickstartPanels.set(tab.id, panel)
    codeTabPanelsWrap.append(panel)
  })

  codeTabsWrap.append(codeTabBar, codeTabPanelsWrap)
  st2Body.append(codeTabsWrap)
  st2.append(st2Body)

  // Step 3
  const st3 = el('li', undefined, 'vf-docs-step-item')
  st3.append(el('span', '3', 'vf-docs-step-num'))
  const st3Body = el('div', undefined, 'vf-docs-step-body')
  st3Body.append(
    el('h3', 'Inspect verified citations & explicit coverage'),
    el(
      'p',
      'Check coverage.complete, chunks_reviewed, citations_verified, citations_dropped, and model_status ("reviewed" vs "skipped"). Every surviving finding carries verbatim quoted lines from your diff.',
    ),
  )
  st3.append(st3Body)

  // Step 4
  const st4 = el('li', undefined, 'vf-docs-step-item')
  st4.append(el('span', '4', 'vf-docs-step-num'))
  const st4Body = el('div', undefined, 'vf-docs-step-body')
  st4Body.append(
    el('h3', 'Automate pull requests & audit dependencies'),
    el(
      'p',
      'Install veriforge-code-review on GitHub for automatic idempotent PR comments (20/hr/installation), or launch /secure and /workspace for zero-quota browser OSV audits and ephemeral E2B sandbox runs.',
    ),
  )
  st4.append(st4Body)

  stepper.append(st1, st2, st3, st4)
  s02.append(
    stepper,
    createCallout(
      'info',
      'Non-waiting 202 polling at Cloudflare edge',
      'POST /v1/open/reviews returns 202 Accepted immediately behind Cloudflare ingress so long multi-chunk reviews never hit HTTP edge timeouts. Poll GET /v1/open/reviews/{job_id} freely — GET polling consumes 0 rate-limit quota.',
    ),
  )

  // Comparison Table 1: Integration Modes
  const modeHeading = el('h3', 'Comparison: Integration Modes', 'vf-docs-subheading')
  modeHeading.id = 'getting-started-modes'
  const modeWrap = el('div', undefined, 'vf-docs-table-wrap')
  const modeTable = el('table', undefined, 'vf-docs-table')
  const modeHead = el('thead')
  const modeHeadRow = el('tr')
  for (const col of ['Integration Mode', 'Auth', 'Limits', 'Best For']) {
    modeHeadRow.append(el('th', col))
  }
  modeHead.append(modeHeadRow)
  const modeBody = el('tbody')
  for (const row of DOCS_INTEGRATION_MODES) {
    const tr = el('tr')
    const c0 = el('td')
    c0.dataset.label = 'Integration Mode'
    const modeCell = el('div', undefined, 'vf-docs-cell-flex')
    modeCell.append(el('strong', row.mode), createStatusPill(row.status))
    c0.append(modeCell)
    const c1 = el('td', row.auth)
    c1.dataset.label = 'Auth'
    const c2 = el('td', row.limits)
    c2.dataset.label = 'Limits'
    const c3 = el('td', row.bestFor)
    c3.dataset.label = 'Best For'
    tr.append(c0, c1, c2, c3)
    modeBody.append(tr)
  }
  modeTable.append(modeHead, modeBody)
  modeWrap.append(modeTable)
  s02.append(modeHeading, modeWrap)

  sectionNodes.set('getting-started', s02)
  content.append(s02)

  // 03 / How Review Works
  const s03 = createSection(
    'how-review-works',
    '03',
    'How Review Works',
    'Chunking, citation verification, coverage & Bug Bank',
    'Every line of the review pipeline is bounded by deterministic caps in services/platform-go so results stay auditable even on large pull requests.',
  )
  const methodGrid = el('div', undefined, 'vf-docs-method-grid')
  methodGrid.id = 'how-review-pipeline'
  const methodCards: ReadonlyArray<{ heading: string; body: string }> = [
    {
      heading: 'Large-Diff Chunking',
      body: `Accepts up to ${PRICING_FACTS.maxFiles} files and ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} total characters (8 MiB HTTP body). Single-call cap is ${PRICING_FACTS.maxFileCharacters.toLocaleString('en-US')} chars/file and ${PRICING_FACTS.maxChunkCharacters.toLocaleString('en-US')} chars/call. Larger inputs auto-split into up to ${PRICING_FACTS.maxChunks} chunks (<= 400k chars each) with up to 20 lines of leading overlap at blank or "}" boundaries, analyzed with up to 4 concurrent chunk calls.`,
    },
    {
      heading: 'Deterministic Citation Verification',
      body: 'Every finding quote is verified verbatim against dispatched content using Python splitlines numbering. Minimum quote length is 8 runes (or >= 3 runes for an exact full line), max 20 lines / 4,000 runes, with a ±5 line drift repair window and [REDACTED] wildcard support on secret-bearing lines. Unverified or ambiguous findings are dropped before returning.',
    },
    {
      heading: 'Explicit Coverage & Model Status',
      body: 'Responses expose coverage.complete, chunks_total, chunks_reviewed, chunks_failed, failed_chunks, files_total, files_reviewed, citations_verified, citations_dropped, truncated, and model_status (reviewed | skipped | failed). Incomplete or skipped runs are disclosed openly.',
    },
    {
      heading: 'Production Bug Bank & Missed Findings',
      body: 'Enabled via VERIFORGE_BUGBANK_ENABLED (true on staging, false locally). Ships with 8,142 curated seed entries in the repository (2 adjudicated Markdown + 8,081 promoted public PR-review patterns + 59 adjudicated bug-report patterns) and learns from confirmed misses adjudicated at /missed-findings. Production retrieval uses 0G qwen3-embedding-8b (4096-dim) + zero-cost IDF-BM25 Hybrid RRF (<1ms, $0, source=0g-embed+hybrid) with automatic fail-open to the local 384-dim deterministic HashedNGramEmbedder (0.25 similarity floor, max 5 entries / 750 tokens). No public endpoint exposes live production bank counts today.',
    },
  ]
  for (const m of methodCards) {
    const card = el('article', undefined, 'vf-docs-method-card')
    card.append(el('h3', m.heading), el('p', m.body))
    methodGrid.append(card)
  }

  const evalCallout = createCallout(
    'tip',
    'Maximize recall with local CLI repository context',
    'In our dated benchmark audit (/eval), supplying local repository context via @sieralabsveriforge/cli improved PR #92 first-catch recall from 5/6 (raw diff) to 6/6 (100%) with 17 verified citations and 0 dropped citations.',
  )
  evalCallout.id = 'how-review-eval'
  const evalLinkRow = el('div', undefined, 'vf-docs-inline-actions')
  const evalLinkBtn = el('a', 'Inspect Eval Benchmarks (/eval) →', 'vf-landing-btn vf-landing-btn-secondary')
  attachInternalLink(evalLinkBtn, '/eval', options.onNavigate, signal)
  evalLinkRow.append(evalLinkBtn)

  const methodNote = el(
    'p',
    'Offline provenance metadata (original PR numbers, repositories, and reviewer identities) is stripped before injecting Bug Patterns Bank entries into the model prompt; held-out evaluation PRs (#51–#53) are strictly excluded.',
    'vf-docs-footnote',
  )
  s03.append(methodGrid, evalCallout, evalLinkRow, methodNote)
  sectionNodes.set('how-review-works', s03)
  content.append(s03)

  // 04 / Workspace Coding & Security Audit
  const s04 = createSection(
    'workspace-security',
    '04',
    'Workspace & Security',
    'E2B cloud sandbox & client-side OSV security audit',
    'The unified /workspace, /verify, and /secure surfaces combine stateless Coding Agent edits, ephemeral E2B code execution, and browser-local security scanning.',
  )
  const sandboxGrid = el('div', undefined, 'vf-docs-method-grid')
  sandboxGrid.id = 'workspace-sandbox'
  const sandboxCards: ReadonlyArray<{ heading: string; body: string }> = [
    {
      heading: 'E2B Cloud Sandbox Isolation',
      body: 'POST /v1/open/coding/run runs Python 3.11 (.py) and Node 20 (.js/.mjs) standard library code in a fresh per-run E2B sandbox with allow_internet_access=False. Enforces a 10s command timeout, 64 KiB retained per stdout/stderr stream (1 MiB combined hard abort), max 2 concurrent runs, and immediate teardown in finally.',
    },
    {
      heading: 'Coding Agent Turn Bounds',
      body: 'POST /v1/open/coding/turns accepts up to 2 MiB body, 50 files (100,000 chars/file, 400,000 total), 8,000-char prompts, and 20 history items; blocks secret filenames (.env* except .env.example, *.pem, *.key, *.p12, id_rsa*, id_ed25519*, credentials*, *secret*). Output is capped at 8 files / 60,000 chars each / 200,000 total.',
    },
    {
      heading: 'Client-Side OSV.dev Dependency Scan',
      body: 'In /secure and /workspace, your browser parses package.json, pnpm-lock.yaml, and yarn.lock (npm); go.mod (Go); Cargo.toml (crates.io); requirements.txt, Pipfile.lock, and poetry.lock (PyPI); pom.xml and build.gradle(.kts) (Maven); composer.json (Packagist); *.csproj and packages.lock.json (NuGet); and Gemfile.lock (RubyGems), then queries https://api.osv.dev/v1/querybatch + /v1/vulns/ with package names and versions only — never source code. Only pinned or single-minimum versions are queried; managed, variable, or catalog entries that cannot be resolved from the file alone are reported as skipped. Caps: 200 queried deps, batch 50, 50 detail fetches, 15s timeout, 0 Veriforge server quota.',
    },
    {
      heading: 'Dependency Hygiene & Runtime Rules',
      body: 'Alongside OSV advisories, the browser scanner flags non-registry sources, unpinned versions, npm install scripts, invalid manifest JSON, and 9 deterministic static runtime rules (up to 200 findings per scan).',
    },
  ]
  for (const sc of sandboxCards) {
    const card = el('article', undefined, 'vf-docs-method-card')
    card.append(el('h3', sc.heading), el('p', sc.body))
    sandboxGrid.append(card)
  }
  s04.append(sandboxGrid)

  const rulesWrap = el('div', undefined, 'vf-docs-table-wrap')
  rulesWrap.id = 'workspace-runtime-rules'
  const rulesTable = el('table', undefined, 'vf-docs-table')
  const rulesHead = el('thead')
  const rulesHeadRow = el('tr')
  for (const col of ['Rule ID', 'Severity', 'Scope', 'What it flags']) {
    rulesHeadRow.append(el('th', col))
  }
  rulesHead.append(rulesHeadRow)
  const rulesBody = el('tbody')
  for (const rule of DOCS_RUNTIME_RULES) {
    const tr = el('tr')
    const c0 = el('td')
    c0.dataset.label = 'Rule ID'
    c0.append(el('code', rule.id, 'vf-docs-inline-code'))
    const c1 = el('td', rule.severity)
    c1.dataset.label = 'Severity'
    const c2 = el('td', rule.scope)
    c2.dataset.label = 'Scope'
    const c3 = el('td', rule.description)
    c3.dataset.label = 'What it flags'
    tr.append(c0, c1, c2, c3)
    rulesBody.append(tr)
  }
  rulesTable.append(rulesHead, rulesBody)
  rulesWrap.append(rulesTable)
  s04.append(
    rulesWrap,
    createCallout(
      'warning',
      'Never submit live secrets or credentials',
      'Pre-dispatch redaction masks recognized token patterns and secret-named assignments, and secret-shaped plain string literals, preserving placeholder and environment-lookup traps; low-entropy passphrases under innocuous names cannot be recognised by shape alone. Keep real API keys, private keys, and production credentials out of open diffs and coding prompts.',
    ),
  )
  sectionNodes.set('workspace-security', s04)
  content.append(s04)

  // 05 / CLI, TypeScript SDK & MCP
  const s05 = createSection(
    'cli-sdk-mcp',
    '05',
    'CLI, SDK & MCP',
    'Published @sieralabsveriforge/* v0.1.0 packages',
    'All three packages are published to npm under @sieralabsveriforge/*@0.1.0 and default to https://veriforge.sieralabs.com (override with VERIFORGE_BASE_URL).',
  )

  const pkgSteps = el('div', undefined, 'vf-docs-pkg-stack')

  const cliRow = el('div', undefined, 'vf-docs-pkg-row')
  cliRow.id = 'pkg-cli'
  const cliInfo = el('div', undefined, 'vf-docs-pkg-info')
  cliInfo.append(
    el('span', 'PACKAGE 01 · CLI (@sieralabsveriforge/cli@0.1.0)', 'vf-card-kicker'),
    el('h3', 'Local git diffs & CI gating'),
    el(
      'p',
      'Supports default working-tree + untracked files (1 MiB/file, 4 MiB total, skips binaries & symlinks), --staged, --committed [ref], or --base <ref>. Flags: --json, --base-url, --mode (review|security|qa), --fail-on (critical|high|medium|low|info|never, default high). Exit codes: 0 clean, 1 findings >= threshold, 2 error/timeout/skipped model.',
    ),
  )
  cliRow.append(
    cliInfo,
    createCodeCard(
      'bash · @sieralabsveriforge/cli',
      [
        'npx -y @sieralabsveriforge/cli@0.1.0 review --base origin/main --fail-on high',
        'npm install -g @sieralabsveriforge/cli@0.1.0',
        'veriforge review --staged --json',
      ].join('\n'),
      'Copy CLI install and usage commands',
      signal,
    ),
  )

  const sdkRow = el('div', undefined, 'vf-docs-pkg-row')
  sdkRow.id = 'pkg-sdk'
  const sdkInfo = el('div', undefined, 'vf-docs-pkg-info')
  sdkInfo.append(
    el('span', 'PACKAGE 02 · TYPESCRIPT SDK (@sieralabsveriforge/sdk@0.1.0)', 'vf-card-kicker'),
    el('h3', 'Programmatic VeriforgeClient'),
    el(
      'p',
      'Exposes submitPullRequestReview(url, opts), submitDiffReview(diff, opts), and getOpenReview(jobId). Enforces HTTPS for all remote hosts (plaintext http: is allowed only for localhost, 127.0.0.1, or ::1 with no embedded credentials).',
    ),
  )
  sdkRow.append(
    sdkInfo,
    createCodeCard(
      'typescript · @sieralabsveriforge/sdk',
      [
        'npm install @sieralabsveriforge/sdk@0.1.0',
        '',
        'import { VeriforgeClient } from "@sieralabsveriforge/sdk";',
        'const client = new VeriforgeClient();',
        'const job = await client.submitDiffReview(unifiedDiff, { wait: false });',
        'const result = await client.getOpenReview(job.job_id);',
      ].join('\n'),
      'Copy TypeScript SDK example',
      signal,
    ),
  )

  const mcpRow = el('div', undefined, 'vf-docs-pkg-row')
  mcpRow.id = 'pkg-mcp'
  const mcpInfo = el('div', undefined, 'vf-docs-pkg-info')
  mcpInfo.append(
    el('span', 'PACKAGE 03 · STDIO MCP SERVER (@sieralabsveriforge/mcp@0.1.0)', 'vf-card-kicker'),
    el('h3', '3 tools for MCP-compatible agents'),
    el(
      'p',
      'Exposes veriforge_review_pull_request, veriforge_review_diff, and veriforge_get_review over stdio (binary veriforge-mcp). Submit tools default to wait: false (wait_seconds 1..900) and validate open-<24hex> job IDs.',
    ),
  )
  mcpRow.append(
    mcpInfo,
    createCodeCard(
      'json · mcpServers configuration',
      JSON.stringify(
        {
          mcpServers: {
            veriforge: {
              command: 'npx',
              args: ['-y', '@sieralabsveriforge/mcp@0.1.0'],
            },
          },
        },
        null,
        2,
      ),
      'Copy MCP server JSON configuration',
      signal,
    ),
  )

  pkgSteps.append(cliRow, sdkRow, mcpRow)
  s05.append(pkgSteps)
  sectionNodes.set('cli-sdk-mcp', s05)
  content.append(s05)

  // 06 / Open HTTP API Reference
  const s06 = createSection(
    'api-reference',
    '06',
    'API Reference',
    'HTTP endpoints, payloads & rate limits',
    'Public open endpoints are proxied at https://veriforge.sieralabs.com without authentication. Public Cloudflare ingress always returns non-waiting 202 Accepted after preparation so long model runs never hit edge timeouts — poll GET /v1/open/reviews/{job_id} until terminal status.',
  )
  const apiWrap = el('div', undefined, 'vf-docs-table-wrap')
  apiWrap.id = 'api-endpoints'
  const apiTable = el('table', undefined, 'vf-docs-table')
  const apiHead = el('thead')
  const apiHeadRow = el('tr')
  for (const col of ['Method', 'Endpoint', 'Access & Limits', 'Behavior']) {
    apiHeadRow.append(el('th', col))
  }
  apiHead.append(apiHeadRow)
  const apiBody = el('tbody')
  for (const row of DOCS_API_ENDPOINTS) {
    const tr = el('tr')
    const c0 = el('td')
    c0.dataset.label = 'Method'
    c0.append(
      el(
        'span',
        row.method,
        `vf-docs-method ${row.method === 'GET' ? 'is-get' : 'is-post'}`,
      ),
    )
    const c1 = el('td')
    c1.dataset.label = 'Endpoint'
    c1.append(el('code', row.path, 'vf-docs-inline-code'))
    const c2 = el('td', row.access)
    c2.dataset.label = 'Access & Limits'
    const c3 = el('td', row.summary)
    c3.dataset.label = 'Behavior'
    tr.append(c0, c1, c2, c3)
    apiBody.append(tr)
  }
  apiTable.append(apiHead, apiBody)
  apiWrap.append(apiTable)
  const apiPayloadCard = createCodeCard(
    'json · POST /v1/open/reviews request & response shape',
    [
      '// Request (provide exactly one of pull_request_url or diff)',
      '{ "pull_request_url": "https://github.com/owner/repo/pull/123", "mode": "review", "wait": false }',
      '',
      '// Terminal GET /v1/open/reviews/{job_id} response (abbreviated)',
      '{',
      '  "job_id": "open-0123456789abcdef01234567",',
      '  "status": "completed",',
      '  "model_status": "reviewed",',
      '  "truncated": false,',
      '  "rate_limit": { "limit": 30, "remaining": 29, "reset_at": "2026-12-16T16:00:00Z" },',
      '  "coverage": {',
      '    "chunks_total": 1, "chunks_reviewed": 1, "chunks_failed": 0,',
      '    "files_total": 4, "files_reviewed": 4, "complete": true,',
      '    "citations_verified": 2, "citations_dropped": 0',
      '  },',
      '  "findings": []',
      '}',
    ].join('\n'),
    'Copy Open Review JSON payload example',
    signal,
  )
  apiPayloadCard.id = 'api-payloads'
  s06.append(apiWrap, apiPayloadCard)
  sectionNodes.set('api-reference', s06)
  content.append(s06)

  // 07 / GitHub App
  const s07 = createSection(
    'github-app',
    '07',
    'GitHub App',
    'Automated pull request review comments',
    'Install veriforge-code-review on GitHub to receive citation-verified PR reviews automatically without configuring CI tokens or secrets.',
  )
  const ghCard = el('div', undefined, 'vf-docs-callout-grid')
  ghCard.id = 'github-app-events'
  const ghFacts: ReadonlyArray<{ title: string; body: string }> = [
    {
      title: 'Events, Bounded Repo Context & Idempotent Comments',
      body: 'Handles pull_request opened, reopened, synchronize, and ready_for_review. Fetches bounded full modified source files and related sibling/relative-import context at the PR head SHA (up to 12 files / 384 KiB, secret-masked, fail-open to diff-only). Updates a single marker-tracked comment (<!-- veriforge-review:... -->) with up to 20 inline findings and skips draft and bot PRs.',
    },
    {
      title: 'Per-Installation Limits & Privacy',
      body: '20 reviews/hour/installation across 4 workers (queue depth 32, 1 MiB webhook cap, GitHub HMAC-SHA256 verified). Private repositories omit public review links and skip public missed-findings comparator collection.',
    },
  ]
  for (const fact of ghFacts) {
    const item = el('article', undefined, 'vf-docs-list-card')
    item.append(el('strong', fact.title), el('p', fact.body))
    ghCard.append(item)
  }
  const ghActionRow = el('div', undefined, 'vf-docs-inline-actions')
  ghActionRow.id = 'github-app-install'
  const ghInstall = el('a', 'Install veriforge-code-review ↗', 'vf-landing-btn vf-landing-btn-primary')
  ghInstall.href = GITHUB_APP_INSTALL_URL
  ghInstall.target = '_blank'
  ghInstall.rel = 'noopener noreferrer'
  const ghDocs = el('a', 'View docs/github-app.md on GitHub ↗', 'vf-landing-btn vf-landing-btn-secondary')
  ghDocs.href = `${GITHUB_REPO_URL}/blob/main/docs/github-app.md`
  ghDocs.target = '_blank'
  ghDocs.rel = 'noopener noreferrer'
  ghActionRow.append(ghInstall, ghDocs)
  s07.append(ghCard, ghActionRow)
  sectionNodes.set('github-app', s07)
  content.append(s07)

  // 08 / Configuration & Self-Hosting
  const s08 = createSection(
    'configuration',
    '08',
    'Configuration',
    'Environment variables & self-hosting',
    'Veriforge has no .veriforge.yml repository config file. Every runtime knob, auth requirement, and rate limit is configured fail-closed through host environment variables.',
  )
  const cfgWrap = el('div', undefined, 'vf-docs-table-wrap')
  cfgWrap.id = 'config-env-vars'
  const cfgTable = el('table', undefined, 'vf-docs-table')
  const cfgHead = el('thead')
  const cfgHeadRow = el('tr')
  for (const col of ['Variable', 'Default', 'Purpose']) {
    cfgHeadRow.append(el('th', col))
  }
  cfgHead.append(cfgHeadRow)
  const cfgBody = el('tbody')
  const envRows: ReadonlyArray<[string, string, string]> = [
    ['VERIFORGE_AI_MODEL_API_KEY', '(empty — opt-in)', 'API key for OpenAI-compatible model endpoint; required for active model analysis.'],
    ['VERIFORGE_AI_MODEL', 'muse-ember-1.1', 'Model identifier used by services/ai-python (300s default timeout).'],
    ['VERIFORGE_OPEN_RATE_LIMIT_PER_IP', '30 / hour', 'Per-IP sliding window shared across /v1/open/reviews, coding/turns, and coding/run.'],
    ['VERIFORGE_RATE_LIMIT_ALLOWLIST', 'localhost (staging IP)', 'Comma-separated IPs/CIDRs exempt from per-IP rate limiting.'],
    ['VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR', '20 / hour', 'Per-installation hourly cap for GitHub App PR webhook reviews.'],
    ['VERIFORGE_BUGBANK_ENABLED', 'false (true in staging)', 'Enables Bug Bank retrieval: 0G qwen3-embedding-8b (4096-dim) + IDF-BM25 Hybrid RRF (source=0g-embed+hybrid) with automatic fail-open to local 384-dim HashedNGramEmbedder.'],
    ['VERIFORGE_BUGBANK_PRODUCTION_DIR', '(optional dir)', 'Directory containing exported production Bug Bank entries alongside the 8,142 curated seeds.'],
    ['VERIFORGE_PLATFORM_AUTH_MODE', 'enforced (staging)', 'Requires Bearer token + X-Veriforge-Tenant on authenticated and operator endpoints.'],
    ['E2B_API_KEY', '(sandbox-runner only)', 'Held exclusively by sandbox-runner over Unix socket for ephemeral E2B execution.'],
    ['VERIFORGE_BASE_URL', 'https://veriforge.sieralabs.com', 'Target base URL used by @sieralabsveriforge/cli, sdk, and mcp.'],
  ]
  for (const [key, def, desc] of envRows) {
    const tr = el('tr')
    const c0 = el('td')
    c0.dataset.label = 'Variable'
    c0.append(el('code', key, 'vf-docs-inline-code'))
    const c1 = el('td', def)
    c1.dataset.label = 'Default'
    const c2 = el('td', desc)
    c2.dataset.label = 'Purpose'
    tr.append(c0, c1, c2)
    cfgBody.append(tr)
  }
  cfgTable.append(cfgHead, cfgBody)
  cfgWrap.append(cfgTable)
  const cfgNote = el('p', undefined, 'vf-docs-footnote')
  cfgNote.id = 'config-self-hosting'
  cfgNote.append(document.createTextNode('Full deployment reference: '))
  const cfgLink = el('a', 'docs/configuration.md on GitHub ↗', 'vf-landing-inline-link')
  cfgLink.href = `${GITHUB_REPO_URL}/blob/main/docs/configuration.md`
  cfgLink.target = '_blank'
  cfgLink.rel = 'noopener noreferrer'
  cfgNote.append(cfgLink, document.createTextNode(' and '), el('code', 'docker-compose.staging.yml', 'vf-docs-inline-code'), document.createTextNode('.'))
  s08.append(cfgWrap, cfgNote)
  sectionNodes.set('configuration', s08)
  content.append(s08)

  // 09 / Honest Limitations
  const s09 = createSection(
    'limitations',
    '09',
    'Honest Limitations',
    'Known gaps & what Veriforge does not claim',
    'Every engineering tool has boundaries. These are the concrete limitations of Veriforge as deployed today.',
  )
  const limList = el('div', undefined, 'vf-docs-list')
  limList.id = 'limitations-scope'
  for (const lim of DOCS_LIMITATIONS) {
    const card = el('article', undefined, 'vf-docs-list-card')
    card.append(el('strong', lim.title), el('p', lim.body))
    limList.append(card)
  }
  s09.append(limList)
  sectionNodes.set('limitations', s09)
  content.append(s09)

  // 10 / Common Questions (FAQ)
  const s10 = createSection(
    'faq',
    '10',
    'Common Questions',
    'Frequently asked questions',
    'Direct answers about accounts, citation drops, large PRs, privacy, and configuration.',
  )
  const faqGrid = el('div', undefined, 'vf-faq-grid')
  faqGrid.id = 'faq-answers'
  DOCS_FAQS.forEach((item, index) => {
    const details = el('details', undefined, 'vf-faq-item')
    if (index < 2) details.open = true
    details.append(el('summary', item.question), el('p', item.answer, 'vf-faq-answer'))
    faqGrid.append(details)
  })
  s10.append(faqGrid)
  sectionNodes.set('faq', s10)
  content.append(s10)

  // 11 / Dashboard Capabilities [Live] — Complete Live Surface & Workspace Matrix
  const s11 = createSection(
    'roadmap-mockups',
    '11',
    'Dashboard Capabilities',
    'Live production surfaces & dashboard workspace capabilities',
    'Every core engine surface and authenticated workspace module — including Triage, Automations, Slack Bot, Analytics, Review Rules, Attack Surface, Supply Chain, and Plan, Usage & API Keys — is live with per-tenant persistence.',
    'Live',
  )

  s11.append(
    createCallout(
      'info',
      'All dashboard workspace modules are live',
      'Sign in with GitHub or email to access persisted Triage, Automations, Slack Bot routing, Team Analytics, Review Rules, Attack Surface, Supply Chain, and Plan, Usage & API Keys across your isolated workspace.',
    ),
  )

  const statusHeading = el('h3', 'Feature Status: Complete Live Production Matrix', 'vf-docs-subheading')
  statusHeading.id = 'capabilities-matrix'
  const statusWrap = el('div', undefined, 'vf-docs-table-wrap')
  const statusTable = el('table', undefined, 'vf-docs-table')
  const statusHead = el('thead')
  const statusHeadRow = el('tr')
  for (const col of ['Feature', 'Surface', 'Status', 'Current Reality']) {
    statusHeadRow.append(el('th', col))
  }
  statusHead.append(statusHeadRow)
  const statusBody = el('tbody')
  for (const row of DOCS_FEATURE_STATUS_ROWS) {
    const tr = el('tr')
    const c0 = el('td')
    c0.dataset.label = 'Feature'
    c0.append(el('strong', row.feature))
    const c1 = el('td')
    c1.dataset.label = 'Surface'
    c1.append(el('code', row.surface, 'vf-docs-inline-code'))
    const c2 = el('td')
    c2.dataset.label = 'Status'
    c2.append(createStatusPill(row.status))
    const c3 = el('td', row.notes)
    c3.dataset.label = 'Current Reality'
    tr.append(c0, c1, c2, c3)
    statusBody.append(tr)
  }
  statusTable.append(statusHead, statusBody)
  statusWrap.append(statusTable)
  s11.append(statusHeading, statusWrap)
  sectionNodes.set('roadmap-mockups', s11)
  content.append(s11)

  // Article Footer: "Was this page helpful?" Feedback Widget + Previous / Next Section Pagination
  const articleFooter = el('footer', undefined, 'vf-docs-article-footer')

  const feedbackBox = el('div', undefined, 'vf-docs-feedback')
  const feedbackPrompt = el('span', 'Was this page helpful?', 'vf-docs-feedback-label')
  const feedbackActions = el('div', undefined, 'vf-docs-feedback-actions')
  const yesBtn = el('button', undefined, 'vf-docs-feedback-btn') as HTMLButtonElement
  yesBtn.type = 'button'
  yesBtn.dataset.feedback = 'yes'
  yesBtn.setAttribute('aria-pressed', 'false')
  yesBtn.append(createSvgIcon('thumb-up', 'vf-docs-icon vf-docs-icon-xs'), el('span', 'Yes'))

  const noBtn = el('button', undefined, 'vf-docs-feedback-btn') as HTMLButtonElement
  noBtn.type = 'button'
  noBtn.dataset.feedback = 'no'
  noBtn.setAttribute('aria-pressed', 'false')
  noBtn.append(createSvgIcon('thumb-down', 'vf-docs-icon vf-docs-icon-xs'), el('span', 'No'))

  const feedbackStatus = el('p', '', 'vf-docs-feedback-ack')
  feedbackStatus.setAttribute('role', 'status')
  feedbackStatus.setAttribute('aria-live', 'polite')
  feedbackStatus.hidden = true

  let currentVote: 'yes' | 'no' | null = null
  const setFeedbackVote = (vote: 'yes' | 'no'): void => {
    currentVote = currentVote === vote ? null : vote
    yesBtn.setAttribute('aria-pressed', String(currentVote === 'yes'))
    noBtn.setAttribute('aria-pressed', String(currentVote === 'no'))
    yesBtn.classList.toggle('is-selected', currentVote === 'yes')
    noBtn.classList.toggle('is-selected', currentVote === 'no')
    if (currentVote === 'yes') {
      feedbackStatus.textContent = 'Thanks for the feedback! Glad these docs helped.'
      feedbackStatus.hidden = false
    } else if (currentVote === 'no') {
      feedbackStatus.textContent = 'Thanks — open an issue on GitHub so we can sharpen this section.'
      feedbackStatus.hidden = false
    } else {
      feedbackStatus.textContent = ''
      feedbackStatus.hidden = true
    }
  }
  yesBtn.addEventListener('click', () => setFeedbackVote('yes'), { signal })
  noBtn.addEventListener('click', () => setFeedbackVote('no'), { signal })

  feedbackActions.append(yesBtn, noBtn)
  feedbackBox.append(feedbackPrompt, feedbackActions, feedbackStatus)

  const paginationNav = el('nav', undefined, 'vf-docs-pagination')
  paginationNav.setAttribute('aria-label', 'Documentation section pagination')

  const wirePaginationLink = (link: HTMLAnchorElement): void => {
    link.addEventListener(
      'click',
      (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        const targetId = link.dataset.sectionId
        if (targetId) scrollToSection(targetId, true)
      },
      { signal },
    )
  }
  wirePaginationLink(prevLink)
  wirePaginationLink(nextLink)
  paginationNav.append(prevLink, nextLink)

  articleFooter.append(feedbackBox, paginationNav)
  content.append(articleFooter)

  // Right Sticky "On this page" TOC — contextual sub-headings for the active guide section (never duplicates left nav)
  const rightToc = el('aside', undefined, 'vf-docs-toc')
  rightToc.setAttribute('aria-label', 'On this page')
  rightTocAside = rightToc

  const tocHeader = el('div', undefined, 'vf-docs-toc-head')
  tocHeader.append(createSvgIcon('list', 'vf-docs-icon vf-docs-icon-xs'), el('span', 'On this page'))

  const tocGuide = el('p', '', 'vf-docs-toc-guide')
  tocGuideLabel = tocGuide

  const tocList = el('ul', undefined, 'vf-docs-toc-list')
  tocListEl = tocList

  const tocActions = el('div', undefined, 'vf-docs-toc-actions')
  const tocCopyBtn = createCopyButton(
    () => buildDocsPageMarkdown({ categoryId: activeCategoryId, sectionId: activeSectionId }),
    'Copy page as Markdown',
    'Copy documentation summary as Markdown',
    'Copied Markdown summary to clipboard',
    signal,
    'vf-docs-toc-action-btn',
    true,
  )
  const tocGhLink = el('a', 'Edit on GitHub ↗', 'vf-docs-toc-action-link')
  tocGhLink.href = `${GITHUB_REPO_URL}/tree/main/docs`
  tocGhLink.target = '_blank'
  tocGhLink.rel = 'noopener noreferrer'
  tocActions.append(tocCopyBtn, tocGhLink)

  rightToc.append(tocHeader, tocGuide, tocList, tocActions)

  shell.append(mobileToc, sidebar, content, rightToc)
  container.append(shell)
  main.append(container)

  const footer = createPublicFooter({
    signal,
    onNavigate: options.onNavigate,
    fetchImpl: options.fetchImpl,
    probeHealth: options.probeHealth,
  })

  wrapper.append(header, subbar, main, footer)
  root.replaceChildren(wrapper)
  observeReveals(wrapper, signal)

  // Scroll-spy for active sidebar link, right TOC, and pagination
  const updateScrollSpy = (): void => {
    const visibleIds = filterDocsSections(activeSearchQuery, activeCategoryId)
    if (visibleIds.length === 0) return
    const probeY = window.scrollY + 160
    let current = visibleIds[0]!
    for (const id of visibleIds) {
      const node = sectionNodes.get(id) ?? document.getElementById(id)
      if (!node || node.hidden) continue
      const top = node.getBoundingClientRect().top + window.scrollY
      if (top <= probeY) {
        current = id
      }
    }
    if (current !== activeSectionId) {
      setActiveSection(current)
    }
  }

  let spyRaf: number | undefined
  if (typeof window !== 'undefined') {
    window.addEventListener(
      'scroll',
      () => {
        if (spyRaf !== undefined) return
        spyRaf = window.requestAnimationFrame(() => {
          spyRaf = undefined
          updateScrollSpy()
        })
      },
      { passive: true, signal },
    )
  }

  // Live /healthz badge update
  const resolvedFetch = options.fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  if (options.probeHealth !== false && resolvedFetch) {
    void probeServiceHealth(resolvedFetch, signal)
      .then((state) => {
        if (signal.aborted) return
        if (state.kind === 'ok') {
          liveBadge.textContent = `LIVE (${state.service}) · ${PRICING_FACTS.priceLabel} Open Access · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP`
        } else {
          liveBadge.classList.remove('is-live')
          liveBadge.textContent = `${PRICING_FACTS.priceLabel} Open Access · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP`
        }
      })
      .catch(() => {
        if (signal.aborted) return
        liveBadge.classList.remove('is-live')
        liveBadge.textContent = `${PRICING_FACTS.priceLabel} Open Access · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP`
      })
  } else {
    liveBadge.textContent = `${PRICING_FACTS.priceLabel} Open Access · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP`
  }

  applyFilterState()

  const initialSection =
    resolveDocsSectionSlug(options.sectionId) ??
    (typeof window !== 'undefined' && window.location?.hash
      ? resolveDocsSectionSlug(window.location.hash.slice(1))
      : undefined)

  if (initialSection) {
    setActiveSection(initialSection)
    queueMicrotask(() => {
      if (!signal.aborted) scrollToSection(initialSection, false)
    })
  } else {
    setActiveSection(DOCS_SECTION_IDS[0] ?? 'overview')
  }

  return () => {
    if (spyRaf !== undefined && typeof window !== 'undefined') {
      window.cancelAnimationFrame(spyRaf)
      spyRaf = undefined
    }
    controller.abort()
  }
}
