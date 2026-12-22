<!--
  详情页顶部的窄栏（故障、任务、任务的一次运行共用）。
    平时：固定在上方的返回路径（“故障列表 / #12”），随时能点回列表；
    标题区滑出视野以后：路径后面接着显示标题（带展开箭头）、状态标签和操作按钮，一直看得到、点得到；
    概要面板：鼠标停在窄栏上（停一小会儿才弹出，路过不弹）展开，移开收起；
              点一下窄栏（按钮以外的地方，或标题）固定展开，移开也不收；再点一下、点页面别处或按 Esc 收起；
              触屏没有悬停：点窄栏展开 / 收起，点别处收起。滑回顶部、换了一条（resetKey 变了）时一律收起。

  用法：页面的滚动容器和标题区各放一个 ref 传进来，内容用插槽填：
    crumb   返回路径（参数 active：窄栏是否已经接上标题，可以借此把路径最后一节换成标题）
    title   标题（窄栏里一行省略，面板里显示全文）    title-extra  面板里标题后面的补充（如“等 3 条告警”）
    badges  状态标签（窄栏放不下时只在面板里显示）  actions  窄栏右边的操作按钮（用小按钮，宽度不够时只留图标）
    panel   面板正文（概要卡片等）
  宽度判断用容器查询 sticky-bar：900px 以下窄栏不放标签，760px 以下按钮只留图标（见各页面按钮组件的样式）。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, useSlots, watch } from 'vue'
import { t } from '../i18n'
import Icon from './Icon.vue'

const props = withDefaults(
  defineProps<{
    /** 页面的滚动容器 */
    scroller: HTMLElement | null
    /** 标题区（h2 和标签）：它的下沿滑到窄栏下面就算看不见了 */
    head: HTMLElement | null
    /** 内容载入了没有（没载入时只显示返回路径） */
    ready: boolean
    /** 换了一条（如路由里的编号）时收起面板 */
    resetKey?: unknown
    /** 面板底部“回到顶部”按钮的文字 */
    topLabel?: string
  }>(),
  { resetKey: undefined, topLabel: '' },
)
const slots = useSlots()
const panelId = useId()

const stuck = ref(false)
const pastHead = ref(false)
function onScroll() {
  const el = props.scroller
  if (!el) return
  stuck.value = el.scrollTop > 16
  // 窄栏约 40px 高：标题区的下沿滑到它下面就算看不见了
  pastHead.value = props.head != null && props.head.getBoundingClientRect().bottom < el.getBoundingClientRect().top + 40
}
watch(
  () => props.scroller,
  (el, old) => {
    old?.removeEventListener('scroll', onScroll)
    el?.addEventListener('scroll', onScroll, { passive: true })
    onScroll()
  },
  { immediate: true },
)
// 标题区刚出现（内容载入）或换了一条时重新算一次，不用等下一次滚动
watch(() => [props.head, props.resetKey], onScroll, { flush: 'post' })

/** 窄栏已经接上标题、状态和按钮 */
const active = computed(() => pastHead.value && props.ready)
const bar = ref<HTMLElement | null>(null)
const hovered = ref(false)
const pinned = ref(false)
const open = computed(() => active.value && (pinned.value || hovered.value))
let hoverTimer: number | undefined

function onEnter(event: PointerEvent) {
  if (event.pointerType !== 'mouse') return
  window.clearTimeout(hoverTimer)
  hoverTimer = window.setTimeout(() => (hovered.value = true), 150)
}
function onLeave(event: PointerEvent) {
  if (event.pointerType !== 'mouse') return
  window.clearTimeout(hoverTimer)
  hovered.value = false
}
function onRowClick(event: MouseEvent) {
  if (!active.value) return
  // 返回、各个操作按钮和链接各做各的，不算点窄栏
  if ((event.target as HTMLElement).closest('button:not(.bar-toggle), a')) return
  if (pinned.value) collapse()
  else pinned.value = true
}
function collapse() {
  window.clearTimeout(hoverTimer)
  pinned.value = false
  hovered.value = false
}
function onOutsidePointer(event: PointerEvent) {
  if (bar.value && !bar.value.contains(event.target as Node)) collapse()
}
function onKey(event: KeyboardEvent) {
  if (event.key === 'Escape') collapse()
}
/** 面板展开时才监听“点别处”和 Esc */
function listen(on: boolean) {
  if (on) {
    document.addEventListener('pointerdown', onOutsidePointer)
    document.addEventListener('keydown', onKey)
  } else {
    document.removeEventListener('pointerdown', onOutsidePointer)
    document.removeEventListener('keydown', onKey)
  }
}
watch(open, listen)
watch(active, (now) => {
  if (!now) collapse()
})
watch(() => props.resetKey, collapse)
onBeforeUnmount(() => {
  props.scroller?.removeEventListener('scroll', onScroll)
  listen(false)
  window.clearTimeout(hoverTimer)
})

function backToTop() {
  collapse()
  props.scroller?.scrollTo({ top: 0, behavior: 'smooth' })
}
</script>

<template>
  <nav ref="bar" class="crumb sticky" :class="{ stuck, bar: active, open, pinned }" @pointerenter="onEnter" @pointerleave="onLeave">
    <div class="bar-row" @click="onRowClick">
      <slot name="crumb" :active="active" />
      <template v-if="active">
        <button
          class="bar-toggle plain small"
          :aria-expanded="open"
          :aria-controls="panelId"
          :title="pinned ? t('收起概要') : t('展开概要（点一下固定，点别处收起）')"
        >
          <span class="bar-title"><slot name="title" /></span>
          <Icon name="chevron-down" :size="14" class="chevron" />
        </button>
        <span v-if="slots.badges" class="bar-badges"><slot name="badges" /></span>
        <span class="spacer"></span>
        <slot name="actions" />
      </template>
    </div>

    <!-- 展开的概要：标题全文、状态和页面给的正文 -->
    <div v-if="open" :id="panelId" class="bar-panel">
      <div class="panel-title">
        <strong><slot name="title" /></strong>
        <slot name="title-extra" />
      </div>
      <div v-if="slots.badges" class="panel-badges"><slot name="badges" /></div>
      <slot name="panel" />
      <div class="panel-foot">
        <span class="muted small">{{ pinned ? t('已固定：点窄栏、页面别处或按 Esc 收起') : t('点一下窄栏可以固定展开') }}</span>
        <span class="spacer"></span>
        <button class="plain small" @click="backToTop">{{ topLabel || t('回到顶部') }}</button>
      </div>
    </div>
  </nav>
</template>

<style scoped>
.crumb { margin-bottom: 10px; container: sticky-bar / inline-size; }
/* 窄栏两种状态（只有返回路径 / 带标题和按钮）一样高：高度一变，下面的内容跟着动，标题区会在“看得见 / 看不见”之间来回跳 */
.bar-row { display: flex; align-items: center; gap: 6px; min-width: 0; min-height: 30px; }
.bar-row :slotted(button) { flex: none; padding: 3px 8px; }
.bar-row :slotted(.muted) { flex: none; }
/* 返回路径里可以截短的一节（如任务名）：加 class="crumb-shrink" */
.bar-row :slotted(.crumb-shrink) { flex: 0 1 auto; min-width: 0; max-width: 30%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.crumb.bar .bar-row { cursor: pointer; }
.bar-toggle { display: inline-flex; align-items: center; gap: 4px; min-width: 0; max-width: 46%; padding: 3px 8px; font-weight: 600; }
.bar-title { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.chevron { flex: none; transition: transform 0.15s; }
.crumb.open .chevron { transform: rotate(180deg); }
.crumb.pinned .bar-toggle { color: var(--color-accent); }
.bar-badges { display: flex; gap: 6px; flex: none; }
.spacer { flex: 1; }
/* 展开的概要面板贴着窄栏下沿（中间不留缝，鼠标从窄栏移到面板不会收起） */
.bar-panel {
  position: absolute; left: 0; right: 0; top: 100%;
  max-height: min(60vh, 520px); overflow: auto;
  padding: 12px 16px; background: var(--color-surface);
  border: 1px solid var(--color-border); border-radius: 0 0 var(--radius-lg) var(--radius-lg); box-shadow: var(--shadow);
  cursor: auto;
}
.panel-title { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; margin-bottom: 6px; line-height: 1.5; overflow-wrap: anywhere; }
/* 窄栏里已经有状态标签时面板不重复；窄栏放不下标签时面板里显示 */
.panel-badges { display: none; gap: 6px; flex-wrap: wrap; margin-bottom: 10px; }
@container sticky-bar (max-width: 900px) {
  .bar-badges { display: none; }
  .panel-badges { display: flex; }
}
.panel-foot { display: flex; align-items: center; gap: 8px; margin-top: 12px; padding-top: 8px; border-top: 1px solid var(--color-border); }
</style>
