// 后端存的出错原因是“原因。下一步怎么办。”，后面可能另起一行附着原文（“详情：……”，见后端 agent/explain.go）。
// 页面上只直接显示原因，原文收起来（shared/ui/ErrorText.vue）；表格这种放不下的地方只取原因。

import { tb } from './i18n'

const DETAIL_MARK = '\n详情：' // i18n-ignore

/** 把出错原因拆成给人看的说明（已翻译）和原文；没有原文时 detail 为空 */
export function splitError(text: string | null | undefined): { reason: string; detail: string } {
  const [reason, ...rest] = (text ?? '').split(DETAIL_MARK)
  return { reason: tb(reason), detail: rest.join(DETAIL_MARK) }
}
