<!--
  页面总布局：
  ┌──────────┬──────────────────────────────────────┬──────────────────┐
  │ 左侧栏    │ 当前页面：对话 / 故障 / 任务 / 资源管理   │ 右侧内置浏览器     │
  │ 会话树    │ （设定从左下角头像菜单进入）             │（点来源链接时出现）│
  │ 头像菜单  │                                      │                  │
  └──────────┴──────────────────────────────────────┴──────────────────┘
  全局：右键菜单、轻提示、新提醒的小卡片（网页提醒，features/inbox；侧栏上的“网页提醒”按钮看全部）。
  地址栏：#/incidents/12 直接打开“故障”页面的 12 号故障（通知邮件里的链接）；
          #/tasks/3/runs/8 直接打开 3 号任务的第 8 次运行（任务结果通知里的链接）；
          #/devworks/2/stages/4 直接打开 2 号开发单的 4 号阶段（运维开发助手）。

  登录（设计见 docs/design/12 4.2 节）：启动时读 /me——
    401（没登录或过期）       → 登录页
    还在用初始密码             → 先改密码的页面（改完才能用别的功能，后端也这样限制）
    正常                       → 进入主界面；页面按角色隐藏没有权限的按钮（后端也会检查）
  用着用着收到 401（登录过期、被根账号停用或重置密码）时自动回到登录页。
  服务器没配安装令牌（本机开发）时 /me 直接返回“本机开发”，不用登录。

  知识库是单独的平台（SimpleOps Knowledge）：Agent 里没有知识库页面，侧栏“知识库”在新标签页打开平台网页。

  首次使用引导（docs/design/16）：进主界面后读 /me/onboarding——
    管理员 + 新装 + 必需项没配齐 + 没走完也没点“以后再说” → 自动打开引导（整页，OnboardingWizard）；
    第 3 步在对话页真问，顶部是引导条（GuideBar）；普通账号第一次登录只出一张小卡片（FirstVisitCard）。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { listResources, listScopes, logout } from './api/endpoints'
import { ApiError, AUTH_EXPIRED_EVENT, clearToken, PASSWORD_CHANGE_EVENT } from './api/http'
import type { Me, Scope } from './api/types'
import ChangePasswordDialog from './features/auth/ChangePasswordDialog.vue'
import ForcePasswordView from './features/auth/ForcePasswordView.vue'
import LoginView from './features/auth/LoginView.vue'
import { loadSetupInfo, type SetupInfo } from './features/setup/setup'
import BrowserPanel from './features/browser/BrowserPanel.vue'
import ChatView from './features/chat/ChatView.vue'
import { memoryNav } from './features/memory/memory'
import { displayTitle, isBlankConversation, useConversations } from './features/conversations/useConversations'
import FirstVisitCard from './features/onboarding/FirstVisitCard.vue'
import GuideBar from './features/onboarding/GuideBar.vue'
import type { ResourceFocus, ResourceSection } from './features/resources/sections'
import type { SettingsSection } from './features/settings/SettingsView.vue'
import Sidebar, { type Tab } from './features/sidebar/Sidebar.vue'
import { rememberBeforeReload, t } from './shared/i18n'
import { lazyPage } from './shared/lazyPage'
import { currentScope, knownScopes, scopeNav } from './shared/scopes'
import { reloadKnowledgeLink } from './shared/knowledgeLink'
import { devAssistantOn, isAdmin, meState, reloadMe, userMemoryOn } from './shared/me'
import { modelState, reloadModels } from './shared/models'
import {
  guideBarVisible,
  loadOnboarding,
  onboarding,
  openOnboarding,
  saveOnboarding,
  shouldAutoOpen,
  shouldShowFirstVisit,
  startQuestion,
} from './shared/onboarding'
import type { CheckTarget } from './shared/readiness'
import ReadinessBanner from './shared/ui/ReadinessBanner.vue'
import DefaultPasswordBanner from './shared/ui/DefaultPasswordBanner.vue'
import { toast } from './shared/toast'
import { setOpenHandler, startInbox, stopInbox } from './shared/inbox'
import InboxPopup from './features/inbox/InboxPopup.vue'
import type { InboxMessage } from './api/types'
import ContextMenu from './shared/ui/ContextMenu.vue'
import Toast from './shared/ui/Toast.vue'

// 点到时才下载的页面（见 shared/lazyPage.ts）
const SetupDatabaseView = lazyPage(() => import('./features/setup/SetupDatabaseView.vue'))
const DevWorksView = lazyPage(() => import('./features/devworks/DevWorksView.vue'))
const MemoryPage = lazyPage(() => import('./features/memory/MemoryPage.vue'))
const IncidentsView = lazyPage(() => import('./features/incidents/IncidentsView.vue'))
const OnboardingWizard = lazyPage(() => import('./features/onboarding/OnboardingWizard.vue'))
const TasksView = lazyPage(() => import('./features/tasks/TasksView.vue'))
const KnowledgePage = lazyPage(() => import('./features/kbconnect/KnowledgePage.vue'))
const ResourcePanel = lazyPage(() => import('./features/resources/ResourcePanel.vue'))
const SettingsView = lazyPage(() => import('./features/settings/SettingsView.vue'))

const SCOPE_KEY = 'simpleops-agent-scope'
const COLLAPSED_KEY = 'simpleops-agent-sidebar-collapsed'

/** 现在显示哪一层：连接中 / 登录页 / 先改密码 / 连不上服务器 / 主界面 */
type Phase = 'checking' | 'setup' | 'login' | 'password' | 'offline' | 'ready'
const phase = ref<Phase>('checking')
const loginNotice = ref('')
/** 还没接数据库时：程序名、要建的库名等（见 SetupDatabaseView） */
const setupInfo = ref<SetupInfo | null>(null)
const showChangePassword = ref(false)

/** 地址栏对应的页面：#/incidents… 是故障，#/tasks… 是任务，#/devworks… 是开发，#/memory 是我的记忆 */
function tabFromHash(): Tab | null {
  if (window.location.hash.startsWith('#/incidents')) return 'incidents'
  if (window.location.hash.startsWith('#/tasks')) return 'tasks'
  if (window.location.hash.startsWith('#/devworks')) return 'devworks'
  if (window.location.hash.startsWith('#/memory')) return 'memory'
  return null
}
const hashTabs: Tab[] = ['incidents', 'tasks', 'devworks', 'memory']

const tab = ref<Tab>(tabFromHash() ?? 'chat')
/** 打开设定前所在的页面（设定里点“返回”回到这里） */
const lastTab = ref<Tab>(tab.value === 'settings' ? 'chat' : tab.value)
const scopes = ref<Scope[]>([])
const scopeKey = ref(localStorage.getItem(SCOPE_KEY) ?? '') // "项目/环境"
const collapsed = ref(localStorage.getItem(COLLAPSED_KEY) === '1')
const settingsSection = ref<SettingsSection>('onboarding')
const loadError = ref('')

// 换界面语言要刷新页面：刷新前记下所在页面、设定分区和当前对话，刷新后回到原处（只用一次）
const RESTORE_KEY = 'simpleops-agent-restore'
type RestoreState = { tab: Tab; lastTab: Tab; settingsSection: SettingsSection; conversationId: number | null }
const restore = takeRestoreState()
if (restore) {
  tab.value = restore.tab
  lastTab.value = restore.lastTab
  settingsSection.value = restore.settingsSection
}
function takeRestoreState(): RestoreState | null {
  const raw = sessionStorage.getItem(RESTORE_KEY)
  if (!raw) return null
  sessionStorage.removeItem(RESTORE_KEY)
  try {
    return JSON.parse(raw) as RestoreState
  } catch {
    return null
  }
}

const scope = computed(() => scopes.value.find((s) => `${s.project_id}/${s.environment}` === scopeKey.value) ?? null)
const timezone = computed(() => scope.value?.timezone ?? 'Asia/Tokyo')
watch(scope, (s) => (currentScope.value = s), { immediate: true })
const store = useConversations(scope)
rememberBeforeReload(() => {
  const state: RestoreState = {
    tab: tab.value,
    lastTab: lastTab.value,
    settingsSection: settingsSection.value,
    conversationId: store.activeId.value,
  }
  sessionStorage.setItem(RESTORE_KEY, JSON.stringify(state))
})
// 对话列表第一次载入后，切回刷新前打开的那个对话（还在列表里才切）
if (restore?.conversationId) {
  const stop = watch(store.conversations, (list) => {
    if (!list.length) return
    if (list.some((c) => c.id === restore.conversationId)) store.activeId.value = restore.conversationId
    stop()
  })
}
const activeConversation = computed(() => store.conversations.value.find((c) => c.id === store.activeId.value) ?? null)
const activeTitle = computed(() => (activeConversation.value ? displayTitle(activeConversation.value) : ''))

/** 启动：先确认登录状态，再进主界面 */
/** 数据库接好、程序重启完：回到登录页 */
function onSetupDone() {
  clearToken()
  loginNotice.value = t('数据库已经接好。用默认管理员 SimpleOps / SimpleOps 登录，然后尽快改密码。')
  void start()
}

async function start() {
  phase.value = 'checking'
  loadError.value = ''
  try {
    // 还没接数据库（刚装好）：先到“连接数据库”页面
    setupInfo.value = await loadSetupInfo()
    if (setupInfo.value) {
      phase.value = 'setup'
      return
    }
    const me = await reloadMe()
    if (me.install) {
      // 安装令牌只给服务器上的脚本用，网页必须用账号登录
      clearToken()
      meState.me = null
      loginNotice.value = t('浏览器里存的是服务器脚本用的安装令牌，网页请用账号登录。')
      phase.value = 'login'
    } else if (me.must_change_password) phase.value = 'password'
    else await enterApp()
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      clearToken()
      phase.value = 'login'
    } else {
      loadError.value = (e as Error).message
      phase.value = 'offline'
    }
  }
}

/** 进入主界面：载入模型列表和项目环境，然后看要不要打开首次使用引导 */
async function enterApp() {
  phase.value = 'ready'
  loadError.value = ''
  startInbox() // 网页提醒：定时问有没有新消息
  const models = reloadModels(false) // 对话输入框的模型选择要用；失败也不影响别的
  void reloadKnowledgeLink() // 侧栏“知识库”、来源里“在知识库中打开”要用
  try {
    await loadScopes()
  } catch (e) {
    loadError.value = (e as Error).message
  }
  await models
  await checkOnboarding()
}

// —— 首次使用引导 ——
const showFirstVisit = ref(false)
/** 引导第 3 步：要在对话里问的问题（n 每变一次问一次）；那个会话每答完一次 onboardingFinished 加一 */
const chatAsk = ref<{ text: string; n: number } | null>(null)
const onboardingFinished = ref(0)

/** 进主界面时：管理员看要不要自动打开引导，普通账号看要不要出小卡片 */
async function checkOnboarding() {
  const info = await loadOnboarding()
  if (!info) return
  if (shouldShowFirstVisit()) showFirstVisit.value = true
  if (!isAdmin.value) return
  let sources: number | null = scope.value ? null : 0
  if (scope.value) {
    try {
      const r = await listResources(scope.value)
      sources = r.hosts.length + r.middlewares.length + (r.mcp_servers ?? []).length
    } catch {
      sources = null // 读不到就不因为数据来源弹
    }
  }
  if (shouldAutoOpen(modelState.profiles, sources)) openOnboarding()
}

/** 引导第 3 步点了一个问题：开一个新对话（当前就是空对话就用它），在对话页真问 */
async function onboardingAsk(question: string) {
  tab.value = 'chat'
  try {
    if (store.activeId.value === null || !isBlankConversation(activeConversation.value)) await store.create()
  } catch (e) {
    toast((e as Error).message)
    return
  }
  const id = store.activeId.value
  if (id === null) return
  startQuestion(id)
  chatAsk.value = { text: question, n: (chatAsk.value?.n ?? 0) + 1 }
}

/** 普通账号第一次登录的小卡片：发出第一个问题就收起（算看过了），免得挡住底部的输入框 */
function onChatSent() {
  if (!showFirstVisit.value) return
  showFirstVisit.value = false
  void saveOnboarding({ first_visit_seen: true })
}

function onChatFinished() {
  store.refresh()
  if (onboarding.questionConversation !== null && onboarding.questionConversation === store.activeId.value) onboardingFinished.value++
}

function onLoggedIn(me: Me) {
  meState.me = me
  loginNotice.value = ''
  if (me.must_change_password) phase.value = 'password'
  else enterApp()
}

function onPasswordChanged(me: Me) {
  meState.me = me
  toast(t('密码已修改'))
  enterApp()
}

/** 退出登录：作废服务器上的会话，清掉本地令牌，重新载入页面（不留上一个人的页面状态） */
async function signOut() {
  await logout().catch(() => undefined)
  clearToken()
  window.location.reload()
}

// 任何接口返回 401：登录过期、被停用或被重置密码 → 回到登录页
function onAuthExpired() {
  if (phase.value === 'login') return
  const wasIn = phase.value === 'ready' || phase.value === 'password'
  clearToken()
  meState.me = null
  showChangePassword.value = false
  stopInbox()
  if (wasIn) loginNotice.value = t('登录已过期，或账号被停用、密码被重置，请重新登录。') // 别的情况保留已有的提示（例如刚接好数据库）
  phase.value = 'login'
}
// 根账号重置了你的密码（还在登录中）：先改密码
async function onPasswordRequired() {
  if (phase.value !== 'ready') return
  await reloadMe().catch(() => undefined)
  phase.value = 'password'
}

/** 打开“设定”页面；section 为空时回到上次看的分区 */
function openSettings(section: SettingsSection | null) {
  if (section) settingsSection.value = section
  if (tab.value !== 'settings') lastTab.value = tab.value
  tab.value = 'settings'
}

/** 打开资源管理并定位到某一栏（侧栏“管理项目和环境…”、故障页“告警接入”、上手检查的链接） */
const resourceFocus = ref<ResourceFocus | null>(null)
function openResources(section: ResourceSection) {
  tab.value = 'resources'
  resourceFocus.value = { section, n: (resourceFocus.value?.n ?? 0) + 1 }
}
function manageScopes() {
  openResources('scopes')
}

/** 上手检查里的链接：去资源管理某一栏（设定里的分区由设定页自己切换） */
function goTo(target: CheckTarget) {
  if (target.page === 'resources') openResources(target.section)
  else openSettings(target.section)
}

/** 资源登记改过之后让对话页的提示重新检查一次 */
const resourcesVersion = ref(0)
async function onResourcesChanged() {
  resourcesVersion.value++
  await loadScopes()
}

/** 载入项目环境列表（资源管理里改了登记后也会调用） */
async function loadScopes() {
  scopes.value = (await listScopes()).scopes
  knownScopes.value = scopes.value
  if (!scope.value && scopes.value.length > 0) changeScope(`${scopes.value[0].project_id}/${scopes.value[0].environment}`)
}

function changeScope(key: string) {
  scopeKey.value = key
  localStorage.setItem(SCOPE_KEY, key)
}

function setCollapsed(value: boolean) {
  collapsed.value = value
  localStorage.setItem(COLLAPSED_KEY, value ? '1' : '0')
}

/** 侧栏“新对话”：开一个新对话。当前会话还是空的（没问过问题）就直接用它，免得点几次留下一串空会话 */
async function newChat() {
  try {
    if (!isBlankConversation(activeConversation.value)) await store.create()
    tab.value = 'chat'
  } catch (e) {
    toast((e as Error).message)
  }
}

/** 切到一个东西所在的环境（已经在、或者环境已经删掉了就不动），返回切过去的环境 */
function followScope(item: Pick<Scope, 'project_id' | 'environment'>): Scope | null {
  const key = `${item.project_id}/${item.environment}`
  const target = scopes.value.find((s) => `${s.project_id}/${s.environment}` === key)
  if (!target || key === scopeKey.value) return null
  changeScope(key)
  return target
}
// 从链接打开别的环境的故障、任务、开发单：环境一起切过去，说一声
scopeNav.follow = (item) => {
  const target = followScope(item)
  if (target) toast(t('已切到环境“{name}”', { name: target.environment_name }))
}

/** 侧栏里换环境：正看着原来那个环境的某条故障、任务、开发单时，回到列表看新环境的 */
function pickScope(key: string) {
  changeScope(key)
  const detail = window.location.hash.match(/^#\/(incidents|tasks|devworks)\/\d+/)
  if (detail) window.location.hash = `#/${detail[1]}`
}

// 点开一条网页提醒：消息是别的环境的就先切过去，再跳到它的页面（任务的这次运行、故障）。
function openInboxMessage(m: InboxMessage) {
  if (m.environment) followScope({ project_id: m.project_id, environment: m.environment })
  if (!m.route) return
  if (window.location.hash === m.route) onHashChange()
  else window.location.hash = m.route
}
setOpenHandler(openInboxMessage)
// 右侧“记忆”页签里的“去我的记忆”
memoryNav.open = () => (tab.value = 'memory')

// 地址栏和页面保持一致：打开 #/incidents…、#/tasks…、#/devworks… 时切到对应页面；离开时清掉地址栏里的这一段。
function onHashChange() {
  const next = tabFromHash()
  if (next) tab.value = next
}
// 资源管理只有管理员能用（换了账号、地址栏带过来时退回对话）；开发助手关掉时“开发”也退回对话，个人记忆没开时“我的记忆”也退回对话
watch([tab, isAdmin, devAssistantOn, userMemoryOn], () => {
  if (tab.value === 'resources' && phase.value === 'ready' && !isAdmin.value) tab.value = 'chat'
  if (tab.value === 'devworks' && phase.value === 'ready' && !devAssistantOn.value) tab.value = 'chat'
  if (tab.value === 'memory' && phase.value === 'ready' && meState.me && !userMemoryOn.value) tab.value = 'chat'
})
watch(tab, (value) => {
  const current = tabFromHash()
  if (hashTabs.includes(value) && current !== value) history.replaceState(null, '', `#/${value}`)
  if (!hashTabs.includes(value) && current) history.replaceState(null, '', window.location.pathname + window.location.search)
})

onMounted(() => {
  window.addEventListener('hashchange', onHashChange)
  window.addEventListener(AUTH_EXPIRED_EVENT, onAuthExpired)
  window.addEventListener(PASSWORD_CHANGE_EVENT, onPasswordRequired)
  start()
})
onBeforeUnmount(() => {
  window.removeEventListener('hashchange', onHashChange)
  window.removeEventListener(AUTH_EXPIRED_EVENT, onAuthExpired)
  window.removeEventListener(PASSWORD_CHANGE_EVENT, onPasswordRequired)
})
</script>

<template>
  <div v-if="phase === 'checking'" class="boot muted">{{ t('正在连接服务器…') }}</div>
  <SetupDatabaseView v-else-if="phase === 'setup' && setupInfo" :info="setupInfo" @done="onSetupDone" />
  <LoginView v-else-if="phase === 'login'" :notice="loginNotice" @logged-in="onLoggedIn" />
  <ForcePasswordView v-else-if="phase === 'password' && meState.me" :me="meState.me" @changed="onPasswordChanged" @logout="signOut" />
  <div v-else-if="phase === 'offline'" class="boot">
    <p>{{ t('连不上服务器：{loadError}', { loadError }) }}</p>
    <button class="primary" @click="start">{{ t('重试') }}</button>
  </div>

  <div v-else class="app">
    <Sidebar
      :store="store"
      :scopes="scopes"
      :scope-key="scopeKey"
      :tab="tab"
      :collapsed="collapsed"
      @update:scope-key="pickScope"
      @update:tab="(t) => (tab = t)"
      @update:collapsed="setCollapsed"
      @new-chat="newChat"
      @select="(id) => (store.activeId.value = id)"
      @open-settings="openSettings"
      @change-password="showChangePassword = true"
      @logout="signOut"
      @manage-scopes="manageScopes"
    />

    <main class="main">
      <DefaultPasswordBanner v-if="meState.me?.root_default_password" @change="showChangePassword = true" />
      <p v-if="loadError" class="load-error banner error">
        {{ loadError }}
        <button class="plain small" @click="enterApp">{{ t('重试') }}</button>
      </p>
      <SettingsView
        v-if="tab === 'settings'"
        v-model:section="settingsSection"
        :scope="scope"
        @go="goTo"
        @close="tab = lastTab"
      />
      <template v-else-if="scope">
        <GuideBar v-if="tab === 'chat' && guideBarVisible" :finished="onboardingFinished" />
        <ReadinessBanner
          v-else-if="tab === 'chat'"
          :scope="scope"
          :profiles="modelState.profiles"
          :models-loaded="modelState.loaded"
          :version="resourcesVersion"
          @open="openSettings('onboarding')"
          @resume="openOnboarding()"
        />
        <ChatView
          v-if="tab === 'chat'"
          :conversation-id="store.activeId.value"
          :title="activeTitle"
          :timezone="timezone"
          :model-id="activeConversation?.model_id ?? null"
          :ask="chatAsk"
          :sidebar-collapsed="collapsed"
          @update:model-id="(id) => activeConversation && (activeConversation.model_id = id)"
          @finished="onChatFinished"
          @sent="onChatSent"
          @new-chat="newChat"
        />
        <IncidentsView v-else-if="tab === 'incidents'" :scope="scope" :timezone="timezone" @open-alerts="openResources('alerts')" />
        <TasksView v-else-if="tab === 'tasks'" :scope="scope" :timezone="timezone" />
        <DevWorksView v-else-if="tab === 'devworks'" :scope="scope" :timezone="timezone" />
        <MemoryPage v-else-if="tab === 'memory'" :scope="scope" :timezone="timezone" />
        <KnowledgePage v-else-if="tab === 'knowledge'" :scope="scope" :scopes="scopes" @open-settings="openSettings('knowledge')" @open-resources="openResources('mcp')" />
        <ResourcePanel v-else :scope="scope" :focus="resourceFocus" @changed="onResourcesChanged" @open-settings="openSettings('notify')" />
      </template>
    </main>

    <BrowserPanel />
    <OnboardingWizard
      v-if="onboarding.open"
      :scope="scope"
      @ask="onboardingAsk"
      @go="goTo"
      @change-password="showChangePassword = true"
      @scopes-changed="onResourcesChanged"
    />
    <FirstVisitCard v-if="showFirstVisit && !onboarding.open" @close="showFirstVisit = false" />
    <ContextMenu />
    <InboxPopup />
    <ChangePasswordDialog v-if="showChangePassword" @close="showChangePassword = false" />
  </div>
  <Toast />
</template>

<style scoped>
.app { display: flex; height: 100vh; overflow: hidden; }
.main { flex: 1; display: flex; flex-direction: column; min-width: 0; position: relative; }
.main > :not(.load-error):not(.readiness):not(.guide-bar):not(.default-password):not(.banner) { flex: 1; min-height: 0; }
.load-error { margin: 12px 16px 0; display: flex; align-items: center; gap: 8px; }
.boot { min-height: 100vh; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 12px; padding: 24px; }
</style>
