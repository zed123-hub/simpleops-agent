<!--
  答复下面的“运行记录”按钮：在右侧“协作”页签里看这一轮谁做了什么（每次调用模型、查了什么、派了哪些子 Agent）。
  运行记录保留 30 天（设计第 0 步）。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { openCollab } from './state'

defineProps<{ messageId: number }>()
</script>

<template>
  <button class="plain small" :title="t('看这一轮谁做了什么：每次调用模型、查了什么、派了哪些子 Agent（保留 30 天）')" @click="openCollab({ messageId })">
    <Icon name="list" :size="14" /> {{ t('运行记录') }}
  </button>
</template>
