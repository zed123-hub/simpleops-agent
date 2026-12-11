<!--
  原件预览的外壳：顶部“原样 / 文字版”两个页签和“下载原件”按钮（设计见 docs/design/15“点开来源看原件”）。
    - Word、PPT、PDF 的原样在隔离 iframe 里画（OriginalFrame）；Excel 画成表格（SheetView）；代码带行号（CodeView）；
    - draw.io、Visio 没有“原样”，是按原图位置画的简图（DiagramView，页签叫“简图”）；
    - 文字版就是入库检索的那份（已经打码），能看出从文件里解析出了什么；原样显示不对时，文字版和原件都还在；
    - Markdown、纯文字只有文字版；在页面上编写的文档没有原件，不显示下载。
  知识库文档和聊天附件都用它，文字版怎么画由调用方通过 text 插槽决定（知识库要按片段高亮）。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { DiagramView as DiagramData, SheetView as SheetData } from '../../api/types'
import { t } from '../../shared/i18n'
import { kindLabel, parseLocator } from '../../shared/locator'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import type { ViewerKind } from '../../viewer/protocol'
import CodeView from './CodeView.vue'
import DiagramView from './DiagramView.vue'
import ImageView from './ImageView.vue'
import OriginalFrame from './OriginalFrame.vue'
import SheetView from './SheetView.vue'

const props = defineProps<{
  /** 原件类型（docparse 的 Kind），没有原件时为空 */
  kind: string
  /** 正文：markdown 或 code */
  format: string
  language?: string
  /** 文字版（代码视图也用它） */
  content: string
  /** 引用位置：原件里的位置、Word 的章节标题、文字版的行号 */
  locator?: string
  /** 答复里引用这条来源的那几句话（Excel 用它找出具体是哪几行） */
  quote?: string
  heading?: string
  startLine?: number
  endLine?: number
  loadFile?: () => Promise<ArrayBuffer>
  loadSheet?: (sheet: string, first: number, limit: number) => Promise<SheetData>
  loadDiagram?: (page: number) => Promise<DiagramData>
  download?: () => Promise<void>
  /** 不能看原件的原因（例如原件里有敏感信息、只读角色不能看），为空表示能看 */
  blocked?: string
}>()

type Tab = 'original' | 'text'
const viewerKinds = ['pdf', 'docx', 'pptx']

/** draw.io / Visio：“原样”是简图 */
const isDiagram = computed(() => props.kind === 'drawio' || props.kind === 'visio')
/** 这种文件有没有“原样”可看 */
const hasOriginal = computed(() => {
  if (props.blocked) return false
  if (props.format === 'code') return true
  if (viewerKinds.includes(props.kind)) return !!props.loadFile
  if (props.kind === 'xlsx') return !!props.loadSheet
  if (props.kind === 'image') return !!props.loadFile
  if (isDiagram.value) return !!props.loadDiagram
  return false
})

/** 代码的原样就是文字版（带行号），不用两个页签 */
const hasText = computed(() => props.format !== 'code')
const tab = ref<Tab>('original')
// 有原样就先看原样（原件信息是后取回来的，所以跟着 hasOriginal 变）
watch(hasOriginal, (yes) => (tab.value = yes ? 'original' : 'text'), { immediate: true })

const loc = computed(() => parseLocator(props.locator))
const viewerPage = computed(() => loc.value.page ?? loc.value.slide ?? 0)
const downloading = ref(false)

async function download() {
  if (!props.download || downloading.value) return
  downloading.value = true
  try {
    await props.download()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    downloading.value = false
  }
}
</script>

<template>
  <div class="file-preview">
    <div v-if="(hasOriginal && hasText) || download" class="bar">
      <template v-if="hasOriginal && hasText">
        <button v-if="isDiagram" class="seg" :class="{ on: tab === 'original' }" :title="t('按原图位置画的示意图：方框、文字和连线')" @click="tab = 'original'">{{ t('简图') }}</button>
        <button v-else class="seg" :class="{ on: tab === 'original' }" @click="tab = 'original'">{{ t('原样') }}</button>
        <button v-if="kind === 'image'" class="seg" :class="{ on: tab === 'text' }" :title="t('图片理解模型识别出的文字（已打码），模型看到的就是这段')" @click="tab = 'text'">{{ t('识别结果') }}</button>
        <button v-else-if="isDiagram" class="seg" :class="{ on: tab === 'text' }" :title="t('从文件里读出的节点、连线和文字（已打码），入库检索、给模型看的就是这份')" @click="tab = 'text'">{{ t('文字版') }}</button>
        <button v-else class="seg" :class="{ on: tab === 'text' }" :title="t('入库检索的文字（已打码）')" @click="tab = 'text'">{{ t('文字版') }}</button>
      </template>
      <span v-if="kind" class="muted small kind">{{ kindLabel(kind) }}</span>
      <span class="spacer"></span>
      <button v-if="download" class="plain small" :disabled="downloading" :title="t('下载上传时的原文件')" @click="download">
        <Icon name="download" :size="14" /> {{ downloading ? t('正在下载…') : t('下载原件') }}
      </button>
    </div>
    <p v-if="blocked" class="blocked small">{{ blocked }}</p>
    <div class="body">
      <template v-if="tab === 'original' && hasOriginal">
        <CodeView v-if="format === 'code'" :content="content" :language="language" :start-line="startLine" :end-line="endLine" />
        <SheetView v-else-if="kind === 'xlsx' && loadSheet" :load="loadSheet" :locator="loc" :quote="quote" />
        <ImageView v-else-if="kind === 'image' && loadFile" :load="loadFile" />
        <DiagramView v-else-if="isDiagram && loadDiagram" :load="loadDiagram" :page="viewerPage" />
        <OriginalFrame
          v-else-if="loadFile"
          :key="`${kind}-${viewerPage}-${heading}`"
          :kind="kind as ViewerKind"
          :load="loadFile"
          :page="viewerPage"
          :heading="heading ?? ''"
        />
      </template>
      <div v-else class="text-pane">
        <slot name="text" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.file-preview { height: 100%; display: flex; flex-direction: column; min-height: 0; }
.bar { display: flex; align-items: center; gap: 4px; padding: 6px 12px; border-bottom: 1px solid var(--color-border); background: var(--color-surface); flex-shrink: 0; }
.seg { padding: 3px 12px; font-size: 13px; border-radius: 999px; background: none; border: 1px solid transparent; }
.seg.on { background: var(--color-accent-soft); color: var(--color-accent); border-color: transparent; }
.kind { margin-left: 6px; }
.blocked { margin: 0; padding: 6px 12px; background: var(--color-surface-2); color: var(--color-empty); border-bottom: 1px solid var(--color-border); }
.body { flex: 1; min-height: 0; position: relative; }
.text-pane { height: 100%; overflow: auto; }
</style>
