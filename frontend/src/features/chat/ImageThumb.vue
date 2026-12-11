<!--
  对话里的图片缩略图：用户消息上方显示，点一下放大查看。
  图片带着登录令牌取回来（shared/images.ts），取之前按记下的宽高先占好位置，消息列表不会跳。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import type { ChatAttachment } from '../../api/types'
import { t } from '../../shared/i18n'
import { attachmentImageURL } from '../../shared/images'
import Icon from '../../shared/ui/Icon.vue'

const props = withDefaults(defineProps<{ image: ChatAttachment; height?: number }>(), { height: 120 })
const emit = defineEmits<{ open: [] }>()

const url = ref('')
const failed = ref('')
onMounted(async () => {
  try {
    url.value = await attachmentImageURL(props.image.id)
  } catch (e) {
    failed.value = (e as Error).message
  }
})

/** 按原图比例算宽度（太扁、太窄的限制一下） */
const width = computed(() => {
  const { width: w, height: h } = props.image
  if (!w || !h) return props.height
  return Math.round(Math.min(Math.max((w / h) * props.height, 60), props.height * 2.6))
})
const title = computed(() => {
  const parts = [props.image.name]
  if (props.image.width) parts.push(`${props.image.width}×${props.image.height}`)
  if (props.image.described_by) parts.push(t('由 {described_by} 识别', { described_by: props.image.described_by }))
  else parts.push(t('发送时才识别'))
  return parts.join(' · ') + t('。点击放大查看')
})
</script>

<template>
  <button class="thumb" :style="{ width: `${width}px`, height: `${height}px` }" :title="failed || title" @click="emit('open')">
    <img v-if="url" :src="url" :alt="image.name" draggable="false" />
    <span v-else class="placeholder"><Icon name="image" :size="22" /></span>
  </button>
</template>

<style scoped>
.thumb { position: relative; padding: 0; border: 1px solid var(--color-border); border-radius: var(--radius); overflow: hidden; background: var(--color-surface-2); cursor: zoom-in; flex-shrink: 0; }
.thumb:hover { border-color: var(--color-accent); }
img { width: 100%; height: 100%; object-fit: cover; display: block; }
.placeholder { display: flex; align-items: center; justify-content: center; width: 100%; height: 100%; color: var(--color-text-muted); }
</style>
