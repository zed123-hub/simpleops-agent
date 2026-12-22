<!--
  右侧面板的“协作”页签，跟着正在看的会话走（换会话、问新问题都会回到名册）：
    名册（AgentRoster）：这个会话的主管和它派过的子 Agent，分成调查中、置顶、已解决；
    一轮的总览（TurnOverview）：计划、参与的 Agent、程序的提醒，从“主管”那一行或答复下面的“运行记录”进来；
    某个 Agent（AgentDetail）：派的活、思考过程、查了什么、和谁说了什么、交的报告；子 Agent 下面能直接对它说话。
  子 Agent 按问题临时创建，问题答完就释放。对已解决的子 Agent 说话会按它上次的进度重启它（开一轮新的回答，结果交给主管给更新后的答复）。

  现在看到哪里记在 state.ts 的 collab.view。看哪一轮由答复编号定（LIVE 是进行中的那条）：进行中的数据来自 trace 事件（collab.live），
  答完的从后端取存好的运行记录（证据编号和答复里的一致，还标出哪些被答复引用了）。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { AgentSnapshot, TraceNode } from '../../api/types'
import { t } from '../../shared/i18n'
import { takePanelTarget } from '../../shared/panel'
import AgentDetail from './AgentDetail.vue'
import AgentRoster from './AgentRoster.vue'
import { viewOfRoster } from './roster'
import { COLLAB_TAB, awaitRestart, collab, loadTrace, type CollabTarget } from './state'
import TurnOverview from './TurnOverview.vue'
import { LIVE, agentsOf } from './trace'

const props = defineProps<{ target?: CollabTarget; targetKey: number }>()

const loading = ref(false)
const error = ref('')
const saved = ref<{ nodes: TraceNode[]; agents?: AgentSnapshot[] } | null>(null)

/** 正在看的答复；在看名册时为 0 */
const messageId = computed(() => (collab.view.kind === 'roster' ? 0 : collab.view.messageId))
/** 这一轮还在进行 */
const running = computed(() => messageId.value === LIVE && collab.running)
/** 用进行中的数据（还在进行，或刚答完、存好的记录还没取到） */
const useLive = computed(() => messageId.value === LIVE || (messageId.value === collab.liveMessageId && !saved.value))
const nodes = computed<TraceNode[]>(() => (useLive.value ? collab.live : (saved.value?.nodes ?? [])))
const agents = computed(() => agentsOf(nodes.value, useLive.value ? undefined : saved.value?.agents))
/** 详情按“哪一轮的哪个 Agent”分开；刚答完的那一轮换了编号还是同一个，输入框里没发出去的字不丢 */
const detailKey = computed(() => (messageId.value === collab.liveMessageId ? 'live' : messageId.value))
/** 正在看的子 Agent 在名册里的那一行：运行记录还没取到、或者已经过期时先用它显示 */
const entry = computed(() => {
  const v = collab.view
  return v.kind === 'agent' ? collab.roster?.agents.find((a) => a.message_id === v.messageId && a.agent_id === v.agent) : undefined
})
const current = computed(() => {
  const v = collab.view
  if (v.kind !== 'agent') return undefined
  return agents.value.find((a) => a.id === v.agent) ?? (entry.value && viewOfRoster(entry.value))
})

// 点了小字提示、“运行记录”：定位到那条答复。只认一次，切到别的页签再回来接着看原来的
watch(
  () => props.targetKey,
  () => {
    const target = takePanelTarget<CollabTarget>(COLLAB_TAB)
    if (!target) return
    const agent = target.agent && target.agent !== 'main' ? target.agent : ''
    collab.view = agent ? { kind: 'agent', messageId: target.messageId, agent, back: 'turn' } : { kind: 'turn', messageId: target.messageId }
  },
  { immediate: true },
)

// 答完的那一轮：取存好的运行记录
watch(
  messageId,
  async (id) => {
    saved.value = null
    error.value = ''
    loading.value = id > 0
    if (id <= 0) return
    try {
      const trace = await loadTrace(id)
      if (messageId.value !== id) return
      saved.value = trace
      if (!trace && !nodes.value.length) error.value = t('这条答复没有运行记录（超过 30 天已经清理，或者是升级前的答复）。')
    } catch (e) {
      if (messageId.value === id) error.value = (e as Error).message
    } finally {
      if (messageId.value === id) loading.value = false
    }
  },
  { immediate: true },
)

// 重启的子 Agent 出现了：进到它
watch(
  () => (collab.awaiting ? agentsOf(collab.live).find((a) => a.restartOf === collab.awaiting)?.id : undefined),
  (id) => {
    if (!id) return
    collab.awaiting = ''
    collab.view = { kind: 'agent', messageId: LIVE, agent: id, back: 'roster' }
  },
  { immediate: true },
)

function openAgent(agent: string) {
  collab.view = { kind: 'agent', messageId: messageId.value, agent, back: 'turn' }
}
function backToRoster() {
  collab.view = { kind: 'roster' }
}
/** 看这个 Agent 所在的那一轮 */
function openTurn() {
  collab.view = { kind: 'turn', messageId: messageId.value }
}
function back() {
  if (collab.view.kind === 'agent' && collab.view.back === 'turn') openTurn()
  else backToRoster()
}
</script>

<template>
  <div class="collab">
    <AgentRoster v-if="collab.view.kind === 'roster'" />
    <AgentDetail
      v-else-if="current"
      :key="`${detailKey}/${current.id}`"
      :agent="current"
      :agents="agents"
      :nodes="nodes"
      :finished="!running"
      :message-id="messageId"
      :question="entry?.question"
      :loading="loading"
      :back-title="collab.view.kind === 'agent' && collab.view.back === 'turn' ? t('回到这一轮的协作') : t('回到这个会话的子 Agent')"
      @back="back"
      @turn="openTurn"
      @restarted="awaitRestart"
    />
    <TurnOverview
      v-else
      :message-id="messageId"
      :nodes="nodes"
      :agents="agents"
      :running="running"
      :loading="loading"
      :error="error"
      @back="backToRoster"
      @open="openAgent"
    />
  </div>
</template>

<style scoped>
.collab { display: flex; flex-direction: column; min-height: 100%; font-size: 13px; }
</style>
