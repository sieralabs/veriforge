import '@fontsource-variable/inter'
import '@fontsource-variable/jetbrains-mono'
import './styles/tokens.css'
import './styles/base.css'
import './styles/motion.css'
import './styles/components.css'
import './styles/shell.css'
import './styles/public-chrome.css'
import './styles/landing.css'
import './styles/pricing.css'
import './styles/auth.css'
import './styles/workspace.css'

import {
  createAsyncRouteLoader,
  installAppShellStyles,
  mountAppShell,
  pageMetaForRoute,
  resolveAppRoute,
  type AsyncRouteCleanup,
  type ShellRoute,
} from './app-shell'
import {
  fetchAuthMe,
  getCachedAuthUser,
  isAuthBootstrapped,
  logoutAccount,
  sanitizeNextPath,
  setCachedAuthUser,
} from './auth-client'
import type { LandingRoute } from './landing'
import { showToast } from './toast'

const rootElement = document.querySelector<HTMLDivElement>('#app')
if (!rootElement) throw new Error('Dashboard root is missing')
const root: HTMLDivElement = rootElement

function el<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  if (text !== undefined) node.textContent = text
  return node
}

const routeLoader = createAsyncRouteLoader()
let activeLandingUpdater: ((nextRoute: LandingRoute) => void) | undefined

function scrollToCurrentHash(): void {
  const hash = window.location.hash
  if (!hash) return
  const targetId = hash.slice(1)
  if (!targetId) return
  queueMicrotask(() => {
    document.getElementById(targetId)?.scrollIntoView({ behavior: 'auto', block: 'start' })
  })
}

function navigateTo(targetPath: string): void {
  let targetUrl: URL
  try {
    targetUrl = new URL(targetPath, window.location.origin)
  } catch {
    targetUrl = new URL('/', window.location.origin)
  }
  if (targetUrl.origin !== window.location.origin) {
    targetUrl = new URL('/', window.location.origin)
  }
  const nextPathWithHash = `${targetUrl.pathname}${targetUrl.search}${targetUrl.hash}`
  const currentPathWithHash = `${window.location.pathname}${window.location.search}${window.location.hash}`
  if (currentPathWithHash !== nextPathWithHash) {
    window.history.pushState(null, '', nextPathWithHash)
  }
  mountCurrentRoute()
  if (targetUrl.hash) {
    scrollToCurrentHash()
    return
  }
  if (resolveAppRoute(window.location.pathname).page !== 'landing') {
    window.scrollTo({ top: 0, behavior: 'auto' })
  }
}

function mountSessionCheckingState(container: HTMLElement): void {
  const wrap = el('div')
  wrap.className = 'vf-auth-gate-wrap'
  const card = el('section')
  card.className = 'vf-auth-gate-card'
  card.append(
    el('h1', 'Checking your workspace session…'),
    el('p', 'Verifying your isolated tenant session with Veriforge.'),
  )
  container.replaceChildren(wrap)
  wrap.append(card)
}

async function handleSignOut(): Promise<void> {
  try {
    await logoutAccount()
  } catch {
    setCachedAuthUser(null, true)
  }
  showToast('Signed out of your personal workspace.', 'neutral')
  navigateTo('/login')
}

function isProtectedPathname(pathname: string): boolean {
  const route = resolveAppRoute(pathname)
  return (
    route.page === 'dashboard' ||
    route.page === 'triage' ||
    route.page === 'automations' ||
    route.page === 'slack' ||
    route.page === 'analytics' ||
    route.page === 'verify' ||
    route.page === 'secure' ||
    route.page === 'secure-attack-surface' ||
    route.page === 'secure-supply-chain' ||
    route.page === 'workspace' ||
    route.page === 'missed-findings' ||
    route.page === 'scopes' ||
    route.page === 'settings' ||
    route.page === 'settings-billing'
  )
}

function loadShellRouteModule(
  route: ShellRoute,
  container: HTMLElement,
): Promise<() => AsyncRouteCleanup> {
  switch (route.page) {
    case 'review':
      return Promise.all([import('./styles/open-review.css'), import('./open-review')]).then(
        ([, mod]) => () => mod.mountOpenReviewPage(container, { onNavigate: navigateTo }),
      )
    case 'verify':
      return import('./workspace').then(
        (mod) => () => mod.mountWorkspacePage(container, { focus: 'verify', onNavigate: navigateTo }),
      )
    case 'secure':
      return import('./workspace').then(
        (mod) => () => mod.mountWorkspacePage(container, { focus: 'secure', onNavigate: navigateTo }),
      )
    case 'workspace':
      return import('./workspace').then(
        (mod) => () => mod.mountWorkspacePage(container, { focus: 'all', onNavigate: navigateTo }),
      )
    case 'secure-attack-surface':
      return Promise.all([
        import('./styles/security-intel.css'),
        import('./security-intel-page'),
      ]).then(([, mod]) => () => mod.mountAttackSurfacePage(container, { onNavigate: navigateTo }))
    case 'secure-supply-chain':
      return Promise.all([
        import('./styles/security-intel.css'),
        import('./security-intel-page'),
      ]).then(([, mod]) => () => mod.mountSupplyChainPage(container, { onNavigate: navigateTo }))
    case 'missed-findings':
      return Promise.all([
        import('./styles/missed-findings.css'),
        import('./missed-findings'),
      ]).then(([, mod]) => () => {
        const cleanup: unknown = mod.mountMissedFindingsPage(container)
        return typeof cleanup === 'function' ? (cleanup as () => void) : undefined
      })
    case 'scopes':
      return Promise.all([import('./styles/scopes.css'), import('./scopes-page')]).then(
        ([, mod]) => () => mod.mountScopesPage(container, { onNavigate: navigateTo }),
      )
    case 'settings':
      return Promise.all([import('./styles/settings.css'), import('./settings-page')]).then(
        ([, mod]) => () =>
          mod.mountSettingsPage(container, {
            onNavigate: navigateTo,
            onAccountDeleted: () => {
              showToast('Your account and isolated workspace have been permanently deleted.', 'neutral')
              navigateTo('/')
            },
          }),
      )
    case 'settings-billing':
      return Promise.all([import('./styles/billing.css'), import('./billing-page')]).then(
        ([, mod]) => () => mod.mountBillingPage(container, { onNavigate: navigateTo }),
      )
    case 'triage':
      return Promise.all([import('./styles/triage.css'), import('./triage-page')]).then(
        ([, mod]) => () => mod.mountTriagePage(container, { onNavigate: navigateTo }),
      )
    case 'automations':
      return Promise.all([
        import('./styles/automations.css'),
        import('./automations-page'),
      ]).then(([, mod]) => () => mod.mountAutomationsPage(container, { onNavigate: navigateTo }))
    case 'slack':
      return Promise.all([import('./styles/slack.css'), import('./slack-page')]).then(
        ([, mod]) => () => mod.mountSlackPage(container, { onNavigate: navigateTo }),
      )
    case 'analytics':
      return Promise.all([import('./styles/analytics.css'), import('./analytics-page')]).then(
        ([, mod]) => () => mod.mountAnalyticsPage(container, { onNavigate: navigateTo }),
      )
    case 'dashboard':
      return import('./user-dashboard').then(
        (mod) => () =>
          mod.mountUserDashboardPage(container, {
            onNavigate: navigateTo,
            onUnauthorized: () => {
              setCachedAuthUser(null, true)
              mountCurrentRoute()
            },
          }),
      )
    default:
      return Promise.resolve(() => undefined)
  }
}

function mountCurrentRoute(): void {
  const currentTarget = `${window.location.pathname}${window.location.search}${window.location.hash}`
  const route = resolveAppRoute(window.location.pathname)

  if (route.page === 'landing' && activeLandingUpdater) {
    activeLandingUpdater(route)
    return
  }

  if (route.page === 'login' || route.page === 'signup') {
    if (isAuthBootstrapped() && getCachedAuthUser()) {
      const nextParam = new URLSearchParams(window.location.search).get('next')
      navigateTo(sanitizeNextPath(nextParam, '/dashboard'))
      return
    }
  }

  activeLandingUpdater = undefined
  const { token } = routeLoader.beginNavigation()

  if (route.page === 'landing') {
    void routeLoader.loadInto(token, {
      container: root,
      label: 'Veriforge',
      fullPage: true,
      load: () =>
        import('./landing').then((mod) => () => {
          const cleanup = mod.mountLandingPage(root, route, {
            onNavigate: navigateTo,
            onRegisterRouteUpdater: (updater) => {
              if (routeLoader.currentToken() === token) {
                activeLandingUpdater = updater
              }
            },
          })
          return () => {
            activeLandingUpdater = undefined
            cleanup()
          }
        }),
      onMounted: scrollToCurrentHash,
    })
    return
  }

  if (route.page === 'pricing') {
    void routeLoader.loadInto(token, {
      container: root,
      label: 'Pricing',
      fullPage: true,
      load: () =>
        import('./pricing-page').then((mod) => () => mod.mountPricingPage(root, { onNavigate: navigateTo })),
      onMounted: scrollToCurrentHash,
    })
    return
  }

  if (route.page === 'eval') {
    void routeLoader.loadInto(token, {
      container: root,
      label: 'Eval Benchmarks',
      fullPage: true,
      load: () =>
        Promise.all([import('./styles/eval.css'), import('./eval-page')]).then(
          ([, mod]) => () => mod.mountEvalPage(root, { onNavigate: navigateTo }),
        ),
      onMounted: scrollToCurrentHash,
    })
    return
  }

  if (route.page === 'docs') {
    void routeLoader.loadInto(token, {
      container: root,
      label: 'Documentation',
      fullPage: true,
      load: () =>
        Promise.all([import('./styles/docs.css'), import('./docs-page')]).then(
          ([, mod]) => () =>
            mod.mountDocsPage(root, {
              sectionId: route.sectionId,
              onNavigate: navigateTo,
            }),
        ),
      onMounted: scrollToCurrentHash,
    })
    return
  }

  if (route.page === 'login' || route.page === 'signup') {
    const authMode = route.page
    void routeLoader.loadInto(token, {
      container: root,
      label: authMode === 'login' ? 'Sign In' : 'Sign Up',
      fullPage: true,
      load: () =>
        import('./auth-page').then((mod) => () =>
          mod.mountAuthPage(root, {
            mode: authMode,
            onNavigate: navigateTo,
            onAuthenticated: (user, nextPath) => {
              showToast(`Welcome, ${user.display_name || user.email}!`, 'ok')
              navigateTo(nextPath)
            },
          }),
        ),
      onMounted: scrollToCurrentHash,
    })
    return
  }

  if (route.page === 'forgot-password' || route.page === 'reset-password') {
    const recoveryPage = route.page
    let scrubbedResetToken: string | undefined
    if (recoveryPage === 'reset-password' && window.location.search) {
      const resetParams = new URLSearchParams(window.location.search)
      if (resetParams.has('token')) {
        scrubbedResetToken = (resetParams.get('token') ?? '').trim()
        resetParams.delete('token')
        const remaining = resetParams.toString()
        const cleanedUrl = `${window.location.pathname}${remaining ? `?${remaining}` : ''}${window.location.hash}`
        try {
          window.history.replaceState(null, '', cleanedUrl)
        } catch {
          // Ignore SecurityError in restricted history environments.
        }
      }
    }
    void routeLoader.loadInto(token, {
      container: root,
      label: recoveryPage === 'forgot-password' ? 'Reset Password' : 'Choose New Password',
      fullPage: true,
      load: () =>
        import('./auth-page').then((mod) => () =>
          recoveryPage === 'forgot-password'
            ? mod.mountForgotPasswordPage(root, { onNavigate: navigateTo })
            : mod.mountResetPasswordPage(root, {
                initialToken: scrubbedResetToken,
                onNavigate: navigateTo,
              }),
        ),
      onMounted: scrollToCurrentHash,
    })
    return
  }

  const routeMeta = pageMetaForRoute(route)
  const requiresAuth = route.page !== 'review'

  const shellCleanup = mountAppShell(root, {
    route,
    onNavigate: navigateTo,
    onSignOut: handleSignOut,
    mountContent: (container) => {
      if (requiresAuth && !isAuthBootstrapped()) {
        mountSessionCheckingState(container)
        return undefined
      }
      if (requiresAuth && !getCachedAuthUser()) {
        void routeLoader.loadInto(token, {
          container,
          label: routeMeta.title,
          load: () =>
            import('./auth-page').then((mod) => () =>
              mod.mountAuthGate(container, {
                targetPath: currentTarget,
                routeTitle: routeMeta.title,
                onNavigate: navigateTo,
              }),
            ),
        })
        return undefined
      }
      void routeLoader.loadInto(token, {
        container,
        label: routeMeta.title,
        load: () => loadShellRouteModule(route, container),
        onMounted: scrollToCurrentHash,
      })
      return undefined
    },
  })
  routeLoader.registerCleanup(token, shellCleanup)
}

installAppShellStyles()
window.addEventListener('popstate', () => {
  mountCurrentRoute()
})
mountCurrentRoute()

void fetchAuthMe()
  .catch(() => {
    setCachedAuthUser(null, true)
    return { authenticated: false, user: null }
  })
  .then(() => {
    const pathname = window.location.pathname
    const route = resolveAppRoute(pathname)
    if (
      isProtectedPathname(pathname) ||
      ((route.page === 'login' || route.page === 'signup') && getCachedAuthUser())
    ) {
      mountCurrentRoute()
    }
  })
