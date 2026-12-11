<!--
  资源管理 › 告警来源（卡片；通知收件人挪到“环境与项目”的环境卡片里）。
    - 一个来源一张卡片：名字、格式、是否自动调查、推送地址（一键复制完整地址）；
    - 编辑 / 删除走 ResourcePanel 的 JSON 编辑器。
-->
<script setup lang="ts">
import type { AlertSourceInfo } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import { groupingLabels, groupingText } from '../incidents/labels'

defineProps<{ sources: AlertSourceInfo[]; writable: boolean }>()
const emit = defineEmits<{ add: []; edit: [id: string]; remove: [id: string] }>()

const typeText: Record<string, string> = {
  alertmanager: 'Alertmanager',
  grafana: t('Grafana 告警'),
  generic: t('通用 JSON'),
}
const origin = window.location.origin

async function copy(text: string) {
  toast((await copyText(text)) ? t('已复制推送地址') : t('复制失败，请手动选择复制'))
}
</script>

<template>
  <div v-if="!sources.length" class="card empty-row">
    <span class="muted">{{ t('这个环境还没有告警来源，监控告警进不来。') }}</span>
    <button class="small" :disabled="!writable" @click="emit('add')"><Icon name="plus" :size="13" /> {{ t('新增告警来源') }}</button>
  </div>
  <div v-else class="res-grid">
    <div v-for="a in sources" :key="a.id" class="card res-card">
      <div class="res-head">
        <div class="res-title">
          <strong>{{ a.name }}</strong>
          <code class="muted">{{ a.id }}</code>
        </div>
        <button class="icon" :title="t('编辑')" :disabled="!writable" @click="emit('edit', a.id)"><Icon name="edit" /></button>
        <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="emit('remove', a.id)"><Icon name="trash" /></button>
      </div>
      <div class="res-tags">
        <span class="badge">{{ typeText[a.type] ?? a.type }}</span>
        <span class="badge" :class="{ ok: a.auto_investigate }">{{ a.auto_investigate ? t('自动调查') : t('只记录，不自动调查') }}</span>
        <span class="badge" :class="{ ok: a.grouping?.enabled }">{{ a.grouping?.enabled ? t('归并同一对象的告警') : t('不归并') }}</span>
      </div>
      <div v-if="a.description" class="muted small res-desc">{{ a.description }}</div>
      <dl class="res-fields">
        <template v-if="a.grouping">
          <dt>{{ t('归并') }}</dt>
          <dd :title="a.grouping.enabled ? t('看这些标签：{labels}', { labels: groupingLabels(a.grouping) }) : ''">{{ groupingText(a.grouping) }}</dd>
        </template>
        <dt>{{ t('推送地址') }}</dt>
        <dd class="url">
          <code class="small">POST {{ a.webhook_path }}</code>
          <button class="icon" :title="t('复制完整推送地址')" @click="copy(origin + a.webhook_path)"><Icon name="copy" :size="13" /></button>
        </dd>
      </dl>
    </div>
  </div>
</template>

<style scoped>
.url { display: flex; align-items: center; gap: 4px; min-width: 0; }
.url code { word-break: break-all; }
</style>
