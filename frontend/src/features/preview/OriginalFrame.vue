<!--
  原样显示 Word、PPT、PDF：在隔离的 iframe（sandbox="allow-scripts"，没有同源权限）里打开预览页 viewer.html，
  这里带着登录令牌把原件取回来，用 postMessage 交给它画。预览页拿不到令牌，也碰不到 Agent 页面；
  文档里的链接不打开，外部图片不加载。
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { locale, t } from '../../shared/i18n'
import { darkActive } from '../../shared/theme'
import type { RenderMessage, ViewerKind, ViewerMessage } from '../../viewer/protocol'

const props = defineProps<{
  kind: ViewerKind
  /** 取原件内容（主页面带着令牌取） */
  load: () => Promise<ArrayBuffer>
  /** PDF 第几页、PPT 第几张，0 表示从头看 */
  page: number
  /** Word：引用段落所在的章节标题 */
  heading: string
}>()

const frame = ref<HTMLIFrameElement | null>(null)
// 预览页读不到这里的语言设置，用地址告诉它（见 src/viewer/text.ts）
const viewerSrc = locale === 'zh-CN' ? '/viewer.html' : `/viewer.html?lang=${locale}`
const status = ref(t('正在打开原件…'))
const failed = ref(false)
let sent = false

async function onMessage(event: MessageEvent) {
  // 只认这个 iframe 发来的消息。
  if (!frame.value || event.source !== frame.value.contentWindow) return
  const msg = event.data as ViewerMessage
  if (msg?.type === 'ready' && !sent) {
    sent = true // 每个 iframe 只交一次原件
    try {
      const data = await props.load()
      const render: RenderMessage = { type: 'render', kind: props.kind, data, page: props.page, heading: props.heading, dark: darkActive.value }
      // 预览页的来源是“null”，只能用 *；上面已经核对过消息来自这个 iframe。
      frame.value?.contentWindow?.postMessage(render, '*', [data])
      status.value = t('正在显示原件…')
    } catch (e) {
      failed.value = true
      status.value = (e as Error).message
    }
  } else if (msg?.type === 'rendered') {
    status.value = ''
  } else if (msg?.type === 'error') {
    failed.value = true
    status.value = msg.message
  }
}

onMounted(() => window.addEventListener('message', onMessage))
onBeforeUnmount(() => window.removeEventListener('message', onMessage))
</script>

<template>
  <div class="original">
    <iframe ref="frame" :src="viewerSrc" sandbox="allow-scripts" referrerpolicy="no-referrer" :title="t('原件预览')"></iframe>
    <p v-if="status" class="status" :class="{ error: failed }">{{ status }}</p>
  </div>
</template>

<style scoped>
.original { position: relative; height: 100%; }
iframe { width: 100%; height: 100%; border: none; display: block; background: var(--color-surface-2); }
.status { position: absolute; top: 12px; left: 50%; transform: translateX(-50%); margin: 0; padding: 4px 12px; border-radius: 999px; background: var(--color-surface); box-shadow: var(--shadow); font-size: 12.5px; color: var(--color-text-muted); max-width: 80%; }
.status.error { color: var(--color-error, #c0392b); border-radius: var(--radius); }
</style>
