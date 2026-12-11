<!--
  对话页顶部的一行提示：上手检查的必需项（对话模型、项目与环境、可查询的数据来源）没配齐时出现，
  例如“这个环境还没登记服务器、中间件或 MCP：Agent 只能查知识库、回答一般问题，查不了实时状态 → 去上手检查”。配齐后自动消失。
  点右边的 × 可以先收起，换环境或改了资源登记后会重新检查。规则见 shared/readiness.ts。
  首次使用引导中途退出过：右边的链接换成“继续上手引导 →”。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { listResources } from '../../api/endpoints'
import type { ModelProfile, Scope } from '../../api/types'
import { t } from '../i18n'
import { canResume } from '../onboarding'
import { requiredProblem, type SourceCounts } from '../readiness'
import Icon from './Icon.vue'

const props = defineProps<{
  scope: Scope
  profiles: ModelProfile[]
  /** 模型列表读到了没有（新装时列表是空的，也要提示“还没有配置模型”） */
  modelsLoaded: boolean
  /** 资源登记改过就加一，重新读一次 */
  version: number
}>()
const emit = defineEmits<{ open: []; resume: [] }>()

const counts = ref<SourceCounts | null>(null)
const dismissed = ref(false)

watch(
  () => [props.scope.project_id, props.scope.environment, props.version] as const,
  async () => {
    dismissed.value = false
    try {
      const r = await listResources(props.scope)
      counts.value = { hosts: r.hosts.length, middlewares: r.middlewares.length, mcp: (r.mcp_servers ?? []).length }
    } catch {
      counts.value = null // 读不到就不提示，免得误报
    }
  },
  { immediate: true },
)

/** 模型列表还没读到时不提示（进主界面时在后台读） */
const problem = computed(() => (props.modelsLoaded ? requiredProblem(props.profiles, props.scope, counts.value) : ''))
const text = computed(() => (canResume.value ? t('上手引导还没走完。') + (problem.value ? ' ' + problem.value : '') : problem.value))
</script>

<template>
  <div v-if="text && !dismissed" class="readiness" role="status">
    <Icon name="alert" :size="15" class="warn" />
    <span class="text">{{ text }}</span>
    <button v-if="canResume" class="plain small go" @click="emit('resume')">{{ t('继续上手引导') }} <Icon name="arrow-right" :size="13" /></button>
    <button v-else class="plain small go" @click="emit('open')">{{ t('去上手检查') }} <Icon name="arrow-right" :size="13" /></button>
    <button class="icon" :title="t('先收起')" @click="dismissed = true"><Icon name="x" :size="14" /></button>
  </div>
</template>

<style scoped>
.readiness {
  display: flex; align-items: center; gap: 8px; flex: none;
  margin: 10px auto 0; width: min(var(--chat-width), calc(100% - 48px));
  padding: 6px 6px 6px 12px; border: 1px solid var(--color-empty); border-radius: var(--radius-sm);
  background: var(--color-surface); font-size: 13px;
}
.warn { color: var(--color-empty); flex: none; }
.text { flex: 1; min-width: 0; }
.go { color: var(--color-accent); gap: 4px; flex: none; }
</style>
