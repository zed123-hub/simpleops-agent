// PDF 原样显示（pdf.js）：每页一个画布，滚到哪页才画哪页，省内存；打开时跳到引用的那一页并加高亮框。
//
// 预览页在隔离 iframe 里，不能另起 Worker 加载脚本，所以把 pdf.js 的 worker 放在主线程里跑（pdfjsWorker）。
// 中文 PDF 没嵌字体时要用 CMap 和标准字体文件，它们和网页一起发布在 /assets/pdfjs/ 下。

import * as pdfjs from 'pdfjs-dist'
import * as worker from 'pdfjs-dist/build/pdf.worker.mjs'
import { viewerText } from './text'

;(globalThis as unknown as { pdfjsWorker: unknown }).pdfjsWorker = worker

const assetBase = import.meta.env.DEV ? '/node_modules/pdfjs-dist/' : '/assets/pdfjs/'

export async function renderPDF(data: ArrayBuffer, host: HTMLElement, citedPage: number): Promise<number> {
  const doc = await pdfjs.getDocument({
    data: new Uint8Array(data),
    cMapUrl: assetBase + 'cmaps/',
    cMapPacked: true,
    standardFontDataUrl: assetBase + 'standard_fonts/',
    enableXfa: false,
    disableAutoFetch: true,
  }).promise

  const width = Math.min(host.clientWidth - 32, 1000)
  const first = await doc.getPage(1)
  const base = first.getViewport({ scale: 1 })
  const scale = width / base.width
  const slots: HTMLElement[] = []
  for (let n = 1; n <= doc.numPages; n++) {
    const slot = document.createElement('div')
    slot.className = 'page'
    slot.dataset.page = String(n)
    // 先按第一页的尺寸占位，画的时候按每页实际尺寸调整。
    slot.style.width = `${width}px`
    slot.style.height = `${Math.round(base.height * scale)}px`
    if (n === citedPage) {
      slot.classList.add('cited')
      const label = document.createElement('span')
      label.className = 'label'
      label.textContent = viewerText.citedPage(n)
      slot.appendChild(label)
    }
    host.appendChild(slot)
    const number = document.createElement('div')
    number.className = 'page-number'
    number.textContent = `${n} / ${doc.numPages}`
    host.appendChild(number)
    slots.push(slot)
  }

  const drawn = new Set<number>()
  const draw = async (n: number) => {
    if (drawn.has(n)) return
    drawn.add(n)
    const page = await doc.getPage(n)
    const viewport = page.getViewport({ scale: scale * window.devicePixelRatio })
    const canvas = document.createElement('canvas')
    canvas.width = Math.floor(viewport.width)
    canvas.height = Math.floor(viewport.height)
    const slot = slots[n - 1]
    slot.style.height = `${Math.round(viewport.height / window.devicePixelRatio)}px`
    slot.prepend(canvas)
    await page.render({ canvas, viewport }).promise
    page.cleanup()
  }
  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting) void draw(Number((entry.target as HTMLElement).dataset.page))
      }
    },
    { rootMargin: '600px 0px' },
  )
  slots.forEach((slot) => observer.observe(slot))

  if (citedPage > 0 && citedPage <= doc.numPages) {
    await draw(citedPage)
    slots[citedPage - 1].scrollIntoView({ block: 'start' })
  }
  return doc.numPages
}
