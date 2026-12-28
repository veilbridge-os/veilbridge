// Where a list opened from the menu's foot or the header fits. The apply bar
// is never covered and covers everything itself, so the floor is its upper
// edge, not the window's: a list opened under it could not be used.

/** The arrow and a little air at the far end. */
const GAP = 20
/** Two rows: less than that is not a list. It scrolls either way. */
const LEAST = 96

export interface Room {
  placement: 'top' | 'bottom'
  maxHeight: number
}

export function menuRoom(
  trigger: { top: number; bottom: number },
  viewport: number,
  bar: number,
): Room {
  const above = trigger.top - GAP
  const below = viewport - bar - trigger.bottom - GAP
  return {
    placement: above > below ? 'top' : 'bottom',
    maxHeight: Math.max(LEAST, Math.floor(Math.max(above, below))),
  }
}
