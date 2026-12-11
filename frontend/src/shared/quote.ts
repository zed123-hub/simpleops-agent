// 点来源时按答复内容找出原件里具体是哪几行。
//
// 知识库把表格按“表头 + 20 行左右”分块，一条来源对应的是一整块（例如 主机清单!A3:H22）。
// 答复里说的往往只是其中一两行（“web07 磁盘 91% [E1]”），只高亮整块，看的人得自己在 20 行里找，
// 还容易以为高亮错了。所以打开来源时带上答复里引用它的那几句话，在这一块里找出这几句话提到的行，
// 加深标出来并滚过去；找不到就只高亮整块（和以前一样）。

/** 答复里引用了某个编号（例如 E3）的那几句话，多句用换行连起来；没有引用时返回空字符串 */
export function citedQuote(answer: string | undefined, id: string): string {
  if (!answer) return ''
  const tag = `[${id}]`
  const parts: string[] = []
  for (const line of answer.split('\n')) {
    if (!line.includes(tag)) continue
    if (line.trim().startsWith('|')) {
      parts.push(line) // 表格的一行整行都算
      continue
    }
    // 一行里有好几句时只取带这个编号的那几句
    for (const sentence of line.split(/(?<=[。；！？;!?])/)) {
      if (sentence.includes(tag)) parts.push(sentence)
    }
  }
  return parts.join('\n').slice(0, 2000)
}

/** 表格的一行：row 是原表里的行号，cells 是各列的文字 */
export interface QuoteRow {
  row: number
  cells: string[]
}

const digit = /\d/
const asciiWord = /[0-9a-z]/

/** text 里有没有 cell 这段文字；两头是字母数字时要求是完整的一段（10.20.1.1 不算出现在 10.20.1.16 里，web0 不算出现在 web07 里） */
function mentions(text: string, cell: string): boolean {
  for (let at = text.indexOf(cell); at >= 0; at = text.indexOf(cell, at + 1)) {
    const before = text[at - 1] ?? ''
    const after = text[at + cell.length] ?? ''
    const startOK = !asciiWord.test(cell[0]) || !asciiWord.test(before)
    const endOK = !asciiWord.test(cell[cell.length - 1]) || !(asciiWord.test(after) || (after === '.' && digit.test(text[at + cell.length + 1] ?? '')))
    if (startOK && endOK) return true
  }
  return false
}

/** 单元格文字要有区分度才拿来匹配：太短的、只有一两位数字的（核数、内存这类）容易和别的数字撞上 */
function usable(text: string): boolean {
  if (text.length < 2) return false
  if (/^\d{1,2}$/.test(text)) return false
  return true
}

/**
 * 在 rows（引用的那一块）里找出 quote 提到的行。
 * 每个单元格的文字出现在 quote 里就算命中，按“这段文字在这一块里出现在几行”加权（负责人这种很多行都一样的，权重就低），
 * 一行的得分至少相当于一个独有的格子、并且不低于最高分的一半，才标出来。
 * 第一行看起来是表头（下面几行同一列多是数字，它却是文字）时不参与，免得“磁盘使用率”这类列名把表头标出来。
 */
export function rowsMentioned(rows: QuoteRow[], quote: string): number[] {
  const text = quote.toLowerCase()
  if (!text.trim() || rows.length === 0) return []
  const candidates = looksLikeHeader(rows) ? rows.slice(1) : rows

  const norm = (cell: string) => cell.trim().toLowerCase()
  const df = new Map<string, number>()
  for (const r of candidates) {
    for (const cell of new Set(r.cells.map(norm))) {
      if (usable(cell)) df.set(cell, (df.get(cell) ?? 0) + 1)
    }
  }
  const scored = candidates.map((r) => {
    let score = 0
    for (const cell of new Set(r.cells.map(norm))) {
      if (usable(cell) && mentions(text, cell)) score += 1 / (df.get(cell) ?? 1)
    }
    return { row: r.row, score }
  })
  const best = Math.max(0, ...scored.map((s) => s.score))
  if (best < 0.99) return []
  return scored.filter((s) => s.score >= 0.99 && s.score >= best / 2).map((s) => s.row)
}

/** 第一行是不是表头：有一半以上的列，下面的行多数带数字，而第一行这一列是不带数字的文字 */
function looksLikeHeader(rows: QuoteRow[]): boolean {
  if (rows.length < 3) return false
  const [first, ...rest] = rows
  let numericCols = 0
  let headerLike = 0
  const width = Math.max(...rows.map((r) => r.cells.length))
  for (let c = 0; c < width; c++) {
    const values = rest.map((r) => (r.cells[c] ?? '').trim()).filter(Boolean)
    if (values.length === 0) continue
    if (values.filter((v) => digit.test(v)).length / values.length < 0.6) continue
    numericCols++
    const head = (first.cells[c] ?? '').trim()
    if (head && !digit.test(head)) headerLike++
  }
  return numericCols > 0 && headerLike / numericCols >= 0.5
}
