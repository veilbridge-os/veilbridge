<script setup lang="ts">
import { ElMessage, ElMessageBox } from 'element-plus'
import { onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ApiError, api, type NodeWithStatus } from '@/api/client'

const { t } = useI18n()
const nodes = ref<NodeWithStatus[]>([])
const loading = ref(false)
const busy = ref('')
const connecting = ref('')
const cancelling = ref('')
let poll: ReturnType<typeof setInterval> | undefined

async function cancelAttempt(id: string, token: string) {
  if (cancelling.value) return
  cancelling.value = token
  try {
    await api.cancelActivation(id, token)
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 409)) complain(e)
  } finally {
    cancelling.value = ''
    await refresh()
  }
}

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

/** An ended session is explained on the login screen, not over it. */
function complain(e: unknown, what = '') {
  if (e instanceof ApiError && e.status === 401) return
  ElMessage.error(`${what}${reason((e as Error).message)}`)
}

let revision = 0
async function refresh() {
  const request = ++revision
  loading.value = true
  try {
    const result = await api.listNodes()
    if (request === revision) nodes.value = result
  } catch (e) {
    if (request === revision) complain(e)
  } finally {
    if (request === revision) loading.value = false
  }
}

async function doImport() {
  if (!confText.value.trim() || busy.value) return
  busy.value = 'import'
  try {
    await api.importConfig(confText.value)
    notice.value = t('nodes.imported')
    importOpen.value = false
    confText.value = ''
    await refresh()
  } catch (e) {
    complain(e, `${t('nodes.importFailed')}: `)
  } finally {
    busy.value = ''
  }
}

async function change(id: string, action: 'activate' | 'deactivate' | 'remove') {
  if (busy.value) return
  // A confirmed removal takes precedence over an outstanding list request.
  revision++
  notice.value = ''
  busy.value = id
  try {
    if (action === 'activate') {
      connecting.value = id
      poll = setInterval(() => {
        if (!loading.value && !cancelling.value) refresh()
      }, 400)
      await api.activateNode(id)
      notice.value = t('nodes.activated')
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
    clearInterval(poll)
    connecting.value = ''
    await refresh()
    if (nodes.value.find((row) => row.node.id === id)?.status?.lastError) notice.value = ''
    busy.value = ''
  }
}

async function remove(id: string) {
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
  if (row.status?.attemptId || connecting.value === row.node.id)
    return t('nodes.connecting', { name: row.node.name })
  if (statsFailed(row)) return t('nodes.statsError')
  if (row.status?.restoring) return t('nodes.restoring')
  if (!row.status?.active) return t('nodes.off')
  const age = row.status.handshakeAgeSec
  if (age < 0) return t('nodes.waiting')
  if (age >= 180) return t('nodes.stale')
  return row.status.dataConfirmed ? t('nodes.working') : t('nodes.pending')
}

onMounted(() => {
  refresh()
  timer = setInterval(() => {
    if (busy.value || loading.value || importOpen.value || confirming.value) return
    if (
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
  clearInterval(poll)
})
</script>

<template>
  <div class="actions">
    <el-button type="primary" :disabled="!!busy || loading" @click="importOpen = true">{{ t('nodes.importConfig') }}</el-button>
    <el-button @click="refresh" :disabled="!!busy" :loading="loading">{{ t('nodes.refresh') }}</el-button>
  </div>
  <p v-if="notice" role="status">{{ notice }}</p>
  <p v-if="!loading && !nodes.length">{{ t('nodes.empty') }}</p>
  <article v-for="row in nodes" :key="row.node.id">
    <div>
      <strong>{{ row.node.name === 'amneziawg-node' ? row.node.endpoint : row.node.name }} · {{ row.node.id.slice(-4) }}</strong>
      <div role="status">{{ state(row) }}</div>
      <div v-if="row.status?.driver">
        {{ row.status.driver === 'module' ? t('nodes.moduleDriver') : t('nodes.goDriver') }}
        <span v-if="row.status.fallback"> · {{ t(`nodes.fallback.${row.status.fallback}`) }}</span>
      </div>
      <div v-for="item in row.node.warnings" :key="item">{{ warning(item) }}</div>
      <div v-if="row.status?.dnsWarning">{{ t('nodes.dnsWarning') }}</div>
      <el-button v-if="row.status?.previousId && !row.status.dataConfirmed && nodes.some(n => n.node.id === row.status?.previousId)" :disabled="!!busy || loading" @click="change(row.status.previousId, 'activate')">{{ t('nodes.back') }}</el-button>
      <small v-if="row.status?.active && !statsFailed(row)">{{ t('nodes.handshake') }} · {{ handshake(row) }}</small>
      <p v-if="row.status?.lastError" class="failure">{{ reason(row.status.lastError) }}</p>
    </div>
    <div class="actions">
      <el-button v-if="row.status?.attemptId" :loading="cancelling === row.status.attemptId" @click="cancelAttempt(row.node.id, row.status.attemptId)">{{ t('nodes.cancelAttempt') }}</el-button>
      <el-button v-else-if="row.status?.active || row.status?.restoring || statsFailed(row)" :disabled="!!busy || loading" @click="change(row.node.id, 'deactivate')">{{ t('nodes.deactivate') }}</el-button>
      <el-button v-else type="primary" :disabled="!!busy || loading" @click="change(row.node.id, 'activate')">{{ busy === row.node.id ? t('nodes.checking') : t('nodes.activate') }}</el-button>
      <el-button type="danger" plain :disabled="!!busy || loading" @click="remove(row.node.id)">{{ t('nodes.remove') }}</el-button>
    </div>
  </article>

  <el-dialog v-model="importOpen" @closed="confText = ''" :title="t('nodes.importTitle')" width="min(560px, calc(100vw - 24px))">
    <el-input
      v-model="confText"
      type="textarea"
      :rows="14"
      placeholder="[Interface]&#10;PrivateKey = …&#10;…&#10;[Peer]&#10;…"
    />
    <template #footer>
      <el-button @click="importOpen = false">{{ t('nodes.cancel') }}</el-button>
      <el-button type="primary" :loading="!!busy" @click="doImport">{{ t('nodes.import') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
article,
.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
}
.actions .el-button {
  margin: 0;
}
article {
  justify-content: space-between;
  padding: 18px 0;
  border-bottom: 1px solid var(--el-border-color);
  overflow-wrap: anywhere;
  line-height: 1.6;
}
article small {
  display: block;
  margin-top: 6px;
}
article [role="status"] {
  margin-bottom: 6px;
}
.failure {
  margin: 0;
  color: var(--el-color-danger);
}
</style>
