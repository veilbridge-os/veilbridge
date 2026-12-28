<script setup lang="ts">
// Theme, language and the way out: the header's right end, and the foot of
// the menu on a phone, where the header has no room for them.
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { LOCALES, setLocale } from '@/i18n'
import { menuRoom, type Room } from '@/lib/menuRoom'
import { barHeight } from '@/stores/bar'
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

// Both lists fit between the button and the nearer of the window's edge and
// the apply bar, and scroll inside: thirteen languages are taller than a phone.
const root = ref<HTMLElement | null>(null)
const open = ref<'theme' | 'language' | null>(null)
const room = reactive<Room>({ placement: 'bottom', maxHeight: 400 })
// The side is chosen here; the library would choose by the window alone.
const popper = { modifiers: [{ name: 'flip', enabled: false }] }

function place() {
  const button = root.value?.querySelector(`[data-pref="${open.value}"]`)
  if (button)
    Object.assign(room, menuRoom(button.getBoundingClientRect(), innerHeight, barHeight.value))
}
function onVisible(which: 'theme' | 'language', shown: boolean) {
  if (shown) {
    open.value = which
    place()
  } else if (open.value === which) open.value = null
}
watch(barHeight, place, { flush: 'post' })

const language = computed(
  () => LOCALES.find((l) => l.code === locale.value)?.nativeName ?? 'English',
)
</script>

<template>
  <div ref="root" class="vb-prefs">
    <el-dropdown
      trigger="click"
      :placement="room.placement"
      :max-height="room.maxHeight"
      :popper-options="popper"
      @visible-change="(v: boolean) => onVisible('theme', v)"
      @command="(v: ThemeChoice) => setTheme(v)"
    >
      <el-button data-pref="theme" size="small" :aria-label="`${t('shell.theme')}: ${themeName}`" :title="t('shell.theme')">
        <template v-if="words">{{ themeName }}</template>
        <VbIcon v-else name="half" size="sm" />
      </el-button>
      <template #dropdown>
        <!-- The key holds "chosen" too: the library remembers what the arrows
             may reach from the moment an item is made, and the choice left
             behind could not be returned to from the keyboard. -->
        <el-dropdown-menu>
          <el-dropdown-item v-for="x in themes" :key="`${x.value} ${theme === x.value}`" :command="x.value" :disabled="theme === x.value">
            {{ x.label }}
          </el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <el-dropdown
      trigger="click"
      :placement="room.placement"
      :max-height="room.maxHeight"
      :popper-options="popper"
      @visible-change="(v: boolean) => onVisible('language', v)"
      @command="setLocale"
    >
      <el-button data-pref="language" size="small">{{ language }}</el-button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-for="l in LOCALES" :key="`${l.code} ${l.code === locale}`" :command="l.code" :disabled="l.code === locale">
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
