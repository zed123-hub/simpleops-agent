// 右侧“内置浏览器”的状态（全局共享，任何组件都可以打开链接）。
//
// 它能显示三种页面：
//   - 网页：用 iframe 显示，例如证据里的 Grafana 图表链接；
//   - 知识库原文：来源里的 /knowledge/3?v=2#chunk-4 这类链接（第 3 篇文档的第 2 版、第 4 段），
//     显示文档并高亮被引用的段落；不带 ?v= 时显示当前版本；上传的文件可以看原样；
//   - 聊天附件：消息里的附件卡片、来源里的“附件 deploy.sh 第 20–48 行”。
//   - SimpleOps 官方文档：来源里的官方文档、头像菜单的“使用手册”（没配 GitHub 地址时）。
//     GitHub 禁止被 iframe 内嵌，所以由后端取正文在这里只读显示，原文在系统浏览器打开。
//
// 面板上方可以有几个页签（见 shared/panel.ts）：“来源”就是这个浏览器，“记忆”“协作”等由各功能注册。
// 只有“来源”一个页签时不显示页签栏，和以前一样。
//
// 前进 / 后退记录的是“在 Agent 页面里打开过的地址”。iframe 里网页自己的跳转属于别的网站，
// 浏览器出于安全原因不允许我们读取，所以不在记录里。

import { computed, reactive } from 'vue'
import { copyText } from './clipboard'

/**
 * 知识库原文页：versionNo 不填表示当前版本；startLine/endLine 是被引用段落的行号
 * （旧版本的片段可能已经清理掉了，靠行号也能高亮）。
 */
export interface DocPage {
  kind: 'doc'
  documentId: number
  chunkSeq: number
  versionNo?: number
  startLine?: number
  endLine?: number
  /** 原件里的位置（page=3、slide=7……），旧版本没有片段位置时靠它跳转 */
  locator?: string
  /** 答复里引用这条来源的那几句话：Excel 里按它找出具体是哪几行（见 shared/quote.ts） */
  quote?: string
}

/** 聊天附件页：显示附件（原样 / 文字版），高亮引用的几行 */
export interface AttachmentPage {
  kind: 'attachment'
  attachmentId: number
  name: string
  startLine?: number
  endLine?: number
  locator?: string
  /** 同 DocPage.quote */
  quote?: string
}

/** 官方文档页：page 是目录里的页名（index 是目录），section 是要滚动到的小节 */
export interface ManualPage {
  kind: 'manual'
  page: string
  section?: string
}

export type BrowserPage = { kind: 'web'; url: string } | DocPage | AttachmentPage | ManualPage

/** “来源”页签（就是这个浏览器）的编号 */
export const SOURCES_TAB = 'sources'

const state = reactive({
  visible: false,
  history: [] as BrowserPage[],
  index: -1,
  reloadKey: 0, // 改变它会让 iframe 重新加载
  /** 面板当前显示哪个页签 */
  tab: SOURCES_TAB,
  /** 各页签最近一次打开时要看的对象（例如某条记忆、某个子 Agent），见 shared/panel.ts 的 openPanelTab */
  targets: {} as Record<string, unknown>,
  /** 每次 openPanelTab 加一：同一个对象再点一次，页签也能重新定位过去 */
  targetKey: 0,
})

export const browserState = state
export const currentPage = computed<BrowserPage | null>(() => state.history[state.index] ?? null)
/** 面板有东西可看：浏览器打开过页面，或者打开过别的页签 */
export const panelAvailable = computed(() => state.history.length > 0 || state.tab !== SOURCES_TAB)
export const canGoBack = computed(() => state.index > 0)
export const canGoForward = computed(() => state.index < state.history.length - 1)

/** 打开一个页面：放进历史记录并显示面板 */
export function openPage(page: BrowserPage) {
  state.history = state.history.slice(0, state.index + 1)
  state.history.push(page)
  state.index = state.history.length - 1
  state.tab = SOURCES_TAB
  state.visible = true
}

/** 知识库链接：/knowledge/文档ID[?v=版本]#chunk-段落 */
const knowledgeLink = /^\/knowledge\/(\d+)(?:\?v=(\d+))?#chunk-(\d+)$/

/** 打开一个链接：知识库链接显示原文，其它链接作为网页显示 */
export function openLink(href: string) {
  const doc = href.match(knowledgeLink)
  if (doc) {
    openPage({
      kind: 'doc',
      documentId: Number(doc[1]),
      versionNo: doc[2] ? Number(doc[2]) : undefined,
      chunkSeq: Number(doc[3]),
    })
    return
  }
  openPage({ kind: 'web', url: absoluteURL(href) })
}

export function goBack() {
  if (canGoBack.value) state.index--
}
export function goForward() {
  if (canGoForward.value) state.index++
}
export function reload() {
  state.reloadKey++
}
export function setVisible(visible: boolean) {
  state.visible = visible && panelAvailable.value
}

/** 当前页面的地址（知识库原文返回它在 Agent 里的地址；官方文档返回一个标识，网上的地址由 ManualView 给出） */
export function pageURL(page: BrowserPage | null): string {
  if (!page) return ''
  if (page.kind === 'web') return page.url
  if (page.kind === 'manual') return `simpleops-manual:${page.page}${page.section ? '#' + page.section : ''}`
  if (page.kind === 'attachment') {
    const lines = page.startLine ? `#L${page.startLine}-${page.endLine ?? page.startLine}` : ''
    return absoluteURL(`/attachments/${page.attachmentId}${lines}`)
  }
  const version = page.versionNo ? `?v=${page.versionNo}` : ''
  return absoluteURL(`/knowledge/${page.documentId}${version}#chunk-${page.chunkSeq}`)
}

/**
 * 在系统默认浏览器里打开。
 * 网页版的 Agent 本身就运行在系统浏览器里，所以效果是在新标签页打开。
 */
export function openExternal(url: string) {
  window.open(absoluteURL(url), '_blank', 'noopener,noreferrer')
}

/** 复制链接 */
export function copyLink(url: string) {
  return copyText(absoluteURL(url))
}

/** 把相对地址补全成完整地址 */
export function absoluteURL(href: string): string {
  try {
    return new URL(href, window.location.href).toString()
  } catch {
    return href
  }
}
