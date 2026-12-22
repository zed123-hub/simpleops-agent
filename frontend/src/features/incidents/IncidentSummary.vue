<!--
  故障概要卡片：告警、对象、来源、首次 / 最近发生、告警状态、通知、告警链接，下面是告警说明和全部标签。
  详情页正文和顶部窄栏展开的面板共用；compact 时（面板里）说明最多显示三行、不列标签。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Incident } from '../../api/types'
import { openLink } from '../../shared/browser'
import { t } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import Icon from '../../shared/ui/Icon.vue'
import { alertStatusText, duration, isInvestigating } from './labels'

const props = defineProps<{ incident: Incident; timezone: string; compact?: boolean }>()

/** 告警标签按名字排好，折叠在“全部标签”里 */
const labelEntries = computed(() => Object.entries(props.incident.labels ?? {}).sort(([a], [b]) => a.localeCompare(b)))

/** 还没有发送记录时写什么：看这条故障会不会有调查结论 */
const notifyText = computed(() => {
  if (props.incident.silence_id && props.incident.investigation === 'skipped') return t('维护静默期间建的，没有发送')
  if (props.incident.investigation === 'skipped') return t('没有自动调查，没有调查结论要发')
  if (isInvestigating(props.incident)) return t('调查结束后发送')
  return t('没有调查结论的发送记录，原因见时间线')
})
</script>

<template>
  <section class="card summary" :class="{ compact }">
    <dl>
      <div><dt>{{ t('告警') }}</dt><dd><code>{{ incident.alert_name }}</code></dd></div>
      <div><dt>{{ t('对象') }}</dt><dd class="mono">{{ incident.target || '—' }}</dd></div>
      <div><dt>{{ t('来源') }}</dt><dd>{{ t('{source_id}（{source_type}）', { source_id: incident.source_id, source_type: incident.source_type }) }}</dd></div>
      <div><dt>{{ t('首次发生') }}</dt><dd>{{ formatTime(incident.first_seen_at, timezone) }}</dd></div>
      <div><dt>{{ t('最近一次') }}</dt><dd>{{ t('{v}（共 {fired_count} 次）', { v: formatTime(incident.last_seen_at, timezone), fired_count: incident.fired_count }) }}</dd></div>
      <div>
        <dt>{{ t('告警状态') }}</dt>
        <dd>
          {{ alertStatusText[incident.alert_status] }}
          <span v-if="incident.alert_resolved_at" class="muted">
            {{ t('（{v} 恢复，持续 {v2}）', { v: formatTime(incident.alert_resolved_at, timezone), v2: duration(incident.first_seen_at, incident.alert_resolved_at) }) }}
          </span>
        </dd>
      </div>
      <div>
        <dt>{{ t('通知') }}</dt>
        <dd>
          <span v-if="incident.notified_at">{{ t('已发调查结论（{v}，发到哪里见时间线）', { v: formatTime(incident.notified_at, timezone) }) }}</span>
          <span v-else-if="incident.notify_error" class="error-text">{{ incident.notify_error }}</span>
          <span v-else class="muted">{{ notifyText }}</span>
        </dd>
      </div>
      <div v-if="incident.alert_url">
        <dt>{{ t('告警链接') }}</dt>
        <dd><a href="#" @click.prevent="openLink(incident.alert_url!)">{{ t('在监控系统里查看') }} <Icon name="external" :size="12" /></a></dd>
      </div>
    </dl>
    <p v-if="incident.description" class="description">{{ incident.description }}</p>
    <details v-if="!compact && labelEntries.length" class="labels">
      <summary class="muted small">{{ t('全部标签（{n}）', { n: labelEntries.length }) }}</summary>
      <span v-for="[k, v] in labelEntries" :key="k" class="label"><b>{{ k }}</b>={{ v }}</span>
    </details>
  </section>
</template>

<style scoped>
.summary { padding: 12px 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dt:lang(en) { width: 84px; } /* “Notifications” 比 64px 宽，会压到后面的字 */
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; }
.mono { font-family: var(--font-mono); font-size: 12.5px; }
.description { margin: 12px 0 0; padding-top: 10px; border-top: 1px solid var(--color-border); white-space: pre-wrap; line-height: 1.6; }
.compact { border: none; box-shadow: none; background: transparent; padding: 0; }
.compact .description { display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
.labels { margin-top: 10px; }
.labels summary { cursor: pointer; }
.label { display: inline-block; margin: 6px 6px 0 0; padding: 1px 6px; border-radius: 4px; background: var(--color-code-bg); font-family: var(--font-mono); font-size: 12px; }
.label b { font-weight: 500; }
</style>
