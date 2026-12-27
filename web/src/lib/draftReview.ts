import type { api, ConfigChange } from '@/api/client'

type StagedChanges = Awaited<ReturnType<typeof api.stagedChanges>>

export interface Review {
  rows: ConfigChange[]
  version: string
  reviewed: string | null
  saving?: boolean
  failed: boolean
  changed: boolean
  conflict?: boolean
}

export function emptyReview(): Review {
  return { rows: [], version: '', reviewed: '', failed: false, changed: false }
}

// The returned revision belongs to the rows on screen. Failed reads leave
// those rows visible but unusable, including against an older daemon.
export function updateReview(previous: Review, next?: StagedChanges): Review {
  if (!Array.isArray(next?.changes) || !validVersion(next.draft_version))
    return { ...previous, failed: true }
  // Empty reads hide the bar without forgetting the last accepted nonempty
  // revision. Never promote an unacknowledged replacement on a repeat read.
  const visible = next.changes.length > 0
  const reviewed = previous.reviewed === '' && visible ? next.draft_version : previous.reviewed
  const conflict = visible && !!previous.conflict
  return {
    rows: next.changes,
    saving: previous.saving,
    version: next.draft_version,
    reviewed,
    failed: false,
    changed: visible && (conflict || reviewed !== next.draft_version),
    conflict,
  }
}

export function acknowledge(review: Review, rendered?: string): Review {
  if (review.failed || !review.rows.length || rendered !== review.version) return review
  return { ...review, reviewed: rendered, changed: false, conflict: false }
}

export function reviewedVersion(review: Review, rendered?: string) {
  if (
    review.saving ||
    review.failed ||
    review.changed ||
    !review.rows.length ||
    rendered !== review.version ||
    rendered !== review.reviewed
  )
    return null
  return review.version || null
}

// A burst of refreshes in one turn costs one device read. A superseded
// caller (e.g. the uplink form after saving) waits for the winning result.
export function draftReader(
  read: () => Promise<StagedChanges>,
  accept: (next?: StagedChanges) => boolean,
) {
  let generation = 0
  let latest = Promise.resolve(false)
  return {
    refresh() {
      const mine = ++generation
      latest = Promise.resolve().then(async () => {
        if (mine !== generation) return latest
        const next = await read().catch(() => undefined)
        return mine === generation ? accept(next) : latest
      })
      return latest
    },
    invalidate() {
      generation++
      latest = Promise.resolve(false)
    },
  }
}

type Receipt = { previous_version?: string; saved_version?: string; previous_empty: boolean }

function validVersion(value: unknown): value is string {
  return typeof value === 'string' && /^[a-f0-9]{64}$/.test(value)
}

// Only opaque versions are retained. Empty reads never seed a chain. A
// simultaneous save may return before its predecessor, so keep unmatched
// links until the last outstanding response, never across sessions.
export function stageRecorder(review: { value: Review }) {
  let pending = 0
  let epoch = 0
  const links = new Map<string, string>()
  function reset() {
    epoch++
    pending = 0
    links.clear()
    review.value.saving = false
  }
  function remember(receipt?: Receipt) {
    const { previous_version: from, saved_version: to, previous_empty: empty } = receipt ?? {}
    let version = review.value.reviewed
    if (!validVersion(from) || !validVersion(to) || typeof empty !== 'boolean') {
      links.clear()
      version = null
    } else {
      if (empty) version = to
      else links.set(from, to)
      while (version) {
        const next = links.get(version)
        if (!next) break
        links.delete(version)
        version = next
      }
    }
    const current = review.value
    review.value = {
      ...current,
      reviewed: version,
      saving: pending > 1,
      changed:
        current.rows.length > 0 &&
        (!!current.conflict ||
          (current.version !== version &&
            (current.version !== from || current.changed || !version))),
    }
  }
  async function save<T extends Receipt>(send: () => Promise<T>) {
    const session = epoch
    pending++
    review.value.saving = true
    // A stream frame can win the race with the first save, even when the
    // reply is lost. Never auto-accept that frame as the initial page load.
    if (review.value.reviewed === '') review.value.reviewed = null
    let receipt: T | undefined
    try {
      receipt = await send()
      return receipt
    } finally {
      if (session === epoch) {
        remember(receipt)
        if (--pending === 0) links.clear()
      }
    }
  }
  return { save, reset }
}

export function rendered(event: MouseEvent) {
  return (event.currentTarget as HTMLElement).dataset.version
}
