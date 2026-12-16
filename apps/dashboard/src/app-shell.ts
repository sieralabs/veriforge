import { GITHUB_REPO_URL, type AppRoute } from './landing'

export const GITHUB_APP_INSTALL_URL = 'https://github.com/apps/veriforge-code-review'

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
  }

  return svg
}

function createBrandMark(): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('width', '22')
  svg.setAttribute('height', '22')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('aria-hidden', 'true')
  svg.classList.add('vf-brand-mark')

  const rect = document.createElementNS(SVG_NS, 'rect')
  rect.setAttribute('x', '1.5')
  rect.setAttribute('y', '1.5')
  rect.setAttribute('width', '21')
  rect.setAttribute('height', '21')
  rect.setAttribute('rx', '6')
  rect.setAttribute('fill', '#0d9488')
  svg.append(rect)

  const check = document.createElementNS(SVG_NS, 'path')
  check.setAttribute('d', 'M7 11.8l3.2 3.4L17 8.5')
  check.setAttribute('stroke', '#ffffff')
  check.setAttribute('stroke-width', '2.4')
  check.setAttribute('stroke-linecap', 'round')
  check.setAttribute('stroke-linejoin', 'round')
  svg.append(check)

  return svg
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

  const sidebarFooter = el('div', undefined, 'vf-sidebar-footer')
  const ghAppLink = el('a', undefined, 'vf-sidebar-cta')
  ghAppLink.href = GITHUB_APP_INSTALL_URL
  ghAppLink.target = '_blank'
  ghAppLink.rel = 'noopener noreferrer'
  ghAppLink.append(
    createIcon('github'),
    el('span', 'Install GitHub App'),
    createIcon('external'),
  )

  const footerLinks = el('div', undefined, 'vf-sidebar-footer-links')
  const overviewLink = el('a', 'Overview & Docs', 'vf-sidebar-sublink')
  overviewLink.href = '/'
  overviewLink.addEventListener('click', (event) => {
    if (!isPlainPrimaryClick(event)) return
    event.preventDefault()
    closeMobileNav()
    options.onNavigate('/')
  })
  const repoLink = el('a', 'GitHub', 'vf-sidebar-sublink')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  footerLinks.append(overviewLink, repoLink)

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

export function installAppShellStyles(): void {
  if (document.getElementById('vf-app-shell-style')) return
  const style = document.createElement('style')
  style.id = 'vf-app-shell-style'
  style.textContent = `
:root {
  --vf-font-sans: Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  --vf-font-mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  --vf-bg: #f8fafc;
  --vf-surface: #ffffff;
  --vf-surface-subtle: #f1f5f9;
  --vf-surface-muted: #f8fafc;
  --vf-border: #e2e8f0;
  --vf-border-strong: #cbd5e1;
  --vf-text: #0f172a;
  --vf-text-secondary: #334155;
  --vf-text-muted: #64748b;
  --vf-accent: #0d9488;
  --vf-accent-hover: #0f766e;
  --vf-accent-soft: #f0fdfa;
  --vf-accent-border: #99f6e4;
  --vf-primary: #111827;
  --vf-primary-hover: #1f2937;
  --vf-danger-bg: #fef2f2;
  --vf-danger-border: #fecaca;
  --vf-danger-text: #b91c1c;
  --vf-warn-bg: #fffbeb;
  --vf-warn-border: #fde68a;
  --vf-warn-text: #b45309;
  --vf-ok-bg: #ecfdf5;
  --vf-ok-border: #a7f3d0;
  --vf-ok-text: #047857;
  --vf-info-bg: #eff6ff;
  --vf-info-border: #bfdbfe;
  --vf-info-text: #1d4ed8;
  --vf-radius-sm: 6px;
  --vf-radius-md: 10px;
  --vf-radius-lg: 14px;
  --vf-shadow-sm: 0 1px 2px rgba(15, 23, 42, 0.04);
  --vf-shadow-md: 0 4px 14px rgba(15, 23, 42, 0.06);
  --vf-sidebar-width: 248px;
  --vf-topbar-height: 56px;
}

*, *::before, *::after { box-sizing: border-box; }
html, body {
  margin: 0;
  padding: 0;
  min-height: 100%;
  font-family: var(--vf-font-sans);
  color: var(--vf-text);
  background: var(--vf-bg);
  -webkit-font-smoothing: antialiased;
}
button, input, textarea, select { font: inherit; }

.vf-skip-link {
  position: absolute;
  left: -9999px;
  top: 8px;
  z-index: 1000;
  padding: 8px 14px;
  border-radius: var(--vf-radius-sm);
  background: var(--vf-primary);
  color: #ffffff;
  font-size: 0.85rem;
  font-weight: 600;
  text-decoration: none;
}
.vf-skip-link:focus { left: 12px; }

.vf-app-shell {
  display: flex;
  min-height: 100vh;
  background: var(--vf-bg);
  color: var(--vf-text);
}

.vf-sidebar {
  position: fixed;
  inset: 0 auto 0 0;
  width: var(--vf-sidebar-width);
  background: var(--vf-surface);
  border-right: 1px solid var(--vf-border);
  display: flex;
  flex-direction: column;
  z-index: 40;
}

.vf-sidebar-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  height: var(--vf-topbar-height);
  padding: 0 16px;
  border-bottom: 1px solid var(--vf-border);
}

.vf-sidebar-brand {
  display: inline-flex;
  align-items: center;
  gap: 9px;
  color: var(--vf-text);
  text-decoration: none;
  font-weight: 700;
  font-size: 0.96rem;
  letter-spacing: -0.02em;
}
.vf-sidebar-brand:focus-visible {
  outline: 2px solid var(--vf-accent);
  outline-offset: 3px;
  border-radius: 6px;
}

.vf-brand-pill {
  font-size: 0.68rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--vf-accent-hover);
  background: var(--vf-accent-soft);
  border: 1px solid var(--vf-accent-border);
  border-radius: 999px;
  padding: 2px 7px;
}

.vf-sidebar-nav {
  flex: 1 1 auto;
  overflow-y: auto;
  padding: 14px 10px 18px;
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.vf-nav-group-label {
  margin: 0 0 6px;
  padding: 0 10px;
  font-size: 0.69rem;
  font-weight: 700;
  letter-spacing: 0.07em;
  text-transform: uppercase;
  color: var(--vf-text-muted);
}

.vf-nav-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.vf-nav-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 10px;
  border-radius: 8px;
  color: var(--vf-text-secondary);
  text-decoration: none;
  font-size: 0.875rem;
  font-weight: 500;
  transition: background-color 120ms ease, color 120ms ease;
}
.vf-nav-item:hover {
  background: var(--vf-surface-subtle);
  color: var(--vf-text);
}
.vf-nav-item:focus-visible {
  outline: 2px solid var(--vf-accent);
  outline-offset: -2px;
}
.vf-nav-item.is-active {
  background: var(--vf-accent-soft);
  color: var(--vf-accent-hover);
  font-weight: 600;
}
.vf-nav-item.is-active::before {
  content: "";
  position: absolute;
  left: 0;
  top: 6px;
  bottom: 6px;
  width: 3px;
  border-radius: 0 3px 3px 0;
  background: var(--vf-accent);
}
.vf-icon { flex-shrink: 0; }

.vf-sidebar-footer {
  padding: 12px;
  border-top: 1px solid var(--vf-border);
  display: flex;
  flex-direction: column;
  gap: 10px;
  background: var(--vf-surface-muted);
}

.vf-sidebar-cta {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 7px;
  padding: 8px 11px;
  border-radius: 8px;
  background: var(--vf-primary);
  color: #ffffff;
  text-decoration: none;
  font-size: 0.8rem;
  font-weight: 600;
  transition: background-color 120ms ease;
}
.vf-sidebar-cta:hover { background: var(--vf-primary-hover); }
.vf-sidebar-cta:focus-visible {
  outline: 2px solid var(--vf-accent);
  outline-offset: 2px;
}

.vf-sidebar-footer-links {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 4px;
  gap: 8px;
}
.vf-sidebar-sublink {
  color: var(--vf-text-muted);
  text-decoration: none;
  font-size: 0.78rem;
  font-weight: 500;
}
.vf-sidebar-sublink:hover { color: var(--vf-text); text-decoration: underline; }

.vf-shell-body {
  flex: 1 1 auto;
  min-width: 0;
  margin-left: var(--vf-sidebar-width);
  display: flex;
  flex-direction: column;
  min-height: 100vh;
}

.vf-topbar {
  position: sticky;
  top: 0;
  z-index: 20;
  height: var(--vf-topbar-height);
  padding: 0 24px;
  background: rgba(255, 255, 255, 0.92);
  backdrop-filter: blur(8px);
  border-bottom: 1px solid var(--vf-border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
}

.vf-topbar-left {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
}

.vf-topbar-title-group {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.vf-topbar-eyebrow {
  font-size: 0.72rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  color: var(--vf-accent-hover);
  background: var(--vf-accent-soft);
  border: 1px solid var(--vf-accent-border);
  border-radius: 6px;
  padding: 2px 7px;
  white-space: nowrap;
}

.vf-topbar-title {
  font-size: 0.95rem;
  font-weight: 600;
  color: var(--vf-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.vf-topbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
}

.vf-topbar-cta {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 7px 13px;
  border-radius: 8px;
  background: var(--vf-primary);
  color: #ffffff;
  text-decoration: none;
  font-size: 0.82rem;
  font-weight: 600;
  white-space: nowrap;
  transition: background-color 120ms ease;
}
.vf-topbar-cta:hover { background: var(--vf-primary-hover); }
.vf-topbar-cta:focus-visible {
  outline: 2px solid var(--vf-accent);
  outline-offset: 2px;
}

.vf-icon-button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 34px;
  height: 34px;
  border-radius: 8px;
  border: 1px solid var(--vf-border);
  background: var(--vf-surface);
  color: var(--vf-text-secondary);
  cursor: pointer;
}
.vf-icon-button:hover { background: var(--vf-surface-subtle); color: var(--vf-text); }
.vf-icon-button:focus-visible { outline: 2px solid var(--vf-accent); outline-offset: 2px; }
.vf-mobile-menu-btn, .vf-sidebar-close { display: none; }

.vf-sidebar-backdrop {
  position: fixed;
  inset: 0;
  z-index: 35;
  background: rgba(15, 23, 42, 0.35);
}

.vf-shell-main {
  flex: 1 1 auto;
  min-width: 0;
  padding: 24px 28px 56px;
}
.vf-shell-main:focus { outline: none; }

/* Harmonized Veriforge light-mode primitives inside the app shell */
.vf-app-shell .shell {
  max-width: 1220px;
  margin: 0 auto;
  padding: 0;
}
.vf-app-shell .workspace-page.shell { max-width: 1320px; }

.vf-app-shell .page-header { max-width: 820px; margin-bottom: 20px; }
.vf-app-shell .page-header > p:first-child,
.vf-app-shell .detail-header > p:first-child,
.vf-app-shell .state-card > p:first-child,
.vf-app-shell .coding-eyebrow {
  color: var(--vf-accent-hover);
  letter-spacing: 0.08em;
  font-size: 0.72rem;
  font-weight: 700;
  text-transform: uppercase;
  margin: 0 0 8px;
}
.vf-app-shell .page-header h1,
.vf-app-shell .detail-header h1,
.vf-app-shell .open-review-page .page-header h1,
.vf-app-shell .workspace-page .page-header h1 {
  font-size: clamp(1.5rem, 2.8vw, 2.05rem);
  line-height: 1.18;
  letter-spacing: -0.03em;
  color: var(--vf-text);
  margin: 0 0 8px;
}
.vf-app-shell .page-header > p:last-child,
.vf-app-shell .workspace-page .workspace-header-copy,
.vf-app-shell .detail-header > p:not(:first-child),
.vf-app-shell .state-card > p:last-child {
  color: var(--vf-text-muted);
  font-size: 0.94rem;
  line-height: 1.55;
  max-width: 720px;
  margin: 0;
}

.vf-app-shell .panel {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border);
  border-radius: var(--vf-radius-lg);
  padding: 20px 22px;
  margin-top: 16px;
  box-shadow: var(--vf-shadow-sm);
  color: var(--vf-text);
}
.vf-app-shell .panel h2,
.vf-app-shell .section-heading h2 {
  color: var(--vf-text);
  font-size: 1.1rem;
  letter-spacing: -0.015em;
  margin: 0 0 6px;
}
.vf-app-shell .section-heading > p:last-child,
.vf-app-shell .muted,
.vf-app-shell .stat span {
  color: var(--vf-text-muted);
  font-size: 0.84rem;
}

.vf-app-shell .stats {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
  gap: 12px;
  background: transparent;
  border: 0;
  border-radius: 0;
  overflow: visible;
  margin: 16px 0 20px;
  max-width: none;
}
.vf-app-shell .stat {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border);
  border-radius: var(--vf-radius-md);
  padding: 16px 18px;
  box-shadow: var(--vf-shadow-sm);
}
.vf-app-shell .stat strong {
  display: block;
  font-size: 1.55rem;
  font-variant-numeric: tabular-nums;
  color: var(--vf-text);
}

.vf-app-shell .primary-button,
.vf-app-shell .secondary-button {
  border-radius: 8px;
  padding: 9px 14px;
  font-size: 0.85rem;
  font-weight: 600;
  cursor: pointer;
  margin: 0;
  transition: background-color 120ms ease, border-color 120ms ease, opacity 120ms ease;
}
.vf-app-shell .primary-button {
  background: var(--vf-primary);
  color: #ffffff;
  border: 1px solid var(--vf-primary);
}
.vf-app-shell .primary-button:hover:not(:disabled) {
  background: var(--vf-primary-hover);
}
.vf-app-shell .primary-button:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}
.vf-app-shell .secondary-button {
  background: var(--vf-surface);
  color: var(--vf-text-secondary);
  border: 1px solid var(--vf-border-strong);
}
.vf-app-shell .secondary-button:hover:not(:disabled) {
  background: var(--vf-surface-subtle);
  color: var(--vf-text);
}
.vf-app-shell .secondary-button:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.vf-app-shell .primary-button:focus-visible,
.vf-app-shell .secondary-button:focus-visible {
  outline: 2px solid var(--vf-accent);
  outline-offset: 2px;
}

.vf-app-shell .open-entry-link,
.vf-app-shell .open-pr-link,
.vf-app-shell .back-button {
  color: var(--vf-accent-hover);
  font-weight: 600;
  text-decoration: none;
}
.vf-app-shell .open-entry-link:hover,
.vf-app-shell .open-pr-link:hover,
.vf-app-shell .back-button:hover {
  text-decoration: underline;
}

/* Badges & semantic chips */
.vf-app-shell .badge {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  border-radius: 999px;
  padding: 3px 9px;
  font-size: 0.7rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.03em;
  border: 1px solid transparent;
}
.vf-app-shell .badge.severity-critical,
.vf-app-shell .badge.severity-high,
.vf-app-shell .badge.status-failed,
.vf-app-shell .badge.status-cancelled,
.vf-app-shell .badge.validation-failed {
  color: var(--vf-danger-text);
  background: var(--vf-danger-bg);
  border-color: var(--vf-danger-border);
}
.vf-app-shell .badge.severity-medium,
.vf-app-shell .badge.status-running,
.vf-app-shell .badge.status-retrying,
.vf-app-shell .badge.validation-pending,
.vf-app-shell .badge.unvalidated {
  color: var(--vf-warn-text);
  background: var(--vf-warn-bg);
  border-color: var(--vf-warn-border);
}
.vf-app-shell .badge.severity-low,
.vf-app-shell .badge.status-queued {
  color: var(--vf-info-text);
  background: var(--vf-info-bg);
  border-color: var(--vf-info-border);
}
.vf-app-shell .badge.severity-info,
.vf-app-shell .badge.severity-unknown {
  color: var(--vf-text-secondary);
  background: var(--vf-surface-subtle);
  border-color: var(--vf-border);
}
.vf-app-shell .badge.status-completed,
.vf-app-shell .badge.status-recovering,
.vf-app-shell .badge.validation-passed,
.vf-app-shell .badge.validated,
.vf-app-shell .badge.citation-verified {
  color: var(--vf-ok-text);
  background: var(--vf-ok-bg);
  border-color: var(--vf-ok-border);
}
.vf-app-shell .badge.confidence {
  color: #5b21b6;
  background: #f5f3ff;
  border-color: #ddd6fe;
}
.vf-app-shell .badge.source-review-core {
  color: var(--vf-info-text);
  background: var(--vf-info-bg);
  border-color: var(--vf-info-border);
}
.vf-app-shell .badge.source-dependency {
  color: #6d28d9;
  background: #f5f3ff;
  border-color: #ddd6fe;
}
.vf-app-shell .badge.source-runtime {
  color: var(--vf-accent-hover);
  background: var(--vf-accent-soft);
  border-color: var(--vf-accent-border);
}

/* Findings & evidence cards */
.vf-app-shell .finding {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border);
  border-radius: var(--vf-radius-md);
  padding: 15px 16px;
}
.vf-app-shell .finding h3 {
  color: var(--vf-text);
  font-size: 0.96rem;
  font-weight: 600;
}
.vf-app-shell .code-location {
  color: var(--vf-accent-hover);
  font: 0.8rem var(--vf-font-mono);
  margin: 6px 0 0;
}
.vf-app-shell .evidence {
  color: var(--vf-text-secondary);
  border-left: 2px solid var(--vf-accent-border);
  padding-left: 12px;
  font-size: 0.87rem;
  line-height: 1.5;
  margin: 10px 0 0;
}
.vf-app-shell .panel pre {
  background: #f8fafc;
  border: 1px solid var(--vf-border);
  color: var(--vf-text);
  border-radius: 8px;
  padding: 12px 14px;
  font-family: var(--vf-font-mono);
  font-size: 0.8rem;
  overflow-x: auto;
}
.vf-app-shell .open-warnings {
  background: var(--vf-warn-bg);
  border: 1px solid var(--vf-warn-border);
  color: var(--vf-warn-text);
  border-radius: 8px;
  padding: 10px 14px;
}
.vf-app-shell .open-no-findings { color: var(--vf-ok-text); font-weight: 600; }
.vf-app-shell .open-coverage { color: var(--vf-text-muted); font-size: 0.83rem; }

/* Form inputs & tables inside app shell */
.vf-app-shell .open-review-form input,
.vf-app-shell .open-review-form select,
.vf-app-shell .missed-page .open-review-form input,
.vf-app-shell .workspace-page .workspace-filename-input,
.vf-app-shell .workspace-page .workspace-copy-textarea,
.vf-app-shell .coding-path-input,
.vf-app-shell .coding-select,
.vf-app-shell .coding-message-input {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border-strong);
  border-radius: 8px;
  color: var(--vf-text);
  padding: 9px 12px;
}
.vf-app-shell .open-review-form input:focus,
.vf-app-shell .open-review-form select:focus,
.vf-app-shell .missed-page .open-review-form input:focus,
.vf-app-shell .workspace-page .workspace-filename-input:focus,
.vf-app-shell .workspace-page .workspace-copy-textarea:focus,
.vf-app-shell .coding-path-input:focus,
.vf-app-shell .coding-select:focus,
.vf-app-shell .coding-message-input:focus {
  border-color: var(--vf-accent);
  outline: 2px solid var(--vf-accent-border);
}

/* Workspace & Coding Agent light-mode harmonization */
.vf-app-shell .workspace-page .workspace-nav { display: none; }
.vf-app-shell .workspace-page .workspace-mode-group {
  background: var(--vf-surface-subtle);
  border: 1px solid var(--vf-border);
}
.vf-app-shell .workspace-page .workspace-mode-button { color: var(--vf-text-muted); }
.vf-app-shell .workspace-page .workspace-mode-button[aria-pressed="true"] {
  background: var(--vf-surface);
  color: var(--vf-text);
  box-shadow: var(--vf-shadow-sm);
}
.vf-app-shell .workspace-page .workspace-field-label { color: var(--vf-text-secondary); }
.vf-app-shell .workspace-page .workspace-editor-wrap {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border-strong);
}
.vf-app-shell .workspace-page .workspace-editor-wrap:focus-within {
  border-color: var(--vf-accent);
  outline: 2px solid var(--vf-accent-border);
}
.vf-app-shell .workspace-page .workspace-gutter {
  background: var(--vf-surface-muted);
  border-right: 1px solid var(--vf-border);
  color: var(--vf-text-muted);
}
.vf-app-shell .workspace-page .workspace-textarea { color: var(--vf-text); }
.vf-app-shell .workspace-page .workspace-inline-error {
  color: var(--vf-danger-text);
  background: var(--vf-danger-bg);
  border-color: var(--vf-danger-border);
}
.vf-app-shell .workspace-page .workspace-empty-lead { color: var(--vf-text); font-weight: 600; }
.vf-app-shell .workspace-page .workspace-error-copy { color: var(--vf-danger-text); }
.vf-app-shell .workspace-page .workspace-empty-nonreviewed { color: var(--vf-warn-text); }
.vf-app-shell .workspace-page .workspace-stale-notice {
  background: var(--vf-warn-bg);
  border-color: var(--vf-warn-border);
  color: var(--vf-warn-text);
}
.vf-app-shell .workspace-page .workspace-filter-button {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border);
  color: var(--vf-text-secondary);
}
.vf-app-shell .workspace-page .workspace-filter-button[aria-pressed="true"] {
  background: var(--vf-accent-soft);
  border-color: var(--vf-accent);
  color: var(--vf-accent-hover);
}
.vf-app-shell .workspace-page .workspace-running-box,
.vf-app-shell .workspace-page .workspace-security-status,
.vf-app-shell .workspace-page .workspace-security-remediation {
  background: var(--vf-surface-muted);
  border-color: var(--vf-border);
  color: var(--vf-text-secondary);
}
.vf-app-shell .workspace-page .workspace-security-status p { color: var(--vf-text-secondary); }
.vf-app-shell .workspace-page .workspace-security-status .workspace-security-status-failed { color: var(--vf-warn-text); }
.vf-app-shell .workspace-page .workspace-security-notes { color: var(--vf-text-muted); }
.vf-app-shell .workspace-page .workspace-security-status .workspace-security-disclaimer { color: var(--vf-text-muted); }
.vf-app-shell .workspace-page .workspace-advisory-link,
.vf-app-shell .workspace-page .workspace-jump-button { color: var(--vf-accent-hover); }
.vf-app-shell .workspace-page .workspace-advisory-link:hover,
.vf-app-shell .workspace-page .workspace-jump-button:hover:not(:disabled) { color: var(--vf-accent); }
.vf-app-shell .workspace-page .workspace-jump-button:disabled { color: var(--vf-text-muted); }

.vf-app-shell .coding-agent-section { border-top: 1px solid var(--vf-border); }
.vf-app-shell .coding-agent-header h2,
.vf-app-shell .coding-panel-title,
.vf-app-shell .coding-sub-heading { color: var(--vf-text); }
.vf-app-shell .coding-file-item {
  background: var(--vf-surface-muted);
  border: 1px solid var(--vf-border);
}
.vf-app-shell .coding-file-item.selected {
  background: var(--vf-accent-soft);
  border-color: var(--vf-accent);
}
.vf-app-shell .coding-file-select { color: var(--vf-text); }
.vf-app-shell .coding-file-remove {
  border-color: var(--vf-danger-border);
  color: var(--vf-danger-text);
  background: var(--vf-surface);
}
.vf-app-shell .coding-file-editor {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border-strong);
  color: var(--vf-text);
}
.vf-app-shell .coding-sandbox-box { border-top-color: var(--vf-border); }
.vf-app-shell .coding-sandbox-output,
.vf-app-shell .coding-status-area,
.vf-app-shell .coding-result-area,
.vf-app-shell .coding-write-card,
.vf-app-shell .coding-pre {
  background: var(--vf-surface-muted);
  border-color: var(--vf-border);
  color: var(--vf-text);
}
.vf-app-shell .coding-run-status-ok { color: var(--vf-ok-text); }
.vf-app-shell .coding-run-status-err { color: var(--vf-danger-text); }
.vf-app-shell .coding-bubble {
  background: var(--vf-surface-muted);
  border-color: var(--vf-border);
  color: var(--vf-text);
}
.vf-app-shell .coding-bubble-user {
  background: var(--vf-surface);
  border-color: var(--vf-border-strong);
}
.vf-app-shell .coding-bubble-assistant {
  background: var(--vf-accent-soft);
  border-color: var(--vf-accent-border);
}
.vf-app-shell .coding-bubble-role,
.vf-app-shell .coding-run-proposal { color: var(--vf-accent-hover); }
.vf-app-shell .coding-chip {
  background: var(--vf-surface-subtle);
  border-color: var(--vf-border);
  color: var(--vf-text-secondary);
}
.vf-app-shell .coding-action-create {
  color: var(--vf-ok-text);
  background: var(--vf-ok-bg);
  border-color: var(--vf-ok-border);
}
.vf-app-shell .coding-action-update,
.vf-app-shell .coding-draft-notice {
  color: var(--vf-warn-text);
  background: var(--vf-warn-bg);
  border-color: var(--vf-warn-border);
}

/* Operator job cards & tables */
.vf-app-shell .job-card {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border);
  color: var(--vf-text);
  box-shadow: var(--vf-shadow-sm);
}
.vf-app-shell .job-card:hover { border-color: var(--vf-accent); }
.vf-app-shell .job-card > div { color: var(--vf-accent-hover); }
.vf-app-shell .job-card p,
.vf-app-shell .job-card footer { color: var(--vf-text-muted); }
.vf-app-shell .panel th { color: var(--vf-text-muted); border-bottom: 1px solid var(--vf-border); }
.vf-app-shell .panel td { color: var(--vf-text-secondary); border-bottom: 1px solid var(--vf-border); }
.vf-app-shell .state-card {
  background: var(--vf-surface);
  border: 1px solid var(--vf-border);
  color: var(--vf-text);
  box-shadow: var(--vf-shadow-md);
}
.vf-app-shell .state-card h1 { color: var(--vf-text); font-size: 1.55rem; }

/* Settings & triage shared helpers */
.vf-card-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(300px, 1fr));
  gap: 16px;
  margin-top: 16px;
}
.vf-card-grid .panel { margin-top: 0; }

.vf-empty-state {
  text-align: left;
  padding: 24px;
  border: 1px dashed var(--vf-border-strong);
  border-radius: var(--vf-radius-md);
  background: var(--vf-surface-muted);
}
.vf-empty-state h3 { margin: 0 0 6px; font-size: 0.98rem; color: var(--vf-text); }
.vf-empty-state p { margin: 0 0 14px; color: var(--vf-text-muted); font-size: 0.88rem; line-height: 1.5; }
.vf-empty-actions { display: flex; flex-wrap: wrap; gap: 10px; }

@media (max-width: 900px) {
  .vf-sidebar {
    transform: translateX(-100%);
    transition: transform 180ms ease;
    box-shadow: var(--vf-shadow-md);
  }
  .vf-sidebar.is-open { transform: translateX(0); }
  .vf-mobile-menu-btn, .vf-sidebar-close { display: inline-flex; }
  .vf-shell-body { margin-left: 0; }
  .vf-topbar { padding: 0 14px; }
  .vf-shell-main { padding: 18px 14px 44px; }
  .vf-topbar-eyebrow { display: none; }
}

@media (prefers-reduced-motion: reduce) {
  .vf-sidebar, .vf-nav-item, .vf-topbar-cta, .vf-sidebar-cta { transition: none; }
}
`
  document.head.appendChild(style)
}
