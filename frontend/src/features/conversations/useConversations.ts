// 会话和文件夹的状态与操作（左侧栏使用）。
//
// 会话和文件夹都属于当前选中的“项目 + 环境”，切换环境时重新载入。
// 文件夹只有一层；删除文件夹时，里面的会话回到“未归类”，不会被删除。
// 只列出自己的会话（会话按账号分开）。有会话正在回答时每 5 秒刷新一次，侧栏的“回答中”标记随之消失。

import { onScopeDispose, ref, watch, type Ref } from 'vue'
import {
  createConversation,
  createFolder as apiCreateFolder,
  deleteConversation,
  deleteFolder,
  listConversations,
  listFolders,
  renameFolder as apiRenameFolder,
  updateConversation,
} from '../../api/endpoints'
import type { Conversation, Folder, Scope } from '../../api/types'
import { t } from '../../shared/i18n'

/**
 * 新会话的默认标题：叫“新对话”，以前叫“新会话”。第一次提问后后端会把标题改成问题本身。
 * 这是后端存的原文，比较时不能翻译；显示时再翻译（displayTitle）。
 */
const DEFAULT_TITLES = ['新对话', '新会话'] // i18n-ignore

/** 还没问过问题的空会话（标题还是默认的）。点“新对话”时直接用它，不再新建一个 */
export function isBlankConversation(conv: Conversation | null | undefined): boolean {
  return !!conv && DEFAULT_TITLES.includes(conv.title)
}

/** 列表和标题栏里显示的标题：以前建的空会话叫“新会话”，统一显示成“新对话” */
export function displayTitle(conv: Conversation): string {
  return isBlankConversation(conv) ? t('新对话') : conv.title
}

export function useConversations(scope: Ref<Scope | null>) {
  const conversations = ref<Conversation[]>([])
  const folders = ref<Folder[]>([])
  const activeId = ref<number | null>(null)
  const error = ref('')
  let pollTimer: ReturnType<typeof setTimeout> | undefined

  /** 重新载入会话和文件夹。selectFirst 为 true 时选中最近的会话。 */
  async function refresh(selectFirst = false) {
    if (!scope.value) return
    clearTimeout(pollTimer)
    error.value = ''
    try {
      const [convData, folderData] = await Promise.all([listConversations(scope.value), listFolders(scope.value)])
      conversations.value = convData.conversations
      folders.value = folderData.folders
      if (selectFirst) activeId.value = conversations.value[0]?.id ?? null
    } catch (e) {
      error.value = (e as Error).message
    }
    // 有会话正在回答：过一会儿再刷新，直到都答完。
    if (conversations.value.some((c) => c.answering)) pollTimer = setTimeout(() => refresh(), 5000)
  }
  onScopeDispose(() => clearTimeout(pollTimer))

  /** 新建会话（可以直接放进某个文件夹） */
  async function create(folderId?: number) {
    if (!scope.value) return
    const conv = await createConversation(scope.value)
    if (folderId) await updateConversation(conv.id, { folder_id: folderId })
    await refresh()
    activeId.value = conv.id
  }

  async function rename(conv: Conversation, title: string) {
    await updateConversation(conv.id, { title })
    conv.title = title.trim()
  }

  /** 移到文件夹；folderId 为 null 表示移回“未归类” */
  async function move(conv: Conversation, folderId: number | null) {
    await updateConversation(conv.id, { folder_id: folderId ?? 0 })
    conv.folder_id = folderId
  }

  async function remove(conv: Conversation) {
    await deleteConversation(conv.id)
    conversations.value = conversations.value.filter((c) => c.id !== conv.id)
    if (activeId.value === conv.id) activeId.value = conversations.value[0]?.id ?? null
  }

  /** 新建文件夹，返回它（左侧栏会让用户马上改名） */
  async function createFolder(name: string): Promise<Folder | null> {
    if (!scope.value) return null
    const folder = await apiCreateFolder(scope.value, uniqueName(name))
    folders.value = [...folders.value, folder].sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'))
    return folder
  }

  async function renameFolder(folder: Folder, name: string) {
    await apiRenameFolder(folder.id, name)
    folder.name = name.trim()
  }

  async function removeFolder(folder: Folder) {
    await deleteFolder(folder.id)
    folders.value = folders.value.filter((f) => f.id !== folder.id)
    for (const conv of conversations.value) if (conv.folder_id === folder.id) conv.folder_id = null
  }

  /** 文件夹不能重名：“新建文件夹”已存在时改成“新建文件夹 2” */
  function uniqueName(base: string): string {
    const names = new Set(folders.value.map((f) => f.name))
    if (!names.has(base)) return base
    let i = 2
    while (names.has(`${base} ${i}`)) i++
    return `${base} ${i}`
  }

  watch(scope, () => refresh(true))

  return { conversations, folders, activeId, error, refresh, create, rename, move, remove, createFolder, renameFolder, removeFolder }
}

export type ConversationStore = ReturnType<typeof useConversations>
