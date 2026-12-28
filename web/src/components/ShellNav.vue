<script setup lang="ts">
// The menu's list of sections: the column on a wide screen, the drawer on a
// phone. What is in it is decided by AppShell.
import { useI18n } from 'vue-i18n'
import VbIcon from './VbIcon.vue'

export interface NavItem {
  key: string
  path: string
  group: string
  /** capability that must be on for this section to exist at all (D-17). */
  needs?: string
  /** false while the section is planned but not implemented. */
  ready: boolean
}

defineProps<{
  groups: { group: string; items: NavItem[] }[]
  active: (item: NavItem) => boolean
  icon: (item: NavItem) => string
  /** In the drawer a line stands for the name of a group. */
  drawer?: boolean
}>()
defineEmits<{ go: [item: NavItem] }>()

const { t } = useI18n()
</script>

<template>
  <nav class="vb-nav" :class="{ 'is-drawer': drawer }" :aria-label="t('shell.menu')">
    <div
      v-for="g in groups"
      :key="g.group || 'root'"
      class="vb-nav__group"
      role="group"
      :aria-label="g.group ? t(`shell.${g.group}`) : undefined"
    >
      <div v-if="g.group && !drawer" class="vb-nav__cap" aria-hidden="true">{{ t(`shell.${g.group}`) }}</div>
      <button
        v-for="item in g.items"
        :key="item.key"
        type="button"
        class="vb-nav__item"
        :class="{ 'is-active': active(item), 'is-disabled': !item.ready }"
        :aria-current="active(item) ? 'page' : undefined"
        :disabled="!item.ready"
        :title="item.ready ? undefined : t('shell.notBuilt')"
        @click="$emit('go', item)"
      >
        <span class="vb-nav__label">
          <VbIcon :name="icon(item)" />
          {{ t(`shell.${item.key}`) }}
        </span>
        <el-tag v-if="!item.ready" size="small" type="info">{{ t('shell.soon') }}</el-tag>
      </button>
    </div>
  </nav>
</template>

<style scoped>
.vb-nav {
  padding: 12px;
}
.vb-nav__group {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.vb-nav__cap {
  padding: 8px 0 2px;
  font-size: 12px;
  font-weight: 600;
  line-height: 18px;
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: var(--vb-muted);
}
.vb-nav__item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  height: 40px;
  padding: 0 8px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--vb-text);
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.vb-nav__label {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.vb-nav__item .vb-ico {
  font-size: 18px;
  color: var(--vb-muted);
}
.vb-nav__item:focus-visible {
  outline: 2px solid var(--vb-accent);
  outline-offset: 2px;
}
.vb-nav__item:hover:not(.is-disabled) {
  background: var(--vb-surface-2);
}
.vb-nav__item.is-active {
  background: var(--vb-accent-soft);
  color: var(--vb-accent-ink);
  font-weight: 600;
}
.vb-nav__item.is-active .vb-ico {
  color: inherit;
}
.vb-nav__item.is-disabled {
  color: var(--vb-muted);
  cursor: default;
}
/* The drawer is a finger's (artboard Shell-Menu-360). */
.vb-nav.is-drawer {
  padding: 4px 8px;
}
.is-drawer .vb-nav__item {
  height: 44px;
}
.is-drawer .vb-nav__group + .vb-nav__group {
  position: relative;
  margin-top: 5px;
}
.is-drawer .vb-nav__group + .vb-nav__group::before {
  content: "";
  position: absolute;
  top: -3px;
  right: 8px;
  left: 8px;
  border-top: 1px solid var(--vb-border);
}
</style>
