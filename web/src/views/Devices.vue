<script setup lang="ts">
// The devices screen (#52), built to the accepted artboards Dev-* (design 08).
//
// It answers "who is on my network, and is anyone here I do not know" before
// the list is read: the summary counts online, new and nameless devices.
//
// Turning a device's internet off (#53, D-88) is a firewall change: it goes
// through the apply bar with its confirmation window, and the dialog before it
// says where the block stops. It is offered only where the router can do it
// (`internetControl`).
//
// An internet schedule (#54, D-89, D-98) goes the same way. The "Internet"
// column (artboard Dev-Main) says, by the router's own clock, whether the
// device has internet now and when that changes; while that clock is not
// checked against the internet it says so instead of pretending.
//
// Waking a device (#55) acts at once: it changes nothing on the router, the
// router only sends a packet. The panel cannot know whether the device woke,
// so it says the signal was sent and lets the row turn "online" by itself. A
// device last seen on Wi-Fi gets the reason instead of the action.
//
// Traffic (#56, D-92, D-99) is what the router counted since it started, in
// memory only; it sits in the Internet cell (as on the mid-width artboard) and
// says since when it runs, and that it is too low when offloading is on.
//
// A name and "I know this device" are the panel's own notes: they change
// nothing on the network and take effect at once (D-95). Reserving an address
// does change the network, so it goes through the apply bar like on 05.
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ApiError, api, type Device, type DeviceList } from '@/api/client'
import VbIcon from '@/components/VbIcon.vue'
import { useBytes } from '@/lib/bytes'
import { useDuration } from '@/lib/duration'
import { overnight, scheduleWords, WEEKDAYS } from '@/lib/schedule'
import { rememberNames } from '@/stores/deviceNames'
import { refreshStaged, useLive } from '@/stores/live'

const { t, locale } = useI18n()
const { applyState, stale, lastUpdate, can } = useLive()
const { fmtAgo, fmtDuration } = useDuration()
const { fmtTraffic } = useBytes()

const list = ref<DeviceList | null>(null)
const loaded = ref(false)
const noLAN = ref(false)
const unsupported = ref(false)
const loadError = ref('')

// "Live data every few seconds" (design 08 §4). Five seconds keeps a phone
// that just joined from looking absent, and costs the router two calls to the
// access points per poll while somebody has this screen open.
const POLL_MS = 5_000
let poll = 0

async function load() {
  try {
    const got = await api.devices()
    noLAN.value = got === null
    list.value = got
    if (got) rememberNames(got.devices ?? [])
    unsupported.value = false
    loadError.value = ''
  } catch (e) {
    if (e instanceof ApiError && e.status === 501) unsupported.value = true
    // Keep the last good list: the shell already says the router stopped
    // answering, and an empty list would read as "everybody left".
    else loadError.value = e instanceof Error ? e.message : String(e)
  } finally {
    loaded.value = true
  }
}

onMounted(() => {
  void load()
  poll = window.setInterval(load, POLL_MS)
})
onUnmounted(() => window.clearInterval(poll))

const devices = computed<Device[]>(() => list.value?.devices ?? [])
const hasRadio = computed(() => can('wifi'))
const busy = computed(() => applyState.value?.phase === 'awaiting_confirm')
// Actions need the router: while it does not answer, the list is the last one
// known and nothing on it can be acted on (artboard Dev-States, 4).
const frozen = computed(() => stale.value || !!loadError.value)

const dataFrom = computed(() =>
  lastUpdate.value
    ? lastUpdate.value.toLocaleTimeString(locale.value, {
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
      })
    : '',
)

// --- the summary ---------------------------------------------------------

const onlineCount = computed(() => devices.value.filter((d) => d.online).length)
const newOnes = computed(() => devices.value.filter((d) => d.new))
const namelessCount = computed(() => devices.value.filter((d) => !d.name).length)

// --- what a row says -----------------------------------------------------

function displayName(d: Device): string {
  return d.name || d.reportedName || ''
}

/** Signal in words, the number only in the details (artboard Dev-Actions 4).
 * The thresholds are the usual ones for a home: above -60 dBm everything
 * works, below -70 video stutters. */
function signalWord(dbm?: number): string {
  if (!dbm) return ''
  if (dbm >= -60) return t('dev.level.good')
  if (dbm >= -70) return t('dev.level.fair')
  return t('dev.level.weak')
}

/** withSignal is off in the details, where the signal has its own line. */
function linkText(d: Device, withSignal = true): string {
  if (!d.online) {
    if (d.lastSeenSec !== undefined && d.lastSeenSec !== null) {
      return t('dev.lastSeen', { ago: fmtAgo(d.lastSeenSec) })
    }
    return t('dev.notSeenYet')
  }
  if (d.link.kind === 'cable') return t('dev.linkCable')
  if (d.link.kind === 'wifi') {
    const wifi = d.link.band
      ? t('dev.linkWifi', { band: d.link.band.replace('.', ',') })
      : t('dev.linkWifiNoBand')
    const level = withSignal ? signalWord(d.link.signalDbm) : ''
    return level ? `${wifi} · ${t('dev.signal', { level })}` : wifi
  }
  return t('dev.away1')
}

function linkIcon(d: Device): string {
  if (d.link.kind === 'wifi') {
    const dbm = d.link.signalDbm ?? 0
    return dbm < -70 ? 'wifi-weak' : dbm < -60 ? 'wifi-medium' : 'wifi'
  }
  if (d.link.kind === 'cable') return 'cable'
  return 'dev'
}

const ipv4 = (d: Device) => (d.ips ?? []).find((ip) => !ip.includes(':')) ?? ''
const ipv6 = (d: Device) => (d.ips ?? []).filter((ip) => ip.includes(':'))

// --- search, order, filter -----------------------------------------------

type Filter = 'all' | 'wifi' | 'cable' | 'away'
const filter = ref<Filter>('all')
const order = ref<'new' | 'name' | 'traffic'>('new')
const query = ref('')

const counts = computed(() => ({
  all: devices.value.length,
  wifi: devices.value.filter((d) => d.online && d.link.kind === 'wifi').length,
  cable: devices.value.filter((d) => d.online && d.link.kind === 'cable').length,
  away: devices.value.filter((d) => !d.online).length,
}))

function matches(d: Device, f: Filter): boolean {
  if (f === 'wifi') return d.online && d.link.kind === 'wifi'
  if (f === 'cable') return d.online && d.link.kind === 'cable'
  if (f === 'away') return !d.online
  return true
}

const collator = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true })

function byName(a: Device, b: Device): number {
  const an = displayName(a)
  const bn = displayName(b)
  // Nameless devices after named ones, ordered by address: "No name" twelve
  // times in a row sorted by nothing is not a list.
  if (!an !== !bn) return an ? -1 : 1
  return collator.compare(an || a.mac, bn || b.mac)
}

const shown = computed(() => {
  const q = query.value.trim().toLowerCase()
  const out = devices.value.filter((d) => {
    if (!matches(d, filter.value)) return false
    if (!q) return true
    return [d.name, d.reportedName, d.mac, ...(d.ips ?? [])].some((s) =>
      s?.toLowerCase().includes(q),
    )
  })
  return out.sort((a, b) => {
    if (order.value === 'traffic') {
      const d = (b.rxBytes ?? 0) + (b.txBytes ?? 0) - (a.rxBytes ?? 0) - (a.txBytes ?? 0)
      if (d !== 0) return d
    }
    if (order.value === 'new' && a.new !== b.new) return a.new ? -1 : 1
    if (order.value === 'new' && a.online !== b.online) return a.online ? -1 : 1
    return byName(a, b)
  })
})

// Without a radio there is no "Wi-Fi" filter at all, not a zero (artboard
// Dev-Box, D-20).
const choices = computed(() => [
  {
    label: t('dev.orderLabel'),
    model: order,
    options: [
      { value: 'name', label: t('dev.sortName') },
      { value: 'new', label: t('dev.sortNew') },
      ...(traffic.value ? [{ value: 'traffic', label: t('dev.sortTraffic') }] : []),
    ],
  },
  {
    label: t('dev.filterLabel'),
    model: filter,
    options: (['all', 'wifi', 'cable', 'away'] as const)
      .filter((f) => f !== 'wifi' || hasRadio.value)
      .map((f) => ({ value: f, label: t(`dev.${f}`, { n: counts.value[f] }) })),
  },
])

// Pages instead of an endless feed for a smart home with forty devices
// (artboard Dev-Many). Twenty fit a laptop screen without scrolling past the
// summary twice.
const PAGE = 20
const page = ref(1)
watch([filter, query, order], () => {
  page.value = 1
})
const paged = computed(() => shown.value.slice((page.value - 1) * PAGE, page.value * PAGE))

// --- naming, "known", forgetting -----------------------------------------

const editing = ref('')
const draftName = ref('')
const rowError = ref<Record<string, string>>({})
const saving = ref('')

async function startRename(d: Device) {
  editing.value = d.mac
  draftName.value = d.name ?? ''
  rowError.value = {}
  await nextTick()
  focusName()
}
const focusName = () => document.getElementById(`name-${editing.value}`)?.focus()

function endRename() {
  const mac = editing.value
  editing.value = ''
  void focusMenu(mac)
}

/** Back to the row's «⋯»: the menu item that opened a window is gone by the
 * time it closes, and the focus would fall to the page. */
let menuMac = ''
async function focusMenu(mac = menuMac) {
  await nextTick()
  document.querySelector<HTMLElement>(`[data-menu="${mac}"]`)?.focus()
}
/** The details can end in naming: then the field takes the focus. */
const detailsClosed = () => (editing.value ? focusName() : focusMenu())
/** Opened over the details, a window gives the focus back to them by itself. */
const overClosed = () => details.value === null && focusMenu()

function explain(e: unknown): string {
  if (e instanceof ApiError && e.status === 409) return t('dev.tooMany')
  if (e instanceof ApiError && e.fields.name) {
    return `${t('dev.badName')} — ${t('dev.deviceSaid', { detail: e.fields.name })}`
  }
  return e instanceof Error ? e.message : String(e)
}

async function act(mac: string, run: () => Promise<void>) {
  saving.value = mac
  rowError.value = {}
  try {
    await run()
    await load()
    return true
  } catch (e) {
    rowError.value[mac] = explain(e)
    return false
  } finally {
    saving.value = ''
  }
}

async function saveName(d: Device) {
  if (await act(d.mac, () => api.nameDevice(d.mac, draftName.value))) endRename()
}

/** On the press, not the release: the release may belong to the Enter that
 * chose "Name it" in the menu. */
function enterName(d: Device, e: Event) {
  if (e instanceof KeyboardEvent && !e.isComposing) void saveName(d)
}

const know = (d: Device) => act(d.mac, () => api.markDevicesKnown([d.mac]))
const knowAll = () => act('*', () => api.markDevicesKnown(newOnes.value.map((d) => d.mac)))

async function forget(d: Device) {
  if (await act(d.mac, () => api.forgetDevice(d.mac))) details.value = null
}

// --- reserving an address (through the apply bar) ------------------------

async function pin(d: Device) {
  await act(d.mac, async () => {
    await api.stageReservation({ mac: d.mac, ip: ipv4(d) })
  })
  await refreshStaged()
}

/** The reservation's own entry is on the local-network reading, not on the
 * device: a device only says which address is reserved for it. */
async function unpin(d: Device) {
  await act(d.mac, async () => {
    const lan = await api.lan()
    const r = lan?.reserved?.find((x) => x.mac.toLowerCase() === d.mac && x.id)
    if (!r?.id) throw new Error(t('dev.unpin'))
    await api.removeReservation(r.id)
  })
  await refreshStaged()
}

// --- internet off and back on (through the apply bar, #53) ---------------

const canBlock = computed(() => !!list.value?.internetControl)
const blocking = ref<Device | null>(null)
const blockError = ref('')
const blockOpen = computed({
  get: () => blocking.value !== null,
  set: (v: boolean) => {
    if (!v) blocking.value = null
  },
})

function askBlock(d: Device) {
  blockError.value = ''
  blocking.value = d
}

async function stageInternet(d: Device, allowed: boolean): Promise<boolean> {
  saving.value = d.mac
  rowError.value = {}
  try {
    await api.stageDeviceInternet(d.mac, allowed)
    await Promise.all([load(), refreshStaged()])
    return true
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e)
    if (allowed) rowError.value[d.mac] = msg
    else blockError.value = msg
    return false
  } finally {
    saving.value = ''
  }
}

// --- waking (at once, #55) ------------------------------------------------

const canWake = computed(() => !!list.value?.wakeControl)
const traffic = computed(() => list.value?.traffic ?? null)
const inetCol = computed(() => canBlock.value || !!traffic.value)
const trafficLine = (d: Device) =>
  t('dev.rxtx', { rx: fmtTraffic(d.rxBytes), tx: fmtTraffic(d.txBytes) })
const trafficSince = computed(() => {
  const tr = traffic.value
  if (!tr) return ''
  return tr.sinceBoot
    ? t('dev.trafficSinceBoot')
    : t('dev.trafficSinceLast', { ago: fmtDuration(tr.sinceSec) })
})
const rowNote = ref<Record<string, string>>({})
/** Worth offering: not heard now, and not a device that sleeps on Wi-Fi. */
const wakeable = (d: Device) => !d.online && d.link.kind !== 'wifi'
const wifiAsleep = (d: Device) => !d.online && d.link.kind === 'wifi'

async function wake(d: Device) {
  saving.value = d.mac
  rowError.value = {}
  rowNote.value = {}
  try {
    await api.wakeDevice(d.mac)
    rowNote.value[d.mac] = t('dev.wakeSent')
  } catch (e) {
    rowError.value[d.mac] = e instanceof Error ? e.message : String(e)
  } finally {
    saving.value = ''
  }
}

// --- schedule (through the apply bar, #54) -------------------------------

const clock = computed(() => list.value?.clock ?? null)
const scheduling = ref<Device | null>(null)
const schedForm = ref<{ days: string[]; from: string; to: string }>({
  days: [],
  from: '22:00',
  to: '07:00',
})
const schedError = ref('')
const schedOpen = computed({
  get: () => scheduling.value !== null,
  set: (v: boolean) => {
    if (!v) scheduling.value = null
  },
})

function askSchedule(d: Device) {
  schedError.value = ''
  schedForm.value = d.schedule
    ? { days: [...(d.schedule.days ?? [])], from: d.schedule.from, to: d.schedule.to }
    : { days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '22:00', to: '07:00' }
  scheduling.value = d
}

function toggleDay(day: string) {
  const days = schedForm.value.days
  schedForm.value.days = days.includes(day) ? days.filter((d) => d !== day) : [...days, day]
}

async function saveSchedule(remove: boolean) {
  const d = scheduling.value
  if (!d) return
  saving.value = d.mac
  schedError.value = ''
  try {
    if (remove) await api.removeDeviceSchedule(d.mac)
    else await api.stageDeviceSchedule(d.mac, schedForm.value)
    await Promise.all([load(), refreshStaged()])
    scheduling.value = null
  } catch (e) {
    schedError.value =
      e instanceof ApiError && Object.keys(e.fields).length
        ? `${e.message} — ${Object.values(e.fields).join('; ')}`
        : e instanceof Error
          ? e.message
          : String(e)
  } finally {
    saving.value = ''
  }
}

/** The "Internet" cell: a tag and, under it, what happens next. */
function inet(d: Device): { tag: string; type: '' | 'danger' | 'info'; cap: string } {
  if (d.internet === 'blocked') return { tag: t('dev.inetOffTag'), type: 'danger', cap: '' }
  if (d.internet === 'scheduled') {
    if (!clock.value?.synced)
      return { tag: t('dev.schedTag'), type: 'info', cap: t('dev.schedNoSync') }
    if (d.offBySchedule) {
      return {
        tag: t('dev.schedOffTag'),
        type: 'danger',
        cap: d.scheduleChangeAt ? t('dev.schedBackAt', { at: d.scheduleChangeAt }) : '',
      }
    }
    return {
      tag: t('dev.schedTag'),
      type: 'info',
      cap: d.scheduleChangeAt ? t('dev.schedOnNow', { at: d.scheduleChangeAt }) : '',
    }
  }
  return { tag: '', type: '', cap: t('dev.inetYes') }
}

async function confirmBlock() {
  const d = blocking.value
  if (d && (await stageInternet(d, false))) blocking.value = null
}

async function onMenu(d: Device, cmd: string) {
  menuMac = d.mac
  if (cmd === 'rename') return startRename(d)
  if (cmd === 'details') {
    details.value = d.mac
    return
  }
  if (cmd === 'inetOff') return askBlock(d)
  if (cmd === 'schedule') return askSchedule(d)
  if (cmd === 'know') await know(d)
  else if (cmd === 'pin') await pin(d)
  else if (cmd === 'unpin') await unpin(d)
  else if (cmd === 'inetOn') await stageInternet(d, true)
  else if (cmd === 'wake') await wake(d)
  void focusMenu()
}

// --- details --------------------------------------------------------------

const details = ref<string | null>(null)
const detailed = computed(() => devices.value.find((d) => d.mac === details.value) ?? null)
const detailsOpen = computed({
  get: () => details.value !== null,
  set: (v: boolean) => {
    if (!v) details.value = null
  },
})

// Remembered by the panel = there is something to forget.
const remembered = (d: Device) => !!d.name || !d.new
</script>

<template>
  <section class="vb-dev">
    <header class="vb-dev__head">
      <h1>{{ t('dev.title') }}</h1>
      <el-tag v-if="stale && dataFrom" size="small" type="info">
        {{ t('shell.dataFrom', { time: dataFrom }) }}
      </el-tag>
    </header>

    <el-card v-if="!loaded" shadow="never">
      <el-skeleton :rows="4" animated />
    </el-card>

    <el-card v-else-if="unsupported" shadow="never">
      <el-empty :description="t('dev.unsupported')" />
    </el-card>

    <el-card v-else-if="noLAN" shadow="never">
      <el-empty :description="t('dev.none')">
        <p class="vb-dev__hint">{{ t('dev.noneHint') }}</p>
      </el-empty>
    </el-card>

    <div v-else-if="!list && loadError" class="vb-failed">
      <el-alert type="error" :closable="false" show-icon :title="t('dev.readError')" />
      <el-button size="small" @click="load">{{ t('dev.retry') }}</el-button>
      <details>
        <summary>{{ t('dev.details') }}</summary>
        <code>{{ t('dev.deviceSaid', { detail: loadError }) }}</code>
      </details>
    </div>

    <template v-else>
      <el-alert
        v-if="frozen"
        type="warning"
        :closable="false"
        show-icon
        :title="t('dev.stale')"
      />

      <!-- 1. The answer before the list: how many, how many new, how many
           nobody has named. -->
      <el-card v-if="devices.length" shadow="never">
        <div class="vb-dev__summary">
          <div class="vb-dev__stat">
            <strong>{{ onlineCount }}</strong>
            <span>{{ t('dev.onlineOf', { n: devices.length }) }}</span>
          </div>
          <div class="vb-dev__stat" :class="{ 'is-new': newOnes.length }">
            <strong>{{ newOnes.length }}</strong>
            <span>{{ t('dev.newCount') }}</span>
          </div>
          <div class="vb-dev__stat">
            <strong>{{ namelessCount }}</strong>
            <span>{{ t('dev.noNameCount') }}</span>
          </div>
          <el-button
            v-if="newOnes.length > 1"
            size="small"
            :loading="saving === '*'"
            :disabled="frozen"
            @click="knowAll"
          >
            {{ t('dev.knowAllNew') }}
          </el-button>
          <p class="vb-dev__hint">{{ t('dev.newHint') }}</p>
        </div>
        <p v-if="rowError['*']" class="vb-dev__err">{{ rowError['*'] }}</p>
      </el-card>

      <el-card v-if="devices.length === 0" shadow="never">
        <el-empty :image-size="44">
          <template #image><VbIcon name="dev" class="vb-dev__emptyico" /></template>
          <template #description><strong>{{ t('dev.empty') }}</strong></template>
          <p class="vb-dev__hint">{{ t('dev.emptyHint') }}</p>
        </el-empty>
      </el-card>

      <!-- 2. The list. A grid of rows that turns into cards on a phone, the
           same markup as the local network screen's list (#33). -->
      <template v-else>
        <div class="vb-dev__tools">
          <el-input
            v-model="query"
            clearable
            :placeholder="t('dev.search')"
            class="vb-dev__search"
          >
            <template #prefix><VbIcon name="search" size="sm" /></template>
          </el-input>
          <!-- The same two choices: tracks where there is room, lists on a
               phone (artboard Dev-360). -->
          <template v-for="c in choices" :key="c.label">
            <el-radio-group v-model="c.model.value" class="vb-dev__track" :aria-label="c.label">
              <el-radio-button v-for="o in c.options" :key="o.value" :value="o.value">{{ o.label }}</el-radio-button>
            </el-radio-group>
            <label class="vb-dev__pick">
              <span class="vb-dev__label">{{ c.label }}</span>
              <el-select v-model="c.model.value" :aria-label="c.label">
                <el-option v-for="o in c.options" :key="o.value" :value="o.value" :label="o.label" />
              </el-select>
            </label>
          </template>
          <p v-if="query.trim()" class="vb-dev__hint vb-dev__found" role="status">
            {{ t('dev.found', { n: shown.length, total: devices.length }) }}
          </p>
        </div>

        <el-card shadow="never" class="vb-dev__card">
          <div class="vb-dev__list" role="table">
            <div class="vb-dev__row vb-dev__row--th" role="row">
              <span>{{ t('dev.colDevice') }}</span>
              <span>{{ t('dev.colLink') }}</span>
              <span>{{ t('dev.colAddress') }}</span>
              <span v-if="inetCol">{{ traffic ? t('dev.colInternetTraffic') : t('dev.colInternet') }}</span>
              <span />
            </div>
            <div
              v-for="d in paged"
              :key="d.mac"
              class="vb-dev__row"
              :class="{ 'is-new': d.new, 'is-off': !d.online, 'has-inet': inetCol }"
              role="row"
            >
              <!-- Naming happens in the row itself (artboard Dev-Actions 1). -->
              <template v-if="editing === d.mac">
                <div class="vb-dev__edit">
                  <p class="vb-dev__name vb-dev__hint">
                    <strong :class="{ 'vb-mono': !d.name && d.reportedName }">{{ displayName(d) || t('dev.noName') }}</strong>
                    <el-tag v-if="d.new" size="small">{{ t('dev.isNew') }}</el-tag>
                    {{ linkText(d, false) }} · <span class="vb-mono">{{ ipv4(d) || d.mac }}</span>
                  </p>
                  <label :for="`name-${d.mac}`" class="vb-dev__label">{{ t('dev.nameLabel') }}</label>
                  <div class="vb-dev__field">
                    <el-input
                      :id="`name-${d.mac}`"
                      v-model="draftName"
                      maxlength="64"
                      :placeholder="displayName(d) || t('dev.namePlaceholder')"
                      @keydown.enter="enterName(d, $event)"
                      @keyup.esc="endRename"
                    />
                    <el-button @click="endRename">{{ t('dev.cancel') }}</el-button>
                    <el-button
                      type="primary"
                      :loading="saving === d.mac"
                      @click="saveName(d)"
                    >
                      {{ t('dev.save') }}
                    </el-button>
                  </div>
                  <p class="vb-dev__hint">{{ t('dev.nameHint') }} {{ t('dev.nameSaveHint') }}</p>
                  <p v-if="rowError[d.mac]" class="vb-dev__err">{{ rowError[d.mac] }}</p>
                </div>
              </template>
              <template v-else>
                <span class="vb-dev__cell--dev">
                  <span class="vb-dev__name">
                    <strong v-if="d.name">{{ d.name }}</strong>
                    <strong v-else-if="d.reportedName" class="vb-dev__muted vb-mono">{{ d.reportedName }}</strong>
                    <strong v-else class="vb-dev__muted">{{ t('dev.noName') }}</strong>
                    <el-tag v-if="d.new" size="small">{{ t('dev.isNew') }}</el-tag>
                    <el-tag v-if="d.privateAddress" size="small" type="info">
                      <VbIcon name="eye" size="sm" class="vb-dev__tagico" />{{ t('dev.private') }}
                    </el-tag>
                    <el-tag v-if="d.here" size="small" type="info">{{ t('dev.here') }}</el-tag>
                  </span>
                  <span v-if="!d.name && d.reportedName" class="vb-dev__muted vb-dev__small">
                    {{ t('dev.reported') }}
                  </span>
                  <span v-else-if="d.name && d.reportedName && d.reportedName !== d.name" class="vb-dev__muted vb-dev__small">
                    {{ t('dev.dReported') }}: {{ d.reportedName }}
                  </span>
                </span>
                <span class="vb-dev__cell--link" :class="{ 'vb-dev__muted': !d.online }">
                  <VbIcon
                    v-if="d.online"
                    :name="linkIcon(d)"
                    size="sm"
                    :class="linkIcon(d) === 'wifi-weak' ? 'vb-dev__weak' : 'vb-dev__muted'"
                  />
                  {{ linkText(d) }}
                </span>
                <span class="vb-dev__cell--addr">
                  <span v-if="ipv4(d) || ipv6(d)[0]" class="vb-mono">{{ ipv4(d) || ipv6(d)[0] }}</span>
                  <span v-else class="vb-dev__muted">{{ t('dev.noAddress') }}</span>
                  <span class="vb-mono vb-dev__muted vb-dev__small">{{ d.mac }}</span>
                  <span v-if="d.reservedIp" class="vb-dev__muted vb-dev__small">{{ t('dev.pinned') }}</span>
                </span>
                <span v-if="inetCol" class="vb-dev__cell--inet">
                  <span v-if="canBlock" class="vb-dev__cell--dev">
                    <el-tag v-if="inet(d).tag" size="small" :type="inet(d).type || undefined">
                      <VbIcon :name="d.internet === 'blocked' ? 'ban' : 'calendar'" size="sm" class="vb-dev__tagico" />{{ inet(d).tag }}
                    </el-tag>
                    <span
                      v-if="inet(d).cap"
                      :class="[
                        { 'vb-dev__small': inet(d).tag },
                        d.schedule && !clock?.synced ? 'vb-dev__weak' : 'vb-dev__muted',
                      ]"
                    >
                      {{ inet(d).cap }}
                    </span>
                  </span>
                  <span v-if="traffic" class="vb-dev__traffic vb-dev__muted vb-mono">{{ trafficLine(d) }}</span>
                </span>
                <span class="vb-dev__acts">
                  <!-- One main action in a row: naming, where there is no name
                       yet (artboard Dev-Main). The rest are in the menu. -->
                  <el-button
                    v-if="!d.name"
                    size="small"
                    :disabled="frozen"
                    @click="startRename(d)"
                  >
                    <VbIcon name="edit" size="sm" class="vb-dev__btnico" />
                    {{ t('dev.giveName') }}
                  </el-button>
                  <el-dropdown trigger="click" :disabled="frozen" @command="(c: string) => onMenu(d, c)">
                    <el-button :data-menu="d.mac" size="small" text :aria-label="t('dev.more')" :loading="saving === d.mac">
                      ⋯
                    </el-button>
                    <template #dropdown>
                      <el-dropdown-menu>
                        <el-dropdown-item command="rename">
                          <VbIcon name="edit" size="sm" class="vb-dev__btnico" />{{ d.name ? t('dev.rename') : t('dev.giveName') }}
                        </el-dropdown-item>
                        <el-dropdown-item v-if="d.new" command="know">
                          <VbIcon name="check" size="sm" class="vb-dev__btnico" />{{ t('dev.know') }}
                        </el-dropdown-item>
                        <template v-if="canBlock">
                          <el-dropdown-item
                            v-if="d.internet === 'blocked'"
                            command="inetOn"
                            :disabled="busy"
                            divided
                          >
                            <VbIcon name="globe" size="sm" class="vb-dev__btnico" />{{ t('dev.inetOn') }}
                          </el-dropdown-item>
                          <el-dropdown-item v-else command="inetOff" :disabled="busy" divided>
                            <VbIcon name="ban" size="sm" class="vb-dev__btnico" />{{ t('dev.inetOff') }}
                          </el-dropdown-item>
                          <el-dropdown-item command="schedule" :disabled="busy">
                            <VbIcon name="calendar" size="sm" class="vb-dev__btnico" />{{ d.schedule ? t('dev.scheduleEdit') : t('dev.schedule') }}
                          </el-dropdown-item>
                        </template>
                        <el-dropdown-item v-if="d.reservedIp" command="unpin" :disabled="busy" :divided="!canBlock">
                          <VbIcon name="node" size="sm" class="vb-dev__btnico" />{{ t('dev.unpin') }}
                        </el-dropdown-item>
                        <el-dropdown-item v-else-if="ipv4(d)" command="pin" :disabled="busy" :divided="!canBlock">
                          <VbIcon name="node" size="sm" class="vb-dev__btnico" />{{ t('dev.pin') }}
                        </el-dropdown-item>
                        <el-dropdown-item v-if="canWake && wakeable(d)" command="wake">
                          <VbIcon name="out" size="sm" class="vb-dev__btnico" />{{ t('dev.wake') }}
                        </el-dropdown-item>
                        <el-dropdown-item v-else-if="canWake && wifiAsleep(d)" disabled>
                          <VbIcon name="out" size="sm" class="vb-dev__btnico" />{{ t('dev.wakeWifi') }}
                        </el-dropdown-item>
                        <el-dropdown-item command="details" divided>
                          <VbIcon name="info" size="sm" class="vb-dev__btnico" />{{ t('dev.details') }}
                        </el-dropdown-item>
                      </el-dropdown-menu>
                    </template>
                  </el-dropdown>
                  <p v-if="rowError[d.mac]" class="vb-dev__err">{{ rowError[d.mac] }}</p>
                  <p v-if="rowNote[d.mac]" class="vb-dev__hint vb-dev__note">{{ rowNote[d.mac] }}</p>
                </span>
              </template>
            </div>
          </div>

          <div v-if="shown.length > PAGE" class="vb-dev__pager">
            <span class="vb-dev__hint">
              {{
                t('dev.page', {
                  from: (page - 1) * PAGE + 1,
                  to: Math.min(page * PAGE, shown.length),
                  total: shown.length,
                })
              }}
            </span>
            <el-pagination
              v-model:current-page="page"
              layout="prev, pager, next"
              :page-size="PAGE"
              :total="shown.length"
            />
          </div>
          <p v-if="list" class="vb-dev__hint vb-dev__foot">
            {{ t('dev.watching', { ago: fmtAgo(list.watchingSec) }) }}
            <template v-if="trafficSince"> {{ trafficSince }}</template>
          </p>
          <el-alert
            v-if="traffic?.partial"
            type="warning"
            :closable="false"
            show-icon
            :title="t('dev.trafficPartial')"
            class="vb-dev__partial"
          />
        </el-card>
      </template>
    </template>

    <el-dialog
      v-model="detailsOpen"
      :title="detailed ? displayName(detailed) || t('dev.noName') : ''"
      width="min(560px, 94vw)"
      append-to-body
      @closed="detailsClosed"
    >
      <template v-if="detailed">
        <p v-if="detailed.privateAddress || detailed.here" class="vb-dev__name vb-dev__who">
          <el-tag v-if="detailed.privateAddress" size="small" type="info">
            <VbIcon name="eye" size="sm" class="vb-dev__tagico" />{{ t('dev.private') }}
          </el-tag>
          <el-tag v-if="detailed.here" size="small" type="info">{{ t('dev.here') }}</el-tag>
        </p>
        <dl class="vb-facts vb-dev__facts">
          <div>
            <dt>{{ t('dev.dAddress') }}</dt>
            <dd class="vb-mono">{{ ipv4(detailed) || '—' }}</dd>
          </div>
          <div v-if="ipv6(detailed).length">
            <dt>{{ t('dev.dIPv6') }}</dt>
            <dd class="vb-mono">
              <span v-for="ip in ipv6(detailed)" :key="ip" class="vb-dev__line">{{ ip }}</span>
            </dd>
          </div>
          <div>
            <dt>{{ t('dev.dMac') }}</dt>
            <dd class="vb-mono vb-dev__mac">{{ detailed.mac }}</dd>
          </div>
          <div v-if="detailed.reportedName">
            <dt>{{ t('dev.dReported') }}</dt>
            <dd>{{ detailed.reportedName }}</dd>
          </div>
          <div>
            <dt>{{ detailed.online ? t('dev.dLink') : t('dev.dSeen') }}</dt>
            <dd>{{ linkText(detailed, false) }}</dd>
          </div>
          <div v-if="detailed.online && detailed.link.signalDbm">
            <dt>{{ t('dev.dSignal') }}</dt>
            <dd>
              {{
                t('dev.dSignalValue', {
                  word: signalWord(detailed.link.signalDbm),
                  dbm: String(detailed.link.signalDbm).replace('-', '−'),
                })
              }}
            </dd>
          </div>
          <div v-if="detailed.reservedIp">
            <dt>{{ t('dev.dReserved') }}</dt>
            <dd class="vb-mono">{{ detailed.reservedIp }}</dd>
          </div>
          <div>
            <dt>{{ t('dev.dInternet') }}</dt>
            <dd>
              {{ detailed.internet === 'blocked' ? t('dev.dInternetOff') : t('dev.dInternetOn') }}
            </dd>
          </div>
          <div v-if="detailed.schedule">
            <dt>{{ t('dev.dSchedule') }}</dt>
            <dd>{{ scheduleWords(t, detailed.schedule) }}</dd>
          </div>
        </dl>
        <el-alert
          v-if="detailed.privateAddress"
          type="warning"
          :closable="false"
          show-icon
          :title="t('dev.privateHint')"
          class="vb-dev__alert"
        >
          <template #icon><VbIcon name="eye" size="sm" /></template>
        </el-alert>
        <div class="vb-dev__actions">
          <el-button size="small" :disabled="frozen" @click="startRename(detailed); details = null">
            <VbIcon name="edit" size="sm" class="vb-dev__btnico" />{{ detailed.name ? t('dev.rename') : t('dev.giveName') }}
          </el-button>
          <template v-if="canBlock">
            <el-button
              v-if="detailed.internet === 'blocked'"
              size="small"
              :disabled="frozen || busy"
              :loading="saving === detailed.mac"
              @click="stageInternet(detailed, true)"
            >
              <VbIcon name="globe" size="sm" class="vb-dev__btnico" />{{ t('dev.inetOn') }}
            </el-button>
            <el-button v-else size="small" :disabled="frozen || busy" @click="askBlock(detailed)">
              <VbIcon name="ban" size="sm" class="vb-dev__btnico" />{{ t('dev.inetOff') }}
            </el-button>
            <el-button size="small" :disabled="frozen || busy" @click="askSchedule(detailed)">
              <VbIcon name="calendar" size="sm" class="vb-dev__btnico" />{{ detailed.schedule ? t('dev.scheduleEdit') : t('dev.schedule') }}
            </el-button>
          </template>
          <el-button
            v-if="canWake && wakeable(detailed)"
            size="small"
            :disabled="frozen"
            :loading="saving === detailed.mac"
            @click="wake(detailed)"
          >
            <VbIcon name="out" size="sm" class="vb-dev__btnico" />{{ t('dev.wake') }}
          </el-button>
          <el-button
            v-if="remembered(detailed)"
            size="small"
            :disabled="frozen"
            :loading="saving === detailed.mac"
            @click="forget(detailed)"
          >
            {{ t('dev.forget') }}
          </el-button>
        </div>
        <p v-if="remembered(detailed)" class="vb-dev__hint">{{ t('dev.forgetHint') }}</p>
        <el-alert
          v-if="canWake && wifiAsleep(detailed)"
          type="warning"
          :closable="false"
          show-icon
          :title="t('dev.wakeWifiHint')"
          class="vb-dev__alert"
        />
        <el-alert
          v-if="rowNote[detailed.mac]"
          type="success"
          :closable="false"
          show-icon
          :title="rowNote[detailed.mac]"
          class="vb-dev__alert"
        />
        <p v-if="rowError[detailed.mac]" class="vb-dev__err">{{ rowError[detailed.mac] }}</p>
      </template>
    </el-dialog>

    <!-- Turning internet off says where it stops BEFORE the apply bar
         (D-88, design 08 §3 and §6): the boundary, a private address that
         may slip out of the block, and "this is the device you are on". -->
    <el-dialog
      v-model="blockOpen"
      width="min(560px, 94vw)"
      append-to-body
      @closed="overClosed"
    >
      <template #header="{ titleId, titleClass }">
        <span :id="titleId" role="heading" aria-level="2" :class="titleClass">
          {{ t('dev.blockTitle') }}<span v-if="blocking" class="vb-sr">: {{ displayName(blocking) || blocking.mac }}</span>
        </span>
      </template>
      <template v-if="blocking">
        <p class="vb-dev__name vb-dev__who">
          <strong>{{ displayName(blocking) || blocking.mac }}</strong>
          <el-tag v-if="blocking.privateAddress" size="small" type="info">
            <VbIcon name="eye" size="sm" class="vb-dev__tagico" />{{ t('dev.private') }}
          </el-tag>
          <el-tag v-if="blocking.here" size="small" type="info">{{ t('dev.here') }}</el-tag>
        </p>
        <el-alert
          v-if="blocking.here"
          type="warning"
          :closable="false"
          show-icon
          :title="t('dev.blockHere')"
          class="vb-dev__alert"
        />
        <el-alert
          v-if="blocking.privateAddress"
          type="warning"
          :closable="false"
          show-icon
          :title="t('dev.blockPrivate')"
          class="vb-dev__alert"
        >
          <template #icon><VbIcon name="eye" size="sm" /></template>
        </el-alert>
        <el-alert type="info" :closable="false" show-icon :title="t('dev.blockBoundary')" class="vb-dev__alert" />
        <p class="vb-dev__hint">{{ t('dev.blockApplyHint') }}</p>
        <p v-if="blockError" class="vb-dev__err">{{ blockError }}</p>
      </template>
      <template #footer>
        <div class="vb-dev__dlgfoot">
          <el-button @click="blocking = null">{{ t('dev.cancel') }}</el-button>
          <el-button
            type="primary"
            :loading="!!blocking && saving === blocking.mac"
            :disabled="busy"
            @click="confirmBlock"
          >
            <VbIcon name="ban" size="sm" class="vb-dev__btnico" />{{ t('dev.blockConfirm') }}
          </el-button>
        </div>
      </template>
    </el-dialog>

    <!-- The schedule (artboard Dev-Schedule): days as buttons, "from — to",
         the router's clock beside it (D-89, D-98). -->
    <el-dialog
      v-model="schedOpen"
      width="min(560px, 94vw)"
      append-to-body
      @closed="overClosed"
    >
      <template #header="{ titleId, titleClass }">
        <span :id="titleId" role="heading" aria-level="2" :class="titleClass">
          {{ t('dev.schedTitle') }}<span v-if="scheduling" class="vb-sr">: {{ displayName(scheduling) || scheduling.mac }}</span>
        </span>
      </template>
      <template v-if="scheduling">
        <p class="vb-dev__name vb-dev__who">
          <strong>{{ displayName(scheduling) || scheduling.mac }}</strong>
          <el-tag v-if="scheduling.privateAddress" size="small" type="info">
            <VbIcon name="eye" size="sm" class="vb-dev__tagico" />{{ t('dev.private') }}
          </el-tag>
          <el-tag v-if="scheduling.here" size="small" type="info">{{ t('dev.here') }}</el-tag>
        </p>
        <p class="vb-dev__label">{{ t('dev.schedDays') }}</p>
        <div class="vb-dev__days" role="group" :aria-label="t('dev.schedDays')">
          <el-button
            v-for="day in WEEKDAYS"
            :key="day"
            size="small"
            :type="schedForm.days.includes(day) ? 'primary' : ''"
            :aria-pressed="schedForm.days.includes(day)"
            @click="toggleDay(day)"
          >
            {{ t(`dev.days.short.${day}`) }}
          </el-button>
        </div>
        <p class="vb-dev__label">{{ t('dev.schedFromTo') }}</p>
        <div class="vb-dev__times">
          <el-time-select
            v-model="schedForm.from"
            :aria-label="t('dev.schedFrom')"
            start="00:00"
            step="00:15"
            end="23:45"
            :clearable="false"
            class="vb-dev__time"
          />
          <span class="vb-dev__muted">—</span>
          <el-time-select
            v-model="schedForm.to"
            :aria-label="t('dev.schedTo')"
            start="00:00"
            step="00:15"
            end="23:45"
            :clearable="false"
            class="vb-dev__time"
          />
          <span v-if="overnight(schedForm)" class="vb-dev__hint">
            {{ t('dev.schedNextMorning', { to: schedForm.to }) }}
          </span>
        </div>
        <el-alert
          v-if="clock"
          :type="clock.synced ? 'info' : 'warning'"
          :closable="false"
          show-icon
          :title="t(clock.synced ? 'dev.schedClockOk' : 'dev.schedClockNo', { now: clock.now, tz: clock.timezone || 'UTC' })"
          :description="clock.synced ? '' : t('dev.schedClockNoText', { now: clock.now, tz: clock.timezone || 'UTC' })"
          class="vb-dev__alert"
        >
          <template #icon><VbIcon name="clock" size="sm" /></template>
        </el-alert>
        <el-alert
          v-if="scheduling.internet === 'blocked'"
          type="info"
          :closable="false"
          show-icon
          :title="t('dev.schedBlocked')"
          class="vb-dev__alert"
        />
        <el-alert
          v-if="scheduling.privateAddress"
          type="info"
          :closable="false"
          show-icon
          :title="t('dev.schedPrivate')"
          class="vb-dev__alert"
        />
        <p class="vb-dev__hint">{{ t('dev.schedHint') }}</p>
        <p class="vb-dev__hint">{{ t('dev.schedApplyHint') }}</p>
        <p v-if="schedError" class="vb-dev__err">{{ schedError }}</p>
      </template>
      <template #footer>
        <div class="vb-dev__dlgfoot">
          <el-button
            v-if="scheduling?.schedule"
            :disabled="busy"
            :loading="!!scheduling && saving === scheduling.mac"
            @click="saveSchedule(true)"
          >
            {{ t('dev.schedRemove') }}
          </el-button>
          <span class="vb-dev__grow" />
          <el-button @click="scheduling = null">{{ t('dev.cancel') }}</el-button>
          <el-button
            type="primary"
            :disabled="busy || !schedForm.days.length"
            :loading="!!scheduling && saving === scheduling.mac"
            @click="saveSchedule(false)"
          >
            {{ t('dev.schedSave') }}
          </el-button>
        </div>
      </template>
    </el-dialog>
  </section>
</template>

<style scoped>
.vb-dev {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.vb-dev__head {
  display: flex;
  gap: 12px;
  align-items: center;
  flex-wrap: wrap;
}
.vb-dev__head h1 {
  margin: 0;
  font-size: 22px;
}
.vb-dev__summary {
  display: flex;
  gap: 12px 32px;
  align-items: center;
  flex-wrap: wrap;
}
.vb-dev__summary .vb-dev__hint {
  flex: 1 1 320px;
  margin: 0;
}
.vb-dev__stat {
  display: flex;
  gap: 8px;
  align-items: baseline;
}
.vb-dev__stat strong {
  font-size: 26px;
  font-weight: 600;
  line-height: 36px;
}
.vb-dev__stat span {
  color: var(--vb-muted);
}
.vb-dev__stat.is-new strong {
  color: var(--vb-accent-ink);
}
.vb-dev__hint {
  margin: 8px 0 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--el-text-color-secondary);
}
.vb-dev__err {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--el-color-error);
  white-space: normal;
}
.vb-dev__muted,
.vb-dev__name .vb-dev__muted {
  color: var(--vb-muted);
}
.vb-dev__weak {
  color: var(--el-color-warning);
}
.vb-dev__tagico {
  margin-right: 8px;
  vertical-align: -2px;
}
.vb-dev__small {
  font-size: 12px;
}
.vb-dev__emptyico.vb-dev__emptyico {
  font-size: 40px;
}
.vb-dev__emptyico :deep(svg) {
  color: var(--vb-muted);
}
.vb-dev__btnico {
  margin-right: 8px;
}
.vb-dev__tools {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
}
.vb-dev__search {
  --el-input-bg-color: var(--vb-surface-2);
  --el-input-border-color: var(--vb-border);

  width: 320px;
}
.vb-dev__pick {
  display: none;
}
.vb-dev__card.vb-dev__card :deep(.el-card__body) {
  padding: 4px 0 0;
}
.vb-dev__found {
  flex-basis: 100%;
  margin: 0;
}
.vb-dev__foot {
  margin: 0;
  padding: 16px;
}
.vb-dev__partial {
  width: auto;
  margin: 0 16px 16px;
}
.vb-dev__list {
  display: flex;
  flex-direction: column;
  font-size: 13px;
  container-type: inline-size;
}
.vb-dev__row {
  display: grid;
  grid-template-columns: minmax(200px, 1.5fr) minmax(190px, 1.2fr) 140px 168px;
  align-items: center;
  gap: 8px 16px;
  padding: 8px 16px;
  border-bottom: 1px solid var(--el-border-color-lighter);
}
.vb-dev__row--th {
  font-size: 12px;
  font-weight: 600;
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: var(--vb-muted);
}
/* New devices are lit, as in the artboard: the question the screen answers
   first is "is anyone here I do not know". */
.vb-dev__row.is-new {
  background: var(--vb-accent-soft);
}
.vb-dev__list .vb-dev__row:has(.vb-dev__edit) {
  background: var(--vb-surface-2);
}
.vb-dev__row:last-child {
  border-bottom: 0;
}
.vb-dev__row.is-off strong,
.vb-dev__row.is-off .vb-dev__cell--addr {
  color: var(--vb-muted);
}
.vb-dev__cell--dev,
.vb-dev__cell--addr {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
/* An IPv6 address is up to 39 characters of monospace, more than the column
   holds: it wraps inside the cell instead of running over "Internet". */
.vb-dev__cell--addr {
  overflow-wrap: anywhere;
}
.vb-dev__name {
  display: flex;
  gap: 4px 8px;
  align-items: center;
  flex-wrap: wrap;
  min-width: 0;
  overflow-wrap: anywhere;
}
.vb-dev__name strong {
  font-weight: 600;
}
.vb-dev__name .vb-mono {
  font-weight: 400;
}
.vb-dev__who {
  margin: 0 0 12px;
  font-size: 14px;
}
.vb-dev__cell--link {
  display: flex;
  gap: 6px;
  align-items: center;
}
/* With the "Internet" column (#54): one more cell, the name keeps the most. */
.vb-dev__row.has-inet,
.vb-dev__list:has(.has-inet) .vb-dev__row--th {
  grid-template-columns: minmax(200px, 1.5fr) minmax(190px, 1.2fr) 140px minmax(190px, 1.15fr) 168px;
}
.vb-dev__cell--inet {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.vb-dev__cell--inet .el-tag {
  align-self: flex-start;
}
.vb-dev__days {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin: 4px 0 16px;
}
.vb-dev__days .el-button {
  min-width: 44px;
  text-transform: capitalize;
}
.vb-dev__days .el-button + .el-button,
.vb-dev__field .el-button + .el-button,
.vb-dev__actions .el-button + .el-button {
  margin-left: 0;
}
.vb-dev__times {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin: 4px 0 16px;
}
.vb-dev__time {
  width: 120px;
}
.vb-dev__dlgfoot {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  align-items: center;
  justify-content: flex-end;
}
.vb-dev__dlgfoot .el-button + .el-button {
  margin-left: 0;
}
.vb-dev__grow {
  flex: 1;
}
.vb-dev__note {
  flex-basis: 100%;
  margin: 0;
  text-align: right;
}
.vb-dev__acts {
  display: flex;
  gap: 4px;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
}
.vb-dev__acts .vb-dev__err {
  flex-basis: 100%;
}
.vb-dev__edit {
  grid-column: 1 / -1;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.vb-dev__edit .vb-dev__hint {
  margin: 0;
}
.vb-dev__field {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  justify-content: flex-end;
}
.vb-dev__field .el-input {
  flex: 1 1 260px;
}
.vb-dev__label {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
  line-height: 20px;
}
.vb-dev__actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
.vb-dev__pager {
  display: flex;
  justify-content: space-between;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 8px 16px 0;
}
.vb-dev__pager :deep(.el-pagination) {
  --el-pagination-button-width: 36px;
  --el-pagination-button-height: 36px;
  --el-pagination-border-radius: 8px;
}
.vb-dev__pager :deep(.el-pager li.is-active) {
  background: var(--vb-accent-soft);
  color: var(--vb-accent-ink);
}
/* A MAC address is compared to a sticker: it stays in one piece. */
.vb-dev__facts {
  grid-template-columns: repeat(auto-fit, minmax(164px, 1fr));
  column-gap: 12px;
}
.vb-dev__mac {
  white-space: nowrap;
}
.vb-facts + .vb-dev__alert,
.vb-facts + .vb-dev__actions,
.vb-dev__actions ~ .vb-dev__alert {
  margin-top: 16px;
}
.vb-dev__line {
  display: block;
}
.vb-dev__alert {
  margin-bottom: 12px;
}
@media (width <= 900px) {
  .vb-dev__pager :deep(.el-pagination) {
    --el-pagination-button-width: 44px;
    --el-pagination-button-height: 44px;
  }
}
/* The room is the list's, not the window's: the menu beside it takes its
   share. Below the full row at its narrowest a device takes two lines: who
   and how on the first, the address and the internet under them. */
@container (width < 1000px) {
  .vb-dev__row--th > :nth-child(2),
  .vb-dev__row--th > :nth-child(3) {
    display: none;
  }
  /* A fixed last column: every row is its own grid, and the actions differ.
     Through the list: the build folds the "Internet" rule above into one
     :is(), which takes the weight of its heavier selector. */
  .vb-dev__list .vb-dev__row {
    grid-template-columns: minmax(0, 1fr) 168px;
    row-gap: 4px;
  }
  .vb-dev__list .vb-dev__row.has-inet,
  .vb-dev__list:has(.has-inet) .vb-dev__row--th {
    grid-template-columns: minmax(0, 1.35fr) minmax(0, 1fr) 168px;
  }
  .vb-dev__row > .vb-dev__cell--dev,
  .vb-dev__cell--link,
  .vb-dev__cell--addr {
    grid-column: 1;
  }
  .vb-dev__cell--addr {
    flex-flow: row wrap;
    gap: 2px 12px;
    align-items: baseline;
  }
  .vb-dev__cell--inet {
    grid-area: 1 / 2 / span 3;
  }
  .vb-dev__acts {
    grid-area: 1 / -2 / span 3;
  }
  .vb-dev__traffic {
    font-size: 12px;
  }
}
/* A phone: every device a card, the action kept (artboard Dev-360). */
@media (width <= 700px) {
  .vb-dev__search,
  .vb-dev__pick {
    width: 100%;
  }
  .vb-dev__pick .el-select {
    margin-top: 4px;
  }
  .vb-dev__pick {
    display: block;
    flex: 1 1 0;
  }
  .vb-dev__tools > .vb-dev__track,
  .vb-dev__list .vb-dev__row.vb-dev__row--th {
    display: none;
  }
  .vb-dev__card.vb-dev__card {
    border: 0;
    background: none;
    box-shadow: none;
  }
  .vb-dev__list {
    gap: 12px;
  }
  .vb-dev__list .vb-dev__row {
    display: flex;
    flex-flow: row wrap;
    gap: 8px;
    padding: 12px;
    border: 1px solid var(--vb-border);
    border-radius: 12px;
    background: var(--vb-surface);
  }
  .vb-dev__list .vb-dev__row.is-new {
    border-color: var(--vb-accent-line);
    background: var(--vb-accent-soft);
  }
  .vb-dev__list .vb-dev__row.is-off {
    background: var(--vb-surface-2);
  }
  .vb-dev__name strong {
    font-size: 14px;
  }
  .vb-dev__row > .vb-dev__cell--dev,
  .vb-dev__cell--inet,
  .vb-dev__acts,
  .vb-dev__edit {
    width: 100%;
  }
  .vb-dev__cell--inet {
    flex-flow: row wrap;
    justify-content: space-between;
    align-items: center;
  }
  /* The way it is connected and the address share a line. */
  .vb-dev__cell--addr {
    display: contents;
  }
  .vb-dev__cell--addr > * {
    align-self: center;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .vb-dev__acts .el-dropdown {
    margin-left: auto;
  }
  .vb-dev__note {
    text-align: left;
  }
  .vb-dev__foot,
  .vb-dev__pager {
    padding-inline: 0;
  }
  .vb-dev__partial {
    margin-inline: 0;
  }
}
</style>
