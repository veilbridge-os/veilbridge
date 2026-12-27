import { ApiError, api, type PathProbe } from '@/api/client'

/** The router asks three sites for each of the two addresses, five seconds
 * for a site at most. A lost link gives no answer at all, and the button must
 * not spin for ever. */
const PROBE_LIMIT_MS = 60_000
class ProbeTimeout extends Error {}

export interface ProbeFailure {
  key: string
  /** The router's own words, shown beside ours. */
  tech?: string
}

/** Asks the router to check the path. `failure` is why the check did not run;
 * on 401 there is neither: the panel leaves for the login screen, which says
 * why. */
export async function askPath(
  target: string,
  expected: 'tunnel' | 'direct',
): Promise<{ answer?: PathProbe; failure?: ProbeFailure }> {
  let timer = 0
  try {
    const answer = await Promise.race([
      api.probe(target, expected),
      new Promise<never>((_, reject) => {
        timer = window.setTimeout(() => reject(new ProbeTimeout()), PROBE_LIMIT_MS)
      }),
    ])
    return { answer }
  } catch (e) {
    if (e instanceof ProbeTimeout) return { failure: { key: 'tiles.probeTimeout' } }
    if (!(e instanceof ApiError)) return { failure: { key: 'tiles.probeNoLink' } }
    if (e.status === 401) return {}
    return { failure: { key: 'tiles.probeServer', tech: e.message } }
  } finally {
    window.clearTimeout(timer)
  }
}
