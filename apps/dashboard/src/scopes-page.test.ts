import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  SCOPE_LANGUAGE_PRESETS,
  SCOPE_REVIEW_PROFILES,
  formatGlobList,
  isValidRepoPattern,
  mountScopesPage,
  parseGlobList,
  parseScopeDeleteResponse,
  parseScopeMutationResponse,
  parseScopesPayload,
  parseWorkspaceScope,
  truncateCodePoints,
  truncateExcerpt,
  type WorkspaceScope,
} from './scopes-page'

const scopesCss = readFileSync(new URL('./styles/scopes.css', import.meta.url), 'utf-8')
const scopesSource = readFileSync(new URL('./scopes-page.ts', import.meta.url), 'utf-8')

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
  rows = 0
  hidden = false
  disabled = false
  checked = false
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
    const event: FakeEvent = {
      type,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true
      },
    }
    const set = this.listeners.get(type)
    if (set) {
      for (const listener of [...set]) {
        listener(event)
      }
    }
    return event
  }

  click(): void {
    if (this.disabled) return
    this.dispatch('click')
  }

  input(nextValue: string): void {
    this.value = nextValue
    this.dispatch('input')
  }

  toggleCheck(nextChecked: boolean): void {
    this.checked = nextChecked
    this.dispatch('change')
  }

  submit(): void {
    this.dispatch('submit')
  }

  findAll(predicate: (el: StubEl) => boolean): StubEl[] {
    const matches: StubEl[] = []
    const walk = (node: StubEl | StubText): void => {
      if (!(node instanceof StubEl)) return
      if (predicate(node)) matches.push(node)
      for (const child of node.children) walk(child)
    }
    walk(this)
    return matches
  }
}

async function withFakeDom(
  fn: (ctx: {
    root: StubEl
    getActiveElement: () => StubEl | null
    setActiveElement: (el: StubEl | null) => void
  }) => Promise<void>,
): Promise<void> {
  const prevDoc = globalThis.document
  let activeEl: StubEl | null = null
  const onFocus = (el: StubEl): void => {
    activeEl = el
  }
  const fakeDoc = {
    createElement(tag: string) {
      return new StubEl(tag, onFocus)
    },
    get activeElement() {
      return activeEl
    },
  }
  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  const root = new StubEl('div', onFocus)
  try {
    await fn({
      root,
      getActiveElement: () => activeEl,
      setActiveElement: (el) => {
        activeEl = el
      },
    })
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = prevDoc
  }
}

async function flush(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve()
  }
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function sampleScopes(): WorkspaceScope[] {
  return [
    {
      id: 'scope_backend',
      name: 'Core Backend Services',
      description: 'Zero-tolerance verification for Go & SQL services.',
      repo_pattern: 'acme/platform-*',
      include_paths: ['services/**', 'migrations/**'],
      exclude_paths: ['**/*.pb.go', 'vendor/**'],
      language_presets: ['go', 'sql', 'docker'],
      review_profile: 'strict',
      custom_instructions: 'Require parameterized SQL queries and explicit context cancellation.',
      enabled: true,
      created_at: '2026-12-10T09:00:00Z',
      updated_at: '2026-12-15T14:30:00Z',
    },
    {
      id: 'scope_frontend',
      name: 'Dashboard Frontend',
      description: 'TypeScript web apps with DOM safety checks.',
      repo_pattern: 'acme/dashboard',
      include_paths: ['src/**'],
      exclude_paths: ['dist/**'],
      language_presets: ['typescript'],
      review_profile: 'balanced',
      custom_instructions: 'Disallow raw HTML injection and verify keyboard accessibility.',
      enabled: false,
      created_at: '2026-12-11T10:00:00Z',
      updated_at: '2026-12-14T11:00:00Z',
    },
  ]
}

const SAMPLE_YAML = `version: 1
scopes:
  - name: Core Backend Services
    repo_pattern: "acme/platform-*"
    review_profile: strict
    language_presets: [go, sql, docker]
    enabled: true
`

describe('scopes-page parsers and helpers', () => {
  it('validates repo patterns strictly and parses glob lists cleanly', () => {
    expect(isValidRepoPattern('*')).toBe(true)
    expect(isValidRepoPattern('acme/*')).toBe(true)
    expect(isValidRepoPattern('acme/payments-api')).toBe(true)
    expect(isValidRepoPattern('')).toBe(false)
    expect(isValidRepoPattern('   ')).toBe(false)
    expect(isValidRepoPattern('../secret')).toBe(false)
    expect(isValidRepoPattern('acme//repo')).toBe(false)
    expect(isValidRepoPattern('/leading')).toBe(false)
    expect(isValidRepoPattern('trailing/')).toBe(false)
    expect(isValidRepoPattern('acme/repo with space')).toBe(false)

    expect(parseGlobList('src/**, services/**, src/**, , ')).toEqual(['src/**', 'services/**'])
    expect(formatGlobList(['src/**', 'services/**'])).toBe('src/**, services/**')
  })

  it('truncates by Unicode code points without splitting surrogate pairs', () => {
    const astralText = '🚀🔒🔥💎🎯'
    // Each astral emoji is 2 UTF-16 code units; code-point truncation keeps whole characters.
    expect(astralText.length).toBe(10)
    expect(truncateCodePoints(astralText, 3)).toBe('🚀🔒🔥')
    expect(truncateExcerpt('🚀🔒🔥💎🎯', 4)).toBe('🚀🔒🔥…')
    expect(truncateExcerpt('short text', 20)).toBe('short text')
  })

  it('fails closed on missing/empty repo_pattern or invalid scope fields', () => {
    const base = sampleScopes()[0]!
    expect(parseWorkspaceScope(base)).toEqual(base)

    // Missing or empty repo_pattern MUST fail closed (never coerce to '*')
    expect(parseWorkspaceScope({ ...base, repo_pattern: '' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, repo_pattern: '   ' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, repo_pattern: undefined })).toBeNull()
    expect(parseWorkspaceScope({ ...base, repo_pattern: 42 })).toBeNull()

    // Invalid review_profile, language_presets, enabled, paths, timestamps
    expect(parseWorkspaceScope({ ...base, review_profile: 'paranoid' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, language_presets: ['go', 'cobol'] })).toBeNull()
    expect(parseWorkspaceScope({ ...base, language_presets: 'go' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, enabled: 'true' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, include_paths: 'src/**' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, exclude_paths: [123] })).toBeNull()
    expect(parseWorkspaceScope({ ...base, id: '' })).toBeNull()
    expect(parseWorkspaceScope({ ...base, updated_at: '' })).toBeNull()

    // parseScopesPayload rejects invalid top-level shapes
    expect(() => parseScopesPayload(null)).toThrow()
    expect(() => parseScopesPayload({ scopes: [] })).toThrow()
    expect(() => parseScopesPayload({ scopes: 'bad', yaml_preview: '' })).toThrow()

    // Drops malformed items inside scopes[] while preserving valid items
    const parsed = parseScopesPayload({
      scopes: [base, { ...base, id: 'bad_missing_repo', repo_pattern: '' }],
      yaml_preview: SAMPLE_YAML,
    })
    expect(parsed.scopes).toHaveLength(1)
    expect(parsed.scopes[0]?.id).toBe('scope_backend')

    // Mutation & delete response validators
    expect(() => parseScopeMutationResponse({ scope: base })).toThrow()
    expect(() => parseScopeMutationResponse({ scope: { ...base, repo_pattern: '' }, yaml_preview: '' })).toThrow()
    expect(() => parseScopeDeleteResponse({ deleted: false, yaml_preview: '' })).toThrow()
    expect(parseScopeDeleteResponse({ deleted: true, yaml_preview: 'version: 1\n' })).toEqual({
      deleted: true,
      yaml_preview: 'version: 1\n',
    })
  })

  it('exposes all 6 language stack presets and 3 review profiles', () => {
    expect(SCOPE_LANGUAGE_PRESETS.map((p) => p.id)).toEqual([
      'typescript',
      'go',
      'python',
      'rust',
      'sql',
      'docker',
    ])
    expect(SCOPE_REVIEW_PROFILES.map((p) => p.id)).toEqual(['fast', 'balanced', 'strict'])
  })
})

describe('mountScopesPage', () => {
  it('loads scopes with same-origin credentials, renders Visual Editor cards, and switches Visual <-> YAML mode with Copy YAML', async () => {
    await withFakeDom(async ({ root }) => {
      const calls: Array<{ url: string; init?: RequestInit }> = []
      const fetchMock: typeof fetch = async (input, init) => {
        calls.push({ url: String(input), init })
        return jsonResponse({ scopes: sampleScopes(), yaml_preview: SAMPLE_YAML })
      }

      const written: string[] = []
      const prevNavigator = globalThis.navigator
      Object.defineProperty(globalThis, 'navigator', {
        configurable: true,
        value: {
          clipboard: {
            writeText: async (txt: string) => {
              written.push(txt)
            },
          },
        },
      })

      try {
        const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
        await flush()

        expect(calls).toHaveLength(1)
        expect(calls[0]?.url).toBe('/v1/me/scopes')
        expect(calls[0]?.init?.credentials).toBe('same-origin')

        expect(root.textContent).toContain('Review Rules & Repo Scopes')
        expect(root.textContent).toContain('Live · Tenant Isolated')
        expect(root.textContent).toContain('without digging through 60 individual linter switches')
        expect(root.textContent).toContain('Core Backend Services')
        expect(root.textContent).toContain('acme/platform-*')
        expect(root.textContent).toContain('Strict')
        expect(root.textContent).toContain('Include: services/**')
        expect(root.textContent).toContain('Exclude: **/*.pb.go')

        // Check Label-in-Name compliance on toggle, edit, delete buttons
        const toggleBtn = root.findAll((el) => el.dataset.scopeToggle === 'scope_backend')[0]!
        expect(toggleBtn.getAttribute('aria-pressed')).toBe('true')
        expect(toggleBtn.textContent).toBe('Enabled')
        expect(toggleBtn.getAttribute('aria-label')).toContain('Enabled')
        expect(toggleBtn.getAttribute('aria-label')).toContain('Core Backend Services')

        const editBtn = root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!
        expect(editBtn.getAttribute('aria-label')).toContain(editBtn.textContent)

        const deleteBtn = root.findAll((el) => el.dataset.scopeDelete === 'scope_backend')[0]!
        expect(deleteBtn.getAttribute('aria-label')).toContain(deleteBtn.textContent)

        // Default mode: visual visible, form panel collapsed initially, YAML hidden
        const visualBtn = root.findAll((el) => el.dataset.modeToggle === 'visual')[0]!
        const yamlBtn = root.findAll((el) => el.dataset.modeToggle === 'yaml')[0]!
        const visualPanel = root.findAll((el) => el.dataset.scopesVisualPanel === 'true')[0]!
        const formPanel = root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!
        const yamlPanel = root.findAll((el) => el.dataset.scopesYamlPanel === 'true')[0]!
        const newScopeBtn = root.findAll((el) => el.dataset.newScope === 'true')[0]!
        expect(visualBtn.getAttribute('aria-pressed')).toBe('true')
        expect(yamlBtn.getAttribute('aria-pressed')).toBe('false')
        expect(visualPanel.hidden).toBe(false)
        expect(formPanel.hidden).toBe(true)
        expect(newScopeBtn.textContent).toBe('+ New Scope Rule')
        expect(newScopeBtn.getAttribute('aria-expanded')).toBe('false')
        expect(yamlPanel.hidden).toBe(true)

        // Switch to YAML Preview mode
        yamlBtn.click()
        await flush()

        const yamlBtnAfter = root.findAll((el) => el.dataset.modeToggle === 'yaml')[0]!
        const visualBtnAfter = root.findAll((el) => el.dataset.modeToggle === 'visual')[0]!
        const visualPanelAfter = root.findAll((el) => el.dataset.scopesVisualPanel === 'true')[0]!
        const yamlPanelAfter = root.findAll((el) => el.dataset.scopesYamlPanel === 'true')[0]!
        const pre = root.findAll((el) => el.dataset.yamlPreview === 'true')[0]!

        expect(yamlBtnAfter.getAttribute('aria-pressed')).toBe('true')
        expect(visualBtnAfter.getAttribute('aria-pressed')).toBe('false')
        expect(visualPanelAfter.hidden).toBe(true)
        expect(yamlPanelAfter.hidden).toBe(false)
        expect(pre.textContent).toContain('repo_pattern: "acme/platform-*"')
        expect(yamlPanelAfter.textContent).toContain('veriforge.yaml 1:1')

        // 1-click Copy YAML
        const copyBtn = root.findAll((el) => el.dataset.copyYaml === 'panel')[0]!
        copyBtn.click()
        await flush()

        expect(written).toEqual([SAMPLE_YAML])
        const yamlBanner = root.findAll((el) => el.dataset.feedbackSlot === 'yaml')[0]!
        expect(yamlBanner.hidden).toBe(false)
        expect(yamlBanner.getAttribute('aria-live')).toBe('polite')
        expect(yamlBanner.textContent).toContain('Copied veriforge.yaml')

        cleanup()
      } finally {
        Object.defineProperty(globalThis, 'navigator', {
          configurable: true,
          value: prevNavigator,
        })
      }
    })
  })

  it('creates a new scope with language presets, profile, globs, and custom instructions, and validates invalid input', async () => {
    await withFakeDom(async ({ root }) => {
      let postBody: Record<string, unknown> | null = null
      const fetchMock: typeof fetch = async (input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET' && String(input) === '/v1/me/scopes') {
          return jsonResponse({ scopes: [], yaml_preview: '# empty\n' })
        }
        if (method === 'POST' && String(input) === '/v1/me/scopes') {
          postBody = JSON.parse(String(init?.body)) as Record<string, unknown>
          return jsonResponse(
            {
              scope: {
                id: 'scope_rust_sec',
                name: postBody.name,
                description: postBody.description,
                repo_pattern: postBody.repo_pattern,
                include_paths: postBody.include_paths,
                exclude_paths: postBody.exclude_paths,
                language_presets: postBody.language_presets,
                review_profile: postBody.review_profile,
                custom_instructions: postBody.custom_instructions,
                enabled: postBody.enabled,
                created_at: '2026-12-17T12:00:00Z',
                updated_at: '2026-12-17T12:00:00Z',
              },
              yaml_preview: 'version: 1\nscopes:\n  - name: Rust Security Core\n',
            },
            201,
          )
        }
        return jsonResponse({}, 404)
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Form starts collapsed; clicking "+ New Scope Rule" opens it cleanly
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(true)
      root.findAll((el) => el.dataset.newScope === 'true')[0]!.click()
      await flush()
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(false)

      // Invalid submission (empty name) -> assertive error, no POST
      const form0 = root.findAll((el) => el.dataset.scopesForm === 'true')[0]!
      form0.submit()
      await flush()

      const errBanner0 = root.findAll((el) => el.dataset.feedbackSlot === 'form')[0]!
      expect(errBanner0.hidden).toBe(false)
      expect(errBanner0.getAttribute('aria-live')).toBe('assertive')
      expect(errBanner0.getAttribute('role')).toBe('alert')
      expect(errBanner0.textContent).toContain('Rule name is required')
      expect(postBody).toBeNull()

      // Invalid repo pattern -> assertive error, no POST
      root.findAll((el) => el.id === 'vf-scope-name')[0]!.input('Rust Security Core')
      root.findAll((el) => el.id === 'vf-scope-repo-pattern')[0]!.input('../traversal')
      root.findAll((el) => el.dataset.scopesForm === 'true')[0]!.submit()
      await flush()

      const errBanner1 = root.findAll((el) => el.dataset.feedbackSlot === 'form')[0]!
      expect(errBanner1.getAttribute('aria-live')).toBe('assertive')
      expect(errBanner1.textContent).toContain('Repository pattern')
      expect(postBody).toBeNull()

      // Fill valid form with language presets + strict profile
      root.findAll((el) => el.id === 'vf-scope-repo-pattern')[0]!.input('acme/sandbox-*')
      root.findAll((el) => el.id === 'vf-scope-description')[0]!.input('Strict Rust sandbox rules')
      root.findAll((el) => el.id === 'vf-scope-profile-strict')[0]!.toggleCheck(true)
      root.findAll((el) => el.id === 'vf-scope-lang-rust')[0]!.toggleCheck(true)
      root.findAll((el) => el.id === 'vf-scope-lang-docker')[0]!.toggleCheck(true)
      root.findAll((el) => el.id === 'vf-scope-include-paths')[0]!.input('crates/**, Dockerfile')
      root.findAll((el) => el.id === 'vf-scope-exclude-paths')[0]!.input('target/**')
      root
        .findAll((el) => el.id === 'vf-scope-custom-instructions')[0]!
        .input('Flag any unsafe block without SAFETY comment.')

      root.findAll((el) => el.dataset.scopesForm === 'true')[0]!.submit()
      await flush()

      expect(postBody).toEqual({
        name: 'Rust Security Core',
        description: 'Strict Rust sandbox rules',
        repo_pattern: 'acme/sandbox-*',
        include_paths: ['crates/**', 'Dockerfile'],
        exclude_paths: ['target/**'],
        language_presets: ['rust', 'docker'],
        review_profile: 'strict',
        custom_instructions: 'Flag any unsafe block without SAFETY comment.',
        enabled: true,
      })

      expect(root.textContent).toContain('Rust Security Core')
      expect(root.textContent).toContain('acme/sandbox-*')
      // Form closes cleanly after creation and shows confirmation above the list
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(true)
      const okBanner = root.findAll((el) => el.dataset.feedbackSlot === 'scopes')[0]!
      expect(okBanner.hidden).toBe(false)
      expect(okBanner.getAttribute('aria-live')).toBe('polite')
      expect(okBanner.textContent).toContain('Created review scope "Rust Security Core"')

      // Verify yaml_preview updated from POST response
      root.findAll((el) => el.dataset.modeToggle === 'yaml')[0]!.click()
      await flush()
      expect(root.findAll((el) => el.dataset.yamlPreview === 'true')[0]!.textContent).toContain(
        'name: Rust Security Core',
      )

      cleanup()
    })
  })

  it('edits an existing scope via PATCH and supports Cancel Edit', async () => {
    await withFakeDom(async ({ root }) => {
      let patchUrl = ''
      const patchBodies: Array<Record<string, unknown>> = []
      const initial = sampleScopes()

      const fetchMock: typeof fetch = async (input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') {
          return jsonResponse({ scopes: initial, yaml_preview: SAMPLE_YAML })
        }
        if (method === 'PATCH') {
          patchUrl = String(input)
          const parsedBody = JSON.parse(String(init?.body)) as Record<string, unknown>
          patchBodies.push(parsedBody)
          return jsonResponse({
            scope: {
              ...initial[0]!,
              ...parsedBody,
              updated_at: '2026-12-17T13:00:00Z',
            },
            yaml_preview: 'version: 1\nscopes:\n  - name: Updated Backend Scope\n',
          })
        }
        return jsonResponse({}, 404)
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Form panel hidden initially
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(true)

      // Click Edit on scope_backend -> opens form populated with scope data
      root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!.click()
      await flush()

      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(false)
      expect(root.findAll((el) => el.id === 'vf-scope-name')[0]!.value).toBe('Core Backend Services')
      expect(root.findAll((el) => el.id === 'vf-scope-repo-pattern')[0]!.value).toBe('acme/platform-*')
      expect(root.findAll((el) => el.id === 'vf-scope-lang-go')[0]!.checked).toBe(true)
      expect(root.findAll((el) => el.dataset.focusKey === 'scope-form-cancel')[0]!.textContent).toBe(
        'Cancel Edit',
      )

      // Click Cancel Edit -> resets form and collapses form panel
      root.findAll((el) => el.dataset.focusKey === 'scope-form-cancel')[0]!.click()
      await flush()
      expect(root.findAll((el) => el.id === 'vf-scope-name')[0]!.value).toBe('')
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(true)

      // Click Edit again, change name & profile, and save via PATCH
      root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!.click()
      await flush()
      root.findAll((el) => el.id === 'vf-scope-name')[0]!.input('Updated Backend Scope')
      root.findAll((el) => el.id === 'vf-scope-profile-fast')[0]!.toggleCheck(true)
      root.findAll((el) => el.dataset.scopesForm === 'true')[0]!.submit()
      await flush()

      expect(patchUrl).toBe('/v1/me/scopes/scope_backend')
      expect(patchBodies).toHaveLength(1)
      expect(patchBodies[0]?.name).toBe('Updated Backend Scope')
      expect(patchBodies[0]?.review_profile).toBe('fast')
      expect(root.textContent).toContain('Updated Backend Scope')
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(true)

      cleanup()
    })
  })

  it('prevents concurrent mutations per scope (disables Toggle, Edit, Delete together) and restores focus to h1 after Delete', async () => {
    await withFakeDom(async ({ root, getActiveElement, setActiveElement }) => {
      let resolveToggle!: (res: Response) => void
      let resolveDelete!: (res: Response) => void
      let patchCount = 0
      let deleteCount = 0
      const initial = sampleScopes()

      const fetchMock: typeof fetch = async (input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') {
          return jsonResponse({ scopes: initial, yaml_preview: SAMPLE_YAML })
        }
        if (method === 'PATCH' && String(input) === '/v1/me/scopes/scope_backend') {
          patchCount += 1
          return new Promise<Response>((resolve) => {
            resolveToggle = resolve
          })
        }
        if (method === 'DELETE' && String(input) === '/v1/me/scopes/scope_backend') {
          deleteCount += 1
          return new Promise<Response>((resolve) => {
            resolveDelete = resolve
          })
        }
        return jsonResponse({}, 404)
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Start toggle -> Toggle, Edit, Delete on scope_backend must ALL be disabled
      root.findAll((el) => el.dataset.scopeToggle === 'scope_backend')[0]!.click()
      await flush()

      const toggleBusy = root.findAll((el) => el.dataset.scopeToggle === 'scope_backend')[0]!
      const editBusy = root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!
      const deleteBusy = root.findAll((el) => el.dataset.scopeDelete === 'scope_backend')[0]!
      expect(toggleBusy.disabled).toBe(true)
      expect(editBusy.disabled).toBe(true)
      expect(deleteBusy.disabled).toBe(true)

      // Sibling scope remains interactive
      expect(root.findAll((el) => el.dataset.scopeDelete === 'scope_frontend')[0]!.disabled).toBe(false)

      // Attempt duplicate click while busy -> ignored
      toggleBusy.click()
      deleteBusy.click()
      expect(patchCount).toBe(1)
      expect(deleteCount).toBe(0)

      resolveToggle(
        jsonResponse({
          scope: { ...initial[0]!, enabled: false },
          yaml_preview: 'version: 1\nscopes: []\n',
        }),
      )
      await flush()

      const toggleAfter = root.findAll((el) => el.dataset.scopeToggle === 'scope_backend')[0]!
      expect(toggleAfter.disabled).toBe(false)
      expect(toggleAfter.getAttribute('aria-pressed')).toBe('false')
      expect(toggleAfter.textContent).toBe('Disabled')

      // Focus Delete button, then delete scope_backend -> focus must safely fall back to <h1 tabindex="-1">
      const delBtn = root.findAll((el) => el.dataset.scopeDelete === 'scope_backend')[0]!
      setActiveElement(delBtn)
      delBtn.click()
      await flush()

      expect(root.findAll((el) => el.dataset.scopeToggle === 'scope_backend')[0]!.disabled).toBe(true)
      expect(root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!.disabled).toBe(true)
      expect(root.findAll((el) => el.dataset.scopeDelete === 'scope_backend')[0]!.disabled).toBe(true)

      resolveDelete(jsonResponse({ deleted: true, yaml_preview: '# after delete\n' }))
      await flush()

      expect(root.findAll((el) => el.dataset.scopeId === 'scope_backend')).toHaveLength(0)
      const focused = getActiveElement()
      expect(focused?.tagName).toBe('H1')
      expect(focused?.getAttribute('tabindex')).toBe('-1')

      cleanup()
    })
  })

  it('uses loadEpoch + inFlightLoadEpoch so mutations supersede stale refreshes without leaving Refresh stuck', async () => {
    await withFakeDom(async ({ root }) => {
      let getCount = 0
      let resolveStaleRefresh!: (res: Response) => void
      const initial = sampleScopes()

      const fetchMock: typeof fetch = async (_input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') {
          getCount += 1
          if (getCount === 1) {
            return jsonResponse({ scopes: initial, yaml_preview: SAMPLE_YAML })
          }
          return new Promise<Response>((resolve) => {
            resolveStaleRefresh = resolve
          })
        }
        if (method === 'POST') {
          return jsonResponse(
            {
              scope: {
                ...initial[0]!,
                id: 'scope_fresh',
                name: 'Fresh Newer Scope',
              },
              yaml_preview: 'version: 1\n# fresh\n',
            },
            201,
          )
        }
        return jsonResponse({}, 404)
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Trigger background refresh that hangs
      root.findAll((el) => el.dataset.focusKey === 'scopes-refresh')[0]!.click()
      await flush()
      const refreshingBtn = root.findAll((el) => el.dataset.focusKey === 'scopes-refresh')[0]!
      expect(refreshingBtn.disabled).toBe(true)
      expect(refreshingBtn.textContent).toBe('Refreshing…')

      // Open create form and complete a newer POST mutation while refresh is still in flight
      root.findAll((el) => el.dataset.newScope === 'true')[0]!.click()
      await flush()
      root.findAll((el) => el.id === 'vf-scope-name')[0]!.input('Fresh Newer Scope')
      root.findAll((el) => el.id === 'vf-scope-repo-pattern')[0]!.input('acme/fresh')
      root.findAll((el) => el.dataset.scopesForm === 'true')[0]!.submit()
      await flush()

      expect(root.textContent).toContain('Fresh Newer Scope')
      const unstuckBtn = root.findAll((el) => el.dataset.focusKey === 'scopes-refresh')[0]!
      expect(unstuckBtn.disabled).toBe(false)
      expect(unstuckBtn.textContent).toBe('Refresh')

      // Resolve the older stale GET -> MUST be discarded!
      resolveStaleRefresh(
        jsonResponse({
          scopes: [{ ...initial[0]!, id: 'scope_stale', name: 'Stale Older Scope' }],
          yaml_preview: '# stale\n',
        }),
      )
      await flush()

      expect(root.textContent).toContain('Fresh Newer Scope')
      expect(root.textContent).not.toContain('Stale Older Scope')
      expect(root.findAll((el) => el.dataset.focusKey === 'scopes-refresh')[0]!.disabled).toBe(false)

      cleanup()
    })
  })

  it('preserves dirty form drafts across background refreshes (formDirty)', async () => {
    await withFakeDom(async ({ root }) => {
      let getCount = 0
      const initial = sampleScopes()

      const fetchMock: typeof fetch = async () => {
        getCount += 1
        if (getCount === 1) {
          return jsonResponse({ scopes: initial, yaml_preview: SAMPLE_YAML })
        }
        return jsonResponse({
          scopes: [
            {
              ...initial[0]!,
              name: 'Server Updated Name',
              custom_instructions: 'Server instructions',
            },
          ],
          yaml_preview: 'version: 1\n# refreshed\n',
        })
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Load scope_backend into editor and modify fields (formDirty becomes true)
      root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!.click()
      await flush()
      root.findAll((el) => el.id === 'vf-scope-name')[0]!.input('My Unsaved Draft Name')
      root
        .findAll((el) => el.id === 'vf-scope-custom-instructions')[0]!
        .input('Do not overwrite my unsaved custom rules!')

      // Trigger background refresh
      root.findAll((el) => el.dataset.focusKey === 'scopes-refresh')[0]!.click()
      await flush()

      // List card reflects refreshed server name, while form draft is preserved intact!
      expect(root.textContent).toContain('Server Updated Name')
      expect(root.findAll((el) => el.id === 'vf-scope-name')[0]!.value).toBe('My Unsaved Draft Name')
      expect(root.findAll((el) => el.id === 'vf-scope-custom-instructions')[0]!.value).toBe(
        'Do not overwrite my unsaved custom rules!',
      )

      cleanup()
    })
  })

  it('respects external AbortSignal and cleans up DOM on unmount', async () => {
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
      const cleanup = mountScopesPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        signal: externalController.signal,
      })

      expect(observedSignal?.aborted).toBe(false)
      externalController.abort()
      expect(observedSignal?.aborted).toBe(true)

      resolveFetch(jsonResponse({ scopes: sampleScopes(), yaml_preview: SAMPLE_YAML }))
      await flush()

      expect(root.textContent).not.toContain('Core Backend Services')

      cleanup()
      expect(root.children).toHaveLength(0)
    })
  })

  it('renders an assertive error panel on initial load failure and recovers via Retry', async () => {
    await withFakeDom(async ({ root }) => {
      let attempt = 0
      const fetchMock: typeof fetch = async () => {
        attempt += 1
        if (attempt === 1) {
          return jsonResponse({ error: 'Tenant scope store unavailable' }, 503)
        }
        return jsonResponse({ scopes: sampleScopes(), yaml_preview: SAMPLE_YAML })
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      expect(root.textContent).toContain('Tenant scope store unavailable')
      const alerts = root.findAll((el) => el.getAttribute('aria-live') === 'assertive')
      expect(alerts.length).toBeGreaterThan(0)

      root.findAll((el) => el.dataset.focusKey === 'scopes-retry')[0]!.click()
      await flush()

      expect(root.textContent).toContain('Core Backend Services')
      cleanup()
    })
  })

  it('keeps an unsaved dirty draft as a new scope if the edited scope is deleted', async () => {
    await withFakeDom(async ({ root }) => {
      const initial = sampleScopes()
      const fetchMock: typeof fetch = async (_input, init) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') {
          return jsonResponse({ scopes: initial, yaml_preview: SAMPLE_YAML })
        }
        if (method === 'DELETE') {
          return jsonResponse({ deleted: true, yaml_preview: '# remaining\n' })
        }
        return jsonResponse({}, 404)
      }

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      // Open edit form and dirty it
      root.findAll((el) => el.dataset.scopeEdit === 'scope_backend')[0]!.click()
      await flush()
      root.findAll((el) => el.id === 'vf-scope-name')[0]!.input('Unsaved Draft Kept')

      // Delete the scope being edited
      root.findAll((el) => el.dataset.scopeDelete === 'scope_backend')[0]!.click()
      await flush()

      // Switched back to create mode (form stays open with Cancel button), preserving user's draft!
      expect(root.findAll((el) => el.dataset.scopesFormPanel === 'true')[0]!.hidden).toBe(false)
      expect(root.findAll((el) => el.dataset.focusKey === 'scope-form-cancel')[0]!.textContent).toBe('Cancel')
      expect(root.findAll((el) => el.id === 'vf-scope-name')[0]!.value).toBe('Unsaved Draft Kept')
      cleanup()
    })
  })

  it('renders XSS payloads safely as text and contains zero unsafe DOM sinks or CSS imports', async () => {
    await withFakeDom(async ({ root }) => {
      const xssPayload = '<img src=x onerror=alert(1)><script>window.__pwn=1</script>'
      const fetchMock: typeof fetch = async () =>
        jsonResponse({
          scopes: [
            {
              ...sampleScopes()[0]!,
              name: xssPayload,
              description: xssPayload,
              custom_instructions: xssPayload,
            },
          ],
          yaml_preview: `name: "${xssPayload}"\n`,
        })

      const cleanup = mountScopesPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flush()

      expect(root.findAll((el) => el.tagName === 'SCRIPT' || el.tagName === 'IMG')).toHaveLength(0)
      expect(root.textContent).toContain(xssPayload)

      cleanup()
    })

    // Static security & hygiene assertions on scopes-page.ts
    expect(scopesSource).not.toContain('innerHTML')
    expect(scopesSource).not.toContain('outerHTML')
    expect(scopesSource).not.toContain('insertAdjacentHTML')
    expect(scopesSource).not.toContain('document.write')
    expect(scopesSource).not.toContain('eval(')
    expect(scopesSource).not.toContain('new Function')
    expect(scopesSource).not.toContain('querySelector')
    expect(scopesSource).not.toMatch(/import\s+['"][^'"]*\.css['"]/)
  })

  it('enforces dark color-scheme, flat full-width layout, WCAG AA placeholder contrast (#9ca3af), top-level [hidden], and :focus-visible outlines in scopes.css', () => {
    expect(scopesCss).toContain('color-scheme: dark;')
    expect(scopesCss).toContain('var(--bg-canvas, #09090b)')
    expect(scopesCss).toContain('color: #9ca3af;')
    expect(scopesCss).toContain('grid-template-columns: repeat(3, minmax(0, 1fr));')
    expect(scopesCss).toContain('overflow-wrap: break-word;')
    expect(scopesCss).toContain('flex-wrap: wrap;')
    expect(scopesCss).toMatch(/^\[hidden\],/m)
    expect(scopesCss).toContain('.vf-scopes-root [hidden]')
    expect(scopesCss).toContain('display: none !important;')
    expect(scopesCss).toContain(':focus-visible')
    expect(scopesCss).toContain('outline: 2px solid #34d399;')
    expect(scopesCss).not.toContain('outline: none')
  })
})
