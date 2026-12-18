<!--
  资源编辑弹窗：用 JSON 新增或修改一个资源，或者编辑完整的登记文件。
    - 新增时先选种类，点“示例”把模板填进编辑框，改成实际的值再保存；
    - 保存前后端会完整校验，有问题时把所有问题列在下面，什么都不会改；
    - 凭据只能写引用（file: 或 env:），私钥、令牌请先在“凭据”里交给 Agent。
  MCP 服务默认用表单（McpServerForm）：选模板、选凭据、连接后勾选工具；“JSON（高级）”切回编辑框，两边可以来回切。
  服务器也默认用表单（HostForm）：生成钥匙、给出建只读账号的命令、测试连接（先核对主机指纹）。
  项目和环境也默认用表单（ScopeForm）：名字、ID、时区、色点、说明，表单不管的字段原样保留。
  Prometheus 在 JSON 编辑框下面有“测试连接”（查一次 up，看有多少监控对象、几个 down）。
  Prometheus 和日志来源（loki）下面还有“证据链接”：点常见写法把 link_template 填进编辑框，
  “试打开”用编辑框里的登记生成一条示例链接，让管理员用只读账号点开确认（设计见 docs/design/03“证据链接”）。
  没有统一的“新增资源”：资源管理每一栏有自己的“新增…”按钮，打开时种类已经定好，不再显示种类切换。
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { changeInventory, previewMiddlewareLink, probeMiddleware, replaceInventory } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import type { HostItem, MCPServerItem, MiddlewareLinkPreview, MiddlewareProbeResponse, ResourceKind } from '../../api/types'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { kinds, pretty } from './examples'
import HostForm from './HostForm.vue'
import McpServerForm from './McpServerForm.vue'
import { linkProblemText, promProblemText } from './probeText'
import ScopeForm from './ScopeForm.vue'

const props = defineProps<{
  mode: 'add' | 'update' | 'document'
  kind?: ResourceKind
  projectId: string
  environment: string
  id?: string // update 时：要修改的资源 ID
  initial?: string // update / document 时：现有的 JSON
  // MCP 表单里“对应的中间件”下拉框用；type、url（给人打开的地址）给“证据链接”的常见写法填 Grafana 地址
  middlewares?: { id: string; name: string; type?: string; url?: string }[]
  timezone?: string // 新增环境时默认的时区（当前环境的）
  envIds?: string[] // 项目里已有的环境 ID（新增环境时查重）
}>()
const emit = defineEmits<{ close: []; saved: [] }>()

const kind = ref<ResourceKind>(props.kind ?? 'host')
const text = ref(props.initial ?? pretty(kinds[kind.value].examples[0].value))
const dirty = ref(false)
const saving = ref(false)
const error = ref('')
const problems = ref<string[]>([])
const showFields = ref(false)

const info = computed(() => kinds[kind.value])
// —— MCP 服务、服务器：表单 / JSON 两种编辑方式 ——
const isMcp = computed(() => kind.value === 'mcp_server' && props.mode !== 'document')
const isHost = computed(() => kind.value === 'host' && props.mode !== 'document')
const isScope = computed(() => (kind.value === 'project' || kind.value === 'environment') && props.mode !== 'document')
const hasForm = computed(() => isMcp.value || isHost.value || isScope.value)
const view = ref<'form' | 'json'>('form')
const useForm = computed(() => hasForm.value && view.value === 'form')
const mcpForm = ref<InstanceType<typeof McpServerForm> | null>(null)
const hostForm = ref<InstanceType<typeof HostForm> | null>(null)
const scopeForm = ref<InstanceType<typeof ScopeForm> | null>(null)
const formKey = ref(0)
const formInitial = ref<(MCPServerItem & HostItem) | undefined>(props.mode === 'update' && props.initial ? JSON.parse(props.initial) : undefined)

/** 表单里现在的登记 JSON */
function formItem(): unknown {
  if (isMcp.value) return mcpForm.value?.build()
  if (isScope.value) return scopeForm.value?.build()
  return hostForm.value?.build()
}

function switchView(next: 'form' | 'json') {
  if (next === view.value) return
  if (next === 'json') {
    const item = formItem()
    if (item) text.value = pretty(item)
    dirty.value = true
  } else {
    if (parseError.value) {
      error.value = t('JSON 格式错误，先改好再切回表单：{value}', { value: parseError.value })
      return
    }
    formInitial.value = JSON.parse(text.value)
    formKey.value++
  }
  error.value = ''
  view.value = next
}
const title = computed(() => {
  if (props.mode === 'document') return t('编辑完整的资源登记（JSON）')
  return `${props.mode === 'add' ? t('新增') : t('修改')}${info.value.label}`
})
const where = computed(() => {
  if (props.mode === 'document') return ''
  if (info.value.where === 'environment') return t('位置：项目 {projectId} / 环境 {environment}', { projectId: props.projectId, environment: props.environment })
  if (info.value.where === 'project') return t('位置：项目 {projectId}', { projectId: props.projectId })
  return t('位置：新的项目')
})

/** 实时检查 JSON 格式，给出第一处错误 */
const parseError = computed(() => {
  try {
    JSON.parse(text.value)
    return ''
  } catch (e) {
    return (e as Error).message
  }
})

// 新增时切换种类：编辑框没改过就换成新种类的第一个示例。
watch(kind, (value) => {
  if (props.mode === 'add' && !dirty.value) text.value = pretty(kinds[value].examples[0].value)
  if (value === 'mcp_server' || value === 'host') {
    view.value = 'form'
    formInitial.value = undefined
    formKey.value++
  }
})

// —— Prometheus：JSON 编辑框下面的“测试连接” ——
const promItem = computed(() => {
  if (kind.value !== 'middleware' || props.mode === 'document' || parseError.value) return null
  const item = JSON.parse(text.value)
  return item && item.type === 'prometheus' ? (item as Record<string, unknown>) : null
})
const promTesting = ref(false)
const promResult = ref<MiddlewareProbeResponse | null>(null)
watch(text, () => (promResult.value = null))
async function testPrometheus() {
  if (!promItem.value) return
  promTesting.value = true
  promResult.value = null
  try {
    promResult.value = await probeMiddleware(promItem.value)
  } catch (e) {
    promResult.value = { ok: false, problem: { code: 'request', message: (e as Error).message } }
  } finally {
    promTesting.value = false
  }
}

// —— Prometheus、日志来源：证据链接（link_template 的常见写法 + 试打开）——
/** 有证据链接的中间件类型：prometheus 和日志来源（和后端 BuiltinQuery 一致） */
const linkTypes = ['prometheus', 'loki']
const linkItem = computed(() => {
  if (kind.value !== 'middleware' || props.mode === 'document' || parseError.value) return null
  const item = JSON.parse(text.value)
  return item && typeof item === 'object' && linkTypes.includes(item.type) ? (item as Record<string, unknown>) : null
})

/** 去掉末尾的斜杠 */
const trimSlash = (url: string) => url.replace(/\/+$/, '')

/** Grafana 给人打开的地址：grafana_link 指向的那个，没有就用本环境第一个 Grafana，都没登记就用示例地址 */
function grafanaBase(item: Record<string, unknown>): string {
  const linked = (item.grafana_link as { grafana_id?: string } | undefined)?.grafana_id
  const list = props.middlewares ?? []
  const grafana = list.find((m) => m.id === linked && m.type === 'grafana') ?? list.find((m) => m.type === 'grafana')
  return trimSlash(grafana?.url || 'https://grafana.example.com')
}

/**
 * link_template 的常见写法：
 *   - Grafana 查询看板：SimpleOps 附带的看板（examples/grafana/，uid simpleops-query / simpleops-logs），只读角色能看；
 *   - Prometheus 自带页面（3.x 的 /query；2.x 把 /query 换成 /graph），Prometheus 本身只读。
 */
const linkPresets = computed(() => {
  const item = linkItem.value
  if (!item) return []
  const isProm = item.type === 'prometheus'
  const uid = isProm ? 'simpleops-query' : 'simpleops-logs'
  const presets = [
    { label: t('Grafana 查询看板（只读角色能看）'), value: `${grafanaBase(item)}/d/${uid}/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}` },
  ]
  if (isProm) {
    const base = trimSlash(String(item.browser_url || item.url || 'http://prometheus.example.com:9090'))
    presets.push({ label: t('Prometheus 自带页面'), value: `${base}/query?g0.expr={query}&g0.tab=graph&g0.range_input={range_s}s&g0.end_input={to}` })
  }
  return presets
})

/** 把一种写法填进编辑框的 link_template（其它字段不动） */
function useLinkPreset(value: string) {
  if (!linkItem.value) return
  text.value = pretty({ ...linkItem.value, link_template: value })
  dirty.value = true
}

const linkTesting = ref(false)
const linkResult = ref<MiddlewareLinkPreview | null>(null)
watch(text, () => (linkResult.value = null))
async function tryLink() {
  if (!linkItem.value) return
  linkTesting.value = true
  linkResult.value = null
  try {
    linkResult.value = await previewMiddlewareLink(linkItem.value, props.projectId, props.environment)
  } catch (e) {
    linkResult.value = { ok: false, problem: { code: 'request', message: (e as Error).message } }
  } finally {
    linkTesting.value = false
  }
}

function useExample(value: unknown) {
  if (dirty.value && !window.confirm(t('用示例替换编辑框里的内容？'))) return
  text.value = pretty(value)
  dirty.value = false
}

function format() {
  if (!parseError.value) text.value = pretty(JSON.parse(text.value))
}

const errorBox = ref<HTMLElement | null>(null)

async function save() {
  error.value = ''
  problems.value = []
  if (!useForm.value && parseError.value) {
    error.value = t('JSON 格式错误：{value}', { value: parseError.value })
    return
  }
  if (useForm.value && isHost.value && !hostForm.value?.tested && !window.confirm(t('还没有测试连接成功，仍然保存？'))) return
  if (useForm.value && isScope.value && scopeForm.value?.problems.length) {
    error.value = scopeForm.value.problems[0]
    return
  }
  saving.value = true
  try {
    if (props.mode === 'document') {
      await replaceInventory(text.value)
    } else {
      await changeInventory({
        op: props.mode,
        kind: kind.value,
        project_id: props.projectId,
        environment: props.environment,
        id: props.id,
        item: useForm.value ? formItem() : JSON.parse(text.value),
      })
    }
    emit('saved')
  } catch (e) {
    error.value = (e as Error).message
    problems.value = e instanceof ApiError ? e.problems : []
    // 问题列表在编辑框下面，弹窗内容较长时可能看不到，滚过去让用户一眼看到原因。
    await nextTick()
    errorBox.value?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="title" width="860px" @close="emit('close')">
    <p v-if="where" class="muted small">{{ where }}</p>

    <div v-if="hasForm" class="views">
      <button :class="{ active: view === 'form' }" @click="switchView('form')">{{ t('表单') }}</button>
      <button :class="{ active: view === 'json' }" @click="switchView('json')">{{ t('JSON（高级）') }}</button>
    </div>
    <HostForm
      v-if="useForm && isHost"
      ref="hostForm"
      :key="`host-${formKey}`"
      :mode="mode === 'update' ? 'update' : 'add'"
      :initial="formInitial"
    />
    <ScopeForm
      v-if="useForm && isScope"
      ref="scopeForm"
      :key="`scope-${formKey}`"
      :kind="kind === 'project' ? 'project' : 'environment'"
      :mode="mode === 'update' ? 'update' : 'add'"
      :initial="formInitial as Record<string, unknown> | undefined"
      :default-timezone="timezone"
      :taken-ids="envIds"
    />
    <McpServerForm
      v-if="useForm && isMcp"
      ref="mcpForm"
      :key="formKey"
      :mode="mode === 'update' ? 'update' : 'add'"
      :initial="formInitial"
      :middlewares="middlewares"
    />

    <template v-if="!useForm">
    <div v-if="mode !== 'document'" class="examples">
      <span class="muted small">{{ t('示例：') }}</span>
      <button v-for="ex in info.examples" :key="ex.label" class="small chip" @click="useExample(ex.value)">{{ ex.label }}</button>
      <span class="spacer"></span>
      <button class="plain small" @click="showFields = !showFields">
        <Icon :name="showFields ? 'chevron-down' : 'chevron-right'" :size="13" /> {{ t('字段说明') }}
      </button>
    </div>
    <table v-if="showFields && mode !== 'document'" class="fields">
      <tr v-for="[field, desc] in info.fields" :key="field"><td><code>{{ field }}</code></td><td>{{ desc }}</td></tr>
    </table>

    <textarea v-model="text" class="code editor" spellcheck="false" @input="dirty = true"></textarea>
    <div class="status small">
      <span v-if="parseError" class="error-text">{{ t('JSON 格式错误：{parseError}', { parseError }) }}</span>
      <span v-else class="ok">{{ t('JSON 格式正确') }}</span>
      <span class="spacer"></span>
      <button class="plain small" :disabled="!!parseError" @click="format"><Icon name="code" :size="13" /> {{ t('格式化') }}</button>
    </div>
    <div v-if="promItem" class="prom-test">
      <button class="small" :disabled="promTesting" @click="testPrometheus"><Icon name="refresh" :size="13" /> {{ promTesting ? t('测试中…') : t('测试连接') }}</button>
      <span v-if="promResult?.ok" class="ok small">
        {{ t('连上了：{n} 个监控对象', { n: promResult.targets ?? 0 }) }}<template v-if="promResult.down">{{ t('，{n} 个是 down（{list}）', { n: promResult.down, list: (promResult.down_examples ?? []).join(t('、')) }) }}</template>
      </span>
      <span v-else-if="promResult?.problem" class="error-text small">
        {{ promProblemText(promResult.problem).message }}<template v-if="promProblemText(promResult.problem).hint"> — {{ promProblemText(promResult.problem).hint }}</template>
      </span>
    </div>
    <div v-if="linkItem" class="link-box">
      <p class="small">
        <strong>{{ t('证据链接') }}</strong>
        <span class="muted">{{ t('：证据旁边“在…中打开”的地址。要让只读的人也能看，就填 link_template，指向只读角色能打开的页面（Grafana 12 起 Explore 要 Editor 角色）。') }}</span>
      </p>
      <div class="examples">
        <span class="muted small">{{ t('常见写法：') }}</span>
        <button v-for="p in linkPresets" :key="p.label" class="small chip" @click="useLinkPreset(p.value)">{{ p.label }}</button>
        <span class="spacer"></span>
        <button class="small" :disabled="linkTesting" @click="tryLink"><Icon name="refresh" :size="13" /> {{ linkTesting ? t('生成中…') : t('试打开') }}</button>
      </div>
      <div v-if="linkResult?.ok" class="small link-result">
        <span class="ok">{{ t('用示例查询 {query}、最近 1 小时生成了链接，请用只读账号点开，看得到图表就对了：', { query: linkResult.query }) }}</span>
        <a :href="linkResult.link" target="_blank" rel="noopener noreferrer" class="link-url">{{ linkResult.link }}</a>
        <span v-if="linkResult.mode === 'explore'" class="error-text">{{ t('这是 Grafana Explore 链接：Grafana 12 起只有 Editor、Admin 能打开，只读角色（Viewer、匿名）会被转回首页。要让只读的人也能看，请用上面的“Grafana 查询看板”写法。') }}</span>
      </div>
      <p v-else-if="linkResult?.problem" class="error-text small">{{ linkProblemText(linkResult.problem) }}</p>
    </div>
    <p class="muted small tip">
      {{ t('凭据只写引用：') }}<code>file:/{{ t('路径') }}</code> {{ t('或') }} <code>env:{{ t('变量名') }}</code>{{ t('，不能写明文密码。私钥、令牌可以先在“凭据”里交给 Agent，再复制引用粘贴到这里。') }}
    </p>
    </template>

    <div v-if="error" ref="errorBox" class="banner error">
      <strong>{{ error }}</strong>
      <ul v-if="problems.length"><li v-for="p in problems" :key="p">{{ p }}</li></ul>
    </div>

    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="saving || (!useForm && !!parseError)" @click="save">{{ saving ? t('保存中……') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.views { display: flex; gap: 2px; margin: 4px 0 10px; border-bottom: 1px solid var(--color-border); }
.views button { border: none; border-bottom: 2px solid transparent; border-radius: 0; padding: 6px 12px; color: var(--color-text-muted); }
.views button.active { color: var(--color-text); border-bottom-color: var(--color-accent); font-weight: 500; }
.examples { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin: 8px 0; }
.chip { padding: 3px 10px; border-radius: 999px; font-size: 12px; }
.fields { font-size: 12.5px; margin-bottom: 8px; background: var(--color-surface-2); border-radius: var(--radius-sm); }
.fields td { padding: 5px 10px; }
.fields td:first-child { white-space: nowrap; width: 1%; }
.editor { width: 100%; height: min(42vh, 420px); min-height: 200px; resize: vertical; background: var(--color-code-bg); }
.status { display: flex; align-items: center; gap: 8px; margin-top: 4px; }
.ok { color: var(--color-ok); }
.tip { margin: 6px 0 10px; }
.banner ul { margin: 6px 0 0; padding-left: 20px; }
.prom-test { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 8px; }
.link-box { margin-top: 10px; padding: 8px 10px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
.link-box p { margin: 0 0 4px; }
.link-result { display: flex; flex-direction: column; gap: 4px; }
.link-url { word-break: break-all; }
</style>
