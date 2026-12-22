<!--
  服务器的表单（首次使用引导第 2 步和资源管理“新增 / 修改服务器”共用；JSON 留作高级模式）：
    1. 名称、地址、端口、登录账号（默认 simpleops_ro）；
    2. 怎么登录：让 Agent 生成钥匙（推荐，页面上只显示公钥）/ 用已有的凭据 / 粘贴私钥（存进凭据保管处，之后看不到）；
       生成钥匙后给出一条建只读账号的命令，由那台机器的管理员用 root 运行（Agent 不会自己建账号）；
    3. 测试连接：先拿主机指纹给人核对（防止连到冒充的机器），核对后用只读账号跑几条查看命令，
       成功时显示“连上了：simpleops-01，已运行 23 天，负载 0.4”，失败时说清楚哪一步不通、怎么办。
  父组件保存时调用 build() 拿到登记 JSON；tested 表示测试连接通过了（引导里必须通过才能往下走）。
  表单不管的字段（Prometheus 标签、日志标签等）原样保留。
-->
<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { createKeypair, getOnboarding, listCredentials, probeHost, probeHostKey, putCredential } from '../../api/endpoints'
import type { Credential, GeneratedKeypair, HostItem, HostProbeResult, ProbeProblem } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import { probeProblemText } from './probeText'

const props = defineProps<{
  mode: 'add' | 'update'
  initial?: HostItem
  /** 新增时预先填好的值（引导里：名称 = 这台机器的主机名，地址 127.0.0.1） */
  defaults?: Partial<Pick<HostItem, 'id' | 'name' | 'address'>>
  /** 精简模式（引导里）：不显示说明 */
  compact?: boolean
}>()
const emit = defineEmits<{ tested: [result: HostProbeResult] }>()

const KNOWN = ['id', 'name', 'address', 'description', 'ssh']
const LOCAL = ['127.0.0.1', 'localhost', '::1']

type AuthMode = 'generate' | 'existing' | 'paste'
const form = reactive({
  id: '', name: '', address: '', port: 22, user: 'simpleops_ro', description: '',
  authMode: 'generate' as AuthMode,
  authMethod: 'private_key' as 'private_key' | 'password',
  credentialRef: '',
  fingerprint: '',
  sshExtra: {} as Record<string, unknown>,
  extra: {} as Record<string, unknown>,
})
const idTouched = ref(props.mode === 'update')
const credentials = ref<Credential[]>([])
const keypair = ref<GeneratedKeypair | null>(null)
const pasted = ref('')
const busy = ref<'' | 'keypair' | 'paste' | 'probe'>('')
const script = ref('/usr/share/simpleops-agent/deploy/add-readonly-account.sh')
const agentAddresses = ref<string[]>([])

/** 测试连接的进度：拿指纹 → 等人核对 → 登录 → 成功 / 失败 */
const probe = reactive({
  phase: 'idle' as 'idle' | 'confirm' | 'ok' | 'fail',
  hostKey: null as { fingerprint: string; type: string } | null,
  result: null as HostProbeResult | null,
  problem: null as ProbeProblem | null,
  showDetail: false,
})

/** 核对指纹时在那台机器上看哪个文件：和这次协商出来的主机钥匙类型对应 */
const hostKeyFile = computed(() => {
  const type = probe.hostKey?.type ?? ''
  if (type.includes('ed25519')) return '/etc/ssh/ssh_host_ed25519_key.pub'
  if (type.includes('ecdsa')) return '/etc/ssh/ssh_host_ecdsa_key.pub'
  if (type.includes('rsa')) return '/etc/ssh/ssh_host_rsa_key.pub'
  return '/etc/ssh/ssh_host_*_key.pub'
})
const tested = computed(() => probe.phase === 'ok')

function load(item: HostItem) {
  form.id = item.id ?? ''
  form.name = item.name ?? ''
  form.address = item.address ?? ''
  form.description = item.description ?? ''
  form.port = item.ssh?.port || 22
  form.user = item.ssh?.user ?? 'simpleops_ro'
  form.authMethod = item.ssh?.auth_method === 'password' ? 'password' : 'private_key'
  form.credentialRef = item.ssh?.credential_ref ?? ''
  form.fingerprint = item.ssh?.host_key_fingerprint ?? ''
  form.authMode = form.credentialRef ? 'existing' : 'generate'
  const { port, user, auth_method, credential_ref, host_key_fingerprint, ...sshRest } = item.ssh ?? ({} as HostItem['ssh'])
  void port; void user; void auth_method; void credential_ref; void host_key_fingerprint
  form.sshExtra = sshRest
  form.extra = Object.fromEntries(Object.entries(item).filter(([k]) => !KNOWN.includes(k)))
}

if (props.initial) load(props.initial)
else {
  form.name = props.defaults?.name ?? ''
  form.address = props.defaults?.address ?? ''
  form.id = props.defaults?.id ?? slug(form.name)
}

/** 名称 → ID：小写字母、数字和 - _ .（新增时跟着名称变，手动改过就不再跟） */
function slug(name: string) {
  const s = name.toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/^[-._]+|[-._]+$/g, '').slice(0, 63)
  return s || 'server-1'
}
watch(() => form.name, (name) => {
  if (!idTouched.value) form.id = slug(name)
})
// 地址、端口、账号、凭据变了：之前的测试结果不算数了
watch(() => [form.address, form.port, form.user, form.credentialRef, form.authMethod], () => {
  if (probe.phase !== 'idle') resetProbe()
})

onMounted(async () => {
  try {
    credentials.value = (await listCredentials()).credentials
  } catch {
    /* 读不到凭据列表时只能生成或粘贴 */
  }
  try {
    const info = await getOnboarding()
    script.value = info.readonly_script || script.value
    agentAddresses.value = info.local_addresses ?? []
  } catch {
    /* 用默认的脚本位置 */
  }
})

const isLocal = computed(() => LOCAL.includes(form.address.trim()))
const userFlag = computed(() => (form.user && form.user !== 'simpleops_ro' ? `--user ${form.user} ` : ''))

/** 建只读账号的命令：这台机器直接运行脚本；别的服务器先把脚本拷过去，只允许从 Agent 这台机器登录 */
const command = computed(() => {
  if (!keypair.value) return ''
  const key = keypair.value.public_key
  if (isLocal.value) return `sudo bash ${script.value} ${userFlag.value}${key}`
  const target = `root@${form.address.trim() || t('服务器地址')}`
  const from = agentAddresses.value[0] ?? t('Agent这台机器的IP')
  const scpPort = form.port && form.port !== 22 ? `-P ${form.port} ` : ''
  const sshPort = form.port && form.port !== 22 ? `-p ${form.port} ` : ''
  return `scp ${scpPort}${script.value} ${target}:/tmp/\nssh -t ${sshPort}${target} sudo bash /tmp/add-readonly-account.sh --from ${from} ${userFlag.value}${key}`
})

async function generate() {
  busy.value = 'keypair'
  try {
    keypair.value = await createKeypair()
    form.credentialRef = keypair.value.ref
    form.authMethod = 'private_key'
    credentials.value = (await listCredentials().catch(() => ({ credentials: credentials.value }))).credentials
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = ''
  }
}

async function savePasted() {
  const value = pasted.value.trim()
  if (!value) return
  busy.value = 'paste'
  try {
    const name = `ssh-${form.id || 'server'}-${Date.now().toString(36)}`
    const saved = await putCredential(name, value)
    pasted.value = '' // 私钥交出去以后页面上不再留着
    form.credentialRef = saved.ref
    form.authMethod = 'private_key'
    credentials.value = (await listCredentials().catch(() => ({ credentials: credentials.value }))).credentials
    form.authMode = 'existing'
    toast(t('私钥已存进凭据保管处（之后看不到内容）'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = ''
  }
}

function resetProbe() {
  probe.phase = 'idle'
  probe.hostKey = null
  probe.result = null
  probe.problem = null
  probe.showDetail = false
}

/** 测试连接第一步：拿指纹。和已登记的指纹一样就不用再核对 */
async function startProbe() {
  resetProbe()
  if (!form.address.trim()) {
    probe.phase = 'fail'
    probe.problem = { code: 'input', message: t('请填写地址') }
    return
  }
  if (!form.credentialRef) {
    probe.phase = 'fail'
    probe.problem = { code: 'no_credential', message: t('还没有钥匙：先生成一把，或者选一个已有的凭据') }
    return
  }
  busy.value = 'probe'
  try {
    const r = await probeHostKey(form.address.trim(), form.port || 22)
    if (!r.ok || !r.host_key) {
      probe.phase = 'fail'
      probe.problem = r.problem ?? null
      return
    }
    probe.hostKey = r.host_key
    if (form.fingerprint && form.fingerprint === r.host_key.fingerprint) await login()
    else probe.phase = 'confirm'
  } catch (e) {
    probe.phase = 'fail'
    probe.problem = { code: 'request', message: (e as Error).message }
  } finally {
    busy.value = ''
  }
}

/** 测试连接第二步：人核对过指纹，用只读账号登录跑查看命令 */
async function login() {
  if (!probe.hostKey) return
  if (!form.credentialRef) {
    probe.phase = 'fail'
    probe.problem = { code: 'no_credential', message: t('还没有钥匙：先生成一把，或者选一个已有的凭据') }
    return
  }
  form.fingerprint = probe.hostKey.fingerprint
  busy.value = 'probe'
  try {
    const r = await probeHost(build())
    if (r.ok && r.result) {
      probe.phase = 'ok'
      probe.result = r.result
      emit('tested', r.result)
    } else {
      probe.phase = 'fail'
      probe.problem = r.problem ?? null
    }
  } catch (e) {
    probe.phase = 'fail'
    probe.problem = { code: 'request', message: (e as Error).message }
  } finally {
    busy.value = ''
  }
}

/** “连上了：simpleops-01，已运行 23 天，负载 0.4” */
const successText = computed(() => {
  const r = probe.result
  if (!r) return ''
  const days = Math.floor(r.uptime_seconds / 86400)
  const hours = Math.floor(r.uptime_seconds / 3600)
  const uptime = r.uptime_seconds
    ? days >= 1
      ? t('已运行 {n} 天', { n: days })
      : t('已运行 {n} 小时', { n: Math.max(hours, 0) })
    : r.uptime_text || ''
  const load = r.uptime_seconds ? t('负载 {load}', { load: r.load1.toFixed(2).replace(/\.?0+$/, '') || '0' }) : ''
  return t('连上了：{host}', { host: r.hostname || form.name }) + [uptime, load].filter(Boolean).map((s) => t('，') + s).join('')
})

async function copy(text: string) {
  if (await copyText(text)) toast(t('已复制'))
}

/** 交给父组件保存的登记 JSON */
function build(): HostItem {
  const ssh: HostItem['ssh'] = {
    ...form.sshExtra,
    port: form.port || 22,
    user: form.user.trim(),
    auth_method: form.authMethod,
    credential_ref: form.credentialRef,
  }
  if (form.fingerprint) ssh.host_key_fingerprint = form.fingerprint
  const item: HostItem = { ...form.extra, id: form.id.trim(), name: form.name.trim(), address: form.address.trim(), ssh }
  if (form.description.trim()) item.description = form.description.trim()
  return item
}

defineExpose({ build, tested })
</script>

<template>
  <div class="host-form">
    <div class="grid">
      <label class="field">
        <span>{{ t('名称') }}</span>
        <input v-model="form.name" maxlength="60" :placeholder="t('例如 web-01')" />
      </label>
      <label class="field">
        <span>{{ t('ID') }}</span>
        <input v-model="form.id" :disabled="mode === 'update'" maxlength="63" @input="idTouched = true" />
      </label>
      <label class="field">
        <span>{{ t('主机地址') }}</span>
        <input v-model="form.address" :placeholder="t('IP 或域名')" />
      </label>
      <label class="field port">
        <span>{{ t('SSH 端口') }}</span>
        <input v-model.number="form.port" type="number" min="1" max="65535" />
      </label>
      <label class="field">
        <span>{{ t('登录账号') }}</span>
        <input v-model="form.user" maxlength="32" />
      </label>
    </div>
    <label v-if="!compact" class="field">
      <span>{{ t('说明（可选）') }}</span>
      <input v-model="form.description" maxlength="200" :placeholder="t('例如 Nginx + 应用服务，CentOS 7')" />
    </label>

    <div class="field">
      <span>{{ t('怎么登录') }}</span>
      <div class="modes">
        <button class="chip" :class="{ active: form.authMode === 'generate' }" @click="form.authMode = 'generate'">{{ t('让 Agent 生成钥匙（推荐）') }}</button>
        <button class="chip" :class="{ active: form.authMode === 'existing' }" @click="form.authMode = 'existing'">{{ t('用已有的凭据') }}</button>
        <button class="chip" :class="{ active: form.authMode === 'paste' }" @click="form.authMode = 'paste'">{{ t('粘贴私钥') }}</button>
      </div>
    </div>

    <div v-if="form.authMode === 'generate'" class="panel">
      <template v-if="!keypair">
        <p class="muted small">{{ t('Agent 生成一把钥匙：私钥只存在服务器上，页面上只显示公钥。然后在那台机器上建一个只读账号，把公钥交给它。') }}</p>
        <button class="primary" :disabled="busy !== ''" @click="generate"><Icon name="key" :size="14" /> {{ busy === 'keypair' ? t('生成中…') : t('生成钥匙') }}</button>
      </template>
      <template v-else>
        <p class="step-title">{{ t('① 在{where}上用 root 运行这条命令，建只读账号 {user}：', { where: isLocal ? t('这台机器') : t('那台服务器'), user: form.user || 'simpleops_ro' }) }}</p>
        <div class="cmd">
          <pre>{{ command }}</pre>
          <button class="icon" :title="t('复制')" @click="copy(command)"><Icon name="copy" :size="14" /></button>
        </div>
        <p class="muted small">
          {{ t('账号没有密码、没有 sudo，只能用这把钥匙从 Agent 这台机器登录；脚本做了什么可以先看一眼：') }}<code>{{ script }}</code>
        </p>
        <details class="small">
          <summary>{{ t('只看公钥') }}</summary>
          <div class="cmd"><pre>{{ keypair.public_key }}</pre><button class="icon" :title="t('复制')" @click="copy(keypair.public_key)"><Icon name="copy" :size="14" /></button></div>
        </details>
        <p class="step-title">{{ t('② 运行完点下面的“测试连接”。') }}</p>
      </template>
    </div>

    <div v-else-if="form.authMode === 'existing'" class="panel">
      <div class="grid two">
        <label class="field">
          <span>{{ t('凭据') }}</span>
          <select v-model="form.credentialRef">
            <option value="">{{ t('选择…') }}</option>
            <option v-for="c in credentials" :key="c.ref" :value="c.ref">{{ c.name }}</option>
            <option v-if="form.credentialRef && !credentials.some((c) => c.ref === form.credentialRef)" :value="form.credentialRef">{{ form.credentialRef }}</option>
          </select>
        </label>
        <label class="field">
          <span>{{ t('凭据是') }}</span>
          <select v-model="form.authMethod">
            <option value="private_key">{{ t('私钥') }}</option>
            <option value="password">{{ t('密码') }}</option>
          </select>
        </label>
      </div>
    </div>

    <div v-else class="panel">
      <p class="muted small">{{ t('已有的私钥（不能带密码短语）：存进凭据保管处，之后谁都看不到内容。') }}</p>
      <textarea v-model="pasted" class="code" rows="4" spellcheck="false" autocomplete="off" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"></textarea>
      <button :disabled="busy !== '' || !pasted.trim()" @click="savePasted">{{ busy === 'paste' ? t('保存中…') : t('存进凭据保管处') }}</button>
    </div>

    <div class="probe">
      <button :disabled="busy !== ''" @click="startProbe"><Icon name="refresh" :size="14" /> {{ busy === 'probe' ? t('测试中…') : t('测试连接') }}</button>

      <div v-if="probe.phase === 'confirm' && probe.hostKey" class="banner confirm">
        <p>{{ t('这台机器的主机指纹（{type}）：', { type: probe.hostKey.type }) }}<code>{{ probe.hostKey.fingerprint }}</code></p>
        <p class="muted small">
          {{ t('核对一下，防止连到冒充的机器：在那台机器上运行') }} <code>ssh-keygen -lf {{ hostKeyFile }}</code>{{ t('，看两边是不是一样。') }}
        </p>
        <div class="row">
          <button class="primary small" :disabled="busy !== ''" @click="login">{{ t('一样，继续') }}</button>
          <button class="small" @click="resetProbe">{{ t('不一样，先停下') }}</button>
        </div>
      </div>

      <div v-else-if="probe.phase === 'ok'" class="banner ok-banner">
        <Icon name="check" :size="15" /> {{ successText }}
        <!-- 账号能提权时红字警告：SimpleOps 这一侧的规则只是第二道门，真正可靠的只读要靠系统账号本身 -->
        <div v-if="probe.result?.root || probe.result?.power_groups?.length" class="account-danger">
          <strong v-if="probe.result?.root">{{ t('登录账号是 root，能改动这台机器上的任何东西。') }}</strong>
          <strong v-else>{{ t('登录账号在 {groups} 组里，能用 sudo 提权或等同 root。', { groups: (probe.result?.power_groups ?? []).join(', ') }) }}</strong>
          <p class="small">{{ t('SimpleOps 只放行查看命令、危险命令一律拒绝，但这只是第二道门。请换成专门建的系统级只读账号（不是 root，不在 sudo、wheel、docker 等组里），做法见使用手册“安全与数据去向”一章。') }}</p>
        </div>
      </div>

      <div v-else-if="probe.phase === 'fail' && probe.problem" class="banner error">
        <strong>{{ probeProblemText(probe.problem, { address: form.address, port: form.port, user: form.user }).message }}</strong>
        <p v-if="probeProblemText(probe.problem, { address: form.address, port: form.port, user: form.user }).hint" class="small">
          {{ probeProblemText(probe.problem, { address: form.address, port: form.port, user: form.user }).hint }}
        </p>
        <button v-if="probe.problem.detail" class="plain small" @click="probe.showDetail = !probe.showDetail">{{ probe.showDetail ? t('收起原始错误') : t('原始错误') }}</button>
        <pre v-if="probe.showDetail" class="detail small">{{ probe.problem.detail }}</pre>
      </div>
    </div>
  </div>
</template>

<style scoped>
.host-form { display: flex; flex-direction: column; gap: 10px; }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px 12px; }
.grid.two { grid-template-columns: 2fr 1fr; }
.field { display: flex; flex-direction: column; gap: 5px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.field.port input { max-width: 120px; }
.modes { display: flex; gap: 6px; flex-wrap: wrap; }
.chip { padding: 4px 12px; border-radius: 999px; font-size: 12.5px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
.panel { display: flex; flex-direction: column; gap: 8px; padding: 12px 14px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); background: var(--color-surface-2); }
.panel p { margin: 0; }
.panel > button { align-self: flex-start; }
.step-title { font-size: 13px; }
.cmd { display: flex; align-items: flex-start; gap: 6px; background: var(--color-code-bg); border-radius: var(--radius-sm); padding: 8px 6px 8px 10px; }
.cmd pre { flex: 1; margin: 0; white-space: pre-wrap; word-break: break-all; font-size: 12px; }
details summary { cursor: pointer; color: var(--color-text-muted); }
details .cmd { margin-top: 6px; }
.probe { display: flex; flex-direction: column; gap: 8px; }
.probe > button { align-self: flex-start; }
.banner { margin: 0; }
.banner p { margin: 4px 0 0; }
.confirm .row { display: flex; gap: 8px; margin-top: 8px; }
.ok-banner { display: block; border-color: var(--color-ok); }
.ok-banner :deep(.icon) { color: var(--color-ok); vertical-align: -2px; }
.warn { color: var(--color-empty); }
.account-danger { margin-top: 8px; padding: 8px 10px; border: 1px solid var(--color-error); border-radius: var(--radius-sm); color: var(--color-error); }
.account-danger p { margin: 4px 0 0; }
.detail { white-space: pre-wrap; word-break: break-all; margin: 6px 0 0; }
@media (max-width: 640px) { .grid { grid-template-columns: 1fr; } }
</style>
