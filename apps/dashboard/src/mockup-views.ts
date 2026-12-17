export type MockupPageId =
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
  'scopes',
  'secure-attack-surface',
  'secure-supply-chain',
  'settings-billing',
] as const

export const MOCKUP_PAGE_META: Readonly<Record<MockupPageId, MockupPageMeta>> = {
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
