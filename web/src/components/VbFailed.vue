<script setup lang="ts">
// A screen that could not be read: this panel's sentence, the way out, and
// the device's own words folded under them (artboards States-*).
import { useI18n } from 'vue-i18n'

defineProps<{ title: string; said?: string }>()
defineEmits<{ retry: [] }>()

const { t } = useI18n()
</script>

<template>
  <div class="vb-failed">
    <el-alert type="error" :closable="false" show-icon :title="title" />
    <el-button size="small" @click="$emit('retry')">{{ t('failed.retry') }}</el-button>
    <details v-if="said">
      <summary>{{ t('failed.details') }}</summary>
      <code>{{ t('failed.deviceSaid', { detail: said }) }}</code>
    </details>
  </div>
</template>
