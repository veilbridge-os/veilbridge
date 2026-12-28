// Where a refusal of the device is shown (#28). The device names the field;
// a dialog shows only some of them. A refusal about a field that is not on
// screen must not vanish: the window stayed open and said nothing.

/** The field to show it at, out of those on screen now; or null: it belongs
 * in the window's own message. `key` is the field the device named. */
export function placeRefusal<F extends string>(
  fields: Record<string, string>,
  known: readonly F[],
  shown: readonly F[],
): { key: F; at: F | null; said: string } | null {
  const named = known.filter((f) => fields[f])
  const at = named.find((f) => shown.includes(f)) ?? null
  // The entry itself outranks a field somebody has folded away: with the
  // entry gone there is nothing left to correct.
  const key = at ?? named.find((f) => f === 'id') ?? named[0]
  return key ? { key, at, said: fields[key] ?? '' } : null
}
