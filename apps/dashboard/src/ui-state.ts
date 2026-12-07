export function retainActionError(errors: Map<string, unknown>, jobId: string, error: unknown, selectedId: string | undefined): boolean {
  errors.set(jobId, error)
  return selectedId === jobId
}

export function clearActionError(errors: Map<string, unknown>, jobId: string): void {
  errors.delete(jobId)
}

export function actionErrorMessage(error: unknown): string {
  return error instanceof Error && error.message ? error.message : 'The action could not be completed.'
}

export function restoreHorizontalScroll(previous: number | undefined, target: { scrollLeft: number } | undefined): void {
  if (previous !== undefined && target) target.scrollLeft = previous
}
