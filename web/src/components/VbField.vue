<script setup lang="ts">
// A form field whose refusal reads in two voices: this panel's sentence, and
// under it the device's own words. The two come in one string, a line each.
import { onMounted, onUpdated, ref, useId } from 'vue'

const props = defineProps<{ label?: string; error?: string }>()

const CONTROLS = 'input:not([type=radio], [type=checkbox]), textarea'
const errorId = useId()
const root = ref<{ $el: HTMLElement } | null>(null)

// The library draws the refusal beside the control and does not say so to a
// screen reader. Here is the one place that knows both.
function tell() {
  for (const el of root.value?.$el.querySelectorAll?.(CONTROLS) ?? []) {
    if (props.error) {
      el.setAttribute('aria-invalid', 'true')
      el.setAttribute('aria-describedby', errorId)
    } else if (el.getAttribute('aria-describedby') === errorId) {
      el.removeAttribute('aria-invalid')
      el.removeAttribute('aria-describedby')
    }
  }
}
onMounted(tell)
onUpdated(tell)
</script>

<template>
  <el-form-item ref="root" :label="label" :error="error">
    <slot />
    <template #error="{ error: said }">
      <div :id="errorId" class="el-form-item__error vb-field__said">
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
