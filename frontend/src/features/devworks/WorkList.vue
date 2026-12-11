<!--
  开发单列表：一张开发单一行，显示各阶段的进度（未开始 / 起草中 / 待审阅 / 已定稿 / 需要更新）和 token 用量。
  有阶段在起草时每 5 秒刷新，否则每 30 秒。新建开发单要运维以上角色。“组织约束”打开本环境和项目通用的约束。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { listDevWorks, type DevWorkDetail, type DevWorkListResponse, type DevWorkSummary } from '../../api/devworks'
import type { Scope } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { ago } from '../incidents/labels'
import { devHelp, stageBadge, workStatusClass, workStatusText } from './labels'
import ConstraintsDialog from './ConstraintsDialog.vue'
import DevTabs from './DevTabs.vue'
import WorkEditor from './WorkEditor.vue'

const props = defineProps<{ scope: Scope; timezone: string }>()
const emit = defineEmits<{ open: [id: number] }>()

const works = ref<DevWorkSummary[]>([])
const meta = ref<Omit<DevWorkListResponse, 'works'> | null>(null)
const loading = ref(false)
const error = ref('')
const showEditor = ref(false)
const showConstraints = ref(false)
let timer: number | undefined

const busy = computed(() => works.value.some((w) => w.stages.some((s) => s.status === 'drafting')))

async function refresh() {
  loading.value = true
  try {
    const res = await listDevWorks(props.scope)
    works.value = res.works
    meta.value = { focus_options: res.focus_options, default_stages: res.default_stages, limits: res.limits, layout: res.layout }
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
  window.clearTimeout(timer)
  timer = window.setTimeout(() => {
    if (!document.hidden) refresh()
  }, busy.value ? 5000 : 30000)
}

watch(() => props.scope, refresh, { immediate: true })
onBeforeUnmount(() => window.clearTimeout(timer))

function focusText(work: DevWorkSummary): string {
  const labels = new Map(meta.value?.focus_options.map((f) => [f.id, f.label]) ?? [])
  return work.focus.map((f) => tb(labels.get(f) ?? f)).join(' · ')
}

function onSaved(work: DevWorkDetail) {
  showEditor.value = false
  emit('open', work.id)
}
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('开发') }} <span class="badge" :title="t('试用中的功能，以后的版本可能会改')">Beta</span></h2>
        <DevTabs active="works" />
        <HelpTip :text="devHelp.page" :label="t('开发助手说明')" />
        <span class="spacer"></span>
        <button class="icon" :title="t('刷新')" :disabled="loading" @click="refresh"><Icon name="refresh" /></button>
        <button :title="t('网段规划、命名规范、安全基线等所有开发单都要遵守的要求')" @click="showConstraints = true"><Icon name="lock" /> {{ t('组织约束') }}</button>
        <button v-if="canOperate" class="primary" :disabled="!meta" @click="showEditor = true"><Icon name="plus" /> {{ t('新建开发单') }}</button>
      </div>
      <p class="lead-line">{{ t('Agent 按阶段起草设计文档和参数表，人审阅定稿；每个参数都标出处，找不到依据的写“待确认”。') }}</p>

      <p v-if="error" class="banner error">{{ error }}</p>

      <div class="card table-card">
        <table>
          <thead>
            <tr>
              <th>{{ t('开发单') }}</th><th>{{ t('阶段') }}</th><th>token</th><th>{{ t('更新') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="work in works" :key="work.id" class="clickable" @click="emit('open', work.id)">
              <td class="wide">
                <a href="#" class="title" @click.prevent>{{ work.name }}</a>
                <span class="badge status" :class="workStatusClass[work.status]">{{ workStatusText[work.status] ?? work.status }}</span>
                <div class="muted small">
                  #{{ work.id }}<template v-if="work.platform"> · {{ work.platform }}</template><template v-if="work.focus.length"> · {{ focusText(work) }}</template>
                </div>
              </td>
              <td>
                <div class="stages">
                  <span v-for="stage in work.stages" :key="stage.id" class="stage">
                    <span class="stage-name">{{ tb(stage.name) }}</span>
                    <span class="badge" :class="stageBadge(stage).cls">{{ stageBadge(stage).text }}</span>
                  </span>
                </div>
              </td>
              <td class="nowrap muted small">
                {{ work.tokens_used.toLocaleString() }}<template v-if="work.token_limit"> / {{ work.token_limit.toLocaleString() }}</template>
              </td>
              <td class="nowrap muted small" :title="formatTime(work.updated_at, timezone)">{{ ago(work.updated_at) }}<div>{{ work.updated_by }}</div></td>
            </tr>
          </tbody>
        </table>
        <p v-if="!works.length && !loading" class="empty-state muted">
          {{ t('还没有开发单。例如“三台虚拟机上搭 K8s 集群和数据库”：写清需求、挑几篇以前的设计书当范本，Agent 先起草概要设计。') }}
        </p>
      </div>
    </div>
    <ConstraintsDialog v-if="showConstraints" :scope="scope" :timezone="timezone" @close="showConstraints = false" />
    <WorkEditor
      v-if="showEditor && meta"
      :scope="scope"
      :meta="meta"
      :work="null"
      @close="showEditor = false"
      @saved="onSaved"
    />
  </div>
</template>

<style scoped>
.head { margin-bottom: 4px; gap: 10px; }
tr.clickable { cursor: pointer; }
tr.clickable:hover td { background: var(--color-surface-2); }
.title { font-weight: 500; }
.status { margin-left: 6px; vertical-align: 1px; }
.stages { display: flex; flex-wrap: wrap; gap: 4px 12px; }
.stage { display: inline-flex; align-items: center; gap: 4px; font-size: 12.5px; white-space: nowrap; }
.stage-name { color: var(--color-text-muted); }
.empty-state { padding: 28px 16px; text-align: center; margin: 0; }
</style>
