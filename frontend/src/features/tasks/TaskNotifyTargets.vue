<!--
  任务编辑页的“发到哪里”：勾这个任务的结果发给哪些通知渠道（docs/design/30-任务通知与网页提醒.md）。
    - 渠道由管理员在 设定 › 通知 里配置；配好了不代表会发，要在这里勾上才发，一个都不勾就不发；
    - “网页提醒”是内置渠道，所有登录的人都能在侧栏的“网页提醒”里看到；
    - 邮件渠道要填收件人（逗号、空格或分号分开，离开输入框时整理）；
    - 停用的渠道也列出来（看得到才能取消），勾着也不会发。
  “什么时候通知”（notify_mode）在父组件里；选了“不通知”时这里变灰，但勾选的内容保留。
-->
<script setup lang="ts">
import { computed, onMounted } from 'vue'
import type { NotifyChoice, NotifyTarget } from '../../api/types'
import { t } from '../../shared/i18n'
import { loadNotifyChoices, notifyChoices, notifyChoicesError } from './notifyChoices'

const props = defineProps<{ modelValue: NotifyTarget[] | undefined; muted?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: NotifyTarget[]] }>()

onMounted(() => loadNotifyChoices(true))

const targets = computed(() => props.modelValue ?? [])
const targetOf = (id: number) => targets.value.find((x) => x.channel_id === id)

/** 列出的渠道：启用的，加上任务已经勾了但被停用的 */
const shown = computed(() => notifyChoices.value.filter((c) => c.enabled || targetOf(c.id)))

function toggle(c: NotifyChoice) {
  const next = targetOf(c.id) ? targets.value.filter((x) => x.channel_id !== c.id) : [...targets.value, { channel_id: c.id, recipients: [] }]
  emit('update:modelValue', next)
}

const looksLikeEmail = (s: string) => /^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(s)

/** 收件人输入框离开时：按逗号、空格、分号拆开，去重；不像邮箱的留给后端报错（原样带上，免得悄悄丢掉） */
function setRecipients(id: number, text: string) {
  const seen = new Set<string>()
  const list = text
    .split(/[\s,;，；、]+/)
    .filter(Boolean)
    .filter((p) => (seen.has(p.toLowerCase()) ? false : (seen.add(p.toLowerCase()), true)))
  emit(
    'update:modelValue',
    targets.value.map((x) => (x.channel_id === id ? { ...x, recipients: list } : x)),
  )
}

/** 勾了的邮件渠道里，收件人空着或有不像邮箱的地址 */
const emailProblems = computed(() =>
  targets.value.flatMap((x) => {
    const c = notifyChoices.value.find((c) => c.id === x.channel_id)
    if (c?.kind !== 'email') return []
    if (!x.recipients.length) return [t('“{name}”是邮件渠道，要填收件人', { name: c.name })]
    const bad = x.recipients.filter((r) => !looksLikeEmail(r))
    return bad.length ? [t('“{name}”的收件人里有不像邮箱的地址：{bad}', { name: c.name, bad: bad.join(t('、')) })] : []
  }),
)
</script>

<template>
  <div class="targets" :class="{ muted }">
    <p v-if="notifyChoicesError" class="error-text small">{{ notifyChoicesError }}</p>
    <template v-else>
      <div v-for="c in shown" :key="c.id" class="target">
        <label class="pick" :class="{ on: !!targetOf(c.id) }">
          <input type="checkbox" :checked="!!targetOf(c.id)" @change="toggle(c)" />
          <span class="name">{{ c.name }}</span>
          <!-- 种类：网页提醒写“内置”；名字和种类一样（例如没改名的“飞书群机器人”）时不重复写 -->
          <span v-if="c.kind === 'inbox' || c.kind_name !== c.name" class="muted small">{{ c.kind === 'inbox' ? t('内置') : c.kind_name }}</span>
          <span v-if="!c.enabled" class="warn small">{{ t('（已停用，不会发）') }}</span>
        </label>
        <span v-if="c.kind === 'inbox'" class="muted small note">{{ t('所有人都能在侧栏的“网页提醒”里看到，有未读数') }}</span>
        <input
          v-if="c.kind === 'email' && targetOf(c.id)"
          class="recipients"
          :value="targetOf(c.id)?.recipients.join(', ')"
          :placeholder="t('收件人，多个用逗号分开')"
          :aria-label="t('{name} 的收件人', { name: c.name })"
          @change="setRecipients(c.id, ($event.target as HTMLInputElement).value)"
        />
      </div>
      <p v-for="p in emailProblems" :key="p" class="error-text small">{{ p }}</p>
      <p v-if="modelValue && !targets.length && !muted" class="warn small">{{ t('一个都没勾，这个任务不会发通知。') }}</p>
      <p class="muted small">{{ t('想发到群机器人、邮件或 Webhook：管理员先在 设定 › 通知 里添加渠道，再回来勾选。') }}</p>
    </template>
  </div>
</template>

<style scoped>
.targets { display: flex; flex-direction: column; gap: 6px; }
.targets.muted { opacity: 0.6; }
.target { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.pick { display: inline-flex; align-items: center; gap: 6px; padding: 3px 10px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); font-size: 13.5px; cursor: pointer; }
.pick input { margin: 0; }
.pick.on { border-color: var(--color-accent); background: var(--color-accent-soft); }
.pick.on .name { color: var(--color-accent); }
.note { font-size: 12.5px; }
.recipients { flex: 1; min-width: 220px; }
.warn { color: var(--color-empty); margin: 0; }
.targets p { margin: 0; }
</style>
