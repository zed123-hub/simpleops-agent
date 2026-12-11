// 两个版本按行对比（最长公共子序列）。只给版本对比用：文档一般几百到两千行，太长时不算，页面提示改用下载对比。

export interface DiffLine {
  kind: 'same' | 'add' | 'del'
  text: string
}

/** 两边行数乘积超过这个数就不算了（大约 3000×3000，内存几十 MB） */
const MAX_CELLS = 9_000_000

/** 按行对比 a（旧）和 b（新）。返回 null 表示太长没算。 */
export function diffLines(a: string, b: string): DiffLine[] | null {
  const x = a.split('\n')
  const y = b.split('\n')
  // 去掉相同的开头和结尾，矩阵小很多
  let start = 0
  while (start < x.length && start < y.length && x[start] === y[start]) start++
  let endX = x.length
  let endY = y.length
  while (endX > start && endY > start && x[endX - 1] === y[endY - 1]) {
    endX--
    endY--
  }
  const midX = x.slice(start, endX)
  const midY = y.slice(start, endY)
  const n = midX.length
  const m = midY.length
  if (n * m > MAX_CELLS) return null

  // lcs[i][j]：midX[i:] 和 midY[j:] 的最长公共子序列长度（一维数组按行存）
  const width = m + 1
  const lcs = new Uint32Array((n + 1) * width)
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i * width + j] = midX[i] === midY[j] ? lcs[(i + 1) * width + j + 1] + 1 : Math.max(lcs[(i + 1) * width + j], lcs[i * width + j + 1])
    }
  }

  const out: DiffLine[] = x.slice(0, start).map((text) => ({ kind: 'same', text }))
  let i = 0
  let j = 0
  while (i < n && j < m) {
    if (midX[i] === midY[j]) {
      out.push({ kind: 'same', text: midX[i] })
      i++
      j++
    } else if (lcs[(i + 1) * width + j] >= lcs[i * width + j + 1]) {
      out.push({ kind: 'del', text: midX[i++] })
    } else {
      out.push({ kind: 'add', text: midY[j++] })
    }
  }
  while (i < n) out.push({ kind: 'del', text: midX[i++] })
  while (j < m) out.push({ kind: 'add', text: midY[j++] })
  for (const text of x.slice(endX)) out.push({ kind: 'same', text })
  return out
}

/** 只留改动和前后 context 行，中间省略的部分用 null 表示 */
export function foldDiff(lines: DiffLine[], context = 3): (DiffLine | null)[] {
  const keep = new Array<boolean>(lines.length).fill(false)
  lines.forEach((line, idx) => {
    if (line.kind === 'same') return
    for (let k = Math.max(0, idx - context); k <= Math.min(lines.length - 1, idx + context); k++) keep[k] = true
  })
  const out: (DiffLine | null)[] = []
  let skipped = false
  lines.forEach((line, idx) => {
    if (keep[idx]) {
      out.push(line)
      skipped = false
    } else if (!skipped) {
      out.push(null)
      skipped = true
    }
  })
  return out
}
