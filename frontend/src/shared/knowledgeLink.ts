// Agent 接的自家知识库平台（SimpleOps Knowledge）在哪（GET /api/v1/knowledge/platform）。
//   - 侧栏“知识库”只在接了知识库平台时显示，点了在新标签页打开平台网页（平台有自己的登录）；
//   - 右侧内置浏览器里看知识库文档时，“在知识库中打开”跳到平台的文档页；
//   - 设定 › 知识库 保存、断开后调 reloadKnowledgeLink 刷新。
// 别人的知识库（在资源管理登记成 MCP、勾了“这是知识库”）不在这里，它们没有网页可跳。

import { reactive } from 'vue'
import { getKnowledgeLink } from '../api/endpoints'
import { t } from './i18n'
import { toast } from './toast'

export const knowledgeLink = reactive({
  loaded: false,
  configured: false,
  /** 浏览器打开知识库平台的地址；平台连不上时为空 */
  publicURL: '',
  error: '',
})

export async function reloadKnowledgeLink(): Promise<void> {
  try {
    const r = await getKnowledgeLink()
    knowledgeLink.configured = r.configured
    knowledgeLink.publicURL = (r.public_url ?? '').replace(/\/+$/, '')
    knowledgeLink.error = r.error ?? ''
  } catch (e) {
    knowledgeLink.configured = false
    knowledgeLink.publicURL = ''
    knowledgeLink.error = (e as Error).message
  } finally {
    knowledgeLink.loaded = true
  }
}

/** 知识库平台里某一页的地址（path 以 # 开头，例如 #/knowledge/12）；没有地址时返回空 */
export function knowledgePlatformURL(path = ''): string {
  return knowledgeLink.publicURL ? `${knowledgeLink.publicURL}/${path}` : ''
}

/** 在新标签页打开知识库平台（或其中一页） */
export function openKnowledgePlatform(path = ''): boolean {
  const url = knowledgePlatformURL(path)
  if (!url) return false
  window.open(url, '_blank', 'noopener')
  return true
}

/** 在知识库平台里打开一篇文档（编辑、审核、看历史版本）；平台没接上时说一声，不会点了没反应 */
export function openKnowledgeDocument(id: number) {
  if (!openKnowledgePlatform(`#/knowledge/${id}`)) toast(t('知识库平台现在打不开，请到“设定 › 知识库”看看连接'))
}
