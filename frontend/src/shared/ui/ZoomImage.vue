<!--
  能放大缩小、拖动的图片：对话里的图片放大查看、知识库里的图片原样预览都用它。
    - 打开时按区域大小缩放（小图不放大）；
    - 滚轮以鼠标位置为中心缩放，按住拖动，双击在“适应”和“原始大小”之间切换；
    - 底部工具条：缩小、比例（点一下回到原始大小）、放大、适应。
  src 是 blob: 地址（图片要带着登录令牌取回来，见 shared/images.ts）。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { t } from '../i18n'
import Icon from './Icon.vue'

const props = withDefaults(defineProps<{ src: string; alt?: string; dark?: boolean }>(), { alt: t('图片'), dark: false })

const box = ref<HTMLElement | null>(null)
const natural = ref({ w: 0, h: 0 })
const scale = ref(1)
const pos = ref({ x: 0, y: 0 })
const fitted = ref(true) // 现在是不是“适应”状态（区域大小变了要跟着重新适应）
const MAX = 8

/** 适应区域的比例（小图不放大） */
function fitScale(): number {
  const el = box.value
  if (!el || !natural.value.w) return 1
  return Math.min(1, (el.clientWidth - 24) / natural.value.w, (el.clientHeight - 24) / natural.value.h)
}
const minScale = computed(() => Math.min(fitScale(), 0.1))

/** 把图片居中，按给定比例 */
function center(s: number) {
  const el = box.value
  if (!el) return
  scale.value = s
  pos.value = { x: (el.clientWidth - natural.value.w * s) / 2, y: (el.clientHeight - natural.value.h * s) / 2 }
}
function fit() {
  fitted.value = true
  center(fitScale())
}
function actual() {
  fitted.value = false
  center(1)
}

/** 以区域里的点 (cx, cy) 为中心缩放到 s */
function zoomAt(s: number, cx: number, cy: number) {
  s = Math.min(MAX, Math.max(minScale.value, s))
  const k = s / scale.value
  pos.value = { x: cx - (cx - pos.value.x) * k, y: cy - (cy - pos.value.y) * k }
  scale.value = s
  fitted.value = false
}
function zoomBy(factor: number) {
  const el = box.value
  if (el) zoomAt(scale.value * factor, el.clientWidth / 2, el.clientHeight / 2)
}

function onLoad(event: Event) {
  const img = event.target as HTMLImageElement
  natural.value = { w: img.naturalWidth, h: img.naturalHeight }
  fit()
}

function onWheel(event: WheelEvent) {
  const rect = box.value!.getBoundingClientRect()
  zoomAt(scale.value * (event.deltaY < 0 ? 1.15 : 1 / 1.15), event.clientX - rect.left, event.clientY - rect.top)
}

function onDblClick(event: MouseEvent) {
  const rect = box.value!.getBoundingClientRect()
  if (fitted.value && fitScale() < 1) zoomAt(1, event.clientX - rect.left, event.clientY - rect.top)
  else fit()
}

// 拖动
let drag: { x: number; y: number; px: number; py: number } | null = null
const dragging = ref(false)
function onPointerDown(event: PointerEvent) {
  if (event.button !== 0) return
  drag = { x: event.clientX, y: event.clientY, px: pos.value.x, py: pos.value.y }
  dragging.value = true
  ;(event.currentTarget as HTMLElement).setPointerCapture(event.pointerId)
}
function onPointerMove(event: PointerEvent) {
  if (!drag) return
  pos.value = { x: drag.px + event.clientX - drag.x, y: drag.py + event.clientY - drag.y }
}
function onPointerUp() {
  drag = null
  dragging.value = false
}

// 区域大小变了（窗口缩放、右侧面板拖宽）：适应状态下重新适应
let observer: ResizeObserver | null = null
onMounted(() => {
  observer = new ResizeObserver(() => fitted.value && natural.value.w && fit())
  if (box.value) observer.observe(box.value)
})
onBeforeUnmount(() => observer?.disconnect())
watch(
  () => props.src,
  async () => {
    natural.value = { w: 0, h: 0 }
    await nextTick()
  },
)

const percent = computed(() => `${Math.round(scale.value * 100)}%`)
const style = computed(() => ({
  width: `${natural.value.w}px`,
  height: `${natural.value.h}px`,
  transform: `translate(${pos.value.x}px, ${pos.value.y}px) scale(${scale.value})`,
  visibility: natural.value.w ? ('visible' as const) : ('hidden' as const),
}))

defineExpose({ zoomBy, fit, actual })
</script>

<template>
  <div
    ref="box"
    class="zoom-image"
    :class="{ dark, dragging }"
    @wheel.prevent="onWheel"
    @dblclick="onDblClick"
    @pointerdown="onPointerDown"
    @pointermove="onPointerMove"
    @pointerup="onPointerUp"
    @pointercancel="onPointerUp"
  >
    <img :src="src" :alt="alt" :style="style" draggable="false" @load="onLoad" />
    <div class="toolbar" @pointerdown.stop @dblclick.stop>
      <button class="icon" :title="t('缩小')" @click="zoomBy(1 / 1.25)"><Icon name="zoom-out" :size="16" /></button>
      <button class="plain percent" :title="t('原始大小（1:1）')" @click="actual">{{ percent }}</button>
      <button class="icon" :title="t('放大')" @click="zoomBy(1.25)"><Icon name="zoom-in" :size="16" /></button>
      <button class="icon" :title="t('适应窗口')" @click="fit"><Icon name="fit" :size="16" /></button>
    </div>
  </div>
</template>

<style scoped>
.zoom-image { position: relative; width: 100%; height: 100%; overflow: hidden; background: var(--color-surface-2); cursor: grab; touch-action: none; user-select: none; }
.zoom-image.dragging { cursor: grabbing; }
.zoom-image.dark { background: transparent; }
img { position: absolute; left: 0; top: 0; transform-origin: 0 0; max-width: none; background: #fff; box-shadow: 0 1px 4px rgba(0, 0, 0, 0.25); }
.toolbar { position: absolute; left: 50%; bottom: 12px; transform: translateX(-50%); display: flex; align-items: center; gap: 2px; padding: 3px 6px; border: 1px solid var(--color-border); border-radius: 999px; background: var(--color-surface); box-shadow: var(--shadow); cursor: default; }
.percent { min-width: 52px; font-size: 12px; font-variant-numeric: tabular-nums; }
</style>
