<!--
  更换数据库地址（只有根账号；设计见 docs/design/12 2.11 节）：整个库换地址。
  Agent 和知识库平台各用这个弹窗换自己的库（knowledgeLink.inPlatform 区分说明文字），接口一样。
    1. 填新地址（分项填，或整串连接串）→ 测试：用临时连接做启动自检，报告新库里有什么、能不能换；
    2. 确认：列出换过去会怎样，再输一次根账号密码、手动输入新库的库名；
    3. 等正在进行的回答和后台任务（最多 1 分钟）→ 服务重启 → 页面每秒查一次，回来后显示结果：
       成功；没换成（已自动换回，显示原因）；或新库里的账号不一样，要重新登录。
  “换回上一个”（previous）跳过第 1 步，直接测试上一个地址。网页不复制数据，导出导入见手册。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { AUTH_EXPIRED_EVENT, ApiError, authHeaders, clearToken, setHoldAuthRedirect } from '../../api/http'
import { switchDatabase, testDatabase } from '../../api/endpoints'
import type { DatabaseLocation, DatabaseProbe, DatabaseSwitchInput, DatabaseSwitchProgress, DatabaseSwitchResult } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { knowledgeLink } from '../../shared/knowledgeLink'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'

const props = defineProps<{ location: DatabaseLocation; previous?: boolean }>()
/** 在知识库平台的网页里：换的是知识库平台自己的库（simpleops_knowledge，要 pgvector） */
const kb = knowledgeLink.inPlatform
const emit = defineEmits<{ close: []; finished: [] }>()

type Step = 'form' | 'confirm' | 'running' | 'done'
const step = ref<Step>(props.previous ? 'confirm' : 'form')

// 1. 新地址
const mode = ref<'fields' | 'url'>('fields')
const form = ref({ host: '', port: 5432, database: '', user: '', password: '', sslmode: 'prefer', url: '' })
const probe = ref<DatabaseProbe | null>(null)
const testing = ref(false)
const error = ref('')

function input(): DatabaseSwitchInput {
  if (props.previous) return { use: 'previous' }
  if (mode.value === 'url') return { url: form.value.url.trim() }
  const f = form.value
  return { host: f.host.trim(), port: Number(f.port) || 5432, database: f.database.trim(), user: f.user.trim(), password: f.password, sslmode: f.sslmode }
}

async function runTest() {
  testing.value = true
  error.value = ''
  probe.value = null
  try {
    probe.value = await testDatabase(input())
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    testing.value = false
  }
}
onMounted(() => props.previous && runTest())

// 2. 确认
const rootPassword = ref('')
const confirmName = ref('')
const canSwitch = computed(() => !!probe.value?.ok && !!rootPassword.value && confirmName.value.trim() === probe.value.database)

/** 换过去会怎样（按测试结果列出来） */
const consequences = computed(() => {
  const p = probe.value
  if (!p) return []
  const c = p.contents
  const list: { text: string; warn?: boolean }[] = []
  if (p.same === 'database') {
    list.push({ text: t('这就是现在用的库，只是换个连法（例如换成集群的 VIP）：数据不变。') })
  } else if (c.kind === 'empty') {
    list.push({
      text: kb
        ? t('新库是空的：换过去后只有根账号 SimpleOps（初始密码 SimpleOps），文档、模型设置、接口令牌都要重新来；Agent 要用新发的令牌重新接。')
        : t('新库是空的：换过去后只有根账号 SimpleOps（初始密码 SimpleOps），模型、会话、故障、任务都要重新来。'),
      warn: true,
    })
  } else if (c.kind === 'simpleops') {
    list.push({
      text: kb
        ? t('新库里已有知识库平台的数据：账号 {users}、文档 {documents}。换过去后用那边的账号和密码登录，Agent 用那边发的令牌接。', { users: c.users, documents: c.documents })
        : t('新库里已有 SimpleOps 数据：账号 {users}、会话 {conversations}、模型 {models}。换过去后用那边的账号和密码登录。', { users: c.users, conversations: c.conversations, models: c.models }),
    })
    if (p.schema.pending > 0) {
      list.push({ text: t('表结构会从 {current} 升到 {latest}：升级后旧版本的 SimpleOps 不能再用这个库。', { current: p.schema.current, latest: p.schema.latest }), warn: true })
    }
  } else if (c.kind === 'other') {
    list.push({ text: t('新库里已有 {n} 张别的程序的表，SimpleOps 会在旁边建自己的表。', { n: c.tables }), warn: true })
  }
  if (p.keys.total > p.keys.readable) {
    list.push({ text: t('新库里有 {n} 个 Key（模型、通知渠道等）是另一台机器加密的，这台机器解不开：换过去后要重新填。', { n: p.keys.total - p.keys.readable }), warn: true })
  }
  if (p.same !== 'database') {
    list.push({ text: t('现在这个库（{target}）的数据原样留着，不会删；之后可以“换回上一个”。', { target: props.location.target }) })
    if (!props.previous) {
      list.push({
        text: kb
          ? t('网页不复制数据：要带上现在的数据，先按使用手册「知识库 › 更换知识库平台的数据库」在服务器上导出、导入，再来换。')
          : t('网页不复制数据：要带上现在的数据，先按使用手册「安装、升级与备份 › 更换数据库地址」在服务器上导出、导入，再来换。'),
      })
    }
  }
  if (kb) {
    list.push({ text: t('项目和库的登记（libraries.json）、上传的原件存在这台机器上，不跟着换。') })
    list.push({ text: t('正在执行的后台任务（建索引、图片理解、Git 同步）最多等 1 分钟，然后服务重启，大约 10～30 秒网页和 MCP 连不上；新地址用不了会自动换回现在的地址。') })
  } else {
    list.push({ text: t('资源登记（服务器、中间件、MCP）存在这台机器的文件里，不跟着换。') })
    list.push({ text: t('正在进行的回答和后台任务最多等 1 分钟，然后服务重启，大约 10～30 秒网页连不上；新地址用不了会自动换回现在的地址。') })
  }
  return list
})

// 3. 切换和等结果
const progress = ref<DatabaseSwitchProgress | null>(null)
const since = ref('')
const serverDown = ref(false)
const result = ref<DatabaseSwitchResult | null>(null)
const relogin = ref(false)
const timedOut = ref(false)
let timer: number | undefined
let startedAt = 0

async function begin() {
  if (!canSwitch.value) return
  error.value = ''
  try {
    const loc = await switchDatabase({ ...input(), root_password: rootPassword.value, confirm_database: confirmName.value.trim() })
    rootPassword.value = ''
    setHoldAuthRedirect(true) // 重启后可能换到了别的库，别的请求收到 401 也先别跳回登录页
    progress.value = loc.progress
    since.value = loc.progress.since ?? new Date().toISOString()
    step.value = 'running'
    startedAt = Date.now()
    timer = window.setTimeout(poll, 1000)
  } catch (e) {
    if (e instanceof ApiError && e.data.probe) probe.value = e.data.probe as DatabaseProbe
    error.value = (e as Error).message
  }
}

/** 每秒查一次进度。不用公共的 request()：重启后新库里没有这次登录，401 是预料之中的，不能直接跳回登录页。 */
async function poll() {
  try {
    const res = await fetch('/api/v1/database/switch', { headers: authHeaders() })
    serverDown.value = false
    if (res.status === 401) {
      relogin.value = true
      step.value = 'done'
      return
    }
    if (res.ok) {
      const loc = (await res.json()) as DatabaseLocation
      if (loc.progress.phase) {
        progress.value = loc.progress
      } else if (loc.progress.error) {
        error.value = loc.progress.error
        step.value = 'done'
        return
      } else if (loc.last && Date.parse(loc.last.at) >= Date.parse(since.value) - 1000) {
        result.value = loc.last
        step.value = 'done'
        return
      }
    }
  } catch {
    serverDown.value = true // 正在重启，连不上是正常的
  }
  if (Date.now() - startedAt > 180_000) {
    timedOut.value = true
    step.value = 'done'
    return
  }
  timer = window.setTimeout(poll, 1000)
}
onBeforeUnmount(() => {
  window.clearTimeout(timer)
  setHoldAuthRedirect(false)
})

function goLogin() {
  setHoldAuthRedirect(false)
  clearToken()
  window.dispatchEvent(new CustomEvent(AUTH_EXPIRED_EVENT))
}

function close() {
  if (step.value === 'running') return // 切换中不能关，免得以为没换
  if (step.value === 'done') emit('finished')
  else emit('close')
}

const secondsLeft = computed(() => {
  const d = progress.value?.deadline
  return d ? Math.max(0, Math.round((Date.parse(d) - Date.now()) / 1000)) : 0
})
const time = (iso?: string) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')
const title = computed(() => (props.previous ? t('换回上一个数据库地址') : t('更换数据库地址')))
</script>

<template>
  <Modal :title="title" width="620px" @close="close">
    <!-- 1. 填新地址 -->
    <template v-if="step === 'form'">
      <p v-if="kb" class="muted small lead">{{ t('整个库换地址：账号、文档和版本、模型设置、接口令牌都在这个库里，一起跟着换。现在：{target}', { target: location.target }) }}</p>
      <p v-else class="muted small lead">{{ t('整个库换地址：账号、模型、会话、故障、任务都在这个库里，一起跟着换。现在：{target}', { target: location.target }) }}</p>
      <div class="seg">
        <button :class="{ active: mode === 'fields' }" @click="mode = 'fields'">{{ t('分项填写') }}</button>
        <button :class="{ active: mode === 'url' }" @click="mode = 'url'">{{ t('连接串') }}</button>
      </div>
      <div v-if="mode === 'fields'" class="grid">
        <label class="field wide"><span>{{ t('主机') }}</span><input v-model="form.host" :placeholder="t('IP、域名或数据库集群的 VIP')" autocomplete="off" /></label>
        <label class="field"><span>{{ t('端口') }}</span><input v-model.number="form.port" type="number" min="1" max="65535" /></label>
        <label class="field"><span>{{ t('库名') }}</span><input v-model="form.database" autocomplete="off" :placeholder="t('不填就用 {name}，没有会自动建', { name: kb ? 'simpleops_knowledge' : 'simpleops' })" /></label>
        <label class="field"><span>{{ t('账号') }}</span><input v-model="form.user" autocomplete="off" /></label>
        <label class="field"><span>{{ t('密码') }}</span><input v-model="form.password" type="password" autocomplete="new-password" /></label>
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
      <p v-if="kb" class="muted small">{{ t('新库要求：PostgreSQL 15 以上、UTF8、装了 pgvector（库里还没启用时，要超级用户先执行一次 CREATE EXTENSION vector）；账号要能在库里建表。不能用 Agent 的库。') }}</p>
      <p v-else class="muted small">{{ t('新库要求：PostgreSQL 15 以上、UTF8；账号要能在库里建表。建议给 SimpleOps Agent 单独一个库，不能用知识库平台的库。') }}</p>
    </template>

    <!-- 测试结果（第 1、2 步都显示） -->
    <p v-if="testing" class="muted"><Icon name="refresh" :size="14" /> {{ t('正在测试（最多 20 秒）…') }}</p>
    <section v-if="probe && (step === 'form' || step === 'confirm')" class="probe card">
      <div class="probe-head" :class="probe.ok ? 'ok' : 'bad'">
        <Icon :name="probe.ok ? 'check' : 'x'" :size="15" />
        <span v-if="probe.connected && kb">{{ t('能连上 {target}（账号 {user}）· {server} · pgvector {vector} · {latency} ms', { target: probe.target, user: probe.user, server: probe.server, vector: probe.vector_version || t('切换时启用'), latency: probe.latency_ms }) }}</span>
        <span v-else-if="probe.connected">{{ t('能连上 {target}（账号 {user}）· {server} · {latency} ms', { target: probe.target, user: probe.user, server: probe.server, latency: probe.latency_ms }) }}</span>
        <span v-else>{{ t('连不上 {target}', { target: probe.target || t('新地址') }) }}</span>
      </div>
      <ul class="problems">
        <li v-if="probe.contents.kind === 'empty'">{{ t('库里有什么：空库') }}</li>
        <li v-else-if="probe.contents.kind === 'simpleops' && kb">{{ t('库里有什么：知识库平台的数据（账号 {users}、文档 {documents}），表结构版本 {current}（程序到 {latest}）', { users: probe.contents.users, documents: probe.contents.documents, current: probe.schema.current, latest: probe.schema.latest }) }}</li>
        <li v-else-if="probe.contents.kind === 'simpleops'">{{ t('库里有什么：SimpleOps 的数据（账号 {users}、会话 {conversations}），表结构版本 {current}（程序到 {latest}）', { users: probe.contents.users, conversations: probe.contents.conversations, current: probe.schema.current, latest: probe.schema.latest }) }}</li>
        <li v-else-if="probe.contents.kind === 'other'">{{ t('库里有什么：{n} 张别的程序的表', { n: probe.contents.tables }) }}</li>
        <li v-if="probe.same === 'database'">{{ t('这就是现在用的库，只是换个连法：数据不变。') }}</li>
        <li v-if="probe.keys.total > probe.keys.readable" class="warn">{{ t('{n} 个 Key 是另一台机器加密的，换过去后要重新填。', { n: probe.keys.total - probe.keys.readable }) }}</li>
        <li v-for="(pr, i) in probe.problems" :key="i" :class="pr.level === 'fail' ? 'error-text' : 'warn'">
          {{ t(pr.level === 'fail' ? '必须处理：{message}' : '建议处理：{message}', { message: pr.message }) }}
        </li>
      </ul>
    </section>

    <!-- 2. 确认 -->
    <template v-if="step === 'confirm' && probe?.ok">
      <h4>{{ t('换到 {target} 以后', { target: probe.target }) }}</h4>
      <ul class="consequences">
        <li v-for="(c, i) in consequences" :key="i" :class="{ warn: c.warn }">{{ c.text }}</li>
      </ul>
      <label class="field"><span>{{ t('根账号密码') }}</span><input v-model="rootPassword" type="password" autocomplete="current-password" /></label>
      <label class="field">
        <span>{{ t('手动输入新库的库名 {name} 确认', { name: probe.database }) }}</span>
        <input v-model="confirmName" autocomplete="off" @paste.prevent />
      </label>
    </template>

    <!-- 3. 进行中 -->
    <template v-if="step === 'running'">
      <p v-if="progress?.phase === 'draining'" class="banner">
        <Icon name="refresh" :size="14" />
        <template v-if="kb">{{ t('等正在执行的后台任务结束：{jobs} 个，最多再等 {s} 秒。这期间不开始新的任务。', { jobs: progress.jobs, s: secondsLeft }) }}</template>
        <template v-else>{{ t('等正在进行的工作结束：回答 {turns} 个、后台任务 {jobs} 个，最多再等 {s} 秒。这期间不接新的提问。', { turns: progress.turns, jobs: progress.jobs, s: secondsLeft }) }}</template>
      </p>
      <p v-else class="banner">
        <Icon name="refresh" :size="14" />
        {{ serverDown ? t('服务正在重启，连上新库、执行表结构迁移……') : t('正在重启……') }}
      </p>
      <p class="muted small">{{ t('不用刷新页面，回来后这里显示结果。') }}</p>
    </template>

    <!-- 结果 -->
    <template v-if="step === 'done'">
      <p v-if="relogin" class="banner">
        <Icon name="check" :size="14" /> {{ t('已经换到新库。新库里的账号和原来不一样（空库只有 SimpleOps / SimpleOps），请重新登录。') }}
      </p>
      <p v-else-if="result?.ok" class="banner"><Icon name="check" :size="14" /> {{ t('已换到 {to}（{at}）。', { to: result.to, at: time(result.at) }) }}</p>
      <div v-else-if="result" class="banner error">
        <div>{{ t('没换成，已自动换回 {from}。', { from: result.from }) }}</div>
        <div class="small reason">{{ t('原因：{message}', { message: result.message }) }}</div>
      </div>
      <p v-else-if="timedOut && kb" class="banner error">{{ t('等了 3 分钟还没有结果。请在服务器上看 journalctl -u simpleops-knowledge -n 50。') }}</p>
      <p v-else-if="timedOut" class="banner error">{{ t('等了 3 分钟还没有结果。请在服务器上执行 bash /usr/share/simpleops-agent/deploy/switch-db.sh status 查看，或看 journalctl -u simpleops-agent -n 50。') }}</p>
    </template>

    <p v-if="error" class="banner error">{{ error }}</p>

    <template #footer>
      <template v-if="step === 'form'">
        <button @click="emit('close')">{{ t('取消') }}</button>
        <button :disabled="testing" @click="runTest">{{ testing ? t('测试中…') : t('测试') }}</button>
        <button class="primary" :disabled="!probe?.ok || testing" @click="step = 'confirm'">{{ t('下一步') }}</button>
      </template>
      <template v-else-if="step === 'confirm'">
        <button @click="previous ? emit('close') : (step = 'form')">{{ previous ? t('取消') : t('上一步') }}</button>
        <button v-if="previous && probe && !probe.ok" :disabled="testing" @click="runTest">{{ t('再测一次') }}</button>
        <button class="primary danger-fill" :disabled="!canSwitch" @click="begin">{{ t('更换并重启') }}</button>
      </template>
      <template v-else-if="step === 'done'">
        <button v-if="relogin" class="primary" @click="goLogin">{{ t('去登录') }}</button>
        <button v-else class="primary" @click="emit('finished')">{{ t('完成') }}</button>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.lead { margin: 0 0 10px; }
.seg { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; }
.seg button { border: none; border-radius: 0; padding: 4px 12px; font-size: 13px; }
.seg button.active { background: var(--color-accent-soft); color: var(--color-accent); }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 12px; }
.grid .wide { grid-column: span 1; }
.probe { margin: 14px 0 6px; padding: 10px 12px; }
.probe-head { display: flex; gap: 6px; align-items: flex-start; font-size: 13px; }
.probe-head.ok { color: var(--color-ok); }
.probe-head.bad { color: var(--color-error); }
.problems, .consequences { margin: 6px 0 0; padding-left: 18px; font-size: 13px; line-height: 1.7; }
.consequences { margin-bottom: 4px; }
h4 { margin: 14px 0 4px; font-size: 14px; }
.warn { color: var(--color-empty); }
.reason { margin-top: 4px; white-space: pre-wrap; }
button.danger-fill { background: var(--color-error); border-color: var(--color-error); color: #fff; }
button.danger-fill:hover:not(:disabled) { background: var(--color-error); border-color: var(--color-error); filter: brightness(1.05); }
</style>
