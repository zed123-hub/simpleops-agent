<!--
  到上限停下的阶段性答复下面的“接着查”（调高上限后接着之前阶段性调查续上，不重查）。
  进度（查过的结果、证据编号、子 Agent 的报告、计划）随答复存着；点“接着查”开新的一轮，同样的查询直接用上次的结果。
  无人值守的任务、自动调查不会自己续，要人点。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'

defineProps<{ disabled?: boolean }>()
const emit = defineEmits<{ continue: [] }>()
</script>

<template>
  <div class="resume small">
    <span>{{ t('到上限停下了，查到的进度已经存好（30 天内有效）。调高上限后可以接着查，查过的不会重查。') }}</span>
    <button class="small" :disabled="disabled" :title="t('开新的一轮，接着上一轮的进度查（会再花 token）')" @click="emit('continue')">
      <Icon name="refresh" :size="13" /> {{ t('接着查') }}
    </button>
  </div>
</template>

<style scoped>
.resume { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; margin: 8px 0 2px; padding: 7px 10px; border-radius: var(--radius);
  background: color-mix(in srgb, var(--color-accent) 6%, var(--color-surface)); border: 1px solid color-mix(in srgb, var(--color-accent) 30%, var(--color-border)); }
</style>
