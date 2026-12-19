import { getCachedAuthUser, subscribeAuthState, type AuthUser } from './auth-client'
import { fetchBankStats, formatBankCount } from './bank-stats'
import { createBrandMark } from './brand-mark'
import { probeServiceHealth } from './health'
import {
  GITHUB_APP_INSTALL_URL,
  GITHUB_REPO_URL,
  NPM_PACKAGE_URLS,
  PRICING_FACTS,
  SIERA_LABS_URL,
} from './site-config'

export type PublicNavItem = Readonly<{
  label: string
  href: string
  external?: boolean
}>

export type FooterLink = Readonly<{
  label: string
  href: string
  external?: boolean
  direct?: boolean
}>

export type FooterColumn = Readonly<{
  heading: string
  links: readonly FooterLink[]
}>

export const ANNOUNCEMENT_STORAGE_KEY = 'veriforge.announcement.bugbank108.dismissed'

// Fallback copy carries no pattern counts: banner numbers come only from
// the live /v1/open/bank-stats totals, never from a hardcoded copy or the
// embedding index count, so the banner can never disagree with the API.
export const ANNOUNCEMENT_BAR = {
  prefix: 'New:',
  body: 'Curated Bug Pattern Bank + Security Pattern Bank patterns + citation-verified PR reviews — ',
  cta: 'Start reviewing free →',
  fullText:
    'New: Curated Bug Pattern Bank + Security Pattern Bank patterns + citation-verified PR reviews — Start reviewing free →',
  href: '/signup?next=/review',
} as const

export const PUBLIC_NAV_ITEMS: readonly PublicNavItem[] = [
  { label: 'Reviews', href: '/review' },
  { label: 'Verify', href: '/verify' },
  { label: 'Secure', href: '/secure' },
  { label: 'Workspace', href: '/workspace' },
  { label: 'Docs', href: '/docs' },
  { label: 'Pricing', href: '/pricing' },
  { label: 'Eval', href: '/eval' },
  { label: 'GitHub', href: GITHUB_REPO_URL, external: true },
] as const

export const PUBLIC_FOOTER_COLUMNS: readonly FooterColumn[] = [
  {
    heading: 'Product',
    links: [
      { label: 'PR Review', href: '/review' },
      { label: 'Verify Code', href: '/verify' },
      { label: 'Security Audit', href: '/secure' },
      { label: 'Coding Workspace', href: '/workspace' },
      { label: 'Missed Findings', href: '/missed-findings' },
    ],
  },
  {
    heading: 'Resources',
    links: [
      { label: 'Documentation', href: '/docs' },
      { label: 'Pricing & Limits', href: '/pricing' },
      { label: 'Evaluation Results', href: '/eval' },
      { label: 'Install GitHub App', href: GITHUB_APP_INSTALL_URL, external: true },
      { label: 'GitHub Repository', href: GITHUB_REPO_URL, external: true },
      { label: 'CLI Package', href: NPM_PACKAGE_URLS.cli, external: true },
      { label: 'TypeScript SDK', href: NPM_PACKAGE_URLS.sdk, external: true },
      { label: 'MCP Server', href: NPM_PACKAGE_URLS.mcp, external: true },
    ],
  },
  {
    heading: 'Company & Status',
    links: [
      { label: 'SIERA Labs', href: SIERA_LABS_URL, external: true },
      { label: 'Privacy Policy', href: '/privacy' },
      { label: 'Support', href: '/support' },
      { label: 'Settings & Capabilities', href: '/settings' },
      { label: 'Honest Limitations', href: '/docs#limitations' },
      { label: 'System Status', href: '/healthz', direct: true },
    ],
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

function resolveSessionStorage(
  storage?: Pick<Storage, 'getItem' | 'setItem'> | null,
): Pick<Storage, 'getItem' | 'setItem'> | null {
  if (storage !== undefined) return storage
  try {
    if (typeof window !== 'undefined' && window.sessionStorage) {
      return window.sessionStorage
    }
  } catch {
    return null
  }
  return null
}

export function isAnnouncementDismissed(
  storage?: Pick<Storage, 'getItem' | 'setItem'> | null,
): boolean {
  const target = resolveSessionStorage(storage)
  if (!target) return false
  try {
    return target.getItem(ANNOUNCEMENT_STORAGE_KEY) === '1'
  } catch {
    return false
  }
}

export function dismissAnnouncement(
  storage?: Pick<Storage, 'getItem' | 'setItem'> | null,
): boolean {
  const target = resolveSessionStorage(storage)
  if (!target) return false
  try {
    target.setItem(ANNOUNCEMENT_STORAGE_KEY, '1')
    return true
  } catch {
    return false
  }
}

function createMenuIcon(open: boolean): SVGSVGElement {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('width', '18')
  svg.setAttribute('height', '18')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '2')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('aria-hidden', 'true')
  const path = document.createElementNS(ns, 'path')
  path.setAttribute('d', open ? 'M6 6l12 12M18 6l-12 12' : 'M4 7h16M4 12h16M4 17h16')
  svg.append(path)
  return svg
}

function createDismissIcon(): SVGSVGElement {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('width', '14')
  svg.setAttribute('height', '14')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '2.2')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('aria-hidden', 'true')
  const path = document.createElementNS(ns, 'path')
  path.setAttribute('d', 'M6 6l12 12M18 6l-12 12')
  svg.append(path)
  return svg
}

function createGitHubIcon(): SVGSVGElement {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('width', '15')
  svg.setAttribute('height', '15')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'currentColor')
  svg.setAttribute('aria-hidden', 'true')
  const path = document.createElementNS(ns, 'path')
  path.setAttribute(
    'd',
    'M12 2C6.48 2 2 6.58 2 12.26c0 4.54 2.87 8.39 6.84 9.75.5.09.68-.22.68-.49 0-.24-.01-.88-.01-1.72-2.78.62-3.37-1.37-3.37-1.37-.45-1.18-1.11-1.5-1.11-1.5-.91-.64.07-.62.07-.62 1 .07 1.53 1.05 1.53 1.05.9 1.57 2.35 1.12 2.92.85.09-.66.35-1.12.63-1.38-2.22-.26-4.56-1.14-4.56-5.08 0-1.12.39-2.04 1.03-2.76-.1-.26-.45-1.31.1-2.72 0 0 .84-.27 2.75 1.05A9.3 9.3 0 0 1 12 6.84c.85 0 1.71.12 2.51.35 1.91-1.32 2.75-1.05 2.75-1.05.55 1.41.2 2.46.1 2.72.64.72 1.03 1.64 1.03 2.76 0 3.95-2.34 4.82-4.57 5.07.36.32.68.94.68 1.9 0 1.37-.01 2.48-.01 2.82 0 .27.18.59.69.49A10.26 10.26 0 0 0 22 12.26C22 6.58 17.52 2 12 2Z',
  )
  svg.append(path)
  return svg
}

function normalizePath(path: string): string {
  const withoutQuery = path.split(/[?#]/, 1)[0] ?? '/'
  if (withoutQuery.length > 1 && withoutQuery.endsWith('/')) {
    return withoutQuery.slice(0, -1)
  }
  return withoutQuery || '/'
}

export function isPublicNavActive(activePath: string | undefined, href: string): boolean {
  if (!activePath) return false
  const current = normalizePath(activePath)
  const target = normalizePath(href)
  if (target === '/docs') {
    return current === '/docs' || current.startsWith('/docs/')
  }
  return current === target
}

function bindLink(
  link: HTMLAnchorElement,
  item: { href: string; external?: boolean; direct?: boolean },
  onNavigate?: (path: string) => void,
  onBeforeNavigate?: () => void,
  onOverrideClick?: (href: string) => boolean,
  signal?: AbortSignal,
): void {
  link.href = item.href
  if (item.external || item.direct) {
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    return
  }
  link.addEventListener(
    'click',
    (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      if (onOverrideClick && onOverrideClick(item.href)) {
        event.preventDefault()
        onBeforeNavigate?.()
        return
      }
      if (!onNavigate) return
      event.preventDefault()
      onBeforeNavigate?.()
      onNavigate(item.href)
    },
    signal ? { signal } : undefined,
  )
}

export type PublicHeaderOptions = Readonly<{
  activePath?: string
  signal: AbortSignal
  onNavigate?: (path: string) => void
  onBrandClick?: () => boolean
  onOverrideHref?: (href: string) => boolean
  authUser?: AuthUser | null
}>

export function createPublicHeader(options: PublicHeaderOptions): HTMLElement {
  const header = el('header', undefined, 'vf-landing-header')

  if (!isAnnouncementDismissed()) {
    const announcement = el('div', undefined, 'vf-announcement-bar')
    announcement.setAttribute('role', 'region')
    announcement.setAttribute('aria-label', 'Product announcement')

    const barInner = el('div', undefined, 'vf-landing-container vf-announcement-inner')
    const link = el('a', undefined, 'vf-announcement-link')
    const dot = el('span', undefined, 'vf-announcement-dot')
    dot.setAttribute('aria-hidden', 'true')
    const badge = el('span', ANNOUNCEMENT_BAR.prefix, 'vf-announcement-badge')
    const body = el('span', ` ${ANNOUNCEMENT_BAR.body}`, 'vf-announcement-body')
    void fetchBankStats(options.signal).then((stats) => {
      const sec = stats?.security_bank
      const bug = stats?.bug_bank
      if (!stats || !bug?.available || bug.total <= 0 || !sec?.available || sec.total <= 0) return
      body.textContent = ` ${formatBankCount(stats.bug_bank.total)} curated Bug Pattern Bank patterns + ${formatBankCount(sec.total)} curated Security Pattern Bank patterns + citation-verified PR reviews — `
    })
    const cta = el('span', ANNOUNCEMENT_BAR.cta, 'vf-announcement-cta')
    link.append(dot, badge, body, cta)
    bindLink(link, { href: ANNOUNCEMENT_BAR.href }, options.onNavigate, undefined, undefined, options.signal)

    const dismissBtn = el('button', undefined, 'vf-announcement-dismiss') as HTMLButtonElement
    dismissBtn.type = 'button'
    dismissBtn.setAttribute('aria-label', 'Dismiss announcement')
    dismissBtn.append(createDismissIcon())
    dismissBtn.addEventListener(
      'click',
      () => {
        dismissAnnouncement()
        brand.focus()
        announcement.remove()
      },
      { signal: options.signal },
    )

    barInner.append(link, dismissBtn)
    announcement.append(barInner)
    header.append(announcement)
  }

  const container = el('div', undefined, 'vf-landing-container vf-landing-nav-bar')

  const brand = el('a', undefined, 'vf-landing-brand')
  brand.href = '/'
  brand.append(createBrandMark(24), document.createTextNode('Veriforge'))
  brand.addEventListener(
    'click',
    (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      closeMobileMenu()
      if (options.onBrandClick && options.onBrandClick()) {
        event.preventDefault()
        return
      }
      if (options.onNavigate) {
        event.preventDefault()
        options.onNavigate('/')
      }
    },
    { signal: options.signal },
  )

  const nav = el('nav', undefined, 'vf-landing-nav')
  nav.setAttribute('aria-label', 'Primary')

  const mobileMenu = el('nav', undefined, 'vf-landing-mobile-menu')
  mobileMenu.id = 'vf-public-mobile-nav'
  mobileMenu.setAttribute('aria-label', 'Mobile navigation')
  mobileMenu.hidden = true

  const menuBtn = el('button', undefined, 'vf-icon-button vf-landing-menu-btn') as HTMLButtonElement
  menuBtn.type = 'button'
  menuBtn.setAttribute('aria-label', 'Toggle navigation menu')
  menuBtn.setAttribute('aria-controls', 'vf-public-mobile-nav')
  menuBtn.setAttribute('aria-expanded', 'false')
  menuBtn.append(createMenuIcon(false))

  let mobileMenuOpen = false
  function isFocusInsideMobileMenu(): boolean {
    if (typeof document === 'undefined') return false
    const active = document.activeElement
    if (!active) return false
    return typeof mobileMenu.contains === 'function' ? mobileMenu.contains(active) : active === mobileMenu
  }
  function setMobileMenu(open: boolean, focusTarget?: HTMLElement | null): void {
    const hadMenuFocus = !open && isFocusInsideMobileMenu()
    mobileMenuOpen = open
    mobileMenu.classList.toggle('is-open', open)
    mobileMenu.hidden = !open
    menuBtn.setAttribute('aria-expanded', String(open))
    menuBtn.replaceChildren(createMenuIcon(open))
    if (!open && (focusTarget || hadMenuFocus)) {
      ;(focusTarget ?? menuBtn).focus()
    }
  }
  function closeMobileMenu(): void {
    if (mobileMenuOpen) {
      setMobileMenu(false, isFocusInsideMobileMenu() ? menuBtn : undefined)
    }
  }

  menuBtn.addEventListener('click', () => setMobileMenu(!mobileMenuOpen), { signal: options.signal })
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    const mobileQuery = window.matchMedia('(max-width: 1080px)')
    mobileQuery.addEventListener(
      'change',
      (event) => {
        if (!event.matches && mobileMenuOpen) {
          setMobileMenu(false, isFocusInsideMobileMenu() ? brand : undefined)
        }
      },
      { signal: options.signal },
    )
  }
  if (typeof window !== 'undefined') {
    window.addEventListener(
      'keydown',
      (event) => {
        if (event.key === 'Escape' && mobileMenuOpen) {
          setMobileMenu(false, menuBtn)
        }
      },
      { signal: options.signal },
    )
  }

  let githubItem: PublicNavItem | undefined
  for (const item of PUBLIC_NAV_ITEMS) {
    const active = !item.external && isPublicNavActive(options.activePath, item.href)
    if (item.external && item.label === 'GitHub') {
      githubItem = item
    } else {
      const link = el('a', item.label)
      if (active) {
        link.setAttribute('aria-current', 'page')
        link.classList.add('is-active')
      }
      bindLink(link, item, options.onNavigate, closeMobileMenu, options.onOverrideHref, options.signal)
      nav.append(link)
    }

    const mobileLink = el('a', item.label)
    if (active) {
      mobileLink.setAttribute('aria-current', 'page')
      mobileLink.classList.add('is-active')
    }
    bindLink(mobileLink, item, options.onNavigate, closeMobileMenu, options.onOverrideHref, options.signal)
    mobileMenu.append(mobileLink)
  }

  const actions = el('div', undefined, 'vf-landing-nav-actions')
  const githubLink = el('a', undefined, 'vf-landing-nav-github')
  githubLink.append(createGitHubIcon(), el('span', 'GitHub'))
  bindLink(
    githubLink,
    githubItem ?? { href: GITHUB_REPO_URL, external: true },
    options.onNavigate,
    closeMobileMenu,
    options.onOverrideHref,
    options.signal,
  )

  let currentAuthUser: AuthUser | null =
    options.authUser !== undefined ? options.authUser : getCachedAuthUser()

  const authLink = el('a', undefined, 'vf-landing-nav-auth')
  const mobileAuthLink = el('a', undefined, 'vf-landing-mobile-auth')
  const openAppCta = el('a', undefined, 'vf-landing-nav-cta')
  const mobileCta = el('a', undefined, 'is-primary')

  function syncAuthLinks(user: AuthUser | null): void {
    currentAuthUser = user
    const targetHref = user ? '/dashboard' : '/login'
    const label = user ? 'My Dashboard' : 'Sign In'
    authLink.href = targetHref
    authLink.textContent = label
    authLink.classList.toggle('is-authenticated', Boolean(user))
    authLink.setAttribute('data-auth-state', user ? 'authenticated' : 'anonymous')
    if (isPublicNavActive(options.activePath, targetHref)) {
      authLink.setAttribute('aria-current', 'page')
    } else if (typeof authLink.removeAttribute === 'function') {
      authLink.removeAttribute('aria-current')
    }
    mobileAuthLink.href = targetHref
    mobileAuthLink.textContent = label
    mobileAuthLink.classList.toggle('is-authenticated', Boolean(user))

    const ctaHref = user ? '/review' : '/signup'
    const ctaLabel = user ? 'Open Review →' : 'Start Free →'
    openAppCta.href = ctaHref
    openAppCta.textContent = ctaLabel
    openAppCta.setAttribute('data-auth-state', user ? 'authenticated' : 'anonymous')
    mobileCta.href = ctaHref
    mobileCta.textContent = ctaLabel
    mobileCta.setAttribute('data-auth-state', user ? 'authenticated' : 'anonymous')
  }

  function bindDynamicNavTarget(
    link: HTMLAnchorElement,
    resolveHref: () => string,
  ): void {
    link.addEventListener(
      'click',
      (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
        if (!options.onNavigate) return
        event.preventDefault()
        closeMobileMenu()
        options.onNavigate(resolveHref())
      },
      { signal: options.signal },
    )
  }

  syncAuthLinks(currentAuthUser)
  bindDynamicNavTarget(authLink, () => (currentAuthUser ? '/dashboard' : '/login'))
  bindDynamicNavTarget(mobileAuthLink, () => (currentAuthUser ? '/dashboard' : '/login'))
  bindDynamicNavTarget(openAppCta, () => (currentAuthUser ? '/review' : '/signup'))
  bindDynamicNavTarget(mobileCta, () => (currentAuthUser ? '/review' : '/signup'))

  if (options.authUser === undefined) {
    const unsub = subscribeAuthState((nextUser) => {
      if (!options.signal.aborted) syncAuthLinks(nextUser)
    })
    options.signal.addEventListener('abort', unsub, { once: true })
  }

  mobileMenu.append(mobileAuthLink, mobileCta)

  actions.append(githubLink, authLink, openAppCta, menuBtn)
  container.append(brand, nav, actions)
  header.append(container, mobileMenu)
  return header
}

export type PublicFooterOptions = Readonly<{
  signal?: AbortSignal
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
  probeHealth?: boolean
}>

export function createPublicFooter(options: PublicFooterOptions = {}): HTMLElement {
  const footer = el('footer', undefined, 'vf-site-footer')
  footer.setAttribute('aria-label', 'Site footer')

  const container = el('div', undefined, 'vf-landing-container')
  const grid = el('div', undefined, 'vf-site-footer-grid')

  const brandCol = el('div', undefined, 'vf-site-footer-brand')
  const brandLink = el('a', undefined, 'vf-landing-brand')
  brandLink.href = '/'
  brandLink.append(createBrandMark(22), document.createTextNode('Veriforge'))
  bindLink(brandLink, { href: '/' }, options.onNavigate, undefined, undefined, options.signal)

  const summary = el(
    'p',
    'Citation-verified code review for public GitHub PRs and unified diffs, client-side OSV security audits, and an isolated E2B coding sandbox.',
    'vf-site-footer-summary',
  )

  const statusLink = el('a', undefined, 'vf-footer-status-pill')
  statusLink.href = '/settings'
  bindLink(statusLink, { href: '/settings' }, options.onNavigate, undefined, undefined, options.signal)
  const statusDot = el('span', undefined, 'vf-footer-status-dot is-checking')
  statusDot.setAttribute('aria-hidden', 'true')
  const statusText = el('span', 'Checking status…')
  statusLink.append(statusDot, statusText)

  brandCol.append(brandLink, summary, statusLink)
  grid.append(brandCol)

  for (const column of PUBLIC_FOOTER_COLUMNS) {
    const colEl = el('div', undefined, 'vf-site-footer-col')
    colEl.append(el('h3', column.heading, 'vf-site-footer-heading'))
    const list = el('ul', undefined, 'vf-site-footer-list')
    for (const item of column.links) {
      const li = el('li')
      const a = el('a', item.label, 'vf-site-footer-link')
      bindLink(a, item, options.onNavigate, undefined, undefined, options.signal)
      if (item.external) {
        const ext = el('span', ' ↗', 'vf-site-footer-ext')
        ext.setAttribute('aria-hidden', 'true')
        a.append(ext)
      }
      li.append(a)
      list.append(li)
    }
    colEl.append(list)
    grid.append(colEl)
  }

  const bottom = el('div', undefined, 'vf-site-footer-bottom')
  const copyright = el('p', undefined, 'vf-site-footer-copy')
  copyright.append(document.createTextNode('© 2026 '))
  const sieraLink = el('a', 'SIERA Labs', 'vf-site-footer-inline')
  sieraLink.href = SIERA_LABS_URL
  sieraLink.target = '_blank'
  sieraLink.rel = 'noopener noreferrer'
  copyright.append(sieraLink, document.createTextNode(' · Veriforge'))

  const facts = el(
    'p',
    `Open access ${PRICING_FACTS.priceLabel} · ${PRICING_FACTS.reviewsPerHourPerIp} req/hr/IP · up to ${PRICING_FACTS.maxFiles} files / ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars`,
    'vf-site-footer-meta',
  )
  bottom.append(copyright, facts)

  container.append(grid, bottom)
  footer.append(container)

  const resolvedFetch = options.fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  if (options.probeHealth !== false && resolvedFetch) {
    void probeServiceHealth(resolvedFetch, options.signal).then((state) => {
      if (options.signal?.aborted) return
      statusDot.classList.remove('is-checking', 'is-ok', 'is-error')
      if (state.kind === 'ok') {
        statusDot.classList.add('is-ok')
        statusText.textContent = `Edge operational (${state.service})`
      } else if (state.kind === 'error') {
        statusDot.classList.add('is-error')
        statusText.textContent = 'Health probe unavailable'
      }
    })
  } else {
    statusDot.classList.remove('is-checking')
    statusText.textContent = 'Service status'
  }

  return footer
}
