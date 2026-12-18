import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  computeTriageSummary,
  filterTriageItems,
  isSafeGitHubPrUrl,
  isValidTriageRepo,
  mountTriagePage,
  parseTriageDeleteResponse,
  parseTriageItemResponse,
  parseTriageListResponse,
  TriageApiError,
  validateCreateTriageDraft,
  type TriageItem,
  type TriageListPayload,
} from './triage-page'

const triageCss = readFileSync(new URL('./styles/triage.css', import.meta.url), 'utf-8')
const triageSource = readFileSync(new URL('./triage-page.ts', import.meta.url), 'utf-8')

type FakeEvent = {
  type: string
  defaultPrevented: boolean
  preventDefault: () => void
}
type Listener = (event: FakeEvent) => void

class StubText {
  textValue: string
  constructor(text: string) {
    this.textValue = text
  }
  get textContent(): string {
    return this.textValue
  }
}

class StubEl {
  readonly tagName: string
  className = ''
  id = ''
  name = ''
  type = ''
  value = ''
  placeholder = ''
  htmlFor = ''
  href = ''
  target = ''
  rel = ''
  hidden = false
  disabled = false
  selected = false
  tabIndex = 0
  noValidate = false
  selectionStart: number | null = null
  selectionEnd: number | null = null
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: Array<StubEl | StubText> = []
  private _text = ''
  private listeners = new Map<string, Set<Listener>>()
  private readonly onFocus?: (el: StubEl) => void

  constructor(tag: string, onFocus?: (el: StubEl) => void) {
    this.tagName = tag.toUpperCase()
    this.onFocus = onFocus
  }

  get textContent(): string {
    if (this.children.length === 0) return this._text
    return this._text + this.children.map((c) => c.textContent).join('')
  }

  set textContent(val: string) {
    this._text = val
    this.children = []
  }

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, value)
    if (name === 'id') this.id = value
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  append(...nodes: Array<StubEl | StubText | string>): void {
    for (const n of nodes) {
      if (typeof n === 'string') this.children.push(new StubText(n))
      else this.children.push(n)
    }
  }

  replaceChildren(...nodes: Array<StubEl | StubText | string>): void {
    this.children = []
    this._text = ''
    this.append(...nodes)
  }

  contains(target: unknown): boolean {
    if (target === this) return true
    for (const child of this.children) {
      if (child instanceof StubEl && child.contains(target)) return true
    }
    return false
  }

  focus(): void {
    this.onFocus?.(this)
  }

  setSelectionRange(start: number, end: number): void {
    this.selectionStart = start
    this.selectionEnd = end
  }

  addEventListener(type: string, listener: Listener, opts?: { signal?: AbortSignal }): void {
    if (opts?.signal?.aborted) return
    let set = this.listeners.get(type)
    if (!set) {
      set = new Set()
      this.listeners.set(type, set)
    }
    set.add(listener)
    opts?.signal?.addEventListener('abort', () => set?.delete(listener))
  }

  dispatch(type: string): FakeEvent {
    const evt: FakeEvent = {
      type,
      defaultPrevented: false,
      preventDefault() {
        evt.defaultPrevented = true
      },
    }
    for (const listener of this.listeners.get(type) ?? []) {
      listener(evt)
    }
    return evt
  }

  click(): FakeEvent {
    return this.dispatch('click')
  }

  submit(): FakeEvent {
    return this.dispatch('submit')
  }

  findAll(predicate: (el: StubEl) => boolean): StubEl[] {
    const out: StubEl[] = []
    const walk = (node: StubEl): void => {
      if (predicate(node)) out.push(node)
      for (const child of node.children) {
        if (child instanceof StubEl) walk(child)
      }
    }
    walk(this)
    return out
  }
}

async function flushMicrotasks(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve()
  }
  await new Promise<void>((resolve) => setTimeout(resolve, 0))
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve()
  }
}

async function withFakeDom<T>(
  fn: (root: StubEl, getActiveElement: () => StubEl | null) => Promise<T> | T,
): Promise<T> {
  const prevDoc = globalThis.document
  let activeElement: StubEl | null = null
  const onFocus = (el: StubEl): void => {
    activeElement = el
  }
  const fakeDoc = {
    get activeElement() {
      return activeElement
    },
    createElement: (tag: string) => new StubEl(tag, onFocus),
    createTextNode: (text: string) => new StubText(text),
  }
  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  const root = new StubEl('div', onFocus)
  try {
    return await fn(root, () => activeElement)
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = prevDoc
  }
}

function makeItem(overrides: Partial<TriageItem> = {}): TriageItem {
  return {
    id: 'tri_1',
    title: 'Unsanitized SQL parameter in billing query',
    repository: 'veriforge/core',
    pull_request: '#142',
    pull_request_url: 'https://github.com/veriforge/core/pull/142',
    severity: 'critical',
    priority: 'p0',
    status: 'open',
    assignee: '@alice',
    notes: 'Reproduce via /v1/billing/export endpoint.',
    source: 'review',
    created_at: '2026-12-10T10:00:00Z',
    updated_at: '2026-12-10T11:00:00Z',
    ...overrides,
  }
}

function makeListPayload(items: readonly TriageItem[]): TriageListPayload {
  return {
    items,
    summary: computeTriageSummary(items),
  }
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

describe('triage-page validation and runtime parsing', () => {
  it('validates GitHub owner/repo names and rejects traversal or malformed segments', () => {
    expect(isValidTriageRepo('veriforge/core')).toBe(true)
    expect(isValidTriageRepo('acme-org/api.service_v2')).toBe(true)
    expect(isValidTriageRepo('')).toBe(false)
    expect(isValidTriageRepo('veriforge')).toBe(false)
    expect(isValidTriageRepo('veriforge/..')).toBe(false)
    expect(isValidTriageRepo('veriforge/.hidden')).toBe(false)
    expect(isValidTriageRepo('veriforge/trailing.')).toBe(false)
    expect(isValidTriageRepo('a/b/c')).toBe(false)
    expect(isValidTriageRepo('-bad/repo')).toBe(false)
    expect(isValidTriageRepo('bad-/repo')).toBe(false)
    expect(isValidTriageRepo('bad--owner/repo')).toBe(false)
  })

  it('allows only strict https://github.com/<owner>/<repo>/pull/<num> PR URLs (case-insensitive scheme/host)', () => {
    expect(isSafeGitHubPrUrl('https://github.com/veriforge/core/pull/142')).toBe(true)
    expect(isSafeGitHubPrUrl('HTTPS://GITHUB.COM/veriforge/core/pull/142')).toBe(true)
    expect(isSafeGitHubPrUrl('https://github.com/veriforge/core/pull/9/')).toBe(true)
    expect(isSafeGitHubPrUrl('https://bad--owner/core/pull/9')).toBe(false)
    expect(isSafeGitHubPrUrl('https://github.com/bad-/core/pull/9')).toBe(false)
    expect(isSafeGitHubPrUrl('http://github.com/veriforge/core/pull/142')).toBe(false)
    expect(isSafeGitHubPrUrl('javascript:alert(1)')).toBe(false)
    expect(isSafeGitHubPrUrl('data:text/html,<script>alert(1)</script>')).toBe(false)
    expect(isSafeGitHubPrUrl('https://evil.com/veriforge/core/pull/142')).toBe(false)
    expect(isSafeGitHubPrUrl('https://github.com.evil.com/veriforge/core/pull/142')).toBe(false)
    expect(isSafeGitHubPrUrl('https://user@github.com/veriforge/core/pull/142')).toBe(false)
    expect(isSafeGitHubPrUrl('https://github.com/veriforge/core/pull/0')).toBe(false)
    expect(isSafeGitHubPrUrl('https://github.com/veriforge/../pull/12')).toBe(false)
    expect(isSafeGitHubPrUrl('https://github.com/veriforge/core/pull/12?foo=bar')).toBe(false)
  })

  it('rejects malformed list, item, and delete responses at runtime', () => {
    expect(() => parseTriageListResponse(null)).toThrow(TriageApiError)
    expect(() => parseTriageListResponse({})).toThrow(TriageApiError)
    expect(() => parseTriageListResponse({ items: 'bad' })).toThrow(TriageApiError)
    expect(() => parseTriageItemResponse({ item: { id: 'only-id' } })).toThrow(TriageApiError)
    expect(() => parseTriageDeleteResponse({ deleted: false })).toThrow(TriageApiError)

    const parsed = parseTriageListResponse({
      items: [
        makeItem({
          id: 'tri_ok',
          pull_request_url: 'javascript:alert(1)',
        }),
        { id: 'tri_bad', title: 'Missing fields', severity: 'bogus' },
      ],
      summary: 'invalid-summary',
    })
    expect(parsed.items).toHaveLength(1)
    expect(parsed.items[0]!.id).toBe('tri_ok')
    expect(parsed.items[0]!.pull_request_url).toBeUndefined()
    expect(parsed.summary).toEqual({
      open: 1,
      in_progress: 0,
      resolved: 0,
      dismissed: 0,
      high_priority: 1,
    })
  })

  it('validates create triage form drafts cleanly', () => {
    const missingTitle = validateCreateTriageDraft({
      title: '   ',
      repository: 'veriforge/core',
      pull_request: '',
      pull_request_url: '',
      severity: 'high',
      priority: 'p1',
      assignee: '',
      notes: '',
    })
    expect(missingTitle.ok).toBe(false)

    const badRepo = validateCreateTriageDraft({
      title: 'Token leak',
      repository: 'not-a-repo',
      pull_request: '',
      pull_request_url: '',
      severity: 'high',
      priority: 'p1',
      assignee: '',
      notes: '',
    })
    expect(badRepo.ok).toBe(false)

    const badPrUrl = validateCreateTriageDraft({
      title: 'Token leak',
      repository: 'veriforge/core',
      pull_request: '#7',
      pull_request_url: 'javascript:alert(1)',
      severity: 'high',
      priority: 'p1',
      assignee: '',
      notes: '',
    })
    expect(badPrUrl.ok).toBe(false)

    const valid = validateCreateTriageDraft({
      title: '  Token leak in logs  ',
      repository: ' veriforge/core ',
      pull_request: ' #77 ',
      pull_request_url: 'https://github.com/veriforge/core/pull/77',
      severity: 'critical',
      priority: 'p0',
      assignee: ' @bob ',
      notes: ' Mask auth headers ',
    })
    expect(valid).toEqual({
      ok: true,
      payload: {
        title: 'Token leak in logs',
        repository: 'veriforge/core',
        pull_request: '#77',
        pull_request_url: 'https://github.com/veriforge/core/pull/77',
        severity: 'critical',
        priority: 'p0',
        assignee: '@bob',
        notes: 'Mask auth headers',
      },
    })
  })

  it('filters items by status, priority, and case-insensitive search across title, repo, and assignee', () => {
    const items = [
      makeItem({ id: '1', title: 'SQL injection', repository: 'acme/api', assignee: '@alice', status: 'open', priority: 'p0' }),
      makeItem({ id: '2', title: 'Race condition', repository: 'acme/worker', assignee: '@bob', status: 'in_progress', priority: 'p1' }),
      makeItem({ id: '3', title: 'Memory leak', repository: 'veriforge/core', assignee: '@carol', status: 'resolved', priority: 'p2' }),
    ]

    expect(filterTriageItems(items, { status: 'open', priority: 'all', search: '' }).map((i) => i.id)).toEqual(['1'])
    expect(filterTriageItems(items, { status: 'all', priority: 'p1', search: '' }).map((i) => i.id)).toEqual(['2'])
    expect(filterTriageItems(items, { status: 'all', priority: 'all', search: 'CAROL' }).map((i) => i.id)).toEqual(['3'])
    expect(filterTriageItems(items, { status: 'all', priority: 'all', search: 'acme/worker' }).map((i) => i.id)).toEqual(['2'])
    expect(filterTriageItems(items, { status: 'all', priority: 'all', search: 'sql' }).map((i) => i.id)).toEqual(['1'])
  })
})

describe('mountTriagePage live UI and CRUD flows', () => {
  it('fetches GET /v1/me/triage with credentials same-origin, renders clean header, view counts, and calm rows with zero tenant jargon', async () => {
    await withFakeDom(async (root) => {
      const requests: Array<{ url: string; init?: RequestInit }> = []
      const items = [
        makeItem({ id: 'tri_1', status: 'open', priority: 'p0', severity: 'critical' }),
        makeItem({ id: 'tri_2', title: 'Missing CSRF check', status: 'in_progress', priority: 'p1', severity: 'high', assignee: '@bob' }),
        makeItem({ id: 'tri_3', title: 'Fixed path traversal', status: 'resolved', priority: 'p2', severity: 'medium', assignee: '@carol' }),
      ]

      const fetchImpl: typeof fetch = async (input, init) => {
        requests.push({ url: String(input), init })
        return jsonResponse(makeListPayload(items))
      }

      const cleanup = mountTriagePage(root as unknown as HTMLElement, {
        fetchImpl,
      })

      expect(root.textContent).toContain('Loading triage queue')
      await flushMicrotasks()

      expect(requests).toHaveLength(1)
      expect(requests[0]!.url).toBe('/v1/me/triage')
      expect(requests[0]!.init?.method).toBe('GET')
      expect(requests[0]!.init?.credentials).toBe('same-origin')
      expect((requests[0]!.init?.headers as Record<string, string>)['Content-Type']).toBe(
        'application/json',
      )

      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe('Issues')
      expect(root.textContent).toContain('Prioritize, assign, and resolve pull request findings.')
      expect(root.textContent).not.toContain('Tenant Isolated')
      expect(root.textContent).not.toContain('isolated workspace')

      // No bulky KPI strip and no redundant Run PR Review header button
      expect(root.findAll((el) => el.dataset.kpi !== undefined)).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.action === 'run-pr-review')).toHaveLength(0)

      // 2-Column Left Views Rail (.vf-ds-split + .vf-ds-subnav) with Views heading and 4 preset view buttons + count pills
      const splitLayout = root.findAll((el) => el.className.includes('vf-ds-split'))
      expect(splitLayout).toHaveLength(1)
      const railHeading = root.findAll((el) => el.className.includes('vf-triage-rail-heading'))
      expect(railHeading).toHaveLength(1)
      expect(railHeading[0]!.textContent).toBe('Views')
      const subnav = root.findAll((el) => el.className.split(/\s+/).includes('vf-ds-subnav'))
      expect(subnav).toHaveLength(1)
      const subnavBtns = root.findAll((el) => el.className.split(/\s+/).includes('vf-ds-subnav-btn'))
      expect(subnavBtns).toHaveLength(4)

      const viewBtns = root.findAll((el) => el.dataset.savedView !== undefined)
      expect(viewBtns.map((b) => b.findAll((c) => c.className.includes('vf-triage-view-label'))[0]!.textContent)).toEqual([
        'Action Needed',
        'High / Critical',
        'Resolved',
        'All Items',
      ])
      expect(root.findAll((el) => el.dataset.savedView === 'action_needed')[0]!.textContent).toContain('2')
      expect(root.findAll((el) => el.dataset.savedView === 'high_critical')[0]!.textContent).toContain('2')
      expect(root.findAll((el) => el.dataset.savedView === 'resolved')[0]!.textContent).toContain('1')
      expect(root.findAll((el) => el.dataset.savedView === 'all')[0]!.textContent).toContain('3')

      // Right content pane toolbar (.vf-ds-toolbar) contains primary + New Issue button (.vf-ds-btn-primary)
      const toolbar = root.findAll((el) => el.className.includes('vf-ds-toolbar'))[0]!
      expect(toolbar).toBeDefined()
      const newIssueBtn = toolbar.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!
      expect(newIssueBtn.className).toContain('vf-ds-btn-primary')
      expect(newIssueBtn.textContent).toBe('+ New Issue')

      // Bordered table-wrap issue list with 4-bar severity meters (.vf-ds-sev-meter) and outline actions
      expect(root.findAll((el) => el.className.includes('vf-ds-table-wrap'))).toHaveLength(1)
      const cards = root.findAll((el) => el.dataset.triageId !== undefined && el.tagName === 'ARTICLE')
      expect(cards).toHaveLength(3)
      const sevMeters = root.findAll((el) => el.className.includes('vf-ds-sev-meter'))
      expect(sevMeters).toHaveLength(3)
      const sevSrLabels = root.findAll((el) => el.className.includes('vf-triage-sr-only'))
      expect(sevSrLabels.map((el) => el.textContent)).toEqual([
        'Critical severity',
        'Major severity',
        'Minor severity',
      ])
      const statusTexts = root.findAll((el) => el.className.includes('vf-triage-status-text'))
      expect(statusTexts).toHaveLength(3)
      // Zero heavy pill soup in rows
      expect(root.findAll((el) => el.className.includes('vf-triage-pill'))).toHaveLength(0)

      cleanup()
    })
  })

  it('filters by status select, priority select, and live search while preserving keyboard focus', async () => {
    await withFakeDom(async (root, getActiveElement) => {
      const items = [
        makeItem({ id: 'tri_1', title: 'SSRF in webhook fetcher', repository: 'veriforge/edge', assignee: '@alice', status: 'open', priority: 'p0' }),
        makeItem({ id: 'tri_2', title: 'Unhandled nil pointer', repository: 'veriforge/worker', assignee: '@bob', status: 'dismissed', priority: 'p2' }),
      ]
      const fetchImpl: typeof fetch = async () => jsonResponse(makeListPayload(items))

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      // Filter by Dismissed via Status <select> with focus on it
      const statusSelect = root.findAll((el) => el.id === 'vf-triage-filter-status')[0]!
      statusSelect.focus()
      statusSelect.value = 'dismissed'
      statusSelect.dispatch('change')

      expect(root.findAll((el) => el.tagName === 'ARTICLE' && Boolean(el.dataset.triageId))).toHaveLength(1)
      expect(root.textContent).toContain('Unhandled nil pointer')
      expect(getActiveElement()?.dataset.focusKey).toBe('filter-status-select')

      // Reset to All statuses and filter by P0 via Priority <select>
      const statusSelect2 = root.findAll((el) => el.id === 'vf-triage-filter-status')[0]!
      statusSelect2.value = 'all'
      statusSelect2.dispatch('change')

      const prioFilterSelect = root.findAll((el) => el.id === 'vf-triage-filter-priority')[0]!
      prioFilterSelect.value = 'p0'
      prioFilterSelect.dispatch('change')
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && Boolean(el.dataset.triageId))).toHaveLength(1)
      expect(root.textContent).toContain('SSRF in webhook fetcher')

      // Search with focus preservation
      const searchInput = root.findAll((el) => el.id === 'vf-triage-search')[0]!
      searchInput.focus()
      searchInput.value = 'nonexistent-query'
      searchInput.selectionStart = 17
      searchInput.selectionEnd = 17
      searchInput.dispatch('input')

      expect(root.findAll((el) => el.dataset.emptyState === 'filtered-empty')).toHaveLength(1)
      expect(getActiveElement()?.id).toBe('vf-triage-search')

      // Reset filters button restores everything
      root.findAll((el) => el.dataset.action === 'reset-filters')[0]!.click()
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && Boolean(el.dataset.triageId))).toHaveLength(2)

      cleanup()
    })
  })

  it('supports creating, patching status/priority, and deleting triage items via API', async () => {
    await withFakeDom(async (root) => {
      const calls: Array<{ method: string; url: string; body?: unknown }> = []
      const initialItem = makeItem({ id: 'tri_init', status: 'open', priority: 'p1' })

      const fetchImpl: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
        calls.push({ method, url, body })

        if (method === 'GET' && url === '/v1/me/triage') {
          return jsonResponse(makeListPayload([initialItem]))
        }
        if (method === 'POST' && url === '/v1/me/triage') {
          const created = makeItem({
            id: 'tri_new',
            title: body.title,
            repository: body.repository,
            severity: body.severity,
            priority: body.priority,
            assignee: body.assignee,
            notes: body.notes,
            status: 'open',
            source: 'manual',
          })
          return jsonResponse({ item: created }, 201)
        }
        if (method === 'PATCH' && url === '/v1/me/triage/tri_new') {
          const updated = makeItem({
            id: 'tri_new',
            title: 'Auth bypass in middleware',
            repository: 'veriforge/api',
            severity: 'critical',
            priority: body.priority ?? 'p0',
            status: body.status ?? 'in_progress',
            source: 'manual',
          })
          return jsonResponse({ item: updated }, 200)
        }
        if (method === 'DELETE' && url === '/v1/me/triage/tri_init') {
          return jsonResponse({ deleted: true }, 200)
        }
        return jsonResponse({ error: 'Not found' }, 404)
      }

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      // Collapsible form starts hidden
      const createPanelBefore = root.findAll((el) => el.id === 'vf-triage-create-panel')[0]!
      expect(createPanelBefore.hidden).toBe(true)

      // Open create form (+ New Issue) and verify Cancel collapses it cleanly
      const toggleBtn = root.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!
      expect(toggleBtn.textContent).toBe('+ New Issue')
      toggleBtn.click()
      expect(root.findAll((el) => el.id === 'vf-triage-create-panel')[0]!.hidden).toBe(false)
      root.findAll((el) => el.dataset.action === 'cancel-create')[0]!.click()
      expect(root.findAll((el) => el.id === 'vf-triage-create-panel')[0]!.hidden).toBe(true)

      // Re-open create form
      root.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!.click()
      const createPanelOpen = root.findAll((el) => el.id === 'vf-triage-create-panel')[0]!
      expect(createPanelOpen.hidden).toBe(false)

      // Submitting empty form triggers client validation without POST
      const form = root.findAll((el) => el.dataset.form === 'create-triage')[0]!
      form.submit()
      const errBanner = root.findAll((el) => el.dataset.role === 'create-error')[0]!
      expect(errBanner.hidden).toBe(false)
      expect(errBanner.textContent).toContain('Title is required')
      expect(calls.filter((c) => c.method === 'POST')).toHaveLength(0)

      // Fill valid form and submit
      root.findAll((el) => el.id === 'vf-triage-title')[0]!.value = 'Auth bypass in middleware'
      root.findAll((el) => el.id === 'vf-triage-repo')[0]!.value = 'veriforge/api'
      root.findAll((el) => el.id === 'vf-triage-severity')[0]!.value = 'critical'
      root.findAll((el) => el.id === 'vf-triage-priority')[0]!.value = 'p0'
      root.findAll((el) => el.id === 'vf-triage-assignee')[0]!.value = '@dana'
      root.findAll((el) => el.id === 'vf-triage-notes')[0]!.value = 'Check JWT audience validation'
      root.findAll((el) => el.dataset.form === 'create-triage')[0]!.submit()
      await flushMicrotasks()

      const postCall = calls.find((c) => c.method === 'POST')!
      expect(postCall.url).toBe('/v1/me/triage')
      expect(postCall.body).toEqual({
        title: 'Auth bypass in middleware',
        repository: 'veriforge/api',
        severity: 'critical',
        priority: 'p0',
        assignee: '@dana',
        notes: 'Check JWT audience validation',
      })
      expect(root.findAll((el) => el.id === 'vf-triage-create-panel')[0]!.hidden).toBe(true)
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && Boolean(el.dataset.triageId))).toHaveLength(2)

      // Quick action: Start -> PATCH { status: 'in_progress' }
      const startBtn = root.findAll(
        (el) => el.dataset.action === 'start' && el.dataset.triageId === 'tri_new',
      )[0]!
      startBtn.click()
      await flushMicrotasks()

      const patchStatusCall = calls.find((c) => c.method === 'PATCH')!
      expect(patchStatusCall.url).toBe('/v1/me/triage/tri_new')
      expect(patchStatusCall.body).toEqual({ status: 'in_progress' })

      // Inline priority select -> PATCH { priority: 'p2' }
      const prioSelect = root.findAll(
        (el) => el.dataset.action === 'change-priority' && el.dataset.triageId === 'tri_new',
      )[0]!
      prioSelect.value = 'p2'
      prioSelect.dispatch('change')
      await flushMicrotasks()

      const patchPrioCalls = calls.filter((c) => c.method === 'PATCH')
      expect(patchPrioCalls).toHaveLength(2)
      expect(patchPrioCalls[1]!.body).toEqual({ priority: 'p2' })

      // Delete initial item -> DELETE /v1/me/triage/tri_init
      const delBtn = root.findAll(
        (el) => el.dataset.action === 'delete' && el.dataset.triageId === 'tri_init',
      )[0]!
      delBtn.click()
      await flushMicrotasks()

      expect(calls.some((c) => c.method === 'DELETE' && c.url === '/v1/me/triage/tri_init')).toBe(true)
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && Boolean(el.dataset.triageId))).toHaveLength(1)

      cleanup()
    })
  })

  it('renders clean empty state and supports Run PR Review and New Triage Item actions', async () => {
    await withFakeDom(async (root) => {
      const navigated: string[] = []
      const fetchImpl: typeof fetch = async () => jsonResponse(makeListPayload([]))

      const cleanup = mountTriagePage(root as unknown as HTMLElement, {
        fetchImpl,
        onNavigate: (path) => navigated.push(path),
      })
      await flushMicrotasks()

      expect(root.findAll((el) => el.dataset.emptyState === 'queue-empty')).toHaveLength(1)
      root.findAll((el) => el.dataset.action === 'empty-run-review')[0]!.click()
      expect(navigated).toEqual(['/review'])

      root.findAll((el) => el.dataset.action === 'empty-add-item')[0]!.click()
      expect(root.findAll((el) => el.id === 'vf-triage-create-panel')[0]!.hidden).toBe(false)

      cleanup()
    })
  })

  it('prevents XSS in rendered fields and strips unsafe pull_request_url links', async () => {
    await withFakeDom(async (root) => {
      const xssItem = makeItem({
        id: 'tri_xss',
        title: '<img src=x onerror=alert(1)>',
        repository: 'veriforge/core',
        pull_request: '<script>alert(2)</script>',
        pull_request_url: 'javascript:alert(3)',
        assignee: '<svg onload=alert(4)>',
        notes: '<b>bold?</b>',
      })
      const fetchImpl: typeof fetch = async () => jsonResponse(makeListPayload([xssItem]))

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      // Rendered safely as textContent, no script/img elements created, and no unsafe PR link
      expect(root.findAll((el) => el.tagName === 'SCRIPT' || el.tagName === 'IMG')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.role === 'pr-link')).toHaveLength(0)
      const allLinks = root.findAll((el) => el.tagName === 'A')
      for (const link of allLinks) {
        expect(link.href.startsWith('https://github.com/')).toBe(true)
      }
      expect(root.textContent).toContain('<img src=x onerror=alert(1)>')
      expect(root.textContent).toContain('<svg onload=alert(4)>')

      // Static source check: zero innerHTML anywhere in triage-page.ts
      expect(triageSource).not.toMatch(/innerHTML|outerHTML|insertAdjacentHTML/)

      cleanup()
    })
  })

  it('guards against stale concurrent GET responses using monotonic loadEpoch', async () => {
    await withFakeDom(async (root) => {
      const pending: Array<{ resolve: (res: Response) => void; reject: (err: unknown) => void }> = []
      const fetchImpl: typeof fetch = async () =>
        new Promise<Response>((resolve, reject) => {
          pending.push({ resolve, reject })
        })

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      expect(pending).toHaveLength(1)

      // Resolve initial load so Refresh stays enabled in silent mode
      pending[0]!.resolve(jsonResponse(makeListPayload([makeItem({ id: 'tri_0', title: 'Initial snapshot' })])))
      await flushMicrotasks()
      expect(root.textContent).toContain('Initial snapshot')

      // Trigger two overlapping concurrent refreshes: GET #2 (slow/stale) and GET #3 (fast/latest)
      const refreshBtn = root.findAll((el) => el.dataset.action === 'refresh-triage')[0]!
      refreshBtn.click()
      refreshBtn.click()
      expect(pending).toHaveLength(3)

      // Resolve newer GET #3 FIRST
      pending[2]!.resolve(jsonResponse(makeListPayload([makeItem({ id: 'tri_latest', title: 'Fresh latest queue' })])))
      await flushMicrotasks()
      expect(root.textContent).toContain('Fresh latest queue')

      // Now resolve older/stale GET #2 AFTER GET #3 — monotonic loadEpoch must discard it
      pending[1]!.resolve(jsonResponse(makeListPayload([makeItem({ id: 'tri_stale', title: 'Stale outdated queue' })])))
      await flushMicrotasks()
      expect(root.textContent).toContain('Fresh latest queue')
      expect(root.textContent).not.toContain('Stale outdated queue')

      // Even if a stale request fails late, it must not overwrite fresh state
      const refreshBtn2 = root.findAll((el) => el.dataset.action === 'refresh-triage')[0]!
      refreshBtn2.click()
      refreshBtn2.click()
      expect(pending).toHaveLength(5)
      pending[4]!.resolve(jsonResponse(makeListPayload([makeItem({ id: 'tri_v4', title: 'Newest queue v4' })])))
      await flushMicrotasks()
      pending[3]!.reject(new Error('stale network failure'))
      await flushMicrotasks()
      expect(root.textContent).toContain('Newest queue v4')
      expect(root.textContent).not.toContain('Unable to load triage queue')

      cleanup()
    })

    // Also verify load-error retry flow
    await withFakeDom(async (root) => {
      let attempt = 0
      const fetchImpl: typeof fetch = async () => {
        attempt += 1
        if (attempt === 1) {
          return jsonResponse({ error: 'Upstream unavailable' }, 503)
        }
        return jsonResponse(makeListPayload([makeItem({ id: 'tri_rec', title: 'Recovered triage item' })]))
      }

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()
      expect(root.textContent).toContain('Unable to load triage queue')
      expect(root.textContent).toContain('Upstream unavailable')

      root.findAll((el) => el.dataset.action === 'retry-load')[0]!.click()
      await flushMicrotasks()
      expect(root.textContent).toContain('Recovered triage item')

      cleanup()
    })
  })

  it('registers at most one abort listener on options.signal across re-renders and respects abort', async () => {
    await withFakeDom(async (root) => {
      const externalController = new AbortController()
      let addCount = 0
      const origAdd = externalController.signal.addEventListener.bind(externalController.signal)
      externalController.signal.addEventListener = ((
        type: string,
        listener: EventListenerOrEventListenerObject,
        opts?: boolean | AddEventListenerOptions,
      ) => {
        if (type === 'abort') addCount += 1
        return origAdd(type, listener, opts)
      }) as typeof externalController.signal.addEventListener

      const fetchImpl: typeof fetch = async () =>
        jsonResponse(
          makeListPayload([
            makeItem({ id: 'tri_1', status: 'open' }),
            makeItem({ id: 'tri_2', status: 'resolved' }),
          ]),
        )

      const cleanup = mountTriagePage(root as unknown as HTMLElement, {
        fetchImpl,
        signal: externalController.signal,
      })
      await flushMicrotasks()

      // Trigger multiple re-renders via views and form toggle
      root.findAll((el) => el.dataset.savedView === 'action_needed')[0]!.click()
      root.findAll((el) => el.dataset.savedView === 'resolved')[0]!.click()
      root.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!.click()
      root.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!.click()

      expect(addCount).toBe(1)

      // Aborting external signal disables subsequent renders
      externalController.abort()
      cleanup()
    })
  })

  it('clears loading state when create/mutation supersedes an in-flight GET load', async () => {
    await withFakeDom(async (root) => {
      const postResolvers: Array<(res: Response) => void> = []
      const staleGetResolvers: Array<(res: Response) => void> = []
      let getCalls = 0

      const fetchImpl: typeof fetch = async (input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') {
          getCalls += 1
          if (getCalls === 1) {
            return jsonResponse(makeListPayload([]))
          }
          return new Promise<Response>((resolve) => {
            staleGetResolvers.push(resolve)
          })
        }
        if (method === 'POST' && String(input) === '/v1/me/triage') {
          return new Promise<Response>((resolve) => {
            postResolvers.push(resolve)
          })
        }
        return jsonResponse({ error: 'unexpected' }, 500)
      }

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      // Open create form and submit POST (kept pending)
      root.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!.click()
      root.findAll((el) => el.id === 'vf-triage-title')[0]!.value = 'Created during refresh'
      root.findAll((el) => el.id === 'vf-triage-repo')[0]!.value = 'veriforge/core'
      root.findAll((el) => el.dataset.form === 'create-triage')[0]!.submit()

      // Trigger non-silent refresh while queue is empty -> enters loading=true with GET #2 pending
      root.findAll((el) => el.dataset.action === 'refresh-triage')[0]!.click()
      expect(root.textContent).toContain('Loading triage queue')

      // Resolve POST -> must immediately clear loading=false and show created item
      postResolvers[0]!(
        jsonResponse(
          {
            item: makeItem({
              id: 'tri_created',
              title: 'Created during refresh',
              repository: 'veriforge/core',
            }),
          },
          201,
        ),
      )
      await flushMicrotasks()

      expect(root.textContent).not.toContain('Loading triage queue')
      expect(root.textContent).toContain('Created during refresh')

      // Stale GET #2 resolves later -> must be ignored without reverting state
      staleGetResolvers[0]!(jsonResponse(makeListPayload([])))
      await flushMicrotasks()
      expect(root.textContent).toContain('Created during refresh')

      cleanup()
    })
  })

  it('moves focus to next item or heading fallback when focused item is deleted or form is hidden, and handles malformed focus keys safely', async () => {
    await withFakeDom(async (root, getActiveElement) => {
      const items = [
        makeItem({ id: 'tri_1', title: 'First finding', status: 'open' }),
        makeItem({ id: 'tri_2', title: 'Second finding', status: 'open' }),
      ]
      const fetchImpl: typeof fetch = async (input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') return jsonResponse(makeListPayload(items))
        if (method === 'DELETE') return jsonResponse({ deleted: true })
        return jsonResponse({ error: 'unexpected' }, 500)
      }

      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      // Verify item-specific accessible aria-labels on action buttons
      const startBtn = root.findAll(
        (el) => el.dataset.action === 'start' && el.dataset.triageId === 'tri_1',
      )[0]!
      const delBtn1 = root.findAll(
        (el) => el.dataset.action === 'delete' && el.dataset.triageId === 'tri_1',
      )[0]!
      expect(startBtn.getAttribute('aria-label')).toBe('Start: First finding')
      expect(delBtn1.getAttribute('aria-label')).toBe('Delete: First finding')

      // Focus Delete on item 1 and delete it -> focus must fall back to item 2 interactive control
      delBtn1.focus()
      delBtn1.click()
      await flushMicrotasks()
      expect(getActiveElement()?.dataset.triageId).toBe('tri_2')

      // Focus Delete on the last remaining item (item 2) and delete -> focus falls back to h1 heading
      const delBtn2 = root.findAll(
        (el) => el.dataset.action === 'delete' && el.dataset.triageId === 'tri_2',
      )[0]!
      delBtn2.focus()
      delBtn2.click()
      await flushMicrotasks()
      expect(getActiveElement()?.dataset.focusFallback).toBe('heading')
      expect(getActiveElement()?.getAttribute('tabindex')).toBe('-1')

      // Malformed data-focus-key must never throw during re-render
      const toggleBtn = root.findAll((el) => el.dataset.action === 'toggle-create-form')[0]!
      toggleBtn.dataset.focusKey = 'malformed"]key\:invalid'
      toggleBtn.focus()
      expect(() => toggleBtn.click()).not.toThrow()
      expect(getActiveElement()?.dataset.focusFallback).toBe('heading')

      // Unmount cleanup clears container DOM when still mounted by this instance
      cleanup()
      expect(root.children).toHaveLength(0)
    })

    // Unmount cleanup must NOT wipe container if another view already replaced its DOM
    await withFakeDom(async (root) => {
      const fetchImpl: typeof fetch = async () => jsonResponse(makeListPayload([]))
      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      const otherView = document.createElement('section')
      otherView.textContent = 'Another route view'
      root.replaceChildren(otherView as unknown as StubEl)

      cleanup()
      expect(root.textContent).toContain('Another route view')
    })
  })

  it('enforces Light/Dark semantic tokens, color-scheme: inherit, top-level [hidden] display:none !important, :focus-visible outlines, unclipped select sizing, and zero hardcoded dark colors in triage.css', () => {
    expect(triageCss).toContain('color-scheme: inherit;')
    expect(triageCss).not.toContain('color-scheme: dark')
    expect(triageCss).toMatch(/^\[hidden\],/m)
    expect(triageCss).toContain('.vf-triage-root [hidden]')
    expect(triageCss).toContain('.vf-triage-btn[hidden]')
    expect(triageCss).toContain('display: none !important;')
    expect(triageCss).toContain(':focus-visible')
    expect(triageCss).toContain('outline: 2px solid var(--accent-bright);')
    expect(triageCss).not.toContain('outline: none')
    expect(triageCss).not.toMatch(/content:\s*;/)
    expect(triageCss).toContain('var(--bg-surface)')
    expect(triageCss).toContain('var(--bg-elevated)')
    expect(triageCss).toContain('var(--border-subtle)')
    expect(triageCss).toContain('var(--text-primary)')
    expect(triageCss).toContain('var(--cta-primary-bg')
    expect(triageCss).not.toMatch(/#[0-9a-fA-F]{3,8}\b/)
    expect(triageCss).not.toContain('rgba(')
    expect(triageCss).toContain('.vf-triage-root select.vf-triage-inline-select')
    expect(triageCss).toContain('height: 30px;')
    expect(triageCss).toContain('padding: 0 8px;')
    expect(triageCss).toContain('line-height: normal;')
    expect(triageCss).toContain('min-width: 64px;')
    expect(triageCss).not.toContain('data:image/svg+xml')
  })

  it('supports 1-click Saved Views (Action Needed, High / Critical, Resolved, All Items) with aria-pressed state', async () => {
    const sampleItems = [
      makeItem({ id: 't-crit-open', title: 'SQL injection in auth', severity: 'critical', priority: 'p0', status: 'open' }),
      makeItem({ id: 't-high-prog', title: 'SSRF in webhook fetch', severity: 'high', priority: 'p1', status: 'in_progress' }),
      makeItem({ id: 't-low-open', title: 'Unused debug header', severity: 'low', priority: 'p2', status: 'open' }),
      makeItem({ id: 't-resolved', title: 'Patched XSS sink', severity: 'critical', priority: 'p0', status: 'resolved' }),
      makeItem({ id: 't-dismissed', title: 'False positive note', severity: 'medium', priority: 'p2', status: 'dismissed' }),
    ]

    // Pure helper checks
    expect(
      filterTriageItems(sampleItems, { status: 'all', priority: 'all', search: '', savedView: 'action_needed' }).map(
        (i) => i.id,
      ),
    ).toEqual(['t-crit-open', 't-high-prog', 't-low-open'])
    expect(
      filterTriageItems(sampleItems, { status: 'all', priority: 'all', search: '', savedView: 'high_critical' }).map(
        (i) => i.id,
      ),
    ).toEqual(['t-crit-open', 't-high-prog'])
    expect(
      filterTriageItems(sampleItems, { status: 'all', priority: 'all', search: '', savedView: 'resolved' }).map(
        (i) => i.id,
      ),
    ).toEqual(['t-resolved'])

    await withFakeDom(async (root) => {
      const fetchImpl: typeof fetch = async () => jsonResponse(makeListPayload(sampleItems))
      const cleanup = mountTriagePage(root as unknown as HTMLElement, { fetchImpl })
      await flushMicrotasks()

      // Initial saved view is All Items (aria-pressed="true")
      const allPill = root.findAll((el) => el.dataset.savedView === 'all')[0]!
      expect(allPill.getAttribute('aria-pressed')).toBe('true')
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && el.className.includes('vf-triage-item'))).toHaveLength(5)

      // Click "Action Needed" -> open + in_progress (3 items)
      root.findAll((el) => el.dataset.savedView === 'action_needed')[0]!.click()
      expect(root.findAll((el) => el.dataset.savedView === 'action_needed')[0]!.getAttribute('aria-pressed')).toBe('true')
      expect(root.findAll((el) => el.dataset.savedView === 'all')[0]!.getAttribute('aria-pressed')).toBe('false')
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && el.className.includes('vf-triage-item')).map((c) => c.dataset.triageId)).toEqual([
        't-crit-open',
        't-high-prog',
        't-low-open',
      ])

      // Click "High / Critical" -> critical + high open/in_progress (2 items)
      root.findAll((el) => el.dataset.savedView === 'high_critical')[0]!.click()
      expect(root.findAll((el) => el.dataset.savedView === 'high_critical')[0]!.getAttribute('aria-pressed')).toBe('true')
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && el.className.includes('vf-triage-item')).map((c) => c.dataset.triageId)).toEqual([
        't-crit-open',
        't-high-prog',
      ])

      // Click "Resolved" -> resolved only (1 item)
      root.findAll((el) => el.dataset.savedView === 'resolved')[0]!.click()
      expect(root.findAll((el) => el.dataset.savedView === 'resolved')[0]!.getAttribute('aria-pressed')).toBe('true')
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && el.className.includes('vf-triage-item')).map((c) => c.dataset.triageId)).toEqual([
        't-resolved',
      ])

      // Click "All Items" -> back to all 5 items
      root.findAll((el) => el.dataset.savedView === 'all')[0]!.click()
      expect(root.findAll((el) => el.dataset.savedView === 'all')[0]!.getAttribute('aria-pressed')).toBe('true')
      expect(root.findAll((el) => el.tagName === 'ARTICLE' && el.className.includes('vf-triage-item'))).toHaveLength(5)

      cleanup()
    })
  })
})
