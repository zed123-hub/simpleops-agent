<!-- 和 Modal 一样的插槽（默认插槽放内容，footer 放按钮），但直接放在页面里，不弹窗。给“既能弹窗、也能嵌在页面里”的编辑框用（例如首次使用引导里的模型编辑框）。 -->
<script setup lang="ts">
defineProps<{ title?: string; width?: string }>()
defineEmits<{ close: [] }>()
</script>

<template>
  <div class="inline-frame">
    <div class="body"><slot /></div>
    <footer v-if="$slots.footer"><slot name="footer" /></footer>
  </div>
</template>

<style scoped>
.inline-frame { display: flex; flex-direction: column; }
footer { display: flex; justify-content: flex-end; gap: 8px; padding-top: 14px; }
</style>
