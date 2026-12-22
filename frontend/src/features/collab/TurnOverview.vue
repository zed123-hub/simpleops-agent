<!--
  “协作”页签里一轮回答的总览：计划（主管列了的话）、每个 Agent 一行（主管、子 Agent、复核员），程序的提醒（发现互相等……）。
  从会话的名册点“主管”、点答复下面的“运行记录”进来。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import type { TraceNode } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import AgentRow from './AgentRow.vue'
import PlanList from './PlanList.vue'
import { collab, pinOf, setPin } from './state'
import { formatDuration, notesOf, planOf, statusText, statusTone, subAgentCount, usageText, type AgentView } from './trace'

const props = defineProps<{
  /** 哪条答复（进行中为 -1） */
  messageId: number
  nodes: TraceNode[]
  agents: AgentView[]
  /** 这一轮还在进行 */
  running: boolean
  loading: boolean
  error: string
}>()
const emit = defineEmits<{ back: []; open: [agent: string] }>()

/** 展开了全文的程序提醒（默认只显示几行） */
const expanded = ref<Record<string, boolean>>({})
const plan = computed(() => planOf(props.nodes))
const notes = computed(() => notesOf(props.nodes))
const rows = computed(() => props.agents.map((a) => ({ a, pin: a.role === 'sub_agent' ? pinOf(props.messageId, a.id) : null })))

const summary = computed(() => {
  const n = subAgentCount(props.agents)
  if (props.running) return n ? t('进行中 · 派了 {n} 个子 Agent', { n }) : t('进行中 · 主管自己在查')
  if (!props.nodes.length) return ''
  return n ? t('已答完 · 派了 {n} 个子 Agent', { n }) : t('已答完 · 这一轮没有派子 Agent')
})
const empty = computed(() => {
  if (props.loading) return t('载入中…')
  return collab.awaiting ? t('正在重启它，马上就到……') : t('主管刚开始干活，派了子 Agent 会出现在这里。')
})

const nameOf = (a: AgentView) => (a.role === 'supervisor' ? t('主管') : a.role === 'reviewer' ? t('复核员') : a.title)
const metaOf = (a: AgentView) => [a.model, usageText(a), formatDuration(a.durationMs)].filter(Boolean).join(' · ')

async function togglePin(pin: { ref: string; pinned: boolean }) {
  try {
    await setPin(pin.ref, !pin.pinned)
  } catch (e) {
    toast((e as Error).message)
  }
}
</script>

<template>
  <div class="turn">
    <header class="head">
      <button class="icon" :title="t('回到这个会话的子 Agent')" @click="emit('back')"><Icon name="arrow-left" :size="15" /></button>
      <h4>{{ t('这一轮的协作') }}</h4>
      <span class="muted small">{{ summary }}</span>
    </header>
    <p v-if="error" class="muted small pad">{{ error }}</p>
    <p v-else-if="!nodes.length" class="muted small pad">{{ empty }}</p>

    <PlanList v-if="plan.length" :items="plan" />

    <section v-if="rows.length" class="block">
      <div class="label">{{ t('参与的 Agent') }}</div>
      <AgentRow
        v-for="{ a, pin } in rows"
        :key="a.id"
        :title="nameOf(a)"
        :meta="metaOf(a)"
        :aside="statusText(a, !running)"
        :tone="statusTone(a, !running)"
        :pinned="pin?.pinned"
        :pinned-by="pin?.by"
        @open="emit('open', a.id)"
        @pin="pin && togglePin(pin)"
      />
    </section>

    <section v-if="notes.length" class="block">
      <div class="label">{{ t('程序的提醒') }}</div>
      <p
        v-for="n in notes"
        :key="n.id"
        class="note small"
        :class="{ full: expanded[n.id] }"
        :title="expanded[n.id] ? '' : t('点一下看全文')"
        @click="expanded[n.id] = !expanded[n.id]"
      >{{ tb(n.text) }}</p>
    </section>
  </div>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 8px; padding: 10px 12px 8px; border-bottom: 1px solid var(--color-border); }
.head h4 { margin: 0; font-size: 14px; }
.pad { padding: 12px 14px; }
.block { padding: 10px 14px 4px; }
.label { font-size: 12px; color: var(--color-text-muted); margin-bottom: 6px; }
.note { margin: 0 0 6px; padding: 6px 8px; border-radius: var(--radius); background: var(--color-surface); color: var(--color-text-muted); white-space: pre-wrap;
  display: -webkit-box; -webkit-line-clamp: 3; line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; cursor: pointer; }
.note.full { display: block; }
</style>
