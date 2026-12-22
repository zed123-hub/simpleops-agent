<!--
  新提醒到了，页面右下角弹出的小卡片（像聊天软件的新消息提示）：标题 + 两行正文，点了直接打开，几秒后自己消失。
  同时到了好几条时写“还有 N 条”，点铃铛看全部。状态在 shared/inbox.ts。
-->
<script setup lang="ts">
import { t, tb } from '../../shared/i18n'
import { brief, closePopup, inbox, openMessage } from '../../shared/inbox'
import Icon from '../../shared/ui/Icon.vue'
</script>

<template>
  <Transition name="pop">
    <div v-if="inbox.popup" class="inbox-popup" :class="inbox.popup.level" role="status">
      <button class="open" @click="openMessage(inbox.popup)">
        <Icon name="inbox" :size="16" />
        <span class="text">
          <span class="title">{{ tb(inbox.popup.title) }}</span>
          <span v-if="inbox.popup.summary" class="summary">{{ brief(inbox.popup) }}</span>
          <span v-if="inbox.popupMore" class="more muted">{{ t('还有 {n} 条新提醒，点侧栏的“网页提醒”查看', { n: inbox.popupMore }) }}</span>
        </span>
      </button>
      <button class="icon close" :title="t('关闭')" @click="closePopup"><Icon name="x" :size="14" /></button>
    </div>
  </Transition>
</template>

<style scoped>
.inbox-popup {
  position: fixed; right: 20px; bottom: 20px; z-index: 110; width: min(360px, calc(100vw - 40px)); display: flex; align-items: flex-start;
  background: var(--color-surface); border: 1px solid var(--color-border); border-left: 3px solid var(--color-accent);
  border-radius: var(--radius); box-shadow: var(--shadow);
}
.inbox-popup.critical { border-left-color: var(--color-error); }
.inbox-popup.warning { border-left-color: var(--color-empty); }
.inbox-popup.resolved { border-left-color: var(--color-ok); }
.open { flex: 1; display: flex; align-items: flex-start; gap: 8px; padding: 10px 4px 10px 12px; border: 0; background: transparent; text-align: left; color: var(--color-text); cursor: pointer; min-width: 0; }
.open > :first-child { margin-top: 2px; color: var(--color-accent); flex: none; }
.text { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
/* 按钮默认不换行；标题最多两行，再长用省略号 */
.title {
  font-size: 13.5px; font-weight: 600; line-height: 1.45; white-space: normal; overflow-wrap: anywhere;
  display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
}
.summary { font-size: 12.5px; color: var(--color-text-muted); line-height: 1.5; display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; white-space: pre-line; }
.more { font-size: 12px; white-space: normal; }
.close { margin: 6px 6px 0 0; }
.pop-enter-active, .pop-leave-active { transition: opacity 0.2s, transform 0.2s; }
.pop-enter-from, .pop-leave-to { opacity: 0; transform: translateY(8px); }
</style>
