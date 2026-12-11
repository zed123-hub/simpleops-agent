<!--
  文件夹默认技能：勾选的技能，文件夹里的会话都固定加载（全文写进提示词），新建的会话自动继承。
  单个会话还可以在右上角“技能”里排除某个默认技能。全局停用的技能勾上也不生效。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getFolderSkills, listSkills, setFolderSkills } from '../../api/endpoints'
import type { Folder, Skill } from '../../api/types'
import { t } from '../../shared/i18n'
import { canOperate } from '../../shared/me'
import { toast } from '../../shared/toast'
import Modal from '../../shared/ui/Modal.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { skillHelp } from './help'

const props = defineProps<{ folder: Folder }>()
const emit = defineEmits<{ close: [] }>()

const skills = ref<Skill[]>([])
const selected = ref<Set<number>>(new Set())
const loading = ref(true)
const saving = ref(false)
const error = ref('')

const count = computed(() => selected.value.size)

onMounted(async () => {
  try {
    const [all, current] = await Promise.all([listSkills(), getFolderSkills(props.folder.id)])
    skills.value = all.skills
    selected.value = new Set(current.skill_ids)
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
})

function toggle(id: number) {
  const next = new Set(selected.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selected.value = next
}

async function save() {
  saving.value = true
  error.value = ''
  try {
    await setFolderSkills(props.folder.id, [...selected.value])
    toast(t('文件夹「{name}」的默认技能已保存', { name: props.folder.name }))
    emit('close')
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="t('文件夹「{name}」的默认技能', { name: folder.name })" width="600px" @close="emit('close')">
    <p class="lead-line small">{{ t('勾选的技能，这个文件夹里的会话都会固定使用。') }}<HelpTip :text="skillHelp.folder" /></p>
    <p v-if="loading" class="muted">{{ t('载入中…') }}</p>
    <p v-else-if="!skills.length" class="banner">{{ t('还没有技能，先到 设定 › 技能 里新建。') }}</p>
    <label v-for="skill in skills" :key="skill.id" class="option" :class="{ off: !skill.enabled }">
      <input type="checkbox" :checked="selected.has(skill.id)" @change="toggle(skill.id)" />
      <span class="text">
        <span class="name">{{ skill.name }} <span v-if="!skill.enabled" class="badge">{{ t('已全局停用，勾上也不生效') }}</span></span>
        <span class="muted small">{{ skill.description }}</span>
      </span>
    </label>
    <div v-if="error" class="banner error">{{ error }}</div>

    <template #footer>
      <span class="muted small count">{{ t('已选 {count} 个', { count }) }}</span>
      <span class="spacer"></span>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <span v-if="!canOperate" class="muted small readonly-hint">{{ t('只读角色不能修改') }}</span>
      <button class="primary" :disabled="saving || loading || !canOperate" @click="save">{{ saving ? t('保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.readonly-hint { margin-right: auto; align-self: center; }
.intro { margin: 0 0 12px; line-height: 1.6; }
.option { display: flex; align-items: flex-start; gap: 10px; padding: 9px 4px; border-top: 1px solid var(--color-border); cursor: pointer; }
.option input { margin-top: 3px; width: auto; }
.option.off .text { opacity: 0.6; }
.text { display: flex; flex-direction: column; gap: 2px; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
.count { align-self: center; }
</style>
