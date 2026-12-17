import '@fontsource-variable/inter'
import '@fontsource-variable/jetbrains-mono'
import './styles/tokens.css'
import './styles/base.css'
import './styles/motion.css'
import './styles/components.css'
import './styles/shell.css'
import './styles/landing.css'
import './styles/public-chrome.css'
import './styles/pricing.css'
import './styles/eval.css'
import './styles/docs.css'
import './styles/open-review.css'
import './styles/workspace.css'
import './styles/missed-findings.css'
import './styles/settings.css'
import './styles/mockup.css'
import './styles/auth.css'
import './styles/triage.css'
import './styles/automations.css'
import './styles/slack.css'
import './styles/analytics.css'
import './styles/billing.css'
import './styles/security-intel.css'
import './styles/scopes.css'

import { AdapterError, createConfiguredAdapter, type Finding, type JobStatus, type ReviewJob } from './adapter'
import { mountAnalyticsPage } from './analytics-page'
import { installAppShellStyles, mountAppShell, pageMetaForRoute } from './app-shell'
import { mountAutomationsPage } from './automations-page'
import {
  fetchAuthMe,
  getCachedAuthUser,
  isAuthBootstrapped,
  logoutAccount,
  sanitizeNextPath,
  setCachedAuthUser,
} from './auth-client'
import { mountAuthGate, mountAuthPage } from './auth-page'
import { mountBillingPage } from './billing-page'
import { mountDocsPage } from './docs-page'
import { mountEvalPage } from './eval-page'
import { mountLandingPage, routeForPath, type LandingRoute } from './landing'
import { mountMissedFindingsPage } from './missed-findings'
import { matchMockupRoute, mountMockupView } from './mockup-views'
import { mountOpenReviewPage } from './open-review'
import { mountPricingPage } from './pricing-page'
import { mountScopesPage } from './scopes-page'
import { mountAttackSurfacePage, mountSupplyChainPage } from './security-intel-page'
import { mountSettingsPage } from './settings-page'
import { mountSlackPage } from './slack-page'
import { mountTriagePage } from './triage-page'
import { actionErrorMessage, clearActionError, restoreHorizontalScroll, retainActionError } from './ui-state'
import { showToast } from './toast'
import { mountUserDashboardPage } from './user-dashboard'
import { mountWorkspacePage } from './workspace'

type ConfiguredAdapter = ReturnType<typeof createConfiguredAdapter>
let configuredAdapter: ConfiguredAdapter | undefined
function operatorAdapter(): ConfiguredAdapter {
  configuredAdapter ??= createConfiguredAdapter()
  return configuredAdapter
}

const rootElement = document.querySelector<HTMLDivElement>('#app')
if (!rootElement) throw new Error('Dashboard root is missing')
const root: HTMLDivElement = rootElement

const severityOrder: readonly Finding['severity'][] = ['critical', 'high', 'medium', 'low', 'info']
const statusLabels: Record<JobStatus, string> = {
  queued: 'Queued',
  running: 'Running',
  retrying: 'Retrying',
  recovering: 'Recovering',
  completed: 'Completed',
  failed: 'Failed',
  cancelled: 'Cancelled',
}
const severityLabels: Record<Finding['severity'], string> = {
  critical: 'Critical',
  high: 'High',
  medium: 'Medium',
  low: 'Low',
  info: 'Info',
}

function el<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  if (text !== undefined) node.textContent = text
  return node
}
function safe(value: string | undefined, fallback = 'Redacted'): string {
  return value?.trim() ? value : fallback
}
function shortSha(value: string): string {
  return value.length > 12 ? `${value.slice(0, 7)}…${value.slice(-4)}` : value
}
function time(value?: string): string {
  if (!value) return 'Not reported'
  const date = new Date(value)
  return Number.isNaN(date.valueOf())
    ? 'Not reported'
    : new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(date)
}
function badge(text: string, className: string): HTMLSpanElement {
  const node = el('span', text)
  node.className = `badge ${className}`
  return node
}
function statusBadge(status: JobStatus): HTMLSpanElement {
  return badge(statusLabels[status], `status-${status}`)
}
function heading(eyebrow: string, title: string, copy: string): HTMLElement {
  const wrapper = el('div')
  wrapper.className = 'section-heading'
  const label = el('p', eyebrow)
  label.className = 'eyebrow'
  wrapper.append(label, el('h2', title), el('p', copy))
  return wrapper
}
function findingRow(finding: Finding): HTMLElement {
  const article = el('article')
  article.className = 'finding'
  const top = el('div')
  top.className = 'finding-header'
  const title = el('h3', safe(finding.title, 'Untitled finding'))
  const tags = el('div')
  tags.className = 'finding-tags'
  tags.append(badge(severityLabels[finding.severity], `severity-${finding.severity}`))
  if (finding.confidence) tags.append(badge(finding.confidence, 'confidence'))
  tags.append(badge(finding.validated ? 'Validated' : 'Not validated', finding.validated ? 'validated' : 'unvalidated'))
  top.append(title, tags)
  article.append(top)
  const location = el('p', finding.file ? `${safe(finding.file)}${finding.line ? `:${finding.line}` : ''}` : 'Location redacted')
  location.className = 'code-location'
  article.append(location)
  if (finding.evidence) {
    const evidence = el('p', safe(finding.evidence))
    evidence.className = 'evidence'
    article.append(evidence)
  }
  return article
}

function mountLiveOperatorQueue(container: HTMLElement, adapter: ConfiguredAdapter): () => void {
  let jobs: readonly ReviewJob[] = []
  let selectedId: string | undefined
  let preferredJobId: string | undefined
  const actionErrors = new Map<string, unknown>()
  let timer: number | undefined
  let loading = false
  let activeLoad: Promise<void> | undefined
  let activeLoadController: AbortController | undefined
  let queuedRefresh = false
  let unmounted = false
  const LOAD_TIMEOUT_MS = 10000

  function button(text: string, onClick: () => void, className = '', errorJobId?: string, disabled = false): HTMLButtonElement {
    const node = el('button', text)
    node.type = 'button'
    node.className = className
    node.disabled = disabled
    node.dataset.focusKey = text.toLowerCase().replace(/[^a-z]+/g, '-')
    node.addEventListener('click', () => {
      if (node.disabled) return
      void Promise.resolve().then(onClick).catch((error: unknown) => {
        if (unmounted) return
        if (!errorJobId) renderError(error)
        else if (retainActionError(actionErrors, errorJobId, error, selectedId)) renderError(error)
      })
    })
    return node
  }

  function actionPanel(job: ReviewJob, refresh: () => Promise<void>): HTMLElement {
    const panel = el('section')
    panel.className = 'panel action-panel'
    const actionError = actionErrors.get(job.job_id)
    const copy = el(
      'p',
      actionError
        ? `Action failed: ${actionErrorMessage(actionError)}`
        : job.error
          ? `${safe(job.error.code)}: ${safe(job.error.message)}`
          : 'Lifecycle actions are performed through the configured adapter.',
    )
    copy.className = 'muted'
    panel.append(copy)
    if (adapter.cancelJob && ['queued', 'running', 'retrying', 'recovering'].includes(job.status)) {
      const requested = Boolean(job.cancellation?.requested)
      panel.append(
        button(
          requested ? 'Cancellation requested' : 'Cancel job',
          async () => {
            if (adapter.cancelJob && !requested) {
              await adapter.cancelJob(job.job_id)
              clearActionError(actionErrors, job.job_id)
              await refresh()
            }
          },
          'secondary-button',
          job.job_id,
          requested,
        ),
      )
    }
    if (adapter.retryJob && ['failed', 'cancelled'].includes(job.status)) {
      panel.append(
        button(
          'Retry job',
          async () => {
            if (adapter.retryJob) {
              await adapter.retryJob(job.job_id)
              clearActionError(actionErrors, job.job_id)
              await refresh()
            }
          },
          'primary-button',
          job.job_id,
        ),
      )
    }
    return panel
  }

  function detail(job: ReviewJob, refresh: () => Promise<void>): HTMLElement {
    const wrap = el('div')
    wrap.className = 'shell detail-view'
    const back = button('← All jobs', () => {
      preferredJobId = job.job_id
      selectedId = undefined
      render()
    }, 'back-button')
    back.dataset.focusKey = 'back'
    wrap.append(back)
    const header = el('header')
    header.className = 'detail-header'
    const title = el('h1', `Review ${job.job_id}`)
    title.tabIndex = -1
    title.dataset.focusKey = 'detail-heading'
    header.append(
      el('p', 'REVIEW JOB'),
      title,
      el('p', `${safe(job.repository)} · ${job.pull_request ? `pull request #${job.pull_request}` : 'commit review'} · ${shortSha(job.commit_sha)}`),
      statusBadge(job.status),
    )
    wrap.append(header)
    const summary = el('section')
    summary.className = 'panel job-summary'
    ;[
      ['Mode', job.mode.toUpperCase()],
      ['Started', time(job.started_at)],
      ['Updated', time(job.updated_at)],
      ['Findings', String(job.findings.length)],
    ].forEach(([label, value]) => {
      const metric = el('div')
      metric.className = 'metric'
      metric.append(el('span', label), el('strong', value))
      summary.append(metric)
    })
    wrap.append(summary, actionPanel(job, refresh))
    const findings = el('section')
    findings.className = 'panel'
    findings.append(
      heading(
        'Analysis output',
        'Findings',
        job.findings.length
          ? 'Severity, confidence, and validation remain separate.'
          : `No findings have been returned for this ${(statusLabels[job.status] ?? job.status).toLowerCase()} job.`,
      ),
    )
    const findingList = el('div')
    findingList.className = 'finding-list'
    ;[...job.findings]
      .sort((a, b) => severityOrder.indexOf(a.severity) - severityOrder.indexOf(b.severity))
      .forEach((finding) => findingList.append(findingRow(finding)))
    findings.append(findingList)
    wrap.append(findings)

    const logs = el('section')
    logs.className = 'panel'
    logs.append(heading('Execution trail', 'Logs', 'Only logs returned by the adapter are displayed.'))
    const logList = el('div')
    logList.className = 'log-list'
    if (!job.logs.length) logList.append(el('p', 'No logs returned.'))
    job.logs.forEach((log) => {
      const row = el('p', `[${time(log.timestamp)}] ${log.level.toUpperCase()} ${log.message}`)
      row.className = `log-${log.level}`
      logList.append(row)
    })
    logs.append(logList)
    wrap.append(logs)

    const reproduction = el('section')
    reproduction.className = 'panel'
    reproduction.append(
      heading('Reproduction', 'Reproduce this finding', 'Commands are untrusted output from the review service; inspect before running.'),
    )
    if (job.reproduction?.status === 'available') {
      reproduction.append(
        el(
          'pre',
          [
            job.reproduction.command,
            job.reproduction.expected && `Expected: ${job.reproduction.expected}`,
            job.reproduction.observed && `Observed: ${job.reproduction.observed}`,
          ]
            .filter(Boolean)
            .join('\n'),
        ),
      )
    } else {
      reproduction.append(
        el(
          'p',
          job.reproduction?.status === 'failed'
            ? 'The service could not prepare reproduction steps.'
            : 'No reproduction steps are available yet.',
        ),
      )
    }
    wrap.append(reproduction)

    const provenance = el('section')
    provenance.className = 'panel'
    provenance.append(heading('Evidence trail', 'Provenance', 'Every signal is tied to a commit, tool, reviewer, and validation result.'))
    const tableScroll = el('div')
    tableScroll.className = 'table-scroll'
    tableScroll.tabIndex = 0
    tableScroll.dataset.focusKey = 'provenance-scroll'
    tableScroll.setAttribute('aria-label', 'Scrollable provenance table')
    const table = el('table')
    const head = el('tr')
    ;['Commit', 'Tool', 'Reviewer', 'Timestamp', 'Validation'].forEach((label) => head.append(el('th', label)))
    const thead = el('thead')
    thead.append(head)
    table.append(thead)
    const body = el('tbody')
    job.provenance.forEach((item) => {
      const row = el('tr')
      row.append(el('td', shortSha(safe(item.commit))), el('td', safe(item.tool)), el('td', safe(item.reviewer)), el('td', time(item.timestamp)))
      const validation = el('td')
      validation.append(badge(item.validation, `validation-${item.validation}`))
      row.append(validation)
      body.append(row)
    })
    table.append(body)
    tableScroll.append(table)
    provenance.append(tableScroll)
    wrap.append(provenance)
    return wrap
  }

  function listView(): HTMLElement {
    const wrap = el('div')
    wrap.className = 'shell'
    const header = el('header')
    header.className = 'page-header'
    header.append(
      el('p', 'VERIFORGE / OPERATOR REVIEW QUEUE'),
      el('h1', 'Live review queue'),
      el('p', 'Track active and completed review jobs returned by the configured platform adapter.'),
    )
    const stats = el('div')
    stats.className = 'stats'
    ;[
      ['Active jobs', String(jobs.filter((job) => ['running', 'queued', 'retrying', 'recovering'].includes(job.status)).length)],
      ['Total findings', String(jobs.reduce((total, job) => total + job.findings.length, 0))],
      ['Validated', String(jobs.flatMap((job) => job.findings).filter((finding) => finding.validated).length)],
    ].forEach(([label, value]) => {
      const stat = el('div')
      stat.className = 'stat'
      stat.append(el('strong', value), el('span', label))
      stats.append(stat)
    })
    wrap.append(header, stats)
    const section = el('section')
    section.append(heading('Job lifecycle', 'Review queue', 'Live adapter connected; active jobs refresh automatically.'))
    const grid = el('div')
    grid.className = 'job-grid'
    jobs.forEach((job) => {
      const card = el('button')
      card.type = 'button'
      card.className = 'job-card'
      card.dataset.jobId = job.job_id
      const kicker = el('span', `${statusLabels[job.status]} · ${job.mode.toUpperCase()}`)
      kicker.className = 'job-card-kicker'
      const title = el('span', `Review ${job.job_id}`)
      title.className = 'job-card-title'
      const repo = el('span', `${safe(job.repository)} · ${job.pull_request ? `PR #${job.pull_request}` : 'commit review'}`)
      repo.className = 'job-card-repo'
      const meta = el('span', `${shortSha(job.commit_sha)} · ${time(job.updated_at)}`)
      meta.className = 'job-card-meta'
      card.append(kicker, title, repo, meta)
      card.addEventListener('click', () => {
        selectedId = job.job_id
        render()
      })
      grid.append(card)
    })
    section.append(grid)
    wrap.append(section)
    return wrap
  }

  function stateCard(title: string, copy: string, action?: HTMLButtonElement): HTMLElement {
    const wrap = el('div')
    wrap.className = 'shell centered-state'
    const panel = el('section')
    panel.className = 'state-card'
    panel.append(el('p', 'DASHBOARD STATUS'), el('h1', title), el('p', copy))
    if (action) panel.append(action)
    wrap.append(panel)
    return wrap
  }

  function renderLoading(): void {
    container.replaceChildren(stateCard('Loading review jobs…', 'The configured adapter is requesting the latest lifecycle state.'))
  }

  function renderError(error: unknown): void {
    const adapterError = error instanceof AdapterError ? error : undefined
    const title =
      adapterError?.code === 'auth_required'
        ? 'Sign-in required'
        : adapterError?.code === 'forbidden'
          ? 'Access denied'
          : 'Jobs could not be loaded'
    const copy = adapterError?.message ?? 'The adapter did not return a response. No review data was fabricated.'
    container.replaceChildren(stateCard(title, copy, button('Try again', () => void load(), 'primary-button')))
  }

  function render(): void {
    if (unmounted) return
    const active = document.activeElement instanceof HTMLElement ? document.activeElement : undefined
    const focusJobId = active?.dataset.jobId
    const focusKey = active?.dataset.focusKey
    const previousTableScroll = container.querySelector<HTMLElement>('.table-scroll')?.scrollLeft
    const preserveScroll = loading
    if (selectedId) {
      const job = jobs.find((item) => item.job_id === selectedId)
      if (job) {
        container.replaceChildren(detail(job, load))
        queueMicrotask(() => {
          const target = focusKey
            ? container.querySelector<HTMLElement>(`[data-focus-key="${CSS.escape(focusKey)}"]`)
            : container.querySelector<HTMLElement>('[data-focus-key="detail-heading"]')
          target?.focus(preserveScroll ? { preventScroll: true } : undefined)
          restoreHorizontalScroll(previousTableScroll, container.querySelector<HTMLElement>('.table-scroll') ?? undefined)
        })
        return
      }
    }
    if (!jobs.length) {
      container.replaceChildren(
        stateCard(
          'Your review queue is clear',
          'When a review job is submitted through the platform adapter, its lifecycle and evidence will appear here.',
        ),
      )
      return
    }
    container.replaceChildren(listView())
    queueMicrotask(() => {
      const restoreJobId = focusJobId ?? preferredJobId
      if (restoreJobId) {
        Array.from(container.querySelectorAll<HTMLElement>('[data-job-id]'))
          .find((node) => node.dataset.jobId === restoreJobId)
          ?.focus(preserveScroll ? { preventScroll: true } : undefined)
      }
      preferredJobId = undefined
    })
  }

  function load(): Promise<void> {
    if (unmounted) return Promise.resolve()
    if (activeLoad) {
      queuedRefresh = true
      return activeLoad.then(() => {
        if (!queuedRefresh || unmounted) return
        queuedRefresh = false
        return load()
      })
    }
    activeLoad = (async () => {
      loading = true
      const controller = new AbortController()
      activeLoadController = controller
      const timeout = window.setTimeout(() => controller.abort(), LOAD_TIMEOUT_MS)
      if (!jobs.length) renderLoading()
      try {
        const loaded = await adapter.listJobs(controller.signal)
        if (unmounted) return
        jobs = loaded
        render()
        if (adapter.refreshMs && !timer) {
          timer = window.setInterval(() => void load(), adapter.refreshMs)
        }
      } catch (error) {
        if (!unmounted) renderError(error)
      } finally {
        window.clearTimeout(timeout)
        if (activeLoadController === controller) activeLoadController = undefined
        loading = false
        activeLoad = undefined
      }
    })()
    return activeLoad
  }

  void load()

  return () => {
    unmounted = true
    activeLoadController?.abort()
    activeLoadController = undefined
    if (timer !== undefined) {
      window.clearInterval(timer)
      timer = undefined
    }
  }
}

let activeCleanup: (() => void) | undefined
let activeLandingUpdater: ((nextRoute: LandingRoute) => void) | undefined

function navigateTo(targetPath: string): void {
  const targetUrl = new URL(targetPath, window.location.origin)
  const nextPathWithHash = `${targetUrl.pathname}${targetUrl.search}${targetUrl.hash}`
  const currentPathWithHash = `${window.location.pathname}${window.location.search}${window.location.hash}`
  if (currentPathWithHash !== nextPathWithHash) {
    window.history.pushState(null, '', nextPathWithHash)
  }
  mountCurrentRoute()
  if (targetUrl.hash) {
    const targetId = targetUrl.hash.slice(1)
    queueMicrotask(() => {
      document.getElementById(targetId)?.scrollIntoView({ behavior: 'auto', block: 'start' })
    })
    return
  }
  if (matchMockupRoute(window.location.pathname) || routeForPath(window.location.pathname).page !== 'landing') {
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
  if (matchMockupRoute(pathname)) return true
  const route = routeForPath(pathname)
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

function mountCurrentRoute(): void {
  const currentTarget = `${window.location.pathname}${window.location.search}${window.location.hash}`
  const mockupPage = matchMockupRoute(window.location.pathname)
  if (mockupPage) {
    if (activeCleanup) {
      activeCleanup()
      activeCleanup = undefined
    }
    activeLandingUpdater = undefined
    const mockupRoute = { page: mockupPage, mockup: true } as const
    const meta = pageMetaForRoute(mockupRoute)
    activeCleanup = mountAppShell(root, {
      route: mockupRoute,
      onNavigate: navigateTo,
      onSignOut: handleSignOut,
      mountContent: (container) => {
        if (!isAuthBootstrapped()) {
          mountSessionCheckingState(container)
          return undefined
        }
        if (!getCachedAuthUser()) {
          return mountAuthGate(container, {
            targetPath: currentTarget,
            routeTitle: meta.title,
            onNavigate: navigateTo,
          })
        }
        return mountMockupView(container, mockupPage, navigateTo)
      },
    })
    return
  }

  const route = routeForPath(window.location.pathname)
  if (route.page === 'landing' && activeLandingUpdater) {
    activeLandingUpdater(route)
    return
  }

  if (activeCleanup) {
    activeCleanup()
    activeCleanup = undefined
  }
  activeLandingUpdater = undefined

  if (route.page === 'landing') {
    activeCleanup = mountLandingPage(root, route, {
      onNavigate: navigateTo,
      onRegisterRouteUpdater: (updater) => {
        activeLandingUpdater = updater
      },
    })
    return
  }

  if (route.page === 'pricing') {
    activeCleanup = mountPricingPage(root, {
      onNavigate: navigateTo,
    })
    return
  }

  if (route.page === 'eval') {
    activeCleanup = mountEvalPage(root, {
      onNavigate: navigateTo,
    })
    return
  }

  if (route.page === 'docs') {
    activeCleanup = mountDocsPage(root, {
      sectionId: route.sectionId,
      onNavigate: navigateTo,
    })
    return
  }

  if (route.page === 'login' || route.page === 'signup') {
    if (isAuthBootstrapped() && getCachedAuthUser()) {
      const nextParam = new URLSearchParams(window.location.search).get('next')
      navigateTo(sanitizeNextPath(nextParam, '/dashboard'))
      return
    }
    activeCleanup = mountAuthPage(root, {
      mode: route.page,
      onNavigate: navigateTo,
      onAuthenticated: (user, nextPath) => {
        showToast(`Welcome, ${user.display_name || user.email}!`, 'ok')
        navigateTo(nextPath)
      },
    })
    return
  }

  const routeMeta = pageMetaForRoute(route)
  const requiresAuth = route.page !== 'review'

  activeCleanup = mountAppShell(root, {
    route,
    onNavigate: navigateTo,
    onSignOut: handleSignOut,
    mountContent: (container) => {
      if (requiresAuth && !isAuthBootstrapped()) {
        mountSessionCheckingState(container)
        return undefined
      }
      if (requiresAuth && !getCachedAuthUser()) {
        return mountAuthGate(container, {
          targetPath: currentTarget,
          routeTitle: routeMeta.title,
          onNavigate: navigateTo,
        })
      }
      if (route.page === 'review') {
        return mountOpenReviewPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'verify') {
        return mountWorkspacePage(container, { focus: 'verify', onNavigate: navigateTo })
      }
      if (route.page === 'secure') {
        return mountWorkspacePage(container, { focus: 'secure', onNavigate: navigateTo })
      }
      if (route.page === 'secure-attack-surface') {
        return mountAttackSurfacePage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'secure-supply-chain') {
        return mountSupplyChainPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'workspace') {
        return mountWorkspacePage(container, { focus: 'all', onNavigate: navigateTo })
      }
      if (route.page === 'missed-findings') {
        const cleanup: unknown = mountMissedFindingsPage(container)
        return typeof cleanup === 'function' ? (cleanup as () => void) : undefined
      }
      if (route.page === 'scopes') {
        return mountScopesPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'settings') {
        return mountSettingsPage(container)
      }
      if (route.page === 'settings-billing') {
        return mountBillingPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'triage') {
        return mountTriagePage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'automations') {
        return mountAutomationsPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'slack') {
        return mountSlackPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'analytics') {
        return mountAnalyticsPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'dashboard') {
        return mountUserDashboardPage(container, {
          onNavigate: navigateTo,
          onUnauthorized: () => {
            setCachedAuthUser(null, true)
            mountCurrentRoute()
          },
        })
      }
      return undefined
    },
  })
}

// Keep unused operator helper references cleanly typed if adapter is enabled in future.
void operatorAdapter
void mountLiveOperatorQueue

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
    const route = routeForPath(pathname)
    if (
      isProtectedPathname(pathname) ||
      ((route.page === 'login' || route.page === 'signup') && getCachedAuthUser())
    ) {
      mountCurrentRoute()
    }
  })
