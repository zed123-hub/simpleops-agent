<!--
  参数表：分类、参数、值、出处、说明。
  看的时候：出处按种类上色（待确认标红），有检查问题的行左边标颜色，可以只看待确认 / 有问题的行。
  编辑的时候：每格都能改，可以加行、删行；出处写“待确认”或留空都行，保存时后端统一整理（人工填写的会标上是谁填的）。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import type { DevCheck, ParamRow } from '../../api/devworks'
import { t, tb } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { sourceKindClass, sourceKindText } from './labels'

const props = defineProps<{ rows: ParamRow[]; checks: DevCheck[]; editable: boolean; highlight?: number | null }>()
const emit = defineEmits<{ 'update:rows': [rows: ParamRow[]]; cite: [id: string] }>()

const filter = ref<'all' | 'issues'>('all')

/** 每一行（从 1 起）最严重的检查级别和全部问题 */
const rowChecks = computed(() => {
  const map = new Map<number, DevCheck[]>()
  for (const c of props.checks) {
    if (!c.row) continue
    map.set(c.row, [...(map.get(c.row) ?? []), c])
  }
  return map
})
function rowLevel(index: number): string {
  const list = rowChecks.value.get(index + 1) ?? []
  if (list.some((c) => c.level === 'error')) return 'error'
  if (list.some((c) => c.level === 'warn')) return 'warn'
  if (props.rows[index]?.source_kind === 'pending') return 'pending'
  return ''
}
const shown = computed(() =>
  props.rows
    .map((row, index) => ({ row, index }))
    .filter(({ index }) => props.editable || filter.value === 'all' || rowLevel(index) !== ''),
)
const issueCount = computed(() => props.rows.filter((_, i) => rowLevel(i) !== '').length)

function update(index: number, field: keyof ParamRow, value: string) {
  const rows = props.rows.map((r) => ({ ...r }))
  ;(rows[index] as unknown as Record<string, string>)[field] = value
  emit('update:rows', rows)
}
function addRow(after: number) {
  const rows = props.rows.map((r) => ({ ...r }))
  const category = rows[after]?.category ?? ''
  rows.splice(after + 1, 0, { category, name: '', value: '', source: '', source_kind: 'manual', note: '' })
  emit('update:rows', rows)
}
function removeRow(index: number) {
  emit('update:rows', props.rows.filter((_, i) => i !== index))
}
</script>

<template>
  <div class="params">
    <div v-if="!editable" class="bar">
      <div class="seg" role="tablist">
        <button role="tab" :class="{ active: filter === 'all' }" @click="filter = 'all'">{{ t('全部 {n} 行', { n: rows.length }) }}</button>
        <button role="tab" :class="{ active: filter === 'issues' }" @click="filter = 'issues'">{{ t('待确认或有问题 {n} 行', { n: issueCount }) }}</button>
      </div>
    </div>
    <div class="table-wrap">
      <table>
        <thead>
          <tr>
            <th class="num">#</th><th>{{ t('分类') }}</th><th>{{ t('参数') }}</th><th>{{ t('值') }}</th><th>{{ t('出处') }}</th><th>{{ t('说明') }}</th>
            <th v-if="editable"></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="{ row, index } in shown" :key="index" :class="[`lv-${rowLevel(index)}`, { hl: highlight === index + 1 }]" :data-row="index + 1">
            <td class="num muted">{{ index + 1 }}</td>
            <template v-if="editable">
              <td><input :value="row.category" @input="update(index, 'category', ($event.target as HTMLInputElement).value)" /></td>
              <td><input :value="row.name" @input="update(index, 'name', ($event.target as HTMLInputElement).value)" /></td>
              <td><input :value="row.value" @input="update(index, 'value', ($event.target as HTMLInputElement).value)" /></td>
              <td><input :value="row.source" :placeholder="t('留空 = 人工填写')" @input="update(index, 'source', ($event.target as HTMLInputElement).value)" /></td>
              <td><input :value="row.note" @input="update(index, 'note', ($event.target as HTMLInputElement).value)" /></td>
              <td class="ops">
                <button class="icon" :title="t('在下面加一行')" @click="addRow(index)"><Icon name="plus" :size="14" /></button>
                <button class="icon danger" :title="t('删除这一行')" @click="removeRow(index)"><Icon name="trash" :size="14" /></button>
              </td>
            </template>
            <template v-else>
              <td class="muted">{{ row.category }}</td>
              <td class="name">{{ row.name }}</td>
              <td class="value"><code v-if="row.value">{{ row.value }}</code><span v-else class="muted">—</span></td>
              <td class="source">
                <span class="badge" :class="sourceKindClass[row.source_kind]">{{ sourceKindText[row.source_kind] ?? row.source_kind }}</span>
                <template v-if="row.source_kind === 'evidence' && row.evidence?.length">
                  <button v-for="id in row.evidence" :key="id" class="cite-tag cite-btn" :title="t('看这条来源')" @click="emit('cite', id)">{{ id }}</button>
                </template>
                <span v-else-if="row.source_kind !== 'pending'" class="small">{{ row.source }}</span>
              </td>
              <td class="note small">
                {{ row.note }}
                <div v-for="(c, k) in rowChecks.get(index + 1) ?? []" :key="k" class="row-check" :class="c.level">{{ tb(c.message) }}</div>
              </td>
            </template>
          </tr>
        </tbody>
      </table>
      <p v-if="!shown.length" class="muted empty">{{ editable ? t('还没有参数，点下面“加一行”。') : t('没有符合条件的行。') }}</p>
    </div>
    <button v-if="editable" class="plain small add" @click="addRow(rows.length - 1)"><Icon name="plus" :size="14" /> {{ t('加一行') }}</button>
  </div>
</template>

<style scoped>
.bar { display: flex; margin-bottom: 8px; }
.seg { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; }
.seg button { border: none; border-radius: 0; padding: 4px 12px; background: transparent; color: var(--color-text-muted); font-size: 12.5px; }
.seg button + button { border-left: 1px solid var(--color-border); }
.seg button.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
.table-wrap { overflow-x: auto; border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
table { width: 100%; min-width: 720px; font-size: 13px; }
td { vertical-align: top; }
td input { width: 100%; min-width: 80px; padding: 3px 6px; font-size: 13px; }
.num { width: 32px; text-align: right; }
.name { font-weight: 500; min-width: 120px; overflow-wrap: break-word; }
.value { min-width: 170px; }
.value code { font-size: 12.5px; overflow-wrap: break-word; white-space: pre-wrap; }
.source { white-space: nowrap; }
.source .small { margin-left: 4px; }
.note { overflow-wrap: anywhere; min-width: 200px; }
.ops { white-space: nowrap; width: 64px; }
tr.lv-error td:first-child { box-shadow: inset 3px 0 0 var(--color-error); }
tr.lv-warn td:first-child { box-shadow: inset 3px 0 0 var(--color-empty); }
tr.lv-pending td:first-child { box-shadow: inset 3px 0 0 var(--color-error); opacity: 0.9; }
tr.hl td { background: var(--color-accent-soft); }
.cite-btn { border: none; cursor: pointer; padding: 0 5px; }
.row-check { margin-top: 3px; }
.row-check.error { color: var(--color-error); }
.row-check.warn { color: var(--color-empty); }
.empty { padding: 16px; text-align: center; margin: 0; }
.add { margin-top: 6px; }
</style>
