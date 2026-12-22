<!--
  用户消息上方的一行小字：这句话不是新问题，而是
    - 回答途中补充、改口（“先不查这个”）、打字回答询问卡片：显示“回答途中补充”；
    - 点进一个子 Agent 直接对它说的：显示“→ 对「查 db01 磁盘」说”。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Message } from '../../api/types'
import { t } from '../../shared/i18n'

const props = defineProps<{ message: Message }>()

/** to_agent 写成“m42/A1 查 db01 磁盘”：前面是引用，后面是标题 */
const agentTitle = computed(() => {
  const to = props.message.to_agent?.trim() ?? ''
  const i = to.indexOf(' ')
  return i > 0 ? to.slice(i + 1) : to
})
</script>

<template>
  <div v-if="message.to_agent" class="collab-tag">{{ t('→ 对「{title}」说', { title: agentTitle }) }}</div>
  <div v-else-if="message.interjection" class="collab-tag">{{ t('回答途中补充') }}</div>
</template>

<style scoped>
.collab-tag { font-size: 12px; color: var(--color-text-muted); margin: 0 4px 4px; }
</style>
