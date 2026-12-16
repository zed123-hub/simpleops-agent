<!--
  连接数据库（Agent 和知识库平台共用；后端见 internal/dbsetup、httpapi/setup_router.go）。

  程序和数据库是分开的：安装时不碰数据库，程序装好就能启动，处在“还没接数据库”的状态。
  这时打开网页先到这一页：
    1. 用默认管理员登录（账号表还不存在，只认初始账号密码 SimpleOps / SimpleOps）；
    2. 填数据库服务的地址、专属账号、密码 → 测试连接：库不存在就用这个账号建（Agent 建 simpleops，
       知识库平台建 simpleops_knowledge），再做启动自检、看库里有什么；
    3. 保存：地址加密记在程序的数据目录里，程序原地重启，用这个库建表，然后回到正常的登录页、首次引导。
  两个程序填同一个数据库服务的地址，就是同一个 PostgreSQL 里两个库；分开放就填不同的地址。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import logoUrl from '../../assets/brand/logo.png'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import { loadSetupInfo, type SetupInfo } from './setup'

interface Probe {
  ok: boolean
  connected: boolean
  target: string
  user: string
  server: string
  vector_version?: string
  created: boolean
  contents: 'empty' | 'ours' | 'other' | ''
  tables: number
  schema_current: number
  schema_latest: number
  problems: { level: 'fail' | 'warn'; message: string }[]
}

const props = defineProps<{ info: SetupInfo }>()
const emit = defineEmits<{ done: [] }>()

type Step = 'login' | 'form' | 'restarting'
const step = ref<Step>('login')
const token = ref('') // 只放在内存里：保存后程序重启，这个令牌就没用了
const error = ref('')
const busy = ref(false)

// 1. 登录
const username = ref('SimpleOps')
const password = ref('')

async function post<T>(path: string, body: unknown): Promise<T> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json' }
  if (token.value) headers.Authorization = `Bearer ${token.value}`
  const r = await fetch(path, { method: 'POST', headers, body: JSON.stringify(body) })
  const data = await r.json().catch(() => ({}))
  if (!r.ok) {
    if (data.probe) probe.value = data.probe as Probe
    if (r.status === 401 && step.value !== 'login') {
      step.value = 'login'
      token.value = ''
    }
    throw new Error(data.error ?? t('请求失败（HTTP {status}）', { status: r.status }))
  }
  return data as T
}

async function login() {
  if (!username.value.trim() || !password.value) {
    error.value = t('请填写用户名和密码')
    return
  }
  busy.value = true
  error.value = ''
  try {
    const r = await post<{ token: string }>('/api/v1/auth/login', { username: username.value.trim(), password: password.value })
    token.value = r.token
    password.value = ''
    step.value = 'form'
  } catch (e) {
    error.value = (e as Error).message
    password.value = ''
  } finally {
    busy.value = false
  }
}

// 2. 数据库地址
const mode = ref<'fields' | 'url'>('fields')
const form = ref({ host: '', port: 5432, database: '', user: '', password: '', sslmode: 'prefer', url: '' })
const probe = ref<Probe | null>(null)
const testing = ref(false)

function input() {
  if (mode.value === 'url') return { url: form.value.url.trim() }
  const f = form.value
  return { host: f.host.trim(), port: Number(f.port) || 5432, database: f.database.trim(), user: f.user.trim(), password: f.password, sslmode: f.sslmode }
}
// 改了地址，上次的测试结果就不算了
const tested = ref('')
const inputKey = computed(() => JSON.stringify([mode.value, input()]))
const canSave = computed(() => !!probe.value?.ok && tested.value === inputKey.value)

async function runTest() {
  testing.value = true
  error.value = ''
  probe.value = null
  try {
    probe.value = await post<Probe>('/api/v1/setup/test', input())
    tested.value = inputKey.value
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    testing.value = false
  }
}

async function save() {
  busy.value = true
  error.value = ''
  try {
    await post('/api/v1/setup/save', input())
    form.value.password = ''
    form.value.url = ''
    step.value = 'restarting'
    waitRestart()
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

// 3. 等程序重启：每秒问一次，/api/v1/setup 变成 404 就是用新库正常启动了
let timer: number | undefined
const waited = ref(0)
function waitRestart() {
  timer = window.setInterval(async () => {
    waited.value++
    try {
      const info = await loadSetupInfo()
      if (info === null) {
        window.clearInterval(timer)
        emit('done')
      }
    } catch {
      // 正在重启，连不上是正常的
    }
  }, 1000)
}
onBeforeUnmount(() => window.clearInterval(timer))

const productName = computed(() => (props.info.need_vector ? 'Knowledge' : 'Agent'))
const requirement = computed(() =>
  props.info.need_vector
    ? t('要求：PostgreSQL 15 以上，装好 pgvector 扩展。账号要能建库（没有建库权限就请 DBA 先建好库 {db}），pgvector 要由超级用户启用一次。', { db: props.info.database })
    : t('要求：PostgreSQL 15 以上。账号要能建库（没有建库权限就请 DBA 先建好库 {db}，账号是库的所有者）。', { db: props.info.database }),
)
</script>

<template>
  <div class="auth-page">
    <!-- 1. 登录 -->
    <form v-if="step === 'login'" class="auth-card" @submit.prevent="login">
      <div class="brand">
        <img class="logo" :src="logoUrl" alt="" />
        <strong>SimpleOps {{ productName }}</strong>
      </div>
      <h2>{{ t('连接数据库') }}</h2>
      <p class="muted small lead">{{ t('程序已经装好，还没有接数据库。先用默认管理员登录，再填数据库地址。') }}</p>
      <label class="field">
        <span>{{ t('用户名') }}</span>
        <input v-model="username" autocomplete="username" autocapitalize="off" spellcheck="false" maxlength="32" />
      </label>
      <label class="field">
        <span>{{ t('密码') }}</span>
        <input v-model="password" type="password" autocomplete="current-password" maxlength="200" autofocus />
      </label>
      <p v-if="error" class="error-text small" role="alert">{{ error }}</p>
      <button class="primary submit" type="submit" :disabled="busy">{{ busy ? t('登录中…') : t('登录') }}</button>
      <p class="muted small hint">{{ t('默认管理员：SimpleOps / SimpleOps。接好数据库后请尽快改密码。') }}</p>
    </form>

    <!-- 2. 填地址、测试、保存 -->
    <div v-else-if="step === 'form'" class="auth-card wide">
      <div class="brand">
        <img class="logo" :src="logoUrl" alt="" />
        <strong>SimpleOps {{ productName }}</strong>
        <span class="muted small">{{ info.version }}</span>
      </div>
      <h2>{{ t('连接数据库') }}</h2>
      <p class="muted small lead">
        {{ t('填数据库服务的地址和给 SimpleOps 的专属账号。程序会在这个数据库服务里建自己的库 {db}，再建表。', { db: info.database }) }}
      </p>

      <div class="seg">
        <button type="button" :class="{ active: mode === 'fields' }" @click="mode = 'fields'">{{ t('分项填写') }}</button>
        <button type="button" :class="{ active: mode === 'url' }" @click="mode = 'url'">{{ t('连接串') }}</button>
      </div>
      <div v-if="mode === 'fields'" class="grid">
        <label class="field"><span>{{ t('主机') }}</span><input v-model="form.host" :placeholder="t('IP、域名或数据库集群的 VIP')" autocomplete="off" /></label>
        <label class="field"><span>{{ t('端口') }}</span><input v-model.number="form.port" type="number" min="1" max="65535" /></label>
        <label class="field"><span>{{ t('账号') }}</span><input v-model="form.user" autocomplete="off" /></label>
        <label class="field"><span>{{ t('密码') }}</span><input v-model="form.password" type="password" autocomplete="new-password" /></label>
        <label class="field"><span>{{ t('库名') }}</span><input v-model="form.database" autocomplete="off" :placeholder="t('不填就用 {db}，没有会自动建', { db: info.database })" /></label>
        <label class="field">
          <span>{{ t('SSL') }}</span>
          <select v-model="form.sslmode">
            <option value="prefer">{{ t('能用就用（prefer）') }}</option>
            <option value="require">{{ t('必须用（require）') }}</option>
            <option value="verify-full">{{ t('必须用并校验证书（verify-full）') }}</option>
            <option value="disable">{{ t('不用（disable）') }}</option>
          </select>
        </label>
      </div>
      <label v-else class="field">
        <span>{{ t('连接串（输入时不显示）') }}</span>
        <input v-model="form.url" type="password" autocomplete="new-password" placeholder="postgres://user:password@host:5432/dbname?sslmode=require" />
      </label>
      <p class="muted small">{{ requirement }}</p>

      <p v-if="testing" class="muted small"><Icon name="refresh" :size="14" /> {{ t('正在测试（最多 30 秒）…') }}</p>
      <section v-if="probe" class="probe card">
        <div class="probe-head" :class="probe.ok ? 'ok' : 'bad'">
          <Icon :name="probe.ok ? 'check' : 'x'" :size="15" />
          <span v-if="probe.connected && info.need_vector">{{ t('能连上 {target}（账号 {user}）· {server} · pgvector {vector}', { target: probe.target, user: probe.user, server: probe.server, vector: probe.vector_version || t('没有') }) }}</span>
          <span v-else-if="probe.connected">{{ t('能连上 {target}（账号 {user}）· {server}', { target: probe.target, user: probe.user, server: probe.server }) }}</span>
          <span v-else>{{ t('连不上') }}</span>
        </div>
        <ul class="problems">
          <li v-if="probe.created">{{ t('库 {target} 原来没有，这次已经建好了。', { target: probe.target }) }}</li>
          <li v-if="probe.contents === 'empty'">{{ t('库里有什么：空库，保存后建表。') }}</li>
          <li v-else-if="probe.contents === 'ours'">{{ t('库里有什么：已经有这个程序的数据（表结构版本 {current}，程序到 {latest}），保存后接着用。', { current: probe.schema_current, latest: probe.schema_latest }) }}</li>
          <li v-for="(pr, i) in probe.problems" :key="i" :class="pr.level === 'fail' ? 'error-text' : 'warn'">
            {{ t(pr.level === 'fail' ? '必须处理：{message}' : '建议处理：{message}', { message: pr.message }) }}
          </li>
        </ul>
      </section>

      <p v-if="error" class="banner error">{{ error }}</p>
      <div class="actions">
        <button type="button" :disabled="testing || busy" @click="runTest">{{ testing ? t('测试中…') : t('测试连接') }}</button>
        <button type="button" class="primary" :disabled="!canSave || busy" @click="save">{{ busy ? t('保存中…') : t('保存并启动') }}</button>
      </div>
      <p class="muted small hint">{{ t('地址加密保存在程序的数据目录里。以后要换地址：Agent 在“设定 › 数据库”里换；也可以在配置文件里写地址（自动化部署用）。') }}</p>
    </div>

    <!-- 3. 等重启 -->
    <div v-else class="auth-card">
      <div class="brand">
        <img class="logo" :src="logoUrl" alt="" />
        <strong>SimpleOps {{ productName }}</strong>
      </div>
      <h2>{{ t('正在启动') }}</h2>
      <p class="banner"><Icon name="refresh" :size="14" /> {{ t('已保存。程序正在重启，连上数据库、建表……') }}</p>
      <p v-if="waited > 90" class="banner error">
        {{ t('等了很久还没好。请在服务器上看日志：journalctl -u {svc} -n 50', { svc: info.need_vector ? 'simpleops-knowledge' : 'simpleops-agent' }) }}
      </p>
      <p class="muted small hint">{{ t('好了之后自动回到登录页，用 SimpleOps / SimpleOps 登录。') }}</p>
    </div>
  </div>
</template>

<style scoped>
.auth-page { flex: 1; display: flex; align-items: center; justify-content: center; padding: 24px; background: var(--color-bg); min-height: 100vh; }
.auth-card { width: 360px; max-width: 100%; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 28px 28px 22px; display: flex; flex-direction: column; }
.auth-card.wide { width: 600px; }
.brand { display: flex; align-items: center; gap: 8px; font-size: 15px; }
.logo { width: 40px; height: 40px; flex: none; }
h2 { margin: 18px 0 4px; font-size: 20px; }
.lead { margin: 0 0 12px; line-height: 1.6; }
.field input, .field select { width: 100%; }
.error-text { margin: 12px 0 0; }
.submit { margin-top: 18px; justify-content: center; padding: 9px 12px; }
.hint { margin: 16px 0 0; line-height: 1.6; }
.seg { display: inline-flex; align-self: flex-start; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; margin-bottom: 4px; }
.seg button { border: none; border-radius: 0; padding: 4px 12px; font-size: 13px; }
.seg button.active { background: var(--color-accent-soft); color: var(--color-accent); }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 12px; }
.probe { margin: 10px 0 4px; padding: 10px 12px; }
.probe-head { display: flex; gap: 6px; align-items: flex-start; font-size: 13px; }
.probe-head.ok { color: var(--color-ok); }
.probe-head.bad { color: var(--color-error); }
.problems { margin: 6px 0 0; padding-left: 18px; font-size: 13px; line-height: 1.7; }
.problems .error-text { margin: 0; }
.warn { color: var(--color-empty); }
.banner { margin: 8px 0 0; }
.actions { display: flex; gap: 8px; justify-content: flex-end; margin-top: 14px; }
</style>
