<!--
  任务的操作按钮（运维以上角色）。详情页标题右边和顶部窄栏共用同一组，按钮做的事由详情页处理：
    试跑（定时任务、事件任务）、立即运行一次、暂停（启用中）、启用（试跑成功后或已暂停）、编辑、删除（内置任务除外）。
    定时任务和事件任务要先试跑、看过结果才能启用；内置任务“新故障自动调查”不能试跑、不能立即运行、不能删除。
  compact：窄栏里用小按钮，窄栏放不下时只留图标（文字在悬停提示里）。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Task, TaskRun } from '../../api/types'
import { t } from '../../shared/i18n'
import { canOperate } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import { runActive } from './labels'

const props = defineProps<{ task: Task; runs: TaskRun[]; busy: boolean; compact?: boolean }>()
const emit = defineEmits<{ act: [action: 'trial' | 'run' | 'enable' | 'pause']; edit: []; remove: [] }>()

const anyActive = computed(() => props.runs.some((r) => runActive(r)))
const trialRun = computed(() => props.runs.find((r) => r.id === props.task.trial_run_id) ?? null)
const builtin = computed(() => !!props.task.builtin)
/** 需要先试跑再启用的：定时任务和事件任务（内置任务除外） */
const needsTrial = computed(() => (props.task.trigger_kind === 'schedule' || props.task.trigger_kind === 'event') && !builtin.value)
const canEnable = computed(() => {
  if (needsTrial.value) return props.task.status === 'trial' || props.task.status === 'paused'
  return props.task.status === 'paused'
})
const enableBlocked = computed(() => {
  if (!needsTrial.value || props.task.status !== 'trial') return ''
  if (!trialRun.value) return t('先试跑一次，看过结果再启用')
  if (runActive(trialRun.value)) return t('试跑还没跑完')
  if (trialRun.value.status === 'failed' || trialRun.value.status === 'skipped') return t('最近一次试跑没有成功，改好后再试跑')
  return ''
})
const canRunNow = computed(() => !builtin.value && !(needsTrial.value && props.task.status === 'trial'))
</script>

<template>
  <div v-if="canOperate" class="actions" :class="{ compact }">
    <button v-if="needsTrial" class="plain" :disabled="busy || anyActive" :title="t('和正式运行一样，只是不发通知')" @click="emit('act', 'trial')">
      <Icon name="refresh" /> <span class="label">{{ t('试跑') }}</span>
    </button>
    <button v-if="canRunNow" class="plain" :disabled="busy || anyActive" :title="compact ? t('立即运行一次') : undefined" @click="emit('act', 'run')">
      <Icon name="send" /> <span class="label">{{ t('立即运行一次') }}</span>
    </button>
    <button v-if="task.status === 'enabled'" class="plain" :disabled="busy" :title="compact ? t('暂停') : undefined" @click="emit('act', 'pause')">
      <Icon name="stop" /> <span class="label">{{ t('暂停') }}</span>
    </button>
    <button
      v-if="canEnable"
      class="primary"
      :disabled="busy || !!enableBlocked"
      :title="enableBlocked || (compact ? t('启用') : undefined)"
      @click="emit('act', 'enable')"
    >
      <Icon name="check" /> <span class="label">{{ t('启用') }}</span>
    </button>
    <button class="plain" :disabled="busy" :title="compact ? t('编辑') : undefined" @click="emit('edit')">
      <Icon name="edit" /> <span class="label">{{ t('编辑') }}</span>
    </button>
    <button v-if="!builtin" class="plain danger" :disabled="busy" :title="t('删除任务')" @click="emit('remove')"><Icon name="trash" /></button>
  </div>
</template>

<style scoped>
.actions { display: flex; gap: 8px; flex-wrap: wrap; }
.actions.compact { gap: 6px; flex-wrap: nowrap; flex: none; }
.actions.compact button { padding: 3px 8px; font-size: 13px; }
button.danger { color: var(--color-error); }
/* 窄栏宽度不够时（容器查询 sticky-bar，见 shared/ui/StickyBar.vue）只留图标 */
@container sticky-bar (max-width: 760px) {
  .actions.compact .label { display: none; }
}
</style>
