// 环境色点的颜色：由用户在资源管理的环境卡片上自己选，存在环境登记的 color 里。
// 以前按环境名字猜（生产红、预发黄……），名字不一定是这些标识，猜错比不猜更误导，所以改成自己选，没选是灰色。
// 只有红色在知识库上传框里醒目标红（放错库影响大的环境，一般是生产）。

import { t } from './i18n'

export const ENV_COLORS = ['red', 'orange', 'yellow', 'green', 'blue', 'gray'] as const
export type EnvColor = (typeof ENV_COLORS)[number]

export const envColorLabel: Record<EnvColor, string> = {
  red: t('红'),
  orange: t('橙'),
  yellow: t('黄'),
  green: t('绿'),
  blue: t('蓝'),
  gray: t('灰'),
}

/** 登记里的颜色，没选或认不出时是灰色 */
export function envColorOf(color: string | undefined | null): EnvColor {
  return (ENV_COLORS as readonly string[]).includes(color ?? '') ? (color as EnvColor) : 'gray'
}

/** 是不是红色环境（知识库上传框要醒目） */
export const isRedEnv = (env: { color?: string } | undefined | null) => envColorOf(env?.color) === 'red'
