// 页面底部的轻提示（例如“已复制链接”），两秒后自动消失。

import { reactive } from 'vue'

export const toastState = reactive({ text: '', visible: false })
let timer: number | undefined

/** 显示一条提示 */
export function toast(text: string) {
  toastState.text = text
  toastState.visible = true
  window.clearTimeout(timer)
  timer = window.setTimeout(() => (toastState.visible = false), 2000)
}
