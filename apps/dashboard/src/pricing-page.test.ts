import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { routeForPath } from './landing'
import { mountPricingPage, PRICING_COMPARISON_ROWS, PRICING_FAQS, PRICING_TIERS } from './pricing-page'


describe('pricing-page data and commercial tier guarantees', () => {
  it('exposes three stack-aligned SaaS tiers (Free $0, Pro $15, Team $49) with Sign Up CTAs', () => {
    expect(PRICING_TIERS.length).toBe(3)
    expect(PRICING_TIERS.map((tier) => tier.price)).toEqual(['$0', '$15', '$49'])
    expect(PRICING_TIERS.map((tier) => tier.ctaLabel)).toEqual([
      'Sign Up Free →',
      'Sign Up for Pro →',
      'Sign Up for Team →',
    ])
    for (const tier of PRICING_TIERS) {
      expect(tier.bullets.length).toBeGreaterThanOrEqual(5)
      if (tier.ctaExternal) {
        expect(tier.ctaHref).toMatch(/^https:\/\//)
      }
    }

    const hrefs = PRICING_TIERS.map((tier) => tier.ctaHref)
    expect(hrefs).toEqual(['/signup?plan=free', '/signup?plan=pro', '/signup?plan=team'])
    expect(routeForPath('/signup')).toEqual({ page: 'signup' })
    expect(routeForPath('/login')).toEqual({ page: 'login' })
    expect(routeForPath('/review')).toEqual({ page: 'review' })
  })

  it('keeps comparison table aligned with verified backend limits', () => {
    expect(PRICING_COMPARISON_ROWS.length).toBeGreaterThanOrEqual(8)
    const joined = JSON.stringify(PRICING_COMPARISON_ROWS)
    expect(joined).toContain('30 req / hr / IP')
    expect(joined).toContain('20 reviews / hr / installation')
    expect(joined).toContain('2,000,000 chars')
    expect(joined).toContain('50 files')
    expect(joined).toContain('20 chunks')
    expect(joined).toContain('10s cap')
  })

  it('uses accurate live workspace & billing copy with zero stale mockup wording', () => {
    expect(PRICING_FAQS.length).toBeGreaterThanOrEqual(5)
    const firstAnswer = PRICING_FAQS[0]?.answer ?? ''
    expect(firstAnswer).toContain('$0')
    expect(firstAnswer).toContain('$15')
    expect(firstAnswer).toContain('/settings/billing')

    const tiersText = JSON.stringify(PRICING_TIERS)
    expect(tiersText.toLowerCase()).not.toContain('mockup')
    expect(tiersText).toContain('Live usage meters, spend alerts & Personal API Keys')
    expect(tiersText).toContain('Live Triage, Automations, Slack Bot & Analytics included')
    expect(firstAnswer.toLowerCase()).not.toContain('mockup')
  })

  it('prevents mobile comparison table clipping and tier pill wrapping in pricing.css', () => {
    const css = readFileSync(new URL('./styles/pricing.css', import.meta.url), 'utf8')
    expect(css).toMatch(/\.vf-pricing-tier-pill\s*\{[^}]*white-space:\s*nowrap;[^}]*flex-shrink:\s*0;/s)
    expect(css).toMatch(/\.vf-pricing-table-wrap\s*\{[^}]*overflow-x:\s*auto;[^}]*max-width:\s*100%;/s)
    expect(css).toMatch(/\.vf-pricing-table\s*\{[^}]*min-width:\s*640px;/s)
    expect(css).toMatch(/@media \(max-width: 720px\)[\s\S]*?\.vf-pricing-table td\s*\{[^}]*flex-direction:\s*column;/s)
  })

  it('detaches internal link click listeners when mountPricingPage dispose() is called', () => {
    type Listener = (evt: { defaultPrevented: boolean; preventDefault: () => void; button: number }) => void
    class MiniEl {
      readonly tagName: string
      className = ''
      id = ''
      href = ''
      target = ''
      rel = ''
      type = ''
      open = false
      hidden = false
      textContent = ''
      dataset: Record<string, string> = {}
      style = { setProperty: () => {} }
      attributes = new Map<string, string>()
      children: MiniEl[] = []
      private listeners = new Map<string, Set<Listener>>()
      readonly classList = {
        add: (...names: string[]) => {
          const s = new Set(this.className.split(/\s+/).filter(Boolean))
          names.forEach((n) => s.add(n))
          this.className = Array.from(s).join(' ')
        },
        remove: (...names: string[]) => {
          const s = new Set(this.className.split(/\s+/).filter(Boolean))
          names.forEach((n) => s.delete(n))
          this.className = Array.from(s).join(' ')
        },
        toggle: (name: string, force?: boolean) => {
          const s = new Set(this.className.split(/\s+/).filter(Boolean))
          const next = force !== undefined ? force : !s.has(name)
          if (next) s.add(name)
          else s.delete(name)
          this.className = Array.from(s).join(' ')
          return next
        },
        contains: (name: string) => this.className.split(/\s+/).includes(name),
      }
      constructor(tag: string) {
        this.tagName = tag.toUpperCase()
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
      append(...nodes: unknown[]): void {
        for (const n of nodes) {
          if (n instanceof MiniEl) this.children.push(n)
        }
      }
      replaceChildren(...nodes: unknown[]): void {
        this.children = []
        this.append(...nodes)
      }
      querySelectorAll(): MiniEl[] {
        return []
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
      click(): void {
        const evt = {
          defaultPrevented: false,
          button: 0,
          preventDefault() {
            evt.defaultPrevented = true
          },
        }
        for (const fn of this.listeners.get('click') ?? []) fn(evt)
      }
      findAll(pred: (el: MiniEl) => boolean): MiniEl[] {
        const out: MiniEl[] = []
        const walk = (node: MiniEl): void => {
          if (pred(node)) out.push(node)
          for (const child of node.children) walk(child)
        }
        walk(this)
        return out
      }
    }

    const origDocument = globalThis.document
    const origWindow = globalThis.window
    const root = new MiniEl('div')
    ;(globalThis as unknown as { document: unknown }).document = {
      title: '',
      createElement: (tag: string) => new MiniEl(tag),
      createElementNS: (_ns: string, tag: string) => new MiniEl(tag),
      createTextNode: () => ({}),
    }
    ;(globalThis as unknown as { window: unknown }).window = {
      location: { pathname: '/pricing' },
      sessionStorage: { getItem: () => null, setItem: () => {} },
      matchMedia: () => ({ matches: true, addEventListener: () => {} }),
      addEventListener: () => {},
      removeEventListener: () => {},
    }

    try {
      const navigated: string[] = []
      const dispose = mountPricingPage(root as unknown as HTMLElement, {
        onNavigate: (path) => navigated.push(path),
        probeHealth: false,
      })
      const reviewCta = root.findAll((el) => el.tagName === 'A' && el.href === '/review')[0]!
      expect(reviewCta).toBeDefined()

      reviewCta.click()
      expect(navigated).toEqual(['/review'])

      dispose()
      reviewCta.click()
      expect(navigated).toEqual(['/review'])
    } finally {
      ;(globalThis as unknown as { document: unknown }).document = origDocument
      ;(globalThis as unknown as { window: unknown }).window = origWindow
    }
  })
})
