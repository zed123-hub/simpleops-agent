<!--
  资源管理 › 告警来源（通知收件人挪到“项目和环境”的环境卡片里）。
    - 卡片：一个来源一张，名字、格式、是否自动调查、归并、推送地址（一键复制完整地址）；
    - 列表：一行一个，同样的内容压成几列；
    - 传进来的是当前这一页要显示的来源（搜索、分页、没有来源时的提示都在 ResourcePanel）；
    - 编辑 / 删除走 ResourcePanel 的 JSON 编辑器。
-->
<script setup lang="ts">
import type { AlertSourceInfo } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import { groupingLabels, groupingText } from '../incidents/labels'
import type { ViewMode } from './useListView'

defineProps<{ sources: AlertSourceInfo[]; writable: boolean; view: ViewMode }>()
const emit = defineEmits<{ edit: [id: string]; remove: [id: string] }>()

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
  <div v-if="view === 'list'" class="card table-card">
    <table class="res-table">
      <thead>
        <tr>
          <th>{{ t('名称') }}</th>
          <th>{{ t('格式') }}</th>
          <th>{{ t('自动调查') }}</th>
          <th>{{ t('归并') }}</th>
          <th>{{ t('推送地址') }}</th>
          <th class="ops"></th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="a in sources" :key="a.id">
          <td class="name-cell" :title="a.description || undefined"><strong>{{ a.name }}</strong> <code class="muted">{{ a.id }}</code></td>
          <td class="nowrap">{{ typeText[a.type] ?? a.type }}</td>
          <td class="nowrap"><span class="badge" :class="{ ok: a.auto_investigate }">{{ a.auto_investigate ? t('自动调查') : t('只记录') }}</span></td>
          <td :title="a.grouping?.enabled ? t('看这些标签：{labels}', { labels: groupingLabels(a.grouping) }) : ''">{{ a.grouping ? groupingText(a.grouping) : t('不归并') }}</td>
          <td>
            <span class="push">
              <code class="small">{{ a.webhook_path }}</code>
              <button class="icon" :title="t('复制完整推送地址')" @click="copy(origin + a.webhook_path)"><Icon name="copy" :size="13" /></button>
            </span>
          </td>
          <td class="ops">
            <button class="icon" :title="t('编辑')" :disabled="!writable" @click="emit('edit', a.id)"><Icon name="edit" /></button>
            <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="emit('remove', a.id)"><Icon name="trash" /></button>
          </td>
        </tr>
      </tbody>
    </table>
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
.push { display: flex; align-items: center; gap: 4px; }
.push code { overflow-wrap: anywhere; }
</style>
