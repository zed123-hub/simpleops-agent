// 还没接数据库时的“连接数据库”页面要用的东西（见 SetupDatabaseView.vue、后端 httpapi/setup_router.go）。
import { t } from '../../shared/i18n'

/** GET /api/v1/setup 的回答：程序名、版本、要建的库名、要不要 pgvector */
export interface SetupInfo {
  setup: boolean
  product: string
  name: string
  version: string
  database: string
  need_vector: boolean
}

/** 问一下现在是不是还在“接数据库”模式：返回 null 表示已经正常启动（这个接口 404） */
export async function loadSetupInfo(): Promise<SetupInfo | null> {
  const r = await fetch('/api/v1/setup')
  if (r.status === 404) return null
  if (!r.ok) throw new Error(t('请求失败（HTTP {status}）', { status: r.status }))
  return (await r.json()) as SetupInfo
}
