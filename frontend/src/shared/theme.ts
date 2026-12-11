// 外观切换：浅色 / 深色 / 黑色 / 跟随系统。选择保存在浏览器里。
// 具体颜色在 styles/theme.css，这里只负责给 <html> 加上 data-theme 属性：
//   浅色 → data-theme="light"；深色 → data-theme="dark"（带海军蓝的深色）；
//   黑色 → data-theme="dark" 再加 data-variant="black"（近黑的中性色）。黑色是深色的一种，
//   组件里写给 [data-theme='dark'] 的样式（代码高亮、图表配色等）对黑色同样生效。

import { ref } from 'vue'

export type ThemeChoice = 'light' | 'dark' | 'black' | 'system'

const STORAGE_KEY = 'simpleops-agent-theme'
const media = window.matchMedia('(prefers-color-scheme: dark)')

/** 当前选择（响应式，设置页面用它显示选中项） */
export const themeChoice = ref<ThemeChoice>((localStorage.getItem(STORAGE_KEY) as ThemeChoice) || 'system')

/** 现在实际显示的是不是深色（“跟随系统”时取决于系统设置） */
export const darkActive = ref(false)

/** 把选择应用到页面 */
function apply() {
  const choice = themeChoice.value
  darkActive.value = choice === 'dark' || choice === 'black' || (choice === 'system' && media.matches)
  const root = document.documentElement
  root.dataset.theme = darkActive.value ? 'dark' : 'light'
  if (choice === 'black') root.dataset.variant = 'black'
  else delete root.dataset.variant
}

/** 修改外观 */
export function setTheme(choice: ThemeChoice) {
  themeChoice.value = choice
  localStorage.setItem(STORAGE_KEY, choice)
  apply()
}

/** 启动时调用一次；“跟随系统”时，系统切换深浅色会自动跟着变 */
export function initTheme() {
  apply()
  media.addEventListener('change', apply)
}
