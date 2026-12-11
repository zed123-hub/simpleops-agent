<!-- 开关：<Switch :model-value="on" @update:model-value="..." />。disabled 时灰掉，title 说明原因。 -->
<script setup lang="ts">
defineProps<{ modelValue: boolean; disabled?: boolean; label?: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()
</script>

<template>
  <button
    type="button"
    role="switch"
    class="switch"
    :class="{ on: modelValue }"
    :aria-checked="modelValue"
    :aria-label="label"
    :disabled="disabled"
    @click="emit('update:modelValue', !modelValue)"
  >
    <span class="knob"></span>
  </button>
</template>

<style scoped>
.switch { position: relative; flex: none; width: 34px; height: 20px; padding: 0; border-radius: 999px; border: none; background: var(--color-border-strong); transition: background 0.15s; }
.switch:hover:not(:disabled) { background: var(--color-border-strong); filter: brightness(0.95); }
.switch.on, .switch.on:hover:not(:disabled) { background: var(--color-accent); }
.knob { position: absolute; top: 2px; left: 2px; width: 16px; height: 16px; border-radius: 50%; background: #fff; box-shadow: 0 1px 2px rgba(0, 0, 0, 0.25); transition: transform 0.15s; }
.switch.on .knob { transform: translateX(14px); }
</style>
