// PPT 原样显示（pptxviewjs）：每张幻灯片画在一个画布上，打开时跳到引用的那一张并加高亮框。
// 浏览器里画 PPT 的组件都不算成熟，SmartArt、特殊字体可能走样，这时看文字版或下载原件。

import { PPTXViewer } from 'pptxviewjs'
import { viewerText } from './text'

export async function renderPptx(data: ArrayBuffer, host: HTMLElement, citedSlide: number): Promise<number> {
  // autoChartRerenderDelayMs: 0 —— 组件默认在第一次画完 200ms 后把第一张重画一遍（为图表），
  // 我们一张一个画布、连续画多张时，这次重画会把第一张画成空白，所以关掉。
  const viewer = new PPTXViewer({ slideSizeMode: 'fit', backgroundColor: '#ffffff', autoChartRerenderDelayMs: 0 })
  await viewer.loadFile(data)
  const count = viewer.getSlideCount()
  const width = Math.min(host.clientWidth - 32, 1000)
  // 画布按幻灯片本身的宽高比（4:3、16:9 都有）；类型声明里没有 processor，取不到就按 16:9。
  const size = (viewer as unknown as { processor?: { getSlideDimensions?: () => { cx: number; cy: number } } })
    .processor?.getSlideDimensions?.()
  const ratio = size && size.cx > 0 && size.cy > 0 ? size.cy / size.cx : 9 / 16
  let citedSlot: HTMLElement | null = null
  for (let i = 0; i < count; i++) {
    const slot = document.createElement('div')
    slot.className = 'page'
    slot.style.width = `${width}px`
    const canvas = document.createElement('canvas')
    canvas.width = Math.round(width * window.devicePixelRatio)
    canvas.height = Math.round(width * ratio * window.devicePixelRatio)
    canvas.style.width = `${width}px`
    slot.appendChild(canvas)
    if (i + 1 === citedSlide) {
      slot.classList.add('cited')
      const label = document.createElement('span')
      label.className = 'label'
      label.textContent = viewerText.citedSlide(i + 1)
      slot.appendChild(label)
      citedSlot = slot
    }
    host.appendChild(slot)
    const number = document.createElement('div')
    number.className = 'page-number'
    number.textContent = `${i + 1} / ${count}`
    host.appendChild(number)
    await viewer.renderSlide(i, canvas)
    canvas.style.height = 'auto'
  }
  citedSlot?.scrollIntoView({ block: 'start' })
  return count
}
