<!-- 故障的四个状态标签：级别、未解决/已解决、告警正在发生/已恢复、调查状态。详情页标题下和顶部窄栏共用。 -->
<script setup lang="ts">
import type { Incident } from '../../api/types'
import { t } from '../../shared/i18n'
import { alertStatusText, investigationClass, investigationText, severityClass, severityText } from './labels'

defineProps<{ incident: Incident }>()
</script>

<template>
  <span class="badge" :class="severityClass[incident.severity]">{{ severityText[incident.severity] ?? incident.severity }}</span>
  <span class="badge" :class="incident.status === 'open' ? 'error' : 'ok'">{{ incident.status === 'open' ? t('未解决') : t('已解决') }}</span>
  <span class="badge" :class="incident.alert_status === 'firing' ? 'error' : 'ok'">{{ t('告警{status}', { status: alertStatusText[incident.alert_status] }) }}</span>
  <span class="badge" :class="investigationClass[incident.investigation]">{{ investigationText[incident.investigation] }}</span>
</template>
