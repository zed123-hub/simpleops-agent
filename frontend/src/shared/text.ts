// 文字显示的小工具。

import { t } from './i18n'

/**
 * 把不可打印的字符（NUL 等控制字符、乱码替换符）压缩成一句说明，例如“[4096 个不可打印字符]”。
 * 新的结果后端已经处理过；这里兜底，保证以前保存的结果也能正常显示。
 */
export function printable(text?: string | null): string {
  if (!text) return ''
  return text
    .replace(/\r/g, '')
    .replace(/[\u0000-\u0008\u000B-\u001F\u007F-\u009F�]+/g, (m) => t('[{n} 个不可打印字符]', { n: m.length }))
}
