<!--
  设定 › 并发与重试（管理员可见；后端 internal/runsettings）：
    - 同时回答上限：整台服务同时进行的回答最多几个（网页提问、告警自动调查、记忆整理都算），多出来的排队；
    - 自动重试次数：模型服务限流或暂时忙时等一会儿再试几次（0～3）；
    - 多 Agent：允许主管派子 Agent（默认允许）、同时最多几个子 Agent（1～6，默认 6）、查得多时写答复前先交复核员查结论要点（默认开）。
  保存后立即生效、不用重启，存在数据库里（重启、升级都保留），并记操作日志。
  上面一行显示现在有几个在回答、几个在排队，页面打开时每 5 秒刷新一次（只刷新这两个数，不动正在改的表单）。
-->
<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { getRunSettings, saveRunSettings } from '../../api/endpoints'
import type { RunSettings, RunSettingsValues } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { settingsHelp } from './help'

/** 同时最多几个子 Agent 能设的最大值（后端 runsettings.MaxSubAgents）；0 或没填表示默认，也是 6 */
const MAX_SUB_AGENTS = 6

/** 取出可以改的几项，没填的按默认补齐（子 Agent 上限 0 表示默认 6） */
function valuesOf(v: RunSettingsValues): Required<RunSettingsValues> {
  return {
    max_concurrent_turns: v.max_concurrent_turns,
    model_retries: v.model_retries,
    team_off: !!v.team_off,
    max_sub_agents: v.max_sub_agents || MAX_SUB_AGENTS,
    review_off: !!v.review_off,
  }
}

/** 两份设置是不是一样 */
function same(a: Required<RunSettingsValues>, b: Required<RunSettingsValues>): boolean {
  return (Object.keys(a) as (keyof RunSettingsValues)[]).every((k) => a[k] === b[k])
}

const settings = ref<RunSettings | null>(null)
const form = ref<Required<RunSettingsValues>>({ max_concurrent_turns: 3, model_retries: 3, team_off: false, max_sub_agents: MAX_SUB_AGENTS, review_off: false })
const error = ref('')
const busy = ref(false)

/** 配置文件写了 0（不限）、页面上还没改过：表单从默认值开始，保存后才有上限 */
const unlimited = computed(() => !!settings.value && settings.value.max_concurrent_turns <= 0)

function fill(s: RunSettings) {
  form.value = { ...valuesOf(s), max_concurrent_turns: unlimited.value ? s.defaults.max_concurrent_turns : s.max_concurrent_turns }
}

async function load() {
  error.value = ''
  try {
    settings.value = await getRunSettings()
    fill(settings.value)
  } catch (e) {
    error.value = (e as Error).message
  }
}

/** 只刷新“正在回答 / 排队中”两个数 */
async function refreshStats() {
  if (!settings.value || document.hidden) return
  try {
    const s = await getRunSettings()
    settings.value.running = s.running
    settings.value.waiting = s.waiting
  } catch {
    // 刷新失败不打扰，下次再试
  }
}

let timer: number | undefined
onMounted(() => {
  if (!isAdmin.value) return
  load()
  timer = window.setInterval(refreshStats, 5000)
})
onUnmounted(() => window.clearInterval(timer))

const saved = computed(() => (settings.value ? valuesOf(settings.value) : null))
const defaults = computed(() => (settings.value ? valuesOf(settings.value.defaults) : null))
const changed = computed(() => !!saved.value && (unlimited.value || !same(saved.value, form.value)))
const isDefault = computed(() => !!defaults.value && same(form.value, defaults.value))
const valid = computed(() => {
  const c = form.value.max_concurrent_turns
  const r = form.value.model_retries
  const a = form.value.max_sub_agents
  return Number.isInteger(c) && c >= 1 && c <= 20 && Number.isInteger(r) && r >= 0 && r <= 3 &&
    Number.isInteger(a) && a >= 1 && a <= MAX_SUB_AGENTS
})

async function save() {
  busy.value = true
  error.value = ''
  try {
    settings.value = await saveRunSettings(form.value)
    fill(settings.value)
    toast(t('已保存，立即生效'))
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

const time = (iso?: string) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')
</script>

<template>
  <div class="runtime-section">
    <h3>{{ t('并发与重试') }}</h3>
    <p v-if="!isAdmin" class="muted">{{ t('只有管理员能查看和修改。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>

    <template v-if="settings">
      <div class="card now">
        <div class="stat">
          <span class="num">{{ settings.running }}</span>
          <span class="muted small">{{ t('正在回答') }}</span>
        </div>
        <div class="stat">
          <span class="num" :class="{ warn: settings.waiting > 0 }">{{ settings.waiting }}</span>
          <span class="muted small">{{ t('排队中') }}</span>
        </div>
        <div class="stat wide">
          <span class="muted small">
            {{ t('现在的上限：{limit} · 自动重试 {retries} 次', { limit: unlimited ? t('不限（配置文件写的 0）') : t('{n} 个', { n: settings.max_concurrent_turns }), retries: settings.model_retries }) }}
          </span>
          <span class="muted small">
            <template v-if="settings.custom">{{ t('在这一页改过') }}<template v-if="settings.updated_by">{{ t('（{updated_by}，{v}）', { updated_by: settings.updated_by, v: time(settings.updated_at) }) }}</template></template>
            <template v-else>{{ t('用的是默认值（配置文件 + 程序默认）') }}</template>
          </span>
        </div>
      </div>

      <div class="card params">
        <label class="field">
          <span>{{ t('同时回答上限（个）') }}<HelpTip :text="settingsHelp.maxConcurrentTurns" /></span>
          <input v-model.number="form.max_concurrent_turns" type="number" min="1" max="20" step="1" />
          <span class="muted small">{{ t('1～20，默认 {max_concurrent_turns}', { max_concurrent_turns: settings.defaults.max_concurrent_turns }) }}</span>
        </label>
        <label class="field">
          <span>{{ t('模型限流时自动重试（次）') }}<HelpTip :text="settingsHelp.modelRetries" /></span>
          <input v-model.number="form.model_retries" type="number" min="0" max="3" step="1" />
          <span class="muted small">{{ t('0～3，默认 {model_retries}，0 表示不重试', { model_retries: settings.defaults.model_retries }) }}</span>
        </label>
      </div>

      <h4 class="sub">{{ t('多 Agent') }}</h4>
      <div class="card params team">
        <label class="check">
          <input v-model="form.team_off" type="checkbox" :true-value="false" :false-value="true" />
          <span>{{ t('允许主管派子 Agent') }}<HelpTip :text="settingsHelp.teamEnabled" /></span>
        </label>
        <label class="field">
          <span>{{ t('同时最多几个子 Agent') }}<HelpTip :text="settingsHelp.maxSubAgents" /></span>
          <input v-model.number="form.max_sub_agents" type="number" min="1" :max="MAX_SUB_AGENTS" step="1" :disabled="form.team_off" />
          <span class="muted small">{{ t('1～{max}，默认 {max}', { max: MAX_SUB_AGENTS }) }}</span>
        </label>
        <label class="check">
          <input v-model="form.review_off" type="checkbox" :true-value="false" :false-value="true" :disabled="form.team_off" />
          <span>{{ t('查得多时，写答复前先交复核员') }}<HelpTip :text="settingsHelp.review" /></span>
        </label>
      </div>
      <p v-if="unlimited" class="muted small">{{ t('配置文件里写的是不限。保存后按上面的数字限制，以后以这一页为准。') }}</p>
      <div class="foot">
        <span v-if="!valid" class="error-text small">{{ t('同时回答上限填 1～20，重试次数填 0～3，子 Agent 填 1～6') }}</span>
        <span class="spacer"></span>
        <button v-if="!isDefault && defaults" class="plain small" @click="form = { ...defaults }">{{ t('填入默认值') }}</button>
        <button v-if="changed && !unlimited && saved" @click="form = { ...saved }">{{ t('还原') }}</button>
        <button class="primary" :disabled="busy || !changed || !valid" @click="save">{{ busy ? t('保存中…') : t('保存') }}</button>
      </div>
    </template>
  </div>
</template>

<style scoped>
.runtime-section { max-width: 760px; }
.now { display: flex; align-items: center; gap: 24px; padding: 12px 16px; margin-bottom: 14px; }
.stat { display: flex; flex-direction: column; gap: 2px; }
.stat.wide { flex: 1; min-width: 0; padding-left: 18px; border-left: 1px solid var(--color-border); gap: 4px; }
.num { font-size: 22px; font-weight: 600; line-height: 1.1; font-variant-numeric: tabular-nums; }
.num.warn { color: var(--color-empty); }
.params { display: grid; grid-template-columns: 1fr 1fr; gap: 0 18px; padding: 4px 16px 16px; }
.params .field > span:first-child { display: flex; align-items: center; }
.params input { width: 100%; }
.foot { display: flex; align-items: center; gap: 8px; margin-top: 12px; }
.sub { margin: 18px 0 8px; font-size: 14px; }
.team { display: flex; flex-direction: column; gap: 6px; padding-top: 12px; }
.team .field { max-width: 320px; }
.check { display: flex; align-items: center; gap: 8px; margin: 4px 0; }
.check > span { display: flex; align-items: center; }
.params.team input[type='checkbox'] { width: auto; margin: 0; }
.error-text { color: var(--color-error); }
@media (max-width: 640px) {
  .params { grid-template-columns: 1fr; }
  .now { flex-wrap: wrap; }
  .stat.wide { flex-basis: 100%; border-left: none; padding-left: 0; }
}
</style>
