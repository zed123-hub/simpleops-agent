<!--
  “解决”弹窗：必须写下故障原因才能解决。原因会留在历史记录里，以后遇到同样的告警可以参考。
  处理人就是当前登录的账号（后端按登录身份记录，不用再填）。
  默认同时生成一篇“故障复盘”草稿放进知识库（现象、根因、调查结论、处理过程），审核发布后 Agent 才能检索到。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { resolveIncident } from '../../api/endpoints'
import type { Incident } from '../../api/types'
import { t } from '../../shared/i18n'
import { knowledgeLink } from '../../shared/knowledgeLink'
import Modal from '../../shared/ui/Modal.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { incidentHelp } from './help'

const props = defineProps<{ incident: Incident }>()
const emit = defineEmits<{ close: []; resolved: [incident: Incident] }>()

const rootCause = ref('')
// 复盘草稿写进自家知识库平台：没接（或接的是别人的知识库）时不显示这个选项
const makeDraft = ref(knowledgeLink.configured)
const saving = ref(false)
const error = ref('')
const textarea = ref<HTMLTextAreaElement | null>(null)

const valid = computed(() => rootCause.value.trim().length >= 2)

async function submit() {
  if (!valid.value || saving.value) return
  saving.value = true
  error.value = ''
  try {
    emit('resolved', await resolveIncident(props.incident.id, rootCause.value.trim(), makeDraft.value))
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}

onMounted(() => textarea.value?.focus())
</script>

<template>
  <Modal :title="t('解决故障 #{id}', { id: incident.id })" width="600px" @close="emit('close')">
    <p class="muted small intro">{{ incident.title }}</p>
    <label class="field">
      <span>{{ t('故障原因') }} <em class="required">{{ t('必填') }}</em> <HelpTip :text="incidentHelp.resolve" /></span>
      <textarea
        ref="textarea"
        v-model="rootCause"
        rows="5"
        :placeholder="t('写下确认过的原因和处理方式，例如：发布时把 storefront 的副本数改成了 0，已改回 1 并补充了发布检查项。')"
        @keydown.ctrl.enter="submit"
        @keydown.meta.enter="submit"
      ></textarea>
    </label>
    <label v-if="knowledgeLink.configured" class="check">
      <input v-model="makeDraft" type="checkbox" /> {{ t('生成故障复盘草稿') }} <HelpTip :text="incidentHelp.draft" />
    </label>
    <p v-else class="muted small">{{ t('接了 SimpleOps 知识库（设定 › 知识库）以后，解决时可以顺手生成复盘草稿。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <template #footer>
      <button class="plain" @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="!valid || saving" @click="submit">{{ saving ? t('保存中……') : t('确认解决') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.intro { margin: 0 0 12px; }
.field { display: flex; flex-direction: column; gap: 6px; margin-bottom: 12px; }
.field textarea { resize: vertical; min-height: 110px; line-height: 1.6; }
.required { font-style: normal; font-size: 11px; color: var(--color-error); margin-left: 4px; }
</style>
