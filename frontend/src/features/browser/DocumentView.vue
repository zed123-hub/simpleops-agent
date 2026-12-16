<!--
  在内置浏览器里显示知识库文档，高亮并滚动到被引用的位置。
  - 链接带版本（?v=2）时显示那一版：答复引用的是哪一版就看哪一版，文档后来改过会提示“现在是第 N 版”；
  - 文档删除后（在回收站里）仍然能看当时引用的那一版；
  - 上传的文件：默认“原样”显示原件并跳到引用的页、幻灯片、表格区域或代码行，“文字版”是入库检索的那份；
    原件里有敏感信息（文字版打过码）时，只读角色只能看文字版；
  - 文字版按 Markdown 显示。按片段分段渲染（片段不会切开代码块），被引用的那段加高亮。
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { getKBDocument, getKBVersion, getKBVersionDiagram, getKBVersionFile, getKBVersionSheet, kbVersionFilePath } from '../../api/endpoints'
import { ApiError, downloadFile, requestBytes } from '../../api/http'
import type { KBChunkRef, KBDocumentView, KBVersion, KBVersionFile } from '../../api/types'
import { openPage, type DocPage } from '../../shared/browser'
import { dateLocale, t } from '../../shared/i18n'
import { knowledgeLink, openKnowledgePlatform } from '../../shared/knowledgeLink'
import { renderDocument } from '../../shared/markdown'
import FilePreview from '../preview/FilePreview.vue'

const props = defineProps<{ page: DocPage }>()
const emit = defineEmits<{ loaded: [title: string] }>()

const doc = ref<KBDocumentView | null>(null) // 文档现在的样子；已删除时为空
const version = ref<KBVersion | null>(null) // 正在看的版本
const deleted = ref(false)
const error = ref('')
const body = ref<HTMLElement | null>(null)
const file = ref<KBVersionFile | null>(null) // 这一版的原件；没有原件时为空
const fileBlocked = ref('') // 不能看原件的原因（例如原件里有敏感信息、只读角色不能看）

/** 正在看的是不是文档现在显示的那一版（只有这一版有片段位置） */
const isShownVersion = computed(() => !!doc.value?.version && doc.value.version.version_no === version.value?.version_no)
const newerVersion = computed(() => {
  if (!doc.value || !version.value) return 0
  return doc.value.current_version_no > version.value.version_no ? doc.value.current_version_no : 0
})

interface Segment {
  key: string
  html: string
  highlight: boolean
}

/** 把原文切成几段渲染，被引用的那段高亮 */
const segments = computed<Segment[]>(() => {
  const content = version.value?.content ?? ''
  const lines = content.split('\n')
  const chunks: KBChunkRef[] = isShownVersion.value ? [...(doc.value?.chunks ?? [])].sort((a, b) => a.seq - b.seq) : []
  // 被引用段落的行号：优先用片段位置，旧版本用链接里带的行号。
  let start = props.page.startLine ?? 0
  let end = props.page.endLine ?? 0
  const cited = chunks.find((c) => c.seq === props.page.chunkSeq)
  if (cited) [start, end] = [cited.start_line, cited.end_line]

  // 切分点：每个片段的起始行（有片段时），或者被引用段落的前后（没有片段时）。
  const cuts = new Set<number>([1])
  if (chunks.length) chunks.forEach((c) => cuts.add(c.start_line))
  if (start > 0) {
    cuts.add(start)
    cuts.add(end + 1)
  }
  const sorted = [...cuts].filter((n) => n >= 1 && n <= lines.length).sort((a, b) => a - b)
  return sorted.map((from, i) => {
    const to = (sorted[i + 1] ?? lines.length + 1) - 1
    return {
      key: `${from}-${to}`,
      html: renderDocument(lines.slice(from - 1, to).join('\n')),
      highlight: start > 0 && from >= start && to <= Math.max(end, start),
    }
  })
})

/** 被引用的片段（只有文档现在显示的那一版有片段位置） */
const citedChunk = computed(() => (isShownVersion.value ? doc.value?.chunks?.find((c) => c.seq === props.page.chunkSeq) : undefined))
/** 原件里的引用位置：优先用片段记的，旧版本用链接里带的 */
const citedLocator = computed(() => citedChunk.value?.locator || props.page.locator || '')
/** Word 跳到引用段落所在的章节：取章节路径的最后一级 */
const citedHeading = computed(() => (citedChunk.value?.heading ?? '').split(' > ').pop() ?? '')
const citedLines = computed(() => ({
  start: citedChunk.value?.start_line ?? props.page.startLine ?? 0,
  end: citedChunk.value?.end_line ?? props.page.endLine ?? 0,
}))

const versionNo = computed(() => version.value?.version_no ?? 1)
const loadFile = () => requestBytes(kbVersionFilePath(props.page.documentId, versionNo.value))
const loadSheet = (sheet: string, first: number, limit: number) => getKBVersionSheet(props.page.documentId, versionNo.value, sheet, first, limit)
const loadDiagram = (page: number) => getKBVersionDiagram(props.page.documentId, versionNo.value, page)
function download() {
  const name = file.value?.source_name.split('/').pop() || doc.value?.title || 'file'
  return downloadFile(`${kbVersionFilePath(props.page.documentId, versionNo.value)}?download=1`, name)
}

/** 读这一版的原件信息：没有原件、或者不能看（403）时记下原因 */
async function loadFileInfo() {
  file.value = null
  fileBlocked.value = ''
  if (!version.value?.file_sha256) return
  try {
    file.value = await getKBVersionFile(props.page.documentId, version.value.version_no)
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) fileBlocked.value = t('{message}。下面是打码后的文字版。', { message: e.message })
    else if (!(e instanceof ApiError && e.status === 404)) fileBlocked.value = t('读取原件失败：{message}', { message: (e as Error).message })
  }
}

async function load() {
  error.value = ''
  deleted.value = false
  const { documentId, versionNo } = props.page
  try {
    doc.value = await getKBDocument(documentId)
  } catch (e) {
    // 文档在回收站里时只能按版本看（答复引用的那一版）。
    if (e instanceof ApiError && e.status === 404 && versionNo) {
      doc.value = null
      deleted.value = true
    } else {
      error.value = (e as Error).message
      return
    }
  }
  try {
    if (doc.value?.version && (!versionNo || versionNo === doc.value.version.version_no)) {
      version.value = doc.value.version
    } else {
      version.value = await getKBVersion(documentId, versionNo ?? doc.value?.current_version_no ?? 1)
    }
  } catch (e) {
    error.value = deleted.value ? t('这篇文档已经被彻底删除，看不到原文了。') : (e as Error).message
    return
  }
  emit('loaded', (doc.value?.display_name || doc.value?.title) ?? t('文档 #{documentId}', { documentId }))
  await loadFileInfo()
  await nextTick()
  body.value?.querySelector('.segment.highlight')?.scrollIntoView({ block: 'center' })
}

watch(() => props.page, load, { immediate: true })

function openLatest() {
  openPage({ kind: 'doc', documentId: props.page.documentId, chunkSeq: props.page.chunkSeq })
}

/** 在知识库平台里打开这篇文档（编辑、看历史版本）：新标签页，平台有自己的登录 */
function openInKnowledge() {
  openKnowledgePlatform(`#/knowledge/${props.page.documentId}`)
}

const dateText = (iso?: string | null) => (iso ? new Date(iso).toLocaleDateString(dateLocale) : t('从未'))
</script>

<template>
  <div class="doc-view">
    <p v-if="error" class="error-text pad">{{ error }}</p>
    <template v-else-if="version">
    <header class="doc-head">
      <h2>{{ (doc?.display_name || doc?.title) ?? t('文档 #{documentId}', { documentId: page.documentId }) }}</h2>
      <p class="meta muted small">
        <template v-if="doc">
          {{ t('负责人 {owner} · 最后核实 {date} ·', { owner: doc.owner || t('未指定'), date: dateText(doc.last_verified_at) }) }}
        </template>
        {{ t('第 {version_no} 版（{v}）', { version_no: version.version_no, v: new Date(version.created_at).toLocaleString(dateLocale) }) }}
        <a v-if="doc && (knowledgeLink.publicURL || knowledgeLink.inPlatform)" href="#" @click.prevent="openInKnowledge">{{ t('在知识库中打开') }}</a>
      </p>
      <p v-if="doc?.path" class="meta muted small source-path">{{ t('知识库路径：') }}<code>{{ doc.path }}</code></p>
      <p v-if="deleted" class="banner warn">{{ t('这篇文档已经删除（在回收站里），下面是答复引用时的第 {version_no} 版。', { version_no: version.version_no }) }}</p>
      <p v-else-if="newerVersion" class="banner warn">
        {{ t('这是答复引用时的第 {version_no} 版，文档现在已经更新到第 {newerVersion} 版。', { version_no: version.version_no, newerVersion }) }}
        <a href="#" @click.prevent="openLatest">{{ t('看最新版') }}</a>
      </p>
      <p v-if="doc?.status === 'draft'" class="banner warn">{{ t('这是草稿，还没有审核发布，Agent 检索不到它。') }}</p>
      <p v-if="doc?.outdated" class="banner warn">{{ t('超过核实周期没有核实，内容可能过期，请以实时查询结果为准。') }}</p>
    </header>
    <FilePreview
      class="preview"
      :kind="version.file_kind"
      :format="version.format || 'markdown'"
      :language="version.language"
      :content="version.content ?? ''"
      :locator="citedLocator"
      :quote="page.quote"
      :heading="citedHeading"
      :start-line="citedLines.start"
      :end-line="citedLines.end"
      :load-file="file ? loadFile : undefined"
      :load-sheet="file ? loadSheet : undefined"
      :load-diagram="file ? loadDiagram : undefined"
      :download="file ? download : undefined"
      :blocked="fileBlocked"
    >
      <template #text>
        <div ref="body" class="doc">
          <section
            v-for="seg in segments"
            :key="seg.key"
            class="segment markdown"
            :class="{ highlight: seg.highlight }"
            v-html="seg.html"
          ></section>
        </div>
      </template>
    </FilePreview>
    </template>
  </div>
</template>

<style scoped>
.source-path code { font-family: var(--font-mono); font-size: 12px; word-break: break-all; }
.doc-view { height: 100%; display: flex; flex-direction: column; background: var(--color-bg); }
.doc-head { padding: 12px 20px 4px; flex-shrink: 0; }
.preview { flex: 1; min-height: 0; }
.pad { padding: 16px 20px; }
.doc { min-height: 100%; padding: 12px 20px; background: var(--color-bg); }
h2 { margin: 0 0 4px; font-size: 18px; }
.meta { margin: 0 0 8px; }
.meta a { margin-left: 6px; }
.banner.warn { color: var(--color-empty); font-size: 13px; margin: 0 0 6px; }
.segment { margin: 6px 0; padding: 2px 10px; border-left: 3px solid transparent; border-radius: 0 var(--radius-sm) var(--radius-sm) 0; font-size: 14px; }
.segment.highlight { border-left-color: var(--color-accent); background: var(--color-accent-soft); }
</style>
