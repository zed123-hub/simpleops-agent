// 粘贴长文本自动变成附件（设计见 docs/design/15“聊天附件和长文本粘贴”）：
// 一次粘贴超过 2000 字或 40 行时，不塞进输入框，而是变成一个附件文件。
// 看起来是代码时按语言命名（“粘贴的代码.py”“粘贴的代码.sh”……），日志叫“粘贴的日志.log”，其余叫“粘贴的内容.txt”。
// 只是按特征猜，猜错了不影响使用：后端照样按文字解析，用户也可以点“撤销”改回普通文字。

import { t } from './i18n'

export const LONG_PASTE_CHARS = 2000
export const LONG_PASTE_LINES = 40

/** 这段粘贴的文字够不够长，要不要变成附件 */
export function isLongPaste(text: string): boolean {
  if (text.length >= LONG_PASTE_CHARS) return true
  let lines = 1
  for (let i = 0; i < text.length; i++) if (text.charCodeAt(i) === 10 && ++lines >= LONG_PASTE_LINES) return true
  return false
}

/** 按内容猜一个文件名 */
export function pastedFileName(text: string): string {
  const ext = guessExtension(text)
  if (ext === 'log') return t('粘贴的日志.log')
  if (ext) return t('粘贴的代码.{ext}', { ext })
  return t('粘贴的内容.txt')
}

/** 猜语言（返回扩展名），猜不出返回空 */
export function guessExtension(text: string): string {
  const head = text.slice(0, 4000)
  const lines = head.split('\n').filter((l) => l.trim())
  const first = lines[0]?.trim() ?? ''
  const count = (re: RegExp) => lines.filter((l) => re.test(l)).length
  const ratio = (re: RegExp) => (lines.length ? count(re) / lines.length : 0)

  // 文件开头的 #! 最可靠。
  if (/^#!.*\b(ba|z|k)?sh\b/.test(first)) return 'sh'
  if (/^#!.*python/.test(first)) return 'py'
  if (/^#!.*node/.test(first)) return 'js'
  if (/^#!.*perl/.test(first)) return 'pl'
  // JSON：整段能解析。
  if (/^[[{]/.test(first)) {
    try {
      JSON.parse(text)
      return 'json'
    } catch {
      /* 不是完整的 JSON */
    }
  }
  if (/^<\?xml|^<[a-zA-Z][\w:-]*[\s>]/.test(first)) return /<html|<!doctype html/i.test(head) ? 'html' : 'xml'
  // 日志：大部分行以时间开头。
  if (ratio(/^\[?\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}|^\w{3} +\d{1,2} \d{2}:\d{2}:\d{2}|^\d{2}:\d{2}:\d{2}[.,]\d+/) > 0.5) return 'log'
  if (/^FROM\s+\S+/im.test(head) && /^(RUN|COPY|CMD|ENTRYPOINT|ENV|WORKDIR)\s/m.test(head)) return 'dockerfile'
  if (/^package\s+\w+\s*$/m.test(head) && /\bfunc\s/.test(head)) return 'go'
  if (/^\s*(public\s+)?(class|interface)\s+\w+/m.test(head) && /;\s*$/m.test(head) && /\b(public|private|static)\b/.test(head)) return 'java'
  if (ratio(/^\s*(SELECT|INSERT|UPDATE|DELETE|CREATE|ALTER|DROP|WITH|GRANT)\b/i) > 0.15 || /^\s*SELECT\b[\s\S]*\bFROM\b/i.test(head)) return 'sql'
  if (/^\s*(def|class)\s+\w+.*:\s*$/m.test(head) || /^\s*(import \w+|from [\w.]+ import )/m.test(head)) return 'py'
  if (/^\s*(interface|type)\s+\w+.*[={]/m.test(head) && /:\s*(string|number|boolean)\b/.test(head)) return 'ts'
  if (/\b(function\s+\w+\s*\(|const\s+\w+\s*=|let\s+\w+\s*=|=>\s*[{(]|module\.exports|require\()/.test(head) && /[;{}]/.test(head)) return 'js'
  if (/^\s*(server|location|upstream|http)\s*.*\{\s*$/m.test(head) && /;\s*$/m.test(head)) return 'conf'
  if (/^\s*(apiVersion|kind|metadata|spec|services|version|hosts|tasks|name):/m.test(head) && ratio(/^\s*(-\s+)?[\w.-]+:(\s|$)|^\s*-\s/) > 0.6) return 'yaml'
  if (/^\s*\[[\w .-]+\]\s*$/m.test(head) && ratio(/^\s*[\w.-]+\s*=|^\s*\[|^\s*[#;]/) > 0.7) return 'ini'
  if (/^\s*<\?php/.test(head)) return 'php'
  if (/^\s*(use strict|my \$\w+)/m.test(head)) return 'pl'
  // 命令行：大部分行以提示符或常见运维命令开头。
  if (ratio(/^\s*(\$|#)\s+\w|^\s*(sudo|kubectl|docker|systemctl|journalctl|grep|awk|sed|cat|tail|curl|ssh|scp|cd|ls|mkdir|chmod|chown|export|echo|for|if|helm|git)\b/) > 0.5) return 'sh'
  return ''
}
