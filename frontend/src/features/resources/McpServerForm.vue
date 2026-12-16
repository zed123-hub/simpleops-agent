<!--
  MCP 接入的表单（资源编辑弹窗里“MCP 服务”默认用它，JSON 留作高级模式）：
    1. 新增时先选模板（GitHub、GitLab、Grafana……），常用的值自动填好；
    2. 填地址或程序路径，认证从下拉框选凭据（没有就在这里新增，令牌只存在服务端，页面看不到）；
       在“手动填写引用”的框里直接粘贴了令牌（不是 env:… / file:…）时，自动存成凭据并选中，不让明文留在登记里；
    3. 点“连接并列出工具”：后端用这份还没保存的登记试连一次，列出服务提供的全部工具，
       服务标注只读的默认勾上，会改东西的默认不勾；服务没有标注时按工具名猜，并提示请确认；
    4. 别人的知识库（RAGFlow、WeKnora、Onyx 等自带 MCP 检索的）勾“这是知识库”，选哪个工具是检索：
       Agent 回答问题时把它和自家知识库一起查、结果融合，检索工具不再单独给模型；
    5. 父组件保存时调用 build() 拿到登记 JSON，后端再完整校验一遍。
  表单不认识的字段原样保留（用 JSON 模式加的也不会丢）。
-->
<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { listCredentials, probeMCP, putCredential } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import type { Credential, MCPProbe, MCPProbedTool, MCPServerItem } from '../../api/types'
import { t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import CredentialManager from './CredentialManager.vue'
import { mcpFormHelp } from './help'
import { hintInfo, mcpTemplates, type MCPTemplate } from './mcpTemplates'

const props = defineProps<{
  mode: 'add' | 'update'
  initial?: MCPServerItem
  middlewares?: { id: string; name: string }[]
}>()

/** 表单直接管理的字段；其余字段放在 extra 里原样带回去 */
const KNOWN = ['id', 'name', 'description', 'middleware_id', 'transport', 'command', 'args', 'env', 'secret_env',
  'url', 'headers', 'secret_headers', 'allowed_tools', 'access', 'timeout_seconds', 'knowledge']
const MANUAL = '__manual__'

interface Row { name: string; value: string }
/** 一个要用凭据的请求头或环境变量：bearer 表示请求头的值是 "Bearer " + 凭据 */
interface SecretRow { name: string; bearer: boolean; ref: string; manual: boolean }

const form = reactive({
  id: '', name: '', description: '', middlewareId: '',
  transport: 'http' as 'http' | 'stdio',
  url: '', headers: [] as Row[], secretHeaders: [] as SecretRow[],
  command: '', args: '', env: [] as Row[], secretEnv: [] as SecretRow[],
  allowed: [] as string[], timeout: 30, access: '',
  extra: {} as Record<string, unknown>,
})
/** 这是知识库：检索工具、问题参数、条数参数、固定参数（JSON） */
const kb = reactive({ on: false, searchTool: '', queryArg: '', topKArg: '', extra: '' })
const template = ref<MCPTemplate | null>(null)
const credentials = ref<Credential[]>([])

const rows = (map?: Record<string, string>): Row[] => Object.entries(map ?? {}).map(([name, value]) => ({ name, value }))
const secretRows = (map: Record<string, string> | undefined, header: boolean): SecretRow[] =>
  Object.entries(map ?? {}).map(([name, raw]) => {
    const bearer = header && raw.startsWith('Bearer ')
    return { name, bearer, ref: bearer ? raw.slice(7) : raw, manual: false }
  })

/** 把一份登记填进表单 */
function load(item: MCPServerItem) {
  form.id = item.id ?? ''
  form.name = item.name ?? ''
  form.description = item.description ?? ''
  form.middlewareId = item.middleware_id ?? ''
  form.transport = item.transport === 'stdio' ? 'stdio' : 'http'
  form.url = item.url ?? ''
  form.headers = rows(item.headers)
  form.secretHeaders = secretRows(item.secret_headers, true)
  form.command = item.command ?? ''
  form.args = (item.args ?? []).join('\n')
  form.env = rows(item.env)
  form.secretEnv = secretRows(item.secret_env, false)
  form.allowed = [...(item.allowed_tools ?? [])]
  form.timeout = item.timeout_seconds ?? 30
  form.access = item.access ?? ''
  form.extra = Object.fromEntries(Object.entries(item).filter(([k]) => !KNOWN.includes(k)))
  const k = item.knowledge
  Object.assign(kb, {
    on: !!k,
    searchTool: k?.search_tool ?? '',
    queryArg: k?.query_arg ?? '',
    topKArg: k?.top_k_arg ?? '',
    extra: k?.extra_args && Object.keys(k.extra_args).length ? JSON.stringify(k.extra_args, null, 2) : '',
  })
}

/** 固定参数的 JSON 写错了：提示一行，保存时先不带（后端也会再查） */
const kbExtraError = computed(() => {
  if (!kb.extra.trim()) return ''
  try {
    const v = JSON.parse(kb.extra)
    return v && typeof v === 'object' && !Array.isArray(v) ? '' : t('要写成一个 JSON 对象，例如 {"dataset_ids": ["…"]}')
  } catch (e) {
    return (e as Error).message
  }
})

function useTemplate(tpl: MCPTemplate) {
  if (dirty.value && !window.confirm(t('用“{label}”模板替换现在填的内容？', { label: tpl.label }))) return
  load(tpl.value)
  if (tpl.secretName) {
    const row: SecretRow = { name: tpl.secretName, bearer: !!tpl.bearer, ref: '', manual: false }
    if (tpl.value.transport === 'http') form.secretHeaders = [row]
    else form.secretEnv = [row]
  }
  template.value = tpl
  probe.value = null
  probeError.value = ''
  dirty.value = false
}

const dirty = ref(false)
onMounted(async () => {
  if (props.initial) load(props.initial)
  else useTemplate(mcpTemplates.find((t) => t.key === 'http')!)
  template.value = null
  await refreshCredentials()
})

async function refreshCredentials() {
  try {
    credentials.value = (await listCredentials()).credentials
  } catch {
    credentials.value = []
  }
}

/** 下拉框里的凭据：已交给 Agent 的 + 这一行当前写着、但不在列表里的引用（env:… 或别处的文件） */
function credentialOptions(row: SecretRow) {
  const list = credentials.value.map((c) => ({ value: c.ref, label: c.name }))
  if (row.ref && !list.some((o) => o.value === row.ref)) list.unshift({ value: row.ref, label: t('当前：{ref}', { ref: row.ref }) })
  return list
}
function pickCredential(row: SecretRow, value: string) {
  if (value === MANUAL) row.manual = true
  else row.ref = value
  dirty.value = true
}

// —— 管理凭据和令牌（看谁在用、删掉不要的），关掉后刷新下拉框 ——
const managing = ref(false)
async function closeManager() {
  managing.value = false
  await refreshCredentials()
}

// —— 在表单里直接新增凭据（交给服务端保存，页面之后看不到内容） ——
const newCred = reactive({ open: false, name: '', value: '', saving: false, error: '', target: null as SecretRow | null })
function openNewCredential(row: SecretRow) {
  Object.assign(newCred, { open: true, name: suggestCredentialName(), value: '', error: '', target: row })
}
function suggestCredentialName() {
  const base = (form.id || 'mcp').replace(/[^A-Za-z0-9._-]/g, '-').replace(/^[^A-Za-z0-9]+/, '') || 'mcp'
  return `${base}-token`
}
async function saveNewCredential() {
  newCred.saving = true
  newCred.error = ''
  try {
    const info = await putCredential(newCred.name.trim(), newCred.value)
    await refreshCredentials()
    if (newCred.target) {
      newCred.target.ref = info.ref
      newCred.target.manual = false
    }
    newCred.open = false
    newCred.value = ''
    dirty.value = true
  } catch (e) {
    newCred.error = (e as Error).message
  } finally {
    newCred.saving = false
  }
}

// —— 手动填写引用的框里直接粘贴了令牌：自动存成凭据 ——
const storedNote = ref('')
const storeError = ref('')
let storing: Promise<void> | null = null

/** 不是 env:… / file:… 引用，那就是直接粘贴的令牌或密码 */
function looksPlain(ref: string) {
  const value = ref.trim()
  return value !== '' && !/^(env|file):/.test(value)
}

/** 凭据名不和已有的重名（同名会覆盖别处在用的凭据） */
function freeCredentialName() {
  const base = suggestCredentialName()
  const taken = new Set(credentials.value.map((c) => c.name))
  let name = base
  for (let i = 2; taken.has(name); i++) name = `${base}-${i}`
  return name
}

/**
 * 把手动框里直接粘贴的令牌存成凭据（只存在服务端）并选中，页面和登记里不再留着明文。
 * 认证请求头里粘贴的“Bearer xxx”会去掉 Bearer、勾上“前面加 Bearer”。框失去焦点和试连前都会调用，同一时间只跑一份。
 */
function storePlainSecrets(): Promise<void> {
  if (!storing) {
    storing = (async () => {
      storeError.value = ''
      const rows = [
        ...form.secretHeaders.map((row) => ({ row, header: true })),
        ...form.secretEnv.map((row) => ({ row, header: false })),
      ]
      for (const { row, header } of rows) {
        if (!row.manual || !looksPlain(row.ref)) continue
        let value = row.ref.trim()
        if (header && /^bearer\s+/i.test(value)) {
          value = value.replace(/^bearer\s+/i, '')
          row.bearer = true
        }
        const name = freeCredentialName()
        try {
          const info = await putCredential(name, value)
          await refreshCredentials()
          row.ref = info.ref
          row.manual = false
          storedNote.value = t('粘贴的令牌已存成凭据“{name}”并选中：只存在服务器上，页面之后看不到内容。', { name })
          dirty.value = true
        } catch (e) {
          storeError.value = t('粘贴的令牌没能存成凭据：{error}', { error: (e as Error).message })
        }
      }
    })().finally(() => {
      storing = null
    })
  }
  return storing
}

/** 组装登记 JSON（只带当前连接方式需要的字段，空的不带） */
function build(withTools = true): MCPServerItem {
  const pairs = (list: Row[]) => Object.fromEntries(list.filter((r) => r.name.trim()).map((r) => [r.name.trim(), r.value]))
  const secrets = (list: SecretRow[]) =>
    Object.fromEntries(list.filter((r) => r.name.trim() && r.ref.trim()).map((r) => [r.name.trim(), (r.bearer ? 'Bearer ' : '') + r.ref.trim()]))
  const item: MCPServerItem = { ...form.extra, id: form.id.trim(), name: form.name.trim(), transport: form.transport, allowed_tools: withTools ? [...form.allowed] : [] }
  if (form.description.trim()) item.description = form.description.trim()
  if (form.middlewareId) item.middleware_id = form.middlewareId
  if (form.transport === 'http') {
    item.url = form.url.trim()
    const headers = pairs(form.headers)
    const secretHeaders = secrets(form.secretHeaders)
    if (Object.keys(headers).length) item.headers = headers
    if (Object.keys(secretHeaders).length) item.secret_headers = secretHeaders
  } else {
    item.command = form.command.trim()
    const args = form.args.split('\n').map((s) => s.trim()).filter(Boolean)
    const env = pairs(form.env)
    const secretEnv = secrets(form.secretEnv)
    if (args.length) item.args = args
    if (Object.keys(env).length) item.env = env
    if (Object.keys(secretEnv).length) item.secret_env = secretEnv
  }
  if (form.access) item.access = form.access
  if (form.timeout > 0) item.timeout_seconds = Number(form.timeout)
  if (kb.on) {
    item.knowledge = { search_tool: kb.searchTool.trim() }
    if (kb.queryArg.trim()) item.knowledge.query_arg = kb.queryArg.trim()
    if (kb.topKArg.trim()) item.knowledge.top_k_arg = kb.topKArg.trim()
    if (kb.extra.trim() && !kbExtraError.value) item.knowledge.extra_args = JSON.parse(kb.extra)
  }
  return item
}

/** 勾上“这是知识库”时，检索工具默认选允许的工具里名字像检索的那个 */
function toggleKnowledge(on: boolean) {
  kb.on = on
  if (on && !kb.searchTool) kb.searchTool = form.allowed.find((n) => /search|retriev|query/i.test(n)) ?? form.allowed[0] ?? ''
}
defineExpose({ build })

// —— 连接并列出工具 ——
const probe = ref<MCPProbe | null>(null)
const probing = ref(false)
const probeError = ref('')
const probeProblems = ref<string[]>([])
const filter = ref('')

async function runProbe() {
  await storePlainSecrets()
  probing.value = true
  probeError.value = ''
  probeProblems.value = []
  try {
    const result = await probeMCP(build(false))
    probe.value = result
    // 新增时、或者还没选过工具时，按建议勾选；修改已有接入时保留原来的选择（可以点“按建议勾选”）
    if (props.mode === 'add' || !form.allowed.length) form.allowed = result.tools.filter((t) => t.suggested).map((t) => t.name)
  } catch (e) {
    probe.value = null
    probeError.value = (e as Error).message
    probeProblems.value = e instanceof ApiError ? e.problems : []
  } finally {
    probing.value = false
  }
}

/** 工具表：服务提供的（只读的排前面）+ 登记了但服务没有提供的（多半是名字写错或服务升级改了名） */
const toolRows = computed(() => {
  const order = ['read_only', 'name_read', 'modifies', 'name_other', 'destructive']
  const tools: (MCPProbedTool & { missing?: boolean })[] = [...(probe.value?.tools ?? [])].sort(
    (a, b) => order.indexOf(a.hint) - order.indexOf(b.hint),
  )
  if (probe.value) {
    for (const name of form.allowed) {
      if (!tools.some((t) => t.name === name)) tools.push({ name, hint: 'name_other', suggested: false, missing: true })
    }
  }
  const q = filter.value.trim().toLowerCase()
  return q ? tools.filter((t) => `${t.name} ${t.title ?? ''} ${t.description ?? ''}`.toLowerCase().includes(q)) : tools
})
const risky = computed(() =>
  (probe.value?.tools ?? []).filter((t) => !t.suggested && form.allowed.includes(t.name)).map((t) => t.name),
)
function toggleTool(name: string, on: boolean) {
  form.allowed = on ? [...form.allowed, name] : form.allowed.filter((n) => n !== name)
  dirty.value = true
}
function selectSuggested() {
  form.allowed = (probe.value?.tools ?? []).filter((t) => t.suggested).map((t) => t.name)
}

// 手动填写工具名（连不上、或者想先登记再说时用）
const manualOpen = ref(false)
const manualText = computed({
  get: () => form.allowed.join('\n'),
  set: (v: string) => {
    form.allowed = [...new Set(v.split(/[\n,，、\s]+/).map((s) => s.trim()).filter(Boolean))]
  },
})
</script>

<template>
  <div class="mcp-form" @input="dirty = true">
    <div v-if="mode === 'add'" class="templates">
      <span class="muted small">{{ t('从模板开始：') }}</span>
      <button v-for="tpl in mcpTemplates" :key="tpl.key" class="small chip" :class="{ active: template?.key === tpl.key }" @click="useTemplate(tpl)">{{ tpl.label }}</button>
    </div>
    <details v-if="template" class="template-steps">
      <summary>{{ t('查看配置步骤（{label}）', { label: template.label }) }}</summary>
      <p class="small">{{ template.hint }}</p>
    </details>

    <div class="grid">
      <label class="field"><span>{{ t('标识') }} <HelpTip :text="mcpFormHelp.id" /></span><input v-model="form.id" :disabled="mode === 'update'" :placeholder="t('例如 github')" /></label>
      <label class="field"><span>{{ t('名称') }}</span><input v-model="form.name" :placeholder="t('例如 GitHub')" /></label>
    </div>
    <label class="field"><span>{{ t('说明') }} <HelpTip :text="mcpFormHelp.description" /></span><input v-model="form.description" :placeholder="t('例如 查 Grafana 仪表盘和告警规则')" /></label>
    <label v-if="middlewares?.length" class="field">
      <span>{{ t('对应的中间件') }} <HelpTip :text="mcpFormHelp.middleware" /></span>
      <select v-model="form.middlewareId">
        <option value="">{{ t('不关联') }}</option>
        <option v-for="m in middlewares" :key="m.id" :value="m.id">{{ t('{name}（{id}）', { name: m.name, id: m.id }) }}</option>
      </select>
    </label>

    <div class="field">
      <span>{{ t('连接方式') }} <HelpTip :text="mcpFormHelp.transport" /></span>
      <div class="seg">
        <button type="button" :class="{ active: form.transport === 'http' }" @click="form.transport = 'http'">{{ t('HTTP（已在运行的服务）') }}</button>
        <button type="button" :class="{ active: form.transport === 'stdio' }" @click="form.transport = 'stdio'">{{ t('本机程序（stdio）') }}</button>
      </div>
    </div>

    <template v-if="form.transport === 'http'">
      <label class="field"><span>{{ t('地址') }} <HelpTip :text="mcpFormHelp.url" /></span><input v-model="form.url" class="mono" placeholder="https://…/mcp" /></label>
      <div class="field">
        <span>{{ t('认证') }} <HelpTip :text="mcpFormHelp.secretHeaders" /></span>
        <div v-for="(row, i) in form.secretHeaders" :key="'sh' + i" class="secret-row">
          <input v-model="row.name" class="mono name" :placeholder="t('请求头，例如 Authorization')" />
          <label class="check inline"><input v-model="row.bearer" type="checkbox" /> {{ t('前面加 Bearer') }}</label>
          <select v-if="!row.manual" :value="row.ref" class="cred" @change="pickCredential(row, ($event.target as HTMLSelectElement).value)">
            <option value="" disabled>{{ t('选择凭据…') }}</option>
            <option v-for="o in credentialOptions(row)" :key="o.value" :value="o.value">{{ o.label }}</option>
            <option :value="MANUAL">{{ t('手动填写（env:… / file:…，或粘贴令牌）') }}</option>
          </select>
          <input v-else v-model="row.ref" class="mono cred" :placeholder="t('env:变量名、file:/路径，或直接粘贴令牌')" @change="storePlainSecrets" />
          <button type="button" class="plain small" @click="openNewCredential(row)"><Icon name="plus" :size="13" /> {{ t('新增凭据') }}</button>
          <button type="button" class="icon" :title="t('去掉')" @click="form.secretHeaders.splice(i, 1)"><Icon name="x" :size="13" /></button>
        </div>
        <div class="row-actions">
          <button type="button" class="plain small add" @click="form.secretHeaders.push({ name: 'Authorization', bearer: true, ref: '', manual: false })">
            <Icon name="plus" :size="13" /> {{ t('加一个认证请求头') }}
          </button>
          <button type="button" class="plain small add" @click="managing = true"><Icon name="key" :size="13" /> {{ t('管理凭据和令牌') }}</button>
        </div>
      </div>
      <div class="field">
        <span>{{ t('其他请求头') }} <HelpTip :text="mcpFormHelp.headers" /></span>
        <div v-for="(row, i) in form.headers" :key="'h' + i" class="pair-row">
          <input v-model="row.name" class="mono" :placeholder="t('名字，例如 X-MCP-Toolsets')" />
          <input v-model="row.value" class="mono" :placeholder="t('值')" />
          <button type="button" class="icon" :title="t('去掉')" @click="form.headers.splice(i, 1)"><Icon name="x" :size="13" /></button>
        </div>
        <button type="button" class="plain small add" @click="form.headers.push({ name: '', value: '' })"><Icon name="plus" :size="13" /> {{ t('加一个请求头') }}</button>
      </div>
    </template>

    <template v-else>
      <label class="field"><span>{{ t('程序路径') }} <HelpTip :text="mcpFormHelp.command" /></span><input v-model="form.command" class="mono" placeholder="/usr/local/bin/…" /></label>
      <label class="field"><span>{{ t('启动参数') }} <HelpTip :text="mcpFormHelp.args" /></span><textarea v-model="form.args" class="mono args" rows="2" placeholder="--disable-write"></textarea></label>
      <div class="field">
        <span>{{ t('环境变量') }} <HelpTip :text="mcpFormHelp.env" /></span>
        <div v-for="(row, i) in form.env" :key="'e' + i" class="pair-row">
          <input v-model="row.name" class="mono" :placeholder="t('变量名')" />
          <input v-model="row.value" class="mono" :placeholder="t('值')" />
          <button type="button" class="icon" :title="t('去掉')" @click="form.env.splice(i, 1)"><Icon name="x" :size="13" /></button>
        </div>
        <button type="button" class="plain small add" @click="form.env.push({ name: '', value: '' })"><Icon name="plus" :size="13" /> {{ t('加一个变量') }}</button>
      </div>
      <div class="field">
        <span>{{ t('敏感环境变量') }} <HelpTip :text="mcpFormHelp.secretEnv" /></span>
        <div v-for="(row, i) in form.secretEnv" :key="'se' + i" class="secret-row">
          <input v-model="row.name" class="mono name" :placeholder="t('变量名')" />
          <select v-if="!row.manual" :value="row.ref" class="cred" @change="pickCredential(row, ($event.target as HTMLSelectElement).value)">
            <option value="" disabled>{{ t('选择凭据…') }}</option>
            <option v-for="o in credentialOptions(row)" :key="o.value" :value="o.value">{{ o.label }}</option>
            <option :value="MANUAL">{{ t('手动填写（env:… / file:…，或粘贴令牌）') }}</option>
          </select>
          <input v-else v-model="row.ref" class="mono cred" :placeholder="t('env:变量名、file:/路径，或直接粘贴令牌')" @change="storePlainSecrets" />
          <button type="button" class="plain small" @click="openNewCredential(row)"><Icon name="plus" :size="13" /> {{ t('新增凭据') }}</button>
          <button type="button" class="icon" :title="t('去掉')" @click="form.secretEnv.splice(i, 1)"><Icon name="x" :size="13" /></button>
        </div>
        <div class="row-actions">
          <button type="button" class="plain small add" @click="form.secretEnv.push({ name: '', bearer: false, ref: '', manual: false })">
            <Icon name="plus" :size="13" /> {{ t('加一个敏感变量') }}
          </button>
          <button type="button" class="plain small add" @click="managing = true"><Icon name="key" :size="13" /> {{ t('管理凭据和令牌') }}</button>
        </div>
      </div>
    </template>

    <div v-if="newCred.open" class="new-cred">
      <strong class="small">{{ t('新增凭据') }} <HelpTip :text="mcpFormHelp.newCredential" /></strong>
      <div class="pair-row">
        <input v-model="newCred.name" class="mono" :placeholder="t('名字，例如 github-token')" />
        <input v-model="newCred.value" type="password" autocomplete="new-password" :placeholder="t('令牌本身（不用带 Bearer）')" />
        <button type="button" class="primary small" :disabled="newCred.saving || !newCred.name.trim() || !newCred.value" @click="saveNewCredential">
          {{ newCred.saving ? t('保存中…') : t('保存并选用') }}
        </button>
        <button type="button" class="small" @click="newCred.open = false">{{ t('取消') }}</button>
      </div>
      <p v-if="newCred.error" class="error-text small">{{ newCred.error }}</p>
    </div>
    <CredentialManager v-if="managing" @close="closeManager" />
    <p v-if="storedNote" class="muted small">{{ storedNote }}</p>
    <p v-if="storeError" class="error-text small">{{ storeError }}</p>

    <div class="grid">
      <label class="field"><span>{{ t('单次调用超时（秒）') }}<HelpTip :text="mcpFormHelp.timeout" /></span><input v-model.number="form.timeout" type="number" min="1" max="300" /></label>
      <div class="field"><span>{{ t('权限') }} <HelpTip :text="mcpFormHelp.access" /></span><div class="readonly-note">{{ t('只读') }}</div></div>
    </div>

    <section class="tools">
      <div class="tools-head">
        <strong>{{ t('允许 Agent 调用的工具') }}</strong>
        <HelpTip :text="mcpFormHelp.tools" />
        <span class="muted small">{{ t('已选 {n} 个', { n: form.allowed.length }) }}</span>
        <span class="spacer"></span>
        <button type="button" class="primary small" :disabled="probing" @click="runProbe">
          <Icon name="refresh" :size="13" /> {{ probing ? t('连接中…') : probe ? t('重新连接') : t('连接并列出工具') }}
        </button>
      </div>
      <div v-if="probeError" class="banner error small">
        <strong>{{ probeError }}</strong>
        <ul v-if="probeProblems.length"><li v-for="p in probeProblems" :key="p">{{ p }}</li></ul>
      </div>

      <template v-if="probe">
        <p class="muted small">
          {{ probe.server ? t('连上了：{server}，共 {n} 个工具。', { server: probe.server, n: probe.tools.length }) : t('连上了，共 {n} 个工具。', { n: probe.tools.length }) }}
          <template v-if="probe.annotated">{{ t('服务给工具标了只读 / 会改东西，已按标注默认勾选只读的。') }}</template>
          <template v-else>{{ t('服务没有给工具标注，下面是按工具名猜的，请看说明确认。') }}</template>
          <a href="#" @click.prevent="selectSuggested">{{ t('按建议勾选') }}</a> · <a href="#" @click.prevent="form.allowed = []">{{ t('全不选') }}</a>
        </p>
        <p v-if="probe.notice === 'own_knowledge'" class="banner small">
          {{ t('这是 SimpleOps 自家的知识库平台。推荐在“设定 › 知识库”里接：每个环境查哪个库可以选，来源能看原件和版本，复盘草稿也能发布进去。') }}
          {{ t('在这里按通用 MCP 接只能检索：勾“这是知识库”，检索工具选 search，在“每次都带上的参数”里写上 project 和 environment（知识库平台上的项目和环境库 ID），不然只查项目通用库。两种方式都接，会查到重复的结果。') }}
        </p>
        <input v-if="probe.tools.length > 12" v-model="filter" class="filter" :placeholder="t('筛选工具（名字或说明）')" />
        <div class="tool-list">
          <label v-for="tool in toolRows" :key="tool.name" class="tool" :class="{ off: !form.allowed.includes(tool.name) }">
            <input type="checkbox" :checked="form.allowed.includes(tool.name)" @change="toggleTool(tool.name, ($event.target as HTMLInputElement).checked)" />
            <span class="tool-main">
              <code>{{ tool.name }}</code>
              <span v-if="tool.missing" class="badge error" :title="t('登记了，但服务这次没有提供：名字写错了，或者服务升级改了名')">{{ t('服务没有这个工具') }}</span>
              <span v-else class="badge" :class="hintInfo[tool.hint]?.cls" :title="hintInfo[tool.hint]?.title">{{ hintInfo[tool.hint]?.label }}</span>
              <span v-if="tool.title" class="muted small">{{ tool.title }}</span>
              <span v-if="tool.description" class="desc small muted">{{ tool.description }}</span>
            </span>
          </label>
        </div>
        <p v-if="risky.length" class="banner warn small">
          {{ t('勾选了 {n} 个可能会改东西的工具（{names}）。Agent 只按只读接入使用 MCP，请确认它们确实不会改东西，并让项目方给只读的令牌兜底。', { n: risky.length, names: risky.join(t('、')) }) }}
        </p>
      </template>

      <button type="button" class="plain small" @click="manualOpen = !manualOpen">
        <Icon :name="manualOpen ? 'chevron-down' : 'chevron-right'" :size="13" /> {{ t('手动填写工具名') }}
      </button>
      <textarea v-if="manualOpen" v-model="manualText" class="mono manual" rows="4" :placeholder="t('每行一个工具名，例如 get_file_contents')"></textarea>
    </section>

    <section class="kb">
      <label class="check">
        <input type="checkbox" :checked="kb.on" @change="toggleKnowledge(($event.target as HTMLInputElement).checked)" />
        <strong>{{ t('这是知识库') }}</strong>
        <HelpTip :text="mcpFormHelp.knowledge" />
      </label>
      <template v-if="kb.on">
        <div class="grid">
          <label class="field">
            <span>{{ t('检索工具') }} <HelpTip :text="mcpFormHelp.knowledgeTool" /></span>
            <select v-model="kb.searchTool">
              <option value="" disabled>{{ t('从允许的工具里选…') }}</option>
              <option v-for="name in form.allowed" :key="name" :value="name">{{ name }}</option>
            </select>
          </label>
          <label class="field">
            <span>{{ t('问题放在哪个参数') }} <HelpTip :text="mcpFormHelp.knowledgeQuery" /></span>
            <input v-model="kb.queryArg" class="mono" placeholder="query" />
          </label>
          <label class="field">
            <span>{{ t('条数参数（可选）') }} <HelpTip :text="mcpFormHelp.knowledgeTopK" /></span>
            <input v-model="kb.topKArg" class="mono" placeholder="top_k" />
          </label>
        </div>
        <label class="field">
          <span>{{ t('每次都带上的参数（JSON，可选）') }} <HelpTip :text="mcpFormHelp.knowledgeExtra" /></span>
          <textarea v-model="kb.extra" class="mono args" rows="3" placeholder='{"dataset_ids": ["…"]}'></textarea>
        </label>
        <p v-if="kbExtraError" class="error-text small">{{ kbExtraError }}</p>
        <p v-if="!form.allowed.length" class="muted small">{{ t('先连接并勾选允许的工具，再选哪个是检索。') }}</p>
      </template>
    </section>
  </div>
</template>

<style scoped>
.templates { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-bottom: 8px; }
.chip { padding: 3px 10px; border-radius: 999px; font-size: 12px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
/* 模板的配置步骤：默认折叠，需要时点开 */
.template-steps { margin: 6px 0 2px; font-size: 13px; }
.template-steps summary { cursor: pointer; color: var(--color-accent); width: fit-content; }
.template-steps p { margin: 6px 0 0; padding: 8px 12px; line-height: 1.65; white-space: pre-line; background: var(--color-surface-2); border-radius: var(--radius-sm); }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.mono { font-family: var(--font-mono); font-size: 12.5px; }
.seg { display: flex; gap: 4px; padding: 3px; background: var(--color-surface-2); border-radius: var(--radius); width: fit-content; }
.seg button { border-color: transparent; padding: 4px 12px; }
.seg button.active { background: var(--color-surface); box-shadow: var(--shadow); font-weight: 500; }
.secret-row, .pair-row { display: flex; align-items: center; gap: 6px; margin-bottom: 6px; }
.secret-row .name { width: 200px; flex: none; }
.secret-row .cred { flex: 1; min-width: 160px; }
.pair-row input { flex: 1; }
.check.inline { margin: 0; white-space: nowrap; color: var(--color-text-muted); }
.add { align-self: flex-start; }
.row-actions { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.args { resize: vertical; }
.new-cred { margin-top: 10px; padding: 10px 12px; border: 1px dashed var(--color-border-strong); border-radius: var(--radius-sm); display: flex; flex-direction: column; gap: 6px; }
.readonly-note { padding: 7px 0; color: var(--color-text-muted); }
.tools { margin-top: 16px; padding-top: 12px; border-top: 1px solid var(--color-border); display: flex; flex-direction: column; gap: 6px; }
.tools-head { display: flex; align-items: center; gap: 10px; }
.filter { margin: 2px 0; }
.tool-list { max-height: 300px; overflow: auto; border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
.tool { display: flex; align-items: flex-start; gap: 8px; padding: 6px 10px; border-bottom: 1px solid var(--color-border); cursor: pointer; }
.tool:last-child { border-bottom: none; }
.tool input { width: auto; margin-top: 3px; }
.tool.off code { color: var(--color-text-muted); }
.tool-main { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; min-width: 0; }
.tool-main .desc { flex-basis: 100%; line-height: 1.5; }
.banner.warn { color: var(--color-empty); }
.manual { width: 100%; resize: vertical; }
.kb { margin-top: 14px; padding-top: 12px; border-top: 1px solid var(--color-border); display: flex; flex-direction: column; gap: 6px; }
.kb .check { display: flex; align-items: center; gap: 6px; margin: 0; }
.kb .check input { width: auto; }
.kb .grid { grid-template-columns: 1fr 1fr 1fr; }
.banner ul { margin: 6px 0 0; padding-left: 20px; }
</style>
