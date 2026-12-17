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
      { label: 'CLI (@sieralabsveriforge/cli)', href: NPM_PACKAGE_URLS.cli, external: true },
      { label: 'SDK (@sieralabsveriforge/sdk)', href: NPM_PACKAGE_URLS.sdk, external: true },
      { label: 'MCP (@sieralabsveriforge/mcp)', href: NPM_PACKAGE_URLS.mcp, external: true },
    ],
  },
  {
    heading: 'Company & Status',
    links: [
      { label: 'SIERA Labs', href: SIERA_LABS_URL, external: true },
      { label: 'Settings & Capabilities', href: '/settings' },
      { label: 'Honest Limitations', href: '/docs#limitations' },
      { label: 'Health Endpoint (/healthz)', href: '/healthz', direct: true },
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
): void {
  link.href = item.href
  if (item.external) {
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    return
  }
  if (item.direct) {
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    return
  }
  link.addEventListener('click', (event) => {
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
  })
}

export type PublicHeaderOptions = Readonly<{
  activePath?: string
  signal: AbortSignal
  onNavigate?: (path: string) => void
  onBrandClick?: () => boolean
  onOverrideHref?: (href: string) => boolean
}>

export function createPublicHeader(options: PublicHeaderOptions): HTMLElement {
  const header = el('header', undefined, 'vf-landing-header')
  const container = el('div', undefined, 'vf-landing-container vf-landing-nav-bar')

  const brand = el('a', undefined, 'vf-landing-brand')
  brand.href = '/'
  brand.append(createBrandMark(24), document.createTextNode('Veriforge'))
  brand.addEventListener('click', (event) => {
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
  })

  const nav = el('nav', undefined, 'vf-landing-nav')
  nav.setAttribute('aria-label', 'Primary')

  const mobileMenu = el('nav', undefined, 'vf-landing-mobile-menu')
  mobileMenu.id = 'vf-public-mobile-nav'
  mobileMenu.setAttribute('aria-label', 'Mobile navigation')

  const menuBtn = el('button', undefined, 'vf-icon-button vf-landing-menu-btn') as HTMLButtonElement
  menuBtn.type = 'button'
  menuBtn.setAttribute('aria-label', 'Toggle navigation menu')
  menuBtn.setAttribute('aria-controls', 'vf-public-mobile-nav')
  menuBtn.setAttribute('aria-expanded', 'false')
  menuBtn.append(createMenuIcon(false))

  let mobileMenuOpen = false
  function setMobileMenu(open: boolean): void {
    mobileMenuOpen = open
    mobileMenu.classList.toggle('is-open', open)
    menuBtn.setAttribute('aria-expanded', String(open))
    menuBtn.replaceChildren(createMenuIcon(open))
  }
  function closeMobileMenu(): void {
    if (mobileMenuOpen) setMobileMenu(false)
  }

  menuBtn.addEventListener('click', () => setMobileMenu(!mobileMenuOpen), { signal: options.signal })
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    const mobileQuery = window.matchMedia('(max-width: 860px)')
    mobileQuery.addEventListener(
      'change',
      (event) => {
        if (!event.matches && mobileMenuOpen) {
          setMobileMenu(false)
        }
      },
      { signal: options.signal },
    )
  }
  window.addEventListener(
    'keydown',
    (event) => {
      if (event.key === 'Escape' && mobileMenuOpen) {
        setMobileMenu(false)
        menuBtn.focus()
      }
    },
    { signal: options.signal },
  )

  for (const item of PUBLIC_NAV_ITEMS) {
    const active = !item.external && isPublicNavActive(options.activePath, item.href)
    const link = el('a', item.label)
    if (active) {
      link.setAttribute('aria-current', 'page')
      link.classList.add('is-active')
    }
    bindLink(link, item, options.onNavigate, closeMobileMenu, options.onOverrideHref)
    nav.append(link)

    const mobileLink = el('a', item.label)
    if (active) {
      mobileLink.setAttribute('aria-current', 'page')
      mobileLink.classList.add('is-active')
    }
    bindLink(mobileLink, item, options.onNavigate, closeMobileMenu, options.onOverrideHref)
    mobileMenu.append(mobileLink)
  }

  const actions = el('div', undefined, 'vf-landing-nav-actions')
  const openAppCta = el('a', 'Open App', 'vf-landing-nav-cta')
  bindLink(openAppCta, { href: '/review' }, options.onNavigate, closeMobileMenu)

  const mobileCta = el('a', 'Open App', 'is-primary')
  bindLink(mobileCta, { href: '/review' }, options.onNavigate, closeMobileMenu)
  mobileMenu.append(mobileCta)

  actions.append(openAppCta, menuBtn)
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
  bindLink(brandLink, { href: '/' }, options.onNavigate)

  const summary = el(
    'p',
    'Citation-verified code review for public GitHub PRs and unified diffs, client-side OSV security audits, and an isolated E2B coding sandbox.',
    'vf-site-footer-summary',
  )

  const statusLink = el('a', undefined, 'vf-footer-status-pill')
  statusLink.href = '/settings'
  bindLink(statusLink, { href: '/settings' }, options.onNavigate)
  const statusDot = el('span', undefined, 'vf-footer-status-dot is-checking')
  statusDot.setAttribute('aria-hidden', 'true')
  const statusText = el('span', 'Checking /healthz…')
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
      bindLink(a, item, options.onNavigate)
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
    statusText.textContent = 'Service status (/settings)'
  }

  return footer
}
