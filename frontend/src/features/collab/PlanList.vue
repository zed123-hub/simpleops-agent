<!-- 主管列的计划：每项前面是状态（待查、在查、已确认、已排除）。 -->
<script setup lang="ts">
import type { PlanItem } from '../../api/types'
import { t, tb } from '../../shared/i18n'

defineProps<{ items: PlanItem[] }>()
</script>

<template>
  <section class="block">
    <div class="label">{{ t('计划') }}</div>
    <ul class="plan">
      <li v-for="(item, i) in items" :key="i" :data-status="item.status">
        <span class="plan-status">{{ tb(item.status) }}</span>
        <span>{{ item.text }}</span>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.block { padding: 10px 14px 4px; }
.label { font-size: 12px; color: var(--color-text-muted); margin-bottom: 6px; }
.plan { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 4px; }
.plan li { display: flex; gap: 8px; align-items: baseline; line-height: 1.5; }
.plan-status { flex: none; font-size: 11.5px; padding: 0 6px; border-radius: 9px; background: var(--color-surface); border: 1px solid var(--color-border); color: var(--color-text-muted); }
.plan li[data-status='已确认'] .plan-status { color: var(--color-ok); border-color: color-mix(in srgb, var(--color-ok) 40%, var(--color-border)); }
.plan li[data-status='已排除'] span:last-child { color: var(--color-text-muted); text-decoration: line-through; }
.plan li[data-status='在查'] .plan-status { color: var(--color-accent); border-color: color-mix(in srgb, var(--color-accent) 40%, var(--color-border)); }
</style>
