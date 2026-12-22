/**
 * 资源管理每个页签里的“列表工具”：搜索、卡片/列表切换、分页。
 *   - 搜索只在浏览器里过滤已经读到的资源（一个环境的资源不会多到要后端分页）。
 *     空格隔开的几个词都要出现才算匹配，不分大小写；查哪些字段由调用方的 text 决定。
 *   - 卡片/列表：每个页签分别记在浏览器里。没选过时，资源少（不超过 AUTO_LIST_OVER 个）用卡片，多了用列表。
 *   - 超过 PAGE_SIZE 个分页；搜索词变了回到第 1 页，删掉资源后页数变少时停在最后一页。
 * 返回的是 reactive 对象，模板里直接写 hostList.query、hostList.shown（里面的 ref 自动展开）。
 */

import { computed, reactive, ref, watch } from 'vue'
import type { ResourceSection } from './sections'

export type ViewMode = 'card' | 'list'

/** 一页最多显示几个 */
export const PAGE_SIZE = 20
/** 没选过显示方式时，超过这个数就用列表 */
export const AUTO_LIST_OVER = 12

const VIEW_KEY = 'simpleops-agent-resource-view'

function readViews(): Partial<Record<ResourceSection, ViewMode>> {
  try {
    return JSON.parse(localStorage.getItem(VIEW_KEY) ?? '{}')
  } catch {
    return {}
  }
}

function saveView(section: ResourceSection, mode: ViewMode) {
  localStorage.setItem(VIEW_KEY, JSON.stringify({ ...readViews(), [section]: mode }))
}

export function useListView<T>(section: ResourceSection, items: () => T[], text: (item: T) => string) {
  const query = ref('')
  const page = ref(1)
  const chosen = ref<ViewMode | undefined>(readViews()[section])

  const all = computed(items)
  const view = computed<ViewMode>(() => chosen.value ?? (all.value.length > AUTO_LIST_OVER ? 'list' : 'card'))
  const filtered = computed(() => {
    const words = query.value.trim().toLowerCase().split(/\s+/).filter(Boolean)
    if (!words.length) return all.value
    return all.value.filter((item) => {
      const haystack = text(item).toLowerCase()
      return words.every((w) => haystack.includes(w))
    })
  })
  const pageCount = computed(() => Math.max(1, Math.ceil(filtered.value.length / PAGE_SIZE)))
  const shown = computed(() => filtered.value.slice((page.value - 1) * PAGE_SIZE, page.value * PAGE_SIZE))

  watch(query, () => (page.value = 1))
  watch(pageCount, (n) => {
    if (page.value > n) page.value = n
  })

  function setView(mode: ViewMode) {
    chosen.value = mode
    saveView(section, mode)
  }

  return reactive({
    query,
    page,
    view,
    setView,
    total: computed(() => all.value.length),
    matched: computed(() => filtered.value.length),
    pageCount,
    shown,
  })
}

/** 拼搜索用的文字：空值跳过，标签写成 key=value */
export function searchText(...parts: (string | number | string[] | Record<string, string> | null | undefined)[]): string {
  return parts
    .flatMap((p) => {
      if (p == null) return []
      if (Array.isArray(p)) return p
      if (typeof p === 'object') return Object.entries(p).map(([k, v]) => `${k}=${v}`)
      return [String(p)]
    })
    .join(' ')
}
