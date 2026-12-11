<!--
  在右侧内置浏览器里只读显示 SimpleOps 官方文档（使用手册）的一页（设计见 docs/design/17）。
  - 正文由后端按程序版本取（GitHub 或安装包副本），和 Agent 查到的是同一份；
  - 顶部一直提示“这是 SimpleOps 的使用说明，不是你环境里的资料”，手册里的主机、IP 都是示例；
  - “在 GitHub 打开”用系统浏览器打开原文（GitHub 不允许被内嵌显示）；没配网上地址时不显示；
  - 手册页之间的链接（chat.md）在这里接着打开，外部链接用系统浏览器打开；
  - 带小节时滚动到那一节并短暂高亮。
-->
<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { getProductDocPage } from '../../api/endpoints'
import type { ProductDocPage } from '../../api/types'
import { openExternal, openPage, type ManualPage } from '../../shared/browser'
import { t, tb } from '../../shared/i18n'
import { renderDocument } from '../../shared/markdown'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{ page: ManualPage }>()
const emit = defineEmits<{ loaded: [title: string, url: string] }>()

const doc = ref<ProductDocPage | null>(null)
const error = ref('')
const body = ref<HTMLElement | null>(null)

/** 正文：顶部已经显示了标题，去掉正文开头的一级标题，免得重复 */
const html = computed(() => (doc.value ? renderDocument(doc.value.content.replace(/^\s*# [^\n]*\n/, '')) : ''))
/** 原文按钮的文字：GitHub 上的写“在 GitHub 打开”，镜像、公司 Git 服务器写“在浏览器打开” */
const openLabel = computed(() => {
  try {
    return new URL(doc.value?.url ?? '').hostname.endsWith('github.com') ? t('在 GitHub 打开') : t('在浏览器打开')
  } catch {
    return t('在浏览器打开')
  }
})

onMounted(async () => {
  try {
    doc.value = await getProductDocPage(props.page.page)
    emit('loaded', doc.value.name === 'index' ? t('目录') : doc.value.title, doc.value.url ?? '')
    await nextTick()
    if (props.page.section) scrollToSection(props.page.section)
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
    emit('loaded', props.page.page, '')
  }
})

/** 滚动到标题包含 section 的小节，短暂高亮 */
function scrollToSection(section: string) {
  const target = [...(body.value?.querySelectorAll('h2, h3, h4') ?? [])].find((h) => h.textContent?.includes(section))
  if (!target) return
  target.scrollIntoView({ block: 'start' })
  target.classList.add('flash')
  setTimeout(() => target.classList.remove('flash'), 1600)
}

/** 手册里的链接：同目录的 xxx.md 在这里打开，#小节 在本页滚动，网址用系统浏览器打开 */
function onClick(event: MouseEvent) {
  const anchor = (event.target as HTMLElement).closest('a')
  const href = anchor?.getAttribute('href')
  if (!anchor || !href) return
  event.preventDefault()
  const page = href.match(/^(?:\.\/)?([a-z0-9][a-z0-9-]*)\.md(?:#(.*))?$/i)
  if (page) {
    openPage({ kind: 'manual', page: page[1].toLowerCase(), section: page[2] ? decodeURIComponent(page[2]) : undefined })
  } else if (href.startsWith('#')) {
    scrollToSection(decodeURIComponent(href.slice(1)))
  } else if (/^https?:\/\//i.test(href)) {
    openExternal(href)
  }
}
</script>

<template>
  <div class="manual-view">
    <p v-if="error" class="error-text pad">{{ t('取不到这一页官方文档：{error}', { error }) }}</p>
    <template v-else-if="doc">
      <header class="head">
        <div class="title-row">
          <h2>{{ doc.name === 'index' ? t('SimpleOps 使用手册') : doc.title }}</h2>
          <button v-if="doc.url" class="small open" :title="doc.url" @click="openExternal(doc.url)">
            {{ openLabel }} <Icon name="external" :size="13" />
          </button>
        </div>
        <p class="meta muted small">
          {{ t('SimpleOps 官方文档 · {version} · {source_label}', { version: doc.version, source_label: tb(doc.source_label) }) }}
          <a v-if="doc.name !== 'index'" href="#" @click.prevent="openPage({ kind: 'manual', page: 'index' })">{{ t('目录') }}</a>
        </p>
        <p class="banner notice small">
          <Icon name="book" :size="13" />
          {{ t('这是 SimpleOps 的使用说明，不是你环境里的资料：里面的主机、IP、配置都是示例。') }}
        </p>
      </header>
      <div ref="body" class="doc markdown" @click="onClick" v-html="html"></div>
    </template>
    <p v-else class="muted pad">{{ t('正在读取…') }}</p>
  </div>
</template>

<style scoped>
.manual-view { height: 100%; display: flex; flex-direction: column; background: var(--color-bg); }
.head { padding: 12px 20px 4px; flex-shrink: 0; border-bottom: 1px solid var(--color-border); }
.title-row { display: flex; align-items: center; gap: 8px; }
h2 { margin: 0; font-size: 18px; flex: 1; min-width: 0; }
.open { flex: none; display: inline-flex; align-items: center; gap: 4px; }
.meta { margin: 4px 0 8px; }
.meta a { margin-left: 6px; }
.notice { display: flex; align-items: center; gap: 6px; margin: 0 0 8px; padding: 6px 10px; border-radius: var(--radius-sm); background: var(--color-accent-soft); color: var(--color-text); }
.doc { flex: 1; min-height: 0; overflow: auto; padding: 12px 20px 24px; font-size: 14px; }
.doc :deep(td:first-child), .doc :deep(th:first-child) { white-space: nowrap; }
.doc :deep(.flash) { background: var(--color-accent-soft); border-radius: var(--radius-sm); }
.pad { padding: 16px 20px; }
</style>
