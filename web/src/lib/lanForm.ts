// What the two forms of the local network screen hold. They show the draft
// when there is one: an empty or an old value in a form is a value somebody
// will save. The rule is one: a form nobody has touched follows the device, a
// form somebody is typing in is left alone.
import type { ConfigChange, LANStatus } from '@/api/client'

export interface HandoutForm {
  enabled: boolean
  first: string
  last: string
  /** 0 = the device named no time (it has none, or it is endless), and saving
   * leaves it alone. */
  leaseSeconds: number
}

export interface AddressForm {
  address: string
  netmask: string
}

const DEFAULT_LEASE = 43200

/** The device answers about the handout with the draft already counted in. */
export function handoutOf(h: LANStatus['handout']): HandoutForm {
  return {
    enabled: h.enabled,
    first: h.first ?? '',
    last: h.last ?? '',
    // Switched off, the device does not say the time it keeps.
    leaseSeconds: h.enabled ? (h.leaseSeconds ?? 0) : DEFAULT_LEASE,
  }
}

/** Its own address it answers as it is on the wire now, so the draft's comes
 * from the list of changes. */
export function addressOf(now: AddressForm, draft: readonly ConfigChange[]): AddressForm {
  const to = (key: string) => draft.find((c) => c.labelKey === key)?.to
  return {
    address: to('network.lan.ipaddr') || now.address,
    netmask: to('network.lan.netmask') || now.netmask,
  }
}

export function sameForm<T extends object>(a: T, b: T): boolean {
  return (Object.keys(a) as (keyof T)[]).every((k) => a[k] === b[k])
}

/** follow gives the form after a new reading. `filled` is what was put there
 * last: the form differs from it only by somebody's hand. */
export function follow<T extends object>(form: T, filled: T, next: T): { form: T; filled: T } {
  if (sameForm(form, filled)) return { form: { ...next }, filled: next }
  // The device now holds just what was typed: it was saved.
  if (sameForm(form, next)) return { form, filled: next }
  return { form, filled }
}
