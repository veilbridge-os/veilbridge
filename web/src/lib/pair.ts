import type { components } from '../api/schema'
import { SILENT_AFTER_SEC } from './egress.ts'
import { overlaps } from './network.ts'

type Pair = components['schemas']['Pair']
type Request = components['schemas']['PairRequest']

export function delivery(status: components['schemas']['NodeStatus'] | undefined, stale: boolean) {
  if (stale) return 'pair.stale'
  if (status?.lastError === 'server not responding') return 'pair.silent'
  const age = status?.handshakeAgeSec ?? -1
  if (
    status?.active &&
    status.dataConfirmed &&
    !status.lastError &&
    !status.dnsWarning &&
    age >= 0 &&
    age < SILENT_AFTER_SEC
  )
    return 'nodes.working'
  return 'pair.unverified'
}

function refusal(code: string, trial: boolean) {
  switch (code) {
    case 'wrong_token':
    case 'stale_version':
      return 'pair.changed'
    case 'candidate_unavailable':
    case 'selection_unchanged':
      return 'pair.failed'
    case 'pending_draft':
      return 'plan.resolve'
    case 'busy':
      return 'pair.busy'
    case 'busy_connecting':
      return 'plan.retryPair'
    case 'same_client_key':
      return 'nodes.conflict'
    case 'resource_conflict':
      return 'pair.occupied'
    case 'module_unavailable':
      return 'pair.module'
    case 'unsupported_rule':
      return 'pair.unsupported'
    case 'invalid_rule':
    case 'invalid_selection':
    case 'unknown_node':
    case 'already_selected':
    case 'missing_rule':
      return 'pair.review'
    default:
      return trial ? 'pair.rollback' : 'pair.unknown'
  }
}

// Keep trial authority in the initiating view, never in shared storage.
export class PairSession {
  state: Pair = {}
  token = ''
  message = ''
  pending = ''
  stale = true
  private revision = 0
  private get: () => Promise<Pair>
  private post: (req: Request) => Promise<Pair>

  constructor(get: () => Promise<Pair>, post: (req: Request) => Promise<Pair>) {
    this.get = get
    this.post = post
  }
  get selection() {
    const { activeNodeID, secondNodeID, rules, draft, action } = this.state
    return JSON.stringify([activeNodeID, secondNodeID, rules, draft, action === 'trial'])
  }
  async confirm(command: Omit<Request, 'version'>, selection: string) {
    if (this.pending) return
    this.pending = 'read'
    await this.read()
    this.pending = ''
    if (this.stale || selection !== this.selection) {
      this.message = 'pair.changed'
      return
    }
    await this.send(command)
    if (selection === this.selection && this.message === 'pair.changed')
      this.message = 'plan.retryPair'
  }
  badge(row: Row, stale = false) {
    if (this.stale || stale) return 'pair.stale'
    if (this.state.fault === 'routing fault') return 'pair.alarm'
    if (row.status?.lastError === 'server not responding') return 'pair.silent'
    if (this.state.secondNodeID && !this.state.live?.includes(row.node.id))
      return row.status?.restoring ? 'pair.retrying' : 'routes.stateBlocked'
    return delivery(row.status, false)
  }
  get clean() {
    return JSON.stringify(this.state.rules ?? []) === JSON.stringify(this.state.draft ?? [])
  }
  selected(nodes: components['schemas']['NodeWithStatus'][]) {
    const p = this.state
    const ids = p.secondNodeID
      ? [p.activeNodeID, p.secondNodeID].map((id, i) => (p.action === 'trial' && p.live?.[i]) || id)
      : [nodes.find((n) => n.status?.active || n.status?.restoring)?.node.id]
    return ids.flatMap((id) => nodes.filter((n) => n.node.id === id))
  }
  pins(id: string) {
    return [...(this.state.rules ?? []), ...(this.state.draft ?? [])].filter(
      (r) => r.exitNodeID === id,
    )
  }
  routes(id: string, index: number) {
    return (this.state.rules ?? []).filter(
      (r) => r.target === 'tunnel' && (r.exitNodeID ? r.exitNodeID === id : index === 0),
    )
  }
  exceptions(id: string, index: number) {
    return this.direct.filter((d) => this.routes(id, index).some((r) => overlaps(r.value, d.value)))
  }
  coverage(row: Row, i: number, all: string) {
    const rules = this.routes(row.node.id, i)
    const defaults = rules.filter((r) => this.defaults(r.value))
    const both = defaults.length === 2 && !row.status?.ipv6Unavailable
    const names = both
      ? [all]
      : defaults.map((r) => all + ', ' + (r.value.includes(':') ? 'IPv6' : 'IPv4'))
    return names.concat(rules.filter((r) => !this.defaults(r.value)).map((r) => r.value)).join(', ')
  }
  directLabel(v6: boolean) {
    return this.state.rules?.some((r) => r.target === 'tunnel' && r.value.includes(':') === v6)
      ? 'plan.restDirect'
      : 'plan.defaultDirect'
  }
  fallback(v6: boolean) {
    return !this.state.rules?.some(
      (r) => r.target === 'tunnel' && r.value === (v6 ? '::/0' : '0.0.0.0/0'),
    )
  }
  defaults(value: string) {
    return value === '0.0.0.0/0' || value === '::/0'
  }
  get direct() {
    return this.state.rules?.filter((r) => r.target === 'direct') ?? []
  }

  async read() {
    const rev = ++this.revision
    try {
      const next = await this.get()
      if (rev !== this.revision) return
      if (next.action !== 'trial') {
        this.token = ''
        if (this.message === 'pair.rollback') this.message = 'pair.changed'
      }
      if (this.message === 'pair.switching' && (next.action !== 'connecting' || next.fault))
        this.message = ''
      this.state = next
      this.stale = false
    } catch {
      if (rev === this.revision) this.stale = true
    }
  }

  async send(command: Omit<Request, 'version'>, version = this.state.version) {
    if (this.pending) return
    if (!version || this.stale || version !== this.state.version) {
      this.message = 'pair.changed'
      await this.read()
      return
    }
    this.revision++
    this.message = ''
    this.pending = command.target || command.action
    let failure = ''
    try {
      const reply = await this.post({ ...command, version })
      if (reply.token) this.token = reply.token
      if (reply.action === 'switching') this.message = 'pair.switching'
    } catch (error) {
      failure = error instanceof Error ? error.message.split(':')[0] || 'lost' : 'lost'
      if (failure === 'cannot resolve Endpoint')
        this.message = String(error).endsWith(': selection_unchanged') ? 'pair.dnsSame' : 'pair.dns'
      if (failure === 'wrong_token') this.token = ''
    }
    await this.read()
    if (this.stale) this.message = 'pair.unknown'
    else if (failure) this.message ||= refusal(failure, this.state.action === 'trial')
    this.pending = ''
  }
}

type Probe = components['schemas']['RouteProbe']
type Row = components['schemas']['NodeWithStatus']

export function familyVerdict(
  row: Row | undefined,
  rule: components['schemas']['RouteRule'],
  probe?: Probe,
) {
  if (
    !row?.status?.active ||
    !row.status.ipv6Unavailable ||
    row.status.lastError ||
    !rule.value.includes(':') ||
    rule.target !== 'tunnel'
  )
    return
  if ((rule.exitNodeID && rule.exitNodeID !== row.node.id) || !probe || probe.rule?.id !== rule.id)
    return 'unknown'
  return probe.via === 'blocked' && !probe.noRoute ? 'closed' : 'alarm'
}
