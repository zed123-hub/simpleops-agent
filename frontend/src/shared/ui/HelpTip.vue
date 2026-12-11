<!--
  “?”提示：放在栏目名、页面标题后面的小问号。不知道这一栏填什么时，鼠标移上去或点一下就弹出说明。
    - 鼠标移上去 / 键盘选中：弹出，移开就收起；
    - 点一下：固定显示，再点一下、点别处或按 Esc 收起（手机上点按也能用）；
    - 说明文字集中写在各功能自己的 help.ts 里（例如 features/resources/help.ts），这里只负责显示；
      文字里用反引号包住的部分显示成代码（例如 `allowed_tools`），换行原样保留。
  弹出层用 Teleport 放到 body 下、按问号的位置定位，所以在弹窗、表格、可滚动区域里也不会被裁掉。
  页面上常驻的灰字只留三种：出错提示、当前状态、安全警告；其余说明都收进这里。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import { t } from '../i18n'

const props = defineProps<{
  /** 说明文字 */
  text: string
  /** 读屏软件念的名字，默认“说明” */
  label?: string
}>()

const open = ref(false)
/** 点过一下：固定显示，鼠标移开也不收起 */
const pinned = ref(false)
const button = ref<HTMLButtonElement | null>(null)
const popup = ref<HTMLElement | null>(null)
const style = ref<Record<string, string>>({})
const id = `help-${Math.random().toString(36).slice(2, 9)}`
let closeTimer = 0

/** 把说明拆成普通文字和代码两种片段（不用 v-html，说明里写什么都按文字显示） */
const parts = computed(() =>
  props.text.split('`').map((piece, index) => ({ code: index % 2 === 1, piece })),
)

/** 默认放在问号下方、和问号居中对齐；下方放不下就放上方，左右不超出窗口 */
async function place() {
  await nextTick()
  const anchor = button.value?.getBoundingClientRect()
  const box = popup.value
  if (!anchor || !box) return
  const width = box.offsetWidth
  const height = box.offsetHeight
  const left = Math.min(Math.max(8, anchor.left + anchor.width / 2 - width / 2), window.innerWidth - width - 8)
  let top = anchor.bottom + 6
  if (top + height > window.innerHeight - 8 && anchor.top - height - 6 > 8) top = anchor.top - height - 6
  style.value = { left: `${left}px`, top: `${top}px` }
}

function show() {
  window.clearTimeout(closeTimer)
  if (open.value) return
  open.value = true
  style.value = { left: '-9999px', top: '0px' } // 先放到看不见的地方量尺寸，再挪到正确位置
  place()
  window.addEventListener('keydown', onKey, true)
  window.addEventListener('mousedown', onOutside, true)
  window.addEventListener('scroll', hide, true)
  window.addEventListener('resize', hide)
}

function hide() {
  window.clearTimeout(closeTimer)
  open.value = false
  pinned.value = false
  window.removeEventListener('keydown', onKey, true)
  window.removeEventListener('mousedown', onOutside, true)
  window.removeEventListener('scroll', hide, true)
  window.removeEventListener('resize', hide)
}

/** 鼠标移开：稍等一下再收起，留时间把鼠标移进说明框（例如想选中复制里面的字） */
function leaveSoon() {
  if (pinned.value) return
  window.clearTimeout(closeTimer)
  closeTimer = window.setTimeout(hide, 150)
}

function toggle() {
  if (pinned.value) return hide()
  show()
  pinned.value = true
}

/** Esc 只收起提示，不让外面的弹窗一起关掉 */
function onKey(event: KeyboardEvent) {
  if (event.key !== 'Escape') return
  event.stopPropagation()
  hide()
  button.value?.focus()
}

function onOutside(event: MouseEvent) {
  const target = event.target as Node
  if (button.value?.contains(target) || popup.value?.contains(target)) return
  hide()
}

onBeforeUnmount(hide)
</script>

<template>
  <button
    ref="button"
    type="button"
    class="help-tip"
    :class="{ on: open }"
    :aria-label="label ?? t('说明')"
    :aria-expanded="open"
    :aria-describedby="open ? id : undefined"
    @click.prevent.stop="toggle"
    @mouseenter="show"
    @mouseleave="leaveSoon"
    @focus="show"
    @blur="leaveSoon"
  >?</button>
  <Teleport to="body">
    <div
      v-if="open"
      :id="id"
      ref="popup"
      class="help-pop"
      role="tooltip"
      :style="style"
      @mouseenter="show"
      @mouseleave="leaveSoon"
    >
      <template v-for="(part, index) in parts" :key="index"><code v-if="part.code">{{ part.piece }}</code><template v-else>{{ part.piece }}</template></template>
    </div>
  </Teleport>
</template>

<style scoped>
.help-tip {
  display: inline-flex; align-items: center; justify-content: center; flex: none;
  width: 15px; height: 15px; padding: 0; margin: 0 0 0 4px; vertical-align: middle;
  border: 1px solid var(--color-border-strong); border-radius: 50%; background: transparent;
  font-size: 10px; font-weight: 600; line-height: 1; color: var(--color-text-muted); cursor: help;
}
.help-tip:hover:not(:disabled), .help-tip.on { color: var(--color-accent); border-color: var(--color-accent); background: var(--color-accent-soft); }
.help-tip:focus-visible { outline: 2px solid var(--color-accent); outline-offset: 1px; }
.help-pop {
  position: fixed; z-index: 130; max-width: min(320px, calc(100vw - 16px)); padding: 8px 11px;
  background: var(--color-surface); color: var(--color-text); border: 1px solid var(--color-border-strong);
  border-radius: var(--radius-sm); box-shadow: var(--shadow);
  font-size: 12.5px; font-weight: 400; line-height: 1.6; white-space: pre-line; text-align: left; overflow-wrap: anywhere;
}
.help-pop code { font-size: 11.5px; background: var(--color-code-bg); padding: 0 4px; border-radius: 3px; }
</style>
