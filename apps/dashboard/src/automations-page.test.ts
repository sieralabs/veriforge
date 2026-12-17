import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  AUTOMATION_STARTER_TEMPLATES,
  isValidRepoPattern,
  mountAutomationsPage,
  parseAutomationRule,
  parseAutomationRun,
  parseAutomationsPayload,
  type AutomationRule,
  type AutomationRun,
} from './automations-page'

const automationsCss = readFileSync(new URL('./styles/automations.css', import.meta.url), 'utf-8')
const automationsSource = readFileSync(new URL('./automations-page.ts', import.meta.url), 'utf-8')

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
  tabIndex = 0
  hidden = false
  disabled = false
  selected = false
  noValidate = false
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

  hasAttribute(name: string): boolean {
    if (name === 'disabled') return this.disabled || this.attributes.has('disabled')
    if (name === 'hidden') return this.hidden || this.attributes.has('hidden')
    return this.attributes.has(name)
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

async function withFakeDom<T>(
  fn: (env: { root: StubEl; getActiveElement: () => StubEl | null }) => Promise<T>,
): Promise<T> {
  const origDoc = globalThis.document
  let activeEl: StubEl | null = null
  const onFocus = (el: StubEl): void => {
    activeEl = el
  }
  const fakeDoc = {
    get activeElement() {
      return activeEl
    },
    createElement: (tag: string) => new StubEl(tag, onFocus),
    createTextNode: (text: string) => new StubText(text),
  }
  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  const root = new StubEl('div', onFocus)
  try {
    return await fn({ root, getActiveElement: () => activeEl })
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = origDoc
  }
}

function flush(): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, 15))
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function sampleRules(): AutomationRule[] {
  return [
    {
      id: 'rule_1',
      name: 'Auto-Review Core Repos',
      trigger: 'pr_opened',
      repo_pattern: 'veriforgeai/*',
      action: 'auto_review',
      severity_min: 'medium',
      enabled: true,
      run_count: 14,
      last_run_at: '2026-12-17T10:30:00Z',
      created_at: '2026-12-10T09:00:00Z',
    },
    {
      id: 'rule_2',
      name: 'Daily Digest Advisory',
      trigger: 'schedule_daily',
      repo_pattern: '*',
      action: 'label_pr',
      severity_min: 'high',
      enabled: false,
      run_count: 3,
      created_at: '2026-12-11T09:00:00Z',
    },
  ]
}

function sampleRuns(): AutomationRun[] {
  return [
    {
      id: 'run_1',
      rule_id: 'rule_1',
      rule_name: 'Auto-Review Core Repos',
      trigger: 'pr_opened',
      status: 'matched',
      matched_count: 2,
      summary: 'Matched 2 open PRs in veriforgeai/engine.',
      executed_at: '2026-12-17T10:30:00Z',
    },
    {
      id: 'run_2',
      rule_id: 'rule_2',
      rule_name: 'Daily Digest Advisory',
      trigger: 'schedule_daily',
      status: 'skipped',
      matched_count: 0,
      summary: 'Rule is paused; skipped execution.',
      executed_at: '2026-12-17T08:00:00Z',
    },
    {
      id: 'run_3',
      rule_id: 'rule_1',
      rule_name: 'Auto-Review Core Repos',
      trigger: 'pr_opened',
      status: 'no_match',
      matched_count: 0,
      summary: 'No pull requests matched veriforgeai/*.',
      executed_at: '2026-12-16T22:00:00Z',
    },
  ]
}

describe('automations-page runtime validators', () => {
  it('validates repository patterns safely', () => {
    expect(isValidRepoPattern('*')).toBe(true)
    expect(isValidRepoPattern('veriforgeai/*')).toBe(true)
    expect(isValidRepoPattern('acme-org/api_service.v2')).toBe(true)
    expect(isValidRepoPattern('')).toBe(false)
    expect(isValidRepoPattern('   ')).toBe(false)
    expect(isValidRepoPattern('../secret')).toBe(false)
    expect(isValidRepoPattern('/leading')).toBe(false)
    expect(isValidRepoPattern('trailing/')).toBe(false)
    expect(isValidRepoPattern('veriforgeai//repo')).toBe(false)
    expect(isValidRepoPattern('owner/repo name')).toBe(false)
  })

  it('parses valid rules and runs while failing closed on missing repo_pattern or malformed records', () => {
    const validRule = parseAutomationRule(sampleRules()[0])
    expect(validRule).toEqual(sampleRules()[0])

    expect(parseAutomationRule(null)).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], repo_pattern: '' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], repo_pattern: '   ' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], repo_pattern: undefined })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], trigger: 'invalid_trigger' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], action: 'rm_rf' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], severity_min: 'extreme' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], enabled: 'yes' })).toBeNull()

    const validRun = parseAutomationRun(sampleRuns()[0])
    expect(validRun).toEqual(sampleRuns()[0])
    expect(parseAutomationRun({ ...sampleRuns()[0], status: 'exploded' })).toBeNull()

    const payload = parseAutomationsPayload({
      rules: [
        sampleRules()[0],
        { ...sampleRules()[0], id: 'missing-repo', repo_pattern: '' },
        { id: 'bad', name: 'Bad', trigger: 'nope' },
      ],
      runs: [sampleRuns()[0], { id: 'bad-run', status: 'nope' }],
    })
    expect(payload.rules).toHaveLength(1)
    expect(payload.runs).toHaveLength(1)

    expect(() => parseAutomationsPayload({ rules: 'not-array', runs: [] })).toThrow(
      'Invalid automations payload',
    )
  })
})

describe('mountAutomationsPage', () => {
  it('loads rules and runs with same-origin JSON credentials and renders KPIs + history statuses + Unknown dates', async () => {
    await withFakeDom(async ({ root }) => {
      const calls: Array<{ url: string; init?: RequestInit }> = []
      const rulesWithBadDate: AutomationRule[] = [
        { ...sampleRules()[0]!, last_run_at: 'not-a-valid-date' },
        sampleRules()[1]!,
      ]
      const fetchMock: typeof fetch = async (input, init) => {
        calls.push({ url: String(input), init })
        return jsonResponse({ rules: rulesWithBadDate, runs: sampleRuns() })
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      expect(calls).toHaveLength(1)
      expect(calls[0]!.url).toBe('/v1/me/automations')
      expect(calls[0]!.init?.method).toBe('GET')
      expect(calls[0]!.init?.credentials).toBe('same-origin')
      expect((calls[0]!.init?.headers as Record<string, string>)['Content-Type']).toBe(
        'application/json',
      )

      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe('Automations')
      expect(root.textContent).not.toContain('Tenant Isolated')
      expect(root.textContent.toLowerCase()).not.toContain('tenant')
      // No redundant Dashboard header button
      expect(root.findAll((el) => el.dataset.focusKey === 'auto-nav-dashboard')).toHaveLength(0)
      // Invalid dates render "Unknown" instead of misleading "Just now"
      expect(root.textContent).toContain('Last run: Unknown')
      expect(root.textContent).not.toContain('Last run: Just now')

      const activeKpi = root.findAll((el) => el.dataset.kpi === 'active-rules')[0]!
      const execKpi = root.findAll((el) => el.dataset.kpi === 'total-executions')[0]!
      const matchKpi = root.findAll((el) => el.dataset.kpi === 'recent-matches')[0]!
      expect(activeKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('1')
      expect(execKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('17')
      expect(matchKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('1')

      // WCAG 2.5.3 Label in Name: toggle aria-label starts with visible text
      const toggle1 = root.findAll((el) => el.dataset.toggleRule === 'rule_1')[0]!
      const toggle2 = root.findAll((el) => el.dataset.toggleRule === 'rule_2')[0]!
      expect(toggle1.textContent).toBe('Enabled')
      expect(toggle1.getAttribute('aria-label')!.startsWith('Enabled')).toBe(true)
      expect(toggle2.textContent).toBe('Disabled')
      expect(toggle2.getAttribute('aria-label')!.startsWith('Disabled')).toBe(true)

      // All 3 starter templates rendered with calm outline "Use template" buttons (NOT solid primary)
      for (const tpl of AUTOMATION_STARTER_TEMPLATES) {
        expect(root.textContent).toContain(tpl.name)
        const tplBtn = root.findAll((el) => el.dataset.templateCreate === tpl.id)[0]!
        expect(tplBtn.textContent).toBe('Use template')
        expect(tplBtn.className).toContain('vf-auto-btn-outline')
        expect(tplBtn.className).not.toContain('vf-auto-btn-primary')
      }

      // Form starts collapsed; "+ New Automation" is the ONLY visible solid primary CTA on the page
      const formPanel = root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!
      const newAutoBtn = root.findAll((el) => el.dataset.newAutomation === 'true')[0]!
      expect(formPanel.hidden).toBe(true)
      expect(newAutoBtn.textContent).toBe('+ New Automation')
      expect(newAutoBtn.getAttribute('aria-expanded')).toBe('false')
      const visiblePrimaryBtns = root.findAll(
        (el) =>
          el.tagName === 'BUTTON' &&
          !el.hidden &&
          el.className.includes('vf-auto-btn-primary') &&
          el.dataset.focusKey !== 'create-submit',
      )
      expect(visiblePrimaryBtns).toHaveLength(1)
      expect(visiblePrimaryBtns[0]!.textContent).toBe('+ New Automation')

      // Execution history rows and status badge classes
      const matchedBadges = root.findAll((el) => el.className.includes('vf-auto-run-status is-matched'))
      const skippedBadges = root.findAll((el) => el.className.includes('vf-auto-run-status is-skipped'))
      const noMatchBadges = root.findAll((el) => el.className.includes('vf-auto-run-status is-no-match'))
      expect(matchedBadges).toHaveLength(1)
      expect(skippedBadges).toHaveLength(1)
      expect(noMatchBadges).toHaveLength(1)

      cleanup()
    })
  })

  it('creates a real rule via 1-click starter template and supports prefilling the form', async () => {
    await withFakeDom(async ({ root }) => {
      const postBodies: unknown[] = []
      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/automations' && method === 'GET') {
          return jsonResponse({ rules: [], runs: [] })
        }
        if (url === '/v1/me/automations' && method === 'POST') {
          expect(init?.credentials).toBe('same-origin')
          const body = JSON.parse(String(init?.body)) as Record<string, unknown>
          postBodies.push(body)
          return jsonResponse(
            {
              rule: {
                id: 'rule_tpl_1',
                name: body.name,
                trigger: body.trigger,
                repo_pattern: body.repo_pattern ?? '*',
                action: body.action,
                severity_min: body.severity_min ?? 'critical',
                enabled: body.enabled ?? true,
                run_count: 0,
                created_at: '2026-12-17T11:00:00Z',
              },
            },
            201,
          )
        }
        return jsonResponse({ error: 'Not found' }, 404)
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      // Prefill form from template #2 without issuing POST — also opens form panel cleanly
      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(true)
      const prefillBtn = root.findAll(
        (el) => el.dataset.templatePrefill === 'escalate-high-critical-triage',
      )[0]!
      prefillBtn.click()
      expect(postBodies).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(false)
      expect(root.findAll((el) => el.id === 'vf-auto-name')[0]!.value).toBe(
        'Escalate High/Critical to Issues',
      )
      expect(root.findAll((el) => el.id === 'vf-auto-trigger')[0]!.value).toBe(
        'high_severity_finding',
      )
      expect(root.findAll((el) => el.id === 'vf-auto-action')[0]!.value).toBe('create_triage')

      // 1-click create from template #3
      const createTplBtn = root.findAll(
        (el) => el.dataset.templateCreate === 'alert-slack-secret-leak',
      )[0]!
      createTplBtn.click()
      await flush()

      expect(postBodies).toHaveLength(1)
      expect(postBodies[0]).toEqual({
        name: 'Alert on Secrets',
        trigger: 'secret_detected',
        repo_pattern: '*',
        action: 'notify_slack',
        severity_min: 'critical',
        enabled: true,
      })

      expect(root.findAll((el) => el.dataset.ruleId === 'rule_tpl_1')).toHaveLength(1)
      const activeKpi = root.findAll((el) => el.dataset.kpi === 'active-rules')[0]!
      expect(activeKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('1')

      cleanup()
    })
  })

  it('validates custom rule form inputs, executes full CRUD + toggle + dry-run test, and restores focus safely', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      let rulesState = [...sampleRules()]
      let runsState = [...sampleRuns()]
      const requests: Array<{ method: string; url: string; body?: unknown }> = []

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        const parsedBody = init?.body ? JSON.parse(String(init.body)) : undefined
        requests.push({ method, url, body: parsedBody })

        if (url === '/v1/me/automations' && method === 'GET') {
          return jsonResponse({ rules: rulesState, runs: runsState })
        }
        if (url === '/v1/me/automations' && method === 'POST') {
          const payload = parsedBody as Record<string, unknown>
          const created: AutomationRule = {
            id: 'rule_custom_99',
            name: String(payload.name),
            trigger: payload.trigger as AutomationRule['trigger'],
            repo_pattern: String(payload.repo_pattern ?? '*'),
            action: payload.action as AutomationRule['action'],
            severity_min: payload.severity_min as AutomationRule['severity_min'],
            enabled: true,
            run_count: 0,
            created_at: '2026-12-17T11:20:00Z',
          }
          rulesState = [created, ...rulesState]
          return jsonResponse({ rule: created }, 201)
        }
        if (url === '/v1/me/automations/rule_custom_99' && method === 'PATCH') {
          const payload = parsedBody as Partial<AutomationRule>
          const existing = rulesState.find((r) => r.id === 'rule_custom_99')!
          const updated: AutomationRule = { ...existing, ...payload }
          rulesState = rulesState.map((r) => (r.id === updated.id ? updated : r))
          return jsonResponse({ rule: updated }, 200)
        }
        if (url === '/v1/me/automations/rule_custom_99/test' && method === 'POST') {
          const existing = rulesState.find((r) => r.id === 'rule_custom_99')!
          const updated: AutomationRule = {
            ...existing,
            run_count: existing.run_count + 1,
            last_run_at: '2026-12-17T11:25:00Z',
          }
          const run: AutomationRun = {
            id: 'run_dry_99',
            rule_id: updated.id,
            rule_name: updated.name,
            trigger: updated.trigger,
            status: 'matched',
            matched_count: 3,
            summary: 'Dry-run matched 3 PRs containing critical findings.',
            executed_at: '2026-12-17T11:25:00Z',
          }
          rulesState = rulesState.map((r) => (r.id === updated.id ? updated : r))
          runsState = [run, ...runsState]
          return jsonResponse({ rule: updated, run }, 200)
        }
        if (url === '/v1/me/automations/rule_custom_99' && method === 'DELETE') {
          rulesState = rulesState.filter((r) => r.id !== 'rule_custom_99')
          return jsonResponse({ deleted: true }, 200)
        }
        return jsonResponse({ error: 'Not found' }, 404)
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      // 0. Open toggleable Create Automation form via "+ New Automation"
      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(true)
      root.findAll((el) => el.dataset.newAutomation === 'true')[0]!.click()
      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(false)
      expect(getActiveElement()?.dataset.focusKey).toBe('create-name')

      // 1. Client validation rejects short name and bad repo_pattern, preserving focus on enabled input
      const nameInputEl = root.findAll((el) => el.id === 'vf-auto-name')[0]!
      nameInputEl.focus()
      nameInputEl.value = 'X'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      let feedback = root.findAll((el) => el.dataset.feedbackSlot === 'create-form')[0]!
      expect(feedback.hidden).toBe(false)
      expect(feedback.textContent).toContain('between 2 and 100')
      expect(getActiveElement()?.dataset.focusKey).toBe('create-name')
      expect(requests.filter((r) => r.method === 'POST')).toHaveLength(0)

      root.findAll((el) => el.id === 'vf-auto-name')[0]!.value = 'Block Critical Leaks'
      root.findAll((el) => el.id === 'vf-auto-repo-pattern')[0]!.value = '../bad/path'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      feedback = root.findAll((el) => el.dataset.feedbackSlot === 'create-form')[0]!
      expect(feedback.hidden).toBe(false)
      expect(feedback.textContent).toContain('valid repository pattern')
      expect(requests.filter((r) => r.method === 'POST')).toHaveLength(0)

      // 2. Valid custom rule submission -> creates rule and closes form panel
      root.findAll((el) => el.id === 'vf-auto-name')[0]!.value = 'Block Critical Leaks'
      root.findAll((el) => el.id === 'vf-auto-repo-pattern')[0]!.value = 'veriforgeai/*'
      root.findAll((el) => el.id === 'vf-auto-trigger')[0]!.value = 'high_severity_finding'
      root.findAll((el) => el.id === 'vf-auto-action')[0]!.value = 'block_merge_advisory'
      root.findAll((el) => el.id === 'vf-auto-severity')[0]!.value = 'critical'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      await flush()

      expect(root.findAll((el) => el.dataset.ruleId === 'rule_custom_99')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(true)

      // 2B. Edit existing rule via Edit button -> PATCH updates rule & closes form
      const editBtn = root.findAll((el) => el.dataset.editRule === 'rule_custom_99')[0]!
      editBtn.click()
      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(false)
      expect(root.findAll((el) => el.id === 'vf-auto-name')[0]!.value).toBe('Block Critical Leaks')
      expect(root.findAll((el) => el.dataset.focusKey === 'create-cancel')[0]!.textContent).toBe(
        'Cancel Edit',
      )
      root.findAll((el) => el.id === 'vf-auto-name')[0]!.value = 'Block Critical Leaks v2'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      await flush()

      expect(root.findAll((el) => el.dataset.automationsFormPanel === 'true')[0]!.hidden).toBe(true)
      expect(root.textContent).toContain('Block Critical Leaks v2')

      // 3. Toggle enabled -> disabled: while disabled mid-flight, focus falls back to rule card (tabindex="-1")
      const toggleBtn = root.findAll((el) => el.dataset.toggleRule === 'rule_custom_99')[0]!
      expect(toggleBtn.getAttribute('aria-pressed')).toBe('true')
      toggleBtn.focus()
      toggleBtn.click()
      expect(getActiveElement()?.dataset.focusKey).toBe('rule-card-rule_custom_99')
      expect(getActiveElement()?.getAttribute('tabindex')).toBe('-1')
      await flush()

      const updatedToggle = root.findAll((el) => el.dataset.toggleRule === 'rule_custom_99')[0]!
      expect(updatedToggle.getAttribute('aria-pressed')).toBe('false')
      expect(updatedToggle.textContent).toBe('Disabled')
      expect(updatedToggle.getAttribute('aria-label')).toBe('Disabled: Block Critical Leaks v2')

      // 4. Run dry-run test -> shows inline live match summary & prepends run to Execution History
      const testBtn = root.findAll((el) => el.dataset.testRule === 'rule_custom_99')[0]!
      testBtn.focus()
      testBtn.click()
      await flush()

      const testBox = root.findAll((el) => el.dataset.testResultRule === 'rule_custom_99')[0]!
      expect(testBox.hidden).toBe(false)
      expect(testBox.textContent).toContain('3 matched')
      expect(testBox.textContent).toContain('Dry-run matched 3 PRs containing critical findings.')
      expect(root.findAll((el) => el.dataset.runId === 'run_dry_99')).toHaveLength(1)

      // 5. Delete rule -> removed cleanly and focus falls back to rules section container (tabindex="-1")
      const deleteBtn = root.findAll((el) => el.dataset.deleteRule === 'rule_custom_99')[0]!
      deleteBtn.focus()
      deleteBtn.click()
      await flush()

      expect(root.findAll((el) => el.dataset.ruleId === 'rule_custom_99')).toHaveLength(0)
      expect(getActiveElement()?.dataset.focusKey).toBe('rules-section')
      expect(getActiveElement()?.getAttribute('tabindex')).toBe('-1')

      cleanup()
    })
  })

  it('prevents concurrent per-rule mutations by disabling toggle, test, and delete together', async () => {
    await withFakeDom(async ({ root }) => {
      let resolveTest!: (res: Response) => void
      const mutationCalls: Array<{ method: string; url: string }> = []

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/automations' && method === 'GET') {
          return jsonResponse({ rules: sampleRules(), runs: [] })
        }
        mutationCalls.push({ method, url })
        if (url === '/v1/me/automations/rule_1/test' && method === 'POST') {
          return new Promise<Response>((resolve) => {
            resolveTest = resolve
          })
        }
        return jsonResponse({ error: 'Unexpected concurrent call' }, 500)
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      // Trigger Run Test on rule_1 (stays in flight)
      root.findAll((el) => el.dataset.testRule === 'rule_1')[0]!.click()

      // All four buttons on rule_1 MUST be disabled while test is in flight
      const rule1Toggle = root.findAll((el) => el.dataset.toggleRule === 'rule_1')[0]!
      const rule1Test = root.findAll((el) => el.dataset.testRule === 'rule_1')[0]!
      const rule1Edit = root.findAll((el) => el.dataset.editRule === 'rule_1')[0]!
      const rule1Delete = root.findAll((el) => el.dataset.deleteRule === 'rule_1')[0]!
      expect(rule1Toggle.disabled).toBe(true)
      expect(rule1Test.disabled).toBe(true)
      expect(rule1Edit.disabled).toBe(true)
      expect(rule1Delete.disabled).toBe(true)

      // rule_2 remains completely interactive
      const rule2Toggle = root.findAll((el) => el.dataset.toggleRule === 'rule_2')[0]!
      expect(rule2Toggle.disabled).toBe(false)

      // Clicking disabled buttons on rule_1 must NOT dispatch concurrent requests
      rule1Toggle.click()
      rule1Delete.click()
      expect(mutationCalls).toHaveLength(1)

      // Complete rule_1 test -> all buttons re-enable
      resolveTest(
        jsonResponse({
          rule: { ...sampleRules()[0]!, run_count: 15, last_run_at: '2026-12-17T12:00:00Z' },
          run: sampleRuns()[0]!,
        }),
      )
      await flush()

      expect(root.findAll((el) => el.dataset.toggleRule === 'rule_1')[0]!.disabled).toBe(false)
      expect(root.findAll((el) => el.dataset.testRule === 'rule_1')[0]!.disabled).toBe(false)
      expect(root.findAll((el) => el.dataset.editRule === 'rule_1')[0]!.disabled).toBe(false)
      expect(root.findAll((el) => el.dataset.deleteRule === 'rule_1')[0]!.disabled).toBe(false)

      cleanup()
    })
  })

  it('shows load error state, truncates surrogate-pair error messages safely, and preserves focus into loading on retry', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      let attempt = 0
      let resolveRetry!: (res: Response) => void
      const longEmojiError = `${'A'.repeat(239)}🚀${'B'.repeat(30)}`

      const fetchMock: typeof fetch = async () => {
        attempt += 1
        if (attempt === 1) {
          return jsonResponse({ error: longEmojiError }, 503)
        }
        return new Promise<Response>((resolve) => {
          resolveRetry = resolve
        })
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      expect(root.textContent).toContain('Unable to load workflow automations')
      // Truncated by Unicode code points (239 'A' + 1 '🚀' = 240 code points, no lone surrogate)
      expect(root.textContent).toContain(`${'A'.repeat(239)}🚀`)
      expect(root.textContent).not.toContain('B')
      expect(root.textContent).not.toMatch(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/)

      // Focus retry button and click -> transitions into loading state while preserving focus cleanly
      const retryBtn = root.findAll((el) => el.dataset.focusKey === 'automations-retry')[0]!
      retryBtn.focus()
      retryBtn.click()
      expect(root.textContent).toContain('Loading automations')
      expect(getActiveElement()?.dataset.focusKey).toBe('automations-loading')
      expect(getActiveElement()?.getAttribute('tabindex')).toBe('-1')

      resolveRetry(jsonResponse({ rules: sampleRules(), runs: sampleRuns() }))
      await flush()

      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe('Automations')
      expect(root.findAll((el) => el.dataset.ruleId === 'rule_1')).toHaveLength(1)

      cleanup()
    })
  })

  it('handles throwing querySelector gracefully during focus restore', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      ;(root as unknown as { querySelector?: () => never }).querySelector = () => {
        throw new Error('Malformed selector')
      }

      const fetchMock: typeof fetch = async () =>
        jsonResponse({ rules: sampleRules(), runs: sampleRuns() })

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      const nameInput = root.findAll((el) => el.id === 'vf-auto-name')[0]!
      nameInput.focus()
      // Trigger re-render via prefill while querySelector throws -> tree walk recovers without throwing
      expect(() =>
        root.findAll((el) => el.dataset.templatePrefill === 'auto-review-every-pr')[0]!.click(),
      ).not.toThrow()
      expect(getActiveElement()?.dataset.focusKey).toBe('create-name')

      cleanup()
    })
  })

  it('escapes untrusted XSS payloads cleanly with zero innerHTML usage', async () => {
    await withFakeDom(async ({ root }) => {
      const xssRule: AutomationRule = {
        id: 'rule_xss',
        name: '<script>alert("xss")</script>',
        trigger: 'secret_detected',
        repo_pattern: 'org/<img src=x onerror=alert(1)>',
        action: 'notify_slack',
        severity_min: 'critical',
        enabled: true,
        run_count: 1,
        created_at: '2026-12-17T10:00:00Z',
      }
      const xssRun: AutomationRun = {
        id: 'run_xss',
        rule_id: 'rule_xss',
        rule_name: '<svg onload=alert(1)>',
        trigger: 'secret_detected',
        status: 'matched',
        matched_count: 1,
        summary: '<img src=x onerror=alert(2)> leaked token',
        executed_at: '2026-12-17T10:05:00Z',
      }

      const fetchMock: typeof fetch = async () =>
        jsonResponse({ rules: [xssRule], runs: [xssRun] })

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      expect(root.findAll((el) => el.tagName === 'SCRIPT')).toHaveLength(0)
      expect(root.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      expect(root.findAll((el) => el.tagName === 'SVG')).toHaveLength(0)
      expect(root.textContent).toContain('<script>alert("xss")</script>')
      expect(root.textContent).toContain('<img src=x onerror=alert(2)> leaked token')

      // Static source check: zero innerHTML / outerHTML / insertAdjacentHTML anywhere
      expect(automationsSource).not.toMatch(/innerHTML|outerHTML|insertAdjacentHTML/)

      cleanup()
    })
  })

  it('guards against stale concurrent GET responses using loadEpoch without leaving Refresh stuck', async () => {
    await withFakeDom(async ({ root }) => {
      let getCount = 0
      let resolveStaleRefresh!: (res: Response) => void

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/automations' && method === 'GET') {
          getCount += 1
          if (getCount === 1) {
            return jsonResponse({ rules: sampleRules(), runs: [] })
          }
          if (getCount === 2) {
            return new Promise<Response>((resolve) => {
              resolveStaleRefresh = resolve
            })
          }
          return jsonResponse({
            rules: [
              {
                ...sampleRules()[0]!,
                id: 'rule_fresh',
                name: 'Fresh Newer Rule',
              },
            ],
            runs: [],
          })
        }
        if (url === '/v1/me/automations' && method === 'POST') {
          return jsonResponse(
            {
              rule: {
                id: 'rule_fresh',
                name: 'Fresh Newer Rule',
                trigger: 'pr_opened',
                repo_pattern: '*',
                action: 'auto_review',
                severity_min: 'low',
                enabled: true,
                run_count: 0,
                created_at: '2026-12-17T11:45:00Z',
              },
            },
            201,
          )
        }
        return jsonResponse({}, 404)
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      // Start refresh #2 (hangs) -> Refresh button shows "Refreshing…" and is disabled
      root.findAll((el) => el.dataset.focusKey === 'auto-refresh')[0]!.click()
      await flush()
      const refreshingBtn = root.findAll((el) => el.dataset.focusKey === 'auto-refresh')[0]!
      expect(refreshingBtn.disabled).toBe(true)
      expect(refreshingBtn.textContent).toBe('Refreshing…')

      // Complete a newer mutation (POST template) which supersedes the stale refresh
      root.findAll((el) => el.dataset.templateCreate === 'auto-review-every-pr')[0]!.click()
      await flush()
      expect(root.textContent).toContain('Fresh Newer Rule')

      // Refresh button MUST immediately clear back to enabled "Refresh" (never stuck!)
      const unstuckBtn = root.findAll((el) => el.dataset.focusKey === 'auto-refresh')[0]!
      expect(unstuckBtn.disabled).toBe(false)
      expect(unstuckBtn.textContent).toBe('Refresh')

      // Now resolve older refresh #2 with stale rule name: MUST be discarded and Refresh stays unstuck!
      resolveStaleRefresh(
        jsonResponse({
          rules: [
            {
              ...sampleRules()[0]!,
              id: 'rule_stale',
              name: 'Stale Older Rule',
            },
          ],
          runs: [],
        }),
      )
      await flush()

      expect(root.textContent).toContain('Fresh Newer Rule')
      expect(root.textContent).not.toContain('Stale Older Rule')
      const finalRefreshBtn = root.findAll((el) => el.dataset.focusKey === 'auto-refresh')[0]!
      expect(finalRefreshBtn.disabled).toBe(false)
      expect(finalRefreshBtn.textContent).toBe('Refresh')

      cleanup()
    })
  })

  it('respects external AbortSignal and prevents post-unmount DOM updates', async () => {
    await withFakeDom(async ({ root }) => {
      let resolveFetch!: (res: Response) => void
      let observedSignal: AbortSignal | null | undefined

      const fetchMock: typeof fetch = async (_input, init) => {
        observedSignal = init?.signal
        return new Promise<Response>((resolve) => {
          resolveFetch = resolve
        })
      }

      const externalController = new AbortController()
      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        signal: externalController.signal,
      })

      expect(observedSignal?.aborted).toBe(false)
      externalController.abort()
      expect(observedSignal?.aborted).toBe(true)

      resolveFetch(jsonResponse({ rules: sampleRules(), runs: sampleRuns() }))
      await flush()

      // Should remain in loading state (no post-abort renderPage overwrites)
      expect(root.textContent).not.toContain('Auto-Review Core Repos')

      cleanup()
    })
  })

  it('enforces Light/Dark semantic tokens, bordered flat tables, equal-height template cards, top-level [hidden], and :focus-visible outlines in automations.css', () => {
    expect(automationsCss).toContain('color-scheme: inherit;')
    expect(automationsCss).toContain('var(--bg-surface)')
    expect(automationsCss).toContain('var(--border-subtle)')
    expect(automationsCss).toContain('var(--text-primary)')
    expect(automationsCss).toContain('color: var(--text-tertiary);')
    expect(automationsCss).not.toContain('#52525b')
    expect(automationsCss).not.toContain('color-scheme: dark')
    expect(automationsCss).not.toMatch(/#09090b|#0d0d10|#111114|#f4f4f5|#a1a1aa|rgba\(255,\s*255,\s*255/i)
    expect(automationsCss).toMatch(/^\[hidden\],/m)
    expect(automationsCss).toContain('.vf-auto-root [hidden]')
    expect(automationsCss).toContain('display: none !important;')
    expect(automationsCss).toContain(':focus-visible')
    expect(automationsCss).toContain('outline: 2px solid var(--accent-bright);')
    expect(automationsCss).not.toContain('outline: none')
    expect(automationsCss).not.toMatch(/content:\s*;/)
    expect(automationsCss).toContain('display: flex;')
    expect(automationsCss).toContain('flex-direction: column;')
    expect(automationsCss).toContain('justify-content: space-between;')
    expect(automationsCss).toContain('line-height: normal;')
    expect(automationsCss).not.toContain('data:image/svg+xml')
    expect(automationsSource).toContain('vf-ds-table-wrap')
    expect(automationsSource).toContain('vf-ds-table')
  })
})
