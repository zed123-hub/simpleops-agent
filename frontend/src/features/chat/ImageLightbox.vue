<!--
  对话里的图片放大查看：铺满窗口，图片可以缩放、拖动；同一条提问里有几张图时左右切换。
  右侧“识别结果”是图片理解模型识别出的文字：对话模型看不到图片本身，看到的就是这段（已经按敏感信息规则打码）。
  Esc 关闭，← → 切换，+ - 缩放，0 适应。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { attachmentFilePath, getAttachment } from '../../api/endpoints'
import { downloadFile } from '../../api/http'
import type { ChatAttachment } from '../../api/types'
import { t } from '../../shared/i18n'
import { attachmentImageURL } from '../../shared/images'
import { renderDocument } from '../../shared/markdown'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import ZoomImage from '../../shared/ui/ZoomImage.vue'

const props = defineProps<{ images: ChatAttachment[]; start: number }>()
const emit = defineEmits<{ close: [] }>()

const index = ref(props.start)
const current = computed(() => props.images[index.value])
const url = ref('')
const error = ref('')
const showText = ref(true)
const texts = ref(new Map<number, string>())
const zoom = ref<InstanceType<typeof ZoomImage> | null>(null)

async function load() {
  const att = current.value
  url.value = ''
  error.value = ''
  try {
    url.value = await attachmentImageURL(att.id)
  } catch (e) {
    error.value = (e as Error).message
  }
  if (!texts.value.has(att.id)) {
    try {
      const full = await getAttachment(att.id)
      texts.value.set(att.id, full.content ?? '')
    } catch {
      texts.value.set(att.id, '')
    }
  }
}
watch(index, load, { immediate: true })

const textHtml = computed(() => renderDocument(texts.value.get(current.value.id) ?? ''))
const sizeText = computed(() => (current.value.width ? `${current.value.width}×${current.value.height}` : ''))

function go(step: number) {
  const n = props.images.length
  if (n > 1) index.value = (index.value + step + n) % n
}

async function download() {
  try {
    await downloadFile(`${attachmentFilePath(current.value.id)}?download=1`, current.value.name)
  } catch (e) {
    toast((e as Error).message)
  }
}

function onKey(event: KeyboardEvent) {
  if (event.key === 'Escape') emit('close')
  else if (event.key === 'ArrowLeft') go(-1)
  else if (event.key === 'ArrowRight') go(1)
  else if (event.key === '+' || event.key === '=') zoom.value?.zoomBy(1.25)
  else if (event.key === '-') zoom.value?.zoomBy(1 / 1.25)
  else if (event.key === '0') zoom.value?.fit()
}
onMounted(() => window.addEventListener('keydown', onKey))
onBeforeUnmount(() => window.removeEventListener('keydown', onKey))
</script>

<template>
  <div class="lightbox" role="dialog" :aria-label="t('查看图片')">
    <header>
      <span class="name" :title="current.name">{{ current.name }}</span>
      <span class="muted small">{{ [sizeText, images.length > 1 ? `${index + 1} / ${images.length}` : ''].filter(Boolean).join(' · ') }}</span>
      <span class="spacer"></span>
      <button class="plain small" :class="{ on: showText }" :title="t('图片理解模型识别出的文字（对话模型看到的就是这段）')" @click="showText = !showText">
        <Icon name="file" :size="14" /> {{ t('识别结果') }}
      </button>
      <button class="plain small" :title="t('下载原图')" @click="download"><Icon name="download" :size="14" /> {{ t('下载') }}</button>
      <button class="icon close" :title="t('关闭（Esc）')" @click="emit('close')"><Icon name="x" /></button>
    </header>
    <div class="body">
      <div class="stage">
        <p v-if="error" class="msg">{{ error }}</p>
        <ZoomImage v-else-if="url" ref="zoom" :src="url" :alt="current.name" dark />
        <button v-if="images.length > 1" class="nav prev" :title="t('上一张（←）')" @click="go(-1)"><Icon name="arrow-left" /></button>
        <button v-if="images.length > 1" class="nav next" :title="t('下一张（→）')" @click="go(1)"><Icon name="arrow-right" /></button>
      </div>
      <aside v-if="showText" class="text">
        <p class="muted small note">
          {{ t('对话模型看不到图片本身，看到的是图片理解模型') }}<template v-if="current.described_by">{{ t('（{described_by}）', { described_by: current.described_by }) }}</template>{{ t('识别出的这段文字。') }}
        </p>
        <div v-if="texts.get(current.id)" class="doc" v-html="textHtml"></div>
        <p v-else-if="!current.described_by" class="muted small">{{ t('还没识别：图片在发送时才交给图片理解模型（带上你这句问话），没发出去的图不花 token。') }}</p>
        <p v-else class="muted small">{{ t('正在读取识别结果…') }}</p>
      </aside>
    </div>
  </div>
</template>

<style scoped>
.lightbox { position: fixed; inset: 0; z-index: 60; display: flex; flex-direction: column; background: rgba(12, 12, 14, 0.92); color: #eee; }
header { display: flex; align-items: center; gap: 10px; padding: 8px 12px; }
header .name { font-size: 14px; max-width: 40vw; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
header .muted { color: #aaa; }
header button { color: #ddd; }
header button:hover, header button.on { color: #fff; background: rgba(255, 255, 255, 0.12); }
.spacer { flex: 1; }
.body { flex: 1; display: flex; min-height: 0; }
.stage { position: relative; flex: 1; min-width: 0; }
.msg { margin: 40px; color: #ccc; }
.nav { position: absolute; top: 50%; transform: translateY(-50%); width: 40px; height: 40px; border-radius: 50%; display: inline-flex; align-items: center; justify-content: center; color: #fff; background: rgba(255, 255, 255, 0.14); border: none; }
.nav:hover { background: rgba(255, 255, 255, 0.26); }
.prev { left: 14px; }
.next { right: 14px; }
.text { width: min(420px, 36vw); overflow: auto; padding: 12px 16px 20px; background: var(--color-surface); color: var(--color-text); border-left: 1px solid var(--color-border); }
.note { margin: 0 0 10px; }
.doc { font-size: 13.5px; line-height: 1.65; }
.doc :deep(pre) { white-space: pre-wrap; }
</style>
