// The life of the internet screen's form: reading, typing, saving, dropping a
// draft, the end of a transaction. Everything that may alter the form goes
// through `reduce`, one event at a time, and every event has its rows in
// scripts/uplinkForm.test.mjs.
//
// Two rules hold for all of them, field by field. What a person has typed and
// not saved is replaced only by that person's own Cancel. What was not touched
// follows the router: otherwise a form left open would bring back a value that
// was changed since, by another tab or by a rollback.
import type { WANSettings } from '@/api/client'
import { deviceForm, type Field, sameField, shownFields, type UplinkForm } from './uplink.ts'

export interface FormState {
  /** `missing`: the router has no settings to change. */
  status: 'loading' | 'ok' | 'missing' | 'failed'
  /** The last reading failed: the form may show what is no longer so. */
  outdated: boolean
  settings: WANSettings | null
  /** What the router has. A field that differs from it was changed by hand. */
  base: UplinkForm
  form: UplinkForm
  /** Changed by hand, and then on the router as well: said beside the field. */
  moved: Field[]
  note: '' | 'wan.saved' | 'wan.nothingChanged'
}

export type FormEvent =
  | { type: 'read'; answer: WANSettings | null }
  | { type: 'readFailed' }
  /** `draft`: the router holds a draft of this connection after it. */
  | { type: 'saved'; fields: Field[]; draft: boolean }
  /** The Cancel button. `draft`: a draft was dropped on the router as well. */
  | { type: 'canceled'; draft: boolean }
  /** What the note says is over: the draft was applied, or dropped elsewhere. */
  | { type: 'draftOver' }

export function initialState(): FormState {
  return {
    status: 'loading',
    outdated: false,
    settings: null,
    base: deviceForm(null),
    form: deviceForm(null),
    moved: [],
    note: '',
  }
}

const copy = (f: UplinkForm): UplinkForm => ({ ...f, dns: [...f.dns] })

/** Every field counts, the ones the chosen type hides included: a login typed
 * before a look at another type is still somebody's work. */
export const changedFields = (s: FormState): Field[] =>
  (Object.keys(s.form) as Field[]).filter((f) => !sameField(s.form, s.base, f))

export const isTyped = (s: FormState): boolean => changedFields(s).length > 0

/** What Save sends. */
export function toSend(s: FormState): Field[] {
  const shown = shownFields(s.form)
  return changedFields(s).filter((f) => shown.includes(f))
}

/** `to` with the fields named taken from `from`. */
function withFields(to: UplinkForm, from: UplinkForm, fields: readonly Field[]): UplinkForm {
  const taken = Object.fromEntries(fields.map((f) => [f, from[f]]))
  return copy({ ...to, ...taken })
}

/** The connection to read the settings of. It stays the same while there is
 * work in the form: the uplink may become another one meanwhile, and what was
 * entered for the first must not be saved to the second. Empty: the uplink. */
export function heldInterface(s: FormState, drafted: boolean): string {
  return isTyped(s) || drafted ? (s.settings?.interface ?? '') : ''
}

/** The type is told of even when it was not touched: following the router, it
 * hides what was typed for the old one. */
function movedFields(s: FormState, form: UplinkForm, base: UplinkForm, typed: Field[]): Field[] {
  const still = typed.filter((f) => !sameField(form, base, f))
  const watched: Field[] = still.length && !still.includes('proto') ? ['proto', ...still] : still
  return watched.filter((f) => s.moved.includes(f) || !sameField(base, s.base, f))
}

export function reduce(s: FormState, e: FormEvent): FormState {
  switch (e.type) {
    case 'read': {
      const typed = changedFields(s)
      const other = s.settings !== null && e.answer?.interface !== s.settings.interface
      // Asked before the person began: the answer is about another connection.
      if (other && typed.length) return { ...s, outdated: false }
      const base = deviceForm(e.answer)
      const form = withFields(base, s.form, typed)
      return {
        ...s,
        status: e.answer ? 'ok' : 'missing',
        outdated: false,
        settings: e.answer,
        base,
        form,
        moved: movedFields(s, form, base, typed),
      }
    }
    case 'readFailed':
      return s.status === 'ok' ? { ...s, outdated: true } : { ...s, status: 'failed' }
    case 'saved': {
      // The device does not hand the password back, so it leaves the form too.
      // What was sent is not typed any more: the next reading is followed.
      const form = e.fields.includes('password') ? { ...copy(s.form), password: '' } : s.form
      return {
        ...s,
        form,
        base: withFields(s.base, form, e.fields),
        moved: s.moved.filter((f) => !e.fields.includes(f)),
        note: e.draft ? 'wan.saved' : 'wan.nothingChanged',
      }
    }
    case 'canceled':
      // With a draft dropped the settings are to be read anew; until then the
      // form counts as untouched, so that the reading is followed.
      return e.draft
        ? { ...s, base: copy(s.form), moved: [], note: '' }
        : { ...s, form: copy(s.base), moved: [], note: '' }
    case 'draftOver':
      return { ...s, note: '' }
  }
}
