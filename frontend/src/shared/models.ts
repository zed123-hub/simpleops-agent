// 配置好的模型列表（多个页面共用：对话输入框的模型选择、左下角的默认模型名、设定 › 模型）。
// 第一次用到时从后端载入；在设定里增删改后调用 reloadModels 刷新。

import { computed, reactive } from 'vue'
import { listModelProfiles } from '../api/endpoints'
import type { ModelProfile } from '../api/types'
import { locale, t } from './i18n'

export const modelState = reactive({
  profiles: [] as ModelProfile[],
  loaded: false,
  error: '',
})

/** 默认模型（没选模型的会话、告警自动调查都用它） */
export const defaultModel = computed(() => modelState.profiles.find((p) => p.is_default) ?? null)

/** 能选的模型（用不了的不出现在对话的选择框里） */
export const usableModels = computed(() => modelState.profiles.filter((p) => !p.error))

/**
 * 地方窄时用的短名字：起了名字就用名字，否则只写版本（例如 deepseek-flash）。
 * 全称（“厂商 · 版本”）放在鼠标悬停提示里。
 */
export function shortName(profile: ModelProfile | null | undefined): string {
  if (!profile) return t('默认模型')
  return profile.name?.trim() || profile.model || profile.display_name
}

let loading: Promise<void> | null = null

/** 载入模型列表；已经载入过就直接返回（force 为 true 时重新载入） */
export function reloadModels(force = true): Promise<void> {
  if (!force && (modelState.loaded || loading)) return loading ?? Promise.resolve()
  loading = listModelProfiles()
    .then((data) => {
      modelState.profiles = data.profiles
      modelState.loaded = true
      modelState.error = ''
    })
    .catch((e) => {
      modelState.error = (e as Error).message
    })
    .finally(() => {
      loading = null
    })
  return loading
}

/**
 * 把 token 数写成好读的样子：1234 → 1,234；12345 → 1.2 万（英文界面：12.3K、1.2M）
 */
export function formatTokens(n: number | undefined): string {
  const value = n ?? 0
  if (locale === 'en') {
    if (value < 10_000) return value.toLocaleString('en-US')
    return new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 }).format(value)
  }
  if (value >= 100_000_000) return `${(value / 100_000_000).toFixed(2)} 亿` // i18n-ignore
  if (value >= 10_000) return `${(value / 10_000).toFixed(value >= 1_000_000 ? 0 : 1)} 万` // i18n-ignore
  return value.toLocaleString('en-US')
}
