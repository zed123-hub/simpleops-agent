// 界面语言（设计见 docs/design/21-界面语言.md）：中文 / English，以后可以照样加日文。
//
// 写法：界面上的文字直接用中文原文当“键”——t('新对话')。英文翻译放在 locales/en.ts，
// 按中文原文查；查不到就显示中文（构建时 scripts/i18n-check.mjs 会报出没翻译的文字，不会漏发）。
//   带变量：t('{n} 个节点', { n: 3 })，翻译里用同名的 {n}；
//   英文单复数：翻译里写 {n:node|nodes}，n 等于 1 时取前一个，否则取后一个。
//
// 选择存在浏览器里（和外观一样），没选过时用中文（以前的用户升级后界面不变）。
// 切换语言会刷新页面：标签表、提示文字这类在模块载入时就生成好的文字，刷新一次最简单可靠。
// 刷新前把当前页面和会话记下来（rememberBeforeReload），刷新后回到原处。

export type Locale = 'zh-CN' | 'en'

/** 菜单里列出的语言：名字用各自的语言写，谁都认得出 */
export const LOCALES: { id: Locale; label: string }[] = [
  { id: 'zh-CN', label: '中文' }, // i18n-ignore
  { id: 'en', label: 'English' },
]

const STORAGE_KEY = 'simpleops-agent-locale'

function savedLocale(): Locale {
  try {
    const saved = localStorage.getItem(STORAGE_KEY)
    return LOCALES.some((l) => l.id === saved) ? (saved as Locale) : 'zh-CN'
  } catch {
    return 'zh-CN'
  }
}

/** 当前语言（整个页面生命周期内不变，换语言会刷新页面） */
export const locale: Locale = savedLocale()

/**
 * 当前语言的翻译表；中文是原文，不需要表。
 * 只下载正在用的那一种（英文表单独打包，中文界面不下载它）：模块载入时等翻译表到了再往下走，
 * 所以别的模块在载入时调用 t() 也能拿到译文。
 */
const dictionary: Record<string, string> | null = locale === 'en' ? (await import('../locales/en')).default : null

/** 日期、数字格式化用的地区（toLocaleString 的第一个参数） */
export const dateLocale = locale === 'en' ? 'en-US' : 'zh-CN'

/** t() 的参数：没有值（undefined / null）时显示成空 */
export type Params = Record<string, string | number | null | undefined>

/** 把 {name} 换成参数；{n:one|other} 按 n 是不是 1 选单复数 */
function fill(text: string, params: Params): string {
  return text.replace(/\{(\w+)(?::([^{}]*))?\}/g, (whole, name: string, forms?: string) => {
    if (!(name in params)) return whole
    const value = params[name]
    if (forms === undefined) return String(value ?? '')
    const [one, other = one] = forms.split('|')
    return Number(value) === 1 ? one : other
  })
}

/** 翻译一段界面文字 */
export function t(source: string, params?: Params): string {
  const text = dictionary?.[source] ?? source
  return params ? fill(text, params) : text
}

/** 后端翻译表里带 {变量} 的条目，换成正则（第一次用时生成） */
let serverPatterns: { re: RegExp; names: string[]; target: string }[] | null = null
function patterns(dict: Record<string, string>) {
  serverPatterns ??= Object.entries(dict)
    .filter(([source]) => /\{\w+\}/.test(source))
    .map(([source, target]) => {
      const names: string[] = []
      const body = source
        .split(/(\{\w+\})/)
        .map((part) => {
          const m = part.match(/^\{(\w+)\}$/)
          if (!m) return part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
          names.push(m[1])
          return '([\\s\\S]+?)'
        })
        .join('')
      return { re: new RegExp(`^${body}$`), names, target }
    })
  return serverPatterns
}

/**
 * 翻译后端传来的固定文字（工具名、链接文字、模型厂商名、来源说明等，见 locales/en.ts 的 fromServer）。
 * 先按原文查，再按带 {变量} 的模式查（“在 Grafana 中打开” → “Open in Grafana”，变量里的固定文字也会翻译）；
 * 还查不到、又是“厂商 · 模型”这种用 · 连起来的，逐段翻译；都查不到就原样显示（主机名、文档名这些用户数据不翻译）。
 */
export function tb(text: string | null | undefined): string {
  if (!text) return ''
  return dictionary ? translateServer(text, dictionary, 2) : text
}

function translateServer(text: string, dict: Record<string, string>, depth: number): string {
  const exact = dict[text]
  if (exact !== undefined) return exact
  for (const p of patterns(dict)) {
    const m = text.match(p.re)
    if (m) {
      const values = p.names.map((name, i) => [name, depth > 0 ? translateServer(m[i + 1], dict, depth - 1) : m[i + 1]])
      return fill(p.target, Object.fromEntries(values))
    }
  }
  if (text.includes(' · ')) return text.split(' · ').map((part) => dict[part] ?? part).join(' · ')
  return text
}

/** tbFields 会翻译的字段：后端目录、预设、用量里给人看的名字和说明 */
const SERVER_TEXT_FIELDS = new Set(['name', 'note', 'label', 'display_name', 'provider_name', 'provider'])

/**
 * 把后端返回的数据里给人看的固定文字（模型厂商名、预设说明、“厂商 · 模型”等）换成当前语言，用在取目录、预设、用量的接口上。
 * 只看 SERVER_TEXT_FIELDS 这几个字段，值也只有在翻译表里才会换，用户自己起的名字原样保留。中文界面原样返回。
 */
export function tbFields<T>(data: T): T {
  if (!dictionary) return data
  const walk = (value: unknown, key: string): unknown => {
    if (typeof value === 'string') return SERVER_TEXT_FIELDS.has(key) ? tb(value) : value
    if (Array.isArray(value)) return value.map((item) => walk(item, key))
    if (value && typeof value === 'object') {
      return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, walk(v, k)]))
    }
    return value
  }
  return walk(data, '') as T
}

/** 启动时调用一次：给 <html> 标上语言（浏览器朗读、断字、字体选择会用到） */
export function initLocale() {
  document.documentElement.lang = locale
}

type BeforeReload = () => void
const beforeReload: BeforeReload[] = []

/** 刷新页面之前要做的事（例如记下当前打开的会话），换语言、页面没加载出来时用 */
export function rememberBeforeReload(fn: BeforeReload) {
  beforeReload.push(fn)
}

/** 换语言：保存选择后刷新页面 */
export function setLocale(next: Locale) {
  if (next === locale) return
  localStorage.setItem(STORAGE_KEY, next)
  reloadPage()
}

/** 记下现在在哪一页再刷新，刷新后回到原处 */
export function reloadPage() {
  for (const fn of beforeReload) {
    try {
      fn()
    } catch {
      // 记不下也照样刷新，最多回到首页
    }
  }
  window.location.reload()
}
