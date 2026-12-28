// What the apply bar says and offers, as one string: a new string starts the
// pause of pressGuard. Only what changes the meaning or the place of a button
// belongs here.
//
// The link going and coming back is not in it, nor a confirmation that did not
// arrive: the words change, the buttons are the same two in the same place. A
// pause there took the last seconds of the countdown away from the person
// whose link had just come back, and the change was rolled back under their
// finger.

export interface BarView {
  visible: boolean
  /** The draft on offer, its version included: "Apply" sends the version that
   * has been on screen for a while. */
  draft: { version: string; failed: boolean; changed: boolean } | null
  applying: boolean
  phase: string
  id: string
  expired: boolean
}

export function barStage(v: BarView): string {
  if (!v.visible) return ''
  if (v.draft) {
    const d = v.draft
    return `draft ${d.version} ${d.failed ? 'failed' : d.changed ? 'changed' : 'ready'}`
  }
  if (v.applying) return 'applying'
  return `${v.phase} ${v.id} ${v.expired ? 'expired' : 'ask'}`
}
