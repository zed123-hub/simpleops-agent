<!--
  任务列表：定时任务、一次性任务、事件任务分三栏，一个任务一行，点进去看详情和运行记录。
  事件任务那栏里有每个环境自带的内置任务“新故障自动调查”（排在最前面，标“内置”）；“推送入口”管理外部 job 推送用的地址和令牌。
  上面是“一句话建任务”：说清楚要做什么、什么时候做，Agent 起草一个任务，在编辑弹窗里核对后保存（运维以上角色）。
  有运行在排队或进行中时每 5 秒刷新，否则每 30 秒。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { draftTask, listTasks } from '../../api/endpoints'
import type { Scope, Task, TaskDefaults, TaskDraft, TaskItem, TaskRun } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import { knownScopes } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { ago } from '../incidents/labels'
import { taskHelp } from './help'
import {
  describeEvent,
  notifyText,
  runActive,
  runStatusClass,
  runStatusText,
  statusClass,
  statusText,
  triggerSummary,
  verdictClass,
  verdictText,
} from './labels'
import HooksDialog from './HooksDialog.vue'
import { loadNotifyChoices, targetsText } from './notifyChoices'
import TaskEditor from './TaskEditor.vue'

const props = defineProps<{ scope: Scope; timezone: string }>()
const emit = defineEmits<{ open: [id: number]; openRun: [id: number, runId: number] }>()

const tasks = ref<TaskItem[]>([])
const defaults = ref<TaskDefaults>({ max_iterations: 12, max_tokens: 300000, timeout_minutes: 10, daily_limit: 20 })
const kind = ref<'schedule' | 'once' | 'event'>('schedule')
const loading = ref(false)
const error = ref('')
let timer: number | undefined

const shown = computed(() => tasks.value.filter((x) => x.trigger_kind === kind.value))
const counts = computed(() => ({
  schedule: tasks.value.filter((x) => x.trigger_kind === 'schedule').length,
  once: tasks.value.filter((x) => x.trigger_kind === 'once').length,
  event: tasks.value.filter((x) => x.trigger_kind === 'event').length,
}))
const showHooks = ref(false)

/** 事件任务的条件里用任务名代替“任务 #3” */
function summary(task: TaskItem): string {
  if (task.trigger_kind === 'event' && task.event_spec?.kind === 'task_finished') {
    const other = tasks.value.find((x) => x.id === task.event_spec?.task_id)
    return describeEvent(task.event_spec, { task: other?.name })
  }
  return triggerSummary(task, props.timezone)
}

async function refresh() {
  loading.value = true
  try {
    const res = await listTasks(props.scope)
    tasks.value = res.tasks
    defaults.value = res.defaults
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
  schedule()
}

function schedule() {
  window.clearTimeout(timer)
  const busy = tasks.value.some((x) => runActive(x.last_run))
  timer = window.setTimeout(() => {
    if (!document.hidden) refresh()
    else schedule()
  }, busy ? 5000 : 30000)
}

watch(() => props.scope, refresh, { immediate: true })
onMounted(schedule)
// 通知渠道的名字（“通知”一栏悬停时显示发到哪里），有缓存
onMounted(() => loadNotifyChoices())
onBeforeUnmount(() => window.clearTimeout(timer))

// —— 一句话建任务 ——
const sentence = ref('')
const drafting = ref(false)
const draft = ref<TaskDraft | null>(null)
const showEditor = ref(false)
async function makeDraft() {
  const text = sentence.value.trim()
  if (!text || drafting.value) return
  drafting.value = true
  try {
    draft.value = await draftTask(props.scope, text)
    showEditor.value = true
  } catch (e) {
    toast((e as Error).message)
  } finally {
    drafting.value = false
  }
}
function newTask() {
  draft.value = null
  showEditor.value = true
}
function onSaved(task: Task, run: TaskRun | null) {
  showEditor.value = false
  sentence.value = ''
  draft.value = null
  if (run) emit('openRun', task.id, run.id)
  else emit('open', task.id)
}
function onSentenceKey(e: KeyboardEvent) {
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    makeDraft()
  }
}

// —— 环境比对模板：预填一个每周一次、允许查别的环境的任务（项目里有别的环境时才有） ——
const otherEnvs = computed(() =>
  knownScopes.value.filter((s) => s.project_id === props.scope.project_id && s.environment !== props.scope.environment && !s.isolated),
)
function compareTemplate() {
  const here = props.scope.environment_name || props.scope.environment
  const others = otherEnvs.value.map((s) => s.environment_name || s.environment).join(t('、'))
  draft.value = {
    input: {
      name: t('环境比对和漂移检查'),
      // 写给 Agent 的要做的事（任务内容，用户可以改）
      instructions: t('把当前环境（{here}）和 {others} 做一次环境比对和漂移检查：\n1. 用 list_resources 分别列出各环境的主机（别的环境带 environment 参数），按角色和去掉环境前缀后的名字配对，例如 dev-web01 对 stg-web01。\n2. 对每组主机用 compare_environments 比较主要配置：应用和中间件的配置文件、软件版本、关键内核参数（sysctl）、开机启动的服务。\n3. 在知识库里查各环境的参数表和设计书（search_knowledge 带 environment），把每处差异分成：参数表里写明不同的（预期差异）、参数表没写或写着应该一样的（漂移）、知识库和实际不一致的（知识库不一致）。\n4. 只读，不要改任何环境。', { here, others }),
      result_format: t('没有漂移、知识库和实际一致算正常；有漂移或知识库不一致算异常。用表格列出有差异的项：主机组、比较的内容、各环境的值、参数表的值、判断（预期差异 / 漂移 / 知识库不一致）。'),
      skill_ids: [],
      trigger_kind: 'schedule',
      schedule: { every: 'week', time: '09:00', weekdays: [1] },
      run_at: null,
      max_iterations: 0,
      max_tokens: 0,
      timeout_minutes: 0,
      cross_env: true,
      notify_mode: 'abnormal',
      daily_limit: 0,
    },
    note: t('这是环境比对的模板：每周一 9:00 跑，允许查别的环境。比的环境、内容和时间可以按需要改；比的主机多时可以调高运行上限。'),
  }
  showEditor.value = true
}

const examples = [
  t('每个工作日早上 8:30 检查所有主机的磁盘、内存和 CPU，有超过 85% 的才通知我'),
  t('每月第一个工作日上午 9 点，统计上个月各主机的 CPU 和网络收发，做成报告'),
  t('现在查一下过去 24 小时有没有服务重启或配置变更'),
]
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('任务') }}</h2>
        <HelpTip :text="taskHelp.page" :label="t('任务说明')" />
        <span class="spacer"></span>
        <button v-if="canOperate" @click="showHooks = true"><Icon name="key" /> {{ t('推送入口') }}</button>
        <button v-if="canOperate && otherEnvs.length" :title="t('预填一个每周一次的环境比对和漂移检查任务')" @click="compareTemplate"><Icon name="merge" /> {{ t('环境比对') }}</button>
        <button v-if="canOperate" class="primary" @click="newTask"><Icon name="plus" /> {{ t('新建任务') }}</button>
      </div>

      <section v-if="canOperate" class="card quick">
        <div class="quick-head">
          <strong>{{ t('一句话建任务') }}</strong>
          <HelpTip :text="taskHelp.draft" />
        </div>
        <div class="quick-row">
          <textarea
            v-model="sentence"
            rows="2"
            maxlength="500"
            :placeholder="t('说清楚要做什么、什么时候做，例如：{example}', { example: examples[0] })"
            @keydown="onSentenceKey"
          ></textarea>
          <button class="primary" :disabled="drafting || !sentence.trim()" @click="makeDraft">
            {{ drafting ? t('起草中…') : t('起草') }}
          </button>
        </div>
        <div class="examples">
          <button v-for="ex in examples" :key="ex" class="plain small" @click="sentence = ex">{{ ex }}</button>
        </div>
      </section>

      <div class="card">
        <div class="toolbar">
          <div class="tabs" role="tablist">
            <button role="tab" :class="{ active: kind === 'schedule' }" @click="kind = 'schedule'">{{ t('定时任务') }} {{ counts.schedule }}</button>
            <button role="tab" :class="{ active: kind === 'once' }" @click="kind = 'once'">{{ t('一次性任务') }} {{ counts.once }}</button>
            <button role="tab" :class="{ active: kind === 'event' }" @click="kind = 'event'">{{ t('事件任务') }} {{ counts.event }}</button>
          </div>
          <span class="spacer"></span>
          <button class="icon" :title="t('刷新')" :disabled="loading" @click="refresh"><Icon name="refresh" /></button>
        </div>

        <p v-if="error" class="banner error inner">{{ error }}</p>

        <div class="table-card">
          <table>
            <thead>
              <tr>
                <th>{{ t('任务') }}</th><th>{{ t('状态') }}</th><th>{{ kind === 'schedule' ? t('下次运行') : kind === 'event' ? t('每天最多') : t('运行时间') }}</th><th>{{ t('最近一次') }}</th><th>{{ t('通知') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="task in shown" :key="task.id" class="clickable" @click="emit('open', task.id)">
                <td class="wide">
                  <a href="#" class="title" @click.prevent>{{ tb(task.name) }}</a>
                  <span v-if="task.builtin" class="badge builtin">{{ t('内置') }}</span>
                  <div class="muted small">#{{ task.id }} · {{ summary(task) }}</div>
                </td>
                <td><span class="badge" :class="statusClass[task.status]">{{ statusText[task.status] ?? task.status }}</span></td>
                <td class="nowrap muted">
                  <template v-if="kind === 'event'">{{ t('{n} 次', { n: task.daily_limit }) }}</template>
                  <template v-else-if="task.next_run_at">{{ formatTime(task.next_run_at, timezone) }}</template>
                  <template v-else-if="task.status === 'trial'">{{ t('试跑后启用') }}</template>
                  <template v-else>—</template>
                </td>
                <td class="nowrap">
                  <template v-if="task.last_run">
                    <span v-if="task.last_run.verdict" class="badge" :class="verdictClass[task.last_run.verdict]">{{ verdictText[task.last_run.verdict] }}</span>
                    <span v-else class="badge" :class="runStatusClass[task.last_run.status]">{{ runStatusText[task.last_run.status] }}</span>
                    <span class="muted small when" :title="formatTime(task.last_run.created_at, timezone)">{{ ago(task.last_run.created_at) }}</span>
                  </template>
                  <span v-else class="muted">{{ t('还没运行过') }}</span>
                </td>
                <td v-if="task.builtin" class="muted small nowrap">{{ t('按“调查完成”规则') }}</td>
                <td v-else-if="task.notify_mode !== 'none' && !task.notify_targets?.length" class="small nowrap warn" :title="targetsText(task.notify_targets)">
                  {{ t('没勾通知方式') }}
                </td>
                <td v-else class="muted small nowrap" :title="task.notify_mode === 'none' ? '' : targetsText(task.notify_targets)">{{ notifyText[task.notify_mode] }}</td>
              </tr>
            </tbody>
          </table>
          <p v-if="!shown.length && !loading" class="empty-state muted">
            <template v-if="kind === 'schedule'">{{ t('还没有定时任务。定期巡检、定期报告都可以建成定时任务。') }}</template>
            <template v-else-if="kind === 'once'">{{ t('还没有一次性任务。“查一下最近的变更”这类排查可以建成一次性任务。') }}</template>
            <template v-else>{{ t('还没有事件任务。“发布失败时查一下服务状态”“磁盘告警时顺便清点大文件”这类可以建成事件任务。') }}</template>
          </p>
        </div>
      </div>
    </div>
    <TaskEditor
      v-if="showEditor"
      :scope="scope"
      :timezone="timezone"
      :defaults="defaults"
      :draft="draft"
      :tasks="tasks"
      @close="showEditor = false"
      @saved="onSaved"
    />
    <HooksDialog v-if="showHooks" :scope="scope" :timezone="timezone" @close="showHooks = false" />
  </div>
</template>

<style scoped>
.head { margin-bottom: 4px; }
.quick { padding: 12px 14px; margin-bottom: 14px; }
.quick-head { display: flex; align-items: center; gap: 4px; margin-bottom: 8px; }
.quick-row { display: flex; gap: 10px; align-items: flex-end; }
.quick-row textarea { flex: 1; resize: vertical; line-height: 1.6; }
.examples { display: flex; flex-wrap: wrap; gap: 4px 8px; margin-top: 8px; }
.examples button { color: var(--color-text-muted); font-size: 12.5px; padding: 2px 8px; text-align: left; }
.toolbar { display: flex; align-items: center; gap: 10px; padding: 10px 12px; border-bottom: 1px solid var(--color-border); }
.tabs { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; }
.tabs button { border: none; border-radius: 0; padding: 5px 14px; background: transparent; color: var(--color-text-muted); }
.tabs button + button { border-left: 1px solid var(--color-border); }
.tabs button.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
.inner { margin: 10px 12px 0; }
tr.clickable { cursor: pointer; }
tr.clickable:hover td { background: var(--color-surface-2); }
.title { font-weight: 500; }
.when { margin-left: 6px; }
.builtin { margin-left: 6px; font-size: 11px; vertical-align: 1px; }
.empty-state { padding: 28px 16px; text-align: center; margin: 0; }
.warn { color: var(--color-empty); }
</style>
