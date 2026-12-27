// Only the opaque identifier of the last acknowledged rollback is persisted.
const key = 'veilbridge.dismissedRollback'

export function lastDismissed(): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

export function dismissRollback(id: string) {
  if (!id) return
  try {
    localStorage.setItem(key, id)
  } catch {
    // The current tab still remembers the click. A fresh tab errs on the
    // side of showing the result if storage was unavailable.
  }
}

export function showResult(phase: string, id: string | undefined, dismissed: string | null) {
  return phase === 'revert_failed' || (phase === 'reverted' && (id ?? '') !== dismissed)
}
