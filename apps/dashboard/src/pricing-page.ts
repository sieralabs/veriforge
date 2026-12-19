import { getCachedAuthUser } from './auth-client'
import { observeReveals } from './motion'
import { createPublicFooter, createPublicHeader } from './public-chrome'
import { PRICING_FACTS } from './site-config'

export type PricingTier = Readonly<{
  id: string
  kicker: string
  name: string
  price: string
  priceNote: string
  availabilityNote: string
  badge: string
  highlighted?: boolean
  summary: string
  bullets: readonly string[]
  ctaLabel: string
  ctaHref: string
  ctaExternal?: boolean
  secondaryCtaLabel?: string
  secondaryCtaHref?: string
}>

export const PRICING_HERO_GUARANTEES: readonly string[] = [
  'Verified code citations',
  '6,518 curated Bug Bank patterns',
  'Isolated per-user dashboard',
  'Cancel anytime via Dodo Portal',
] as const

export type PricingComparisonRow = Readonly<{
  capability: string
  openAccess: string
  githubApp: string
  selfHosted: string
}>

export type PricingFaqItem = Readonly<{
  question: string
  answer: string
}>

export const PRICING_TIERS: readonly PricingTier[] = [
  {
    id: 'free',
    kicker: 'OPEN ACCESS · PUBLIC REPOS',
    name: 'Free',
    price: '$0',
    priceNote: 'Forever · Free account',
    availabilityNote: 'Available now · Free GitHub/Email account, no credit card',
    badge: 'Available now',
    summary:
      'Review public GitHub pull requests, verify citations against real diffs, and run browser-local security scans.',
    bullets: [
      `${PRICING_FACTS.reviewsPerHourPerIp} requests / hour / IP across public PR reviews and workspace runs`,
      `Up to ${PRICING_FACTS.maxFiles} files and ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} characters per review`,
      `Automatic chunking into up to ${PRICING_FACTS.maxChunks} chunks (${PRICING_FACTS.maxChunkCharacters.toLocaleString('en-US')} chars/chunk)`,
      '100% citation-verified findings and explicit coverage reporting',
      'Browser-local OSV.dev dependency audit + 9 static runtime security rules',
      'Local CLI, TypeScript SDK, and MCP server access',
    ],
    ctaLabel: 'Sign Up Free →',
    ctaHref: '/signup?plan=free',
    secondaryCtaLabel: 'Open Workspace',
    secondaryCtaHref: '/workspace',
  },
  {
    id: 'pro',
    kicker: 'PRIVATE REPOS · MANAGED STACK',
    name: 'Pro',
    price: '$15',
    priceNote: 'per seat / month',
    availabilityNote: 'Available now · Instant checkout via Dodo Payments',
    badge: 'Most Popular',
    highlighted: true,
    summary:
      'Automatic GitHub App reviews on private repositories with managed LLM inference, E2B cloud sandboxes, and team Bug Bank memory.',
    bullets: [
      `Automatic GitHub App reviews on private repos (${PRICING_FACTS.githubAppReviewsPerHour} reviews / hr / installation)`,
      'Managed LLM inference with priority review queue (4 workers, depth 32)',
      `E2B Cloud Sandbox execution for Coding Agent turns (${PRICING_FACTS.sandboxTimeoutSeconds}s isolated runs)`,
      'Team Self-Learning Bug Bank (6,518 curated patterns) + custom defect adjudications',
      'Private repo protection: omits public review links & skips public comparators',
      'Live usage meters, spend alerts & Personal API Keys (/settings/billing)',
    ],
    ctaLabel: 'Sign Up for Pro →',
    ctaHref: '/signup?plan=pro',
    secondaryCtaLabel: 'View usage & API keys →',
    secondaryCtaHref: '/settings/billing',
  },
  {
    id: 'team-self-hosted',
    kicker: 'DEDICATED CLOUD OR SELF-HOSTED',
    name: 'Team / Self-Hosted',
    price: '$49',
    priceNote: 'per team / month · or BYOK',
    availabilityNote: 'Available now · Instant checkout via Dodo Payments',
    badge: 'BYOK & Dedicated',
    summary:
      'Dedicated VPS/cluster deployment or self-hosted Docker stack (Go + Rust + Python + E2B) with your own model keys and custom limits.',
    bullets: [
      'Dedicated deployment or full self-hosted stack from GitHub (Docker Compose ready)',
      'Bring Your Own Model Keys (BYOK) & private isolated Self-Learning Bug Bank (6,518 curated patterns)',
      'Configurable rate limits, IP allowlists, and enforced tenant bearer auth',
      'Rust Security Gateway policies + full operator /v1/missed-findings access',
      'Live Triage, Automations, Slack Bot & Analytics included',
      'Zero vendor lock-in — run on your own compute and model provider',
    ],
    ctaLabel: 'Sign Up for Team →',
    ctaHref: '/signup?plan=team',
    secondaryCtaLabel: 'Read Self-Hosting Guide',
    secondaryCtaHref: '/docs#configuration',
  },
] as const

export const PRICING_COMPARISON_ROWS: readonly PricingComparisonRow[] = [
  {
    capability: 'Account & checkout',
    openAccess: 'Free GitHub/Email account (no credit card)',
    githubApp: 'Instant checkout via Dodo Payments',
    selfHosted: 'Instant checkout via Dodo Payments or BYOK',
  },
  {
    capability: 'Default rate limit',
    openAccess: `${PRICING_FACTS.reviewsPerHourPerIp} req / hr / IP`,
    githubApp: `${PRICING_FACTS.githubAppReviewsPerHour} reviews / hr / installation`,
    selfHosted: 'Configurable + allowlist',
  },
  {
    capability: 'Max review input',
    openAccess: `${PRICING_FACTS.maxFiles} files · ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars · ${PRICING_FACTS.maxChunks} chunks`,
    githubApp: `${PRICING_FACTS.maxFiles} files · ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars · ${PRICING_FACTS.maxChunks} chunks`,
    selfHosted: 'Same engine caps (8 MiB body)',
  },
  {
    capability: 'Citation verification & coverage',
    openAccess: 'Included on every review',
    githubApp: 'Included on every PR comment',
    selfHosted: 'Included on every review',
  },
  {
    capability: 'Private repositories',
    openAccess: 'No (public PR URLs or pasted diffs)',
    githubApp: 'Yes (selected installed repos)',
    selfHosted: 'Yes (full private deployment)',
  },
  {
    capability: 'Coding Agent & E2B cloud sandbox',
    openAccess: `Included (${PRICING_FACTS.sandboxTimeoutSeconds}s cap, no internet)`,
    githubApp: 'Use /workspace',
    selfHosted: 'Included with your E2B_API_KEY',
  },
  {
    capability: 'OSV.dev & 9 runtime security rules',
    openAccess: 'Included (runs in browser, 0 server quota)',
    githubApp: 'Use /secure or /workspace',
    selfHosted: 'Included',
  },
  {
    capability: 'CLI, TypeScript SDK & MCP server',
    openAccess: '@sieralabsveriforge/* v0.1.0',
    githubApp: 'Compatible with same backend',
    selfHosted: 'Point VERIFORGE_BASE_URL to your host',
  },
  {
    capability: 'Missed-findings & Bug Bank export',
    openAccess: 'Operator bearer token required',
    githubApp: 'Public PR comparator only',
    selfHosted: 'Full operator control',
  },
] as const

export const PRICING_FAQS: readonly PricingFaqItem[] = [
  {
    question: 'Is Veriforge really free? Is there a paid plan or billing today?',
    answer:
      'Free ($0) covers public pull requests with zero credit card required. Pro ($15/seat/mo) and Team ($49/team/mo) unlock private repositories, managed LLM inference, and E2B cloud sandboxes via secure Dodo Payments checkout in /settings/billing, alongside live usage meters, spend alerts, invoices, and Personal API Keys.',
  },
  {
    question: 'How do accounts, API keys, and checkout work?',
    answer:
      'Interactive dashboard routes (/dashboard, /review, /verify, /secure, /workspace, /settings) require a free GitHub or email account (no credit card) so your workspace stays isolated. Once signed in, you can mint Personal API Keys (vf_live_...) in /settings/billing for CLI, SDK, and CI automation, or upgrade instantly to Pro or Team via Dodo Payments.',
  },
  {
    question: 'What counts toward the 30 requests/hour/IP open-access limit?',
    answer:
      'Submissions to POST /v1/open/reviews, POST /v1/open/coding/turns, and POST /v1/open/coding/run share the 30 requests/hour/IP sliding window. Polling job status via GET endpoints does not consume quota, and client-side OSV.dev + static runtime security scans use zero Veriforge server quota.',
  },
  {
    question: 'How can I review private repositories?',
    answer:
      'You have two real options today: install the veriforge-code-review GitHub App on specific private repositories (private PR comments omit public review links and skip comparator recording), or self-host the Veriforge stack on your own infrastructure with your own model keys.',
  },
  {
    question: 'What happens if a pull request exceeds the single-call character cap?',
    answer:
      'Inputs above 200,000 characters per file or 400,000 characters total are automatically split into up to 20 chunks of at most 400,000 characters each (with 20-line leading overlap), up to 50 files and 2,000,000 total characters. Any truncation or failed chunk is reported explicitly in the coverage object.',
  },
  {
    question: 'Does Veriforge execute submitted code safely?',
    answer:
      'Code review itself is strictly static and never executes your code. When you explicitly run Python (.py) or Node (.js/.mjs) files in the /workspace sandbox, they execute inside a fresh per-run E2B cloud sandbox with allow_internet_access=False, a 10-second timeout, 64 KiB retained per stream, and immediate teardown.',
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
  onNavigate: ((path: string) => void) | undefined,
  signal: AbortSignal,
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
    { signal },
  )
}

export function resolvePricingTierCta(
  tier: PricingTier,
  isAuthenticated: boolean,
): Readonly<{ label: string; href: string; external?: boolean }> {
  if (isAuthenticated) {
    if (tier.id === 'pro') {
      return { label: 'Upgrade to Pro →', href: '/settings/billing?upgrade=pro' }
    }
    if (tier.id === 'team-self-hosted') {
      return { label: 'Upgrade to Team →', href: '/settings/billing?upgrade=team' }
    }
    if (tier.id === 'free') {
      return { label: 'Manage Free Plan →', href: '/settings/billing' }
    }
  }
  return {
    label: tier.ctaLabel,
    href: tier.ctaHref,
    external: tier.ctaExternal,
  }
}

export type MountPricingOptions = Readonly<{
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  probeHealth?: boolean
}>

export function mountPricingPage(
  root: HTMLElement,
  options: MountPricingOptions = {},
): () => void {
  document.title = 'Pricing & Limits — Veriforge'

  const controller = new AbortController()
  const { signal } = controller

  const wrapper = el('div', undefined, 'vf-landing-root vf-pricing-root')
  const header = createPublicHeader({
    activePath: '/pricing',
    signal,
    onNavigate: options.onNavigate,
  })

  const main = el('main', undefined, 'vf-landing-main vf-pricing-main')

  // 1. Pricing Hero (Balanced 2-Column Desktop Grid)
  const hero = el('section', undefined, 'vf-pricing-hero')
  const heroContainer = el('div', undefined, 'vf-landing-container')
  const heroGrid = el('div', undefined, 'vf-pricing-hero-grid')
  const heroInner = el('div', undefined, 'vf-pricing-hero-inner')
  heroInner.append(
    el('p', 'PRICING & ACCESS', 'vf-landing-eyebrow'),
    el('h1', 'Transparent access. Real limits.'),
    el(
      'p',
      'Start free ($0) on public repositories, or upgrade to Pro ($15/seat/mo) and Team ($49/team/mo) with instant Dodo Payments checkout. Every quota, payload cap, and timeout listed below comes directly from the running Veriforge backend.',
      'vf-landing-lead',
    ),
  )

  const billingBanner = el('div', undefined, 'vf-pricing-status-banner')
  billingBanner.setAttribute('role', 'note')
  billingBanner.append(
    el('span', 'BILLING STATUS', 'vf-pricing-status-badge'),
    el(
      'p',
      'Available now: Free ($0) requires a free GitHub or email account with zero credit card, while Pro ($15/seat/mo) and Team ($49/team/mo) unlock instant checkout and self-serve portal management via Dodo Payments in /settings/billing.',
    ),
  )
  heroInner.append(billingBanner)

  const includedCard = el('aside', undefined, 'vf-pricing-included-card')
  includedCard.dataset.pricingIncludedCard = 'true'
  includedCard.append(
    el('p', 'STANDARD ACROSS TIERS', 'vf-pricing-included-kicker'),
    el('h2', 'Included in every plan', 'vf-pricing-included-title'),
  )
  const includedList = el('ul', undefined, 'vf-pricing-included-list')
  for (const guarantee of PRICING_HERO_GUARANTEES) {
    includedList.append(el('li', guarantee))
  }
  includedCard.append(
    includedList,
    el('p', 'Every backend cap enforced transparently in Go & Python.', 'vf-pricing-included-note'),
  )

  heroGrid.append(heroInner, includedCard)
  heroContainer.append(heroGrid)
  hero.append(heroContainer)

  // 2. Tier Cards
  const tiersSection = el('section', undefined, 'vf-pricing-section')
  const tiersContainer = el('div', undefined, 'vf-landing-container')
  const tiersGrid = el('div', undefined, 'vf-pricing-grid')

  const isAuthenticated = getCachedAuthUser() !== null

  PRICING_TIERS.forEach((tier, idx) => {
    const card = el(
      'article',
      undefined,
      `vf-pricing-card${tier.highlighted ? ' is-highlighted' : ''}`,
    )
    card.dataset.reveal = ''
    card.style.setProperty('--stagger-index', String(idx))

    const top = el('div', undefined, 'vf-pricing-card-top')
    top.append(
      el('span', tier.kicker, 'vf-card-kicker'),
      el('span', tier.badge, `vf-pricing-tier-pill${tier.highlighted ? ' is-accent' : ''}`),
    )

    const priceRow = el('div', undefined, 'vf-pricing-price-row')
    priceRow.append(
      el('strong', tier.price, 'vf-pricing-amount'),
      el('span', tier.priceNote, 'vf-pricing-price-note'),
    )

    const list = el('ul', undefined, 'vf-pricing-feature-list')
    for (const bullet of tier.bullets) {
      list.append(el('li', bullet))
    }

    const actions = el('div', undefined, 'vf-pricing-card-actions')
    const resolvedCta = resolvePricingTierCta(tier, isAuthenticated)
    const primary = el(
      'a',
      resolvedCta.label,
      `vf-landing-btn ${tier.highlighted ? 'vf-landing-btn-primary' : 'vf-landing-btn-secondary'}`,
    )
    primary.dataset.pricingTierCta = tier.id
    if (resolvedCta.external) {
      primary.href = resolvedCta.href
      primary.target = '_blank'
      primary.rel = 'noopener noreferrer'
    } else {
      attachInternalLink(primary, resolvedCta.href, options.onNavigate, signal)
    }
    actions.append(primary)

    const availabilityEl = el('p', tier.availabilityNote, 'vf-pricing-cta-sublabel')
    availabilityEl.dataset.pricingTierAvailability = tier.id
    actions.append(availabilityEl)

    if (tier.secondaryCtaLabel && tier.secondaryCtaHref) {
      const secondary = el('a', tier.secondaryCtaLabel, 'vf-landing-btn vf-landing-btn-secondary')
      attachInternalLink(secondary, tier.secondaryCtaHref, options.onNavigate, signal)
      actions.append(secondary)
    }

    card.append(
      top,
      el('h2', tier.name, 'vf-pricing-card-title'),
      priceRow,
      el('p', tier.summary, 'vf-pricing-card-summary'),
      list,
      actions,
    )
    tiersGrid.append(card)
  })

  tiersContainer.append(tiersGrid)
  tiersSection.append(tiersContainer)

  // 3. Comparison Table
  const compareSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const compareContainer = el('div', undefined, 'vf-landing-container')
  const compareHead = el('div', undefined, 'vf-landing-section-head')
  compareHead.dataset.reveal = ''
  compareHead.append(
    el('p', '01 / COMPARISON', 'vf-landing-eyebrow'),
    el('h2', 'Exact limits across access modes'),
    el(
      'p',
      'Every limit below is enforced in services/platform-go and services/sandbox-runner — no hidden tiers or unverified quotas.',
    ),
  )

  const tableWrap = el('div', undefined, 'vf-pricing-table-wrap')
  const table = el('table', undefined, 'vf-pricing-table')
  const thead = el('thead')
  const headRow = el('tr')
  for (const col of ['Capability', 'Free ($0)', 'Pro ($15/seat/mo)', 'Team / Self-Hosted ($49/team/mo)']) {
    headRow.append(el('th', col))
  }
  thead.append(headRow)

  const tbody = el('tbody')
  for (const row of PRICING_COMPARISON_ROWS) {
    const tr = el('tr')
    const c0 = el('td', row.capability, 'vf-pricing-td-cap')
    c0.dataset.label = 'Capability'
    const c1 = el('td', row.openAccess)
    c1.dataset.label = 'Free ($0)'
    const c2 = el('td', row.githubApp)
    c2.dataset.label = 'Pro ($15/seat/mo)'
    const c3 = el('td', row.selfHosted)
    c3.dataset.label = 'Team / Self-Hosted ($49/team/mo)'
    tr.append(c0, c1, c2, c3)
    tbody.append(tr)
  }
  table.append(thead, tbody)
  tableWrap.append(table)
  compareContainer.append(compareHead, tableWrap)
  compareSection.append(compareContainer)

  // 4. Pricing FAQ
  const faqSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const faqContainer = el('div', undefined, 'vf-landing-container')
  const faqHead = el('div', undefined, 'vf-landing-section-head')
  faqHead.dataset.reveal = ''
  faqHead.append(
    el('p', '02 / COMMON QUESTIONS', 'vf-landing-eyebrow'),
    el('h2', 'Pricing & limits FAQ'),
    el('p', 'Straight answers about rate limits, private repositories, billing status, and sandbox isolation.'),
  )

  const faqGrid = el('div', undefined, 'vf-faq-grid')
  PRICING_FAQS.forEach((item, index) => {
    const details = el('details', undefined, 'vf-faq-item')
    if (index < 2) details.open = true
    details.append(el('summary', item.question), el('p', item.answer, 'vf-faq-answer'))
    faqGrid.append(details)
  })
  faqContainer.append(faqHead, faqGrid)
  faqSection.append(faqContainer)

  // 5. Final CTA Band
  const ctaSection = el('section', undefined, 'vf-pricing-section vf-pricing-section-border')
  const ctaContainer = el('div', undefined, 'vf-landing-container')
  const ctaBand = el('div', undefined, 'vf-pricing-cta-band')
  ctaBand.dataset.reveal = ''
  const ctaCopy = el('div', undefined, 'vf-pricing-cta-copy')
  ctaCopy.append(
    el('p', 'READY TO VERIFY', 'vf-landing-eyebrow'),
    el('h2', 'Run a citation-verified review in under a minute'),
    el(
      'p',
      'Create a free GitHub or email account with zero credit card, or upgrade instantly via Dodo Payments for private repositories.',
    ),
  )
  const ctaActions = el('div', undefined, 'vf-pricing-cta-actions')
  const startReview = el('a', 'Start a PR review', 'vf-landing-btn vf-landing-btn-primary')
  attachInternalLink(startReview, '/review', options.onNavigate, signal)
  const readDocs = el('a', 'Read documentation', 'vf-landing-btn vf-landing-btn-secondary')
  attachInternalLink(readDocs, '/docs', options.onNavigate, signal)
  ctaActions.append(startReview, readDocs)
  ctaBand.append(ctaCopy, ctaActions)
  ctaContainer.append(ctaBand)
  ctaSection.append(ctaContainer)

  main.append(hero, tiersSection, compareSection, faqSection, ctaSection)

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
