<!--
  侧栏上的“网页提醒”按钮（网页提醒，设计见 docs/design/30-任务通知与网页提醒.md）。
    - 按钮右上角红色数字是未读数（超过 99 显示 99+），像聊天软件一样；
    - 点开是最近的提醒列表：未读的有蓝点、标题加粗；点一条就算已读，并跳到对应页面（任务的这次运行、故障）；
      有的是给所有人的（任务结果、自动调查查完了），有的只有自己看得到（自己在故障、任务运行页里问的答完了、在等自己回答）；
    - 上面可以“只看未读”“全部标为已读”，下面可以开关桌面通知（浏览器只在 HTTPS 或本机地址上允许）。
  定时检查、标已读、跳转都在 shared/inbox.ts，这里只管显示。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import type { InboxMessage } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { brief, desktopAllowed, inbox, loadMore, markAllRead, openMessage, reload, setDesktop } from '../../shared/inbox'
import { envColorOf } from '../../shared/envColor'
import { scopeOfEnv } from '../../shared/scopes'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import { ago } from '../incidents/labels'

/** compact：侧栏收起时只显示图标 */
defineProps<{ compact?: boolean }>()

const open = ref(false)
const onlyUnread = ref(false)
const desktopNote = ref('')
const button = ref<HTMLElement | null>(null)
const panel = ref<HTMLElement | null>(null)
/** 面板贴着按钮右边弹出 */
const position = ref({ top: 12, left: 12 })

const badge = computed(() => (inbox.unread > 99 ? '99+' : String(inbox.unread)))
const shown = computed(() => (onlyUnread.value ? inbox.messages.filter((m) => !m.read) : inbox.messages))

async function toggle() {
  if (open.value) return close()
  open.value = true
  const r = button.value?.getBoundingClientRect()
  if (r) position.value = { top: Math.max(8, Math.min(r.top, window.innerHeight - 520)), left: r.right + 8 }
  document.addEventListener('mousedown', onOutside)
  document.addEventListener('keydown', onKey)
  await nextTick()
  void reload()
}

function close() {
  open.value = false
  document.removeEventListener('mousedown', onOutside)
  document.removeEventListener('keydown', onKey)
}
onBeforeUnmount(close)

function onOutside(e: MouseEvent) {
  const target = e.target as Node
  if (!panel.value?.contains(target) && !button.value?.contains(target)) close()
}
function onKey(e: KeyboardEvent) {
  if (e.key === 'Escape') close()
}

function pick(m: InboxMessage) {
  close()
  openMessage(m)
}

/** 消息属于哪个环境：显示环境名和色点（测试消息没有环境） */
function envOf(m: InboxMessage) {
  if (!m.environment) return null
  const s = scopeOfEnv(m.environment)
  return { name: s?.environment_name || m.environment, color: envColorOf(s?.color) }
}

async function toggleDesktop(on: boolean) {
  desktopNote.value = await setDesktop(on)
}
</script>

<template>
  <button ref="button" class="icon bell" :class="{ compact, active: open }" :title="t('网页提醒')" :aria-label="t('网页提醒')" @click="toggle">
    <Icon name="inbox" :size="compact ? 18 : 17" />
    <span v-if="inbox.unread > 0" class="badge-count">{{ badge }}</span>
  </button>

  <Teleport to="body">
    <div v-if="open" ref="panel" class="inbox-panel" :style="{ top: position.top + 'px', left: position.left + 'px' }" role="dialog" :aria-label="t('网页提醒')">
      <header>
        <strong>{{ t('网页提醒') }}</strong>
        <span v-if="inbox.unread" class="muted small">{{ t('{n} 条未读', { n: inbox.unread }) }}</span>
        <span class="spacer"></span>
        <label class="only-unread small"><input v-model="onlyUnread" type="checkbox" /> {{ t('只看未读') }}</label>
        <button class="plain small" :disabled="!inbox.unread" @click="markAllRead">{{ t('全部已读') }}</button>
      </header>

      <p v-if="inbox.error" class="error-text small pad">{{ inbox.error }}</p>
      <div class="list">
        <button v-for="m in shown" :key="m.id" class="item" :class="[m.level, { unread: !m.read }]" @click="pick(m)">
          <span class="mark" :aria-label="m.read ? t('已读') : t('未读')"></span>
          <span class="body">
            <span class="title">{{ tb(m.title) }}</span>
            <span v-if="m.summary" class="summary">{{ brief(m) }}</span>
            <span class="meta muted">
              <template v-if="envOf(m)"><span class="env-dot" :class="envOf(m)!.color"></span>{{ envOf(m)!.name }} · </template>
              {{ ago(m.created_at) }}
            </span>
          </span>
        </button>
        <p v-if="!inbox.loading && !shown.length" class="empty muted small">
          {{ onlyUnread ? t('没有未读的提醒。') : t('还没有提醒。自动调查查完了，或者你在故障、任务运行页里问的答完了而你不在那一页，都会出现在这里；任务结果和别的故障通知，勾了“网页提醒”的也在这里。') }}
        </p>
        <p v-if="inbox.loading" class="empty muted small">{{ t('加载中…') }}</p>
        <button v-else-if="inbox.hasMore && !onlyUnread" class="plain small more" @click="loadMore">{{ t('加载更早的') }}</button>
      </div>

      <footer>
        <Switch :model-value="inbox.desktop" :disabled="!desktopAllowed()" @update:model-value="toggleDesktop" />
        <span class="small">{{ t('桌面通知') }}</span>
        <span class="muted small note">{{ desktopNote || (desktopAllowed() ? t('页面在后台时也弹系统通知') : t('浏览器只在 HTTPS 或本机地址上允许桌面通知')) }}</span>
      </footer>
    </div>
  </Teleport>
</template>

<style scoped>
.bell { position: relative; }
.bell.active { color: var(--color-accent); background: var(--color-surface-2); }
.badge-count {
  position: absolute; top: -3px; right: -4px; min-width: 16px; height: 16px; padding: 0 4px; border-radius: 999px;
  background: #e5484d; color: #fff; font-size: 10.5px; font-weight: 600; line-height: 16px; text-align: center; pointer-events: none;
}
.inbox-panel {
  position: fixed; z-index: 90; width: min(380px, calc(100vw - 24px)); max-height: min(520px, calc(100vh - 24px)); display: flex; flex-direction: column;
  background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius); box-shadow: var(--shadow);
}
header { display: flex; align-items: center; gap: 8px; padding: 10px 12px; border-bottom: 1px solid var(--color-border); }
.only-unread { display: inline-flex; align-items: center; gap: 4px; color: var(--color-text-muted); cursor: pointer; }
.only-unread input { margin: 0; }
.list { flex: 1; overflow: auto; padding: 4px; }
.item {
  display: flex; align-items: flex-start; gap: 8px; width: 100%; padding: 8px; border: 0; border-radius: var(--radius-sm);
  background: transparent; text-align: left; color: var(--color-text); cursor: pointer;
}
.item:hover { background: var(--color-surface-2); }
.mark { flex: none; width: 8px; height: 8px; margin-top: 6px; border-radius: 50%; background: transparent; }
.item.unread .mark { background: var(--color-accent); }
.item.unread.critical .mark { background: var(--color-error); }
.item.unread.warning .mark { background: var(--color-empty); }
.body { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
/* 按钮默认不换行；标题最多两行，再长用省略号 */
.title {
  font-size: 13.5px; line-height: 1.45; white-space: normal; overflow-wrap: anywhere;
  display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
}
.item.unread .title { font-weight: 600; }
.summary {
  font-size: 12.5px; line-height: 1.5; color: var(--color-text-muted); white-space: pre-line;
  display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
}
.meta { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; }
.empty { padding: 18px 12px; text-align: center; line-height: 1.6; }
.more { display: block; margin: 4px auto 8px; }
.pad { padding: 0 12px; }
footer { display: flex; align-items: center; gap: 8px; padding: 8px 12px; border-top: 1px solid var(--color-border); }
.note { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
</style>
