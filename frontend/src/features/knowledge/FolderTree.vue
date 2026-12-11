<!--
  知识库左侧的目录树。
    全部文档：当前库（环境库或项目通用库）的全部文档；未归类：没有放进任何目录的文档；下面是目录（可以多层）。
    点目录看里面的文档；右键（或悬停时的“…”）可以新建子目录、重命名、移动、删除，管理员还能把整个目录移到其他库；
    把右边列表里的文档拖到目录上就是移动。展开 / 收起的状态记在浏览器里。
  这个组件只负责显示和发出事件，增删改由 KnowledgeView 调接口。
  Git 同步（docs/design/26）：绑定了 Git 的文件夹带“Git”标记（同步中、失败也标出来），菜单里有立即同步、同步记录、同步设置、
  解除绑定；同步建出的子文件夹带锁，内容只能在 Git 上改，菜单只有“同步记录”，也不能把文档拖进去。管理员在普通文件夹的菜单里、
  或目录树上方的按钮“绑定 Git”。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import type { KBFolder, KBGitSource } from '../../api/types'
import { showContextMenu, type MenuItem } from '../../shared/contextMenu'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { buildTree, type FolderNode, type FolderSel } from './folders'
import { runBadge, sourceLine } from './gitsync'

const props = defineProps<{
  folders: KBFolder[]
  selected: FolderSel
  editable: boolean
  canChangeLibrary?: boolean
  /** 这个库绑定的 Git 来源 */
  sources?: KBGitSource[]
  /** 能不能绑定、改设置、解除绑定（只有管理员） */
  canManageGit?: boolean
}>()
const emit = defineEmits<{
  select: [sel: FolderSel]
  create: [parentId: number | null]
  rename: [folder: KBFolder]
  move: [folder: KBFolder]
  changeLibrary: [folder: KBFolder]
  remove: [folder: KBFolder]
  dropDocument: [documentId: number, folderId: number | null]
  bindGit: [folder: KBFolder | null]
  syncGit: [source: KBGitSource]
  editGit: [source: KBGitSource]
  gitRuns: [source: KBGitSource]
  unbindGit: [source: KBGitSource]
}>()

/** 绑定在这个文件夹上的来源（只认绑定的那一层） */
const boundSource = (f: KBFolder) => props.sources?.find((s) => s.folder_id === f.id)
/** 文件夹属于哪个来源（绑定的那层和同步建出的子文件夹） */
const sourceOf = (f: KBFolder) => (f.sync_source_id ? props.sources?.find((s) => s.id === f.sync_source_id) : undefined)
/** Git 标记：同步中 / 失败 / 部分失败时换样式，鼠标悬停看分支、同步时间、上次同步 */
function gitBadge(src: KBGitSource) {
  if (src.running) return { label: t('同步中'), cls: 'running', hint: sourceLine(src) }
  if (src.last_status === 'failed' || src.last_status === 'partial')
    return { label: 'Git', cls: runBadge(src.last_status).cls, hint: t('{status}：{detail}', { status: runBadge(src.last_status).label, detail: src.last_error || sourceLine(src) }) }
  return { label: 'Git', cls: 'git', hint: t('从 Git 同步：{line}', { line: sourceLine(src) }) }
}

const COLLAPSED_KEY = 'simpleops-agent-kb-collapsed'
const collapsed = ref(new Set<number>(JSON.parse(localStorage.getItem(COLLAPSED_KEY) ?? '[]')))
const dropTarget = ref<FolderSel | null>(null)

const tree = computed(() => buildTree(props.folders))

/** 展开后的可见行（收起的目录不显示子目录） */
const rows = computed(() => {
  const out: FolderNode[] = []
  const walk = (nodes: FolderNode[]) => {
    for (const node of nodes) {
      out.push(node)
      if (!collapsed.value.has(node.folder.id)) walk(node.children)
    }
  }
  walk(tree.value)
  return out
})

function toggle(id: number) {
  const next = new Set(collapsed.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  collapsed.value = next
  localStorage.setItem(COLLAPSED_KEY, JSON.stringify([...next]))
}

function menu(event: MouseEvent, folder: KBFolder) {
  const bound = boundSource(folder)
  const src = sourceOf(folder)
  if (bound) {
    // 绑定的那一层：同步相关 + 改名、挪位置（不影响同步）
    const items: MenuItem[] = []
    if (props.editable) items.push({ label: t('立即同步'), icon: 'refresh', action: () => emit('syncGit', bound) })
    items.push({ label: t('同步记录'), icon: 'clock', action: () => emit('gitRuns', bound) })
    if (props.canManageGit) items.push({ label: t('同步设置…'), icon: 'settings', action: () => emit('editGit', bound) })
    if (props.editable) {
      items.push(
        { label: t('重命名'), icon: 'edit', separator: true, action: () => emit('rename', folder) },
        { label: t('移动到…'), icon: 'arrow-right', action: () => emit('move', folder) },
      )
    }
    if (props.canManageGit) items.push({ label: t('解除 Git 绑定…'), icon: 'x', danger: true, separator: true, action: () => emit('unbindGit', bound) })
    showContextMenu(event, items)
    return
  }
  if (folder.sync_source_id) {
    // 同步建出的子文件夹：和仓库目录一一对应，只能看
    showContextMenu(event, src ? [{ label: t('同步记录'), icon: 'clock', action: () => emit('gitRuns', src) }] : [])
    return
  }
  if (!props.editable) return
  const items: MenuItem[] = [
    { label: t('新建子目录'), icon: 'folder-plus', action: () => emit('create', folder.id) },
    { label: t('重命名'), icon: 'edit', action: () => emit('rename', folder) },
    { label: t('移动到…'), icon: 'arrow-right', action: () => emit('move', folder) },
    ...(props.canChangeLibrary ? [{ label: t('移到其他库…'), icon: 'arrow-right', action: () => emit('changeLibrary', folder) } as MenuItem] : []),
    { label: t('删除目录'), icon: 'trash', danger: true, separator: true, action: () => emit('remove', folder) },
  ]
  const bindItem: MenuItem = { label: t('绑定 Git 仓库…'), icon: 'merge', action: () => emit('bindGit', folder) }
  if (props.canManageGit) items.splice(items.length - 1, 0, bindItem)
  showContextMenu(event, items)
}

// —— 拖文档到目录上 ——
function onDragOver(event: DragEvent, sel: FolderSel) {
  if (!props.editable || !event.dataTransfer?.types.includes('application/x-kb-document')) return
  if (typeof sel === 'number' && props.folders.find((f) => f.id === sel)?.sync_source_id) return // 同步来的文件夹不能拖进去
  event.preventDefault()
  dropTarget.value = sel
}
function onDrop(event: DragEvent, folderId: number | null) {
  const raw = event.dataTransfer?.getData('application/x-kb-document')
  dropTarget.value = null
  if (raw) emit('dropDocument', Number(raw), folderId)
}
</script>

<template>
  <nav class="folder-tree">
    <div class="tree-head">
      <span class="muted small">{{ t('目录') }}</span>
      <span class="spacer"></span>
      <button v-if="canManageGit" class="icon" :title="t('绑定 Git 仓库（新建一个文件夹，定时同步仓库里的设计书、参数表）')" @click="emit('bindGit', null)"><Icon name="merge" :size="15" /></button>
      <button v-if="editable" class="icon" :title="t('新建目录')" @click="emit('create', null)"><Icon name="folder-plus" :size="15" /></button>
    </div>
    <button class="node" :class="{ active: selected === 'all' }" @click="emit('select', 'all')">
      <Icon name="book" :size="14" /> <span class="name">{{ t('全部文档') }}</span>
    </button>
    <button
      class="node"
      :class="{ active: selected === 'root', drop: dropTarget === 'root' }"
      :title="t('没有放进任何目录的文档；拖文档到这里就是移出目录')"
      @click="emit('select', 'root')"
      @dragover="onDragOver($event, 'root')"
      @dragleave="dropTarget = null"
      @drop="onDrop($event, null)"
    >
      <Icon name="file" :size="14" /> <span class="name">{{ t('未归类') }}</span>
    </button>
    <div
      v-for="node in rows"
      :key="node.folder.id"
      class="node folder"
      role="button"
      tabindex="0"
      :class="{ active: selected === node.folder.id, drop: dropTarget === node.folder.id }"
      :style="{ paddingLeft: `${8 + node.depth * 14}px` }"
      @click="emit('select', node.folder.id)"
      @keydown.enter="emit('select', node.folder.id)"
      @contextmenu="menu($event, node.folder)"
      @dragover="onDragOver($event, node.folder.id)"
      @dragleave="dropTarget = null"
      @drop="onDrop($event, node.folder.id)"
    >
      <button
        class="chev"
        :class="{ hidden: !node.children.length }"
        :title="collapsed.has(node.folder.id) ? t('展开') : t('收起')"
        @click.stop="toggle(node.folder.id)"
      >
        <Icon :name="collapsed.has(node.folder.id) ? 'chevron-right' : 'chevron-down'" :size="12" />
      </button>
      <Icon name="folder" :size="14" />
      <span class="name" :title="node.folder.name">{{ node.folder.name }}</span>
      <span v-if="boundSource(node.folder)" class="badge git-badge" :class="gitBadge(boundSource(node.folder)!).cls" :title="gitBadge(boundSource(node.folder)!).hint">{{ gitBadge(boundSource(node.folder)!).label }}</span>
      <span v-else-if="node.folder.sync_source_id" class="synced" :title="t('从 Git 同步的子文件夹，只能在仓库里改')"><Icon name="lock" :size="11" /></span>
      <button v-if="editable || node.folder.sync_source_id" class="icon more" :title="t('更多操作')" @click.stop="menu($event, node.folder)">
        <Icon name="more" :size="14" />
      </button>
    </div>
    <p v-if="!folders.length" class="muted small empty">{{ t('还没有目录。上传 zip 时，压缩包里的目录会自动建好。') }}</p>
  </nav>
</template>

<style scoped>
.folder-tree { display: flex; flex-direction: column; gap: 1px; }
.tree-head { display: flex; align-items: center; padding: 0 2px 4px 8px; }
.node { display: flex; align-items: center; gap: 6px; width: 100%; padding: 5px 8px; border: 1px solid transparent; border-radius: var(--radius-sm); background: transparent; color: var(--color-text); cursor: pointer; text-align: left; font-size: 13.5px; min-width: 0; }
.node:hover { background: var(--color-surface-2); }
.node.active { background: var(--color-surface-2); font-weight: 500; }
.node.active > :deep(.icon) { color: var(--color-accent); }
.node.drop { border-color: var(--color-accent); background: var(--color-accent-soft); }
.name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.chev { border: none; padding: 1px; margin-left: -4px; color: var(--color-text-muted); }
.chev.hidden { visibility: hidden; }
.more { padding: 1px 3px; visibility: hidden; }
.node:hover .more { visibility: visible; }
.empty { padding: 6px 8px; line-height: 1.5; }
.git-badge { flex: none; font-size: 10.5px; }
.git-badge.git { color: var(--color-accent); }
.synced { flex: none; color: var(--color-text-muted); display: inline-flex; }
</style>
