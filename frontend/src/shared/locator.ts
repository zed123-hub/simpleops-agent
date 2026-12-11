// 原件里的位置（和后端 docparse.Locator 一致）：
//   page=3                         PDF 第 3 页
//   slide=7                        PPT 第 7 张幻灯片
//   sheet="容量表" range="A2:E51"   Excel 工作表里的区域
//   rows=2-51                      CSV 第 2–51 行

import { t } from './i18n'

export interface Locator {
  page?: number
  slide?: number
  sheet?: string
  range?: string
  rows?: string
}

/** 解析位置字符串，认不出的部分忽略 */
export function parseLocator(text?: string | null): Locator {
  const out: Locator = {}
  if (!text) return out
  for (const m of text.matchAll(/(\w+)=("(?:[^"\\]|\\.)*"|\S+)/g)) {
    let value = m[2]
    if (value.startsWith('"')) {
      try {
        value = JSON.parse(value)
      } catch {
        value = value.slice(1, -1)
      }
    }
    switch (m[1]) {
      case 'page':
        out.page = Number(value) || undefined
        break
      case 'slide':
        out.slide = Number(value) || undefined
        break
      case 'sheet':
        out.sheet = value
        break
      case 'range':
        out.range = value
        break
      case 'rows':
        out.rows = value
        break
    }
  }
  return out
}

/** 给人看的位置，例如“第 3 页”“第 7 张幻灯片”“容量表!A2:E51” */
export function locatorLabel(loc: Locator): string {
  if (loc.page) return t('第 {page} 页', { page: loc.page })
  if (loc.slide) return t('第 {slide} 张幻灯片', { slide: loc.slide })
  if (loc.sheet) return loc.range ? `${loc.sheet}!${loc.range}` : loc.sheet
  if (loc.rows) return t('第 {rows} 行', { rows: loc.rows.replace('-', '–') })
  return ''
}

/** Excel 区域（A2:E51）转成行列号（从 1 开始），认不出时返回 null */
export function parseRange(range?: string): { r1: number; c1: number; r2: number; c2: number } | null {
  const m = range?.match(/^([A-Z]+)(\d+)(?::([A-Z]+)(\d+))?$/)
  if (!m) return null
  const col = (letters: string) => [...letters].reduce((n, ch) => n * 26 + ch.charCodeAt(0) - 64, 0)
  const c1 = col(m[1])
  const r1 = Number(m[2])
  return { r1, c1, r2: m[4] ? Number(m[4]) : r1, c2: m[3] ? col(m[3]) : c1 }
}

/** 列号转字母：1 → A，27 → AA */
export function columnName(n: number): string {
  let name = ''
  while (n > 0) {
    const rem = (n - 1) % 26
    name = String.fromCharCode(65 + rem) + name
    n = Math.floor((n - 1) / 26)
  }
  return name
}

/** 原件类型的中文名 */
export function kindLabel(kind?: string): string {
  switch (kind) {
    case 'docx':
      return 'Word'
    case 'xlsx':
      return 'Excel'
    case 'pptx':
      return 'PPT'
    case 'pdf':
      return 'PDF'
    case 'code':
      return t('代码')
    case 'csv':
      return 'CSV'
    case 'markdown':
      return t('文字')
    case 'image':
      return t('图片')
    case 'drawio':
      return t('draw.io 图')
    case 'visio':
      return t('Visio 图')
    default:
      return ''
  }
}

/** 文件大小，例如“1.2 MB” */
export function sizeText(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`
}
