// 右侧面板的页签，和小字提示（ActivityLine）点开以后去哪里。
//
// 面板就是“内置浏览器”那个位置（features/browser/BrowserPanel.vue）。“来源”页签是浏览器本身，固定在第一个；
// 别的页签由各功能在启动时注册：项目记忆注册“记忆”，多 Agent 注册“协作”。只有“来源”时不显示页签栏。
//
// 小字提示（api/types.ts 的 Activity）点开时按 ref.kind 找页签：功能注册 kind → 页签（registerActivityKind），
// 页签组件从 browserState.targets[页签] 读到要看的对象（就是那一行的 ref）。
// 某些种类的提示想画成别的样子（例如带“撤销”按钮、询问卡片），用 registerActivityView 按 type 换组件。

import { computed, markRaw, reactive, type Component } from 'vue'
import type { Activity, ActivityRef } from '../api/types'
import { SOURCES_TAB, browserState } from './browser'

export interface PanelTab {
  /** 页签编号，也是 browserState.tab 的值 */
  id: string
  /** 页签上的名字（写成函数，界面语言切换后重新取：() => t('记忆')） */
  title: () => string
  /** 图标名（shared/ui/Icon.vue） */
  icon: string
  /** 页签内容。props：target（打开时要看的对象，通常是 ActivityRef）、targetKey（每次打开都变） */
  component: Component
  /** 排在第几个（小的在前，“来源”固定最前） */
  order: number
}

const registry = reactive({ tabs: [] as PanelTab[] })
const kindTabs = new Map<string, string>()
const views = new Map<string, Component>()

/** 注册的页签（不含“来源”），按 order 排好 */
export const panelTabs = computed(() => [...registry.tabs].sort((a, b) => a.order - b.order))

/** 注册一个页签（同一个 id 再注册会替换） */
export function registerPanelTab(tab: PanelTab) {
  registry.tabs = [...registry.tabs.filter((t) => t.id !== tab.id), { ...tab, component: markRaw(tab.component) }]
}

/** 打开某个页签，target 是要看的对象（页签组件自己解读） */
export function openPanelTab(tab: string, target?: unknown) {
  browserState.tab = tab
  browserState.targets = { ...browserState.targets, [tab]: target }
  browserState.targetKey++
  browserState.visible = true
}

/**
 * 取走打开某个页签时要看的对象，取一次就清掉。页签自己记着现在看到哪里的（例如“协作”）用它：
 * 去别的页签再切回来接着看原来的，不会又跳回上一次点开的那个。
 */
export function takePanelTarget<T>(tab: string): T | undefined {
  const { [tab]: target, ...rest } = browserState.targets
  if (target !== undefined) browserState.targets = rest
  return target as T | undefined
}

/** 显示“来源”页签（浏览器） */
export function showSources() {
  browserState.tab = SOURCES_TAB
}

/** 小字提示的 ref.kind 点开后去哪个页签 */
export function registerActivityKind(kind: string, tab: string) {
  kindTabs.set(kind, tab)
}

/** 这行小字提示点开以后去的页签；没有 ref、或者没人注册这个 kind 时为空（这一行不可点） */
export function activityTab(ref?: ActivityRef): string | undefined {
  if (!ref) return undefined
  const tab = kindTabs.get(ref.kind)
  return tab && registry.tabs.some((t) => t.id === tab) ? tab : undefined
}

/**
 * 点开一行小字提示：去对应的页签并定位到那个对象。返回有没有打开。
 * target 是交给页签的对象，不给时就是这一行的 ref；页签还要知道别的（例如“协作”要知道是哪条答复）时由那种提示自己给。
 */
export function openActivity(activity: Activity, target?: unknown): boolean {
  const tab = activityTab(activity.ref)
  if (!tab) return false
  openPanelTab(tab, target ?? activity.ref)
  return true
}

/** 某种 type 的小字提示换成别的组件画（props：activity、messageId） */
export function registerActivityView(type: string, component: Component) {
  views.set(type, markRaw(component))
}

/** 这种 type 的提示用哪个组件画；没注册的用通用的 ActivityLine */
export function activityView(type: string): Component | undefined {
  return views.get(type)
}
