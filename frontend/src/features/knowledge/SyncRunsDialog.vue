<!--
  Git 同步记录（docs/design/26）：一个来源最近的同步，每次一行（时间、触发方式、结果、提交号、新增 / 更新 / 移进回收站 / 没变 / 跳过 / 失败）。
  点一行看这次有变化或出问题的文件（最多列 200 个）、出错原因和通知结果；点文件名打开对应的文档。
  有同步在排队或进行中时每 3 秒刷新一次。
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { getGitRun, listGitRuns } from '../../api/endpoints'
import type { KBGitRun, KBGitSource } from '../../api/types'
import { t } from '../../shared/i18n'
import Modal from '../../shared/ui/Modal.vue'
import { timeText } from './folders'
import { actionText, runBadge, runSummary, sourceLine, triggerText } from './gitsync'

const props = defineProps<{ source: KBGitSource }>()
const emit = defineEmits<{ close: []; openDocument: [id: number]; finished: [] }>()

const runs = ref<KBGitRun[]>([])
const open = ref<KBGitRun | null>(null)
const error = ref('')
let timer = 0
let busy = false

async function load() {
  try {
    const wasBusy = busy
    runs.value = (await listGitRuns(props.source.id)).runs
    busy = runs.value.some((r) => r.status === 'queued' || r.status === 'running')
    if (wasBusy && !busy) emit('finished')
    if (open.value && runs.value.some((r) => r.id === open.value?.id)) open.value = await getGitRun(props.source.id, open.value.id)
  } catch (e) {
    error.value = (e as Error).message
  }
  window.clearTimeout(timer)
  if (busy) timer = window.setTimeout(load, 3000)
}
onMounted(load)
onBeforeUnmount(() => window.clearTimeout(timer))

async function show(run: KBGitRun) {
  if (open.value?.id === run.id) {
    open.value = null
    return
  }
  try {
    open.value = await getGitRun(props.source.id, run.id)
  } catch (e) {
    error.value = (e as Error).message
  }
}
</script>

<template>
  <Modal :title="t('同步记录：{name}', { name: source.name })" width="760px" @close="emit('close')">
    <p class="small muted">{{ sourceLine(source) }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <div v-if="runs.length" class="card table-card">
      <table>
        <thead>
          <tr>
            <th>{{ t('时间') }}</th>
            <th>{{ t('触发') }}</th>
            <th>{{ t('结果') }}</th>
            <th>{{ t('提交') }}</th>
            <th>{{ t('文件') }}</th>
          </tr>
        </thead>
        <tbody>
          <template v-for="run in runs" :key="run.id">
            <tr class="run" :class="{ active: open?.id === run.id }" @click="show(run)">
              <td class="nowrap">{{ timeText(run.started_at || run.created_at) }}</td>
              <td class="nowrap">{{ triggerText(run) }}</td>
              <td><span class="badge" :class="runBadge(run.status).cls">{{ runBadge(run.status).label }}</span></td>
              <td><code v-if="run.commit_sha">{{ run.commit_sha.slice(0, 8) }}</code></td>
              <td class="small">{{ run.status === 'failed' ? run.error : run.status === 'queued' || run.status === 'running' ? '' : runSummary(run) }}</td>
            </tr>
            <tr v-if="open?.id === run.id" class="detail">
              <td colspan="5">
                <p v-if="open.error" class="small error-text">{{ t('出错：{error}', { error: open.error }) }}</p>
                <p class="small muted">{{ runSummary(open) }}<template v-if="open.notify_result"> · {{ open.notify_result }}</template></p>
                <table v-if="open.items?.length" class="items">
                  <tr v-for="it in open.items" :key="it.path + it.action">
                    <td class="nowrap"><span class="badge" :class="{ error: it.action === 'failed', warn: it.action === 'skipped' || it.action === 'deleted', ok: it.action === 'created' || it.action === 'updated' }">{{ actionText[it.action] ?? it.action }}</span></td>
                    <td>
                      <button v-if="it.document_id && it.action !== 'deleted'" class="link" @click="emit('openDocument', it.document_id)">{{ it.path }}</button>
                      <span v-else>{{ it.path }}</span>
                    </td>
                    <td class="small muted">{{ it.reason }}</td>
                  </tr>
                </table>
                <p v-else-if="open.status !== 'queued' && open.status !== 'running'" class="small muted">{{ t('这次没有文件变化。') }}</p>
                <p v-if="(open.items?.length ?? 0) >= 200" class="small muted">{{ t('只列出前 200 个文件。') }}</p>
              </td>
            </tr>
          </template>
        </tbody>
      </table>
    </div>
    <p v-else-if="!error" class="muted small">{{ t('还没有同步记录。') }}</p>
    <template #footer>
      <button @click="emit('close')">{{ t('关闭') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.run { cursor: pointer; }
.run:hover, .run.active { background: var(--color-surface-2); }
.nowrap { white-space: nowrap; }
.detail > td { background: var(--color-surface-2); }
.items { width: 100%; margin-top: 6px; }
.items td { padding: 3px 6px; border: none; vertical-align: top; }
.items td:first-child { width: 1%; }
.items td:nth-child(2) { word-break: break-all; }
.link { border: none; background: none; padding: 0; color: var(--color-accent); cursor: pointer; text-align: left; }
.error-text { color: var(--color-error); }
</style>
