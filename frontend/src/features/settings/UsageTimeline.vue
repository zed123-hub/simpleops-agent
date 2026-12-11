<!--
  一个模型按小时 / 天 / 周 / 月的用量图（设定 › 用量 › 详情里每个模型的折叠卡片）。
    - 一张图只画一个量（输入或输出 tokens，由外面选），一个纵轴：输入通常是输出的几十倍，放在一起输出会贴着底看不见；
    - 格子不多（≤ 92）画柱子，多了（例如一年按天）画折线；
    - 鼠标移上去显示那一格的输入、输出、对话轮数和调用次数；纵轴只画三条浅色网格线。
  没有用量的格子由外面补 0 后传进来。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import type { UsageBucket, UsagePoint } from '../../api/types'
import { t } from '../../shared/i18n'
import { formatTokens } from '../../shared/models'
import { fullLabel, shortLabel } from './usageTime'

const props = defineProps<{
  points: UsagePoint[]
  metric: 'input' | 'output'
  bucket: UsageBucket
}>()

const HEIGHT = 168
const PAD = { top: 10, right: 8, bottom: 22, left: 48 }

const box = ref<HTMLElement | null>(null)
const width = ref(600)
let observer: ResizeObserver | null = null
onMounted(() => {
  if (!box.value) return
  width.value = box.value.clientWidth || 600
  observer = new ResizeObserver(([entry]) => (width.value = Math.max(240, entry.contentRect.width)))
  observer.observe(box.value)
})
onBeforeUnmount(() => observer?.disconnect())

const value = (p: UsagePoint) => (props.metric === 'input' ? p.input_tokens : p.output_tokens)
const plotW = computed(() => width.value - PAD.left - PAD.right)
const plotH = HEIGHT - PAD.top - PAD.bottom
const n = computed(() => Math.max(1, props.points.length))
const step = computed(() => plotW.value / n.value)
const asLine = computed(() => props.points.length > 92)

/** 纵轴满格取一个整齐的数（1、2、2.5、5 × 10 的幂） */
const yMax = computed(() => {
  const max = Math.max(0, ...props.points.map(value))
  if (max <= 0) return 1
  const exp = Math.pow(10, Math.floor(Math.log10(max)))
  const nice = [1, 2, 2.5, 5, 10].find((m) => m * exp >= max) ?? 10
  return nice * exp
})
const y = (v: number) => PAD.top + plotH - (v / yMax.value) * plotH
const grid = computed(() => [0, yMax.value / 2, yMax.value])

/** 柱子：宽度不超过 24px，相邻柱子之间至少 2px；有用量但太矮的至少 2px 高；上端 4px 圆角，底边贴着基线 */
const barW = computed(() => Math.max(1, Math.min(24, step.value - 2, step.value * 0.72)))
function barPath(i: number): string {
  const v = value(props.points[i])
  if (v <= 0) return ''
  const h = Math.max(2, (v / yMax.value) * plotH)
  const x = PAD.left + i * step.value + (step.value - barW.value) / 2
  const base = PAD.top + plotH
  const r = Math.min(4, barW.value / 2, h)
  const w = barW.value
  return `M${x},${base} V${base - h + r} Q${x},${base - h} ${x + r},${base - h} H${x + w - r} Q${x + w},${base - h} ${x + w},${base - h + r} V${base} Z`
}
const linePoints = computed(() =>
  props.points.map((p, i) => `${PAD.left + i * step.value + step.value / 2},${y(value(p))}`).join(' '),
)

/** 横轴标签：首尾必写，中间按宽度均匀挑几个，避免挤在一起 */
const xLabels = computed(() => {
  const count = props.points.length
  if (!count) return []
  // 按小时跨了好几天时标签带日期，更长，每个标签多留点地方
  const first = props.points[0].date
  const multiDay = props.bucket === 'hour' && first.slice(0, 10) !== props.points[count - 1].date.slice(0, 10)
  const slots = Math.max(2, Math.floor(plotW.value / (multiDay ? 112 : 72)))
  const every = Math.max(1, Math.ceil(count / slots))
  const picked = new Set<number>([0, count - 1])
  // 最后一个标签右对齐、往左伸，离它太近的中间标签不要（长标签要留整整一格）
  const gap = multiDay ? every : every / 2
  for (let i = 0; i < count; i += every) if (count - 1 - i >= gap) picked.add(i)
  return [...picked].sort((a, b) => a - b).map((i) => ({
    i,
    x: PAD.left + i * step.value + step.value / 2,
    text: shortLabel(props.points[i].date, props.bucket, multiDay),
    anchor: i === 0 ? 'start' : i === count - 1 ? 'end' : 'middle',
  }))
})

// —— 鼠标提示 ——
const hover = ref<number | null>(null)
const tipX = ref(0)
function onMove(event: MouseEvent) {
  const rect = (event.currentTarget as SVGElement).getBoundingClientRect()
  const x = event.clientX - rect.left
  const i = Math.floor((x - PAD.left) / step.value)
  hover.value = i >= 0 && i < props.points.length ? i : null
  tipX.value = x
}
const hovered = computed(() => (hover.value === null ? null : props.points[hover.value]))
const tipLeft = computed(() => (tipX.value > width.value - 220 ? tipX.value - 214 : tipX.value + 14))

const total = computed(() => props.points.reduce((sum, p) => sum + value(p), 0))
const ariaLabel = computed(
  () =>
    t(props.metric === 'input' ? '输入 tokens，共 {n} 格，合计 {total}' : '输出 tokens，共 {n} 格，合计 {total}', {
      n: props.points.length,
      total: total.value.toLocaleString(),
    }),
)
</script>

<template>
  <div ref="box" class="timeline" :class="metric">
    <svg :width="width" :height="HEIGHT" role="img" :aria-label="ariaLabel" @mousemove="onMove" @mouseleave="hover = null">
      <g class="grid">
        <template v-for="g in grid" :key="g">
          <line :x1="PAD.left" :x2="width - PAD.right" :y1="y(g)" :y2="y(g)" />
          <text :x="PAD.left - 6" :y="y(g) + 4" text-anchor="end">{{ formatTokens(g) }}</text>
        </template>
      </g>
      <rect
        v-if="hover !== null"
        class="hover-band"
        :x="PAD.left + hover * step"
        :y="PAD.top"
        :width="step"
        :height="plotH"
      />
      <g v-if="!asLine" class="bars">
        <path v-for="(p, i) in points" :key="p.date" :d="barPath(i)" :class="{ dim: hover !== null && hover !== i }" />
      </g>
      <g v-else class="line">
        <polyline :points="linePoints" />
        <circle
          v-if="hovered"
          :cx="PAD.left + (hover ?? 0) * step + step / 2"
          :cy="y(value(hovered))"
          r="4.5"
        />
      </g>
      <g class="x-axis">
        <text v-for="l in xLabels" :key="l.i" :x="l.x" :y="HEIGHT - 6" :text-anchor="l.anchor">{{ l.text }}</text>
      </g>
    </svg>
    <div v-if="hovered" class="tooltip" :style="{ left: `${tipLeft}px` }">
      <div class="tip-title">{{ fullLabel(hovered.date, bucket) }}</div>
      <div class="tip-row"><i class="swatch input"></i>{{ t('输入') }} <b>{{ hovered.input_tokens.toLocaleString() }}</b></div>
      <div class="tip-row"><i class="swatch output"></i>{{ t('输出') }} <b>{{ hovered.output_tokens.toLocaleString() }}</b></div>
      <div class="muted small">{{ t('{turns} 轮对话 · 调用模型 {calls} 次', { turns: hovered.turns, calls: hovered.calls }) }}</div>
    </div>
  </div>
</template>

<style scoped>
.timeline { position: relative; width: 100%; --series: var(--series-input); }
.timeline.output { --series: var(--series-output); }
svg { display: block; overflow: visible; }
.grid line { stroke: var(--grid); stroke-width: 1; }
.grid text, .x-axis text { font-size: 11px; fill: var(--color-text-muted); font-variant-numeric: tabular-nums; }
.bars path { fill: var(--series); transition: opacity 0.12s; }
.bars path.dim { opacity: 0.45; }
.line polyline { fill: none; stroke: var(--series); stroke-width: 2; stroke-linejoin: round; }
.line circle { fill: var(--series); stroke: var(--color-surface); stroke-width: 2; }
.hover-band { fill: var(--color-text); opacity: 0.05; }
.tooltip {
  position: absolute; top: 4px; z-index: 5; pointer-events: none; min-width: 190px;
  background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-sm);
  box-shadow: var(--shadow); padding: 8px 10px; font-size: 12.5px;
}
.tip-title { font-weight: 500; margin-bottom: 4px; }
.tip-row { display: flex; align-items: center; gap: 6px; margin-bottom: 2px; }
.tip-row b { font-variant-numeric: tabular-nums; margin-left: auto; }
.swatch { display: inline-block; width: 10px; height: 10px; border-radius: 3px; }
.swatch.input { background: var(--series-input); }
.swatch.output { background: var(--series-output); }
</style>
