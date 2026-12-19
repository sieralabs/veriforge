import { observeReveals } from './motion'
import { createPublicFooter, createPublicHeader } from './public-chrome'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL } from './site-config'

export const SUPPORT_CONTACT_EMAIL = 'sieralabs@gmail.com'
export const SUPPORT_CONTACT_MAILTO = `mailto:${SUPPORT_CONTACT_EMAIL}`
export const GITHUB_ISSUES_URL = `${GITHUB_REPO_URL}/issues`
export const REPORT_BUG_COMMAND =
  'veriforge report-bug --category missed-bug --title "<concise defect title>" --description "<file:line, root cause, and impact>" --review-id "<job_id>" --repo "<owner/repo>"'

export type SupportQuickLink = Readonly<{
  id: string
  kicker: string
  title: string
  description: string
  ctaLabel: string
  href: string
  external?: boolean
}>

export type SupportTroubleshootingCard = Readonly<{
  id: string
  kicker: string
  title: string
  summary: string
  items: readonly Readonly<{ lead: string; body: string }>[]
}>

export const SUPPORT_QUICK_LINKS: readonly SupportQuickLink[] = [
  {
    id: 'docs',
    kicker: 'DOCUMENTATION',
    title: 'Technical Handbook & API Reference',
    description:
      'Quickstart commands for CLI, SDK, MCP, GitHub App webhooks, environment variables, and honest limitations.',
    ctaLabel: 'Open Documentation →',
    href: '/docs',
  },
  {
    id: 'eval',
    kicker: 'BENCHMARKS',
    title: 'Evaluation Methodology & Results',
    description:
      'Inspect dated recall, precision, variance, and hybrid retrieval benchmark results with strict held-out isolation.',
    ctaLabel: 'Inspect Eval Results →',
    href: '/eval',
  },
  {
    id: 'review',
    kicker: 'START REVIEWING',
    title: 'Run a Citation-Verified PR Review',
    description:
      'Submit a public GitHub pull request or unified diff and verify every emitted finding against your real source lines.',
    ctaLabel: 'Open PR Review →',
    href: '/review',
  },
  {
    id: 'privacy',
    kicker: 'DATA & TRUST',
    title: 'Privacy Policy & GitHub Permissions',
    description:
      'Review secret masking, zero customer code in shared memory, minimal GitHub App scopes, and deletion controls.',
    ctaLabel: 'Read Privacy Policy →',
    href: '/privacy',
  },
] as const

export const SUPPORT_TROUBLESHOOTING_CARDS: readonly SupportTroubleshootingCard[] = [
  {
    id: 'github-app-troubleshooting',
    kicker: 'GITHUB APP TROUBLESHOOTING',
    title: 'veriforge-code-review webhook checks',
    summary:
      'Most missing PR comments come from draft/bot skipping, missing repository access, or hourly per-installation caps.',
    items: [
      {
        lead: 'Check installation & minimal permissions: ',
        body: 'Confirm veriforge-code-review is granted access to the target repository with pull_requests: write, contents: read, and checks: write.',
      },
      {
        lead: 'Draft & bot PRs are skipped: ',
        body: 'Veriforge triggers on pull_request opened, reopened, synchronize, and ready_for_review. Convert a draft PR to ready for review or push a new commit to run analysis.',
      },
      {
        lead: 'Bounded head-SHA context & fail-open behavior: ',
        body: 'Webhook reviews fetch up to 12 modified/related files (384 KiB total, secret-masked) at the PR head SHA and fail open to diff-only if GitHub API rate limits or timeouts occur.',
      },
      {
        lead: 'Rate limits & idempotent comment updates: ',
        body: 'Installations allow up to 20 reviews/hour (4 workers, queue depth 32). Subsequent commits update the existing <!-- veriforge-review:... --> comment in place rather than spamming new threads.',
      },
    ],
  },
  {
    id: 'cli-troubleshooting',
    kicker: 'CLI & API TROUBLESHOOTING',
    title: '@sieralabsveriforge/cli diagnostics',
    summary:
      'Verify base branches, input bounds, authentication headers, and coverage fields when running local or CI reviews.',
    items: [
      {
        lead: 'Confirm base ref & non-empty diff: ',
        body: 'Run veriforge review --base origin/main (or --staged) inside a clean git worktree. Empty diffs exit without calling the model.',
      },
      {
        lead: 'Check input size & chunk coverage: ',
        body: 'Single reviews accept up to 50 files and 2,000,000 characters (auto-chunked up to 20 chunks of <= 400,000 chars). Pass --json to inspect coverage.complete, files_reviewed, and citations_dropped.',
      },
      {
        lead: 'Authentication & rate limits: ',
        body: 'Open access allows 30 requests/hour/IP. For authenticated dashboard/CI workflows, mint a personal API key (vf_live_...) in /settings/billing and verify VERIFORGE_BASE_URL uses HTTPS.',
      },
      {
        lead: 'Verify live service health: ',
        body: 'Check /healthz or /settings to confirm edge, platform orchestrator, and AI review service availability.',
      },
    ],
  },
] as const

export type MountSupportOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  probeHealth?: boolean
}>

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

export function mountSupportPage(
  root: HTMLElement,
  options: MountSupportOptions = {},
): () => void {
  document.title = 'Support & Troubleshooting — Veriforge'

  const controller = new AbortController()
  const { signal } = controller

  const wrapper = el('div', undefined, 'vf-landing-root vf-eval-root')
  const header = createPublicHeader({
    activePath: '/support',
    signal,
    onNavigate: options.onNavigate,
  })

  const main = el('main', undefined, 'vf-landing-main vf-eval-main')

  // 1. Hero
  const hero = el('section', undefined, 'vf-pricing-hero')
  const heroContainer = el('div', undefined, 'vf-landing-container')
  const heroInner = el('div', undefined, 'vf-pricing-hero-inner')
  heroInner.append(
    el('p', 'SUPPORT & TROUBLESHOOTING', 'vf-landing-eyebrow'),
    el('h1', 'Get help with GitHub App, CLI, and missed findings.'),
    el(
      'p',
      'Quick-start links, GitHub App and CLI diagnostics, structured missed-bug reporting, GitHub Issues, and direct support or security contact.',
      'vf-landing-lead',
    ),
  )

  const banner = el('div', undefined, 'vf-pricing-status-banner')
  banner.setAttribute('role', 'note')
  banner.append(
    el('span', 'DIRECT CHANNELS', 'vf-pricing-status-badge'),
    el(
      'p',
      `Open a public issue at github.com/veriforgeai/veriforge/issues, submit a missed defect via veriforge report-bug, or email ${SUPPORT_CONTACT_EMAIL} for direct support and security disclosures.`,
    ),
  )

  const metaStrip = el('div', undefined, 'vf-eval-meta-strip')
  const metaPills: readonly (readonly [string, string])[] = [
    ['Support & Security', SUPPORT_CONTACT_EMAIL],
    ['Bug Tracker', 'veriforgeai/veriforge'],
    ['Bug Bank CLI', 'veriforge report-bug'],
  ]
  for (const [label, value] of metaPills) {
    const pill = el('span', undefined, 'vf-eval-meta-pill')
    pill.append(document.createTextNode(`${label}: `), el('strong', value))
    metaStrip.append(pill)
  }

  heroInner.append(banner, metaStrip)
  heroContainer.append(heroInner)
  hero.append(heroContainer)

  // 2. Section 01: Quick-Start Links
  const quickSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const quickContainer = el('div', undefined, 'vf-landing-container')
  const quickHead = el('div', undefined, 'vf-landing-section-head')
  quickHead.dataset.reveal = ''
  quickHead.append(
    el('p', '01 / QUICK-START LINKS', 'vf-landing-eyebrow'),
    el('h2', 'Documentation, benchmarks, and live review entrypoints'),
    el(
      'p',
      'Jump straight to setup guides, measured evaluation data, or your interactive PR review workspace.',
    ),
  )

  const quickGrid = el('div', undefined, 'vf-eval-card-grid')
  SUPPORT_QUICK_LINKS.forEach((item, idx) => {
    const card = el('article', undefined, 'vf-eval-card')
    card.dataset.reveal = ''
    card.dataset.supportQuickLink = item.id
    if (idx > 0) {
      card.style.setProperty('--stagger-index', String(idx % 2))
    }
    const actionLink = el('a', item.ctaLabel, 'vf-landing-inline-link')
    if (item.external) {
      actionLink.href = item.href
      actionLink.target = '_blank'
      actionLink.rel = 'noopener noreferrer'
    } else {
      attachInternalLink(actionLink, item.href, options.onNavigate, signal)
    }
    const actionWrap = el('p')
    actionWrap.append(actionLink)
    card.append(
      el('span', item.kicker, 'vf-eval-stat-kicker'),
      el('h3', item.title),
      el('p', item.description),
      actionWrap,
    )
    quickGrid.append(card)
  })
  quickContainer.append(quickHead, quickGrid)
  quickSection.append(quickContainer)

  // 3. Section 02: GitHub App & CLI Troubleshooting
  const troubleSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const troubleContainer = el('div', undefined, 'vf-landing-container')
  const troubleHead = el('div', undefined, 'vf-landing-section-head')
  troubleHead.dataset.reveal = ''
  troubleHead.append(
    el('p', '02 / TROUBLESHOOTING', 'vf-landing-eyebrow'),
    el('h2', 'GitHub App and local CLI diagnostics'),
    el(
      'p',
      'Common configuration checks for automated pull request comments and local diff reviews.',
    ),
  )

  const troubleGrid = el('div', undefined, 'vf-eval-card-grid')
  SUPPORT_TROUBLESHOOTING_CARDS.forEach((cardData, idx) => {
    const card = el('article', undefined, 'vf-eval-card')
    card.dataset.reveal = ''
    card.dataset.supportCard = cardData.id
    if (idx > 0) {
      card.style.setProperty('--stagger-index', String(idx))
    }
    card.append(
      el('span', cardData.kicker, 'vf-eval-stat-kicker'),
      el('h3', cardData.title),
      el('p', cardData.summary),
    )
    const list = el('ul', undefined, 'vf-eval-bullet-list')
    for (const item of cardData.items) {
      const li = el('li')
      li.append(el('strong', item.lead), document.createTextNode(item.body))
      list.append(li)
    }
    card.append(list)
    troubleGrid.append(card)
  })
  troubleContainer.append(troubleHead, troubleGrid)
  troubleSection.append(troubleContainer)

  // 4. Section 03: Report a Bug / Missed Finding & Direct Contact
  const reportSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const reportContainer = el('div', undefined, 'vf-landing-container')
  const reportHead = el('div', undefined, 'vf-landing-section-head')
  reportHead.dataset.reveal = ''
  reportHead.append(
    el('p', '03 / BUGS, MISSED FINDINGS & CONTACT', 'vf-landing-eyebrow'),
    el('h2', 'Report a missed finding or contact engineering support'),
    el(
      'p',
      'Confirmed misses help grow Veriforge’s 6,002-pattern Self-Learning Bug Bank once adjudicated by operators.',
    ),
  )

  const reportGrid = el('div', undefined, 'vf-eval-card-grid')

  const reportBugCard = el('article', undefined, 'vf-eval-card')
  reportBugCard.dataset.reveal = ''
  reportBugCard.dataset.supportCard = 'missed-finding-report'
  reportBugCard.append(
    el('span', 'MISSED-FINDING REPORTING', 'vf-eval-stat-kicker'),
    el('h3', 'Submit a missed defect with veriforge report-bug'),
    el(
      'p',
      'When Veriforge misses a real bug or logic defect in a review, submit a structured report straight from your terminal so it can be adjudicated and promoted into the Bug Bank:',
    ),
  )
  const reportKv = el('ul', undefined, 'vf-eval-kv-list')
  const reportRows: readonly (readonly [string, string])[] = [
    ['CLI command', REPORT_BUG_COMMAND],
    ['Category flag', '--category missed-bug (for verified real defects missed during review)'],
    ['Review traceability', 'Include --review-id from your veriforge review --json output when available'],
  ]
  for (const [k, v] of reportRows) {
    const li = el('li')
    li.append(el('span', k), el('strong', v))
    reportKv.append(li)
  }
  reportBugCard.append(reportKv)

  const channelsCard = el('article', undefined, 'vf-eval-card')
  channelsCard.dataset.reveal = ''
  channelsCard.dataset.supportCard = 'direct-contact'
  channelsCard.style.setProperty('--stagger-index', '1')
  channelsCard.append(
    el('span', 'DIRECT SUPPORT & SECURITY', 'vf-eval-stat-kicker'),
    el('h3', 'GitHub Issues & direct email'),
    el(
      'p',
      'Use public GitHub Issues for bug reports, CLI/SDK questions, and self-hosting help. Email SIERA Labs directly for security vulnerabilities, billing, or private repository questions.',
    ),
  )
  const contactKv = el('ul', undefined, 'vf-eval-kv-list')
  const contactRows: readonly (readonly [string, string])[] = [
    ['GitHub Issues', GITHUB_ISSUES_URL],
    ['Support & Security Email', SUPPORT_CONTACT_EMAIL],
    ['GitHub App Installation', GITHUB_APP_INSTALL_URL],
    ['Live Edge Health Check', '/healthz'],
  ]
  for (const [k, v] of contactRows) {
    const li = el('li')
    li.append(el('span', k), el('strong', v))
    contactKv.append(li)
  }
  channelsCard.append(contactKv)

  reportGrid.append(reportBugCard, channelsCard)

  const securityNote = el('div', undefined, 'vf-eval-note vf-eval-note-strict')
  const securityP = el('p')
  const emailLink = el('a', SUPPORT_CONTACT_EMAIL, 'vf-landing-inline-link')
  emailLink.href = SUPPORT_CONTACT_MAILTO
  const issuesLink = el('a', 'GitHub Issues ↗', 'vf-landing-inline-link')
  issuesLink.href = GITHUB_ISSUES_URL
  issuesLink.target = '_blank'
  issuesLink.rel = 'noopener noreferrer'
  securityP.append(
    el('strong', 'Responsible security disclosure: '),
    document.createTextNode('Please report security vulnerabilities or sensitive tenant issues privately via email to '),
    emailLink,
    document.createTextNode(' rather than opening a public ticket. For non-sensitive product bugs and feature requests, use '),
    issuesLink,
    document.createTextNode('.'),
  )
  securityNote.append(securityP)

  reportContainer.append(reportHead, reportGrid, securityNote)
  reportSection.append(reportContainer)

  // 5. CTA Band
  const ctaSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const ctaContainer = el('div', undefined, 'vf-landing-container')
  const ctaBand = el('div', undefined, 'vf-pricing-cta-band')
  ctaBand.dataset.reveal = ''
  const ctaCopy = el('div', undefined, 'vf-pricing-cta-copy')
  ctaCopy.append(
    el('p', 'READY TO REACH OUT?', 'vf-landing-eyebrow'),
    el('h2', 'Open an issue or email SIERA Labs directly'),
    el(
      'p',
      'Include your review job ID, CLI version, or repository setup details so we can reproduce and resolve issues quickly.',
    ),
  )
  const ctaActions = el('div', undefined, 'vf-pricing-cta-actions')
  const openIssues = el('a', 'Open GitHub Issues ↗', 'vf-landing-btn vf-landing-btn-primary')
  openIssues.href = GITHUB_ISSUES_URL
  openIssues.target = '_blank'
  openIssues.rel = 'noopener noreferrer'
  const emailBtn = el('a', `Email ${SUPPORT_CONTACT_EMAIL}`, 'vf-landing-btn vf-landing-btn-secondary')
  emailBtn.href = SUPPORT_CONTACT_MAILTO
  const docsBtn = el('a', 'Read Documentation', 'vf-landing-btn vf-landing-btn-secondary')
  attachInternalLink(docsBtn, '/docs', options.onNavigate, signal)
  ctaActions.append(openIssues, emailBtn, docsBtn)
  ctaBand.append(ctaCopy, ctaActions)
  ctaContainer.append(ctaBand)
  ctaSection.append(ctaContainer)

  main.append(hero, quickSection, troubleSection, reportSection, ctaSection)

  const footer = createPublicFooter({
    signal,
    onNavigate: options.onNavigate,
    fetchImpl: options.fetchImpl,
    probeHealth: options.probeHealth,
  })

  wrapper.append(header, main, footer)
  root.replaceChildren(wrapper)
  observeReveals(wrapper, signal)

  return () => {
    controller.abort()
  }
}
