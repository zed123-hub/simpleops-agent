<!--
  任务概要卡片：怎么触发、下次运行、通知（什么时候 + 发到哪些渠道）、技能、上限、谁建的；要做的事和结果格式原文。
  详情页正文和顶部窄栏展开的面板共用；compact 时（面板里）不列建立 / 修改人和结果格式，要做的事最多显示三行。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Task } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { taskHelp } from './help'
import { dailyLimitWarning, limitsText, notifyText } from './labels'
import { targetsText } from './notifyChoices'

const props = defineProps<{
  task: Task
  timezone: string
  /** 触发方式的说明（事件任务“某任务跑完”要用到同环境任务的名字，由详情页算好） */
  trigger: string
  skillNames: string[]
  compact?: boolean
}>()

const isSchedule = computed(() => props.task.trigger_kind === 'schedule')
/** 每天最多次数比定时规则一天要跑的次数少时提醒（例如以前建的每小时任务，默认只有 20 次） */
const limitWarning = computed(() => (isSchedule.value ? dailyLimitWarning(props.task.schedule, props.task.daily_limit) : ''))
const isEvent = computed(() => props.task.trigger_kind === 'event')
</script>

<template>
  <section class="card summary" :class="{ compact }">
    <dl>
      <div><dt>{{ t('触发') }}</dt><dd>{{ trigger }} <HelpTip v-if="isEvent && !compact" :text="taskHelp.event" /></dd></div>
      <div>
        <dt>{{ t('下次运行') }}</dt>
        <dd>
          <template v-if="isEvent">
            <span class="muted">{{ task.status === 'enabled' ? t('事件发生时') : task.status === 'trial' ? t('试跑并启用后开始') : t('已暂停') }}</span>
          </template>
          <template v-else-if="task.next_run_at">{{ formatTime(task.next_run_at, timezone) }}</template>
          <span v-else class="muted">{{ task.status === 'trial' ? t('试跑并启用后开始') : task.status === 'paused' ? t('已暂停') : '—' }}</span>
        </dd>
      </div>
      <div v-if="task.builtin"><dt>{{ t('通知') }}</dt><dd>{{ t('按通知规则里的“调查完成”发送') }}</dd></div>
      <div v-else>
        <dt>{{ t('通知') }}</dt>
        <dd>
          {{ notifyText[task.notify_mode] }}<template v-if="task.notify_mode !== 'none'">{{ t('，发到：') }}{{ targetsText(task.notify_targets) }}</template>
          <HelpTip v-if="!compact" :text="taskHelp.notify" />
        </dd>
      </div>
      <div><dt>{{ t('技能') }}</dt><dd>{{ skillNames.length ? skillNames.join(t('、')) : t('不固定加载技能') }}</dd></div>
      <div>
        <dt>{{ t('上限') }}</dt>
        <dd>
          {{ limitsText(task) +
            (isSchedule || isEvent ? t('，每天最多 {n} 次', { n: task.daily_limit }) : '') }}
          <span v-if="limitWarning" class="limit-warning">{{ limitWarning }}</span>
        </dd>
      </div>
      <div v-if="task.cross_env"><dt>{{ t('环境') }}</dt><dd>{{ t('允许查别的环境（环境比对）') }}</dd></div>
      <template v-if="!compact">
        <div><dt>{{ t('建立') }}</dt><dd>{{ t('{who}，{time}', { who: tb(task.created_by), time: formatTime(task.created_at, timezone) }) }}</dd></div>
        <div v-if="task.updated_by && task.updated_at !== task.created_at">
          <dt>{{ t('最近修改') }}</dt><dd>{{ t('{who}，{time}', { who: task.updated_by, time: formatTime(task.updated_at, timezone) }) }}</dd>
        </div>
      </template>
    </dl>
    <div class="text">
      <div class="muted small">{{ t('要做的事') }}</div>
      <p class="instructions">{{ tb(task.instructions) }}</p>
    </div>
    <div v-if="task.result_format && !compact" class="text">
      <div class="muted small">{{ t('结果格式') }}</div>
      <p>{{ task.result_format }}</p>
    </div>
  </section>
</template>

<style scoped>
.summary { padding: 12px 16px; margin-bottom: 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; align-items: flex-start; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dt:lang(en) { width: 84px; } /* “Notifications” 比 64px 宽，会压到后面的字 */
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.limit-warning { flex-basis: 100%; color: var(--color-empty); }
.text { margin-top: 12px; padding-top: 10px; border-top: 1px solid var(--color-border); }
.text p { margin: 4px 0 0; white-space: pre-wrap; line-height: 1.7; }
.compact { border: none; box-shadow: none; background: transparent; padding: 0; margin: 0; }
.compact .instructions { display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
</style>
