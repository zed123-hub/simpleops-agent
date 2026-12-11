<!--
  Excel 原样显示：后端用 excelize 读出单元格、合并单元格、列宽、底色，这里画成表格。
  每次只取当前工作表的一屏（默认 200 行），往下点“再看 200 行”接着取；可以切换工作表。
  引用的区域（例如 容量表!A3:E22）浅色高亮；带了答复里引用它的那几句话（quote）时，
  在区域里找出这几句话提到的行（例如说到 web07、91% 的那一行）加深标出并滚过去，见 shared/quote.ts。
  图表、条件格式不显示。
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import type { SheetView } from '../../api/types'
import { t } from '../../shared/i18n'
import { columnName, parseRange, type Locator } from '../../shared/locator'
import { rowsMentioned } from '../../shared/quote'

const props = defineProps<{
  load: (sheet: string, first: number, limit: number) => Promise<SheetView>
  locator: Locator
  /** 答复里引用这条来源的那几句话 */
  quote?: string
}>()

const PAGE = 200
const view = ref<SheetView | null>(null)
const rows = ref<SheetView['rows']>([])
const sheet = ref(props.locator.sheet ?? '')
const error = ref('')
const loading = ref(false)
const body = ref<HTMLElement | null>(null)

/** 引用的区域（只在引用的那个工作表上高亮） */
const cited = computed(() => (view.value && view.value.sheet === props.locator.sheet ? parseRange(props.locator.range) : null))

/** 合并单元格：左上角的格子记 rowspan/colspan，被盖住的格子不画 */
const spans = computed(() => {
  const start = new Map<string, { rowspan: number; colspan: number }>()
  const hidden = new Set<string>()
  for (const m of view.value?.merges ?? []) {
    start.set(`${m.r1}:${m.c1}`, { rowspan: m.r2 - m.r1 + 1, colspan: m.c2 - m.c1 + 1 })
    for (let r = m.r1; r <= m.r2; r++) for (let c = m.c1; c <= m.c2; c++) if (r !== m.r1 || c !== m.c1) hidden.add(`${r}:${c}`)
  }
  return { start, hidden }
})

/** 引用区域里、答复那几句话提到的行（加深标出） */
const hitRows = computed(() => {
  const range = cited.value
  if (!range || !props.quote) return new Set<number>()
  const inRange = rows.value
    .filter((r) => r.row >= range.r1 && r.row <= range.r2)
    .map((r) => ({ row: r.row, cells: r.cells.slice(range.c1 - 1, range.c2).map((c) => c?.v ?? '') }))
  return new Set(rowsMentioned(inRange, props.quote))
})
const hitNote = computed(() => {
  const list = [...hitRows.value].sort((a, b) => a - b)
  if (list.length === 0) return ''
  const shown = list.slice(0, 5).map((r) => t('第 {r} 行', { r })).join(t('、'))
  const rows = list.length > 5 ? t('{shown} 等 {n} 行', { shown, n: list.length }) : shown
  return t('按答复内容标出了{rows}（浅色是这条来源对应的整块区域）', { rows })
})

const columns = computed(() => Array.from({ length: view.value?.columns ?? 0 }, (_, i) => i + 1))

async function open(name: string, first: number) {
  loading.value = true
  error.value = ''
  try {
    const limit = cited.value && name === props.locator.sheet ? Math.max(PAGE, cited.value.r2 - first + 20) : PAGE
    const data = await props.load(name, first, limit)
    view.value = data
    rows.value = data.rows
    sheet.value = data.sheet
    await nextTick()
    const target = body.value?.querySelector('tr.hit td.cited') ?? body.value?.querySelector('.cited')
    target?.scrollIntoView({ block: 'center', inline: 'nearest' })
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}

async function more() {
  if (!view.value || loading.value) return
  loading.value = true
  try {
    const last = rows.value[rows.value.length - 1]?.row ?? view.value.first_row
    const data = await props.load(view.value.sheet, last + 1, PAGE)
    rows.value = [...rows.value, ...data.rows]
    view.value = { ...view.value, more_rows: data.more_rows, merges: [...view.value.merges, ...data.merges] }
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}

function isCited(r: number, c: number) {
  const range = cited.value
  return !!range && r >= range.r1 && r <= range.r2 && c >= range.c1 && c <= range.c2
}

/** 引用的区域在第几行之后：从它前面一点开始取，前面的行可以点“从第 1 行看” */
const startRow = computed(() => {
  const range = parseRange(props.locator.range)
  return range && range.r1 > PAGE ? range.r1 - 10 : 1
})

watch(() => props.locator, () => open(props.locator.sheet ?? '', startRow.value), { immediate: true })

function cellStyle(cell: { b?: boolean; bg?: string; c?: string; align?: string } | undefined) {
  if (!cell) return {}
  return {
    fontWeight: cell.b ? '600' : undefined,
    background: cell.bg,
    color: cell.c,
    textAlign: (cell.align as 'left' | 'center' | 'right' | undefined) || undefined,
  }
}
const width = (i: number) => `${Math.min(Math.max((view.value?.col_widths?.[i - 1] ?? 9) * 7.5, 40), 480)}px`
</script>

<template>
  <div class="sheet">
    <div v-if="view" class="tabs">
      <button
        v-for="s in view.sheets"
        :key="s.name"
        class="tab"
        :class="{ on: s.name === view.sheet }"
        :title="s.hidden ? t('隐藏的工作表') : ''"
        @click="open(s.name, 1)"
      >
        {{ s.name }}<span v-if="s.hidden" class="muted">{{ t('（隐藏）') }}</span>
      </button>
    </div>
    <p v-if="error" class="error-text pad">{{ error }}</p>
    <div v-else-if="view" ref="body" class="grid-wrap">
      <p v-if="hitNote" class="pad small hit-note">{{ hitNote }}</p>
      <p v-if="view.first_row > 1" class="pad small muted">
        {{ t('从第 {first_row} 行开始显示。', { first_row: view.first_row }) }}<a href="#" @click.prevent="open(view.sheet, 1)">{{ t('从第 1 行看') }}</a>
      </p>
      <table class="grid">
        <colgroup>
          <col class="rowhead-col" />
          <col v-for="c in columns" :key="c" :style="{ width: width(c) }" />
        </colgroup>
        <thead>
          <tr>
            <th class="corner"></th>
            <th v-for="c in columns" :key="c">{{ columnName(c) }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in rows" :key="row.row" :class="{ hit: hitRows.has(row.row) }">
            <th class="rowhead">{{ row.row }}</th>
            <template v-for="c in columns" :key="c">
              <td
                v-if="!spans.hidden.has(`${row.row}:${c}`)"
                :rowspan="spans.start.get(`${row.row}:${c}`)?.rowspan"
                :colspan="spans.start.get(`${row.row}:${c}`)?.colspan"
                :class="{ cited: isCited(row.row, c) }"
                :style="cellStyle(row.cells[c - 1])"
              >{{ row.cells[c - 1]?.v ?? '' }}</td>
            </template>
          </tr>
        </tbody>
      </table>
      <p v-if="view.more_rows" class="pad">
        <button class="small" :disabled="loading" @click="more">{{ loading ? t('正在读取…') : t('再看 200 行') }}</button>
      </p>
    </div>
    <p v-else class="pad muted small">{{ t('正在读取表格…') }}</p>
  </div>
</template>

<style scoped>
.sheet { height: 100%; display: flex; flex-direction: column; background: var(--color-bg); }
.tabs { display: flex; gap: 2px; padding: 6px 8px 0; border-bottom: 1px solid var(--color-border); overflow-x: auto; flex-shrink: 0; }
.tab { border: 1px solid transparent; border-bottom: none; border-radius: var(--radius-sm) var(--radius-sm) 0 0; padding: 4px 12px; font-size: 13px; background: none; white-space: nowrap; }
.tab.on { background: var(--color-surface); border-color: var(--color-border); color: var(--color-accent); }
.grid-wrap { flex: 1; overflow: auto; }
.pad { padding: 8px 12px; margin: 0; }
.grid { border-collapse: collapse; table-layout: fixed; font-size: 12.5px; background: #fff; color: #222; }
.grid th, .grid td { border: 1px solid #d9d9d9; padding: 2px 6px; white-space: pre-wrap; word-break: break-word; vertical-align: top; }
.grid thead th { position: sticky; top: 0; background: #f3f3f3; color: #666; font-weight: 500; z-index: 1; }
.grid .rowhead, .grid .corner { position: sticky; left: 0; background: #f3f3f3; color: #666; font-weight: 500; text-align: right; z-index: 1; }
.grid .corner { z-index: 2; }
.rowhead-col { width: 48px; }
.grid td.cited { box-shadow: inset 0 0 0 9999px rgba(20, 104, 204, 0.16); outline: 1px solid rgba(20, 104, 204, 0.7); }
/* 找到答复提到的行时：整块区域变浅，提到的行加深 */
.grid tbody:has(tr.hit) td.cited { box-shadow: inset 0 0 0 9999px rgba(20, 104, 204, 0.07); outline-color: rgba(20, 104, 204, 0.35); }
.grid tbody tr.hit td.cited { box-shadow: inset 0 0 0 9999px rgba(20, 104, 204, 0.32); outline: 1px solid rgba(20, 104, 204, 0.9); }
.grid tr.hit .rowhead { background: rgba(20, 104, 204, 0.85); color: #fff; }
.hit-note { color: var(--color-accent); background: var(--color-accent-soft); }
</style>
