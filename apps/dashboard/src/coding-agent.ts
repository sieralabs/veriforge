export const MAX_CODING_FILES = 50
export const MAX_CODING_FILE_CHARS = 100_000
export const MAX_CODING_TOTAL_CHARS = 400_000
export const MAX_CODING_MESSAGE_CHARS = 8_000
export const MAX_CODING_HISTORY_ITEMS = 20
export const MAX_CODING_HISTORY_ITEM_CHARS = 8_000
export const MAX_CODING_HISTORY_TOTAL_CHARS = 40_000
export const MAX_CODING_PATH_CHARS = 512

const POLL_INTERVAL_MS = 3000
const MAX_POLL_ATTEMPTS = 200 // ~10 minutes at 3s intervals
const PATH_ALLOWED_PATTERN = /^[A-Za-z0-9._/-]+$/
const CONTROL_CHAR_PATTERN = /[\x00-\x1f\x7f]/

export type CodingLanguage = 'python' | 'node'
export type CodingHistoryRole = 'user' | 'assistant'
export type CodingTurnStatus = 'queued' | 'running' | 'completed' | 'failed'

export type CodingFile = Readonly<{
  path: string
  content: string
}>

export type CodingHistoryItem = Readonly<{
  role: CodingHistoryRole
  content: string
}>

export type CodingTurnRequest = Readonly<{
  message: string
  files: readonly CodingFile[]
  history: readonly CodingHistoryItem[]
}>

export type CodingDiscoveredFile = Readonly<{
  path: string
  score: number
  reason: string
}>

export type CodingFileWrite = Readonly<{
  path: string
  content: string
  action: 'create' | 'update'
}>

export type CodingRunProposal = Readonly<{
  language: CodingLanguage
  entrypoint: string
}>

export type CodingErrorDetail = Readonly<{
  code: string
  message: string
}>

export type CodingTurnJob = Readonly<{
  job_id: string
  status: CodingTurnStatus
  reply?: string
  plan?: readonly string[]
  discovered_files?: readonly CodingDiscoveredFile[]
  files?: readonly CodingFileWrite[]
  run?: CodingRunProposal | null
  model?: string
  model_status?: string
  error?: CodingErrorDetail
}>

export type CodingRunResult = Readonly<{
  exit_code: number | null
  stdout: string
  stderr: string
  duration_ms: number
  timed_out: boolean
  truncated: boolean
}>

export type LineDiffCounts = Readonly<{
  added: number
  removed: number
}>

export function isSecretLikePath(path: string): boolean {
  const base = (path.split('/').pop() ?? '').toLowerCase()
  if (base === '.env') return true
  if (base.startsWith('.env.') && base !== '.env.example') return true
  if (base.endsWith('.pem') || base.endsWith('.key') || base.endsWith('.p12')) return true
  if (base.startsWith('id_rsa') || base.startsWith('id_ed25519') || base.startsWith('credentials')) return true
  if (base.includes('secret')) return true
  return false
}

export function validateCodingPath(rawPath: string): string {
  if (typeof rawPath !== 'string' || CONTROL_CHAR_PATTERN.test(rawPath)) {
    throw new Error('Path must not contain control characters or line breaks.')
  }
  const trimmed = rawPath.trim()
  if (!trimmed) {
    throw new Error('Enter a relative path such as main.py or src/app.js.')
  }
  if (trimmed.length > MAX_CODING_PATH_CHARS) {
    throw new Error(`Path must be ${MAX_CODING_PATH_CHARS} characters or fewer.`)
  }
  if (trimmed.includes('\\')) {
    throw new Error('Path must use forward slashes (/), not backslashes.')
  }
  if (trimmed.startsWith('/')) {
    throw new Error('Path must be relative, not absolute.')
  }
  if (trimmed.endsWith('/')) {
    throw new Error('Path must not end with a slash.')
  }
  if (trimmed.startsWith('./')) {
    throw new Error('Path must not start with "./".')
  }
  if (!PATH_ALLOWED_PATTERN.test(trimmed)) {
    throw new Error('Path may contain only letters, digits, ".", "_", "-", and "/".')
  }
  for (const segment of trimmed.split('/')) {
    if (segment === '' || segment === '.' || segment === '..') {
      throw new Error('Path must not contain empty, ".", or ".." segments.')
    }
  }
  if (isSecretLikePath(trimmed)) {
    throw new Error(
      `Path "${trimmed}" rejected by secret-filename policy (.env/.pem/.key/.p12/id_rsa/id_ed25519/credentials/*secret*).`,
    )
  }
  return trimmed
}

export function decodeCodingFileBytes(bytes: ArrayBuffer | Uint8Array): string {
  const view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes)
  let text: string
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(view)
  } catch {
    throw new Error('Selected file is not valid UTF-8 text.')
  }
  if (text.includes('\0')) {
    throw new Error('Binary-looking file rejected (contains NUL bytes).')
  }
  if (text.length > MAX_CODING_FILE_CHARS) {
    throw new Error(
      `File has ${text.length.toLocaleString('en-US')} characters, exceeding the ${MAX_CODING_FILE_CHARS.toLocaleString('en-US')}-character per-file cap.`,
    )
  }
  return text
}

export function validateCodingProject(files: readonly CodingFile[]): void {
  if (!Array.isArray(files)) {
    throw new Error('Project files must be a list.')
  }
  if (files.length > MAX_CODING_FILES) {
    throw new Error(`Project may contain at most ${MAX_CODING_FILES} files.`)
  }
  const seen = new Set<string>()
  let totalChars = 0
  for (const file of files) {
    const validPath = validateCodingPath(file.path)
    if (seen.has(validPath)) {
      throw new Error(`Duplicate project path "${validPath}".`)
    }
    seen.add(validPath)
    if (typeof file.content !== 'string') {
      throw new Error(`Content for "${validPath}" must be text.`)
    }
    if (file.content.includes('\0')) {
      throw new Error(`File "${validPath}" contains NUL bytes and cannot be sent.`)
    }
    if (file.content.length > MAX_CODING_FILE_CHARS) {
      throw new Error(
        `File "${validPath}" exceeds the ${MAX_CODING_FILE_CHARS.toLocaleString('en-US')}-character limit.`,
      )
    }
    totalChars += file.content.length
    if (totalChars > MAX_CODING_TOTAL_CHARS) {
      throw new Error(
        `Project total exceeds the ${MAX_CODING_TOTAL_CHARS.toLocaleString('en-US')}-character limit.`,
      )
    }
  }
}

export function applyWrites(
  files: readonly CodingFile[],
  writes: readonly CodingFileWrite[],
): CodingFile[] {
  const order: string[] = []
  const byPath = new Map<string, string>()
  for (const file of files) {
    order.push(file.path)
    byPath.set(file.path, file.content)
  }
  for (const write of writes) {
    const validPath = validateCodingPath(write.path)
    if (!byPath.has(validPath)) {
      order.push(validPath)
    }
    byPath.set(validPath, write.content)
  }
  const next: CodingFile[] = order.map((path) => ({ path, content: byPath.get(path) ?? '' }))
  validateCodingProject(next)
  return next
}

function splitLinesForDiff(text: string): string[] {
  if (text.length === 0) return []
  return text.replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n')
}

/** Count added and removed lines between before and after using an LCS diff with bounded fallback. */
export function diffLineCounts(before: string, after: string): LineDiffCounts {
  const a = splitLinesForDiff(before)
  const b = splitLinesForDiff(after)
  if (a.length === 0 && b.length === 0) return { added: 0, removed: 0 }
  if (a.length === 0) return { added: b.length, removed: 0 }
  if (b.length === 0) return { added: 0, removed: a.length }

  // Strip common prefix and suffix first to keep DP work small.
  let start = 0
  while (start < a.length && start < b.length && a[start] === b[start]) {
    start += 1
  }
  let endA = a.length
  let endB = b.length
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA -= 1
    endB -= 1
  }

  const midA = a.slice(start, endA)
  const midB = b.slice(start, endB)
  if (midA.length === 0) return { added: midB.length, removed: 0 }
  if (midB.length === 0) return { added: 0, removed: midA.length }

  // For very large diffs, use multiset line matching so UI never stalls.
  if (midA.length * midB.length > 250_000) {
    const counts = new Map<string, number>()
    for (const line of midA) {
      counts.set(line, (counts.get(line) ?? 0) + 1)
    }
    let common = 0
    for (const line of midB) {
      const c = counts.get(line) ?? 0
      if (c > 0) {
        common += 1
        counts.set(line, c - 1)
      }
    }
    return {
      added: midB.length - common,
      removed: midA.length - common,
    }
  }

  let prev = new Uint32Array(midB.length + 1)
  let curr = new Uint32Array(midB.length + 1)
  for (let i = 1; i <= midA.length; i += 1) {
    const lineA = midA[i - 1]!
    for (let j = 1; j <= midB.length; j += 1) {
      if (lineA === midB[j - 1]) {
        curr[j] = prev[j - 1]! + 1
      } else {
        curr[j] = prev[j]! >= curr[j - 1]! ? prev[j]! : curr[j - 1]!
      }
    }
    const swap = prev
    prev = curr
    curr = swap
    curr.fill(0)
  }
  const lcs = prev[midB.length]!
  return {
    added: midB.length - lcs,
    removed: midA.length - lcs,
  }
}

export function buildTurnRequest(
  message: string,
  files: readonly CodingFile[],
  history: readonly CodingHistoryItem[],
): CodingTurnRequest {
  if (typeof message !== 'string' || !message.trim()) {
    throw new Error('Enter a message describing what you want the coding agent to do.')
  }
  if (message.includes('\0')) {
    throw new Error('Message must not contain NUL bytes.')
  }
  if (message.length > MAX_CODING_MESSAGE_CHARS) {
    throw new Error(`Message exceeds the ${MAX_CODING_MESSAGE_CHARS.toLocaleString('en-US')}-character limit.`)
  }
  validateCodingProject(files)

  // Keep the most recent valid history turns within caps.
  const trimmedHistory: CodingHistoryItem[] = []
  let totalHistoryChars = 0
  const recent = history.slice(-MAX_CODING_HISTORY_ITEMS)
  for (let i = recent.length - 1; i >= 0; i -= 1) {
    const item = recent[i]!
    if ((item.role !== 'user' && item.role !== 'assistant') || !item.content.trim()) continue
    const clipped = item.content.slice(0, MAX_CODING_HISTORY_ITEM_CHARS)
    if (totalHistoryChars + clipped.length > MAX_CODING_HISTORY_TOTAL_CHARS) break
    totalHistoryChars += clipped.length
    trimmedHistory.unshift({ role: item.role, content: clipped })
  }

  return {
    message,
    files: files.map((file) => ({ path: validateCodingPath(file.path), content: file.content })),
    history: trimmedHistory,
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function validRunExtension(language: CodingLanguage, entrypoint: string): boolean {
  if (language === 'python') return entrypoint.endsWith('.py')
  return entrypoint.endsWith('.js') || entrypoint.endsWith('.mjs')
}

export function parseTurnJob(payload: unknown): CodingTurnJob {
  if (!isRecord(payload)) {
    throw new Error('Coding service returned an unexpected response.')
  }
  const jobId = typeof payload.job_id === 'string' ? payload.job_id.trim() : ''
  const status = payload.status
  if (!jobId || (status !== 'queued' && status !== 'running' && status !== 'completed' && status !== 'failed')) {
    throw new Error('Coding service returned an invalid job status payload.')
  }
  if (status === 'queued' || status === 'running') {
    return { job_id: jobId, status }
  }
  if (status === 'failed') {
    if (!isRecord(payload.error)) {
      throw new Error('Coding service returned a failed job without an error object.')
    }
    const code = typeof payload.error.code === 'string' && payload.error.code.trim() ? payload.error.code.trim() : 'coding_failed'
    const message =
      typeof payload.error.message === 'string' && payload.error.message.trim()
        ? payload.error.message.trim()
        : 'Coding turn failed.'
    return { job_id: jobId, status, error: { code, message } }
  }

  // status === 'completed'
  if (typeof payload.reply !== 'string' || !payload.reply.trim()) {
    throw new Error('Completed coding turn is missing reply text.')
  }
  if (!Array.isArray(payload.plan) || payload.plan.length < 1 || payload.plan.some((s) => typeof s !== 'string' || !s.trim())) {
    throw new Error('Completed coding turn has an invalid plan.')
  }
  if (!Array.isArray(payload.discovered_files)) {
    throw new Error('Completed coding turn is missing discovered_files.')
  }
  const discovered: CodingDiscoveredFile[] = []
  for (const entry of payload.discovered_files) {
    if (
      !isRecord(entry) ||
      typeof entry.path !== 'string' ||
      typeof entry.score !== 'number' ||
      !Number.isFinite(entry.score) ||
      typeof entry.reason !== 'string'
    ) {
      throw new Error('Completed coding turn has an invalid discovered_files entry.')
    }
    discovered.push({ path: entry.path, score: entry.score, reason: entry.reason })
  }
  if (!Array.isArray(payload.files)) {
    throw new Error('Completed coding turn is missing files array.')
  }
  const writes: CodingFileWrite[] = []
  for (const entry of payload.files) {
    if (
      !isRecord(entry) ||
      typeof entry.path !== 'string' ||
      typeof entry.content !== 'string' ||
      (entry.action !== 'create' && entry.action !== 'update')
    ) {
      throw new Error('Completed coding turn has an invalid proposed file write.')
    }
    const validWritePath = validateCodingPath(entry.path)
    writes.push({ path: validWritePath, content: entry.content, action: entry.action })
  }
  let runProposal: CodingRunProposal | null = null
  if (payload.run !== null && payload.run !== undefined) {
    if (
      !isRecord(payload.run) ||
      (payload.run.language !== 'python' && payload.run.language !== 'node') ||
      typeof payload.run.entrypoint !== 'string'
    ) {
      throw new Error('Completed coding turn has an invalid run proposal.')
    }
    const ep = validateCodingPath(payload.run.entrypoint)
    if (!validRunExtension(payload.run.language, ep)) {
      throw new Error('Completed coding turn run proposal extension does not match language.')
    }
    runProposal = { language: payload.run.language, entrypoint: ep }
  }
  const model = typeof payload.model === 'string' && payload.model.trim() ? payload.model.trim() : undefined
  const modelStatus =
    typeof payload.model_status === 'string' && payload.model_status.trim()
      ? payload.model_status.trim()
      : undefined

  return {
    job_id: jobId,
    status: 'completed',
    reply: payload.reply,
    plan: payload.plan.map((step) => step.trim()),
    discovered_files: discovered,
    files: writes,
    run: runProposal,
    model,
    model_status: modelStatus,
  }
}

export function parseRunResult(payload: unknown): CodingRunResult {
  if (!isRecord(payload)) {
    throw new Error('Sandbox service returned an unexpected response.')
  }
  const exitCode = payload.exit_code
  if (exitCode !== null && (typeof exitCode !== 'number' || !Number.isInteger(exitCode))) {
    throw new Error('Sandbox response has an invalid exit_code.')
  }
  if (
    typeof payload.stdout !== 'string' ||
    typeof payload.stderr !== 'string' ||
    typeof payload.duration_ms !== 'number' ||
    !Number.isFinite(payload.duration_ms) ||
    payload.duration_ms < 0 ||
    typeof payload.timed_out !== 'boolean' ||
    typeof payload.truncated !== 'boolean'
  ) {
    throw new Error('Sandbox response is missing required output fields.')
  }
  return {
    exit_code: exitCode,
    stdout: payload.stdout,
    stderr: payload.stderr,
    duration_ms: Math.trunc(payload.duration_ms),
    timed_out: payload.timed_out,
    truncated: payload.truncated,
  }
}

export function codingErrorMessage(status: number, payload: unknown, retryAfter: string | null): string {
  const record = isRecord(payload) ? payload : undefined
  const errObj = record && isRecord(record.error) ? record.error : undefined
  const code = typeof errObj?.code === 'string' ? errObj.code : undefined
  const msg = typeof errObj?.message === 'string' && errObj.message.trim() ? errObj.message.trim() : undefined
  if (status === 429) {
    const trimmedRetry = retryAfter?.trim()
    return `Rate limit reached for this IP. ${trimmedRetry ? `Try again in about ${trimmedRetry} seconds.` : 'Try again after the rate-limit reset.'}`
  }
  if (status === 503 && code === 'sandbox_unavailable') {
    return msg ?? 'E2B sandbox execution is currently unavailable.'
  }
  if (status === 503 && code === 'model_unavailable') {
    return msg ?? 'No coding model is configured on this server.'
  }
  if (msg) return msg
  if (status >= 500) return 'The coding service is temporarily unavailable. Try again shortly.'
  return 'The coding request could not be completed.'
}

export function defaultRunSelection(
  files: readonly CodingFile[],
  proposal?: CodingRunProposal | null,
): CodingRunProposal | null {
  const paths = new Set(files.map((f) => f.path))
  if (proposal && paths.has(proposal.entrypoint) && validRunExtension(proposal.language, proposal.entrypoint)) {
    return proposal
  }
  for (const file of files) {
    if (file.path.endsWith('.py')) {
      return { language: 'python', entrypoint: file.path }
    }
    if (file.path.endsWith('.js') || file.path.endsWith('.mjs')) {
      return { language: 'node', entrypoint: file.path }
    }
  }
  return null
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

async function readJsonSafe(response: Response): Promise<unknown> {
  try {
    return await response.json()
  } catch {
    return undefined
  }
}

function abortableSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) {
      reject(new DOMException('Aborted', 'AbortError'))
      return
    }
    const onAbort = (): void => {
      window.clearTimeout(timer)
      reject(new DOMException('Aborted', 'AbortError'))
    }
    const timer = window.setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

async function postCodingTurn(request: CodingTurnRequest, signal: AbortSignal): Promise<CodingTurnJob> {
  let response: Response
  try {
    response = await fetch('/v1/open/coding/turns', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify(request),
      signal,
    })
  } catch (error) {
    if (signal.aborted) throw error
    throw new Error('Could not reach the coding service. Check your connection and try again.')
  }
  const payload = await readJsonSafe(response)
  if (!response.ok) {
    throw new Error(codingErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return parseTurnJob(payload)
}

async function getCodingTurn(jobId: string, signal: AbortSignal): Promise<CodingTurnJob> {
  let response: Response
  try {
    response = await fetch(`/v1/open/coding/turns/${encodeURIComponent(jobId)}`, {
      headers: { Accept: 'application/json' },
      signal,
    })
  } catch (error) {
    if (signal.aborted) throw error
    throw new Error('Lost connection while polling the coding turn. Try again shortly.')
  }
  const payload = await readJsonSafe(response)
  if (!response.ok) {
    throw new Error(codingErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return parseTurnJob(payload)
}

async function postSandboxRun(
  language: CodingLanguage,
  entrypoint: string,
  files: readonly CodingFile[],
): Promise<CodingRunResult> {
  let response: Response
  try {
    response = await fetch('/v1/open/coding/run', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ language, entrypoint, files }),
    })
  } catch {
    throw new Error('Could not reach the sandbox service. Check your connection and try again.')
  }
  const payload = await readJsonSafe(response)
  if (!response.ok) {
    throw new Error(codingErrorMessage(response.status, payload, response.headers.get('Retry-After')))
  }
  return parseRunResult(payload)
}

export function mountCodingAgent(container: HTMLElement): void {
  installCodingAgentStyle()

  const section = el('section', undefined, 'coding-agent-section')

  const header = el('div', undefined, 'coding-agent-header')
  header.append(
    el('p', 'VERIFORGE / CODING WORKSPACE', 'coding-eyebrow'),
    el('h2', 'Conversational coding agent & isolated E2B sandbox'),
    el(
      'p',
      'Project files stay in your browser memory and are sent to Veriforge, the configured model provider (on chat), and E2B (on run). Runs execute in an isolated E2B sandbox with no network access, a 10-second limit, and Python 3.11 or Node 20 standard library only. Do not paste secrets (secret-looking files are rejected). Nothing is stored server-side beyond a 15-minute in-memory job result.',
      'muted coding-disclosure',
    ),
  )

  const grid = el('div', undefined, 'coding-agent-grid')

  // Left column: in-memory project files + editor + sandbox runner
  const projectPanel = el('div', undefined, 'panel coding-project-panel')
  projectPanel.append(el('h3', 'Project files (browser memory)', 'coding-panel-title'))

  const fileControls = el('div', undefined, 'coding-file-controls')
  const addFilesBtn = el('button', 'Add files', 'secondary-button workspace-compact-button') as HTMLButtonElement
  addFilesBtn.type = 'button'
  const multiFileInput = el('input') as HTMLInputElement
  multiFileInput.type = 'file'
  multiFileInput.multiple = true
  multiFileInput.hidden = true
  multiFileInput.tabIndex = -1
  multiFileInput.setAttribute('aria-hidden', 'true')

  const newPathInput = el('input', undefined, 'coding-path-input') as HTMLInputElement
  newPathInput.type = 'text'
  newPathInput.placeholder = 'New blank file (e.g. main.py)'
  newPathInput.autocomplete = 'off'
  newPathInput.spellcheck = false

  const addBlankBtn = el('button', 'Add blank', 'secondary-button workspace-compact-button') as HTMLButtonElement
  addBlankBtn.type = 'button'
  fileControls.append(addFilesBtn, multiFileInput, newPathInput, addBlankBtn)

  const projectMeta = el('p', `0 / ${MAX_CODING_FILES} files · 0 / ${MAX_CODING_TOTAL_CHARS.toLocaleString('en-US')} chars`, 'muted coding-meta')
  const projectError = el('p', '', 'workspace-inline-error')
  projectError.setAttribute('role', 'alert')
  projectError.hidden = true

  const fileList = el('ul', undefined, 'coding-file-list')

  const editorHeader = el('div', undefined, 'coding-editor-header')
  const activeFileLabel = el('span', 'No file selected', 'code-location')
  editorHeader.append(activeFileLabel)

  const fileEditor = el('textarea', undefined, 'coding-file-editor') as HTMLTextAreaElement
  fileEditor.placeholder = 'Add or select a file to edit its contents…'
  fileEditor.spellcheck = false
  fileEditor.disabled = true
  fileEditor.setAttribute('aria-label', 'Selected project file editor')

  // Sandbox runner controls
  const sandboxBox = el('div', undefined, 'coding-sandbox-box')
  sandboxBox.append(el('h4', 'Run in isolated E2B sandbox', 'coding-sub-heading'))
  const sandboxRow = el('div', undefined, 'coding-sandbox-row')
  const langSelect = el('select', undefined, 'coding-select') as HTMLSelectElement
  langSelect.setAttribute('aria-label', 'Sandbox language')
  const pyOpt = el('option', 'Python 3.11 (stdlib)') as HTMLOptionElement
  pyOpt.value = 'python'
  const nodeOpt = el('option', 'Node 20 (stdlib)') as HTMLOptionElement
  nodeOpt.value = 'node'
  langSelect.append(pyOpt, nodeOpt)

  const entrySelect = el('select', undefined, 'coding-select coding-entry-select') as HTMLSelectElement
  entrySelect.setAttribute('aria-label', 'Sandbox entrypoint')

  const runSandboxBtn = el('button', 'Run in sandbox', 'primary-button workspace-compact-button') as HTMLButtonElement
  runSandboxBtn.type = 'button'
  sandboxRow.append(langSelect, entrySelect, runSandboxBtn)

  const sandboxError = el('p', '', 'workspace-inline-error')
  sandboxError.setAttribute('role', 'alert')
  sandboxError.hidden = true

  const sandboxOutput = el('div', undefined, 'coding-sandbox-output')
  sandboxOutput.hidden = true

  sandboxBox.append(sandboxRow, sandboxError, sandboxOutput)
  projectPanel.append(fileControls, projectMeta, projectError, fileList, editorHeader, fileEditor, sandboxBox)

  // Right column: chat + plan/discovery + proposed writes
  const chatPanel = el('div', undefined, 'panel coding-chat-panel')
  chatPanel.append(el('h3', 'Coding agent chat', 'coding-panel-title'))

  const historyList = el('div', undefined, 'coding-history-list')
  historyList.setAttribute('aria-live', 'polite')

  const turnStatusArea = el('div', undefined, 'coding-status-area')
  turnStatusArea.hidden = true

  const resultArea = el('div', undefined, 'coding-result-area')
  resultArea.hidden = true

  const composer = el('div', undefined, 'coding-composer')
  const messageInput = el('textarea', undefined, 'coding-message-input') as HTMLTextAreaElement
  messageInput.rows = 3
  messageInput.placeholder = 'Ask the coding agent to create, modify, or debug files in your project…'
  messageInput.setAttribute('aria-label', 'Message to coding agent')

  const composerActions = el('div', undefined, 'coding-composer-actions')
  const sendBtn = el('button', 'Send turn', 'primary-button workspace-action-button') as HTMLButtonElement
  sendBtn.type = 'button'
  const stopWaitingBtn = el('button', 'Stop waiting', 'secondary-button workspace-compact-button') as HTMLButtonElement
  stopWaitingBtn.type = 'button'
  stopWaitingBtn.hidden = true
  const clearChatBtn = el('button', 'Clear chat', 'secondary-button workspace-compact-button') as HTMLButtonElement
  clearChatBtn.type = 'button'
  composerActions.append(sendBtn, stopWaitingBtn, clearChatBtn)

  const chatError = el('p', '', 'workspace-inline-error')
  chatError.setAttribute('role', 'alert')
  chatError.hidden = true

  composer.append(messageInput, composerActions, chatError)
  chatPanel.append(historyList, turnStatusArea, resultArea, composer)

  grid.append(projectPanel, chatPanel)
  section.append(header, grid)
  container.replaceChildren(section)

  // Mutable browser-only state
  let projectFiles: CodingFile[] = []
  let selectedPath: string | null = null
  let chatHistory: CodingHistoryItem[] = []
  let activeTurnAbort: AbortController | undefined
  let activeTurnToken = 0
  let turnRunning = false
  let sandboxRunning = false
  let lastRunProposal: CodingRunProposal | null = null

  const setProjectError = (msg: string): void => {
    projectError.textContent = msg
    projectError.hidden = !msg
  }
  const setChatError = (msg: string): void => {
    chatError.textContent = msg
    chatError.hidden = !msg
  }
  const setSandboxError = (msg: string): void => {
    sandboxError.textContent = msg
    sandboxError.hidden = !msg
  }

  const refreshSandboxSelectors = (preferProposal?: CodingRunProposal | null): void => {
    const proposal = preferProposal !== undefined ? preferProposal : lastRunProposal
    const defaultSel = defaultRunSelection(projectFiles, proposal)
    if (preferProposal && defaultSel && preferProposal.entrypoint === defaultSel.entrypoint) {
      langSelect.value = defaultSel.language
    } else if (!entrySelect.value && defaultSel) {
      langSelect.value = defaultSel.language
    }

    const currentLang = (langSelect.value === 'node' ? 'node' : 'python') as CodingLanguage
    const candidates = projectFiles.filter((f) => validRunExtension(currentLang, f.path))
    const previousChoice = entrySelect.value
    entrySelect.replaceChildren()
    if (candidates.length === 0) {
      const emptyOpt = el('option', currentLang === 'python' ? 'No .py files' : 'No .js/.mjs files') as HTMLOptionElement
      emptyOpt.value = ''
      entrySelect.append(emptyOpt)
      entrySelect.disabled = true
      runSandboxBtn.disabled = true || sandboxRunning
    } else {
      for (const f of candidates) {
        const opt = el('option', f.path) as HTMLOptionElement
        opt.value = f.path
        entrySelect.append(opt)
      }
      entrySelect.disabled = false
      if (proposal && proposal.language === currentLang && candidates.some((f) => f.path === proposal.entrypoint)) {
        entrySelect.value = proposal.entrypoint
      } else if (candidates.some((f) => f.path === previousChoice)) {
        entrySelect.value = previousChoice
      } else {
        entrySelect.value = candidates[0]!.path
      }
      runSandboxBtn.disabled = sandboxRunning
    }
  }

  const renderProjectUI = (preferProposal?: CodingRunProposal | null): void => {
    const totalChars = projectFiles.reduce((sum, f) => sum + f.content.length, 0)
    projectMeta.textContent = `${projectFiles.length} / ${MAX_CODING_FILES} files · ${totalChars.toLocaleString('en-US')} / ${MAX_CODING_TOTAL_CHARS.toLocaleString('en-US')} chars`

    if (selectedPath && !projectFiles.some((f) => f.path === selectedPath)) {
      selectedPath = projectFiles[0]?.path ?? null
    }

    fileList.replaceChildren()
    if (projectFiles.length === 0) {
      fileList.append(el('li', 'No files yet. Add local files or create a blank file above.', 'muted coding-empty-files'))
    } else {
      for (const file of projectFiles) {
        const li = el('li', undefined, file.path === selectedPath ? 'coding-file-item selected' : 'coding-file-item')
        const selectBtn = el('button', `${file.path} (${file.content.length.toLocaleString('en-US')} chars)`, 'coding-file-select') as HTMLButtonElement
        selectBtn.type = 'button'
        selectBtn.addEventListener('click', () => {
          selectedPath = file.path
          renderProjectUI()
        })
        const removeBtn = el('button', 'Remove', 'coding-file-remove') as HTMLButtonElement
        removeBtn.type = 'button'
        removeBtn.addEventListener('click', () => {
          projectFiles = projectFiles.filter((f) => f.path !== file.path)
          if (selectedPath === file.path) {
            selectedPath = projectFiles[0]?.path ?? null
          }
          setProjectError('')
          renderProjectUI()
        })
        li.append(selectBtn, removeBtn)
        fileList.append(li)
      }
    }

    const activeFile = projectFiles.find((f) => f.path === selectedPath)
    if (activeFile) {
      activeFileLabel.textContent = activeFile.path
      fileEditor.disabled = false
      if (fileEditor.value !== activeFile.content) {
        fileEditor.value = activeFile.content
      }
    } else {
      activeFileLabel.textContent = 'No file selected'
      fileEditor.disabled = true
      fileEditor.value = ''
    }

    refreshSandboxSelectors(preferProposal)
  }

  const renderHistory = (): void => {
    historyList.replaceChildren()
    if (chatHistory.length === 0) {
      historyList.append(
        el('p', 'No turns yet. Add project files (optional) and describe what to build or fix.', 'muted coding-empty-chat'),
      )
      return
    }
    for (const item of chatHistory) {
      const bubble = el('div', undefined, `coding-bubble coding-bubble-${item.role}`)
      bubble.append(
        el('span', item.role === 'user' ? 'You' : 'Agent', 'coding-bubble-role'),
        el('p', item.content, 'coding-bubble-body'),
      )
      historyList.append(bubble)
    }
  }

  const renderCompletedTurn = (job: CodingTurnJob): void => {
    resultArea.hidden = false
    resultArea.replaceChildren()

    const metaParts = [`job ${job.job_id}`]
    if (job.model) metaParts.push(`model ${job.model}`)
    if (job.model_status) metaParts.push(`status ${job.model_status}`)
    resultArea.append(el('p', metaParts.join(' · '), 'muted coding-result-meta'))

    if (job.plan && job.plan.length > 0) {
      resultArea.append(el('h4', 'Plan', 'coding-sub-heading'))
      const ol = el('ol', undefined, 'coding-plan-list')
      for (const step of job.plan) {
        ol.append(el('li', step))
      }
      resultArea.append(ol)
    }

    if (job.discovered_files && job.discovered_files.length > 0) {
      resultArea.append(el('h4', 'Discovered context', 'coding-sub-heading'))
      const chips = el('div', undefined, 'coding-chip-row')
      for (const d of job.discovered_files) {
        chips.append(el('span', `${d.path} — ${d.reason}`, 'badge coding-chip'))
      }
      resultArea.append(chips)
    }

    if (job.run) {
      lastRunProposal = job.run
      resultArea.append(
        el(
          'p',
          `Suggested sandbox run: ${job.run.language} · ${job.run.entrypoint}`,
          'coding-run-proposal',
        ),
      )
    }

    const writes = job.files ?? []
    if (writes.length > 0) {
      const writesBox = el('div', undefined, 'coding-writes-box')
      writesBox.append(el('h4', `Proposed writes (${writes.length})`, 'coding-sub-heading'))

      const beforeMap = new Map(projectFiles.map((f) => [f.path, f.content]))
      for (const write of writes) {
        const beforeText = beforeMap.get(write.path) ?? ''
        const counts = diffLineCounts(beforeText, write.content)
        const card = el('article', undefined, 'coding-write-card')
        const top = el('div', undefined, 'coding-write-header')
        top.append(
          el('span', write.path, 'code-location'),
          el('span', write.action, `badge coding-action-${write.action}`),
          el('span', `+${counts.added} / -${counts.removed} lines`, 'muted coding-diff-counts'),
        )
        const toggleBtn = el('button', 'Show before/after', 'secondary-button workspace-compact-button') as HTMLButtonElement
        toggleBtn.type = 'button'
        top.append(toggleBtn)

        const compareWrap = el('div', undefined, 'coding-compare-wrap')
        compareWrap.hidden = true
        const beforeCol = el('div', undefined, 'coding-compare-col')
        beforeCol.append(
          el('p', write.action === 'create' ? 'Before (new file)' : 'Before', 'muted coding-compare-label'),
          el('pre', write.action === 'create' ? '(does not exist yet)' : beforeText, 'coding-pre'),
        )
        const afterCol = el('div', undefined, 'coding-compare-col')
        afterCol.append(
          el('p', 'After (proposed)', 'muted coding-compare-label'),
          el('pre', write.content, 'coding-pre'),
        )
        compareWrap.append(beforeCol, afterCol)

        toggleBtn.addEventListener('click', () => {
          compareWrap.hidden = !compareWrap.hidden
          toggleBtn.textContent = compareWrap.hidden ? 'Show before/after' : 'Hide before/after'
        })

        card.append(top, compareWrap)
        writesBox.append(card)
      }

      const writeActions = el('div', undefined, 'coding-write-actions')
      const applyBtn = el('button', 'Apply writes', 'primary-button workspace-compact-button') as HTMLButtonElement
      applyBtn.type = 'button'
      const discardBtn = el('button', 'Discard', 'secondary-button workspace-compact-button') as HTMLButtonElement
      discardBtn.type = 'button'
      const applyStatus = el('span', '', 'muted')

      applyBtn.addEventListener('click', () => {
        try {
          projectFiles = applyWrites(projectFiles, writes)
          if (!selectedPath && writes[0]) {
            selectedPath = writes[0].path
          }
          applyBtn.disabled = true
          applyBtn.textContent = 'Applied'
          discardBtn.disabled = true
          applyStatus.textContent = 'Applied to in-memory project.'
          setProjectError('')
          renderProjectUI(job.run ?? undefined)
        } catch (error) {
          setProjectError(error instanceof Error ? error.message : 'Could not apply proposed writes.')
        }
      })

      discardBtn.addEventListener('click', () => {
        applyBtn.disabled = true
        discardBtn.disabled = true
        applyStatus.textContent = 'Proposed writes discarded.'
      })

      writeActions.append(applyBtn, discardBtn, applyStatus)
      writesBox.append(writeActions)
      resultArea.append(writesBox)
    }
  }

  // Event wiring
  addFilesBtn.addEventListener('click', () => multiFileInput.click())

  multiFileInput.addEventListener('change', () => {
    const picked = Array.from(multiFileInput.files ?? [])
    multiFileInput.value = ''
    if (picked.length === 0) return
    setProjectError('')

    void (async () => {
      let next = [...projectFiles]
      const errors: string[] = []
      for (const file of picked) {
        try {
          const validPath = validateCodingPath(file.name)
          if (file.size > MAX_CODING_FILE_CHARS * 4) {
            throw new Error(`"${validPath}" exceeds the ${MAX_CODING_FILE_CHARS.toLocaleString('en-US')}-character cap.`)
          }
          const buffer = await file.arrayBuffer()
          const content = decodeCodingFileBytes(buffer)
          const existingIdx = next.findIndex((f) => f.path === validPath)
          const candidate = [...next]
          if (existingIdx !== -1) {
            candidate[existingIdx] = { path: validPath, content }
          } else {
            candidate.push({ path: validPath, content })
          }
          validateCodingProject(candidate)
          next = candidate
        } catch (error) {
          errors.push(error instanceof Error ? error.message : `Could not read ${file.name}.`)
        }
      }
      projectFiles = next
      if (!selectedPath && projectFiles[0]) {
        selectedPath = projectFiles[0].path
      }
      renderProjectUI()
      if (errors.length > 0) {
        setProjectError(errors.join(' '))
      }
    })()
  })

  addBlankBtn.addEventListener('click', () => {
    setProjectError('')
    try {
      const validPath = validateCodingPath(newPathInput.value)
      if (projectFiles.some((f) => f.path === validPath)) {
        setProjectError(`File "${validPath}" already exists in the project.`)
        return
      }
      const next = [...projectFiles, { path: validPath, content: '' }]
      validateCodingProject(next)
      projectFiles = next
      selectedPath = validPath
      newPathInput.value = ''
      renderProjectUI()
      fileEditor.focus()
    } catch (error) {
      setProjectError(error instanceof Error ? error.message : 'Invalid file path.')
    }
  })

  fileEditor.addEventListener('input', () => {
    if (!selectedPath) return
    const val = fileEditor.value
    if (val.includes('\0')) {
      setProjectError('File content must not contain NUL bytes.')
      return
    }
    const candidate = projectFiles.map((f) => (f.path === selectedPath ? { path: f.path, content: val } : f))
    try {
      validateCodingProject(candidate)
      projectFiles = candidate
      setProjectError('')
      const totalChars = projectFiles.reduce((sum, f) => sum + f.content.length, 0)
      projectMeta.textContent = `${projectFiles.length} / ${MAX_CODING_FILES} files · ${totalChars.toLocaleString('en-US')} / ${MAX_CODING_TOTAL_CHARS.toLocaleString('en-US')} chars`
    } catch (error) {
      setProjectError(error instanceof Error ? error.message : 'File exceeds project limits.')
    }
  })

  langSelect.addEventListener('change', () => {
    setSandboxError('')
    refreshSandboxSelectors(null)
  })

  runSandboxBtn.addEventListener('click', () => {
    if (sandboxRunning) return
    setSandboxError('')
    const language = (langSelect.value === 'node' ? 'node' : 'python') as CodingLanguage
    const entrypoint = entrySelect.value
    if (!entrypoint) {
      setSandboxError(`Add a runnable ${language === 'python' ? '.py' : '.js/.mjs'} file first.`)
      return
    }
    try {
      validateCodingProject(projectFiles)
    } catch (error) {
      setSandboxError(error instanceof Error ? error.message : 'Project validation failed.')
      return
    }

    sandboxRunning = true
    runSandboxBtn.disabled = true
    runSandboxBtn.textContent = 'Running…'

    void (async () => {
      try {
        const result = await postSandboxRun(language, entrypoint, projectFiles)
        sandboxOutput.hidden = false
        sandboxOutput.replaceChildren()
        const statusText = result.timed_out
          ? `Timed out (10s limit) · ${result.duration_ms} ms`
          : `Exit code ${result.exit_code ?? 'null'} · ${result.duration_ms} ms`
        sandboxOutput.append(
          el('p', statusText, result.timed_out || result.exit_code !== 0 ? 'coding-run-status-err' : 'coding-run-status-ok'),
        )
        if (result.truncated) {
          sandboxOutput.append(el('p', 'Output exceeded the 64 KiB stream cap and was truncated.', 'muted'))
        }
        sandboxOutput.append(
          el('p', 'stdout', 'muted coding-compare-label'),
          el('pre', result.stdout || '(empty)', 'coding-pre'),
          el('p', 'stderr', 'muted coding-compare-label'),
          el('pre', result.stderr || '(empty)', 'coding-pre'),
        )
      } catch (error) {
        setSandboxError(error instanceof Error ? error.message : 'Sandbox run failed.')
      } finally {
        sandboxRunning = false
        runSandboxBtn.textContent = 'Run in sandbox'
        refreshSandboxSelectors(null)
      }
    })()
  })

  stopWaitingBtn.addEventListener('click', () => {
    if (!turnRunning) return
    activeTurnToken += 1
    activeTurnAbort?.abort()
    activeTurnAbort = undefined
    turnRunning = false
    sendBtn.disabled = false
    stopWaitingBtn.hidden = true
    turnStatusArea.hidden = false
    turnStatusArea.replaceChildren(
      el(
        'p',
        'Stopped polling in this tab. The server job was not cancelled and may still finish in the background.',
        'muted',
      ),
    )
  })

  clearChatBtn.addEventListener('click', () => {
    if (turnRunning) return
    chatHistory = []
    resultArea.hidden = true
    resultArea.replaceChildren()
    turnStatusArea.hidden = true
    turnStatusArea.replaceChildren()
    setChatError('')
    renderHistory()
  })

  sendBtn.addEventListener('click', () => {
    if (turnRunning) return
    setChatError('')
    let req: CodingTurnRequest
    try {
      req = buildTurnRequest(messageInput.value, projectFiles, chatHistory)
    } catch (error) {
      setChatError(error instanceof Error ? error.message : 'Check your message and project files.')
      return
    }

    turnRunning = true
    sendBtn.disabled = true
    stopWaitingBtn.hidden = false
    activeTurnToken += 1
    const token = activeTurnToken
    const controller = new AbortController()
    activeTurnAbort = controller

    turnStatusArea.hidden = false
    turnStatusArea.replaceChildren(el('p', 'Submitting coding turn to Veriforge…', 'muted'))

    void (async () => {
      try {
        let job = await postCodingTurn(req, controller.signal)
        if (token !== activeTurnToken) return

        let polls = 0
        while (job.status === 'queued' || job.status === 'running') {
          if (polls >= MAX_POLL_ATTEMPTS) {
            throw new Error('Stopped polling after 10 minutes. The server job may still finish in the background.')
          }
          turnStatusArea.replaceChildren(
            el('p', `Status: ${job.status} (job ${job.job_id}). Waiting for model response…`, 'muted'),
          )
          await abortableSleep(POLL_INTERVAL_MS, controller.signal)
          if (token !== activeTurnToken) return
          job = await getCodingTurn(job.job_id, controller.signal)
          if (token !== activeTurnToken) return
          polls += 1
        }

        turnStatusArea.hidden = true
        turnStatusArea.replaceChildren()

        if (job.status === 'failed') {
          const detail = job.error ? `${job.error.message} (${job.error.code})` : 'Coding turn failed.'
          setChatError(detail)
          return
        }

        chatHistory = [
          ...chatHistory,
          { role: 'user' as const, content: req.message },
          { role: 'assistant' as const, content: job.reply ?? '' },
        ].slice(-MAX_CODING_HISTORY_ITEMS)
        messageInput.value = ''
        renderHistory()
        renderCompletedTurn(job)
      } catch (error) {
        if (token !== activeTurnToken || controller.signal.aborted) return
        turnStatusArea.hidden = true
        turnStatusArea.replaceChildren()
        setChatError(error instanceof Error ? error.message : 'Coding turn failed.')
      } finally {
        if (token === activeTurnToken) {
          turnRunning = false
          sendBtn.disabled = false
          stopWaitingBtn.hidden = true
          activeTurnAbort = undefined
        }
      }
    })()
  })

  renderProjectUI()
  renderHistory()
}

function installCodingAgentStyle(): void {
  if (document.querySelector('style[data-veriforge-coding-agent]')) return
  const style = document.createElement('style')
  style.dataset.veriforgeCodingAgent = ''
  style.textContent = [
    '.coding-agent-section{margin-top:36px;padding-top:28px;border-top:1px solid #223044}',
    '.coding-agent-section [hidden]{display:none!important}',
    '.coding-agent-header{max-width:860px;margin-bottom:20px}',
    '.coding-eyebrow{color:#79d7c5;font-size:.76rem;font-weight:700;letter-spacing:.08em;margin:0 0 8px}',
    '.coding-agent-header h2{font-size:clamp(1.5rem,3.4vw,2.2rem);margin:0 0 10px;letter-spacing:-.03em}',
    '.coding-disclosure{line-height:1.55;margin:0}',
    '.coding-agent-grid{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1.1fr);gap:20px;align-items:start}',
    '.coding-project-panel,.coding-chat-panel{margin-top:0;min-width:0;max-width:100%}',
    '.coding-panel-title{font-size:1.15rem;margin:0 0 12px}',
    '.coding-sub-heading{font-size:.92rem;margin:14px 0 8px;color:#d5dfec}',
    '.coding-file-controls{display:flex;flex-wrap:wrap;gap:8px;align-items:center}',
    '.coding-path-input{flex:1 1 170px;min-width:0;background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font:.82rem ui-monospace,monospace;padding:7px 10px}',
    '.coding-meta{margin:8px 0 0;font-size:.8rem}',
    '.coding-file-list{list-style:none;margin:12px 0;padding:0;display:flex;flex-direction:column;gap:6px;max-height:180px;overflow:auto}',
    '.coding-file-item{display:flex;align-items:center;justify-content:space-between;gap:8px;background:#0a0e17;border:1px solid #223044;border-radius:8px;padding:6px 8px}',
    '.coding-file-item.selected{border-color:#79d7c5;background:#112331}',
    '.coding-file-select{flex:1;min-width:0;text-align:left;background:none;border:0;color:#e8edf5;cursor:pointer;font:.8rem ui-monospace,monospace;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}',
    '.coding-file-remove{background:none;border:1px solid #48303a;border-radius:6px;color:#ff9b9b;cursor:pointer;font-size:.74rem;padding:3px 8px}',
    '.coding-empty-files,.coding-empty-chat{font-size:.84rem;margin:6px 0}',
    '.coding-editor-header{margin:10px 0 6px}',
    '.coding-file-editor{width:100%;min-width:0;height:220px;box-sizing:border-box;background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font:12.5px/19px ui-monospace,SFMono-Regular,Menlo,monospace;padding:10px;resize:vertical;white-space:pre;overflow:auto}',
    '.coding-sandbox-box{margin-top:16px;padding-top:12px;border-top:1px solid #223044}',
    '.coding-sandbox-row{display:flex;flex-wrap:wrap;gap:8px;align-items:center}',
    '.coding-select{background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font-size:.82rem;padding:7px 10px}',
    '.coding-entry-select{flex:1 1 160px;min-width:0;font-family:ui-monospace,monospace}',
    '.coding-sandbox-output{margin-top:12px;padding:10px;background:#0a0e17;border:1px solid #223044;border-radius:8px}',
    '.coding-run-status-ok{color:#78e2b4;font-weight:700;margin:0 0 8px;font-size:.84rem}',
    '.coding-run-status-err{color:#ff9b9b;font-weight:700;margin:0 0 8px;font-size:.84rem}',
    '.coding-history-list{display:flex;flex-direction:column;gap:10px;max-height:280px;overflow:auto;margin-bottom:12px}',
    '.coding-bubble{border:1px solid #223044;border-radius:8px;padding:10px 12px;background:#0a0e17}',
    '.coding-bubble-user{border-color:#2a4560;background:#101d2d}',
    '.coding-bubble-assistant{border-color:#244841;background:#0d1e20}',
    '.coding-bubble-role{display:block;font-size:.72rem;font-weight:700;text-transform:uppercase;letter-spacing:.06em;color:#79d7c5;margin-bottom:4px}',
    '.coding-bubble-body{margin:0;white-space:pre-wrap;overflow-wrap:anywhere;line-height:1.5;font-size:.88rem}',
    '.coding-status-area{margin:10px 0;padding:10px 12px;border:1px solid #2a3a50;border-radius:8px;background:#0d1422}',
    '.coding-result-area{margin:10px 0 14px;padding:12px;border:1px solid #26384e;border-radius:10px;background:#0c1320}',
    '.coding-result-meta{margin:0 0 8px;font-size:.78rem}',
    '.coding-plan-list{margin:0;padding-left:20px;line-height:1.5;font-size:.86rem}',
    '.coding-chip-row{display:flex;flex-wrap:wrap;gap:6px}',
    '.coding-chip{background:#122436;border:1px solid #2d4b6a;color:#c7ddf2;font-size:.74rem}',
    '.coding-run-proposal{margin:10px 0 0;color:#79d7c5;font:.82rem ui-monospace,monospace}',
    '.coding-write-card{border:1px solid #223044;border-radius:8px;padding:10px;margin-top:8px;background:#0a0e17}',
    '.coding-write-header{display:flex;flex-wrap:wrap;align-items:center;gap:8px}',
    '.coding-action-create{border:1px solid #2c5c4d;color:#78e2b4;background:#12362d}',
    '.coding-action-update{border:1px solid #5c4d25;color:#f6cd74;background:#262012}',
    '.coding-diff-counts{font-size:.78rem}',
    '.coding-compare-wrap{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:10px;margin-top:10px}',
    '.coding-compare-col{min-width:0}',
    '.coding-compare-label{margin:0 0 4px;font-size:.74rem}',
    '.coding-pre{margin:0;padding:10px;background:#070b12;border:1px solid #1e2c3f;border-radius:6px;font:12px/18px ui-monospace,SFMono-Regular,Menlo,monospace;overflow:auto;max-height:240px;white-space:pre-wrap;overflow-wrap:anywhere}',
    '.coding-write-actions{display:flex;flex-wrap:wrap;align-items:center;gap:10px;margin-top:12px}',
    '.coding-composer{margin-top:12px}',
    '.coding-message-input{width:100%;min-width:0;box-sizing:border-box;background:#0a0e17;border:1px solid #355272;border-radius:8px;color:#e8edf5;font:inherit;padding:10px 12px;resize:vertical}',
    '.coding-composer-actions{display:flex;flex-wrap:wrap;gap:8px;margin-top:10px}',
    '@media(max-width:960px){.coding-agent-grid,.coding-compare-wrap{grid-template-columns:minmax(0,1fr)}}',
  ].join('')
  document.head.appendChild(style)
}
