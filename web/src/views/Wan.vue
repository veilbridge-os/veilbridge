<script setup lang="ts">
// The internet (uplink) screen, M3.4, built to the 04-Wan artboards.
//
// It writes to the system, and what it writes is the connection the operator
// is holding the panel over. So it is a form with a safety catch: nothing here
// applies anything. Saving produces a draft on the device; committing it is
// the apply bar's job, under a watchdog that undoes the change if nobody
// confirms the panel survived (D-14).
//
// Two things this screen deliberately does NOT do:
//   • validate values itself. The device is the one validator, and a second
//     copy of its rules here would drift from it. Refusals come back from the
//     device and are placed at the field they belong to.
//   • speak the operating system. Configuration keys live in the apply bar's
//     "technical details" and nowhere else (D-3).
//
// What may be said about the connection, and what the form starts from, is
// decided in lib/uplink.ts, where every case has a test.

import { ElMessageBox } from 'element-plus'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ApiError, api, type PathProbe, type WANStatus } from '@/api/client'
import VbIcon from '@/components/VbIcon.vue'
import { rendered } from '@/lib/draftReview'
import { useDuration } from '@/lib/duration'
import { askPath, type ProbeFailure } from '@/lib/probe'
import { type Field, headline, pathSaid, requestOf, sameField, uplinkRows } from '@/lib/uplink'
import {
  changedFields,
  type FormEvent,
  heldInterface,
  initialState,
  isTyped,
  reduce,
  toSend,
} from '@/lib/uplinkForm'
import { refreshApply, refreshStaged, submitDraft, useLive } from '@/stores/live'

const { t, locale } = useI18n()
const { review, draftPending, applyState, staged, capability, can, stale, lastUpdate } = useLive()
// How long a change will have to be confirmed, from the daemon (#29): the
// warning is read BEFORE Apply, so it cannot quote a number from the UI; until
// the daemon has said, the sentence that needs the number is not shown.
const windowSeconds = computed(() => applyState.value?.window_seconds ?? 0)
const { fmtDuration } = useDuration()

const wan = ref<WANStatus | null>(null)
/** "missing" is the router's own answer; a request that failed says nothing
 * about the uplink. */
const wanState = ref<'loading' | 'ok' | 'missing' | 'failed'>('loading')

// The uplink is not in the live stream: it changes when a person changes it,
// not three times a minute. Polling it slowly costs less than pushing it.
const SLOW_POLL_MS = 15_000
let poll = 0

async function load() {
  try {
    wan.value = await api.wan()
    wanState.value = wan.value ? 'ok' : 'missing'
  } catch {
    // The last known uplink stays; "there is none" is not kept without an answer.
    if (wanState.value !== 'ok') wanState.value = 'failed'
  }
}

// The way back when the uplink is what broke (#31): a cable into a local port
// and the router's address there. Read once; without a local network there is
// no such way, and the sentence is not shown.
const lanUrl = ref('')
async function loadLanWayBack() {
  try {
    const lan = await api.lan()
    const addr = lan?.interface?.ipv4?.[0]?.split('/')[0]
    const port = window.location.port ? `:${window.location.port}` : ''
    lanUrl.value = addr ? `${window.location.protocol}//${addr}${port}` : ''
  } catch {
    lanUrl.value = ''
  }
}

onMounted(() => {
  void load()
  void loadSettings()
  void loadLanWayBack()
  void refreshStaged()
  poll = window.setInterval(() => {
    void load()
    if (life.value.status !== 'ok' || life.value.outdated) void loadSettings()
  }, SLOW_POLL_MS)
})
onUnmounted(() => window.clearInterval(poll))

const iface = computed(() => wan.value?.interface)
const hasRoute = computed(() => !!(iface.value?.gateway || iface.value?.gateway6))
const candidates = computed(() => wan.value?.candidates ?? [])
// Ambiguity is shown, not resolved silently: on the x86 stand two interfaces
// really do carry a default route, and a panel that picks one without saying
// so teaches the operator to read the wrong connection's statistics.
const ambiguous = computed(() => candidates.value.length > 1)

const ipv6Addresses = computed(() => iface.value?.ipv6 ?? [])
const showIPv6 = computed(() => can('ipv6') && ipv6Addresses.value.length > 0)
const switchPorts = computed(() => capability('switch-ports')?.available === true)
const resolvers = computed(() => iface.value?.dns ?? [])

const PROTO: Record<string, string> = {
  dhcp: 'wan.protoDhcp',
  static: 'wan.protoStatic',
  pppoe: 'wan.protoPppoe',
}
const protoWord = computed(() => {
  const proto = iface.value?.proto ?? ''
  return PROTO[proto] ? t(PROTO[proto]) : proto || '—'
})

const dataFrom = computed(() =>
  lastUpdate.value
    ? lastUpdate.value.toLocaleTimeString(locale.value, { hour: '2-digit', minute: '2-digit' })
    : '',
)

// --- the check of the path ---

const probe = ref<PathProbe | null>(null)
const probedAt = ref('')
const probing = ref(false)
const probeError = ref<ProbeFailure | null>(null)

/** An answer about one connection is no proof about another. */
const identity = computed(() =>
  [iface.value?.name, iface.value?.ipv4?.join(), iface.value?.gateway].join('|'),
)
watch(identity, () => {
  probe.value = null
  probeError.value = null
})

async function runProbe() {
  probing.value = true
  probe.value = null
  probeError.value = null
  const asked = identity.value
  const { answer, failure } = await askPath('example.com', 'direct')
  if (identity.value !== asked) probeError.value = { key: 'wan.probeChanged' }
  else if (answer) {
    probe.value = answer
    probedAt.value = new Date().toLocaleTimeString(locale.value, {
      hour: '2-digit',
      minute: '2-digit',
    })
  } else if (failure) probeError.value = failure
  probing.value = false
}

const said = computed(() =>
  probe.value ? pathSaid(probe.value, iface.value, candidates.value.length) : null,
)
const head = computed(() =>
  headline({
    stale: stale.value,
    hasRoute: hasRoute.value,
    ambiguous: ambiguous.value,
    silent: said.value?.type === 'warning',
  }),
)

// --- the form ---

// While a change is live and unconfirmed the form is locked: a second draft on
// top of a running transaction is refused by the device, and the operator's
// values must not be lost to a rejected save.
const phase = computed(() => applyState.value?.phase ?? 'idle')
const busy = computed(() => phase.value === 'awaiting_confirm')

/** What happens to the form is decided in lib/uplinkForm.ts, event by event;
 * this screen only tells it what happened. */
const life = ref(initialState())
function tell(e: FormEvent) {
  life.value = reduce(life.value, e)
}
const form = computed(() => life.value.form)
const settings = computed(() => life.value.settings)
const dirty = computed(() => isTyped(life.value))
const unsent = computed(() => toSend(life.value).length > 0)
/** PPPoE with no password, here or on the router: some providers ask for none,
 * so it is said before saving and does not stop it. */
const noPassword = computed(
  () => form.value.proto === 'pppoe' && !form.value.password && !settings.value?.hasPassword,
)

/** Beside a field changed here and on the router meanwhile: what is there now.
 * The typed value stays, and it is for the person to choose. */
function movedText(f: Field): string {
  if (!life.value.moved.includes(f)) return ''
  if (f !== 'proto' && sameField(form.value, life.value.base, f)) return ''
  const there = life.value.base
  let value = ''
  if (f === 'proto') value = there.proto ? t(PROTO[there.proto] as string) : ''
  else if (f === 'ownResolvers')
    value = t(there.ownResolvers ? 'wan.resolversOwn' : 'wan.resolversFromProvider')
  else if (f === 'dns') value = there.dns.filter(Boolean).join(', ')
  else value = there[f]
  return value ? t('wan.moved', { value }) : t('wan.movedGone')
}
/** Which fields moved, and to what: a new one stops a save once. */
const movedMark = () => JSON.stringify(life.value.moved.map((f) => [f, life.value.base[f]]))
const drafted = computed(() =>
  settings.value ? uplinkRows(staged.value, settings.value.interface).length : 0,
)

/** What is set on the device, the draft included, and not what the connection
 * got: the provider's answers are no setting. A late answer is dropped. */
let asked = 0
async function loadSettings() {
  const mine = ++asked
  let event: FormEvent
  try {
    event = {
      type: 'read',
      answer: await api.wanSettings(heldInterface(life.value, drafted.value > 0)),
    }
  } catch {
    event = { type: 'readFailed' }
  }
  if (mine === asked) tell(event)
}

// Two sources and not one array: an array made anew is a change to Vue each
// time the state is told, the same as before or not.
watch(
  [() => applyState.value?.phase, () => applyState.value?.snapshot_id ?? ''],
  async ([now]) => {
    if (!now) return
    tell({ type: 'draftOver' })
    void load()
    await refreshStaged()
    if (!busy.value) await loadSettings()
  },
  { immediate: true },
)
// The draft was read again and is another one: dropped in the apply bar, or
// changed in another tab.
watch(
  () => JSON.stringify(staged.value.map((c) => [c.detail, c.to])),
  () => {
    if (saving.value || busy.value) return
    if (!drafted.value) tell({ type: 'draftOver' })
    void loadSettings()
  },
)
// The uplink became another connection, with settings of its own.
watch(
  () => iface.value?.name,
  (name) => {
    if (name && name !== settings.value?.interface) void loadSettings()
  },
)

function addResolver() {
  form.value.dns.push('')
}
function removeResolver(i: number) {
  form.value.dns.splice(i, 1)
  if (form.value.dns.length === 0) form.value.dns.push('')
}

const saving = ref(false)

// Refusals: one human sentence per field, plus exactly what the device said.
const refused = ref<Record<string, { text: string; tech: string }>>({})
const refusedCount = computed(() => Object.keys(refused.value).length)
const formError = ref('')
/** Not a refusal: the router has moved on, and the person is to look first. */
const stopped = ref<'' | 'wan.movedStop' | 'wan.typeMoved'>('')

/** A refusal names the field it belongs to: the device says which one, in
 * `errors[].location` (#28), and this screen only chooses the sentence to show
 * there. A refusal about no field, or about one this form does not show, stays
 * at form level rather than being pinned to the wrong input. */
const FIELD_MESSAGE: Record<string, string> = {
  address: 'wan.badAddress',
  netmask: 'wan.badNetmask',
  gateway: 'wan.badGateway',
  dns: 'wan.badResolver',
  username: 'wan.needUsername',
}

function placeRefusal(e: ApiError) {
  for (const [field, tech] of Object.entries(e.fields)) {
    const none = field === 'dns' && !form.value.dns.some((d) => d.trim())
    const key = none ? 'wan.needResolver' : FIELD_MESSAGE[field]
    if (key) refused.value[field] = { text: t(key), tech }
  }
  // The type was changed on the router, and what was sent is of the old one.
  if (e.fields.only) stopped.value = 'wan.typeMoved'
  // A refusal with no place in the form is said under it, never dropped.
  else if (Object.keys(e.fields).some((f) => !FIELD_MESSAGE[f]) || !refusedCount.value)
    formError.value = e.message
}

function clearAnswers() {
  stopped.value = ''
  refused.value = {}
  formError.value = ''
}
// A refusal is about the values that were sent.
watch(
  () => form.value.proto,
  () => {
    if (!saving.value) clearAnswers()
  },
)

async function save() {
  if (!settings.value) return
  saving.value = true
  clearAnswers()
  try {
    // The form may have been open for long: what was not touched follows the
    // router first, and what moved under the person's hands is shown to them
    // before it is overwritten.
    const seen = movedMark()
    const wanted = toSend(life.value)
    await loadSettings()
    if (
      wanted.some((f) => changedFields(life.value).includes(f) && !toSend(life.value).includes(f))
    ) {
      stopped.value = 'wan.typeMoved'
      return
    }
    if (movedMark() !== seen && toSend(life.value).some((f) => life.value.moved.includes(f))) {
      stopped.value = 'wan.movedStop'
      return
    }
    const fields = toSend(life.value)
    if (!settings.value) return
    const receipt = fields.length
      ? await api.stageWAN(requestOf(form.value, settings.value.interface, fields))
      : undefined
    const changes = receipt?.changes
    const read = await refreshStaged()
    // Putting the old value back empties the draft: that is a change and no draft.
    tell({ type: 'saved', fields, draft: drafted.value > 0 || (!read && !!changes?.length) })
    await loadSettings()
  } catch (e) {
    // 409 is a change waiting for its confirmation, or a draft that cannot be
    // added to: the device's own words tell which.
    if (e instanceof ApiError && e.status === 409) await refreshApply()
    if (e instanceof ApiError && e.status === 409 && busy.value) formError.value = ''
    else if (e instanceof ApiError) placeRefusal(e)
    else formError.value = e instanceof Error ? e.message : String(e)
    // A refused save may still have left an earlier draft in place.
    await refreshStaged()
    await loadSettings()
  } finally {
    saving.value = false
  }
}

async function cancel(event: MouseEvent) {
  clearAnswers()
  const version = rendered(event)
  const draft = drafted.value > 0
  if (draft) {
    // The device drops the draft whole, the edits of other screens included.
    const others = staged.value.length - drafted.value
    if (others > 0) {
      try {
        await ElMessageBox.confirm(t('wan.cancelOthers', { n: others }, others), t('wan.cancel'), {
          type: 'warning',
          confirmButtonText: t('wan.cancelAll'),
          cancelButtonText: t('wan.keep'),
        })
      } catch {
        return
      }
    }
    try {
      if (!(await submitDraft(version, 'discard'))) return
    } catch (e) {
      formError.value = e instanceof Error ? e.message : String(e)
      return
    }
    tell({ type: 'canceled', draft })
  } else tell({ type: 'canceled', draft })
  await loadSettings()
}

const formCard = ref<HTMLElement | null>(null)
function openForm() {
  formCard.value?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  formCard.value?.querySelector<HTMLElement>('input')?.focus({ preventScroll: true })
}

/** The countdown shown while the form is locked comes from the deadline the
 * daemon handed out, never from a constant here. */
const now = ref(Date.now())
const tick = window.setInterval(() => {
  now.value = Date.now()
}, 500)
onUnmounted(() => window.clearInterval(tick))

const busyCountdown = computed(() => {
  const dl = applyState.value?.deadline
  if (!dl) return ''
  const s = Math.max(0, Math.round((new Date(dl).getTime() - now.value) / 1000))
  return `${String(Math.floor(s / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}`
})
</script>

<template>
  <section class="vb-wan">
    <header class="vb-wan__head">
      <h1>{{ t('wan.title') }}</h1>
      <el-tag v-if="drafted" type="warning">
        {{ t('wan.draftPending', { n: drafted }, drafted) }}
      </el-tag>
      <el-tag v-else-if="iface && !stale" :type="hasRoute ? 'success' : 'warning'">
        {{ hasRoute ? t('wan.linkUp') : t('wan.noWayOut') }}
      </el-tag>
      <el-button v-if="iface" type="primary" :loading="probing" class="vb-wan__probe" @click="runProbe">
        <VbIcon v-if="!probing" name="target" size="sm" class="vb-wan__btnico" />
        {{ probing ? t('wan.probing') : t('wan.probe') }}
      </el-button>
    </header>

    <!-- 1. First load: a skeleton, not a form full of zeroes, which a person
         reads as real values. -->
    <el-card v-if="wanState === 'loading'" shadow="never">
      <el-skeleton :rows="3" animated />
    </el-card>

    <!-- 2. The question was not answered: that is not "there is none". -->
    <el-card v-else-if="wanState === 'failed'" shadow="never">
      <div class="vb-wan__headline">
        <VbIcon name="snow" size="lg" />
        <h2>{{ t('wan.unread') }}</h2>
      </div>
      <p class="vb-wan__hint">{{ t('wan.unreadHint') }}</p>
    </el-card>

    <!-- 3. No connection leads outside. A state of the device, not an error:
         this is also what a first start and an unplugged cable look like. -->
    <el-card v-else-if="!iface" shadow="never">
      <div class="vb-wan__empty">
        <VbIcon name="plug" size="xl" class="vb-wan__emptyico" />
        <h2>{{ t('wan.none') }}</h2>
        <p>{{ t('wan.noneHint') }}</p>
        <el-button v-if="settings" type="primary" @click="openForm">
          <VbIcon name="plus" size="sm" class="vb-wan__btnico" />{{ t('wan.setUp') }}
        </el-button>
      </div>
    </el-card>

    <!-- 4. The uplink as it is right now. -->
    <el-card v-else shadow="never" :class="`is-${head.tone}`">
      <!-- With a draft waiting this block is only a reminder of what is being
           left behind; the draft is what the screen is about. -->
      <div v-if="drafted && head.tone === 'ok'" class="vb-wan__brief">
        <h2>{{ t('wan.current') }}</h2>
        <p>
          <span>{{ protoWord }}</span>
          <span v-if="iface.ipv4?.length" class="vb-mono">{{ iface.ipv4.join(', ') }}</span>
          <span v-if="iface.gateway">
            {{ t('wan.gateway') }} <span class="vb-mono">{{ iface.gateway }}</span>
          </span>
          <span v-if="iface.uptimeSec">{{ t('wan.uptime') }} {{ fmtDuration(iface.uptimeSec) }}</span>
        </p>
      </div>
      <div v-else class="vb-wan__headline">
        <VbIcon :name="head.icon" size="lg" />
        <h2>{{ t(head.key, { iface: iface.name, time: stale ? dataFrom : probedAt }) }}</h2>
      </div>

      <el-alert v-if="stale" type="info" :closable="false" class="vb-wan__alert">
        {{ t('wan.staleHint') }}
      </el-alert>
      <el-alert v-else-if="!hasRoute" type="warning" :closable="false" class="vb-wan__alert">
        {{ t('wan.noGatewayHint') }}
      </el-alert>
      <el-alert v-if="ambiguous" type="warning" :closable="false" class="vb-wan__alert">
        {{
          t(wan?.selectedBy === 'name' ? 'wan.ambiguousHint' : 'wan.ambiguousCoinToss', {
            list: candidates.join(', '),
            iface: iface.name,
          })
        }}
      </el-alert>
      <!-- The proof, next to the claim: an address traffic actually came back
           from, never a green tick on its own (D-5, NFR-5). -->
      <div role="status">
        <el-alert v-if="said" :type="said.type" :closable="false" class="vb-wan__alert">
          <i18n-t :keypath="said.key" tag="span" scope="global">
            <template #time>{{ probedAt }}</template>
            <template #iface>{{ iface.name }}</template>
            <template #addr>
              <span class="vb-mono vb-wan__addr">{{ said.addr }}</span>
            </template>
          </i18n-t>
        </el-alert>
        <el-alert v-else-if="probeError" type="error" :closable="false" class="vb-wan__alert">
          {{ t('tiles.probeFailed') }}. {{ t(probeError.key) }}
          <code v-if="probeError.tech">{{ probeError.tech }}</code>
        </el-alert>
      </div>

      <dl v-if="!drafted || head.tone !== 'ok'" class="vb-facts">
        <div class="vb-facts__i">
          <dt>{{ t('wan.proto') }}</dt>
          <dd>{{ protoWord }}</dd>
        </div>
        <div class="vb-facts__i">
          <dt>{{ t('wan.address') }}</dt>
          <dd class="vb-mono">
            <span v-for="a in iface.ipv4" :key="a" class="vb-wan__line">{{ a }}</span>
            <template v-if="!iface.ipv4?.length">—</template>
          </dd>
        </div>
        <div class="vb-facts__i">
          <dt>{{ t('wan.gateway') }}</dt>
          <dd v-if="iface.gateway" class="vb-mono">{{ iface.gateway }}</dd>
          <dd v-else :class="{ 'vb-wan__missing': !hasRoute }">{{ t('wan.gatewayNone') }}</dd>
        </div>
        <div class="vb-facts__i">
          <dt>{{ t('wan.resolvers') }}</dt>
          <dd class="vb-mono">
            <span v-for="r in resolvers" :key="r" class="vb-wan__line">{{ r }}</span>
            <template v-if="!resolvers.length">—</template>
          </dd>
        </div>
        <div class="vb-facts__i">
          <dt>{{ t('wan.uptime') }}</dt>
          <dd>{{ fmtDuration(iface.uptimeSec) }}</dd>
        </div>
        <div v-if="switchPorts && iface.device" class="vb-facts__i">
          <dt>{{ t('wan.port') }}</dt>
          <dd class="vb-mono">{{ iface.device }}</dd>
        </div>
      </dl>
    </el-card>

    <!-- 5. The form. Locked while a change is live and unconfirmed. -->
    <div ref="formCard" class="vb-wan__formwrap">
      <el-card shadow="never">
        <div class="vb-wan__formhead">
          <h2>{{ t('wan.settings') }}</h2>
          <el-tag v-if="busy" type="info" class="vb-wan__lock">
            <VbIcon name="lock" size="sm" />{{ t('wan.locked') }}
          </el-tag>
          <el-tag v-else-if="refusedCount" type="danger">
            {{ t('wan.fieldsBad', { n: refusedCount }, refusedCount) }}
          </el-tag>
          <el-tag v-else-if="settings" :type="drafted ? 'warning' : 'info'">
            {{ drafted ? t('wan.draftPending', { n: drafted }, drafted) : t('wan.draftEmpty') }}
          </el-tag>
        </div>

        <!-- The refusal of a second draft is a normal path, not a server fault,
             so it is explained in those terms and the values are kept. -->
        <el-alert
          v-if="busy"
          type="warning"
          :closable="false"
          show-icon
          class="vb-wan__alert"
          :title="t('wan.busyTitle')"
        >
          {{ t('wan.busyHint') }} <span class="vb-mono">{{ busyCountdown }}</span>
        </el-alert>

        <el-skeleton v-if="life.status === 'loading'" :rows="3" animated />
        <el-alert v-else-if="!settings" type="warning" :closable="false">
          {{ t(life.status === 'missing' ? 'wan.settingsMissing' : 'wan.settingsUnread') }}
        </el-alert>
        <template v-else>
          <el-alert v-if="life.outdated" type="warning" :closable="false" class="vb-wan__alert">
            {{ t('wan.settingsOutdated') }}
          </el-alert>
          <el-alert
            v-if="iface && iface.name !== settings.interface"
            type="warning"
            :closable="false"
            class="vb-wan__alert"
          >
            {{ t('wan.formAbout', { form: settings.interface, iface: iface.name }) }}
          </el-alert>

        <el-form label-position="top" :disabled="busy || saving" class="vb-wan__fields" @submit.prevent="save">
          <el-form-item :label="t('wan.proto')" class="vb-wan__wide">
            <el-radio-group v-model="form.proto" class="vb-wan__types">
              <el-radio-button value="dhcp">{{ t('wan.protoDhcp') }}</el-radio-button>
              <el-radio-button value="static">{{ t('wan.protoStatic') }}</el-radio-button>
              <el-radio-button value="pppoe">{{ t('wan.protoPppoe') }}</el-radio-button>
            </el-radio-group>
            <div class="vb-wan__hint">{{ t('wan.protoHint') }}</div>
            <div v-if="movedText('proto')" class="vb-wan__moved">{{ movedText('proto') }}</div>
          </el-form-item>

          <!-- In the order of the contract with the provider. -->
          <template v-if="form.proto === 'static'">
            <el-form-item :label="t('wan.address')" :error="refused.address?.text" required>
              <el-input v-model="form.address" class="vb-mono" placeholder="203.0.113.24" />
              <div v-if="!refused.address" class="vb-wan__hint">{{ t('wan.addressHint') }}</div>
              <div v-if="movedText('address')" class="vb-wan__moved">{{ movedText('address') }}</div>
              <template #error="{ error }">
                <div class="el-form-item__error">
                  {{ error }}
                  <code>{{ t('wan.deviceSaid', { detail: refused.address?.tech }) }}</code>
                </div>
              </template>
            </el-form-item>
            <el-form-item :label="t('wan.netmask')" :error="refused.netmask?.text" required>
              <el-input v-model="form.netmask" class="vb-mono" placeholder="255.255.255.0" />
              <div v-if="!refused.netmask" class="vb-wan__hint">{{ t('wan.netmaskHint') }}</div>
              <div v-if="movedText('netmask')" class="vb-wan__moved">{{ movedText('netmask') }}</div>
              <template #error="{ error }">
                <div class="el-form-item__error">
                  {{ error }}
                  <code>{{ t('wan.deviceSaid', { detail: refused.netmask?.tech }) }}</code>
                </div>
              </template>
            </el-form-item>
            <el-form-item :label="t('wan.gateway')" :error="refused.gateway?.text">
              <el-input v-model="form.gateway" class="vb-mono" placeholder="203.0.113.1" />
              <div v-if="!refused.gateway" class="vb-wan__hint">{{ t('wan.gatewayHint') }}</div>
              <div v-if="movedText('gateway')" class="vb-wan__moved">{{ movedText('gateway') }}</div>
              <template #error="{ error }">
                <div class="el-form-item__error">
                  {{ error }}
                  <code>{{ t('wan.deviceSaid', { detail: refused.gateway?.tech }) }}</code>
                </div>
              </template>
            </el-form-item>
          </template>

          <template v-if="form.proto === 'pppoe'">
            <el-form-item :label="t('wan.username')" :error="refused.username?.text" required>
              <el-input v-model="form.username" autocomplete="off" />
              <div v-if="movedText('username')" class="vb-wan__moved">{{ movedText('username') }}</div>
              <template #error="{ error }">
                <div class="el-form-item__error">
                  {{ error }}
                  <code>{{ t('wan.deviceSaid', { detail: refused.username?.tech }) }}</code>
                </div>
              </template>
            </el-form-item>
            <el-form-item :label="t('wan.password')">
              <el-input v-model="form.password" type="password" show-password autocomplete="new-password" />
              <div v-if="noPassword" class="vb-wan__moved">{{ t('wan.noPassword') }}</div>
              <div v-else-if="settings.hasPassword" class="vb-wan__hint">{{ t('wan.passwordHint') }}</div>
            </el-form-item>
          </template>

          <el-form-item
            :label="t('wan.resolvers')"
            :error="refused.dns?.text"
            :class="{ 'vb-wan__wide': form.proto !== 'static' }"
          >
            <el-radio-group v-if="form.proto !== 'static'" v-model="form.ownResolvers">
              <el-radio-button :value="false">{{ t('wan.resolversFromProvider') }}</el-radio-button>
              <el-radio-button :value="true">{{ t('wan.resolversOwn') }}</el-radio-button>
            </el-radio-group>
            <!-- A list with add and remove, not a space-separated string: the
                 panel asks for resolvers the way it shows them. -->
            <div v-if="form.proto === 'static' || form.ownResolvers" class="vb-wan__dns">
              <div v-for="(_, i) in form.dns" :key="i" class="vb-wan__dnsrow">
                <el-input
                  v-model="form.dns[i]"
                  class="vb-mono"
                  :aria-label="`${t('wan.resolvers')} ${i + 1}`"
                  :placeholder="t('wan.dnsPlaceholder')"
                />
                <el-button
                  class="vb-wan__trash"
                  :aria-label="t('wan.removeResolver')"
                  :title="t('wan.removeResolver')"
                  @click="removeResolver(i)"
                >
                  <VbIcon name="trash" />
                </el-button>
              </div>
              <el-button size="small" class="vb-wan__add" @click="addResolver">
                <VbIcon name="plus" size="sm" class="vb-wan__btnico" />{{ t('wan.addResolver') }}
              </el-button>
            </div>
            <div v-if="form.proto !== 'static' && movedText('ownResolvers')" class="vb-wan__moved">
              {{ movedText('ownResolvers') }}
            </div>
            <div v-if="(form.proto === 'static' || form.ownResolvers) && movedText('dns')" class="vb-wan__moved">
              {{ movedText('dns') }}
            </div>
            <div v-if="form.proto !== 'static' && !refused.dns" class="vb-wan__hint">
              {{ t('wan.resolversHint') }}
            </div>
            <template #error="{ error }">
              <div class="el-form-item__error">
                {{ error }}
                <code>{{ t('wan.deviceSaid', { detail: refused.dns?.tech }) }}</code>
              </div>
            </template>
          </el-form-item>
        </el-form>

        <el-alert
          v-if="stopped"
          type="warning"
          :closable="false"
          show-icon
          class="vb-wan__alert"
          :title="t(stopped)"
        />
        <el-alert
          v-if="formError"
          type="error"
          :closable="false"
          show-icon
          class="vb-wan__alert"
          :title="t('wan.refused')"
          :description="formError"
        />
        <el-alert
          v-else-if="life.note && !unsent"
          type="info"
          :closable="false"
          show-icon
          class="vb-wan__alert"
          :title="t(life.note)"
        />

        <!-- Said plainly and once: this is the only way in, and it comes back
             by itself. The number comes from the daemon's own window. -->
        <el-alert v-if="windowSeconds && iface" type="info" :closable="false" show-icon class="vb-wan__alert">
          <template #icon><VbIcon name="clock" size="sm" /></template>
          {{ t('wan.onlyWayIn', { sec: windowSeconds }) }}
          <template v-if="lanUrl">{{ t('wan.onlyWayInBack', { url: lanUrl }) }}</template>
        </el-alert>

        <div class="vb-wan__actions">
          <el-button :data-version="review.version" :disabled="busy || saving || (!drafted && !dirty) || draftPending || (!!drafted && (review.changed || review.failed))" @click="cancel">
            {{ t('wan.cancel') }}
          </el-button>
          <el-button type="primary" :loading="saving" :disabled="busy || !form.proto" @click="save">
            {{ t('wan.save') }}
          </el-button>
        </div>
        </template>
      </el-card>
    </div>

    <!-- 6. IPv6, read-only. The block is absent on devices without IPv6 —
         not drawn with dashes in it (D-17, D-20). -->
    <el-card v-if="showIPv6" shadow="never">
      <div class="vb-wan__formhead">
        <VbIcon name="v6" />
        <h3>{{ t('wan.ipv6') }}</h3>
        <el-tag type="info">{{ t('wan.readOnly') }}</el-tag>
      </div>
      <dl class="vb-facts vb-wan__v6">
        <div class="vb-facts__i">
          <dt>{{ t('wan.address') }}</dt>
          <dd class="vb-mono">
            <span v-for="a in ipv6Addresses" :key="a" class="vb-wan__line">{{ a }}</span>
          </dd>
        </div>
        <div class="vb-facts__i">
          <dt>{{ t('wan.gateway') }}</dt>
          <dd class="vb-mono">{{ iface?.gateway6 || '—' }}</dd>
        </div>
      </dl>
      <p class="vb-wan__hint">{{ t('wan.ipv6Hint') }}</p>
    </el-card>
  </section>
</template>

<style scoped>
.vb-wan {
  container-type: inline-size;
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.vb-wan__head {
  display: flex;
  gap: 12px;
  align-items: center;
  flex-wrap: wrap;
}
.vb-wan__head h1 {
  margin: 0;
  font-size: 24px;
}
.vb-wan__probe {
  margin-left: auto;
}
.vb-wan__btnico {
  margin-right: 8px;
}
.is-warn {
  border-color: var(--vb-warn-line);
}
/* No link: the last values stay, and look like the last ones. */
.is-muted {
  border-style: dashed;
}
.vb-wan__headline {
  display: flex;
  gap: 8px;
  align-items: flex-start;
  margin-bottom: 12px;
}
/* Doubled: Element Plus's own size comes later in the bundle. */
.vb-wan__headline .vb-ico.vb-ico {
  flex: none;
  margin-top: 2px;
  font-size: 24px;
  color: var(--vb-muted);
}
.is-ok .vb-wan__headline .vb-ico.vb-ico {
  color: var(--el-color-success);
}
.is-warn .vb-wan__headline .vb-ico.vb-ico {
  color: var(--el-color-warning);
}
.vb-wan__headline h2 {
  min-width: 0;
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  line-height: 28px;
  overflow-wrap: anywhere;
}
.is-muted .vb-wan__headline h2,
.is-muted .vb-facts dd {
  color: var(--vb-muted);
}
.vb-wan__brief {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 20px;
  align-items: baseline;
}
.vb-wan__brief h2 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}
.vb-wan__brief p {
  min-width: 0;
  margin: 0;
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
  overflow-wrap: anywhere;
}
.vb-wan__brief p > span + span::before {
  margin: 0 6px;
  font-family: var(--vb-font);
  content: '·';
}
.vb-wan__brief + [role='status'] .vb-wan__alert {
  margin: 12px 0 0;
}
.vb-wan__alert {
  margin-bottom: 12px;
}
.vb-wan__alert :deep(.el-alert__content) {
  min-width: 0;
  overflow-wrap: anywhere;
}
.vb-wan__addr {
  color: var(--vb-text);
}
.vb-wan__line {
  display: block;
}
.vb-wan__missing {
  color: var(--el-color-warning);
}
.vb-wan__empty {
  display: flex;
  flex-direction: column;
  gap: 8px;
  align-items: center;
  padding: 16px 0;
  text-align: center;
}
.vb-wan__emptyico.vb-wan__emptyico {
  font-size: 40px;
  color: var(--vb-border-strong);
}
.vb-wan__empty h2 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
}
.vb-wan__empty p {
  max-width: 440px;
  margin: 0 0 4px;
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
}
/* The head of the page is sticky: "Set up the connection" scrolls here. */
.vb-wan__formwrap {
  scroll-margin-top: 80px;
}
.vb-wan__formhead {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  align-items: center;
  margin-bottom: 12px;
}
.vb-wan__formhead h2,
.vb-wan__formhead h3 {
  min-width: 0;
  margin: 0;
  font-size: 17px;
  font-weight: 600;
  line-height: 24px;
}
.vb-wan__formhead h3 {
  font-size: 14px;
}
.vb-wan__formhead .el-tag {
  flex: none;
  margin-left: auto;
}
.vb-wan__lock :deep(.el-tag__content) {
  display: inline-flex;
  gap: 4px;
  align-items: center;
}
.vb-wan__fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 20px;
}
.vb-wan__wide {
  grid-column: 1 / -1;
}
/* A hint belongs under its control, not beside it: an Element Plus form item
   lays its content out in a row, so a hint without a full-width basis ends up
   squeezed next to the input it explains. */
.vb-wan__hint {
  flex: 0 0 100%;
  width: 100%;
  margin: 4px 0 0;
  font-size: 12px;
  line-height: 18px;
  color: var(--vb-muted);
}
.vb-wan__moved {
  flex: 0 0 100%;
  width: 100%;
  margin: 4px 0 0;
  color: var(--el-color-warning);
  font-size: 12px;
  font-weight: 500;
  line-height: 18px;
  overflow-wrap: anywhere;
}
.vb-wan__fields .el-form-item__error {
  width: 100%;
  font-weight: 500;
}
.vb-wan__fields .el-form-item__error code {
  display: block;
  color: var(--vb-muted);
  font-weight: 400;
  overflow-wrap: anywhere;
}
.vb-wan__dns {
  display: flex;
  flex-direction: column;
  gap: 8px;
  align-items: flex-start;
  width: 100%;
}
.el-radio-group + .vb-wan__dns {
  max-width: 560px;
  margin-top: 8px;
}
.vb-wan__dnsrow {
  display: flex;
  gap: 8px;
  width: 100%;
}
.vb-wan__trash.el-button.el-button {
  flex: none;
  width: 44px;
  padding: 0;
}
.vb-wan__actions {
  display: flex;
  gap: 8px;
  justify-content: flex-end;
}
.vb-wan__actions .el-button + .el-button {
  margin-left: 0;
}
.vb-wan__v6 {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}
/* The room is the screen's, not the window's: the menu beside it takes its
   share. */
@container (width < 600px) {
  .vb-wan__fields {
    grid-template-columns: minmax(0, 1fr);
  }
}
/* A phone (artboard Wan-360). */
@container (width < 480px) {
  .vb-wan__head .el-tag {
    margin-left: auto;
  }
  .vb-wan__probe {
    flex: 1 0 100%;
  }
  .vb-wan__headline h2 {
    font-size: 17px;
    line-height: 24px;
  }
  .vb-wan .vb-facts {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 12px;
  }
  .vb-wan__headline .vb-ico.vb-ico {
    font-size: 20px;
  }
  /* Two labels side by side, one of them in two lines: the values still start
     on one line. */
  .vb-facts__i {
    display: grid;
    grid-row: span 2;
    grid-template-rows: subgrid;
    row-gap: 2px;
  }
  .vb-facts dd.vb-mono {
    font-size: 14px;
  }
  .vb-wan .vb-wan__v6 {
    grid-template-columns: minmax(0, 1fr);
  }
  .vb-wan__types {
    flex-direction: column;
    align-items: stretch;
  }
  .vb-wan__types .el-radio-button.el-radio-button :deep(.el-radio-button__inner) {
    justify-content: center;
    height: 44px;
  }
  .vb-wan__actions {
    flex-direction: column-reverse;
  }
}
</style>
