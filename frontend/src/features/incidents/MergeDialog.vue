<!--
  合并故障（告警归并）：勾选的几条故障里选一条保留，其余的告警挪过去、自己进历史记录。
  合并不自动重新调查、不发通知；需要时在保留的故障上点“重新调查”。
-->
<script setup lang="ts">
import { ref } from 'vue'
import { mergeIncidents } from '../../api/endpoints'
import type { Incident } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Modal from '../../shared/ui/Modal.vue'
import { incidentHelp } from './help'
import { severityClass, severityText } from './labels'

const props = defineProps<{ incidents: Incident[] }>()
const emit = defineEmits<{ close: []; merged: [target: Incident] }>()

// 默认保留最早的那条（编号最小）：它的调查对话通常最完整。
const targetId = ref(Math.min(...props.incidents.map((i) => i.id)))
const saving = ref(false)

async function submit() {
  saving.value = true
  try {
    const target = await mergeIncidents(
      targetId.value,
      props.incidents.map((i) => i.id).filter((id) => id !== targetId.value),
    )
    toast(t('已合并到故障 #{id}', { id: target.id }))
    emit('merged', target)
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="t('合并 {n} 条故障', { n: incidents.length })" width="560px" @close="emit('close')">
    <p class="small">{{ t('选一条保留，其余的告警都挪到它下面。') }}<HelpTip :text="incidentHelp.merge" /></p>
    <div class="choices">
      <label v-for="inc in incidents" :key="inc.id" class="choice" :class="{ active: targetId === inc.id }">
        <input v-model="targetId" type="radio" name="merge-target" :value="inc.id" />
        <span class="badge" :class="severityClass[inc.severity]">{{ severityText[inc.severity] ?? inc.severity }}</span>
        <span class="name">
          <strong>#{{ inc.id }} {{ inc.title }}</strong>
          <span class="muted small">{{ inc.alert_name }}<template v-if="inc.alert_count > 1"> · {{ t('{n} 条告警', { n: inc.alert_count }) }}</template></span>
        </span>
        <span v-if="targetId === inc.id" class="badge ok">{{ t('保留') }}</span>
      </label>
    </div>
    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="saving" @click="submit">{{ saving ? t('合并中…') : t('合并到 #{id}', { id: targetId }) }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.choices { display: flex; flex-direction: column; gap: 6px; margin-top: 10px; }
.choice { display: flex; align-items: center; gap: 10px; padding: 8px 10px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); cursor: pointer; }
.choice.active { border-color: var(--color-accent); background: var(--color-accent-soft); }
.choice input { margin: 0; }
.name { flex: 1; display: flex; flex-direction: column; min-width: 0; }
.name strong { font-weight: 500; overflow-wrap: anywhere; }
</style>
