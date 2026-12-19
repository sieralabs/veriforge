import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { setCachedAuthUser } from './auth-client'
import { resetOnboardingState } from './onboarding'
import { clearAllSessionReviews } from './session-reviews'
import { GITHUB_APP_INSTALL_URL, INSTALL_COMMANDS } from './site-config'
import {
  assertOpenReviewPayload,
  buildOpenReviewFixPrompt,
  buildOpenReviewMarkdown,
  emptyFindingsMessage,
  findingBadges,
  isPartialReview,
  isSafeHttpUrl,
  isTerminalOpenStatus,
  mergePolledOpenReview,
  modelSummary,
  mountOpenReviewPage,
  normalizeGitHubPullRequestUrl,
  normalizeOpenReviewMode,
  openReviewCoverageSummary,
  openReviewErrorMessage,
  parseOpenReviewTruncation,
  truncationBannerLines,
  SAMPLE_PR_URL,
  SAMPLE_UNIFIED_DIFF,
  validateUnifiedDiffInput,
  type OpenReviewCoverage,
  type OpenReviewResult,
  type OpenReviewTruncation,
} from './open-review'

const openReviewCss = readFileSync(new URL('./styles/open-review.css', import.meta.url), 'utf-8')
const openReviewSource = readFileSync(new URL('./open-review.ts', import.meta.url), 'utf-8')

type FakeEvent = {
  type: string
  defaultPrevented: boolean
  preventDefault: () => void
  metaKey?: boolean
  ctrlKey?: boolean
  shiftKey?: boolean
  altKey?: boolean
  button?: number
}
type Listener = (event: FakeEvent) => void

class StubText {
  textContent: string
  constructor(text: string) {
    this.textContent = text
  }
}

class StubEl {
  readonly tagName: string
  className = ''
  id = ''
  name = ''
  type = ''
  htmlFor = ''
  inputMode = ''
  value = ''
  placeholder = ''
  autocomplete = ''
  spellcheck = false
  rows = 0
  href = ''
  target = ''
  rel = ''
  download = ''
  hidden = false
  disabled = false
  open = false
  noValidate = false
  tabIndex = 0
  style: Record<string, string> = {}
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: Array<StubEl | StubText> = []
  private _text = ''
  private listeners = new Map<string, Set<Listener>>()
  focused = false
  removed = false
  clicked = false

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
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  append(...nodes: Array<StubEl | StubText | string>): void {
    for (const n of nodes) {
      this.children.push(typeof n === 'string' ? new StubText(n) : n)
    }
  }

  appendChild(node: StubEl | StubText): StubEl | StubText {
    this.children.push(node)
    return node
  }

  replaceChildren(...nodes: Array<StubEl | StubText | string>): void {
    this._text = ''
    this.children = []
    this.append(...nodes)
  }

  addEventListener(type: string, listener: Listener, options?: { signal?: AbortSignal; once?: boolean }): void {
    if (options?.signal?.aborted) return
    let set = this.listeners.get(type)
    if (!set) {
      set = new Set()
      this.listeners.set(type, set)
    }
    const wrapped: Listener = options?.once
      ? (ev) => {
          set?.delete(wrapped)
          listener(ev)
        }
      : listener
    set.add(wrapped)
    options?.signal?.addEventListener('abort', () => set?.delete(wrapped), { once: true })
  }

  dispatch(type: string, extra: Partial<FakeEvent> = {}): FakeEvent {
    const event: FakeEvent = {
      type,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true
      },
      ...extra,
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
    this.clicked = true
    this.dispatch('click', { button: 0 })
  }

  focus(): void {
    this.focused = true
  }

  remove(): void {
    this.removed = true
  }

  querySelectorAll(predicate: (el: StubEl) => boolean): StubEl[] {
    const matches: StubEl[] = []
    const walk = (node: StubEl): void => {
      for (const child of node.children) {
        if (child instanceof StubEl) {
          if (predicate(child)) matches.push(child)
          walk(child)
        }
      }
    }
    walk(this)
    return matches
  }

  contains(target: unknown): boolean {
    if (this === target) return true
    for (const child of this.children) {
      if (child instanceof StubEl && child.contains(target)) return true
    }
    return false
  }

  querySelector(predicate: (el: StubEl) => boolean): StubEl | undefined {
    return this.querySelectorAll(predicate)[0]
  }
}

function createMemoryStorage(): Storage {
  const map = new Map<string, string>()
  return {
    get length() {
      return map.size
    },
    clear() {
      map.clear()
    },
    getItem(key: string) {
      return map.get(key) ?? null
    },
    key(index: number) {
      return [...map.keys()][index] ?? null
    },
    removeItem(key: string) {
      map.delete(key)
    },
    setItem(key: string, value: string) {
      map.set(key, value)
    },
  }
}

async function flushAsync(turns = 8): Promise<void> {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve()
  }
}

function setupStubDom(search = ''): {
  root: StubEl
  body: StubEl
  copiedTexts: string[]
  createdUrls: string[]
  revokedUrls: string[]
  restore: () => void
} {
  const root = new StubEl('div')
  const body = new StubEl('body')
  const copiedTexts: string[] = []
  const createdUrls: string[] = []
  const revokedUrls: string[] = []

  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const origNavigator = globalThis.navigator
  const origCreateObjectURL = URL.createObjectURL
  const origRevokeObjectURL = URL.revokeObjectURL

  const localStorage = createMemoryStorage()
  const sessionStorage = createMemoryStorage()

  const stubDocument = {
    body,
    createElement: (tag: string) => new StubEl(tag),
    createTextNode: (text: string) => new StubText(text),
    querySelector: () => null,
    getElementById: () => null,
  }

  const stubWindow = {
    location: { search, origin: 'https://veriforge.sieralabs.com', pathname: '/review' },
    localStorage,
    sessionStorage,
    setTimeout: globalThis.setTimeout.bind(globalThis),
    clearTimeout: globalThis.clearTimeout.bind(globalThis),
    addEventListener: () => {},
    removeEventListener: () => {},
  }

  Object.defineProperty(globalThis, 'document', { value: stubDocument, configurable: true, writable: true })
  Object.defineProperty(globalThis, 'window', { value: stubWindow, configurable: true, writable: true })
  Object.defineProperty(globalThis, 'navigator', {
    value: {
      clipboard: {
        writeText: async (text: string) => {
          copiedTexts.push(text)
        },
      },
    },
    configurable: true,
    writable: true,
  })

  URL.createObjectURL = vi.fn(() => {
    const url = `blob:test-${createdUrls.length + 1}`
    createdUrls.push(url)
    return url
  })
  URL.revokeObjectURL = vi.fn((url: string) => {
    revokedUrls.push(url)
  })

  clearAllSessionReviews(sessionStorage)
  resetOnboardingState(localStorage)
  setCachedAuthUser(null, false)

  return {
    root,
    body,
    copiedTexts,
    createdUrls,
    revokedUrls,
    restore() {
      clearAllSessionReviews(sessionStorage)
      resetOnboardingState(localStorage)
      setCachedAuthUser(null, false)
      Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true, writable: true })
      Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true, writable: true })
      Object.defineProperty(globalThis, 'navigator', { value: origNavigator, configurable: true, writable: true })
      URL.createObjectURL = origCreateObjectURL
      URL.revokeObjectURL = origRevokeObjectURL
      vi.unstubAllGlobals()
      vi.restoreAllMocks()
    },
  }
}

describe('normalizeGitHubPullRequestUrl', () => {
  it('canonicalizes a direct public pull request URL', () => {
    expect(normalizeGitHubPullRequestUrl(' https://github.com/sieralabs/veriforge/pull/58/ ')).toBe(
      'https://github.com/sieralabs/veriforge/pull/58',
    )
  })
  it('normalizes copied URLs with tracking parameters and scheme-less input', () => {
    expect(normalizeGitHubPullRequestUrl('github.com/sieralabs/veriforge/pull/58')).toBe(
      'https://github.com/sieralabs/veriforge/pull/58',
    )
    expect(normalizeGitHubPullRequestUrl('https://github.com/sieralabs/veriforge/pull/58?utm_source=x#files')).toBe(
      'https://github.com/sieralabs/veriforge/pull/58',
    )
  })
  it('rejects non-pull shapes and non-public transport', () => {
    expect(() => normalizeGitHubPullRequestUrl('https://github.com/sieralabs/veriforge')).toThrow('pull request')
    expect(() => normalizeGitHubPullRequestUrl('http://github.com/sieralabs/veriforge/pull/58')).toThrow('github.com')
    expect(() => normalizeGitHubPullRequestUrl('https://example.com/sieralabs/veriforge/pull/58')).toThrow('github.com')
  })
})

describe('validateUnifiedDiffInput', () => {
  it('accepts git diff, ---/+++ header pairs, and @@ hunks with CRLF normalization', () => {
    expect(validateUnifiedDiffInput(SAMPLE_UNIFIED_DIFF)).toContain('diff --git')
    expect(validateUnifiedDiffInput('--- a/f.ts\r\n+++ b/f.ts\r\n-a\r\n+b')).toBe('--- a/f.ts\n+++ b/f.ts\n-a\n+b')
    expect(validateUnifiedDiffInput('@@ -1,2 +1,2 @@\n-old\n+new')).toContain('@@ -1,2 +1,2 @@')
    expect(validateUnifiedDiffInput('\uFEFFdiff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts')).toBe(
      'diff --git a/a.ts b/a.ts\n--- a/a.ts\n+++ b/a.ts',
    )
  })

  it('rejects empty, non-diff, binary NUL bytes, and oversized input', () => {
    expect(() => validateUnifiedDiffInput('   ')).toThrow(/unified diff/i)
    expect(() => validateUnifiedDiffInput('const x = 1')).toThrow(/does not look like a unified diff/i)
    expect(() => validateUnifiedDiffInput('diff --git a/x b/x\0')).toThrow(/Binary content/i)
    expect(() => validateUnifiedDiffInput(`diff --git a/x b/x\n${'a'.repeat(2_000_005)}`)).toThrow(/limit/i)
  })
})

describe('open review state helpers', () => {
  it('recognizes terminal states', () => {
    expect(isTerminalOpenStatus('completed')).toBe(true)
    expect(isTerminalOpenStatus('failed')).toBe(true)
    expect(isTerminalOpenStatus('queued')).toBe(false)
  })
  it('surfaces structured service errors and rate-limit guidance', () => {
    expect(openReviewErrorMessage(400, { error: { message: 'invalid shape' } }, null)).toBe('invalid shape')
    expect(openReviewErrorMessage(429, undefined, '42')).toContain('42 seconds')
  })
})

describe('mergePolledOpenReview', () => {
  const base: OpenReviewResult = {
    job_id: 'open-0123456789abcdef01234567',
    status: 'queued',
    findings: [],
    repository: 'o/r',
    pull_request_url: 'https://github.com/o/r/pull/1',
    commit_sha: 'abcdef1',
    mode: 'review',
    files_reviewed: 3,
    truncated: true,
    warnings: ['truncated'],
    rate_limit: { limit: 30, remaining: 29, reset_at: '2026-01-01T00:00:00Z' },
  }
  const completeCoverage: OpenReviewCoverage = {
    chunks_total: 1,
    chunks_reviewed: 1,
    chunks_failed: 0,
    files_total: 3,
    files_reviewed: 3,
    complete: true,
    failed_chunks: [],
  }
  it('preserves submission coverage metadata missing from polling', () => {
    const merged = mergePolledOpenReview(base, {
      ...base,
      status: 'completed',
      truncated: false,
      warnings: undefined,
      files_reviewed: 0,
    })
    expect(merged.truncated).toBe(true)
    expect(merged.warnings).toEqual(['truncated'])
    expect(merged.files_reviewed).toBe(3)
  })
  it('keeps submitted coverage when a polled response omits it', () => {
    const submitted = { ...base, status: 'running' as const, coverage: completeCoverage }
    const merged = mergePolledOpenReview(submitted, { ...base, status: 'completed' })
    expect(merged.coverage).toEqual(completeCoverage)
  })
  it('prefers coverage from the polled response when present', () => {
    const submitted = { ...base, status: 'running' as const, coverage: { ...completeCoverage, complete: false } }
    const polledCoverage: OpenReviewCoverage = {
      chunks_total: 2,
      chunks_reviewed: 2,
      chunks_failed: 0,
      files_total: 5,
      files_reviewed: 5,
      complete: true,
      failed_chunks: [],
    }
    const merged = mergePolledOpenReview(submitted, { ...base, status: 'completed', coverage: polledCoverage })
    expect(merged.coverage).toEqual(polledCoverage)
  })
  it('still merges when neither response has coverage', () => {
    const merged = mergePolledOpenReview(base, { ...base, status: 'completed' })
    expect(merged.coverage).toBeUndefined()
  })
})

describe('openReviewCoverageSummary', () => {
  it('renders a complete single-chunk coverage line', () => {
    const coverage: OpenReviewCoverage = {
      chunks_total: 1,
      chunks_reviewed: 1,
      chunks_failed: 0,
      files_total: 4,
      files_reviewed: 4,
      complete: true,
      failed_chunks: [],
    }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 1/1 chunks reviewed · 4/4 files reviewed · complete')
  })
  it('renders an incomplete coverage line', () => {
    const coverage: OpenReviewCoverage = {
      chunks_total: 1,
      chunks_reviewed: 1,
      chunks_failed: 0,
      files_total: 4,
      files_reviewed: 2,
      complete: false,
      failed_chunks: [],
    }
    expect(openReviewCoverageSummary(coverage)).toBe('Coverage: 1/1 chunks reviewed · 2/4 files reviewed · incomplete')
  })
  it('lists failed chunk indexes when present', () => {
    const coverage: OpenReviewCoverage = {
      chunks_total: 3,
      chunks_reviewed: 2,
      chunks_failed: 2,
      files_total: 4,
      files_reviewed: 4,
      complete: false,
      failed_chunks: [2],
    }
    expect(openReviewCoverageSummary(coverage)).toBe(
      'Coverage: 2/3 chunks reviewed · 4/4 files reviewed · failed chunks 2 · incomplete',
    )
  })
})

describe('emptyFindingsMessage', () => {
  it('distinguishes skipped, failed, and reviewed empty results', () => {
    expect(emptyFindingsMessage('skipped')).toContain('skipped')
    expect(emptyFindingsMessage('failed')).toContain('failed')
    expect(emptyFindingsMessage('reviewed')).toContain('No findings')
  })
})

describe('modelSummary', () => {
  it('shows the model name next to the model status when present', () => {
    expect(modelSummary('reviewed', 'muse-ember-1.1+muse-spark-contributor')).toBe(
      'reviewed (muse-ember-1.1+muse-spark-contributor)',
    )
    expect(modelSummary('skipped', undefined)).toBe('skipped')
    expect(modelSummary(undefined, undefined)).toBe('not reported')
  })
})

describe('openReviewCoverageSummary with citation counts', () => {
  const base: OpenReviewCoverage = {
    chunks_total: 1,
    chunks_reviewed: 1,
    chunks_failed: 0,
    files_total: 4,
    files_reviewed: 4,
    complete: true,
    failed_chunks: [],
  }
  it('omits the citation part when verification did not run', () => {
    expect(openReviewCoverageSummary(base)).toBe('Coverage: 1/1 chunks reviewed · 4/4 files reviewed · complete')
  })
  it('reports citations verified and dropped when present', () => {
    const coverage: OpenReviewCoverage = { ...base, citations_verified: 3, citations_dropped: 1 }
    expect(openReviewCoverageSummary(coverage)).toBe(
      'Coverage: 1/1 chunks reviewed · 4/4 files reviewed · citations verified 3, dropped 1 · complete',
    )
  })
  it('reports a zero drop count when only verified is present', () => {
    const coverage: OpenReviewCoverage = { ...base, citations_verified: 2 }
    expect(openReviewCoverageSummary(coverage)).toContain('citations verified 2, dropped 0')
  })
  it('reports explicit zero counts, distinguishing checked-empty from not-run', () => {
    const coverage: OpenReviewCoverage = { ...base, citations_verified: 0, citations_dropped: 0 }
    expect(openReviewCoverageSummary(coverage)).toBe(
      'Coverage: 1/1 chunks reviewed · 4/4 files reviewed · citations verified 0, dropped 0 · complete',
    )
  })
})

describe('findingBadges', () => {
  it('marks findings whose citation was verified', () => {
    expect(findingBadges({ severity: 'high', title: 't', citation_verified: true })).toEqual([
      'high',
      'citation verified',
    ])
  })
  it('keeps unverified findings unmarked', () => {
    expect(findingBadges({ severity: 'low', title: 't' })).toEqual(['low'])
    expect(findingBadges({ severity: 'low', title: 't', citation_verified: false })).toEqual(['low'])
  })
})

describe('normalizeOpenReviewMode', () => {
  it('accepts review, security, and qa modes and defaults unknown inputs to review', () => {
    expect(normalizeOpenReviewMode('review')).toBe('review')
    expect(normalizeOpenReviewMode('security')).toBe('security')
    expect(normalizeOpenReviewMode('qa')).toBe('qa')
    expect(normalizeOpenReviewMode('other')).toBe('review')
    expect(normalizeOpenReviewMode(undefined)).toBe('review')
  })
})

describe('assertOpenReviewPayload and isSafeHttpUrl', () => {
  it('validates https github.com pull request URLs and rejects javascript, http, credentials, and non-github hosts', () => {
    expect(isSafeHttpUrl('https://github.com/veriforgeai/veriforge/pull/89')).toBe(true)
    expect(isSafeHttpUrl('HTTPS://GITHUB.COM/veriforgeai/veriforge/pull/89')).toBe(true)
    expect(isSafeHttpUrl('javascript:alert(1)')).toBe(false)
    expect(isSafeHttpUrl('http://github.com/veriforgeai/veriforge/pull/89')).toBe(false)
    expect(isSafeHttpUrl('https://evil.example/veriforgeai/veriforge/pull/89')).toBe(false)
    expect(isSafeHttpUrl('https://user:pass@github.com/veriforgeai/veriforge/pull/89')).toBe(false)
    expect(isSafeHttpUrl(undefined)).toBe(false)
  })

  it('validates open review payload shape, sanitizes malformed findings/warnings/pr_url, and rejects malformed payloads', () => {
    expect(() => assertOpenReviewPayload(null)).toThrow()
    expect(() => assertOpenReviewPayload({ status: 'completed' })).toThrow(/job_id/)
    expect(() => assertOpenReviewPayload({ job_id: 'open-1', status: 'bogus' })).toThrow(/status/)
    const parsed = assertOpenReviewPayload({
      job_id: 'open-1',
      status: 'queued',
      findings: [null, 'bad', { severity: 'bogus', title: 123, file: 42 }, { severity: 'HIGH', title: 'Valid bug', file: 'a.ts', line: 7 }],
      warnings: 'not-an-array',
      pull_request_url: 'https://evil.example/a/b/pull/1',
    })
    expect(parsed.job_id).toBe('open-1')
    expect(parsed.findings).toEqual([
      { severity: 'info', title: 'Untitled finding' },
      { severity: 'high', title: 'Valid bug', file: 'a.ts', line: 7 },
    ])
    expect(parsed.warnings).toBeUndefined()
    expect(parsed.pull_request_url).toBeUndefined()
    expect(parsed.mode).toBe('review')
  })
})

describe('buildOpenReviewFixPrompt and buildOpenReviewMarkdown', () => {
  const sampleResult: OpenReviewResult = {
    job_id: 'open-abc123',
    status: 'completed',
    repository: 'veriforgeai/veriforge',
    pull_request: 107,
    pull_request_url: 'https://github.com/veriforgeai/veriforge/pull/107',
    commit_sha: '0123456789abcdef',
    mode: 'security',
    files_reviewed: 2,
    truncated: false,
    model_status: 'reviewed',
    model: 'muse-ember-1.1',
    rate_limit: { limit: 30, remaining: 28, reset_at: '2026-01-01T00:00:00Z' },
    coverage: {
      chunks_total: 1,
      chunks_reviewed: 1,
      chunks_failed: 0,
      files_total: 2,
      files_reviewed: 2,
      complete: true,
      failed_chunks: [],
      citations_verified: 1,
      citations_dropped: 0,
    },
    findings: [
      {
        severity: 'low',
        file: 'src/util.ts',
        line: 8,
        title: 'Unused fallback branch',
      },
      {
        severity: 'critical',
        file: 'internal/users/store.go',
        line: 16,
        title: 'SQL injection via string concatenation',
        evidence: 'query := ```SELECT * FROM users WHERE email = \'``` + email',
        citation_verified: true,
      },
    ],
  }

  it('builds severity-sorted fix prompts with dynamic fences that cannot be broken by backticks', () => {
    const prompt = buildOpenReviewFixPrompt(sampleResult)
    expect(prompt).toContain('Fix the following 2 verified security findings in veriforgeai/veriforge PR #107:')
    const critIdx = prompt.indexOf('[CRITICAL]')
    const lowIdx = prompt.indexOf('[LOW]')
    expect(critIdx).toBeGreaterThan(-1)
    expect(lowIdx).toBeGreaterThan(critIdx)
    expect(prompt).toContain('[citation verified]')
    expect(prompt).toContain('````')
  })

  it('exports safe markdown and omits unsafe pull_request_url schemes', () => {
    const md = buildOpenReviewMarkdown({
      ...sampleResult,
      pull_request_url: 'javascript:alert(1)',
    })
    expect(md).toContain('# Veriforge PR Review — veriforgeai/veriforge · PR #107')
    expect(md).not.toContain('javascript:')
    expect(md).toContain('### 1. [CRITICAL] SQL injection via string concatenation')
    expect(md).toContain('- Citation: verified')
    expect(md).toContain('````')

    const validMd = buildOpenReviewMarkdown(sampleResult)
    expect(validMd).toContain('- Pull Request: <https://github.com/veriforgeai/veriforge/pull/107>')

    const backtickMd = buildOpenReviewMarkdown({
      ...sampleResult,
      repository: 'org/[injected](https://evil.test)',
      findings: [{ severity: 'high', file: 'src/`weird`.ts', line: 3, title: 'Check <script> & [link]' }],
    })
    expect(backtickMd).toContain('# Veriforge PR Review — org/\\[injected\\]\\(https://evil.test\\) · PR #107')
    expect(backtickMd).toContain('- Location: ``src/`weird`.ts:3``')
    expect(backtickMd).toContain('Check \\<script\\> & \\[link\\]')

    const multilinePrompt = buildOpenReviewFixPrompt({ ...sampleResult, mode: 'security\ninjected' })
    expect(multilinePrompt).toContain('verified security injected findings')
    expect(multilinePrompt).not.toContain('security\ninjected')
  })
})

describe('mountOpenReviewPage streamlined UI & flows', () => {
  let cleanupDom: (() => void) | undefined

  afterEach(() => {
    cleanupDom?.()
    cleanupDom = undefined
  })

  it('renders a calm first-load layout with primary form first, helper <details> collapsed, and empty session hidden', () => {
    const dom = setupStubDom()
    cleanupDom = dom.restore
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ ok: true }), { status: 200 })))

    const unmount = mountOpenReviewPage(dom.root as unknown as HTMLElement)
    const shell = dom.root.children[0] as StubEl
    expect(shell.className).toContain('open-review-page')

    // Order: header -> primary form -> output -> session (hidden) -> collapsed automation details
    const [header, formCard, output, sessionSection, automationSection] = shell.children as StubEl[]
    expect(header.tagName).toBe('HEADER')
    expect(header.textContent).toContain('PR Reviews')
    expect(header.textContent).toContain(
      'Paste any GitHub pull request URL or unified diff — every finding is verified against your code.',
    )
    expect(shell.textContent).not.toContain('No account required')
    expect(shell.textContent).not.toContain('per IP')
    expect(shell.textContent).not.toContain('/v1/open/reviews')

    expect(formCard.className).toContain('open-review-form-card')
    expect(output.hidden).toBe(true)
    expect(sessionSection.hidden).toBe(true)

    const details = automationSection.querySelector((el) => el.tagName === 'DETAILS')!
    expect(details).toBeDefined()
    expect(details.open).toBe(false)
    expect(details.textContent).toContain('Automate reviews on GitHub or run from CLI')

    const ghLink = details.querySelector((el) => el.dataset.githubAppLink === 'true')!
    expect(ghLink.href).toBe(GITHUB_APP_INSTALL_URL)
    expect(ghLink.rel).toBe('noopener noreferrer')

    // Segmented input switch + inline focus mode selector
    const prTab = formCard.querySelector((el) => el.dataset.inputKind === 'pr')!
    const diffTab = formCard.querySelector((el) => el.dataset.inputKind === 'diff')!
    expect(prTab.textContent).toBe('GitHub PR URL')
    expect(prTab.getAttribute('aria-pressed')).toBe('true')
    expect(diffTab.textContent).toBe('Unified Diff')
    expect(diffTab.getAttribute('aria-pressed')).toBe('false')

    const modes = formCard.querySelectorAll((el) => Boolean(el.dataset.reviewMode))
    expect(modes.map((m) => m.textContent)).toEqual(['Code Review', 'Security', 'QA'])
    expect(modes[0]!.getAttribute('aria-pressed')).toBe('true')

    // Subtle Try sample PR fills sample PR URL in 1 click
    const prInput = formCard.querySelector((el) => el.name === 'pull_request_url')!
    const samplePrBtn = formCard.querySelector((el) => el.dataset.samplePr === 'true')!
    expect(samplePrBtn.textContent).toBe('Try sample PR')
    samplePrBtn.click()
    expect(prInput.value).toBe(SAMPLE_PR_URL)
    expect(prInput.focused).toBe(true)

    // CLI copy inside collapsed details copies exact command
    const copyCliBtn = details.querySelector((el) => el.dataset.copyCli === 'true')!
    copyCliBtn.click()
    expect(dom.copiedTexts).toEqual([INSTALL_COMMANDS.cliNpx])

    unmount()
  })

  it('prefills ?pr= and ?mode= from URL, runs PR review, shows findings, reveals session strip, and syncs /v1/me/reviews', async () => {
    const dom = setupStubDom(`?pr=${encodeURIComponent(SAMPLE_PR_URL)}&mode=security`)
    cleanupDom = dom.restore
    setCachedAuthUser(
      {
        id: 'usr-1',
        email: 'octo@example.com',
        display_name: 'Octo',
        workspace_slug: 'octo-ws',
        plan: 'free',
        created_at: '2026-01-01T00:00:00Z',
        github_login: 'octocat',
      },
      true,
    )

    const completedPayload: OpenReviewResult = {
      job_id: 'open-pr-107',
      status: 'completed',
      repository: 'veriforgeai/veriforge',
      pull_request: 107,
      pull_request_url: SAMPLE_PR_URL,
      commit_sha: 'abcdef1234567890',
      mode: 'security',
      files_reviewed: 3,
      truncated: false,
      model_status: 'reviewed',
      model: 'muse-ember-1.1',
      rate_limit: { limit: 30, remaining: 29, reset_at: '2026-01-01T01:00:00Z' },
      coverage: {
        chunks_total: 1,
        chunks_reviewed: 1,
        chunks_failed: 0,
        files_total: 3,
        files_reviewed: 3,
        complete: true,
        failed_chunks: [],
        citations_verified: 1,
        citations_dropped: 0,
      },
      findings: [
        {
          severity: 'high',
          file: 'internal/auth/session.go',
          line: 42,
          title: 'Missing constant-time token comparison',
          evidence: 'if token == expected {',
          citation_verified: true,
        },
      ],
    }

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url === '/healthz') {
        return new Response(JSON.stringify({ status: 'ok' }), { status: 200 })
      }
      if (url === '/v1/open/reviews' && init?.method === 'POST') {
        return new Response(JSON.stringify(completedPayload), { status: 200 })
      }
      if (url === '/v1/me/reviews' && init?.method === 'POST') {
        return new Response(JSON.stringify({ review: JSON.parse(String(init.body)) }), { status: 200 })
      }
      return new Response('{}', { status: 404 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const unmount = mountOpenReviewPage(dom.root as unknown as HTMLElement)
    const shell = dom.root.children[0] as StubEl
    const prInput = shell.querySelector((el) => el.name === 'pull_request_url')!
    expect(prInput.value).toBe(SAMPLE_PR_URL)
    const securityModeBtn = shell.querySelector((el) => el.dataset.reviewMode === 'security')!
    expect(securityModeBtn.getAttribute('aria-pressed')).toBe('true')

    const form = shell.querySelector((el) => el.tagName === 'FORM')!
    form.dispatch('submit')
    await flushAsync()

    // Verify POST /v1/open/reviews payload
    const openPost = fetchMock.mock.calls.find(([url, init]) => url === '/v1/open/reviews' && init?.method === 'POST')
    expect(openPost).toBeDefined()
    expect(JSON.parse(String(openPost![1]?.body))).toEqual({
      pull_request_url: SAMPLE_PR_URL,
      mode: 'security',
      wait: false,
    })

    // Verify tenant review sync POST /v1/me/reviews
    const mePost = fetchMock.mock.calls.find(([url, init]) => url === '/v1/me/reviews' && init?.method === 'POST')
    expect(mePost).toBeDefined()

    // Verify findings, citation verified badge, copy fix prompt, and export markdown
    const output = shell.querySelector((el) => el.className.includes('open-review-output'))!
    expect(output.hidden).toBe(false)
    expect(output.textContent).toContain('Findings (1)')
    expect(output.textContent).toContain('Missing constant-time token comparison')
    expect(output.textContent).toContain('citation verified')

    const copyAllBtn = output.querySelector((el) => el.dataset.copyAllPrompts === 'true')!
    copyAllBtn.click()
    expect(dom.copiedTexts[0]).toContain('Missing constant-time token comparison')

    const exportBtn = output.querySelector((el) => el.dataset.exportMarkdown === 'true')!
    exportBtn.click()
    expect(dom.createdUrls).toHaveLength(1)

    // Session KPI strip + history are now revealed!
    const sessionSection = shell.querySelector((el) => el.className.includes('open-session-panel'))!
    expect(sessionSection.hidden).toBe(false)
    expect(sessionSection.textContent).toContain('veriforgeai/veriforge #107')
    expect(sessionSection.textContent).toContain('Verified citations')

    unmount()
  })

  it('supports Unified Diff submission, sample diff fill, and hides session panel again after clearing history', async () => {
    const dom = setupStubDom()
    cleanupDom = dom.restore

    const completedDiff: OpenReviewResult = {
      job_id: 'open-diff-42',
      status: 'completed',
      repository: 'external/diff',
      commit_sha: '',
      mode: 'qa',
      files_reviewed: 1,
      truncated: false,
      model_status: 'reviewed',
      rate_limit: { limit: 30, remaining: 28, reset_at: '2026-01-01T01:00:00Z' },
      findings: [],
    }

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url === '/healthz') return new Response(JSON.stringify({ status: 'ok' }), { status: 200 })
      if (url === '/v1/open/reviews' && init?.method === 'POST') {
        return new Response(JSON.stringify(completedDiff), { status: 200 })
      }
      return new Response('{}', { status: 404 })
    })
    vi.stubGlobal('fetch', fetchMock)

    const unmount = mountOpenReviewPage(dom.root as unknown as HTMLElement)
    const shell = dom.root.children[0] as StubEl

    // Switch to Unified Diff + QA mode
    const diffTab = shell.querySelector((el) => el.dataset.inputKind === 'diff')!
    diffTab.click()
    const qaBtn = shell.querySelector((el) => el.dataset.reviewMode === 'qa')!
    qaBtn.click()

    const sampleDiffBtn = shell.querySelector((el) => el.dataset.sampleDiff === 'true')!
    sampleDiffBtn.click()
    const diffTextarea = shell.querySelector((el) => el.name === 'diff')!
    expect(diffTextarea.value).toBe(SAMPLE_UNIFIED_DIFF)

    const form = shell.querySelector((el) => el.tagName === 'FORM')!
    form.dispatch('submit')
    await flushAsync()

    const postCall = fetchMock.mock.calls.find(([url, init]) => url === '/v1/open/reviews' && init?.method === 'POST')
    expect(postCall).toBeDefined()
    expect(JSON.parse(String(postCall![1]?.body))).toEqual({
      diff: SAMPLE_UNIFIED_DIFF,
      mode: 'qa',
      wait: false,
    })

    const sessionSection = shell.querySelector((el) => el.className.includes('open-session-panel'))!
    expect(sessionSection.hidden).toBe(false)

    // Clear history hides session section cleanly again and restores focus to active input
    diffTextarea.focused = false
    const clearBtn = sessionSection.querySelector((el) => el.className.includes('open-clear-btn'))!
    clearBtn.click()
    expect(sessionSection.hidden).toBe(true)
    expect(diffTextarea.focused).toBe(true)

    unmount()
  })

  it('aborts cleanly when user clicks Stop waiting during a queued review', async () => {
    const dom = setupStubDom()
    cleanupDom = dom.restore

    const queuedPayload: OpenReviewResult = {
      job_id: 'open-queued-9',
      status: 'queued',
      repository: 'veriforgeai/veriforge',
      pull_request: 107,
      pull_request_url: SAMPLE_PR_URL,
      commit_sha: 'abcdef1',
      mode: 'review',
      files_reviewed: 1,
      truncated: false,
      rate_limit: { limit: 30, remaining: 29, reset_at: '2026-01-01T01:00:00Z' },
      findings: [],
    }

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url === '/healthz') return new Response(JSON.stringify({ status: 'ok' }), { status: 200 })
        if (url === '/v1/open/reviews' && init?.method === 'POST') {
          return new Response(JSON.stringify(queuedPayload), { status: 202 })
        }
        return new Response(JSON.stringify(queuedPayload), { status: 200 })
      }),
    )

    const unmount = mountOpenReviewPage(dom.root as unknown as HTMLElement)
    const shell = dom.root.children[0] as StubEl
    shell.querySelector((el) => el.dataset.samplePr === 'true')!.click()
    shell.querySelector((el) => el.tagName === 'FORM')!.dispatch('submit')
    await flushAsync()

    const output = shell.querySelector((el) => el.className.includes('open-review-output'))!
    expect(output.textContent).toContain('Review in progress')

    const stopBtn = output.querySelector((el) => el.tagName === 'BUTTON' && el.textContent === 'Stop waiting')!
    stopBtn.click()
    await flushAsync()

    expect(output.textContent).toContain('Stopped waiting')
    unmount()
  })

  it('ships Light/Dark semantic token CSS primitives and .vf-ds-* classes with zero hardcoded dark colors', () => {
    expect(openReviewCss).toContain('color-scheme: inherit;')
    expect(openReviewCss).not.toContain('color-scheme: dark')
    expect(openReviewCss).not.toMatch(/#[0-9a-fA-F]{3,8}\b/)
    expect(openReviewCss).not.toContain('rgba(')
    expect(openReviewCss).toContain('var(--bg-surface)')
    expect(openReviewCss).toContain('var(--border-subtle)')
    expect(openReviewCss).toContain('var(--status-warn)')
    expect(openReviewCss).toContain('.open-segmented')
    expect(openReviewCss).toContain('.open-mode-wrap')
    expect(openReviewCss).toContain('.open-mode-group')
    expect(openReviewCss).toContain('.open-automation-details')
    expect(openReviewCss).toContain('.open-pr-row:not([hidden])')
    expect(openReviewCss).toContain('.open-diff-wrap:not([hidden])')
    expect(openReviewCss).toContain('.open-session-panel:not([hidden])')
    expect(openReviewCss).toContain('.open-automation-details:not([open]) > .open-automation-body')
    expect(openReviewCss).toContain('.open-kpi-grid')
    expect(openReviewSource).toContain('vf-ds-card')
    expect(openReviewSource).toContain('vf-ds-table-wrap')
    expect(openReviewSource).toContain('vf-ds-btn-primary')
    expect(openReviewSource).toContain('vf-ds-btn-outline')
    expect(openReviewSource).toContain('Automate reviews on GitHub or run from CLI')
  })
})

describe('truncation hard warning', () => {
  const partialTruncation: OpenReviewTruncation = {
    truncated: true,
    partial: true,
    reasons: ['file_limit'],
    limits: { max_files: 50, max_characters: 2_000_000, max_chunks: 20 },
    files_received: 60,
    files_reviewed: 50,
    files_dropped: 10,
    dropped_files: ['f50.go', 'f51.go'],
    dropped_files_omitted: 8,
    partial_files: ['big.go'],
    partial_files_omitted: 0,
    characters_received: 100,
    characters_reviewed: 90,
    characters_dropped: 10,
    chunks_received: 3,
    chunks_reviewed: 2,
    chunks_dropped: 1,
    received_counts_are_lower_bounds: true,
    summary:
      'Partial review: the input was truncated to the review limits: 50 files, 2,000,000 characters, 20 chunks. Reviewed 50 of 60 files.',
  }
  const partialResult: OpenReviewResult = {
    job_id: 'open-0123456789abcdef01234567',
    status: 'completed',
    findings: [],
    model_status: 'reviewed',
    repository: 'o/r',
    commit_sha: 'abcdef1',
    mode: 'review',
    files_reviewed: 50,
    truncated: true,
    truncation: partialTruncation,
    rate_limit: { limit: 30, remaining: 29, reset_at: '2026-01-01T00:00:00Z' },
  }

  it('parses truncation metadata and rejects shapeless values', () => {
    expect(parseOpenReviewTruncation(partialTruncation)).toEqual(partialTruncation)
    expect(parseOpenReviewTruncation(undefined)).toBeUndefined()
    expect(parseOpenReviewTruncation({ truncated: true })).toBeUndefined()
    const parsed = assertOpenReviewPayload({ ...partialResult, findings: [] })
    expect(parsed.truncation?.files_dropped).toBe(10)
    expect(isPartialReview(parsed)).toBe(true)
  })

  it('renders banner lines with counts and dropped names, none when complete', () => {
    const lines = truncationBannerLines(partialResult)
    expect(lines[0]).toContain('Partial review')
    expect(lines.join('\n')).toContain('50 of 60 files')
    expect(lines.join('\n')).toContain('Dropped files: f50.go, f51.go and 8 more')
    expect(lines.join('\n')).toContain('Partially reviewed files: big.go')
    expect(truncationBannerLines({ truncated: false })).toEqual([])
    // Legacy truncated results without metadata still warn hard.
    expect(truncationBannerLines({ truncated: true }).join('\n')).toContain('not proof the dropped portion is clean')
  })

  it('never calls a partial empty result clean', () => {
    expect(emptyFindingsMessage('reviewed', true)).toContain('not a clean verdict')
    expect(emptyFindingsMessage('reviewed', false)).toBe('No findings returned for this pull request.')
    const markdown = buildOpenReviewMarkdown(partialResult)
    expect(markdown).toContain('Partial review — input truncated')
    expect(markdown).toContain('Findings (0) — partial review')
    expect(markdown).toContain('not a clean verdict')
  })

  it('ships the hard banner CSS and alert role', () => {
    expect(openReviewCss).toContain('.open-truncation-banner')
    expect(openReviewCss).toContain('var(--status-danger)')
    expect(openReviewSource).toContain("banner.setAttribute('role', 'alert')")
    expect(openReviewSource).toContain('PARTIAL review — truncated input')
  })
})
