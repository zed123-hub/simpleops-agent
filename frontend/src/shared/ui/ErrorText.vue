<!--
  一段出错原因：直接显示原因和下一步怎么办，程序的原文收在“详情”里，点开才看到（shared/errors.ts）。
  默认插槽可以在原因外面套一句话，例如 <ErrorText :text="run.error" v-slot="{ reason }">{{ t('本轮出错：{error}', { error: reason }) }}</ErrorText>
-->
<script setup lang="ts">
import { computed } from 'vue'
import { splitError } from '../errors'
import { t } from '../i18n'

const props = defineProps<{ text: string }>()
const parts = computed(() => splitError(props.text))
</script>

<template>
  <div class="error-view">
    <slot :reason="parts.reason">{{ parts.reason }}</slot>
    <details v-if="parts.detail">
      <summary>{{ t('详情') }}</summary>
      <code>{{ parts.detail }}</code>
    </details>
  </div>
</template>

<style scoped>
.error-view { overflow-wrap: anywhere; white-space: pre-line; }
details { margin-top: 2px; font-size: 12.5px; }
summary { width: fit-content; cursor: pointer; color: var(--color-text-muted); }
code { display: block; margin-top: 4px; padding: 6px 8px; border-radius: var(--radius); background: var(--color-bg); color: var(--color-text-muted);
  font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
</style>
