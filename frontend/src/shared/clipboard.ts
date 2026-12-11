// 复制到剪贴板。
//
// 注意：浏览器只在“安全上下文”（https 或 localhost）里提供 navigator.clipboard。
// Agent 部署在内网、用 http://IP:端口 访问时没有这个接口，所以要退回到老办法：
// 放一个看不见的文本框，选中后执行 document.execCommand('copy')。

/** 复制文字，成功返回 true */
export async function copyText(text: string): Promise<boolean> {
  if (navigator.clipboard && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // 用户拒绝了权限等情况，继续尝试老办法
    }
  }
  const area = document.createElement('textarea')
  area.value = text
  area.setAttribute('readonly', '')
  area.style.position = 'fixed'
  area.style.top = '-1000px'
  area.style.opacity = '0'
  document.body.appendChild(area)
  area.select()
  let ok = false
  try {
    ok = document.execCommand('copy')
  } catch {
    ok = false
  }
  document.body.removeChild(area)
  return ok
}
