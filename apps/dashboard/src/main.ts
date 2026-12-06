type JobStatus = 'queued' | 'running' | 'completed' | 'failed'
type Severity = 'critical' | 'high' | 'medium' | 'low' | 'info'
type Confidence = 'confirmed' | 'likely' | 'uncertain'

type Finding = Readonly<{
  severity: Severity
  confidence: Confidence
  title: string
  file?: string
  line?: number
  evidence?: string
  validated: boolean
}>

type Provenance = Readonly<{
  commit: string
  tool: string
  reviewer: string
  timestamp: string
  validation: 'passed' | 'pending' | 'failed'
}>

type ReviewJob = Readonly<{
  job_id: string
  repository: string
  pull_request?: number
  commit_sha: string
  mode: 'review' | 'security' | 'qa'
  status: JobStatus
  started_at: string
  updated_at: string
  findings: readonly Finding[]
  provenance: readonly Provenance[]
}>

/**
 * The dashboard consumes this narrow adapter instead of inventing a transport
 * endpoint. Replace it with the platform client when that contract is wired.
 */
type ReviewJobAdapter = Readonly<{
  listJobs: () => Promise<readonly ReviewJob[]>
}>

const demoJobs: readonly ReviewJob[] = [
  {
    job_id: 'rvw_8f31d2', repository: 'sieralabs/veriforge', pull_request: 14,
    commit_sha: 'cf32a67b91d4', mode: 'review', status: 'completed',
    started_at: '2026-12-06T14:42:00Z', updated_at: '2026-12-06T14:45:18Z',
    findings: [
      { severity: 'high', confidence: 'confirmed', title: 'Request body limit is not surfaced in the client boundary', file: 'services/platform-go/internal/http/handler.go', line: 118, evidence: 'Response body omitted from the review payload', validated: true },
      { severity: 'medium', confidence: 'likely', title: 'Retry path could duplicate a queued review', file: 'services/platform-go/internal/review/queue.go', line: 76, evidence: 'Idempotency key is not visible in the current contract', validated: true },
      { severity: 'info', confidence: 'confirmed', title: 'Contract validation covers trailing JSON whitespace', file: 'services/platform-go/internal/http/handler_test.go', line: 204, validated: true },
    ],
    provenance: [
      { commit: 'cf32a67b91d4', tool: 'Veriforge review engine', reviewer: 'AI analysis', timestamp: '2026-12-06T14:44:31Z', validation: 'passed' },
      { commit: 'cf32a67b91d4', tool: 'Security Rust gateway', reviewer: 'Policy validator', timestamp: '2026-12-06T14:45:18Z', validation: 'passed' },
    ],
  },
  {
    job_id: 'sec_2c10a9', repository: 'sieralabs/veriforge', commit_sha: '491480a4c2de', mode: 'security', status: 'running',
    started_at: '2026-12-06T14:51:00Z', updated_at: '2026-12-06T14:52:06Z', findings: [],
    provenance: [{ commit: '491480a4c2de', tool: 'Security Rust gateway', reviewer: 'Policy validator', timestamp: '2026-12-06T14:52:06Z', validation: 'pending' }],
  },
]

const adapter: ReviewJobAdapter = { listJobs: async () => demoJobs }

const severityOrder: readonly Severity[] = ['critical', 'high', 'medium', 'low', 'info']
const severityLabels: Record<Severity, string> = { critical: 'Critical', high: 'High', medium: 'Medium', low: 'Low', info: 'Info' }
const statusLabels: Record<JobStatus, string> = { queued: 'Queued', running: 'Running', completed: 'Completed', failed: 'Failed' }

function el<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  if (text !== undefined) node.textContent = text
  return node
}
function safe(value: string | undefined, fallback = 'Redacted'): string { return value?.trim() ? value : fallback }
function shortSha(value: string): string { return value.length > 12 ? `${value.slice(0, 7)}…${value.slice(-4)}` : value }
function formatTime(value: string): string { return new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(value)) }
function counts(findings: readonly Finding[]): Record<Severity, number> { return severityOrder.reduce((result, severity) => ({ ...result, [severity]: findings.filter((finding) => finding.severity === severity).length }), {} as Record<Severity, number>) }
function emptyMessage(status: JobStatus): string {
  switch (status) {
    case 'queued': return 'This review is queued and has not started analysis yet.'
    case 'running': return 'Analysis is still in progress. Findings will appear when the adapter returns them.'
    case 'completed': return 'This review returned no findings.'
    case 'failed': return 'This review failed before producing findings.'
  }
}

function badge(text: string, className: string): HTMLSpanElement { const node = el('span', text); node.className = `badge ${className}`; return node }
function statusBadge(status: JobStatus): HTMLSpanElement { return badge(statusLabels[status], `status-${status}`) }
function sectionHeading(eyebrow: string, title: string, copy: string): HTMLElement {
  const wrapper = el('div'); wrapper.className = 'section-heading'
  const label = el('p', eyebrow); label.className = 'eyebrow'
  wrapper.append(label, el('h2', title), el('p', copy)); return wrapper
}

function jobCard(job: ReviewJob, onSelect: (job: ReviewJob) => void): HTMLElement {
  const button = el('button'); button.className = 'job-card'; button.type = 'button'; button.dataset.jobId = job.job_id; button.addEventListener('click', () => onSelect(job))
  const top = el('div'); top.className = 'job-card-top'; top.append(statusBadge(job.status), badge(job.mode.toUpperCase(), 'mode'))
  const title = el('h3', `Review ${job.job_id}`)
  const meta = el('p', `${safe(job.repository)} · ${job.pull_request ? `PR #${job.pull_request}` : 'commit review'}`); meta.className = 'muted'
  const footer = el('div'); footer.className = 'job-card-footer'; footer.append(el('span', shortSha(job.commit_sha)), el('time', formatTime(job.updated_at)))
  button.append(top, title, meta, footer); return button
}

function findingRow(finding: Finding): HTMLElement {
  const article = el('article'); article.className = 'finding'
  const header = el('div'); header.className = 'finding-header'
  const title = el('h3', safe(finding.title, 'Untitled finding'))
  const tags = el('div'); tags.className = 'finding-tags'; tags.append(badge(severityLabels[finding.severity], `severity-${finding.severity}`), badge(finding.confidence, 'confidence'), badge(finding.validated ? 'Validated' : 'Not validated', finding.validated ? 'validated' : 'unvalidated'))
  header.append(title, tags)
  const location = el('p', finding.file ? `${safe(finding.file)}${finding.line ? `:${finding.line}` : ''}` : 'Location redacted'); location.className = 'code-location'
  article.append(header, location)
  if (finding.evidence) { const evidence = el('p', safe(finding.evidence)); evidence.className = 'evidence'; article.append(evidence) }
  return article
}

function provenanceTable(job: ReviewJob): HTMLElement {
  const section = el('section'); section.className = 'panel provenance-panel'; section.tabIndex = 0; section.setAttribute('aria-label', 'Provenance')
  section.append(sectionHeading('Evidence trail', 'Provenance', 'Every signal is tied to a commit, tool, reviewer, and validation result.'))
  const table = el('table'); const head = el('thead'); const row = el('tr')
  ;['Commit', 'Tool', 'Reviewer', 'Timestamp', 'Validation'].forEach((label) => row.append(el('th', label)))
  head.append(row); const body = el('tbody')
  job.provenance.forEach((item) => { const tr = el('tr'); const validationCell = el('td'); validationCell.append(badge(item.validation, `validation-${item.validation}`)); tr.append(el('td', shortSha(safe(item.commit))), el('td', safe(item.tool)), el('td', safe(item.reviewer)), el('td', formatTime(item.timestamp)), validationCell); body.append(tr) })
  table.append(head, body); section.append(table); return section
}

function renderDetail(root: HTMLElement, job: ReviewJob, onBack: () => void): void {
  root.replaceChildren()
  const main = el('main'); main.className = 'shell detail-view'
  const back = el('button', '← All jobs'); back.className = 'back-button'; back.addEventListener('click', onBack)
  const header = el('header'); header.className = 'detail-header'
  const eyebrow = el('p', 'REVIEW JOB'); eyebrow.className = 'eyebrow'
  const title = el('h1', `Review ${job.job_id}`); title.tabIndex = -1; const summary = el('p', `${safe(job.repository)} · ${job.pull_request ? `pull request #${job.pull_request}` : 'commit review'} · ${shortSha(job.commit_sha)}`); summary.className = 'lede'
  header.append(eyebrow, title, summary, statusBadge(job.status))
  const summaryPanel = el('section'); summaryPanel.className = 'panel job-summary'
  const metricData = [['Mode', job.mode.toUpperCase()], ['Started', formatTime(job.started_at)], ['Updated', formatTime(job.updated_at)], ['Findings', String(job.findings.length)]]
  metricData.forEach(([label, value]) => { const metric = el('div'); metric.className = 'metric'; metric.append(el('span', label), el('strong', value)); summaryPanel.append(metric) })
  const findingPanel = el('section'); findingPanel.className = 'panel'
  findingPanel.append(sectionHeading('Analysis output', 'Findings', job.findings.length ? 'Severity and confidence are shown separately so uncertainty stays visible.' : 'No findings have been returned for this job yet.'))
  if (job.findings.length) { const list = el('div'); list.className = 'finding-list'; [...job.findings].sort((a, b) => severityOrder.indexOf(a.severity) - severityOrder.indexOf(b.severity)).forEach((finding) => list.append(findingRow(finding))); findingPanel.append(list) } else { const empty = el('div', emptyMessage(job.status)); empty.className = 'empty-state'; findingPanel.append(empty) }
  main.append(back, header, summaryPanel, findingPanel, provenanceTable(job)); root.append(main); title.focus()
}

function renderError(root: HTMLElement, retry: () => void): void { root.replaceChildren(); const main = el('main'); main.className = 'shell centered-state'; const panel = el('section'); panel.className = 'state-card'; const label = el('span', 'SYNC ERROR'); label.className = 'eyebrow'; panel.append(label, el('h1', 'Jobs could not be loaded'), el('p', 'The dashboard adapter did not return a response. No review data was fabricated.'), (() => { const button = el('button', 'Try again'); button.className = 'primary-button'; button.addEventListener('click', retry); return button })()); main.append(panel); root.append(main) }
function renderEmpty(root: HTMLElement): void { root.replaceChildren(); const main = el('main'); main.className = 'shell centered-state'; const panel = el('section'); panel.className = 'state-card'; const label = el('span', 'NO REVIEWS'); label.className = 'eyebrow'; panel.append(label, el('h1', 'Your review queue is clear'), el('p', 'When a review job is submitted through the platform adapter, its lifecycle and evidence will appear here.')); main.append(panel); root.append(main) }
function renderLoading(root: HTMLElement): void { root.replaceChildren(); const main = el('main'); main.className = 'shell'; const loading = el('div', 'Loading review jobs…'); loading.className = 'loading'; main.append(loading); root.append(main) }

function renderList(root: HTMLElement, jobs: readonly ReviewJob[], onSelect: (job: ReviewJob) => void, focusJobId?: string): void {
  root.replaceChildren(); const main = el('main'); main.className = 'shell'
  const header = el('header'); header.className = 'page-header'; const eyebrow = el('p', 'VERIFORGE / REVIEW OPS'); eyebrow.className = 'eyebrow'; header.append(eyebrow, el('h1', 'Evidence, in motion.'), el('p', 'Track every review from queue to validation, without losing the context behind a finding.'))
  const stats = el('div'); stats.className = 'stats'; const totalFindings = jobs.reduce((total, job) => total + job.findings.length, 0); [['Active jobs', String(jobs.filter((job) => job.status === 'running' || job.status === 'queued').length)], ['Total findings', String(totalFindings)], ['Validated', String(jobs.flatMap((job) => job.findings).filter((finding) => finding.validated).length)]].forEach(([label, value]) => { const stat = el('div'); stat.className = 'stat'; stat.append(el('strong', value), el('span', label)); stats.append(stat) })
  const section = el('section'); section.append(sectionHeading('Job lifecycle', 'Review queue', 'Select a job to inspect findings and the full provenance trail.')); const grid = el('div'); grid.className = 'job-grid'; jobs.forEach((job) => grid.append(jobCard(job, onSelect))); section.append(grid)
  const note = el('p', 'Demo adapter active · sensitive values are redacted by default. Connect a platform adapter to load live jobs.'); note.className = 'footnote'; main.append(header, stats, section, note); root.append(main)
  if (focusJobId) { const selectedCard = Array.from(root.querySelectorAll<HTMLButtonElement>('[data-job-id]')).find((card) => card.dataset.jobId === focusJobId); selectedCard?.focus() }
}

const rootElement = document.querySelector<HTMLDivElement>('#app'); if (!rootElement) throw new Error('Dashboard root is missing'); const root: HTMLDivElement = rootElement
async function load(): Promise<void> { renderLoading(root); try { const jobs = await adapter.listJobs(); if (!jobs.length) { renderEmpty(root); return } const showDetail = (job: ReviewJob): void => renderDetail(root, job, () => renderList(root, jobs, showDetail, job.job_id)); renderList(root, jobs, showDetail) } catch { renderError(root, load) } }
load()

const style = document.createElement('style'); style.textContent = `
:root{font-family:Inter,ui-sans-serif,system-ui,-apple-system,sans-serif;color:#e8edf5;background:#0a0e17;font-synthesis:none}*{box-sizing:border-box}body{margin:0;min-width:320px;background:radial-gradient(circle at 80% -10%,#173250 0,transparent 38%),#0a0e17}button{font:inherit;color:inherit}.shell{max-width:1180px;margin:0 auto;padding:58px 28px 80px}.page-header{max-width:760px}.eyebrow{color:#79d7c5;letter-spacing:.16em;font-size:.68rem;font-weight:800;margin:0 0 18px}.page-header h1,.detail-header h1{font-size:clamp(3.1rem,8vw,6.8rem);line-height:.9;letter-spacing:-.07em;margin:0 0 24px}.page-header>p:not(.eyebrow),.lede{color:#93a4ba;font-size:1.13rem;line-height:1.6;max-width:650px;margin:0}.stats{display:grid;grid-template-columns:repeat(3,1fr);gap:1px;background:#263449;border:1px solid #263449;border-radius:14px;overflow:hidden;margin:52px 0 64px;max-width:670px}.stat{background:#111a29;padding:20px}.stat strong{display:block;font-size:1.8rem;letter-spacing:-.04em}.stat span,.muted,.footnote{display:block;color:#8292a8;font-size:.78rem;margin-top:5px}.section-heading{margin-bottom:22px}.section-heading h2{font-size:1.7rem;margin:0 0 8px;letter-spacing:-.04em}.section-heading>p:last-child{color:#8292a8;margin:0;line-height:1.5}.job-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(270px,1fr));gap:14px}.job-card{text-align:left;background:#111a29;border:1px solid #263449;border-radius:14px;padding:20px;cursor:pointer;transition:.18s transform,.18s border-color}.job-card:hover{transform:translateY(-3px);border-color:#79d7c5}.job-card-top,.job-card-footer,.finding-header{display:flex;justify-content:space-between;align-items:center;gap:12px}.job-card h3{font-size:1.15rem;margin:28px 0 7px}.job-card-footer{color:#8292a8;font:600 .75rem ui-monospace,monospace;margin-top:30px}.badge{display:inline-flex;align-items:center;width:max-content;border-radius:999px;padding:5px 9px;font-size:.68rem;font-weight:800;letter-spacing:.04em;text-transform:uppercase}.status-completed,.validation-passed,.validated{color:#78e2b4;background:#12362d}.status-running,.validation-pending{color:#f6cd74;background:#3b301b}.status-queued{color:#91b8ff;background:#182c50}.status-failed,.validation-failed{color:#ff9b9b;background:#482424}.mode{color:#9cadc5;background:#202b3d}.severity-critical,.severity-high{color:#ff9b9b;background:#482424}.severity-medium{color:#f6cd74;background:#3b301b}.severity-low{color:#8fd3ff;background:#183650}.severity-info{color:#b6c2d1;background:#273346}.confidence{color:#c7b8ff;background:#30254c}.unvalidated{color:#f6cd74;background:#3b301b}.footnote{margin-top:38px}.detail-view{max-width:1000px}.back-button{background:none;border:0;color:#79d7c5;padding:0;cursor:pointer;margin-bottom:48px}.detail-header{position:relative}.detail-header .badge{position:absolute;right:0;top:0}.detail-header h1{font-size:clamp(2.8rem,7vw,5.5rem)}.panel{background:#111a29;border:1px solid #263449;border-radius:14px;padding:25px;margin-top:20px}.job-summary{display:grid;grid-template-columns:repeat(4,1fr);gap:20px}.metric span{display:block;color:#8292a8;text-transform:uppercase;font-size:.65rem;letter-spacing:.12em}.metric strong{display:block;margin-top:8px;font-size:1rem}.finding-list{display:grid;gap:10px}.finding{border:1px solid #2a3a50;border-radius:10px;padding:16px}.finding h3{font-size:1rem;margin:0;line-height:1.45}.finding-tags{display:flex;flex-wrap:wrap;justify-content:flex-end}.code-location{color:#79d7c5;font: .76rem ui-monospace,monospace;margin:12px 0 0;overflow-wrap:anywhere}.evidence{color:#aab7c9;border-left:2px solid #355272;padding-left:12px;line-height:1.5;margin-bottom:0}.provenance-panel{overflow:auto}.provenance-panel table{border-collapse:collapse;width:100%;min-width:700px}.provenance-panel th{color:#8292a8;text-align:left;font-size:.65rem;text-transform:uppercase;letter-spacing:.11em}.provenance-panel td,.provenance-panel th{padding:13px 10px;border-bottom:1px solid #263449}.provenance-panel td{font-size:.78rem;color:#bdc9d8}.provenance-panel td:first-child{font-family:ui-monospace,monospace;color:#79d7c5}.empty-state,.loading{padding:36px;text-align:center;border:1px dashed #35455b;color:#8292a8;border-radius:10px}.centered-state{min-height:70vh;display:grid;place-items:center}.state-card{max-width:520px;background:#111a29;border:1px solid #263449;padding:40px;border-radius:16px}.state-card h1{font-size:2.2rem;letter-spacing:-.05em;margin:0 0 14px}.state-card p{color:#93a4ba;line-height:1.6}.primary-button{background:#79d7c5;color:#08151a;border:0;border-radius:8px;padding:11px 16px;font-weight:800;cursor:pointer;margin-top:12px}@media(max-width:650px){.shell{padding:36px 18px 60px}.stats,.job-summary{grid-template-columns:1fr 1fr}.detail-header .badge{position:static;margin-top:22px}.finding-header{align-items:flex-start;flex-direction:column}.finding-tags{justify-content:flex-start}}
`; document.head.appendChild(style)
