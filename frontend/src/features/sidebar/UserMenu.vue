<!--
  左下角的头像菜单：点头像弹出小窗。
    顶部：名字、用户名、角色（根账号有标记）
    设定：打开原来的设定页面
    用量：设定 › 用量（各模型的 token）
    用户管理：只有根账号能看到
    修改密码、外观（浅色 / 深色 / 黑色 / 跟随系统）、语言（中文 / English，换了会刷新页面）、退出登录
    使用手册：SimpleOps 官方文档。配了 GitHub 地址时在系统浏览器打开，没配时在右侧看安装包里的副本；
      官方文档没启用时不显示。
  compact=true 时（侧栏收起）只显示一个头像，小窗从头像右边弹出。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { getProductDocsInfo } from '../../api/endpoints'
import type { ProductDocsInfo } from '../../api/types'
import { openExternal, openPage } from '../../shared/browser'
import { LOCALES, locale, setLocale, t } from '../../shared/i18n'
import { displayName, isAdmin, isRoot, meState, roleLabels } from '../../shared/me'
import { openOnboarding } from '../../shared/onboarding'
import { setTheme, themeChoice, type ThemeChoice } from '../../shared/theme'
import Icon from '../../shared/ui/Icon.vue'
import type { SettingsSection } from '../settings/SettingsView.vue'

const props = defineProps<{ compact?: boolean; /** 在知识库平台的网页里：不显示上手引导、使用手册 */ knowledge?: boolean }>()
const emit = defineEmits<{
  openSettings: [section: SettingsSection | null]
  changePassword: []
  logout: []
}>()

const open = ref(false)
const root = ref<HTMLElement | null>(null)

const me = computed(() => meState.me)
const name = computed(() => displayName(me.value) || t('未登录'))
/** 角色名按界面语言显示（后端给的 role_label 是中文） */
const roleLabel = computed(() => (me.value ? roleLabels[me.value.role] ?? me.value.role_label : ''))
/** 头像上显示的字：名字的第一个字（英文转大写） */
const initial = computed(() => [...name.value][0]?.toUpperCase() ?? '?')
/** 本机开发模式、安装令牌不是真正的账号：没有密码可改 */
const realAccount = computed(() => !!me.value && !me.value.dev && !me.value.install)
/** 除了本机开发模式（根本不用登录），都能退出登录 */
const canLogout = computed(() => !!me.value && !me.value.dev)

const themes: { id: ThemeChoice; label: string }[] = [
  { id: 'light', label: t('浅色') },
  { id: 'dark', label: t('深色') },
  { id: 'black', label: t('黑色') },
  { id: 'system', label: t('跟随系统') },
]

/** 官方文档是否可用、网上的地址：第一次打开菜单时问一次后端 */
const manual = ref<ProductDocsInfo | null>(null)
watch(open, async (isOpen) => {
  if (!isOpen || manual.value || props.knowledge) return
  manual.value = await getProductDocsInfo().catch(() => ({ available: false }))
})
const manualTitle = computed(() => {
  const m = manual.value
  if (!m?.available) return ''
  const version = m.version ? t('（{version}）', { version: m.version }) : ''
  return m.web_url ? t('SimpleOps 官方文档{version}，在系统浏览器打开', { version }) : t('SimpleOps 官方文档{version}，在右侧查看安装包里的副本', { version })
})
function openManual() {
  const url = manual.value?.web_url
  if (url) openExternal(url)
  else openPage({ kind: 'manual', page: 'index' })
}

function pick(action: () => void) {
  open.value = false
  action()
}

function onDocumentDown(event: MouseEvent) {
  if (open.value && root.value && !root.value.contains(event.target as Node)) open.value = false
}
function onKey(event: KeyboardEvent) {
  if (event.key === 'Escape') open.value = false
}
onMounted(() => {
  document.addEventListener('mousedown', onDocumentDown)
  window.addEventListener('keydown', onKey)
})
onBeforeUnmount(() => {
  document.removeEventListener('mousedown', onDocumentDown)
  window.removeEventListener('keydown', onKey)
})
</script>

<template>
  <div ref="root" class="user-menu" :class="{ compact: props.compact }">
    <button
      class="trigger"
      :class="{ open }"
      :title="props.compact ? t('{name}（{v}）', { name, v: roleLabel }) : t('账号、设定、用量')"
      aria-haspopup="menu"
      :aria-expanded="open"
      @click="open = !open"
    >
      <span class="avatar">{{ initial }}</span>
      <span v-if="!props.compact" class="who">
        <span class="name">{{ name }}</span>
        <span class="role">{{ roleLabel }}<template v-if="me?.root">&nbsp;{{ t('· 根账号') }}</template></span>
      </span>
      <Icon v-if="!props.compact" name="chevron-down" :size="14" class="caret" />
    </button>

    <div v-if="open" class="popover" role="menu">
      <div class="head">
        <span class="avatar big">{{ initial }}</span>
        <div class="head-text">
          <strong>{{ name }}</strong>
          <span class="muted small">
            <template v-if="me?.display_name">{{ me.name }} · </template>{{ roleLabel }}
            <span v-if="me?.root" class="badge running">{{ t('根账号') }}</span>
            <span v-if="me?.dev" class="badge empty">{{ t('本机开发，不用登录') }}</span>
          </span>
        </div>
      </div>

      <div class="group">
        <button class="item" role="menuitem" @click="pick(() => emit('openSettings', null))"><Icon name="settings" :size="15" /> {{ t('设定') }}</button>
        <button class="item" role="menuitem" @click="pick(() => emit('openSettings', 'usage'))"><Icon name="chart" :size="15" /> {{ t('用量') }}</button>
        <button v-if="isAdmin && !props.knowledge" class="item" role="menuitem" @click="pick(() => openOnboarding({ restart: true }))"><Icon name="check" :size="15" /> {{ t('上手引导') }}</button>
        <button v-if="isRoot" class="item" role="menuitem" @click="pick(() => emit('openSettings', 'users'))"><Icon name="users" :size="15" /> {{ t('用户管理') }}</button>
        <button v-if="realAccount" class="item" role="menuitem" @click="pick(() => emit('changePassword'))"><Icon name="lock" :size="15" /> {{ t('修改密码') }}</button>
        <button v-if="manual?.available" class="item" role="menuitem" :title="manualTitle" @click="pick(openManual)">
          <Icon name="book" :size="15" /> {{ t('使用手册') }} <Icon v-if="manual.web_url" name="external" :size="12" class="trail" />
        </button>
      </div>

      <div class="group theme">
        <span class="muted small">{{ t('外观') }}</span>
        <div class="segmented">
          <button v-for="th in themes" :key="th.id" :class="{ active: themeChoice === th.id }" @click="setTheme(th.id)">{{ th.label }}</button>
        </div>
      </div>

      <div class="group theme language" :title="t('换语言会刷新一下页面')">
        <span class="muted small">{{ t('语言') }}</span>
        <div class="segmented">
          <button v-for="l in LOCALES" :key="l.id" :class="{ active: locale === l.id }" :lang="l.id" @click="setLocale(l.id)">{{ l.label }}</button>
        </div>
      </div>

      <div v-if="canLogout" class="group">
        <button class="item" role="menuitem" @click="pick(() => emit('logout'))"><Icon name="logout" :size="15" /> {{ t('退出登录') }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.user-menu { position: relative; }
.trigger { width: 100%; justify-content: flex-start; gap: 9px; border-color: transparent; padding: 6px 8px; text-align: left; }
.trigger.open { background: var(--color-surface-2); }
.compact .trigger { width: auto; padding: 4px; border-radius: 50%; }
.avatar { flex: none; display: inline-flex; align-items: center; justify-content: center; width: 28px; height: 28px; border-radius: 50%; background: var(--color-accent); color: var(--color-on-accent); font-size: 13px; font-weight: 600; }
.avatar.big { width: 36px; height: 36px; font-size: 15px; }
.who { flex: 1; min-width: 0; display: flex; flex-direction: column; line-height: 1.3; }
.name { font-weight: 500; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.role { font-size: 11.5px; color: var(--color-text-muted); }
.caret { color: var(--color-text-muted); transform: rotate(180deg); }

.popover {
  position: absolute; left: 0; right: 0; bottom: calc(100% + 6px); z-index: 40; min-width: 240px;
  background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius); box-shadow: var(--shadow);
  padding: 6px; display: flex; flex-direction: column;
}
.compact .popover { left: calc(100% + 10px); right: auto; bottom: 0; width: 260px; }
.head { display: flex; align-items: center; gap: 10px; padding: 8px 8px 10px; }
.head-text { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.head-text strong { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.head-text .badge { margin-left: 4px; }
.group { display: flex; flex-direction: column; gap: 1px; padding: 4px 0; border-top: 1px solid var(--color-border); }
.item { justify-content: flex-start; gap: 9px; border-color: transparent; padding: 7px 8px; color: var(--color-text); }
.item :deep(.icon) { color: var(--color-text-muted); }
.item .trail { margin-left: auto; }
.theme { flex-direction: row; align-items: center; justify-content: space-between; gap: 8px; padding: 8px 8px; }
.theme > span { white-space: nowrap; }
.language { border-top: none; padding-top: 0; }
.segmented { display: inline-flex; padding: 2px; gap: 2px; background: var(--color-surface-2); border-radius: var(--radius-sm); }
.segmented button { border-color: transparent; padding: 3px 7px; font-size: 12px; }
.segmented button.active { background: var(--color-surface); box-shadow: var(--shadow); font-weight: 500; }
</style>
