<!--
  把文档或整个目录换到别的库（只有管理员，docs/design/19）：选目标库（项目的其他环境库或项目通用库），
  写清楚换过去之后谁查得到、谁查不到，勾选确认后才能移。文档放到目标库的根目录（未归类），目录放到目标库的根目录下。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { t } from '../../shared/i18n'
import Modal from '../../shared/ui/Modal.vue'
import type { EnvOption } from './folders'
import { envName, isProduction, libraryName } from './library'

const props = defineProps<{
  /** 弹窗标题，例如“把《值班手册》移到其他库” */
  title: string
  kind: 'doc' | 'folder'
  /** 现在所在的库：环境 ID，空表示通用库 */
  current: string
  environments: EnvOption[]
}>()
const emit = defineEmits<{ close: []; choose: [environment: string] }>()

/** 可以选的目标：现在所在的库以外的环境库，加上通用库 */
const options = computed(() => [
  ...props.environments.filter((e) => e.id !== props.current).map((e) => ({ id: e.id, label: libraryName(e.id, props.environments), env: e })),
  ...(props.current ? [{ id: '', label: libraryName('', props.environments), env: undefined }] : []),
])
const target = ref<string | null>(null)
const ack = ref(false)
const what = computed(() => (props.kind === 'doc' ? t('这篇文档') : t('这个目录里的全部文档（包括子目录、回收站里的）')))
</script>

<template>
  <Modal :title="title" width="480px" @close="emit('close')">
    <p class="small muted">{{ t('现在在：{v}', { v: libraryName(current, environments) }) }}</p>
    <div class="list">
      <label v-for="o in options" :key="o.id" class="option" :class="{ active: target === o.id, common: !o.id, production: isProduction(o.env) }">
        <input v-model="target" type="radio" :value="o.id" @change="ack = false" /> {{ o.label }}
      </label>
    </div>
    <template v-if="target !== null">
      <p class="banner small consequence">
        <template v-if="target">{{ t('移过去后{what}只有{v}查得到，', { what, v: envName(target, environments) }) }}</template>
        <template v-else>{{ t('移过去后{what}项目的所有环境都查得到，', { what }) }}</template>
        <template v-if="current">{{ t('{v}以后查不到了。', { v: envName(current, environments) }) }}</template>
        <template v-else>{{ t('其他环境以后查不到了。') }}</template>
        {{ kind === 'doc' ? t('放在目标库的根目录（未归类）。') : t('目录放在目标库的根目录下。') }}{{ t('以前答复里的来源照样能打开。') }}
      </p>
      <label class="check"><input v-model="ack" type="checkbox" /> {{ t('确认移到{v}', { v: libraryName(target, environments) }) }}</label>
    </template>
    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="target === null || !ack" @click="target !== null && emit('choose', target)">{{ t('移过去') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.list { border: 1px solid var(--color-border); border-radius: var(--radius-sm); margin-top: 8px; }
.option { display: flex; align-items: center; gap: 8px; padding: 7px 10px; cursor: pointer; font-size: 13.5px; }
.option:hover, .option.active { background: var(--color-surface-2); }
.option input { width: auto; }
.option.common { color: var(--color-empty); }
.option.production { color: var(--color-error); }
.consequence { margin-top: 10px; line-height: 1.7; }
</style>
