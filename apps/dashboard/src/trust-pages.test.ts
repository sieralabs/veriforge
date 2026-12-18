import { describe, expect, it } from 'vitest'
import { resolveAppRoute } from './app-shell'
import { routeForPath } from './landing'
import {
  GITHUB_APP_MINIMAL_PERMISSIONS,
  mountPrivacyPage,
  PRIVACY_CONTACT_EMAIL,
  PRIVACY_CONTACT_MAILTO,
  PRIVACY_DATA_CARDS,
  PRIVACY_DELETION_ROWS,
  PRIVACY_MEMORY_CARDS,
} from './privacy-page'
import { PUBLIC_FOOTER_COLUMNS } from './public-chrome'
import { isProtectedPathname } from './route-gate'
import {
  GITHUB_ISSUES_URL,
  mountSupportPage,
  REPORT_BUG_COMMAND,
  SUPPORT_CONTACT_EMAIL,
  SUPPORT_CONTACT_MAILTO,
  SUPPORT_QUICK_LINKS,
  SUPPORT_TROUBLESHOOTING_CARDS,
} from './support-page'

type StubEvent = {
  type: string
  button?: number
  metaKey?: boolean
  ctrlKey?: boolean
  shiftKey?: boolean
  altKey?: boolean
  defaultPrevented: boolean
  preventDefault(): void
}

class StubElement {
  readonly tagName: string
  readonly children: (StubElement | { textContent: string })[] = []
  readonly attributes = new Map<string, string>()
  readonly dataset: Record<string, string> = {}
  readonly listeners = new Map<string, Array<(event: StubEvent) => void>>()
  readonly style = { setProperty: () => {} }
  className = ''
  href = ''
  id = ''
  type = ''
  target = ''
  rel = ''
  hidden = false
  private _text = ''

  readonly classList = {
    contains: (token: string) => this.className.split(/\s+/).includes(token),
    add: (...tokens: string[]) => {
      const current = new Set(this.className.split(/\s+/).filter(Boolean))
      for (const token of tokens) current.add(token)
      this.className = Array.from(current).join(' ')
    },
    remove: (...tokens: string[]) => {
      const current = new Set(this.className.split(/\s+/).filter(Boolean))
      for (const token of tokens) current.delete(token)
      this.className = Array.from(current).join(' ')
    },
    toggle: (token: string, force?: boolean) => {
      const current = new Set(this.className.split(/\s+/).filter(Boolean))
      const shouldAdd = force ?? !current.has(token)
      if (shouldAdd) current.add(token)
      else current.delete(token)
      this.className = Array.from(current).join(' ')
      return shouldAdd
    },
  }

  constructor(tag: string) {
    this.tagName = tag.toUpperCase()
  }

  get textContent(): string {
    if (this.children.length === 0) return this._text
    return this._text + this.children.map((child) => child.textContent).join('')
  }

  set textContent(value: string) {
    this._text = value
    this.children.length = 0
  }

  append(...nodes: Array<StubElement | { textContent: string } | string>): void {
    for (const node of nodes) {
      if (typeof node === 'string') {
        this.children.push({ textContent: node })
      } else {
        this.children.push(node)
      }
    }
  }

  replaceChildren(...nodes: Array<StubElement | { textContent: string }>): void {
    this._text = ''
    this.children.length = 0
    this.append(...nodes)
  }

  remove(): void {}
  focus(): void {}

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, value)
    if (name === 'href') this.href = value
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null
  }

  removeAttribute(name: string): void {
    this.attributes.delete(name)
  }

  addEventListener(
    type: string,
    handler: (event: StubEvent) => void,
    options?: { signal?: AbortSignal },
  ): void {
    const list = this.listeners.get(type) ?? []
    list.push(handler)
    this.listeners.set(type, list)
    options?.signal?.addEventListener(
      'abort',
      () => {
        const next = (this.listeners.get(type) ?? []).filter((fn) => fn !== handler)
        this.listeners.set(type, next)
      },
      { once: true },
    )
  }

  click(): void {
    const event: StubEvent = {
      type: 'click',
      button: 0,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true
      },
    }
    for (const handler of this.listeners.get('click') ?? []) {
      handler(event)
    }
  }

  findAll(predicate: (node: StubElement) => boolean, acc: StubElement[] = []): StubElement[] {
    if (predicate(this)) acc.push(this)
    for (const child of this.children) {
      if (child instanceof StubElement) {
        child.findAll(predicate, acc)
      }
    }
    return acc
  }

  querySelectorAll(selector: string): StubElement[] {
    if (selector === '[data-reveal]') {
      return this.findAll((el) => 'reveal' in el.dataset)
    }
    return []
  }
}

function withTrustDom(run: (root: StubElement) => void): void {
  const prevDocument = globalThis.document
  const prevWindow = globalThis.window
  const stubDoc = {
    title: '',
    activeElement: null,
    createElement: (tag: string) => new StubElement(tag),
    createElementNS: (_ns: string, tag: string) => new StubElement(tag),
    createTextNode: (text: string) => ({ textContent: text }),
  }
  const stubWin = {
    addEventListener: () => {},
    removeEventListener: () => {},
    matchMedia: () => ({
      matches: false,
      addEventListener: () => {},
      removeEventListener: () => {},
    }),
    sessionStorage: {
      getItem: () => null,
      setItem: () => {},
    },
  }
  Object.defineProperty(globalThis, 'document', { value: stubDoc, configurable: true })
  Object.defineProperty(globalThis, 'window', { value: stubWin, configurable: true })
  try {
    const root = new StubElement('div')
    run(root)
  } finally {
    Object.defineProperty(globalThis, 'document', { value: prevDocument, configurable: true })
    Object.defineProperty(globalThis, 'window', { value: prevWindow, configurable: true })
  }
}

describe('public trust page routing (/privacy and /support)', () => {
  it('resolves /privacy, /privacy/, /support, and /support/ cleanly as public unprotected routes', () => {
    expect(routeForPath('/privacy')).toEqual({ page: 'privacy' })
    expect(routeForPath('/privacy/')).toEqual({ page: 'privacy' })
    expect(routeForPath('/support')).toEqual({ page: 'support' })
    expect(routeForPath('/support/')).toEqual({ page: 'support' })

    expect(resolveAppRoute('/privacy')).toEqual({ page: 'privacy' })
    expect(resolveAppRoute('/privacy/')).toEqual({ page: 'privacy' })
    expect(resolveAppRoute('/support')).toEqual({ page: 'support' })
    expect(resolveAppRoute('/support/')).toEqual({ page: 'support' })

    expect(isProtectedPathname('/privacy')).toBe(false)
    expect(isProtectedPathname('/support')).toBe(false)
  })

  it('links both /privacy and /support in the public footer Company & Status column', () => {
    const companyCol = PUBLIC_FOOTER_COLUMNS.find((col) => col.heading === 'Company & Status')
    expect(companyCol).toBeDefined()
    expect(companyCol!.links).toContainEqual({ label: 'Privacy Policy', href: '/privacy' })
    expect(companyCol!.links).toContainEqual({ label: 'Support', href: '/support' })
  })
})

describe('/privacy trust page rendering and disclosures', () => {
  it('discloses review data flow, secret masking, zero customer code in memory, held-out isolation, minimal GitHub permissions, and contact', () => {
    const allCopy = JSON.stringify({
      PRIVACY_DATA_CARDS,
      PRIVACY_MEMORY_CARDS,
      GITHUB_APP_MINIMAL_PERMISSIONS,
      PRIVACY_DELETION_ROWS,
    })

    expect(allCopy).toContain('12 files / 384 KiB')
    expect(allCopy).toContain('[REDACTED]')
    expect(allCopy).toContain('qwen3-embedding-8b')
    expect(allCopy).toContain('HashedNGramEmbedder')
    expect(allCopy).toContain('5,576')
    expect(allCopy).toContain('Zero customer code')
    expect(allCopy).toContain('Held-out dataset isolation')
    expect(allCopy).toContain('pull_requests: write')
    expect(allCopy).toContain('contents: read')
    expect(allCopy).toContain('checks: write')
    expect(allCopy).toContain(PRIVACY_CONTACT_EMAIL)
    expect(allCopy.toLowerCase()).not.toContain('vb-')

    withTrustDom((root) => {
      const navigated: string[] = []
      const dispose = mountPrivacyPage(root as unknown as HTMLElement, {
        onNavigate: (path) => navigated.push(path),
        probeHealth: false,
      })

      expect(document.title).toBe('Privacy & Data Handling — Veriforge')

      const main = root.findAll((el) => el.tagName === 'MAIN')[0]!
      expect(main).toBeDefined()
      expect(main.textContent).toContain('pull_requests: write')
      expect(main.textContent).toContain('contents: read')
      expect(main.textContent).toContain('checks: write')
      expect(main.textContent).toContain(PRIVACY_CONTACT_EMAIL)

      const anchors = main.findAll((el) => el.tagName === 'A')
      expect(anchors.length).toBeGreaterThanOrEqual(4)

      for (const anchor of anchors) {
        expect(anchor.href).toBeTruthy()
        if (anchor.href.startsWith('https://')) {
          expect(anchor.target).toBe('_blank')
          expect(anchor.rel).toBe('noopener noreferrer')
        } else if (anchor.href.startsWith('mailto:')) {
          expect(anchor.href).toBe(PRIVACY_CONTACT_MAILTO)
        } else {
          const pathOnly = anchor.href.split('#', 1)[0] ?? '/'
          const route = routeForPath(pathOnly)
          expect(route.page === 'landing' && route.notFound).toBe(false)
        }
      }

      const supportLink = anchors.find((a) => a.href === '/support')!
      expect(supportLink).toBeDefined()
      supportLink.click()
      expect(navigated).toEqual(['/support'])

      dispose()
    })
  })
})

describe('/support trust page rendering and links', () => {
  it('renders quick-start links, GitHub App & CLI troubleshooting, report-bug command, GitHub Issues, and contact with zero broken links', () => {
    expect(SUPPORT_QUICK_LINKS.map((l) => l.href)).toEqual(['/docs', '/eval', '/review', '/privacy'])
    expect(SUPPORT_TROUBLESHOOTING_CARDS.map((c) => c.id)).toEqual([
      'github-app-troubleshooting',
      'cli-troubleshooting',
    ])
    expect(REPORT_BUG_COMMAND).toContain('veriforge report-bug')
    expect(GITHUB_ISSUES_URL).toBe('https://github.com/veriforgeai/veriforge/issues')
    expect(SUPPORT_CONTACT_EMAIL).toBe('sieralabs@gmail.com')

    withTrustDom((root) => {
      const navigated: string[] = []
      const dispose = mountSupportPage(root as unknown as HTMLElement, {
        onNavigate: (path) => navigated.push(path),
        probeHealth: false,
      })

      expect(document.title).toBe('Support & Troubleshooting — Veriforge')

      const main = root.findAll((el) => el.tagName === 'MAIN')[0]!
      expect(main).toBeDefined()
      expect(main.textContent).toContain('veriforge report-bug')
      expect(main.textContent).toContain(GITHUB_ISSUES_URL)
      expect(main.textContent).toContain(SUPPORT_CONTACT_EMAIL)
      expect(main.textContent).toContain('5,576')
      expect(main.textContent).toContain('12 modified/related files (384 KiB')

      const anchors = main.findAll((el) => el.tagName === 'A')
      const hrefs = anchors.map((a) => a.href)
      expect(hrefs).toContain('/docs')
      expect(hrefs).toContain('/eval')
      expect(hrefs).toContain('/review')
      expect(hrefs).toContain('/privacy')
      expect(hrefs).toContain(GITHUB_ISSUES_URL)
      expect(hrefs).toContain(SUPPORT_CONTACT_MAILTO)

      for (const anchor of anchors) {
        expect(anchor.href).toBeTruthy()
        if (anchor.href.startsWith('https://')) {
          expect(anchor.target).toBe('_blank')
          expect(anchor.rel).toBe('noopener noreferrer')
        } else if (anchor.href.startsWith('mailto:')) {
          expect(anchor.href).toBe(SUPPORT_CONTACT_MAILTO)
        } else {
          const pathOnly = anchor.href.split('#', 1)[0] ?? '/'
          const route = routeForPath(pathOnly)
          expect(route.page === 'landing' && route.notFound).toBe(false)
        }
      }

      const docsLink = anchors.find((a) => a.href === '/docs')!
      const evalLink = anchors.find((a) => a.href === '/eval')!
      const reviewLink = anchors.find((a) => a.href === '/review')!
      docsLink.click()
      evalLink.click()
      reviewLink.click()
      expect(navigated).toEqual(['/docs', '/eval', '/review'])

      dispose()
    })
  })
})
