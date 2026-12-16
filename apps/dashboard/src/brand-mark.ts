const SVG_NS = 'http://www.w3.org/2000/svg'

/** Obsidian + Forge Copper geometric brand mark shared by landing and app shell. */
export function createBrandMark(size = 24): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('width', String(size))
  svg.setAttribute('height', String(size))
  svg.setAttribute('fill', 'none')
  svg.setAttribute('aria-hidden', 'true')
  svg.classList.add('vf-brand-mark')

  const frame = document.createElementNS(SVG_NS, 'rect')
  frame.setAttribute('x', '1')
  frame.setAttribute('y', '1')
  frame.setAttribute('width', '22')
  frame.setAttribute('height', '22')
  frame.setAttribute('rx', '6')
  frame.setAttribute('fill', '#111114')
  frame.setAttribute('stroke', 'rgba(232, 139, 72, 0.42)')
  frame.setAttribute('stroke-width', '1.25')
  svg.append(frame)

  const forgeV = document.createElementNS(SVG_NS, 'path')
  forgeV.setAttribute('d', 'M6.8 8.2L12 16.4L17.2 8.2')
  forgeV.setAttribute('stroke', '#e88b48')
  forgeV.setAttribute('stroke-width', '2.1')
  forgeV.setAttribute('stroke-linecap', 'round')
  forgeV.setAttribute('stroke-linejoin', 'round')
  svg.append(forgeV)

  const anvilBar = document.createElementNS(SVG_NS, 'path')
  anvilBar.setAttribute('d', 'M9.6 8.2H14.4')
  anvilBar.setAttribute('stroke', '#f4f4f5')
  anvilBar.setAttribute('stroke-width', '1.6')
  anvilBar.setAttribute('stroke-linecap', 'round')
  svg.append(anvilBar)

  return svg
}
