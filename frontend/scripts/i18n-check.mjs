// 界面语言检查（说明见 docs/design/21-界面语言.md）。npm run build 前自动跑，也可以单独 npm run i18n:check。
//
// 查四件事，有错误时退出码 1（构建失败）：
//   1. 代码里 t('中文') 用到的文字，locales/en.ts 里都有英文；
//   2. 英文里的 {变量} 和中文原文一致，英文里没有残留中文；
//   3. 页面和脚本里没有漏包 t() 的中文（注释不算；确实不该翻译的那一行末尾写 // i18n-ignore）；
//   4. en.ts 里没人用的翻译（只提醒，不算错误；“后端返回的文字”那一节不查）。
//
// 用法：node scripts/i18n-check.mjs [--list-missing]   --list-missing 只列出缺翻译的中文（方便补）

import { babelParse, parse } from 'vue/compiler-sfc'
import fs from 'node:fs'
import path from 'node:path'

const ROOT = path.resolve(path.dirname(new URL(import.meta.url).pathname), '..')
const SRC = path.join(ROOT, 'src')
const CJK = /[一-鿿　-〿＀-￯]/
const listMissing = process.argv.includes('--list-missing')

/** 要检查的源文件：src 下的 .vue / .ts，除了翻译表本身和原件预览页 */
function sourceFiles(dir = SRC, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) {
      // 翻译表本身不查；原件预览页在隔离 iframe 里，自带几句双语文字（见 viewer/main.ts）
      if (full === path.join(SRC, 'locales') || full === path.join(SRC, 'viewer')) continue
      sourceFiles(full, out)
    } else if (/\.(vue|ts)$/.test(entry.name) && !entry.name.endsWith('.d.ts')) out.push(full)
  }
  return out
}

const used = new Map() // 中文原文 → 出现的位置
const errors = []
const warnings = []
const rel = (file) => path.relative(ROOT, file)

function addKey(key, where) {
  if (!used.has(key)) used.set(key, where)
}

/** t() 第一个参数里能静态读出的原文：字符串、没有变量的模板字符串、a ? '甲' : '乙' */
function staticKeys(node) {
  if (!node) return null
  if (node.type === 'StringLiteral') return [node.value]
  if (node.type === 'TemplateLiteral' && node.expressions.length === 0) return [node.quasis[0].value.cooked]
  if (node.type === 'ConditionalExpression') {
    const a = staticKeys(node.consequent)
    const b = staticKeys(node.alternate)
    return a && b ? [...a, ...b] : null
  }
  return null
}

const CHILD_SKIP = new Set(['loc', 'start', 'end', 'extra', 'leadingComments', 'trailingComments', 'innerComments'])

/**
 * 扫一段 JS/TS：收集 t() 的原文，找出没包 t() 的中文。
 * lineOf(offset) 把 AST 里的位置换成文件里的行号；ignored(line) 判断那一行有没有 i18n-ignore。
 */
function scanJs(ast, file, lineOf, ignored) {
  const visit = (node, parent) => {
    if (!node || typeof node.type !== 'string') return
    if (node.type === 'ImportDeclaration' || node.type.startsWith('TS')) return
    if (node.type === 'CallExpression' && node.callee.type === 'Identifier' && (node.callee.name === 't' || node.callee.name === 'tb')) {
      const where = `${rel(file)}:${lineOf(node.start)}`
      if (node.callee.name === 't') {
        const keys = staticKeys(node.arguments[0])
        if (keys) keys.forEach((k) => addKey(k, where))
        else errors.push(`${where} t() 的第一个参数要直接写中文原文（才能检查有没有翻译）；后端传来的文字用 tb()`)
      }
      node.arguments.slice(1).forEach((a) => visit(a, node))
      return
    }
    if (node.type === 'CallExpression' && node.callee.type === 'MemberExpression' && node.callee.object.type === 'Identifier' && node.callee.object.name === 'console') return
    const isKey = parent && (parent.type === 'ObjectProperty' || parent.type === 'ObjectMethod' || parent.type === 'ClassProperty') && parent.key === node && !parent.computed
    if (!isKey && (node.type === 'StringLiteral' || node.type === 'TemplateLiteral') && parent?.type !== 'TaggedTemplateExpression') {
      const text = node.type === 'StringLiteral' ? node.value : node.quasis.map((q) => q.value.cooked).join('')
      const line = lineOf(node.start)
      if (CJK.test(text) && !ignored(line)) errors.push(`${rel(file)}:${line} 中文没有包 t()：${text.slice(0, 60)}`)
    }
    for (const k of Object.keys(node)) {
      if (CHILD_SKIP.has(k)) continue
      const v = node[k]
      if (Array.isArray(v)) v.forEach((c) => visit(c, node))
      else if (v && typeof v.type === 'string') visit(v, node)
    }
  }
  visit(ast.program ?? ast, null)
}

function lineCounter(src) {
  const starts = [0]
  for (let i = 0; i < src.length; i++) if (src[i] === '\n') starts.push(i + 1)
  return (offset) => {
    let lo = 0
    let hi = starts.length - 1
    while (lo < hi) {
      const mid = (lo + hi + 1) >> 1
      if (starts[mid] <= offset) lo = mid
      else hi = mid - 1
    }
    return lo + 1
  }
}

function scanFile(file) {
  const src = fs.readFileSync(file, 'utf8')
  const lines = src.split('\n')
  const lineAt = lineCounter(src)
  const ignored = (line) => /i18n-ignore/.test(lines[line - 1] ?? '')
  const parseTs = (code, isExpr) =>
    babelParse(isExpr ? `(${code})` : code, { sourceType: 'module', plugins: ['typescript'] })

  if (!file.endsWith('.vue')) {
    scanJs(parseTs(src), file, lineAt, ignored)
    return
  }
  const { descriptor } = parse(src)
  for (const block of [descriptor.script, descriptor.scriptSetup]) {
    if (!block) continue
    const base = block.loc.start.offset
    scanJs(parseTs(block.content), file, (o) => lineAt(base + o), ignored)
  }
  if (!descriptor.template) return
  const expr = (code, offset, statement) => {
    try {
      const ast = statement ? parseTs(code) : parseTs(code, true)
      const shift = statement ? offset : offset - 1
      scanJs(ast, file, (o) => lineAt(shift + o), ignored)
    } catch (e) {
      try {
        scanJs(parseTs(code), file, (o) => lineAt(offset + o), ignored)
      } catch {
        warnings.push(`${rel(file)}:${lineAt(offset)} 模板表达式解析不了，跳过：${code.slice(0, 40)}`)
      }
    }
  }
  const walk = (node) => {
    if (node.type === 1) {
      for (const p of node.props) {
        if (p.type === 6 && p.value && CJK.test(p.value.content) && !ignored(lineAt(p.loc.start.offset)))
          errors.push(`${rel(file)}:${lineAt(p.loc.start.offset)} 属性里的中文没有包 t()：${p.loc.source.slice(0, 60)}`)
        if (p.type === 7 && p.exp && p.name !== 'for' && p.name !== 'slot') expr(p.exp.content, p.exp.loc.start.offset, p.name === 'on')
      }
    }
    if (node.type === 2 && CJK.test(node.content) && !ignored(lineAt(node.loc.start.offset)))
      errors.push(`${rel(file)}:${lineAt(node.loc.start.offset)} 模板里的中文没有包 t()：${node.content.trim().slice(0, 60)}`)
    if (node.type === 5) expr(node.content.content, node.content.loc.start.offset, false)
    for (const c of node.children ?? []) walk(c)
  }
  walk(descriptor.template.ast)
}

/** 读 en.ts 里的两张表：en（界面文字）和 fromServer（后端返回的文字） */
function readDictionary(file) {
  const src = fs.readFileSync(file, 'utf8')
  const ast = babelParse(src, { sourceType: 'module', plugins: ['typescript'] })
  const tables = {}
  for (const st of ast.program.body) {
    if (st.type !== 'VariableDeclaration') continue
    for (const d of st.declarations) {
      if (d.init?.type !== 'ObjectExpression') continue
      const table = new Map()
      for (const p of d.init.properties) {
        if (p.type !== 'ObjectProperty') continue
        const key = p.key.type === 'StringLiteral' ? p.key.value : p.key.name
        const value = p.value.type === 'StringLiteral' ? p.value.value : p.value.type === 'TemplateLiteral' ? p.value.quasis.map((q) => q.value.cooked).join('') : null
        if (value === null) errors.push(`${rel(file)}:${p.loc.start.line} 翻译要直接写字符串：${key}`)
        if (table.has(key)) errors.push(`${rel(file)}:${p.loc.start.line} 重复的原文：${key}`)
        table.set(key, value ?? '')
      }
      tables[d.id.name] = table
    }
  }
  return tables
}

/** 文字里用到的变量名（去重排序；英文单复数 {n:a|b} 也算 n） */
const placeholders = (text) => [...new Set([...text.matchAll(/\{(\w+)(?::[^{}]*)?\}/g)].map((m) => m[1]))].sort().join(',')
/** 英文里允许出现的中文：文档文件名（例如 docs/design/09-告警接入与故障.md） */
const withoutDocNames = (text) => text.replace(/docs\/[^\s,;)]+\.md/g, '')

for (const file of sourceFiles()) scanFile(file)
const tables = readDictionary(path.join(SRC, 'locales/en.ts'))
const en = tables.en ?? new Map()
const fromServer = tables.fromServer ?? new Map()

const missing = [...used.keys()].filter((k) => !en.has(k))
if (listMissing) {
  // 直接写到标准输出（process.exit 会截断管道里还没写完的内容）
  fs.writeSync(1, missing.map((k) => JSON.stringify(k) + '\t' + used.get(k)).join('\n') + '\n')
  process.exit(0)
}
for (const k of missing) errors.push(`${used.get(k)} 没有英文翻译：${k}`)
for (const [table, name] of [
  [en, 'en'],
  [fromServer, 'fromServer'],
]) {
  for (const [k, v] of table) {
    if (CJK.test(withoutDocNames(v))) errors.push(`en.ts（${name}）英文里有中文：${k} → ${v}`)
    if (placeholders(k) !== placeholders(v)) errors.push(`en.ts（${name}）变量对不上：${k} → ${v}`)
  }
}
for (const k of en.keys()) if (!used.has(k)) warnings.push(`en.ts 里没人用的翻译：${k}`)

for (const w of warnings) console.warn('提醒：' + w)
for (const e of errors) console.error('错误：' + e)
console.log(`界面文字 ${used.size} 条，英文 ${en.size} 条（另有后端文字 ${fromServer.size} 条）；错误 ${errors.length}，提醒 ${warnings.length}`)
process.exitCode = errors.length ? 1 : 0
