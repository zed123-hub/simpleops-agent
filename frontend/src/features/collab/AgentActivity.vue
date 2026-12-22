<!--
  子 Agent 派活、往来消息、交报告、停掉、互相等、复核、计划这几种小字提示（↪ 派给「查 db01 磁盘」· 查询中）。
  样子和通用的 ActivityLine 一样，只是点开时告诉“协作”页签是哪条答复的哪个 Agent（同一个 A1 在每一轮里是不同的子 Agent）。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Activity } from '../../api/types'
import ActivityLine from '../../shared/ui/ActivityLine.vue'
import type { CollabTarget } from './state'

const props = defineProps<{ activity: Activity; messageId: number; conversationId?: number }>()

const target = computed<CollabTarget>(() => ({
  messageId: props.messageId,
  agent: props.activity.ref?.kind === 'agent' ? props.activity.ref.id : undefined,
  plan: props.activity.ref?.kind === 'plan',
}))
</script>

<template>
  <ActivityLine :activity="activity" :target="target" />
</template>
