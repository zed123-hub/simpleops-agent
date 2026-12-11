// 主页面和原件预览页（viewer.html）之间的消息格式。
//
// 流程：预览页加载好后发 ready → 主页面发 render（带原件内容）→ 预览页画完发 rendered，出错发 error。
// 预览页的来源是“null”（隔离 iframe），主页面只接收来自这个 iframe 的消息，预览页只接收来自父页面的消息。

/** 原件类型（和后端 docparse 的 Kind 一致） */
export type ViewerKind = 'pdf' | 'docx' | 'pptx'

/** 主页面 → 预览页：画这个原件 */
export interface RenderMessage {
  type: 'render'
  kind: ViewerKind
  data: ArrayBuffer
  /** 定位：PDF 第几页、PPT 第几张（从 1 开始），没有时为 0 */
  page: number
  /** Word：引用段落所在的章节标题（最后一级），用来滚到那一节并高亮 */
  heading: string
  /** 深色主题时预览页的背景跟着变暗（文档本身保持白底） */
  dark: boolean
}

/** 预览页 → 主页面 */
export type ViewerMessage =
  | { type: 'ready' }
  | { type: 'rendered'; pages: number }
  | { type: 'error'; message: string }
