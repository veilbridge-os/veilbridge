<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { api, type NodeWithStatus, type RouteProbe, type RouteRule } from '@/api/client'
import VbIcon from '@/components/VbIcon.vue'
import { network, preview } from '@/lib/network'
import { familyVerdict, type PairSession } from '@/lib/pair'

const { session } = defineProps<{ session: PairSession }>()
const emit = defineEmits(['retry'])
const { t } = useI18n()
const router = useRouter()
const { query } = useRoute()
const nodes = ref<NodeWithStatus[]>([])
const p = computed(() => session.state)
const unread = ref<boolean>()
let reading = 0
let probing = false
let latest = Promise.resolve(false)
function refreshNodes() {
  latest = loadNodes(++reading)
  return latest
}
async function loadNodes(request: number): Promise<boolean> {
  const rows = await api.listNodes().catch(() => null)
  if (request !== reading) return latest
  unread.value = !rows
  if (rows) nodes.value = rows
  return !!rows
}
// A new read can change freshness even if the routing version is unchanged.
watch(p, refreshNodes, { immediate: true })
const sides = computed(() => [p.value.activeNodeID, p.value.secondNodeID])
const list = computed(() => p.value.draft ?? [])
const name = (id?: string) =>
  nodes.value.find((n) => n.node.id === id)?.node.name ?? t('routes.stateUnknown')
function via(r: RouteRule) {
  if (r.target === 'direct') return t('plan.directLabel')
  return name(r.exitNodeID || p.value.activeNodeID)
}
function viaProbe(id?: string) {
  const row = nodes.value.find((n) => n.node.id === id)
  if (unread.value) return t('pair.stale')
  if (!row || verdict.value) return t('pair.unverified')
  const badge = session.badge(row)
  return badge === 'nodes.working' ? t('pair.going', { name: name(id) }) : t(badge)
}
function display(v: string) {
  return session.defaults(v) ? t('pair.all') + ', ' + (v.includes(':') ? 'IPv6' : 'IPv4') : v
}
function status(r: RouteRule) {
  if (unread.value || session.stale || p.value.fault === 'routing fault')
    return 'routes.stateUnknown'
  if (!p.value.rules?.some((x) => JSON.stringify(x) === JSON.stringify(r)))
    return 'routes.stateUnapplied'
  if (r.target === 'direct') return 'pair.applied'
  const id = r.exitNodeID || p.value.activeNodeID
  if (!p.value.live?.includes(id ?? '')) return 'routes.stateBlocked'
  return nodes.value.find((n) => n.node.id === id)?.status?.ipv6Unavailable && r.value.includes(':')
    ? 'plan.noV6'
    : 'pair.applied'
}
const foreign = computed(() =>
  list.value.some((r) => r.exitNodeID && !sides.value.includes(r.exitNodeID)),
)
const locked = computed(() => session.stale || !!session.pending || p.value.action === 'trial')
const dialog = ref('')
const form = reactive({ id: '', value: '', to: '', note: '', all: false })
const keep = ref('')
const choices = ref<Record<string, string>>({})
const removed = computed(() =>
  list.value.filter((r) => r.exitNodeID && r.exitNodeID !== keep.value),
)
const verdict = computed(() => {
  const x = result.value
  if (x?.rule?.target !== 'tunnel') return
  const id = x.rule.exitNodeID || p.value.activeNodeID
  const row = nodes.value.find((n) => n.node.id === id)
  if (x.via === 'direct' || (x.via === 'connection' && x.connection !== id)) return t('pair.alarm')
  if (
    !unread.value &&
    !session.stale &&
    p.value.fault !== 'routing fault' &&
    p.value.live?.includes(id ?? '') &&
    familyVerdict(row, x.rule, x) === 'closed'
  )
    return t('pair.v6', { name: name(id) })
})
const address = ref('')
const result = ref<RouteProbe>()
const error = ref('')
const selection = ref('')
function open(kind: string, r?: RouteRule) {
  selection.value = session.selection
  session.message = ''
  error.value = ''
  keep.value = ''
  choices.value = {}
  Object.assign(form, {
    id: r?.id ?? '',
    value: r?.value ?? '',
    all: false,
    note: r?.note ?? '',
    to: r?.target === 'direct' ? 'direct' : (r?.exitNodeID ?? (r ? '' : String(query.node ?? ''))),
  })
  dialog.value = kind
}
let checking = 0
function invalidate() {
  if (probing) error.value = t('routes.probeFailed')
  probing = false
  checking++
  result.value = undefined
}
watch([() => p.value.version, () => session.stale], invalidate, { flush: 'sync' })
watch(unread, (failed) => {
  if (failed) invalidate()
})
onMounted(() => {
  if (query.leave) open('leave')
  if (query.node) open('edit')
})
async function send(rules: RouteRule[], action: 'apply' | 'draft' = 'apply', leave = false) {
  error.value = ''
  const activeNodeID = leave ? keep.value : p.value.activeNodeID
  const secondNodeID = leave ? '' : p.value.secondNodeID
  const removedRuleIDs = leave
    ? removed.value.filter((r) => choices.value[r.id] === 'delete').map((r) => r.id)
    : []
  await session.confirm(
    { action, rules, activeNodeID, secondNodeID, removedRuleIDs },
    dialog.value ? selection.value : session.selection,
  )
  result.value = undefined
  if (!session.message || session.message === 'pair.switching') dialog.value = ''
  if (!p.value.secondNodeID && !session.stale) await router.replace('/nodes')
}
const resolved = computed(() =>
  list.value
    .filter((r) => choices.value[r.id] !== 'delete')
    .map((r) => {
      if (!r.exitNodeID) return r
      const target = choices.value[r.id] === 'direct' ? 'direct' : 'tunnel'
      return { ...r, target, exitNodeID: undefined } as RouteRule
    }),
)
const complete = computed(() => keep.value && removed.value.every((r) => choices.value[r.id]))
function after(value: string, rules = resolved.value) {
  if (session.stale || p.value.fault === 'routing fault')
    return { warn: true, text: t('pair.stale') }
  const { kind, exits } = preview(value, rules, keep.value || p.value.activeNodeID)
  return { warn: kind !== 'tunnel', text: t('plan.' + kind, { name: exits.map(name).join(', ') }) }
}
const moving = computed(() =>
  list.value.filter((r) => !r.exitNodeID && r.target === 'tunnel').map((r) => r.value),
)
function save() {
  try {
    const next = [...remaining.value]
    const keys = new Set(next.map((r) => network(r.value).key))
    const values = form.all ? ['0.0.0.0/0', '::/0'] : [form.value]
    for (const value of values) {
      const n = network(value)
      if (keys.has(n.key)) {
        if (form.all) continue
        error.value = t('routes.conflict')
        return
      }
      const direct = form.to === 'direct'
      next.push({
        id: form.id || crypto.getRandomValues(new Uint32Array(2)).join('-'),
        kind: 'subnet',
        target: direct ? 'direct' : 'tunnel',
        value: n.value,
        note: form.note,
        exitNodeID: direct ? undefined : form.to || undefined,
      })
    }
    if (next.length === list.value.length && !form.id) error.value = t('routes.conflict')
    else void send(next)
  } catch {
    error.value = t('routes.errNotNet')
  }
}
const remaining = computed(() => list.value.filter((r) => r.id !== form.id))
async function check(value: string) {
  address.value = value
  result.value = undefined
  error.value = ''
  probing = true
  const request = ++checking
  const seen = p.value.version
  try {
    const [x, current] = await Promise.all([
      api.command({ action: 'probe', version: seen ?? '', target: value }),
      refreshNodes(),
    ])
    if (request !== checking || value !== address.value) return
    if (session.stale || !current || !x.probe) error.value = t('routes.probeFailed')
    else result.value = x.probe
  } catch {
    if (request !== checking) return
    error.value = t('routes.probeFailed')
    await session.read()
  } finally {
    if (request === checking) probing = false
  }
}
</script>
<template>
 <section v-if="unread===undefined"><el-skeleton :rows="4" animated /></section>
 <section v-else class="pair-rules">
 <h1>{{ t('routes.title') }}</h1>
 <header><b><VbIcon name="node"/> {{ t('pair.primaryNode') }} · {{ name(p.activeNodeID) }}</b><router-link class="vb-textact" to="/nodes">{{ t('routes.connChange',{screen:t('nav.nodes')}) }}</router-link></header>
 <el-card shadow="never">
 <div class="bar"><strong>{{ t('routes.listTitle') }}</strong><el-button :disabled="locked || !session.clean" @click="open('edit')"><VbIcon name="plus"/>{{ t('routes.add') }}</el-button></div>
 <b>{{ t('routes.checkTitle') }}</b>
 <div class="bar probe"><el-input v-model="address" placeholder="192.0.2.10" :aria-label="t('routes.checkTitle')" @input="invalidate(); error=''" @keyup.enter="check(address)" />
 <el-button :disabled="locked" @click="check(address)"><VbIcon name="target"/>{{ t('routes.check') }}</el-button></div>
 <p v-if="result">{{ result.rule ? t('routes.probeByRule',{rule:display(result.rule.value)}) : t('routes.probeNoRule') }}
 {{ session.stale ? t('pair.stale') : result.noRoute || result.via==='blocked' ? t('routes.stateBlocked') : result.via==='direct'?t('routes.toDirect'):viaProbe(result.connection) }}</p>
 <b v-if="verdict" :class="{danger:verdict===t('pair.alarm')}">{{ verdict }}</b>
 <p v-if="unread || session.stale || p.fault === 'routing fault'">{{ t('plan.unread') }}</p>
 <el-button v-if="(unread || session.stale) && !dialog" @click="emit('retry')">{{ t('plan.reread') }}</el-button>
 <p v-if="!dialog && (error || session.message)">{{ error || (session.message && t(session.message)) }}</p>
 <div v-if="!session.clean" class="bar">{{ t('routes.bannerUnappliedTitle') }}
 <el-button :disabled="locked" @click="send(list)">{{ t('routes.applyAgain') }}</el-button>
 <el-button :disabled="locked" @click="send(p.rules??[],'draft')">{{ t('apply.discard') }}</el-button>
 </div>
 <div class="line labels"><b>{{ t('plan.what') }}</b><b>{{ t('routes.colTo') }}</b><b>{{ t('routes.colState') }}</b><b>{{ t('routes.colNote') }}</b></div>
 <div v-for="r in list" :key="r.id" class="line">
 <b>{{ display(r.value) }}</b>
 <div><VbIcon :name="r.target==='tunnel'?'node':'globe'"/> {{ via(r) }} <el-tag v-if="!r.exitNodeID && r.target==='tunnel'" type="info">{{ t('pair.primary') }}</el-tag></div>
 <div><el-tag :type="status(r)==='pair.applied'?'success':'info'">{{ t(status(r)) }}</el-tag></div>
 <span v-if="r.note"><span class="note-label">{{ t('routes.colNote') }} · </span>{{ r.note }}</span><span v-else/>
 <div class="tools">
 <el-button :disabled="locked" @click="check(session.defaults(r.value) ? (r.value.includes(':') ? '2001:db8::1' : '192.0.2.1') : r.value.split('/')[0])"><VbIcon name="target"/>{{ t('routes.check') }}</el-button>
 <el-button text :aria-label="t('routes.edit')" :disabled="locked || !session.clean" @click="open('edit',r)"><VbIcon name="edit"/></el-button>
 <el-button text :aria-label="t('routes.delete')" :disabled="locked || !session.clean" @click="open('delete',r)"><VbIcon name="trash"/></el-button>
 </div></div>
 <small>{{ t('pair.order') }}</small>
 </el-card>
 <el-dialog :model-value="!!dialog" @close="dialog=''" :title="dialog==='leave'?t('pair.leave'):dialog==='delete'?t('routes.delete'):form.id?t('routes.dialogEdit',{value:display(form.value)}):t('routes.dialogNew')" width="min(480px, calc(100vw - 28px))">
 <p v-if="selection!==session.selection">{{ t('plan.reopen') }}</p>
 <div v-else-if="dialog==='delete'" class="fields">
 <b>{{ display(form.value) }}</b>
 <p :class="{danger:after(form.value,remaining).warn}">{{ after(form.value,remaining).text }}</p>
 <el-button :disabled="locked" @click="send(remaining)">{{ t('routes.delete') }}</el-button>
 </div>
 <div class="fields" v-else-if="dialog==='edit'">
 <el-checkbox v-if="!form.id" v-model="form.all">{{ t('pair.all') }}</el-checkbox>
 <p v-if="form.all" class="danger">{{ t('routes.intentHint_all') }}. {{ t('routes.proofBoth') }} {{ t('routes.allHint') }}</p>
 <label v-else>{{ t('routes.net') }}<el-input v-model="form.value" /></label>
 <label>{{ t('routes.colTo') }}
 <select v-model="form.to"><option value="">{{ t('pair.primary') }}</option>
 <option v-for="{node} in nodes" :key="node.id" :value="node.id">{{ node.name }}</option>
 <option value="direct">{{ t('routes.toDirect') }}</option></select></label>
 <label>{{ t('routes.note') }}<el-input v-model="form.note" /></label>
 <el-button type="primary" :disabled="locked || (form.all && form.to==='direct')" @click="save">{{ t('routes.save') }}</el-button>
 </div>
 <div class="fields" v-else>
 <p>{{ t('plan.off') }}</p>
 <p v-if="foreign || !session.clean">{{ t('plan.resolve') }}</p>
 <template v-else>
 <label>{{ t('plan.keep') }}<select v-model="keep" @change="choices={}">
 <option disabled value="">{{ t('plan.choose') }}</option>
 <option v-for="id in sides" :key="id" :value="id">{{ name(id) }}</option></select></label>
 <template v-if="keep">
 <p v-if="keep!==p.activeNodeID && moving.length">{{ t('pair.moves',{name:name(keep)}) }} {{ moving.map(display).join(', ') }}</p>
 <label v-for="r in removed" :key="r.id">{{ display(r.value) }} {{ r.note }}
 <select v-model="choices[r.id]">
 <option disabled :value="undefined">{{ t('plan.choose') }}</option>
 <option value="tunnel">{{ t('routes.toConn',{name:name(keep)}) }}</option>
 <option value="direct">{{ t('routes.toDirect') }}</option>
 <option value="delete">{{ t('plan.delete') }}</option>
 </select>
 <span v-if="choices[r.id]==='delete'" :class="{danger:complete && after(r.value).warn}">{{ !complete?t('plan.choose'):after(r.value).text }}</span>
 </label>
 </template>
 <el-button type="primary" :disabled="locked || !complete" @click="send(resolved,'apply',true)">{{ t('pair.leave') }}</el-button>
 </template>
 </div>
 <p role="alert">{{ unread || session.stale ? t('plan.unread') : error || (session.message && t(session.message)) }}</p>
 <el-button class="reread" v-if="unread || session.stale" @click="emit('retry')">{{ t('plan.reread') }}</el-button>
 <el-button @click="dialog=''">{{ t('routes.close') }}</el-button>
 </el-dialog>
 </section>
</template>
<style scoped>
.pair-rules,.fields {display:grid;gap:14px;min-width:0;overflow-wrap:anywhere}
.reread { margin: 8px 8px 8px 0 }
@media(min-width:621px){.note-label{display:none}}
h1 {font-size:22px;line-height:32px;margin:0}
header,.bar,.tools {display:flex;align-items:center;gap:8px;flex-wrap:wrap}
header,.bar {justify-content:space-between}
header {padding:16px;background:var(--vb-surface);border:1px solid var(--vb-border);border-radius:12px}
.bar strong {font-size:17px}
.bar {margin-bottom:12px}
.probe {justify-content:flex-start;margin-top:8px}
.probe .el-input {max-width:320px}
svg {vertical-align:middle;margin-right:4px}
.line {display:grid;grid-template-columns:1fr 1.15fr 1fr 1fr 246px;align-items:center;gap:12px;border-top:1px solid var(--vb-border);padding:12px 0}
.line>* {min-width:0}
.line .el-tag {white-space:normal;height:auto;min-height:24px}
.el-button :deep(span) {gap:6px}
.tools .is-text {width:44px;padding:0}
small {display:block;border-top:1px solid var(--vb-border);padding-top:12px;color:var(--vb-muted)}
@media(max-width:1050px){.line{grid-template-columns:repeat(4,1fr)}.tools{grid-column:1/-1}}
@media(max-width:620px){.line{grid-template-columns:1fr}.labels,.line span:empty{display:none}.tools{justify-content:space-between}.bar strong{font-size:16px}}
select {width:100%;display:block;padding:9px;background:var(--vb-surface);color:inherit;border:1px solid var(--vb-border);border-radius:8px}
.danger {color:var(--el-color-danger);display:block}
.el-button,select {min-height:44px;margin:0}
</style>
