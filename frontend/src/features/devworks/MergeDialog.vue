<!--
  把开发单的全部定稿合并进开发资料：先看预览（每个阶段合并到哪一篇、新建还是出新版本），
  起草后被人改过、或者要新建的标题已经有了的，要勾选确认才能合并。合并后给出建议的 Git 提交说明，可以直接导出开发资料。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ApiError } from '../../api/http'
import { exportDevDocs, getDevMergePlan, mergeDevWork, type DevMergePlan, type DevMergeResult, type DevWorkDetail } from '../../api/devworks'
import type { Scope } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { openKnowledgeDocument } from '../../shared/knowledgeLink'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { devHelp } from './labels'

const props = defineProps<{ work: DevWorkDetail; scope: Scope }>()
const emit = defineEmits<{ close: []; merged: [] }>()

const plan = ref<DevMergePlan | null>(null)
const error = ref('')
const confirmed = ref(false)
const merging = ref(false)
const result = ref<DevMergeResult | null>(null)

const libraryText = computed(() =>
  plan.value?.environment
    ? t('{env}的环境库', { env: plan.value.environment === props.scope.environment ? props.scope.environment_name || plan.value.environment : plan.value.environment })
    : t('项目通用库'),
)
const canMerge = computed(() => !!plan.value && !plan.value.blocked && (!plan.value.conflicts || confirmed.value))

async function load() {
  try {
    plan.value = await getDevMergePlan(props.work.id)
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
}
onMounted(load)

async function merge() {
  if (merging.value || !canMerge.value) return
  merging.value = true
  try {
    result.value = await mergeDevWork(props.work.id, confirmed.value)
    toast(t('已合并进开发资料'))
  } catch (e) {
    // 预览之后又有人改了文档：换成最新的预览，让人重新确认
    if (e instanceof ApiError && e.status === 409 && e.data.plan) {
      plan.value = e.data.plan as DevMergePlan
      confirmed.value = false
    }
    toast((e as Error).message)
  } finally {
    merging.value = false
  }
}

async function copyMessage() {
  if (!result.value) return
  try {
    await navigator.clipboard.writeText(result.value.commit_message)
    toast(t('已复制'))
  } catch {
    toast(t('复制失败，请手动选中复制'))
  }
}

async function exportZip() {
  const env = plan.value?.environment
  try {
    await exportDevDocs({ ...props.scope, environment: props.work.environment }, `dev-docs-${props.work.project_id}${env ? `-${env}` : ''}.zip`)
  } catch (e) {
    toast((e as Error).message)
  }
}
</script>

<template>
  <Modal :title="t('合并进开发资料')" width="640px" @close="result ? emit('merged') : emit('close')">
    <p v-if="error" class="banner error">{{ error }}</p>
    <template v-if="!result && plan">
      <p class="lead-line">
        {{ t('每个阶段的定稿成为下面这篇开发资料的新版本（{lib}）。', { lib: libraryText }) }}
        <HelpTip :text="devHelp.merge" />
      </p>
      <p v-if="plan.blocked" class="banner error">{{ tb(plan.blocked) }}</p>
      <ul class="targets">
        <li v-for="target in plan.targets" :key="target.stage_id" :class="{ conflict: target.conflict }">
          <div class="target-line">
            <span class="seq">{{ target.seq }}</span>
            <span class="muted small">{{ tb(target.stage) }} →</span>
            <strong class="path">{{ target.path }}</strong>
            <span class="badge" :class="target.document_id ? '' : 'ok'">
              {{ target.document_id ? t('第 {v} 版 → 新版本', { v: target.current_version }) : t('新建') }}
            </span>
          </div>
          <div v-if="target.conflict" class="error-text small">{{ tb(target.conflict) }}</div>
          <div v-if="target.note" class="muted small">{{ tb(target.note) }}</div>
        </li>
      </ul>
      <label v-if="plan.conflicts && !plan.blocked" class="check-inline confirm">
        <input v-model="confirmed" type="checkbox" />
        {{ t('我看过了，仍然合并这 {n} 篇（被覆盖的那一版留在知识库的版本历史里，可以恢复）', { n: plan.conflicts }) }}
      </label>
    </template>
    <template v-else-if="result">
      <p>{{ t('已合并 {n} 篇：', { n: result.documents.length }) }}</p>
      <ul class="docs">
        <li v-for="d in result.documents" :key="d.stage_id">
          <a href="#" @click.prevent="openKnowledgeDocument(d.document_id)">{{ d.path }}</a>
          <span class="muted small">{{ d.created ? t('新建') : d.unchanged ? t('内容没变，没有新版本') : t('第 {v} 版', { v: d.version }) }}</span>
        </li>
      </ul>
      <div class="field">
        <span class="label-line">{{ t('Git 提交说明（建议）') }}</span>
        <pre class="commit">{{ result.commit_message }}</pre>
        <div class="row">
          <button class="small" @click="copyMessage"><Icon name="copy" :size="14" /> {{ t('复制') }}</button>
          <button class="small" @click="exportZip"><Icon name="download" :size="14" /> {{ t('导出开发资料给 Git') }}</button>
        </div>
      </div>
    </template>

    <template #footer>
      <template v-if="!result">
        <button @click="emit('close')">{{ t('取消') }}</button>
        <button class="primary" :disabled="merging || !canMerge" @click="merge">{{ merging ? t('合并中…') : t('合并') }}</button>
      </template>
      <button v-else class="primary" @click="emit('merged')">{{ t('完成') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.targets { list-style: none; margin: 0; padding: 0; border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
.targets li { padding: 8px 12px; border-bottom: 1px solid var(--color-border); display: flex; flex-direction: column; gap: 3px; }
.targets li:last-child { border-bottom: none; }
.targets li.conflict { background: var(--color-surface-2); }
.target-line { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.seq { width: 20px; height: 20px; border-radius: 50%; background: var(--color-surface-2); border: 1px solid var(--color-border); display: inline-flex; align-items: center; justify-content: center; font-size: 12px; flex: none; }
.path { font-weight: 500; overflow-wrap: anywhere; }
.check-inline { display: flex; align-items: flex-start; gap: 6px; color: var(--color-text); font-size: 13.5px; }
.check-inline input { width: auto; margin-top: 3px; }
.confirm { margin-top: 12px; }
.docs { margin: 0 0 12px; padding-left: 18px; line-height: 1.9; }
.docs li span { margin-left: 8px; }
.commit { white-space: pre-wrap; font-size: 12.5px; background: var(--color-surface-2); border: 1px solid var(--color-border); border-radius: var(--radius-sm); padding: 8px 10px; margin: 4px 0 6px; max-height: 220px; overflow: auto; }
</style>
