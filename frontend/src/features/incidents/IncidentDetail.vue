<!--
  一条故障的详情：
    顶部：返回列表、标题、状态，“解决” / “重新调查”按钮；
          往下滑过标题区以后收成一条固定的窄栏（标题、状态、按钮都还在），
          鼠标停在窄栏上展开概要，点一下固定展开，再点一下、点页面别处或按 Esc 收起；
    概要：告警内容、发生时间和次数、通知结果；已解决的故障显示人工确认的原因；
    关联告警：归到这条故障下的全部告警，猜错的可以“拆成新故障”；被合并走的故障顶部显示合并到了哪条；
    维护静默：静默期间建的故障顶部有说明；“静默”按钮按这条故障的告警名和对象新建静默（运维以上角色）；
    时间线：收到告警、开始调查、调查完成、发邮件、告警恢复、解决……
    调查对话：Agent 自动调查的过程和结论，和普通对话一样带工作步骤、来源和“子 Agent”按钮；正在调查时能看到实时进度。
              未解决的故障可以在下面继续追问，回答途中能补充、能答询问卡片；正在自动调查时先等它结束。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { draftIncident, getIncident, investigateIncident, splitIncident } from '../../api/endpoints'
import { t } from '../../shared/i18n'
import { canOperate } from '../../shared/me'
import type { Incident, IncidentAlert, IncidentDetail, Message } from '../../api/types'
import ErrorText from '../../shared/ui/ErrorText.vue'
import EnvTag from '../../shared/ui/EnvTag.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { incidentHelp } from './help'
import { formatTime } from '../../shared/markdown'
import { scopeNav } from '../../shared/scopes'
import { openKnowledgeDocument } from '../../shared/knowledgeLink'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import FollowUpBox from '../chat/FollowUpBox.vue'
import MessageItem from '../chat/MessageItem.vue'
import { goOnQuestion, useChat } from '../chat/useChat'
import { followBlocked } from '../collab/state'
import TeamButton from '../collab/TeamButton.vue'
import { alertStatusText, isInvestigating, severityClass, severityText } from './labels'
import ConversationSkills from '../skills/ConversationSkills.vue'
import IncidentActions from './IncidentActions.vue'
import IncidentBadges from './IncidentBadges.vue'
import IncidentSummary from './IncidentSummary.vue'
import ResolveDialog from './ResolveDialog.vue'
import SilenceForm from './SilenceForm.vue'
import Modal from '../../shared/ui/Modal.vue'
import StickyBar from '../../shared/ui/StickyBar.vue'

const props = defineProps<{ id: number; timezone: string }>()
const emit = defineEmits<{ back: []; changed: [] }>()

const detail = ref<IncidentDetail | null>(null)
const error = ref('')
const showResolve = ref(false)
const showSkills = ref(false)
const showTimeline = ref(false)
const showSilence = ref(false)
// 调查对话全队共用：谁都能追问（一次答一个），每条问题标出提问人；自动调查进行中也能实时看进度。
const { messages, sending, stopping, canStop, progress, turn, error: chatError, load, ask, stop, detach, interject } = useChat()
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
  if (sending.value && !canStop.value && turn.value?.asked_by) return t('正在回答 {asked_by} 的问题，答完才能继续问', { asked_by: turn.value.asked_by })
  if (!inc.value.conversation_id) return t('还没有调查，点上面的“开始调查”')
  return ''
})
followBlocked(() => composerHint.value)

async function refresh() {
  try {
    const previous = detail.value
    const next = await getIncident(props.id)
    detail.value = next
    if (!previous) scopeNav.follow(next)
    error.value = ''
    // 第一次打开、调查刚结束时载入调查对话；正在调查、还没看到进度时也载入，接着看实时进度（重新调查用的是同一个会话）。
    const finishedNow = previous && isInvestigating(previous) && !isInvestigating(next)
    const unseen = next.investigation === 'running' && !sending.value
    if (next.conversation_id && (!previous || finishedNow || unseen || previous.conversation_id !== next.conversation_id)) {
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
onBeforeUnmount(() => window.clearTimeout(pollTimer))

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

/** 程序替告警写的调查任务，不是人问的：第一条，和每次重新调查的那条（开头是固定的） */
function isTask(message: Message, index: number): boolean {
  return message.role === 'user' && (index === 0 || message.content.startsWith('【告警自动调查')) // i18n-ignore
}

/** 追问；自己问的还在回答时是补充一句 */
async function send(text: string): Promise<boolean> {
  if (!canAsk.value || !inc.value) return false
  const accepted = sending.value ? await interject(text) : await ask(inc.value.conversation_id, text)
  scrollToBottom()
  return accepted
}

/** “接着查”：自动调查到上限停下时存了进度，开新的一轮接着查，查过的不重查（会再花 token，有人看着时不限上限） */
async function continueTurn() {
  if (!inc.value || !canAsk.value || sending.value) return
  await ask(inc.value.conversation_id, t('接着查'), undefined, [], { continue: true })
  scrollToBottom()
}

/** “接着写”：答复写到模型的输出长度上限、后面没写完，让它从断掉的地方接着写 */
async function goOn() {
  if (!inc.value || !canAsk.value || sending.value) return
  await ask(inc.value.conversation_id, goOnQuestion())
  scrollToBottom()
}

const scroller = ref<HTMLElement | null>(null)
/** 标题区（h2 和标签）：滑过去以后，顶部窄栏接着显示标题、状态和按钮（见 StickyBar） */
const head = ref<HTMLElement | null>(null)

async function scrollToBottom() {
  await nextTick()
  // 第一次打开时停在顶部看概要；追问时滚到最新的答复。
  if (sending.value || messages.value.length > 2) scroller.value?.scrollTo({ top: scroller.value.scrollHeight })
}
watch(progress, () => {
  if (sending.value) scrollToBottom()
})
</script>

<template>
  <div ref="scroller" class="page">
    <div class="page-inner">
      <StickyBar :scroller="scroller" :head="head" :ready="!!inc" :reset-key="id" :top-label="t('回到顶部看关联告警和时间线')">
        <template #crumb>
          <button class="plain small" @click="emit('back')"><Icon name="arrow-left" :size="14" /> {{ t('故障列表') }}</button>
          <span class="muted small">/ #{{ id }}</span>
        </template>
        <template v-if="inc" #title>{{ inc.title }}</template>
        <template v-if="inc" #title-extra>
          <span v-if="inc.alert_count > 1" class="muted small">{{ t('等 {n} 条告警', { n: inc.alert_count }) }}</span>
        </template>
        <template v-if="inc" #badges><EnvTag :env="inc.environment" /><IncidentBadges :incident="inc" /></template>
        <template v-if="inc" #actions>
          <IncidentActions
            :incident="inc"
            :investigating="investigating"
            :drafting="drafting"
            compact
            @skills="showSkills = true"
            @silence="showSilence = true"
            @investigate="startInvestigation"
            @resolve="showResolve = true"
            @draft="makeDraft"
            @open-draft="openKnowledgeDocument"
          />
        </template>
        <!-- 面板正文：原因（已解决时）和概要卡片 -->
        <template v-if="inc" #panel>
          <div v-if="inc.status === 'resolved'" class="panel-cause">
            <span class="muted small">{{ t('故障原因') }}</span>
            <p>{{ inc.root_cause }}</p>
          </div>
          <IncidentSummary :incident="inc" :timezone="timezone" compact />
        </template>
      </StickyBar>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="inc">
        <header ref="head" class="head">
          <div class="title-block">
            <h2>{{ inc.title }}<span v-if="inc.alert_count > 1" class="more muted">{{ t('等 {n} 条告警', { n: inc.alert_count }) }}</span></h2>
            <div class="badges"><EnvTag :env="inc.environment" /><IncidentBadges :incident="inc" /></div>
          </div>
          <IncidentActions
            :incident="inc"
            :investigating="investigating"
            :drafting="drafting"
            @skills="showSkills = true"
            @silence="showSilence = true"
            @investigate="startInvestigation"
            @resolve="showResolve = true"
            @draft="makeDraft"
            @open-draft="openKnowledgeDocument"
          />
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

        <IncidentSummary :incident="inc" :timezone="timezone" />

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

        <h3>{{ t('调查对话') }}<TeamButton v-if="inc.conversation_id" :conversation-id="inc.conversation_id" /></h3>
        <ErrorText v-if="inc.investigation_error" v-slot="{ reason }" :text="inc.investigation_error" class="banner error">{{ t('自动调查出错：{investigation_error}', { investigation_error: reason }) }}</ErrorText>
        <div class="conversation">
          <template v-for="(message, index) in messages" :key="message.id">
            <!-- 程序替告警写的调查任务（第一次和每次重新调查各一条），比较长，默认收起 -->
            <details v-if="isTask(message, index)" class="task">
              <summary class="muted small">{{ t('Agent 收到的调查任务（根据告警自动生成，点开查看）') }}</summary>
              <pre>{{ message.content }}</pre>
            </details>
            <MessageItem
              v-else
              :message="message"
              :running="sending && index === messages.length - 1"
              :timezone="timezone"
              :conversation-id="inc.conversation_id"
              show-asker
              :resume="index < messages.length - 1 ? undefined : canAsk && !sending ? 'ready' : 'busy'"
              :can-go-on="canAsk && !sending && index === messages.length - 1"
              @continue="continueTurn"
              @go-on="goOn"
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

    <FollowUpBox
      v-if="inc"
      :can-ask="canAsk"
      :hint="composerHint"
      :example="t('继续追问，例如：这台机器上次重启是什么时候？')"
      :sending="sending"
      :can-stop="canStop"
      :stopping="stopping"
      :send="send"
      @stop="stop"
    />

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
/* 窄栏面板里的故障原因（窄栏本身的样式在 StickyBar） */
.panel-cause { margin-bottom: 10px; padding: 8px 10px; border-left: 3px solid var(--color-ok); background: var(--color-surface-2); border-radius: var(--radius-sm); }
.panel-cause p { margin: 4px 0 0; white-space: pre-wrap; line-height: 1.6; }
.head { display: flex; align-items: flex-start; gap: 16px; margin-bottom: 14px; flex-wrap: wrap; }
.title-block { flex: 1; min-width: 260px; }
.head h2 { margin-bottom: 8px; line-height: 1.4; }
.badges { display: flex; gap: 6px; flex-wrap: wrap; }
.cause { padding: 12px 16px; margin-bottom: 12px; border-color: var(--color-ok); }
.cause p { margin: 6px 0 0; white-space: pre-wrap; line-height: 1.7; }
.mono { font-family: var(--font-mono); font-size: 12.5px; }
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
.timeline li.escalated::before, .timeline li.escalated_only::before { background: var(--color-empty); }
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
</style>
