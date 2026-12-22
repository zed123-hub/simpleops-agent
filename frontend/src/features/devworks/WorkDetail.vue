<!--
  一张开发单：需求和范围、token 用量、各阶段（状态、当前版本、待确认参数和检查问题），
  每个阶段合并到哪一篇开发资料，修改 / 删除开发单、全部定稿后合并进开发资料。点阶段进入审阅页。有阶段在起草时每 4 秒刷新。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  deleteDevWork,
  getDevWork,
  listDevWorks,
  type DevWorkDetail,
  type DevWorkListResponse,
} from '../../api/devworks'
import type { Scope } from '../../api/types'
import { splitError } from '../../shared/errors'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import { scopeNav } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import EnvTag from '../../shared/ui/EnvTag.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { devHelp, stageKindText, stageStatusClass, stageStatusText, workStatusClass, workStatusText } from './labels'
import ConstraintsDialog from './ConstraintsDialog.vue'
import MergeDialog from './MergeDialog.vue'
import WorkEditor from './WorkEditor.vue'

const props = defineProps<{ id: number; scope: Scope; timezone: string }>()
const emit = defineEmits<{ back: []; openStage: [stageId: number] }>()

const work = ref<DevWorkDetail | null>(null)
const meta = ref<Omit<DevWorkListResponse, 'works'> | null>(null)
const error = ref('')
const showEditor = ref(false)
const showMerge = ref(false)
const showConstraints = ref(false)
let timer: number | undefined

const drafting = computed(() => !!work.value?.stages.some((s) => s.status === 'drafting'))
const allFinal = computed(() => !!work.value?.stages.length && work.value.stages.every((s) => s.status === 'final' && !s.stale))
const focusLabels = computed(() => new Map(meta.value?.focus_options.map((f) => [f.id, tb(f.label)]) ?? []))
const tokenRatio = computed(() => (work.value?.token_limit ? Math.min(1, work.value.tokens_used / work.value.token_limit) : 0))

async function refresh() {
  try {
    const [w, m] = await Promise.all([getDevWork(props.id), meta.value ? Promise.resolve(null) : listDevWorks(props.scope)])
    if (!work.value) scopeNav.follow(w)
    work.value = w
    if (m) meta.value = { focus_options: m.focus_options, default_stages: m.default_stages, limits: m.limits, layout: m.layout }
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
  window.clearTimeout(timer)
  if (drafting.value) timer = window.setTimeout(refresh, 4000)
}

watch(() => props.id, refresh, { immediate: true })
onBeforeUnmount(() => window.clearTimeout(timer))

async function remove() {
  if (!work.value) return
  const msg = work.value.published_at
    ? t('删除开发单“{name}”？各阶段的版本和起草对话一起删除；已经合并进开发资料的文档保留。', { name: work.value.name })
    : t('删除开发单“{name}”？各阶段的版本和起草对话一起删除，不能恢复。', { name: work.value.name })
  if (!window.confirm(msg)) return
  try {
    await deleteDevWork(work.value.id)
    toast(t('已删除'))
    emit('back')
  } catch (e) {
    toast((e as Error).message)
  }
}

function onSaved(w: DevWorkDetail) {
  showEditor.value = false
  work.value = w
}
function onMerged() {
  showMerge.value = false
  refresh()
}
function closeConstraints() {
  showConstraints.value = false
  refresh() // 约束改了，各阶段的错误和提醒个数按新约束重算
}
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <nav class="crumb sticky">
        <button class="plain small" @click="emit('back')"><Icon name="arrow-left" :size="14" /> {{ t('开发单列表') }}</button>
      </nav>
      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="work">
        <header class="head">
          <h2>{{ work.name }}</h2>
          <EnvTag :env="work.environment" />
          <span class="badge" :class="workStatusClass[work.status]">{{ workStatusText[work.status] ?? work.status }}</span>
          <span class="spacer"></span>
          <button :title="t('网段规划、命名规范、安全基线等所有开发单都要遵守的要求')" @click="showConstraints = true"><Icon name="lock" /> {{ t('组织约束') }}</button>
          <template v-if="canOperate">
            <button :disabled="!meta" @click="showEditor = true"><Icon name="edit" /> {{ t('修改') }}</button>
            <button class="primary" :disabled="!allFinal" :title="allFinal ? '' : t('全部阶段定稿后才能合并')" @click="showMerge = true">
              <Icon name="merge" /> {{ work.published_at ? t('重新合并') : t('合并进开发资料') }}
            </button>
            <button class="icon danger" :title="t('删除开发单')" @click="remove"><Icon name="trash" /></button>
          </template>
        </header>

        <section class="card info">
          <dl>
            <div v-if="work.platform"><dt>{{ t('目标平台') }}</dt><dd>{{ work.platform }}</dd></div>
            <div v-if="work.focus.length"><dt>{{ t('技术范围') }}</dt><dd>{{ work.focus.map((f) => focusLabels.get(f) ?? f).join(' · ') }}</dd></div>
            <div><dt>{{ t('负责人') }}</dt><dd>{{ work.owner }}</dd></div>
            <div>
              <dt>token</dt>
              <dd>
                {{ work.tokens_used.toLocaleString() }}
                <template v-if="work.token_limit"> / {{ work.token_limit.toLocaleString() }}
                  <span class="meter"><span :style="{ width: `${tokenRatio * 100}%` }" :class="{ high: tokenRatio > 0.85 }"></span></span>
                </template>
                <span v-else class="muted">{{ t('（不限）') }}</span>
              </dd>
            </div>
            <div v-if="work.published_at">
              <dt>{{ t('合并') }}</dt>
              <dd>{{ formatTime(work.published_at, timezone) }} · {{ work.kb_environment ? t('环境库') : t('通用库') }}</dd>
            </div>
          </dl>
          <details class="req" open>
            <summary class="muted small">{{ t('需求说明') }}</summary>
            <pre>{{ work.requirement }}</pre>
          </details>
        </section>

        <h3>{{ t('阶段') }} <HelpTip :text="devHelp.page" /></h3>
        <div class="stages">
          <button v-for="stage in work.stages" :key="stage.id" class="card stage" @click="emit('openStage', stage.id)">
            <div class="stage-head">
              <span class="seq">{{ stage.seq }}</span>
              <strong>{{ tb(stage.name) }}</strong>
              <span class="muted small">{{ stageKindText[stage.kind] }}</span>
              <span class="spacer"></span>
              <span v-if="stage.stale" class="badge error">{{ t('需要更新') }}</span>
              <span class="badge" :class="stageStatusClass[stage.status]">{{ stageStatusText[stage.status] ?? stage.status }}</span>
            </div>
            <div class="stage-meta muted small">
              <span v-if="stage.current_version">{{ t('第 {v} 版', { v: stage.current_version }) }}</span>
              <span v-else>{{ t('还没有版本') }}</span>
              <span v-if="stage.status === 'final' && stage.finalized_by">· {{ t('{by} 定稿', { by: stage.finalized_by }) }}</span>
              <span v-if="stage.template_doc_ids.length">· {{ t('范本 {n} 篇', { n: stage.template_doc_ids.length }) }}</span>
              <span v-if="stage.pending" class="warn-text">· {{ t('待确认 {n} 项', { n: stage.pending }) }}</span>
              <span v-if="stage.errors" class="error-text">· {{ t('错误 {n} 项', { n: stage.errors }) }}</span>
              <span v-if="stage.warnings">· {{ t('提醒 {n} 项', { n: stage.warnings }) }}</span>
            </div>
            <div class="stage-meta muted small target">
              <Icon name="folder" :size="13" />
              <span v-if="stage.target_path">{{ stage.target_path }}</span>
              <span v-else-if="stage.kb_document_id">{{ t('知识库文档 #{id}', { id: stage.kb_document_id }) }}</span>
              <span v-else-if="stage.category">{{ t('（类别已经删掉了，请在“修改”里重新选）') }}</span>
              <span v-if="stage.target_doc_id && stage.target_base_version">· {{ t('在第 {v} 版上改', { v: stage.target_base_version }) }}</span>
              <span v-else-if="stage.target_doc_id">· {{ t('已有文档') }}</span>
              <span v-else-if="stage.category">· {{ t('新建一篇') }}</span>
            </div>
            <div v-if="stage.status === 'drafting'" class="stage-note running-text small"><span class="spinner"></span>{{ stage.gen_mode === 'revise' ? t('Agent 正在按意见修改……') : t('Agent 正在起草……') }}</div>
            <div v-else-if="stage.last_error" class="stage-note error-text small">{{ splitError(stage.last_error).reason }}</div>
            <div v-else-if="!stage.can_draft && stage.status === 'pending' && stage.block_reason" class="stage-note muted small">{{ tb(stage.block_reason) }}</div>
          </button>
          <div class="card stage future">
            <div class="stage-head">
              <span class="seq">{{ work.stages.length + 1 }}</span>
              <strong>{{ t('自动化代码') }}</strong>
              <span class="spacer"></span>
              <span class="badge">{{ t('下一版') }}</span>
            </div>
            <div class="stage-meta muted small">{{ t('按定稿的设计和参数表生成 Terraform / Ansible / K8s 清单，经过校验和安全规则检查；只生成、不执行。') }}</div>
          </div>
        </div>
      </template>
    </div>
    <WorkEditor v-if="showEditor && work && meta" :scope="scope" :meta="meta" :work="work" @close="showEditor = false" @saved="onSaved" />
    <ConstraintsDialog v-if="showConstraints" :scope="scope" :timezone="timezone" @close="closeConstraints" />
    <MergeDialog v-if="showMerge && work" :work="work" :scope="scope" @close="showMerge = false" @merged="onMerged" />
  </div>
</template>

<style scoped>
.crumb { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; }
.crumb button { padding: 3px 8px; }
.head { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 14px; }
.head h2 { margin: 0; line-height: 1.4; }
.info { padding: 12px 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.meter { display: inline-block; width: 90px; height: 6px; border-radius: 3px; background: var(--color-surface-2); overflow: hidden; }
.meter span { display: block; height: 100%; background: var(--color-accent); }
.meter span.high { background: var(--color-error); }
.req { margin-top: 10px; }
.req summary { cursor: pointer; }
.req pre { white-space: pre-wrap; overflow-wrap: anywhere; font-family: inherit; font-size: 13.5px; line-height: 1.7; margin: 6px 0 0; max-height: 260px; overflow: auto; }
.stages { display: flex; flex-direction: column; gap: 8px; }
.stage { display: block; width: 100%; text-align: left; padding: 10px 14px; cursor: pointer; font: inherit; color: inherit; }
.stage:hover:not(:disabled) { background: var(--color-surface-2); }
.stage.future { opacity: 0.65; cursor: default; }
.stage-head { display: flex; align-items: center; gap: 8px; }
.seq { width: 22px; height: 22px; border-radius: 50%; background: var(--color-surface-2); border: 1px solid var(--color-border); display: inline-flex; align-items: center; justify-content: center; font-size: 12px; flex: none; }
.stage-meta { margin: 4px 0 0 30px; display: flex; gap: 6px; flex-wrap: wrap; }
.stage-note { margin: 4px 0 0 30px; display: flex; align-items: center; gap: 6px; }
.stage-meta.target { align-items: center; }
.warn-text { color: var(--color-empty); }
.running-text { color: var(--color-accent); }
.spinner { width: 12px; height: 12px; border-radius: 50%; border: 2px solid var(--color-border); border-top-color: var(--color-accent); animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
</style>
