<!--
  从知识库挑范本的弹窗：本环境库或通用库，按目录或关键词找文档，勾选（一个阶段最多 10 篇）。
  范本只给 Agent 参考结构和写法，不照抄内容（见 backend/internal/devwork/prompt.go）。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { listKBDocuments, listKBFolders } from '../../api/endpoints'
import type { KBDocument, KBFolder, Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import Modal from '../../shared/ui/Modal.vue'

export interface PickedDoc {
  id: number
  title: string
}

const MAX = 10

const props = defineProps<{ scope: Scope; selected: PickedDoc[]; stageName: string }>()
const emit = defineEmits<{ close: []; done: [docs: PickedDoc[]] }>()

const library = ref<'env' | 'common'>('env')
const folderId = ref<number | 'all'>('all')
const query = ref('')
const folders = ref<KBFolder[]>([])
const docs = ref<KBDocument[]>([])
const loading = ref(false)
const error = ref('')
const picked = ref<PickedDoc[]>([...props.selected])

const lib = computed(() => ({ project_id: props.scope.project_id, environment: library.value === 'env' ? props.scope.environment : '' }))

/** 目录排成带缩进的下拉选项 */
const folderOptions = computed(() => {
  const out: { id: number; label: string }[] = []
  const walk = (parent: number | null, depth: number) => {
    for (const f of folders.value.filter((x) => x.parent_id === parent).sort((a, b) => a.name.localeCompare(b.name))) {
      out.push({ id: f.id, label: `${'\u00a0\u00a0\u00a0'.repeat(depth)}${f.name}` })
      walk(f.id, depth + 1)
    }
  }
  walk(null, 0)
  return out
})

async function loadFolders() {
  try {
    folders.value = (await listKBFolders(lib.value)).folders
  } catch {
    folders.value = []
  }
}

let seq = 0
async function loadDocs() {
  const mine = ++seq
  loading.value = true
  try {
    const res = await listKBDocuments(lib.value, {
      folderId: folderId.value === 'all' || query.value.trim() ? undefined : folderId.value,
      q: query.value,
    })
    if (mine !== seq) return
    docs.value = res.documents
    error.value = ''
  } catch (e) {
    if (mine === seq) error.value = (e as Error).message
  } finally {
    if (mine === seq) loading.value = false
  }
}

watch(library, () => {
  folderId.value = 'all'
  loadFolders()
  loadDocs()
}, { immediate: true })
watch(folderId, loadDocs)
let queryTimer: number | undefined
watch(query, () => {
  window.clearTimeout(queryTimer)
  queryTimer = window.setTimeout(loadDocs, 300)
})

const isPicked = (id: number) => picked.value.some((d) => d.id === id)
function toggle(doc: KBDocument) {
  if (isPicked(doc.id)) picked.value = picked.value.filter((d) => d.id !== doc.id)
  else if (picked.value.length < MAX) picked.value.push({ id: doc.id, title: doc.title })
}
const remove = (id: number) => (picked.value = picked.value.filter((d) => d.id !== id))
</script>

<template>
  <Modal :title="t('选择范本 · {stage}', { stage: stageName })" width="680px" @close="emit('close')">
    <p class="lead-line">{{ t('挑以前写过的同类文档，Agent 只参考结构和写法。一个阶段最多 {n} 篇。', { n: MAX }) }}</p>

    <div class="toolbar">
      <div class="seg" role="tablist">
        <button role="tab" :class="{ active: library === 'env' }" @click="library = 'env'">{{ t('本环境库') }}</button>
        <button role="tab" :class="{ active: library === 'common' }" @click="library = 'common'">{{ t('通用库') }}</button>
      </div>
      <select v-model="folderId" :disabled="!!query.trim()">
        <option value="all">{{ t('全部目录') }}</option>
        <option v-for="f in folderOptions" :key="f.id" :value="f.id">{{ f.label }}</option>
      </select>
      <input v-model="query" type="search" :placeholder="t('按标题或内容搜索')" />
    </div>

    <p v-if="error" class="banner error">{{ error }}</p>
    <div class="list">
      <label v-for="doc in docs" :key="doc.id" class="doc" :class="{ disabled: !isPicked(doc.id) && picked.length >= MAX }">
        <input type="checkbox" :checked="isPicked(doc.id)" :disabled="!isPicked(doc.id) && picked.length >= MAX" @change="toggle(doc)" />
        <span class="doc-title">{{ doc.title }}</span>
        <span v-if="doc.status === 'draft'" class="badge draft">{{ t('草稿') }}</span>
        <span class="muted small">#{{ doc.id }}</span>
      </label>
      <p v-if="!docs.length && !loading" class="muted empty">{{ t('这里没有文档。') }}</p>
    </div>

    <div class="picked">
      <span class="muted small">{{ t('已选 {n} 篇：', { n: picked.length }) }}</span>
      <span v-for="d in picked" :key="d.id" class="chip">
        {{ d.title }}
        <button class="plain small x" :title="t('移除')" @click="remove(d.id)">×</button>
      </span>
    </div>

    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" @click="emit('done', picked)">{{ t('确定') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.toolbar { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; margin-bottom: 10px; }
.toolbar select { max-width: 200px; }
.toolbar input { flex: 1; min-width: 160px; }
.seg { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; }
.seg button { border: none; border-radius: 0; padding: 5px 12px; background: transparent; color: var(--color-text-muted); }
.seg button + button { border-left: 1px solid var(--color-border); }
.seg button.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
.list { border: 1px solid var(--color-border); border-radius: var(--radius-sm); max-height: 320px; overflow: auto; }
.doc { display: flex; align-items: center; gap: 8px; padding: 7px 10px; border-bottom: 1px solid var(--color-border); cursor: pointer; font-size: 13.5px; }
.doc:last-child { border-bottom: none; }
.doc input { width: auto; }
.doc.disabled { opacity: 0.55; cursor: not-allowed; }
.doc-title { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.empty { padding: 18px; text-align: center; margin: 0; }
.picked { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; margin-top: 10px; }
.chip { display: inline-flex; align-items: center; gap: 2px; font-size: 12.5px; padding: 1px 2px 1px 8px; border-radius: var(--radius-sm); background: var(--color-surface-2); border: 1px solid var(--color-border); }
.x { padding: 0 6px; line-height: 1.4; }
</style>
