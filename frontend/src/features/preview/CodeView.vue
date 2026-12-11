<!--
  代码、脚本原样显示：带行号和语法高亮，引用的几行高亮并滚到那里。
  语法高亮（highlight.js）第一次用到时才下载；文件太大时只高亮前一部分，免得页面卡住。
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { t } from '../../shared/i18n'

const props = defineProps<{ content: string; language?: string; startLine?: number; endLine?: number }>()

const MAX_LINES = 20000 // 一次最多画这么多行，再多只画引用位置附近
const HIGHLIGHT_BYTES = 300 * 1024 // 超过这么大不做语法高亮
const body = ref<HTMLElement | null>(null)
const html = ref<string[] | null>(null) // 每行高亮后的 HTML；还没高亮时为空

const lines = computed(() => props.content.split('\n'))
/** 画哪几行：太长时只画引用位置前后 */
const window_ = computed(() => {
  const total = lines.value.length
  if (total <= MAX_LINES) return { from: 1, to: total }
  const center = props.startLine || 1
  const from = Math.max(1, center - MAX_LINES / 2)
  return { from, to: Math.min(total, from + MAX_LINES - 1) }
})
const shown = computed(() => {
  const { from, to } = window_.value
  return lines.value.slice(from - 1, to).map((text, i) => ({ no: from + i, text }))
})

function cited(no: number) {
  return !!props.startLine && no >= props.startLine && no <= (props.endLine || props.startLine)
}

async function highlight() {
  html.value = null
  if (!props.language || props.content.length > HIGHLIGHT_BYTES) return
  const { highlightLines } = await import('./highlight')
  html.value = await highlightLines(lines.value, props.language)
}

watch(
  () => [props.content, props.language],
  async () => {
    await highlight()
    await nextTick()
    body.value?.querySelector('.line.cited')?.scrollIntoView({ block: 'center' })
  },
  { immediate: true },
)
watch(
  () => [props.startLine, props.endLine],
  async () => {
    await nextTick()
    body.value?.querySelector('.line.cited')?.scrollIntoView({ block: 'center' })
  },
)
</script>

<template>
  <div ref="body" class="code-view">
    <p v-if="window_.from > 1 || window_.to < lines.length" class="note small muted">
      {{ t('文件有 {v} 行，这里只显示第 {from}–{to} 行，完整内容请下载原件。', { v: lines.length.toLocaleString(), from: window_.from, to: window_.to }) }}
    </p>
    <div v-for="line in shown" :key="line.no" class="line" :class="{ cited: cited(line.no) }">
      <span class="no">{{ line.no }}</span>
      <code v-if="html" class="text" v-html="html[line.no - 1] || ' '"></code>
      <code v-else class="text">{{ line.text || ' ' }}</code>
    </div>
  </div>
</template>

<style scoped>
.code-view { height: 100%; overflow: auto; background: var(--color-code-bg, var(--color-surface-2)); font-family: var(--font-mono); font-size: 12.5px; line-height: 1.6; padding: 8px 0; }
.note { margin: 0 12px 6px; font-family: var(--font-sans, inherit); }
.line { display: flex; min-width: max-content; }
.line.cited { background: var(--color-accent-soft); box-shadow: inset 3px 0 0 var(--color-accent); }
.no { flex-shrink: 0; width: 56px; padding-right: 12px; text-align: right; color: var(--color-text-faint, #999); user-select: none; }
.text { white-space: pre; padding-right: 16px; background: none; }
/* 语法高亮的颜色（highlight.js 的类名），浅色、深色主题各一套 */
.code-view { --hl-keyword: #a626a4; --hl-string: #50a14f; --hl-number: #986801; --hl-comment: #a0a1a7; --hl-title: #4078f2; --hl-attr: #c18401; --hl-meta: #e45649; }
:global([data-theme='dark']) .code-view { --hl-keyword: #c678dd; --hl-string: #98c379; --hl-number: #d19a66; --hl-comment: #7f848e; --hl-title: #61afef; --hl-attr: #e5c07b; --hl-meta: #e06c75; }
.text :deep(.hljs-keyword), .text :deep(.hljs-built_in), .text :deep(.hljs-selector-tag), .text :deep(.hljs-type) { color: var(--hl-keyword); }
.text :deep(.hljs-string), .text :deep(.hljs-regexp), .text :deep(.hljs-addition) { color: var(--hl-string); }
.text :deep(.hljs-number), .text :deep(.hljs-literal), .text :deep(.hljs-symbol) { color: var(--hl-number); }
.text :deep(.hljs-comment), .text :deep(.hljs-quote) { color: var(--hl-comment); font-style: italic; }
.text :deep(.hljs-title), .text :deep(.hljs-function), .text :deep(.hljs-section) { color: var(--hl-title); }
.text :deep(.hljs-attr), .text :deep(.hljs-attribute), .text :deep(.hljs-variable), .text :deep(.hljs-template-variable), .text :deep(.hljs-params) { color: var(--hl-attr); }
.text :deep(.hljs-meta), .text :deep(.hljs-deletion), .text :deep(.hljs-tag), .text :deep(.hljs-name) { color: var(--hl-meta); }
</style>
