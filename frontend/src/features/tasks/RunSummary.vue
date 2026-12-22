<!--
  一次运行的概要卡片：怎么触发、开始时间、耗时、用量（轮数、token、模型）、工具调用和白查、用到的技能和版本、通知结果，出错时的原因。
  运行页正文和顶部窄栏展开的面板共用；compact 时（面板里）去掉卡片边框和帮助按钮。
-->
<script setup lang="ts">
import type { TaskRun } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import ErrorText from '../../shared/ui/ErrorText.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { taskHelp } from './help'
import { humanDuration } from './labels'

defineProps<{ run: TaskRun; timezone: string; active: boolean; compact?: boolean }>()

const howText: Record<string, string> = { specified: t('任务指定'), matched: t('按经验匹配'), auto: t('Agent 自己加载') }
</script>

<template>
  <section class="card summary" :class="{ compact }">
    <dl>
      <div><dt>{{ t('触发') }}</dt><dd>{{ tb(run.trigger_detail) }}</dd></div>
      <div><dt>{{ t('开始') }}</dt><dd>{{ formatTime(run.started_at ?? run.created_at, timezone) }}</dd></div>
      <div v-if="run.finished_at && run.duration_ms"><dt>{{ t('耗时') }}</dt><dd>{{ humanDuration(run.duration_ms) }}</dd></div>
      <div v-if="run.input_tokens + run.output_tokens > 0">
        <dt>{{ t('用量') }}</dt>
        <dd>
          {{ t('{it} 轮，{tok} token（输入 {in} / 输出 {out}）', { it: run.iterations, tok: (run.input_tokens + run.output_tokens).toLocaleString(), in: run.input_tokens.toLocaleString(), out: run.output_tokens.toLocaleString() }) }}
          <span v-if="run.model_name" class="muted">· {{ run.model_name }}</span>
        </dd>
      </div>
      <div v-if="run.tool_calls">
        <dt>{{ t('工具调用') }}</dt>
        <dd>{{ t('{n} 次，其中白查 {w} 次', { n: run.tool_calls, w: run.wasted_tool_calls }) }} <HelpTip v-if="!compact" :text="taskHelp.runStats" /></dd>
      </div>
      <div v-if="run.skills_used?.length">
        <dt>{{ t('技能') }}</dt>
        <dd>
          <span v-for="s in run.skills_used" :key="s.skill_id" class="skill">
            {{ s.name }}<span v-if="s.version" class="muted"> v{{ s.version }}</span>
            <span class="muted">{{ t('（{how}）', { how: howText[s.how] ?? s.how }) }}</span>
          </span>
        </dd>
      </div>
      <div>
        <dt>{{ t('通知') }}</dt>
        <dd>
          <span v-if="run.notify_result">{{ tb(run.notify_result) }}</span>
          <span v-else-if="run.trigger === 'trial'" class="muted">{{ t('试跑不发通知') }}</span>
          <span v-else-if="active" class="muted">{{ t('跑完后按任务的通知方式发送') }}</span>
          <span v-else class="muted">—</span>
        </dd>
      </div>
    </dl>
    <ErrorText v-if="run.error" :text="run.error" class="banner error err" />
  </section>
</template>

<style scoped>
.summary { padding: 12px 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dt:lang(en) { width: 84px; } /* “Notifications” 比 64px 宽，会压到后面的字 */
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.skill + .skill { margin-left: 10px; }
.err { margin: 10px 0 0; }
.compact { border: none; box-shadow: none; background: transparent; padding: 0; }
</style>
