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

type Outcome = { phase: string; snapshot_id?: string }

// A rollback while the PUT is in flight may belong to another tab.
// Only reads started after the reply was lost can clear the hint.
export function watchRollback(before: Outcome | null) {
  if (!before?.phase || (before.phase === 'reverted' && !before.snapshot_id)) return null
  const prior = before.phase === 'reverted' ? before.snapshot_id : undefined
  let lost = false
  let generation = 0
  return {
    lostReply() {
      lost = true
    },
    async check(read: () => Promise<Outcome>) {
      if (!lost) return false
      const mine = ++generation
      const state = await read().catch(() => null)
      return (
        mine === generation &&
        state?.phase === 'reverted' &&
        !!state.snapshot_id &&
        state.snapshot_id !== prior
      )
    },
  }
}
