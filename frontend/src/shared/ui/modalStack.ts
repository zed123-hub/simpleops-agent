/**
 * 打开着的弹窗的先后顺序。弹窗里还能再开弹窗（例如 MCP 表单里点“管理凭据和令牌”），
 * 按 Esc 时只关最上面那个，不能连底下正在填的表单一起关掉。
 */
const stack: number[] = []
let next = 0

/** 打开时登记，返回这个弹窗的编号 */
export function pushModal(): number {
  next += 1
  stack.push(next)
  return next
}

/** 关闭时注销 */
export function popModal(id: number) {
  const i = stack.indexOf(id)
  if (i >= 0) stack.splice(i, 1)
}

/** 是不是最上面那个弹窗 */
export function isTopModal(id: number): boolean {
  return stack[stack.length - 1] === id
}
