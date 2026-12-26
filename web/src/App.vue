<script setup lang="ts">
// Root: the login screen renders bare, everything else inside the shell.
// Keeping the split here (rather than inside the shell) means the login page
// never starts the live subscription — there is no token to open it with.
import { ElMessageBox } from 'element-plus'
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { isAuthed } from '@/api/client'
import AppShell from '@/components/AppShell.vue'
import { elementLocale } from '@/i18n'
import { stopLive } from '@/stores/live'

const route = useRoute()
const router = useRouter()
const { locale } = useI18n()

const inShell = computed(() => isAuthed() && route.path !== '/login')
// The router's guard runs on navigation only. A session that ends while a
// screen is open would leave that screen without the menu and without data.
watch(isAuthed, (ok) => {
  if (ok || route.path === '/login') return
  // An open question would stay on top of the login form, and the stream would
  // go on with the session that is over.
  ElMessageBox.close()
  stopLive()
  void router.replace('/login')
})
// Element Plus component strings follow the same selected locale (one source
// of truth) — bound to <el-config-provider> below.
const elLocale = computed(() => elementLocale(locale.value))
</script>

<template>
  <el-config-provider :locale="elLocale">
    <AppShell v-if="inShell" />
    <div v-else class="vb-bare">
      <router-view />
    </div>
  </el-config-provider>
</template>

<style>
html,
body,
#app {
  height: 100%;
  margin: 0;
}
body {
  /* The page tone lives in one place now (styles/tokens.css); this rule used
     to paint the page with the surface fill, which is why the panel sat a
     shade brighter than its own mockup. */
  background: var(--el-bg-color-page);
}
.vb-bare {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 100vh;
}
</style>
