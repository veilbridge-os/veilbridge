// When the apply bar takes a press. Its buttons change places with its state:
// on a phone "Yes, still connected" comes up exactly where "Apply" was, and
// the second half of a double tap used to confirm a change nobody had looked
// at, taking the automatic rollback away with it.
//
// The rule is about the bar, not about one button: after any change of what
// it says, it takes nothing for a second; a refused press starts the second
// again, so that impatient tapping gets nowhere until it stops; and a press
// counts only if it was begun on the state it ends on.

/** Long enough for a double tap and for a glance at what has changed. */
export const SETTLE_MS = 1000

export function pressGuard(now: () => number) {
  let state = ''
  // Nobody has seen this state yet: it settles from the moment it is shown.
  let since = Number.POSITIVE_INFINITY
  let begun: { state: string; ok: boolean } | null = null

  const ready = () => now() - since >= SETTLE_MS

  return {
    ready,
    /** What the bar says and offers, as one string. */
    change(next: string) {
      if (next === state) return false
      state = next
      since = Number.POSITIVE_INFINITY
      return true
    },
    shown() {
      since = now()
    },
    /** A finger, a mouse button or a key went down. */
    press() {
      begun = { state, ok: ready() }
    },
    /** The key is still down. Enter clicks again on every repeat, and none of
     * those is a decision; Space clicks once, on release, and the press that
     * began it decides. */
    repeat(clicksEachTime: boolean) {
      if (clicksEachTime || !begun) begun = { state, ok: false }
    },
    /** The press ended and no click came of it. */
    forget() {
      begun = null
    },
    /** Whether this click counts. A click with no press before it comes from
     * an assistive program: it is judged by the moment alone. */
    click() {
      const press = begun
      begun = null
      if (ready() && (!press || (press.ok && press.state === state))) return true
      // Not for a state nobody has been shown: that one still waits for it.
      if (Number.isFinite(since)) since = now()
      return false
    },
  }
}
