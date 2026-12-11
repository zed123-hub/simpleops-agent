<!--
  知识库文档列表（一行一篇）。名字带原件扩展名（值班手册.docx），下面一行是原件在本地的位置（有记录时）。点名字打开文档；右键或“…”有移动、标记已核实、删除；
  可以把一行拖到左边的目录上移动。草稿、可能过期、索引状态用徽章标出来。
  列表里的文档都在同一个库里（没有“适用环境”一列）；管理员的菜单里多一项“移到其他库…”。
  从 Git 同步来的文档带“Git”标记，不能拖动、移动、删除（只能在仓库里改），菜单里只剩打开和标记已核实。
-->
<script setup lang="ts">
import type { KBDocument, KBFolder } from '../../api/types'
import { showContextMenu, type MenuItem } from '../../shared/contextMenu'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { dateText, docName, folderPath, imageBadge, indexBadge } from './folders'

const props = defineProps<{
  documents: KBDocument[]
  folders: KBFolder[]
  showFolder: boolean
  editable: boolean
  /** 能不能换库（只有管理员） */
  canChangeLibrary?: boolean
  /** 从 Git 同步的文件夹（里面的文档只读） */
  syncedFolders?: Set<number>
}>()
const synced = (doc: KBDocument) => doc.folder_id !== null && !!props.syncedFolders?.has(doc.folder_id)
const emit = defineEmits<{
  open: [doc: KBDocument]
  move: [doc: KBDocument]
  changeLibrary: [doc: KBDocument]
  verify: [doc: KBDocument]
  remove: [doc: KBDocument]
}>()

function menu(event: MouseEvent, doc: KBDocument) {
  const items: MenuItem[] = [{ label: t('打开'), icon: 'file', action: () => emit('open', doc) }]
  if (props.editable && synced(doc)) items.push({ label: t('标记为已核实'), icon: 'check', action: () => emit('verify', doc) })
  else if (props.editable) {
    items.push(
      { label: t('移动到…'), icon: 'arrow-right', action: () => emit('move', doc) },
      ...(props.canChangeLibrary ? [{ label: t('移到其他库…'), icon: 'arrow-right', action: () => emit('changeLibrary', doc) } as MenuItem] : []),
      { label: t('标记为已核实'), icon: 'check', action: () => emit('verify', doc) },
      { label: t('删除（进回收站）'), icon: 'trash', danger: true, separator: true, action: () => emit('remove', doc) },
    )
  }
  showContextMenu(event, items)
}

function onDragStart(event: DragEvent, doc: KBDocument) {
  event.dataTransfer?.setData('application/x-kb-document', String(doc.id))
  if (event.dataTransfer) event.dataTransfer.effectAllowed = 'move'
}

</script>

<template>
  <div class="card table-card">
    <table>
      <thead>
        <tr>
          <th>{{ t('名称') }}</th>
          <th v-if="showFolder">{{ t('目录') }}</th>
          <th>{{ t('负责人') }}</th>
          <th>{{ t('版本') }}</th>
          <th>{{ t('索引') }}</th>
          <th>{{ t('最后核实') }}</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="doc in documents"
          :key="doc.id"
          :draggable="editable && !synced(doc)"
          @dragstart="onDragStart($event, doc)"
          @contextmenu="menu($event, doc)"
        >
          <td class="wide">
            <a href="#" class="title" @click.prevent="emit('open', doc)">{{ docName(doc) }}</a>
            <span v-if="synced(doc)" class="badge git" :title="t('从 Git 同步，只能在仓库里改')">Git</span>
            <span v-if="doc.status === 'draft'" class="badge draft" :title="t('草稿审核发布后才能被检索到')">{{ t('草稿') }}</span>
            <span v-if="doc.outdated" class="badge warn" :title="t('应在 {dateText} 前核实', { dateText: dateText(doc.review_due) })">{{ t('可能过期') }}</span>
          </td>
          <td v-if="showFolder" class="muted small nowrap">{{ folderPath(folders, doc.folder_id) }}</td>
          <td class="small">{{ doc.owner || '—' }}</td>
          <td class="small nowrap">{{ t('第 {current_version_no} 版', { current_version_no: doc.current_version_no }) }}</td>
          <td class="nowrap">
            <span class="badge" :class="indexBadge(doc).cls" :title="indexBadge(doc).hint">{{ indexBadge(doc).label }}</span>
            <span v-if="imageBadge(doc)" class="badge" :class="imageBadge(doc)!.cls" :title="imageBadge(doc)!.hint">{{ imageBadge(doc)!.label }}</span>
          </td>
          <td class="muted small nowrap">{{ dateText(doc.last_verified_at) }}</td>
          <td class="nowrap"><button class="icon" :title="t('更多操作')" @click="menu($event, doc)"><Icon name="more" /></button></td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<style scoped>
.title { font-weight: 500; margin-right: 6px; }
.badge { margin-right: 4px; }
.badge.git { color: var(--color-accent); }
tr[draggable='true'] { cursor: grab; }
</style>
