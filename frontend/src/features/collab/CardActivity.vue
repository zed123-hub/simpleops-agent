<!--
  主管发给人的询问卡片（type=card 的小字提示，设计第 2 步）：问题、选项（推荐的那个标出来）、也可以直接打字回答。
  只有主管能发卡片（子 Agent 想问人得先告诉主管）；主管只停依赖答案的那部分，别的活接着干。
  卡片没人回答、别的活也干完了，整轮就停下来等，不再调用模型；页面关了也一样等，24 小时没人答就列出已查到的结果。
  回答：点选项或打字都行；回答完卡片显示“你选了……”。答完的回答里卡片只能看、不能再答。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { answerAgentCard } from '../../api/endpoints'
import type { Activity, AgentCard } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import { collab } from './state'
import { LIVE } from './trace'

const props = defineProps<{ activity: Activity; messageId: number; conversationId?: number }>()

const card = computed(() => (props.activity.data ?? {}) as Partial<AgentCard>)
const waiting = computed(() => card.value.status === 'waiting')
/** 只有进行中的那一轮能回答，并且只有提问人能答（规则同停止） */
const answerable = computed(
  () =>
    waiting.value &&
    props.messageId === LIVE &&
    collab.running &&
    collab.mine &&
    !!props.conversationId &&
    collab.conversationId === props.conversationId,
)
const text = ref('')
const busy = ref(false)

async function answer(option?: number) {
  const id = card.value.id
  if (!id || busy.value || !answerable.value) return
  const typed = text.value.trim()
  if (option === undefined && !typed) return
  busy.value = true
  try {
    await answerAgentCard(props.conversationId!, id, option === undefined ? { text: typed } : { option })
    text.value = ''
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    answer()
  }
}

/** 回答了什么：点的选项、或者打的字 */
const answered = computed(() => {
  const c = card.value
  if (c.status !== 'answered') return ''
  if (c.option !== undefined && c.option >= 0 && c.options?.[c.option]) return c.options[c.option]
  return c.answer ?? ''
})
</script>

<template>
  <div class="agent-card" :class="card.status">
    <div class="q">
      <span class="who small">{{ t('主管问你') }}</span>
      <span class="question">{{ card.question || activity.title }}</span>
    </div>
    <div v-if="card.options?.length" class="options">
      <button
        v-for="(opt, i) in card.options"
        :key="i"
        class="option small"
        :class="{ recommended: i === card.recommended, chosen: card.status === 'answered' && card.option === i }"
        :disabled="!answerable || busy"
        @click="answer(i)"
      >
        {{ opt }}<span v-if="i === card.recommended" class="tag">{{ t('推荐') }}</span>
      </button>
    </div>
    <div v-if="answerable" class="typed">
      <input v-model="text" :placeholder="t('或者直接打字回答（不要在这里填密码、令牌）')" :disabled="busy" @keydown="onKeydown" />
      <button class="small" :disabled="!text.trim() || busy" @click="answer()">{{ t('回答') }}</button>
    </div>
    <div class="foot muted small">
      <template v-if="card.status === 'answered'">
        {{ t('已回答：{answer}', { answer: answered }) }}<template v-if="card.answered_by">{{ t('（{who}）', { who: card.answered_by }) }}</template>
      </template>
      <template v-else-if="card.status === 'expired'">{{ t('没人回答，这一轮已经结束') }}</template>
      <template v-else-if="answerable && card.pauses">{{ t('等你回答时先停着：{v}；别的活接着干', { v: card.pauses }) }}</template>
      <template v-else-if="answerable">{{ t('等你回答；不依赖答案的活接着干') }}</template>
      <template v-else-if="waiting">{{ t('等回答中') }}</template>
    </div>
  </div>
</template>

<style scoped>
.agent-card { margin: 8px 0; padding: 10px 12px; border-radius: var(--radius); border: 1px solid color-mix(in srgb, var(--color-accent) 40%, var(--color-border));
  background: color-mix(in srgb, var(--color-accent) 5%, var(--color-surface)); font-size: 13.5px; }
.agent-card.answered, .agent-card.expired { border-color: var(--color-border); background: var(--color-surface); }
.q { display: flex; flex-direction: column; gap: 2px; }
.who { color: var(--color-accent); }
.answered .who, .expired .who { color: var(--color-text-muted); }
.question { line-height: 1.55; white-space: pre-wrap; }
.options { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 8px; }
.option { display: inline-flex; align-items: center; gap: 6px; }
.option.recommended { border-color: color-mix(in srgb, var(--color-accent) 55%, var(--color-border)); }
.option.chosen { background: var(--color-accent-soft); border-color: var(--color-accent); }
.tag { font-size: 11px; color: var(--color-accent); }
.typed { display: flex; gap: 6px; margin-top: 8px; }
.typed input { flex: 1; min-width: 0; }
.foot { margin-top: 6px; }
</style>
