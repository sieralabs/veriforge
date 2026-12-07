import { describe, expect, it } from 'vitest'
import { actionErrorMessage, restoreHorizontalScroll, retainActionError } from './ui-state'

describe('dashboard UI state regressions', () => {
  it('retains a failed action for its originating job without claiming it for another selection', () => {
    const errors = new Map<string, unknown>()
    const error = new Error('Cancellation failed')

    expect(retainActionError(errors, 'job-a', error, 'job-b')).toBe(false)
    expect(errors.get('job-a')).toBe(error)
    expect(actionErrorMessage(errors.get('job-a'))).toBe('Cancellation failed')
    expect(retainActionError(errors, 'job-a', error, 'job-a')).toBe(true)
  })

  it('restores the provenance scroller position after its DOM node is replaced', () => {
    const replacement = { scrollLeft: 0 }
    restoreHorizontalScroll(312, replacement)
    expect(replacement.scrollLeft).toBe(312)
    restoreHorizontalScroll(undefined, replacement)
    expect(replacement.scrollLeft).toBe(312)
  })
})
