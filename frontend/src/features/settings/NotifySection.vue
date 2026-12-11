<!--
  设定 › 通知（管理员可见；后端 internal/notify，设计 docs/design/22-告警通知渠道.md）。
  这里只管“渠道”（通知发到哪里）：邮件、飞书、企业微信、钉钉、Slack、Teams、Google Chat、通用 Webhook。
  每个环境什么事件发到哪个渠道，在资源管理的环境卡片里设置（通知规则），这一页不分环境。
    - 每个渠道一张卡片：打了码的地址、用在几条规则里、上次测试的结果；
    - 开关立即生效（停用后规则保留但不发）；删除时连同用到它的规则一起删，先确认；
    - 测试：群机器人直接发；邮件在卡片里填一个收件人再发。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { deleteNotifyChannel, getNotifyKinds, listNotifyChannels, switchNotifyChannel, testNotifyChannel } from '../../api/endpoints'
import type { NotifyChannel, NotifyKind, NotifySummary } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import type { CheckTarget } from '../../shared/readiness'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import { notifyHelp } from './help'
import NotifyChannelEditor from './NotifyChannelEditor.vue'

const emit = defineEmits<{ go: [target: CheckTarget] }>()

const channels = ref<NotifyChannel[]>([])
const summary = ref<NotifySummary | null>(null)
const kinds = ref<NotifyKind[]>([])
const loaded = ref(false)
const error = ref('')
const busyId = ref(0)
/** 正在编辑的渠道；null 是新建，undefined 是没打开 */
const editing = ref<NotifyChannel | null | undefined>(undefined)
/** 邮件渠道测试：填收件人的那张卡片 */
const mailTest = ref<{ id: number; to: string } | null>(null)

async function load() {
  error.value = ''
  try {
    const [list, k] = await Promise.all([listNotifyChannels(), kinds.value.length ? null : getNotifyKinds()])
    channels.value = list.channels
    summary.value = list.summary
    if (k) kinds.value = k.kinds
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loaded.value = true
  }
}
onMounted(() => isAdmin.value && load())

async function toggle(c: NotifyChannel, on: boolean) {
  busyId.value = c.id
  try {
    Object.assign(c, await switchNotifyChannel(c.id, on))
    toast(on ? t('已启用「{name}」', { name: c.name }) : t('已停用「{name}」，规则保留但不发', { name: c.name }))
    load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busyId.value = 0
  }
}

async function remove(c: NotifyChannel) {
  const rules = c.rule_count ? t('\n有 {n} 条通知规则用到它，会一起删掉。', { n: c.rule_count }) : ''
  if (!window.confirm(t('删除通知渠道「{name}」？', { name: c.name }) + rules)) return
  busyId.value = c.id
  try {
    const res = await deleteNotifyChannel(c.id)
    toast(res.rules_deleted ? t('已删除，连带删除 {n} 条规则', { n: res.rules_deleted }) : t('已删除'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busyId.value = 0
  }
}

async function test(c: NotifyChannel) {
  if (c.kind === 'email' && mailTest.value?.id !== c.id) {
    mailTest.value = { id: c.id, to: '' }
    return
  }
  const to = c.kind === 'email' ? [mailTest.value?.to.trim() ?? ''] : undefined
  busyId.value = c.id
  try {
    const res = await testNotifyChannel({ id: c.id, to })
    toast(res.ok ? t('测试消息已发出，请到群里或邮箱里看看') : t('发送失败：{error}', { error: res.error }))
    if (res.ok) mailTest.value = null
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busyId.value = 0
  }
}

function onSaved() {
  editing.value = undefined
  load()
}

const time = (iso: string | null) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')
const kindIcon = (kind: string) => (kind === 'email' ? 'mail' : kind === 'webhook' ? 'code' : 'chat')
</script>

<template>
  <section class="notify-section">
    <div class="head">
      <h3>{{ t('通知') }}</h3>
      <HelpTip :text="notifyHelp.section" :label="t('通知说明')" />
      <span class="spacer"></span>
      <button v-if="isAdmin" class="small" :disabled="!kinds.length" @click="editing = null"><Icon name="plus" :size="14" /> {{ t('添加渠道') }}</button>
    </div>
    <p v-if="!isAdmin" class="muted">{{ t('只有管理员能查看和修改。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>

    <p v-if="isAdmin" class="muted small lead">
      {{ t('这里添加通知发到哪里；每个环境什么事件发到哪个渠道，在') }}
      <a href="#" @click.prevent="emit('go', { page: 'resources', section: 'scopes' })">{{ t('资源管理 › 环境卡片 › 通知规则') }}</a>
      {{ t('里设置。') }}
    </p>

    <div v-if="loaded && isAdmin && !channels.length && !error" class="card empty">
      <p>{{ t('还没有通知渠道。故障调查完的结论只能在“故障”页里看。') }}</p>
      <p class="muted small">{{ t('支持：{kinds}', { kinds: kinds.map((k) => k.name).join(t('、')) }) }}</p>
    </div>

    <div v-for="c in channels" :key="c.id" class="card channel" :class="{ off: !c.enabled, broken: c.enabled && c.last_test_error }">
      <Icon :name="kindIcon(c.kind)" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">
          {{ c.name }}
          <span class="badge">{{ c.kind_name }}</span>
          <span v-if="!c.enabled" class="badge">{{ t('已停用') }}</span>
          <span v-else-if="c.last_test_error" class="badge error">{{ t('上次测试失败') }}</span>
        </div>
        <div class="muted small mono">
          <template v-if="c.kind === 'email'">{{ c.settings.smtp_host }}:{{ c.settings.smtp_port }}<template v-if="c.settings.smtp_from || c.settings.smtp_username"> · {{ c.settings.smtp_from || c.settings.smtp_username }}</template></template>
          <template v-else>{{ c.secret_hint }}</template>
        </div>
        <div class="muted small">
          {{ c.rule_count ? t('用在 {n} 条通知规则里', { n: c.rule_count }) : t('还没有通知规则用它') }}
          <template v-if="c.last_test_at"> · {{ t('上次测试 {time}', { time: time(c.last_test_at) }) }}<template v-if="!c.last_test_error">{{ t('：成功') }}</template></template>
        </div>
        <div v-if="c.last_test_error" class="error-text small">{{ c.last_test_error }}</div>
        <form v-if="mailTest?.id === c.id" class="mail-test" @submit.prevent="test(c)">
          <input v-model="mailTest.to" type="email" spellcheck="false" :placeholder="t('测试收件人，例如 you@example.com')" @keydown.esc.stop="mailTest = null" />
          <button type="submit" class="small primary" :disabled="busyId === c.id || !mailTest.to.trim()">{{ busyId === c.id ? t('发送中…') : t('发送') }}</button>
          <button type="button" class="small" @click="mailTest = null">{{ t('取消') }}</button>
        </form>
      </div>
      <Switch :model-value="c.enabled" :disabled="busyId === c.id" :label="t('启用')" :title="notifyHelp.enabled" @update:model-value="(on: boolean) => toggle(c, on)" />
      <button class="small" :disabled="busyId === c.id || !c.enabled" :title="notifyHelp.test" @click="test(c)">{{ busyId === c.id && c.kind !== 'email' ? t('发送中…') : t('测试') }}</button>
      <button class="icon" :title="t('编辑')" @click="editing = c"><Icon name="edit" :size="15" /></button>
      <button class="icon danger" :title="t('删除')" :disabled="busyId === c.id" @click="remove(c)"><Icon name="trash" :size="15" /></button>
    </div>

    <NotifyChannelEditor v-if="editing !== undefined" :channel="editing" :kinds="kinds" @close="editing = undefined" @saved="onSaved" />
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; }
.head h3 { margin: 0; }
.lead { margin: 8px 0 14px; }
.empty { padding: 14px 16px; }
.empty p { margin: 0 0 4px; }
.channel { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; padding: 10px 12px 10px 14px; }
.channel.off { opacity: 0.7; }
.channel.broken { border-color: var(--color-error); }
.lead-icon { color: var(--color-text-muted); flex: none; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.text .small { overflow: hidden; text-overflow: ellipsis; }
.text .mono { font-family: var(--font-mono, monospace); font-size: 12px; white-space: nowrap; }
.text .error-text { overflow-wrap: anywhere; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.mail-test { display: flex; gap: 6px; margin-top: 6px; flex-wrap: wrap; }
.mail-test input { flex: 1 1 220px; padding: 3px 8px; font-size: 12.5px; }
</style>
