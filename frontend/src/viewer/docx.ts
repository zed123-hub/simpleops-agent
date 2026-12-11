// Word 原样显示（docx-preview）：在网页里排出字体、颜色、表格、图片、页眉页脚；
// 打开时滚到引用段落所在的那一节，并给标题加高亮。分页位置和目录页码和 Word 里可能不一样。

import { renderAsync } from 'docx-preview'

export async function renderDocx(data: ArrayBuffer, host: HTMLElement, heading: string): Promise<number> {
  const body = document.createElement('div')
  body.className = 'docx-host'
  const styles = document.createElement('div')
  host.append(styles, body)
  await renderAsync(data, body, styles, {
    inWrapper: true,
    breakPages: true,
    ignoreLastRenderedPageBreak: true,
    renderHeaders: true,
    renderFooters: true,
    renderFootnotes: true,
    renderEndnotes: true,
    renderComments: false,
    renderChanges: false,
    renderAltChunks: false, // 文档里嵌的 HTML 片段不显示
    useBase64URL: false, // 图片用 blob: 地址
    experimental: false,
  })
  // 页面比窗口宽（右侧面板一般比 A4 窄）时整体缩小到放得下，不用左右拖。
  const page = body.querySelector<HTMLElement>('section.docx')
  const room = host.clientWidth - 24
  if (page && page.offsetWidth > room && room > 200) {
    body.style.zoom = String(room / page.offsetWidth)
  }
  if (heading) {
    const target = normalize(heading)
    const blocks = Array.from(body.querySelectorAll<HTMLElement>('h1,h2,h3,h4,h5,h6,p'))
    const hit = blocks.find((el) => normalize(el.textContent ?? '') === target) ??
      blocks.find((el) => normalize(el.textContent ?? '').includes(target))
    if (hit) {
      hit.classList.add('cited-block')
      hit.scrollIntoView({ block: 'start' })
    }
  }
  return body.querySelectorAll('section.docx').length
}

/** 比较标题时去掉空白和编号前后的空格差异 */
function normalize(text: string): string {
  return text.replace(/\s+/g, '')
}
