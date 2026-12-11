// 答复引用过的知识库文档“现在”的状态（有没有更新、删除），来源卡片用它提示。
// 一个会话里有很多条答复，每条都来问会很浪费：同一时刻的请求合并成一次，结果缓存一分钟。

import { getCitationStates } from '../api/endpoints'
import type { KBCitationState } from '../api/types'

const TTL = 60_000
const cache = new Map<number, { at: number; state: KBCitationState | null }>()
let waiting: { ids: Set<number>; promise: Promise<void> } | null = null

/** 读取几篇文档现在的状态；查不到的（例如已彻底删除）为 null */
export async function citationStates(ids: number[]): Promise<Map<number, KBCitationState | null>> {
  const now = Date.now()
  const missing = ids.filter((id) => (cache.get(id)?.at ?? 0) < now - TTL)
  if (missing.length) {
    if (!waiting) {
      const batch = new Set<number>()
      waiting = {
        ids: batch,
        // 等一小会儿，把同时渲染的几条答复的请求合在一起。
        promise: new Promise<void>((resolve) => setTimeout(resolve, 20)).then(async () => {
          waiting = null
          const list = [...batch]
          try {
            const { documents } = await getCitationStates(list)
            const found = new Map(documents.map((d) => [d.document_id, d]))
            for (const id of list) cache.set(id, { at: Date.now(), state: found.get(id) ?? null })
          } catch {
            // 查询失败就不提示，下次再试。
          }
        }),
      }
    }
    missing.forEach((id) => waiting!.ids.add(id))
    await waiting.promise
  }
  return new Map(ids.map((id) => [id, cache.get(id)?.state ?? null]))
}
