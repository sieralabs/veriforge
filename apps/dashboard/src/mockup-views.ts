export type MockupPageId =
  | 'triage'
  | 'automations'
  | 'slack'
  | 'analytics'
  | 'scopes'
  | 'secure-attack-surface'
  | 'secure-supply-chain'
  | 'settings-billing'

export type MockupPageMeta = Readonly<{
  id: MockupPageId
  path: string
  eyebrow: string
  title: string
  subtitle: string
  documentTitle: string
  plannedBackend: string
  liveCtaLabel: string
  liveCtaHref: string
}>

export const MOCKUP_BANNER_LABEL = 'UI MOCKUP · PLANNED TO BUILD'

export const MOCKUP_PAGE_IDS: readonly MockupPageId[] = [
  'triage',
  'automations',
  'slack',
  'analytics',
  'scopes',
  'secure-attack-surface',
  'secure-supply-chain',
  'settings-billing',
] as const

export const MOCKUP_PAGE_META: Readonly<Record<MockupPageId, MockupPageMeta>> = {
  triage: {
    id: 'triage',
    path: '/triage',
    eyebrow: 'Workspace',
    title: 'PR Triage Queue',
    subtitle: 'Cross-repository pull request prioritization with citation-verified P1–P3 risk tiers.',
    documentTitle: 'Triage (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: GitHub App webhook ingestion, cross-repo PR risk scoring, and automated P1–P3 triage queue persistence.',
    liveCtaLabel: 'Open Live PR Review',
    liveCtaHref: '/review',
  },
  automations: {
    id: 'automations',
    path: '/automations',
    eyebrow: 'Workspace',
    title: 'Automations & Workflows',
    subtitle: 'Declarative review gates, Linear/Jira ticket sync, and automated Bug Bank triggers.',
    documentTitle: 'Automations (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: declarative .veriforge.yaml rule runner, Linear/Jira OAuth webhooks, and GitHub status-check policy gates.',
    liveCtaLabel: 'Open Settings & Integrations',
    liveCtaHref: '/settings',
  },
  slack: {
    id: 'slack',
    path: '/slack',
    eyebrow: 'Workspace',
    title: 'Slack Bot & Alerts',
    subtitle: 'Mention @Veriforge in incident or release channels for instant citation-backed PR summaries.',
    documentTitle: 'Slack Bot (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: Slack Events API + OAuth App, @Veriforge slash commands, and channel-level review digest routing.',
    liveCtaLabel: 'Open Live PR Review',
    liveCtaHref: '/review',
  },
  analytics: {
    id: 'analytics',
    path: '/analytics',
    eyebrow: 'Insights',
    title: 'Review Analytics',
    subtitle: 'Organization-wide review volume, verified finding resolution rates, and category trends.',
    documentTitle: 'Analytics (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: per-org review telemetry store, finding acceptance/resolution rollups, and team velocity aggregations.',
    liveCtaLabel: 'View Live Eval Benchmarks',
    liveCtaHref: '/eval',
  },
  scopes: {
    id: 'scopes',
    path: '/scopes',
    eyebrow: 'General',
    title: 'Repository Scopes',
    subtitle: 'Manage connected Git providers, repository allowlists, and per-branch review permissions.',
    documentTitle: 'Scopes (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: multi-org GitHub App installation scopes, GitLab/Bitbucket OAuth connectors, and repo-level policy inheritance.',
    liveCtaLabel: 'Open Settings & Integrations',
    liveCtaHref: '/settings',
  },
  'secure-attack-surface': {
    id: 'secure-attack-surface',
    path: '/secure/attack-surface',
    eyebrow: 'Security',
    title: 'Attack Surface',
    subtitle: 'Submodule-by-lane security coverage matrix mapping HTTP, webhook, and sandbox entrypoints.',
    documentTitle: 'Attack Surface (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: AST entrypoint discovery correlated against Veriforge static runtime rules and multi-language security lanes.',
    liveCtaLabel: 'Run Live Security Audit',
    liveCtaHref: '/secure',
  },
  'secure-supply-chain': {
    id: 'secure-supply-chain',
    path: '/secure/supply-chain',
    eyebrow: 'Security',
    title: 'Supply Chain Protection',
    subtitle: 'Continuous OSV.dev lockfile monitoring, license compliance gates, and CycloneDX SBOM exports.',
    documentTitle: 'Supply Chain Protection (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: continuous OSV.dev lockfile watcher, transitive reachability analysis, license allowlists, and CycloneDX SBOM export.',
    liveCtaLabel: 'Run Live OSV.dev Scan',
    liveCtaHref: '/secure',
  },
  'settings-billing': {
    id: 'settings-billing',
    path: '/settings/billing',
    eyebrow: 'General',
    title: 'Billing & Usage',
    subtitle: 'Workspace quota previews, future seat billing controls, and invoice history.',
    documentTitle: 'Billing & Usage (Mockup) — Veriforge',
    plannedBackend:
      'Planned backend: org seat management, metered quota telemetry, and Stripe billing (Veriforge is currently $0 free open access).',
    liveCtaLabel: 'View Free Limits & Pricing',
    liveCtaHref: '/pricing',
  },
}

const ROUTE_TO_PAGE_ID: Readonly<Record<string, MockupPageId>> = {
  '/triage': 'triage',
  '/automations': 'automations',
  '/slack': 'slack',
  '/analytics': 'analytics',
  '/scopes': 'scopes',
  '/secure/attack-surface': 'secure-attack-surface',
  '/secure/supply-chain': 'secure-supply-chain',
  '/settings/billing': 'settings-billing',
}

export function matchMockupRoute(pathname: string): MockupPageId | undefined {
  const normalized = pathname.length > 1 && pathname.endsWith('/') ? pathname.slice(0, -1) : pathname
  return ROUTE_TO_PAGE_ID[normalized]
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

function isPlainPrimaryClick(event: MouseEvent): boolean {
  return !(event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0)
}

function createNavLink(
  label: string,
  href: string,
  className: string,
  navigate: (path: string) => void,
  signal: AbortSignal,
): HTMLAnchorElement {
  const link = el('a', label, className)
  link.href = href
  link.addEventListener(
    'click',
    (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      navigate(href)
    },
    { signal },
  )
  return link
}

function createMockupBanner(
  meta: MockupPageMeta,
  navigate: (path: string) => void,
  signal: AbortSignal,
): HTMLElement {
  const banner = el('section', undefined, 'vf-mockup-banner')
  banner.dataset.mockup = 'true'
  banner.setAttribute('role', 'region')
  banner.setAttribute('aria-label', 'UI mockup notice')

  const left = el('div', undefined, 'vf-mockup-banner-copy')
  const badgeRow = el('div', undefined, 'vf-mockup-banner-badges')
  badgeRow.append(
    el('span', MOCKUP_BANNER_LABEL, 'vf-mockup-banner-pill'),
    el('span', 'Sample preview data · Not connected to live backend', 'vf-mockup-banner-hint'),
  )
  const desc = el('p', meta.plannedBackend, 'vf-mockup-banner-desc')
  left.append(badgeRow, desc)

  const actions = el('div', undefined, 'vf-mockup-banner-actions')
  actions.append(createNavLink(`${meta.liveCtaLabel} →`, meta.liveCtaHref, 'vf-btn vf-btn-primary', navigate, signal))

  banner.append(left, actions)
  return banner
}

function createPageHeader(meta: MockupPageMeta, sampleTag = 'Sample Mockup Data'): HTMLElement {
  const header = el('header', undefined, 'vf-mockup-header')
  const titleRow = el('div', undefined, 'vf-mockup-header-row')
  const titleWrap = el('div', undefined, 'vf-mockup-header-copy')
  titleWrap.append(
    el('p', meta.eyebrow, 'vf-mockup-eyebrow'),
    el('h1', meta.title, 'vf-mockup-title'),
    el('p', meta.subtitle, 'vf-mockup-subtitle'),
  )
  const tag = el('span', sampleTag, 'vf-mockup-sample-chip')
  titleRow.append(titleWrap, tag)
  header.append(titleRow)
  return header
}

/* -------------------------------------------------------------------------- */
/* 1. Triage Mockup                                                            */
/* -------------------------------------------------------------------------- */

type SampleTriagePr = Readonly<{
  id: string
  repo: string
  prNumber: string
  title: string
  author: string
  priority: 'P1' | 'P2' | 'P3'
  status: string
  diffStats: string
  updated: string
  findings: readonly string[]
}>

const SAMPLE_TRIAGE_PRS: readonly SampleTriagePr[] = [
  {
    id: 'pr-891',
    repo: 'acme-payments/checkout-api',
    prNumber: '#891',
    title: 'Verify Stripe webhook signatures before idempotency insert',
    author: 'maya-chen',
    priority: 'P1',
    status: 'Changes Requested',
    diffStats: '+148 -32',
    updated: '12m ago (sample)',
    findings: ['1 P1 Auth bypass on replay', '1 P2 Nil pointer on missing header'],
  },
  {
    id: 'pr-412',
    repo: 'veriforgeai/veriforge',
    prNumber: '#412',
    title: 'Stream diff chunks through bounded worker pool',
    author: 'dev-ops-bot',
    priority: 'P1',
    status: 'Needs Attention',
    diffStats: '+312 -94',
    updated: '38m ago (sample)',
    findings: ['1 P1 Unbounded goroutine leak on cancel', '2 P3 Style citations'],
  },
  {
    id: 'pr-204',
    repo: 'acme-core/auth-gateway',
    prNumber: '#204',
    title: 'Rotate OAuth PKCE verifiers across multi-region edge caches',
    author: 'r-patel',
    priority: 'P2',
    status: 'Awaiting Fix',
    diffStats: '+87 -19',
    updated: '1h ago (sample)',
    findings: ['1 P2 Timing-sensitive token comparison'],
  },
  {
    id: 'pr-518',
    repo: 'acme-web/dashboard-ui',
    prNumber: '#518',
    title: 'Virtualize large diff hunks in session review drawer',
    author: 'elena-k',
    priority: 'P2',
    status: 'In Review',
    diffStats: '+214 -120',
    updated: '2h ago (sample)',
    findings: ['1 P2 Stale ResizeObserver listener on unmount'],
  },
  {
    id: 'pr-77',
    repo: 'acme-infra/sandbox-runner',
    prNumber: '#77',
    title: 'Pin E2B rootfs image digest and tighten egress allowlist',
    author: 'k-sato',
    priority: 'P3',
    status: 'Ready to Merge',
    diffStats: '+24 -8',
    updated: '4h ago (sample)',
    findings: ['0 blocking findings · 1 P3 Informational note'],
  },
]

function renderTriageView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  const kpiGrid = el('div', undefined, 'vf-mockup-kpi-grid')
  const kpis = [
    { label: 'Queued PRs (sample)', value: '5', detail: 'Across 4 sample repos' },
    { label: 'Blocking P1 (sample)', value: '2', detail: 'Require author fix before merge' },
    { label: 'Verified Citations (sample)', value: '14', detail: 'Line-anchored findings' },
    { label: 'Target Median Turnaround', value: '42s', detail: 'Simulated SLA target' },
  ]
  for (const kpi of kpis) {
    const card = el('article', undefined, 'vf-mockup-kpi-card')
    card.append(
      el('span', kpi.label, 'vf-mockup-kpi-label'),
      el('strong', kpi.value, 'vf-mockup-kpi-value tabular-nums'),
      el('span', kpi.detail, 'vf-mockup-kpi-detail'),
    )
    kpiGrid.append(card)
  }

  const toolbar = el('div', undefined, 'vf-mockup-toolbar')
  const filterGroup = el('div', undefined, 'vf-mockup-filter-group')
  filterGroup.setAttribute('role', 'group')
  filterGroup.setAttribute('aria-label', 'Filter sample triage queue by priority')

  const filters: readonly { id: 'all' | 'P1' | 'P2' | 'P3'; label: string }[] = [
    { id: 'all', label: `All (${SAMPLE_TRIAGE_PRS.length})` },
    { id: 'P1', label: `P1 Critical (${SAMPLE_TRIAGE_PRS.filter((p) => p.priority === 'P1').length})` },
    { id: 'P2', label: `P2 Major (${SAMPLE_TRIAGE_PRS.filter((p) => p.priority === 'P2').length})` },
    { id: 'P3', label: `P3 Minor (${SAMPLE_TRIAGE_PRS.filter((p) => p.priority === 'P3').length})` },
  ]

  let activeFilter: 'all' | 'P1' | 'P2' | 'P3' = 'all'
  const filterButtons = new Map<string, HTMLButtonElement>()
  const listWrap = el('div', undefined, 'vf-mockup-stack')

  function renderCards(): void {
    listWrap.replaceChildren()
    const visible =
      activeFilter === 'all'
        ? SAMPLE_TRIAGE_PRS
        : SAMPLE_TRIAGE_PRS.filter((pr) => pr.priority === activeFilter)

    for (const pr of visible) {
      const card = el('article', undefined, 'vf-mockup-card vf-mockup-pr-card')
      const top = el('div', undefined, 'vf-mockup-pr-top')
      const metaLeft = el('div', undefined, 'vf-mockup-pr-meta')
      metaLeft.append(
        el('span', pr.priority, `vf-mockup-sev is-${pr.priority.toLowerCase()}`),
        el('span', `${pr.repo} ${pr.prNumber}`, 'vf-mockup-mono'),
        el('span', `by @${pr.author}`, 'vf-mockup-muted'),
      )
      const metaRight = el('div', undefined, 'vf-mockup-pr-meta')
      metaRight.append(
        el('span', pr.diffStats, 'vf-mockup-diff-stat tabular-nums'),
        el('span', pr.status, 'vf-mockup-status-pill'),
      )
      top.append(metaLeft, metaRight)

      const title = el('h3', pr.title, 'vf-mockup-card-title')

      const findingsRow = el('div', undefined, 'vf-mockup-chip-row')
      for (const finding of pr.findings) {
        findingsRow.append(el('span', finding, 'vf-mockup-tag'))
      }

      const footer = el('div', undefined, 'vf-mockup-pr-footer')
      footer.append(el('span', pr.updated, 'vf-mockup-muted'))
      const cardActions = el('div', undefined, 'vf-mockup-inline-actions')
      cardActions.append(
        createNavLink('Run Live Review', '/review', 'vf-mockup-inline-link', navigate, signal),
        createNavLink('Verify Diff', '/verify', 'vf-mockup-inline-link', navigate, signal),
      )
      footer.append(cardActions)

      card.append(top, title, findingsRow, footer)
      listWrap.append(card)
    }
  }

  for (const f of filters) {
    const btn = el('button', f.label, 'vf-mockup-filter-btn') as HTMLButtonElement
    btn.type = 'button'
    btn.setAttribute('aria-pressed', f.id === activeFilter ? 'true' : 'false')
    if (f.id === activeFilter) btn.classList.add('is-active')
    btn.addEventListener(
      'click',
      () => {
        activeFilter = f.id
        for (const [id, button] of filterButtons) {
          const selected = id === activeFilter
          button.classList.toggle('is-active', selected)
          button.setAttribute('aria-pressed', selected ? 'true' : 'false')
        }
        renderCards()
      },
      { signal },
    )
    filterButtons.set(f.id, btn)
    filterGroup.append(btn)
  }

  const repoNote = el('span', 'Scope: All connected repositories (sample preview)', 'vf-mockup-muted')
  toolbar.append(filterGroup, repoNote)

  renderCards()
  container.append(kpiGrid, toolbar, listWrap)
}

/* -------------------------------------------------------------------------- */
/* 2. Automations Mockup                                                       */
/* -------------------------------------------------------------------------- */

type SampleAutomationRule = Readonly<{
  id: string
  name: string
  category: 'PR Gate' | 'Issue Sync' | 'Security Policy'
  trigger: string
  target: string
  defaultEnabled: boolean
}>

const SAMPLE_AUTOMATIONS: readonly SampleAutomationRule[] = [
  {
    id: 'rule-p1-gate',
    name: 'Block merge on verified P1 security finding',
    category: 'PR Gate',
    trigger: 'pull_request.synchronize',
    target: 'GitHub Required Check',
    defaultEnabled: true,
  },
  {
    id: 'rule-linear-sync',
    name: 'Sync Linear ticket status & attach citation summary',
    category: 'Issue Sync',
    trigger: 'pull_request.opened',
    target: 'Linear Workspace',
    defaultEnabled: true,
  },
  {
    id: 'rule-jira-cve',
    name: 'Open Jira security bug for unpatched CVSS >= 7.0',
    category: 'Security Policy',
    trigger: 'osv_scan.critical_finding',
    target: 'Jira Security Board',
    defaultEnabled: false,
  },
  {
    id: 'rule-bugbank-hotfix',
    name: 'Queue merged hotfix PRs for Bug Bank adjudication',
    category: 'PR Gate',
    trigger: 'pull_request.merged [label:hotfix]',
    target: 'Learnings & Bug Bank',
    defaultEnabled: true,
  },
]

function renderAutomationsView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  const flowCard = el('section', undefined, 'vf-mockup-card')
  const flowHeader = el('div', undefined, 'vf-mockup-card-head')
  flowHeader.append(
    el('h2', 'Featured Flow Template: Issue → PR → Verified Gate', 'vf-mockup-section-title'),
    el('span', 'Template Preview (Mockup)', 'vf-mockup-status-pill'),
  )

  const pipeline = el('div', undefined, 'vf-mockup-pipeline')
  const stages = [
    { step: '01 Trigger', title: 'Linear / Jira Issue', detail: 'Links ENG-482 acceptance criteria' },
    { step: '02 Review', title: 'GitHub PR Opened', detail: 'Chunks diff & runs citation checks' },
    { step: '03 Policy', title: 'Veriforge Verification', detail: 'Blocks merge if P1 finding unfixed' },
    { step: '04 Notify', title: 'Slack Thread Digest', detail: 'Posts file:line citations to channel' },
  ]
  stages.forEach((stage, idx) => {
    const node = el('div', undefined, 'vf-mockup-pipeline-node')
    node.append(
      el('span', stage.step, 'vf-mockup-mono'),
      el('strong', stage.title),
      el('p', stage.detail, 'vf-mockup-muted'),
    )
    pipeline.append(node)
    if (idx < stages.length - 1) {
      const arrow = el('span', '→', 'vf-mockup-pipeline-arrow')
      arrow.setAttribute('aria-hidden', 'true')
      pipeline.append(arrow)
    }
  })
  flowCard.append(flowHeader, pipeline)

  const tableCard = el('section', undefined, 'vf-mockup-card')
  const tableHead = el('div', undefined, 'vf-mockup-card-head')
  tableHead.append(
    el('h2', 'Workflow Triggers & Rules (Sample)', 'vf-mockup-section-title'),
    el('span', 'Toggles update local preview only — not persisted', 'vf-mockup-muted'),
  )

  const tableWrap = el('div', undefined, 'vf-mockup-table-wrap')
  const table = el('table', undefined, 'vf-mockup-table')
  const thead = el('thead')
  const headRow = el('tr')
  for (const col of ['Rule Name', 'Category', 'Event Trigger', 'Target', 'Preview State']) {
    headRow.append(el('th', col))
  }
  thead.append(headRow)

  const tbody = el('tbody')
  for (const rule of SAMPLE_AUTOMATIONS) {
    let enabled = rule.defaultEnabled
    const tr = el('tr')
    tr.append(
      el('td', rule.name),
      el('td', rule.category),
      el('td', rule.trigger, 'vf-mockup-mono'),
      el('td', rule.target),
    )
    const toggleTd = el('td')
    const toggleBtn = el(
      'button',
      enabled ? 'Enabled (sample)' : 'Paused (sample)',
      'vf-mockup-toggle-btn',
    ) as HTMLButtonElement
    toggleBtn.type = 'button'
    toggleBtn.classList.toggle('is-on', enabled)
    toggleBtn.setAttribute('aria-pressed', enabled ? 'true' : 'false')
    toggleBtn.addEventListener(
      'click',
      () => {
        enabled = !enabled
        toggleBtn.classList.toggle('is-on', enabled)
        toggleBtn.setAttribute('aria-pressed', enabled ? 'true' : 'false')
        toggleBtn.textContent = enabled ? 'Enabled (sample)' : 'Paused (sample)'
      },
      { signal },
    )
    toggleTd.append(toggleBtn)
    tr.append(toggleTd)
    tbody.append(tr)
  }

  table.append(thead, tbody)
  tableWrap.append(table)

  const tableFoot = el('div', undefined, 'vf-mockup-card-foot')
  tableFoot.append(
    el('span', 'Want real CLI / GitHub App automation right now?', 'vf-mockup-muted'),
    createNavLink('Configure Live Integrations →', '/settings', 'vf-mockup-inline-link', navigate, signal),
  )

  tableCard.append(tableHead, tableWrap, tableFoot)
  container.append(flowCard, tableCard)
}

/* -------------------------------------------------------------------------- */
/* 3. Slack Bot Mockup                                                         */
/* -------------------------------------------------------------------------- */

function renderSlackView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  const twoCol = el('div', undefined, 'vf-mockup-two-col')

  const onboardCard = el('section', undefined, 'vf-mockup-card')
  onboardCard.append(el('h2', 'Slack Workspace Onboarding (Preview)', 'vf-mockup-section-title'))

  const steps = [
    {
      num: '1',
      title: 'Authorize Slack OAuth App',
      copy: 'Install @Veriforge into your engineering workspace with channel mention & slash-command scopes.',
      status: 'Planned',
    },
    {
      num: '2',
      title: 'Map Repositories to Channels',
      copy: 'Route P1 findings from checkout-api and auth-gateway directly to incident war-rooms.',
      status: 'Planned',
    },
    {
      num: '3',
      title: 'Enable @Veriforge Commands',
      copy: 'Ask @Veriforge to summarize open PRs, check CVE exposure, or link Bug Bank precedents.',
      status: 'Planned',
    },
  ]

  const stepList = el('ol', undefined, 'vf-mockup-step-list')
  for (const s of steps) {
    const li = el('li', undefined, 'vf-mockup-step-item')
    const badge = el('span', s.num, 'vf-mockup-step-num')
    const body = el('div', undefined, 'vf-mockup-step-body')
    const head = el('div', undefined, 'vf-mockup-step-head')
    head.append(el('strong', s.title), el('span', s.status, 'vf-mockup-status-pill'))
    body.append(head, el('p', s.copy, 'vf-mockup-muted'))
    li.append(badge, body)
    stepList.append(li)
  }

  const onboardActions = el('div', undefined, 'vf-mockup-inline-actions')
  const disabledBtn = el('button', 'Connect Slack (Coming Soon)', 'secondary-button') as HTMLButtonElement
  disabledBtn.type = 'button'
  disabledBtn.disabled = true
  onboardActions.append(
    disabledBtn,
    createNavLink('Open Live Integrations →', '/settings', 'vf-mockup-inline-link', navigate, signal),
  )

  onboardCard.append(stepList, onboardActions)

  const slackCard = el('section', undefined, 'vf-mockup-card vf-mockup-slack-card')
  const slackBar = el('div', undefined, 'vf-mockup-slack-header')
  slackBar.append(
    el('strong', '#checkout-war-room', 'vf-mockup-mono'),
    el('span', 'Simulated Slack Thread Preview', 'vf-mockup-status-pill'),
  )

  const userMsg = el('div', undefined, 'vf-mockup-slack-msg')
  const userHead = el('div', undefined, 'vf-mockup-slack-msg-head')
  userHead.append(el('strong', 'maya.chen'), el('span', '10:42 AM · sample', 'vf-mockup-muted'))
  userMsg.append(
    userHead,
    el('p', '@Veriforge check PR #891 before we cut release-2026.12 — any blocking auth regressions?'),
  )

  const botMsg = el('div', undefined, 'vf-mockup-slack-msg is-bot')
  const botHead = el('div', undefined, 'vf-mockup-slack-msg-head')
  botHead.append(
    el('strong', 'Veriforge Bot'),
    el('span', 'APP · MOCKUP', 'vf-mockup-sev is-p2'),
    el('span', '10:42 AM', 'vf-mockup-muted'),
  )
  const attachment = el('div', undefined, 'vf-mockup-slack-attachment')
  attachment.append(
    el('p', 'PR #891 · acme-payments/checkout-api — 2 verified findings (1 P1, 1 P2)', 'vf-mockup-slack-attach-title'),
    el('code', 'payments/webhook.go:142 — Signature check runs after idempotency key insert', 'vf-mockup-code-pill'),
    el(
      'p',
      'Suggested fix: validate HMAC signature & timestamp window before persisting webhook event IDs so forged payloads cannot poison retry caches.',
      'vf-mockup-muted',
    ),
  )
  const botActions = el('div', undefined, 'vf-mockup-inline-actions')
  botActions.append(
    createNavLink('Open Live PR Review', '/review', 'vf-mockup-inline-link', navigate, signal),
    createNavLink('Fix in Coding Agent', '/workspace', 'vf-mockup-inline-link', navigate, signal),
  )
  attachment.append(botActions)
  botMsg.append(botHead, attachment)

  slackCard.append(slackBar, userMsg, botMsg)
  twoCol.append(onboardCard, slackCard)

  const routeCard = el('section', undefined, 'vf-mockup-card')
  routeCard.append(el('h2', 'Sample Channel Alert Routing', 'vf-mockup-section-title'))
  const tableWrap = el('div', undefined, 'vf-mockup-table-wrap')
  const table = el('table', undefined, 'vf-mockup-table')
  const thead = el('thead')
  const hr = el('tr')
  for (const h of ['Slack Channel', 'Repository Scope', 'Alert Threshold', 'Delivery Mode']) {
    hr.append(el('th', h))
  }
  thead.append(hr)
  const tbody = el('tbody')
  const rows = [
    ['#checkout-war-room', 'acme-payments/checkout-api', 'P1 + Security', 'Instant thread reply (sample)'],
    ['#secops-alerts', 'All repositories', 'CVSS >= 7.0 & Runtime Rules', 'Instant alert (sample)'],
    ['#eng-platform', 'veriforgeai/veriforge', 'Daily digest', '09:00 UTC summary (sample)'],
  ]
  for (const row of rows) {
    const tr = el('tr')
    row.forEach((cell, idx) => tr.append(el('td', cell, idx === 0 || idx === 1 ? 'vf-mockup-mono' : undefined)))
    tbody.append(tr)
  }
  table.append(thead, tbody)
  tableWrap.append(table)
  routeCard.append(tableWrap)

  container.append(twoCol, routeCard)
}

/* -------------------------------------------------------------------------- */
/* 4. Analytics Mockup                                                         */
/* -------------------------------------------------------------------------- */

type AnalyticsRangeKey = '7d' | '30d' | '90d'

const SAMPLE_ANALYTICS_DATA: Readonly<
  Record<
    AnalyticsRangeKey,
    Readonly<{
      prsReviewed: string
      prsDelta: string
      findingsCaught: string
      findingsDelta: string
      timeSaved: string
      bugBankRate: string
      categories: readonly { name: string; count: number; pct: number }[]
    }>
  >
> = {
  '7d': {
    prsReviewed: '48',
    prsDelta: '+14% (sample)',
    findingsCaught: '29',
    findingsDelta: '9 P1 · 13 P2 · 7 P3',
    timeSaved: '19.5 hrs',
    bugBankRate: '76%',
    categories: [
      { name: 'Auth & Access Control', count: 8, pct: 80 },
      { name: 'Concurrency & Race Conditions', count: 7, pct: 70 },
      { name: 'Input Validation & Injection', count: 6, pct: 60 },
      { name: 'Dependency CVE / OSV', count: 5, pct: 50 },
      { name: 'Resource & Listener Leaks', count: 3, pct: 30 },
    ],
  },
  '30d': {
    prsReviewed: '194',
    prsDelta: '+22% (sample)',
    findingsCaught: '118',
    findingsDelta: '31 P1 · 54 P2 · 33 P3',
    timeSaved: '82 hrs',
    bugBankRate: '81%',
    categories: [
      { name: 'Concurrency & Race Conditions', count: 34, pct: 92 },
      { name: 'Auth & Access Control', count: 29, pct: 78 },
      { name: 'Input Validation & Injection', count: 24, pct: 65 },
      { name: 'Dependency CVE / OSV', count: 19, pct: 51 },
      { name: 'Resource & Listener Leaks', count: 12, pct: 32 },
    ],
  },
  '90d': {
    prsReviewed: '612',
    prsDelta: '+38% (sample)',
    findingsCaught: '364',
    findingsDelta: '89 P1 · 168 P2 · 107 P3',
    timeSaved: '248 hrs',
    bugBankRate: '84%',
    categories: [
      { name: 'Concurrency & Race Conditions', count: 108, pct: 95 },
      { name: 'Auth & Access Control', count: 91, pct: 80 },
      { name: 'Input Validation & Injection', count: 76, pct: 67 },
      { name: 'Dependency CVE / OSV', count: 52, pct: 46 },
      { name: 'Resource & Listener Leaks', count: 37, pct: 33 },
    ],
  },
}

function renderAnalyticsView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  let activeRange: AnalyticsRangeKey = '30d'
  const toolbar = el('div', undefined, 'vf-mockup-toolbar')
  const rangeGroup = el('div', undefined, 'vf-mockup-filter-group')
  rangeGroup.setAttribute('role', 'group')
  rangeGroup.setAttribute('aria-label', 'Sample analytics date range')

  const rangeButtons = new Map<AnalyticsRangeKey, HTMLButtonElement>()
  const kpiGrid = el('div', undefined, 'vf-mockup-kpi-grid')
  const barsWrap = el('div', undefined, 'vf-mockup-bars')

  function renderMetrics(): void {
    const data = SAMPLE_ANALYTICS_DATA[activeRange]
    kpiGrid.replaceChildren()
    const cards = [
      { label: 'PRs Reviewed (sample)', value: data.prsReviewed, detail: data.prsDelta },
      { label: 'Verified Findings (sample)', value: data.findingsCaught, detail: data.findingsDelta },
      { label: 'Est. Review Time Saved (sample)', value: data.timeSaved, detail: 'Simulated engineering hours' },
      { label: 'Bug Bank Match Rate (sample)', value: data.bugBankRate, detail: 'Sample replay correlation' },
    ]
    for (const item of cards) {
      const card = el('article', undefined, 'vf-mockup-kpi-card')
      card.append(
        el('span', item.label, 'vf-mockup-kpi-label'),
        el('strong', item.value, 'vf-mockup-kpi-value tabular-nums'),
        el('span', item.detail, 'vf-mockup-kpi-detail'),
      )
      kpiGrid.append(card)
    }

    barsWrap.replaceChildren()
    for (const cat of data.categories) {
      const row = el('div', undefined, 'vf-mockup-bar-row')
      const head = el('div', undefined, 'vf-mockup-bar-head')
      head.append(el('span', cat.name), el('span', `${cat.count} findings (sample)`, 'vf-mockup-mono'))
      const track = el('div', undefined, 'vf-mockup-bar-track')
      const fill = el('div', undefined, 'vf-mockup-bar-fill')
      fill.style.width = `${cat.pct}%`
      track.append(fill)
      row.append(head, track)
      barsWrap.append(row)
    }
  }

  const ranges: readonly { key: AnalyticsRangeKey; label: string }[] = [
    { key: '7d', label: 'Last 7 days' },
    { key: '30d', label: 'Last 30 days' },
    { key: '90d', label: 'Last 90 days' },
  ]
  for (const r of ranges) {
    const btn = el('button', r.label, 'vf-mockup-filter-btn') as HTMLButtonElement
    btn.type = 'button'
    btn.classList.toggle('is-active', r.key === activeRange)
    btn.setAttribute('aria-pressed', r.key === activeRange ? 'true' : 'false')
    btn.addEventListener(
      'click',
      () => {
        activeRange = r.key
        for (const [key, button] of rangeButtons) {
          const selected = key === activeRange
          button.classList.toggle('is-active', selected)
          button.setAttribute('aria-pressed', selected ? 'true' : 'false')
        }
        renderMetrics()
      },
      { signal },
    )
    rangeButtons.set(r.key, btn)
    rangeGroup.append(btn)
  }

  toolbar.append(
    rangeGroup,
    createNavLink('See Real Measured Eval Benchmarks (/eval) →', '/eval', 'vf-mockup-inline-link', navigate, signal),
  )

  const chartCard = el('section', undefined, 'vf-mockup-card')
  const chartHead = el('div', undefined, 'vf-mockup-card-head')
  chartHead.append(
    el('h2', 'Verified Findings by Defect Category (Sample Preview)', 'vf-mockup-section-title'),
    el('span', 'Mockup Telemetry', 'vf-mockup-status-pill'),
  )
  chartCard.append(chartHead, barsWrap)

  const evalCallout = el('section', undefined, 'vf-mockup-card vf-mockup-callout')
  evalCallout.append(
    el('strong', 'Looking for real, non-mockup numbers?'),
    el(
      'p',
      'Veriforge publishes real dated evaluation snapshots (first-catch recall, held-out replay, and language lane metrics) on the live Evaluation page.',
      'vf-mockup-muted',
    ),
    createNavLink('Open Live /eval Benchmarks →', '/eval', 'vf-mockup-inline-link', navigate, signal),
  )

  renderMetrics()
  container.append(toolbar, kpiGrid, chartCard, evalCallout)
}

/* -------------------------------------------------------------------------- */
/* 5. Scopes Mockup                                                            */
/* -------------------------------------------------------------------------- */

function renderScopesView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  const providers = [
    { name: 'GitHub App', status: 'Live on /settings', detail: 'veriforge-code-review installation scopes (sample org view)' },
    { name: 'GitLab', status: 'Planned', detail: 'OAuth group hooks & merge request review notes' },
    { name: 'Bitbucket', status: 'Planned', detail: 'Workspace repository scopes & PR annotations' },
    { name: 'Azure DevOps', status: 'Planned', detail: 'Service hooks & pull request policy checks' },
  ]

  const providerGrid = el('div', undefined, 'vf-mockup-kpi-grid')
  for (const p of providers) {
    const card = el('article', undefined, 'vf-mockup-kpi-card')
    const top = el('div', undefined, 'vf-mockup-card-head')
    top.append(el('strong', p.name), el('span', p.status, 'vf-mockup-status-pill'))
    card.append(top, el('p', p.detail, 'vf-mockup-muted'))
    providerGrid.append(card)
  }

  const tableCard = el('section', undefined, 'vf-mockup-card')
  const head = el('div', undefined, 'vf-mockup-card-head')
  head.append(
    el('h2', 'Repository Access Scopes (Sample)', 'vf-mockup-section-title'),
    el('span', 'Workspace: veriforgeai (sample)', 'vf-mockup-mono'),
  )

  const tableWrap = el('div', undefined, 'vf-mockup-table-wrap')
  const table = el('table', undefined, 'vf-mockup-table')
  const thead = el('thead')
  const hr = el('tr')
  for (const col of ['Repository', 'Provider', 'Branch Filter', 'Permissions', 'Mode']) {
    hr.append(el('th', col))
  }
  thead.append(hr)
  const tbody = el('tbody')
  const rows = [
    ['veriforgeai/veriforge', 'GitHub', 'main, release/*', 'Contents: Read · PRs: R/W', 'Citation-Verified (sample)'],
    ['acme-payments/checkout-api', 'GitHub', 'main', 'Contents: Read · Checks: R/W', 'Strict Security Gate (sample)'],
    ['acme-core/auth-gateway', 'GitHub', 'main, staging', 'Contents: Read · PRs: R/W', 'Citation-Verified (sample)'],
    ['acme-infra/terraform-live', 'GitLab (planned)', 'production', 'Read-only preview', 'Paused (sample)'],
  ]
  for (const row of rows) {
    const tr = el('tr')
    row.forEach((cell, idx) => tr.append(el('td', cell, idx === 0 || idx === 2 ? 'vf-mockup-mono' : undefined)))
    tbody.append(tr)
  }
  table.append(thead, tbody)
  tableWrap.append(table)

  const foot = el('div', undefined, 'vf-mockup-card-foot')
  foot.append(
    el('span', 'Install the real GitHub App or inspect live endpoints in Organization Settings.', 'vf-mockup-muted'),
    createNavLink('Open Organization Settings →', '/settings', 'vf-mockup-inline-link', navigate, signal),
  )

  tableCard.append(head, tableWrap, foot)
  container.append(providerGrid, tableCard)
}

/* -------------------------------------------------------------------------- */
/* 6. Attack Surface Mockup (/secure/attack-surface)                           */
/* -------------------------------------------------------------------------- */

type AttackMatrixRow = Readonly<{
  submodule: string
  exposure: 'External' | 'Internal'
  highRisk: boolean
  lanes: readonly { status: 'covered' | 'risk' | 'partial' | 'na'; label: string }[]
}>

const SAMPLE_ATTACK_LANES = [
  'AuthN / AuthZ',
  'Injection & SSRF',
  'Secrets & Crypto',
  'Deserialization',
  'Rate Limits & DoS',
] as const

const SAMPLE_ATTACK_ROWS: readonly AttackMatrixRow[] = [
  {
    submodule: 'gateway-api',
    exposure: 'External',
    highRisk: true,
    lanes: [
      { status: 'covered', label: 'Covered' },
      { status: 'risk', label: '2 Sample Risks' },
      { status: 'covered', label: 'Covered' },
      { status: 'partial', label: 'Partial' },
      { status: 'covered', label: 'Covered' },
    ],
  },
  {
    submodule: 'webhook-ingress',
    exposure: 'External',
    highRisk: true,
    lanes: [
      { status: 'risk', label: '1 Sample Risk' },
      { status: 'covered', label: 'Covered' },
      { status: 'covered', label: 'Covered' },
      { status: 'covered', label: 'Covered' },
      { status: 'partial', label: 'Partial' },
    ],
  },
  {
    submodule: 'sandbox-runner',
    exposure: 'Internal',
    highRisk: true,
    lanes: [
      { status: 'covered', label: 'Covered' },
      { status: 'risk', label: '1 Sample Risk' },
      { status: 'partial', label: 'Partial' },
      { status: 'na', label: 'N/A' },
      { status: 'covered', label: 'Covered' },
    ],
  },
  {
    submodule: 'review-worker',
    exposure: 'Internal',
    highRisk: false,
    lanes: [
      { status: 'na', label: 'N/A' },
      { status: 'covered', label: 'Covered' },
      { status: 'covered', label: 'Covered' },
      { status: 'covered', label: 'Covered' },
      { status: 'covered', label: 'Covered' },
    ],
  },
  {
    submodule: 'dashboard-ui',
    exposure: 'External',
    highRisk: false,
    lanes: [
      { status: 'covered', label: 'Covered' },
      { status: 'covered', label: 'Covered' },
      { status: 'na', label: 'N/A' },
      { status: 'na', label: 'N/A' },
      { status: 'partial', label: 'Partial' },
    ],
  },
]

function renderAttackSurfaceView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  let scopeFilter: 'all' | 'high-risk' | 'external' = 'all'
  const toolbar = el('div', undefined, 'vf-mockup-toolbar')
  const filterGroup = el('div', undefined, 'vf-mockup-filter-group')
  const buttons = new Map<string, HTMLButtonElement>()
  const tbody = el('tbody')

  function renderRows(): void {
    tbody.replaceChildren()
    const rows = SAMPLE_ATTACK_ROWS.filter((row) => {
      if (scopeFilter === 'high-risk') return row.highRisk
      if (scopeFilter === 'external') return row.exposure === 'External'
      return true
    })
    for (const row of rows) {
      const tr = el('tr')
      const subTd = el('td')
      subTd.append(
        el('span', row.submodule, 'vf-mockup-mono'),
        el('span', ` · ${row.exposure}`, 'vf-mockup-muted'),
      )
      tr.append(subTd)
      for (const cell of row.lanes) {
        const td = el('td')
        td.append(el('span', cell.label, `vf-mockup-matrix-cell is-${cell.status}`))
        tr.append(td)
      }
      tbody.append(tr)
    }
  }

  const filterSpecs: readonly { id: 'all' | 'high-risk' | 'external'; label: string }[] = [
    { id: 'all', label: 'All Submodules (5)' },
    { id: 'high-risk', label: 'With Sample Risks (3)' },
    { id: 'external', label: 'External Entrypoints (3)' },
  ]
  for (const spec of filterSpecs) {
    const btn = el('button', spec.label, 'vf-mockup-filter-btn') as HTMLButtonElement
    btn.type = 'button'
    btn.classList.toggle('is-active', spec.id === scopeFilter)
    btn.setAttribute('aria-pressed', spec.id === scopeFilter ? 'true' : 'false')
    btn.addEventListener(
      'click',
      () => {
        scopeFilter = spec.id
        for (const [id, button] of buttons) {
          const active = id === scopeFilter
          button.classList.toggle('is-active', active)
          button.setAttribute('aria-pressed', active ? 'true' : 'false')
        }
        renderRows()
      },
      { signal },
    )
    buttons.set(spec.id, btn)
    filterGroup.append(btn)
  }

  toolbar.append(
    filterGroup,
    createNavLink('Run Live Security Audit (/secure) →', '/secure', 'vf-mockup-inline-link', navigate, signal),
  )

  const matrixCard = el('section', undefined, 'vf-mockup-card')
  const head = el('div', undefined, 'vf-mockup-card-head')
  head.append(
    el('h2', 'Submodule × Security Lane Matrix (Sample Preview)', 'vf-mockup-section-title'),
    el('span', '5 Submodules × 5 Lanes', 'vf-mockup-status-pill'),
  )

  const tableWrap = el('div', undefined, 'vf-mockup-table-wrap')
  const table = el('table', undefined, 'vf-mockup-table')
  const thead = el('thead')
  const hr = el('tr')
  hr.append(el('th', 'Submodule'))
  for (const lane of SAMPLE_ATTACK_LANES) {
    hr.append(el('th', lane))
  }
  thead.append(hr)
  table.append(thead, tbody)
  tableWrap.append(table)
  matrixCard.append(head, tableWrap)

  const entryCard = el('section', undefined, 'vf-mockup-card')
  entryCard.append(el('h2', 'Sample Discovered Entrypoints', 'vf-mockup-section-title'))
  const entryList = el('ul', undefined, 'vf-mockup-entry-list')
  const entries = [
    { method: 'POST', route: '/v1/open/reviews', note: 'Rate-limited public diff submission · SSRF & payload cap rules (sample)' },
    { method: 'POST', route: '/webhooks/github', note: 'HMAC-SHA256 signature verification · replay guard lane (sample)' },
    { method: 'POST', route: '/v1/sandbox/exec', note: 'Isolated E2B runner · command injection & egress boundary (sample)' },
  ]
  for (const item of entries) {
    const li = el('li', undefined, 'vf-mockup-entry-item')
    li.append(
      el('span', item.method, 'vf-mockup-sev is-p2'),
      el('code', item.route, 'vf-mockup-code-pill'),
      el('span', item.note, 'vf-mockup-muted'),
    )
    entryList.append(li)
  }
  entryCard.append(entryList)

  renderRows()
  container.append(toolbar, matrixCard, entryCard)
}

/* -------------------------------------------------------------------------- */
/* 7. Supply Chain Protection Mockup (/secure/supply-chain)                    */
/* -------------------------------------------------------------------------- */

type SampleDependencyRow = Readonly<{
  pkg: string
  manifest: string
  license: string
  advisory: string
  state: 'vulnerable' | 'license-flag' | 'healthy'
  policyAction: string
}>

const SAMPLE_DEPS: readonly SampleDependencyRow[] = [
  {
    pkg: 'express@4.17.1',
    manifest: 'package.json',
    license: 'MIT',
    advisory: 'CVE-2024-29041 (High · sample)',
    state: 'vulnerable',
    policyAction: 'Upgrade to >= 4.19.2',
  },
  {
    pkg: 'golang.org/x/net@v0.17.0',
    manifest: 'go.mod',
    license: 'BSD-3-Clause',
    advisory: 'GO-2024-2687 (High · sample)',
    state: 'vulnerable',
    policyAction: 'Upgrade to >= v0.23.0',
  },
  {
    pkg: 'legacy-pdf-render@1.4.0',
    manifest: 'package.json',
    license: 'AGPL-3.0',
    advisory: 'License policy review required (sample)',
    state: 'license-flag',
    policyAction: 'Outside MIT/Apache-2.0 allowlist',
  },
  {
    pkg: 'serde@1.0.215',
    manifest: 'Cargo.toml',
    license: 'MIT OR Apache-2.0',
    advisory: 'No known OSV advisories (sample)',
    state: 'healthy',
    policyAction: 'Compliant',
  },
]

function renderSupplyChainView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  const kpiGrid = el('div', undefined, 'vf-mockup-kpi-grid')
  const cards = [
    { label: 'Tracked Lockfiles (sample)', value: '4', detail: 'npm, Go, Cargo, Python' },
    { label: 'CVE Gate Policy (sample)', value: 'CVSS >= 7.0', detail: 'Block merge on unpatched High/Critical' },
    { label: 'License Allowlist (sample)', value: 'MIT · Apache · BSD', detail: '1 sample AGPL flag queued' },
    { label: 'SBOM Format (planned)', value: 'CycloneDX 1.5', detail: 'Automated release artifact export' },
  ]
  for (const c of cards) {
    const card = el('article', undefined, 'vf-mockup-kpi-card')
    card.append(
      el('span', c.label, 'vf-mockup-kpi-label'),
      el('strong', c.value, 'vf-mockup-kpi-value'),
      el('span', c.detail, 'vf-mockup-kpi-detail'),
    )
    kpiGrid.append(card)
  }

  let depFilter: 'all' | 'vulnerable' | 'license-flag' | 'healthy' = 'all'
  const toolbar = el('div', undefined, 'vf-mockup-toolbar')
  const filterGroup = el('div', undefined, 'vf-mockup-filter-group')
  const buttons = new Map<string, HTMLButtonElement>()
  const tbody = el('tbody')

  function renderDeps(): void {
    tbody.replaceChildren()
    const visible =
      depFilter === 'all' ? SAMPLE_DEPS : SAMPLE_DEPS.filter((d) => d.state === depFilter)
    for (const dep of visible) {
      const tr = el('tr')
      tr.append(
        el('td', dep.pkg, 'vf-mockup-mono'),
        el('td', dep.manifest, 'vf-mockup-mono'),
        el('td', dep.license),
        el('td', dep.advisory),
      )
      const statusTd = el('td')
      const sevClass =
        dep.state === 'vulnerable'
          ? 'is-p1'
          : dep.state === 'license-flag'
            ? 'is-p2'
            : 'is-p3'
      statusTd.append(el('span', dep.policyAction, `vf-mockup-sev ${sevClass}`))
      tr.append(statusTd)
      tbody.append(tr)
    }
  }

  const filterSpecs: readonly { id: 'all' | 'vulnerable' | 'license-flag' | 'healthy'; label: string }[] = [
    { id: 'all', label: 'All Dependencies (4)' },
    { id: 'vulnerable', label: 'Vulnerable (2)' },
    { id: 'license-flag', label: 'License Flag (1)' },
    { id: 'healthy', label: 'Healthy (1)' },
  ]
  for (const spec of filterSpecs) {
    const btn = el('button', spec.label, 'vf-mockup-filter-btn') as HTMLButtonElement
    btn.type = 'button'
    btn.classList.toggle('is-active', spec.id === depFilter)
    btn.setAttribute('aria-pressed', spec.id === depFilter ? 'true' : 'false')
    btn.addEventListener(
      'click',
      () => {
        depFilter = spec.id
        for (const [id, button] of buttons) {
          const active = id === depFilter
          button.classList.toggle('is-active', active)
          button.setAttribute('aria-pressed', active ? 'true' : 'false')
        }
        renderDeps()
      },
      { signal },
    )
    buttons.set(spec.id, btn)
    filterGroup.append(btn)
  }

  toolbar.append(
    filterGroup,
    createNavLink('Run Live OSV.dev Manifest Scan (/secure) →', '/secure', 'vf-mockup-inline-link', navigate, signal),
  )

  const tableCard = el('section', undefined, 'vf-mockup-card')
  const head = el('div', undefined, 'vf-mockup-card-head')
  head.append(
    el('h2', 'Dependency & License Policy Monitor (Sample Preview)', 'vf-mockup-section-title'),
    el('span', 'Live on-demand OSV.dev scan available on /secure', 'vf-mockup-muted'),
  )
  const tableWrap = el('div', undefined, 'vf-mockup-table-wrap')
  const table = el('table', undefined, 'vf-mockup-table')
  const thead = el('thead')
  const hr = el('tr')
  for (const h of ['Package', 'Manifest', 'License', 'Advisory / Finding', 'Policy Action']) {
    hr.append(el('th', h))
  }
  thead.append(hr)
  table.append(thead, tbody)
  tableWrap.append(table)
  tableCard.append(head, tableWrap)

  renderDeps()
  container.append(kpiGrid, toolbar, tableCard)
}

/* -------------------------------------------------------------------------- */
/* 8. Billing & Usage Mockup (/settings/billing)                               */
/* -------------------------------------------------------------------------- */

function renderBillingView(
  container: HTMLElement,
  navigate: (path: string) => void,
  signal: AbortSignal,
): void {
  const planCard = el('section', undefined, 'vf-mockup-card vf-mockup-plan-card')
  const planLeft = el('div', undefined, 'vf-mockup-plan-copy')
  planLeft.append(
    el('span', 'Current Access Model · Live Fact', 'vf-mockup-eyebrow'),
    el('h2', 'Open Access — $0 / month', 'vf-mockup-section-title'),
    el(
      'p',
      'There is no paid plan or credit card required today. Below is a UI mockup showing how team seat billing and metered quotas will appear once paid tiers launch.',
      'vf-mockup-muted',
    ),
  )
  const planRight = el('div', undefined, 'vf-mockup-inline-actions')
  planRight.append(
    createNavLink('View Current Limits (/pricing) →', '/pricing', 'vf-btn vf-btn-primary', navigate, signal),
    createNavLink('Settings & Integrations', '/settings', 'secondary-button', navigate, signal),
  )
  planCard.append(planLeft, planRight)

  const usageCard = el('section', undefined, 'vf-mockup-card')
  const usageHead = el('div', undefined, 'vf-mockup-card-head')
  usageHead.append(
    el('h2', 'Quota & Usage Meters (Sample Preview)', 'vf-mockup-section-title'),
    el('span', 'Mockup metering — not live billing data', 'vf-mockup-status-pill'),
  )
  const meters = el('div', undefined, 'vf-mockup-bars')
  const quotaItems = [
    { label: 'Open PR Reviews (sample)', usage: '12 / 30 per hour per IP', pct: 40 },
    { label: 'GitHub App PR Reviews (sample)', usage: '7 / 20 per hour', pct: 35 },
    { label: 'Coding Agent & E2B Sandbox Runs (sample)', usage: '18 / 50 daily preview quota', pct: 36 },
    { label: 'Bug Bank Adjudicated Entries (sample)', usage: '42 / 250 workspace preview', pct: 17 },
  ]
  for (const item of quotaItems) {
    const row = el('div', undefined, 'vf-mockup-bar-row')
    const head = el('div', undefined, 'vf-mockup-bar-head')
    head.append(el('span', item.label), el('span', item.usage, 'vf-mockup-mono'))
    const track = el('div', undefined, 'vf-mockup-bar-track')
    const fill = el('div', undefined, 'vf-mockup-bar-fill')
    fill.style.width = `${item.pct}%`
    track.append(fill)
    row.append(head, track)
    meters.append(row)
  }
  usageCard.append(usageHead, meters)

  const invoiceCard = el('section', undefined, 'vf-mockup-card')
  invoiceCard.append(el('h2', 'Billing Ledger (Sample Preview)', 'vf-mockup-section-title'))
  const tableWrap = el('div', undefined, 'vf-mockup-table-wrap')
  const table = el('table', undefined, 'vf-mockup-table')
  const thead = el('thead')
  const hr = el('tr')
  for (const h of ['Period', 'Plan Tier', 'Seats', 'Amount', 'Status']) {
    hr.append(el('th', h))
  }
  thead.append(hr)
  const tbody = el('tbody')
  const tr = el('tr')
  tr.append(
    el('td', 'Current Cycle (sample)', 'vf-mockup-mono'),
    el('td', 'Open Access (No Paid Tier)'),
    el('td', 'Unlimited open access'),
    el('td', '$0.00', 'vf-mockup-mono'),
    el('td', 'Free · No card on file'),
  )
  tbody.append(tr)
  table.append(thead, tbody)
  tableWrap.append(table)
  invoiceCard.append(tableWrap)

  container.append(planCard, usageCard, invoiceCard)
}

export function mountMockupView(
  root: HTMLElement,
  pageId: MockupPageId,
  navigate: (path: string) => void,
): () => void {
  const meta = MOCKUP_PAGE_META[pageId]
  const controller = new AbortController()
  const { signal } = controller

  const shell = el('div', undefined, 'shell vf-mockup-page')
  shell.dataset.mockup = 'true'
  shell.dataset.mockupPage = pageId

  shell.append(createMockupBanner(meta, navigate, signal), createPageHeader(meta))

  const content = el('div', undefined, 'vf-mockup-content')
  switch (pageId) {
    case 'triage':
      renderTriageView(content, navigate, signal)
      break
    case 'automations':
      renderAutomationsView(content, navigate, signal)
      break
    case 'slack':
      renderSlackView(content, navigate, signal)
      break
    case 'analytics':
      renderAnalyticsView(content, navigate, signal)
      break
    case 'scopes':
      renderScopesView(content, navigate, signal)
      break
    case 'secure-attack-surface':
      renderAttackSurfaceView(content, navigate, signal)
      break
    case 'secure-supply-chain':
      renderSupplyChainView(content, navigate, signal)
      break
    case 'settings-billing':
      renderBillingView(content, navigate, signal)
      break
  }

  shell.append(content)
  root.replaceChildren(shell)

  return () => {
    controller.abort()
  }
}
