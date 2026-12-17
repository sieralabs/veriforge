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

  it('parses valid rules and runs while rejecting malformed records', () => {
    const validRule = parseAutomationRule(sampleRules()[0])
    expect(validRule).toEqual(sampleRules()[0])

    expect(parseAutomationRule(null)).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], trigger: 'invalid_trigger' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], action: 'rm_rf' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], severity_min: 'extreme' })).toBeNull()
    expect(parseAutomationRule({ ...sampleRules()[0], enabled: 'yes' })).toBeNull()

    const validRun = parseAutomationRun(sampleRuns()[0])
    expect(validRun).toEqual(sampleRuns()[0])
    expect(parseAutomationRun({ ...sampleRuns()[0], status: 'exploded' })).toBeNull()

    const payload = parseAutomationsPayload({
      rules: [sampleRules()[0], { id: 'bad', name: 'Bad', trigger: 'nope' }],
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
  it('loads rules and runs with same-origin JSON credentials and renders KPIs + history statuses', async () => {
    await withFakeDom(async ({ root }) => {
      const calls: Array<{ url: string; init?: RequestInit }> = []
      const fetchMock: typeof fetch = async (input, init) => {
        calls.push({ url: String(input), init })
        return jsonResponse({ rules: sampleRules(), runs: sampleRuns() })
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

      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe(
        'Workflow Automations',
      )
      expect(root.textContent).toContain('Live · Tenant Isolated')

      const activeKpi = root.findAll((el) => el.dataset.kpi === 'active-rules')[0]!
      const execKpi = root.findAll((el) => el.dataset.kpi === 'total-executions')[0]!
      const matchKpi = root.findAll((el) => el.dataset.kpi === 'recent-matches')[0]!
      expect(activeKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('1')
      expect(execKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('17')
      expect(matchKpi.findAll((el) => el.tagName === 'STRONG')[0]!.textContent).toBe('1')

      // All 3 starter templates rendered
      for (const tpl of AUTOMATION_STARTER_TEMPLATES) {
        expect(root.textContent).toContain(tpl.name)
      }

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

      // Prefill form from template #2 without issuing POST
      const prefillBtn = root.findAll(
        (el) => el.dataset.templatePrefill === 'escalate-high-critical-triage',
      )[0]!
      prefillBtn.click()
      expect(postBodies).toHaveLength(0)
      expect(root.findAll((el) => el.id === 'vf-auto-name')[0]!.value).toBe(
        'Escalate High/Critical to Triage',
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
        name: 'Alert Slack on Secret Leak',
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

  it('validates custom rule form inputs and executes full CRUD + toggle + dry-run test lifecycle', async () => {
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
          const payload = parsedBody as { enabled: boolean }
          const existing = rulesState.find((r) => r.id === 'rule_custom_99')!
          const updated: AutomationRule = { ...existing, enabled: payload.enabled }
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

      // 1. Client validation rejects short name and bad repo_pattern
      root.findAll((el) => el.id === 'vf-auto-name')[0]!.value = 'X'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      let feedback = root.findAll((el) => el.dataset.feedbackSlot === 'create-form')[0]!
      expect(feedback.hidden).toBe(false)
      expect(feedback.textContent).toContain('between 2 and 100')
      expect(requests.filter((r) => r.method === 'POST')).toHaveLength(0)

      root.findAll((el) => el.id === 'vf-auto-name')[0]!.value = 'Block Critical Leaks'
      root.findAll((el) => el.id === 'vf-auto-repo-pattern')[0]!.value = '../bad/path'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      feedback = root.findAll((el) => el.dataset.feedbackSlot === 'create-form')[0]!
      expect(feedback.hidden).toBe(false)
      expect(feedback.textContent).toContain('valid repository pattern')
      expect(requests.filter((r) => r.method === 'POST')).toHaveLength(0)

      // 2. Valid custom rule submission
      root.findAll((el) => el.id === 'vf-auto-name')[0]!.value = 'Block Critical Leaks'
      root.findAll((el) => el.id === 'vf-auto-repo-pattern')[0]!.value = 'veriforgeai/*'
      root.findAll((el) => el.id === 'vf-auto-trigger')[0]!.value = 'high_severity_finding'
      root.findAll((el) => el.id === 'vf-auto-action')[0]!.value = 'block_merge_advisory'
      root.findAll((el) => el.id === 'vf-auto-severity')[0]!.value = 'critical'
      root.findAll((el) => el.tagName === 'FORM')[0]!.submit()
      await flush()

      expect(root.findAll((el) => el.dataset.ruleId === 'rule_custom_99')).toHaveLength(1)

      // 3. Toggle enabled -> disabled with focus preservation & aria-pressed
      const toggleBtn = root.findAll((el) => el.dataset.toggleRule === 'rule_custom_99')[0]!
      expect(toggleBtn.getAttribute('aria-pressed')).toBe('true')
      toggleBtn.focus()
      toggleBtn.click()
      await flush()

      const updatedToggle = root.findAll((el) => el.dataset.toggleRule === 'rule_custom_99')[0]!
      expect(updatedToggle.getAttribute('aria-pressed')).toBe('false')
      expect(updatedToggle.textContent).toBe('Disabled')
      expect(getActiveElement()?.dataset.focusKey).toBe('toggle-rule-rule_custom_99')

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
      expect(getActiveElement()?.dataset.focusKey).toBe('test-rule-rule_custom_99')

      // 5. Delete rule -> removed cleanly from Active Rules
      const deleteBtn = root.findAll((el) => el.dataset.deleteRule === 'rule_custom_99')[0]!
      deleteBtn.click()
      await flush()

      expect(root.findAll((el) => el.dataset.ruleId === 'rule_custom_99')).toHaveLength(0)

      cleanup()
    })
  })

  it('shows load error state with working retry button when initial GET fails', async () => {
    await withFakeDom(async ({ root }) => {
      let attempt = 0
      const fetchMock: typeof fetch = async () => {
        attempt += 1
        if (attempt === 1) {
          return jsonResponse({ error: 'Tenant storage temporarily unavailable' }, 503)
        }
        return jsonResponse({ rules: sampleRules(), runs: sampleRuns() })
      }

      const cleanup = mountAutomationsPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      expect(root.textContent).toContain('Unable to load workflow automations')
      expect(root.textContent).toContain('Tenant storage temporarily unavailable')

      const retryBtn = root.findAll((el) => el.dataset.focusKey === 'automations-retry')[0]!
      retryBtn.click()
      await flush()

      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe(
        'Workflow Automations',
      )
      expect(root.findAll((el) => el.dataset.ruleId === 'rule_1')).toHaveLength(1)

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

  it('guards against stale concurrent GET responses using loadEpoch', async () => {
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

      // Start refresh #2 (hangs)
      root.findAll((el) => el.dataset.focusKey === 'auto-refresh')[0]!.click()
      await flush()

      // Meanwhile complete a newer mutation (POST template) which advances loadEpoch
      root.findAll((el) => el.dataset.templateCreate === 'auto-review-every-pr')[0]!.click()
      await flush()
      expect(root.textContent).toContain('Fresh Newer Rule')

      // Now resolve older refresh #2 with stale rule name: MUST be discarded!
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

  it('enforces [hidden] display:none !important, :focus-visible outlines, and valid CSS in automations.css', () => {
    expect(automationsCss).toContain('.vf-auto-root [hidden]')
    expect(automationsCss).toContain('display: none !important;')
    expect(automationsCss).toContain(':focus-visible')
    expect(automationsCss).toContain('outline: 2px solid #34d399;')
    expect(automationsCss).not.toContain('outline: none')
    expect(automationsCss).not.toMatch(/content:\s*;/)
  })
})
