<!--
  对话输入框左下角的模型选择，按会话记住。
    “默认”表示跟随设定里的默认模型；选了别的模型，这个会话之后的提问都用它，已有答复不受影响。
    列表来自“设定 › 模型”，用不了的模型不出现。
    选项只写短名字（起的名字或版本，例如 deepseek-flash），厂商全称在鼠标悬停提示里，免得输入框底栏放不下被截断。
-->
<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { t } from '../../shared/i18n'
import { defaultModel, reloadModels, shortName, usableModels } from '../../shared/models'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{ modelId: number | null; disabled?: boolean }>()
const emit = defineEmits<{ change: [modelId: number] }>()

onMounted(() => reloadModels(false))

/** 会话选的模型被删掉或用不了时，按“默认”显示（后端也是这样处理的） */
const value = computed(() => (props.modelId && usableModels.value.some((p) => p.id === props.modelId) ? props.modelId : 0))
const title = computed(() => {
  const chosen = usableModels.value.find((p) => p.id === value.value) ?? defaultModel.value
  return t('这个会话用的模型：{name}。在“设定 › 模型”里可以添加更多模型。', { name: chosen?.display_name ?? t('默认模型') })
})

function onChange(event: Event) {
  emit('change', Number((event.target as HTMLSelectElement).value))
}
</script>

<template>
  <label class="picker" :class="{ disabled }" :title="title">
    <Icon name="model" :size="14" />
    <select :value="value" :disabled="disabled" :aria-label="t('选择模型')" @change="onChange">
      <option :value="0" :title="defaultModel?.display_name">{{ t('默认 · {v}', { v: shortName(defaultModel) }) }}</option>
      <option v-for="p in usableModels" :key="p.id" :value="p.id" :title="p.display_name">{{ shortName(p) }}</option>
    </select>
  </label>
</template>

<style scoped>
.picker { display: inline-flex; align-items: center; gap: 4px; color: var(--color-text-muted); min-width: 0; max-width: 260px; border-radius: var(--radius-sm); padding: 0 2px 0 6px; }
.picker:hover:not(.disabled) { background: var(--color-surface-2); color: var(--color-text); }
.picker select { width: auto; border: none; background: transparent; box-shadow: none; padding: 4px 2px; font-size: 12.5px; color: inherit; min-width: 0; text-overflow: ellipsis; cursor: pointer; }
.picker.disabled { opacity: 0.6; }
</style>
