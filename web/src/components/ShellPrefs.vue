<script setup lang="ts">
// Theme, language and the way out: the header's right end, and the foot of
// the menu on a phone, where the header has no room for them.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { LOCALES, setLocale } from '@/i18n'
import { setTheme, type ThemeChoice, theme } from '@/stores/theme'
import VbIcon from './VbIcon.vue'

/** `words`: the theme button says the chosen theme instead of the mark. */
defineProps<{ words?: boolean }>()
defineEmits<{ logout: [] }>()

const { t, locale } = useI18n()

const themes = computed<{ value: ThemeChoice; label: string }[]>(() => [
  { value: 'system', label: t('shell.themeSystem') },
  { value: 'light', label: t('shell.themeLight') },
  { value: 'dark', label: t('shell.themeDark') },
])
const themeName = computed(() => themes.value.find((x) => x.value === theme.value)?.label ?? '')
const language = computed(
  () => LOCALES.find((l) => l.code === locale.value)?.nativeName ?? 'English',
)
</script>

<template>
  <div class="vb-prefs">
    <el-dropdown trigger="click" @command="(v: ThemeChoice) => setTheme(v)">
      <el-button size="small" :aria-label="`${t('shell.theme')}: ${themeName}`" :title="t('shell.theme')">
        <template v-if="words">{{ themeName }}</template>
        <VbIcon v-else name="half" size="sm" />
      </el-button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-for="x in themes" :key="x.value" :command="x.value" :disabled="theme === x.value">
            {{ x.label }}
          </el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <el-dropdown trigger="click" @command="setLocale">
      <el-button size="small">{{ language }}</el-button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-for="l in LOCALES" :key="l.code" :command="l.code" :disabled="l.code === locale">
            {{ l.nativeName }}
          </el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <el-button size="small" @click="$emit('logout')">
      <VbIcon name="out" size="sm" class="vb-prefs__ico" />{{ t('nav.logout') }}
    </el-button>
  </div>
</template>

<style scoped>
.vb-prefs {
  display: flex;
  gap: 16px;
  align-items: center;
}
.vb-prefs .el-button {
  min-width: 44px;
}
.vb-prefs .vb-ico {
  font-size: 16px;
}
.vb-prefs__ico {
  margin-right: 8px;
}
</style>
