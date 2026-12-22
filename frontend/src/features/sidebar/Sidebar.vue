<!--
  左侧栏：
    品牌 / 提醒（铃铛，网页提醒的未读数，见 features/inbox）/ 收起按钮
    环境选择（ScopePicker.vue：一套 Agent 只管一个项目，上面小标题写项目名、下拉只选环境；管理员在最下面有“管理环境…”，跳到资源管理页的“项目和环境”）
    页面切换：新对话 / 故障 / 任务 / 开发 / 知识库 / 我的记忆 / 资源管理
      “我的记忆”（features/memory）：Agent 记住的关于自己的偏好、纠正和情况，只有自己看得到；程序关了个人记忆时不显示。
      “新对话”（代替原来单独的“新会话”按钮和“对话”）点了就开一个新对话；
      回到以前的对话点下面会话树里的那一条。正在看一个空的新对话时它是选中状态。
      “知识库”是 Agent 里的一页（features/kbconnect）：当前环境查自家知识库平台的哪个库、“打开知识库平台”、本环境登记的别家知识库。
    会话树（文件夹 + 会话）
    底部：头像（点开小窗：设定、用量、用户管理、修改密码、外观、退出登录，见 UserMenu.vue）
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { devAssistantOn, isAdmin, userMemoryOn } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import ConversationTree from '../conversations/ConversationTree.vue'
import InboxBell from '../inbox/InboxBell.vue'
import type { ConversationStore } from '../conversations/useConversations'
import type { SettingsSection } from '../settings/SettingsView.vue'
import ScopePicker from './ScopePicker.vue'
import UserMenu from './UserMenu.vue'
import { isBlankConversation } from '../conversations/useConversations'
import logoUrl from '../../assets/brand/logo.png'

export type Tab = 'chat' | 'incidents' | 'tasks' | 'devworks' | 'knowledge' | 'memory' | 'resources' | 'settings'

const props = defineProps<{
  store: ConversationStore
  scopes: Scope[]
  scopeKey: string
  tab: Tab
  collapsed: boolean
}>()
const emit = defineEmits<{
  'update:scopeKey': [value: string]
  'update:tab': [value: Tab]
  'update:collapsed': [value: boolean]
  newChat: []
  select: [id: number]
  openSettings: [section: SettingsSection | null]
  changePassword: []
  logout: []
  manageScopes: []
}>()

const tree = ref<InstanceType<typeof ConversationTree> | null>(null)
const allTabs: { id: Tab; label: string; icon: string; adminOnly?: boolean; beta?: boolean }[] = [
  { id: 'chat', label: t('新对话'), icon: 'chat' }, // 点它开新对话，不是切到上一个对话
  { id: 'incidents', label: t('故障'), icon: 'alert' },
  { id: 'tasks', label: t('任务'), icon: 'clock' },
  { id: 'devworks', label: t('开发'), icon: 'code', beta: true }, // 运维开发助手（Beta，配置里可以关）：开发单（docs/design/27）
  { id: 'knowledge', label: t('知识库'), icon: 'book' }, // 当前环境查哪个库、打开知识库平台（没接也显示，页面上说明）
  { id: 'memory', label: t('我的记忆'), icon: 'memory' }, // 个人记忆（docs/design/32）：每个人只看得到自己的
  { id: 'resources', label: t('资源管理'), icon: 'server', adminOnly: true }, // 资源登记和凭据只有管理员能看能改
]
const tabs = computed(() =>
  allTabs.filter(
    (t) => (!t.adminOnly || isAdmin.value) && (t.id !== 'devworks' || devAssistantOn.value) && (t.id !== 'memory' || userMemoryOn.value),
  ),
)
/** 一套 Agent 只管一个项目：小标题写项目名（以前的版本留下几个项目时不写，下拉菜单里按项目分组） */
const projectName = computed(() => {
  const names = new Set(props.scopes.map((s) => s.project_id))
  return names.size === 1 ? props.scopes[0].project_name : ''
})

/** 页面切换按钮：“新对话”开新对话，其他切页面 */
function go(t: Tab) {
  if (t === 'chat') emit('newChat')
  else emit('update:tab', t)
}
/** 按钮是否选中：“新对话”只在正看着一个空的新对话时选中，看以前的对话时选中的是会话树里那一条 */
function isActive(t: Tab): boolean {
  if (t !== 'chat') return props.tab === t
  const conv = props.store.conversations.value.find((c) => c.id === props.store.activeId.value)
  return props.tab === 'chat' && (!conv || isBlankConversation(conv))
}

function select(id: number) {
  emit('select', id)
  emit('update:tab', 'chat')
}
</script>

<template>
  <!-- 收起时只显示一列图标 -->
  <aside v-if="collapsed" class="rail">
    <button class="icon" :title="t('展开侧栏')" @click="emit('update:collapsed', false)"><Icon name="sidebar" :size="18" /></button>
    <InboxBell compact />
    <button
      v-for="tb in tabs"
      :key="tb.id"
      class="icon"
      :class="{ active: isActive(tb.id) }"
      :title="tb.label"
      @click="go(tb.id)"
    >
      <Icon :name="tb.icon" :size="18" />
    </button>
    <span class="spacer"></span>
    <UserMenu
      compact
      @open-settings="(s) => emit('openSettings', s)"
      @change-password="emit('changePassword')"
      @logout="emit('logout')"
    />
  </aside>

  <aside v-else class="sidebar">
    <div class="brand">
      <img class="logo" :src="logoUrl" alt="" />
      <strong>SimpleOps</strong>
      <span class="spacer"></span>
      <InboxBell />
      <button class="icon" :title="t('收起侧栏')" @click="emit('update:collapsed', true)"><Icon name="sidebar" :size="17" /></button>
    </div>

    <div class="scope">
      <span class="muted small scope-label" :title="projectName">{{ projectName ? t('{project} · 环境', { project: projectName }) : t('项目 / 环境') }}</span>
      <ScopePicker
        :scopes="scopes"
        :model-value="scopeKey"
        :can-manage="isAdmin"
        @update:model-value="(v) => emit('update:scopeKey', v)"
        @manage="emit('manageScopes')"
      />
    </div>

    <nav>
      <button v-for="tb in tabs" :key="tb.id" class="nav-item" :class="{ active: isActive(tb.id) }" @click="go(tb.id)">
        <Icon :name="tb.icon" /> {{ tb.label }}<span v-if="tb.beta" class="badge beta">Beta</span>
      </button>
    </nav>

    <div class="section-head">
      <span>{{ t('会话') }}</span>
      <span class="spacer"></span>
      <button class="icon" :title="t('新建文件夹')" @click="tree?.newFolder()"><Icon name="folder-plus" :size="15" /></button>
    </div>
    <div class="tree-scroll">
      <ConversationTree ref="tree" :store="props.store" @select="select" />
    </div>

    <footer>
      <UserMenu
        @open-settings="(s) => emit('openSettings', s)"
        @change-password="emit('changePassword')"
        @logout="emit('logout')"
      />
    </footer>
  </aside>
</template>

<style scoped>
.sidebar { width: var(--sidebar-width); flex-shrink: 0; display: flex; flex-direction: column; gap: 10px; padding: 12px 10px 10px; background: var(--color-sidebar); border-right: 1px solid var(--color-border); min-height: 0; }
.rail { width: 52px; flex-shrink: 0; display: flex; flex-direction: column; align-items: center; gap: 6px; padding: 12px 0; background: var(--color-sidebar); border-right: 1px solid var(--color-border); }
.rail .active { color: var(--color-accent); background: var(--color-surface-2); }
.brand { display: flex; align-items: center; gap: 8px; padding: 2px 4px 4px; font-size: 15px; }
/* 徽标（饭团）图片自带透明底，不再套强调色方块 */
.logo { width: 28px; height: 28px; flex: none; }
.scope { display: flex; flex-direction: column; gap: 4px; padding: 0 2px; }
.scope-label { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
nav { display: flex; flex-direction: column; gap: 1px; }
.nav-item { justify-content: flex-start; border-color: transparent; padding: 7px 10px; color: var(--color-text); }
.nav-item.active { background: var(--color-surface-2); font-weight: 500; }
.nav-item.active :deep(.icon) { color: var(--color-accent); }
.nav-item .beta { margin-left: 6px; font-size: 10px; font-weight: 400; }
.section-head { display: flex; align-items: center; padding: 6px 6px 0 8px; font-size: 12px; color: var(--color-text-muted); }
.tree-scroll { flex: 1; overflow: auto; min-height: 0; margin: 0 -4px; padding: 0 4px; }
footer { padding-top: 6px; border-top: 1px solid var(--color-border); }
</style>
