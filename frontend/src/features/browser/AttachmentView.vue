<!--
  在内置浏览器里显示聊天附件：原样（Word、PPT、PDF、Excel、代码）/ 文字版（发给模型的那份，已打码）/ 下载原件。
  从来源“附件 deploy.sh 第 20–48 行”点进来时，高亮这几行；原件有位置（PDF 第几页）时跳到那里。
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { attachmentFilePath, getAttachment, getAttachmentDiagram, getAttachmentSheet } from '../../api/endpoints'
import { downloadFile, requestBytes } from '../../api/http'
import type { ChatAttachment } from '../../api/types'
import type { AttachmentPage } from '../../shared/browser'
import { dateLocale, t } from '../../shared/i18n'
import { sizeText } from '../../shared/locator'
import { renderDocument } from '../../shared/markdown'
import FilePreview from '../preview/FilePreview.vue'

const props = defineProps<{ page: AttachmentPage }>()
const emit = defineEmits<{ loaded: [title: string] }>()

const att = ref<ChatAttachment | null>(null)
const error = ref('')
const body = ref<HTMLElement | null>(null)

/** 文字版按引用的行切成三段，中间那段高亮 */
const segments = computed(() => {
  const lines = (att.value?.content ?? '').split('\n')
  const start = props.page.startLine ?? 0
  const end = props.page.endLine ?? start
  if (!start) return [{ key: 'all', html: renderDocument(lines.join('\n')), highlight: false }]
  return [
    { key: 'before', html: renderDocument(lines.slice(0, start - 1).join('\n')), highlight: false },
    { key: 'cited', html: renderDocument(lines.slice(start - 1, end).join('\n')), highlight: true },
    { key: 'after', html: renderDocument(lines.slice(end).join('\n')), highlight: false },
  ].filter((s) => s.html.trim())
})

const maskedCount = computed(() => (att.value?.sensitive ?? []).filter((s) => s.masked).reduce((n, s) => n + s.count, 0))
const loadFile = () => requestBytes(attachmentFilePath(props.page.attachmentId))
const loadSheet = (sheet: string, first: number, limit: number) => getAttachmentSheet(props.page.attachmentId, sheet, first, limit)
const loadDiagram = (page: number) => getAttachmentDiagram(props.page.attachmentId, page)
const download = () => downloadFile(`${attachmentFilePath(props.page.attachmentId)}?download=1`, att.value?.name ?? props.page.name)

async function load() {
  error.value = ''
  try {
    att.value = await getAttachment(props.page.attachmentId)
    emit('loaded', att.value.name)
    await nextTick()
    body.value?.querySelector('.segment.highlight')?.scrollIntoView({ block: 'center' })
  } catch (e) {
    error.value = (e as Error).message
  }
}
watch(() => props.page, load, { immediate: true })
</script>

<template>
  <div class="att-view">
    <p v-if="error" class="error-text pad">{{ error }}</p>
    <template v-else-if="att">
      <header class="head">
        <h2>{{ att.name }}</h2>
        <p class="meta muted small">
          {{ t('聊天附件 · {v} · {line_count} 行 · {owner_name} 上传于 {v2}', { v: sizeText(att.size), line_count: att.line_count, owner_name: att.owner_name, v2: new Date(att.created_at).toLocaleString(dateLocale) }) }}
          <template v-if="maskedCount"> {{ t('· 文字版已打码 {maskedCount} 处', { maskedCount }) }}</template>
        </p>
        <p v-for="w in att.warnings ?? []" :key="w" class="warn small">{{ w }}</p>
      </header>
      <FilePreview
        class="preview"
        :kind="att.kind"
        :format="att.format"
        :language="att.language"
        :content="att.content ?? ''"
        :locator="page.locator"
        :quote="page.quote"
        :start-line="page.startLine"
        :end-line="page.endLine"
        :load-file="loadFile"
        :load-sheet="loadSheet"
        :load-diagram="loadDiagram"
        :download="download"
      >
        <template #text>
          <div ref="body" class="doc">
            <section v-for="seg in segments" :key="seg.key" class="segment markdown" :class="{ highlight: seg.highlight }" v-html="seg.html"></section>
          </div>
        </template>
      </FilePreview>
    </template>
  </div>
</template>

<style scoped>
.att-view { height: 100%; display: flex; flex-direction: column; background: var(--color-bg); }
.head { padding: 12px 20px 4px; flex-shrink: 0; }
.head h2 { margin: 0 0 4px; font-size: 18px; word-break: break-all; }
.meta { margin: 0 0 8px; }
.warn { margin: 0 0 6px; color: var(--color-empty); }
.preview { flex: 1; min-height: 0; }
.pad { padding: 16px 20px; }
.doc { min-height: 100%; padding: 12px 20px; }
.segment { margin: 6px 0; padding: 2px 10px; border-left: 3px solid transparent; border-radius: 0 var(--radius-sm) var(--radius-sm) 0; font-size: 14px; }
.segment.highlight { border-left-color: var(--color-accent); background: var(--color-accent-soft); }
</style>
