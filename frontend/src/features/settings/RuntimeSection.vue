<!--
  设定 › 并发与重试（管理员可见；后端 internal/runsettings）：
    - 同时回答上限：整台服务同时进行的回答最多几个（网页提问、告警自动调查、记忆整理都算），多出来的排队；
    - 自动重试次数：模型服务限流或暂时忙时等一会儿再试几次（0～3）。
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

const settings = ref<RunSettings | null>(null)
const form = ref<RunSettingsValues>({ max_concurrent_turns: 3, model_retries: 3 })
const error = ref('')
const busy = ref(false)

/** 配置文件写了 0（不限）、页面上还没改过：表单从默认值开始，保存后才有上限 */
const unlimited = computed(() => !!settings.value && settings.value.max_concurrent_turns <= 0)

function fill(s: RunSettings) {
  form.value = {
    max_concurrent_turns: unlimited.value ? s.defaults.max_concurrent_turns : s.max_concurrent_turns,
    model_retries: s.model_retries,
  }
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

const saved = computed<RunSettingsValues | null>(() =>
  settings.value ? { max_concurrent_turns: settings.value.max_concurrent_turns, model_retries: settings.value.model_retries } : null,
)
const changed = computed(
  () =>
    !!saved.value &&
    (unlimited.value ||
      saved.value.max_concurrent_turns !== form.value.max_concurrent_turns ||
      saved.value.model_retries !== form.value.model_retries),
)
const isDefault = computed(
  () =>
    !!settings.value &&
    form.value.max_concurrent_turns === settings.value.defaults.max_concurrent_turns &&
    form.value.model_retries === settings.value.defaults.model_retries,
)
const valid = computed(() => {
  const c = form.value.max_concurrent_turns
  const r = form.value.model_retries
  return Number.isInteger(c) && c >= 1 && c <= 20 && Number.isInteger(r) && r >= 0 && r <= 3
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
      <p v-if="unlimited" class="muted small">{{ t('配置文件里写的是不限。保存后按上面的数字限制，以后以这一页为准。') }}</p>
      <div class="foot">
        <span v-if="!valid" class="error-text small">{{ t('同时回答上限填 1～20，重试次数填 0～3') }}</span>
        <span class="spacer"></span>
        <button v-if="!isDefault" class="plain small" @click="form = { ...settings.defaults }">{{ t('填入默认值') }}</button>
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
.error-text { color: var(--color-error); }
@media (max-width: 640px) {
  .params { grid-template-columns: 1fr; }
  .now { flex-wrap: wrap; }
  .stat.wide { flex-basis: 100%; border-left: none; padding-left: 0; }
}
</style>
