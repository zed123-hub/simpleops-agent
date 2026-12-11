<!--
  会话的技能面板：每个技能可以“跟随”（文件夹默认 + 自动匹配）、“指定”（固定加载）或“排除”（不用）。
  右边显示最终效果：固定使用 / 自动匹配 / 不用。故障的调查会话也用这个面板（没有文件夹）。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { getConversationSkills, setConversationSkill } from '../../api/endpoints'
import type { ConversationSkill, SkillMode } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Modal from '../../shared/ui/Modal.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { skillHelp } from './help'

const props = defineProps<{ conversationId: number; title?: string }>()
const emit = defineEmits<{ close: []; changed: [pinned: number] }>()

const skills = ref<ConversationSkill[]>([])
const folder = ref<{ id: number; name: string } | null>(null)
const loading = ref(true)
const error = ref('')

const modes: { id: SkillMode; label: string; hint: string }[] = [
  { id: 'inherit', label: t('跟随'), hint: t('文件夹默认的固定使用，其余由 Agent 按适用场景自动挑') },
  { id: 'include', label: t('指定'), hint: t('这个会话固定使用') },
  { id: 'exclude', label: t('排除'), hint: t('这个会话不用（文件夹默认的也不用）') },
]
const effectText = { pinned: t('固定使用'), auto: t('自动匹配'), off: t('不用') }

function apply(data: { folder: { id: number; name: string } | null; skills: ConversationSkill[] }) {
  folder.value = data.folder
  skills.value = data.skills
  emit('changed', data.skills.filter((s) => s.effect === 'pinned').length)
}

onMounted(async () => {
  try {
    apply(await getConversationSkills(props.conversationId))
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
})

async function setMode(skill: ConversationSkill, mode: SkillMode) {
  if (skill.mode === mode) return
  try {
    apply(await setConversationSkill(props.conversationId, skill.id, mode))
  } catch (e) {
    toast((e as Error).message)
  }
}

/** 说明这个技能为什么是现在的效果 */
function reason(skill: ConversationSkill): string {
  if (!skill.enabled) return t('已在设定里全局停用')
  if (skill.mode === 'exclude') return t('本会话排除')
  if (skill.mode === 'include') return t('本会话指定')
  if (skill.folder_default) return t('文件夹「{v}」默认', { v: folder.value?.name ?? '' })
  return t('没有指定，Agent 觉得符合适用场景时才加载')
}
</script>

<template>
  <Modal :title="title ? t('技能 · {title}', { title }) : t('这个会话的技能')" width="680px" @close="emit('close')">
    <p class="muted small intro">
      <template v-if="folder">{{ t('会话在文件夹「{name}」里，文件夹的默认技能会固定使用。', { name: folder.name }) }}</template>
      <template v-else>{{ t('会话不在文件夹里。') }}</template>
      <HelpTip :text="skillHelp.conversation" />
    </p>
    <p v-if="loading" class="muted">{{ t('载入中…') }}</p>
    <p v-else-if="!skills.length" class="banner">{{ t('还没有技能，先到 设定 › 技能 里新建。') }}</p>

    <div v-for="skill in skills" :key="skill.id" class="item" :class="{ off: skill.effect === 'off' }">
      <div class="text">
        <div class="name">
          {{ skill.name }}
          <span class="badge" :class="{ ok: skill.effect === 'pinned', running: skill.effect === 'auto' }">{{ effectText[skill.effect] }}</span>
        </div>
        <div class="muted small">{{ skill.description }}</div>
        <div class="muted small reason">{{ reason(skill) }}</div>
      </div>
      <div class="segmented" :title="skill.enabled ? '' : t('全局停用的技能在会话里打不开')">
        <button
          v-for="m in modes"
          :key="m.id"
          :class="{ active: skill.mode === m.id }"
          :title="m.hint"
          :disabled="!skill.enabled"
          @click="setMode(skill, m.id)"
        >
          {{ m.label }}
        </button>
      </div>
    </div>
    <div v-if="error" class="banner error">{{ error }}</div>
  </Modal>
</template>

<style scoped>
.intro { margin: 0 0 12px; line-height: 1.6; }
.item { display: flex; align-items: center; gap: 14px; padding: 10px 2px; border-top: 1px solid var(--color-border); }
.item.off .text { opacity: 0.6; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
.reason { font-size: 11.5px; }
.segmented { flex: none; display: inline-flex; padding: 2px; gap: 2px; background: var(--color-surface-2); border-radius: var(--radius-sm); }
.segmented button { border-color: transparent; padding: 3px 12px; font-size: 12.5px; }
.segmented button.active { background: var(--color-surface); box-shadow: var(--shadow); font-weight: 500; color: var(--color-accent); }
</style>
