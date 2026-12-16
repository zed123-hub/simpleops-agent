<!--
  “开发”页面（运维开发助手）：开发单列表、开发单详情、一个阶段的审阅页三层，另有“开发资料”页签（按类别放的项目现状）。
  地址栏同步：#/devworks 是列表，#/devworks/docs 是开发资料，#/devworks/3 是 3 号开发单，#/devworks/3/stages/7 是它的 7 号阶段。
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import type { Scope } from '../../api/types'
import DevDocsPanel from './DevDocsPanel.vue'
import StageView from './StageView.vue'
import WorkDetail from './WorkDetail.vue'
import WorkList from './WorkList.vue'
import { t } from '../../shared/i18n'
import { knowledgeLink } from '../../shared/knowledgeLink'

defineProps<{ scope: Scope; timezone: string }>()

const workId = ref<number | null>(null)
const stageId = ref<number | null>(null)
const showDocs = ref(false)

/** 从地址栏读出当前看的是哪张开发单、哪个阶段，还是开发资料页签 */
function syncFromHash() {
  showDocs.value = /^#\/devworks\/docs\b/.test(window.location.hash)
  const match = window.location.hash.match(/^#\/devworks\/(\d+)(?:\/stages\/(\d+))?/)
  workId.value = match ? Number(match[1]) : null
  stageId.value = match?.[2] ? Number(match[2]) : null
}

const openWork = (id: number) => (window.location.hash = `#/devworks/${id}`)
const openStage = (id: number, stage: number) => (window.location.hash = `#/devworks/${id}/stages/${stage}`)
const backToList = () => (window.location.hash = '#/devworks')

onMounted(() => {
  syncFromHash()
  window.addEventListener('hashchange', syncFromHash)
})
onBeforeUnmount(() => window.removeEventListener('hashchange', syncFromHash))
</script>

<template>
  <!-- 开发资料、范本、定稿发布都存在自家知识库平台里：没接时先说清楚，免得点了才报错 -->
  <p v-if="knowledgeLink.loaded && !knowledgeLink.configured" class="banner kb-needed">
    {{ t('开发助手的资料存在 SimpleOps 知识库里：接了自家知识库（设定 › 知识库）以后，才能看开发资料、挑范本、把定稿发布进去。别人的知识库不支持这些。') }}
  </p>
  <StageView
    v-if="workId !== null && stageId !== null"
    :work-id="workId"
    :stage-id="stageId"
    :scope="scope"
    :timezone="timezone"
    @back="openWork(workId)"
    @list="backToList"
    @open-stage="(s) => openStage(workId!, s)"
  />
  <WorkDetail
    v-else-if="workId !== null"
    :id="workId"
    :scope="scope"
    :timezone="timezone"
    @back="backToList"
    @open-stage="(s) => openStage(workId!, s)"
  />
  <DevDocsPanel v-else-if="showDocs" :scope="scope" :timezone="timezone" />
  <WorkList v-else :scope="scope" :timezone="timezone" @open="openWork" />
</template>

<style scoped>
.kb-needed { margin: 12px 20px 0; }
</style>
