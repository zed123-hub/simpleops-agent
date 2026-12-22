<!--
  列表底部的分页（资源管理页签、故障列表）：“第 21–40 个，共 57 个” + 上一页 / 页码 / 下一页。只有一页时不显示。
  页码多时中间用“…”省略，始终留第一页、最后一页和当前页前后各一页。
-->
<script setup lang="ts">
import { computed } from 'vue'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { PAGE_SIZE } from './useListView'

/** pageSize 不写时是资源管理的一页个数 */
const props = withDefaults(defineProps<{ page: number; pageCount: number; matched: number; pageSize?: number }>(), { pageSize: PAGE_SIZE })
const emit = defineEmits<{ 'update:page': [value: number] }>()

/** 要显示的页码；0 表示“…” */
const numbers = computed(() => {
  const n = props.pageCount
  const keep = new Set([1, n, props.page - 1, props.page, props.page + 1].filter((p) => p >= 1 && p <= n))
  const out: number[] = []
  ;[...keep]
    .sort((a, b) => a - b)
    .forEach((p, i, arr) => {
      if (i > 0 && p - arr[i - 1] > 1) out.push(0)
      out.push(p)
    })
  return out
})

const from = computed(() => (props.page - 1) * props.pageSize + 1)
const to = computed(() => Math.min(props.page * props.pageSize, props.matched))
</script>

<template>
  <nav v-if="pageCount > 1" class="pager" :aria-label="t('分页')">
    <span class="muted small">{{ t('第 {from}–{to} 个，共 {total} 个', { from, to, total: matched }) }}</span>
    <span class="spacer"></span>
    <button class="icon" :title="t('上一页')" :aria-label="t('上一页')" :disabled="page <= 1" @click="emit('update:page', page - 1)"><Icon name="chevron-left" :size="15" /></button>
    <template v-for="(p, i) in numbers" :key="i">
      <span v-if="p === 0" class="muted gap">…</span>
      <button v-else class="plain small num" :class="{ active: p === page }" :aria-current="p === page ? 'page' : undefined" @click="emit('update:page', p)">{{ p }}</button>
    </template>
    <button class="icon" :title="t('下一页')" :aria-label="t('下一页')" :disabled="page >= pageCount" @click="emit('update:page', page + 1)"><Icon name="chevron-right" :size="15" /></button>
  </nav>
</template>

<style scoped>
.pager { display: flex; align-items: center; gap: 2px; margin-top: 12px; }
.num { min-width: 30px; justify-content: center; }
.num.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 600; }
.gap { padding: 0 4px; }
</style>
