<!-- 知识库回收站：删除的文档在这里保留一段时间（设定 › 知识库 里可以改天数），可以恢复，也可以彻底删除。每个库一个回收站。 -->
<script setup lang="ts">
import { ref, watch } from 'vue'
import { kbDocumentAction, listKBTrash, purgeKBDocument } from '../../api/endpoints'
import type { KBLibrary, KBTrashItem } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import { dateText, timeText } from './folders'

const props = defineProps<{ library: KBLibrary; editable: boolean }>()
const emit = defineEmits<{ changed: [] }>()

const items = ref<KBTrashItem[]>([])
const error = ref('')

async function load() {
  error.value = ''
  try {
    items.value = (await listKBTrash(props.library)).items
  } catch (e) {
    error.value = (e as Error).message
  }
}
watch(() => `${props.library.project_id}/${props.library.environment}`, load, { immediate: true })

async function restore(item: KBTrashItem) {
  try {
    await kbDocumentAction(item.id, 'restore')
    toast(t('已恢复「{title}」', { title: item.title }))
    await load()
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  }
}

async function purge(item: KBTrashItem) {
  if (!window.confirm(t('彻底删除「{title}」和它的全部历史版本？\n这一步不能撤销。引用过它的旧答复将打不开原文。', { title: item.title }))) return
  try {
    await purgeKBDocument(item.id)
    toast(t('已彻底删除'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  }
}
</script>

<template>
  <div>
    <p class="muted small">{{ t('删除的文档 Agent 检索不到，到期后自动彻底删除。恢复时原来的目录不在了会放回“未归类”。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <div v-if="items.length" class="card table-card">
      <table>
        <thead><tr><th>{{ t('标题') }}</th><th>{{ t('原来的目录') }}</th><th>{{ t('谁删的') }}</th><th>{{ t('删除时间') }}</th><th>{{ t('到期彻底删除') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in items" :key="item.id">
            <td class="wide">{{ item.display_name || item.title }} <span class="muted small">{{ t('第 {current_version_no} 版', { current_version_no: item.current_version_no }) }}</span></td>
            <td class="muted small">{{ item.folder_path?.length ? item.folder_path.join(' / ') : t('未归类') }}</td>
            <td class="small">{{ item.deleted_by || '—' }}</td>
            <td class="muted small nowrap">{{ timeText(item.deleted_at) }}</td>
            <td class="muted small nowrap">{{ dateText(item.purge_at) }}</td>
            <td class="nowrap">
              <template v-if="editable">
                <button class="plain small" @click="restore(item)">{{ t('恢复') }}</button>
                <button class="plain small danger" @click="purge(item)">{{ t('彻底删除') }}</button>
              </template>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-else-if="!error" class="muted">{{ t('回收站是空的。') }}</p>
  </div>
</template>
