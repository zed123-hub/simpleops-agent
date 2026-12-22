<!--
  “协作”页签里一个 Agent 的详情：派的活、经过（每次调用模型的思考过程、查了什么、和谁说了什么）、交的报告。
  子 Agent 右上角的图钉是置顶；置顶的不跟着运行记录 30 天清理，过期以后没有经过，派的活和报告还在。
  子 Agent 下面能直接对它说话：
    - 这一轮还在进行：话送到它那里（它还在查就马上看到；交了报告的会带着这一轮的进度重启）；
    - 这一轮答完了（已解决）：带着它上次的派活、报告和用过的查法重启它（要用的值重新查），开一轮新的回答，新报告交给主管给更新后的答复。
  它只在这里回应；询问卡片只有主管能发，对话里的答复也只由主管写。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { tellAgent } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import type { TraceNode } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import ErrorText from '../../shared/ui/ErrorText.vue'
import Icon from '../../shared/ui/Icon.vue'
import { collab, pinOf, setPin } from './state'
import { formatDuration, statusText, statusTone, timelineOf, whoName, type AgentView } from './trace'

const props = defineProps<{
  agent: AgentView
  agents: AgentView[]
  nodes: TraceNode[]
  /** 这一轮已经答完 */
  finished: boolean
  /** 哪条答复（进行中为 -1） */
  messageId: number
  /** 那一轮的问题（从会话的名册知道） */
  question?: string
  /** 正在取运行记录 */
  loading?: boolean
  /** 返回按钮回哪里 */
  backTitle: string
}>()
/** turn：看它所在的那一轮；restarted：对它说了话、开了新的一轮，参数是它的引用 */
const emit = defineEmits<{ back: []; turn: []; restarted: [ref: string] }>()

const timeline = computed(() => timelineOf(props.nodes, props.agent.id))
const isSub = computed(() => props.agent.role === 'sub_agent')
const heading = computed(() =>
  props.agent.role === 'supervisor' ? t('主管') : props.agent.role === 'reviewer' ? t('复核员') : props.agent.title,
)
/** 运行记录已经清理了（置顶的还留着派的活和报告） */
const expired = computed(() => props.finished && !props.loading && !props.nodes.length)
/** 展开了思考过程的模型调用 */
const open = ref<Record<string, boolean>>({})

const pin = computed(() => pinOf(props.messageId, props.agent.id))
const pinning = ref(false)
async function togglePin() {
  const { ref: target, pinned } = pin.value
  pinning.value = true
  try {
    await setPin(target, !pinned)
    toast(pinned ? t('已取消置顶') : t('已置顶：主管派活时，活对得上就先找它'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    pinning.value = false
  }
}

const input = ref('')
const busy = ref(false)
/** 答完的这一轮里对它说话，用“m答复编号/A1”指明是哪一轮的哪个子 Agent */
const agentRef = computed(() => (props.finished && props.messageId > 0 ? `m${props.messageId}/${props.agent.id}` : props.agent.id))
/** 进行中的那一轮只有提问人能对它说话（规则同停止）；答完的谁都能重启它（等于开一轮新的回答） */
const canTell = computed(
  () => isSub.value && collab.conversationId > 0 && !collab.blocked && (props.finished ? props.messageId > 0 : collab.mine),
)
const tellHint = computed(() => {
  if (collab.blocked) return collab.blocked
  if (props.finished) return t('对它说点什么：它会带着上次的报告接着查，查完交给主管给更新后的答复')
  if (!collab.mine) return t('回答途中只有提问的人能对它说话，答完以后谁都能让它接着查')
  return t('对它说点什么：它还在查的话马上能看到，交了报告的会带着进度重启')
})

async function tell() {
  const text = input.value.trim()
  if (!text || busy.value || !canTell.value) return
  busy.value = true
  try {
    const res = await tellAgent(collab.conversationId, agentRef.value, text)
    input.value = ''
    toast(tb(res.note) || t('已送到'))
    if (res.started) {
      collab.follow?.()
      emit('restarted', agentRef.value)
    }
  } catch (e) {
    if (e instanceof ApiError && e.data.code === 'not_asker') toast(t('只有提问的人能在回答途中对子 Agent 说话'))
    else if (e instanceof ApiError && e.status === 403) toast(t('设定里关掉了“允许派子 Agent”，不能重启子 Agent'))
    else toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    tell()
  }
}

/** 经过里一行的标题 */
function label(n: TraceNode): string {
  switch (n.kind) {
    case 'model':
      return t('调用模型 {model}', { model: n.model ?? '' })
    case 'tool':
      return tb(n.title) || n.tool || t('工具')
    case 'message':
      if (n.from === props.agent.id) return t('→ 告诉 {who}', { who: whoName(n.to, props.agents) })
      return t('← {who} 说', { who: whoName(n.from, props.agents) })
    case 'interject':
      return n.title ? t('{who} 在回答途中说', { who: n.title }) : t('回答途中有人说')
    case 'card':
      return t('问你（询问卡片）')
    case 'plan':
      return t('列了计划')
    case 'note':
      return t('程序')
  }
  return n.kind
}

function nodeMeta(n: TraceNode): string {
  const parts: string[] = []
  if (n.kind === 'model' && (n.input_tokens || n.output_tokens)) {
    parts.push(t('输入 {v} · 输出 {v2}', { v: (n.input_tokens ?? 0).toLocaleString(), v2: (n.output_tokens ?? 0).toLocaleString() }))
    // 厂商报了提示词缓存命中时一起显示（命中的输入便宜得多）
    if (n.cached_tokens) parts.push(t('缓存命中 {v}', { v: n.cached_tokens.toLocaleString() }))
  }
  if (n.kind === 'tool' && n.result_chars) parts.push(t('结果 {n} 字', { n: n.result_chars.toLocaleString() }))
  const d = formatDuration(n.duration_ms)
  if (d) parts.push(d)
  return parts.join(' · ')
}

function toolArgs(n: TraceNode): string {
  if (!n.arguments || n.arguments === '{}') return ''
  return n.arguments
}
</script>

<template>
  <div class="detail">
    <header class="head">
      <button class="icon" :title="backTitle" @click="emit('back')"><Icon name="arrow-left" :size="15" /></button>
      <div class="titles">
        <h4>{{ heading }}</h4>
        <span class="muted small">
          <template v-if="agent.model">{{ agent.model }}</template>
          <template v-if="agent.steps"> · {{ t('{n} 步', { n: agent.steps }) }}</template>
          <template v-if="agent.tokens"> · {{ t('{n} tokens', { n: agent.tokens.toLocaleString() }) }}</template>
        </span>
      </div>
      <span class="status small" :class="statusTone(agent, finished)">{{ statusText(agent, finished) }}</span>
      <button
        v-if="isSub"
        class="icon pin"
        :class="{ on: pin.pinned }"
        :aria-pressed="pin.pinned"
        :disabled="pinning"
        :title="pin.pinned ? t('取消置顶') : t('置顶：主管派活时，活对得上就先找它')"
        @click="togglePin"
      >
        <Icon name="pin" :size="15" />
      </button>
    </header>

    <div class="body">
      <p v-if="question" class="muted small asked">{{ t('那次的问题：{question}', { question }) }}</p>
      <p v-if="agent.restartOf" class="muted small">{{ t('重启自之前的子 Agent（{ref}），带着上次的报告接着干，要用的值重新查', { ref: agent.restartOf }) }}</p>
      <button v-if="isSub && nodes.length" class="plain small" @click="emit('turn')">{{ t('看这一轮的计划和别的 Agent') }} <Icon name="chevron-right" :size="12" /></button>

      <section v-if="agent.brief" class="block">
        <div class="label">{{ isSub ? t('派给它的活') : agent.role === 'reviewer' ? t('检查结果') : t('说明') }}</div>
        <div class="text">{{ agent.brief }}</div>
      </section>

      <section class="block">
        <div class="label">{{ t('经过') }}</div>
        <p v-if="!timeline.length" class="muted small">
          {{ loading ? t('载入中…') : expired ? t('经过只保留 30 天，已经清理了；派的活和报告还在。') : finished ? t('没有记录到经过') : t('还没开始…') }}
        </p>
        <ol class="timeline">
          <li v-for="n in timeline" :key="n.id" :data-kind="n.kind">
            <div class="row">
              <span class="what">{{ label(n) }}</span>
              <span class="muted small">{{ nodeMeta(n) }}</span>
            </div>
            <div v-if="n.kind === 'tool' && toolArgs(n)" class="args">{{ toolArgs(n) }}</div>
            <div v-if="n.kind === 'tool' && n.evidence?.length" class="evidence small">
              <span v-for="id in n.evidence" :key="id" class="eid" :class="{ cited: n.cited?.includes(id) }" :title="n.cited?.includes(id) ? t('答复引用了这条证据') : t('登记了这条证据')">{{ id }}</span>
            </div>
            <div v-if="n.text && n.kind !== 'tool' && n.kind !== 'model'" class="text">{{ tb(n.text) }}</div>
            <template v-if="n.kind === 'model' && (n.reasoning || n.text)">
              <button class="plain small" @click="open[n.id] = !open[n.id]">
                <Icon :name="open[n.id] ? 'chevron-down' : 'chevron-right'" :size="12" />
                {{ open[n.id] ? t('收起') : n.reasoning ? t('看思考过程和输出') : t('看输出') }}
              </button>
              <template v-if="open[n.id]">
                <div v-if="n.reasoning" class="reasoning">{{ n.reasoning }}</div>
                <div v-if="n.text" class="text output">{{ n.text }}</div>
              </template>
            </template>
          </li>
        </ol>
      </section>

      <section v-if="agent.report" class="block">
        <div class="label">{{ agent.role === 'supervisor' ? t('答复') : t('交的报告') }}</div>
        <div class="text report">{{ agent.report }}</div>
      </section>
      <section v-if="agent.error" class="block">
        <div class="label">{{ agent.status === 'stopped' ? t('被停掉的原因') : t('出错') }}</div>
        <ErrorText :text="agent.error" class="text error" />
      </section>
    </div>

    <footer v-if="isSub" class="tell">
      <textarea
        v-model="input"
        rows="2"
        :disabled="!canTell || busy"
        :placeholder="tellHint"
        @keydown="onKeydown"
      ></textarea>
      <button class="primary small" :disabled="!input.trim() || busy || !canTell" @click="tell">
        {{ busy ? t('发送中…') : finished ? t('重启并说') : t('对它说') }}
      </button>
    </footer>
  </div>
</template>

<style scoped>
.detail { flex: 1; display: flex; flex-direction: column; }
.head { display: flex; align-items: center; gap: 8px; padding: 10px 12px 8px; border-bottom: 1px solid var(--color-border); }
.titles { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.titles h4 { margin: 0; font-size: 14px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.status { flex: none; color: var(--color-text-muted); }
.status.done { color: var(--color-ok); }
.status.problem { color: var(--color-error); }
.status.working { color: var(--color-accent); }
.pin { flex: none; color: var(--color-text-muted); }
.pin.on { color: var(--color-accent); }
.pin.on :deep(path) { fill: currentColor; }
.body { flex: 1; padding: 6px 14px 14px; font-size: 13px; }
.asked { margin: 4px 0; }
.block { margin-top: 10px; }
.label { font-size: 12px; color: var(--color-text-muted); margin-bottom: 4px; }
.text { white-space: pre-wrap; line-height: 1.55; word-break: break-word; }
.text.error { color: var(--color-error); }
.report { padding: 8px 10px; border-radius: var(--radius); background: var(--color-surface); border: 1px solid var(--color-border); }
.timeline { list-style: none; margin: 0; padding: 0 0 0 12px; border-left: 2px solid var(--color-border); display: flex; flex-direction: column; gap: 10px; }
.timeline li { position: relative; }
.timeline li::before { content: ''; position: absolute; left: -17px; top: 6px; width: 8px; height: 8px; border-radius: 50%; background: var(--color-border-strong); }
.timeline li[data-kind='message']::before, .timeline li[data-kind='interject']::before { background: var(--color-accent); }
.timeline li[data-kind='note']::before { background: var(--color-empty); }
.row { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 8px; }
.what { font-weight: 500; }
.args { margin-top: 2px; font-family: var(--font-mono, monospace); font-size: 12px; color: var(--color-text-muted); white-space: pre-wrap; word-break: break-all; }
.evidence { display: flex; flex-wrap: wrap; gap: 4px; margin-top: 3px; }
.eid { padding: 0 5px; border-radius: 4px; border: 1px solid var(--color-border); color: var(--color-text-muted); font-size: 11.5px; }
.eid.cited { color: var(--color-accent); border-color: color-mix(in srgb, var(--color-accent) 45%, var(--color-border)); }
.output { margin-top: 4px; font-size: 12.5px; }
.reasoning { margin-top: 4px; padding: 6px 8px; border-radius: var(--radius); background: var(--color-surface); color: var(--color-text-muted); white-space: pre-wrap; font-size: 12.5px; line-height: 1.55; }
.plain.small { padding: 2px 0; margin-top: 2px; display: inline-flex; align-items: center; gap: 2px; color: var(--color-text-muted); background: none; border: none; }
.tell { position: sticky; bottom: 0; display: flex; gap: 8px; align-items: flex-end; padding: 10px 12px; border-top: 1px solid var(--color-border); background: var(--color-bg); }
.tell textarea { flex: 1; resize: none; font-size: 13px; }
</style>
