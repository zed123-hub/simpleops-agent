<!--
  资源管理页面：只对左侧栏当前选中的环境生效的东西都在这里（按“作用范围”归位）。
  顶部页签，一次只看一类：项目和环境 · 服务器 · 中间件 · 内置工具 · MCP 接入 · 告警来源。
  上次看的页签记在浏览器里；服务器、中间件、MCP 接入、告警来源四个页签有搜索、卡片/列表切换，超过 20 个分页（useListView.ts）。
    - 一套 SimpleOps Agent 只管一个项目：项目卡片只能改名字和说明，没有“新增项目”；环境用表单新增、编辑（JSON 留作高级）；
    - 没有统一的“新增资源”按钮了：每一栏标题右边有自己的“新增…”，打开对应种类的编辑框
      （点示例 → 改成实际的值 → 保存，后端完整校验后立即生效）；MCP 服务用表单，也能切到“JSON（高级）”；
    - 每个资源一张卡片（原来是表格）；MCP 卡片可以折叠，开关和检查连接都在卡片上；
    - 环境卡片里有“通知”：调查完成后发给哪些邮箱（逐个增删，删除要确认）；
    - 内置工具开关，每个工具写明用到哪些登记的东西（例如查询 Prometheus 用中间件里登记的 Prometheus）；
    - 卡片上的“编辑”打开这条资源的 JSON，“删除”需要确认；“凭据”交私钥、令牌；“编辑完整 JSON”一次改整个登记文件。
  每次保存前后端都会自动备份旧文件（数据目录的 inventory-backups/）。
  别的页面要跳到某一栏时传 focus（{ section, n }，n 每变一次切换一次页签），例如侧栏“管理项目和环境…”、故障页“告警接入”。
-->
<script lang="ts">
/** 已经用过的 focus.n（组件重新创建也留着，见下面 watch(focus)） */
const usedFocus = { n: 0 }
</script>

<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import {
  changeInventory,
  getCapabilities,
  getInventory,
  listResources,
  setCapability,
} from '../../api/endpoints'
import type {
  AlertSourceInfo,
  BuiltinTool,
  CapabilityKind,
  Host,
  MCPServer,
  MCPServerSwitch,
  Middleware,
  ResourceKind,
  Scope,
} from '../../api/types'
import { openLink } from '../../shared/browser'
import { linkMenu, showContextMenu } from '../../shared/contextMenu'
import { ENV_COLORS, envColorLabel, envColorOf, type EnvColor } from '../../shared/envColor'
import { t, tb } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import AlertSources from './AlertSources.vue'
import CredentialManager from './CredentialManager.vue'
import EnvNotify from './EnvNotify.vue'
import { pretty } from './examples'
import { resourceHelp } from './help'
import ListPager from './ListPager.vue'
import ListTools from './ListTools.vue'
import McpCards from './McpCards.vue'
import MoveHostDialog from './MoveHostDialog.vue'
import ResourceEditor from './ResourceEditor.vue'
import { resourceSections, type ResourceFocus, type ResourceSection } from './sections'
import { searchText, useListView } from './useListView'

const props = defineProps<{ scope: Scope; focus?: ResourceFocus | null }>()
const emit = defineEmits<{ changed: []; openSettings: [] }>()

const hosts = ref<Host[]>([])
const middlewares = ref<Middleware[]>([])
const mcpServers = ref<MCPServer[]>([])
const alertSources = ref<AlertSourceInfo[]>([])
const writable = ref(true)
const readonlyReason = ref('')
const inventoryPath = ref('')
/** 登记里的项目（一套 Agent 只管一个；以前的版本可能留下几个）和当前项目的环境 */
const projectCount = ref(1)
const projectDesc = ref('')
const envList = ref<{ id: string; name: string; color?: string; isolated?: boolean }[]>([])
const error = ref('')
const showCredentials = ref(false)
/** 正在搬的服务器：搬到别的环境，中间件、MCP、告警来源可以勾选一起搬 */
const moving = ref('')

// 工具开关（只对当前环境生效，只能收紧）和 MCP 检查连接的结果
const builtins = ref<BuiltinTool[]>([])
const mcpSwitches = ref<MCPServerSwitch[]>([])
const capsError = ref('')
const saving = ref('')
const probing = ref(false)

/** 当前打开的编辑器；null 表示没打开 */
const editor = ref<null | { mode: 'add' | 'update' | 'document'; kind?: ResourceKind; id?: string; initial?: string }>(null)

async function refresh() {
  error.value = ''
  try {
    const [resources, inventory] = await Promise.all([listResources(props.scope), getInventory()])
    hosts.value = resources.hosts
    middlewares.value = resources.middlewares
    mcpServers.value = resources.mcp_servers ?? []
    alertSources.value = resources.alert_sources ?? []
    writable.value = inventory.writable
    readonlyReason.value = inventory.readonly_reason ?? ''
    inventoryPath.value = inventory.path
    const doc = JSON.parse(inventory.document) as { projects: { id: string; description?: string; environments: { id: string; name: string; color?: string; isolated?: boolean }[] }[] }
    const project = doc.projects.find((p) => p.id === props.scope.project_id)
    projectCount.value = doc.projects.length
    projectDesc.value = project?.description ?? ''
    envList.value = (project?.environments ?? []).map((e) => ({ id: e.id, name: e.name, color: e.color, isolated: e.isolated }))
  } catch (e) {
    error.value = (e as Error).message
  }
  loadCapabilities()
}

async function loadCapabilities(probe = false) {
  capsError.value = ''
  probing.value = probe
  try {
    const caps = await getCapabilities(props.scope, probe)
    builtins.value = caps.builtins
    mcpSwitches.value = caps.mcp_servers
  } catch (e) {
    capsError.value = (e as Error).message
  } finally {
    probing.value = false
  }
}

/** 开关之后用返回的最新状态替换，保留已经检查过的连接结果和工具说明 */
async function toggle(kind: CapabilityKind, target: string, enabled: boolean, label: string) {
  saving.value = target
  try {
    const fresh = await setCapability(props.scope, kind, target, enabled)
    builtins.value = fresh.builtins
    mcpSwitches.value = fresh.mcp_servers.map((s) => {
      const old = mcpSwitches.value.find((o) => o.id === s.id)
      return {
        ...s,
        probe: old?.probe,
        tools: s.tools.map((t) => ({ ...t, description: old?.tools.find((x) => x.name === t.name)?.description })),
      }
    })
    toast(t(enabled ? '{label}：已启用' : '{label}：已停用', { label }))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = ''
  }
}

watch(() => props.scope, refresh)
onMounted(refresh)

// —— 页签：上次看的记在浏览器里；别的页面传 focus 时切到那一栏 ——
const TAB_KEY = 'simpleops-agent-resource-tab'
const isSection = (v: unknown): v is ResourceSection => resourceSections.some((s) => s.id === v)
const savedTab = localStorage.getItem(TAB_KEY)
const active = ref<ResourceSection>(isSection(savedTab) ? savedTab : 'scopes')
const pageEl = ref<HTMLElement | null>(null)
function selectTab(id: ResourceSection) {
  if (active.value !== id) pageEl.value?.scrollTo({ top: 0 })
  active.value = id
  localStorage.setItem(TAB_KEY, id)
}
/**
 * focus 只在 n 变了时用一次。页面每次打开都会重新创建这个组件，而外层留着上次的 focus，
 * 所以把用过的 n 记在组件外面，免得从侧栏直接点“资源管理”时又切回上次跳过来的那一栏。
 */
watch(
  () => props.focus?.n,
  () => {
    if (!props.focus || props.focus.n === usedFocus.n) return
    usedFocus.n = props.focus.n
    selectTab(props.focus.section)
  },
  { immediate: true },
)

/** 从完整登记里取出某个资源的原始 JSON（包含凭据引用，页面表格里不显示这些） */
async function rawItem(kind: ResourceKind, id: string): Promise<unknown> {
  const doc = JSON.parse((await getInventory()).document)
  const project = doc.projects.find((p: any) => p.id === props.scope.project_id)
  if (kind === 'project') return project
  const env = project?.environments.find((e: any) => e.id === props.scope.environment)
  if (kind === 'environment') return env
  const list =
    { host: env?.hosts, middleware: env?.middlewares, mcp_server: env?.mcp_servers, alert_source: env?.alert_sources }[kind] ?? []
  return list.find((item: any) => item.id === id)
}

async function edit(kind: ResourceKind, id: string) {
  try {
    const item = await rawItem(kind, id)
    if (!item) throw new Error(t('没有找到这个资源，可能已被别人修改，请刷新'))
    // 修改项目或环境时，JSON 里包含它下面的全部资源，保存时整体替换。
    editor.value = { mode: 'update', kind, id, initial: pretty(item) }
  } catch (e) {
    toast((e as Error).message)
  }
}

/**
 * 环境卡片上直接改的两项：色点颜色、没人提问时的答复语言。
 * 读出这个环境的原始 JSON，改一个字段，整体保存（和“编辑环境”一样走 update）；选回默认值时去掉这个字段。
 */
const envSaving = ref('')
async function setEnvField(field: 'color' | 'answer_language', value: string) {
  envSaving.value = field
  try {
    const item = (await rawItem('environment', props.scope.environment)) as Record<string, unknown> | undefined
    if (!item) throw new Error(t('没有找到这个资源，可能已被别人修改，请刷新'))
    if (value) item[field] = value
    else delete item[field]
    await changeInventory({ op: 'update', kind: 'environment', project_id: props.scope.project_id, environment: props.scope.environment, id: props.scope.environment, item })
    toast(t('已保存'))
    await afterChange()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    envSaving.value = ''
  }
}
const pickColor = (c: EnvColor) => setEnvField('color', c === 'gray' ? '' : c)

async function openDocument() {
  try {
    editor.value = { mode: 'document', initial: (await getInventory()).document }
  } catch (e) {
    toast((e as Error).message)
  }
}

async function remove(kind: ResourceKind, id: string, label: string) {
  const extra = kind === 'environment' || kind === 'project' ? t('\n它下面的所有资源都会一起删除，启用中的任务会一起暂停，已有的会话将无法继续提问。') : ''
  if (!window.confirm(t('删除{label}“{id}”？{extra}\n（删除前会自动备份登记文件）', { label, id, extra }))) return
  try {
    const res = await changeInventory({ op: 'delete', kind, project_id: props.scope.project_id, environment: props.scope.environment, id })
    toast(res.paused_tasks ? t('已删除，并暂停了它的 {n} 个任务', { n: res.paused_tasks }) : t('已删除'))
    await afterChange()
  } catch (e) {
    toast((e as Error).message)
  }
}

async function afterChange() {
  editor.value = null
  await refresh()
  emit('changed') // 让外层刷新项目环境列表
}

function onLink(event: MouseEvent, url: string) {
  event.preventDefault()
  openLink(url)
}

const labels = (map: Record<string, string> | null) =>
  Object.entries(map ?? {})
    .map(([k, v]) => `${k}="${v}"`)
    .join(', ')

/** “Agent 怎么访问”是后端拼的一句话，几种方式用“；”连起来，逐段翻译（MCP 名称是用户起的，原样保留） */
const tbAccess = (text: string) => text.split('；').map((part) => tb(part)).join(t('；')) // i18n-ignore（拆分用的分隔符，不是界面文字）

/** 有内置日志查询的中间件类型（和后端 inventory.LogSourceTypes 一致） */
const logSourceTypes = ['loki']

/** 内置工具用到哪些登记的东西：工具本身是程序自带的，查的对象要在上面几栏登记 */
function toolUses(name: string): { text: string; warn?: boolean } | null {
  switch (name) {
    case 'list_resources':
      return { text: t('读本环境的资源登记：服务器 {hosts} 台、中间件 {middlewares} 个、MCP {mcp} 个', { hosts: hosts.value.length, middlewares: middlewares.value.length, mcp: mcpServers.value.length }) }
    case 'query_prometheus': {
      const proms = middlewares.value.filter((m) => m.type === 'prometheus')
      return proms.length
        ? { text: t('用到：中间件里登记的 Prometheus（{names}）', { names: proms.map((m) => m.name || m.id).join(t('、')) }) }
        : { text: t('中间件里还没有登记 Prometheus，这个工具现在查不到东西'), warn: true }
    }
    case 'query_logs': {
      const sources = middlewares.value.filter((m) => logSourceTypes.includes(m.type))
      return sources.length
        ? { text: t('用到：中间件里登记的日志来源（{names}）', { names: sources.map((m) => m.name || m.id).join(t('、')) }) }
        : { text: t('中间件里还没有登记日志来源（目前支持 Loki），这个工具现在不提供'), warn: true }
    }
    case 'run_readonly_command':
      return hosts.value.length
        ? { text: t('用到：服务器的只读 SSH 账号（{n} 台）', { n: hosts.value.length }) }
        : { text: t('还没有登记服务器，这个工具现在用不上'), warn: true }
    case 'search_knowledge':
      return { text: t('用到：知识库（在“知识库”页连接和选择）') }
    default:
      return null
  }
}

const count = (id: ResourceSection) =>
  ({
    hosts: hosts.value.length,
    middlewares: middlewares.value.length,
    mcp: mcpServers.value.length,
    builtins: builtins.value.length,
    alerts: alertSources.value.length,
    scopes: undefined,
  })[id]

// —— 四个能多起来的页签：搜索、卡片/列表、分页 ——
const hostList = useListView('hosts', () => hosts.value, (h) =>
  searchText(h.name, h.id, h.address, h.ssh_user, h.roles, h.description, h.prometheus_labels, h.log_labels),
)
const middlewareList = useListView('middlewares', () => middlewares.value, (m) =>
  searchText(m.name, m.id, m.type, m.url, m.description, m.access, m.username),
)
const mcpList = useListView('mcp', () => mcpServers.value, (m) =>
  searchText(m.name, m.id, m.transport, m.description, m.allowed_tools, m.knowledge_search_tool),
)
const alertList = useListView('alerts', () => alertSources.value, (a) =>
  searchText(a.name, a.id, a.type, a.description, a.webhook_path),
)

/** 翻页后回到页签顶上，不然停在上一页的底部 */
function setPage(list: { page: number }, page: number) {
  list.page = page
  pageEl.value?.scrollTo({ top: 0 })
}
</script>

<template>
  <div ref="pageEl" class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('资源管理') }}</h2>
        <HelpTip :text="resourceHelp.page" :label="t('资源管理说明')" />
        <span class="scope-chip" :title="t('这一页的东西只对这个环境生效；切换环境用左侧栏的下拉框')">
          {{ t('当前环境：{project_name} / {environment_name}', { project_name: scope.project_name, environment_name: scope.environment_name }) }}
        </span>
        <span class="spacer"></span>
        <div class="row tools">
          <button :title="resourceHelp.credentials" @click="showCredentials = true"><Icon name="key" /> {{ t('凭据和令牌') }}</button>
          <button :disabled="!writable" :title="resourceHelp.document" @click="openDocument"><Icon name="code" /> {{ t('编辑完整 JSON') }}</button>
        </div>
      </div>
      <nav class="tabs res-tabs" role="tablist">
        <button
          v-for="s in resourceSections"
          :key="s.id"
          role="tab"
          :aria-selected="active === s.id"
          :class="{ active: active === s.id }"
          @click="selectTab(s.id)"
        >
          {{ s.label }}<span v-if="count(s.id) !== undefined" class="tab-count">{{ count(s.id) }}</span>
        </button>
      </nav>
      <p v-if="!writable" class="banner">{{ t('当前只能查看，不能修改：{readonlyReason}', { readonlyReason }) }}</p>
      <p v-if="error" class="banner error">{{ error }}</p>

      <section v-if="active === 'scopes'" class="block" role="tabpanel">
        <div class="tab-bar">
          <HelpTip :text="resourceHelp.scopes" />
          <span class="muted small">{{ t('这个环境的设置和通知规则；切换环境用左侧栏。') }}</span>
          <span class="spacer"></span>
          <button class="small" :disabled="!writable" @click="editor = { mode: 'add', kind: 'environment' }"><Icon name="plus" :size="13" /> {{ t('新增环境') }}</button>
        </div>
        <p v-if="projectCount > 1" class="banner">{{ t('资源登记里有 {n} 个项目。一套 SimpleOps Agent 只管一个项目：别的项目请另装一套 Agent 再登记过去，这里删掉（不能再新增项目）。', { n: projectCount }) }}</p>
        <div class="res-grid scopes">
          <div class="card res-card">
            <div class="res-head">
              <div class="res-title">
                <span class="kind-label">{{ t('环境') }}</span>
                <strong>{{ scope.environment_name }}</strong>
                <code class="muted">{{ scope.environment }}</code>
              </div>
              <button class="icon" :title="t('编辑环境')" :disabled="!writable" @click="edit('environment', scope.environment)"><Icon name="edit" /></button>
              <button class="icon danger" :title="t('删除环境')" :disabled="!writable" @click="remove('environment', scope.environment, t('环境'))"><Icon name="trash" /></button>
            </div>
            <dl class="res-fields">
              <dt v-if="scope.description">{{ t('说明') }}</dt><dd v-if="scope.description" class="pre-line">{{ scope.description }}</dd>
              <dt>{{ t('时区') }}</dt><dd>{{ scope.timezone }}</dd>
              <dt>{{ t('别的环境来查') }} <HelpTip :text="resourceHelp.isolated" /></dt>
              <dd>{{ scope.isolated ? t('不允许（只能切到这个环境再问）') : t('允许（只看不改）') }}</dd>
              <dt>{{ t('色点') }} <HelpTip :text="resourceHelp.envColor" /></dt>
              <dd class="env-colors">
                <button
                  v-for="c in ENV_COLORS"
                  :key="c"
                  class="swatch"
                  :class="{ on: envColorOf(scope.color) === c }"
                  :title="envColorLabel[c]"
                  :aria-label="envColorLabel[c]"
                  :aria-pressed="envColorOf(scope.color) === c"
                  :disabled="!writable || !!envSaving"
                  @click="pickColor(c)"
                ><span class="env-dot" :class="c"></span></button>
              </dd>
              <dt>{{ t('自动调查的语言') }} <HelpTip :text="resourceHelp.answerLanguage" /></dt>
              <dd>
                <select class="small-select" :value="scope.answer_language || ''" :disabled="!writable || !!envSaving" @change="setEnvField('answer_language', ($event.target as HTMLSelectElement).value)">
                  <option value="">{{ t('中文') }}</option>
                  <option value="en">English</option>
                </select>
              </dd>
              <dt>{{ t('资源') }}</dt><dd>{{ t('服务器 {hosts} · 中间件 {middlewares} · MCP {mcp} · 告警来源 {alerts}', { hosts: hosts.length, middlewares: middlewares.length, mcp: mcpServers.length, alerts: alertSources.length }) }}</dd>
            </dl>
            <div class="env-notify">
              <EnvNotify :scope="scope" @open-settings="emit('openSettings')" />
            </div>
          </div>
          <div class="card res-card">
            <div class="res-head">
              <div class="res-title">
                <span class="kind-label">{{ t('项目') }}</span>
                <strong>{{ scope.project_name }}</strong>
                <code class="muted">{{ scope.project_id }}</code>
              </div>
              <button class="icon" :title="t('编辑项目')" :disabled="!writable" @click="edit('project', scope.project_id)"><Icon name="edit" /></button>
              <button v-if="projectCount > 1" class="icon danger" :title="t('删除项目')" :disabled="!writable" @click="remove('project', scope.project_id, t('项目'))"><Icon name="trash" /></button>
            </div>
            <p v-if="projectDesc" class="small res-desc pre-line">{{ projectDesc }}</p>
            <div class="env-chips">
              <span class="muted small">{{ t('环境：') }}</span>
              <span v-for="e in envList" :key="e.id" class="env-chip" :class="{ current: e.id === scope.environment }" :title="e.id">
                <span class="env-dot" :class="envColorOf(e.color)"></span>{{ e.name }}<Icon v-if="e.isolated" name="lock" :size="11" />
              </span>
            </div>
            <p class="muted small res-desc">{{ t('一套 SimpleOps Agent 只管一个项目，项目下可以有多个环境（例如开发、测试、生产）。切换环境用左侧栏。') }}</p>
          </div>
        </div>
      </section>

      <section v-if="active === 'hosts'" class="block" role="tabpanel">
        <div class="tab-bar">
          <HelpTip :text="resourceHelp.hosts" />
          <ListTools
            v-if="hostList.total"
            v-model:query="hostList.query"
            :view="hostList.view"
            :total="hostList.total"
            :matched="hostList.matched"
            :placeholder="t('搜索名字、地址、角色、标签…')"
            @update:view="hostList.setView"
          />
          <span v-else class="spacer"></span>
          <button class="small" :disabled="!writable" @click="editor = { mode: 'add', kind: 'host' }"><Icon name="plus" :size="13" /> {{ t('新增服务器') }}</button>
        </div>
        <div v-if="!hostList.total" class="card empty-row">
          <span class="muted">{{ t('还没有登记服务器。') }}</span>
        </div>
        <div v-else-if="!hostList.matched" class="card empty-row"><span class="muted">{{ t('没有匹配的服务器。') }}</span></div>
        <div v-else-if="hostList.view === 'list'" class="card table-card">
          <table class="res-table">
            <thead>
              <tr>
                <th>{{ t('名称') }}</th>
                <th>{{ t('地址') }}</th>
                <th>{{ t('SSH 账号') }}</th>
                <th>{{ t('角色') }}</th>
                <th>{{ t('说明') }}</th>
                <th class="ops"></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="h in hostList.shown" :key="h.ref">
                <td class="name-cell"><strong>{{ h.name }}</strong> <code class="muted">{{ h.id }}</code></td>
                <td class="nowrap"><code>{{ h.address }}:{{ h.ssh_port }}</code></td>
                <td class="nowrap">{{ h.ssh_user }}</td>
                <td><span v-for="r in h.roles ?? []" :key="r" class="badge role">{{ r }}</span></td>
                <td class="desc" :title="h.description || undefined">{{ h.description }}</td>
                <td class="ops">
                  <button class="icon" :title="t('搬到别的环境')" :disabled="!writable" @click="moving = h.id"><Icon name="arrow-right" /></button>
                  <button class="icon" :title="t('编辑')" :disabled="!writable" @click="edit('host', h.id)"><Icon name="edit" /></button>
                  <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="remove('host', h.id, t('服务器'))"><Icon name="trash" /></button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-else class="res-grid">
          <div v-for="h in hostList.shown" :key="h.ref" class="card res-card">
            <div class="res-head">
              <div class="res-title">
                <Icon name="server" :size="14" class="muted" />
                <strong>{{ h.name }}</strong>
                <code class="muted">{{ h.id }}</code>
              </div>
              <button class="icon" :title="t('搬到别的环境')" :disabled="!writable" @click="moving = h.id"><Icon name="arrow-right" /></button>
              <button class="icon" :title="t('编辑')" :disabled="!writable" @click="edit('host', h.id)"><Icon name="edit" /></button>
              <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="remove('host', h.id, t('服务器'))"><Icon name="trash" /></button>
            </div>
            <div v-if="h.roles?.length" class="res-tags"><span v-for="r in h.roles" :key="r" class="badge">{{ r }}</span></div>
            <div v-if="h.description" class="muted small res-desc">{{ h.description }}</div>
            <dl class="res-fields">
              <dt>{{ t('地址') }}</dt><dd><code>{{ h.address }}:{{ h.ssh_port }}</code></dd>
              <dt>{{ t('SSH 账号') }}</dt><dd>{{ h.ssh_user }}</dd>
              <template v-if="labels(h.prometheus_labels)">
                <dt>{{ t('Prometheus 标签') }}</dt><dd><code class="small">{{ labels(h.prometheus_labels) }}</code></dd>
              </template>
              <template v-if="labels(h.log_labels)">
                <dt>{{ t('日志标签') }}</dt><dd><code class="small">{{ labels(h.log_labels) }}</code></dd>
              </template>
            </dl>
          </div>
        </div>
        <ListPager :page="hostList.page" :page-count="hostList.pageCount" :matched="hostList.matched" @update:page="(p) => setPage(hostList, p)" />
      </section>

      <section v-if="active === 'middlewares'" class="block" role="tabpanel">
        <div class="tab-bar">
          <HelpTip :text="resourceHelp.middlewares" />
          <ListTools
            v-if="middlewareList.total"
            v-model:query="middlewareList.query"
            :view="middlewareList.view"
            :total="middlewareList.total"
            :matched="middlewareList.matched"
            :placeholder="t('搜索名字、类型、地址…')"
            @update:view="middlewareList.setView"
          />
          <span v-else class="spacer"></span>
          <button class="small" :disabled="!writable" @click="editor = { mode: 'add', kind: 'middleware' }"><Icon name="plus" :size="13" /> {{ t('新增中间件') }}</button>
        </div>
        <div v-if="!middlewareList.total" class="card empty-row">
          <span class="muted">{{ t('还没有登记中间件。') }}</span>
        </div>
        <div v-else-if="!middlewareList.matched" class="card empty-row"><span class="muted">{{ t('没有匹配的中间件。') }}</span></div>
        <div v-else-if="middlewareList.view === 'list'" class="card table-card">
          <table class="res-table">
            <thead>
              <tr>
                <th>{{ t('名称') }}</th>
                <th>{{ t('类型') }}</th>
                <th>{{ t('地址') }}</th>
                <th>{{ t('Agent 怎么访问') }}</th>
                <th class="ops"></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in middlewareList.shown" :key="m.ref">
                <td class="name-cell" :title="m.description || undefined"><strong>{{ m.name }}</strong> <code class="muted">{{ m.id }}</code></td>
                <td class="nowrap"><span class="badge">{{ m.type }}</span></td>
                <td class="url-cell" :title="m.url || undefined"><a v-if="m.url" :href="m.url" @click="onLink($event, m.url)" @contextmenu="showContextMenu($event, linkMenu(m.url))">{{ m.url }}</a></td>
                <td>{{ tbAccess(m.access) }}<span v-if="m.username" class="muted small">{{ t('（账号 {username}）', { username: m.username }) }}</span></td>
                <td class="ops">
                  <button class="icon" :title="t('编辑')" :disabled="!writable" @click="edit('middleware', m.id)"><Icon name="edit" /></button>
                  <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="remove('middleware', m.id, t('中间件'))"><Icon name="trash" /></button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-else class="res-grid">
          <div v-for="m in middlewareList.shown" :key="m.ref" class="card res-card">
            <div class="res-head">
              <div class="res-title">
                <strong>{{ m.name }}</strong>
                <code class="muted">{{ m.id }}</code>
              </div>
              <button class="icon" :title="t('编辑')" :disabled="!writable" @click="edit('middleware', m.id)"><Icon name="edit" /></button>
              <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="remove('middleware', m.id, t('中间件'))"><Icon name="trash" /></button>
            </div>
            <div class="res-tags"><span class="badge">{{ m.type }}</span></div>
            <div v-if="m.description" class="muted small res-desc">{{ m.description }}</div>
            <dl class="res-fields">
              <template v-if="m.url">
                <dt>{{ t('地址') }}</dt>
                <dd><a :href="m.url" @click="onLink($event, m.url)" @contextmenu="showContextMenu($event, linkMenu(m.url))">{{ m.url }}</a></dd>
              </template>
              <dt>{{ t('Agent 怎么访问') }}</dt><dd>{{ tbAccess(m.access) }}<span v-if="m.username" class="muted small">{{ t('（账号 {username}）', { username: m.username }) }}</span></dd>
            </dl>
          </div>
        </div>
        <ListPager :page="middlewareList.page" :page-count="middlewareList.pageCount" :matched="middlewareList.matched" @update:page="(p) => setPage(middlewareList, p)" />
      </section>

      <section v-if="active === 'builtins'" class="block" role="tabpanel">
        <div class="tab-bar">
          <HelpTip :text="resourceHelp.builtins" />
          <span class="muted small">{{ t('Agent 自带的只读工具，开关只对这个环境生效。') }}</span>
        </div>
        <div class="card builtins">
          <div v-for="tool in builtins" :key="tool.name" class="builtin">
            <div class="text">
              <div class="name">
                {{ tb(tool.label) }} <code class="muted">{{ tool.name }}</code>
                <span v-if="tool.locked" class="badge"><Icon name="key" :size="11" /> {{ t('基础工具') }}</span>
                <HelpTip v-if="tool.locked" :text="t('不能停用：{v}', { v: tb(tool.locked_reason) })" :label="t('为什么不能停用')" />
              </div>
              <div class="muted small">{{ tb(tool.description) }}</div>
              <div v-if="toolUses(tool.name)" class="small uses" :class="{ warn: toolUses(tool.name)?.warn }">
                {{ toolUses(tool.name)?.text }}
              </div>
            </div>
            <Switch
              :model-value="tool.enabled"
              :disabled="tool.locked || saving === tool.name"
              :label="t('{label}开关', { label: tb(tool.label) })"
              @update:model-value="(v) => toggle('builtin_tool', tool.name, v, tb(tool.label))"
            />
          </div>
          <div v-if="!builtins.length" class="builtin muted">{{ capsError ? t('读取失败') : t('读取中…') }}</div>
        </div>
      </section>

      <section v-if="active === 'mcp'" class="block" role="tabpanel">
        <div class="tab-bar">
          <HelpTip :text="resourceHelp.mcp" />
          <ListTools
            v-if="mcpList.total"
            v-model:query="mcpList.query"
            :view="mcpList.view"
            :total="mcpList.total"
            :matched="mcpList.matched"
            :placeholder="t('搜索名字、工具名…')"
            @update:view="mcpList.setView"
          />
          <span v-else class="spacer"></span>
          <button v-if="mcpServers.length" class="small" :disabled="probing" @click="loadCapabilities(true)">
            <Icon name="refresh" :size="13" /> {{ probing ? t('检查中…') : t('检查连接') }}
          </button>
          <button class="small" :disabled="!writable" @click="editor = { mode: 'add', kind: 'mcp_server' }">
            <Icon name="plus" :size="13" /> {{ t('新增 MCP 接入') }}
          </button>
        </div>
        <p v-if="capsError" class="banner error">{{ t('读取开关状态失败：{capsError}', { capsError }) }}</p>
        <div v-if="!mcpList.total" class="card empty-row">
          <span class="muted">{{ t('这个环境还没有 MCP 接入。') }}</span>
        </div>
        <div v-else-if="!mcpList.matched" class="card empty-row"><span class="muted">{{ t('没有匹配的 MCP 接入。') }}</span></div>
        <McpCards
          v-else
          :servers="mcpList.shown"
          :switches="mcpSwitches"
          :writable="writable"
          :saving="saving"
          :view="mcpList.view"
          @toggle="toggle"
          @edit="(id) => edit('mcp_server', id)"
          @remove="(id) => remove('mcp_server', id, t('MCP 接入'))"
        />
        <ListPager :page="mcpList.page" :page-count="mcpList.pageCount" :matched="mcpList.matched" @update:page="(p) => setPage(mcpList, p)" />
      </section>

      <section v-if="active === 'alerts'" class="block" role="tabpanel">
        <div class="tab-bar">
          <HelpTip :text="resourceHelp.alertSources" />
          <ListTools
            v-if="alertList.total"
            v-model:query="alertList.query"
            :view="alertList.view"
            :total="alertList.total"
            :matched="alertList.matched"
            :placeholder="t('搜索名字、格式、推送地址…')"
            @update:view="alertList.setView"
          />
          <span v-else class="spacer"></span>
          <button class="small" :disabled="!writable" @click="editor = { mode: 'add', kind: 'alert_source' }"><Icon name="plus" :size="13" /> {{ t('新增告警来源') }}</button>
        </div>
        <div v-if="!alertList.total" class="card empty-row">
          <span class="muted">{{ t('这个环境还没有告警来源，监控告警进不来。') }}</span>
        </div>
        <div v-else-if="!alertList.matched" class="card empty-row"><span class="muted">{{ t('没有匹配的告警来源。') }}</span></div>
        <AlertSources
          v-else
          :sources="alertList.shown"
          :writable="writable"
          :view="alertList.view"
          @edit="(id) => edit('alert_source', id)"
          @remove="(id) => remove('alert_source', id, t('告警来源'))"
        />
        <ListPager :page="alertList.page" :page-count="alertList.pageCount" :matched="alertList.matched" @update:page="(p) => setPage(alertList, p)" />
      </section>

      <p class="muted small foot">{{ t('登记文件：') }}<code>{{ inventoryPath }}</code></p>
    </div>

    <ResourceEditor
      v-if="editor"
      :mode="editor.mode"
      :kind="editor.kind"
      :id="editor.id"
      :initial="editor.initial"
      :project-id="scope.project_id"
      :environment="scope.environment"
      :middlewares="middlewares.map((m) => ({ id: m.id, name: m.name, type: m.type, url: m.url }))"
      :timezone="scope.timezone"
      :env-ids="envList.map((e) => e.id)"
      @close="editor = null"
      @saved="afterChange"
    />
    <CredentialManager v-if="showCredentials" @close="showCredentials = false" />
    <MoveHostDialog v-if="moving" :scope="scope" :host-id="moving" @close="moving = ''" @moved="moving = ''; afterChange()" />
  </div>
</template>

<style scoped>
.env-chips { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; margin: 8px 0 4px; }
.env-chip { display: inline-flex; align-items: center; gap: 5px; font-size: 12.5px; padding: 2px 9px; border-radius: 999px; background: var(--color-surface-2); }
.env-chip.current { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 600; }
.pre-line { white-space: pre-line; }
.head { gap: 8px; margin-bottom: 8px; flex-wrap: wrap; }
.head h2 { white-space: nowrap; margin: 0; }
.scope-chip { margin-left: 6px; font-size: 12.5px; padding: 2px 10px; border-radius: 999px; background: var(--color-accent-soft); color: var(--color-accent); white-space: nowrap; }
.res-tabs { position: sticky; top: -28px; z-index: 3; background: var(--color-bg); padding-top: 6px; flex-wrap: wrap; } /* -28px = .page 上内边距，吸顶时贴住可视区顶边，后面滚动的内容不会从上方露出 */
.res-tabs button { display: inline-flex; align-items: center; gap: 6px; }
.tab-count { font-size: 11px; font-weight: 400; color: var(--color-text-muted); background: var(--color-surface-2); padding: 0 6px; border-radius: 999px; }
.tab-bar { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 12px; min-height: 32px; }
.foot { margin-top: 18px; }
.builtins { padding: 2px 16px; }
.builtin { display: flex; align-items: center; gap: 16px; padding: 11px 0; border-bottom: 1px solid var(--color-border); }
.builtin:last-child { border-bottom: none; }
.builtin .text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
.builtin .name { font-weight: 500; display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.builtin .name code { font-size: 12px; font-weight: 400; }
.badge { display: inline-flex; align-items: center; gap: 3px; }
.uses { color: var(--color-text-muted); }
.uses.warn { color: var(--color-empty); }
.kind-label { font-size: 11.5px; color: var(--color-text-muted); border: 1px solid var(--color-border); border-radius: 4px; padding: 0 5px; }
.env-notify { margin-top: 10px; padding-top: 10px; border-top: 1px solid var(--color-border); }
.res-grid.scopes { grid-template-columns: minmax(0, 2fr) minmax(0, 1fr); }
@media (max-width: 900px) { .res-grid.scopes { grid-template-columns: 1fr; } }
.env-colors { display: flex; gap: 4px; align-items: center; flex-wrap: wrap; }
.swatch { display: inline-flex; align-items: center; justify-content: center; width: 22px; height: 22px; padding: 0; border-radius: 50%; border: 1px solid transparent; background: none; }
.swatch .env-dot { width: 10px; height: 10px; }
.swatch.on { border-color: var(--color-accent); box-shadow: 0 0 0 2px var(--color-accent-soft); }
.swatch:not(:disabled):hover { border-color: var(--color-border-strong); }
.small-select { padding: 2px 6px; font-size: 13px; }
</style>
