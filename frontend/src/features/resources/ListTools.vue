<!--
  资源管理页签里一行工具的左半部分：搜索框、匹配几个、卡片/列表切换。
  放在页签的工具行里（.tab-bar，flex 横排），右边接各页签自己的按钮（“新增…”“检查连接”）。
  状态在 ResourcePanel 的 useListView 里，这里只显示和发事件。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import type { ViewMode } from './useListView'

defineProps<{ query: string; view: ViewMode; total: number; matched: number; placeholder: string }>()
const emit = defineEmits<{ 'update:query': [value: string]; 'update:view': [value: ViewMode] }>()
</script>

<template>
  <label class="search">
    <Icon name="search" :size="14" class="muted" />
    <input type="search" :value="query" :placeholder="placeholder" :aria-label="placeholder" @input="emit('update:query', ($event.target as HTMLInputElement).value)" />
  </label>
  <span v-if="query.trim()" class="muted small matched">{{ t('匹配 {matched} 个，共 {total} 个', { matched, total }) }}</span>
  <span class="spacer"></span>
  <div class="seg" role="group" :aria-label="t('显示方式')">
    <button :class="{ active: view === 'card' }" :aria-pressed="view === 'card'" :title="t('卡片：每个一张，信息全')" @click="emit('update:view', 'card')">
      <Icon name="grid" :size="13" /> {{ t('卡片') }}
    </button>
    <button :class="{ active: view === 'list' }" :aria-pressed="view === 'list'" :title="t('列表：一行一个，适合多的时候')" @click="emit('update:view', 'list')">
      <Icon name="list" :size="13" /> {{ t('列表') }}
    </button>
  </div>
</template>

<style scoped>
.search { position: relative; display: inline-flex; align-items: center; width: 280px; max-width: 100%; }
.search :deep(svg) { position: absolute; left: 9px; pointer-events: none; }
.search input { width: 100%; padding-left: 28px; }
.matched { white-space: nowrap; }
.seg { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; flex: none; }
.seg button { border: none; border-radius: 0; padding: 4px 10px; background: transparent; color: var(--color-text-muted); font-size: 12.5px; gap: 4px; }
.seg button + button { border-left: 1px solid var(--color-border); }
.seg button.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
</style>
