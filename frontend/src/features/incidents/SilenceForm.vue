<!--
  新建维护静默（运维以上角色）：计划内的维护、发布、压测期间，命中条件的告警照样建故障留记录，
  但不调查、不发“新故障”通知、不触发事件任务。
    条件：告警名 / 对象 / 级别 / 任意标签名，值可以用 * 通配，不区分大小写，全部符合才算命中；
    时间：现在开始或指定开始时间（环境时区），持续 30 分钟到 7 天；
    原因：必填，写进故障时间线和操作日志。
  从故障详情打开时预先填好这条故障的告警名和对象，并在那条故障的时间线里记一笔。
-->
<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { createSilence } from '../../api/endpoints'
import type { Scope, Silence, SilenceMatcher } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { fromLocalInput, toLocalInput, zonedText } from '../tasks/labels'
import { incidentHelp } from './help'
import { matcherNameOptions } from './labels'

const props = defineProps<{
  scope: Pick<Scope, 'project_id' | 'environment'>
  timezone: string
  /** 预先填好的条件（从故障详情打开时是告警名和对象） */
  matchers?: SilenceMatcher[]
  fromIncidentId?: number
}>()
const emit = defineEmits<{ close: []; saved: [silence: Silence] }>()

/** 一行条件；name 选“其他标签”时用 label 填标签名 */
interface Row {
  name: string
  label: string
  value: string
}
const known = new Set(['alertname', 'target', 'severity'])
const rows = ref<Row[]>(
  (props.matchers?.length ? props.matchers : [{ name: 'alertname', value: '' }]).map((m) =>
    known.has(m.name) ? { name: m.name, label: '', value: m.value } : { name: '_label', label: m.name, value: m.value },
  ),
)
function addRow() {
  const used = new Set(rows.value.map((r) => r.name))
  const next = ['alertname', 'target', 'severity'].find((n) => !used.has(n)) ?? '_label'
  rows.value.push({ name: next, label: '', value: '' })
}

const durations = [
  { minutes: 30, name: t('30 分钟') },
  { minutes: 60, name: t('1 小时') },
  { minutes: 120, name: t('2 小时') },
  { minutes: 240, name: t('4 小时') },
  { minutes: 480, name: t('8 小时') },
  { minutes: 1440, name: t('1 天') },
  { minutes: 4320, name: t('3 天') },
  { minutes: 10080, name: t('7 天') },
]

const form = reactive({
  reason: '',
  startLater: false,
  startsAt: toLocalInput(new Date(Date.now() + 3600_000).toISOString(), props.timezone).slice(0, 14) + '00',
  duration: 120,
})
const saving = ref(false)

const matchers = computed<SilenceMatcher[]>(() =>
  rows.value
    .map((r) => ({ name: (r.name === '_label' ? r.label : r.name).trim(), value: r.value.trim() }))
    .filter((m) => m.name || m.value),
)
/** 条件全是 * 会把整个环境静默掉，后端也会拒绝 */
const tooBroad = computed(() => matchers.value.length > 0 && matchers.value.every((m) => !m.value.replace(/\*/g, '')))
const endText = computed(() => {
  const start = form.startLater ? fromLocalInput(form.startsAt, props.timezone) : new Date().toISOString()
  if (!start) return ''
  return zonedText(new Date(new Date(start).getTime() + form.duration * 60000).toISOString(), props.timezone)
})
const canSave = computed(
  () => !saving.value && matchers.value.length > 0 && matchers.value.every((m) => m.name && m.value) && !tooBroad.value && form.reason.trim().length >= 2,
)

async function save() {
  saving.value = true
  try {
    const startsAt = form.startLater ? fromLocalInput(form.startsAt, props.timezone) : null
    const silence = await createSilence(
      props.scope,
      {
        matchers: matchers.value,
        reason: form.reason.trim(),
        duration_minutes: form.duration,
        ...(startsAt ? { starts_at: startsAt } : {}),
        ...(props.fromIncidentId ? { from_incident_id: props.fromIncidentId } : {}),
      },
    )
    toast(silence.state === 'pending' ? t('维护静默已安排，到时间自动生效') : t('维护静默已生效'))
    emit('saved', silence)
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="t('新建维护静默')" width="620px" @close="emit('close')">
    <div class="silence-form">
      <p class="muted small intro">{{ t('维护、发布、压测期间，命中条件的告警照样建故障留记录，但不调查、不通知、不触发事件任务。') }} <HelpTip :text="incidentHelp.silence" /></p>

      <div class="block">
        <div class="label">{{ t('条件（全部符合才算命中，值可以用 * 通配，不区分大小写）') }}</div>
        <div v-for="(row, i) in rows" :key="i" class="matcher">
          <select v-model="row.name" :aria-label="t('条件')">
            <option v-for="o in matcherNameOptions" :key="o.id" :value="o.id">{{ o.name }}</option>
          </select>
          <input v-if="row.name === '_label'" v-model="row.label" class="label-name" maxlength="100" :placeholder="t('标签名，例如 job')" />
          <span class="eq muted">=</span>
          <input v-model="row.value" class="value" maxlength="200" :placeholder="row.name === 'alertname' ? t('例如 Disk*') : row.name === 'target' ? t('例如 vm-01*') : row.name === 'severity' ? t('例如 warning') : ''" />
          <button class="icon" :title="t('去掉这个条件')" :disabled="rows.length <= 1" @click="rows.splice(i, 1)"><Icon name="x" :size="14" /></button>
        </div>
        <button v-if="rows.length < 10" class="plain small" @click="addRow"><Icon name="plus" :size="13" /> {{ t('加一个条件') }}</button>
        <p v-if="tooBroad" class="error-text small">{{ t('条件全是 *，会把环境里所有告警都静默掉；至少写一个具体的告警名或对象') }}</p>
      </div>

      <div class="block row-fields">
        <label class="field inline">
          <span>{{ t('开始') }}</span>
          <select v-model="form.startLater">
            <option :value="false">{{ t('现在') }}</option>
            <option :value="true">{{ t('指定时间') }}</option>
          </select>
        </label>
        <label v-if="form.startLater" class="field inline">
          <span>{{ t('开始时间（{tz}）', { tz: timezone }) }}</span>
          <input v-model="form.startsAt" type="datetime-local" />
        </label>
        <label class="field inline">
          <span>{{ t('持续') }}</span>
          <select v-model.number="form.duration">
            <option v-for="d in durations" :key="d.minutes" :value="d.minutes">{{ d.name }}</option>
          </select>
        </label>
      </div>
      <p v-if="endText" class="muted small end">{{ t('到 {time} 自动结束，也可以提前结束。结束后不会补调查。', { time: endText }) }}</p>

      <label class="field">
        <span>{{ t('原因（写进故障时间线和操作日志）') }}</span>
        <input v-model="form.reason" maxlength="500" :placeholder="t('例如：storefront 发布，预计 30 分钟')" />
      </label>
    </div>
    <template #footer>
      <span class="spacer"></span>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="!canSave" @click="save">{{ saving ? t('保存中…') : t('开始静默') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.silence-form { display: flex; flex-direction: column; gap: 4px; }
.intro { margin: 0 0 6px; display: flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.block { margin-top: 8px; }
.label { font-size: 13px; color: var(--color-text-muted); margin-bottom: 6px; }
.matcher { display: flex; align-items: center; gap: 6px; margin-bottom: 6px; }
.matcher select { width: 130px; flex: none; }
.matcher .label-name { width: 140px; flex: none; }
.matcher .value { flex: 1; min-width: 0; }
.eq { flex: none; }
.row-fields { display: flex; gap: 12px; flex-wrap: wrap; }
.field.inline { margin-top: 0; }
.end { margin: 6px 0 0; }
.spacer { flex: 1; }
</style>
