<!--
  左侧的会话树：文件夹（可折叠）+ 未归类的会话。
  - 右键或点“⋯”：改名、移到文件夹、删除；文件夹还可以设“默认技能”（文件夹里的会话都固定使用）；
  - 可以把会话拖进文件夹；
  - 改名直接在原位置编辑，Enter 保存，Esc 取消。
-->
<script setup lang="ts">
import { computed, nextTick, reactive, ref } from 'vue'
import type { Conversation, Folder } from '../../api/types'
import { showContextMenu, type MenuItem } from '../../shared/contextMenu'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import FolderSkillsDialog from '../skills/FolderSkillsDialog.vue'
import { displayTitle, type ConversationStore } from './useConversations'

const props = defineProps<{ store: ConversationStore }>()
const emit = defineEmits<{ select: [id: number] }>()

const collapsed = reactive<Record<number, boolean>>({}) // 折叠起来的文件夹
const editing = ref<string | null>(null) // 正在改名的项，例如 "c12" 或 "f3"
const editText = ref('')
const dragOver = ref<number | 'root' | null>(null)
const skillFolder = ref<Folder | null>(null) // 正在设置默认技能的文件夹

const unfiled = computed(() => props.store.conversations.value.filter((c) => c.folder_id === null))
const inFolder = (folder: Folder) => props.store.conversations.value.filter((c) => c.folder_id === folder.id)

/** 执行一个操作，失败时提示原因 */
async function attempt(action: () => Promise<unknown>) {
  try {
    await action()
  } catch (e) {
    toast((e as Error).message)
  }
}

// —— 原位改名 ——
async function startEdit(key: string, text: string) {
  editing.value = key
  editText.value = text
  await nextTick()
  const input = document.querySelector<HTMLInputElement>('.tree input.rename')
  input?.focus()
  input?.select()
}
async function commitEdit(target: Conversation | Folder, isFolder: boolean) {
  // 回车提交后输入框被移除，还会再触发一次 blur；按 Esc 取消后也会触发 blur。
  // editing 已经清空就说明这次编辑结束了，不再重复提交。
  if (editing.value === null) return
  const text = editText.value.trim()
  editing.value = null
  if (!text) return
  if (isFolder) {
    if (text !== (target as Folder).name) await attempt(() => props.store.renameFolder(target as Folder, text))
  } else if (text !== (target as Conversation).title) {
    await attempt(() => props.store.rename(target as Conversation, text))
  }
}

// —— 菜单 ——
function conversationMenu(event: MouseEvent, conv: Conversation) {
  const folderItems: MenuItem[] = [
    { label: t('未归类'), icon: 'chat', disabled: conv.folder_id === null, action: () => attempt(() => props.store.move(conv, null)) },
    ...props.store.folders.value.map((f) => ({
      label: f.name,
      icon: 'folder',
      disabled: conv.folder_id === f.id,
      action: () => attempt(() => props.store.move(conv, f.id)),
    })),
  ]
  showContextMenu(event, [
    { label: t('重命名'), icon: 'edit', action: () => startEdit(`c${conv.id}`, displayTitle(conv)) },
    { label: t('移到文件夹'), icon: 'folder', children: folderItems },
    {
      label: t('删除会话'),
      icon: 'trash',
      danger: true,
      separator: true,
      action: () => {
        if (window.confirm(t('删除会话“{displayTitle}”？聊天记录会一起删除，不能恢复。', { displayTitle: displayTitle(conv) }))) attempt(() => props.store.remove(conv))
      },
    },
  ])
}

function folderMenu(event: MouseEvent, folder: Folder) {
  showContextMenu(event, [
    { label: t('在此文件夹新建会话'), icon: 'plus', action: () => attempt(() => props.store.create(folder.id)) },
    { label: t('重命名'), icon: 'edit', action: () => startEdit(`f${folder.id}`, folder.name) },
    { label: t('默认技能…'), icon: 'book', action: () => (skillFolder.value = folder) },
    {
      label: t('删除文件夹'),
      icon: 'trash',
      danger: true,
      separator: true,
      action: () => {
        if (window.confirm(t('删除文件夹“{name}”？里面的会话会移回“未归类”，不会被删除。', { name: folder.name })))
          attempt(() => props.store.removeFolder(folder))
      },
    },
  ])
}

/** 新建文件夹并马上进入改名状态（左侧栏标题上的按钮调用） */
async function newFolder() {
  await attempt(async () => {
    const folder = await props.store.createFolder(t('新建文件夹'))
    if (folder) await startEdit(`f${folder.id}`, folder.name)
  })
}
defineExpose({ newFolder })

// —— 拖动会话到文件夹 ——
function onDragStart(event: DragEvent, conv: Conversation) {
  event.dataTransfer?.setData('text/plain', String(conv.id))
}
function onDrop(event: DragEvent, folderId: number | null) {
  dragOver.value = null
  const id = Number(event.dataTransfer?.getData('text/plain'))
  const conv = props.store.conversations.value.find((c) => c.id === id)
  if (conv && conv.folder_id !== folderId) attempt(() => props.store.move(conv, folderId))
}
</script>

<template>
  <div class="tree">
    <!-- 文件夹 -->
    <div
      v-for="folder in store.folders.value"
      :key="`f${folder.id}`"
      class="folder"
      :class="{ over: dragOver === folder.id }"
      @dragover.prevent="dragOver = folder.id"
      @dragleave="dragOver = null"
      @drop.prevent="onDrop($event, folder.id)"
    >
      <div class="row folder-row" @click="collapsed[folder.id] = !collapsed[folder.id]" @contextmenu="folderMenu($event, folder)">
        <Icon :name="collapsed[folder.id] ? 'chevron-right' : 'chevron-down'" :size="14" />
        <Icon name="folder" :size="15" />
        <input
          v-if="editing === `f${folder.id}`"
          v-model="editText"
          class="rename"
          @click.stop
          @keydown.enter="commitEdit(folder, true)"
          @keydown.esc="editing = null"
          @blur="commitEdit(folder, true)"
        />
        <span v-else class="title">{{ folder.name }}</span>
        <span class="count">{{ inFolder(folder).length }}</span>
        <button class="icon more" :title="t('更多')" @click.stop="folderMenu($event, folder)"><Icon name="more" /></button>
      </div>
      <template v-if="!collapsed[folder.id]">
        <div
          v-for="conv in inFolder(folder)"
          :key="conv.id"
          class="row conv nested"
          :class="{ active: conv.id === store.activeId.value }"
          :title="displayTitle(conv)"
          draggable="true"
          @dragstart="onDragStart($event, conv)"
          @click="emit('select', conv.id)"
          @contextmenu="conversationMenu($event, conv)"
        >
          <input
            v-if="editing === `c${conv.id}`"
            v-model="editText"
            class="rename"
            @click.stop
            @keydown.enter="commitEdit(conv, false)"
            @keydown.esc="editing = null"
            @blur="commitEdit(conv, false)"
          />
          <span v-else class="title">{{ displayTitle(conv) }}</span>
          <span v-if="conv.answering" class="answering" :title="t('正在回答（在服务端后台进行，离开也不会停）')"></span>
          <button class="icon more" :title="t('更多')" @click.stop="conversationMenu($event, conv)"><Icon name="more" /></button>
        </div>
        <div v-if="inFolder(folder).length === 0" class="empty-folder muted small">{{ t('空文件夹，可以把会话拖进来') }}</div>
      </template>
    </div>

    <!-- 未归类的会话 -->
    <div
      class="root-drop"
      :class="{ over: dragOver === 'root' }"
      @dragover.prevent="dragOver = 'root'"
      @dragleave="dragOver = null"
      @drop.prevent="onDrop($event, null)"
    >
      <div v-if="store.folders.value.length && unfiled.length" class="group-label">{{ t('未归类') }}</div>
      <div
        v-for="conv in unfiled"
        :key="conv.id"
        class="row conv"
        :class="{ active: conv.id === store.activeId.value }"
        :title="displayTitle(conv)"
        draggable="true"
        @dragstart="onDragStart($event, conv)"
        @click="emit('select', conv.id)"
        @contextmenu="conversationMenu($event, conv)"
      >
        <input
          v-if="editing === `c${conv.id}`"
          v-model="editText"
          class="rename"
          @click.stop
          @keydown.enter="commitEdit(conv, false)"
          @keydown.esc="editing = null"
          @blur="commitEdit(conv, false)"
        />
        <span v-else class="title">{{ displayTitle(conv) }}</span>
        <span v-if="conv.answering" class="answering" :title="t('正在回答（在服务端后台进行，离开也不会停）')"></span>
        <button class="icon more" :title="t('更多')" @click.stop="conversationMenu($event, conv)"><Icon name="more" /></button>
      </div>
    </div>
    <p v-if="store.conversations.value.length === 0" class="muted small hint">{{ t('还没有会话，点上面的“新对话”开始。') }}</p>
    <FolderSkillsDialog v-if="skillFolder" :folder="skillFolder" @close="skillFolder = null" />
  </div>
</template>

<style scoped>
.tree { display: flex; flex-direction: column; gap: 1px; }
.row { display: flex; align-items: center; gap: 6px; padding: 6px 8px; border-radius: var(--radius-sm); cursor: pointer; min-height: 32px; color: var(--color-text); }
.row:hover { background: var(--color-surface-2); }
.row.active { background: var(--color-surface-2); font-weight: 500; }
.row.active::before { content: ''; width: 3px; height: 16px; border-radius: 2px; background: var(--color-accent); margin-left: -6px; margin-right: 1px; }
.row.nested { padding-left: 28px; }
.title { flex: 1; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.answering { width: 7px; height: 7px; flex-shrink: 0; border-radius: 50%; background: var(--color-accent); animation: answering 1.2s ease-in-out infinite; }
@keyframes answering { 0%, 100% { opacity: 0.3; } 50% { opacity: 1; } }
.folder-row { color: var(--color-text-muted); }
.folder-row .title { color: var(--color-text); }
.count { font-size: 11px; color: var(--color-text-muted); }
.more { opacity: 0; padding: 2px; }
.row:hover .more { opacity: 1; }
.rename { flex: 1; min-width: 0; padding: 2px 6px; font-size: 13px; }
.folder.over, .root-drop.over { background: var(--color-accent-soft); border-radius: var(--radius-sm); }
.root-drop { min-height: 24px; }
.group-label { font-size: 11px; color: var(--color-text-muted); padding: 10px 8px 4px; }
.empty-folder { padding: 4px 8px 6px 30px; }
.hint { padding: 4px 8px; }
</style>
