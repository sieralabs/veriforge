import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it } from 'vitest'
import { resetAuthClientState, type UserDashboardPayload } from './auth-client'
import {
  fetchGitHubRepos,
  formatReviewMode,
  isValidGitBranchName,
  isValidGitHubOwner,
  isValidGitHubPrUrl,
  isValidRepoFullName,
  mountUserDashboardPage,
  sanitizeGitHubAppInstallUrl,
  truncatePickerDescription,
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
  href = ''
  target = ''
  rel = ''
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

      // Click-to-open on Recent Reviews title link navigates to /review?pr=...
      const openReviewLink = root.findAll((el) => el.dataset.openReview === 'open-job-1')[0]!
      expect(openReviewLink).toBeDefined()
      openReviewLink.click()
      expect(navigated).toEqual([
        '/review?pr=https%3A%2F%2Fgithub.com%2Forg%2Fapp%2Fpull%2F55',
        '/review?pr=https%3A%2F%2Fgithub.com%2Fveriforgeai%2Fveriforge%2Fpull%2F107',
      ])

      // Delete a review
      const delReviewBtn = root.findAll((el) => el.dataset.deleteReview === 'open-job-1')[0]!
      delReviewBtn.click()
      await flush()
      expect(calls).toContain('DELETE /v1/me/reviews/open-job-1')
      expect(root.textContent).toContain('No personal reviews yet.')

      // Workspace Preferences is moved out of /dashboard into /settings
      expect(root.findAll((el) => el.className.includes('vf-ud-prefs-form'))).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.section === 'prefs')).toHaveLength(0)
      expect(root.findAll((el) => el.id === 'vf-ud-display-name')).toHaveLength(0)
      expect(root.findAll((el) => el.id === 'vf-ud-plan')).toHaveLength(0)

      // Calm integrated footer hairline row navigates cleanly to /settings
      const settingsLink = root.findAll((el) => el.dataset.action === 'open-settings')[0]!
      expect(settingsLink.textContent).toBe('Manage in Settings →')
      expect(settingsLink.href).toBe('/settings')
      settingsLink.click()
      expect(navigated[navigated.length - 1]).toBe('/settings')

      // Single primary CTA discipline: Review PR is the ONLY solid Emerald primary button; Add Repo is secondary
      const primaryButtons = root.findAll((el) => el.className.includes('vf-ud-btn-primary'))
      expect(primaryButtons).toHaveLength(1)
      expect(primaryButtons[0]!.textContent).toBe('Review PR →')
      const addRepoBtn = root.findAll((el) => el.dataset.focusKey === 'repo-add-btn')[0]!
      expect(addRepoBtn.className).toContain('vf-ud-btn-secondary')
      expect(addRepoBtn.className).not.toContain('vf-ud-btn-primary')

      // Zero internal jargon anywhere on /dashboard
      expect(root.textContent).not.toContain('Tenant Isolated')
      expect(root.textContent).not.toContain('Isolated tenant')
      expect(root.textContent).not.toContain('Isolated personal tenant')
      expect(root.textContent).not.toContain('Edge OK')
      expect(root.textContent).not.toContain('stateless today')
      expect(root.textContent).not.toContain('Not available')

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

      // Unknown plan from server normalizes safely to 'free' -> 'Free'
      const planPill = root.findAll((el) => el.className.includes('vf-plan-pill'))[0]!
      expect(planPill.textContent).toBe('Free')
      expect(planPill.className).toContain('is-free')
      const kpiStrip = root.findAll((el) => el.dataset.kpiStrip === 'true')[0]!
      expect(kpiStrip.textContent).toContain('Current PlanFree')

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

  it('omits raw debug identity pills and renders https:// avatar with initials fallback', async () => {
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

      expect(root.findAll((el) => el.className.includes('vf-ud-slug-badge'))).toHaveLength(0)
      expect(root.findAll((el) => el.className.includes('vf-ud-github-badge'))).toHaveLength(0)
      expect(root.findAll((el) => el.className.includes('vf-auth-isolation-pill'))).toHaveLength(0)
      expect(root.textContent).not.toContain('@adalovelace')
      expect(root.textContent).not.toContain('ada-isolated')
      expect(root.textContent).not.toContain('Isolated tenant')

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

  it('renders focused First-Run Welcome Hero when 0 repos & 0 reviews and transitions to Active Workspace once a repo or review exists', async () => {
    // 1. Brand-new user: 0 repos, 0 reviews -> First-Run Welcome Hero + Connected Repos + Settings footer
    await withFakeDom(async ({ root, getActiveElement }) => {
      const navigated: string[] = []
      let state: UserDashboardPayload = {
        ...sampleDashboard(),
        user: { ...sampleDashboard().user, display_name: 'Ada Lovelace' },
        reviews: [],
        repositories: [],
        summary: {
          total_reviews: 0,
          completed_reviews: 0,
          total_findings: 0,
          high_critical_findings: 0,
          repositories_count: 0,
        },
      }
      const pickerCalls: string[] = []
      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/dashboard' && method === 'GET') {
          return new Response(JSON.stringify(state), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url.startsWith('/v1/me/github/repos') && method === 'GET') {
          pickerCalls.push(url)
          return new Response(
            JSON.stringify({
              owner: 'adalovelace',
              github_linked: true,
              github_app_install_url: 'https://github.com/apps/veriforge',
              repositories: [
                {
                  full_name: 'adalovelace/analytical-engine',
                  description: 'First verified repo',
                  default_branch: 'main',
                  language: 'TypeScript',
                  stargazers_count: 12,
                  private: false,
                  html_url: 'https://github.com/adalovelace/analytical-engine',
                  updated_at: '2026-12-17T10:00:00Z',
                  already_connected: false,
                },
              ],
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url === '/v1/me/repositories' && method === 'POST') {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            full_name: string
            default_branch?: string
          }
          const added = {
            id: 'repo_first',
            full_name: body.full_name,
            default_branch: body.default_branch ?? 'main',
            auto_review: true,
            added_at: '2026-12-17T10:30:00Z',
          }
          state = {
            ...state,
            repositories: [added],
            summary: { ...state.summary, repositories_count: 1 },
          }
          return new Response(JSON.stringify({ repository: added }), {
            status: 201,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        onNavigate: (path) => navigated.push(path),
      })
      await flush()

      const dashRoot = root.findAll((el) => el.className.includes('vf-ud-root'))[0]!
      expect(dashRoot.dataset.dashboardState).toBe('first-run')

      // No noisy 0/0/0 KPI strip, no Quick Start checklist, no empty Reviews panel, no duplicate Preferences
      expect(root.findAll((el) => el.dataset.kpiStrip === 'true')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.section === 'quick-start')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.section === 'reviews')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.section === 'prefs')).toHaveLength(0)
      expect(root.findAll((el) => el.className.includes('vf-ud-prefs-form'))).toHaveLength(0)

      // Focused First-Run Welcome Hero
      const hero = root.findAll((el) => el.dataset.section === 'welcome-hero')[0]!
      expect(hero).toBeDefined()
      expect(hero.findAll((el) => el.tagName === 'H1')[0]!.textContent).toBe('Welcome, Ada Lovelace')
      expect(hero.textContent).toContain(
        'Connect a GitHub repository or paste a pull request URL to run your first citation-verified review.',
      )
      expect(hero.findAll((el) => el.dataset.focusKey === 'launcher-submit')[0]!.textContent).toBe(
        'Review PR →',
      )

      // Zero debug identity pills beneath welcome subtitle
      expect(hero.findAll((el) => el.className.includes('vf-ud-slug-badge'))).toHaveLength(0)
      expect(hero.findAll((el) => el.className.includes('vf-ud-github-badge'))).toHaveLength(0)
      expect(hero.textContent).not.toContain('ada-isolated')

      // Single Primary CTA discipline: Review PR is the ONLY solid Emerald primary button
      const firstRunPrimaryBtns = root.findAll((el) => el.className.includes('vf-ud-btn-primary'))
      expect(firstRunPrimaryBtns).toHaveLength(1)
      expect(firstRunPrimaryBtns[0]!.textContent).toBe('Review PR →')
      const firstRunAddRepoBtn = root.findAll((el) => el.dataset.focusKey === 'repo-add-btn')[0]!
      expect(firstRunAddRepoBtn.className).toContain('vf-ud-btn-secondary')

      // Hero PR launcher validates invalid URL and preserves focus
      const heroForm = hero.findAll((el) => el.className.includes('vf-ud-launcher-form'))[0]!
      const heroInput = heroForm.findAll((el) => el.id === 'vf-ud-launcher-pr')[0]!
      heroInput.focus()
      heroInput.value = 'not-a-github-pr'
      heroForm.submit()
      expect(getActiveElement()?.dataset.focusKey).toBe('launcher-pr-input')
      expect(root.findAll((el) => el.dataset.section === 'welcome-hero')[0]!.textContent).toContain(
        'Enter a valid public GitHub pull request URL',
      )

      // Valid PR URL navigates to /review?pr=...
      const validHeroForm = root.findAll((el) => el.className.includes('vf-ud-launcher-form'))[0]!
      validHeroForm.findAll((el) => el.id === 'vf-ud-launcher-pr')[0]!.value =
        'https://github.com/veriforgeai/veriforge/pull/164'
      validHeroForm.submit()
      expect(navigated).toEqual([
        '/review?pr=https%3A%2F%2Fgithub.com%2Fveriforgeai%2Fveriforge%2Fpull%2F164',
      ])

      // Single "Import from GitHub" button (in Connected Repositories header, never duplicated in hero)
      const importButtons = root.findAll(
        (el) => el.tagName === 'BUTTON' && el.textContent === 'Import from GitHub',
      )
      expect(importButtons).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.welcomeGithubPicker === 'true')).toHaveLength(0)
      const importToggleBtn = root.findAll((el) => el.dataset.githubPickerToggle === 'true')[0]!
      expect(importToggleBtn.textContent).toBe('Import from GitHub')
      expect(root.findAll((el) => el.dataset.githubPicker === 'true')[0]?.hidden).toBe(true)
      importToggleBtn.click()
      await flush()
      expect(pickerCalls).toEqual(['/v1/me/github/repos'])
      expect(root.findAll((el) => el.dataset.githubPicker === 'true')[0]?.hidden).toBe(false)

      // Connecting a repo via 1-Click Picker transitions cleanly into Active Workspace State
      root.findAll((el) => el.dataset.pickerConnect === 'adalovelace/analytical-engine')[0]!.click()
      await flush()
      const activeRoot = root.findAll((el) => el.className.includes('vf-ud-root'))[0]!
      expect(activeRoot.dataset.dashboardState).toBe('active')
      expect(root.findAll((el) => el.dataset.section === 'welcome-hero')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.kpiStrip === 'true')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.section === 'reviews')).toHaveLength(1)

      cleanup()
    })

    // 2. Active user with 0 repos but >=1 review renders Active Workspace State (KPI strip + Reviews)
    await withFakeDom(async ({ root }) => {
      const reviewOnlyPayload: UserDashboardPayload = {
        ...sampleDashboard(),
        repositories: [],
        summary: {
          ...sampleDashboard().summary,
          repositories_count: 0,
        },
      }
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(reviewOnlyPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      expect(root.findAll((el) => el.dataset.section === 'welcome-hero')).toHaveLength(0)
      expect(root.findAll((el) => el.dataset.kpiStrip === 'true')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.section === 'repos')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.section === 'reviews')).toHaveLength(1)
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
      expect(root.textContent).toContain('Recent Reviews')
      cleanup()
    })
  })

  it('preserves repo drafts across error re-renders and avoids focusing disabled delete buttons', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      let allowRepoSuccess = false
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
      const repoForm = root.findAll((el) => el.id === 'repo-form')[0]!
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

      // Trigger repo success -> reloads dashboard and clears repo drafts
      allowRepoSuccess = true
      root.findAll((el) => el.id === 'repo-form')[0]!.submit()
      await flush()
      expect(root.findAll((el) => el.id === 'vf-ud-repo-name')[0]!.value).toBe('')
      expect(root.findAll((el) => el.id === 'vf-ud-repo-branch')[0]!.value).toBe('main')

      // 2. Clicking focused Delete button moves focus off the now-disabled delete button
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

  it('validates GitHub owners, install URLs, and surrogate-safe descriptions for the repo picker', () => {
    expect(isValidGitHubOwner('octocat')).toBe(true)
    expect(isValidGitHubOwner('veriforge-ai')).toBe(true)
    expect(isValidGitHubOwner('')).toBe(false)
    expect(isValidGitHubOwner('-bad')).toBe(false)
    expect(isValidGitHubOwner('bad-')).toBe(false)
    expect(isValidGitHubOwner('bad--owner')).toBe(false)

    expect(sanitizeGitHubAppInstallUrl('https://github.com/apps/veriforge')).toBe(
      'https://github.com/apps/veriforge',
    )
    expect(sanitizeGitHubAppInstallUrl('http://github.com/apps/veriforge')).toBeUndefined()
    expect(sanitizeGitHubAppInstallUrl('javascript:alert(1)')).toBeUndefined()
    expect(sanitizeGitHubAppInstallUrl('https://evil.example/apps/veriforge')).toBeUndefined()
    expect(sanitizeGitHubAppInstallUrl('https://user@github.com/apps/veriforge')).toBeUndefined()
    expect(sanitizeGitHubAppInstallUrl('https://github.com:8443/apps/veriforge')).toBeUndefined()

    const longEmoji = '🚀'.repeat(20)
    const truncated = truncatePickerDescription(longEmoji, 10)
    expect(Array.from(truncated)).toHaveLength(10)
    expect(truncated.endsWith('…')).toBe(true)
    expect(truncatePickerDescription('abcdef', 1)).toBe('…')
    expect(truncatePickerDescription('abcdef', 0)).toBe('')
    expect(truncatePickerDescription('line one\nline\ttwo')).toBe('line one line two')
  })

  const jsonResp = (body: unknown, status = 200): Response =>
    new Response(JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json' },
    })

  it('fetchGitHubRepos sends same-origin GET, validates owner, surfaces HTTP errors, and respects AbortSignal', async () => {
    const requestedUrls: string[] = []
    const fetchMock: typeof fetch = async (input, init) => {
      requestedUrls.push(String(input))
      expect(init?.credentials).toBe('same-origin')
      expect((init?.headers as Record<string, string>).Accept).toBe('application/json')
      if (String(input).includes('owner=missing-org')) {
        return jsonResp({ error: 'github user or organization not found' }, 404)
      }
      if (String(input).includes('owner=rate-limited')) {
        return new Response('<html><body>429 Too Many Requests</body></html>', {
          status: 429,
          headers: { 'Content-Type': 'text/html' },
        })
      }
      if (String(input).includes('owner=bad-gateway')) {
        return jsonResp({ error: 'failed to fetch repositories from github' }, 502)
      }
      return jsonResp({
        owner: 'octocat',
        github_linked: true,
        github_app_install_url: 'https://github.com/apps/veriforge',
        repositories: [
          {
            full_name: 'octocat/hello-world',
            description: 'Demo repo',
            default_branch: 'main',
            language: 'Go',
            stargazers_count: 42,
            private: false,
            html_url: 'https://github.com/octocat/hello-world',
            updated_at: '2026-12-17T10:00:00Z',
            already_connected: false,
          },
        ],
      })
    }

    const res = await fetchGitHubRepos({ fetchImpl: fetchMock })
    expect(requestedUrls).toEqual(['/v1/me/github/repos'])
    expect(res.owner).toBe('octocat')
    expect(res.github_linked).toBe(true)
    expect(res.github_app_install_url).toBe('https://github.com/apps/veriforge')
    expect(res.repositories).toHaveLength(1)
    expect(res.repositories[0]?.full_name).toBe('octocat/hello-world')

    await expect(fetchGitHubRepos({ owner: 'bad--owner', fetchImpl: fetchMock })).rejects.toMatchObject({
      status: 400,
    })
    expect(requestedUrls).toHaveLength(1)

    await expect(fetchGitHubRepos({ owner: 'missing-org', fetchImpl: fetchMock })).rejects.toMatchObject({
      status: 404,
      message: 'github user or organization not found',
    })
    await expect(fetchGitHubRepos({ owner: 'rate-limited', fetchImpl: fetchMock })).rejects.toMatchObject({
      status: 429,
      message: 'GitHub rate limit exceeded. Please wait a moment and try again.',
    })
    await expect(fetchGitHubRepos({ owner: 'bad-gateway', fetchImpl: fetchMock })).rejects.toMatchObject({
      status: 502,
      message: 'failed to fetch repositories from github',
    })

    const ac = new AbortController()
    ac.abort()
    const abortFetch: typeof fetch = async (_input, init) => {
      if (init?.signal?.aborted) {
        const err = new Error('The operation was aborted.')
        err.name = 'AbortError'
        throw err
      }
      return jsonResp({ owner: '', github_linked: false, github_app_install_url: '', repositories: [] })
    }
    await expect(fetchGitHubRepos({ fetchImpl: abortFetch, signal: ac.signal })).rejects.toMatchObject({
      name: 'AbortError',
    })
  })

  it('supports 1-Click GitHub Repo Picker: load, owner query, filter, per-row connect, error banner, and GitHub App link', async () => {
    await withFakeDom(async ({ root }) => {
      const trackedRepos = [
        {
          id: 'repo-existing',
          full_name: 'octocat/already-tracked',
          default_branch: 'main',
          auto_review: true,
          created_at: '2026-12-17T08:00:00Z',
        },
      ]
      const pickerCalls: string[] = []
      const addedBodies: Array<{ full_name: string; default_branch: string; auto_review: boolean }> = []
      let resolveFirstConnect: (() => void) | null = null
      let failSecondConnect = true

      const fetchImpl: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/dashboard' && method === 'GET') {
          return jsonResp(
            {
              ...sampleDashboard(),
              summary: {
                total_reviews: 1,
                completed_reviews: 1,
                total_findings: 2,
                high_critical_findings: 0,
                repositories_count: trackedRepos.length,
              },
              repositories: [...trackedRepos],
            },
          )
        }
        if (url.startsWith('/v1/me/github/repos') && method === 'GET') {
          pickerCalls.push(url)
          if (url.includes('owner=other-org')) {
            return jsonResp({
              owner: 'other-org',
              github_linked: true,
              github_app_install_url: 'https://github.com/apps/veriforge',
              repositories: [
                {
                  full_name: 'other-org/scanner',
                  description: 'Static scanner',
                  default_branch: 'develop',
                  language: 'Rust',
                  stargazers_count: 108,
                  private: false,
                  html_url: 'https://github.com/other-org/scanner',
                  updated_at: '2026-12-17T10:00:00Z',
                  already_connected: false,
                },
              ],
            })
          }
          return jsonResp({
            owner: 'octocat',
            github_linked: true,
            github_app_install_url: 'https://github.com/apps/veriforge',
            repositories: [
              {
                full_name: 'octocat/hello-world',
                description: 'Demo repository for verified reviews',
                default_branch: 'main',
                language: 'Go',
                stargazers_count: 42,
                private: false,
                html_url: 'https://github.com/octocat/hello-world',
                updated_at: '2026-12-17T10:00:00Z',
                already_connected: false,
              },
              {
                full_name: 'octocat/api-service',
                description: 'Backend API service',
                default_branch: 'trunk',
                language: 'TypeScript',
                stargazers_count: 15,
                private: true,
                html_url: 'https://github.com/octocat/api-service',
                updated_at: '2026-12-17T09:00:00Z',
                already_connected: false,
              },
              {
                full_name: 'octocat/already-tracked',
                description: 'Already tracked on dashboard',
                default_branch: 'main',
                language: 'Python',
                stargazers_count: 7,
                private: false,
                html_url: 'https://github.com/octocat/already-tracked',
                updated_at: '2026-12-16T09:00:00Z',
                already_connected: true,
              },
            ],
          })
        }
        if (url === '/v1/me/repositories' && method === 'POST') {
          const body = JSON.parse(String(init?.body)) as {
            full_name: string
            default_branch: string
            auto_review: boolean
          }
          addedBodies.push(body)
          if (body.full_name === 'octocat/hello-world') {
            return new Promise<Response>((resolve) => {
              resolveFirstConnect = () => {
                trackedRepos.push({
                  id: 'repo-hello',
                  full_name: body.full_name,
                  default_branch: body.default_branch,
                  auto_review: body.auto_review,
                  created_at: '2026-12-17T11:00:00Z',
                })
                resolve(jsonResp({ repository: trackedRepos[trackedRepos.length - 1] }, 201))
              }
            })
          }
          if (body.full_name === 'octocat/api-service' && failSecondConnect) {
            return jsonResp({ error: 'repository limit reached' }, 429)
          }
          return jsonResp({ repository: { id: 'repo-new', ...body } }, 201)
        }
        return jsonResp({ error: 'not found' }, 404)
      }

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl })
      await flush()

      // Picker starts hidden until toggle button is clicked
      expect(root.findAll((el) => el.dataset.githubPicker === 'true')[0]?.hidden).toBe(true)

      const toggleBtn = root.findAll((el) => el.dataset.githubPickerToggle === 'true')[0]!
      expect(toggleBtn.textContent).toBe('Import from GitHub')
      toggleBtn.click()
      await flush()

      expect(pickerCalls).toEqual(['/v1/me/github/repos'])
      expect(root.findAll((el) => el.dataset.githubPicker === 'true')[0]?.hidden).toBe(false)
      expect(root.findAll((el) => el.dataset.githubPickerOwner === 'true')[0]?.value).toBe('octocat')

      // Renders GitHub App install external link safely
      const appLink = root.findAll((el) => el.dataset.githubAppLink === 'true')[0]
      expect(appLink).toBeDefined()
      expect(appLink?.textContent).toContain('Auto-review PRs with GitHub App')
      expect(appLink?.getAttribute('href')).toBe('https://github.com/apps/veriforge')
      expect(appLink?.getAttribute('target')).toBe('_blank')
      expect(appLink?.getAttribute('rel')).toBe('noopener noreferrer')

      // Renders metadata, Connected badge, and + Connect buttons
      const pickerRegion = root.findAll((el) => el.dataset.githubPicker === 'true')[0]!
      expect(pickerRegion.textContent).toContain('octocat/hello-world')
      expect(pickerRegion.textContent).toContain('Go')
      expect(pickerRegion.textContent).toContain('★ 42')
      expect(pickerRegion.textContent).toContain('branch: main')
      expect(root.findAll((el) => el.dataset.pickerConnected === 'octocat/already-tracked')).toHaveLength(1)

      // Client-side filtering narrows list without extra network call
      const filterInput = root.findAll((el) => el.dataset.githubPickerFilter === 'true')[0]!
      filterInput.value = 'typescript'
      filterInput.dispatch('input')
      expect(root.findAll((el) => el.dataset.pickerRepo === 'octocat/api-service')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.pickerRepo === 'octocat/hello-world')).toHaveLength(0)
      expect(pickerCalls).toHaveLength(1)

      // Clear filter
      filterInput.value = ''
      filterInput.dispatch('input')
      expect(root.findAll((el) => Boolean(el.dataset.pickerRepo))).toHaveLength(3)

      // 1-click connect: per-row loading disables only the clicked row
      const connectHelloBtn = root.findAll((el) => el.dataset.pickerConnect === 'octocat/hello-world')[0]!
      connectHelloBtn.click()
      const helloBtnWhileBusy = root.findAll((el) => el.dataset.pickerConnect === 'octocat/hello-world')[0]!
      const apiBtnWhileBusy = root.findAll((el) => el.dataset.pickerConnect === 'octocat/api-service')[0]!
      expect(helloBtnWhileBusy.disabled).toBe(true)
      expect(helloBtnWhileBusy.textContent).toBe('Connecting…')
      expect(apiBtnWhileBusy.disabled).toBe(false)

      // Error on second repo renders picker error banner and re-enables button
      apiBtnWhileBusy.click()
      await flush()
      expect(root.findAll((el) => el.dataset.githubPickerError === 'true')[0]?.textContent).toContain(
        'repository limit reached',
      )
      expect(root.findAll((el) => el.dataset.pickerConnect === 'octocat/api-service')[0]?.disabled).toBe(false)

      // Resolve first repo connect -> instant transition to Connected badge
      ;(resolveFirstConnect as (() => void) | null)?.()
      await flush()
      expect(addedBodies[0]).toEqual({
        full_name: 'octocat/hello-world',
        default_branch: 'main',
        auto_review: true,
      })
      expect(root.findAll((el) => el.dataset.pickerConnected === 'octocat/hello-world')).toHaveLength(1)

      // Load another public GitHub org via owner form
      const ownerInput = root.findAll((el) => el.dataset.githubPickerOwner === 'true')[0]!
      ownerInput.value = 'other-org'
      ownerInput.dispatch('input')
      root.findAll((el) => el.dataset.githubPickerOwnerForm === 'true')[0]!.submit()
      await flush()
      expect(pickerCalls).toEqual(['/v1/me/github/repos', '/v1/me/github/repos?owner=other-org'])
      expect(root.findAll((el) => el.dataset.pickerRepo === 'other-org/scanner')).toHaveLength(1)

      cleanup()
    })
  })

  it('aborts in-flight GitHub repo picker fetch on close and omits unsafe github_app_install_url', async () => {
    await withFakeDom(async ({ root }) => {
      const observedSignals: AbortSignal[] = []
      let callCount = 0

      const fetchImpl: typeof fetch = async (input, init) => {
        const url = String(input)
        if (url === '/v1/me/dashboard') {
          return jsonResp(sampleDashboard())
        }
        if (url.startsWith('/v1/me/github/repos')) {
          callCount += 1
          if (init?.signal) observedSignals.push(init.signal)
          if (callCount === 1) {
            return new Promise<Response>((_resolve, reject) => {
              init?.signal?.addEventListener('abort', () => {
                const err = new Error('Aborted')
                err.name = 'AbortError'
                reject(err)
              })
            })
          }
          return jsonResp({
            owner: '',
            github_linked: false,
            github_app_install_url: 'javascript:alert(1)',
            repositories: [],
          })
        }
        return jsonResp({ error: 'not found' }, 404)
      }

      const cleanup = mountUserDashboardPage(root as unknown as HTMLElement, { fetchImpl })
      await flush()

      // Open -> starts pending fetch, then immediately close -> aborts signal
      root.findAll((el) => el.dataset.githubPickerToggle === 'true')[0]!.click()
      expect(observedSignals).toHaveLength(1)
      expect(observedSignals[0]?.aborted).toBe(false)

      root.findAll((el) => el.dataset.githubPickerToggle === 'true')[0]!.click()
      expect(observedSignals[0]?.aborted).toBe(true)

      // Re-open -> resolves with email-only empty response & malicious install URL omitted
      root.findAll((el) => el.dataset.githubPickerToggle === 'true')[0]!.click()
      await flush()
      expect(root.findAll((el) => el.dataset.githubAppLink === 'true')).toHaveLength(0)
      expect(root.textContent).toContain('Enter a GitHub username or organization above')

      cleanup()
    })
  })

  it('enforces Light/Dark semantic tokens, color-scheme: inherit, [hidden] display:none !important, :focus-visible, and zero hardcoded dark colors in user-dashboard.css', () => {
    const userDashCss = readFileSync(
      new URL('./styles/user-dashboard.css', import.meta.url),
      'utf-8',
    )
    expect(userDashCss).toContain('color-scheme: inherit;')
    expect(userDashCss).not.toContain('color-scheme: dark')
    expect(userDashCss).toMatch(/\.vf-ud-picker\[hidden\][\s\S]*?display:\s*none\s*!important/)
    expect(userDashCss).toContain('var(--bg-surface)')
    expect(userDashCss).toContain('var(--bg-elevated)')
    expect(userDashCss).toContain('var(--border-subtle)')
    expect(userDashCss).toContain('var(--text-primary)')
    expect(userDashCss).toContain('var(--text-tertiary)')
    expect(userDashCss).toContain('var(--cta-primary-bg')
    expect(userDashCss).toContain(':focus-visible')
    expect(userDashCss).toContain('outline: 2px solid var(--accent-bright);')
    expect(userDashCss).not.toMatch(/#[0-9a-fA-F]{3,8}\b/)
    expect(userDashCss).not.toContain('rgba(')
  })

  it('uses a full-width single-column flow (max-width: 1080px) with .vf-ds-* primitives and zero duplicate preferences', async () => {
    const userDashCss = readFileSync(
      new URL('./styles/user-dashboard.css', import.meta.url),
      'utf-8',
    )
    expect(userDashCss).toContain('max-width: 1080px;')
    expect(userDashCss).toContain('.vf-user-dash .vf-ud-sections')
    expect(userDashCss).toContain('.vf-user-dash .vf-ud-welcome-hero')
    expect(userDashCss).toContain('.vf-user-dash .vf-ud-footer')
    expect(userDashCss).not.toContain('.vf-ud-grid')
    expect(userDashCss).not.toContain('.vf-ud-prefs-form')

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

      // Zero lopsided 2-column grid wrappers in DOM
      expect(root.findAll((el) => el.className.includes('vf-ud-grid'))).toHaveLength(0)
      expect(root.findAll((el) => el.className.includes('vf-ud-stack'))).toHaveLength(0)

      const dashRoot = root.findAll((el) => el.className.includes('vf-ud-root'))[0]!
      const topClasses = dashRoot.children
        .filter((child): child is StubEl => child instanceof StubEl)
        .map((child) => child.className)
      expect(topClasses).toEqual([
        'vf-ud-header',
        'vf-ds-card vf-ud-kpis',
        'vf-ds-card vf-ud-launcher-bar',
        'vf-ud-sections',
        'vf-ud-footer',
      ])

      // Shared .vf-ds-* primitives wired cleanly on /dashboard
      expect(root.findAll((el) => el.className.includes('vf-ds-card')).length).toBeGreaterThanOrEqual(4)
      expect(root.findAll((el) => el.className.includes('vf-ds-table-wrap')).length).toBeGreaterThanOrEqual(1)
      expect(root.findAll((el) => el.className.includes('vf-ds-btn-primary'))).toHaveLength(1)
      expect(root.findAll((el) => el.className.includes('vf-ds-btn-outline')).length).toBeGreaterThanOrEqual(2)

      // Single-column KPI strip with unified 4 metrics
      const kpiStrip = root.findAll((el) => el.dataset.kpiStrip === 'true')[0]!
      expect(kpiStrip.textContent).toContain('Reviews Run')
      expect(kpiStrip.textContent).toContain('Open Findings')
      expect(kpiStrip.textContent).toContain('Repositories')
      expect(kpiStrip.textContent).toContain('Current Plan')
      expect(kpiStrip.textContent).toContain('Pro')

      // Single-column section stack order: Connected Repositories -> Recent Reviews (NO Preferences!)
      const sections = root.findAll((el) => el.dataset.layout === 'single-column')[0]!
      expect(sections).toBeDefined()
      const sectionOrder = sections.children
        .filter((child): child is StubEl => child instanceof StubEl)
        .map((child) => child.dataset.section)
      expect(sectionOrder).toEqual(['repos', 'reviews'])

      // Calm integrated footer hairline row to Settings
      const footer = root.findAll((el) => el.dataset.section === 'settings-footer')[0]!
      expect(footer.textContent).toContain('Review rules, notifications & workspace preferences')
      expect(footer.textContent).toContain('Manage in Settings →')

      cleanup()
    })
  })
})
