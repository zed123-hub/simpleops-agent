<!--
  设定 › 用量：按模型统计的 token 用量。分成两块：
    概览（这个文件）
      - 上面一排选时间段（今天、近 7 / 30 / 90 天、近 1 年、全部），按浏览器所在时区算；
      - 三个数字：输入、输出、对话轮数的合计；
      - 横向柱状图：每个模型两根柱子，蓝色是输入、橙色是输出，柱子末端写数值，鼠标移上去看精确数字；
      - 右上角“详情”打开详情。
    详情（UsageDetail.vue）
      - 自选起止日期，按小时 / 天 / 周 / 月看每个模型自己的用量图和数据表；
      - “导出 CSV”导出所选日期范围和粒度的明细（Excel 能直接打开）。
  用量记在单独的表里，删除会话不会让用量变少。模型没有报告用量的（例如演示模型）不计入。
  为什么输入比输出多很多？每次调用模型都要把提示词、历史和工具结果重新发一遍，这些都算输入。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getUsage } from '../../api/endpoints'
import type { ModelUsage, UsageSummary } from '../../api/types'
import { t } from '../../shared/i18n'
import { formatTokens } from '../../shared/models'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { usageHelp } from './help'
import UsageDetail from './UsageDetail.vue'
import type { UsageRange } from './usageTime'

const ranges: { id: UsageRange; label: string }[] = [
  { id: 'today', label: t('今天') },
  { id: '7d', label: t('近 7 天') },
  { id: '30d', label: t('近 30 天') },
  { id: '90d', label: t('近 90 天') },
  { id: '1y', label: t('近 1 年') },
  { id: 'all', label: t('全部') },
]

/** 看概览还是详情；详情打开时沿用概览选的时间段 */
const view = ref<'overview' | 'detail'>('overview')
const range = ref<UsageRange>('7d')
const summary = ref<UsageSummary | null>(null)
const loading = ref(false)
const error = ref('')
/** 鼠标所在的柱子，用来显示提示框 */
const hover = ref<{ row: ModelUsage; series: 'input' | 'output'; x: number; y: number } | null>(null)
const chartEl = ref<HTMLElement | null>(null)

/** 时间段的开始（本地时区的 0 点）；“全部”不限 */
function rangeStart(r: UsageRange): Date | undefined {
  if (r === 'all') return undefined
  const start = new Date()
  start.setHours(0, 0, 0, 0)
  const days = { today: 0, '7d': 6, '30d': 29, '90d': 89, '1y': 364 }[r]
  start.setDate(start.getDate() - days)
  return start
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    summary.value = await getUsage(rangeStart(range.value))
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}

function choose(r: UsageRange) {
  range.value = r
  load()
}

/** 柱子长度的满格：所有柱子里最大的那个值 */
const max = computed(() => Math.max(1, ...(summary.value?.models ?? []).flatMap((m) => [m.input_tokens, m.output_tokens])))

/** 柱子宽度（占轨道的百分比）。有数值但太小的柱子至少留 2px，免得看不见 */
function width(value: number) {
  return value > 0 ? `max(2px, ${(value / max.value) * 100}%)` : '0'
}

function share(value: number, row: ModelUsage) {
  const total = row.input_tokens + row.output_tokens
  return total ? `${Math.round((value / total) * 100)}%` : '0%'
}

function onEnter(event: MouseEvent, row: ModelUsage, series: 'input' | 'output') {
  const box = chartEl.value?.getBoundingClientRect()
  if (!box) return
  hover.value = { row, series, x: event.clientX - box.left, y: event.clientY - box.top }
}

onMounted(load)
</script>

<template>
  <section class="usage-section">
    <UsageDetail v-if="view === 'detail'" :initial-range="range" @back="view = 'overview'; load()" />

    <template v-else>
      <h3 class="title">{{ t('用量') }} <HelpTip :text="usageHelp.page" :label="t('用量说明')" /></h3>

      <div class="filters" role="group" :aria-label="t('时间段')">
        <button v-for="r in ranges" :key="r.id" class="chip" :class="{ active: range === r.id }" :aria-pressed="range === r.id" @click="choose(r.id)">
          {{ r.label }}
        </button>
        <span class="spacer"></span>
        <span v-if="loading" class="muted small">{{ t('载入中…') }}</span>
        <button class="small detail-btn" :title="t('每个模型自己的用量图（可按小时看），导出 CSV 时可选日期范围')" @click="view = 'detail'">
          <Icon name="chart" :size="13" /> {{ t('详情') }} <Icon name="chevron-right" :size="13" />
        </button>
      </div>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="summary">
        <div class="tiles">
          <div class="card tile">
            <span class="muted small">{{ t('输入') }}</span>
            <strong>{{ formatTokens(summary.total.input_tokens) }}</strong>
            <span class="muted small">{{ summary.total.input_tokens.toLocaleString() }} tokens</span>
          </div>
          <div class="card tile">
            <span class="muted small">{{ t('输出') }}</span>
            <strong>{{ formatTokens(summary.total.output_tokens) }}</strong>
            <span class="muted small">{{ summary.total.output_tokens.toLocaleString() }} tokens</span>
          </div>
          <div class="card tile">
            <span class="muted small">{{ t('对话轮数') }}</span>
            <strong>{{ summary.total.turns.toLocaleString() }}</strong>
            <span class="muted small">{{ t('调用模型 {v} 次', { v: summary.total.calls.toLocaleString() }) }}</span>
          </div>
        </div>

        <p v-if="summary.total.estimated_tokens" class="muted small estimate-note">
          {{ t('以上含约 {v} tokens 估算值：模型输出中途断掉时厂商不报用量，按发出去的内容和收到的部分估算（略偏大）。', { v: summary.total.estimated_tokens.toLocaleString() }) }}
        </p>

        <div v-if="!summary.models.length" class="card empty-state">
          <p>{{ t('这段时间没有用量记录。') }}</p>
          <p class="muted small">{{ t('用真实大模型提问或调查故障后，这里会按模型统计。演示模型不报告用量，不计入。') }}</p>
        </div>

        <div v-else ref="chartEl" class="card viz" @mouseleave="hover = null">
          <div class="viz-head">
            <span class="chart-title">{{ t('各模型的 token 用量') }}</span>
            <span class="spacer"></span>
            <span class="legend"><i class="swatch input"></i>{{ t('输入') }}</span>
            <span class="legend"><i class="swatch output"></i>{{ t('输出') }}</span>
          </div>

          <div v-for="row in summary.models" :key="row.label" class="group">
            <div class="group-label" :title="row.label">{{ row.label }}</div>
            <div
              v-for="series in (['input', 'output'] as const)"
              :key="series"
              class="bar-row"
              :aria-label="`${row.label} ${series === 'input' ? t('输入') : t('输出')} ${row[series === 'input' ? 'input_tokens' : 'output_tokens'].toLocaleString()} tokens`"
              @mousemove="(e) => onEnter(e, row, series)"
            >
              <div class="track">
                <div class="bar" :class="series" :style="{ width: width(series === 'input' ? row.input_tokens : row.output_tokens) }"></div>
                <span class="value">{{ formatTokens(series === 'input' ? row.input_tokens : row.output_tokens) }}</span>
              </div>
            </div>
          </div>

          <div v-if="hover" class="tooltip" :style="{ left: `${hover.x + 14}px`, top: `${hover.y + 14}px` }">
            <div class="tip-title">{{ hover.row.label }}</div>
            <div class="tip-row">
              <i class="swatch" :class="hover.series"></i>
              {{ hover.series === 'input' ? t('输入') : t('输出') }}
              <b>{{ (hover.series === 'input' ? hover.row.input_tokens : hover.row.output_tokens).toLocaleString() }}</b> {{ t('tokens （{v}）', { v: share(hover.series === 'input' ? hover.row.input_tokens : hover.row.output_tokens, hover.row) }) }}
            </div>
            <div class="muted small">{{ t('{turns} 轮对话 · 调用模型 {calls} 次', { turns: hover.row.turns, calls: hover.row.calls }) }}</div>
            <div v-if="hover.row.estimated_tokens" class="muted small">{{ t('含估算 {v} tokens（输出中途断掉的调用）', { v: hover.row.estimated_tokens.toLocaleString() }) }}</div>
          </div>
        </div>

      </template>
    </template>
  </section>
</template>

<style scoped>
/* 图表配色：两个系列各一个颜色，浅色、深色主题分别选定（已用色盲模拟校验过）。
   浅色下橙色和白底的对比度不到 3:1，所以每根柱子末端都写数值，详情里还有表格。
   这些变量详情（UsageDetail.vue）和用量图（UsageTimeline.vue）也用。 */
.usage-section {
  --series-input: #257de0;
  --series-output: #f47230;
  --grid: #e3e8ef;
}
/* 整个选择器放进 :global()：只写 :global([data-theme='dark']) 会把后面的 .usage-section 丢掉，变量被上面的浅色值盖住。 */
:global([data-theme='dark'] .usage-section) {
  --series-input: #338ced;
  --series-output: #e76624;
  --grid: #2b3748;
}
:global([data-theme='dark'][data-variant='black'] .usage-section) { --grid: #333336; }

.filters { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-bottom: 14px; }
.chip { padding: 3px 12px; border-radius: 999px; font-size: 12.5px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
.detail-btn { gap: 4px; }

.tiles { display: grid; grid-template-columns: repeat(3, 1fr); gap: 10px; margin-bottom: 12px; }
.tile { display: flex; flex-direction: column; gap: 2px; padding: 12px 14px; }
.tile strong { font-size: 24px; font-weight: 600; line-height: 1.3; }

.viz { position: relative; padding: 14px 16px 10px; margin-bottom: 12px; }
.viz-head { display: flex; align-items: center; gap: 14px; margin-bottom: 8px; }
.chart-title { font-weight: 500; }
.legend { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; color: var(--color-text-muted); }
.swatch { display: inline-block; width: 10px; height: 10px; border-radius: 3px; }
.swatch.input { background: var(--series-input); }
.swatch.output { background: var(--series-output); }

.group { padding: 8px 0; border-top: 1px solid var(--grid); }
.viz-head + .group { border-top: none; }
.group-label { font-size: 13px; margin-bottom: 4px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
/* 一行就是一根柱子；行比柱子高，鼠标好对准。两根柱子之间留 2px 空隙。 */
.bar-row { padding: 1px 0; cursor: default; }
.track { display: flex; align-items: center; gap: 6px; height: 16px; padding-right: 72px; position: relative; }
.bar { height: 14px; border-radius: 0 4px 4px 0; flex: none; }
.bar.input { background: var(--series-input); }
.bar.output { background: var(--series-output); }
.bar-row:hover .bar { filter: brightness(1.08); }
.value { font-size: 12px; color: var(--color-text); font-variant-numeric: tabular-nums; white-space: nowrap; }

.tooltip {
  position: absolute; z-index: 5; pointer-events: none; min-width: 200px; max-width: 320px;
  background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-sm);
  box-shadow: var(--shadow); padding: 8px 10px; font-size: 12.5px;
}
.tip-title { font-weight: 500; margin-bottom: 4px; }
.tip-row { display: flex; align-items: center; gap: 6px; margin-bottom: 2px; }
.tip-row b { font-variant-numeric: tabular-nums; }

.empty-state { padding: 20px; text-align: center; margin-bottom: 12px; }
.empty-state p { margin: 0 0 6px; }
@media (max-width: 700px) {
  .tiles { grid-template-columns: 1fr; }
}
.estimate-note { margin: -4px 0 12px; }
</style>
