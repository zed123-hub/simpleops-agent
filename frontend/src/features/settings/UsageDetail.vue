<!--
  设定 › 用量 › 详情：每个模型自己的用量图，和概览分开。
    - 日期范围：快捷选今天 / 近 7 / 30 / 90 天 / 近 1 年 / 全部，也可以直接改开始、结束日期；
    - 粒度：按小时 / 天 / 周 / 月。按小时最多看 31 天（后端也检查），超过时自动改成按天并提示；选“今天”时自动按小时；
    - 每个模型一张折叠卡片：标题行是这段日期的精确数值，展开后是用量图（可切换输入、输出）或数据表；
    - “导出 CSV”导出的就是上面选的日期范围和粒度，每个模型每一格一行（没有用量的格子不列）。
  “一天”“一小时”按这台电脑的时区划分；周从周一开始。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getUsage, getUsageTimeline } from '../../api/endpoints'
import type { UsageBucket, UsagePoint, UsageSummary, UsageTimeline } from '../../api/types'
import { t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { usageHelp } from './help'
import UsageTimelineChart from './UsageTimeline.vue'
import { MAX_HOUR_DAYS, bucketKeys, dayKey, daysBetween, download, fillPoints, fullLabel, parseKey, toCSV, type UsageRange } from './usageTime'

const props = defineProps<{ initialRange: UsageRange }>()
const emit = defineEmits<{ back: [] }>()

const presets: { id: UsageRange; label: string }[] = [
  { id: 'today', label: t('今天') },
  { id: '7d', label: t('近 7 天') },
  { id: '30d', label: t('近 30 天') },
  { id: '90d', label: t('近 90 天') },
  { id: '1y', label: t('近 1 年') },
  { id: 'all', label: t('全部') },
]
const buckets: { id: UsageBucket; label: string }[] = [
  { id: 'hour', label: t('按小时') },
  { id: 'day', label: t('按天') },
  { id: 'week', label: t('按周') },
  { id: 'month', label: t('按月') },
]

const today = () => dayKey(new Date())
/** 快捷范围的开始日期；“全部”没有开始日期 */
function presetStart(r: UsageRange): string {
  if (r === 'all') return ''
  const d = new Date()
  d.setDate(d.getDate() - { today: 0, '7d': 6, '30d': 29, '90d': 89, '1y': 364 }[r])
  return dayKey(d)
}

/** 选中的快捷范围；手动改了日期就是 custom */
const preset = ref<UsageRange | 'custom'>(props.initialRange)
const startDate = ref(presetStart(props.initialRange)) // YYYY-MM-DD；“全部”时载入后填最早有用量的那天
const endDate = ref(today())
const bucket = ref<UsageBucket>(props.initialRange === 'today' ? 'hour' : 'day')
const summary = ref<UsageSummary | null>(null)
const timeline = ref<UsageTimeline | null>(null)
const loading = ref(false)
const error = ref('')
const note = ref('') // 自动改粒度时的提示

/** 选了几天；“全部”在载入前不知道，按很多天算 */
const dayCount = computed(() => (preset.value === 'all' || !startDate.value ? Infinity : daysBetween(parseKey(startDate.value), parseKey(endDate.value))))
const hourAllowed = computed(() => dayCount.value <= MAX_HOUR_DAYS)

/** 开始日期 0 点 ～ 结束日期第二天 0 点（不含） */
function rangeDates(): { from?: Date; to: Date } {
  const to = parseKey(endDate.value)
  to.setDate(to.getDate() + 1)
  return { from: preset.value === 'all' || !startDate.value ? undefined : parseKey(startDate.value), to }
}

let seq = 0 // 连续切换时只用最后一次请求的结果
async function load() {
  if (startDate.value && startDate.value > endDate.value) {
    error.value = t('开始日期不能晚于结束日期')
    return
  }
  if (bucket.value === 'hour' && !hourAllowed.value) {
    bucket.value = 'day'
    note.value = t('按小时最多看 {MAX_HOUR_DAYS} 天，已改成按天。', { MAX_HOUR_DAYS })
  }
  const mine = ++seq
  loading.value = true
  error.value = ''
  try {
    const { from, to } = rangeDates()
    const [s, t] = await Promise.all([getUsage(from, to), getUsageTimeline(bucket.value, from, to)])
    if (mine !== seq) return
    summary.value = s
    timeline.value = t
    if (preset.value === 'all') {
      // “全部”：开始日期填最早有用量的那天，日期框里看得到实际范围
      const first = t.models.flatMap((m) => m.points.map((p) => p.date)).sort()[0]
      startDate.value = first ? first.slice(0, 10) : today()
    }
    if (expanded.value.size === 0 && s.models.length) expanded.value = new Set([s.models[0].label])
  } catch (e) {
    if (mine === seq) error.value = (e as Error).message
  } finally {
    if (mine === seq) loading.value = false
  }
}

function choosePreset(r: UsageRange) {
  preset.value = r
  startDate.value = presetStart(r)
  endDate.value = today()
  note.value = ''
  if (r === 'today') bucket.value = 'hour' // 一天按天只有一根柱子，按小时才看得出高峰
  load()
}
function onDateChange() {
  preset.value = 'custom'
  note.value = ''
  load()
}
function chooseBucket(b: UsageBucket) {
  if (b === 'hour' && !hourAllowed.value) return
  bucket.value = b
  note.value = ''
  load()
}

// —— 每个模型的折叠卡片 ——
const expanded = ref(new Set<string>())
function toggleModel(label: string) {
  const next = new Set(expanded.value)
  if (next.has(label)) next.delete(label)
  else next.add(label)
  expanded.value = next
}
const metricOf = ref<Record<string, 'input' | 'output'>>({})
const viewOf = ref<Record<string, 'chart' | 'table'>>({})

/** 这段日期的全部格子。结束日期是今天时只列到现在这一格（按小时不画还没到的钟点） */
const keys = computed(() => {
  if (!startDate.value) return []
  const end = endDate.value >= today() ? new Date() : (() => {
    const d = parseKey(endDate.value)
    d.setHours(23)
    return d
  })()
  return bucketKeys(parseKey(startDate.value), end, timeline.value?.bucket ?? bucket.value)
})
const shownBucket = computed<UsageBucket>(() => timeline.value?.bucket ?? bucket.value)
const pointsOf = (label: string): UsagePoint[] =>
  fillPoints(timeline.value?.models.find((m) => m.label === label)?.points ?? [], keys.value)
const usedRows = (label: string) => pointsOf(label).filter((p) => p.turns > 0).reverse()
/** 表格下面的说明（按粒度各写一句，英文里单位的单复数和表头不一样） */
const tableNote = computed(
  () =>
    ({
      hour: t('只列有用量的小时，新的在上面。'),
      day: t('只列有用量的日子，新的在上面。'),
      week: t('只列有用量的周，新的在上面。'),
      month: t('只列有用量的月份，新的在上面。'),
    })[shownBucket.value],
)
const columnName = computed(() => ({ hour: t('时间'), day: t('日期'), week: t('周'), month: t('月份') })[shownBucket.value])

/** 导出上面选的日期范围和粒度：每个模型每一格一行，没有用量的格子不列 */
function exportCSV() {
  const b = shownBucket.value
  const rows: (string | number)[][] = [[b === 'hour' ? t('时间') : t('日期'), t('粒度'), t('模型'), t('输入 tokens'), t('输出 tokens'), t('合计 tokens'), t('对话轮数'), t('调用模型次数')]]
  const bucketName = buckets.find((x) => x.id === b)?.label ?? b
  for (const date of keys.value) {
    for (const m of timeline.value?.models ?? []) {
      const p = m.points.find((x) => x.date === date)
      if (!p) continue
      rows.push([date, bucketName, m.label, p.input_tokens, p.output_tokens, p.input_tokens + p.output_tokens, p.turns, p.calls])
    }
  }
  download(`simpleops-usage-${startDate.value}_${endDate.value}-${b}.csv`, toCSV(rows))
}

onMounted(load)
</script>

<template>
  <div class="usage-detail">
    <div class="detail-head">
      <button class="small back" :title="t('回到用量概览')" @click="emit('back')"><Icon name="arrow-left" :size="14" /> {{ t('概览') }}</button>
      <h3 class="title">{{ t('各模型用量详情') }} <HelpTip :text="usageHelp.detail" :label="t('详情说明')" /></h3>
    </div>

    <div class="filters" role="group" :aria-label="t('日期范围')">
      <button v-for="r in presets" :key="r.id" class="chip" :class="{ active: preset === r.id }" :aria-pressed="preset === r.id" @click="choosePreset(r.id)">
        {{ r.label }}
      </button>
      <span class="sep" aria-hidden="true"></span>
      <label class="date">
        <span class="muted small">{{ t('从') }}</span>
        <input v-model="startDate" type="date" :max="endDate" :aria-label="t('开始日期')" @change="onDateChange" />
      </label>
      <label class="date">
        <span class="muted small">{{ t('到') }}</span>
        <input v-model="endDate" type="date" :min="startDate" :max="today()" :aria-label="t('结束日期')" @change="onDateChange" />
      </label>
    </div>

    <div class="filters" role="group" :aria-label="t('粒度')">
      <button
        v-for="b in buckets"
        :key="b.id"
        class="chip"
        :class="{ active: bucket === b.id }"
        :aria-pressed="bucket === b.id"
        :disabled="b.id === 'hour' && !hourAllowed"
        :title="b.id === 'hour' && !hourAllowed ? t('按小时最多看 {MAX_HOUR_DAYS} 天，先把日期范围缩短', { MAX_HOUR_DAYS }) : ''"
        @click="chooseBucket(b.id)"
      >
        {{ b.label }}
      </button>
      <span v-if="note" class="muted small note">{{ note }}</span>
      <span class="spacer"></span>
      <span v-if="loading" class="muted small">{{ t('载入中…') }}</span>
      <button
        class="small"
        :disabled="!timeline?.models.length || loading"
        :title="t('导出 {startDate} 到 {endDate}、{label}的明细', { startDate, endDate, label: buckets.find((x) => x.id === shownBucket)?.label })"
        @click="exportCSV"
      >
        <Icon name="download" :size="13" /> {{ t('导出 CSV') }}
      </button>
    </div>

    <p v-if="error" class="banner error">{{ error }}</p>

    <div v-if="summary && !summary.models.length" class="card empty-state">
      <p>{{ t('这段日期没有用量记录。') }}</p>
      <p class="muted small">{{ t('换一个日期范围试试。演示模型不报告用量，不计入。') }}</p>
    </div>

    <div v-else-if="summary" class="models">
      <div class="model-head muted small" aria-hidden="true">
        <span></span><span>{{ t('模型') }}</span><span class="num">{{ t('输入') }}</span><span class="num">{{ t('输出') }}</span><span class="num">{{ t('合计') }}</span><span class="num">{{ t('对话轮数') }}</span><span class="num">{{ t('调用次数') }}</span>
      </div>
      <div v-for="row in summary.models" :key="row.label" class="card model" :class="{ open: expanded.has(row.label) }">
        <button class="model-row plain" :aria-expanded="expanded.has(row.label)" @click="toggleModel(row.label)">
          <Icon name="chevron-right" :size="14" class="chev" />
          <span class="model-name" :title="row.label">{{ row.label }}</span>
          <span class="num">{{ row.input_tokens.toLocaleString() }}</span>
          <span class="num">{{ row.output_tokens.toLocaleString() }}</span>
          <span class="num">{{ (row.input_tokens + row.output_tokens).toLocaleString() }}</span>
          <span class="num">{{ row.turns.toLocaleString() }}</span>
          <span class="num">{{ row.calls.toLocaleString() }}</span>
        </button>
        <div v-if="expanded.has(row.label)" class="model-body">
          <div class="model-tools">
            <div class="seg" role="group" :aria-label="t('看哪个量')">
              <button :class="{ active: (metricOf[row.label] ?? 'input') === 'input' }" @click="metricOf[row.label] = 'input'"><i class="swatch input"></i>{{ t('输入 tokens') }}</button>
              <button :class="{ active: metricOf[row.label] === 'output' }" @click="metricOf[row.label] = 'output'"><i class="swatch output"></i>{{ t('输出 tokens') }}</button>
            </div>
            <span class="spacer"></span>
            <div class="seg" role="group" :aria-label="t('图或表')">
              <button :class="{ active: (viewOf[row.label] ?? 'chart') === 'chart' }" @click="viewOf[row.label] = 'chart'">{{ t('图') }}</button>
              <button :class="{ active: viewOf[row.label] === 'table' }" @click="viewOf[row.label] = 'table'">{{ t('表') }}</button>
            </div>
          </div>
          <UsageTimelineChart
            v-if="(viewOf[row.label] ?? 'chart') === 'chart'"
            :points="pointsOf(row.label)"
            :metric="metricOf[row.label] ?? 'input'"
            :bucket="shownBucket"
          />
          <div v-else class="table-wrap">
            <table>
              <thead>
                <tr><th>{{ columnName }}</th><th class="num">{{ t('输入') }}</th><th class="num">{{ t('输出') }}</th><th class="num">{{ t('对话轮数') }}</th><th class="num">{{ t('调用次数') }}</th></tr>
              </thead>
              <tbody>
                <tr v-for="p in usedRows(row.label)" :key="p.date">
                  <td>{{ fullLabel(p.date, shownBucket) }}</td>
                  <td class="num">{{ p.input_tokens.toLocaleString() }}</td>
                  <td class="num">{{ p.output_tokens.toLocaleString() }}</td>
                  <td class="num">{{ p.turns.toLocaleString() }}</td>
                  <td class="num">{{ p.calls.toLocaleString() }}</td>
                </tr>
                <tr v-if="!usedRows(row.label).length"><td colspan="5" class="muted">{{ t('这段日期没有用量。') }}</td></tr>
              </tbody>
            </table>
            <p class="muted small table-note">{{ tableNote }}</p>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* 图表配色变量（--series-input / --series-output / --grid）在外面的 .usage-section 上定义 */
.detail-head { display: flex; align-items: center; gap: 12px; margin-bottom: 12px; }
.detail-head .title { margin: 0; display: flex; align-items: center; gap: 6px; }
.back { gap: 4px; }

.filters { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-bottom: 10px; }
.chip { padding: 3px 12px; border-radius: 999px; font-size: 12.5px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
.chip:disabled { opacity: 0.45; cursor: not-allowed; }
.sep { width: 1px; height: 18px; background: var(--color-border); margin: 0 4px; }
.date { display: inline-flex; align-items: center; gap: 6px; }
.date input { padding: 3px 8px; font-size: 12.5px; width: auto; }
.note { color: var(--color-empty); }

.swatch { display: inline-block; width: 10px; height: 10px; border-radius: 3px; }
.swatch.input { background: var(--series-input); }
.swatch.output { background: var(--series-output); }

.table-wrap { overflow: auto; }
.table-wrap table { width: 100%; border-collapse: collapse; font-size: 13px; }
.table-wrap th, .table-wrap td { padding: 7px 12px; border-bottom: 1px solid var(--color-border); text-align: left; white-space: nowrap; }
.table-wrap th { font-weight: 500; color: var(--color-text-muted); font-size: 12.5px; }
.num { text-align: right !important; font-variant-numeric: tabular-nums; }

/* 每个模型一张折叠卡片：标题行和上面的列名对齐 */
.models { display: flex; flex-direction: column; gap: 6px; margin-top: 4px; }
.model-head, .model-row { display: grid; grid-template-columns: 18px minmax(0, 2.4fr) repeat(5, minmax(70px, 1fr)); gap: 10px; align-items: center; }
.model-head { padding: 0 14px; font-size: 12px; }
.model { padding: 0; overflow: hidden; }
.model-row { width: 100%; padding: 10px 14px; border-radius: 0; text-align: left; font-size: 13px; color: var(--color-text); }
.model-row:hover { background: var(--color-surface-2); }
.chev { transition: transform 0.15s; color: var(--color-text-muted); }
.model.open .chev { transform: rotate(90deg); }
.model-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.model-body { padding: 4px 14px 12px; border-top: 1px solid var(--color-border); }
.model-tools { display: flex; align-items: center; gap: 8px; margin: 8px 0 6px; }
.seg { display: inline-flex; gap: 2px; padding: 2px; border-radius: var(--radius-sm); background: var(--color-surface-2); }
.seg button { border: none; background: transparent; padding: 3px 10px; font-size: 12.5px; color: var(--color-text-muted); display: inline-flex; align-items: center; gap: 6px; }
.seg button.active { background: var(--color-surface); color: var(--color-text); box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08); }
.table-note { margin: 6px 0 0; }

.empty-state { padding: 20px; text-align: center; }
.empty-state p { margin: 0 0 6px; }
@media (max-width: 700px) {
  .model-head, .model-row { grid-template-columns: 18px minmax(0, 1fr) repeat(2, 80px); }
  .model-head > :nth-child(n + 5), .model-row > :nth-child(n + 5) { display: none; }
}
</style>
