/** Lightweight accessible dark toast notification stack. */

export type ToastTone = 'neutral' | 'ok' | 'error'

let toastStack: HTMLElement | null = null

function ensureToastStack(): HTMLElement | null {
  if (typeof document === 'undefined' || !document.body) return null
  if (toastStack && toastStack.isConnected) return toastStack
  const stack = document.createElement('div')
  stack.className = 'vf-toast-stack'
  stack.setAttribute('aria-live', 'polite')
  stack.setAttribute('aria-atomic', 'false')
  document.body.append(stack)
  toastStack = stack
  return stack
}

export function showToast(message: string, tone: ToastTone = 'neutral', durationMs = 2600): void {
  const stack = ensureToastStack()
  if (!stack) return

  const item = document.createElement('div')
  item.className = `vf-toast vf-toast-${tone}`
  item.setAttribute('role', 'status')
  item.textContent = message
  stack.append(item)

  while (stack.children.length > 4) {
    stack.firstElementChild?.remove()
  }

  window.setTimeout(() => {
    item.remove()
  }, durationMs)
}
