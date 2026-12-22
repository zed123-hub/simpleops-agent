<!--
  “协作”页签的首页：正在看的会话里，主管和它派过的子 Agent。
    主管：一个会话一个，点开看最近一轮的计划和它自己查了什么；正在回答时把计划直接列出来；
    调查中：正在查的，查完自动挪到下面（置顶的回到“置顶”，别的进“已解决”）；
    置顶：用户觉得好用的，主管派活时活对得上就先找它，只在这个会话里有效；
    已解决：交了报告的，点开看派的活、经过和报告，也能直接对它说话让它接着干；
    没查完：出错的、被停掉的。
  每个子 Agent 只列一次；重启过的只列最近那次（分组规则在 roster.ts）。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { t } from '../../shared/i18n'
import { messageTime } from '../../shared/markdown'
import { currentScope } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import ErrorText from '../../shared/ui/ErrorText.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import AgentRow from './AgentRow.vue'
import PlanList from './PlanList.vue'
import type { RosterRow } from './roster'
import { collab, loadRoster, rosterCount, rosterGroups, setPin } from './state'
import { LIVE, lastStep, planOf, statusText, statusTone, usageText } from './trace'

/** 已解决的先列这么多个，更早的点一下再展开 */
const FIRST_SOLVED = 10
const showAll = ref(false)

const timezone = computed(() => currentScope.value?.timezone ?? 'Asia/Tokyo')
const plan = computed(() => (collab.running ? planOf(collab.live) : []))
const sections = computed(() => {
  const g = rosterGroups.value
  const solved = showAll.value ? g.solved : g.solved.slice(0, FIRST_SOLVED)
  return [
    { id: 'working', title: t('调查中'), rows: g.working, more: 0 },
    { id: 'pinned', title: t('置顶'), rows: g.pinned, more: 0 },
    { id: 'solved', title: t('已解决'), rows: solved, more: g.solved.length - solved.length },
    { id: 'unfinished', title: t('没查完'), rows: g.unfinished, more: 0 },
  ].filter((s) => s.rows.length)
})
const summary = computed(() => {
  const g = rosterGroups.value
  return [
    g.working.length && t('{n} 个调查中', { n: g.working.length }),
    g.pinned.length && t('{n} 个置顶', { n: g.pinned.length }),
    g.solved.length && t('{n} 个已解决', { n: g.solved.length }),
  ].filter(Boolean).join(' · ')
})
const help = computed(() =>
  t('这个会话的主管派过的子 Agent。查完的自动进“已解决”；觉得好用的点图钉置顶（最多 {max} 个，只在这个会话里有效），主管派活时活对得上就先找它。\n置顶的报告另外存着，不跟着运行记录 30 天清理。', { max: collab.roster?.max_pins ?? 10 }),
)

function openTurn() {
  collab.view = { kind: 'turn', messageId: collab.running ? LIVE : collab.latestId }
}
function open(row: RosterRow) {
  collab.view = { kind: 'agent', messageId: row.messageId, agent: row.agentId, back: 'roster' }
}
async function togglePin(row: RosterRow) {
  try {
    await setPin(row.pinRef, !row.pinned)
    toast(row.pinned ? t('已取消置顶') : t('已置顶：主管派活时，活对得上就先找它'))
  } catch (e) {
    toast((e as Error).message)
  }
}

/** 标题下的一行：在查的写最近查了什么，查完的写那次的问题 */
function meta(row: RosterRow): string {
  if (!row.working) return row.question || usageText(row)
  const step = lastStep(collab.live, row.agentId)
  const doing = step && (step.running ? t('正在查：{what}', { what: step.title }) : t('刚查完：{what}', { what: step.title }))
  return [doing, usageText(row)].filter(Boolean).join(' · ')
}
/** 右边：在查的、没查完的写状态，查完的写交报告的时间 */
function aside(row: RosterRow): string {
  const status = row.working || row.status !== 'done' ? statusText({ role: 'sub_agent', status: row.status }, !row.working) : ''
  return [status, messageTime(row.answeredAt, timezone.value)].filter(Boolean).join(' · ')
}
</script>

<template>
  <div class="roster">
    <header class="head">
      <h4>{{ t('这个会话的子 Agent') }}</h4>
      <HelpTip v-if="collab.conversationId" :text="help" />
      <span class="muted small">{{ summary }}</span>
    </header>

    <p v-if="!collab.conversationId" class="muted small pad">{{ t('打开一个会话，主管派过的子 Agent 会列在这里。') }}</p>
    <template v-else>
      <section v-if="collab.running || collab.latestId" class="block">
        <AgentRow
          :title="t('主管')"
          :meta="collab.running ? t('看这一轮的计划，和它自己查了什么') : t('看最近一轮的计划，和它自己查了什么')"
          :aside="collab.running ? t('在干活') : ''"
          :tone="collab.running ? 'working' : 'idle'"
          @open="openTurn"
        />
      </section>
      <PlanList v-if="plan.length" :items="plan" />

      <section v-for="s in sections" :key="s.id" class="block">
        <div class="label">{{ s.title }}</div>
        <AgentRow
          v-for="row in s.rows"
          :key="row.ref"
          :title="row.title"
          :meta="meta(row)"
          :aside="aside(row)"
          :tone="statusTone(row, !row.working)"
          :pinned="row.pinned"
          :pinned-by="row.pinnedBy"
          @open="open(row)"
          @pin="togglePin(row)"
        />
        <button v-if="s.more" class="plain small" @click="showAll = true">{{ t('再列出更早的 {n} 个', { n: s.more }) }}</button>
      </section>

      <div v-if="collab.rosterError" class="pad">
        <ErrorText :text="collab.rosterError" class="small error" />
        <button class="small" @click="loadRoster">{{ t('重试') }}</button>
      </div>
      <p v-else-if="!collab.roster" class="muted small pad">{{ t('载入中…') }}</p>
      <p v-else-if="!rosterCount" class="muted small pad">
        {{ collab.running ? t('主管刚开始干活，派了子 Agent 会出现在这里。') : t('这个会话还没派过子 Agent。问题要分头查时主管会自己派，派了就列在这里。') }}
      </p>
    </template>
  </div>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; padding: 12px 14px 8px; border-bottom: 1px solid var(--color-border); }
.head h4 { margin: 0; font-size: 14px; }
.pad { padding: 12px 14px; }
.pad .error { color: var(--color-error); margin-bottom: 8px; }
.block { padding: 10px 14px 4px; }
.label { font-size: 12px; color: var(--color-text-muted); margin-bottom: 6px; }
</style>
