type Service = Readonly<{
  name: string
  role: string
  port: number
}>

const services: readonly Service[] = [
  { name: 'Platform Go', role: 'orchestrator', port: 8080 },
  { name: 'AI Python', role: 'analysis engine', port: 8090 },
  { name: 'Security Rust', role: 'validation boundary', port: 8091 },
]

function createElement<K extends keyof HTMLElementTagNameMap>(
  tagName: K,
  text?: string,
): HTMLElementTagNameMap[K] {
  const element = document.createElement(tagName)
  if (text !== undefined) element.textContent = text
  return element
}

function createServiceCard(service: Service): HTMLElement {
  const article = createElement('article')
  article.className = 'service-card'

  const status = createElement('span')
  status.className = 'dot'
  status.setAttribute('aria-label', 'Service available')
  status.setAttribute('role', 'img')

  const heading = createElement('h2', service.name)
  const role = createElement('p', service.role)
  const port = createElement('small', `port ${service.port}`)

  article.append(status, heading, role, port)
  return article
}

function renderDashboard(root: HTMLElement, serviceList: readonly Service[]): void {
  const main = createElement('main')
  main.setAttribute('aria-labelledby', 'page-title')

  const eyebrow = createElement('p', 'AUTONOMOUS ENGINEERING INTELLIGENCE')
  eyebrow.className = 'eyebrow'

  const title = createElement('h1', 'Verify. Fix. Ship.')
  title.id = 'page-title'

  const lede = createElement(
    'p',
    'Veriforge coordinates evidence-based review, secure validation, and remediation.',
  )
  lede.className = 'lede'

  const section = createElement('section')
  section.className = 'grid'
  section.setAttribute('aria-label', 'Veriforge services')
  section.append(...serviceList.map(createServiceCard))

  main.append(eyebrow, title, lede, section)
  root.replaceChildren(main)
}

const root = document.querySelector<HTMLDivElement>('#app')
if (!root) throw new Error('Dashboard root element is missing')
renderDashboard(root, services)

const style = document.createElement('style')
style.textContent = `
  :root { font-family: Inter, system-ui, sans-serif; color: #e8edf5; background: #0a0e17; }
  body { margin: 0; min-width: 320px; } main { max-width: 960px; margin: 0 auto; padding: 12vh 6vw; }
  .eyebrow { color: #7dd3fc; letter-spacing: .16em; font-size: .75rem; font-weight: 700; }
  h1 { font-size: clamp(3rem, 9vw, 7rem); line-height: .95; margin: 1rem 0; max-width: 800px; }
  .lede { color: #9aa8bc; font-size: 1.2rem; max-width: 560px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 1rem; margin-top: 4rem; }
  .service-card { border: 1px solid #233149; border-radius: 14px; padding: 1.25rem; background: #101827; }
  .service-card h2 { font-size: 1rem; margin: 1rem 0 .4rem; }
  .service-card p, small { color: #9aa8bc; }
  .dot { display: block; width: 10px; height: 10px; border-radius: 50%; background: #34d399; box-shadow: 0 0 16px #34d399; }
`
document.head.appendChild(style)
