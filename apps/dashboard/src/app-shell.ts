import { createBrandMark } from './brand-mark'
import { probeServiceHealth } from './health'
import type { AppRoute } from './landing'
import { markOnboardingMilestone } from './onboarding'
import { GITHUB_APP_INSTALL_URL, GITHUB_REPO_URL } from './site-config'

export { GITHUB_APP_INSTALL_URL }

export type ShellNavId =
  | 'review'
  | 'verify'
  | 'secure'
  | 'workspace'
  | 'missed-findings'
  | 'settings'

export type ShellNavItem = Readonly<{
  id: ShellNavId
  label: string
  href: string
  description: string
  icon: ShellIconName
}>

export type ShellNavGroup = Readonly<{
  label: string
  items: readonly ShellNavItem[]
}>

export type ShellIconName =
  | 'triage'
  | 'verify'
  | 'secure'
  | 'workspace'
  | 'bugbank'
  | 'settings'
  | 'github'
  | 'menu'
  | 'close'
  | 'external'
  | 'docs'
  | 'pricing'

export type ShellResourceLink = Readonly<{
  label: string
  href: string
  icon: 'docs' | 'pricing'
}>

export const SHELL_RESOURCE_LINKS: readonly ShellResourceLink[] = [
  { label: 'Documentation', href: '/docs', icon: 'docs' },
  { label: 'Pricing & Limits', href: '/pricing', icon: 'pricing' },
] as const

export const SHELL_NAV_GROUPS: readonly ShellNavGroup[] = [
  {
    label: 'Reviews',
    items: [
      {
        id: 'review',
        label: 'Triage & PRs',
        href: '/review',
        description: 'Open GitHub pull request reviews and session triage queue',
        icon: 'triage',
      },
      {
        id: 'verify',
        label: 'Verify Code',
        href: '/verify',
        description: 'Paste diffs or source files for citation-verified findings',
        icon: 'verify',
      },
    ],
  },
  {
    label: 'Security & Agent',
    items: [
      {
        id: 'secure',
        label: 'Secure',
        href: '/secure',
        description: 'OSV.dev dependency check, runtime rules, and security review',
        icon: 'secure',
      },
      {
        id: 'workspace',
        label: 'Coding Agent',
        href: '/workspace',
        description: 'Multi-file editor, AI coding turns, and E2B cloud sandbox',
        icon: 'workspace',
      },
    ],
  },
  {
    label: 'Quality',
    items: [
      {
        id: 'missed-findings',
        label: 'Bug Bank & Missed',
        href: '/missed-findings',
        description: 'Compare recorded reviews and adjudicate production bug bank entries',
        icon: 'bugbank',
      },
    ],
  },
  {
    label: 'Setup',
    items: [
      {
        id: 'settings',
        label: 'Settings & Integrations',
        href: '/settings',
        description: 'GitHub App install, CLI/MCP/SDK setup, and live service status',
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
  ctaLabel?: string
  ctaHref?: string
  ctaExternal?: boolean
}>

export function resolveActiveNavId(route: AppRoute): ShellNavId | undefined {
  switch (route.page) {
    case 'review':
    case 'dashboard':
      return 'review'
    case 'verify':
      return 'verify'
    case 'secure':
      return 'secure'
    case 'workspace':
      return 'workspace'
    case 'missed-findings':
      return 'missed-findings'
    case 'settings':
      return 'settings'
    case 'landing':
    case 'pricing':
    case 'docs':
    case 'eval':
      return undefined
  }
}

export function pageMetaForRoute(route: AppRoute): PageMeta {
  switch (route.page) {
    case 'review':
      return {
        eyebrow: 'Reviews',
        title: 'Triage & PR Review',
        subtitle: 'Submit a public GitHub pull request or inspect reviews from this browser session.',
        documentTitle: 'Triage & PR Review — Veriforge',
        ctaLabel: 'Open Coding Agent',
        ctaHref: '/workspace',
      }
    case 'dashboard':
      return {
        eyebrow: 'Reviews',
        title: 'Triage & Review Queue',
        subtitle: 'Live public PR triage and configured operator review queue.',
        documentTitle: 'Review Queue — Veriforge',
        ctaLabel: 'Open Coding Agent',
        ctaHref: '/workspace',
      }
    case 'verify':
      return {
        eyebrow: 'Reviews',
        title: 'Verify Code & Diffs',
        subtitle: 'Paste code or a unified diff for deterministic citation-verified review.',
        documentTitle: 'Verify Code — Veriforge',
        ctaLabel: 'Review a PR',
        ctaHref: '/review',
      }
    case 'secure':
      return {
        eyebrow: 'Security',
        title: 'Security Audit',
        subtitle: 'OSV.dev dependency lookups, static runtime checks, and security-mode review.',
        documentTitle: 'Security Audit — Veriforge',
        ctaLabel: 'Open Coding Agent',
        ctaHref: '/workspace',
      }
    case 'workspace':
      return {
        eyebrow: 'Workspace',
        title: 'Coding Agent & Sandbox',
        subtitle: 'Review code, iterate with the coding agent, and execute in an isolated E2B sandbox.',
        documentTitle: 'Workspace & Coding Agent — Veriforge',
        ctaLabel: 'Security Audit',
        ctaHref: '/secure',
      }
    case 'missed-findings':
      return {
        eyebrow: 'Quality',
        title: 'Bug Bank & Missed Findings',
        subtitle: 'Operator adjudication comparing recorded Veriforge reviews and promoting confirmed bugs.',
        documentTitle: 'Bug Bank & Missed Findings — Veriforge',
        ctaLabel: 'Review a PR',
        ctaHref: '/review',
      }
    case 'settings':
      return {
        eyebrow: 'Setup',
        title: 'Settings & Integrations',
        subtitle: 'GitHub App installation, CLI/MCP/SDK commands, and live endpoint status.',
        documentTitle: 'Settings & Integrations — Veriforge',
        ctaLabel: 'Install GitHub App',
        ctaHref: GITHUB_APP_INSTALL_URL,
        ctaExternal: true,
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
    case 'docs':
      return {
        eyebrow: 'Documentation',
        title: 'Veriforge Documentation',
        subtitle: 'Technical handbook covering review methodology, API reference, CLI/SDK/MCP, and honest limitations.',
        documentTitle: 'Documentation — Veriforge',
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
    case 'triage':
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
    case 'bugbank':
      addPath('M4 15.5h12M6 12.5v-3M10 12.5v-6M14 12.5v-8')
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
  }

  return svg
}

export function installAppShellStyles(): void {
  // Design system and shell styles are loaded statically via Vite CSS imports in src/main.ts.
}

export type MountAppShellOptions = Readonly<{
  route: AppRoute
  onNavigate: (path: string) => void
  mountContent: (container: HTMLElement) => void | (() => void)
}>

export function mountAppShell(root: HTMLElement, options: MountAppShellOptions): () => void {
  installAppShellStyles()

  const meta = pageMetaForRoute(options.route)
  const activeNavId = resolveActiveNavId(options.route)
  document.title = meta.documentTitle

  const controller = new AbortController()
  const { signal } = controller

  const shell = el('div', undefined, 'vf-app-shell')
  shell.dataset.routePage = options.route.page

  const skipLink = el('a', 'Skip to main content', 'vf-skip-link')
  skipLink.href = '#vf-main-content'

  const backdrop = el('div', undefined, 'vf-sidebar-backdrop')
  backdrop.hidden = true

  // Left sidebar (CodeRabbit-inspired structured navigation)
  const sidebar = el('aside', undefined, 'vf-sidebar')
  sidebar.id = 'vf-sidebar-nav'
  sidebar.setAttribute('aria-label', 'Workspace navigation')

  const sidebarHeader = el('div', undefined, 'vf-sidebar-header')
  const brandLink = el('a', undefined, 'vf-sidebar-brand')
  brandLink.href = '/'
  brandLink.append(
    createBrandMark(),
    el('span', 'Veriforge', 'vf-brand-wordmark'),
    el('span', 'Open', 'vf-brand-pill'),
  )
  brandLink.addEventListener('click', (event) => {
    if (!isPlainPrimaryClick(event)) return
    event.preventDefault()
    closeMobileNav()
    options.onNavigate('/')
  })

  const closeNavBtn = el('button', undefined, 'vf-icon-button vf-sidebar-close') as HTMLButtonElement
  closeNavBtn.type = 'button'
  closeNavBtn.setAttribute('aria-label', 'Close navigation menu')
  closeNavBtn.append(createIcon('close'))

  sidebarHeader.append(brandLink, closeNavBtn)

  const nav = el('nav', undefined, 'vf-sidebar-nav')
  nav.setAttribute('aria-label', 'Primary')

  for (const group of SHELL_NAV_GROUPS) {
    const groupWrap = el('div', undefined, 'vf-nav-group')
    const groupLabel = el('p', group.label, 'vf-nav-group-label')
    const list = el('ul', undefined, 'vf-nav-list')

    for (const item of group.items) {
      const li = el('li')
      const link = el('a', undefined, 'vf-nav-item')
      link.href = item.href
      link.dataset.navId = item.id
      if (item.id === activeNavId) {
        link.classList.add('is-active')
        link.setAttribute('aria-current', 'page')
      }
      link.append(createIcon(item.icon), el('span', item.label, 'vf-nav-item-label'))
      link.addEventListener('click', (event) => {
        if (!isPlainPrimaryClick(event)) return
        event.preventDefault()
        closeMobileNav()
        options.onNavigate(item.href)
      })
      li.append(link)
      list.append(li)
    }

    groupWrap.append(groupLabel, list)
    nav.append(groupWrap)
  }

  const resourcesGroup = el('div', undefined, 'vf-nav-group')
  resourcesGroup.append(el('p', 'Resources', 'vf-nav-group-label'))
  const resourcesList = el('ul', undefined, 'vf-nav-list')
  for (const res of SHELL_RESOURCE_LINKS) {
    const li = el('li')
    const link = el('a', undefined, 'vf-nav-item')
    link.href = res.href
    link.append(createIcon(res.icon), el('span', res.label, 'vf-nav-item-label'))
    link.addEventListener('click', (event) => {
      if (!isPlainPrimaryClick(event)) return
      event.preventDefault()
      closeMobileNav()
      options.onNavigate(res.href)
    })
    li.append(link)
    resourcesList.append(li)
  }
  resourcesGroup.append(resourcesList)
  nav.append(resourcesGroup)

  const sidebarFooter = el('div', undefined, 'vf-sidebar-footer')
  const ghAppLink = el('a', undefined, 'vf-sidebar-cta')
  ghAppLink.href = GITHUB_APP_INSTALL_URL
  ghAppLink.target = '_blank'
  ghAppLink.rel = 'noopener noreferrer'
  ghAppLink.addEventListener('click', () => {
    markOnboardingMilestone('githubAppOrCliOpened')
  })
  ghAppLink.append(
    createIcon('github'),
    el('span', 'Install GitHub App'),
    createIcon('external'),
  )

  const footerLinks = el('div', undefined, 'vf-sidebar-footer-links')
  const homeLink = el('a', 'Home', 'vf-sidebar-sublink')
  homeLink.href = '/'
  homeLink.addEventListener('click', (event) => {
    if (!isPlainPrimaryClick(event)) return
    event.preventDefault()
    closeMobileNav()
    options.onNavigate('/')
  })
  const docsSublink = el('a', 'Docs', 'vf-sidebar-sublink')
  docsSublink.href = '/docs'
  docsSublink.addEventListener('click', (event) => {
    if (!isPlainPrimaryClick(event)) return
    event.preventDefault()
    closeMobileNav()
    options.onNavigate('/docs')
  })
  const repoLink = el('a', 'GitHub', 'vf-sidebar-sublink')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  footerLinks.append(homeLink, docsSublink, repoLink)

  sidebarFooter.append(ghAppLink, footerLinks)
  sidebar.append(sidebarHeader, nav, sidebarFooter)

  // Right column: contextual top bar + main content
  const workspaceCol = el('div', undefined, 'vf-shell-body')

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

  const topbarRight = el('div', undefined, 'vf-topbar-right')

  const edgePill = el('a', undefined, 'vf-topbar-status')
  edgePill.href = '/settings'
  edgePill.setAttribute('aria-label', 'Edge service status — open settings')
  const edgeDot = el('span', undefined, 'vf-topbar-status-dot is-checking')
  edgeDot.setAttribute('aria-hidden', 'true')
  const edgeText = el('span', 'Checking…')
  edgePill.append(edgeDot, edgeText)
  edgePill.addEventListener('click', (event) => {
    if (!isPlainPrimaryClick(event)) return
    event.preventDefault()
    options.onNavigate('/settings')
  })
  topbarRight.append(edgePill)

  if (typeof fetch === 'function') {
    void probeServiceHealth(fetch, signal)
      .then((state) => {
        if (signal.aborted) return
        edgeDot.classList.remove('is-checking', 'is-ok', 'is-error')
        if (state.kind === 'ok') {
          edgeDot.classList.add('is-ok')
          edgeText.textContent = 'Edge OK'
          markOnboardingMilestone('edgeVerified')
        } else {
          edgeDot.classList.add('is-error')
          edgeText.textContent = 'Edge offline'
        }
      })
      .catch(() => {
        if (signal.aborted) return
        edgeDot.classList.remove('is-checking', 'is-ok')
        edgeDot.classList.add('is-error')
        edgeText.textContent = 'Edge offline'
      })
  } else {
    edgeDot.classList.remove('is-checking')
    edgeText.textContent = 'Status'
  }

  if (meta.ctaLabel && meta.ctaHref) {
    const ctaHref = meta.ctaHref
    const cta = el('a', meta.ctaLabel, 'vf-topbar-cta')
    cta.href = ctaHref
    if (meta.ctaExternal) {
      cta.target = '_blank'
      cta.rel = 'noopener noreferrer'
      cta.append(createIcon('external'))
    } else {
      cta.addEventListener('click', (event) => {
        if (!isPlainPrimaryClick(event)) return
        event.preventDefault()
        options.onNavigate(ctaHref)
      })
    }
    topbarRight.append(cta)
  }

  topbar.append(topbarLeft, topbarRight)

  const main = el('main', undefined, 'vf-shell-main')
  main.id = 'vf-main-content'
  main.tabIndex = -1

  workspaceCol.append(topbar, main)
  shell.append(skipLink, backdrop, sidebar, workspaceCol)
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

  function closeMobileNav(restoreFocus = false): void {
    if (!mobileOpen) return
    mobileOpen = false
    sidebar.classList.remove('is-open')
    backdrop.hidden = true
    menuBtn.setAttribute('aria-expanded', 'false')
    syncSidebarInteractivity()
    if (restoreFocus) menuBtn.focus()
  }

  syncSidebarInteractivity()
  if (mobileMedia) {
    const onViewportChange = (): void => {
      if (!mobileMedia.matches && mobileOpen) {
        closeMobileNav(false)
      } else {
        syncSidebarInteractivity()
      }
    }
    mobileMedia.addEventListener('change', onViewportChange, { signal })
  }

  menuBtn.addEventListener(
    'click',
    () => {
      if (mobileOpen) closeMobileNav(true)
      else openMobileNav()
    },
    { signal },
  )

  closeNavBtn.addEventListener('click', () => closeMobileNav(true), { signal })
  backdrop.addEventListener('click', () => closeMobileNav(true), { signal })

  window.addEventListener(
    'keydown',
    (event) => {
      if (event.key === 'Escape' && mobileOpen) {
        closeMobileNav(true)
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
