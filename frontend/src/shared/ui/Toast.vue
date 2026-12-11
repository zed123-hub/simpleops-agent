<!-- 底部轻提示，内容由 shared/toast.ts 控制。 -->
<script setup lang="ts">
import { toastState } from '../toast'
</script>

<template>
  <Transition name="fade">
    <div v-if="toastState.visible" class="toast">{{ toastState.text }}</div>
  </Transition>
</template>

<style scoped>
.toast { position: fixed; left: 50%; bottom: 28px; transform: translateX(-50%); z-index: 120; padding: 8px 16px; border-radius: 999px; background: var(--color-text); color: var(--color-bg); font-size: 13px; box-shadow: var(--shadow); }
.fade-enter-active, .fade-leave-active { transition: opacity 0.2s; }
.fade-enter-from, .fade-leave-to { opacity: 0; }
</style>
