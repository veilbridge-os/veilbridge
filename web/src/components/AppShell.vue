<script setup lang="ts">
// The panel shell (M2.1): navigation, header, search, freshness, apply bar.
//
// Two rules decide what the menu shows, and neither of them is the platform
// (D-3, D-17):
//   - a section whose capability is off does not exist here at all. Not
//     greyed out, not a row of dashes — absent, because the hardware cannot
//     do it and pretending otherwise wastes the user's attention.
//   - a section we have not built yet is shown disabled and labelled, because
//     hiding it would make the panel look smaller than the plan while a dead
//     link would make it look broken.
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { clearToken } from '@/api/client'
import { startLive, stopLive, useLive } from '@/stores/live'
import ApplyBar from './ApplyBar.vue'
import ShellNav, { type NavItem } from './ShellNav.vue'
import ShellPrefs from './ShellPrefs.vue'
import VbIcon from './VbIcon.vue'

const NAV: NavItem[] = [
  { key: 'dashboard', path: '/', group: '', ready: true },
  // The uplink and the VPN nodes are two sections, not one: the internet
  // screen edits the connection the panel itself rides on, and the accepted
  // mockup for it explicitly excludes nodes and policies.
  { key: 'internet', path: '/internet', group: 'groupEgress', ready: true },
  { key: 'nodes', path: '/nodes', group: 'groupEgress', ready: true },
  { key: 'policies', path: '/policies', group: 'groupEgress', ready: false },
  // A box with one port and no radio has no local network at all (#34), and
  // a section for something the hardware cannot have is not shown (D-41).
  { key: 'network', path: '/network', group: 'groupLan', needs: 'dhcp-server', ready: true },
  { key: 'wifi', path: '/wifi', group: 'groupLan', needs: 'wifi', ready: true },
  // Same condition as the local network: a box without one has nobody on it
  // (design 08 §5).
  { key: 'devices', path: '/devices', group: 'groupLan', needs: 'dhcp-server', ready: true },
  // Keenetic's own word for the group ("Сетевые правила"): port forwarding
  // and the firewall are where people look for "open a port".
  { key: 'firewall', path: '/firewall', group: 'groupRules', ready: true },
  // Keenetic keeps static routes in the same group (#48).
  { key: 'staticRoutes', path: '/static-routes', group: 'groupRules', ready: true },
  { key: 'rules', path: '/rules', group: 'groupRouting', ready: true },
  { key: 'system', path: '/system', group: 'groupDevice', ready: false },
]

// One icon per section, taken from the accepted mockup of the shell rather
// than chosen again here: the menu is the place people learn the vocabulary
// of the product, and two different icon sets would teach two vocabularies.
const NAV_ICON: Record<string, string> = {
  dashboard: 'dash',
  internet: 'globe',
  nodes: 'lock',
  policies: 'policy',
  network: 'net',
  wifi: 'wifi',
  devices: 'dev',
  rules: 'rule',
  firewall: 'filter',
  staticRoutes: 'path',
  system: 'sys',
}

// The routing rules screen still lives at its old path; the menu points at
// what exists rather than at what it will be called later.
const PATH_OVERRIDE: Record<string, string> = { rules: '/routes' }

const route = useRoute()
const router = useRouter()
const { t, te, locale } = useI18n()
// `reachable`, not `connected`: a link that dies under the stream leaves its
// socket open, so the dot stayed green on a device that was gone (measured on
// the stand while an uplink change was live).
const { reachable, lastUpdate, stale, deviceError, system, can } = useLive()

const drawer = ref(false)
const searchOpen = ref(false)
const query = ref('')

const visibleNav = computed(() => NAV.filter((i) => !i.needs || can(i.needs)))

const groups = computed(() => {
  const out: { group: string; items: NavItem[] }[] = []
  for (const item of visibleNav.value) {
    const last = out[out.length - 1]
    if (last && last.group === item.group) last.items.push(item)
    else out.push({ group: item.group, items: [item] })
  }
  return out
})

interface SearchHit {
  item: NavItem
  /** the synonym that matched, when the section's own name did not (#32). */
  via: string
}

/** Words a section is also looked for by. A missing entry is no synonyms. */
function synonymsOf(key: string): string[] {
  const path = `shell.also.${key}`
  return te(path)
    ? t(path)
        .split(',')
        .map((w) => w.trim())
        .filter(Boolean)
    : []
}

// A section matches by its own name first; failing that, by one of the words
// people actually type for it — "проброс портов" for the firewall, "DHCP" for
// the local network — and the result says which word found it, so landing on
// a section with another name is not a surprise.
const searchResults = computed<SearchHit[]>(() => {
  const q = query.value.trim().toLowerCase()
  if (!q) return visibleNav.value.map((item) => ({ item, via: '' }))
  const hits: SearchHit[] = []
  for (const item of visibleNav.value) {
    if (t(`shell.${item.key}`).toLowerCase().includes(q)) {
      hits.push({ item, via: '' })
      continue
    }
    const word = synonymsOf(item.key).find((w) => w.toLowerCase().includes(q))
    if (word) hits.push({ item, via: word })
  }
  return hits
})

const freshness = computed(() => {
  if (!lastUpdate.value) return t('shell.connecting')
  return t('shell.dataFrom', {
    time: lastUpdate.value.toLocaleTimeString(locale.value, {
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
    }),
  })
})

const deviceLine = computed(() => {
  const s = system.value
  if (!s) return ''
  return [s.model, s.firmware].filter(Boolean).join(' · ')
})

function pathOf(item: NavItem) {
  return PATH_OVERRIDE[item.key] ?? item.path
}
const isActive = (item: NavItem) => route.path === pathOf(item)
const iconOf = (item: NavItem) => NAV_ICON[item.key] ?? 'dash'

function go(item: NavItem) {
  if (!item.ready) return
  drawer.value = false
  searchOpen.value = false
  query.value = ''
  router.push(pathOf(item))
}

function logout() {
  stopLive()
  clearToken()
  router.push('/login')
}

function onKey(e: KeyboardEvent) {
  const typingInField =
    e.target instanceof HTMLElement && ['INPUT', 'TEXTAREA'].includes(e.target.tagName)
  if ((e.key === 'k' && (e.metaKey || e.ctrlKey)) || (e.key === '/' && !typingInField)) {
    e.preventDefault()
    searchOpen.value = true
  }
}

onMounted(() => {
  startLive()
  window.addEventListener('keydown', onKey)
})
onUnmounted(() => window.removeEventListener('keydown', onKey))

// A locale change must reach Element Plus and our own strings together; the
// freshness label recomputes on its own because it reads locale.value.
watch(locale, () => {
  document.documentElement.lang = String(locale.value)
})

// The apply bar is never covered, the open menu included: a countdown to an
// automatic rollback is the one thing that may not be hidden. The drawer ends
// where the bar begins, and the bar's height changes with its state.
const barHeight = ref(0)
let barWatch: ResizeObserver | null = null
function followBar() {
  barHeight.value = document.querySelector<HTMLElement>('.vb-applybar')?.offsetHeight ?? 0
}
watch(drawer, (open) => {
  barWatch?.disconnect()
  barWatch = null
  if (!open) return
  followBar()
  // The bar comes and goes with its state: watch the column it stands in.
  barWatch = new ResizeObserver(followBar)
  for (const e of document.querySelectorAll('.vb-content, .vb-applybar')) barWatch.observe(e)
})
onUnmounted(() => barWatch?.disconnect())
</script>

<template>
  <div class="vb-shell" :class="{ 'is-menu': drawer }">
    <aside class="vb-side">
      <div class="vb-brand">
        <VbIcon name="bridge" class="vb-brand__ico" />
        <span class="vb-brand__name">
          <strong>VeilBridge</strong>
          <small v-if="system?.hostname">{{ system.hostname }}</small>
        </span>
      </div>
      <ShellNav :groups="groups" :active="isActive" :icon="iconOf" @go="go" />
    </aside>

    <div class="vb-main">
      <header class="vb-head">
        <el-button class="vb-head__burger" :aria-label="t('shell.openMenu')" @click="drawer = true">
          <VbIcon name="menu" />
        </el-button>
        <div class="vb-head__device">
          <strong>{{ system?.hostname ?? 'VeilBridge' }}</strong>
          <small v-if="deviceLine">{{ deviceLine }}</small>
        </div>
        <button
          type="button"
          class="vb-head__search"
          :aria-label="t('shell.openSearch')"
          @click="searchOpen = true"
        >
          <VbIcon name="search" class="vb-head__search-ico" />
          <span>{{ t('shell.search') }}</span>
          <kbd>{{ t('shell.searchHint') }}</kbd>
        </button>
        <!-- Colour is never the only carrier: the dot has a text label beside
             it, and the region announces itself when the state changes. -->
        <span
          class="vb-head__fresh"
          :class="{ 'is-stale': stale }"
          role="status"
          aria-live="polite"
        >
          <i class="vb-dot" :class="reachable ? 'is-live' : 'is-down'" aria-hidden="true" />
          {{ freshness }}
        </span>
        <!-- They live in the drawer on a phone: the header has room for the
             device, the search and the freshness mark, and nothing else. -->
        <ShellPrefs class="vb-head__prefs" @logout="logout" />
      </header>

      <!-- Losing the stream is routine on a router, so it is an inline banner
           and not a screen: the content below stays readable. -->
      <el-alert
        v-if="stale"
        class="vb-banner"
        type="warning"
        :closable="false"
        :title="t('shell.offline')"
        :description="t('shell.offlineHint')"
        show-icon
      />
      <el-alert
        v-else-if="deviceError"
        class="vb-banner"
        type="error"
        :closable="false"
        :title="t('shell.deviceError', { detail: deviceError })"
        show-icon
      />

      <main class="vb-content">
        <router-view />
      </main>

      <ApplyBar />
    </div>

    <el-drawer
      v-model="drawer"
      direction="ltr"
      size="min(296px, 88vw)"
      :title="t('shell.menu')"
      :with-header="false"
      class="vb-drawer"
      :style="{ '--vb-bar': `${barHeight}px` }"
    >
      <div class="vb-brand">
        <VbIcon name="bridge" class="vb-brand__ico" />
        <span class="vb-brand__name">
          <strong>VeilBridge</strong>
          <small v-if="system?.hostname">{{ system.hostname }}</small>
        </span>
        <el-button class="vb-brand__close" :aria-label="t('apply.close')" @click="drawer = false">
          <VbIcon name="close" />
        </el-button>
      </div>
      <ShellNav drawer :groups="groups" :active="isActive" :icon="iconOf" @go="go" />
      <ShellPrefs words class="vb-drawer__foot" @logout="logout" />
    </el-drawer>

    <el-dialog v-model="searchOpen" :title="t('shell.search')" width="min(520px, 92vw)" top="10vh">
      <el-input v-model="query" autofocus :placeholder="t('shell.search')" clearable />
      <ul class="vb-search">
        <li v-for="{ item, via } in searchResults" :key="item.key">
          <button type="button" :disabled="!item.ready" @click="go(item)">
            <VbIcon :name="iconOf(item)" class="vb-search__ico" />
            {{ t(`shell.${item.key}`) }}
            <small v-if="via">{{ t('shell.foundBy', { word: via }) }}</small>
            <small v-else-if="item.group">{{ t(`shell.${item.group}`) }}</small>
            <el-tag v-if="!item.ready" size="small" type="info">{{ t('shell.soon') }}</el-tag>
          </button>
        </li>
        <li v-if="!searchResults.length" class="vb-search__empty">
          {{ t('shell.searchEmpty', { q: query }) }}
        </li>
      </ul>
    </el-dialog>
  </div>
</template>

<style scoped>
.vb-shell {
  display: flex;
  min-height: 100vh;
  /* The page tone, not the "light fill" one: the fill is for surfaces sitting
     ON the page, and using it here made the whole panel a shade brighter than
     the accepted mockup (measured: #FAFAF8 against #F4F4F1). */
  background: var(--el-bg-color-page);
}
.vb-side {
  box-sizing: border-box;
  width: 264px;
  flex: none;
  border-right: 1px solid var(--el-border-color-light);
  background: var(--el-bg-color);
}
.vb-brand {
  display: flex;
  gap: 8px;
  align-items: center;
  box-sizing: border-box;
  height: 72px;
  padding: 0 20px;
  border-bottom: 1px solid var(--vb-border);
}
.vb-brand__ico {
  flex: none;
  font-size: 24px;
}
.vb-brand__name {
  display: flex;
  flex: 1;
  flex-direction: column;
  min-width: 0;
}
.vb-brand strong {
  font-size: 15px;
  font-weight: 600;
  line-height: 20px;
}
.vb-brand small {
  overflow: hidden;
  color: var(--vb-muted);
  font-family: var(--vb-font-mono);
  text-overflow: ellipsis;
  white-space: nowrap;
}
.vb-brand__close.vb-brand__close,
.vb-head__burger.vb-head__burger {
  flex: none;
  width: 44px;
  padding: 0;
  font-size: 18px;
}
.vb-head__search:focus-visible,
.vb-search button:focus-visible {
  outline: 2px solid var(--el-color-primary);
  outline-offset: 2px;
}
.vb-main {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
}
.vb-head {
  box-sizing: border-box;
  display: flex;
  align-items: center;
  flex: none;
  gap: 16px;
  /* 64 при отступах 0 20 — в артборде шапка ровно такая; у нас она была 82,
     потому что поле поиска переносилось в две строки. */
  height: 64px;
  padding: 0 20px;
  border-bottom: 1px solid var(--el-border-color-light);
  background: var(--el-bg-color);
}
.vb-head .vb-head__burger {
  display: none;
}
.vb-head__device {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.vb-head__device strong {
  font-size: 13px;
  font-weight: 600;
  line-height: 20px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vb-head__device small {
  color: var(--el-text-color-secondary);
  font-family: var(--vb-font-mono);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.vb-head__search {
  display: flex;
  align-items: center;
  gap: 10px;
  flex: 1 1 420px;
  max-width: 420px;
  margin-inline: auto;
  /* Одна строка, 40 в высоту, на фоне поверхности — как в артборде. Раньше
     подпись и подсказка переносились, поле вырастало до 57 и тянуло за собой
     всю шапку. */
  height: 40px;
  padding: 0 12px;
  border: 1px solid var(--el-border-color);
  border-radius: 8px;
  background: var(--el-fill-color-light);
  color: var(--el-text-color-placeholder);
  white-space: nowrap;
  cursor: text;
}
.vb-head__search-ico {
  flex: none;
  font-size: 18px;
}
.vb-head__search > span {
  overflow: hidden;
  text-overflow: ellipsis;
}
.vb-head__search kbd {
  margin-left: auto;
  padding: 2px 7px;
  border: 1px solid var(--vb-border-strong);
  border-radius: 4px;
  background: var(--vb-surface);
  font-size: 12px;
}
.vb-head__fresh {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--el-text-color-secondary);
  font-size: 12px;
  white-space: nowrap;
}
.vb-head__fresh.is-stale {
  color: var(--el-color-warning);
}
.vb-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--el-color-success);
}
.vb-dot.is-down {
  background: var(--el-color-warning);
}
/* A strip across the screen under the header, not a card in the content. */
.vb-banner.vb-banner {
  padding: 10px 20px;
  border-width: 0 0 1px;
  border-radius: 0;
}
.vb-banner :deep(.el-alert__content) {
  flex-flow: row wrap;
  column-gap: 6px;
}
.vb-banner :deep(.el-alert__title),
.vb-banner :deep(.el-alert__description) {
  margin: 0;
  font-size: 13px;
}
.vb-content {
  flex: 1;
  padding: 20px;
  min-width: 0;
}
.vb-search {
  margin: 12px 0 0;
  padding: 0;
  list-style: none;
}
.vb-search button {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  min-height: 44px;
  padding: 8px 12px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.vb-search button:hover:not(:disabled) {
  background: var(--el-fill-color-light);
}
.vb-search button:disabled {
  color: var(--el-text-color-placeholder);
  cursor: default;
}
.vb-search__ico {
  font-size: 18px;
  color: var(--vb-muted);
}
.vb-search small {
  color: var(--el-text-color-secondary);
}
.vb-search__empty {
  padding: 14px 12px;
  color: var(--el-text-color-secondary);
}
.vb-drawer__foot {
  flex-wrap: wrap;
  gap: 4px;
  padding: 4px 8px;
  border-top: 1px solid var(--vb-border);
}
@media (width <= 900px) {
  .vb-side,
  .vb-head__prefs {
    display: none;
  }
  .vb-head .vb-head__burger {
    display: inline-flex;
  }
  .vb-head {
    gap: 8px;
    padding: 0 12px;
  }
  .vb-head__device {
    flex: 1 1 auto;
  }
  /* The search is a button here: its keys on a tablet, its mark on a phone. */
  .vb-head__search {
    flex: none;
    justify-content: center;
    min-width: 44px;
    height: 44px;
    margin: 0;
    border-color: var(--vb-border-strong);
    background: var(--vb-surface);
    color: var(--vb-text);
    cursor: pointer;
  }
  .vb-head__search span,
  .vb-head__search-ico {
    display: none;
  }
  .vb-head__search kbd {
    margin: 0;
    padding: 0;
    border: 0;
    font-family: inherit;
    font-size: 14px;
  }
  .vb-head__fresh {
    order: 1;
  }
  .vb-head__search {
    order: 2;
  }
  .vb-content {
    padding: 14px;
  }
  .vb-shell.is-menu :deep(.vb-applybar) {
    z-index: 9000;
  }
}
/* A phone (artboard Shell-360): the time of the data under the router's name,
   the search is its mark. */
@media (width <= 700px) {
  .vb-head {
    display: grid;
    grid-template-columns: 44px minmax(0, 1fr) 44px;
    gap: 0 8px;
    height: 56px;
  }
  .vb-head__burger,
  .vb-head__search {
    grid-row: 1 / span 2;
  }
  .vb-head__search {
    grid-column: 3;
    padding: 0;
  }
  .vb-head__device {
    align-self: end;
  }
  .vb-head__fresh {
    grid-row: 2;
    grid-column: 2;
    align-self: start;
  }
  .vb-head__device small,
  .vb-head__search kbd {
    display: none;
  }
  .vb-head__search .vb-head__search-ico {
    display: inline-flex;
  }
}
</style>

<style>
/* The drawer is drawn outside the shell's own element. */
.el-drawer.vb-drawer {
  height: calc(100% - var(--vb-bar, 0px));
}
.el-drawer.vb-drawer .el-drawer__body {
  display: flex;
  flex-direction: column;
  padding: 0;
}
.el-drawer.vb-drawer .vb-brand {
  flex: none;
  padding: 0 12px;
}
.el-drawer.vb-drawer .vb-nav {
  flex: 1 0 auto;
}
</style>
