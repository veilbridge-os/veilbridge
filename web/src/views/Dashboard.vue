<script setup lang="ts">
// Dashboard (M2.4), built to the Dash-* artboards.
//
// The rule the whole screen obeys: never assert without showing the proof
// (D-5, NFR-5). "Traffic goes through the tunnel" is only ever printed next to
// the two addresses that differ, or to the note that there is only one, and a
// tile with nothing to fill it is not drawn at all — the unfillable ones are
// listed in one honest block instead.
import { computed, onMounted, onUnmounted, ref, shallowReactive } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import {
  ApiError,
  api,
  type DeviceList,
  type NodeWithStatus,
  type PathProbe,
  type RulesStatus,
  type WANStatus,
} from '@/api/client'
import VbIcon from '@/components/VbIcon.vue'
import { useBytes } from '@/lib/bytes'
import { useDuration } from '@/lib/duration'
import {
  devicesSaid,
  exitSaid,
  probeSaid,
  type Said,
  statusUnread,
  type TunnelState,
  tunnelState,
} from '@/lib/egress'
import { delivery, familyVerdict, PairSession } from '@/lib/pair'
import { askPath } from '@/lib/probe'
import { useLive } from '@/stores/live'

const { t, n, locale } = useI18n()
const router = useRouter()
const { system, samples, stale, capability } = useLive()
// Durations are formatted in one place for the whole panel: the internet
// screen shows "how long has this been up" as well, and a second copy of the
// pluralisation rules would drift where nobody reads.
const { fmtAgo, fmtDuration } = useDuration()
const { fmtTraffic, fmtPair } = useBytes()

const wan = ref<WANStatus | null>(null)
/** "missing" is the router's own answer; a request that failed says nothing
 * about the uplink. */
const wanState = ref<'loading' | 'ok' | 'missing' | 'failed'>('loading')
const nodes = ref<NodeWithStatus[] | null>(null)
const nodesFailed = ref(false)
const probe = ref<PathProbe | null>(null)
/** What was asked about: without a tunnel, or with one that has no exit, a
 * direct answer is no fault. */
const probedTunnel = ref<TunnelState>('loading')
const probedAt = ref('')
const probing = ref(false)
/** Why the check did not run: a failed request must not look like one that
 * was never made (#66). */
const probeError = ref<{ text: string; tech?: string } | null>(null)
const rules = ref<RulesStatus | null>(null)
const rulesLoaded = ref(false)

// The uplink and the node list are not in the live stream: they change when a
// person changes them, not three times a minute. Polling them slowly costs
// far less than pushing them, and nothing here goes off-device (see
// core.Vitals for why that distinction matters).
const SLOW_POLL_MS = 15_000
let poll = 0

/** Each answer lands on its own: a slow one must not hold the others back. */
async function loadWan() {
  try {
    // null is the router's answer "no uplink"; see api.wan.
    wan.value = await api.wan()
    wanState.value = wan.value ? 'ok' : 'missing'
  } catch {
    // The last known uplink stays; "there is none" is not kept without an answer.
    if (wanState.value !== 'ok') wanState.value = 'failed'
  }
}
const pair = shallowReactive(new PairSession(api.pair, api.command))
const dual = computed(() => !!pair.state.secondNodeID)
const exits = computed(() => pair.selected(nodes.value ?? []))
const stalePair = computed(() => pair.stale || stale.value || nodesFailed.value)
const family = ref<Record<string, string>>({})
let generation = 0
async function loadNodes() {
  const request = ++generation
  try {
    const [rows] = await Promise.all([api.listNodes(), pair.read()])
    if (request !== generation) return
    nodes.value = rows
    family.value = {}
    nodesFailed.value = false
    if (dual.value && !pair.stale && pair.state.action !== 'trial') {
      for (const [i, row] of exits.value.entries()) {
        if (!row.status?.ipv6Unavailable || !pair.state.live?.includes(row.node.id)) continue
        const rule = pair.routes(row.node.id, i).find((r) => r.value.includes(':'))
        if (!rule) continue
        const cmd = {
          action: 'probe' as const,
          target: rule.value === '::/0' ? '2001:db8::1' : (rule.value.split('/')[0] ?? ''),
          version: pair.state.version ?? '',
        }
        const result = await api.command(cmd).catch(() => null)
        if (request !== generation) return
        family.value[row.node.id] = familyVerdict(row, rule, result?.probe) ?? 'unknown'
      }
    }
  } catch (e) {
    if (request !== generation) return
    nodesFailed.value = true
    // The router answered and could not tell: the old list, with its "5
    // seconds ago", is no longer known. With no link the banner says it.
    if (e instanceof ApiError) nodes.value = null
  }
}
async function loadRules() {
  try {
    rules.value = await api.routesStatus()
  } catch {
    // An old answer about the rules is a claim about traffic: drop it.
    rules.value = null
  } finally {
    rulesLoaded.value = true
  }
}
async function loadDevices() {
  try {
    devices.value = await api.devices()
  } catch {
    // The top list keeps its last reading.
  }
}
function loadSlow() {
  void loadWan()
  void loadNodes()
  void loadRules()
  void loadDevices()
}

// "Who uses the most" (#56, D-92): the same counters as the devices screen,
// so the two can never disagree. No counters, no tile.
const devices = ref<DeviceList | null>(null)
const top = computed(() => {
  if (!devices.value?.traffic) return []
  return [...(devices.value.devices ?? [])]
    .map((d) => ({ d, total: (d.rxBytes ?? 0) + (d.txBytes ?? 0) }))
    .filter((x) => x.total > 0)
    .sort((a, b) => b.total - a.total)
    .slice(0, 5)
})
const topMax = computed(() => top.value[0]?.total || 1)

onMounted(() => {
  loadSlow()
  poll = window.setInterval(loadSlow, SLOW_POLL_MS)
})
onUnmounted(() => window.clearInterval(poll))

const activeNode = computed(() =>
  nodes.value?.find((x) => x.status?.active && !statusUnread(x.status)),
)
const loading = computed(() => system.value === null)

const activeStatus = computed(() => activeNode.value?.status)
const handshakeAge = computed(() => activeStatus.value?.handshakeAgeSec ?? -1)

/** What may be said is decided in lib/egress.ts, where every combination has
 * a test; this screen only words it. */
const tunnel = computed(() =>
  tunnelState({
    nodes: nodes.value,
    nodesFailed: nodesFailed.value,
    rules: rules.value,
    rulesLoaded: rulesLoaded.value,
    tunnelUp: system.value?.tunnelUp,
    egressCheck: system.value?.egressCheck,
  }),
)
const exit = computed(() =>
  tunnel.value === 'up' && delivery(activeStatus.value, stalePair.value) !== 'nodes.working'
    ? ({ type: 'info', key: 'pair.unverified' } as Said)
    : exitSaid(tunnel.value, activeStatus.value, !!system.value?.wanIP, system.value?.egressCheck),
)
/** Without nodes the first thing to do is to add one: the rules are mentioned
 * only when there are some. */
const protection = computed(() => !!rules.value?.protection)
const traffic = computed(() => {
  if (!rulesLoaded.value || (!protection.value && tunnel.value === 'loading')) return null
  const said = devicesSaid(
    rules.value,
    tunnel.value,
    stalePair.value ? undefined : activeNode.value,
  )
  return tunnel.value === 'none' && said.key === 'tiles.devicesDirect' ? null : said
})
/** Said once: the sentence above the footer may be about it already. */
function badge(row: NodeWithStatus) {
  const current = pair.badge(row, stalePair.value)
  if (current === 'pair.stale') return current
  if (family.value[row.node.id] === 'alarm') return 'pair.alarm'
  if (family.value[row.node.id] === 'unknown') return 'pair.unverified'
  return current
}
const showHandshake = computed(
  () => ['up', 'past', 'checking'].includes(tunnel.value) && !statusUnread(activeStatus.value),
)
/** Shown in place of the address when there is none to show. */
const exitWord = computed(() => {
  switch (tunnel.value) {
    case 'silent':
      return t('tiles.noAnswer')
    case 'blind':
      return t('tiles.noExit')
    case 'nets':
      return t('tiles.netsTitle')
    case 'checking':
      return t('tiles.exitChecking')
    default:
      return ''
  }
})
function rowHandshake(row: NodeWithStatus): string {
  const st = row.status
  if (!st?.active) return ''
  if (statusUnread(st)) return t('tiles.statusUnreadShort')
  return st.handshakeAgeSec < 0
    ? t('tiles.handshakeNever')
    : t('tiles.handshakeAgo', { ago: fmtAgo(st.handshakeAgeSec) })
}
const probeVerdict = computed(() => probeSaid(probe.value?.actualVia ?? '', probedTunnel.value))
function words(s: Said): string {
  return s.count === undefined ? t(s.key, s.params ?? {}) : t(s.key, s.params ?? {}, s.count)
}

/** A state with nothing to measure: a title, a sentence and a way on. */
const emptyTile = computed(() => {
  switch (tunnel.value) {
    case 'none':
      return { title: t('tiles.noNodes'), text: t('tiles.noNodesHint'), action: t('tiles.addNode') }
    case 'off':
      return { title: t('tiles.offTitle'), text: t('tiles.offHint'), action: t('tiles.openNodes') }
    case 'down': {
      const name = rules.value?.connection.name
      return {
        title: t('tiles.downTitle'),
        text: name ? t('tiles.downHint', { node: name }) : t('tiles.downHintNoName'),
        tech: rules.value?.connection.detail,
        action: t('tiles.openNodes'),
      }
    }
    case 'unread':
      return {
        title: t('nodes.statsError'),
        text: t('nodes.retryStats'),
        action: t('tiles.openNodes'),
      }
    case 'unknown':
      return { title: t('tiles.nodesUnknown'), text: '', action: t('tiles.openNodes') }
    default:
      return null
  }
})

interface Mark {
  type: 'success' | 'danger' | 'warning' | 'info'
  icon: string
  word: string
}
const tunnelMark = computed<Mark | null>(() => {
  // With no link nothing is known about now, and the banner above says so.
  if (stalePair.value || dual.value) return null
  if (traffic.value?.type === 'error') return null
  if (
    (tunnel.value === 'blind' || traffic.value?.key === 'pair.v6') &&
    delivery(activeStatus.value, false) === 'nodes.working' &&
    rules.value?.rules?.some((r) => r.value === '0.0.0.0/0' && r.state === 'active')
  )
    return { type: 'success', icon: 'check', word: t('nodes.working') }
  switch (tunnel.value) {
    case 'up':
      if (delivery(activeStatus.value, false) !== 'nodes.working') return null
      return { type: 'success', icon: 'check', word: t('nodes.working') }
    case 'past':
      return { type: 'danger', icon: 'alert', word: t('tiles.pastTunnel') }
    case 'silent':
      return { type: 'warning', icon: 'alert', word: t('tiles.tunnelSilent') }
    case 'blind':
      return { type: 'warning', icon: 'alert', word: t('tiles.tunnelBlind') }
    case 'nets':
      return { type: 'info', icon: 'node', word: t('tiles.tunnelNets') }
    case 'down':
      return { type: 'warning', icon: 'alert', word: t('tiles.tunnelDown') }
    case 'off':
      return { type: 'info', icon: 'alert', word: t('tiles.tunnelOff') }
    default:
      return null
  }
})

/** Other interfaces with a route to the internet. */
const others = computed(() => Math.max(0, (wan.value?.candidates?.length ?? 1) - 1))

const pickedBy = computed(() =>
  wan.value?.selectedBy === 'name' ? 'tiles.pickedByName' : 'tiles.pickedFirst',
)

const PROTO: Record<string, string> = {
  dhcp: 'tiles.protoDhcp',
  static: 'tiles.protoStatic',
  pppoe: 'tiles.protoPppoe',
}
const channel = computed(() => {
  const i = wan.value?.interface
  if (!i) return ''
  const key = PROTO[i.proto ?? '']
  return [i.name, key ? t(key) : i.proto].filter(Boolean).join(' · ')
})

const engineUserspace = computed(() => system.value?.tunnelEngine === 'userspace')
const kernelTun = computed(() => capability('kernel-tun'))

const memPercent = computed(() => {
  const s = system.value
  if (!s?.memTotal) return 0
  return Math.round((s.memUsed / s.memTotal) * 100)
})
// Thresholds are stated, not felt: a router sitting at 74% is healthy, and
// colouring that red would train the operator to ignore the colour.
const memLevel = computed(() =>
  memPercent.value > 92
    ? ({ tag: 'danger', bar: 'exception', word: 'tiles.memoryFull' } as const)
    : memPercent.value > 85
      ? ({ tag: 'warning', bar: 'warning', word: 'tiles.memoryHigh' } as const)
      : ({ tag: 'success', bar: 'success', word: 'tiles.memoryNormal' } as const),
)
const mem = computed(() => fmtPair(system.value?.memUsed, system.value?.memTotal))
const storage = computed(() => fmtPair(system.value?.storageUsed, system.value?.storageTotal))

// storageUsed is optional in the contract (a platform may not know it), so
// the absent case is an explicit zero rather than a silent NaN in a bar.
const storagePercent = computed(() => {
  const s = system.value
  if (!s?.storageTotal) return 0
  return Math.round(((s.storageUsed ?? 0) / s.storageTotal) * 100)
})
const storageFreeBytes = computed(() => {
  const s = system.value
  if (!s?.storageTotal) return 0
  return s.storageTotal - (s.storageUsed ?? 0)
})
const storageTight = computed(() => storagePercent.value >= 90)

/** sparkline turns the live samples into an SVG path. The window is the
 * server's own live ring (3 minutes), so the picture cannot outrun the data. */
const sparkline = computed(() => {
  const pts = samples.value
  if (pts.length < 2) return ''
  const w = 320
  const h = 40
  const max = Math.max(10, ...pts.map((p) => p.cpuPercent ?? 0))
  return pts
    .map((p, i) => {
      const x = (i / (pts.length - 1)) * w
      const y = h - ((p.cpuPercent ?? 0) / max) * h
      return `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`
    })
    .join(' ')
})

const cpu = computed(() => {
  const v = samples.value.map((p) => p.cpuPercent ?? 0)
  if (v.length < 2) return null
  const r = (x: number) => n(Math.round(x * 10) / 10)
  return { max: r(Math.max(...v)), now: r(v[v.length - 1] ?? 0) }
})

async function checkPath() {
  if (dual.value) return router.push('/routes')
  probing.value = true
  probedTunnel.value = tunnel.value
  probe.value = null
  probeError.value = null
  const { answer, failure } = await askPath(
    'example.com',
    tunnel.value === 'up' ? 'tunnel' : 'direct',
  )
  if (answer) {
    probe.value = answer
    probedAt.value = new Date().toLocaleTimeString(locale.value)
  } else if (failure) probeError.value = { text: t(failure.key), tech: failure.tech }
  probing.value = false
}
</script>

<template>
  <div class="vb-dash">
    <div class="vb-dash__head">
      <h1>{{ t('shell.dashboard') }}</h1>
      <el-tag v-if="rulesLoaded && !protection && !loading && tunnelMark" disable-transitions :type="tunnelMark.type">
        <VbIcon :name="tunnelMark.icon" size="sm" />{{ tunnelMark.word }}
      </el-tag>
      <el-button v-if="!protection || dual" type="primary" :loading="probing" class="vb-dash__probe" @click="checkPath">
        <VbIcon v-if="!probing" name="target" size="sm" class="vb-dash__btnico" />
        {{ probing ? t('tiles.checking') : t('tiles.checkPath') }}
      </el-button>
    </div>

    <!-- The check measures the tunnel itself (a socket bound to its
         interface), not the path of the local network's traffic — so its
         verdict is said about the tunnel and nothing more (#49, D-79/D-83). -->
    <el-alert
      v-if="!dual && !protection && probe"
      class="vb-dash__result"
      :type="probeVerdict.type"
      :title="t(probeVerdict.key)"
      show-icon
      @close="probe = null"
    >
      <p v-if="probeVerdict.type !== 'info'">{{ t('tiles.probeScope') }}</p>
      <p class="vb-dash__tech">
        {{ t('tiles.probeAt', { time: probedAt }) }}
        <template v-if="probe.detail"> · <code>{{ probe.detail }}</code></template>
      </p>
    </el-alert>
    <el-alert
      v-else-if="!protection && probeError"
      class="vb-dash__result"
      type="error"
      :title="t('tiles.probeFailed')"
      show-icon
      @close="probeError = null"
    >
      <p>
        {{ probeError.text }}
        <code v-if="probeError.tech">{{ probeError.tech }}</code>
      </p>
    </el-alert>

        <div class="vb-tile--full"><template v-if="!stalePair && !protection && pair.state.rules?.length && pair.state.fault!=='routing fault'"><template v-for="v6 in [false,true]" :key="String(v6)"><el-alert v-if="pair.fallback(v6)" type="warning" :closable="false" :title="t(pair.directLabel(v6),{family:v6?'IPv6':'IPv4'})"/></template></template></div>
    <div v-if="loading" class="vb-grid">
      <el-card v-for="i in 6" :key="i" class="vb-tile" shadow="never">
        <el-skeleton :rows="3" animated />
      </el-card>
    </div>

    <div v-else class="vb-grid" :class="{ 'is-stale': stale }">
      <template v-if="dual">
        <div class="vb-tile--full exits">
        <el-card v-for="(row,i) in exits" :key="row.node.id" class="vb-tile vb-tile--wide side" shadow="never">
          <div class="vb-tile__head">
            <VbIcon name="node" class="vb-tile__ico"/>
            <h2 class="vb-tile__title">{{ row.node.name }}</h2>
            <el-tag :type="badge(row)==='nodes.working'?'success':['pair.silent','pair.alarm','routes.stateBlocked'].includes(badge(row))?'danger':'info'">{{ t(badge(row)) }}</el-tag>
          </div>
          <small>{{ t(i?'pair.second':'pair.primary') }}</small>
          <p v-if="pair.routes(row.node.id,i).length"><strong>{{ pair.coverage(row,i,t('pair.all')) }}</strong></p>
          <p v-else>{{ t('pair.empty',{name:row.node.name}) }}</p>
          <p v-if="family[row.node.id]==='closed' && !stalePair && badge(row)==='nodes.working'">{{ t('pair.v6',{name:row.node.name}) }}</p>
          <p v-if="pair.exceptions(row.node.id,i).length">{{ t('pair.direct') }} {{ pair.exceptions(row.node.id,i).map(r=>r.value).join(', ') }}</p>
          <p v-if="badge(row)==='pair.silent'" class="alarm">{{ t('pair.isolated') }}</p>
          <p v-if="row.status?.dnsWarning">{{ t('nodes.dnsWarning') }}</p>
          <div v-if="!stalePair && row.status" class="facts">
            <span>{{ t('pair.last') }}<br> {{ row.status.handshakeAgeSec<0?t('nodes.never'):t('nodes.ago',{n:row.status.handshakeAgeSec}) }}</span>
            <span>{{ t('pair.rx') }}<br>{{ fmtTraffic(row.status.rxBytes) }}</span>
            <span>{{ t('pair.tx') }}<br>{{ fmtTraffic(row.status.txBytes) }}</span>
          </div>
        </el-card>
        </div>
        <div class="vb-tile--full">
          <p v-if="pair.state.action==='trial'">{{ t('pair.rollback') }}</p>
          <p v-if="!pair.clean">{{ t('routes.bannerUnappliedTitle') }}</p>
          <el-button @click="router.push('/nodes')">{{ t('nav.nodes') }}</el-button>
          <el-button @click="router.push('/routes')">{{ t('shell.rules') }}</el-button>
        </div>
      </template>
      <el-alert
        v-else-if="protection"
        class="vb-tile--full vb-dash__shut"
        type="error"
        :closable="false"
        :title="t('routes.protectionTitle')"
        show-icon
      >
        <p v-if="traffic">{{ words(traffic) }}</p>
        <RouterLink to="/routes" class="vb-tile__inlink vb-textact">{{ t('tiles.devicesDirectLink') }}</RouterLink>
      </el-alert>
      <!-- Egress: one question, one answer, with the proof beside it. -->
      <el-card
        v-else
        class="vb-tile vb-tile--wide"
        :class="{
          'is-danger': tunnel === 'past',
          'is-warn': tunnel === 'silent' || (tunnel === 'up' && engineUserspace),
        }"
        shadow="never"
      >
        <div class="vb-tile__head">
          <VbIcon name="globe" class="vb-tile__ico" />
          <h2 class="vb-tile__title">{{ t('tiles.egress') }}</h2>
          <el-tag v-if="tunnel === 'up' && activeNode && delivery(activeStatus,stalePair)==='nodes.working'" :type="stale ? 'info' : 'success'">
            {{ t('tiles.via', { node: activeNode.node.name }) }}
          </el-tag>
          <RouterLink class="vb-tile__go" to="/nodes" :aria-label="t('tiles.open', { screen: t('nav.nodes') })">
            <VbIcon name="chev" size="sm" />
          </RouterLink>
        </div>

        <el-skeleton v-if="tunnel === 'loading'" :rows="2" animated />
        <div v-else-if="emptyTile" class="vb-tile__empty">
          <VbIcon name="node" size="xl" class="vb-tile__emptyico" />
          <strong>{{ emptyTile.title }}</strong>
          <p v-if="emptyTile.text">{{ emptyTile.text }}</p>
          <p v-if="emptyTile.tech">
            {{ t('tiles.deviceSays') }} <code>{{ emptyTile.tech }}</code>
          </p>
          <el-button type="primary" @click="router.push('/nodes')">
            <VbIcon v-if="tunnel === 'none'" name="plus" size="sm" class="vb-dash__btnico" />
            {{ emptyTile.action }}
          </el-button>
        </div>

        <template v-else>
          <div class="vb-tile__line">
            <template v-if="exitWord">
              <span class="vb-tile__value vb-tile__value--words">{{ exitWord }}</span>
              <span class="vb-tile__sub">
                {{ t('tiles.noAnswerNode', { node: activeNode?.node.name }) }}
              </span>
            </template>
            <template v-else>
              <span class="vb-tile__value vb-tile__value--exit">{{ system?.egressIP || '—' }}</span>
              <span class="vb-tile__sub">
                {{ stale ? t('tiles.lastKnown') : t('tiles.egressAddr') }}
              </span>
            </template>
          </div>

          <!-- With no link every sentence below would be about the past. -->
          <el-alert v-if="stale" role="note"
            class="vb-tile__proof" type="info" :closable="false">
            {{ t('tiles.frozenHint') }}
          </el-alert>
          <el-alert v-else-if="exit" role="note"
            class="vb-tile__proof" :type="exit.type" :closable="false" show-icon>
            <i18n-t v-if="exit.key === 'tiles.egressProof'" :keypath="exit.key" tag="span" scope="global">
              <template #direct><code>{{ system?.wanIP }}</code></template>
            </i18n-t>
            <template v-else>{{
              t(exit.key, { node: activeNode?.node.name, ago: fmtAgo(handshakeAge) })
            }}</template>
            <template v-if="exit.tech">
              <br />{{ t('tiles.deviceSays') }} <code>{{ exit.tech }}</code>
            </template>
          </el-alert>
        </template>

        <template v-if="!stale">
          <!-- The exit above is measured from the tunnel itself; whether the
               devices take it is the rules' business. Said here, next to the
               address, because this is where people read "am I protected". -->
          <el-alert v-if="traffic" role="note"
            class="vb-tile__proof" :type="traffic.type" :closable="false">
            {{ words(traffic) }}
            <template v-if="traffic.also">{{ t('tiles.devicesAlsoNets', { nets: traffic.also }) }}</template>
            <template v-if="traffic.tech">
              {{ t('tiles.deviceSays') }} <code>{{ traffic.tech }}</code>
            </template>
            {{ ' ' }}
            <RouterLink to="/routes" class="vb-tile__inlink vb-textact">{{ t('tiles.devicesDirectLink') }}</RouterLink>
          </el-alert>

          <!-- The fallback engine is a real limitation, so it is stated in the
               panel's own words; the device node and the package name stay in
               the technical detail (D-3/D-17). -->
          <el-alert v-if="activeNode && engineUserspace" role="note"
            class="vb-tile__proof" type="warning" :closable="false">
            {{ t('tiles.engineUserspaceHint') }}
            <template v-if="kernelTun?.detail">
              {{ t('tiles.deviceSays') }} <code>{{ kernelTun.detail }}</code>
            </template>
          </el-alert>
        </template>

        <div v-if="activeNode" class="vb-tile__foot">
          <!-- "never" is a sentence of its own: wrapped in "handshake {ago}" it
               read "handshake no handshake yet". -->
          <span v-if="showHandshake">{{
            handshakeAge < 0
              ? t('tiles.handshakeNever')
              : t('tiles.handshakeAgo', { ago: fmtAgo(handshakeAge) })
          }}</span>
          <span>{{ engineUserspace ? t('tiles.engineUserspace') : t('tiles.engineKernel') }}</span>
          <span v-if="activeNode.status" class="vb-tile__roomy">
            {{
              t('tiles.rxtx', {
                rx: fmtTraffic(activeNode.status.rxBytes),
                tx: fmtTraffic(activeNode.status.txBytes),
              })
            }}
          </span>
        </div>
      </el-card>

      <!-- Internet: the uplink, and which rule identified it. -->
      <el-card
        class="vb-tile"
        :class="{ 'is-warn': wanState === 'missing' || (wan && wan.selectedBy !== 'default-route') }"
        shadow="never"
      >
        <div class="vb-tile__head">
          <VbIcon name="plug" class="vb-tile__ico" />
          <h2 class="vb-tile__title">{{ t('tiles.internet') }}</h2>
          <el-tag v-if="wanState === 'missing'" type="warning">{{ t('tiles.noUplinkTag') }}</el-tag>
          <RouterLink class="vb-tile__go" to="/internet" :aria-label="t('tiles.open', { screen: t('tiles.internet') })">
            <VbIcon name="chev" size="sm" />
          </RouterLink>
        </div>
        <template v-if="wanState === 'missing'">
          <div class="vb-tile__value vb-tile__value--words">{{ t('tiles.noUplink') }}</div>
          <el-alert role="note"
            class="vb-tile__proof" type="warning" :closable="false">
            {{ t('tiles.noUplinkHint') }}
          </el-alert>
        </template>
        <template v-else>
          <div class="vb-tile__value">{{ system?.wanIP || '—' }}</div>
          <p class="vb-tile__sub vb-tile__roomy">{{ system?.egressCheck === 'offline' ? t('tiles.lastKnown') : t('tiles.internetDirect') }}</p>
          <!-- When more than one interface has a default route, the choice was
               made by a rule and not by measurement. Saying so is the whole
               point of selectedBy. -->
          <el-alert
            v-if="wan && wan.selectedBy !== 'default-route'"
            role="note"
            class="vb-tile__proof"
            type="warning"
            :closable="false"
            show-icon
          >
            {{ t(pickedBy, { n: others }, others) }}
          </el-alert>
          <p v-if="wan" class="vb-tile__sub vb-tile__short">{{ t('tiles.channelLine', { channel }) }}</p>
          <p v-if="wanState === 'failed'" class="vb-tile__sub">{{ t('tiles.uplinkUnknown') }}</p>
          <dl v-if="wan" class="vb-kv vb-tile__roomy">
            <dt>{{ t('tiles.channel') }}</dt>
            <dd>{{ channel }}</dd>
            <dt>{{ t('tiles.gateway') }}</dt>
            <dd class="vb-mono">{{ wan.interface.gateway || '—' }}</dd>
            <dt>{{ t('tiles.resolvers') }}</dt>
            <dd class="vb-mono">{{ wan.interface.dns?.join(', ') || '—' }}</dd>
          </dl>
        </template>
      </el-card>

      <el-card class="vb-tile" shadow="never">
        <div class="vb-tile__head">
          <VbIcon name="dev" class="vb-tile__ico" />
          <h2 class="vb-tile__title">{{ t('tiles.device') }}</h2>
        </div>
        <div class="vb-tile__model">{{ system?.model || system?.hostname }}</div>
        <p class="vb-tile__sub vb-mono">
          {{ [system?.firmware, system?.kernel && t('tiles.kernel', { version: system.kernel })].filter(Boolean).join(' · ') }}
        </p>
        <div class="vb-tile__foot vb-tile__foot--ends">
          <span>{{ t('tiles.uptime', { duration: fmtDuration(system?.uptimeSec) }) }}</span>
          <span>{{ t('tiles.load', { value: n(system?.loadAvg?.[0] ?? 0) }) }}</span>
        </div>
        <template v-if="sparkline">
          <svg class="vb-spark vb-tile__roomy" viewBox="0 0 320 40" preserveAspectRatio="none" aria-hidden="true">
            <path :d="sparkline" fill="none" stroke="currentColor" stroke-width="1.5" vector-effect="non-scaling-stroke" />
          </svg>
          <p v-if="cpu" class="vb-tile__sub vb-tile__roomy">{{ t('tiles.cpuWindow', cpu) }}</p>
        </template>
      </el-card>

      <el-card v-if="system?.memTotal" class="vb-tile" shadow="never">
        <div class="vb-tile__head">
          <VbIcon name="mem" class="vb-tile__ico" />
          <h2 class="vb-tile__title">{{ t('tiles.memory') }}</h2>
          <el-tag :type="memLevel.tag">{{ t(memLevel.word) }}</el-tag>
        </div>
        <div class="vb-tile__line">
          <span class="vb-tile__value">{{ mem.value }}</span>
          <span class="vb-tile__sub">{{ t('tiles.usedPct', { unit: mem.unit, pct: memPercent }) }}</span>
        </div>
        <el-progress :percentage="memPercent" :status="memLevel.bar" :stroke-width="8" :show-text="false" />
        <p v-if="memPercent > 85" class="vb-tile__sub">{{ t('tiles.memoryHint') }}</p>
      </el-card>

      <el-card v-if="system?.storageTotal" class="vb-tile" shadow="never">
        <div class="vb-tile__head">
          <VbIcon name="disk" class="vb-tile__ico" />
          <h2 class="vb-tile__title">{{ t('tiles.storage') }}</h2>
          <el-tag :type="storageTight ? 'danger' : 'success'" class="vb-tile__endtag">
            {{
              storageTight
                ? t('tiles.storageAlmostFull')
                : t('tiles.storageFree', { value: fmtTraffic(storageFreeBytes) })
            }}
          </el-tag>
        </div>
        <div class="vb-tile__line">
          <span class="vb-tile__value">{{ storage.value }}</span>
          <span class="vb-tile__sub">{{ t('tiles.used', { unit: storage.unit }) }}</span>
        </div>
        <el-progress
          :percentage="storagePercent"
          :status="storageTight ? 'exception' : 'success'"
          :stroke-width="8"
          :show-text="false"
        />
        <p v-if="storageTight" class="vb-tile__sub">{{ t('tiles.storageHint') }}</p>
      </el-card>

      <el-card
        v-if="nodes?.length && !dual"
        class="vb-tile vb-tile--wide"
        :class="{ 'vb-tile--full': !devices?.traffic }"
        shadow="never"
      >
        <div class="vb-tile__head">
          <VbIcon name="node" class="vb-tile__ico" />
          <h2 class="vb-tile__title">{{ t('tiles.nodesTitle') }}</h2>
          <el-tag type="info">{{ t('tiles.nodesCount', { n: nodes.length }) }}</el-tag>
          <RouterLink class="vb-tile__go" to="/nodes" :aria-label="t('tiles.open', { screen: t('nav.nodes') })">
            <VbIcon name="chev" size="sm" />
          </RouterLink>
        </div>
        <!-- A list, not a table: at 360 a table can only scroll sideways,
             and the actions scroll out of reach with it. These rows wrap. -->
        <ul class="vb-nodes">
          <li v-for="row in nodes" :key="row.node.id" class="vb-nodes__row">
            <strong class="vb-nodes__name">{{ row.node.name }}</strong>
            <code class="vb-nodes__endpoint">{{ row.node.endpoint }}</code>
            <!-- The router remembers handshakes of the running node only: about the
                 others there is nothing to say. -->
            <span class="vb-nodes__hs">{{ rowHandshake(row) }}</span>
            <el-tag :type="delivery(row.status,stalePair)==='nodes.working' && !protection ? 'success' : 'info'" class="vb-nodes__tag">
              {{ row.status?.active ? t('tiles.active') : t('tiles.standby') }}
            </el-tag>
          </li>
        </ul>
      </el-card>

      <el-card
        v-if="devices?.traffic"
        class="vb-tile vb-tile--top"
        :class="{ 'vb-tile--full': !nodes?.length || protection }"
        shadow="never"
      >
        <div class="vb-tile__head">
          <h2 class="vb-tile__title">{{ t('tiles.topTitle') }}</h2>
        </div>
        <p v-if="!top.length" class="vb-tile__sub">{{ t('tiles.topNone') }}</p>
        <ul v-else class="vb-top">
          <li v-for="x in top" :key="x.d.mac" class="vb-top__row">
            <strong class="vb-top__name">{{ x.d.name || x.d.reportedName || x.d.mac }}</strong>
            <span class="vb-top__bytes vb-mono">{{ fmtTraffic(x.total) }}</span>
            <el-progress
              class="vb-top__bar"
              :percentage="Math.round((x.total / topMax) * 100)"
              :show-text="false"
              :stroke-width="4"
            />
          </li>
        </ul>
        <p class="vb-tile__sub">
          {{
            devices.traffic.sinceBoot
              ? t('tiles.topSinceBoot')
              : t('tiles.topSinceLast', { duration: fmtDuration(devices.traffic.sinceSec) })
          }}
        </p>
        <el-alert v-if="devices.traffic.partial" role="note"
            class="vb-tile__proof" type="warning" :closable="false" show-icon>
          {{ t('tiles.topPartial') }}
        </el-alert>
        <RouterLink to="/devices" class="vb-tile__link">{{ t('tiles.topOpen') }} →</RouterLink>
      </el-card>

      <!-- Everything we cannot fill honestly, in one place instead of a grid
           of tiles full of dashes. -->
      <el-card class="vb-tile vb-tile--full vb-tile--later vb-tile__roomy" shadow="never">
        <VbIcon name="clock" class="vb-tile__ico" />
        <span><strong>{{ t('tiles.laterTitle') }}:</strong> {{ t('tiles.later') }}</span>
      </el-card>
    </div>
  </div>
</template>

<style scoped>
.exits {display:grid;grid-template-columns:repeat(auto-fit,minmax(min(345px,100%),1fr));gap:16px}
.vb-tile--full:empty {display:none}
.exits .side {grid-column:auto;overflow-wrap:anywhere;min-width:0}
.side .el-tag {margin-left:auto}
.facts {display:flex;justify-content:space-between;font-size:13px;border-top:1px solid var(--vb-border);padding-top:12px}
.side .vb-tile__head,.side .vb-tile__foot { flex-wrap:wrap }
.side .vb-tile__title { text-transform:none; font-size:17px; color:var(--vb-text);letter-spacing:normal;line-height:24px }
.alarm {color:var(--el-color-danger)}
.side small {display:block;border-bottom:1px solid var(--vb-border);padding-bottom:12px}
.vb-tile--full:has(.el-alert) {margin-bottom:16px}
.side p { margin:10px 0 }
@media(max-width:768px){.vb-dash .el-button{min-height:44px}}
.vb-dash {
  container-type: inline-size;
}
.vb-dash__head {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 16px;
  flex-wrap: wrap;
}
.vb-dash__head h1 {
  margin: 0;
  font-size: 22px;
}
.vb-dash__head :deep(.el-tag__content) {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
.vb-dash__probe {
  margin-left: auto;
}
.vb-dash__btnico {
  margin-right: 8px;
}
.vb-dash__result {
  margin-bottom: 16px;
}
.vb-dash__result p {
  margin: 0;
}
.vb-dash__tech {
  color: var(--vb-muted);
}
.vb-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 16px;
}
.vb-tile--wide {
  grid-column: span 2;
}
.vb-tile--full {
  grid-column: 1 / -1;
}
.vb-tile.is-warn {
  border-color: var(--vb-warn-line);
}
.vb-tile.is-danger {
  border-color: var(--vb-danger-line);
}
/* No link: the last numbers stay, and look like the last ones. */
.is-stale .vb-tile {
  border-style: dashed;
}
.is-stale .vb-tile__value {
  color: var(--vb-muted);
}
.vb-tile__head {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 24px;
  margin-bottom: 8px;
}
.vb-tile__ico {
  flex: none;
  color: var(--vb-muted);
}
.is-warn > :deep(.el-card__body) > .vb-tile__head .vb-tile__ico {
  color: var(--el-color-warning);
}
.is-danger > :deep(.el-card__body) > .vb-tile__head .vb-tile__ico {
  color: var(--el-color-danger);
}
.vb-tile__title {
  margin: 0;
  font-size: 12px;
  font-weight: 600;
  line-height: 18px;
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: var(--vb-muted);
}
.vb-tile__endtag {
  margin-left: auto;
}
/* A node's name may be long, an IPv6 address always is. */
.vb-tile__head .el-tag {
  max-width: 100%;
  min-width: 0;
}
.vb-tile__head :deep(.el-tag__content) {
  /* Room for the tails of letters: what overflows is cut. */
  line-height: 18px;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vb-tile__endtag.el-tag,
.vb-tile__proof code {
  flex: none;
  overflow-wrap: anywhere;
}
.vb-tile__proof :deep(.el-alert__content) {
  min-width: 0;
}
/* A 44px target around a small arrow, without making the head taller. */
.vb-tile__go {
  display: grid;
  place-items: center;
  flex: none;
  width: 44px;
  height: 44px;
  margin: -10px -14px -10px auto;
  border-radius: 8px;
  color: var(--vb-muted);
}
.vb-tile__go:hover {
  color: var(--vb-accent-ink);
}
.vb-tile__line {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 12px;
}
.vb-tile__line .vb-tile__sub {
  margin: 0;
}
.vb-tile__value {
  font-family: var(--el-font-family-mono, monospace);
  font-size: 28px;
  line-height: 36px;
  overflow-wrap: anywhere;
}
.vb-tile__value--exit {
  font-size: 36px;
  line-height: 44px;
}
.vb-tile__value--words {
  color: var(--vb-muted);
  font-family: inherit;
  font-size: 24px;
  font-weight: 600;
}
.vb-tile__model {
  font-size: 15px;
  font-weight: 600;
}
.vb-tile__sub {
  margin: 4px 0 0;
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
}
.vb-tile .el-progress {
  margin: 8px 0;
}
.vb-tile__proof {
  margin-top: 8px;
}
.vb-tile__inlink {
  color: inherit;
  text-underline-offset: auto;
  white-space: nowrap;
}
/* Closed access: a line across the grid, its way out on a line of its own. */
.vb-dash__shut p {
  margin: 0 0 8px;
}
.vb-tile__foot {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 20px;
  margin-top: 12px;
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
}
.vb-tile__foot--ends {
  justify-content: space-between;
  margin-top: 8px;
}
.vb-tile__link {
  display: inline-flex;
  align-items: center;
  min-height: 44px;
  margin-bottom: -12px;
  color: var(--vb-accent-ink);
  text-decoration: none;
}
.vb-tile__link:hover {
  text-decoration: underline;
}
.vb-tile__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding: 8px 0;
  text-align: center;
}
.vb-tile__empty p {
  max-width: 320px;
  margin: 0 0 8px;
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
}
.vb-tile__emptyico.vb-tile__emptyico {
  font-size: 40px;
  color: var(--vb-border-strong);
}
/* Shown only where the full details have no room. */
.vb-tile__short {
  display: none;
}
.vb-kv {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  gap: 12px 16px;
  margin: 16px 0 0;
  font-size: 13px;
}
.vb-kv dt {
  color: var(--vb-muted);
}
.vb-kv dd {
  margin: 0;
  min-width: 0;
  /* An IPv6 gateway or address is longer than the card is wide on a phone. */
  overflow-wrap: anywhere;
}
.vb-spark {
  display: block;
  width: 100%;
  height: 32px;
  margin-top: 8px;
  color: var(--el-color-primary);
}
.vb-top {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.vb-top__row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 4px 12px;
  font-size: 14px;
}
.vb-top__name {
  overflow: hidden;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vb-top__bar.el-progress {
  grid-column: 1 / -1;
  margin: 0;
}
.vb-nodes {
  margin: 0;
  padding: 0;
  list-style: none;
}
.vb-nodes__row {
  display: grid;
  /* The last one is fixed: every row is its own grid. */
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.2fr) minmax(0, 1.2fr) 100px;
  align-items: center;
  gap: 4px 16px;
  padding: 12px;
  font-size: 13px;
}
.vb-nodes__row + .vb-nodes__row {
  border-top: 1px solid var(--vb-border);
}
.vb-nodes__name {
  font-weight: 600;
  overflow-wrap: anywhere;
}
.vb-nodes__endpoint {
  color: var(--vb-muted);
  overflow-wrap: anywhere;
}
.vb-nodes__hs {
  color: var(--vb-muted);
}
.vb-nodes__tag {
  justify-self: end;
}
.vb-tile--later {
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
}
.vb-tile--later :deep(.el-card__body) {
  display: flex;
  align-items: center;
  gap: 12px;
  padding-block: 12px;
}
/* The room is the screen's, not the window's: the menu beside it takes its
   share. */
@container (width < 940px) {
  .vb-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .vb-tile--top {
    grid-column: 1 / -1;
  }
}
@container (width < 760px) {
  .vb-grid {
    grid-template-columns: minmax(0, 1fr);
  }
  .vb-tile--wide {
    grid-column: auto;
  }
}
/* A phone (artboard Dash-360): the check across the screen, short facts. */
@container (width < 480px) {
  .vb-grid {
    gap: 8px;
  }
  .vb-dash__probe {
    flex: 1 0 100%;
  }
  /* The arrow stays in the corner when a long tag takes the next line. */
  .vb-tile__head {
    position: relative;
    flex-wrap: wrap;
  }
  .vb-tile__head:has(.vb-tile__go) {
    padding-right: 32px;
  }
  .vb-tile__head:has(.vb-tile__endtag) {
    flex-wrap: nowrap;
  }
  .vb-tile__go {
    position: absolute;
    top: 0;
    right: 0;
  }
  .vb-tile__roomy {
    display: none;
  }
  .vb-tile__short {
    display: block;
  }
  .vb-tile__value--exit {
    font-size: 30px;
    line-height: 40px;
  }
  .vb-nodes__row {
    grid-template-columns: minmax(0, 1fr) auto;
    padding-inline: 0;
  }
  .vb-nodes__endpoint {
    display: none;
  }
  .vb-nodes__hs {
    grid-row: 2;
    grid-column: 1 / -1;
    font-size: 12px;
  }
}
</style>
