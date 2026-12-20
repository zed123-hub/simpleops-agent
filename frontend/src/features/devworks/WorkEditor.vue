<!--
  新建 / 修改开发单的弹窗：名称、需求、目标平台、技术范围、负责人、token 上限，以及阶段列表。
  阶段：名称、种类（文档 / 参数表）、范本（从知识库挑）、合并到哪一篇开发资料（类别 + 已有文档或新建一篇）。
  已经有版本的阶段不能删、不能挪位置（只能改名和范本），定稿的阶段不能换合并目标；
  新阶段只能加在后面或插在没开始的阶段之间。最后一行“自动化代码”是下一版的占位。
-->
<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import {
  createDevWork,
  getDevDocs,
  updateDevWork,
  type DevDocs,
  type DevWorkDetail,
  type DevWorkInput,
  type DevWorkListResponse,
  type StageKind,
} from '../../api/devworks'
import { getKBDocument } from '../../api/endpoints'
import type { Scope } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { devHelp, stageKindText } from './labels'
import TemplatePicker, { type PickedDoc } from './TemplatePicker.vue'

const props = defineProps<{ scope: Scope; meta: Omit<DevWorkListResponse, 'works'>; work: DevWorkDetail | null }>()
const emit = defineEmits<{ close: []; saved: [work: DevWorkDetail] }>()

interface StageRow {
  key: number
  id?: number
  name: string
  kind: StageKind
  templates: PickedDoc[]
  /** 已经有版本了：不能删、不能挪、不能换种类 */
  started: boolean
  /** 合并到哪一篇：类别 ID、已有文档的 ID 或 'new'（新建一篇）、新文档的标题 */
  category: string
  target: number | 'new'
  targetName: string
  /** 选了已有文档时它的标题（文档不在列表里时显示） */
  targetTitle: string
  /** 原来就没有类别（以前建的开发单） */
  legacy: boolean
  /** 已定稿或正在起草：不能换合并目标 */
  locked: boolean
  /** 合并到的位置（显示用） */
  path: string
}

let nextKey = 1
const editing = computed(() => !!props.work)
const form = reactive({
  name: props.work?.name ?? '',
  requirement: props.work?.requirement ?? '',
  platform: props.work?.platform ?? '',
  focus: [...(props.work?.focus ?? [])],
  owner: props.work?.owner ?? '',
  token_limit: props.work?.token_limit ?? 1_000_000,
})
const categories = computed(() => props.meta.layout.categories)
/** 某个种类的第一个类别（新阶段默认放进去） */
const firstCategory = (kind: StageKind) => categories.value.find((c) => c.kind === kind)?.id ?? ''
const newRow = (name: string, kind: StageKind, category: string): StageRow => ({
  key: nextKey++, name, kind, templates: [], started: false, category, target: 'new', targetName: '', targetTitle: '',
  legacy: false, locked: false, path: '',
})
const stages = ref<StageRow[]>(
  props.work
    ? props.work.stages.map((s) => ({
        key: nextKey++,
        id: s.id,
        name: s.name,
        kind: s.kind,
        templates: s.template_doc_ids.map((id) => ({ id, title: t('文档 #{id}', { id }) })),
        started: s.current_version > 0 || s.status !== 'pending',
        category: s.category,
        target: s.target_doc_id ?? 'new',
        targetName: s.target_doc_id ? '' : s.target_name,
        targetTitle: s.target_name,
        legacy: !s.category,
        locked: s.status === 'final' || s.status === 'drafting',
        path: s.target_path,
      }))
    : props.meta.default_stages.map((s) => newRow(tb(s.name), s.kind, s.category ?? firstCategory(s.kind))),
)

// 已有的开发资料（选“合并到已有的哪一篇”用）
const devDocs = ref<DevDocs | null>(null)
getDevDocs({ ...props.scope, environment: props.work?.environment ?? props.scope.environment })
  .then((d) => (devDocs.value = d))
  .catch(() => (devDocs.value = null))
const categoryOptions = (row: StageRow) => categories.value.filter((c) => c.kind === row.kind)
function docOptions(row: StageRow) {
  const docs = devDocs.value?.categories.find((c) => c.id === row.category)?.documents ?? []
  const list = docs.map((d) => ({ id: d.id, label: t('{title}（第 {v} 版）', { title: d.title, v: d.version }) }))
  if (typeof row.target === 'number' && !list.some((d) => d.id === row.target)) list.unshift({ id: row.target, label: row.targetTitle || t('文档 #{id}', { id: row.target }) })
  return list
}
function onKindChange(row: StageRow) {
  if (!categoryOptions(row).some((c) => c.id === row.category)) onCategoryChange(row, firstCategory(row.kind))
}
function onCategoryChange(row: StageRow, category: string) {
  row.category = category
  row.target = 'new'
}

// 已有阶段的范本只存了文档 ID，打开时补上标题（文档删了就标出来）
const missing = ref(new Set<number>())
async function loadTitles() {
  const ids = [...new Set(stages.value.flatMap((s) => s.templates.map((d) => d.id)))]
  await Promise.all(
    ids.map(async (id) => {
      try {
        const doc = await getKBDocument(id)
        for (const s of stages.value) for (const d of s.templates) if (d.id === id) d.title = doc.title
      } catch {
        missing.value.add(id)
      }
    }),
  )
}
if (props.work) loadTitles()

/** 第 i 行能不能往上挪：自己和上面那行都没开始 */
const canMoveUp = (i: number) => i > 0 && !stages.value[i].started && !stages.value[i - 1].started
const canMoveDown = (i: number) => i < stages.value.length - 1 && !stages.value[i].started && !stages.value[i + 1].started
function move(i: number, delta: number) {
  const list = stages.value
  ;[list[i], list[i + delta]] = [list[i + delta], list[i]]
}
function addStage() {
  stages.value.push(newRow('', 'doc', firstCategory('doc')))
}
const removeStage = (i: number) => stages.value.splice(i, 1)

const picking = ref<StageRow | null>(null)
function onPicked(docs: PickedDoc[]) {
  if (picking.value) picking.value.templates = docs
  picking.value = null
}

const saving = ref(false)
async function save() {
  if (saving.value) return
  const input: DevWorkInput = {
    ...form,
    token_limit: Number(form.token_limit) || 0,
    stages: stages.value.map((s) => ({
      id: s.id,
      name: s.name.trim(),
      kind: s.kind,
      template_doc_ids: s.templates.map((d) => d.id),
      category: s.category,
      target_doc_id: s.target === 'new' ? null : s.target,
      target_name: s.target === 'new' ? s.targetName.trim() : '',
    })),
  }
  saving.value = true
  try {
    const work = editing.value ? await updateDevWork(props.work!.id, input) : await createDevWork(props.scope, input)
    toast(editing.value ? t('已保存') : t('开发单已建好，从第一个阶段开始起草'))
    emit('saved', work)
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="editing ? t('修改开发单') : t('新建开发单')" width="760px" @close="emit('close')">
    <label class="field"><span>{{ t('名称') }}</span><input v-model="form.name" maxlength="100" :placeholder="t('例如：三机 Kubernetes 环境')" /></label>
    <label class="field">
      <span class="label-line">{{ t('需求说明') }} <HelpTip :text="devHelp.requirement" /></span>
      <textarea v-model="form.requirement" rows="6" maxlength="20000" :placeholder="t('要建什么、给谁用、规模和约束、已经定下来的东西（IP 段、版本、账号规则）……')"></textarea>
    </label>
    <div class="grid">
      <label class="field"><span>{{ t('目标平台') }}</span><input v-model="form.platform" maxlength="200" :placeholder="t('例如：VMware 三台 CentOS 虚拟机 / AWS / 阿里云')" /></label>
      <label class="field"><span>{{ t('负责人') }}</span><input v-model="form.owner" maxlength="100" :placeholder="t('不填就是你自己')" /></label>
      <label class="field">
        <span class="label-line">{{ t('token 上限') }} <HelpTip :text="devHelp.tokenLimit" /></span>
        <input v-model.number="form.token_limit" type="number" min="0" step="100000" />
      </label>
    </div>
    <div class="field">
      <span class="label-line">{{ t('技术范围') }} <HelpTip :text="devHelp.focus" /></span>
      <div class="focus">
        <label v-for="opt in meta.focus_options" :key="opt.id" class="check-inline">
          <input v-model="form.focus" type="checkbox" :value="opt.id" /> {{ tb(opt.label) }}
        </label>
      </div>
    </div>

    <div class="field">
      <span class="label-line">{{ t('阶段') }} <HelpTip :text="devHelp.templates" /></span>
      <div class="stages">
        <div v-for="(stage, i) in stages" :key="stage.key" class="stage-row">
          <span class="seq muted">{{ i + 1 }}</span>
          <div class="stage-main">
            <div class="stage-line">
              <input v-model="stage.name" maxlength="50" :placeholder="t('阶段名称')" />
              <select v-model="stage.kind" :disabled="stage.started" :title="stage.started ? t('已经有版本的阶段不能换种类') : ''" @change="onKindChange(stage)">
                <option value="doc">{{ stageKindText.doc }}</option>
                <option value="params">{{ stageKindText.params }}</option>
              </select>
              <button class="icon" :title="t('上移')" :disabled="!canMoveUp(i)" @click="move(i, -1)"><Icon name="chevron-down" class="up" /></button>
              <button class="icon" :title="t('下移')" :disabled="!canMoveDown(i)" @click="move(i, 1)"><Icon name="chevron-down" /></button>
              <button class="icon danger" :title="stage.started ? t('已经有版本的阶段不能删除') : t('删除阶段')" :disabled="stage.started" @click="removeStage(i)"><Icon name="trash" /></button>
            </div>
            <div class="templates">
              <span class="muted small">{{ t('范本：') }}</span>
              <span v-for="d in stage.templates" :key="d.id" class="chip" :class="{ missing: missing.has(d.id) }" :title="missing.has(d.id) ? t('文档不存在或已删除，保存时会报错，请移除') : ''">{{ d.title }}</span>
              <span v-if="!stage.templates.length" class="muted small">{{ t('不用范本') }}</span>
              <button class="plain small" @click="picking = stage">{{ stage.templates.length ? t('修改') : t('选择范本') }}</button>
            </div>
            <div v-if="stage.locked" class="target muted small">
              <span>{{ t('合并到：') }}</span>
              <span>{{ stage.path || stage.targetTitle || t('（旧方式：开发资料根文件夹）') }}</span>
              <span>{{ t('（定稿后要换先重新打开）') }}</span>
            </div>
            <div v-else class="target">
              <span class="muted small label-line">{{ t('合并到：') }} <HelpTip :text="devHelp.target" /></span>
              <select :value="stage.category" class="cat" @change="onCategoryChange(stage, ($event.target as HTMLSelectElement).value)">
                <option v-for="c in categoryOptions(stage)" :key="c.id" :value="c.id">{{ c.name }}</option>
                <option v-if="stage.legacy" value="">{{ t('不放进类别（旧方式）') }}</option>
              </select>
              <template v-if="stage.category">
                <select v-model="stage.target" class="doc">
                  <option value="new">{{ t('新建一篇') }}</option>
                  <option v-for="d in docOptions(stage)" :key="d.id" :value="d.id">{{ d.label }}</option>
                </select>
                <input v-if="stage.target === 'new'" v-model="stage.targetName" class="doc-name" maxlength="190" :placeholder="form.name.trim() || t('新文档的标题（不填用开发单名称）')" />
              </template>
            </div>
          </div>
        </div>
        <div class="stage-row future">
          <span class="seq muted">{{ stages.length + 1 }}</span>
          <div class="stage-main muted small">{{ t('自动化代码（Terraform / Ansible / K8s 清单）：下一版提供，只生成、不执行') }}</div>
        </div>
      </div>
      <div><button class="plain small add" :disabled="stages.length >= 12" @click="addStage"><Icon name="plus" :size="14" /> {{ t('加一个阶段') }}</button></div>
    </div>

    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="saving || !form.name.trim() || !form.requirement.trim() || !stages.length" @click="save">
        {{ saving ? t('保存中…') : editing ? t('保存') : t('新建') }}
      </button>
    </template>
  </Modal>
  <TemplatePicker v-if="picking" :scope="scope" :selected="picking.templates" :stage-name="picking.name || t('新阶段')" @close="picking = null" @done="onPicked" />
</template>

<style scoped>
.label-line { display: inline-flex; align-items: center; gap: 4px; }
textarea { resize: vertical; line-height: 1.6; }
.grid { display: grid; grid-template-columns: 2fr 1fr 1fr; gap: 0 12px; }
.focus { display: flex; flex-wrap: wrap; gap: 6px 16px; }
.check-inline { display: inline-flex; align-items: center; gap: 6px; color: var(--color-text); }
.check-inline input { width: auto; }
.stages { border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
.stage-row { display: flex; gap: 10px; padding: 8px 10px; border-bottom: 1px solid var(--color-border); }
.stage-row:last-child { border-bottom: none; }
.stage-row.future { opacity: 0.7; }
.seq { width: 18px; text-align: right; padding-top: 6px; flex: none; }
.stage-main { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 6px; }
.stage-row.future .stage-main { padding-top: 6px; }
.stage-line { display: flex; gap: 6px; align-items: center; }
.stage-line input { flex: 1; min-width: 0; }
.stage-line select { width: 110px; }
.up { transform: rotate(180deg); }
.templates { display: flex; flex-wrap: wrap; gap: 4px 6px; align-items: center; }
.chip { font-size: 12px; padding: 0 8px; border-radius: var(--radius-sm); background: var(--color-surface-2); border: 1px solid var(--color-border); line-height: 1.7; }
.chip.missing { color: var(--color-error); border-color: currentColor; }
.target { display: flex; flex-wrap: wrap; gap: 4px 6px; align-items: center; }
.target select.cat { width: 130px; }
.target select.doc { width: 200px; }
.target .doc-name { flex: 1; min-width: 140px; }
.add { margin-top: 6px; }
@media (max-width: 640px) { .grid { grid-template-columns: 1fr; } }
</style>
