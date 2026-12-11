<!--
  draw.io / Visio 原件的“简图”视图（设计见 docs/design/20-流程图和拓扑图.md）。
    - 后端从文件里读出每页的节点和连线，按原图位置只画方框、文字和连线（SVG）；颜色、图标以原件为准；
    - 多页时顶部切换页；引用位置是“第 N 页”时直接打开那一页；
    - SVG 当图片显示（blob: 地址 + ZoomImage），能放大缩小、拖动，里面的东西不会执行。
-->
<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import type { DiagramView } from '../../api/types'
import { t } from '../../shared/i18n'
import ZoomImage from '../../shared/ui/ZoomImage.vue'

const props = defineProps<{
  load: (page: number) => Promise<DiagramView>
  /** 先打开第几页（从 1 开始，0 表示第一页） */
  page?: number
}>()

const view = ref<DiagramView | null>(null)
const url = ref('')
const error = ref('')
const loading = ref(false)

async function show(page: number) {
  loading.value = true
  error.value = ''
  try {
    const next = await props.load(page || 1)
    const nextURL = URL.createObjectURL(new Blob([next.svg], { type: 'image/svg+xml' }))
    URL.revokeObjectURL(url.value)
    url.value = nextURL
    view.value = next
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
watch(() => [props.load, props.page] as const, () => show(props.page ?? 1), { immediate: true })
onBeforeUnmount(() => URL.revokeObjectURL(url.value))
</script>

<template>
  <div class="diagram-view">
    <div v-if="view" class="bar small">
      <template v-if="view.pages.length > 1">
        <select v-if="view.pages.length > 6" class="pages-select" :value="view.page" :disabled="loading" @change="show(Number(($event.target as HTMLSelectElement).value))">
          <option v-for="(name, i) in view.pages" :key="i" :value="i + 1">{{ t('第 {v} 页：{name}', { v: i + 1, name }) }}</option>
        </select>
        <template v-else>
          <button
            v-for="(name, i) in view.pages"
            :key="i"
            class="page"
            :class="{ on: view.page === i + 1 }"
            :disabled="loading"
            :title="t('第 {v} 页', { v: i + 1 })"
            @click="show(i + 1)"
          >
            {{ name }}
          </button>
        </template>
      </template>
      <span class="muted">{{ t('{nodes} 个节点、{edges} 条连线', { nodes: view.nodes, edges: view.edges }) }}</span>
      <span class="spacer"></span>
      <span class="muted note" :title="t('从文件里读出的结构画的示意图：只画方框、文字和连线，颜色、图标、线的走向以原件为准；下载原件可以用 draw.io / Visio 打开')">
        {{ t('简图，样式以原件为准') }}
      </span>
    </div>
    <p v-if="error" class="muted small msg">{{ error }}</p>
    <div v-else-if="url" class="canvas">
      <ZoomImage :src="url" :alt="view ? t('第 {page} 页简图', { page: view.page }) : t('简图')" />
    </div>
  </div>
</template>

<style scoped>
.diagram-view { height: 100%; display: flex; flex-direction: column; background: var(--color-surface-2); }
.bar { display: flex; align-items: center; gap: 6px; padding: 6px 12px; border-bottom: 1px solid var(--color-border); background: var(--color-surface); flex-wrap: wrap; }
.page { flex: none; width: auto; padding: 2px 10px; border-radius: 999px; border: 1px solid var(--color-border); background: none; font-size: 12px; max-width: 160px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.page.on { background: var(--color-accent-soft); color: var(--color-accent); border-color: transparent; }
.pages-select { font-size: 12px; max-width: 240px; }
.spacer { flex: 1; }
.note { cursor: help; }
.canvas { flex: 1; min-height: 0; }
.msg { margin: 20px; }
</style>
