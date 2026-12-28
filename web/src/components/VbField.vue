<script setup lang="ts">
// A form field whose refusal reads in two voices: this panel's sentence, and
// under it the device's own words. The two come in one string, a line each.
defineProps<{ label?: string; error?: string }>()
</script>

<template>
  <el-form-item :label="label" :error="error">
    <slot />
    <template #error="{ error: said }">
      <div class="el-form-item__error vb-field__said">
        <strong>{{ said.split('\n')[0] }}</strong>
        <code v-if="said.includes('\n')">{{ said.split('\n')[1] }}</code>
      </div>
    </template>
  </el-form-item>
</template>

<style scoped>
.vb-field__said {
  width: 100%;
  overflow-wrap: anywhere;
}
.vb-field__said strong {
  font-weight: 600;
}
.vb-field__said code {
  display: block;
  color: var(--vb-muted);
}
</style>
