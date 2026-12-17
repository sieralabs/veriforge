import { afterEach, describe, expect, it } from 'vitest'
import { resetAuthClientState, type UserDashboardPayload } from './auth-client'
import { isValidRepoFullName, mountUserDashboardPage } from './user-dashboard'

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
  checked = false
  selected = false
  noValidate = false
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: Array<StubEl | StubText> = []
  private _text = ''
  private listeners = new Map<string, Set<Listener>>()

  constructor(tag: string) {
    this.tagName = tag.toUpperCase()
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

async function withFakeDom<T>(fn: (root: StubEl) => Promise<T>): Promise<T> {
  const origDoc = globalThis.document
  const fakeDoc = {
    createElement: (tag: string) => new StubEl(tag),
    createTextNode: (text: string) => new StubText(text),
  }
  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  const root = new StubEl('div')
  try {
    return await fn(root)
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = origDoc
  }
}

function flush(): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, 15))
}

function sampleDashboard(): UserDashboardPayload {
  return {
    user: {
      id: 'usr_42',
      email: 'ada@veriforge.dev',
      display_name: 'Ada <script>alert(1)</script>',
      workspace_slug: 'ada-isolated',
      plan: 'pro',
      created_at: '2026-12-17T10:00:00Z',
    },
    summary: {
      total_reviews: 4,
      completed_reviews: 3,
      total_findings: 9,
      high_critical_findings: 2,
      repositories_count: 1,
    },
    reviews: [
      {
        job_id: 'open-job-1',
        kind: 'pr',
        repository: 'veriforgeai/veriforge',
        pull_request: 107,
        pull_request_url: 'https://github.com/veriforgeai/veriforge/pull/107',
        mode: 'security',
        status: 'completed',
        findings_count: 5,
        high_critical_count: 2,
        recorded_at: '2026-12-17T10:05:00Z',
      },
    ],
    repositories: [
      {
        id: 'repo_1',
        full_name: 'veriforgeai/veriforge',
        default_branch: 'main',
        auto_review: true,
        added_at: '2026-12-17T10:01:00Z',
      },
    ],
    preferences: {
      severity_threshold: 'high',
      auto_review_prs: true,
      email_digest: false,
    },
  }
}

afterEach(() => {
  resetAuthClientState()
})

describe('user-dashboard personal isolated tenant UI', () => {
  it('validates owner/repo strings cleanly', () => {
    expect(isValidRepoFullName('veriforgeai/veriforge')).toBe(true)
    expect(isValidRepoFullName('my-org/my_repo.v2')).toBe(true)
    expect(isValidRepoFullName('invalid')).toBe(false)
    expect(isValidRepoFullName('https://github.com/a/b')).toBe(false)
  })

  it('renders isolated user workspace, KPIs, XSS-safe display name, Quick PR launcher, and CRUD actions', async () => {
    await withFakeDom(async (root) => {
      let state = sampleDashboard()
      const navigated: string[] = []
      const calls: string[] = []

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        calls.push(`${method} ${url}`)

        if (url === '/v1/me/dashboard' && method === 'GET') {
          return new Response(JSON.stringify(state), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/repositories' && method === 'POST') {
          const body = JSON.parse(String(init?.body ?? '{}')) as { full_name: string; default_branch?: string }
          const added = {
            id: 'repo_2',
            full_name: body.full_name,
            default_branch: body.default_branch ?? 'main',
            auto_review: true,
            added_at: '2026-12-17T10:20:00Z',
          }
          state = {
            ...state,
            repositories: [added, ...state.repositories],
            summary: { ...state.summary, repositories_count: state.repositories.length + 1 },
          }
          return new Response(JSON.stringify({ repository: added }), {
            status: 201,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/reviews/open-job-1' && method === 'DELETE') {
          state = {
            ...state,
            reviews: [],
            summary: { ...state.summary, total_reviews: 3 },
          }
          return new Response(JSON.stringify({ deleted: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/preferences' && method === 'PATCH') {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            display_name?: string
            plan?: 'free' | 'pro' | 'team'
            preferences?: UserDashboardPayload['preferences']
          }
          state = {
            ...state,
            user: {
              ...state.user,
              display_name: body.display_name ?? state.user.display_name,
              plan: body.plan ?? state.user.plan,
            },
            preferences: { ...state.preferences, ...body.preferences },
          }
          return new Response(JSON.stringify({ user: state.user, preferences: state.preferences }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        onNavigate: (p) => navigated.push(p),
      })

      await flush()

      // Verify zero XSS (no <script> element created despite malicious display_name)
      expect(root.findAll((el) => el.tagName === 'SCRIPT')).toHaveLength(0)
      const h1 = root.findAll((el) => el.tagName === 'H1')[0]!
      expect(h1.textContent).toBe("Ada <script>alert(1)</script>'s Dashboard")
      expect(root.textContent).toContain('ada-isolated')
      expect(root.textContent).toContain('Isolated tenant')

      // Verify 4 KPI cards
      const kpiValues = root.findAll((el) => el.className.includes('vf-ud-kpi-value')).map((n) => n.textContent)
      expect(kpiValues).toEqual(['4', '9', '2', '1'])

      // Quick PR Launcher navigates cleanly to /review?pr=...
      const launcherForm = root.findAll((el) => el.className.includes('vf-ud-launcher-form'))[0]!
      const launcherInput = launcherForm.findAll((el) => el.tagName === 'INPUT')[0]!
      launcherInput.value = 'https://github.com/org/app/pull/55'
      launcherForm.submit()
      expect(navigated).toEqual(['/review?pr=https%3A%2F%2Fgithub.com%2Forg%2Fapp%2Fpull%2F55'])

      // Add a repository
      const repoForm = root.findAll((el) => el.className.includes('vf-ud-repo-form'))[0]!
      const repoInput = repoForm.findAll((el) => el.name === 'full_name')[0]!
      repoInput.value = 'sieralabs/veriforge-demo'
      repoForm.submit()
      await flush()
      expect(calls).toContain('POST /v1/me/repositories')
      expect(root.textContent).toContain('sieralabs/veriforge-demo')

      // Delete a review
      const delReviewBtn = root.findAll((el) => el.dataset.deleteReview === 'open-job-1')[0]!
      delReviewBtn.click()
      await flush()
      expect(calls).toContain('DELETE /v1/me/reviews/open-job-1')
      expect(root.textContent).toContain('No personal reviews yet.')

      // Update preferences
      const prefsForm = root.findAll((el) => el.className.includes('vf-ud-prefs-form'))[0]!
      const nameInput = prefsForm.findAll((el) => el.id === 'vf-ud-display-name')[0]!
      const planSelect = prefsForm.findAll((el) => el.id === 'vf-ud-plan')[0]!
      nameInput.value = 'Ada Lovelace'
      planSelect.value = 'team'
      prefsForm.submit()
      await flush()
      expect(calls).toContain('PATCH /v1/me/preferences')
      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe("Ada Lovelace's Dashboard")
      expect(root.textContent).toContain('Preferences saved')

      cleanup()
    })
  })
})
