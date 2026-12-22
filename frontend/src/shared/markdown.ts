// 把模型的 Markdown 答复转成安全的 HTML：
//   - [E1] 这样的引用变成可点击的小标签，点击跳到下方对应的来源；[M12]（个人记忆）点开在右侧“记忆”页签；
//   - 代码块（命令）顶部加一条，显示语言和“复制”按钮（点击由 MessageItem.vue 统一处理）；
//   - 图片不显示，换成一个链接：![](https://别的网站/?q=…) 一显示就会把内容带出去，
//     模型的答复、文档里的文字都可能被日志里的恶意文本带偏，所以一律不自动加载外站图片（主页面的 CSP 也不允许）。

import DOMPurify from 'dompurify'
import { marked, type Tokens } from 'marked'
import { dateLocale, t } from './i18n'

// 标签里的 onxxx= 事件属性。DOMPurify 也会去掉它们，先去掉是为了不让浏览器解析时就报一堆 CSP 拦截。
const EVENT_ATTR = /\s+on[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]*)/gi

marked.use({
  gfm: true,
  breaks: true,
  renderer: {
    // 原始 HTML：只改标签本身（<…> 里），标签之间的文字不动
    html({ text }: Tokens.HTML | Tokens.Tag): string {
      return text.replace(/<[^>]+>/g, (tag) => tag.replace(EVENT_ATTR, ''))
    },
    // 图片：换成链接，点了才在右侧打开（不自动加载）
    image({ href, text }: Tokens.Image): string {
      const label = escapeHTML(t('图片：{name}', { name: text || href }))
      return /^https?:\/\//i.test(href)
        ? `<a class="blocked-image" href="${escapeHTML(href)}" rel="noopener noreferrer">${label}</a>`
        : `<span class="blocked-image">${label}</span>`
    },
    // 代码块：<div class="code-block"> 顶部条 + <pre><code>
    code({ text, lang }: Tokens.Code): string {
      const language = (lang ?? '').trim().split(/\s+/)[0]
      return (
        '<div class="code-block">' +
        `<div class="code-head"><span>${escapeHTML(language || t('代码'))}</span>` +
        `<button type="button" class="copy-code">${escapeHTML(t('复制'))}</button></div>` +
        `<pre><code>${escapeHTML(text)}</code></pre></div>`
      )
    },
  },
})

/**
 * 渲染 Markdown。
 * 模型输出的内容不可信（可能被日志里的恶意文本影响），所以必须用 DOMPurify 清洗，
 * 去掉脚本、事件属性等，防止 XSS。
 */
export function renderMarkdown(text: string, messageId: number | string): string {
  const html = marked.parse(text, { async: false }) as string
  const withCitations = html
    .replace(/\[(E\d+)\]/g, (_match, id: string) => `<a class="cite" href="#src-${messageId}-${id}">${id}</a>`)
    // 个人记忆 [M12]：另一种样子的小标签，点开在右侧“记忆”页签看这条记忆（后端只留提问人自己现在还算数的）
    .replace(/\[M(\d+)\]/g, (_match, id: string) => `<a class="cite mem-cite" href="#mem-${id}" title="${escapeHTML(t('个人记忆（只是你说过的线索，不是证据）'))}">M${id}</a>`)
  return sanitize(withCitations)
}

/**
 * DOMPurify 的设置：除了默认去掉的脚本、事件属性，再去掉图片和音视频（见文件开头）、表单、内联样式和 <style>，
 * 防止模型或文档里的 HTML 画出假的登录框、盖住页面，或加载外站内容。
 */
const PURIFY_CONFIG = {
  // 代码块的“复制”按钮和任务列表的勾选框要留着，所以这里不禁 button、input，清洗后再单独筛（见 sanitize）
  FORBID_TAGS: ['img', 'picture', 'source', 'video', 'audio', 'style', 'form', 'textarea', 'select', 'iframe', 'object', 'embed'],
  FORBID_ATTR: ['style', 'srcset'],
}

/**
 * 清洗 HTML。DOMPurify 去掉 <form> 时会留下里面的输入框和按钮，照样能画出“请输入密码”的假框，
 * 所以清洗后再筛一遍：输入框只留任务列表的只读勾选框，按钮只留我们自己加的代码块“复制”，别的按钮只留文字。
 */
function sanitize(html: string): string {
  const fragment = DOMPurify.sanitize(html, { ...PURIFY_CONFIG, RETURN_DOM_FRAGMENT: true })
  if (!fragment) return ''
  fragment.querySelectorAll('input').forEach((el) => {
    if (!(el.type === 'checkbox' && el.disabled)) el.remove()
  })
  fragment.querySelectorAll('button').forEach((el) => {
    if (!el.classList.contains('copy-code')) el.replaceWith(...Array.from(el.childNodes))
  })
  const box = document.createElement('div')
  box.appendChild(fragment)
  return box.innerHTML
}

/**
 * 渲染知识库文档、附件的文字版（同样清洗，但不把 [E1] 变成引用标签）。
 * Office/PDF 解析出的文字里有 <!-- @loc page=3 --> 这样的位置标记（切块和引用定位用），显示时去掉。
 */
export function renderDocument(text: string): string {
  return sanitize(marked.parse(stripLocMarkers(text), { async: false }) as string)
}

/** 去掉位置标记行 */
export function stripLocMarkers(text: string): string {
  return text.replace(/^<!-- @loc [^\n]*-->[ \t]*$/gm, '')
}

/** 转义 HTML 特殊字符 */
function escapeHTML(text: string): string {
  return text.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')
}

/** 把时间格式化成指定时区的“月-日 时:分:秒” */
export function formatTime(iso: string | undefined, timeZone: string): string {
  if (!iso) return ''
  return new Date(iso).toLocaleString(dateLocale, {
    timeZone,
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
}

/** 取某个时区里的年、月、日、时、分（两位数字的字符串） */
function zonedParts(date: Date, timeZone: string): Record<'year' | 'month' | 'day' | 'hour' | 'minute', string> {
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  }).formatToParts(date)
  const get = (type: string) => parts.find((p) => p.type === type)?.value ?? ''
  return { year: get('year'), month: get('month'), day: get('day'), hour: get('hour'), minute: get('minute') }
}

/**
 * 消息旁边显示的时间（按服务器设定的时区）：今天的只写“17:24”，今年其它日子写“12-08 17:24”，
 * 往年的写“2025-12-08 17:24”。完整时间放在鼠标悬停提示里（formatTime）。
 */
export function messageTime(iso: string | undefined, timeZone: string, now: Date = new Date()): string {
  if (!iso) return ''
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ''
  const p = zonedParts(date, timeZone)
  const today = zonedParts(now, timeZone)
  const clock = `${p.hour}:${p.minute}`
  if (p.year === today.year && p.month === today.month && p.day === today.day) return clock
  if (p.year === today.year) return `${p.month}-${p.day} ${clock}`
  return `${p.year}-${p.month}-${p.day} ${clock}`
}
