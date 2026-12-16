import { AdapterError, createConfiguredAdapter, type Finding, type JobStatus, type ReviewJob } from './adapter'
import { installAppShellStyles, mountAppShell } from './app-shell'
import { mountLandingPage, routeForPath, type LandingRoute } from './landing'
import { mountMissedFindingsPage } from './missed-findings'
import { mountOpenReviewPage } from './open-review'
import { mountSettingsPage } from './settings-page'
import { actionErrorMessage, clearActionError, restoreHorizontalScroll, retainActionError } from './ui-state'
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
      card.append(
        el('div', `${statusLabels[job.status]} · ${job.mode.toUpperCase()}`),
        el('h3', `Review ${job.job_id}`),
        el('p', `${safe(job.repository)} · ${job.pull_request ? `PR #${job.pull_request}` : 'commit review'}`),
        el('footer', `${shortSha(job.commit_sha)} · ${time(job.updated_at)}`),
      )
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
  if (window.location.pathname !== targetPath || window.location.hash !== '') {
    window.history.pushState(null, '', targetPath)
  }
  mountCurrentRoute()
  if (routeForPath(window.location.pathname).page !== 'landing') {
    window.scrollTo({ top: 0, behavior: 'auto' })
  }
}

function mountCurrentRoute(): void {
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

  activeCleanup = mountAppShell(root, {
    route,
    onNavigate: navigateTo,
    mountContent: (container) => {
      if (route.page === 'review') {
        return mountOpenReviewPage(container, { onNavigate: navigateTo })
      }
      if (route.page === 'verify') {
        return mountWorkspacePage(container, { focus: 'verify', onNavigate: navigateTo })
      }
      if (route.page === 'secure') {
        return mountWorkspacePage(container, { focus: 'secure', onNavigate: navigateTo })
      }
      if (route.page === 'workspace') {
        return mountWorkspacePage(container, { focus: 'all', onNavigate: navigateTo })
      }
      if (route.page === 'missed-findings') {
        mountMissedFindingsPage(container)
        return
      }
      if (route.page === 'settings') {
        return mountSettingsPage(container)
      }
      if (route.page === 'dashboard') {
        const adapter = operatorAdapter()
        if (adapter.source === 'http') {
          return mountLiveOperatorQueue(container, adapter)
        }
        return mountOpenReviewPage(container, {
          onNavigate: navigateTo,
          notice:
            'No live operator job-list adapter is configured for this deployment. Showing real public PR review & session triage instead of demo fixtures.',
        })
      }
      return undefined
    },
  })
}

installAppShellStyles()
installBaseLegacyLayoutStyles()
window.addEventListener('popstate', () => {
  mountCurrentRoute()
})
mountCurrentRoute()

function installBaseLegacyLayoutStyles(): void {
  if (document.getElementById('vf-base-layout-style')) return
  const style = document.createElement('style')
  style.id = 'vf-base-layout-style'
  style.textContent = `.section-heading{margin-bottom:16px}.section-heading .eyebrow{color:var(--vf-accent-hover,#0f766e);letter-spacing:.08em;font-size:.7rem;font-weight:700;text-transform:uppercase;margin:0 0 4px}.job-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:14px}.job-card{text-align:left;border-radius:12px;padding:18px;cursor:pointer}.job-card>div{font-size:.7rem;text-transform:uppercase;letter-spacing:.08em;font-weight:700}.job-card h3{font-size:1.05rem;margin:16px 0 6px}.job-card p,.job-card footer{font-size:.8rem;margin:0}.job-card footer{margin-top:16px}.job-summary{display:grid;grid-template-columns:repeat(4,1fr);gap:16px}.metric span{display:block;color:var(--vf-text-muted,#64748b);text-transform:uppercase;font-size:.68rem;font-weight:700}.metric strong{display:block;margin-top:6px;font-size:.98rem}.finding-list,.log-list{display:grid;gap:10px}.finding-header{display:flex;justify-content:space-between;align-items:flex-start;gap:12px}.finding h3{margin:0;line-height:1.45}.finding-tags{display:flex;flex-wrap:wrap;justify-content:flex-end;gap:6px}.log-list{font:.78rem var(--vf-font-mono,ui-monospace,monospace)}.log-error{color:var(--vf-danger-text,#b91c1c)}.log-warn{color:var(--vf-warn-text,#b45309)}.table-scroll{overflow-x:auto}.panel table{border-collapse:collapse;width:100%;min-width:620px}.panel th{text-align:left;font-size:.68rem;text-transform:uppercase}.panel td,.panel th{padding:11px 10px}.panel td{font-size:.82rem}.centered-state{min-height:55vh;display:grid;place-items:center}.state-card{max-width:540px;padding:32px;border-radius:14px}.state-card h1{margin:0 0 10px}.back-button{background:none;border:0;padding:0;cursor:pointer;margin-bottom:24px;font-size:.88rem}.detail-header{position:relative}.detail-header>.badge{position:absolute;right:0;top:0}@media(max-width:650px){.job-summary{grid-template-columns:1fr 1fr}.detail-header>.badge{position:static;margin-top:14px}.finding-header{align-items:flex-start;flex-direction:column}.finding-tags{justify-content:flex-start}}`
  document.head.appendChild(style)
}
