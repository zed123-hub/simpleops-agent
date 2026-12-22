<!--
  环境卡片里的“通知规则”。
    - 一条规则 = 一个渠道 + 哪些故障事件（新故障 / 调查完成 / 手动调查完成 / 已解决）+ 邮件渠道的收件人；
      任务结果不在这里：每个任务在自己的编辑页里勾发到哪里（docs/design/30-任务通知与网页提醒.md）；
      “网页提醒”是内置渠道，选了它故障消息会进侧栏的“网页提醒”；
      “手动调查完成”是有人在故障页面点了调查以后的结论，新建规则时默认不勾（点的人就在页面上看着）；
    - 渠道在 设定 › 通知 里添加（全局），这里只选；同一渠道出现在几条规则里只发一次，收件人合并；
    - 改完点“保存”整体替换这个环境的规则（管理员）；其他人只读看。
  下面一行只读显示每种事件实际会发到哪里（后端按规则算出来的）。
-->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { getNotifyRules, listNotifyChannels, saveNotifyRules } from '../../api/endpoints'
import type { NotifyChannel, NotifyEventId, NotifyPlan, NotifyRule, Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import { resourceHelp } from './help'

const props = defineProps<{ scope: Scope }>()
const emit = defineEmits<{ openSettings: [] }>()

const events: { id: NotifyEventId; name: string }[] = [
  { id: 'incident_new', name: t('新故障') },
  { id: 'investigated', name: t('调查完成') },
  { id: 'investigated_manual', name: t('手动调查完成') },
  { id: 'resolved', name: t('已解决') },
]

const rules = ref<NotifyRule[]>([])
const draft = ref<NotifyRule[]>([])
const plan = ref<NotifyPlan | null>(null)
const channels = ref<NotifyChannel[]>([])
const loaded = ref(false)
const error = ref('')
const saving = ref(false)
/** 每条规则输入框里还没变成收件人的文字 */
const pending = ref<Record<number, string>>({})

const dirty = computed(() => JSON.stringify(strip(draft.value)) !== JSON.stringify(strip(rules.value)))
const channelOf = (id: number) => channels.value.find((c) => c.id === id)
const isEmailRule = (r: NotifyRule) => (channelOf(r.channel_id)?.kind ?? r.channel_kind) === 'email'

function strip(list: NotifyRule[]) {
  return list.map((r) => ({ c: r.channel_id, e: [...r.events].sort(), r: r.recipients, on: r.enabled }))
}

function apply(res: { rules: NotifyRule[]; plan: NotifyPlan }) {
  rules.value = res.rules
  draft.value = res.rules.map((r) => ({ ...r, events: [...r.events], recipients: [...r.recipients] }))
  plan.value = res.plan
  pending.value = {}
}

async function load() {
  error.value = ''
  try {
    const [res, list] = await Promise.all([getNotifyRules(props.scope), isAdmin.value ? listNotifyChannels() : null])
    apply(res)
    if (list) channels.value = list.channels
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loaded.value = true
  }
}
onMounted(load)
watch(() => [props.scope.project_id, props.scope.environment], load)

function addRule() {
  const c = channels.value.find((x) => x.enabled) ?? channels.value[0]
  if (!c) return
  draft.value.push({ channel_id: c.id, events: ['incident_new', 'investigated', 'resolved'], recipients: [], enabled: true })
}

function toggleEvent(r: NotifyRule, id: NotifyEventId) {
  r.events = r.events.includes(id) ? r.events.filter((e) => e !== id) : [...r.events, id]
}

const looksLikeEmail = (s: string) => /^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(s)

/** 把输入框里的文字（逗号、空格、分号分隔）加进收件人；返回不像邮箱的部分 */
function commit(r: NotifyRule, i: number): string {
  const parts = (pending.value[i] ?? '').split(/[\s,;，；、]+/).filter(Boolean)
  const bad = parts.filter((p) => !looksLikeEmail(p))
  for (const p of parts.filter(looksLikeEmail)) {
    if (!r.recipients.some((x) => x.toLowerCase() === p.toLowerCase())) r.recipients.push(p)
  }
  pending.value[i] = bad.join(' ')
  return pending.value[i]
}

const problems = computed(() =>
  draft.value.flatMap((r, i) => {
    const out: string[] = []
    if (!r.events.length) out.push(t('第 {n} 条规则至少要选一个事件', { n: i + 1 }))
    if (isEmailRule(r) && !r.recipients.length && !(pending.value[i] ?? '').trim()) out.push(t('第 {n} 条规则是邮件渠道，要填收件人', { n: i + 1 }))
    if ((pending.value[i] ?? '').trim() && (pending.value[i] ?? '').split(/[\s,;，；、]+/).filter(Boolean).some((p) => !looksLikeEmail(p)))
      out.push(t('第 {n} 条规则的收件人里有不像邮箱的地址', { n: i + 1 }))
    return out
  }),
)

async function save() {
  draft.value.forEach((r, i) => commit(r, i))
  if (problems.value.length) return
  saving.value = true
  try {
    apply(await saveNotifyRules(props.scope, draft.value))
    toast(t('通知规则已保存'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}

const eventName = (id: string) => events.find((e) => e.id === id)?.name ?? id
/** 下拉框里渠道的写法：内置的网页提醒名字就是种类，不再重复 */
const channelLabel = (c: NotifyChannel) => (c.builtin ? c.name : t('{name}（{kind}）', { name: c.name, kind: c.kind_name }))
</script>

<template>
  <div class="notify">
    <div class="label">
      {{ t('通知规则') }}
      <HelpTip :text="resourceHelp.notifyRules" />
    </div>
    <p v-if="error" class="error-text small">{{ error }}</p>

    <!-- 管理员：编辑 -->
    <template v-if="isAdmin && loaded">
      <p v-if="!channels.length" class="muted small">
        {{ t('还没有通知渠道。') }}
        <a href="#" @click.prevent="emit('openSettings')">{{ t('去 设定 › 通知 添加') }}</a>
      </p>
      <div v-for="(r, i) in draft" :key="i" class="rule" :class="{ off: !r.enabled || channelOf(r.channel_id)?.enabled === false }">
        <select v-model="r.channel_id" class="channel" :aria-label="t('渠道')">
          <option v-for="c in channels" :key="c.id" :value="c.id">{{ channelLabel(c) }}{{ c.enabled ? '' : t('（已停用）') }}</option>
        </select>
        <span class="events">
          <label v-for="e in events" :key="e.id" class="ev">
            <input type="checkbox" :checked="r.events.includes(e.id)" @change="toggleEvent(r, e.id)" />
            {{ e.name }}
          </label>
        </span>
        <Switch v-model="r.enabled" :label="t('启用')" />
        <button class="icon x" :title="t('删除这条规则')" @click="draft.splice(i, 1)"><Icon name="x" :size="13" /></button>
        <div v-if="isEmailRule(r)" class="recipients">
          <span v-for="(addr, j) in r.recipients" :key="addr" class="recipient">
            <span class="addr">{{ addr }}</span>
            <button class="icon x" :title="t('移除 {e}', { e: addr })" @click="r.recipients.splice(j, 1)"><Icon name="x" :size="11" /></button>
          </span>
          <input
            v-model="pending[i]"
            type="text"
            spellcheck="false"
            class="add-recipient"
            :placeholder="r.recipients.length ? t('再加一个…') : t('收件人，例如 owner@example.com（回车添加）')"
            @keydown.enter.prevent="commit(r, i)"
            @keydown="(ev: KeyboardEvent) => (ev.key === ',' || ev.key === ';') && (ev.preventDefault(), commit(r, i))"
            @blur="commit(r, i)"
          />
        </div>
      </div>
      <div class="actions">
        <button v-if="channels.length" class="plain small" :disabled="saving || draft.length >= 30" @click="addRule"><Icon name="plus" :size="13" /> {{ t('添加规则') }}</button>
        <span class="spacer"></span>
        <template v-if="dirty">
          <span v-if="problems.length" class="error-text small">{{ problems[0] }}</span>
          <button class="small" :disabled="saving" @click="apply({ rules, plan: plan! })">{{ t('还原') }}</button>
          <button class="small primary" :disabled="saving || problems.length > 0" @click="save">{{ saving ? t('保存中…') : t('保存规则') }}</button>
        </template>
      </div>
    </template>

    <!-- 其他人：只读 -->
    <template v-else-if="loaded">
      <div v-for="r in rules" :key="r.id" class="rule readonly" :class="{ off: !r.enabled || !r.channel_enabled }">
        <span class="badge">{{ r.channel_name }}</span>
        <span class="small">{{ r.events.map(eventName).join(t('、')) }}</span>
        <span v-if="r.recipients.length" class="small muted">→ {{ r.recipients.join(t('、')) }}</span>
        <span v-if="!r.enabled || !r.channel_enabled" class="small muted">{{ t('（已停用）') }}</span>
      </div>
      <p v-if="!rules.length" class="muted small">{{ t('还没有通知规则。') }}</p>
    </template>

    <!-- 每种事件实际发到哪里 -->
    <dl v-if="plan && !dirty" class="plan small">
      <template v-for="e in events" :key="e.id">
        <dt>{{ e.name }}</dt>
        <dd :class="{ muted: !plan.events[e.id]?.length }">{{ plan.events[e.id]?.length ? plan.events[e.id].join(t('；')) : t('不发') }}</dd>
      </template>
    </dl>
    <p v-if="plan?.problem && !dirty" class="error-text small">{{ plan.problem }}</p>
    <p class="muted small">{{ t('任务的结果不按这里发：每个任务在自己的编辑页里勾发到哪里。') }}</p>
  </div>
</template>

<style scoped>
.notify { display: flex; flex-direction: column; gap: 6px; }
.label { display: flex; align-items: center; gap: 4px; font-size: 13px; color: var(--color-text-muted); }
.rule { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 10px; padding: 6px 8px; border: 1px solid var(--color-border); border-radius: var(--radius); background: var(--color-surface-2); }
.rule.off { opacity: 0.65; }
.rule.readonly { padding: 4px 8px; }
.channel { max-width: 260px; padding: 3px 6px; font-size: 12.5px; }
.events { display: inline-flex; gap: 10px; flex-wrap: wrap; }
.ev { display: inline-flex; align-items: center; gap: 4px; font-size: 12.5px; white-space: nowrap; }
.ev input { width: auto; margin: 0; }
.rule > .x { margin-left: auto; padding: 2px; }
.recipients { flex-basis: 100%; display: flex; flex-wrap: wrap; align-items: center; gap: 5px; }
.recipient { display: inline-flex; align-items: center; gap: 4px; padding: 1px 3px 1px 8px; border-radius: 999px; background: var(--color-surface); border: 1px solid var(--color-border); font-size: 12px; }
.recipient .addr { font-family: var(--font-mono, monospace); font-size: 11.5px; }
.recipient .x { padding: 1px; border-radius: 999px; }
.add-recipient { flex: 1 1 200px; min-width: 160px; padding: 2px 8px; font-size: 12.5px; }
.actions { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.plan { display: grid; grid-template-columns: max-content 1fr; gap: 2px 12px; margin: 2px 0 0; }
.plan dt { color: var(--color-text-muted); }
.plan dd { margin: 0; overflow-wrap: anywhere; }
</style>
