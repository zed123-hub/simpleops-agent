// 知识库目录树的小工具：后端返回的是平铺的目录列表（每个目录记着 parent_id），这里拼成树。

import { ApiError } from '../../api/http'
import type { KBDocument, KBFolder, SensitiveFinding } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'

export interface FolderNode {
  folder: KBFolder
  children: FolderNode[]
  depth: number
}

/** 拼成树，同一层按名字排序（中文按拼音） */
export function buildTree(folders: KBFolder[]): FolderNode[] {
  const byParent = new Map<number | null, KBFolder[]>()
  for (const f of folders) {
    const list = byParent.get(f.parent_id) ?? []
    list.push(f)
    byParent.set(f.parent_id, list)
  }
  const build = (parent: number | null, depth: number): FolderNode[] =>
    (byParent.get(parent) ?? [])
      .sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'))
      .map((folder) => ({ folder, depth, children: build(folder.id, depth + 1) }))
  return build(null, 0)
}

/** 按树的顺序展开成一列（选择目录的下拉框用），可以排除某个目录和它的子目录（移动目录时不能移到自己下面） */
export function flatten(nodes: FolderNode[], exclude?: number): FolderNode[] {
  const out: FolderNode[] = []
  const walk = (list: FolderNode[]) => {
    for (const node of list) {
      if (node.folder.id === exclude) continue
      out.push(node)
      walk(node.children)
    }
  }
  walk(nodes)
  return out
}

/** 目录的完整路径，例如“运维手册 / 数据库” */
export function folderPath(folders: KBFolder[], id: number | null): string {
  const byId = new Map(folders.map((f) => [f.id, f]))
  const names: string[] = []
  let current = id === null ? undefined : byId.get(id)
  while (current && names.length < 20) {
    names.unshift(current.name)
    current = current.parent_id === null ? undefined : byId.get(current.parent_id)
  }
  return names.length ? names.join(' / ') : t('根目录')
}

/** 索引状态徽章：文字、样式和鼠标悬停时的说明 */
export interface IndexBadge {
  label: string
  cls: string
  hint: string
}

/**
 * 文档的索引状态徽章。除了索引状态，还看当前版本的向量覆盖（vectors），
 * 这样能一眼分清“关键词 + 向量都能检索到”和“只有关键词（没配置向量模型 / 向量没算成）”。
 */
export function indexBadge(doc: Pick<KBDocument, 'index_status' | 'index_error' | 'vectors'>): IndexBadge {
  const v = doc.vectors
  switch (doc.index_status) {
    case 'indexing':
      return {
        label: t('更新向量中'),
        cls: 'running',
        hint: v ? t('新版本正在后台用 {model} 计算向量，算完自动切换；期间检索用的是上一版', { model: v.model }) : t('新版本正在后台计算向量，算完自动切换；期间检索用的是上一版'),
      }
    case 'failed':
      return { label: t('索引失败'), cls: 'error', hint: doc.index_error || t('建索引失败，可以点“重新建索引”') }
    case 'partial':
      return {
        label: v ? t('只有关键词 · 向量 {embedded}/{total}', { embedded: v.embedded, total: v.total }) : t('只有关键词'),
        cls: 'warn',
        hint: t('向量没算成，暂时只能用关键词检索到；后台会自动重试') + (doc.index_error ? t('。原因：{error}', { error: doc.index_error }) : ''),
      }
  }
  if (!v) return { label: t('只有关键词'), cls: 'empty', hint: t('没有配置向量模型，只用关键词检索。管理员可以在“设定 › 知识库”配置向量模型') }
  if (v.embedded < v.total) {
    return { label: t('向量 {embedded}/{total}', { embedded: v.embedded, total: v.total }), cls: 'warn', hint: t('还有 {n} 段没有向量（向量模型可能刚切换），后台会补算', { n: v.total - v.embedded }) }
  }
  return { label: t('关键词 + 向量'), cls: 'ok', hint: t('{total} 段都已用 {model} 算好向量，按关键词和语义都能检索到', { total: v.total, model: v.model }) }
}

/** 图片理解的进度（docs/design/18）：排队中、识别中 x/y、出错；没有要识别的或已识别完不显示 */
export function imageBadge(doc: Pick<KBDocument, 'image_status' | 'image_total' | 'image_done' | 'image_error'>): IndexBadge | null {
  switch (doc.image_status) {
    case 'pending':
      return { label: t('图片排队中'), cls: 'running', hint: t('文档里的图片在排队等图片理解模型识别，识别完自动保存成新版本') }
    case 'running':
      return {
        label: t('识别图片 {image_done}/{image_total}', { image_done: doc.image_done, image_total: doc.image_total }),
        cls: 'running',
        hint: t('正在一张一张识别文档里的图片，识别完自动保存成新版本') + (doc.image_error ? t('。最近一次出错：{error}', { error: doc.image_error }) : ''),
      }
    case 'failed':
      return { label: t('图片识别出错'), cls: 'error', hint: doc.image_error || t('图片识别出错，可以点“重新解析”再试') }
  }
  return null
}

/** 图片还在排队或识别中 */
export const imagesBusy = (doc?: Pick<KBDocument, 'image_status'> | null) => doc?.image_status === 'pending' || doc?.image_status === 'running'

/** 一句话说明文档的向量情况，显示在文档详情的属性行里 */
export function vectorText(doc: Pick<KBDocument, 'vectors'>): string {
  const v = doc.vectors
  if (!v) return t('只用关键词检索（没配置向量模型）')
  return t('向量 {embedded}/{total} 段（{model}）', { embedded: v.embedded, total: v.total, model: v.model })
}

/** 文档来源的文字 */
export const originText: Record<string, string> = {
  upload: t('上传'),
  editor: t('在线新建'),
  incident: t('故障复盘'),
  git: t('Git 同步'),
}

/** 把“a, b，c”这样的文字拆成列表 */
export function splitList(text: string): string[] {
  return text
    .split(/[,，\s]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export const dateText = (iso?: string | null) => (iso ? new Date(iso).toLocaleDateString(dateLocale) : '—')
export const timeText = (iso?: string | null) => (iso ? new Date(iso).toLocaleString(dateLocale) : '—')

/** 从保存失败的错误里取出“疑似敏感信息”列表（后端返回 409 + sensitive）；不是这种错误时返回 null */
export function sensitiveFindings(e: unknown): SensitiveFinding[] | null {
  if (e instanceof ApiError && e.status === 409 && Array.isArray(e.data.sensitive)) return e.data.sensitive as SensitiveFinding[]
  return null
}

/** 目录筛选：all 当前库的全部文档、root 没放进目录的文档、数字是目录 ID */
export type FolderSel = 'all' | 'root' | number

/** 项目里的一个环境：id 是环境库的标识（文档的 environment），name 给人看 */
export interface EnvOption {
  id: string
  name: string
  /** 环境色点的颜色（见 shared/envColor.ts） */
  color?: string
}

/** 去掉标题路径里和文档标题重复的一级标题：“主机磁盘满处理 > 找大文件”→“找大文件”（后端来源标题同样处理） */
export function headingBelowTitle(title: string, heading: string | null | undefined): string {
  if (!heading || heading === title) return ''
  return heading.startsWith(title + ' > ') ? heading.slice(title.length + 3) : heading
}

/** 标题带上文件名的扩展名（和后端 rag.DisplayName 一样）：标题已经带扩展名时就是标题 */
export function withExtension(title: string, fileName?: string): string {
  let ext = /\.[^./\\]+$/.exec(fileName ?? '')?.[0] ?? ''
  if (!fileName) {
    // 没有原件（页面上新建的）正文是 Markdown，按 .md 显示；标题自己像带了扩展名时不再加
    if (/\.[A-Za-z0-9]{1,6}$/.test(title)) return title
    ext = '.md'
  }
  if (!ext || title.toLowerCase().endsWith(ext.toLowerCase())) return title
  return title + ext
}

/** 列表上显示的名字：标题带上原件的扩展名（值班手册.docx）；老版本后端没有 display_name 时用标题 */
export function docName(doc: Pick<KBDocument, 'title' | 'display_name'>): string {
  return doc.display_name || doc.title
}
