<!-- 弹窗：点遮罩或按 Esc 关闭（弹窗里再开弹窗时，Esc 只关最上面那个）。内容放在默认插槽，底部按钮放在 footer 插槽。 -->
<script setup lang="ts">
import { onBeforeUnmount, onMounted } from 'vue'
import { t } from '../i18n'
import Icon from './Icon.vue'
import { isTopModal, popModal, pushModal } from './modalStack'

withDefaults(defineProps<{ title: string; width?: string }>(), { width: '560px' })
const emit = defineEmits<{ close: [] }>()

let id = 0
function onKey(event: KeyboardEvent) {
  if (event.key === 'Escape' && isTopModal(id)) emit('close')
}
onMounted(() => {
  id = pushModal()
  window.addEventListener('keydown', onKey)
})
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKey)
  popModal(id)
})
</script>

<template>
  <div class="overlay" @mousedown.self="emit('close')">
    <div class="modal" :style="{ width }" role="dialog" :aria-label="title">
      <header>
        <h3>{{ title }}</h3>
        <button class="icon" :title="t('关闭')" @click="emit('close')"><Icon name="x" /></button>
      </header>
      <div class="body"><slot /></div>
      <footer v-if="$slots.footer"><slot name="footer" /></footer>
    </div>
  </div>
</template>

<style scoped>
.overlay { position: fixed; inset: 0; background: var(--color-overlay); display: flex; align-items: flex-start; justify-content: center; z-index: 50; padding: 6vh 16px; overflow: auto; }
.modal { max-width: 100%; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); display: flex; flex-direction: column; max-height: 88vh; }
header { display: flex; align-items: center; justify-content: space-between; padding: 14px 18px 8px; }
h3 { margin: 0; font-size: 16px; }
.body { padding: 6px 18px 14px; overflow: auto; }
footer { display: flex; justify-content: flex-end; gap: 8px; padding: 12px 18px; border-top: 1px solid var(--color-border); }
</style>
