import { describe, expect, it } from 'vitest'
import { actionErrorMessage, clearActionError, restoreHorizontalScroll, retainActionError } from './ui-state'

describe('dashboard UI state regressions', () => {
  it('retains a failed action for its originating job without claiming it for another selection', () => {
    const errors = new Map<string, unknown>()
    const error = new Error('Cancellation failed')

    expect(retainActionError(errors, 'job-a', error, 'job-b')).toBe(false)
    expect(errors.get('job-a')).toBe(error)
    expect(actionErrorMessage(errors.get('job-a'))).toBe('Cancellation failed')
    expect(retainActionError(errors, 'job-a', error, 'job-a')).toBe(true)
  })

  it('clears only the originating job error after a successful action', () => {
    const errors = new Map<string, unknown>([['job-a', new Error('stale')], ['job-b', new Error('keep')]])

    clearActionError(errors, 'job-a')

    expect(errors.has('job-a')).toBe(false)
    expect(errors.get('job-b')).toBeInstanceOf(Error)
  })

  it('restores the provenance scroller position after its DOM node is replaced', () => {
    const replacement = { scrollLeft: 0 }
    restoreHorizontalScroll(312, replacement)
    expect(replacement.scrollLeft).toBe(312)
    restoreHorizontalScroll(undefined, replacement)
    expect(replacement.scrollLeft).toBe(312)
  })
})
