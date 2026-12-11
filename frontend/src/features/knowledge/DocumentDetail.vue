<!--
  知识库里打开的一篇文档：查看、在线编辑（左边改 Markdown、右边实时预览）、改属性、看历史版本。
  - 保存内容：内容变了才新建一个版本；和上一版一样时不新建，只记一次“已核实”；
  - 发现疑似密码、密钥时先问：打码后保存，还是原样保存；
  - 历史版本：可以在右侧打开任意一版，也可以把旧版本的内容恢复成一个新版本（不改写历史）；
  - 故障复盘草稿：审核后点“发布”才会被检索到，“驳回”则进回收站。
  只读角色只能看，按钮都不显示（后端也会拒绝）。
  标题带原件扩展名显示（值班手册.docx）；下面显示文档在知识库里的路径（以知识库为根），可复制。
  按库分（docs/design/19）：标题旁标出所在的库；通用库里的文档只有管理员能改；管理员可以“移到其他库”。
  从旧答复打开的文档可能在别的环境的库里，顶部会说明当前环境查不到它。
  Git 同步（docs/design/26）：从 Git 同步来的文档只读——不显示编辑、移动、删除、恢复旧版本、换库，顶部写明来源（仓库、分支、路径、提交）
  和“在 Git 中打开”；属性（负责人、核实周期）和“标记已核实”照常能用。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { kbMetaHelp } from './help'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  deleteKBDocument,
  getKBDocument,
  kbDocumentAction,
  listKBVersions,
  reindexKBDocument,
  reparseKBDocument,
  restoreKBVersion,
  saveKBContent,
  updateKBMeta,
} from '../../api/endpoints'
import type { KBDocumentView, KBRetrieval, KBVersion, SensitiveFinding, SensitiveMode } from '../../api/types'
import { openPage } from '../../shared/browser'
import { kindLabel } from '../../shared/locator'
import { renderDocument } from '../../shared/markdown'
import CodeView from '../preview/CodeView.vue'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import { copyText } from '../../shared/clipboard'
import { canOperate, isAdmin } from '../../shared/me'
import { dateText, docName, imageBadge, imagesBusy, indexBadge, originText, sensitiveFindings, splitList, timeText, vectorText, type EnvOption } from './folders'
import { libraryName } from './library'
import SensitiveConfirm from './SensitiveConfirm.vue'

const props = defineProps<{
  documentId: number
  environments: EnvOption[]
  /** 侧栏当前的环境（文档在别的环境库里时提示当前环境查不到它） */
  currentEnvironment: string
  retrieval: KBRetrieval | null
}>()
const emit = defineEmits<{
  close: []
  changed: []
  move: [doc: KBDocumentView]
  changeLibrary: [doc: KBDocumentView]
  /** 读到文档后告诉知识库页它在哪个库（页面切到那个库的标签） */
  loaded: [doc: KBDocumentView]
}>()

/** 能不能改：通用库里的要管理员，环境库里的要运维（后端会再检查一次） */
const editable = computed(() => (doc.value?.environment ? canOperate.value : isAdmin.value))
/** 从 Git 同步来的（在同步文件夹里）：正文和位置只能在 Git 上改 */
const synced = computed(() => !!doc.value?.synced)
/** 文档在别的环境的环境库里（从旧答复、别的页面打开时可能这样） */
const otherEnvironment = computed(() => !!doc.value?.environment && doc.value.environment !== props.currentEnvironment)

type Mode = 'read' | 'edit' | 'meta' | 'history'
const mode = ref<Mode>('read')
const doc = ref<KBDocumentView | null>(null)
const error = ref('')
const busy = ref(false)

// 编辑
const draft = ref('')
const note = ref('')
const findings = ref<SensitiveFinding[] | null>(null)
// 属性
const meta = ref({ title: '', services: '', owner: '', reviewDays: 0 })
// 历史版本
const versions = ref<KBVersion[]>([])

const content = computed(() => doc.value?.version?.content ?? '')
const html = computed(() => renderDocument(content.value))
const preview = computed(() => renderDocument(draft.value))
/** 代码文件：按代码显示（行号、高亮），不按 Markdown 渲染 */
const isCode = computed(() => doc.value?.version?.format === 'code')
/** 这一版有原件（上传的文件） */
const hasFile = computed(() => !!doc.value?.version?.file_sha256)
const diagramFile = computed(() => ['drawio', 'visio'].includes(doc.value?.version?.file_kind ?? ''))
const binaryFile = computed(() => ['docx', 'xlsx', 'pptx', 'pdf', 'image', 'drawio', 'visio'].includes(doc.value?.version?.file_kind ?? ''))
/** 在右侧内置浏览器里看原样 */
function openOriginal() {
  openPage({ kind: 'doc', documentId: props.documentId, chunkSeq: -1 })
}
async function copyPath(path: string) {
  toast((await copyText(path)) ? t('已复制知识库路径') : t('复制失败，请手动选中复制'))
}
const dirty = computed(() => mode.value === 'edit' && draft.value !== content.value)
const defaultReviewDays = computed(() => props.retrieval?.review_days ?? 180)
const badge = computed(() => (doc.value ? indexBadge(doc.value) : null))
const imgBadge = computed(() => (doc.value ? imageBadge(doc.value) : null))

async function load() {
  error.value = ''
  try {
    doc.value = await getKBDocument(props.documentId)
    emit('loaded', doc.value)
  } catch (e) {
    error.value = (e as Error).message
  }
  schedulePoll()
}

// 新版本在后台算向量时，每 3 秒刷新一次状态，算完自动显示结果，不用手动刷新页面；
// 图片在后台识别时每 5 秒刷新一次，识别完（保存了新版本）自动显示新内容。
let pollTimer = 0
function schedulePoll() {
  window.clearTimeout(pollTimer)
  if (doc.value?.index_status === 'indexing') pollTimer = window.setTimeout(poll, 3000)
  else if (imagesBusy(doc.value)) pollTimer = window.setTimeout(poll, 5000)
}
async function poll() {
  const id = props.documentId
  try {
    const fresh = await getKBDocument(id)
    if (id !== props.documentId) return // 期间换了一篇文档
    const finished =
      (doc.value?.index_status === 'indexing' && fresh.index_status !== 'indexing') || (imagesBusy(doc.value) && !imagesBusy(fresh))
    doc.value = fresh
    if (finished) emit('changed') // 让列表里的状态也跟着变
  } catch {
    // 网络抖动：下次再试
  }
  schedulePoll()
}
onBeforeUnmount(() => window.clearTimeout(pollTimer))
watch(() => props.documentId, () => {
  mode.value = 'read'
  load()
}, { immediate: true })

function switchMode(next: Mode) {
  if (dirty.value && !window.confirm(t('编辑的内容还没保存，确定离开吗？'))) return
  findings.value = null
  if (next === 'edit') {
    draft.value = content.value
    note.value = ''
  }
  if (next === 'meta' && doc.value) {
    meta.value = {
      title: doc.value.title,
      services: (doc.value.services ?? []).join(', '),
      owner: doc.value.owner,
      reviewDays: doc.value.review_days,
    }
  }
  if (next === 'history') loadVersions()
  mode.value = next
}

async function loadVersions() {
  try {
    versions.value = (await listKBVersions(props.documentId)).versions
  } catch (e) {
    toast((e as Error).message)
  }
}

/** 保存编辑的内容；发现敏感信息时先停下来问 */
async function saveContent(sensitive: SensitiveMode = '') {
  busy.value = true
  try {
    const res = await saveKBContent(props.documentId, draft.value, note.value.trim(), sensitive)
    findings.value = null
    if (res.unchanged) toast(t('内容和当前版本一样，没有新建版本（记为一次核实）'))
    else {
      const masked = res.sensitive?.some((s) => s.masked) ? t('（敏感信息已打码）') : ''
      const vectors = res.document.index_status === 'indexing' ? t('，正在后台更新向量，算完自动切换') : ''
      toast(t('已保存为第 {version_no} 版{masked}{vectors}', { version_no: res.version?.version_no, masked, vectors }))
    }
    await load()
    mode.value = 'read'
    emit('changed')
  } catch (e) {
    const list = sensitiveFindings(e)
    if (list) findings.value = list
    else toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

async function saveMeta() {
  busy.value = true
  try {
    await updateKBMeta(props.documentId, {
      title: meta.value.title.trim(),
      services: splitList(meta.value.services),
      owner: meta.value.owner.trim(),
      review_days: Number(meta.value.reviewDays) || 0,
    })
    toast(t('已保存属性'))
    await load()
    mode.value = 'read'
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

/** 按原件重新解析：图片全部重新识别（识别完自动保存新版本）；正文在线编辑过时先确认 */
async function reparse() {
  const d = doc.value
  if (!d) return
  const edited = d.version && !d.version.parsed
  const text = edited
    ? t('当前正文在线编辑过。按原件重新解析会用原件重建正文（图片重新识别），你的修改只保留在历史版本里。继续？')
    : t('按原件重新解析「{docName}」？文件里的图片会重新识别，内容有变化时保存成新版本。', { docName: docName(d) })
  if (!window.confirm(text)) return
  busy.value = true
  try {
    const r = await reparseKBDocument(d.id)
    toast(
      r.images_pending
        ? t('{images_pending} 张图片在后台重新识别，识别完自动保存新版本', { images_pending: r.images_pending })
        : r.unchanged
          ? t('按原件解析的结果和现在一样，没有新建版本')
          : t('已按原件重新解析，保存成新版本'),
    )
    emit('changed')
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

/** 发布 / 驳回 / 核实 / 删除 / 重新建索引 */
async function act(action: 'verify' | 'publish' | 'reject' | 'delete' | 'reindex') {
  const d = doc.value
  if (!d) return
  const confirms: Partial<Record<typeof action, string>> = {
    reject: t('驳回草稿「{title}」？驳回后进回收站，保留期内可以恢复。', { title: d.title }),
    delete: t('删除「{title}」？删除后进回收站，保留期内可以恢复；Agent 马上就检索不到它了。', { title: d.title }),
    publish: t('发布「{title}」？发布后 Agent 就能检索到它。请先确认内容准确。', { title: d.title }),
  }
  if (confirms[action] && !window.confirm(confirms[action])) return
  busy.value = true
  try {
    if (action === 'delete') await deleteKBDocument(d.id)
    else if (action === 'reindex') await reindexKBDocument(d.id)
    else await kbDocumentAction(d.id, action)
    const done = { verify: t('已标记为核实'), publish: t('已发布'), reject: t('已驳回'), delete: t('已移到回收站'), reindex: t('已排队重新建索引') }
    toast(done[action])
    emit('changed')
    if (action === 'delete' || action === 'reject') emit('close')
    else await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

async function restore(v: KBVersion) {
  if (!window.confirm(t('把第 {version_no} 版的内容恢复成一个新版本？现在的版本会保留在历史里。', { version_no: v.version_no }))) return
  try {
    const res = await restoreKBVersion(props.documentId, v.version_no)
    toast(res.unchanged ? t('内容和当前版本一样，没有新建版本') : t('已恢复为第 {version_no} 版', { version_no: res.version?.version_no }))
    await load()
    await loadVersions()
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  }
}

function viewVersion(v: KBVersion) {
  openPage({ kind: 'doc', documentId: props.documentId, versionNo: v.version_no, chunkSeq: -1 })
}

function back() {
  if (dirty.value && !window.confirm(t('编辑的内容还没保存，确定离开吗？'))) return
  emit('close')
}

const sensitiveText = (v: KBVersion) =>
  (v.sensitive ?? [])
    .map((s) => t(s.masked ? '{kind} {count} 处（已打码）' : '{kind} {count} 处（原样保留）', { kind: s.kind, count: s.count }))
    .join(t('、'))
/** 编辑原件文字版时的提示（放在脚本里：模板里写 HTML 注释的样子不方便） */
const locNote = t('改的是从原件解析出的文字版（入库检索的那份），原件不变；位置标记（<!-- @loc … -->）请保留，引用时靠它跳到原件的页。')
</script>

<template>
  <div class="detail">
    <div class="row top">
      <button class="plain small" @click="back"><Icon name="arrow-left" :size="14" /> {{ t('返回列表') }}</button>
      <span class="spacer"></span>
    </div>
    <p v-if="error" class="banner error">{{ error }}</p>
    <template v-else-if="doc">
      <div class="crumbs muted small">{{ doc.folder_path?.length ? doc.folder_path.join(' / ') : t('未归类') }}</div>
      <div class="row title-row">
        <h3>{{ docName(doc) }}</h3>
        <span class="badge library" :class="{ common: !doc.environment }" :title="doc.environment ? t('只有这个环境查得到') : t('项目的所有环境都查得到')">
          {{ libraryName(doc.environment, environments) }}
        </span>
        <span v-if="synced" class="badge git" :title="t('从 Git 同步，只能在仓库里改')">Git</span>
        <span v-if="doc.status === 'draft'" class="badge draft">{{ t('草稿') }}</span>
        <span v-if="doc.outdated" class="badge warn">{{ t('可能过期') }}</span>
        <span v-if="badge" class="badge" :class="badge.cls" :title="badge.hint">{{ badge.label }}</span>
        <span v-if="imgBadge" class="badge" :class="imgBadge.cls" :title="imgBadge.hint">{{ imgBadge.label }}</span>
      </div>
      <p class="meta muted small">
        {{ t('负责人 {owner}', { owner: doc.owner || t('未指定') }) }}
        <template v-if="doc.services?.length">{{ t(' · 服务 {services}', { services: doc.services.join(t('、')) }) }}</template>
        {{ t('· 第 {version} 版 · {vectors} · 最后核实 {verified}（每 {days} 天核实一次） · {origin} · {who} 更新于 {time}', { version: doc.current_version_no, vectors: vectorText(doc), verified: dateText(doc.last_verified_at), days: doc.review_days || defaultReviewDays, origin: originText[doc.origin] ?? doc.origin, who: doc.updated_by || doc.created_by || '—', time: timeText(doc.updated_at) }) }}
      </p>
      <p v-if="doc.path" class="source-path small" :title="t('以知识库为根的路径，跟着所在目录和文件名变')">
        <span class="muted">{{ t('知识库路径：') }}</span>
        <code>{{ doc.path }}</code>
        <button class="plain small" :title="t('复制知识库路径')" @click="copyPath(doc.path)"><Icon name="copy" :size="13" /> {{ t('复制') }}</button>
      </p>

      <p v-if="doc.git" class="banner small git-source">
        {{ t('来自 Git：{name} · 分支 {branch} · {path} · 提交 {commit}（{time} 同步）', { name: doc.git.source_name, branch: doc.git.branch, path: doc.git.path, commit: doc.git.commit.slice(0, 8), time: timeText(doc.git.synced_at) }) }}
        <a v-if="doc.git.link" :href="doc.git.link" target="_blank" rel="noopener noreferrer">{{ t('在 Git 中打开') }} <Icon name="external" :size="12" /></a>
        <br />{{ t('内容只能在 Git 仓库里改，改完等定时同步或在文件夹菜单里点“立即同步”。负责人、核实周期可以在“属性”里改。') }}
      </p>
      <p v-else-if="synced" class="banner small">{{ t('这篇文档在 Git 同步的文件夹里，内容只能在仓库里改。') }}</p>
      <p v-if="otherEnvironment" class="banner warn">
        {{ t('这篇文档在{v}，当前环境检索不到它。要在这个环境用，请管理员把它移到这个环境的环境库或通用库。', { v: libraryName(doc.environment, environments) }) }}
      </p>
      <p v-else-if="!doc.environment && canOperate && !isAdmin" class="banner small">{{ t('这篇文档在项目通用库里，各环境都会查到；只有管理员能修改。') }}</p>
      <p v-if="doc.status === 'draft'" class="banner warn">
        {{ doc.origin === 'incident' ? t('这是故障解决时自动生成的复盘草稿：审核修改后点“发布”，Agent 才能检索到它。') : t('这是草稿：审核修改后点“发布”，Agent 才能检索到它。') }}
      </p>
      <p v-if="doc.pending_version_id" class="banner">
        {{ t('新版本正在后台计算向量') }}<template v-if="doc.vectors">{{ t('（{model}）', { model: doc.vectors.model }) }}</template>{{ t('，完成前检索用的还是第 {current_version_no} 版；算完这里会自动刷新。', { current_version_no: doc.current_version_no }) }}
      </p>
      <p v-if="badge && (doc.index_status === 'failed' || doc.index_status === 'partial')" class="banner warn">{{ badge.hint }}</p>
      <p v-if="imagesBusy(doc)" class="banner">
        {{ t('文档里的图片正在后台交给图片理解模型识别') }}<template v-if="doc.image_total">{{ t('（{image_done} / {image_total} 张）', { image_done: doc.image_done, image_total: doc.image_total }) }}</template>{{ t('，识别完自动保存成新版本，这里会自动刷新。') }}
      </p>
      <p v-else-if="doc.image_status === 'failed'" class="banner warn">{{ doc.image_error || t('图片识别出错') }}</p>
      <p v-if="doc.outdated" class="banner warn">{{ t('已经超过核实周期（应在 {v} 前核实）。确认内容仍然准确后点“标记已核实”；需要修改就直接编辑。', { v: dateText(doc.review_due) }) }}</p>

      <div class="row actions">
        <div class="tabs inline">
          <button :class="{ active: mode === 'read' }" @click="switchMode('read')">{{ t('内容') }}</button>
          <button v-if="editable && !synced" :class="{ active: mode === 'edit' }" @click="switchMode('edit')">{{ t('编辑') }}</button>
          <button v-if="editable" :class="{ active: mode === 'meta' }" @click="switchMode('meta')">{{ t('属性') }}</button>
          <button :class="{ active: mode === 'history' }" @click="switchMode('history')">{{ t('历史版本') }}</button>
        </div>
        <span class="spacer"></span>
        <template v-if="editable">
          <template v-if="doc.status === 'draft'">
            <button class="primary" :disabled="busy" @click="act('publish')"><Icon name="check" :size="14" /> {{ t('发布') }}</button>
            <button :disabled="busy" @click="act('reject')">{{ t('驳回') }}</button>
          </template>
          <button v-else :disabled="busy" :title="t('确认内容仍然准确')" @click="act('verify')"><Icon name="check" :size="14" /> {{ t('标记已核实') }}</button>
          <button v-if="doc.index_status === 'failed' || doc.index_status === 'partial'" :disabled="busy" @click="act('reindex')"><Icon name="refresh" :size="14" /> {{ t('重新建索引') }}</button>
          <button v-if="hasFile" :disabled="busy || imagesBusy(doc)" :title="t('按上传的原件重新解析，图片重新识别')" @click="reparse"><Icon name="refresh" :size="14" /> {{ t('重新解析') }}</button>
          <template v-if="!synced">
            <button v-if="!otherEnvironment" :disabled="busy" :title="t('在本库里换目录')" @click="emit('move', doc)">{{ t('移动') }}</button>
            <button class="danger" :disabled="busy" @click="act('delete')"><Icon name="trash" :size="14" /> {{ t('删除') }}</button>
          </template>
        </template>
        <button v-if="isAdmin && !synced" :disabled="busy" :title="t('换到别的环境库或项目通用库')" @click="emit('changeLibrary', doc)">{{ t('移到其他库') }}</button>
      </div>

      <!-- 内容 -->
      <template v-if="mode === 'read'">
        <p v-if="hasFile" class="file-row small muted">
          {{ t('原件：{source_name}（{v}）。', { source_name: doc.file_name || doc.version?.source_name, v: kindLabel(doc.version?.file_kind) }) }}
          <template v-if="binaryFile">{{ t('下面是从原件解析出的文字版（入库检索的那份）。') }}</template>
          <a href="#" @click.prevent="openOriginal">{{ diagramFile ? t('在右侧看简图') : t('在右侧查看原件') }}</a>
        </p>
        <div v-if="isCode" class="card body code-body">
          <CodeView :content="content" :language="doc.version?.language" />
        </div>
        <article v-else class="card body markdown" v-html="html"></article>
      </template>

      <!-- 编辑：左边 Markdown，右边预览 -->
      <div v-else-if="mode === 'edit'" class="editor">
        <p v-if="binaryFile" class="small muted">{{ locNote }}</p>
        <div class="panes">
          <textarea v-model="draft" class="code" spellcheck="false" :placeholder="isCode ? t('代码') : t('Markdown 内容')"></textarea>
          <div v-if="isCode" class="card preview code-body"><CodeView :content="draft" :language="doc.version?.language" /></div>
          <div v-else class="card preview markdown" v-html="preview"></div>
        </div>
        <div class="row save-row">
          <input v-model="note" class="grow" maxlength="200" :placeholder="t('这次改了什么（可不填），会记在历史版本里')" />
          <button @click="switchMode('read')">{{ t('取消') }}</button>
          <button class="primary" :disabled="busy || !draft.trim()" @click="saveContent()">{{ busy ? t('保存中…') : t('保存为新版本') }}</button>
        </div>
        <SensitiveConfirm v-if="findings" :findings="findings" :busy="busy" @choose="saveContent" @cancel="findings = null" />
      </div>

      <!-- 属性 -->
      <div v-else-if="mode === 'meta'" class="card form">
        <label class="field"><span>{{ t('标题') }}</span><input v-model="meta.title" maxlength="200" /></label>
        <label class="field"><span>{{ t('适用服务') }} <HelpTip :text="kbMetaHelp.services" /></span><input v-model="meta.services" :placeholder="t('例如 nginx, mysql')" /></label>
        <label class="field"><span>{{ t('负责人') }} <HelpTip :text="kbMetaHelp.owner" /></span><input v-model="meta.owner" maxlength="50" /></label>
        <label class="field">
          <span>{{ t('核实周期（天）') }}<HelpTip :text="kbMetaHelp.reviewDays" /></span>
          <input v-model.number="meta.reviewDays" type="number" min="0" max="3650" :placeholder="t('0 = 默认 {defaultReviewDays} 天', { defaultReviewDays })" />
        </label>
        <div class="row save-row">
          <span class="spacer"></span>
          <button @click="switchMode('read')">{{ t('取消') }}</button>
          <button class="primary" :disabled="busy || !meta.title.trim()" @click="saveMeta">{{ t('保存属性') }}</button>
        </div>
      </div>

      <!-- 历史版本 -->
      <div v-else class="card table-card">
        <table>
          <thead><tr><th>{{ t('版本') }}</th><th>{{ t('时间') }}</th><th>{{ t('谁') }}</th><th>{{ t('说明') }}</th><th>{{ t('片段') }}</th><th></th></tr></thead>
          <tbody>
            <tr v-for="v in versions" :key="v.id">
              <td class="nowrap">
                {{ t('第 {version_no} 版', { version_no: v.version_no }) }}
                <span v-if="v.version_no === doc.current_version_no" class="badge ok">{{ t('当前') }}</span>
              </td>
              <td class="muted small nowrap">{{ timeText(v.created_at) }}</td>
              <td class="small">{{ v.created_by || '—' }}</td>
              <td class="small wide">
                {{ v.note || v.source_name || '—' }}
                <div v-if="v.sensitive?.length" class="muted small">{{ t('敏感信息：{v}', { v: sensitiveText(v) }) }}</div>
              </td>
              <td class="small">{{ v.chunk_count }}</td>
              <td class="nowrap">
                <button class="plain small" @click="viewVersion(v)">{{ t('查看') }}</button>
                <button v-if="editable && !synced && v.version_no !== doc.current_version_no" class="plain small" @click="restore(v)">{{ t('恢复成新版本') }}</button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </div>
</template>

<style scoped>
.badge.library { background: var(--color-accent-soft); color: var(--color-accent); }
.badge.git { color: var(--color-accent); }
.git-source { line-height: 1.7; }
.git-source a { margin-left: 6px; white-space: nowrap; }
.badge.library.common { background: color-mix(in srgb, var(--color-empty) 14%, var(--color-surface)); color: var(--color-empty); }
.file-row { margin: 0 0 8px; }
.file-row a { margin-left: 4px; }
.code-body { padding: 0; overflow: hidden; max-height: 70vh; display: flex; }
.code-body > * { flex: 1; }
.top { margin-bottom: 6px; }
.crumbs { margin-bottom: 2px; }
.title-row { flex-wrap: wrap; }
.title-row h3 { margin: 0; font-size: 19px; }
.meta { margin: 6px 0 4px; line-height: 1.7; }
.source-path { margin: 0 0 12px; display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.source-path code { font-family: var(--font-mono); font-size: 12px; word-break: break-all; }
.banner.warn { color: var(--color-empty); }
.actions { flex-wrap: wrap; margin-bottom: 12px; border-bottom: 1px solid var(--color-border); }
.tabs.inline { border-bottom: none; margin-bottom: 0; }
.body { padding: 16px 22px; }
.editor .panes { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; height: 62vh; min-height: 320px; }
.editor textarea { width: 100%; height: 100%; resize: none; }
.preview { overflow: auto; padding: 12px 16px; }
.save-row { margin-top: 10px; }
.grow { flex: 1; }
.form { padding: 4px 18px 16px; }
.wrap { flex-wrap: wrap; gap: 4px 16px; }
.check.inline { margin-top: 0; }
@media (max-width: 1000px) {
  .editor .panes { grid-template-columns: 1fr; height: auto; }
  .editor textarea { height: 50vh; }
}
</style>
