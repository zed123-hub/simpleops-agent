<!--
  新建 / 修改技能的弹窗：名字、适用场景、排查步骤（Markdown，可以切到预览看效果）。
  适用场景要写具体（例如“Pod 反复重启、CrashLoopBackOff、OOMKilled”），Agent 自动匹配全靠它。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { createSkill, updateSkill } from '../../api/endpoints'
import type { Skill } from '../../api/types'
import { t } from '../../shared/i18n'
import { renderMarkdown } from '../../shared/markdown'
import Modal from '../../shared/ui/Modal.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { skillHelp } from './help'

const props = defineProps<{ skill: Skill | null }>()
const emit = defineEmits<{ close: []; saved: [skill: Skill] }>()

const name = ref(props.skill?.name ?? '')
const description = ref(props.skill?.description ?? '')
const content = ref(props.skill?.content ?? TEMPLATE)
const preview = ref(false)
const saving = ref(false)
const error = ref('')

const valid = computed(() => name.value.trim() && description.value.trim() && content.value.trim())
const previewHTML = computed(() => renderMarkdown(content.value, 'skill-preview'))

async function save() {
  if (!valid.value || saving.value) return
  saving.value = true
  error.value = ''
  const input = { name: name.value, description: description.value, content: content.value }
  try {
    emit('saved', props.skill ? await updateSkill(props.skill.id, input) : await createSkill(input))
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}
</script>

<script lang="ts">
/** 新建技能时的示例骨架 */
const TEMPLATE = t('## 排查步骤\n1. 先确认现象：……（用哪个工具、查什么）\n2. 再看原因：……\n3. 常见原因和判断依据：\n   - ……\n\n## 注意\n- 只读排查，需要修改、重启时给出建议命令，由人执行。\n')
</script>

<template>
  <Modal :title="skill ? t('修改技能「{name}」', { name: skill.name }) : t('新建技能')" width="760px" @close="emit('close')">
    <label class="field">
      <span>{{ t('名字') }}</span>
      <input v-model="name" maxlength="40" :placeholder="t('例如：Pod 反复重启排查')" />
    </label>
    <label class="field">
      <span>{{ t('适用场景') }} <HelpTip :text="skillHelp.description" /></span>
      <input v-model="description" maxlength="300" :placeholder="t('例如：Pod 反复重启、CrashLoopBackOff、OOMKilled、探针失败')" />
    </label>
    <div class="field">
      <div class="row">
        <span>{{ t('排查步骤') }} <HelpTip :text="skillHelp.content" /></span>
        <span class="spacer"></span>
        <div class="segmented">
          <button :class="{ active: !preview }" @click="preview = false">{{ t('编辑') }}</button>
          <button :class="{ active: preview }" @click="preview = true">{{ t('预览') }}</button>
        </div>
      </div>
      <textarea v-if="!preview" v-model="content" class="code" rows="16" spellcheck="false"></textarea>
      <div v-else class="markdown preview card" v-html="previewHTML"></div>
      <p class="muted small count" :class="{ 'error-text': content.length > 8000 }">{{ t('{n} / 8000 字', { n: content.length }) }}</p>
    </div>
    <div v-if="error" class="banner error">{{ error }}</div>

    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="!valid || saving" @click="save">{{ saving ? t('保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 12px; font-size: 13px; }
.field > span, .field .row > span { color: var(--color-text-muted); }
.field em { font-style: normal; font-size: 12px; margin-left: 6px; }
.field p { margin: 2px 0 0; }
.preview { padding: 10px 14px; min-height: 300px; max-height: 420px; overflow: auto; }
.segmented { display: inline-flex; padding: 2px; gap: 2px; background: var(--color-surface-2); border-radius: var(--radius-sm); }
.segmented button { border-color: transparent; padding: 2px 12px; font-size: 12px; }
.segmented button.active { background: var(--color-surface); box-shadow: var(--shadow); }
</style>
