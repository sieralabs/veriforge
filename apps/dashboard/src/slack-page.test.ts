import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  isValidSlackChannelName,
  isValidSlackWebhookUrl,
  mountSlackPage,
  normalizeSlackChannelName,
  parseSlackConfigView,
  parseSlackDelivery,
  parseSlackTestResponse,
  SlackApiError,
  type SlackConfigView,
  type SlackDelivery,
} from './slack-page'

const slackCss = readFileSync(new URL('./styles/slack.css', import.meta.url), 'utf-8')
const slackPageSource = readFileSync(new URL('./slack-page.ts', import.meta.url), 'utf-8')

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
  autocomplete = ''
  spellcheck = false
  hidden = false
  disabled = false
  checked = false
  selected = false
  noValidate = false
  tabIndex = 0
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

  removeAttribute(name: string): void {
    this.attributes.delete(name)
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
    if (this.disabled) {
      return {
        type: 'click',
        defaultPrevented: false,
        preventDefault() {},
      }
    }
    return this.dispatch('click')
  }

  findAll(predicate: (el: StubEl) => boolean): StubEl[] {
    const out: StubEl[] = []
    const walk = (node: StubEl) => {
      if (predicate(node)) out.push(node)
      for (const child of node.children) {
        if (child instanceof StubEl) walk(child)
      }
    }
    walk(this)
    return out
  }
}

async function flushMicrotasks(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await Promise.resolve()
  }
}

async function withFakeDom(
  fn: (ctx: { root: StubEl; getActiveElement: () => StubEl | null }) => Promise<void> | void,
): Promise<void> {
  const prevDoc = globalThis.document
  let activeElement: StubEl | null = null
  const onFocus = (el: StubEl) => {
    activeElement = el
  }
  const fakeDoc = {
    get activeElement(): StubEl | null {
      return activeElement
    },
    createElement: (tag: string) => new StubEl(tag, onFocus),
    createTextNode: (text: string) => new StubText(text),
  }
  ;(globalThis as unknown as { document: typeof fakeDoc }).document = fakeDoc
  const root = new StubEl('div', onFocus)
  try {
    await fn({ root, getActiveElement: () => activeElement })
  } finally {
    ;(globalThis as unknown as { document: typeof prevDoc }).document = prevDoc
  }
}

function makeDisconnectedConfig(overrides: Partial<SlackConfigView> = {}): SlackConfigView {
  return {
    connected: false,
    channel_name: '#security-alerts',
    webhook_url_masked: '',
    min_severity: 'high',
    events: {
      high_critical_findings: true,
      review_completed: true,
      triage_escalations: true,
      daily_digest: false,
    },
    deliveries: [],
    ...overrides,
  }
}

function makeConnectedConfig(overrides: Partial<SlackConfigView> = {}): SlackConfigView {
  return {
    connected: true,
    channel_name: '#security-alerts',
    webhook_url_masked: 'https://hooks.slack.com/services/T0123/B0456/••••••••',
    min_severity: 'high',
    events: {
      high_critical_findings: true,
      review_completed: true,
      triage_escalations: true,
      daily_digest: false,
    },
    updated_at: '2026-12-17T10:30:00Z',
    deliveries: [
      {
        id: 'del_1',
        event: 'high_critical_findings',
        status: 'delivered',
        http_status: 200,
        latency_ms: 142,
        message: 'ok',
        sent_at: '2026-12-17T10:35:00Z',
      },
    ],
    ...overrides,
  }
}

describe('slack-page validators and runtime JSON parsers', () => {
  it('enforces strict Slack Incoming Webhook URL validation and blocks SSRF/non-Slack URLs', () => {
    expect(
      isValidSlackWebhookUrl('https://hooks.slack.com/services/T0123ABC/B4567DEF/9876xyzSecret'),
    ).toBe(true)
    expect(
      isValidSlackWebhookUrl('  https://hooks.slack.com/services/T000/B000/XXXX  '),
    ).toBe(true)

    // Non-HTTPS, non-Slack, lookalike, SSRF, query/fragment, path traversal, and XSS inputs
    const invalidUrls = [
      '',
      'http://hooks.slack.com/services/T000/B000/XXXX',
      'https://hooks.slack.com.evil.com/services/T000/B000/XXXX',
      'https://hooks.slack.com@evil.com/services/T000/B000/XXXX',
      'https://evil.com/hooks.slack.com/services/T000/B000/XXXX',
      'https://169.254.169.254/latest/meta-data/',
      'https://127.0.0.1/services/T000/B000/XXXX',
      'https://localhost/services/T000/B000/XXXX',
      'https://hooks.slack.com:8443/services/T000/B000/XXXX',
      'https://hooks.slack.com/services/T000/B000/XXXX?redirect=https://evil.com',
      'https://hooks.slack.com/services/T000/B000/XXXX#fragment',
      'https://hooks.slack.com/services/T000/B000/../XXXX',
      'https://hooks.slack.com/services/T000/B000',
      'https://hooks.slack.com/services/T000/B000/XXXX/extra',
      'https://hooks.slack.com/services/T000/B000/XX-XX',
      'javascript:alert(1)',
      'file:///etc/passwd',
    ]
    for (const url of invalidUrls) {
      expect(isValidSlackWebhookUrl(url), `expected invalid: ${url}`).toBe(false)
    }
  })

  it('normalizes and validates Slack channel names', () => {
    expect(normalizeSlackChannelName('security-alerts')).toBe('#security-alerts')
    expect(normalizeSlackChannelName('  #sec_ops.v2  ')).toBe('#sec_ops.v2')
    expect(isValidSlackChannelName('#security-alerts')).toBe(true)
    expect(isValidSlackChannelName('appsec-triage')).toBe(true)
    expect(isValidSlackChannelName('')).toBe(false)
    expect(isValidSlackChannelName('#has space')).toBe(false)
    expect(isValidSlackChannelName('#<script>')).toBe(false)
  })

  it('validates SlackConfigView, SlackDelivery, and test responses at runtime', () => {
    const valid = makeConnectedConfig()
    expect(parseSlackConfigView(valid)).toEqual(valid)

    expect(() => parseSlackConfigView(null)).toThrow(SlackApiError)
    expect(() => parseSlackConfigView({ ...valid, connected: 'yes' })).toThrow(SlackApiError)
    expect(() => parseSlackConfigView({ ...valid, min_severity: 'extreme' })).toThrow(SlackApiError)
    expect(() =>
      parseSlackConfigView({ ...valid, events: { high_critical_findings: true } }),
    ).toThrow(SlackApiError)
    expect(() => parseSlackConfigView({ ...valid, deliveries: 'bad' })).toThrow(SlackApiError)
    expect(() =>
      parseSlackDelivery({
        id: 'd1',
        event: 'test',
        status: 'pending',
        http_status: 200,
        latency_ms: 10,
        message: 'ok',
        sent_at: '2026-12-17T10:00:00Z',
      }),
    ).toThrow(SlackApiError)
    expect(() =>
      parseSlackDelivery({
        id: 'd1',
        event: 'test',
        status: 'delivered',
        http_status: 200,
        latency_ms: -1,
        message: 'ok',
        sent_at: '2026-12-17T10:00:00Z',
      }),
    ).toThrow(SlackApiError)

    // Strict integer http_status in [0, 599]
    expect(
      parseSlackDelivery({
        id: 'd0',
        event: 'test',
        status: 'failed',
        http_status: 0,
        latency_ms: 5,
        message: 'network error',
        sent_at: '2026-12-17T10:00:00Z',
      }).http_status,
    ).toBe(0)
    expect(
      parseSlackDelivery({
        id: 'd599',
        event: 'test',
        status: 'failed',
        http_status: 599,
        latency_ms: 5,
        message: 'timeout',
        sent_at: '2026-12-17T10:00:00Z',
      }).http_status,
    ).toBe(599)
    for (const badStatus of [-1, 600, 200.5, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(() =>
        parseSlackDelivery({
          id: 'dbad',
          event: 'test',
          status: 'failed',
          http_status: badStatus,
          latency_ms: 10,
          message: 'bad',
          sent_at: '2026-12-17T10:00:00Z',
        }),
      ).toThrow(SlackApiError)
    }

    const testResp = parseSlackTestResponse({
      delivery: valid.deliveries[0],
      config: valid,
    })
    expect(testResp.delivery.id).toBe('del_1')
    expect(() => parseSlackTestResponse({ delivery: null, config: valid })).toThrow(SlackApiError)
  })
})

describe('slack-page interactive integration UI', () => {
  it('renders disconnected state, rejects SSRF/non-Slack URLs client-side, and saves via PUT', async () => {
    await withFakeDom(async ({ root }) => {
      let state = makeDisconnectedConfig()
      const requests: Array<{
        method: string
        url: string
        credentials?: RequestCredentials
        contentType?: string
        body?: unknown
      }> = []

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        const headers = new Headers(init?.headers)
        const parsedBody = init?.body ? JSON.parse(String(init.body)) : undefined
        requests.push({
          method,
          url,
          credentials: init?.credentials,
          contentType: headers.get('Content-Type') ?? undefined,
          body: parsedBody,
        })

        if (url === '/v1/me/slack' && method === 'GET') {
          return new Response(JSON.stringify(state), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/slack' && method === 'PUT') {
          const payload = parsedBody as {
            webhook_url?: string
            channel_name: string
            min_severity: SlackConfigView['min_severity']
            events: SlackConfigView['events']
          }
          state = {
            ...state,
            connected: true,
            channel_name: payload.channel_name,
            webhook_url_masked: payload.webhook_url
              ? 'https://hooks.slack.com/services/T0123ABC/B4567DEF/••••••••'
              : state.webhook_url_masked,
            min_severity: payload.min_severity,
            events: payload.events,
            updated_at: '2026-12-17T11:00:00Z',
          }
          return new Response(JSON.stringify(state), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSlackPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flushMicrotasks()

      expect(requests).toHaveLength(1)
      expect(requests[0]).toMatchObject({
        method: 'GET',
        url: '/v1/me/slack',
        credentials: 'same-origin',
        contentType: 'application/json',
      })

      const statusBadge = root.findAll((el) => el.dataset.slackStatus !== undefined)[0]!
      expect(statusBadge.dataset.slackStatus).toBe('disconnected')
      expect(statusBadge.textContent).toContain('Not Connected')
      expect(root.textContent).not.toContain('Isolated Per-User Routing')
      expect(root.textContent).toContain(
        'Deliver high-severity findings and daily digests directly to your Slack channel.',
      )
      expect(root.findAll((el) => el.className.includes('vf-slack-sub-pill'))).toHaveLength(0)
      expect(root.textContent).not.toContain('High/Critical · ON')
      expect(root.textContent).not.toContain('Daily Digest · OFF')

      const maskedHint = root.findAll((el) => el.dataset.slackMaskedHint === 'true')[0]!
      expect(maskedHint.hidden).toBe(true)

      const testBtn = root.findAll((el) => el.dataset.slackAction === 'test')[0]!
      expect(testBtn.disabled).toBe(true)

      const disconnectBtns = root.findAll((el) => el.dataset.slackAction === 'disconnect')
      expect(disconnectBtns).toHaveLength(0)

      // Attempt SSRF / non-Slack URL — must block client-side without calling PUT
      const webhookInput = root.findAll((el) => el.id === 'vf-slack-webhook-url')[0]!
      webhookInput.value = 'https://169.254.169.254/latest/meta-data/'
      webhookInput.dispatch('input')

      const form = root.findAll((el) => el.dataset.slackForm === 'config')[0]!
      form.dispatch('submit')
      await flushMicrotasks()

      expect(requests).toHaveLength(1) // No PUT sent!
      const webhookErr = root.findAll((el) => el.dataset.slackWebhookError === 'true')[0]!
      expect(webhookErr.hidden).toBe(false)
      expect(webhookErr.textContent).toContain('https://hooks.slack.com/services/')

      // Now enter a valid Slack webhook URL, channel, severity, and toggle Daily Digest
      const webhookInput2 = root.findAll((el) => el.id === 'vf-slack-webhook-url')[0]!
      webhookInput2.value = 'https://hooks.slack.com/services/T0123ABC/B4567DEF/9876xyzSecret'
      webhookInput2.dispatch('input')

      const channelInput = root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!
      channelInput.value = 'sec-war-room'
      channelInput.dispatch('input')

      const sevSelect = root.findAll((el) => el.id === 'vf-slack-min-severity')[0]!
      sevSelect.value = 'critical'
      sevSelect.dispatch('change')

      const digestBox = root.findAll((el) => el.dataset.slackEvent === 'daily_digest')[0]!
      digestBox.checked = true
      digestBox.dispatch('change')

      // Live Block Kit Preview updates dynamically without raw code blocks or redundant status chips
      const previewChannel = root.findAll((el) => el.dataset.slackPreviewChannel === 'true')[0]!
      expect(previewChannel.textContent).toBe('#sec-war-room')
      const previewSeverity = root.findAll((el) => el.dataset.slackPreviewSeverity !== undefined)[0]!
      expect(previewSeverity.dataset.slackPreviewSeverity).toBe('critical')
      const previewFooter = root.findAll((el) => el.dataset.slackPreviewFooter === 'true')[0]!
      expect(previewFooter.textContent).toContain('#sec-war-room')
      expect(previewFooter.textContent).toContain('4 of 4 alerts active')
      expect(root.findAll((el) => el.className.includes('vf-slack-sub-pill'))).toHaveLength(0)
      expect(root.findAll((el) => el.tagName === 'PRE' || el.tagName === 'CODE')).toHaveLength(0)

      const form2 = root.findAll((el) => el.dataset.slackForm === 'config')[0]!
      form2.dispatch('submit')
      await flushMicrotasks()

      expect(requests).toHaveLength(2)
      expect(requests[1]).toMatchObject({
        method: 'PUT',
        url: '/v1/me/slack',
        credentials: 'same-origin',
        contentType: 'application/json',
        body: {
          webhook_url: 'https://hooks.slack.com/services/T0123ABC/B4567DEF/9876xyzSecret',
          channel_name: '#sec-war-room',
          min_severity: 'critical',
          events: {
            high_critical_findings: true,
            review_completed: true,
            triage_escalations: true,
            daily_digest: true,
          },
        },
      })

      // Connected UI state updated
      const connectedBadge = root.findAll((el) => el.dataset.slackStatus !== undefined)[0]!
      expect(connectedBadge.dataset.slackStatus).toBe('connected')
      expect(connectedBadge.textContent).toContain('Connected · #sec-war-room')

      const connectedHint = root.findAll((el) => el.dataset.slackMaskedHint === 'true')[0]!
      expect(connectedHint.hidden).toBe(false)
      expect(connectedHint.textContent).toContain('T0123ABC')

      const clearedInput = root.findAll((el) => el.id === 'vf-slack-webhook-url')[0]!
      expect(clearedInput.value).toBe('')

      expect(root.findAll((el) => el.dataset.slackAction === 'test')[0]!.disabled).toBe(false)
      expect(root.findAll((el) => el.dataset.slackAction === 'disconnect')).toHaveLength(1)

      // Update channel WITHOUT re-pasting webhook secret: webhook_url must be omitted from PUT
      const channelInput2 = root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!
      channelInput2.value = '#appsec-alerts'
      channelInput2.dispatch('input')

      root.findAll((el) => el.dataset.slackForm === 'config')[0]!.dispatch('submit')
      await flushMicrotasks()

      expect(requests).toHaveLength(3)
      const thirdBody = requests[2]!.body as Record<string, unknown>
      expect('webhook_url' in thirdBody).toBe(false)
      expect(thirdBody.channel_name).toBe('#appsec-alerts')

      cleanup()
    })
  })

  it('sends live test alert via POST /v1/me/slack/test, renders deliveries, preserves focus, and disconnects via DELETE', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      let state = makeConnectedConfig()
      const calls: Array<{ method: string; url: string; credentials?: RequestCredentials }> = []

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        calls.push({ method, url, credentials: init?.credentials })

        if (url === '/v1/me/slack' && method === 'GET') {
          return new Response(JSON.stringify(state), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/slack/test' && method === 'POST') {
          const delivery: SlackDelivery = {
            id: 'del_test_2',
            event: 'test_alert',
            status: 'delivered',
            http_status: 200,
            latency_ms: 95,
            message: 'Delivered test alert to #security-alerts',
            sent_at: '2026-12-17T11:10:00Z',
          }
          state = {
            ...state,
            deliveries: [delivery, ...state.deliveries],
          }
          return new Response(JSON.stringify({ delivery, config: state }), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/slack' && method === 'DELETE') {
          state = makeDisconnectedConfig({ deliveries: state.deliveries })
          return new Response(JSON.stringify(state), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSlackPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flushMicrotasks()

      // Focus the Send Live Test Alert button and click it
      const testBtn = root.findAll((el) => el.dataset.slackAction === 'test')[0]!
      testBtn.focus()
      expect(getActiveElement()?.dataset.focusKey).toBe('slack-test')

      testBtn.click()
      await flushMicrotasks()

      expect(calls[1]).toEqual({
        method: 'POST',
        url: '/v1/me/slack/test',
        credentials: 'same-origin',
      })

      // Because slack-test became disabled during POST, focus safely fell back to h1 (tabindex=-1) instead of dropping to document.body
      expect(getActiveElement()?.tagName).toBe('H1')
      expect(getActiveElement()?.getAttribute('tabindex')).toBe('-1')

      const feedback = root.findAll((el) => el.dataset.slackFeedback === 'true')[0]!
      expect(feedback.hidden).toBe(false)
      expect(feedback.getAttribute('role')).toBe('status')
      expect(feedback.getAttribute('aria-live')).toBe('polite')
      expect(feedback.textContent).toContain('HTTP 200')
      expect(feedback.textContent).toContain('95 ms')

      const rows = root.findAll((el) => el.dataset.deliveryId !== undefined)
      expect(rows).toHaveLength(2)
      expect(rows[0]!.dataset.deliveryId).toBe('del_test_2')
      expect(rows[0]!.textContent).toContain('delivered')
      expect(rows[0]!.textContent).toContain('HTTP 200')
      expect(rows[0]!.textContent).toContain('95 ms')

      // Click Disconnect -> DELETE /v1/me/slack
      const disconnectBtn = root.findAll((el) => el.dataset.slackAction === 'disconnect')[0]!
      disconnectBtn.click()
      await flushMicrotasks()

      expect(calls[2]).toEqual({
        method: 'DELETE',
        url: '/v1/me/slack',
        credentials: 'same-origin',
      })

      const statusBadge = root.findAll((el) => el.dataset.slackStatus !== undefined)[0]!
      expect(statusBadge.dataset.slackStatus).toBe('disconnected')
      expect(statusBadge.textContent).toContain('Not Connected')
      expect(root.textContent).not.toContain('Isolated Per-User Routing')
      expect(root.textContent).toContain(
        'Deliver high-severity findings and daily digests directly to your Slack channel.',
      )
      expect(root.findAll((el) => el.className.includes('vf-slack-sub-pill'))).toHaveLength(0)
      expect(root.textContent).not.toContain('High/Critical · ON')
      expect(root.textContent).not.toContain('Daily Digest · OFF')
      expect(root.findAll((el) => el.dataset.slackAction === 'test')[0]!.disabled).toBe(true)
      expect(root.findAll((el) => el.dataset.slackAction === 'disconnect')).toHaveLength(0)

      cleanup()
    })
  })

  it('prevents stale in-flight GET responses from overwriting newer state via loadEpoch', async () => {
    await withFakeDom(async ({ root }) => {
      let resolveSlowRefresh!: (resp: Response) => void
      let getCount = 0

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/slack' && method === 'GET') {
          getCount += 1
          if (getCount === 1) {
            return new Response(
              JSON.stringify(makeConnectedConfig({ channel_name: '#initial-channel' })),
              { status: 200, headers: { 'Content-Type': 'application/json' } },
            )
          }
          if (getCount === 2) {
            // Slow refresh that resolves AFTER a newer PUT
            return new Promise<Response>((resolve) => {
              resolveSlowRefresh = resolve
            })
          }
        }
        if (url === '/v1/me/slack' && method === 'PUT') {
          return new Response(
            JSON.stringify(makeConnectedConfig({ channel_name: '#fresh-saved-channel' })),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSlackPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flushMicrotasks()

      // Start a slow refresh (epoch 2)
      root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!.click()
      await flushMicrotasks()

      // Before slow refresh finishes, user saves a newer channel (epoch 3)
      const channelInput = root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!
      channelInput.value = '#fresh-saved-channel'
      channelInput.dispatch('input')
      root.findAll((el) => el.dataset.slackForm === 'config')[0]!.dispatch('submit')
      await flushMicrotasks()

      expect(root.findAll((el) => el.dataset.slackStatus !== undefined)[0]!.textContent).toContain(
        '#fresh-saved-channel',
      )

      // Now the stale slow GET (epoch 2) resolves with outdated data — must be ignored!
      resolveSlowRefresh(
        new Response(JSON.stringify(makeConnectedConfig({ channel_name: '#stale-old-channel' })), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      await flushMicrotasks()

      const badgeAfterStale = root.findAll((el) => el.dataset.slackStatus !== undefined)[0]!
      expect(badgeAfterStale.textContent).toContain('#fresh-saved-channel')
      expect(badgeAfterStale.textContent).not.toContain('#stale-old-channel')

      cleanup()
    })
  })

  it('aborts cleanly on external AbortSignal without mutating DOM after abort', async () => {
    await withFakeDom(async ({ root }) => {
      let resolveInitial!: (resp: Response) => void
      const external = new AbortController()

      const fetchMock: typeof fetch = async () =>
        new Promise<Response>((resolve) => {
          resolveInitial = resolve
        })

      const cleanup = mountSlackPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        signal: external.signal,
      })

      expect(root.textContent).toContain('Loading Slack Bot & Alert Routing')

      external.abort()
      resolveInitial(
        new Response(JSON.stringify(makeConnectedConfig({ channel_name: '#after-abort' })), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      await flushMicrotasks()

      expect(root.textContent).not.toContain('#after-abort')
      cleanup()
    })
  })

  it('prevents XSS by never using innerHTML and rendering malicious strings strictly as textContent', async () => {
    // Source-level zero-innerHTML verification
    expect(slackPageSource).not.toMatch(/\.innerHTML\s*=/)
    expect(slackPageSource).not.toMatch(/\.outerHTML\s*=/)
    expect(slackPageSource).not.toContain('insertAdjacentHTML')

    await withFakeDom(async ({ root }) => {
      const xssPayload = '<img src=x onerror=alert(1)><script>window.__pwn=1</script>'
      const configWithXss = makeConnectedConfig({
        channel_name: xssPayload,
        webhook_url_masked: `https://hooks.slack.com/services/${xssPayload}`,
        deliveries: [
          {
            id: 'del_xss',
            event: xssPayload,
            status: 'failed',
            http_status: 500,
            latency_ms: 410,
            message: xssPayload,
            sent_at: '2026-12-17T11:20:00Z',
          },
        ],
      })

      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(configWithXss), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountSlackPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flushMicrotasks()

      // Zero injected <img> or <script> DOM elements
      expect(root.findAll((el) => el.tagName === 'IMG' || el.tagName === 'SCRIPT')).toHaveLength(0)

      // Literal strings preserved safely as text
      const deliveryRow = root.findAll((el) => el.dataset.deliveryId === 'del_xss')[0]!
      expect(deliveryRow.dataset.deliveryStatus).toBe('failed')
      expect(deliveryRow.textContent).toContain(xssPayload)
      expect(deliveryRow.textContent).toContain('HTTP 500')
      expect(deliveryRow.textContent).toContain('410 ms')

      cleanup()
    })
  })

  it('enforces explicit [hidden] display:none !important, Light/Dark semantic tokens, :focus-visible outlines, and valid CSS in slack.css', () => {
    expect(slackCss).toMatch(/(?:^|\n)\[hidden\]\s*\{\s*display:\s*none\s*!important;\s*\}/)
    expect(slackCss).toContain('.vf-slack-root [hidden]')
    expect(slackCss).toContain('display: none !important;')
    expect(slackCss).toContain(':focus-visible')
    expect(slackCss).toContain('.vf-slack-btn:focus-visible')
    expect(slackCss).toContain('.vf-slack-input:focus-visible')
    expect(slackCss).toContain('.vf-slack-select:focus-visible')
    expect(slackCss).toContain('.vf-slack-event-checkbox:focus-visible')
    expect(slackCss).toContain('color-scheme: inherit;')
    expect(slackCss).toContain('var(--bg-surface)')
    expect(slackCss).toContain('var(--border-subtle)')
    expect(slackCss).toContain('var(--text-primary)')
    expect(slackCss).not.toContain('color-scheme: dark')
    expect(slackCss).not.toMatch(/#09090b|#0d0d10|#111114|#f4f4f5|#a1a1aa|rgba\(255,\s*255,\s*255/i)
    expect(slackCss).not.toContain('outline: none')
    expect(slackCss).not.toMatch(/content\s*:\s*;/)
    // File path field values must never truncate mid-word with nowrap/ellipsis
    const fieldValBlock = slackCss.match(/\.vf-slack-bk-field-value\s*\{[^}]*\}/)?.[0] ?? ''
    expect(fieldValBlock).not.toContain('text-overflow: ellipsis')
    expect(fieldValBlock).not.toContain('white-space: nowrap')
    expect(slackPageSource).toContain('vf-ds-card')
  })
})

describe('slack-page error recovery, failed test deliveries, and abort listener hygiene', () => {
  it('surfaces failed test delivery details and handles 401 error + retry recovery', async () => {
    await withFakeDom(async ({ root }) => {
      const navigated: string[] = []
      let attempts = 0
      const connected = makeConnectedConfig()

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/slack' && method === 'GET') {
          attempts += 1
          if (attempts === 1) {
            return new Response(JSON.stringify({ message: 'Session expired' }), {
              status: 401,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          return new Response(JSON.stringify(connected), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        if (url === '/v1/me/slack/test' && method === 'POST') {
          const failedDelivery: SlackDelivery = {
            id: 'del_fail_1',
            event: 'test_alert',
            status: 'failed',
            http_status: 404,
            latency_ms: 215,
            message: 'Slack webhook revoked (no_service)',
            sent_at: '2026-12-17T11:30:00Z',
          }
          return new Response(
            JSON.stringify({
              delivery: failedDelivery,
              config: { ...connected, deliveries: [failedDelivery, ...connected.deliveries] },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSlackPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        onNavigate: (p) => navigated.push(p),
      })
      await flushMicrotasks()

      // 401 error screen offers Sign in + Try again
      expect(root.textContent).toContain('Session expired')
      const signInBtn = root.findAll((el) => el.dataset.slackAction === 'signin')[0]!
      signInBtn.click()
      expect(navigated).toEqual(['/login?next=%2Fslack'])

      // Retry succeeds
      root.findAll((el) => el.dataset.slackAction === 'retry')[0]!.click()
      await flushMicrotasks()
      expect(root.findAll((el) => el.dataset.slackStatus !== undefined)[0]!.dataset.slackStatus).toBe(
        'connected',
      )

      // Failed test delivery renders crimson badge and error feedback banner
      root.findAll((el) => el.dataset.slackAction === 'test')[0]!.click()
      await flushMicrotasks()

      const feedback = root.findAll((el) => el.dataset.slackFeedback === 'true')[0]!
      expect(feedback.hidden).toBe(false)
      expect(feedback.className).toContain('is-error')
      expect(feedback.getAttribute('role')).toBe('alert')
      expect(feedback.getAttribute('aria-live')).toBe('assertive')
      expect(feedback.textContent).toContain('HTTP 404')
      expect(feedback.textContent).toContain('Slack webhook revoked')

      const failedRow = root.findAll((el) => el.dataset.deliveryId === 'del_fail_1')[0]!
      expect(failedRow.dataset.deliveryStatus).toBe('failed')
      expect(failedRow.textContent).toContain('failed')

      cleanup()
    })
  })

  it('registers only a single mount-level abort listener across repeated re-renders and cleans it up', async () => {
    await withFakeDom(async ({ root }) => {
      const external = new AbortController()
      let addedAbortListeners = 0
      let removedAbortListeners = 0
      const origAdd = external.signal.addEventListener.bind(external.signal)
      const origRemove = external.signal.removeEventListener.bind(external.signal)
      external.signal.addEventListener = ((
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | AddEventListenerOptions,
      ) => {
        if (type === 'abort') addedAbortListeners += 1
        return origAdd(type, listener, options)
      }) as typeof external.signal.addEventListener
      external.signal.removeEventListener = ((
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | EventListenerOptions,
      ) => {
        if (type === 'abort') removedAbortListeners += 1
        return origRemove(type, listener, options)
      }) as typeof external.signal.removeEventListener

      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(makeConnectedConfig()), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountSlackPage(root as unknown as HTMLElement, {
        fetchImpl: fetchMock,
        signal: external.signal,
      })
      await flushMicrotasks()

      // Trigger multiple re-renders via Refresh
      for (let i = 0; i < 3; i += 1) {
        root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!.click()
        await flushMicrotasks()
      }

      expect(addedAbortListeners).toBe(1)
      cleanup()
      expect(removedAbortListeners).toBe(1)
    })
  })
})

describe('slack-page review hardening (draftDirty, refresh disable, safe focus)', () => {
  it('preserves unsaved user edits across background refresh, disables Refresh while in-flight, and resets draftDirty on Save', async () => {
    await withFakeDom(async ({ root, getActiveElement }) => {
      let resolveRefresh!: (resp: Response) => void
      let getCount = 0
      let serverState = makeConnectedConfig({
        channel_name: '#server-initial',
        min_severity: 'high',
      })

      const fetchMock: typeof fetch = async (input, init) => {
        const url = String(input)
        const method = init?.method ?? 'GET'
        if (url === '/v1/me/slack' && method === 'GET') {
          getCount += 1
          if (getCount === 1) {
            return new Response(JSON.stringify(serverState), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            })
          }
          if (getCount === 2) {
            return new Promise<Response>((resolve) => {
              resolveRefresh = resolve
            })
          }
          return new Response(
            JSON.stringify({ ...serverState, channel_name: '#server-synced-after-save' }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (url === '/v1/me/slack' && method === 'PUT') {
          const body = JSON.parse(String(init?.body ?? '{}')) as {
            channel_name: string
            min_severity: SlackConfigView['min_severity']
            events: SlackConfigView['events']
          }
          serverState = {
            ...serverState,
            channel_name: body.channel_name,
            min_severity: body.min_severity,
            events: body.events,
          }
          return new Response(JSON.stringify(serverState), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        }
        return new Response('{}', { status: 404 })
      }

      const cleanup = mountSlackPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flushMicrotasks()

      // User makes unsaved edits across all form controls
      const channelInput = root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!
      channelInput.value = '#unsaved-draft'
      channelInput.dispatch('input')

      const sevSelect = root.findAll((el) => el.id === 'vf-slack-min-severity')[0]!
      sevSelect.value = 'low'
      sevSelect.dispatch('change')

      const digestBox = root.findAll((el) => el.dataset.slackEvent === 'daily_digest')[0]!
      digestBox.checked = true
      digestBox.dispatch('change')

      // Keep focus on an enabled control (channelInput) while triggering Refresh
      channelInput.focus()
      const refreshBtn = root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!
      refreshBtn.click()
      await flushMicrotasks()

      // Refresh button must be disabled while refresh is in-flight
      const refreshingBtn = root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!
      expect(refreshingBtn.disabled).toBe(true)
      // Focus stays on the still-enabled channel input across the refresh re-render
      expect(getActiveElement()?.dataset.focusKey).toBe('slack-channel-name')

      // Background refresh returns different server config + new delivery
      resolveRefresh(
        new Response(
          JSON.stringify(
            makeConnectedConfig({
              channel_name: '#server-overwritten',
              min_severity: 'critical',
              deliveries: [
                {
                  id: 'del_bg_1',
                  event: 'review_completed',
                  status: 'delivered',
                  http_status: 200,
                  latency_ms: 88,
                  message: 'background delivery',
                  sent_at: '2026-12-17T12:00:00Z',
                },
              ],
            }),
          ),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
      )
      await flushMicrotasks()

      // Unsaved draft edits are preserved, while delivery history updated and Refresh re-enabled
      expect(root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!.value).toBe('#unsaved-draft')
      expect(root.findAll((el) => el.id === 'vf-slack-min-severity')[0]!.value).toBe('low')
      expect(root.findAll((el) => el.dataset.slackEvent === 'daily_digest')[0]!.checked).toBe(true)
      expect(root.findAll((el) => el.dataset.deliveryId === 'del_bg_1')).toHaveLength(1)
      expect(root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!.disabled).toBe(false)

      // Explicit Save resets draftDirty so subsequent Refresh syncs from server
      root.findAll((el) => el.dataset.slackForm === 'config')[0]!.dispatch('submit')
      await flushMicrotasks()

      root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!.click()
      await flushMicrotasks()
      expect(root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!.value).toBe(
        '#server-synced-after-save',
      )

      cleanup()
    })
  })

  it('never interpolates IDs into querySelector and handles malformed IDs safely during focus restoration', async () => {
    expect(slackPageSource).not.toContain('querySelector')

    await withFakeDom(async ({ root, getActiveElement }) => {
      const fetchMock: typeof fetch = async () =>
        new Response(JSON.stringify(makeConnectedConfig()), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })

      const cleanup = mountSlackPage(root as unknown as HTMLElement, { fetchImpl: fetchMock })
      await flushMicrotasks()

      // Give a focused element a malformed CSS selector ID and clear its focusKey
      const channelInput = root.findAll((el) => el.id === 'vf-slack-channel-name')[0]!
      channelInput.dataset = {}
      channelInput.id = 'bad#id[foo="bar"]:not('
      channelInput.focus()

      // Trigger re-render via Refresh — must not throw SyntaxError and falls back cleanly to h1
      expect(() => {
        root.findAll((el) => el.dataset.slackAction === 'refresh')[0]!.click()
      }).not.toThrow()
      await flushMicrotasks()

      expect(getActiveElement()?.tagName).toBe('H1')
      expect(getActiveElement()?.getAttribute('tabindex')).toBe('-1')

      cleanup()
    })
  })
})
