<!--
  故障列表（排版参考 CloudWatch 的 Log groups）：一条故障一行，点标题进入这条故障的调查对话。
    进行中：还没有人确认原因的故障，最近有动静的在前，每 15 秒自动刷新；
    历史记录：已经填了原因、点过“解决”的故障，最近解决的在前，可以按原因搜索。
    分页：一页 100 条，左上角写的是一共有几条；
    合并：进行中列表里勾选两条以上（同一页里），点“合并”，选一条保留（运维以上角色）。
    维护静默：右上角“维护静默”查看、新建、提前结束；静默期间建的故障标“静默”。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { listIncidents } from '../../api/endpoints'
import type { Incident, IncidentStatus, Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { canOperate } from '../../shared/me'
import MergeDialog from './MergeDialog.vue'
import SilencesDialog from './SilencesDialog.vue'
import { formatTime } from '../../shared/markdown'
import Icon from '../../shared/ui/Icon.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import ListPager from '../resources/ListPager.vue'
import { incidentHelp } from './help'
import {
  ago,
  alertStatusText,
  duration,
  investigationClass,
  investigationText,
  severityClass,
  severityText,
} from './labels'

const props = defineProps<{ scope: Scope; timezone: string; status: IncidentStatus }>()
const emit = defineEmits<{ open: [id: number]; 'update:status': [value: IncidentStatus]; showSources: [] }>()

const PAGE_SIZE = 100
const incidents = ref<Incident[]>([])
/** 符合条件的一共有几条（incidents 只是当前这一页） */
const total = ref(0)
const page = ref(1)
const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const query = ref('')
const loading = ref(false)
const error = ref('')
let timer: number | undefined
let searchTimer: number | undefined

const isHistory = computed(() => props.status === 'resolved')

// 勾选要合并的故障（只在“进行中”、有运维权限时显示勾选框）
const selected = ref<number[]>([])
const showMerge = ref(false)
const showSilences = ref(false)
const selectable = computed(() => !isHistory.value && canOperate.value)
const selectedIncidents = computed(() => incidents.value.filter((i) => selected.value.includes(i.id)))
function toggle(id: number) {
  selected.value = selected.value.includes(id) ? selected.value.filter((x) => x !== id) : [...selected.value, id]
}
function onMerged(target: Incident) {
  showMerge.value = false
  selected.value = []
  refresh()
  emit('open', target.id)
}

async function refresh() {
  loading.value = true
  try {
    const res = await listIncidents(props.scope, props.status, query.value, page.value, PAGE_SIZE)
    incidents.value = res.incidents
    total.value = res.total
    // 后面的页解决完、没有了：回到现在的最后一页
    if (page.value > pageCount.value) page.value = pageCount.value
    // 已经不在列表里的（解决了、被合并了）不再勾着
    selected.value = selected.value.filter((id) => incidents.value.some((i) => i.id === id))
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}

/** 回到第一页重新载入（已经在第一页就直接刷新） */
function toFirstPage() {
  if (page.value === 1) refresh()
  else page.value = 1
}

// 切换项目环境或“进行中 / 历史记录”时重新载入。
watch(
  () => [props.scope, props.status],
  () => {
    selected.value = []
    toFirstPage()
  },
  { immediate: true },
)
watch(page, refresh)

// 搜索框停止输入 300 毫秒后再查，避免每敲一个字发一次请求。
watch(query, () => {
  window.clearTimeout(searchTimer)
  searchTimer = window.setTimeout(toFirstPage, 300)
})

// “进行中”列表自动刷新，新告警进来、调查完成都能看到。
onMounted(() => {
  timer = window.setInterval(() => {
    if (!isHistory.value && !document.hidden) refresh()
  }, 15000)
})
onBeforeUnmount(() => {
  window.clearInterval(timer)
  window.clearTimeout(searchTimer)
})

defineExpose({ refresh })
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('故障') }}</h2>
        <HelpTip :text="incidentHelp.page" :label="t('故障说明')" />
        <span class="spacer"></span>
        <button class="plain" :title="t('维护、发布期间不调查、不通知的告警')" @click="showSilences = true"><Icon name="stop" /> {{ t('维护静默') }}</button>
        <button class="plain" :title="t('怎么把监控系统的告警接进来')" @click="emit('showSources')"><Icon name="globe" /> {{ t('告警接入') }}</button>
      </div>

      <div class="card">
        <div class="toolbar">
          <div class="tabs" role="tablist">
            <button role="tab" :class="{ active: !isHistory }" @click="emit('update:status', 'open')">{{ t('进行中') }}</button>
            <button role="tab" :class="{ active: isHistory }" @click="emit('update:status', 'resolved')">{{ t('历史记录') }}</button>
          </div>
          <span class="count muted small">{{ t('{n} 条', { n: total }) }}</span>
          <button v-if="selectable && selected.length >= 2" class="small" :title="t('把勾选的故障合并成一条')" @click="showMerge = true">
            <Icon name="merge" :size="13" /> {{ t('合并 {n} 条', { n: selected.length }) }}
          </button>
          <span v-else-if="selectable && selected.length === 1" class="muted small">{{ t('再勾一条就能合并') }}</span>
          <span class="spacer"></span>
          <input
            v-model="query"
            class="search"
            type="search"
            :placeholder="isHistory ? t('按标题、告警名、对象或原因搜索') : t('按标题、告警名或对象搜索')"
          />
          <button class="icon" :title="t('刷新')" :disabled="loading" @click="refresh"><Icon name="refresh" /></button>
        </div>

        <p v-if="error" class="banner error inner">{{ error }}</p>

        <div class="table-card">
          <table>
            <thead>
              <tr v-if="!isHistory">
                <th v-if="selectable" class="check"></th>
                <th>{{ t('故障') }}</th><th>{{ t('级别') }}</th><th>{{ t('对象') }}</th><th>{{ t('告警') }}</th><th>{{ t('调查') }}</th><th>{{ t('次数') }}</th><th>{{ t('最近发生') }}</th>
              </tr>
              <tr v-else>
                <th>{{ t('故障') }}</th><th>{{ t('级别') }}</th><th>{{ t('对象') }}</th><th>{{ t('原因') }}</th><th>{{ t('持续') }}</th><th>{{ t('解决时间') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="inc in incidents" :key="inc.id" class="clickable" :class="{ picked: selected.includes(inc.id) }" @click="emit('open', inc.id)">
                <td v-if="selectable" class="check" @click.stop="toggle(inc.id)">
                  <input type="checkbox" :checked="selected.includes(inc.id)" :aria-label="t('勾选故障 #{id}', { id: inc.id })" @click.stop="toggle(inc.id)" />
                </td>
                <td class="wide">
                  <a href="#" class="title" @click.prevent>{{ inc.title }}</a>
                  <span v-if="inc.alert_count > 1" class="badge more" :title="t('同一对象的告警归到了这条故障下')">{{ t('{n} 条告警', { n: inc.alert_count }) }}</span>
                  <span v-if="inc.silence_id" class="badge more" :title="t('维护静默期间建的：不调查、不通知')">{{ t('静默') }}</span>
                  <div class="muted small">#{{ inc.id }} · {{ inc.alert_name }}<template v-if="inc.merged_into"> · {{ t('已合并到 #{id}', { id: inc.merged_into }) }}</template></div>
                </td>
                <td><span class="badge" :class="severityClass[inc.severity]">{{ severityText[inc.severity] ?? inc.severity }}</span></td>
                <td class="target muted">{{ inc.target || '—' }}</td>
                <template v-if="!isHistory">
                  <td class="nowrap">
                    <span class="dot" :class="inc.alert_status"></span>{{ alertStatusText[inc.alert_status] ?? inc.alert_status }}
                  </td>
                  <td><span class="badge" :class="investigationClass[inc.investigation]">{{ investigationText[inc.investigation] }}</span></td>
                  <td>{{ inc.fired_count }}</td>
                  <td class="nowrap" :title="formatTime(inc.last_seen_at, timezone)">{{ ago(inc.last_seen_at) }}</td>
                </template>
                <template v-else>
                  <td class="cause">{{ inc.root_cause }}</td>
                  <td class="nowrap muted">{{ duration(inc.first_seen_at, inc.resolved_at) }}</td>
                  <td class="nowrap muted">{{ formatTime(inc.resolved_at, timezone) }}</td>
                </template>
              </tr>
            </tbody>
          </table>
          <p v-if="!incidents.length && !loading" class="empty-state muted">
            <template v-if="query">{{ t('没有找到匹配的故障。') }}</template>
            <template v-else-if="isHistory">{{ t('还没有解决过的故障。') }}</template>
            <template v-else>{{ t('现在没有未解决的故障。告警接入后，新告警会出现在这里。') }}</template>
          </p>
        </div>
      </div>
      <ListPager :page="page" :page-count="pageCount" :matched="total" :page-size="PAGE_SIZE" @update:page="(p) => (page = p)" />
    </div>
    <MergeDialog v-if="showMerge" :incidents="selectedIncidents" @close="showMerge = false" @merged="onMerged" />
    <SilencesDialog v-if="showSilences" :scope="scope" :timezone="timezone" @close="showSilences = false" />
  </div>
</template>

<style scoped>
.head { margin-bottom: 4px; }
.toolbar { display: flex; align-items: center; gap: 10px; padding: 10px 12px; border-bottom: 1px solid var(--color-border); flex-wrap: wrap; }
.tabs { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; }
.tabs button { border: none; border-radius: 0; padding: 5px 14px; background: transparent; color: var(--color-text-muted); }
.tabs button + button { border-left: 1px solid var(--color-border); }
.tabs button.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
.search { width: 260px; max-width: 100%; }
.inner { margin: 10px 12px 0; }
tr.clickable { cursor: pointer; }
tr.clickable:hover td { background: var(--color-surface-2); }
.title { font-weight: 500; }
.more { margin-left: 6px; font-size: 11.5px; }
th.check, td.check { display: table-cell; width: 28px; padding-right: 0; }
td.check input { margin: 0; cursor: pointer; }
tr.picked td { background: var(--color-accent-soft); }
.target { max-width: 240px; overflow-wrap: anywhere; font-family: var(--font-mono); font-size: 12.5px; }
.cause { max-width: 360px; overflow: hidden; text-overflow: ellipsis; display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; }
.dot { display: inline-block; width: 7px; height: 7px; border-radius: 50%; margin-right: 6px; vertical-align: 1px; background: var(--color-text-muted); }
.dot.firing { background: var(--color-error); }
.dot.resolved { background: var(--color-ok); }
.empty-state { padding: 28px 16px; text-align: center; margin: 0; }
</style>
