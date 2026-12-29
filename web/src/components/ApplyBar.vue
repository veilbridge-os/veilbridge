<script setup lang="ts">
// The apply bar (M2.3) — the user-facing half of the transaction that M1's
// risk gate proved on real hardware.
//
// Its hardest state is the one that looks like a failure and is not: a change
// dangerous enough to need confirmation is usually a change that cuts the very
// connection carrying the reply. The reply to POST /apply is therefore
// routinely never received, and the bar must say "waiting for the panel to
// come back", not "error".
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ApiError, api, type ConfigChange } from '@/api/client'
import { dismissRollback, lastDismissed, showResult } from '@/lib/applyNotice'
import { barStage } from '@/lib/barStage'
import { rendered } from '@/lib/draftReview'
import { deviceSeconds, useDuration } from '@/lib/duration'
import { pressGuard, SETTLE_MS } from '@/lib/pressGuard'
import { parseWords, scheduleWords } from '@/lib/schedule'
import { bandWord, countryName, securityWord } from '@/lib/wifi'
import { barHeight } from '@/stores/bar'
import { deviceNames } from '@/stores/deviceNames'
import { acknowledgeDraft, refreshApply, refreshStaged, submitDraft, useLive } from '@/stores/live'
import VbIcon from './VbIcon.vue'

const { t, te, locale } = useI18n()
const { fmtDuration } = useDuration()
const { applyState, reachable, staged, review, draftPending } = useLive()

/** labelOf translates a staged change into the language of the interface.
 *
 * The device names every change in English words (a daemon has no locale) and
 * sends the stable key of that same phrase as `labelKey` (#27). The panel only
 * translates the key; it no longer works out what a key means from `detail`.
 * It used to, and it did not know roles: a change to the local network
 * address was shown as "Address on the internet side". The device's own words
 * remain the fallback for a key this build cannot translate, and check.ts
 * makes that a build error for every key the device can send. */
const NO_INTERNET = 'firewall.noInternet.section'
const SCHEDULE = 'firewall.schedule.section'
const GUEST = 'wireless.guest.section'
const LAN_IP6 = 'network.lan.ip6assign'

function labelOf(c: ConfigChange): string {
  if (c.labelKey === NO_INTERNET) return t('apply.devInternet')
  if (c.labelKey === SCHEDULE) return t('apply.devSchedule')
  const key = `diff.${c.labelKey}`
  return c.labelKey && te(key) ? t(key) : c.label
}

/** subjectOf says which entry a row is about. For a device's internet it is
 * the device, by the name the panel knows it by, with the address so two
 * phones both called "iPhone" stay apart. */
function subjectOf(c: ConfigChange): string {
  // A radio row names its band: the device says "Wi-Fi 5 GHz" in English.
  const band = /^Wi-Fi ([\d.]+) GHz$/.exec(c.subject ?? '')
  if (band && (c.labelKey ?? '').startsWith('wireless.'))
    return t('wifi.bandName', { band: bandWord(band[1] ?? '', locale.value) })
  if (c.labelKey !== NO_INTERNET && c.labelKey !== SCHEDULE) return c.subject ?? ''
  const mac = c.labelKey === SCHEDULE ? (c.subject ?? '') : c.to || c.from
  const name = deviceNames.get(mac)
  return name ? `${name} · ${mac}` : mac
}

/** valueOf does for a value what labelOf does for a name. The device stores a
 * connection type as `dhcp`, and a row reading \u201cConnection type: dhcp \u2192 static\u201d
 * puts the operating system back on screen through the side door (D-3). Only
 * known enumerations are translated; an address stays exactly as measured. */
function shownValue(c: ConfigChange, value: string): string {
  // The device's own row carries the address the rule holds, or nothing:
  // present means blocked, absent means allowed (#53).
  if (c.labelKey === NO_INTERNET) return value ? t('apply.inetBlocked') : t('apply.inetAllowed')
  if (c.labelKey === SCHEDULE) {
    const s = parseWords(value)
    return s ? scheduleWords(t, s) : value || t('apply.schedNone')
  }
  if (c.labelKey === GUEST) return guestValue(value)
  // The home network's IPv6 changes once for the guest network (D-106): the
  // prefix length is the operating system's word, the consequence is ours.
  if (c.labelKey === LAN_IP6) return value === c.from ? t('apply.ip6Now') : t('apply.ip6Once')
  const fw = firewallValue(c.labelKey ?? '', value)
  if (fw !== null) return fw
  const route = routeValue(c.labelKey ?? '', value)
  if (route !== null) return route
  const wifi = wifiValue(c.labelKey ?? '', value)
  if (wifi !== null) return wifi
  if (!value) return ''
  const option = (c.labelKey ?? '').split('.').at(-1)
  if (option === 'proto') {
    const key = `wan.proto${value.charAt(0).toUpperCase()}${value.slice(1)}`
    return te(key) ? t(key) : value
  }
  // The device stores a lease as `12h`; a row reading "12h → 2h" is the
  // operating system's spelling (#30). Say it the way the lease is shown on
  // the local network screen.
  if (option === 'leasetime') {
    if (value === 'infinite') return t('lan.forever')
    const sec = deviceSeconds(value)
    return sec ? fmtDuration(sec) : value
  }
  // A flag the panel words as a question: \u201cuse the provider\u2019s resolvers\u201d.
  if (option === 'peerdns') return value === '0' ? t('apply.flagOff') : t('apply.flagOn')
  return value
}

/** guestValue words the guest network's one row (#58): the device sends
 * "on|2.4,5|Guests" (state, bands, name; the name last, it may hold "|"). */
function guestValue(value: string): string {
  if (!value) return t('apply.guestNone')
  const [state = '', bands = '', ...name] = value.split('|')
  const ssid = name.join('|')
  if (state === 'off') return ssid ? t('apply.guestOff', { ssid }) : t('wifi.guestOffTag')
  const words = bands
    .split(',')
    .filter(Boolean)
    .map((b) => bandWord(b, locale.value))
    .join(t('wifi.and'))
  return t('apply.guestOn', { ssid, bands: words })
}

/** firewallValue says a firewall setting in words. Here an ABSENT value has a
 * meaning of its own — a rule with no destination is about the router itself,
 * no family is both, no ports is any, no `enabled` is on — so “was not set → no”
 * would be the wrong sentence. Returns null for anything it has no words for. */
function firewallValue(key: string, value: string): string | null {
  if (!key.startsWith('firewall.')) return null
  const option = key.split('.').at(-1)
  const rule = key.startsWith('firewall.rule.')
  switch (option) {
    case 'enabled':
      return value === '0' ? t('apply.flagOff') : t('apply.flagOn')
    case 'proto':
      if (value === 'all') return t('apply.fwAllProtocols')
      if (!value || value === 'tcpudp') return 'TCP+UDP'
      return value
        .split(/\s+/)
        .map((p) => p.toUpperCase())
        .join('+')
  }
  if (!rule) return null
  switch (option) {
    case 'target':
      if (!value || value === 'ACCEPT') return t('apply.fwAccept')
      if (value === 'REJECT') return t('apply.fwReject')
      if (value === 'DROP') return t('apply.fwDrop')
      return value
    case 'dest':
      return value === '' ? t('apply.fwRouter') : value === '*' ? t('apply.fwAnyZone') : value
    case 'family':
      if (!value || value === 'any') return t('apply.fwBothFamilies')
      return value === 'ipv6' ? 'IPv6' : 'IPv4'
    case 'dest_port':
      return value ? value.split(/\s+/).join(', ') : t('apply.fwAnyPort')
    case 'position':
      // A rule's number in the list, as the screen numbers it (#46).
      return value ? t('apply.fwPlace', { n: value }) : ''
  }
  return null
}

/** wifiValue says a Wi-Fi setting in words (#57): the width in MHz (the
 * device already sends a number, never "HE80"), "auto" as a word, the band
 * switch as on/off, a country by its name, security by the name on the box. */
function wifiValue(key: string, value: string): string | null {
  switch (key) {
    case 'wireless.radio.htmode':
      return value ? t('wifi.mhz', { n: value }) : ''
    case 'wireless.radio.channel':
      return value === 'auto' || value === '' ? t('wifi.auto') : value
    case 'wireless.radio.disabled':
      return value === '1' ? t('apply.flagOff') : t('apply.flagOn')
    case 'wireless.radio.country':
      return countryName(value, locale.value) || value
    case 'wireless.wifiNet.encryption':
      return securityWord(t, value)
  }
  return null
}

/** routeValue says a static route setting in words (#37). As with the
 * firewall an absent value means something: no `disabled` is on, no metric is
 * 0, no gateway is a network reached directly. The option is `disabled` but the
 * row asks "is the route on", so the flag reads the other way round. */
function routeValue(key: string, value: string): string | null {
  if (!key.startsWith('network.route.')) return null
  switch (key.split('.').at(-1)) {
    case 'disabled':
      return value === '1' ? t('apply.flagOff') : t('apply.flagOn')
    case 'metric':
      return value || '0'
    case 'gateway':
      return value || t('apply.routeDirect')
  }
  return null
}

/** An address or a number is compared digit by digit: it gets the mono face. */
const isExact = (v: string) => /^[0-9a-f.:/]+$/i.test(v) && /\d/.test(v)

// applying is true between pressing Apply and learning any outcome. It is a
// local flag because no server state can describe it: the server may already
// have applied the change and simply be unable to tell us.
const applying = ref(false)
const confirming = ref(false)
const confirmFailed = ref(false)
const now = ref(Date.now())

const timer = window.setInterval(() => {
  now.value = Date.now()
}, 250)
onUnmounted(() => window.clearInterval(timer))

const phase = computed(() => applyState.value?.phase ?? 'idle')

// Once the daemon answers again, the local "applying" flag must give way to
// whatever actually happened.
watch(
  () => [applyState.value, reachable.value] as const,
  ([state, ok]) => {
    const p = state?.phase ?? 'idle'
    if (applying.value && (p !== 'idle' || ok)) applying.value = false
    if (p === 'confirmed' || p === 'idle') confirmFailed.value = false
  },
)

const secondsLeft = computed(() => {
  const dl = applyState.value?.deadline
  if (!dl) return 0
  return Math.max(0, Math.round((new Date(dl).getTime() - now.value) / 1000))
})

// The daemon reports the window of the transaction in flight (#29); before
// that the bar measured it as the largest remaining time it had seen, which
// was wrong for a bar opened halfway through a countdown.
const windowSec = computed(() => applyState.value?.window_seconds ?? 0)

const countdown = computed(() => {
  const s = secondsLeft.value
  return `${String(Math.floor(s / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}`
})

const progress = computed(() => {
  const total = windowSec.value
  if (total <= 0) return 0
  return Math.min(100, Math.max(0, (secondsLeft.value / total) * 100))
})

/** expired is the gap between the deadline passing and the daemon reporting
 * the revert. The device is already restoring the snapshot; nothing the
 * operator presses now can stop that, so nothing is offered. */
const expired = computed(() => phase.value === 'awaiting_confirm' && secondsLeft.value === 0)

/** unreachable is the state this whole transaction exists for: the change is
 * live, and it took the link the panel was talking over with it.
 *
 * It has to be said out loud. Measured on the stand: the uplink really did
 * move to another address and the panel really was unreachable, while the bar
 * went on asking \u201cis the panel still answering?\u201d next to a working-looking
 * confirm button \u2014 the browser cannot tell a silent page from a live one, and
 * the operator was being invited to press something that could not arrive.
 * The countdown keeps running because it is the browser's own clock, and it
 * is the honest thing to show: doing nothing is what brings the link back. */
const unreachable = computed(
  () => phase.value === 'awaiting_confirm' && !expired.value && !reachable.value,
)

// The draft is the bar's sixth state and the only one nobody is waiting on:
// the device holds edits that are not live yet. It is read from the device,
// so it survives a reload and shows up in a second tab as well.
// A finished transaction leaves its phase behind: after an automatic revert
// the daemon still reports `reverted` until the next apply. Keying the draft
// off `idle` alone therefore stranded the operator \u2014 measured on the stand:
// the draft was on the device, the bar showed "your changes were undone", and
// there was no button to apply anything ever again. The notice stays until
// the operator closes it, and then the draft is offered again.
const dismissed = ref(lastDismissed())
const notice = computed(() => {
  switch (applyState.value?.reason) {
    case 'restart':
      return t('apply.restart')
    case 'manual':
      return t('apply.manual')
    case 'apply_failed':
      return t('apply.applyFailed')
    case 'snapshot':
      return t('apply.snapshotMissing')
    case 'journal':
      return t('apply.journalFailed')
    case 'restore':
      return t('apply.restoreFailed')
    case 'uncertain':
      return t('apply.uncertain')
    default:
      return phase.value === 'reverted' ? t('apply.revertedHint') : t('apply.revertFailedHint')
  }
})
const finished = computed(() =>
  showResult(phase.value, applyState.value?.snapshot_id, dismissed.value),
)
const draft = staged
const showDraft = computed(
  () =>
    !applying.value &&
    phase.value !== 'awaiting_confirm' &&
    !finished.value &&
    !(review.value.saving && review.value.changed) &&
    (draft.value.length > 0 || review.value.failed),
)
const dangerous = computed(() => draft.value.some((c) => c.dangerous))
const showTech = ref(false)
const applyError = ref('')
// A response can arrive after this version has disappeared and returned.
let operation = 0
function clearError() {
  applyError.value = ''
  return ++operation
}
watch([() => review.value.version, phase], clearError, { flush: 'sync' })

const visible = computed(
  () => applying.value || showDraft.value || finished.value || phase.value === 'awaiting_confirm',
)

// --- when the bar takes a press ------------------------------------------

const root = ref<HTMLElement | null>(null)
const guard = pressGuard(() => performance.now())
/** The buttons look unready while this holds; they stay focusable. */
const settling = ref(false)
let settleTimer = 0

/** Said to a screen reader; an attribute only while it holds, so that a button
 * disabled for its own reason keeps its own. */
const unready = computed(() => (settling.value ? { 'aria-disabled': true } : {}))

const stage = computed(() =>
  barStage({
    visible: visible.value,
    draft: showDraft.value ? review.value : null,
    applying: applying.value,
    phase: phase.value,
    id: applyState.value?.snapshot_id ?? '',
    expired: expired.value,
  }),
)

function settle() {
  settling.value = true
  window.clearTimeout(settleTimer)
  // A state that came while the tab was in the background has not been seen.
  if (document.hidden) return
  guard.shown()
  settleTimer = window.setTimeout(() => {
    settling.value = false
  }, SETTLE_MS + 20)
}
const onShown = () => settling.value && settle()

let hadFocus = false

// At once, before anything is drawn: a click between the change and the next
// frame is refused too.
watch(
  stage,
  (next) => {
    if (!guard.change(next)) return
    hadFocus ||= !!root.value?.contains(document.activeElement)
    settle()
  },
  { immediate: true, flush: 'sync' },
)
// The pressed button goes away with its state, and the focus with it. It
// stays in the bar, on the bar itself: on the next button an impatient second
// Enter would press it.
watch(
  stage,
  () => {
    const at = document.activeElement
    if (hadFocus && (!at || at === document.body)) root.value?.focus({ preventScroll: true })
    hadFocus = false
  },
  { flush: 'post' },
)

/** The pointer or the key the press began with. */
let held: number | string | null = null
let letGo = 0
function onPress(by: number | string) {
  window.clearTimeout(letGo)
  held = by
  guard.press()
}
function onKeydown(e: KeyboardEvent) {
  if (e.key !== 'Enter' && e.key !== ' ') return
  if (e.repeat) guard.repeat(e.key === 'Enter')
  else onPress(e.key)
}
/** A press that ended in no click, a scroll above all, is forgotten: it would
 * be held against the next click of an assistive program, which has no press
 * of its own. The click, if there is one, comes well within this time. */
function onRelease(e: PointerEvent | KeyboardEvent) {
  if (held !== ('key' in e ? e.key : e.pointerId)) return
  held = null
  letGo = window.setTimeout(guard.forget, 400)
}
function onClick(e: MouseEvent) {
  if (guard.click()) return
  e.preventDefault()
  e.stopPropagation()
  // The pause has started again, and the buttons say so.
  settle()
}

const size = new ResizeObserver(() => {
  barHeight.value = root.value?.offsetHeight ?? 0
})
watch(
  root,
  (el) => {
    size.disconnect()
    barHeight.value = el?.offsetHeight ?? 0
    if (el) size.observe(el)
  },
  { flush: 'post' },
)
// On the document: a finger or a key may be let go outside the bar.
const RELEASES = ['pointerup', 'pointercancel', 'keyup'] as const
onMounted(() => {
  document.addEventListener('visibilitychange', onShown)
  for (const type of RELEASES) document.addEventListener(type, onRelease, true)
})
onUnmounted(() => {
  document.removeEventListener('visibilitychange', onShown)
  for (const type of RELEASES) document.removeEventListener(type, onRelease, true)
  window.clearTimeout(settleTimer)
  window.clearTimeout(letGo)
  size.disconnect()
  barHeight.value = 0
})

// Read the version from the actual rendered button, never from a fresh
// network read on click. A replacement draft gets a different DOM node.
function acknowledge(event: MouseEvent) {
  acknowledgeDraft(rendered(event))
}
/** applyDraft commits the draft. A failure here means "unknown", not "it did
 * not happen": the change under test can cut the link carrying the reply, and
 * that is the expected case rather than the exception. */
async function applyDraft(event: MouseEvent) {
  const version = rendered(event)
  if (!version || !showDraft.value || draftPending.value) return
  const attempt = clearError()
  applying.value = true
  try {
    if (!(await submitDraft(version, 'apply'))) applying.value = false
  } catch (e) {
    if (e instanceof ApiError) {
      applying.value = false
      if (attempt === operation) applyError.value = e.message
    }
  }
}

async function discardDraft(event: MouseEvent) {
  const attempt = clearError()
  try {
    await submitDraft(rendered(event), 'discard')
  } catch (e) {
    if (attempt === operation) applyError.value = e instanceof Error ? e.message : String(e)
  }
}

// Only an explicit rejection is safe to retry. A lost reply is ambiguous.
let retried = ''
let cancelRetry = false
onUnmounted(() => {
  cancelRetry = true
})

async function confirm() {
  const token = applyState.value?.token
  if (!token || confirming.value) return
  cancelRetry = false
  confirming.value = true
  confirmFailed.value = false
  try {
    try {
      await api.confirmApply(token)
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 412) || retried === token) throw e
      retried = token
      await new Promise((resolve) => window.setTimeout(resolve, 3200))
      if (cancelRetry || expired.value || applyState.value?.token !== token) return
      const current = await api.applyState()
      if (
        cancelRetry ||
        expired.value ||
        current.token !== token ||
        applyState.value?.token !== token
      )
        return
      await api.confirmApply(token)
    }
    await refreshApply()
  } catch (e) {
    // A confirmation that did not arrive is not the same as a rejected one:
    // the watchdog is still running, and doing nothing is safe.
    confirmFailed.value = !(e instanceof ApiError && e.status === 409)
    await refreshApply()
  } finally {
    confirming.value = false
  }
}

async function revertNow() {
  cancelRetry = true
  try {
    await api.revertApply()
  } catch {
    // Same reasoning as above: the device may already be undoing the change.
  }
  await refreshApply()
}

function dismiss() {
  dismissed.value = applyState.value?.snapshot_id ?? ''
  dismissRollback(dismissed.value)
  void refreshApply()
}
</script>

<template>
  <div
    v-if="visible"
    ref="root"
    class="vb-applybar"
    :class="[
      `is-${showDraft ? 'draft' : applying ? 'applying' : phase}`,
      {
        'is-failed': !showDraft && !applying && confirmFailed && !expired && !unreachable,
        'is-settling': settling,
      },
    ]"
    role="region"
    tabindex="-1"
    :aria-label="t('apply.bar')"
    @pointerdown.capture="onPress($event.pointerId)"
    @keydown.capture="onKeydown"
    @click.capture="onClick"
  >
    <!-- 0. A draft sits on the device and nothing is live yet. This is where
         the operator reads what they are about to do, so it speaks the
         panel's words and keeps configuration keys under a disclosure. -->
    <template v-if="showDraft">
      <div class="vb-applybar__body">
        <div class="vb-applybar__head">
          <strong v-if="draft.length">{{ t('apply.willChange') }}</strong>
          <el-tag v-if="dangerous" type="warning" size="small" effect="light">
            {{ t('apply.mayCutAccess') }}
          </el-tag>
        </div>
        <p v-if="review.failed" role="alert" class="vb-applybar__say">{{ t('apply.unreadable') }}</p>
        <p v-else-if="review.changed && draft.length" role="alert" class="vb-applybar__say">{{ t('apply.changed') }}</p>
        <dl v-if="draft.length" class="vb-applybar__diff">
          <div v-for="c in draft" :key="c.detail || c.label" class="vb-applybar__row">
            <!-- subject: WHICH of several entries a field belongs to. Without
                 it, switching off the rule that keeps the panel reachable
                 read "Rule is on: yes → no" and nothing said which rule. -->
            <dt>
              {{ labelOf(c) }}
              <span v-if="subjectOf(c)" class="vb-applybar__subject">{{ subjectOf(c) }}</span>
            </dt>
            <dd>
              <s v-if="shownValue(c, c.from)" :class="{ 'vb-mono': isExact(shownValue(c, c.from)) }">{{ shownValue(c, c.from) }}</s>
              <span v-else class="vb-applybar__unset">{{ t('apply.wasUnset') }}</span>
              <strong :class="{ 'vb-mono': isExact(shownValue(c, c.to)) }">{{ shownValue(c, c.to) || t('apply.nowNothing') }}</strong>
            </dd>
          </div>
        </dl>
        <button
          v-if="draft.length"
          type="button"
          class="vb-textact vb-applybar__techtoggle"
          :aria-expanded="showTech"
          @click="showTech = !showTech"
        >
          {{ showTech ? t('apply.hideTechnical') : t('apply.showTechnical') }}
        </button>
        <dl v-if="showTech" class="vb-applybar__tech">
          <template v-for="c in draft" :key="`k-${c.detail || c.label}`">
            <dt>{{ c.detail }}</dt>
            <dd>{{ c.from || '—' }} → {{ c.to || '—' }}</dd>
          </template>
        </dl>
        <p v-if="dangerous" class="vb-applybar__hint">{{ t('apply.autoRevertHint') }}</p>
        <p v-if="applyError" class="vb-applybar__err">{{ applyError }}</p>
      </div>
      <div class="vb-applybar__actions">
        <el-button
          v-bind="unready"
          v-if="draft.length && !review.failed && !review.changed"
          :key="'discard' + review.version"
          :data-version="review.version"
          :disabled="draftPending"
          @click="discardDraft"
        >{{ t('apply.discard') }}</el-button>
        <el-button v-bind="unready" v-if="review.failed" @click="refreshStaged">{{ t('apply.refreshState') }}</el-button>
        <el-button
          v-bind="unready"
          v-else-if="review.changed"
          :key="'review' + review.version"
          :data-version="review.version"
          @click="acknowledge"
        >
          {{ t('apply.reviewed') }}
        </el-button>
        <el-button
          v-bind="unready"
          v-else
          :key="'apply' + review.version"
          :data-version="review.version"
          type="primary"
          :disabled="draftPending"
          @click="applyDraft"
        >
          {{ t('apply.applyNow') }}
        </el-button>
      </div>
    </template>

    <!-- 1. Applying, and the panel has not heard back. Normal, not an error. -->
    <template v-else-if="applying">
      <VbIcon name="loop" size="lg" class="vb-applybar__ico is-loading" />
      <div class="vb-applybar__body">
        <strong>{{ t('apply.applying') }}</strong>
        <p>{{ t('apply.applyingHint') }}</p>
      </div>
    </template>

    <!-- 2. The watchdog is ticking and a human has to say the panel survived. -->
    <template v-else-if="phase === 'awaiting_confirm'">
      <div class="vb-applybar__timer">
        <span class="vb-applybar__clock">{{ countdown }}</span>
        <span class="vb-applybar__unit">{{ t('apply.remaining') }}</span>
        <el-progress
          :percentage="progress"
          :show-text="false"
          :stroke-width="4"
          class="vb-applybar__progress"
        />
      </div>
      <div class="vb-applybar__body" role="status" aria-live="assertive">
        <!-- At 00:00 the watchdog has fired and the device is restoring the
             snapshot; the daemon just has not said so yet. Still offering
             "confirm" there is a lie measured on the stand: the countdown sat
             at zero for some fifteen seconds with the button live. -->
        <strong v-if="expired">{{ t('apply.expired') }}</strong>
        <strong v-else-if="unreachable">{{ t('apply.unreachable') }}</strong>
        <strong v-else-if="!confirmFailed">{{ t('apply.waiting') }}</strong>
        <strong v-else>{{ t('apply.confirmFailed') }}</strong>
        <p>
          {{
            expired
              ? t('apply.expiredHint')
              : unreachable
                ? t('apply.unreachableHint', { time: countdown })
                : confirmFailed
                  ? t('apply.confirmFailedHint')
                  : t('apply.waitingHint')
          }}
        </p>
      </div>
      <div v-if="!expired" class="vb-applybar__actions">
        <el-button v-bind="unready" type="primary" :loading="confirming" @click="confirm">
          {{ confirmFailed ? t('apply.retryConfirm') : t('apply.confirm') }}
        </el-button>
        <el-button v-bind="unready" @click="revertNow">{{ t('apply.cancelNow') }}</el-button>
      </div>
    </template>

    <!-- 3. Nobody confirmed: the device undid the change by itself. -->
    <template v-else-if="phase === 'reverted' && finished">
      <VbIcon name="undo" size="lg" class="vb-applybar__ico" />
      <div class="vb-applybar__body" role="alert">
        <strong>{{ t('apply.reverted') }}</strong>
        <p>{{ notice }}</p>
        <code v-if="applyState?.snapshot_id" class="vb-applybar__id">
          {{ t('apply.change', { id: applyState.snapshot_id }) }}
        </code>
      </div>
      <div class="vb-applybar__actions">
        <el-button v-bind="unready" @click="dismiss">{{ t('apply.close') }}</el-button>
      </div>
    </template>

    <!-- 4. The worst state, and the one that must not be hidden: the undo
         itself failed, so the answer is a cable, not a button. -->
    <template v-else-if="phase === 'revert_failed' && finished">
      <VbIcon name="alert" size="lg" class="vb-applybar__ico" />
      <div class="vb-applybar__body" role="alert">
        <strong>{{ t('apply.revertFailed') }}</strong>
        <p>{{ notice }}</p>
        <p>{{ t('apply.blocked') }}</p>
      </div>
      <div class="vb-applybar__actions">
        <el-button v-bind="unready" @click="refreshApply">{{ t('apply.refreshState') }}</el-button>
      </div>
    </template>
  </div>
</template>

<style scoped>
.vb-applybar {
  --bar-tone: var(--vb-text);

  position: sticky;
  bottom: 0;
  z-index: 20;
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
  align-items: center;
  padding: 16px 20px;
  border-top: 2px solid var(--vb-accent);
  background: var(--vb-surface);
  box-shadow: 0 -6px 18px rgb(0 0 0 / 8%);
}
/* The tone says how much it asks: nothing yet, a decision against the clock,
   news, trouble. */
.vb-applybar.is-draft {
  border-top: 1px solid var(--vb-border-strong);
}
.vb-applybar.is-applying {
  background: var(--vb-surface-2);
}
.vb-applybar.is-awaiting_confirm {
  --bar-tone: var(--el-color-warning);

  border-top-color: var(--el-color-warning);
  background: var(--el-color-warning-light-9);
}
.vb-applybar.is-reverted {
  background: var(--vb-accent-soft);
}
.vb-applybar.is-revert_failed,
.vb-applybar.is-failed {
  --bar-tone: var(--el-color-danger);

  border-top-color: var(--el-color-danger);
  background: var(--el-color-danger-light-9);
}
.vb-applybar:focus-visible {
  outline: 2px solid var(--vb-accent);
  outline-offset: -4px;
}
/* Not ready yet: the look of a disabled button without being one, since a
   disabled button drops the focus. */
.vb-applybar.is-settling button {
  opacity: 0.5;
  cursor: not-allowed;
}
.vb-applybar button {
  transition: opacity 0.15s;
}
.vb-applybar__ico {
  flex: none;
  font-size: 24px;
  color: var(--vb-accent-ink);
}
.is-revert_failed .vb-applybar__ico {
  color: var(--bar-tone);
}
.vb-applybar__ico.is-loading {
  animation: vb-applybar-turn 2s linear infinite;
}
@keyframes vb-applybar-turn {
  to {
    transform: rotate(1turn);
  }
}
@media (prefers-reduced-motion: reduce) {
  .vb-applybar__ico.is-loading {
    animation: none;
  }
}
.vb-applybar__timer {
  min-width: 208px;
}
.vb-applybar__clock {
  color: var(--bar-tone);
  font-family: var(--vb-font-mono);
  font-size: 30px;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
  line-height: 36px;
}
.vb-applybar__unit {
  margin-left: 8px;
  color: var(--vb-muted);
  font-size: 12px;
}
.vb-applybar__progress {
  --el-color-primary: var(--bar-tone);
  --el-border-color-lighter: color-mix(in srgb, var(--bar-tone) 35%, transparent);
}
.vb-applybar__body {
  flex: 1 1 320px;
  /* A flex item does not shrink below its content by default, so one
     unbreakable line widened the whole bar past a 360 px screen. */
  min-width: 0;
}
.vb-applybar__body strong {
  font-weight: 600;
}
.is-revert_failed .vb-applybar__body > strong,
.is-failed .vb-applybar__body > strong {
  color: var(--bar-tone);
}
.vb-applybar__techtoggle {
  font-size: 12px;
  text-decoration: none;
}
.vb-applybar__techtoggle:hover {
  text-decoration: underline;
}
.vb-applybar__head {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
}
.vb-applybar__diff {
  box-sizing: border-box;
  max-width: 920px;
  margin: 8px 0;
  border: 1px solid var(--vb-border);
  border-radius: 12px;
  font-size: 13px;
}
.vb-applybar__row {
  display: grid;
  grid-template-columns: 240px minmax(0, 1fr);
  gap: 4px 12px;
  align-items: center;
  box-sizing: border-box;
  min-height: 44px;
  padding: 8px 12px;
}
.vb-applybar__row + .vb-applybar__row {
  border-top: 1px solid var(--vb-border);
}
.vb-applybar__tech {
  display: grid;
  grid-template-columns: minmax(120px, max-content) minmax(0, 1fr);
  gap: 2px 16px;
  margin: 8px 0 4px;
  color: var(--vb-muted);
  font-family: var(--vb-font-mono);
  font-size: 12px;
}
.vb-applybar__diff dt,
.vb-applybar__unset,
.vb-applybar__diff s {
  color: var(--vb-muted);
}
.vb-applybar__diff dd,
.vb-applybar__tech dd {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 8px;
  min-width: 0;
  margin: 0;
  overflow-wrap: anywhere;
}
.vb-applybar__subject {
  display: block;
  color: var(--vb-text);
  overflow-wrap: anywhere;
}
.vb-applybar__body .vb-applybar__err {
  color: var(--el-color-danger);
}
/* The diff can be long; the countdown and the buttons may never be pushed off
   screen by it, so the list scrolls and the bar does not. */
@media (height <= 900px) {
  .vb-applybar__diff {
    max-height: 38vh;
    overflow: auto;
  }
}
.vb-applybar__body p {
  margin: 4px 0 0;
  color: var(--vb-muted);
  font-size: 12px;
  line-height: 18px;
}
.vb-applybar__body .vb-applybar__say {
  color: var(--vb-text);
  font-size: 13px;
  line-height: 20px;
}
.vb-applybar__id {
  display: inline-block;
  margin-top: 4px;
  color: var(--vb-muted);
  font-size: 12px;
  overflow-wrap: anywhere;
}
.vb-applybar__actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
.vb-applybar__actions .el-button + .el-button {
  margin-left: 0;
}
/* On a phone the bar stacks, but it never moves into a menu: a countdown to
   an automatic rollback is the one thing that may not be hidden. */
@media (width <= 600px) {
  .vb-applybar {
    flex-direction: column;
    align-items: stretch;
    gap: 8px;
    padding: 12px;
  }
  .vb-applybar__ico {
    display: none;
  }
  /* Stacked, the 320px of the row above become a height: a hole of half a
     phone between the question and its two buttons. */
  .vb-applybar__body {
    flex: none;
  }
  /* Two columns of six characters each is not a table, it is a puzzle: on a
     phone the name goes above the value, as in the accepted mockup. */
  .vb-applybar__diff {
    border: 0;
  }
  .vb-applybar__row {
    grid-template-columns: minmax(0, 1fr);
    gap: 0;
    min-height: 0;
    padding: 4px 0;
  }
  .vb-applybar__row + .vb-applybar__row {
    border-top: 0;
  }
  .vb-applybar__tech {
    grid-template-columns: minmax(0, 1fr);
    gap: 0;
  }
  .vb-applybar__tech dt {
    margin-top: 8px;
  }
  .vb-applybar__actions {
    flex-direction: column;
  }
  /* The main step on top, as in the confirmation. */
  .is-draft .vb-applybar__actions {
    flex-direction: column-reverse;
  }
}
</style>
