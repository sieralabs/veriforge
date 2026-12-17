import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it } from 'vitest'
import { resetAuthClientState, type UserDashboardPayload } from './auth-client'
import {
  formatReviewMode,
  isValidGitBranchName,
  isValidGitHubPrUrl,
  isValidRepoFullName,
  mountUserDashboardPage,
} from './user-dashboard'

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
  src = ''
  alt = ''
  width = 0
  height = 0
  referrerPolicy = ''
  loading = ''
  decoding = ''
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

describe('user-dashboard validators', () => {
  it('strictly validates owner/repo names rejecting dot segments and leading/trailing dots', () => {
    expect(isValidRepoFullName('veriforgeai/veriforge')).toBe(true)
    expect(isValidRepoFullName('my-org/my_repo.v2')).toBe(true)
    expect(isValidRepoFullName('invalid')).toBe(false)
    expect(isValidRepoFullName('https://github.com/a/b')).toBe(false)
    expect(isValidRepoFullName('./repo')).toBe(false)
    expect(isValidRepoFullName('../repo')).toBe(false)
    expect(isValidRepoFullName('owner/.')).toBe(false)
    expect(isValidRepoFullName('owner/..')).toBe(false)
    expect(isValidRepoFullName('owner/.hidden')).toBe(false)
    expect(isValidRepoFullName('owner/trailing.')).toBe(false)
    expect(isValidRepoFullName('-badowner/repo')).toBe(false)
  })

  it('strictly validates GitHub PR URLs and git branch names', () => {
    expect(isValidGitHubPrUrl('https://github.com/veriforgeai/veriforge/pull/120')).toBe(true)
    expect(isValidGitHubPrUrl('https://github.com/org/repo.v2/pull/1/')).toBe(true)
    expect(isValidGitHubPrUrl('https://evil.com/org/repo/pull/1')).toBe(false)
    expect(isValidGitHubPrUrl('https://github.com/org/repo/issues/1')).toBe(false)
    expect(isValidGitHubPrUrl('https://github.com/org/../pull/1')).toBe(false)
    expect(isValidGitHubPrUrl('https://github.com/org/repo/pull/0')).toBe(false)

    expect(isValidGitBranchName('main')).toBe(true)
    expect(isValidGitBranchName('release/v1.2-rc1')).toBe(true)
    expect(isValidGitBranchName('')).toBe(false)
    expect(isValidGitBranchName('a'.repeat(121))).toBe(false)
    expect(isValidGitBranchName('has space')).toBe(false)
    expect(isValidGitBranchName('feat..bad')).toBe(false)
    expect(isValidGitBranchName('-leading-dash')).toBe(false)
    expect(isValidGitBranchName('/leading-slash')).toBe(false)
    expect(isValidGitBranchName('bad@{1}')).toBe(false)
    expect(isValidGitBranchName('trailing.')).toBe(false)
    expect(isValidGitBranchName('branch.lock')).toBe(false)
  })
})

describe('user-dashboard personal isolated tenant UI', () => {
  it('renders isolated workspace, validates launcher/branch inputs, preserves focus, and handles CRUD', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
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

      // Verify zero XSS
      expect(root.findAll((el) => el.tagName === 'SCRIPT')).toHaveLength(0)
      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe(
        "Ada <script>alert(1)</script>'s Dashboard",
      )

      // Quick PR Launcher rejects invalid URL with inline error and preserves keyboard focus
      const badLauncherForm = root.findAll((el) => el.className.includes('vf-ud-launcher-form'))[0]!
      const badLauncherInput = badLauncherForm.findAll((el) => el.tagName === 'INPUT')[0]!
      badLauncherInput.focus()
      badLauncherInput.value = 'https://evil.com/not-a-pr'
      badLauncherForm.submit()
      expect(navigated).toEqual([])
      expect(root.textContent).toContain('Enter a valid public GitHub pull request URL')
      expect(getActiveElement()?.dataset.focusKey).toBe('launcher-pr-input')

      // Valid PR URL navigates cleanly
      const launcherForm = root.findAll((el) => el.className.includes('vf-ud-launcher-form'))[0]!
      const launcherInput = launcherForm.findAll((el) => el.tagName === 'INPUT')[0]!
      launcherInput.value = 'https://github.com/org/app/pull/55'
      launcherForm.submit()
      expect(navigated).toEqual(['/review?pr=https%3A%2F%2Fgithub.com%2Forg%2Fapp%2Fpull%2F55'])

      // Rejects invalid branch name before posting
      const badRepoForm = root.findAll((el) => el.className.includes('vf-ud-repo-form'))[0]!
      badRepoForm.findAll((el) => el.name === 'full_name')[0]!.value = 'sieralabs/veriforge-demo'
      badRepoForm.findAll((el) => el.name === 'default_branch')[0]!.value = '../bad.lock'
      badRepoForm.submit()
      expect(calls).not.toContain('POST /v1/me/repositories')
      expect(root.textContent).toContain('Enter a valid git branch name')

      // Add a valid repository
      const repoForm = root.findAll((el) => el.className.includes('vf-ud-repo-form'))[0]!
      repoForm.findAll((el) => el.name === 'full_name')[0]!.value = 'sieralabs/veriforge-demo'
      repoForm.findAll((el) => el.name === 'default_branch')[0]!.value = 'main'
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
      prefsForm.findAll((el) => el.id === 'vf-ud-display-name')[0]!.value = 'Ada Lovelace'
      prefsForm.findAll((el) => el.id === 'vf-ud-plan')[0]!.value = 'team'
      prefsForm.submit()
      await flush()
      expect(calls).toContain('PATCH /v1/me/preferences')
      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe("Ada Lovelace's Dashboard")

      cleanup()
    })
  })

  it('ignores stale concurrent loadDashboard responses via loadEpoch and normalizes unknown plan values', async () => {
    await withFakeDom(async ({ root }) => {
      let getCount = 0
      let resolveStaleGet!: (res: Response) => void

      const initialPayload = {
        ...sampleDashboard(),
        user: { ...sampleDashboard().user, display_name: 'Initial Name', plan: 'unknown-plan' },
      }
      const stalePayload = {
        ...sampleDashboard(),
        user: { ...sampleDashboard().user, display_name: 'Stale Older Name', plan: 'free' },
      }
      const freshPayload = {
        ...sampleDashboard(),
        user: { ...sampleDashboard().user, display_name: 'Fresh Newer Name', plan: 'pro' },
      }

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/dashboard' && method === 'GET') {
          getCount += 1
          if (getCount === 1) {
            return new Response(JSON.stringify(initialPayload), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          if (getCount === 2) {
            // Hang the second refresh (from review delete) so it resolves AFTER the third refresh
            return new Promise<Response>((resolve) => {
              resolveStaleGet = resolve
            })
          }
          return new Response(JSON.stringify(freshPayload), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/reviews/open-job-1' && method === 'DELETE') {
          return new Response(JSON.stringify({ deleted: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/repositories' && method === 'POST') {
          return new Response(
            JSON.stringify({
              repository: {
                id: 'repo_9',
                full_name: 'veriforgeai/new-repo',
                default_branch: 'main',
                auto_review: true,
                added_at: '2026-12-17T10:30:00Z',
              },
            }),
            { status: 201, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      // Unknown plan from server normalizes safely to 'free' instead of blanking <select>
      const planSelect = root.findAll((el) => el.id === 'vf-ud-plan')[0]!
      expect(planSelect.value).toBe('free')

      // Trigger refresh #2 (hangs) via Delete Review
      root.findAll((el) => el.dataset.deleteReview === 'open-job-1')[0]!.click()
      await flush()

      // Trigger refresh #3 (resolves immediately with Fresh Newer Name) via Add Repo
      const repoForm = root.findAll((el) => el.className.includes('vf-ud-repo-form'))[0]!
      repoForm.findAll((el) => el.name === 'full_name')[0]!.value = 'veriforgeai/new-repo'
      repoForm.findAll((el) => el.name === 'default_branch')[0]!.value = 'main'
      repoForm.submit()
      await flush()
      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe("Fresh Newer Name's Dashboard")

      // Now resolve the older refresh #2: loadEpoch MUST discard it
      resolveStaleGet(
        new Response(JSON.stringify(stalePayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      await flush()
      expect(root.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe("Fresh Newer Name's Dashboard")

      cleanup()
    })
  })

  it('renders @github_login safely alongside workspace slug and renders https:// avatar with initials fallback', async () => {
    await withFakeDom(async ({ root }) => {
      const ghPayload: UserDashboardPayload = {
        ...sampleDashboard(),
        user: {
          ...sampleDashboard().user,
          display_name: 'Ada Lovelace',
          github_login: 'adalovelace',
          avatar_url: 'https://avatars.githubusercontent.com/u/42?v=4',
          auth_provider: 'github',
        },
      }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(ghPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      const ghBadge = root.findAll((el) => el.className.includes('vf-ud-github-badge'))[0]!
      expect(ghBadge.textContent).toBe('@adalovelace')
      expect(root.textContent).toContain('ada-isolated')

      const avatar = root.findAll((el) => el.className.includes('vf-ud-avatar'))[0]!
      const img = avatar.findAll((el) => el.tagName === 'IMG')[0]!
      expect(img).toBeDefined()
      expect(img.className).toBe('vf-avatar-img')
      expect(img.src).toBe('https://avatars.githubusercontent.com/u/42?v=4')
      expect(img.alt).toBe('')
      expect(img.width).toBe(32)
      expect(img.height).toBe(32)
      expect(img.referrerPolicy).toBe('no-referrer')

      // Trigger image error -> falls back automatically to initials
      img.dispatch('error')
      expect(avatar.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      expect(avatar.textContent).toBe('AL')

      cleanup()
    })
  })

  it('never renders <img> for non-https avatar_url in dashboard header', async () => {
    await withFakeDom(async ({ root }) => {
      const unsafePayload: UserDashboardPayload = {
        ...sampleDashboard(),
        user: {
          ...sampleDashboard().user,
          display_name: 'Ada Lovelace',
          github_login: '<img src=x onerror=alert(1)>',
          avatar_url: 'http://evil.example/avatar.png',
        },
      }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(unsafePayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
      })
      await flush()

      expect(root.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      const avatar = root.findAll((el) => el.className.includes('vf-ud-avatar'))[0]!
      expect(avatar.textContent).toBe('AL')
      // Invalid github_login is strictly rejected and never rendered as a badge
      expect(root.findAll((el) => el.className.includes('vf-ud-github-badge'))).toHaveLength(0)

      cleanup()
    })
  })

  it('renders Quick Start · 3 Steps checklist when 0 repos or 0 reviews and hides automatically once both complete', async () => {
    // 1. Fresh user: 0 repos, 0 reviews -> shows Quick Start with both core steps unchecked
    await withFakeDom(async ({ root, getActiveElement }) => {
      const navigated: string[] = []
      const emptyPayload: UserDashboardPayload = {
        ...sampleDashboard(),
        reviews: [],
        repositories: [],
        summary: {
          ...sampleDashboard().summary,
          total_reviews: 0,
          completed_reviews: 0,
          repositories_count: 0,
        },
      }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(emptyPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        onNavigate: (path) => navigated.push(path),
      })
      await flush()

      const qs = root.findAll((el) => el.dataset.section === 'quick-start')[0]
      expect(qs).toBeDefined()
      expect(qs?.textContent).toContain('Quick Start · 3 Steps')
      expect(qs?.textContent).toContain('0/2 core steps complete')

      const step1 = qs!.findAll((el) => el.dataset.step === 'track-repo')[0]!
      const step2 = qs!.findAll((el) => el.dataset.step === 'first-review')[0]!
      expect(step1.dataset.done).toBe('false')
      expect(step2.dataset.done).toBe('false')

      // Repo form has #repo-form id and Step 1 link focuses #vf-ud-repo-name
      const repoForm = root.findAll((el) => el.id === 'repo-form')[0]
      expect(repoForm).toBeDefined()
      const step1Link = qs!.findAll((el) => el.dataset.focusKey === 'qs-track-repo')[0]!
      step1Link.click()
      expect(getActiveElement()?.id).toBe('vf-ud-repo-name')

      // Step 2 and Step 3 links navigate cleanly
      qs!.findAll((el) => el.dataset.focusKey === 'qs-run-review')[0]!.click()
      qs!.findAll((el) => el.dataset.focusKey === 'qs-scopes')[0]!.click()
      qs!.findAll((el) => el.dataset.focusKey === 'qs-billing')[0]!.click()
      expect(navigated).toEqual(['/review', '/scopes', '/settings/billing'])

      cleanup()
    })

    // 2. Partial progress: 1 repo, 0 reviews -> shows Quick Start with Step 1 checked (✓)
    await withFakeDom(async ({ root }) => {
      const partialPayload: UserDashboardPayload = {
        ...sampleDashboard(),
        reviews: [],
      }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(partialPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      const qs = root.findAll((el) => el.dataset.section === 'quick-start')[0]!
      expect(qs).toBeDefined()
      expect(qs.textContent).toContain('1/2 core steps complete')
      const step1 = qs.findAll((el) => el.dataset.step === 'track-repo')[0]!
      const step2 = qs.findAll((el) => el.dataset.step === 'first-review')[0]!
      expect(step1.dataset.done).toBe('true')
      expect(step1.textContent).toContain('✓')
      expect(step2.dataset.done).toBe('false')

      cleanup()
    })

    // 3. Experienced user: >=1 repo AND >=1 review -> Quick Start automatically hides
    await withFakeDom(async ({ root }) => {
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(sampleDashboard()), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      expect(root.findAll((el) => el.dataset.section === 'quick-start')).toHaveLength(0)
      cleanup()
    })
  })

  it('keeps .vf-ud-avatar[hidden] cleanly inside display:none !important guard separate from .vf-ud-quickstart in auth.css', () => {
    const authCss = readFileSync(new URL('./styles/auth.css', import.meta.url), 'utf-8')
    expect(authCss).not.toMatch(/\.vf-avatar-img\[hidden\],\s*\.vf-ud-quickstart\s*\{/)
    expect(authCss).toMatch(/\.vf-ud-avatar\[hidden\],[\s\S]*?\.vf-ud-quickstart\[hidden\],[\s\S]*?display:\s*none\s*!important;/m)
  })

  it('never renders empty <img src=""> elements when avatar_url is blank or missing', async () => {
    await withFakeDom(async ({ root }) => {
      const base = sampleDashboard()
      const payload = { ...base, user: { ...base.user, display_name: 'Ada Lovelace', avatar_url: '' } }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(payload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      expect(root.findAll((el) => el.tagName === 'IMG')).toHaveLength(0)
      const avatar = root.findAll((el) => el.className.includes('vf-ud-avatar'))[0]!
      expect(avatar.textContent).toBe('AL')
      cleanup()
    })
  })

  it('rejects trailing/consecutive hyphens in owner names and dot/lock/bare-@ branch segments', () => {
    expect(isValidRepoFullName('owner-/repo')).toBe(false)
    expect(isValidRepoFullName('own--er/repo')).toBe(false)
    expect(isValidRepoFullName('-owner/repo')).toBe(false)
    expect(isValidRepoFullName(`${'a'.repeat(40)}/repo`)).toBe(false)
    expect(isValidRepoFullName('valid-owner-1/repo')).toBe(true)

    expect(isValidGitHubPrUrl('https://github.com/owner-/repo/pull/1')).toBe(false)
    expect(isValidGitHubPrUrl('https://github.com/own--er/repo/pull/1')).toBe(false)

    for (const badBranch of [
      '@',
      '.hidden',
      'feat/.hidden',
      'feat./sub',
      'feat.lock/sub',
      'main.lock',
      'a..b',
      'feat@{1}',
      'a//b',
      '\nmain',
      'main\x00',
    ]) {
      expect(isValidGitBranchName(badBranch)).toBe(false)
    }
    expect(isValidGitBranchName('release/v1.2.3')).toBe(true)
    expect(isValidGitBranchName('feat/user@handle')).toBe(true)
  })

  it('handles malformed review.mode gracefully without crashing dashboard rendering', async () => {
    expect(formatReviewMode(undefined)).toBe('REVIEW')
    expect(formatReviewMode(null)).toBe('REVIEW')
    expect(formatReviewMode('')).toBe('REVIEW')
    expect(formatReviewMode('   ')).toBe('REVIEW')
    expect(formatReviewMode(42)).toBe('REVIEW')
    expect(formatReviewMode('a'.repeat(64))).toBe('REVIEW')
    expect(formatReviewMode('bad mode!')).toBe('REVIEW')
    expect(formatReviewMode(' security ')).toBe('SECURITY')

    await withFakeDom(async ({ root }) => {
      const basePayload = sampleDashboard()
      const payload: UserDashboardPayload = {
        ...basePayload,
        reviews: [
          {
            ...basePayload.reviews[0]!,
            mode: '',
          },
        ],
      }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(payload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Malformed review record never crashes dashboard rendering
      expect(root.textContent).toContain('My Review History')
      cleanup()
    })
  })

  it('preserves repo and preferences drafts across error re-renders and avoids focusing disabled delete buttons', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      let allowRepoSuccess = false
      let allowPrefsSuccess = false
      let resolveDelete: (() => void) | null = null
      const payload = sampleDashboard()

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = (init?.method ?? 'GET').toUpperCase()
        if (url === '/v1/me/dashboard' && method === 'GET') {
          return new Response(JSON.stringify(payload), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/repositories' && method === 'POST') {
          if (!allowRepoSuccess) {
            return new Response(JSON.stringify({ error: 'Repo already exists' }), {
              status: 409,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          return new Response(
            JSON.stringify({
              repository: {
                id: 'repo_new',
                full_name: 'veriforgeai/new-repo',
                default_branch: 'develop',
                auto_review: true,
                added_at: '2026-12-17T12:00:00Z',
              },
            }),
            {
              status: 201,
              headers: { 'Content-Type': 'application/json' },
            },
          )
        }
        if (url === '/v1/me/preferences' && method === 'PATCH') {
          if (!allowPrefsSuccess) {
            return new Response(JSON.stringify({ error: 'Temporary failure' }), {
              status: 500,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          return new Response(
            JSON.stringify({
              user: { ...payload.user, display_name: 'Saved Ada', plan: 'team' },
              preferences: { severity_threshold: 'critical', auto_review_prs: false, email_digest: true },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url.startsWith('/v1/me/reviews/') && method === 'DELETE') {
          await new Promise<void>((resolve) => {
            resolveDelete = resolve
          })
          return new Response(JSON.stringify({ ok: true }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 200 })
      }

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // 1. Repo form preserves drafts on validation error & API error, clears on success
      let repoInput = root.findAll((el) => el.id === 'vf-ud-repo-name')[0]!
      let branchInput = root.findAll((el) => el.id === 'vf-ud-repo-branch')[0]!
      let repoForm = root.findAll((el) => el.id === 'repo-form')[0]!
      repoInput.value = 'veriforgeai/new-repo'
      repoInput.dispatch('input')
      branchInput.value = 'feat/.invalid'
      branchInput.dispatch('input')
      repoForm.submit()
      expect(root.findAll((el) => el.id === 'vf-ud-repo-name')[0]!.value).toBe('veriforgeai/new-repo')
      expect(root.findAll((el) => el.id === 'vf-ud-repo-branch')[0]!.value).toBe('feat/.invalid')

      // Fix branch, trigger API error -> still preserved
      branchInput = root.findAll((el) => el.id === 'vf-ud-repo-branch')[0]!
      branchInput.value = 'develop'
      branchInput.dispatch('input')
      root.findAll((el) => el.id === 'repo-form')[0]!.submit()
      await flush()
      expect(root.findAll((el) => el.id === 'vf-ud-repo-name')[0]!.value).toBe('veriforgeai/new-repo')
      expect(root.findAll((el) => el.id === 'vf-ud-repo-branch')[0]!.value).toBe('develop')

      // 2. Preferences form preserves unsaved edits across unrelated re-renders & failed save
      const nameInput = root.findAll((el) => el.id === 'vf-ud-display-name')[0]!
      nameInput.value = 'Draft Ada'
      nameInput.dispatch('input')
      const planSelect = root.findAll((el) => el.id === 'vf-ud-plan')[0]!
      planSelect.value = 'team'
      planSelect.dispatch('change')

      // Trigger repo success -> reloads dashboard, repo drafts clear, unsaved prefs survive!
      allowRepoSuccess = true
      root.findAll((el) => el.id === 'repo-form')[0]!.submit()
      await flush()
      expect(root.findAll((el) => el.id === 'vf-ud-repo-name')[0]!.value).toBe('')
      expect(root.findAll((el) => el.id === 'vf-ud-repo-branch')[0]!.value).toBe('main')
      expect(root.findAll((el) => el.id === 'vf-ud-display-name')[0]!.value).toBe('Draft Ada')
      expect(root.findAll((el) => el.id === 'vf-ud-plan')[0]!.value).toBe('team')

      // Failed preferences save preserves unsaved edits
      root.findAll((el) => el.className.includes('vf-ud-prefs-form'))[0]!.submit()
      await flush()
      expect(root.findAll((el) => el.id === 'vf-ud-display-name')[0]!.value).toBe('Draft Ada')

      // Successful preferences save syncs server values
      allowPrefsSuccess = true
      root.findAll((el) => el.className.includes('vf-ud-prefs-form'))[0]!.submit()
      await flush()
      expect(root.findAll((el) => el.id === 'vf-ud-display-name')[0]!.value).toBe('Saved Ada')

      // 3. Clicking focused Delete button moves focus off the now-disabled delete button
      const delBtn = root.findAll((el) => el.dataset.deleteReview === 'open-job-1')[0]!
      delBtn.focus()
      delBtn.click()
      const activeAfterClick = getActiveElement()
      expect(activeAfterClick).not.toBeNull()
      expect(activeAfterClick!.disabled).toBe(false)
      expect(activeAfterClick!.dataset.deleteReview).not.toBe('open-job-1')

      ;(resolveDelete as (() => void) | null)?.()
      await flush()
      cleanup()
    })
  })
})
