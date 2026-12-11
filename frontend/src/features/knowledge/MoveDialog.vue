<!-- 选一个目录（移动文档或目录时用）。移动目录时不能选它自己和它下面的目录。 -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import type { KBFolder } from '../../api/types'
import { t } from '../../shared/i18n'
import Modal from '../../shared/ui/Modal.vue'
import { buildTree, flatten } from './folders'

const props = defineProps<{ title: string; folders: KBFolder[]; current: number | null; exclude?: number }>()
const emit = defineEmits<{ close: []; choose: [folderId: number | null] }>()

const target = ref<number | null>(props.current)
const options = computed(() => flatten(buildTree(props.folders), props.exclude))
</script>

<template>
  <Modal :title="title" width="440px" @close="emit('close')">
    <div class="list">
      <label class="option" :class="{ active: target === null }">
        <input v-model="target" type="radio" :value="null" /> {{ t('根目录（未归类）') }}
      </label>
      <label v-for="node in options" :key="node.folder.id" class="option" :class="{ active: target === node.folder.id }" :style="{ paddingLeft: `${10 + (node.depth + 1) * 14}px` }">
        <input v-model="target" type="radio" :value="node.folder.id" /> {{ node.folder.name }}
      </label>
    </div>
    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="target === current" @click="emit('choose', target)">{{ t('移动到这里') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.list { max-height: 50vh; overflow: auto; border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
.option { display: flex; align-items: center; gap: 8px; padding: 6px 10px; cursor: pointer; font-size: 13.5px; }
.option:hover, .option.active { background: var(--color-surface-2); }
.option input { width: auto; }
</style>
