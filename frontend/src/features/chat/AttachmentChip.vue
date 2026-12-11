<!--
  附件卡片：输入框上方（上传中、出错、可删除；粘贴生成的可以“撤销”改回文字）和用户消息上方（点击在右侧打开）都用它。
-->
<script setup lang="ts">
import { computed } from 'vue'
import { t } from '../../shared/i18n'
import { kindLabel, sizeText } from '../../shared/locator'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{
  name: string
  kind?: string
  size?: number
  lines?: number
  /** 打码的处数 */
  masked?: number
  /** 上传进度 0～1；undefined 表示不在上传 */
  progress?: number
  error?: string
  removable?: boolean
  /** 粘贴生成的附件：显示“撤销” */
  undoable?: boolean
  clickable?: boolean
  /** 图片的缩略图（blob: 地址）：有它时代替图标显示 */
  thumb?: string
}>()
const emit = defineEmits<{ open: []; remove: []; undo: [] }>()

const icon = computed(() =>
  props.kind === 'code'
    ? 'code'
    : props.kind === 'xlsx' || props.kind === 'csv'
      ? 'table'
      : props.kind === 'image'
        ? 'image'
        : props.kind === 'drawio' || props.kind === 'visio'
          ? 'diagram'
          : 'file',
)
const detail = computed(() => {
  if (props.error) return props.error
  if (props.progress !== undefined) {
    // 图片上传时只存图，点发送才识别，所以传完就好了
    if (props.thumb && props.progress >= 1) return t('正在保存…')
    return t('正在上传 {round}%', { round: Math.round(props.progress * 100) })
  }
  const parts = [kindLabel(props.kind)]
  if (props.lines) parts.push(t('{lines} 行', { lines: props.lines }))
  else if (props.size) parts.push(sizeText(props.size))
  if (props.masked) parts.push(t('已打码 {masked} 处', { masked: props.masked }))
  return parts.filter(Boolean).join(' · ')
})
</script>

<template>
  <div
    class="chip"
    :class="{ error: !!error, uploading: progress !== undefined, clickable }"
    :title="error || name"
    @click="clickable && emit('open')"
  >
    <img v-if="thumb" class="thumb" :src="thumb" alt="" />
    <span v-else class="icon"><Icon :name="icon" :size="16" /></span>
    <span class="text">
      <span class="name">{{ name }}</span>
      <span class="detail">{{ detail }}</span>
    </span>
    <button v-if="undoable && !error" class="plain mini" :title="t('撤销：把内容放回输入框')" @click.stop="emit('undo')"><Icon name="undo" :size="13" /> {{ t('撤销') }}</button>
    <button v-if="removable" class="plain mini" :title="t('去掉这个附件')" @click.stop="emit('remove')"><Icon name="x" :size="13" /></button>
    <span v-if="progress !== undefined" class="bar" :style="{ width: `${Math.round(progress * 100)}%` }"></span>
  </div>
</template>

<style scoped>
.chip { position: relative; display: inline-flex; align-items: center; gap: 8px; max-width: 280px; padding: 6px 8px 6px 6px; border: 1px solid var(--color-border); border-radius: var(--radius); background: var(--color-surface); overflow: hidden; text-align: left; }
.chip.clickable { cursor: pointer; }
.chip.clickable:hover { border-color: var(--color-accent); }
.chip.error { border-color: var(--color-error, #c0392b); }
.thumb { width: 30px; height: 30px; flex-shrink: 0; border-radius: var(--radius-sm); object-fit: cover; background: var(--color-surface-2); }
.icon { display: inline-flex; align-items: center; justify-content: center; width: 30px; height: 30px; flex-shrink: 0; border-radius: var(--radius-sm); background: var(--color-accent-soft); color: var(--color-accent); }
.text { display: flex; flex-direction: column; min-width: 0; line-height: 1.3; }
.name { font-size: 13px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.detail { font-size: 11.5px; color: var(--color-text-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.chip.error .detail { color: var(--color-error, #c0392b); white-space: normal; }
.mini { padding: 2px 4px; font-size: 12px; color: var(--color-text-muted); flex-shrink: 0; }
.mini:hover { color: var(--color-text); }
.bar { position: absolute; left: 0; bottom: 0; height: 2px; background: var(--color-accent); transition: width 0.2s; }
</style>
