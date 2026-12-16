import { GITHUB_APP_INSTALL_URL } from './app-shell'
import { GITHUB_REPO_URL, INSTALL_COMMANDS, PRICING_FACTS } from './landing'

export type HealthCheckState =
  | Readonly<{ kind: 'checking' }>
  | Readonly<{ kind: 'ok'; service: string; checkedAt: string }>
  | Readonly<{ kind: 'error'; message: string; checkedAt: string }>

export type CapabilityRow = Readonly<{
  feature: string
  status: 'live' | 'auth-required' | 'unavailable'
  statusLabel: string
  backing: string
}>

export const CAPABILITY_MATRIX: readonly CapabilityRow[] = [
  {
    feature: 'Public GitHub PR & unified diff review',
    status: 'live',
    statusLabel: 'Live',
    backing: 'POST /v1/open/reviews + citation verification (30 reviews/hr/IP default)',
  },
  {
    feature: 'GitHub App automated PR comments',
    status: 'live',
    statusLabel: 'Live',
    backing: 'veriforge-code-review webhook (POST /v1/webhooks/github-app, 20 reviews/hr/installation)',
  },
  {
    feature: 'Coding Agent turns (plan, edits, diff preview)',
    status: 'live',
    statusLabel: 'Live',
    backing: 'POST /v1/open/coding/turns with browser-memory apply/discard',
  },
  {
    feature: 'Isolated E2B cloud sandbox execution',
    status: 'live',
    statusLabel: 'Live',
    backing: 'POST /v1/open/coding/run (Python .py and Node .js/.mjs, 10s timeout, no internet)',
  },
  {
    feature: 'OSV dependency check & runtime security scan',
    status: 'live',
    statusLabel: 'Live',
    backing: 'Client-side manifest parser + api.osv.dev queries + 9 deterministic runtime rules',
  },
  {
    feature: 'CLI, TypeScript SDK & stdio MCP server',
    status: 'live',
    statusLabel: 'Live',
    backing: '@sieralabsveriforge/cli, @sieralabsveriforge/sdk, @sieralabsveriforge/mcp (v0.1.0)',
  },
  {
    feature: 'Missed-findings comparison & Bug Bank adjudication',
    status: 'auth-required',
    statusLabel: 'Operator token',
    backing: 'GET /v1/missed-findings + POST adjudicate/export (owner/operator bearer token)',
  },
  {
    feature: 'User accounts, OAuth login, org billing, Slack bot',
    status: 'unavailable',
    statusLabel: 'Not available',
    backing: 'Veriforge open access is stateless today; self-host from GitHub for private deployments',
  },
] as const

export const HEALTH_PROBE_TIMEOUT_MS = 8_000

export async function probeServiceHealth(
  fetchImpl: typeof fetch = fetch,
  signal?: AbortSignal,
  timeoutMs = HEALTH_PROBE_TIMEOUT_MS,
): Promise<HealthCheckState> {
  const checkedAt = new Date().toISOString()
  const timeoutController = new AbortController()
  let timedOut = false
  const onParentAbort = (): void => timeoutController.abort()
  if (signal?.aborted) {
    return { kind: 'error', message: 'Health check cancelled.', checkedAt }
  }
  signal?.addEventListener('abort', onParentAbort, { once: true })
  const timer = globalThis.setTimeout(() => {
    timedOut = true
    timeoutController.abort()
  }, timeoutMs)

  try {
    const response = await fetchImpl('/healthz', {
      headers: { Accept: 'application/json' },
      signal: timeoutController.signal,
    })
    if (!response.ok) {
      return { kind: 'error', message: `Health endpoint returned HTTP ${response.status}.`, checkedAt }
    }
    let service = 'dashboard'
    try {
      const data = (await response.json()) as Record<string, unknown>
      if (typeof data?.service === 'string' && data.service.trim()) {
        service = data.service.trim()
      }
    } catch (parseError) {
      if (timeoutController.signal.aborted) {
        throw parseError
      }
      // Plain 200 OK is still healthy.
    }
    return { kind: 'ok', service, checkedAt }
  } catch (error) {
    if (timedOut) {
      return {
        kind: 'error',
        message: `Health probe timed out after ${Math.round(timeoutMs / 1000)}s.`,
        checkedAt,
      }
    }
    return {
      kind: 'error',
      message: error instanceof Error ? error.message : 'Unable to reach /healthz.',
      checkedAt,
    }
  } finally {
    globalThis.clearTimeout(timer)
    signal?.removeEventListener('abort', onParentAbort)
  }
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

function copyableCommandRow(label: string, command: string): HTMLElement {
  const wrap = el('div', undefined, 'vf-settings-cmd')
  const head = el('div', undefined, 'vf-settings-cmd-head')
  head.append(el('span', label, 'vf-settings-cmd-label'))

  const copyBtn = el('button', 'Copy', 'secondary-button vf-settings-copy-btn') as HTMLButtonElement
  copyBtn.type = 'button'
  copyBtn.setAttribute('aria-label', `Copy ${label} command`)
  copyBtn.addEventListener('click', () => {
    void (async () => {
      try {
        if (navigator.clipboard?.writeText) {
          await navigator.clipboard.writeText(command)
          copyBtn.textContent = 'Copied'
          window.setTimeout(() => {
            copyBtn.textContent = 'Copy'
          }, 1800)
          return
        }
      } catch {
        // Fallback below
      }
      copyBtn.textContent = 'Select text'
    })()
  })
  head.append(copyBtn)

  const pre = el('pre', command, 'vf-settings-pre')
  wrap.append(head, pre)
  return wrap
}

function formatCheckedTime(iso: string): string {
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return iso
  return new Intl.DateTimeFormat('en', { timeStyle: 'medium' }).format(parsed)
}

export function mountSettingsPage(root: HTMLElement): () => void {
  installSettingsStyle()

  const controller = new AbortController()
  const wrapper = el('div', undefined, 'shell vf-settings-page')

  const header = el('header', undefined, 'page-header')
  header.append(
    el('p', 'VERIFORGE / INTEGRATIONS & SETUP'),
    el('h1', 'Settings & Integrations'),
    el(
      'p',
      'Install the live GitHub App, connect CLI/SDK/MCP tools, check service health, and inspect what Veriforge supports today.',
    ),
  )

  const topGrid = el('div', undefined, 'vf-card-grid')

  // Card 1: GitHub App
  const ghCard = el('section', undefined, 'panel vf-settings-card')
  const ghTop = el('div', undefined, 'vf-settings-card-head')
  ghTop.append(el('h2', 'GitHub App (veriforge-code-review)'), el('span', 'Live', 'badge status-completed'))
  ghCard.append(
    ghTop,
    el(
      'p',
      'Automatically reviews opened, reopened, synchronized, and ready pull requests and posts a single idempotent review comment with verified citations.',
      'muted',
    ),
    el(
      'p',
      'Stateless webhook receiver at POST /v1/webhooks/github-app · limit 20 reviews/hour per installation · skips drafts and bot PRs.',
      'vf-settings-meta',
    ),
  )
  const ghActions = el('div', undefined, 'vf-settings-actions')
  const installLink = el('a', 'Install GitHub App', 'primary-button vf-settings-link-btn')
  installLink.href = GITHUB_APP_INSTALL_URL
  installLink.target = '_blank'
  installLink.rel = 'noopener noreferrer'
  const repoLink = el('a', 'Self-host docs on GitHub', 'secondary-button vf-settings-link-btn')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  ghActions.append(installLink, repoLink)
  ghCard.append(ghActions)

  // Card 2: Live Service Health & Limits
  const healthCard = el('section', undefined, 'panel vf-settings-card')
  const healthTop = el('div', undefined, 'vf-settings-card-head')
  const healthBadge = el('span', 'Checking…', 'badge status-queued')
  healthTop.append(el('h2', 'Service Health & Quotas'), healthBadge)

  const healthMessage = el('p', 'Probing GET /healthz on the current origin…', 'muted')
  const quotaList = el('ul', undefined, 'vf-settings-list')
  for (const line of [
    `Open access pricing: ${PRICING_FACTS.priceLabel} (${PRICING_FACTS.accessModel})`,
    `Open review rate limit: ${PRICING_FACTS.reviewsPerHourPerIp} requests/hour per IP`,
    `Max review input: ${PRICING_FACTS.maxFiles} files · ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars · up to ${PRICING_FACTS.maxChunks} chunks`,
  ]) {
    quotaList.append(el('li', line))
  }
  const healthActions = el('div', undefined, 'vf-settings-actions')
  const checkNowBtn = el('button', 'Re-check health', 'secondary-button') as HTMLButtonElement
  checkNowBtn.type = 'button'
  healthActions.append(checkNowBtn)
  healthCard.append(healthTop, healthMessage, quotaList, healthActions)

  topGrid.append(ghCard, healthCard)

  // Card 3: CLI / SDK / MCP
  const toolsPanel = el('section', undefined, 'panel')
  toolsPanel.append(
    el('h2', 'CLI, TypeScript SDK, MCP & Open API'),
    el(
      'p',
      'All @sieralabsveriforge/* packages (v0.1.0) point at https://veriforge.sieralabs.com by default and require no API key.',
      'muted',
    ),
  )
  const cmdGrid = el('div', undefined, 'vf-settings-cmd-grid')
  cmdGrid.append(
    copyableCommandRow('CLI (npx)', INSTALL_COMMANDS.cliNpx),
    copyableCommandRow('CLI (global)', INSTALL_COMMANDS.cliGlobal),
    copyableCommandRow('MCP Server (stdio)', INSTALL_COMMANDS.mcpNpx),
    copyableCommandRow('TypeScript SDK', INSTALL_COMMANDS.sdk),
  )
  toolsPanel.append(cmdGrid)

  // Card 4: Honest Capabilities Matrix
  const capPanel = el('section', undefined, 'panel')
  capPanel.append(
    el('h2', 'Live Capabilities & Scope'),
    el(
      'p',
      'Every screen in Veriforge maps directly to a real backend endpoint or browser engine. Unimplemented account/billing/Slack features are intentionally omitted.',
      'muted',
    ),
  )
  const tableWrap = el('div', undefined, 'table-scroll')
  const table = el('table')
  const thead = el('thead')
  const headRow = el('tr')
  for (const label of ['Capability', 'Status', 'Backing implementation']) {
    headRow.append(el('th', label))
  }
  thead.append(headRow)
  const tbody = el('tbody')
  for (const row of CAPABILITY_MATRIX) {
    const tr = el('tr')
    tr.append(el('td', row.feature))
    const statusTd = el('td')
    const badgeClass =
      row.status === 'live'
        ? 'badge status-completed'
        : row.status === 'auth-required'
          ? 'badge status-running'
          : 'badge severity-info'
    statusTd.append(el('span', row.statusLabel, badgeClass))
    tr.append(statusTd, el('td', row.backing))
    tbody.append(tr)
  }
  table.append(thead, tbody)
  tableWrap.append(table)
  capPanel.append(tableWrap)

  wrapper.append(header, topGrid, toolsPanel, capPanel)
  root.replaceChildren(wrapper)

  async function runHealthProbe(): Promise<void> {
    checkNowBtn.disabled = true
    healthBadge.className = 'badge status-queued'
    healthBadge.textContent = 'Checking…'
    const result = await probeServiceHealth(fetch, controller.signal)
    if (controller.signal.aborted) return
    checkNowBtn.disabled = false
    if (result.kind === 'ok') {
      healthBadge.className = 'badge status-completed'
      healthBadge.textContent = 'Healthy'
      healthMessage.textContent = `GET /healthz returned 200 OK (${result.service}) at ${formatCheckedTime(result.checkedAt)}.`
    } else if (result.kind === 'error') {
      healthBadge.className = 'badge status-failed'
      healthBadge.textContent = 'Unreachable'
      healthMessage.textContent = `${result.message} Checked at ${formatCheckedTime(result.checkedAt)}.`
    }
  }

  checkNowBtn.addEventListener('click', () => {
    void runHealthProbe()
  })

  void runHealthProbe()

  return () => {
    controller.abort()
  }
}

function installSettingsStyle(): void {
  if (document.querySelector('style[data-veriforge-settings]')) return
  const style = document.createElement('style')
  style.dataset.veriforgeSettings = ''
  style.textContent = `
.vf-settings-card { display: flex; flex-direction: column; gap: 10px; }
.vf-settings-card-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.vf-settings-card-head h2 { margin: 0; }
.vf-settings-meta { margin: 0; font-size: 0.8rem; color: var(--vf-text-secondary); line-height: 1.5; }
.vf-settings-actions { display: flex; flex-wrap: wrap; gap: 10px; margin-top: auto; padding-top: 6px; }
.vf-settings-link-btn { display: inline-flex; align-items: center; text-decoration: none; }
.vf-settings-list { margin: 4px 0 0; padding-left: 18px; color: var(--vf-text-secondary); font-size: 0.84rem; line-height: 1.6; }
.vf-settings-cmd-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 12px; margin-top: 14px; }
.vf-settings-cmd { border: 1px solid var(--vf-border); border-radius: 10px; padding: 12px; background: var(--vf-surface-muted); }
.vf-settings-cmd-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; }
.vf-settings-cmd-label { font-size: 0.78rem; font-weight: 700; color: var(--vf-text-secondary); }
.vf-settings-copy-btn { padding: 4px 10px !important; font-size: 0.74rem !important; }
.vf-settings-pre { margin: 0 !important; padding: 9px 11px !important; background: var(--vf-surface) !important; font-size: 0.78rem !important; }
.vf-settings-page .table-scroll { margin-top: 14px; }
.vf-settings-page table { min-width: 620px; width: 100%; border-collapse: collapse; }
.vf-settings-page th { text-align: left; font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.05em; padding: 10px 12px; }
.vf-settings-page td { padding: 12px; font-size: 0.84rem; vertical-align: top; }
`
  document.head.appendChild(style)
}
