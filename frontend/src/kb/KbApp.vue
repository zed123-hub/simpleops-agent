<!--
  知识库平台（SimpleOps Knowledge）的网页。和 Agent 的网页是两个程序、两套登录，这里只管知识库：
  ┌──────────┬──────────────────────────────┬──────────────────┐
  │ 左侧栏    │ 知识库 / 项目和库 / 设定        │ 右侧内置浏览器     │
  │ 项目环境  │                              │（看原文、原件预览） │
  │ 头像菜单  │                              │                  │
  └──────────┴──────────────────────────────┴──────────────────┘
  登录和 Agent 一样：启动时读 /me，401 → 登录页；还在用初始密码 → 先改密码；正常 → 主界面。
  地址栏 #/knowledge/12 直接打开 12 号文档（SimpleOps Agent 里点“在知识库中打开”就跳到这里）。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { getKBInfo, listScopes, logout } from '../api/endpoints'
import { ApiError, AUTH_EXPIRED_EVENT, clearToken, PASSWORD_CHANGE_EVENT } from '../api/http'
import type { KBPlatformInfo, Me, Scope } from '../api/types'
import ChangePasswordDialog from '../features/auth/ChangePasswordDialog.vue'
import ForcePasswordView from '../features/auth/ForcePasswordView.vue'
import LoginView from '../features/auth/LoginView.vue'
import SetupDatabaseView from '../features/setup/SetupDatabaseView.vue'
import { loadSetupInfo, type SetupInfo } from '../features/setup/setup'
import BrowserPanel from '../features/browser/BrowserPanel.vue'
import KnowledgeView from '../features/knowledge/KnowledgeView.vue'
import ScopePicker from '../features/sidebar/ScopePicker.vue'
import UserMenu from '../features/sidebar/UserMenu.vue'
import logoUrl from '../assets/brand/logo.png'
import { t } from '../shared/i18n'
import { isAdmin, meState, reloadMe } from '../shared/me'
import { toast } from '../shared/toast'
import ContextMenu from '../shared/ui/ContextMenu.vue'
import Icon from '../shared/ui/Icon.vue'
import Toast from '../shared/ui/Toast.vue'
import KbSettings, { type KbSection } from './KbSettings.vue'
import LibrariesView from './LibrariesView.vue'

const SCOPE_KEY = 'simpleops-knowledge-scope'

type Phase = 'checking' | 'setup' | 'login' | 'password' | 'offline' | 'ready'
type Tab = 'knowledge' | 'libraries' | 'settings'
const phase = ref<Phase>('checking')
const loginNotice = ref('')
/** 还没接数据库时：程序名、要建的库名等（见 SetupDatabaseView） */
const setupInfo = ref<SetupInfo | null>(null)
const loadError = ref('')
const showChangePassword = ref(false)
const tab = ref<Tab>('knowledge')
const lastTab = ref<Tab>('knowledge')
const settingsSection = ref<KbSection>('model')
const scopes = ref<Scope[]>([])
const scopeKey = ref(localStorage.getItem(SCOPE_KEY) ?? '')
const info = ref<KBPlatformInfo | null>(null)

const scope = computed(() => scopes.value.find((s) => `${s.project_id}/${s.environment}` === scopeKey.value) ?? null)
/** 当前项目的环境（知识库页换库、移动文档时用） */
const projectEnvironments = computed(() =>
  scopes.value
    .filter((s) => s.project_id === scope.value?.project_id)
    .map((s) => ({ id: s.environment, name: s.environment_name || s.environment, color: s.color })),
)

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

async function enterApp() {
  phase.value = 'ready'
  loadError.value = ''
  getKBInfo().then((v) => (info.value = v)).catch(() => undefined)
  try {
    await loadScopes()
  } catch (e) {
    loadError.value = (e as Error).message
  }
}

async function loadScopes() {
  scopes.value = (await listScopes()).scopes
  if (!scope.value && scopes.value.length > 0) changeScope(`${scopes.value[0].project_id}/${scopes.value[0].environment}`)
  applyLibraryLink()
}

// —— SimpleOps Agent 侧栏“知识库”页跳来的地址：#/library/<项目>/<环境库>（环境库为空 = 项目通用库） ——
// 登录前就记下，接好数据库、登录、读完项目和库以后再切过去。
let pendingLink: { project: string; env: string } | null = null
function readLibraryLink() {
  const m = window.location.hash.match(/^#\/library\/([^/?#]+)\/?([^/?#]*)/)
  if (!m) return
  pendingLink = { project: decodeURIComponent(m[1]), env: decodeURIComponent(m[2] ?? '') }
  if (phase.value === 'ready') applyLibraryLink()
}
function applyLibraryLink() {
  const link = pendingLink
  if (!link || !scopes.value.length) return
  pendingLink = null
  const inProject = scopes.value.filter((s) => s.project_id === link.project)
  // 通用库不分环境：留在当前环境（同一项目时），否则用这个项目的第一个环境
  const target = link.env
    ? inProject.find((s) => s.environment === link.env)
    : (inProject.find((s) => `${s.project_id}/${s.environment}` === scopeKey.value) ?? inProject[0])
  if (!target) {
    toast(t('知识库平台里没有这个库：{lib}，可能被改名或删掉了。', { lib: link.env ? `${link.project}/${link.env}` : link.project }))
    history.replaceState(null, '', '#/knowledge')
    return
  }
  changeScope(`${target.project_id}/${target.environment}`)
  tab.value = 'knowledge'
  window.location.hash = link.env ? '#/knowledge?lib=env' : '#/knowledge?lib=common'
}
function changeScope(key: string) {
  scopeKey.value = key
  localStorage.setItem(SCOPE_KEY, key)
  if (tab.value === 'libraries') tab.value = 'knowledge'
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
async function signOut() {
  await logout().catch(() => undefined)
  clearToken()
  window.location.reload()
}
function onAuthExpired() {
  if (phase.value === 'login') return
  const wasIn = phase.value === 'ready' || phase.value === 'password'
  clearToken()
  meState.me = null
  showChangePassword.value = false
  if (wasIn) loginNotice.value = t('登录已过期，或账号被停用、密码被重置，请重新登录。') // 别的情况保留已有的提示（例如刚接好数据库）
  phase.value = 'login'
}
async function onPasswordRequired() {
  if (phase.value !== 'ready') return
  await reloadMe().catch(() => undefined)
  phase.value = 'password'
}

function openSettings(section: string | null) {
  if (section === 'model' || section === 'tokens' || section === 'usage' || section === 'users' || section === 'database' || section === 'audit') settingsSection.value = section
  if (tab.value !== 'settings') lastTab.value = tab.value
  tab.value = 'settings'
}

// 地址栏 #/knowledge… 时切到知识库页（文档由知识库页自己打开）
function onHashChange() {
  if (window.location.hash.startsWith('#/knowledge')) tab.value = 'knowledge'
  else if (window.location.hash.startsWith('#/library/')) readLibraryLink()
}
watch(tab, (value) => {
  if (value !== 'knowledge' && window.location.hash) history.replaceState(null, '', window.location.pathname + window.location.search)
})

const navItems = computed(() => [
  { id: 'knowledge' as Tab, label: t('知识库'), icon: 'book' },
  ...(isAdmin.value || scopes.value.length ? [{ id: 'libraries' as Tab, label: t('项目和库'), icon: 'folder' }] : []),
])

onMounted(() => {
  document.title = 'SimpleOps Knowledge'
  window.addEventListener('hashchange', onHashChange)
  window.addEventListener(AUTH_EXPIRED_EVENT, onAuthExpired)
  window.addEventListener(PASSWORD_CHANGE_EVENT, onPasswordRequired)
  readLibraryLink()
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
  <LoginView v-else-if="phase === 'login'" :notice="loginNotice" product="Knowledge" @logged-in="onLoggedIn" />
  <ForcePasswordView v-else-if="phase === 'password' && meState.me" :me="meState.me" @changed="onPasswordChanged" @logout="signOut" />
  <div v-else-if="phase === 'offline'" class="boot">
    <p>{{ t('连不上服务器：{loadError}', { loadError }) }}</p>
    <button class="primary" @click="start">{{ t('重试') }}</button>
  </div>

  <div v-else class="app">
    <aside class="sidebar">
      <div class="brand">
        <img class="logo" :src="logoUrl" alt="" />
        <strong>SimpleOps</strong><span class="product">Knowledge</span>
      </div>
      <div class="scope">
        <span class="muted small">{{ t('项目 / 环境') }}</span>
        <ScopePicker :scopes="scopes" :model-value="scopeKey" :can-manage="isAdmin" @update:model-value="changeScope" @manage="tab = 'libraries'" />
      </div>
      <nav>
        <button v-for="n in navItems" :key="n.id" class="nav-item" :class="{ active: tab === n.id }" @click="tab = n.id">
          <Icon :name="n.icon" /> {{ n.label }}
        </button>
      </nav>
      <span class="spacer"></span>
      <p v-if="info?.version" class="muted small version">SimpleOps Knowledge {{ info.version }}</p>
      <footer>
        <UserMenu knowledge @open-settings="openSettings" @change-password="showChangePassword = true" @logout="signOut" />
      </footer>
    </aside>

    <main class="main">
      <p v-if="loadError" class="load-error banner error">
        {{ loadError }}
        <button class="plain small" @click="enterApp">{{ t('重试') }}</button>
      </p>
      <KbSettings
        v-if="tab === 'settings'"
        v-model:section="settingsSection"
        :public-u-r-l="info?.public_url ?? ''"
        @close="tab = lastTab"
      />
      <LibrariesView v-else-if="tab === 'libraries'" @changed="loadScopes" />
      <KnowledgeView
        v-else-if="scope"
        :scope="scope"
        :environments="projectEnvironments"
        @open-models="openSettings('model')"
      />
      <div v-else class="boot muted">{{ t('还没有项目和环境，请管理员在“项目和库”里新建。') }}</div>
    </main>

    <BrowserPanel />
    <ContextMenu />
    <ChangePasswordDialog v-if="showChangePassword" @close="showChangePassword = false" />
  </div>
  <Toast />
</template>

<style scoped>
.app { display: flex; height: 100vh; overflow: hidden; }
.sidebar { width: var(--sidebar-width); flex-shrink: 0; display: flex; flex-direction: column; gap: 10px; padding: 12px 10px 10px; background: var(--color-sidebar); border-right: 1px solid var(--color-border); min-height: 0; }
.brand { display: flex; align-items: center; gap: 6px; padding: 2px 4px 4px; font-size: 15px; }
.brand .logo { width: 28px; height: 28px; flex: none; }
.brand .product { color: var(--color-text-muted); font-weight: 500; }
.scope { display: flex; flex-direction: column; gap: 4px; padding: 0 4px; }
nav { display: flex; flex-direction: column; gap: 1px; }
.nav-item { justify-content: flex-start; gap: 9px; border-color: transparent; padding: 7px 10px; color: var(--color-text); }
.nav-item.active { background: var(--color-surface-2); font-weight: 500; }
.version { margin: 0; padding: 0 8px; }
footer { padding-top: 6px; border-top: 1px solid var(--color-border); }
.main { flex: 1; display: flex; flex-direction: column; min-width: 0; position: relative; }
.main > :not(.load-error) { flex: 1; min-height: 0; }
.load-error { margin: 12px 16px 0; display: flex; align-items: center; gap: 8px; }
.boot { min-height: 100vh; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 12px; padding: 24px; }
.main > .boot { min-height: 0; }
</style>
