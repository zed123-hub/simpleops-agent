// 原件预览页的入口：等主页面把原件交过来，按类型交给对应的渲染器。
// 渲染器按需加载：只看 PDF 时不会下载 Word、PPT 的组件。

import type { RenderMessage, ViewerMessage } from './protocol'
import { viewerText } from './text'
import './viewer.css'

const status = document.getElementById('status') as HTMLElement
status.textContent = viewerText.loading
const pages = document.getElementById('pages') as HTMLElement
let started = false

function post(message: ViewerMessage) {
  window.parent.postMessage(message, '*') // 父页面会核对消息来自这个 iframe
}

function showError(message: string) {
  status.textContent = message
  status.classList.add('error')
  post({ type: 'error', message })
}

// 文档里的链接一律不打开：点了也不会把这个预览页带到别的网站。
document.addEventListener(
  'click',
  (event) => {
    if ((event.target as HTMLElement | null)?.closest('a')) event.preventDefault()
  },
  true,
)

window.addEventListener('message', async (event: MessageEvent) => {
  if (event.source !== window.parent || started) return
  const msg = event.data as RenderMessage
  if (!msg || msg.type !== 'render' || !(msg.data instanceof ArrayBuffer)) return
  started = true // 每个预览页只画一次，换文件时主页面会换一个新的 iframe
  document.documentElement.classList.toggle('dark', !!msg.dark)
  status.textContent = viewerText.rendering
  try {
    let count = 0
    if (msg.kind === 'pdf') {
      count = await (await import('./pdf')).renderPDF(msg.data, pages, msg.page)
    } else if (msg.kind === 'docx') {
      count = await (await import('./docx')).renderDocx(msg.data, pages, msg.heading)
    } else if (msg.kind === 'pptx') {
      count = await (await import('./pptx')).renderPptx(msg.data, pages, msg.page)
    } else {
      throw new Error(viewerText.unsupported)
    }
    status.textContent = ''
    status.hidden = true
    post({ type: 'rendered', pages: count })
  } catch (e) {
    showError(viewerText.failed(String((e as Error).message || e)))
  }
})

post({ type: 'ready' })
