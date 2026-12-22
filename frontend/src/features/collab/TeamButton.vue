<!--
  会话标题旁边的“子 Agent”按钮：打开右侧“协作”页签看这个会话的子 Agent。
  有在查的时显示几个在查，否则显示一共派过几个；一个都没派过就不出现。
-->
<script setup lang="ts">
import { computed } from 'vue'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { collab, openRoster, rosterCount, rosterGroups } from './state'

const props = defineProps<{ conversationId: number }>()

const shown = computed(() => collab.conversationId === props.conversationId && rosterCount.value > 0)
const working = computed(() => rosterGroups.value.working.length)
</script>

<template>
  <button v-if="shown" class="plain small team" :title="t('这个会话派过的子 Agent：在查的、置顶的、已解决的')" @click="openRoster">
    <Icon name="users" :size="15" /> {{ t('子 Agent') }}
    <span class="count" :class="{ working }">{{ working ? t('{n} 个在查', { n: working }) : rosterCount }}</span>
  </button>
</template>

<style scoped>
.team { color: var(--color-text-muted); gap: 5px; white-space: nowrap; }
.count { font-size: 11px; min-width: 16px; padding: 0 5px; border-radius: 999px; background: var(--color-accent-soft); color: var(--color-accent); text-align: center; }
.count.working { animation: pulse 1.4s ease-in-out infinite; }
@keyframes pulse { 50% { opacity: 0.55; } }
</style>
