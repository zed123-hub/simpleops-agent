// 任务的通知方式（docs/design/30-任务通知与网页提醒.md）：能勾哪些渠道、怎么写成一句话。
// 渠道在“设定 › 通知”里配置（网页提醒是内置的一个），每个任务自己勾用哪些，没勾就不发。
// 任务编辑页、详情页共用一份渠道列表，第一次用到时读，之后用缓存（编辑页打开时再刷新一次）。

import { ref } from 'vue'
import { listNotifyChoices } from '../../api/endpoints'
import type { NotifyChoice, NotifyTarget } from '../../api/types'
import { t } from '../../shared/i18n'

export const notifyChoices = ref<NotifyChoice[]>([])
export const notifyChoicesError = ref('')
let loaded = false

/** 读渠道列表；force 为 true 时不用缓存 */
export async function loadNotifyChoices(force = false) {
  if (loaded && !force) return
  try {
    notifyChoices.value = await listNotifyChoices()
    notifyChoicesError.value = ''
    loaded = true
  } catch (e) {
    notifyChoicesError.value = (e as Error).message
  }
}

/** 网页提醒（内置渠道）的编号，读不到时为 0 */
export const inboxChoiceId = () => notifyChoices.value.find((c) => c.kind === 'inbox')?.id ?? 0

/** 把任务勾的通知方式写成一句话：“网页提醒、运维群、QQ 邮箱（a@x.com）”；一个都没勾时说明不会发 */
export function targetsText(targets: NotifyTarget[] | undefined): string {
  if (!targets?.length) return t('没有勾选通知方式，不会发送')
  return targets
    .map((x) => {
      const c = notifyChoices.value.find((c) => c.id === x.channel_id)
      const name = c ? c.name + (c.enabled ? '' : t('（已停用）')) : t('渠道 #{id}', { id: x.channel_id })
      return x.recipients.length ? t('{name}（{to}）', { name, to: x.recipients.join(t('、')) }) : name
    })
    .join(t('、'))
}
