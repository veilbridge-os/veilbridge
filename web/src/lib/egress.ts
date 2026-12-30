// What the dashboard may say about the tunnel and about the traffic of the
// devices (#65), decided from what the router reports and nothing else.
//
// It lives apart from the screen because the answers combine: a server that
// went silent changes what the rules mean, and a refusal changes what an open
// network means. Each combination is a row in scripts/egress.test.mjs. The
// functions return message keys, never text.
import type { NodeStatus, NodeWithStatus, RuleStatus, RulesStatus, SystemInfo } from '@/api/client'

export type TunnelState =
  | 'loading'
  | 'unread' // running, statistics unavailable
  | 'unknown' // the list of nodes could not be read
  | 'none' // no nodes
  | 'off' // nodes, none chosen
  | 'down' // chosen and not running, or it is not known which
  | 'checking' // running, the first answer about the exit is on its way
  | 'nets' // running, leads to private networks only: no exit to measure
  | 'silent' // running, the server stopped answering
  | 'blind' // running, the exit could not be measured
  | 'past' // the exit is the direct address
  | 'up'

export interface Said {
  type: 'success' | 'info' | 'warning' | 'error'
  key: string
  params?: Record<string, string | number>
  /** The number the message's plural form depends on. */
  count?: number
  /** The router's own words, shown beside ours. */
  tech?: string
  /** The networks of the connection itself, worth a sentence of their own. */
  also?: string
}

/** WireGuard drops its keys after three minutes without an answer: the same
 * limit as on the rules screen. */
export const SILENT_AFTER_SEC = 180

const WHOLE_V4 = '0.0.0.0/0'
const WHOLE_V6 = '::/0'

/** The part of the IPv4 internet the networks cover, 0 to 1. A provider's
 * "everything except the home networks" comes as a dozen networks with no
 * 0.0.0.0/0 among them. One inside another is counted once. */
function coverage(networks: string[]): number {
  const nets = networks
    .filter((x) => !x.includes(':'))
    .map((x) => {
      const [addr = '', bits = '32'] = x.split('/')
      const base = addr.split('.').reduce((sum, part) => sum * 256 + Number(part), 0)
      return { base, size: 2 ** (32 - Number(bits)) }
    })
    .sort((a, b) => a.base - b.base || b.size - a.size)
  let sum = 0
  let end = 0
  for (const n of nets) {
    if (n.base < end) continue
    sum += n.size
    end = n.base + n.size
  }
  return sum / 2 ** 32
}
const leadsToInternet = (networks: string[]) =>
  networks.includes(WHOLE_V6) || coverage(networks) > 0.5

/** The engine could not say when the server last answered. -1 alone means
 * "never"; with an error beside it, it means "not read". */
export const statusUnread = (s?: NodeStatus) => !!s && s.handshakeAgeSec < 0 && !!s.lastError

export function tunnelState(i: {
  nodes: NodeWithStatus[] | null
  nodesFailed: boolean
  rules: RulesStatus | null
  rulesLoaded: boolean
  tunnelUp?: boolean
  egressCheck?: SystemInfo['egressCheck']
}): TunnelState {
  if (!i.nodes) return i.nodesFailed ? 'unknown' : 'loading'
  if (!i.nodes.length) return 'none'
  const status = i.nodes.find((x) => x.status?.active)?.status
  if (!status) {
    if (!i.rulesLoaded) return 'loading'
    return i.rules?.connection.state === 'none' ? 'off' : 'down'
  }
  if (statusUnread(status)) return 'unread'
  if (i.tunnelUp) return 'up'
  // The router reports the direct address both for "past the tunnel" and for
  // "nothing came back": only egressCheck tells them apart.
  if (i.egressCheck === 'measured') return 'past'
  // Which networks the connection leads to comes with the rules.
  if (!i.rulesLoaded) return 'loading'
  // Nobody sends anything to such a connection until a device does, and
  // WireGuard says nothing while idle: an old handshake is no fault here.
  if (leadsOnlyToPrivate(i.rules)) return 'nets'
  // Nobody answers without the tunnel either: the server was hardly asked.
  if (i.egressCheck === 'offline') return 'blind'
  // No outcome yet; an unknown one is not taken for a failure either.
  if (i.egressCheck !== 'failed') return 'checking'
  // "The server does not answer" needs a connection that was asked: one that
  // leads to the internet. Where it leads may be unknown.
  if (!leadsToInternet(i.rules?.connection.networks ?? [])) return 'blind'
  const age = status.handshakeAgeSec
  return age < 0 || age > SILENT_AFTER_SEC ? 'silent' : 'blind'
}

/** The networks a connection leads to, without "everything". */
const ownNetworks = (st: RulesStatus | null) =>
  (st?.connection.networks ?? []).filter((x) => x !== WHOLE_V4 && x !== WHOLE_V6)

/** 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 169.254.0.0/16;
 * in IPv6 fc00::/7 and fe80::/10: addresses the internet does not route. */
function isPrivate(network: string): boolean {
  const [addr = '', bitsText = ''] = network.split('/')
  if (addr.includes(':')) return /^f([cd]|e[89ab])/i.test(addr) && Number(bitsText) >= 7
  const [a = 0, b = 0] = addr.split('.').map(Number)
  const bits = Number(bitsText || 32)
  return (
    (a === 10 && bits >= 8) ||
    (a === 172 && b >= 16 && b < 32 && bits >= 12) ||
    (a === 192 && b === 168 && bits >= 16) ||
    (a === 100 && b >= 64 && b < 128 && bits >= 10) ||
    (a === 169 && b === 254 && bits >= 16)
  )
}

/** A connection to private networks only, such as a workplace's: it has no
 * exit to the internet to measure. A list of public ones is another matter:
 * the sites that tell an address may or may not be among them. */
export function leadsOnlyToPrivate(st: RulesStatus | null): boolean {
  const all = st?.connection.networks ?? []
  return all.length > 0 && all.every(isPrivate)
}

/** The sentence under the address: the proof, or why there is none. */
export function exitSaid(
  tunnel: TunnelState,
  status: NodeStatus | undefined,
  directKnown: boolean,
  check?: SystemInfo['egressCheck'],
): Said | null {
  switch (tunnel) {
    case 'up':
      return directKnown
        ? { type: 'success', key: 'tiles.egressProof' }
        : { type: 'info', key: 'tiles.egressNoDirect' }
    case 'past':
      return { type: 'error', key: 'tiles.pastTunnelHint' }
    case 'silent':
      return {
        type: 'warning',
        key: (status?.handshakeAgeSec ?? -1) < 0 ? 'tiles.handshakeNever' : 'tiles.lastHandshake',
      }
    case 'nets':
      if (statusUnread(status))
        return { type: 'warning', key: 'tiles.statusUnread', tech: status?.lastError }
      return {
        type: 'info',
        key: (status?.handshakeAgeSec ?? -1) < 0 ? 'tiles.netsNever' : 'tiles.netsLast',
      }
    case 'blind':
      if (statusUnread(status))
        return { type: 'warning', key: 'tiles.statusUnread', tech: status?.lastError }
      if (check === 'offline') return { type: 'warning', key: 'tiles.noExitOffline' }
      return {
        type: 'warning',
        key: (status?.handshakeAgeSec ?? -1) < 0 ? 'tiles.noExitNever' : 'tiles.noExitHint',
      }
    default:
      return null
  }
}

/** The verdict of "Check the tunnel": what came of the question, in the light
 * of the tunnel it was asked about. The router says "tunnel" when the exit
 * differs, and "direct" for everything else. */
export function probeSaid(actualVia: string, asked: TunnelState): Said {
  if (actualVia === 'tunnel') return { type: 'success', key: 'tiles.probeViaTunnel' }
  switch (asked) {
    case 'none':
    case 'off':
    case 'down':
      return { type: 'info', key: 'tiles.probeNoTunnel' }
    case 'nets':
      return { type: 'info', key: 'tiles.probeNets' }
    case 'up':
    case 'past':
    case 'silent':
      return { type: 'error', key: 'tiles.probeNotViaTunnel' }
    default:
      // The sites may lie outside the connection's networks, or the state was
      // not known when asked: that there is no exit does not follow.
      return { type: 'warning', key: 'tiles.probeUnproven' }
  }
}

/** The rule's traffic goes where it asks, or misses it only by an exception
 * the person made: the same reading as on the rules screen. */
function works(r: RuleStatus): boolean {
  if (r.state === 'active') return true
  return (
    r.state === 'partly' &&
    !(r.paths ?? []).some((p) => p.via === 'blocked' || (p.via === 'direct' && !p.rule))
  )
}

export const offloadingError = (reason?: string) => reason === 'flow-offloading'

/** What happens to the traffic of the devices. A rule in the state "active" is
 * a route the kernel chose: the sentences say where the router sends the
 * traffic, and leave its arrival to the tunnel's own state. */
export function expectedV6(r: RuleStatus, row?: NodeWithStatus) {
  return (
    row?.status?.active &&
    row.status.ipv6Unavailable &&
    !row.status.lastError &&
    r.value.includes(':') &&
    r.target === 'tunnel' &&
    r.state === 'blocked' &&
    r.reason === 'outsideConnection' &&
    !!r.paths?.length &&
    r.paths.every((p) => p.via === 'blocked' && !p.rule)
  )
}

export function devicesSaid(
  st: RulesStatus | null,
  tunnel: TunnelState,
  row?: NodeWithStatus,
): Said {
  if (!st) return { type: 'warning', key: 'tiles.devicesUnknown' }
  if (st.protection) return { type: 'error', key: 'tiles.devicesProtected' }
  const all = (st.rules ?? []).filter((r) => r.kind === 'subnet')
  const through = all.filter((r) => r.target === 'tunnel')
  // The networks of the connection itself are open to the devices without any
  // rule: that is how a connection to a workplace is used.
  const own = st.connection.state === 'up' ? ownNetworks(st) : []
  const nets = own.length > 3 ? `${own.slice(0, 3).join(', ')}…` : own.join(', ')
  const uses = through.length > 0 || own.length > 0

  if (st.refusal && uses) return { type: 'error', key: 'tiles.devicesRefused', tech: st.refusal }
  if (st.error && uses) return { type: 'error', key: 'tiles.devicesBroken', tech: st.error }
  // A deleted rule is no longer listed and still acts until the next apply.
  const flow = offloadingError(st.applyError)
  if (!flow && (st.unapplied || st.applyError))
    return { type: 'warning', key: 'tiles.devicesUnapplied', tech: st.applyError }
  if (!uses && !flow) return { type: 'warning', key: 'tiles.devicesDirect' }

  const expected = row?.node.id === st.connection.nodeId ? row : undefined
  if (
    expected?.status?.ipv6Unavailable &&
    through.some(
      (r) => r.value.includes(':') && r.paths?.some((p) => !p.rule && p.via !== 'blocked'),
    )
  )
    return { type: 'error', key: 'pair.alarm' }
  const blocked = through.filter((r) => r.state === 'blocked' && !expectedV6(r, expected)).length
  if (blocked)
    return {
      type: 'error',
      key: 'tiles.devicesBlocked',
      params: { n: blocked },
      count: blocked,
    }
  if (tunnel === 'silent') return { type: 'error', key: 'tiles.devicesSilent' }
  if (
    through.some((r) => expectedV6(r, expected)) &&
    through.every((r) => expectedV6(r, expected) || works(r)) &&
    !flow &&
    !st.offloading
  )
    return { type: 'info', key: 'pair.v6', params: { name: expected?.node.name ?? '' } }
  const working = through.filter(works).length
  // A rule another one decides is no trouble; one the router cannot answer for,
  // or whose traffic leaks, is, whatever the wide rule beside it does.
  const broken = through.some((r) => r.state === 'refused' || (r.state === 'partly' && !works(r)))
  if (flow || st.offloading) {
    if (broken)
      return {
        type: 'warning',
        key: 'tiles.devicesPartly',
        params: { ok: working, total: through.length },
      }
    return { type: 'warning', key: 'routes.offloadTitle' }
  }
  const name = st.connection.name ?? ''
  // Networks that make up the internet between them are routed like any other
  // network of a connection: without a rule. Only 0.0.0.0/0 waits for one.
  if (coverage(own) > 0.5)
    return {
      type: tunnel === 'up' ? 'success' : 'info',
      key: 'tiles.devicesWide',
      params: { name },
    }
  if (!through.length) return { type: 'info', key: 'tiles.devicesOwnNets', params: { nets } }

  if (!broken && through.some((r) => r.value === WHOLE_V4 && works(r))) {
    const v6 = through.some((r) => r.value === WHOLE_V6 && works(r))
    const except = all.some(
      (r) => r.target === 'direct' && (r.state === 'active' || r.state === 'partly'),
    )
    return {
      type: tunnel === 'up' ? 'success' : 'info',
      key: v6
        ? except
          ? 'tiles.devicesAllBothExcept'
          : 'tiles.devicesAllBoth'
        : except
          ? 'tiles.devicesAllExcept'
          : 'tiles.devicesAll',
      params: { name },
    }
  }
  if (working === through.length)
    return {
      type: 'info',
      key: 'tiles.devicesSome',
      params: { n: working, name },
      count: working,
      also: nets || undefined,
    }
  return {
    type: 'warning',
    key: 'tiles.devicesPartly',
    params: { ok: working, total: through.length },
  }
}
