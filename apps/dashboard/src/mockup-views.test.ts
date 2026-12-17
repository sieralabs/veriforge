import { describe, expect, it } from 'vitest'
import { mountAppShell } from './app-shell'
import { routeForPath } from './landing'
import {
  matchMockupRoute,
  MOCKUP_BANNER_LABEL,
  MOCKUP_PAGE_IDS,
  MOCKUP_PAGE_META,
  mountMockupView,
} from './mockup-views'

type Listener = (event: FakeEvent) => void

type FakeEvent = {
  type: string
  key?: string
  ctrlKey?: boolean
  metaKey?: boolean
  shiftKey?: boolean
  altKey?: boolean
  button?: number
  target?: unknown
  defaultPrevented: boolean
  preventDefault: () => void
  stopPropagation: () => void
}

function makeEvent(type: string, init: Partial<FakeEvent> = {}): FakeEvent {
  const evt: FakeEvent = {
    type,
    button: 0,
    defaultPrevented: false,
    preventDefault() {
      evt.defaultPrevented = true
    },
    stopPropagation() {},
    ...init,
  }
  return evt
}

class FakeElement {
  readonly tagName: string
  className = ''
  id = ''
  href = ''
  type = ''
  title = ''
  placeholder = ''
  autocomplete = ''
  value = ''
  target = ''
  rel = ''
  tabIndex = 0
  hidden = false
  disabled = false
  inert = false
  style: Record<string, string> = {}
  dataset: Record<string, string> = {}
  attributes = new Map<string, string>()
  children: FakeElement[] = []
  parent: FakeElement | null = null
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

  readonly classList = {
    add: (...names: string[]) => {
      const set = new Set(this.className.split(/\s+/).filter(Boolean))
      for (const n of names) set.add(n)
      this.className = Array.from(set).join(' ')
    },
    remove: (...names: string[]) => {
      const set = new Set(this.className.split(/\s+/).filter(Boolean))
      for (const n of names) set.delete(n)
      this.className = Array.from(set).join(' ')
    },
    toggle: (name: string, force?: boolean) => {
      const set = new Set(this.className.split(/\s+/).filter(Boolean))
      const has = set.has(name)
      const next = force !== undefined ? force : !has
      if (next) set.add(name)
      else set.delete(name)
      this.className = Array.from(set).join(' ')
      return next
    },
    contains: (name: string) => this.className.split(/\s+/).includes(name),
  }

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, value)
    if (name === 'id') this.id = value
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  removeAttribute(name: string): void {
    this.attributes.delete(name)
  }

  append(...nodes: (FakeElement | string)[]): void {
    for (const node of nodes) {
      if (typeof node === 'string') {
        this._text += node
      } else {
        node.parent = this
        this.children.push(node)
      }
    }
  }

  replaceChildren(...nodes: (FakeElement | string)[]): void {
    this.children = []
    this._text = ''
    this.append(...nodes)
  }

  contains(other: unknown): boolean {
    if (other === this) return true
    return this.children.some((child) => child.contains(other))
  }

  focus(): void {}

  addEventListener(type: string, listener: Listener, options?: { signal?: AbortSignal }): void {
    if (options?.signal?.aborted) return
    let bucket = this.listeners.get(type)
    if (!bucket) {
      bucket = new Set()
      this.listeners.set(type, bucket)
    }
    bucket.add(listener)
    options?.signal?.addEventListener('abort', () => {
      bucket?.delete(listener)
    })
  }

  dispatchEvent(event: FakeEvent): void {
    const evt = { ...event, target: event.target ?? this }
    for (const listener of this.listeners.get(event.type) ?? []) {
      listener(evt)
    }
  }

  findAll(predicate: (el: FakeElement) => boolean): FakeElement[] {
    const out: FakeElement[] = []
    const walk = (node: FakeElement): void => {
      if (predicate(node)) out.push(node)
      for (const child of node.children) walk(child)
    }
    walk(this)
    return out
  }
}

function withFakeDom<T>(fn: (env: { root: FakeElement; dispatchWindowKey: (init: Partial<FakeEvent>) => void }) => T): T {
  const origDocument = globalThis.document
  const origWindow = globalThis.window
  const origHTMLElement = globalThis.HTMLElement

  const docListeners = new Map<string, Set<Listener>>()
  const winListeners = new Map<string, Set<Listener>>()

  const fakeDoc = {
    title: '',
    activeElement: null as FakeElement | null,
    createElement: (tag: string) => new FakeElement(tag),
    createElementNS: (_ns: string, tag: string) => new FakeElement(tag),
    addEventListener: (type: string, listener: Listener, options?: { signal?: AbortSignal }) => {
      if (options?.signal?.aborted) return
      let bucket = docListeners.get(type)
      if (!bucket) {
        bucket = new Set()
        docListeners.set(type, bucket)
      }
      bucket.add(listener)
      options?.signal?.addEventListener('abort', () => bucket?.delete(listener))
    },
  }

  const fakeWin = {
    addEventListener: (type: string, listener: Listener, options?: { signal?: AbortSignal }) => {
      if (options?.signal?.aborted) return
      let bucket = winListeners.get(type)
      if (!bucket) {
        bucket = new Set()
        winListeners.set(type, bucket)
      }
      bucket.add(listener)
      options?.signal?.addEventListener('abort', () => bucket?.delete(listener))
    },
  }

  ;(globalThis as unknown as { document: unknown }).document = fakeDoc
  ;(globalThis as unknown as { window: unknown }).window = fakeWin
  ;(globalThis as unknown as { HTMLElement: unknown }).HTMLElement = FakeElement

  const root = new FakeElement('div')

  const dispatchWindowKey = (init: Partial<FakeEvent>): void => {
    const evt = makeEvent('keydown', init)
    for (const listener of winListeners.get('keydown') ?? []) {
      listener(evt)
    }
  }

  try {
    return fn({ root, dispatchWindowKey })
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = origDocument
    ;(globalThis as unknown as { window: unknown }).window = origWindow
    ;(globalThis as unknown as { HTMLElement: unknown }).HTMLElement = origHTMLElement
  }
}

describe('mockup-views routing and metadata', () => {
  it('matches only the 4 remaining unbuilt mockup routes with and without trailing slashes', () => {
    expect(matchMockupRoute('/scopes')).toBe('scopes')
    expect(matchMockupRoute('/scopes/')).toBe('scopes')
    expect(matchMockupRoute('/secure/attack-surface')).toBe('secure-attack-surface')
    expect(matchMockupRoute('/secure/attack-surface/')).toBe('secure-attack-surface')
    expect(matchMockupRoute('/secure/supply-chain')).toBe('secure-supply-chain')
    expect(matchMockupRoute('/secure/supply-chain/')).toBe('secure-supply-chain')
    expect(matchMockupRoute('/settings/billing')).toBe('settings-billing')
    expect(matchMockupRoute('/settings/billing/')).toBe('settings-billing')
  })

  it('does not hijack live routes (including newly live triage, automations, slack, analytics) or unknown paths', () => {
    expect(matchMockupRoute('/')).toBeUndefined()
    expect(matchMockupRoute('/triage')).toBeUndefined()
    expect(matchMockupRoute('/triage/')).toBeUndefined()
    expect(matchMockupRoute('/automations')).toBeUndefined()
    expect(matchMockupRoute('/automations/')).toBeUndefined()
    expect(matchMockupRoute('/slack')).toBeUndefined()
    expect(matchMockupRoute('/slack/')).toBeUndefined()
    expect(matchMockupRoute('/analytics')).toBeUndefined()
    expect(matchMockupRoute('/analytics/')).toBeUndefined()
    expect(matchMockupRoute('/review')).toBeUndefined()
    expect(matchMockupRoute('/verify')).toBeUndefined()
    expect(matchMockupRoute('/secure')).toBeUndefined()
    expect(matchMockupRoute('/workspace')).toBeUndefined()
    expect(matchMockupRoute('/missed-findings')).toBeUndefined()
    expect(matchMockupRoute('/settings')).toBeUndefined()
    expect(matchMockupRoute('/docs')).toBeUndefined()
    expect(matchMockupRoute('/eval')).toBeUndefined()
    expect(matchMockupRoute('/pricing')).toBeUndefined()
    expect(matchMockupRoute('/nonexistent')).toBeUndefined()
  })

  it('defines complete metadata and valid live CTA targets for every mockup page', () => {
    expect(MOCKUP_PAGE_IDS).toHaveLength(4)
    for (const id of MOCKUP_PAGE_IDS) {
      const meta = MOCKUP_PAGE_META[id]
      expect(meta.id).toBe(id)
      expect(matchMockupRoute(meta.path)).toBe(id)
      expect(meta.plannedBackend.length).toBeGreaterThan(20)
      expect(matchMockupRoute(meta.liveCtaHref)).toBeUndefined()
      expect(routeForPath(meta.liveCtaHref).page).not.toBe('landing')
    }
  })
})

describe('mockup-views DOM mounting and banners', () => {
  it('mounts every mockup view with explicit UI MOCKUP banner, data-mockup attribute, and working live CTA', () => {
    withFakeDom(({ root }) => {
      for (const id of MOCKUP_PAGE_IDS) {
        const navigated: string[] = []
        const dispose = mountMockupView(
          root as unknown as HTMLElement,
          id,
          (path) => navigated.push(path),
        )

        const page = root.children[0]
        expect(page?.dataset.mockup).toBe('true')
        expect(page?.dataset.mockupPage).toBe(id)

        const banners = root.findAll((el) => el.classList.contains('vf-mockup-banner'))
        expect(banners).toHaveLength(1)
        expect(banners[0]?.dataset.mockup).toBe('true')
        expect(banners[0]?.textContent).toContain(MOCKUP_BANNER_LABEL)

        const meta = MOCKUP_PAGE_META[id]
        const ctaLink = banners[0]?.findAll((el) => el.tagName === 'A' && el.href === meta.liveCtaHref)[0]
        expect(ctaLink).toBeDefined()
        ctaLink?.dispatchEvent(makeEvent('click'))
        expect(navigated).toEqual([meta.liveCtaHref])

        // Verify cleanup aborts listeners so post-unmount clicks do not navigate
        dispose()
        ctaLink?.dispatchEvent(makeEvent('click'))
        expect(navigated).toEqual([meta.liveCtaHref])
      }
    })
  })

  it('supports interactive sample filters in Attack Surface and Supply Chain mockups', () => {
    withFakeDom(({ root }) => {
      const disposeAttack = mountMockupView(root as unknown as HTMLElement, 'secure-attack-surface', () => {})
      const initialRows = root.findAll((el) => el.tagName === 'TBODY')[0]?.children ?? []
      expect(initialRows).toHaveLength(5)

      const highRiskBtn = root.findAll(
        (el) => el.classList.contains('vf-mockup-filter-btn') && el.textContent.includes('With Sample Risks'),
      )[0]
      expect(highRiskBtn).toBeDefined()
      highRiskBtn?.dispatchEvent(makeEvent('click'))
      const filteredRows = root.findAll((el) => el.tagName === 'TBODY')[0]?.children ?? []
      expect(filteredRows).toHaveLength(3)
      disposeAttack()

      const disposeSupply = mountMockupView(root as unknown as HTMLElement, 'secure-supply-chain', () => {})
      const initialDeps = root.findAll((el) => el.tagName === 'TBODY')[0]?.children ?? []
      expect(initialDeps).toHaveLength(4)

      const vulnBtn = root.findAll(
        (el) => el.classList.contains('vf-mockup-filter-btn') && el.textContent.includes('Vulnerable'),
      )[0]
      expect(vulnBtn).toBeDefined()
      vulnBtn?.dispatchEvent(makeEvent('click'))
      const vulnDeps = root.findAll((el) => el.tagName === 'TBODY')[0]?.children ?? []
      expect(vulnDeps).toHaveLength(2)
      disposeSupply()
    })
  })
})

describe('app-shell sidebar Mockup badges, collapse toggle, sub-tabs, and Ctrl+K command palette', () => {
  it('renders Mockup pills on mockup nav items, sub-tabs on Secure, collapse toggle, and working Ctrl+K palette', () => {
    withFakeDom(({ root, dispatchWindowKey }) => {
      const navigated: string[] = []
      const dispose = mountAppShell(root as unknown as HTMLElement, {
        route: { page: 'secure-attack-surface', mockup: true },
        onNavigate: (path) => navigated.push(path),
        mountContent: (container) => mountMockupView(container, 'secure-attack-surface', (p) => navigated.push(p)),
      })

      // Sidebar mockup pill appears ONLY on Scopes (Triage, Automations, Slack Bot, Analytics are now live)
      const mockupNavLinks = root.findAll(
        (el) => el.classList.contains('vf-nav-item') && el.dataset.mockup === 'true',
      )
      expect(mockupNavLinks.map((el) => el.dataset.navId)).toEqual(['scopes'])
      for (const link of mockupNavLinks) {
        expect(link.textContent).toContain('Mockup')
      }

      // Live sidebar links (including Triage, Automations, Slack Bot, Analytics) must not carry Mockup badge
      for (const liveId of ['review', 'triage', 'automations', 'slack', 'analytics']) {
        const liveLink = root.findAll((el) => el.dataset.navId === liveId)[0]
        expect(liveLink).toBeDefined()
        expect(liveLink?.dataset.mockup).toBeUndefined()
        expect(liveLink?.textContent).not.toContain('Mockup')
      }

      // Secure sub-tab strip present with Attack Surface active
      const subtabs = root.findAll((el) => el.classList.contains('vf-subtab'))
      expect(subtabs).toHaveLength(4)
      const activeSubtab = subtabs.find((el) => el.classList.contains('is-active'))
      expect(activeSubtab?.href).toBe('/secure/attack-surface')
      expect(activeSubtab?.textContent).toContain('Mockup')

      // Collapse sidebar button toggles aria-expanded and shell collapsed state
      const shell = root.children[0]
      const collapseBtn = root.findAll((el) => el.classList.contains('vf-sidebar-collapse-btn'))[0]
      expect(collapseBtn?.getAttribute('aria-expanded')).toBe('true')
      collapseBtn?.dispatchEvent(makeEvent('click'))
      expect(collapseBtn?.getAttribute('aria-expanded')).toBe('false')
      expect(shell?.dataset.sidebarCollapsed).toBe('true')

      // Ctrl+K opens Command Palette, filters [Mockup] items, Enter navigates, Escape closes
      const paletteBackdrop = root.findAll((el) => el.classList.contains('vf-cmdk-backdrop'))[0]
      const paletteInput = root.findAll((el) => el.classList.contains('vf-cmdk-input'))[0]
      expect(paletteBackdrop?.hidden).toBe(true)

      dispatchWindowKey({ key: 'k', ctrlKey: true })
      expect(paletteBackdrop?.hidden).toBe(false)

      paletteInput!.value = 'scopes'
      paletteInput!.dispatchEvent(makeEvent('input'))
      const scopeOptions = root.findAll((el) => el.classList.contains('vf-cmdk-option'))
      expect(scopeOptions).toHaveLength(1)
      expect(scopeOptions[0]?.textContent).toContain('Scopes')
      expect(scopeOptions[0]?.textContent).toContain('[Mockup]')

      paletteInput!.value = 'slack'
      paletteInput!.dispatchEvent(makeEvent('input'))
      const options = root.findAll((el) => el.classList.contains('vf-cmdk-option'))
      expect(options).toHaveLength(1)
      expect(options[0]?.textContent).toContain('Slack Bot')
      expect(options[0]?.textContent).not.toContain('[Mockup]')

      paletteInput!.dispatchEvent(makeEvent('keydown', { key: 'Enter' }))
      expect(paletteBackdrop?.hidden).toBe(true)
      expect(navigated).toEqual(['/slack'])

      // Re-open via Ctrl+K and close via Escape
      dispatchWindowKey({ key: 'k', metaKey: true })
      expect(paletteBackdrop?.hidden).toBe(false)
      dispatchWindowKey({ key: 'Escape' })
      expect(paletteBackdrop?.hidden).toBe(true)

      dispose()
    })
  })
})
