// 按需加载的整页：点到时才下载这一页的脚本，首次打开网页快得多。
//
// 用在从侧栏点进去的大页面（故障、任务、资源管理、设定……），对话页是首页，照常一起下载。
// 没下载成时显示 PageLoadFailed：多半是 SimpleOps 升级过，还开着的旧页面要的脚本已经没有了，刷新就好。

import { defineAsyncComponent, type Component } from 'vue'
import PageLoadFailed from './ui/PageLoadFailed.vue'

export function lazyPage<T extends Component>(load: () => Promise<{ default: T }>): T {
  return defineAsyncComponent({ loader: load, errorComponent: PageLoadFailed })
}
