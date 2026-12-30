<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ApiError, api, type NodeWithStatus } from '@/api/client'

import VbIcon from '@/components/VbIcon.vue'
import { useBytes } from '@/lib/bytes'
import { PairSession } from '@/lib/pair'

const { fmtTraffic } = useBytes()
const { t } = useI18n()
const nodes = ref<NodeWithStatus[]>([])
const loading = ref(false)
const busy = ref('')
const connecting = ref('')
function statsFailed(row: NodeWithStatus) {
  return row.status?.lastError === 'cannot read tunnel statistics'
}

const notice = ref('')
let timer: ReturnType<typeof setInterval>
function reason(message: string) {
  if (message.includes('cannot read tunnel statistics')) return t('nodes.retryStats')
  if (message.includes('tunnel interface lost')) return t('tiles.downTitle')
  if (message.includes('module setup failed: disconnect the active tunnel first'))
    return t('nodes.setupRefusal')
  if (message.includes('context canceled')) return t('nodes.cancelled')
  if (message.includes('already in progress')) return t('nodes.busy')
  if (message.includes('same client identity')) return t('nodes.conflict')
  if (message.includes('context deadline exceeded')) return t('nodes.dnsTimeout')
  if (message.includes('cannot resolve Endpoint')) return t('nodes.unknownHost')
  if (message.includes('cannot replace routed tunnel without TUN')) return t('nodes.noTun')
  if (message.includes('cannot start tunnel')) return t('nodes.startError')
  if (message.includes('routes')) return t('nodes.routeError')
  if (message.includes('cannot save') || message.includes('cannot disconnect'))
    return t('nodes.saveError')
  if (message.includes('did not complete the handshake')) return t('nodes.timeout')
  const unsupported = message.match(/\b(AdvancedSecurity|Relay_?Key|Relay_?Path)\b/i)
  if (unsupported) return t('nodes.unsupported', { name: unsupported[0] })
  const parameter = message.match(
    /\b(HeaderProtectionKey|PresharedKey|DNS|AllowedIPs|ListenPort|FwMark|Obfuscation|PersistentKeepalive|PrivateKey|PublicKey|Endpoint|Address|MTU|[ihs][1-5]|jc|jmin|jmax|random_trailers|disable_cookies|content_padding_addition|rekey_after_time|rekey_timeout|reject_after_time|keepalive_timeout|max_handshake_attempts)\b/i,
  )
  if (parameter) return t('nodes.invalid', { name: parameter[0] })
  return t('nodes.startError')
}
function warning(name: string) {
  if (name === 'DNS entry') return t('nodes.dnsSkipped')
  if (name === 'Extra brackets') return t('nodes.brackets')
  if (name === 'Empty list item') return t('nodes.emptyItem')
  if (name === 'Address') return t('nodes.extra')
  if (name.startsWith('line ')) return t('nodes.unknown', { n: name.slice(5) })
  return t('nodes.ignored', { name })
}
const confirming = ref(false)
const importOpen = ref(false)
const confText = ref('')
const editing = ref<NodeWithStatus['node']>()
const title = ref('')
const issue = ref('')
const cleanTitle = computed(() => title.value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ''))
const tooLong = computed(() => Array.from(cleanTitle.value).length > 64)
const duplicate = computed(() =>
  nodes.value.some(({ node }) => node.id !== editing.value?.id && node.name === cleanTitle.value),
)
function openEditor(node?: NodeWithStatus['node']) {
  editing.value = node
  title.value = node?.name ?? ''
  issue.value = ''
  importOpen.value = true
}

/** An ended session is explained on the login screen, not over it. */
function complain(e: unknown, what = '') {
  if (e instanceof ApiError && e.status === 401) return
  ElMessage.error(`${what}${reason((e as Error).message)}`)
}

const session = reactive(new PairSession(api.pair, api.command))
const pair = computed(() => session.state)
const dual = computed(() => !!pair.value.secondNodeID)
const trial = computed(() => pair.value.action === 'trial')
const locked = computed(() => !!busy.value || !!session.pending || session.stale || trial.value)
const choice = ref<NodeWithStatus>()
const reserved = ref('')
let version: string | undefined
const selected = computed(() => session.selected(nodes.value))
const saved = computed(() => nodes.value.filter((n) => !selected.value.includes(n)))
const pins = (id: string) => session.pins(id)
const direct = computed(() => session.direct)
const label = (row: NodeWithStatus) => session.badge(row)
const previous = computed(() =>
  [pair.value.activeNodeID, pair.value.secondNodeID].find((id, i) => id !== pair.value.live?.[i]),
)
const named = (id?: string) => nodes.value.find((n) => n.node.id === id)?.node.name
const trialIndex = computed(() => (previous.value === pair.value.activeNodeID ? 0 : 1))
function replacement(id: string, index: number) {
  const other = selected.value[1 - index]
  const text = [t('pair.break', { name: named(id) })]
  if (!index && pair.value.rules?.some((r) => r.target === 'tunnel' && !r.exitNodeID))
    text.push(t('pair.moves', { name: choice.value?.node.name }))
  const bound = pair.value.rules?.filter((r) => r.exitNodeID === id).map((r) => r.value)
  if (bound?.length) text.push(t('pair.bound', { nets: bound.join(', ') }))
  if (index && choice.value && !session.routes(choice.value.node.id, index).length)
    text.push(t('pair.empty', { name: choice.value.node.name }))
  if (other) text.push(t('pair.stays', { name: other.node.name }))
  return text.join(' ')
}

function choose(row: NodeWithStatus) {
  if (!selected.value.length) return change(row.node.id, 'activate')
  session.message = ''
  version = pair.value.version
  choice.value = row
}
const confirmation = ref<HTMLElement>()
async function revealTrial() {
  await nextTick()
  confirmation.value?.scrollIntoView()
}
const feedback = ref<HTMLElement>()
function reveal(key: string, old: string) {
  if (key && key !== 'pair.switching' && old !== 'pair.rollback') feedback.value?.scrollIntoView()
}
watch(() => session.message, reveal, { flush: 'post' })
async function submit(action: 'apply' | 'main' | 'second' | 'keep' | 'undo') {
  const target = choice.value?.node.id
  choice.value = undefined
  notice.value = ''
  if (target && version !== pair.value.version) {
    session.message = 'pair.changed'
    return refresh()
  }
  if (action === 'main' && !dual.value && target) return change(target, 'activate')
  const decision = action === 'keep' || action === 'undo'
  const command =
    action === 'apply'
      ? {
          activeNodeID: selected.value[0]?.node.id,
          secondNodeID: target,
          rules: pair.value.draft ?? [],
        }
      : decision
        ? { token: session.token }
        : { target }
  await session.send({ action, ...command }, decision ? pair.value.version : version)
  if (!decision && action !== 'apply' && (session.token || session.message === 'pair.rollback'))
    void revealTrial()
  await refresh()
}

let revision = 0
async function refresh() {
  const request = ++revision
  loading.value = true
  try {
    const [result] = await Promise.all([api.listNodes(), session.read()])
    if (request === revision) nodes.value = result
  } catch (e) {
    if (request === revision) {
      session.stale = true
      complain(e)
    }
  } finally {
    if (request === revision) loading.value = false
  }
}

async function doImport() {
  const node = editing.value
  if ((!node && !confText.value.trim()) || busy.value || issue.value || tooLong.value) return
  session.message = ''
  busy.value = 'import'
  try {
    if (node) await api.renameNode(node.id, node.name, title.value)
    else await api.importConfig(confText.value, title.value || undefined)
    notice.value = node ? '' : t('nodes.imported')
    importOpen.value = false
    confText.value = ''
    await refresh()
  } catch (e) {
    if (e instanceof ApiError && (e.status === 409 || (node && e.status === 404))) {
      issue.value = e.status === 404 ? 'deleted' : node ? 'nameConflict' : 'exists'
      await refresh()
    } else complain(e, node ? '' : `${t('nodes.importFailed')}: `)
  } finally {
    busy.value = ''
  }
}

async function change(id: string, action: 'activate' | 'deactivate' | 'remove') {
  if (busy.value) return
  // A confirmed removal takes precedence over an outstanding list request.
  revision++
  notice.value = ''
  session.message = ''
  busy.value = id
  try {
    if (action === 'activate') {
      connecting.value = id
      await api.activateNode(id)
      notice.value = ''
    } else if (action === 'deactivate') {
      await api.deactivateNode(id)
    } else {
      await api.removeNode(id)
    }
  } catch (e) {
    if (action === 'activate' && !(e instanceof ApiError && e.status === 401))
      notice.value = (e as Error).message.includes('module setup failed:')
        ? ''
        : reason((e as Error).message)
    else complain(e)
  } finally {
    connecting.value = ''
    await refresh()
    if (nodes.value.find((row) => row.node.id === id)?.status?.lastError) notice.value = ''
    busy.value = ''
  }
}

async function remove(id: string) {
  if (pins(id).length) {
    reserved.value = pins(id)
      .map((r) => r.value)
      .filter((v, i, all) => all.indexOf(v) === i)
      .join(', ')
    return
  }
  confirming.value = true
  try {
    await ElMessageBox.confirm(t('nodes.confirmRemove'), t('nodes.confirm'), {
      type: 'warning',
    })
  } catch {
    return
  } finally {
    confirming.value = false
  }
  await change(id, 'remove')
}

function handshake(row: NodeWithStatus): string {
  const a = row.status?.handshakeAgeSec
  if (a === undefined || a < 0) return t('nodes.never')
  return t('nodes.ago', { n: a })
}

function state(row: NodeWithStatus) {
  if (dual.value && selected.value.includes(row)) return t(label(row))
  if (row.status?.attemptId || connecting.value === row.node.id)
    return t('nodes.connecting', { name: row.node.name })
  if (statsFailed(row)) return t('nodes.statsError')
  if (row.status?.restoring) return t('nodes.restoring')
  if (!row.status?.active) return t('nodes.off')
  const age = row.status.handshakeAgeSec
  if (age < 0) return t('nodes.waiting')
  return t(label(row))
}

onMounted(() => {
  refresh().then(revealTrial)
  timer = setInterval(() => {
    if (
      choice.value ||
      busy.value ||
      session.pending ||
      loading.value ||
      importOpen.value ||
      confirming.value
    )
      return
    if (
      dual.value ||
      session.stale ||
      nodes.value.some(
        (row) =>
          row.status?.restoring || row.status?.active || row.status?.attemptId || statsFailed(row),
      )
    ) {
      notice.value = ''
      refresh()
    }
  }, 5000)
})
onUnmounted(() => {
  clearInterval(timer)
})
</script>

<template>
  <h1>{{ t('nav.nodes') }}</h1>
  <div class="actions">
    <el-button type="primary" :disabled="locked || loading" @click="openEditor()">{{ t('nodes.importConfig') }}</el-button>
    <el-button @click="refresh" :disabled="!!busy || !!session.pending" :loading="loading">{{ t('nodes.refresh') }}</el-button>
  </div>
  <p v-if="notice" role="status">{{ notice }}</p>
  <p v-if="!loading && !nodes.length">{{ t('nodes.empty') }}</p>
  <p v-if="session.pending" role="status">{{ t('pair.switching') }}</p>
  <p ref="feedback" style="scroll-margin-top:80px" v-if="(!loading && session.stale) || (session.message && session.message !== 'pair.rollback')" role="alert">{{ t(session.message === 'pair.unknown' ? session.message : session.stale ? 'pair.stale' : session.message) }}</p>
  <p v-if="pair.fault === 'routing fault' && !session.pending" role="alert">{{ t('pair.unverified') }}</p>
  <article ref="confirmation" style="scroll-margin-top:80px" v-if="trial && !session.stale" class="trial">
    <b>{{ named(previous) }} → {{ named(pair.live?.[trialIndex]) }}</b>
    <strong>{{ t(session.token ? 'pair.trial' : 'pair.rollback') }}</strong>
    <div v-if="session.token" class="actions">
      <el-button type="primary" :disabled="!!session.pending || session.stale" @click="submit('keep')">{{ t('pair.keep') }}</el-button>
      <el-button :disabled="!!session.pending || session.stale" @click="submit('undo')">{{ t('nodes.back') }}</el-button>
    </div>
  </article>
<template v-if="!session.stale && pair.rules?.length && pair.fault!=='routing fault'"><template v-for="v6 in [false,true]" :key="String(v6)"><el-alert v-if="session.fallback(v6)" type="warning" :closable="false" :title="t(session.directLabel(v6),{family:v6?'IPv6':'IPv4'})"/></template></template>
  <section class="cards">
    <article v-for="(row, index) in selected" :key="row.node.id">
      <header>
        <VbIcon name="node" />
        <div><strong>{{ row.node.name }}</strong><small>{{ t(index ? 'pair.second' : 'pair.primary') }}</small></div>
        <el-tag :type="label(row)==='nodes.working'?'success':label(row)==='pair.silent'?'danger':'info'">{{ state(row) }}</el-tag>
        <button class="vb-textact rename" :disabled="locked" @click="openEditor(row.node)">{{ t('dev.rename') }}</button>
      </header>
      <div v-if="label(row)==='pair.silent'" class="failure">{{ t('pair.isolated') }}</div>
      <div v-if="session.routes(row.node.id,index).length">
        <b>{{ session.coverage(row,index,t('pair.all')) }}</b>
        <small v-if="row.status?.ipv6Unavailable">{{ t('plan.noV6') }}</small>
        <small v-if="session.exceptions(row.node.id,index).length">{{ t('pair.direct') }} {{ session.exceptions(row.node.id,index).map(r => r.value).join(', ') }}</small>
      </div>
      <div v-else-if="dual">
        {{ t('pair.empty',{name:row.node.name}) }}
        <el-button style="display:block;margin-top:8px" :disabled="locked" @click="$router.push({path:'/routes',query:{node:row.node.id}})">{{ t('routes.add') }}</el-button>
      </div>
      <div class="metrics" v-if="row.status && !session.stale && !statsFailed(row)">
        <span>{{ t('pair.last') }}<small>{{ handshake(row) }}</small></span>
        <span>{{ t('pair.rx') }}<small>{{ fmtTraffic(row.status.rxBytes) }}</small></span>
        <span>{{ t('pair.tx') }}<small>{{ fmtTraffic(row.status.txBytes) }}</small></span>
      </div>
      <small v-if="!dual && row.status?.driver">{{ t(row.status.driver === 'module' ? 'nodes.moduleDriver' : 'nodes.goDriver') }}
        <span v-if="row.status.fallback"> · {{ t(`nodes.fallback.${row.status.fallback}`) }}</span>
      </small>
      <div v-for="item in row.node.warnings" :key="item">{{ warning(item) }}</div>
      <div v-if="row.status?.dnsWarning">{{ t('nodes.dnsWarning') }}</div>
      <p v-if="row.status?.lastError && label(row) !== 'pair.silent'" class="failure">{{ row.status.lastError === 'server not responding' ? t('pair.silent') : reason(row.status.lastError) }}</p>
      <div class="actions" v-if="!dual">
        <el-button v-if="row.status?.previousId && !row.status.dataConfirmed && nodes.some(n => n.node.id === row.status?.previousId)" :disabled="locked" @click="change(row.status.previousId, 'activate')">{{ t('nodes.back') }}</el-button>
        <el-button :disabled="locked" @click="change(row.node.id, 'deactivate')">{{ t('nodes.deactivate') }}</el-button>
        <el-button :disabled="locked || !!pins(row.node.id).length" @click="remove(row.node.id)">{{ t('nodes.remove') }}</el-button>
      </div>
    </article>
  </section>
  <div v-if="dual" class="actions"><el-button :disabled="locked" @click="$router.push('/routes?leave=1')">{{ t('pair.leave') }}</el-button></div>
  <section v-if="saved.length" class="cards">
  <article class="saved">
    <strong>{{ t('pair.saved') }}</strong>
    <section v-for="row in saved" :key="row.node.id">
      <header><VbIcon name="node" /><b>{{ row.node.name }}</b><el-tag type="info">{{ session.pending === row.node.id ? t('nodes.checking') : state(row) }}</el-tag></header>
      <button class="vb-textact rename" :disabled="locked" @click="openEditor(row.node)">{{ t('dev.rename') }}</button>
      <small v-if="pins(row.node.id).length">{{ t('pair.closed') }} {{ [...new Set(pins(row.node.id).map(r=>r.value))].join(', ') }} <router-link class="vb-textact" to="/routes">{{ t('pair.rules') }}</router-link></small>
      <div v-for="item in row.node.warnings" :key="item">{{ warning(item) }}</div>
      <p v-if="row.status?.lastError" class="failure">{{ row.status.lastError === 'server not responding' ? t('pair.silent') : reason(row.status.lastError) }}</p>
      <div class="actions">
        <el-button type="primary" :disabled="locked" @click="choose(row)">{{ t('nodes.activate') }}</el-button>
        <el-button :disabled="locked || !!pins(row.node.id).length" @click="remove(row.node.id)">{{ t('nodes.remove') }}</el-button>
      </div>
    </section>
  </article>
  </section>
  <div v-if="nodes.length" class="actions">
    <el-button @click="$router.push('/routes')">{{ t('pair.rules') }}</el-button>
  </div>
  <el-dialog destroy-on-close :model-value="!!choice" :title="choice ? t('pair.join', {name:choice.node.name}) : ''" width="min(480px, calc(100vw - 28px))" @close="choice = undefined">
    <div v-if="choice" class="options">
      <div>{{ t(dual ? 'pair.full' : 'pair.addHint',{name:choice.node.name}) }}</div>
      <template v-if="!dual && session.clean">
        <p>{{ t('pair.remains',{name:selected[0]?.node.name}) }}</p>
        <el-button type="primary" :disabled="locked" @click="submit('apply')">{{ t('pair.together') }}</el-button>
      </template>
      <p v-if="!dual && !session.clean">{{ t('pair.review') }}</p>
      <template v-for="(row,index) in selected" :key="row.node.id">
        <p>{{ replacement(row.node.id,index) }}</p>
        <el-button :disabled="locked" @click="submit(index ? 'second' : 'main')">{{ t('pair.replace',{name:row.node.name}) }}</el-button>
      </template>
      <small v-if="direct.length">{{ t('pair.direct') }} {{ direct.map(r=>r.value).join(', ') }}</small>
      <el-button @click="choice=undefined">{{ t('routes.close') }}</el-button>
    </div>
  </el-dialog>
  <el-dialog :model-value="!!reserved" :title="t('pair.reserved')" width="min(440px, calc(100vw - 28px))" @close="reserved=''">
    <p>{{ t('pair.used') }} {{ reserved }}</p>
    <router-link class="vb-textact" to="/routes">{{ t('pair.rules') }}</router-link>
  </el-dialog>

  <el-dialog v-model="importOpen" @closed="confText = ''" :title="t(editing ? 'nodes.rename' : 'nodes.importTitle')" width="min(480px, calc(100vw - 28px))">
    <label>{{ t(editing ? 'rt.name' : 'nodes.optional') }}
      <el-input v-model="title" @input="issue = editing ? issue : ''" :placeholder="t('nodes.example')" />
    </label>
    <p v-if="issue" role="alert" class="failure">{{ t(`nodes.${issue}`) }}</p>
    <p v-else-if="tooLong" role="alert" class="failure">{{ t('nodes.limit') }}</p>
    <p v-else-if="duplicate" role="status" style="color:var(--el-color-warning)">{{ t('nodes.duplicate') }}</p>
    <label v-if="!editing">{{ t('nodes.file') }}
    <el-input
      v-model="confText"
      type="textarea"
      :rows="14"
      placeholder="[Interface]&#10;PrivateKey = …&#10;…&#10;[Peer]&#10;…"
    />
    </label>
    <template #footer>
      <div class="actions" style="margin:0; justify-content:flex-end">
      <el-button @click="importOpen = false">{{ t('nodes.cancel') }}</el-button>
      <el-button type="primary" :loading="!!busy" :disabled="!!issue || tooLong || (!!editing && !cleanTitle)" @click="doImport">{{ t(editing ? 'dev.save' : 'nodes.import') }}</el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
h1 { font-size:22px; margin:0 0 16px }
.el-alert + .cards { margin-top:16px }
.cards { display:grid; grid-template-columns:repeat(auto-fit,minmax(min(345px,100%),1fr)); gap:16px }
article {
  background:var(--vb-surface);
  border:1px solid var(--vb-border);
  border-radius:12px;
  padding:18px;
  line-height:1.55;
  overflow-wrap:anywhere;
  min-width:0;
}
article, .options { display:flex; flex-direction:column; gap:12px }
.actions, header, .metrics { display:flex; align-items:center; gap:12px; flex-wrap:wrap }
header { display:grid; grid-template-columns:auto minmax(0,1fr) auto }
header svg { color:var(--vb-accent); font-size:20px }
strong { font-size:17px }
small { display:block; font-size:13px; color:var(--vb-muted) }
.metrics { justify-content:space-between; color:var(--vb-muted); font-size:12px }
.metrics small { color:var(--vb-text); font-size:14px }
.cards header { padding-bottom:12px; border-bottom:1px solid var(--vb-border) }
.saved section,.options p { margin:0; padding-top:14px; border-top:1px solid var(--vb-border) }
article,.actions,.cards { margin-bottom:16px }
.cards article { margin:0 }
article .actions { margin:12px 0 0 }
.options .el-button,.actions .el-button { margin:0; white-space:normal; height:auto; min-height:40px }
.options .el-button { line-height:1.45; overflow-wrap:anywhere }
.failure { margin:0; color:var(--el-color-danger) }
.rename {grid-column:1/-1; width:144px; height:44px; margin:0 0 0 26px; padding:0; text-decoration:none}
header > :first-child {align-self:start; margin-top:4px}
label {display:block; margin-top:12px}
.cards article {container-type:inline-size}
@container (width < 420px){
  .cards header { grid-template-columns:auto minmax(0,1fr);row-gap:6px }
  .cards header .el-tag { grid-column:2; justify-self:start; max-width:100% }
}
@media(max-width:768px){
  article { padding:14px }
  .options .el-button,.actions .el-button { min-height:44px }
  .actions .el-button { flex:1 1 auto }
}
</style>
