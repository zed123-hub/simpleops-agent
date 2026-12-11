<!--
  设定 › 上手检查（设定的第一项）：这个 Agent 现在能不能用、还缺什么。
  分必需 / 建议 / 可选三档，每行一个状态点、一句现状，右边的链接直接打开能改的地方。
  只读现有数据，不连接任何东西（规则见 shared/readiness.ts）。项目与环境、数据来源、告警、通知看的是左侧栏当前选中的环境。
  走完首次使用引导后显示“YYYY-MM-DD 开始使用 SimpleOps Agent”；管理员可以在这里重新打开引导。
-->
<script setup lang="ts">
import { computed, onMounted, watch } from 'vue'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { isAdmin, isRoot } from '../../shared/me'
import { modelState, reloadModels } from '../../shared/models'
import { loadOnboarding, onboarding, openOnboarding } from '../../shared/onboarding'
import { tierLabels, useReadiness, type Check, type CheckTarget, type CheckTier } from '../../shared/readiness'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { settingsHelp } from './help'

const props = defineProps<{ scope: Scope | null }>()
const emit = defineEmits<{ go: [target: CheckTarget] }>()

const { state, load } = useReadiness()

async function refresh() {
  loadOnboarding()
  await reloadModels(false).catch(() => undefined)
  await load(modelState.profiles, props.scope, isRoot.value)
}
onMounted(refresh)
watch(() => props.scope, refresh)

const tiers: CheckTier[] = ['required', 'suggested', 'optional']
const byTier = computed(() => tiers.map((tier) => ({ tier, checks: state.checks.filter((c) => c.tier === tier) })))
const requiredOk = computed(() => state.checks.filter((c) => c.tier === 'required').every((c) => c.state === 'ok'))
const stateText: Record<Check['state'], string> = { ok: t('好的'), warn: t('没配'), error: t('有问题'), optional: t('可选') }
const canGo = (c: Check) => !!c.action && (!c.action.adminOnly || isAdmin.value)
/** 这套系统第一次有人走完引导的日子 */
const startedAt = computed(() => onboarding.info?.started_at?.slice(0, 10) ?? '')
</script>

<template>
  <section>
    <div class="head">
      <h3>{{ t('上手检查') }}</h3>
      <HelpTip :text="settingsHelp.onboarding" :label="t('上手检查说明')" />
      <span class="spacer"></span>
      <button v-if="isAdmin" class="plain small" @click="openOnboarding({ restart: true })"><Icon name="check" :size="13" /> {{ t('打开上手引导') }}</button>
      <button class="plain small" :disabled="state.loading" @click="refresh"><Icon name="refresh" :size="13" /> {{ t('刷新') }}</button>
    </div>
    <p v-if="startedAt" class="started muted small">{{ t('{date} 开始使用 SimpleOps Agent', { date: startedAt }) }}</p>

    <p v-if="state.checks.length" class="summary" :class="requiredOk ? 'ok' : 'bad'">
      <Icon :name="requiredOk ? 'check' : 'alert'" :size="15" />
      {{ requiredOk ? t('Agent 可以用了：能查问题、带来源回答。') : t('必需项还没配齐，Agent 现在还不能正常回答。') }}
      <span v-if="scope" class="muted small">{{ t('按当前环境 {project_name} / {environment_name}', { project_name: scope.project_name, environment_name: scope.environment_name }) }}</span>
    </p>

    <div v-for="group in byTier" :key="group.tier" class="tier">
      <h4>{{ tierLabels[group.tier] }}</h4>
      <div class="card">
        <div v-for="c in group.checks" :key="c.id" class="check">
          <span class="dot" :class="c.state" :title="stateText[c.state]"></span>
          <span class="title">
            {{ c.title }}
            <HelpTip v-if="c.id === 'sources'" :text="settingsHelp.sources" />
          </span>
          <span class="detail" :class="{ err: c.state === 'error' }">{{ c.detail }}</span>
          <button v-if="canGo(c)" class="plain small go" @click="emit('go', c.action!.target)">
            {{ c.action!.label }} <Icon name="arrow-right" :size="13" />
          </button>
        </div>
        <div v-if="!group.checks.length" class="check muted">{{ state.loading ? t('读取中…') : '' }}</div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; }
.head h3 { margin: 0; }
.started { margin: 6px 0 0; }
.summary { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin: 14px 0 4px; padding: 10px 14px; border-radius: var(--radius-sm); border: 1px solid var(--color-border); background: var(--color-surface); }
.summary.ok :deep(.icon) { color: var(--color-ok); }
.summary.bad { border-color: var(--color-error); }
.summary.bad :deep(.icon) { color: var(--color-error); }
.tier h4 { margin: 18px 0 8px; font-size: 13px; color: var(--color-text-muted); font-weight: 500; }
.tier .card { padding: 2px 8px 2px 16px; }
.check { display: flex; align-items: center; gap: 12px; padding: 10px 0; border-bottom: 1px solid var(--color-border); min-height: 44px; }
.check:last-child { border-bottom: none; }
.dot { width: 9px; height: 9px; border-radius: 50%; flex: none; background: var(--color-border-strong); }
.dot.ok { background: var(--color-ok); }
.dot.warn { background: var(--color-empty); }
.dot.error { background: var(--color-error); }
.title { flex: none; width: 140px; font-weight: 500; display: inline-flex; align-items: center; }
.detail { flex: 1; min-width: 0; color: var(--color-text-muted); font-size: 13px; }
.detail.err { color: var(--color-error); }
.go { flex: none; color: var(--color-accent); gap: 4px; }
@media (max-width: 720px) { .check { flex-wrap: wrap; } .title { width: auto; } .detail { flex-basis: 100%; order: 3; padding-left: 21px; } }
</style>
