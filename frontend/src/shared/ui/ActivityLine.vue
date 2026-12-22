<!--
  正文里的一行小字提示：小一号、浅色，“↪ 动作 + 对象 · 状态”。
    ↪ 是主管或程序发出的动作（direction=out），↩ 是收到的回应（direction=in）。
    有地方可看（ref 对应的页签注册了）时整行可点，点开在右侧面板对应的页签里定位到那个对象。
    答完以后也一直留在正文里。
  插槽 actions：放在行尾的小按钮（例如“撤销”），点它不会触发整行的点开。
  target：点开时交给页签的对象，不给时就是这一行的 ref（见 shared/panel.ts 的 openActivity）。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { Activity } from '../../api/types'
import { tb } from '../i18n'
import { activityTab, openActivity } from '../panel'

const props = defineProps<{ activity: Activity; target?: unknown }>()

const arrow = computed(() => (props.activity.direction === 'in' ? '↩' : '↪'))
const clickable = computed(() => !!activityTab(props.activity.ref))
const status = computed(() => tb(props.activity.status))
</script>

<template>
  <div class="activity-line" :class="[activity.direction === 'in' ? 'in' : 'out', { clickable }]" :data-type="activity.type">
    <component
      :is="clickable ? 'button' : 'span'"
      class="body"
      :type="clickable ? 'button' : undefined"
      @click="clickable && openActivity(activity, target)"
    >
      <span class="arrow" aria-hidden="true">{{ arrow }}</span>
      <span class="title">{{ tb(activity.title) }}</span>
      <template v-if="status"><span class="sep" aria-hidden="true">·</span><span class="status">{{ status }}</span></template>
    </component>
    <span v-if="$slots.actions" class="actions"><slot name="actions" /></span>
  </div>
</template>

<style scoped>
.activity-line { display: flex; align-items: baseline; gap: 6px; margin: 4px 0; font-size: 12.5px; line-height: 1.5; color: var(--color-text-muted); min-width: 0; }
.body { display: inline-flex; align-items: baseline; gap: 5px; min-width: 0; max-width: 100%; padding: 0; border: none; background: none;
  font: inherit; color: inherit; text-align: left; }
button.body { cursor: pointer; }
button.body:hover .title { color: var(--color-text); text-decoration: underline; text-underline-offset: 2px; }
.arrow { flex: none; color: var(--color-accent); opacity: 0.75; }
.in .arrow { color: var(--color-text-muted); }
.title { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sep { flex: none; opacity: 0.7; }
.status { flex: none; white-space: nowrap; }
.actions { flex: none; display: inline-flex; gap: 4px; }
.actions :deep(button) { padding: 0 6px; font-size: 12px; color: var(--color-text-muted); background: none; border: none; }
.actions :deep(button:hover) { color: var(--color-text); text-decoration: underline; }
</style>
