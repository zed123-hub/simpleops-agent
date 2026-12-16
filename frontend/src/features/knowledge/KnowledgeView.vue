<!--
  知识库页面（设计见 docs/design/12 3.8 节；按环境分库见 docs/design/19）。
  知识库按环境分库：每个环境一个环境库（只有这个环境查得到），每个项目一个通用库（各环境都查得到）。
  页面顶部“项目 · 环境”下有两个库的标签：当前环境的环境库、项目通用库；下面的目录、文档、回收站、评估都只看选中的库。
  通用库只有管理员能改，上传、新建都要勾选确认；管理员可以把文档或目录移到其他库。
    左边：目录树（全部文档 / 未归类 / 各级目录）；
    右边：文档列表，点开是文档详情（查看、编辑、属性、历史版本）；
    上方标签页：文档 / 回收站 / 检索测试与评估 / 设置（检索参数；向量、重排模型在“设定 › 模型”）。
  地址栏 #/knowledge/12 直接打开 12 号文档（右侧内置浏览器里“在知识库中打开”用的就是它），打开后切到文档所在库的标签。
  只读角色只能看；环境库的新建、上传、移动、删除等按钮对“运维”和“管理员”显示，通用库的只对“管理员”显示。
  知识库更新策略（docs/design/26）：管理员可以把文件夹绑定到 Git 仓库的目录，按同步时间单向同步；
  选中同步来的文件夹时列表上方说明来源，可以“立即同步”、看同步记录；里面不能上传、新建，文档只能在 Git 上改。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  createKBFolder,
  deleteGitSource,
  deleteKBDocument,
  deleteKBFolder,
  getKBSettings,
  kbDocumentAction,
  listGitSources,
  listKBDocuments,
  listKBFolders,
  moveKBDocument,
  moveKBDocumentLibrary,
  moveKBFolder,
  moveKBFolderLibrary,
  renameKBFolder,
  syncGitSource,
} from '../../api/endpoints'
import type { KBDocument, KBFolder, KBGitRun, KBGitSource, KBLibrary, KBRetrieval, Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { canOperate, isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import DocumentDetail from './DocumentDetail.vue'
import DocumentList from './DocumentList.vue'
import EvalView from './EvalView.vue'
import FolderTree from './FolderTree.vue'
import { folderPath, imagesBusy, type EnvOption, type FolderSel } from './folders'
import GitSourceDialog from './GitSourceDialog.vue'
import { runBadge, sourceLine } from './gitsync'
import SyncRunsDialog from './SyncRunsDialog.vue'
import { kbHelp } from './help'
import KnowledgeSettings from './KnowledgeSettings.vue'
import { libraryName } from './library'
import LibraryMoveDialog from './LibraryMoveDialog.vue'
import MoveDialog from './MoveDialog.vue'
import NewDocumentDialog from './NewDocumentDialog.vue'
import TrashView from './TrashView.vue'
import UploadDialog from './UploadDialog.vue'

const props = defineProps<{ scope: Scope; environments: EnvOption[] }>()
const emit = defineEmits<{ openModels: [] }>()

type Tab = 'docs' | 'trash' | 'eval' | 'settings'
const tab = ref<Tab>('docs')
/** 看哪个库：当前环境的环境库，或项目通用库 */
const libTab = ref<'env' | 'common'>('env')
const folders = ref<KBFolder[]>([])
const documents = ref<KBDocument[]>([])
const selected = ref<FolderSel>('all')
const query = ref('')
const onlyDrafts = ref(false)
const onlyOutdated = ref(false)
const openDocId = ref<number | null>(null)
const retrieval = ref<KBRetrieval | null>(null)
/** 还没配向量模型（也没在建）：文档页顶部提示一行，配好后自动消失 */
const vectorMissing = ref(false)
const error = ref('')
const loading = ref(false)

const showUpload = ref(false)
const showNew = ref(false)
const moving = ref<{ kind: 'doc' | 'folder'; id: number; title: string; current: number | null } | null>(null)
/** 正在换库的文档或目录 */
const relocating = ref<{ kind: 'doc' | 'folder'; id: number; title: string; current: string } | null>(null)

// —— Git 同步——
const sources = ref<KBGitSource[]>([])
/** 绑定 / 同步设置弹窗：source 是修改，folder 是绑定已有文件夹，都没有是新建文件夹 */
const gitDialog = ref<{ source?: KBGitSource | null; folder?: KBFolder | null } | null>(null)
const runsFor = ref<KBGitSource | null>(null)
/** 从 Git 同步的文件夹（绑定的和同步建出的子文件夹） */
const syncedFolders = computed(() => new Set(folders.value.filter((f) => f.sync_source_id).map((f) => f.id)))
/** 选中的文件夹属于哪个来源 */
const selectedSource = computed(() => {
  if (typeof selected.value !== 'number') return null
  const f = folders.value.find((x) => x.id === selected.value)
  return f?.sync_source_id ? (sources.value.find((x) => x.id === f.sync_source_id) ?? null) : null
})

const projectId = computed(() => props.scope.project_id)
/** 选中的库 */
const library = computed<KBLibrary>(() => ({
  project_id: props.scope.project_id,
  environment: libTab.value === 'env' ? props.scope.environment : '',
}))
const libKey = computed(() => `${library.value.project_id}/${library.value.environment}`)
/** 能不能改选中的库：环境库要运维，通用库要管理员 */
const canWrite = computed(() => (libTab.value === 'env' ? canOperate.value : isAdmin.value))
const envLabel = computed(() => props.scope.environment_name || props.scope.environment)
/** 新建、上传放到哪个目录：选中的是目录就放进去，否则放根目录 */
const targetFolder = computed(() => (typeof selected.value === 'number' ? selected.value : null))
const targetFolderName = computed(() => folderPath(folders.value, targetFolder.value))
const listTitle = computed(() => {
  if (query.value.trim()) return t('标题包含“{trim}”', { trim: query.value.trim() })
  if (selected.value === 'all') return t('全部文档')
  if (selected.value === 'root') return t('未归类')
  return folderPath(folders.value, selected.value)
})

async function loadFolders() {
  folders.value = (await listKBFolders(library.value)).folders
  if (typeof selected.value === 'number' && !folders.value.some((f) => f.id === selected.value)) selected.value = 'all'
  await loadSources()
}

/** 读这个库的 Git 来源；有同步在排队或进行中时每 3 秒再读一次，同步完刷新目录和文档 */
let sourceTimer = 0
async function loadSources() {
  const wasRunning = sources.value.some((x) => x.running)
  try {
    sources.value = (await listGitSources(library.value)).sources
  } catch {
    sources.value = []
  }
  const running = sources.value.some((x) => x.running)
  window.clearTimeout(sourceTimer)
  if (running) sourceTimer = window.setTimeout(loadSources, 3000)
  if (wasRunning && !running) {
    folders.value = (await listKBFolders(library.value)).folders
    await loadDocuments(true)
  }
}

/** 读文档列表。silent：后台定时刷新时不显示“加载中”、不清掉错误提示 */
async function loadDocuments(silent = false) {
  if (!silent) {
    loading.value = true
    error.value = ''
  }
  try {
    const sel = selected.value
    const searching = query.value.trim() !== ''
    documents.value = (
      await listKBDocuments(library.value, {
        folderId: searching || sel === 'all' ? undefined : sel === 'root' ? null : sel,
        q: query.value,
        status: onlyDrafts.value ? 'draft' : '',
        outdated: onlyOutdated.value,
      })
    ).documents
  } catch (e) {
    if (!silent) error.value = (e as Error).message
  } finally {
    loading.value = false
  }
  schedulePoll()
}

// 有文档在后台更新向量时，每 3 秒刷新一次列表，算完状态自动变成“关键词 + 向量”，不用手动刷新；
// 有文档在识别图片时每 5 秒刷新一次（一张图要几秒到几十秒）。
let pollTimer = 0
function schedulePoll() {
  window.clearTimeout(pollTimer)
  if (documents.value.some((d) => d.index_status === 'indexing')) pollTimer = window.setTimeout(() => loadDocuments(true), 3000)
  else if (documents.value.some((d) => imagesBusy(d))) pollTimer = window.setTimeout(() => loadDocuments(true), 5000)
}

async function refresh() {
  try {
    await loadFolders()
  } catch (e) {
    error.value = (e as Error).message
  }
  await loadDocuments()
}

watch(libKey, () => {
  selected.value = 'all'
  refresh()
}, { immediate: true })
watch(projectId, () => {
  openDocId.value = null
  getKBSettings()
    .then((s) => {
      retrieval.value = s.retrieval
      vectorMissing.value = !s.active && !s.building
    })
    .catch(() => {})
}, { immediate: true })

function switchLibrary(next: 'env' | 'common') {
  if (libTab.value === next) return
  libTab.value = next
  openDoc(null)
}

/** 打开的文档读到了：切到它所在库的标签（别的环境的库不切，详情里会说明当前环境查不到它） */
function onDocLoaded(doc: KBDocument) {
  if (doc.environment === '') libTab.value = 'common'
  else if (doc.environment === props.scope.environment) libTab.value = 'env'
}
watch([selected, onlyDrafts, onlyOutdated], () => loadDocuments())
let searchTimer = 0
watch(query, () => {
  clearTimeout(searchTimer)
  searchTimer = window.setTimeout(() => loadDocuments(), 250)
})

// —— 地址栏：#/knowledge/12 打开文档 ——
function readHash() {
  const m = window.location.hash.match(/^#\/knowledge\/(\d+)/)
  if (m) {
    tab.value = 'docs'
    openDocId.value = Number(m[1])
    return
  }
  // #/knowledge?lib=common|env：从 SimpleOps Agent 跳来时指定打开哪个库
  const lib = window.location.hash.match(/^#\/knowledge\?lib=(env|common)/)
  if (lib) {
    tab.value = 'docs'
    libTab.value = lib[1] as 'env' | 'common'
    openDocId.value = null
    history.replaceState(null, '', '#/knowledge')
  }
}
function openDoc(id: number | null) {
  openDocId.value = id
  const hash = id ? `#/knowledge/${id}` : '#/knowledge'
  if (window.location.hash !== hash) history.replaceState(null, '', hash)
}
onMounted(() => {
  readHash()
  window.addEventListener('hashchange', readHash)
})
onBeforeUnmount(() => {
  window.removeEventListener('hashchange', readHash)
  window.clearTimeout(pollTimer)
  window.clearTimeout(searchTimer)
  window.clearTimeout(sourceTimer)
})

// —— 目录 ——
async function createFolder(parentId: number | null) {
  const name = window.prompt(parentId === null ? t('新目录的名字') : t('在「{folderPath}」下新建目录，名字：', { folderPath: folderPath(folders.value, parentId) }))
  if (!name?.trim()) return
  try {
    const folder = await createKBFolder(library.value, parentId, name.trim())
    await loadFolders()
    selected.value = folder.id
  } catch (e) {
    toast((e as Error).message)
  }
}

async function renameFolder(folder: KBFolder) {
  const name = window.prompt(t('新名字'), folder.name)
  if (!name?.trim() || name.trim() === folder.name) return
  try {
    await renameKBFolder(folder.id, name.trim())
    await loadFolders()
  } catch (e) {
    toast((e as Error).message)
  }
}

async function removeFolder(folder: KBFolder) {
  if (!window.confirm(t('删除目录「{name}」？\n下面的子目录一起删除，里面的文档进回收站（保留期内可以恢复）。', { name: folder.name }))) return
  try {
    const { documents_moved } = await deleteKBFolder(folder.id)
    toast(documents_moved ? t('已删除，{documents_moved} 篇文档进了回收站', { documents_moved }) : t('已删除'))
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  }
}

// —— 移动 ——
async function doMove(target: number | null) {
  const m = moving.value
  if (!m) return
  moving.value = null
  try {
    if (m.kind === 'doc') await moveKBDocument(m.id, target)
    else await moveKBFolder(m.id, target)
    toast(t('已移动到「{folderPath}」', { folderPath: folderPath(folders.value, target) }))
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  }
}

async function dropDocument(docId: number, folderId: number | null) {
  try {
    await moveKBDocument(docId, folderId)
    toast(t('已移动到「{folderPath}」', { folderPath: folderPath(folders.value, folderId) }))
    await loadDocuments()
  } catch (e) {
    toast((e as Error).message)
  }
}

// —— 列表里的快捷操作 ——
async function verify(doc: KBDocument) {
  try {
    await kbDocumentAction(doc.id, 'verify')
    toast(t('已标记「{title}」为核实', { title: doc.title }))
    await loadDocuments()
  } catch (e) {
    toast((e as Error).message)
  }
}

async function removeDoc(doc: KBDocument) {
  if (!window.confirm(t('删除「{title}」？删除后进回收站，保留期内可以恢复。', { title: doc.title }))) return
  try {
    await deleteKBDocument(doc.id)
    toast(t('已移到回收站'))
    await loadDocuments()
  } catch (e) {
    toast((e as Error).message)
  }
}

// —— 换库（只有管理员）——
async function doRelocate(environment: string) {
  const r = relocating.value
  if (!r) return
  relocating.value = null
  const to = libraryName(environment, props.environments)
  try {
    if (r.kind === 'doc') {
      await moveKBDocumentLibrary(r.id, environment)
      toast(t('已移到{to}', { to }))
      if (openDocId.value === r.id) openDoc(null)
    } else {
      const { documents_moved } = await moveKBFolderLibrary(r.id, environment)
      toast(t('已移到{to}（{documents_moved} 篇文档）', { to, documents_moved }))
    }
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  }
}

// —— Git 同步 ——
async function syncNow(src: KBGitSource) {
  try {
    await syncGitSource(src.id)
    toast(t('已开始同步「{name}」', { name: src.name }))
    await loadSources()
  } catch (e) {
    toast((e as Error).message)
  }
}

async function onGitSaved(src: KBGitSource, run: KBGitRun | null) {
  const created = !gitDialog.value?.source
  gitDialog.value = null
  toast(created ? (run ? t('已绑定，正在同步「{name}」', { name: src.name }) : t('已绑定「{name}」', { name: src.name })) : t('已保存'))
  await loadFolders()
  if (created) selected.value = src.folder_id
}

async function unbindGit(src: KBGitSource) {
  if (!window.confirm(t('解除「{name}」的 Git 绑定？\n文件夹「{folder}」变回普通文件夹，以后不再同步。', { name: src.name, folder: src.folder_name || '' }))) return
  const trash =
    src.documents > 0 &&
    window.confirm(t('同步来的 {n} 篇文档要一起移进回收站吗？\n确定：移进回收站（保留期内可以恢复）\n取消：留着，变成可以在页面上改的普通文档', { n: src.documents }))
  try {
    const { documents_trashed } = await deleteGitSource(src.id, trash)
    toast(trash ? t('已解除绑定，{n} 篇文档移进了回收站', { n: documents_trashed }) : t('已解除绑定，文档留在文件夹里'))
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  }
}

function openFromRuns(id: number) {
  runsFor.value = null
  openDoc(id)
}

function onCreated(doc: KBDocument) {
  showNew.value = false
  loadDocuments()
  openDoc(doc.id)
}
</script>

<template>
  <div class="page knowledge">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('知识库') }}</h2>
        <HelpTip :text="kbHelp.page" :label="t('知识库说明')" />
        <span class="muted">{{ scope.project_name || scope.project_id }} · {{ envLabel }}</span>
        <span class="spacer"></span>
        <template v-if="canWrite && tab === 'docs'">
          <button :disabled="!!selectedSource" :title="selectedSource ? t('这个文件夹从 Git 同步，不能在页面上新建') : ''" @click="showNew = true"><Icon name="plus" :size="14" /> {{ t('新建文档') }}</button>
          <button class="primary" :disabled="!!selectedSource" :title="selectedSource ? t('这个文件夹从 Git 同步，请把文件提交到仓库') : ''" @click="showUpload = true"><Icon name="upload" :size="14" /> {{ t('上传') }}</button>
        </template>
      </div>

      <div class="row libraries" role="tablist" :aria-label="t('选择库')">
        <button role="tab" :aria-selected="libTab === 'env'" class="lib" :class="{ active: libTab === 'env' }" @click="switchLibrary('env')">
          {{ libraryName(scope.environment, environments) }}
          <span class="muted small">{{ t('只有{envLabel}查得到', { envLabel }) }}</span>
        </button>
        <button role="tab" :aria-selected="libTab === 'common'" class="lib common" :class="{ active: libTab === 'common' }" @click="switchLibrary('common')">
          {{ t('项目通用库') }}
          <span class="muted small">{{ t('各环境都查得到') }}</span>
        </button>
        <HelpTip :text="kbHelp.libraries" :label="t('环境库和通用库')" />
      </div>
      <p v-if="libTab === 'common' && canOperate && !isAdmin" class="banner small">{{ t('项目通用库各环境都会查到，只有管理员能修改。只跟{envLabel}有关的资料请放进{v}。', { envLabel, v: libraryName(scope.environment, environments) }) }}</p>

      <div class="tabs">
        <button :class="{ active: tab === 'docs' }" @click="tab = 'docs'">{{ t('文档') }}</button>
        <button :class="{ active: tab === 'trash' }" @click="tab = 'trash'; openDoc(null)">{{ t('回收站') }}</button>
        <button :class="{ active: tab === 'eval' }" @click="tab = 'eval'; openDoc(null)">{{ t('检索测试与评估') }}</button>
        <button :class="{ active: tab === 'settings' }" @click="tab = 'settings'; openDoc(null)">{{ t('设置') }}</button>
      </div>

      <div v-if="tab === 'docs' && vectorMissing" class="banner small vector-hint">
        <Icon name="alert" :size="14" />
        <span>{{ t('还没配向量模型：现在只按关键词找资料，换个说法可能找不到。') }}<template v-if="!isAdmin">{{ t('请管理员在 设定 › 模型 里配好。') }}</template></span>
        <button v-if="isAdmin" class="small" @click="emit('openModels')">{{ t('去配置') }} <Icon name="arrow-right" :size="13" /></button>
      </div>
      <div v-if="tab === 'docs'" class="layout">
        <aside class="side">
          <FolderTree
            :folders="folders"
            :selected="selected"
            :editable="canWrite"
            :can-change-library="isAdmin"
            :sources="sources"
            :can-manage-git="isAdmin"
            @select="(s) => { selected = s; query = ''; openDoc(null) }"
            @bind-git="(f) => (gitDialog = { folder: f })"
            @edit-git="(src) => (gitDialog = { source: src })"
            @sync-git="syncNow"
            @git-runs="(src) => (runsFor = src)"
            @unbind-git="unbindGit"
            @create="createFolder"
            @rename="renameFolder"
            @move="(f) => (moving = { kind: 'folder', id: f.id, title: t('移动目录「{name}」', { name: f.name }), current: f.parent_id })"
            @change-library="(f) => (relocating = { kind: 'folder', id: f.id, title: t('把目录「{name}」移到其他库', { name: f.name }), current: f.environment })"
            @remove="removeFolder"
            @drop-document="dropDocument"
          />
        </aside>
        <section class="main-col">
          <DocumentDetail
            v-if="openDocId"
            :document-id="openDocId"
            :environments="environments"
            :current-environment="scope.environment"
            :retrieval="retrieval"
            @close="openDoc(null)"
            @changed="refresh"
            @loaded="onDocLoaded"
            @move="(d) => (moving = { kind: 'doc', id: d.id, title: t('移动「{title}」', { title: d.title }), current: d.folder_id })"
            @change-library="(d) => (relocating = { kind: 'doc', id: d.id, title: t('把《{title}》移到其他库', { title: d.title }), current: d.environment })"
          />
          <template v-else>
            <div class="row list-head">
              <strong class="list-title">{{ listTitle }}</strong>
              <span class="muted small">{{ t('{n} 篇', { n: documents.length }) }}</span>
              <span class="spacer"></span>
              <label class="check inline"><input v-model="onlyDrafts" type="checkbox" /> {{ t('只看草稿') }}</label>
              <label class="check inline"><input v-model="onlyOutdated" type="checkbox" /> {{ t('只看可能过期') }}</label>
              <input v-model="query" class="search" :placeholder="t('按标题搜索这个库')" />
            </div>
            <div v-if="selectedSource" class="banner git-banner small">
              <span class="badge" :class="selectedSource.running ? 'running' : runBadge(selectedSource.last_status).cls">{{ selectedSource.running ? t('同步中') : runBadge(selectedSource.last_status).label }}</span>
              <span class="git-text">
                {{ t('从 Git 同步：{name}（{line}）。内容只能在 Git 仓库里改，改完点“立即同步”或等定时同步。', { name: selectedSource.name, line: sourceLine(selectedSource) }) }}
                <template v-if="selectedSource.last_status === 'failed' && selectedSource.last_error"><br />{{ t('上次失败：{error}', { error: selectedSource.last_error }) }}</template>
              </span>
              <span class="spacer"></span>
              <button v-if="canWrite" class="small" :disabled="!!selectedSource.running" @click="syncNow(selectedSource)"><Icon name="refresh" :size="13" /> {{ t('立即同步') }}</button>
              <button class="small" @click="runsFor = selectedSource"><Icon name="clock" :size="13" /> {{ t('同步记录') }}</button>
            </div>
            <p v-if="error" class="banner error">{{ error }}</p>
            <DocumentList
              v-if="documents.length"
              :documents="documents"
              :folders="folders"
              :show-folder="selected === 'all' || query.trim() !== ''"
              :editable="canWrite"
              :can-change-library="isAdmin"
              :synced-folders="syncedFolders"
              @open="(d) => openDoc(d.id)"
              @move="(d) => (moving = { kind: 'doc', id: d.id, title: t('移动「{title}」', { title: d.title }), current: d.folder_id })"
              @change-library="(d) => (relocating = { kind: 'doc', id: d.id, title: t('把《{title}》移到其他库', { title: d.title }), current: d.environment })"
              @verify="verify"
              @remove="removeDoc"
            />
            <p v-else-if="!loading && !error && selectedSource && !query.trim() && !onlyDrafts && !onlyOutdated" class="muted empty">
              {{ selectedSource.running && !selectedSource.last_status ? t('正在第一次同步，同步完文档会出现在这里。') : t('这一层没有文档。同步来的文档按仓库里的目录放在子文件夹里。') }}
            </p>
            <p v-else-if="!loading && !error" class="muted empty">
              {{ query.trim() || onlyDrafts || onlyOutdated ? t('没有符合条件的文档。') : t('这里还没有文档。') }}
              <template v-if="canWrite && !query.trim()">{{ t('可以点右上角“上传”，选文件、整个文件夹或 zip 一次传上来。') }}</template>
            </p>
          </template>
        </section>
      </div>

      <TrashView v-else-if="tab === 'trash'" :library="library" :editable="canWrite" @changed="refresh" />
      <EvalView v-else-if="tab === 'eval'" :scope="scope" :library="library" :environments="environments" :editable="canOperate" />
      <KnowledgeSettings v-else @open-models="emit('openModels')" @saved="(r) => (retrieval = r)" />
    </div>

    <UploadDialog
      v-if="showUpload"
      :scope="scope"
      :library="library"
      :environments="environments"
      :folder-id="targetFolder"
      :folder-name="targetFolderName"
      @close="showUpload = false"
      @uploaded="refresh"
    />
    <NewDocumentDialog
      v-if="showNew"
      :scope="scope"
      :library="library"
      :environments="environments"
      :folder-id="targetFolder"
      :folder-name="targetFolderName"
      @close="showNew = false"
      @created="onCreated"
    />
    <MoveDialog
      v-if="moving"
      :title="moving.title"
      :folders="folders.filter((f) => !f.sync_source_id)"
      :current="moving.current"
      :exclude="moving.kind === 'folder' ? moving.id : undefined"
      @close="moving = null"
      @choose="doMove"
    />
    <GitSourceDialog
      v-if="gitDialog"
      :library="library"
      :environments="environments"
      :source="gitDialog.source"
      :folder="gitDialog.folder"
      @close="gitDialog = null"
      @saved="onGitSaved"
    />
    <SyncRunsDialog v-if="runsFor" :source="runsFor" @close="runsFor = null" @open-document="openFromRuns" @finished="refresh" />
    <LibraryMoveDialog
      v-if="relocating"
      :title="relocating.title"
      :kind="relocating.kind"
      :current="relocating.current"
      :environments="environments"
      @close="relocating = null"
      @choose="doRelocate"
    />
  </div>
</template>

<style scoped>
.knowledge .page-inner { max-width: var(--page-width-wide); }
.head { gap: 8px; margin-bottom: 12px; }
/* 没配向量模型的提示：一行字 + 右边“去配置” */
.vector-hint { display: flex; align-items: center; gap: 8px; }
.vector-hint > span { flex: 1; }
.vector-hint :deep(.icon) { color: var(--color-empty); flex: none; }
/* 两个库的标签：做成两块并排的按钮，选中的有强调色边框；通用库用提醒色，提示“各环境都会查到” */
.libraries { gap: 8px; margin-bottom: 12px; flex-wrap: wrap; }
.lib { display: flex; flex-direction: column; align-items: flex-start; gap: 2px; padding: 8px 14px; border: 1px solid var(--color-border); border-radius: var(--radius); background: var(--color-surface); font-weight: 500; }
.lib.active { border-color: var(--color-accent); background: var(--color-accent-soft); }
.lib.common.active { border-color: var(--color-empty); background: color-mix(in srgb, var(--color-empty) 12%, var(--color-surface)); }
.layout { display: flex; gap: 20px; align-items: flex-start; }
.side { width: 230px; flex: none; position: sticky; top: 0; max-height: calc(100vh - 200px); overflow: auto; }
.main-col { flex: 1; min-width: 0; }
.list-head { flex-wrap: wrap; margin-bottom: 10px; gap: 6px 12px; }
.list-title { font-size: 15px; }
.check.inline { margin-top: 0; }
.search { width: 220px; }
.empty { line-height: 1.7; }
.git-banner { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 10px; line-height: 1.6; }
.git-text { flex: 1 1 320px; min-width: 0; }
@media (max-width: 900px) {
  .layout { flex-direction: column; }
  .side { width: 100%; position: static; max-height: none; }
}
</style>
