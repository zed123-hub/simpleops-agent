<!--
  “故障”页面：列表和详情两层（像 CloudWatch 从 Log groups 点进某个 log group）。
  地址栏同步：#/incidents 是列表，#/incidents/12 是 12 号故障。通知邮件里的链接就是后者，点开直接到这条故障。
  “告警接入”：管理员直接跳到资源管理的“告警与通知”一栏去改；其他角色看不到资源管理，弹出只读说明。
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import type { IncidentStatus, Scope } from '../../api/types'
import { isAdmin } from '../../shared/me'
import AlertSourcesDialog from './AlertSourcesDialog.vue'
import IncidentDetail from './IncidentDetail.vue'
import IncidentList from './IncidentList.vue'

defineProps<{ scope: Scope; timezone: string }>()
const emit = defineEmits<{ openAlerts: [] }>()

const selectedId = ref<number | null>(null)
const status = ref<IncidentStatus>('open')
const showSources = ref(false)

/** 从地址栏读出当前看的是哪条故障 */
function syncFromHash() {
  const match = window.location.hash.match(/^#\/incidents\/(\d+)/)
  selectedId.value = match ? Number(match[1]) : null
}

function open(id: number) {
  window.location.hash = `#/incidents/${id}`
}

function back() {
  window.location.hash = '#/incidents'
}

onMounted(() => {
  syncFromHash()
  window.addEventListener('hashchange', syncFromHash)
})
onBeforeUnmount(() => window.removeEventListener('hashchange', syncFromHash))
</script>

<template>
  <IncidentDetail v-if="selectedId !== null" :id="selectedId" :timezone="timezone" @back="back" />
  <IncidentList
    v-else
    v-model:status="status"
    :scope="scope"
    :timezone="timezone"
    @open="open"
    @show-sources="isAdmin ? emit('openAlerts') : (showSources = true)"
  />
  <AlertSourcesDialog v-if="showSources" :scope="scope" @close="showSources = false" />
</template>
