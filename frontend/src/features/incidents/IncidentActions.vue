<!--
  故障的操作按钮。详情页标题右边和顶部窄栏共用同一组，按钮做的事由详情页处理：
    未解决（运维以上角色）：技能、静默、重新调查 / 开始调查、解决；
    已解决：复盘文档（已有草稿时）或沉淀到知识库（接了知识库、运维以上角色）。
  compact：窄栏里用小按钮，窄栏放不下时只留图标（文字在悬停提示里）。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Incident } from '../../api/types'
import { t } from '../../shared/i18n'
import { knowledgeLink } from '../../shared/knowledgeLink'
import { canOperate } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{ incident: Incident; investigating: boolean; drafting: boolean; compact?: boolean }>()
const emit = defineEmits<{ skills: []; silence: []; investigate: []; resolve: []; draft: []; openDraft: [id: number] }>()

const showResolved = computed(
  () => props.incident.status === 'resolved' && (!!props.incident.kb_document_id || (canOperate.value && knowledgeLink.configured)),
)
const showOpen = computed(() => props.incident.status === 'open' && canOperate.value)
const investigateLabel = computed(() => (props.incident.conversation_id ? t('重新调查') : t('开始调查')))
</script>

<template>
  <div v-if="showResolved" class="actions" :class="{ compact }">
    <button
      v-if="incident.kb_document_id"
      class="plain"
      :title="t('在知识库里打开复盘文档')"
      @click="emit('openDraft', incident.kb_document_id)"
    >
      <Icon name="book" /> <span class="label">{{ t('复盘文档') }}</span>
    </button>
    <button
      v-else-if="knowledgeLink.configured"
      class="plain"
      :disabled="drafting"
      :title="t('生成故障复盘草稿，审核后进知识库')"
      @click="emit('draft')"
    >
      <Icon name="book" /> <span class="label">{{ drafting ? t('生成中…') : t('沉淀到知识库') }}</span>
    </button>
  </div>
  <div v-if="showOpen" class="actions" :class="{ compact }">
    <button v-if="incident.conversation_id" class="plain" :title="t('追问时用哪些技能（排查步骤）')" @click="emit('skills')">
      <Icon name="book" /> <span class="label">{{ t('技能') }}</span>
    </button>
    <button class="plain" :title="t('维护、发布期间：这类告警先不调查、不通知')" @click="emit('silence')">
      <Icon name="stop" /> <span class="label">{{ t('静默') }}</span>
    </button>
    <button class="plain" :disabled="investigating" :title="compact ? investigateLabel : undefined" @click="emit('investigate')">
      <Icon name="refresh" /> <span class="label">{{ investigateLabel }}</span>
    </button>
    <button class="primary" :title="compact ? t('解决') : undefined" @click="emit('resolve')">
      <Icon name="check" /> <span class="label">{{ t('解决') }}</span>
    </button>
  </div>
</template>

<style scoped>
.actions { display: flex; gap: 8px; flex: none; }
.actions.compact { gap: 6px; }
.actions.compact button { padding: 3px 8px; font-size: 13px; }
/* 窄栏宽度不够时（容器查询 sticky-bar，见 shared/ui/StickyBar.vue）只留图标 */
@container sticky-bar (max-width: 760px) {
  .actions.compact .label { display: none; }
}
</style>
