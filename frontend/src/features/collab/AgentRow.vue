<!--
  “协作”页签里一个 Agent 的一行：状态点、标题和一行小字、右边的状态或时间；整行点开看详情。
  子 Agent 行尾有图钉（给了 pinned 才显示）：点一下置顶、再点一下取消。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'

// 不给 pinned 时要是 null：Vue 会把没传的 boolean 当成 false，分不出“没置顶”和“不能置顶”
withDefaults(defineProps<{
  title: string
  /** 标题下面的一行小字 */
  meta?: string
  /** 右边的字：状态，或者交报告的时间 */
  aside?: string
  /** 状态点和状态字的颜色：working / done / problem / idle */
  tone: string
  /** 有没有置顶；不传就没有图钉（主管、复核员不能置顶） */
  pinned?: boolean | null
  /** 谁置顶的 */
  pinnedBy?: string
}>(), { pinned: null })
const emit = defineEmits<{ open: []; pin: [] }>()
</script>

<template>
  <div class="agent-row">
    <button class="open" type="button" @click="emit('open')">
      <span class="dot" :class="tone" aria-hidden="true"></span>
      <span class="who">
        <span class="title" :title="title">{{ title }}</span>
        <span v-if="meta" class="muted small meta" :title="meta">{{ meta }}</span>
      </span>
      <span v-if="aside" class="aside small" :class="tone">{{ aside }}</span>
    </button>
    <button
      v-if="pinned != null"
      class="icon pin"
      :class="{ on: pinned }"
      type="button"
      :aria-pressed="pinned"
      :title="pinned ? (pinnedBy ? t('取消置顶（{who} 置顶的）', { who: pinnedBy }) : t('取消置顶')) : t('置顶：主管派活时，活对得上就先找它')"
      @click="emit('pin')"
    >
      <Icon name="pin" :size="14" />
    </button>
    <Icon name="chevron-right" :size="14" class="muted" />
  </div>
</template>

<style scoped>
.agent-row { display: flex; align-items: center; gap: 4px; padding-right: 8px; margin-bottom: 6px; border: 1px solid var(--color-border); border-radius: var(--radius);
  background: var(--color-surface); }
.agent-row:hover { border-color: var(--color-border-strong); }
.open { flex: 1; min-width: 0; display: flex; align-items: center; gap: 10px; padding: 8px 4px 8px 10px; border: none; background: none; color: var(--color-text);
  font: inherit; text-align: left; justify-content: flex-start; cursor: pointer; }
.who { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.title, .meta { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.title { font-weight: 500; }
.dot { flex: none; width: 8px; height: 8px; border-radius: 50%; background: var(--color-text-muted); opacity: 0.6; }
.dot.working { background: var(--color-accent); opacity: 1; animation: pulse 1.4s ease-in-out infinite; }
.dot.done { background: var(--color-ok); opacity: 1; }
.dot.problem { background: var(--color-error); opacity: 1; }
.aside { flex: none; color: var(--color-text-muted); font-variant-numeric: tabular-nums; }
.aside.problem { color: var(--color-error); }
.aside.working { color: var(--color-accent); }
.pin { flex: none; padding: 4px; color: var(--color-text-muted); opacity: 0.55; }
.agent-row:hover .pin, .pin:focus-visible { opacity: 1; }
.pin.on { opacity: 1; color: var(--color-accent); }
.pin.on :deep(path) { fill: currentColor; }
@keyframes pulse { 50% { opacity: 0.35; } }
</style>
