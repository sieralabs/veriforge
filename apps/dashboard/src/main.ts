const services = [
  ['Platform Go', 'orchestrator', '8080'],
  ['AI Python', 'analysis engine', '8090'],
  ['Security Rust', 'validation boundary', '8091'],
] as const

document.querySelector<HTMLDivElement>('#app')!.innerHTML = `
  <main>
    <p class="eyebrow">AUTONOMOUS ENGINEERING INTELLIGENCE</p>
    <h1>Verify. Fix. Ship.</h1>
    <p class="lede">Veriforge coordinates evidence-based review, secure validation, and remediation.</p>
    <section class="grid">
      ${services.map(([name, role, port]) => `<article><span class="dot"></span><h2>${name}</h2><p>${role}</p><small>port ${port}</small></article>`).join('')}
    </section>
  </main>
`

const style = document.createElement('style')
style.textContent = `
  :root { font-family: Inter, system-ui, sans-serif; color: #e8edf5; background: #0a0e17; }
  body { margin: 0; min-width: 320px; } main { max-width: 960px; margin: 0 auto; padding: 12vh 6vw; }
  .eyebrow { color: #7dd3fc; letter-spacing: .16em; font-size: .75rem; font-weight: 700; }
  h1 { font-size: clamp(3rem, 9vw, 7rem); line-height: .95; margin: 1rem 0; max-width: 800px; }
  .lede { color: #9aa8bc; font-size: 1.2rem; max-width: 560px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 1rem; margin-top: 4rem; }
  article { border: 1px solid #233149; border-radius: 14px; padding: 1.25rem; background: #101827; }
  article h2 { font-size: 1rem; margin: 1rem 0 .4rem; } article p, small { color: #9aa8bc; }
  .dot { display: block; width: 10px; height: 10px; border-radius: 50%; background: #34d399; box-shadow: 0 0 16px #34d399; }
`
document.head.appendChild(style)
