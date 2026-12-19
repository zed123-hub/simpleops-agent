<!--
  一条故障的详情：
    顶部：返回列表、标题、状态，“解决” / “重新调查”按钮；
    概要：告警内容、发生时间和次数、通知结果；已解决的故障显示人工确认的原因；
    关联告警：归到这条故障下的全部告警，猜错的可以“拆成新故障”；被合并走的故障顶部显示合并到了哪条；
    维护静默：静默期间建的故障顶部有说明；“静默”按钮按这条故障的告警名和对象新建静默（运维以上角色）；
    时间线：收到告警、开始调查、调查完成、发邮件、告警恢复、解决……
    调查对话：Agent 自动调查的过程和结论（和普通对话一样带工作步骤和来源）。
              未解决的故障可以在下面继续追问；正在自动调查时先等它结束。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { draftIncident, getIncident, investigateIncident, splitIncident } from '../../api/endpoints'
import { t } from '../../shared/i18n'
import { knowledgeLink } from '../../shared/knowledgeLink'
import { canOperate } from '../../shared/me'
import type { Incident, IncidentAlert, IncidentDetail } from '../../api/types'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { incidentHelp } from './help'
import { openLink } from '../../shared/browser'
import { formatTime } from '../../shared/markdown'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import MessageItem from '../chat/MessageItem.vue'
import { useChat } from '../chat/useChat'
import {
  alertStatusText,
  duration,
  investigationClass,
  investigationText,
  isInvestigating,
  severityClass,
  severityText,
} from './labels'
import ConversationSkills from '../skills/ConversationSkills.vue'
import ResolveDialog from './ResolveDialog.vue'
import SilenceForm from './SilenceForm.vue'
import Modal from '../../shared/ui/Modal.vue'

const props = defineProps<{ id: number; timezone: string }>()
const emit = defineEmits<{ back: []; changed: [] }>()

const detail = ref<IncidentDetail | null>(null)
const error = ref('')
const showResolve = ref(false)
const showSkills = ref(false)
const showTimeline = ref(false)
const showSilence = ref(false)
const input = ref('')
// 调查对话全队共用：谁都能追问（一次答一个），每条问题标出提问人；自动调查进行中也能实时看进度。
const { messages, sending, stopping, canStop, turn, error: chatError, load, ask, stop, detach } = useChat()
let pollTimer: number | undefined

const inc = computed(() => detail.value)
const investigating = computed(() => (inc.value ? isInvestigating(inc.value) : false))
const canAsk = computed(
  () => !!inc.value && inc.value.status === 'open' && inc.value.conversation_id > 0 && !investigating.value,
)
const composerHint = computed(() => {
  if (!inc.value) return ''
  if (inc.value.status === 'resolved') return t('故障已解决，只能查看')
  if (investigating.value) return t('Agent 正在自动调查，结束后可以继续追问')
  if (sending.value && turn.value?.asked_by) return t('正在回答 {asked_by} 的问题，答完才能继续问', { asked_by: turn.value.asked_by })
  if (!inc.value.conversation_id) return t('还没有调查，点上面的“开始调查”')
  return ''
})

/** 告警标签里值得在概要里显示的几项（其余的折叠在“全部标签”里） */
const labelEntries = computed(() => Object.entries(inc.value?.labels ?? {}).sort(([a], [b]) => a.localeCompare(b)))

async function refresh() {
  try {
    const previous = detail.value
    const next = await getIncident(props.id)
    detail.value = next
    error.value = ''
    // 第一次打开、或调查刚结束时载入调查对话。
    const finishedNow = previous && isInvestigating(previous) && !isInvestigating(next)
    if (next.conversation_id && (!previous || finishedNow || previous.conversation_id !== next.conversation_id)) {
      await load(next.conversation_id)
      scrollToBottom()
    }
    if (finishedNow) emit('changed')
  } catch (e) {
    error.value = (e as Error).message
  }
  schedulePoll()
}

/** 正在调查时每 4 秒刷新一次，看到结果为止 */
function schedulePoll() {
  window.clearTimeout(pollTimer)
  if (detail.value && isInvestigating(detail.value)) {
    pollTimer = window.setTimeout(refresh, 4000)
  }
}

watch(
  () => props.id,
  () => {
    detach()
    detail.value = null
    messages.value = []
    refresh()
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  window.clearTimeout(pollTimer)
  detach() // 只是不看了，回答在服务端照常进行
})

async function startInvestigation() {
  try {
    await investigateIncident(props.id)
    toast(t('已开始调查'))
    await refresh()
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  }
}

function onResolved(resolved: Incident) {
  showResolve.value = false
  toast(resolved.kb_document_id ? t('已解决，复盘草稿已放进知识库等待审核') : t('已解决，故障移到了历史记录'))
  refresh()
  emit('changed')
}

/** 已解决的故障补生成复盘草稿（“沉淀到知识库”） */
const drafting = ref(false)
async function makeDraft() {
  drafting.value = true
  try {
    await draftIncident(props.id)
    toast(t('复盘草稿已放进知识库，审核发布后 Agent 才会引用'))
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    drafting.value = false
  }
}

/** 关联告警：多条时显示列表；拆分要先确认 */
const alerts = computed(() => inc.value?.alerts ?? [])
const canSplit = computed(() => !!inc.value && inc.value.status === 'open' && canOperate.value && alerts.value.length > 1)
const confirmSplit = ref<IncidentAlert | null>(null)
const splitting = ref(false)
async function doSplit() {
  const target = confirmSplit.value
  if (!target) return
  splitting.value = true
  try {
    const res = await splitIncident(props.id, target.id)
    toast(t('已拆成新故障 #{id}', { id: res.created.id }))
    confirmSplit.value = null
    await refresh()
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  } finally {
    splitting.value = false
  }
}

/** “静默”按钮预先填的条件：告警名 + 对象（没有对象就只按告警名） */
const silenceMatchers = computed(() => {
  if (!inc.value) return []
  const list = [{ name: 'alertname', value: inc.value.alert_name }]
  if (inc.value.target) list.push({ name: 'target', value: inc.value.target })
  return list
})
function onSilenced() {
  showSilence.value = false
  refresh()
}

function openIncident(id: number) {
  window.location.hash = `#/incidents/${id}`
}

function openDraft(id: number) {
  window.location.hash = `#/knowledge/${id}`
}

async function send() {
  const text = input.value.trim()
  if (!text || !canAsk.value || sending.value || !inc.value) return
  input.value = ''
  await ask(inc.value.conversation_id, text)
  scrollToBottom()
}

function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    send()
  }
}

const scroller = ref<HTMLElement | null>(null)
async function scrollToBottom() {
  await nextTick()
  // 第一次打开时停在顶部看概要；追问时滚到最新的答复。
  if (sending.value || messages.value.length > 2) scroller.value?.scrollTo({ top: scroller.value.scrollHeight })
}
watch(() => messages.value.map((m) => m.content.length + (m.steps?.length ?? 0)).join(), () => {
  if (sending.value) scrollToBottom()
})
</script>

<template>
  <div ref="scroller" class="page">
    <div class="page-inner">
      <nav class="crumb">
        <button class="plain small" @click="emit('back')"><Icon name="arrow-left" :size="14" /> {{ t('故障列表') }}</button>
        <span class="muted small">/ #{{ id }}</span>
      </nav>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="inc">
        <header class="head">
          <div class="title-block">
            <h2>{{ inc.title }}<span v-if="inc.alert_count > 1" class="more muted">{{ t('等 {n} 条告警', { n: inc.alert_count }) }}</span></h2>
            <div class="badges">
              <span class="badge" :class="severityClass[inc.severity]">{{ severityText[inc.severity] ?? inc.severity }}</span>
              <span class="badge" :class="inc.status === 'open' ? 'error' : 'ok'">{{ inc.status === 'open' ? t('未解决') : t('已解决') }}</span>
              <span class="badge" :class="inc.alert_status === 'firing' ? 'error' : 'ok'">{{ t('告警{status}', { status: alertStatusText[inc.alert_status] }) }}</span>
              <span class="badge" :class="investigationClass[inc.investigation]">{{ investigationText[inc.investigation] }}</span>
            </div>
          </div>
          <div v-if="inc.status === 'resolved' && (inc.kb_document_id || (canOperate && knowledgeLink.configured))" class="actions">
            <button v-if="inc.kb_document_id" class="plain" :title="t('在知识库里打开复盘文档')" @click="openDraft(inc.kb_document_id)">
              <Icon name="book" /> {{ t('复盘文档') }}
            </button>
            <button v-else-if="knowledgeLink.configured" class="plain" :disabled="drafting" :title="t('生成故障复盘草稿，审核后进知识库')" @click="makeDraft">
              <Icon name="book" /> {{ drafting ? t('生成中…') : t('沉淀到知识库') }}
            </button>
          </div>
          <div v-if="inc.status === 'open' && canOperate" class="actions">
            <button v-if="inc.conversation_id" class="plain" :title="t('追问时用哪些技能（排查步骤）')" @click="showSkills = true">
              <Icon name="book" /> {{ t('技能') }}
            </button>
            <button class="plain" :title="t('维护、发布期间：这类告警先不调查、不通知')" @click="showSilence = true">
              <Icon name="stop" /> {{ t('静默') }}
            </button>
            <button class="plain" :disabled="investigating" @click="startInvestigation">
              <Icon name="refresh" /> {{ inc.conversation_id ? t('重新调查') : t('开始调查') }}
            </button>
            <button class="primary" @click="showResolve = true"><Icon name="check" /> {{ t('解决') }}</button>
          </div>
        </header>

        <p v-if="inc.merged_into" class="banner">
          {{ t('这条故障已合并到') }} <a href="#" @click.prevent="openIncident(inc.merged_into!)">#{{ inc.merged_into }}</a>{{ t('，告警和后续处理都在那条故障里。') }}
        </p>

        <p v-if="inc.silence_id" class="banner">
          {{ t('这条故障是维护静默 #{id} 期间建的：只留记录，没有自动调查、没有通知。需要的话点“开始调查”。', { id: inc.silence_id }) }}
          <HelpTip :text="incidentHelp.silence" />
        </p>

        <!-- 已解决：人工确认的原因放在最显眼的位置 -->
        <section v-if="inc.status === 'resolved'" class="card cause">
          <div class="muted small">{{ t('故障原因（{who} 于 {time} 确认）', { who: inc.resolved_by || t('未记录'), time: formatTime(inc.resolved_at, timezone) }) }}</div>
          <p>{{ inc.root_cause }}</p>
        </section>

        <section class="card summary">
          <dl>
            <div><dt>{{ t('告警') }}</dt><dd><code>{{ inc.alert_name }}</code></dd></div>
            <div><dt>{{ t('对象') }}</dt><dd class="mono">{{ inc.target || '—' }}</dd></div>
            <div><dt>{{ t('来源') }}</dt><dd>{{ t('{source_id}（{source_type}）', { source_id: inc.source_id, source_type: inc.source_type }) }}</dd></div>
            <div><dt>{{ t('首次发生') }}</dt><dd>{{ formatTime(inc.first_seen_at, timezone) }}</dd></div>
            <div><dt>{{ t('最近一次') }}</dt><dd>{{ t('{v}（共 {fired_count} 次）', { v: formatTime(inc.last_seen_at, timezone), fired_count: inc.fired_count }) }}</dd></div>
            <div>
              <dt>{{ t('告警状态') }}</dt>
              <dd>
                {{ alertStatusText[inc.alert_status] }}
                <span v-if="inc.alert_resolved_at" class="muted">
                  {{ t('（{v} 恢复，持续 {v2}）', { v: formatTime(inc.alert_resolved_at, timezone), v2: duration(inc.first_seen_at, inc.alert_resolved_at) }) }}
                </span>
              </dd>
            </div>
            <div>
              <dt>{{ t('通知') }}</dt>
              <dd>
                <span v-if="inc.notified_at">{{ t('已发调查结论（{v}，发到哪里见时间线）', { v: formatTime(inc.notified_at, timezone) }) }}</span>
                <span v-else-if="inc.notify_error" class="error-text">{{ inc.notify_error }}</span>
                <span v-else class="muted">{{ t('调查结束后发送') }}</span>
              </dd>
            </div>
            <div v-if="inc.alert_url">
              <dt>{{ t('告警链接') }}</dt>
              <dd><a href="#" @click.prevent="openLink(inc.alert_url!)">{{ t('在监控系统里查看') }} <Icon name="external" :size="12" /></a></dd>
            </div>
          </dl>
          <p v-if="inc.description" class="description">{{ inc.description }}</p>
          <details v-if="labelEntries.length" class="labels">
            <summary class="muted small">{{ t('全部标签（{n}）', { n: labelEntries.length }) }}</summary>
            <span v-for="[k, v] in labelEntries" :key="k" class="label"><b>{{ k }}</b>={{ v }}</span>
          </details>
        </section>

        <section v-if="alerts.length > 1" class="card related">
          <div class="related-head">
            <strong>{{ t('关联告警（{n}）', { n: alerts.length }) }}</strong>
            <HelpTip :text="incidentHelp.alerts" />
          </div>
          <div class="table-card">
            <table>
              <thead>
                <tr>
                  <th>{{ t('告警') }}</th><th>{{ t('级别') }}</th><th>{{ t('对象') }}</th><th>{{ t('状态') }}</th><th>{{ t('次数') }}</th><th>{{ t('首次发生') }}</th><th>{{ t('怎么归进来的') }}</th><th v-if="canSplit"></th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="a in alerts" :key="a.id">
                  <td class="wide">
                    <code>{{ a.alert_name }}</code>
                    <div v-if="a.title && a.title !== a.alert_name" class="muted small">{{ a.title }}</div>
                  </td>
                  <td><span class="badge" :class="severityClass[a.severity]">{{ severityText[a.severity] ?? a.severity }}</span></td>
                  <td class="mono muted">{{ a.target || '—' }}</td>
                  <td class="nowrap"><span class="dot" :class="a.alert_status"></span>{{ alertStatusText[a.alert_status] ?? a.alert_status }}</td>
                  <td>{{ a.fired_count }}</td>
                  <td class="nowrap muted">{{ formatTime(a.first_seen_at, timezone) }}</td>
                  <td class="muted small">{{ a.matched_by || t('建这条故障的告警') }}</td>
                  <td v-if="canSplit" class="nowrap">
                    <button class="plain small" :title="t('这条告警是另一回事：单独建一条故障并自动调查')" @click="confirmSplit = a">{{ t('拆成新故障') }}</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>

        <section class="timeline">
          <button class="plain small" @click="showTimeline = !showTimeline">
            <Icon :name="showTimeline ? 'chevron-down' : 'chevron-right'" :size="14" /> {{ t('时间线（{n}）', { n: inc.events.length }) }}
          </button>
          <ol v-if="showTimeline">
            <li v-for="e in inc.events" :key="e.id" :class="e.kind">
              <time class="muted small">{{ formatTime(e.created_at, timezone) }}</time>
              <span>{{ e.message }}</span>
            </li>
          </ol>
        </section>

        <h3>{{ t('调查对话') }}</h3>
        <p v-if="inc.investigation_error" class="banner error">{{ t('自动调查出错：{investigation_error}', { investigation_error: inc.investigation_error }) }}</p>
        <div class="conversation">
          <template v-for="(message, index) in messages" :key="message.id">
            <!-- 第一条是程序替告警写的调查任务，比较长，默认收起 -->
            <details v-if="index === 0 && message.role === 'user'" class="task">
              <summary class="muted small">{{ t('Agent 收到的调查任务（根据告警自动生成，点开查看）') }}</summary>
              <pre>{{ message.content }}</pre>
            </details>
            <MessageItem
              v-else
              :message="message"
              :running="sending && index === messages.length - 1"
              :timezone="timezone"
              show-asker
            />
          </template>
          <p v-if="investigating && !sending" class="working muted">
            <span class="spinner"></span>
            {{ inc.investigation === 'pending' ? t('排队等待调查（新故障会先等一会儿，让同一批告警到齐）……') : t('Agent 正在自动调查，查完会显示在这里（页面会自动刷新）……') }}
          </p>
          <p v-else-if="!messages.length && !inc.conversation_id" class="muted">{{ t('这条故障没有自动调查。') }}</p>
          <p v-if="chatError" class="error-text">{{ chatError }}</p>
        </div>
      </template>
    </div>

    <div v-if="inc" class="composer-wrap">
      <div class="composer" :class="{ disabled: !canAsk }">
        <textarea
          v-model="input"
          :disabled="!canAsk"
          :placeholder="composerHint || t('继续追问，例如：这台机器上次重启是什么时候？')"
          rows="1"
          @keydown="onKeydown"
        ></textarea>
        <div class="composer-bar">
          <span class="muted small">{{ composerHint || t('Enter 发送 · Shift+Enter 换行 · 追问不限轮数，可随时停止') }}</span>
          <span class="spacer"></span>
          <button v-if="sending && canStop" class="round stop" :disabled="stopping" :title="stopping ? t('正在停止……') : t('停止')" @click="stop">
            <Icon name="stop" :size="14" />
          </button>
          <button v-else-if="sending" class="round" disabled :title="t('正在回答，答完才能继续问')"><span class="spinner"></span></button>
          <button v-else class="round primary" :title="t('发送')" :disabled="!canAsk || !input.trim()" @click="send">
            <Icon name="send" :size="16" />
          </button>
        </div>
      </div>
    </div>

    <Modal v-if="confirmSplit" :title="t('拆成新故障')" width="460px" @close="confirmSplit = null">
      <p>{{ t('把告警 {name} 从这条故障里拆出来，单独建一条新故障。', { name: confirmSplit.alert_name }) }}</p>
      <p class="muted small">{{ t('新故障会按告警来源的设置自动调查（不再等待），调查完照常通知。拆分记在两条故障的时间线和操作日志里。') }}</p>
      <template #footer>
        <button @click="confirmSplit = null">{{ t('取消') }}</button>
        <button class="primary" :disabled="splitting" @click="doSplit">{{ splitting ? t('拆分中…') : t('拆成新故障') }}</button>
      </template>
    </Modal>
    <ResolveDialog v-if="showResolve && inc" :incident="inc" @close="showResolve = false" @resolved="onResolved" />
    <SilenceForm
      v-if="showSilence && inc"
      :scope="inc"
      :timezone="timezone"
      :matchers="silenceMatchers"
      :from-incident-id="inc.id"
      @close="showSilence = false"
      @saved="onSilenced"
    />
    <ConversationSkills
      v-if="showSkills && inc?.conversation_id"
      :conversation-id="inc.conversation_id"
      :title="t('故障 #{id}', { id: inc.id })"
      @close="showSkills = false"
    />
  </div>
</template>

<style scoped>
.page { display: flex; flex-direction: column; padding-bottom: 0; }
.page-inner { width: 100%; flex: 1; }
.crumb { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; }
.crumb button { padding: 3px 8px; }
.head { display: flex; align-items: flex-start; gap: 16px; margin-bottom: 14px; flex-wrap: wrap; }
.title-block { flex: 1; min-width: 260px; }
.head h2 { margin-bottom: 8px; line-height: 1.4; }
.badges { display: flex; gap: 6px; flex-wrap: wrap; }
.actions { display: flex; gap: 8px; }
.cause { padding: 12px 16px; margin-bottom: 12px; border-color: var(--color-ok); }
.cause p { margin: 6px 0 0; white-space: pre-wrap; line-height: 1.7; }
.summary { padding: 12px 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; }
.mono { font-family: var(--font-mono); font-size: 12.5px; }
.description { margin: 12px 0 0; padding-top: 10px; border-top: 1px solid var(--color-border); white-space: pre-wrap; line-height: 1.6; }
.labels { margin-top: 10px; }
.labels summary { cursor: pointer; }
.label { display: inline-block; margin: 6px 6px 0 0; padding: 1px 6px; border-radius: 4px; background: var(--color-code-bg); font-family: var(--font-mono); font-size: 12px; }
.label b { font-weight: 500; }
.more { font-size: 14px; font-weight: 400; margin-left: 8px; }
.related { padding: 10px 0 0; margin-top: 12px; }
.related-head { display: flex; align-items: center; gap: 4px; padding: 0 16px 8px; }
.related .table-card { border: none; border-top: 1px solid var(--color-border); border-radius: 0; }
.dot { display: inline-block; width: 7px; height: 7px; border-radius: 50%; margin-right: 6px; vertical-align: 1px; background: var(--color-text-muted); }
.dot.firing { background: var(--color-error); }
.dot.resolved { background: var(--color-ok); }
.timeline { margin-top: 12px; }
.timeline > button { padding: 3px 6px; }
.timeline ol { list-style: none; margin: 6px 0 0; padding: 0 0 0 14px; border-left: 2px solid var(--color-border); }
.timeline li { display: flex; gap: 10px; padding: 4px 0 4px 10px; position: relative; line-height: 1.5; }
.timeline li::before { content: ''; position: absolute; left: -19px; top: 11px; width: 8px; height: 8px; border-radius: 50%; background: var(--color-border-strong); }
.timeline li.investigation_failed::before, .timeline li.notify_failed::before, .timeline li.draft_failed::before { background: var(--color-error); }
.timeline li.investigation_done::before, .timeline li.notified::before, .timeline li.resolved::before, .timeline li.alert_resolved::before, .timeline li.alert_recovered::before, .timeline li.draft_created::before { background: var(--color-ok); }
.timeline li.alert_merged::before, .timeline li.split::before, .timeline li.merged::before, .timeline li.tasks_triggered::before { background: var(--color-accent); }
.timeline li.investigation_skipped::before, .timeline li.silenced::before, .timeline li.notify_skipped::before { background: var(--color-text-muted); }
.timeline time { flex: none; width: 110px; }
.conversation { padding-bottom: 12px; }
.task { margin: 4px 0 8px; }
.task summary { cursor: pointer; }
.task pre { white-space: pre-wrap; font-size: 12.5px; line-height: 1.6; background: var(--color-surface-2); border-radius: var(--radius-sm); padding: 10px 12px; margin: 8px 0 0; }
.working { display: flex; align-items: center; gap: 8px; padding: 12px 0; }
.spinner { width: 14px; height: 14px; border-radius: 50%; border: 2px solid var(--color-border); border-top-color: var(--color-accent); animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.composer-wrap { position: sticky; bottom: 0; padding: 10px 0 18px; background: linear-gradient(transparent, var(--color-bg) 30%); }
.composer { max-width: 1100px; margin: 0 auto; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 10px 12px 8px 16px; }
.composer.disabled { opacity: 0.65; }
.composer textarea { width: 100%; border: none; box-shadow: none; resize: none; padding: 2px 0; background: transparent; font-size: 15px; line-height: 1.6; max-height: 200px; }
.composer-bar { display: flex; align-items: center; gap: 8px; margin-top: 4px; }
.round { width: 32px; height: 32px; padding: 0; justify-content: center; border-radius: 50%; }
.round.stop { background: var(--color-text); border-color: var(--color-text); color: var(--color-bg); }
</style>
