<!--
  “任务”页面：列表、任务详情、一次运行三层。
  地址栏同步：#/tasks 是列表，#/tasks/3 是 3 号任务，#/tasks/3/runs/8 是它的第 8 次运行（任务结果通知里的链接）。
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import type { Scope } from '../../api/types'
import RunView from './RunView.vue'
import TaskDetail from './TaskDetail.vue'
import TaskList from './TaskList.vue'

defineProps<{ scope: Scope; timezone: string }>()

const taskId = ref<number | null>(null)
const runId = ref<number | null>(null)

/** 从地址栏读出当前看的是哪个任务、哪次运行 */
function syncFromHash() {
  const match = window.location.hash.match(/^#\/tasks\/(\d+)(?:\/runs\/(\d+))?/)
  taskId.value = match ? Number(match[1]) : null
  runId.value = match?.[2] ? Number(match[2]) : null
}

const openTask = (id: number) => (window.location.hash = `#/tasks/${id}`)
const openRun = (id: number, run: number) => (window.location.hash = `#/tasks/${id}/runs/${run}`)
const backToList = () => (window.location.hash = '#/tasks')

onMounted(() => {
  syncFromHash()
  window.addEventListener('hashchange', syncFromHash)
})
onBeforeUnmount(() => window.removeEventListener('hashchange', syncFromHash))
</script>

<template>
  <RunView v-if="taskId !== null && runId !== null" :task-id="taskId" :run-id="runId" :timezone="timezone" @back="openTask(taskId)" @list="backToList" />
  <TaskDetail v-else-if="taskId !== null" :id="taskId" :scope="scope" :timezone="timezone" @back="backToList" @open-run="(r) => openRun(taskId!, r)" />
  <TaskList v-else :scope="scope" :timezone="timezone" @open="openTask" @open-run="openRun" />
</template>
