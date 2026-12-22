<!--
  设定 › 通知（管理员可见；后端 internal/notify，设计 docs/design/22-告警通知渠道.md）。
  这里只管“渠道”（通知方式）：内置的网页提醒，加上管理员添加的邮件、飞书、企业微信、钉钉、Slack、Teams、Google Chat、通用 Webhook。
  配好渠道不代表会发：故障按资源管理里环境卡片的“通知规则”发，任务在每个任务的编辑页里勾（docs/design/30-任务通知与网页提醒.md）。
    - 每个渠道一张卡片：打了码的地址、用在几条规则和几个任务里、上次测试的结果；
    - 开关立即生效（停用后规则和任务里的勾选保留但不发）；删除时连同用到它的规则一起删、从任务里去掉，先确认；
    - 网页提醒是内置的：不能编辑、不能删除，可以停用和测试（测试消息进侧栏的“网页提醒”）；
    - 测试：群机器人直接发；邮件在卡片里填一个收件人再发。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { deleteNotifyChannel, getNotifyKinds, getNotifyOptions, listNotifyChannels, saveNotifyOptions, switchNotifyChannel, testNotifyChannel } from '../../api/endpoints'
import type { NotifyChannel, NotifyKind, NotifyOptionsView, NotifySummary } from '../../api/types'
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
/** 全局选项（现在只有“通知里带 SimpleOps 链接”），对所有渠道生效 */
const options = ref<NotifyOptionsView | null>(null)
const savingOptions = ref(false)
/** 能添加的种类：不含内置的网页提醒 */
const addKinds = computed(() => kinds.value.filter((k) => !k.builtin))
/** 除了内置的网页提醒，还没添加别的渠道 */
const onlyBuiltin = computed(() => channels.value.every((c) => c.builtin))

async function load() {
  error.value = ''
  try {
    const [list, k, o] = await Promise.all([listNotifyChannels(), kinds.value.length ? null : getNotifyKinds(), getNotifyOptions()])
    options.value = o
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
    toast(on ? t('已启用「{name}」', { name: c.name }) : t('已停用「{name}」，规则和任务里的勾选保留，但不发', { name: c.name }))
    load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busyId.value = 0
  }
}

async function switchLink(on: boolean) {
  savingOptions.value = true
  try {
    options.value = await saveNotifyOptions({ include_link: on })
    toast(on ? t('以后的通知带 SimpleOps 链接') : t('以后的通知不带 SimpleOps 链接'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    savingOptions.value = false
  }
}

async function remove(c: NotifyChannel) {
  const rules = c.rule_count ? t('\n有 {n} 条通知规则用到它，会一起删掉。', { n: c.rule_count }) : ''
  const tasks = c.task_count ? t('\n有 {n} 个任务勾了它，会从这些任务里去掉。', { n: c.task_count }) : ''
  if (!window.confirm(t('删除通知渠道「{name}」？', { name: c.name }) + rules + tasks)) return
  busyId.value = c.id
  try {
    const res = await deleteNotifyChannel(c.id)
    const parts = [
      res.rules_deleted ? t('连带删除 {n} 条规则', { n: res.rules_deleted }) : '',
      res.tasks_changed ? t('从 {n} 个任务里去掉', { n: res.tasks_changed }) : '',
    ].filter(Boolean)
    toast(parts.length ? t('已删除，{what}', { what: parts.join(t('，')) }) : t('已删除'))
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
    const sent = c.kind === 'inbox' ? t('测试消息已发出，看看侧栏的“网页提醒”') : t('测试消息已发出，请到群里或邮箱里看看')
    toast(res.ok ? sent : t('发送失败：{error}', { error: res.error }))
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
const kindIcon = (kind: string) => (kind === 'inbox' ? 'inbox' : kind === 'email' ? 'mail' : kind === 'webhook' ? 'code' : 'chat')
/** “用在几条规则、几个任务里” */
function usage(c: NotifyChannel): string {
  if (!c.rule_count && !c.task_count) return t('还没有通知规则或任务用它')
  const parts = [c.rule_count ? t('{n} 条通知规则', { n: c.rule_count }) : '', c.task_count ? t('{n} 个任务', { n: c.task_count }) : ''].filter(Boolean)
  return t('用在 {what}里', { what: parts.join(t('、')) })
}
</script>

<template>
  <section class="notify-section">
    <div class="head">
      <h3>{{ t('通知') }}</h3>
      <HelpTip :text="notifyHelp.section" :label="t('通知说明')" />
      <span class="spacer"></span>
      <button v-if="isAdmin" class="small" :disabled="!addKinds.length" @click="editing = null"><Icon name="plus" :size="14" /> {{ t('添加渠道') }}</button>
    </div>
    <p v-if="!isAdmin" class="muted">{{ t('只有管理员能查看和修改。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>

    <p v-if="isAdmin" class="muted small lead">
      {{ t('这里只配置通知方式，配好了不代表会发：故障的通知在') }}
      <a href="#" @click.prevent="emit('go', { page: 'resources', section: 'scopes' })">{{ t('资源管理 › 环境卡片 › 通知规则') }}</a>
      {{ t('里按事件选渠道；任务的结果在每个任务的编辑页里勾发到哪里。') }}
    </p>

    <div v-if="isAdmin && options" class="card option">
      <div class="text">
        <div class="name">{{ t('通知里带 SimpleOps 链接') }} <HelpTip :text="notifyHelp.includeLink" :label="t('说明')" /></div>
        <div class="muted small">
          <template v-if="!options.include_link">{{ t('现在不带：外网、手机上打不开内网地址，看通知的人按标题里的编号（故障 #12、任务 #3）在 SimpleOps 里找。') }}</template>
          <template v-else-if="options.public_url">{{ t('现在带，链接以 {url} 开头。', { url: options.public_url }) }}</template>
        </div>
        <div v-if="options.include_link && !options.public_url" class="error-text small">{{ t('config.yaml 里没有填 incidents.public_url（网页的访问地址），所以通知里还是没有链接。') }}</div>
      </div>
      <Switch :model-value="options.include_link" :disabled="savingOptions" :label="t('通知里带 SimpleOps 链接')" @update:model-value="switchLink" />
    </div>

    <div v-if="loaded && isAdmin && onlyBuiltin && !error" class="card empty">
      <p>{{ t('除了内置的网页提醒，还没有添加别的渠道。想发到群里或邮箱，点“添加渠道”。') }}</p>
      <p class="muted small">{{ t('支持：{kinds}', { kinds: addKinds.map((k) => k.name).join(t('、')) }) }}</p>
    </div>

    <div v-for="c in channels" :key="c.id" class="card channel" :class="{ off: !c.enabled, broken: c.enabled && c.last_test_error }">
      <Icon :name="kindIcon(c.kind)" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">
          {{ c.name }}
          <span class="badge">{{ c.builtin ? t('内置') : c.kind_name }}</span>
          <span v-if="!c.enabled" class="badge">{{ t('已停用') }}</span>
          <span v-else-if="c.last_test_error" class="badge error">{{ t('上次测试失败') }}</span>
        </div>
        <div class="muted small" :class="{ mono: !c.builtin }">
          <template v-if="c.builtin">{{ t('消息存在 SimpleOps 里，在侧栏的“网页提醒”里看，各自记已读；保留 90 天。停用后，自动调查查完、自己问的答完了也不再提醒') }}</template>
          <template v-else-if="c.kind === 'email'">{{ c.settings.smtp_host }}:{{ c.settings.smtp_port }}<template v-if="c.settings.smtp_from || c.settings.smtp_username"> · {{ c.settings.smtp_from || c.settings.smtp_username }}</template></template>
          <template v-else>{{ c.secret_hint }}</template>
        </div>
        <div class="muted small">
          {{ usage(c) }}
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
      <template v-if="!c.builtin">
        <button class="icon" :title="t('编辑')" @click="editing = c"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('删除')" :disabled="busyId === c.id" @click="remove(c)"><Icon name="trash" :size="15" /></button>
      </template>
    </div>

    <NotifyChannelEditor v-if="editing !== undefined" :channel="editing" :kinds="addKinds" @close="editing = undefined" @saved="onSaved" />
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; }
.head h3 { margin: 0; }
.lead { margin: 8px 0 14px; }
.empty { padding: 14px 16px; }
.empty p { margin: 0 0 4px; }
.option { display: flex; align-items: center; gap: 10px; margin-bottom: 14px; padding: 10px 12px 10px 14px; }
.option .text .small { overflow-wrap: anywhere; }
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
