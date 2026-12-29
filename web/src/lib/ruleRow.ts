// The words of a rule that is saved and not in place (state "applying").
//
// The router explains it in one string, and that string is sometimes a word
// for the panel ("flow-offloading") rather than for a person. It lives apart
// from the screen so that every reason is a row in scripts/ruleRow.test.mjs.
// The function returns message keys, never text.

/** Reasons the panel says in its own words, in a banner above the list. */
const SERVICE_WORDS = ['flow-offloading', 'routing-protection-active']

export interface WaitingRow {
  word: string
  why: string
  /** The router's own words, shown small under ours. */
  tech: string
  /** Whether the row itself offers to apply again. */
  apply: boolean
}

/** `shown` is the error the banner above the list already carries. */
export function waitingRow(reason: string, protection: boolean, shown: string): WaitingRow {
  // Closed access: there is no set on the router at all, not even an earlier
  // one, and the one way out is the button of the banner.
  if (protection) {
    return {
      word: 'routes.stateInactive',
      why: 'routes.whyProtection',
      tech: '',
      apply: false,
    }
  }
  return {
    word: 'routes.stateUnapplied',
    why: reason ? 'routes.whyUnappliedFailed' : 'routes.whyUnapplied',
    tech: reason === shown || SERVICE_WORDS.includes(reason) ? '' : reason,
    apply: true,
  }
}

// The server masks subnet addresses. Any valid /0 is a default for its family.
export function defaultPair(rules: { id: string; kind: string; target: string; value: string }[]) {
  const defaults = rules.filter((r) => r.kind === 'subnet' && /\/0+$/.test(r.value.trim()))
  const [a, b] = defaults
  if (!a || !b || defaults.length !== 2 || a.target !== 'tunnel' || b.target !== 'tunnel') return []
  return a.value.includes(':') !== b.value.includes(':') ? [a.id, b.id] : []
}
