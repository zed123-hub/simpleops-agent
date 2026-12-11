<!-- 工作步骤：Agent 本轮调用了哪些工具、结果如何。默认折叠，进行中时自动展开。 -->
<script setup lang="ts">
import { t, tb } from '../../shared/i18n'
import { printable } from '../../shared/text'
import { computed, ref, watch } from 'vue'
import type { Step } from '../../api/types'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{ steps: Step[]; running: boolean }>()

const statusText: Record<string, string> = { running: t('进行中'), ok: t('成功'), empty: t('无数据'), error: t('失败'), denied: t('已拒绝'), stopped: t('已停止') }
const open = ref(props.running)
watch(() => props.running, (running) => (open.value = running))

const summary = computed(() => {
  const n = props.steps.length
  return props.running ? t('正在查询（{n} 步）', { n }) : t('查询了 {n} 步', { n })
})
</script>

<template>
  <div v-if="steps.length" class="steps">
    <button class="plain toggle" @click="open = !open">
      <Icon :name="open ? 'chevron-down' : 'chevron-right'" :size="14" /> {{ summary }}
    </button>
    <ol v-if="open">
      <li v-for="step in steps" :key="step.call_id">
        <span class="badge" :class="step.status">{{ statusText[step.status ?? 'running'] ?? step.status }}</span>
        <span class="label">{{ tb(step.tool_label) }}</span>
        <span v-for="id in step.evidence_ids ?? []" :key="id" class="cite-tag">{{ id }}</span>
        <div v-if="step.summary" class="muted small summary">{{ printable(tb(step.summary)) }}</div>
      </li>
    </ol>
  </div>
</template>

<style scoped>
.steps { margin-bottom: 10px; font-size: 13px; }
.toggle { padding: 3px 8px 3px 4px; margin-left: -4px; color: var(--color-text-muted); }
ol { list-style: none; margin: 4px 0 0; padding: 4px 0 4px 12px; border-left: 2px solid var(--color-border); }
li { padding: 3px 0; }
.label { margin-left: 4px; }
.summary { margin: 2px 0 0 2px; font-family: var(--font-mono); font-size: 11.5px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
</style>
