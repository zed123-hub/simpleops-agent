<!--
  图片原件的“原样”视图（知识库里单独上传的图片、对话里发的图片，见 docs/design/18）。
  可以放大缩小、拖动（ZoomImage）：滚轮缩放，双击在适应和原始大小之间切换。
  图片通过已登录的请求取回来，再用 blob: 地址显示（CSP 只允许 blob: / data: 图片）。
-->
<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { t } from '../../shared/i18n'
import { imageURL } from '../../shared/images'
import ZoomImage from '../../shared/ui/ZoomImage.vue'

const props = defineProps<{ load: () => Promise<ArrayBuffer> }>()

const url = ref('')
const error = ref('')

async function show() {
  error.value = ''
  try {
    const next = imageURL(await props.load())
    URL.revokeObjectURL(url.value)
    url.value = next
  } catch (e) {
    error.value = (e as Error).message
  }
}
watch(() => props.load, show, { immediate: true })
onBeforeUnmount(() => URL.revokeObjectURL(url.value))
</script>

<template>
  <div class="image-view">
    <p v-if="error" class="muted small msg">{{ error }}</p>
    <ZoomImage v-else-if="url" :src="url" :alt="t('原件图片')" />
  </div>
</template>

<style scoped>
.image-view { height: 100%; background: var(--color-surface-2); }
.msg { margin: 20px; }
</style>
