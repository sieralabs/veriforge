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
}>

export type DocsNavGroup = Readonly<{
  heading: string
  items: readonly DocsNavItem[]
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

export const DOCS_NAV_GROUPS: readonly DocsNavGroup[] = [
  {
    heading: 'Getting Started',
    items: [
      { id: 'overview', num: '01', label: 'Overview', keywords: 'architecture services summary open access' },
      {
        id: 'getting-started',
        num: '02',
        label: 'Getting Started',
        keywords: 'quickstart github app install cli npx curl no-key',
      },
    ],
  },
  {
    heading: 'How It Works',
    items: [
      {
        id: 'how-review-works',
        num: '03',
        label: 'How Review Works',
        keywords: 'chunking 2m 400k 200k 50 files citation verification coverage bug bank missed findings',
      },
      {
        id: 'workspace-security',
        num: '04',
        label: 'Workspace & Security',
        keywords: 'e2b sandbox coding agent python node osv dependencies runtime rules 9 rules',
      },
    ],
  },
  {
    heading: 'Packages & API',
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

export const DOCS_SECTION_IDS: readonly string[] = DOCS_NAV_GROUPS.flatMap((group) =>
  group.items.map((item) => item.id),
)

const DOCS_SECTION_ALIASES: ReadonlyMap<string, string> = new Map<string, string>([
  ['quickstart', 'getting-started'],
  ['methodology', 'how-review-works'],
  ['review', 'how-review-works'],
  ['sandbox', 'workspace-security'],
  ['security', 'workspace-security'],
  ['cli', 'cli-sdk-mcp'],
  ['sdk', 'cli-sdk-mcp'],
  ['mcp', 'cli-sdk-mcp'],
  ['api', 'api-reference'],
  ['config', 'configuration'],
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
    role: 'Intent validation for 9 allowlisted commands (/v1/validate, never executes) and heuristic path-traversal line scanning (/v1/scan).',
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
    role: 'SPA routes (/, /review, /verify, /secure, /workspace, /missed-findings, /settings, /docs, /pricing) + browser-local OSV/runtime security scanner.',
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
    summary: 'Operator comparison of recorded Veriforge findings vs CodeRabbit bot comments for a job or PR.',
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
    title: 'Secret redaction is pattern-based — never submit real secrets',
    body: 'Pre-dispatch redaction masks recognized token patterns, Bearer headers, and secret-named assignments, but plain string literals (for example const x = "my-secret") are not caught. Treat every open review or coding turn as untrusted external transit and keep secrets out of diffs.',
  },
  {
    title: 'No user accounts, GitHub OAuth, paid billing, or Slack bot today',
    body: 'Hosted open access is stateless with no login, organization switcher, or subscription billing. Session review history lives only in your browser sessionStorage, and historical cross-user analytics are unavailable.',
  },
  {
    title: 'Production Bug Bank v1 uses non-neural hashed n-grams and ships with 362 seed entries',
    body: 'Retrieval uses a deterministic 384-dimensional HashedNGramEmbedder (not a neural embedding model) with a 0.25 similarity floor and 5-entry / 450-token cap. The repository embeds 362 seed entries (2 adjudicated Markdown + 360 promoted public PR-review patterns across TypeScript, Python, Go, and Rust); no public API exposes the live production bank entry count today.',
  },
  {
    title: 'Browser runtime checks and Rust /v1/scan are heuristic',
    body: 'The 9 browser runtime rules in /secure and /workspace match syntactic sinks and patterns rather than performing full inter-procedural dataflow or taint analysis. Likewise, dependency scanning queries OSV.dev by manifest name/version only and does not analyze transitive lockfiles unless pinned.',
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
      'No. Public PR reviews (/review), diff verification (/verify), browser security audits (/secure), Coding Agent & E2B sandbox (/workspace), CLI, SDK, and MCP all work with zero signup and zero API key. Only operator adjudication routes (/v1/missed-findings) require an operator bearer token.',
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
      'No. In /secure and /workspace, your browser parses package.json, go.mod, Cargo.toml, and requirements.txt locally and sends only package names and version strings to https://api.osv.dev/v1/querybatch (up to 200 dependencies). The 9 static runtime security rules execute entirely inside your browser.',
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

function attachInternalLink(
  link: HTMLAnchorElement,
  href: string,
  onNavigate?: (path: string) => void,
): void {
  link.href = href
  if (!onNavigate) return
  link.addEventListener('click', (event) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
    event.preventDefault()
    onNavigate(href)
  })
}

function createCodeCard(
  label: string,
  code: string,
  copyLabel: string,
  signal: AbortSignal,
): HTMLElement {
  const wrap = el('div', undefined, 'vf-docs-pre')
  const bar = el('div', undefined, 'vf-docs-pre-head')
  bar.append(el('span', label, 'vf-docs-pre-label'))

  const btn = el('button', 'Copy', 'vf-docs-copy-btn') as HTMLButtonElement
  btn.type = 'button'
  btn.setAttribute('aria-label', copyLabel)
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
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        void navigator.clipboard.writeText(code).then(
          () => {
            if (signal.aborted) return
            btn.textContent = 'Copied ✓'
            showToast('Copied to clipboard', 'ok')
            if (resetTimer !== undefined) window.clearTimeout(resetTimer)
            resetTimer = window.setTimeout(() => {
              btn.textContent = 'Copy'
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

  bar.append(btn)
  const pre = el('pre', undefined, 'vf-docs-pre-body')
  pre.append(el('code', code))
  wrap.append(bar, pre)
  return wrap
}

function createSection(id: string, num: string, kickerTitle: string, heading: string, lead?: string): HTMLElement {
  const section = el('section', undefined, 'vf-docs-section')
  section.id = id
  section.append(el('p', `${num} / ${kickerTitle.toUpperCase()}`, 'vf-docs-eyebrow'), el('h2', heading))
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

  const main = el('main', undefined, 'vf-landing-main vf-docs-main')
  const container = el('div', undefined, 'vf-landing-container')
  const shell = el('div', undefined, 'vf-docs-shell')

  // Build desktop sticky sidebar + mobile collapsible TOC drawer
  const sidebarLinks = new Map<string, HTMLAnchorElement[]>()
  const filterInputs: HTMLInputElement[] = []
  const navListsContainers: HTMLElement[] = []

  const scrollToSection = (sectionId: string, pushHash = true): void => {
    const target = document.getElementById(sectionId)
    if (!target) return
    if (pushHash && typeof window !== 'undefined') {
      const nextUrl = `/docs#${sectionId}`
      if (`${window.location.pathname}${window.location.hash}` !== nextUrl) {
        window.history.replaceState(null, '', nextUrl)
      }
    }
    target.scrollIntoView({
      behavior: prefersReducedMotion() ? 'auto' : 'smooth',
      block: 'start',
    })
  }

  let closeMobileDrawer: (() => void) | undefined

  const buildNavContent = (isMobile: boolean): HTMLElement => {
    const box = el('div', undefined, 'vf-docs-nav-inner')

    const searchWrap = el('div', undefined, 'vf-docs-filter-wrap')
    const searchInput = el('input', undefined, 'vf-docs-filter-input') as HTMLInputElement
    searchInput.type = 'search'
    searchInput.placeholder = 'Filter sections…'
    searchInput.setAttribute('aria-label', 'Filter documentation sections')
    searchWrap.append(searchInput)
    filterInputs.push(searchInput)

    const groupsWrap = el('div', undefined, 'vf-docs-nav-groups')
    navListsContainers.push(groupsWrap)

    const emptyNotice = el('p', 'No sections match that filter.', 'vf-docs-filter-empty')
    emptyNotice.hidden = true

    for (const group of DOCS_NAV_GROUPS) {
      const groupEl = el('div', undefined, 'vf-docs-nav-group')
      groupEl.append(el('p', group.heading, 'vf-docs-nav-heading'))
      const ul = el('ul', undefined, 'vf-docs-nav-list')
      for (const item of group.items) {
        const li = el('li')
        li.dataset.keywords = `${item.num} ${item.label} ${item.keywords}`.toLowerCase()
        const a = el('a', undefined, 'vf-docs-nav-link')
        a.href = `/docs#${item.id}`
        a.dataset.sectionId = item.id
        a.append(el('span', item.num, 'vf-docs-nav-num'), document.createTextNode(item.label))
        a.addEventListener('click', (event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
          event.preventDefault()
          if (isMobile) closeMobileDrawer?.()
          scrollToSection(item.id, true)
        })
        const bucket = sidebarLinks.get(item.id) ?? []
        bucket.push(a)
        sidebarLinks.set(item.id, bucket)
        li.append(a)
        ul.append(li)
      }
      groupEl.append(ul)
      groupsWrap.append(groupEl)
    }
    groupsWrap.append(emptyNotice)

    const sideLinks = el('div', undefined, 'vf-docs-side-links')
    const quickLinks: ReadonlyArray<{ label: string; route: string; href: string; external?: boolean; direct?: boolean }> = [
      { label: 'PR Review', route: '/review', href: '/review' },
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
        attachInternalLink(a, ql.href, options.onNavigate)
      }
      a.append(el('span', ql.label), el('span', ql.route, 'vf-docs-side-route'))
      sideLinks.append(a)
    }

    searchInput.addEventListener(
      'input',
      () => {
        const value = searchInput.value
        const needle = value.trim().toLowerCase()
        for (const peer of filterInputs) {
          if (peer !== searchInput && peer.value !== value) peer.value = value
        }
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
          const empty = host.querySelector<HTMLElement>('.vf-docs-filter-empty')
          if (empty) empty.hidden = visibleCount > 0
        }
      },
      { signal },
    )

    box.append(searchWrap, groupsWrap, sideLinks)
    return box
  }

  // Mobile collapsible TOC
  const mobileToc = el('div', undefined, 'vf-docs-mobile-toc')
  const mobileToggle = el('button', undefined, 'vf-docs-mobile-toggle') as HTMLButtonElement
  mobileToggle.type = 'button'
  mobileToggle.setAttribute('aria-expanded', 'false')
  mobileToggle.setAttribute('aria-controls', 'vf-docs-mobile-drawer')
  const toggleLabel = el('span', 'Browse & filter documentation')
  const toggleChevron = el('span', '▾', 'vf-docs-mobile-chevron')
  mobileToggle.append(toggleLabel, toggleChevron)

  const mobileDrawer = el('div', undefined, 'vf-docs-mobile-drawer')
  mobileDrawer.id = 'vf-docs-mobile-drawer'
  mobileDrawer.hidden = true
  mobileDrawer.append(buildNavContent(true))

  let drawerOpen = false
  const setMobileDrawer = (open: boolean): void => {
    drawerOpen = open
    mobileDrawer.hidden = !open
    mobileToggle.setAttribute('aria-expanded', String(open))
    toggleChevron.textContent = open ? '▴' : '▾'
  }
  closeMobileDrawer = () => setMobileDrawer(false)
  mobileToggle.addEventListener('click', () => setMobileDrawer(!drawerOpen), { signal })
  mobileToc.append(mobileToggle, mobileDrawer)

  // Desktop sticky sidebar
  const sidebar = el('aside', undefined, 'vf-docs-sidebar')
  sidebar.setAttribute('aria-label', 'Documentation table of contents')
  sidebar.append(buildNavContent(false))

  // Content column
  const content = el('div', undefined, 'vf-docs-content')

  // Docs Hero Card (Base Rate style)
  const heroCard = el('header', undefined, 'vf-docs-hero')
  const badgesRow = el('div', undefined, 'vf-docs-badges')
  badgesRow.append(el('span', 'Technical Handbook', 'vf-docs-badge'))
  const liveBadge = el(
    'span',
    `CHECKING /healthz · ${PRICING_FACTS.priceLabel} Open Access · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP`,
    'vf-docs-badge is-live',
  )
  badgesRow.append(liveBadge)

  heroCard.append(
    badgesRow,
    el('h1', 'Veriforge Documentation'),
    el(
      'p',
      'Plain-English engineering documentation for Veriforge: deterministic citation verification, chunked diff coverage, client-side OSV security audits, isolated E2B coding sandboxes, and exact service limits — with honest limitations stated up front.',
      'vf-docs-hero-lead',
    ),
  )

  const quickCards = el('div', undefined, 'vf-docs-quick-cards')
  const heroActions: ReadonlyArray<{
    title: string
    desc: string
    href: string
    primary?: boolean
    external?: boolean
    sectionId?: string
  }> = [
    {
      title: 'Review a Public PR',
      desc: 'Run a citation-verified review with no account or API key.',
      href: '/review',
      primary: true,
    },
    {
      title: 'CLI, SDK & MCP',
      desc: 'Install @sieralabsveriforge/* v0.1.0 packages.',
      href: '/docs#cli-sdk-mcp',
      sectionId: 'cli-sdk-mcp',
    },
    {
      title: 'Open HTTP API',
      desc: 'Submit diffs and poll results directly via REST.',
      href: '/docs#api-reference',
      sectionId: 'api-reference',
    },
    {
      title: 'Install GitHub App ↗',
      desc: 'Automated PR comments on selected repos.',
      href: GITHUB_APP_INSTALL_URL,
      external: true,
    },
  ]
  for (const cardDef of heroActions) {
    const a = el('a', undefined, `vf-docs-quick-card${cardDef.primary ? ' is-primary' : ''}`)
    if (cardDef.external) {
      a.href = cardDef.href
      a.target = '_blank'
      a.rel = 'noopener noreferrer'
    } else if (cardDef.sectionId) {
      a.href = cardDef.href
      a.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        event.preventDefault()
        scrollToSection(cardDef.sectionId!, true)
      })
    } else {
      attachInternalLink(a, cardDef.href, options.onNavigate)
    }
    a.append(el('strong', cardDef.title), el('span', cardDef.desc))
    quickCards.append(a)
  }
  heroCard.append(quickCards)
  content.append(heroCard)

  // 01 / Overview
  const s01 = createSection(
    'overview',
    '01',
    'Overview',
    'What Veriforge verifies',
    'Veriforge is an open code verification platform built around three concrete guarantees: every finding is checked against submitted code lines, every response discloses exact chunk and file coverage, and public access requires zero account or API key.',
  )
  const kpiGrid = el('div', undefined, 'vf-docs-kpis')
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
      title: 'Zero-Account Open Access ($0)',
      body: `${PRICING_FACTS.reviewsPerHourPerIp} requests/hour/IP across open review, coding turns, and E2B sandbox runs. Browser OSV security checks consume 0 server quota.`,
    },
  ]
  for (const kpi of kpis) {
    const c = el('article', undefined, 'vf-docs-kpi-card')
    c.append(el('h3', kpi.title), el('p', kpi.body))
    kpiGrid.append(c)
  }
  s01.append(kpiGrid)

  const archWrap = el('div', undefined, 'vf-docs-table-wrap')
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
  content.append(s01)

  // 02 / Getting Started
  const s02 = createSection(
    'getting-started',
    '02',
    'Getting Started',
    'Run your first review in 60 seconds',
    'Start from GitHub (automated PR comments), the browser UI (no key needed), the terminal CLI, or direct HTTP curl.',
  )
  const gsGrid = el('div', undefined, 'vf-docs-steps-grid')

  const stepGh = el('article', undefined, 'vf-docs-step-card')
  stepGh.append(
    el('span', 'STEP 01 · GITHUB APP', 'vf-card-kicker'),
    el('h3', 'Install veriforge-code-review on GitHub'),
    el(
      'p',
      'Open the GitHub App installation page, select specific public or private repositories, and open or push to a non-draft pull request. Veriforge posts an idempotent review comment with up to 20 inline findings.',
    ),
  )
  const ghBtn = el('a', 'Install GitHub App ↗', 'vf-landing-btn vf-landing-btn-primary')
  ghBtn.href = GITHUB_APP_INSTALL_URL
  ghBtn.target = '_blank'
  ghBtn.rel = 'noopener noreferrer'
  stepGh.append(ghBtn)

  const stepWeb = el('article', undefined, 'vf-docs-step-card')
  stepWeb.append(
    el('span', 'STEP 02 · NO-KEY OPEN REVIEW', 'vf-card-kicker'),
    el('h3', 'Paste a public PR URL or unified diff'),
    el(
      'p',
      'Visit /review to submit any public GitHub PR URL, or /verify to paste raw files or diffs. No signup or API key is required; default limit is 30 submissions/hour/IP.',
    ),
  )
  const webRow = el('div', undefined, 'vf-docs-inline-actions')
  const openRev = el('a', 'Open /review', 'vf-landing-btn vf-landing-btn-secondary')
  attachInternalLink(openRev, '/review', options.onNavigate)
  const openVer = el('a', 'Open /verify', 'vf-landing-btn vf-landing-btn-secondary')
  attachInternalLink(openVer, '/verify', options.onNavigate)
  webRow.append(openRev, openVer)
  stepWeb.append(webRow)

  gsGrid.append(stepGh, stepWeb)
  s02.append(
    gsGrid,
    createCodeCard(
      'bash · CLI quickstart (Node 18+)',
      [
        '# Review local uncommitted changes against https://veriforge.sieralabs.com',
        'npx -y @sieralabsveriforge/cli@0.1.0 review',
        '',
        '# Or review staged changes and fail CI on high/critical findings',
        'npx -y @sieralabsveriforge/cli@0.1.0 review --staged --fail-on high',
      ].join('\n'),
      'Copy CLI quickstart commands',
      signal,
    ),
    createCodeCard(
      'bash · Open HTTP API (submit + poll)',
      `${INSTALL_COMMANDS.apiSubmitCurl}\n\n# Poll job status (does not consume rate-limit quota)\n${INSTALL_COMMANDS.apiPollCurl}`,
      'Copy Open HTTP API curl commands',
      signal,
    ),
  )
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
      body: 'Enabled via VERIFORGE_BUGBANK_ENABLED (true on staging, false locally). Ships with 362 embedded seed entries in the repository (2 adjudicated Markdown + 360 promoted public PR-review patterns) and learns from confirmed misses adjudicated at /missed-findings. Retrieval uses a local 384-dim deterministic HashedNGramEmbedder (0.25 similarity floor, max 5 entries / 450 tokens). No public endpoint exposes live production bank counts today.',
    },
  ]
  for (const m of methodCards) {
    const card = el('article', undefined, 'vf-docs-method-card')
    card.append(el('h3', m.heading), el('p', m.body))
    methodGrid.append(card)
  }
  const methodNote = el(
    'p',
    'Offline provenance metadata (original PR numbers, repositories, and reviewer identities) is stripped before injecting Bug Bank patterns into the model prompt; held-out evaluation PRs (#51–#53) are strictly excluded.',
    'vf-docs-footnote',
  )
  s03.append(methodGrid, methodNote)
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
      body: 'In /secure and /workspace, your browser parses package.json (npm), go.mod (Go), Cargo.toml (crates.io), and requirements.txt (PyPI) and queries https://api.osv.dev/v1/querybatch + /v1/vulns/ with package names and versions only — never source code. Caps: 200 queried deps, batch 50, 50 detail fetches, 15s timeout, 0 Veriforge server quota.',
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
  s04.append(rulesWrap)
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
  const cliInfo = el('div', undefined, 'vf-docs-pkg-info')
  cliInfo.append(
    el('span', 'STEP 01 · CLI (@sieralabsveriforge/cli@0.1.0)', 'vf-card-kicker'),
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
  const sdkInfo = el('div', undefined, 'vf-docs-pkg-info')
  sdkInfo.append(
    el('span', 'STEP 02 · TYPESCRIPT SDK (@sieralabsveriforge/sdk@0.1.0)', 'vf-card-kicker'),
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
  const mcpInfo = el('div', undefined, 'vf-docs-pkg-info')
  mcpInfo.append(
    el('span', 'STEP 03 · STDIO MCP SERVER (@sieralabsveriforge/mcp@0.1.0)', 'vf-card-kicker'),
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
  s06.append(
    apiWrap,
    createCodeCard(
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
    ),
  )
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
  const ghFacts: ReadonlyArray<{ title: string; body: string }> = [
    {
      title: 'Events & Idempotent Comments',
      body: 'Handles pull_request opened, reopened, synchronize, and ready_for_review. Updates a single marker-tracked comment (<!-- veriforge-review:... -->) with up to 20 inline findings and skips draft and bot PRs.',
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
    ['VERIFORGE_BUGBANK_ENABLED', 'false (true in staging)', 'Enables local 384-dim HashedNGramEmbedder retrieval of adjudicated Bug Bank patterns.'],
    ['VERIFORGE_BUGBANK_PRODUCTION_DIR', '(optional dir)', 'Directory containing exported production Bug Bank entries alongside the 362 embedded seeds.'],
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
  cfgNote.append(document.createTextNode('Full deployment reference: '))
  const cfgLink = el('a', 'docs/configuration.md on GitHub ↗', 'vf-landing-inline-link')
  cfgLink.href = `${GITHUB_REPO_URL}/blob/main/docs/configuration.md`
  cfgLink.target = '_blank'
  cfgLink.rel = 'noopener noreferrer'
  cfgNote.append(cfgLink, document.createTextNode(' and '), el('code', 'docker-compose.staging.yml', 'vf-docs-inline-code'), document.createTextNode('.'))
  s08.append(cfgWrap, cfgNote)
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
  for (const lim of DOCS_LIMITATIONS) {
    const card = el('article', undefined, 'vf-docs-list-card')
    card.append(el('strong', lim.title), el('p', lim.body))
    limList.append(card)
  }
  s09.append(limList)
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
  DOCS_FAQS.forEach((item, index) => {
    const details = el('details', undefined, 'vf-faq-item')
    if (index < 2) details.open = true
    details.append(el('summary', item.question), el('p', item.answer, 'vf-faq-answer'))
    faqGrid.append(details)
  })
  s10.append(faqGrid)
  content.append(s10)

  shell.append(mobileToc, sidebar, content)
  container.append(shell)
  main.append(container)

  const footer = createPublicFooter({
    signal,
    onNavigate: options.onNavigate,
    fetchImpl: options.fetchImpl,
    probeHealth: options.probeHealth,
  })

  wrapper.append(header, main, footer)
  root.replaceChildren(wrapper)
  observeReveals(wrapper, signal)

  // Scroll-spy for active sidebar link
  const setActiveSection = (activeId: string): void => {
    for (const [id, links] of sidebarLinks.entries()) {
      for (const link of links) {
        link.classList.toggle('is-active', id === activeId)
      }
    }
  }

  const updateScrollSpy = (): void => {
    const probeY = window.scrollY + 140
    let activeId = DOCS_SECTION_IDS[0] ?? 'overview'
    for (const id of DOCS_SECTION_IDS) {
      const node = document.getElementById(id)
      if (!node) continue
      const top = node.getBoundingClientRect().top + window.scrollY
      if (top <= probeY) {
        activeId = id
      }
    }
    setActiveSection(activeId)
  }

  let spyRaf: number | undefined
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

  const initialSection =
    options.sectionId ??
    (typeof window !== 'undefined' && window.location.hash
      ? resolveDocsSectionSlug(window.location.hash.slice(1))
      : undefined)

  if (initialSection) {
    setActiveSection(initialSection)
    queueMicrotask(() => scrollToSection(initialSection, false))
  } else {
    setActiveSection(DOCS_SECTION_IDS[0] ?? 'overview')
  }

  return () => {
    if (spyRaf !== undefined) window.cancelAnimationFrame(spyRaf)
    controller.abort()
  }
}
