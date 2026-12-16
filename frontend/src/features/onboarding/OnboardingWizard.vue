<!--
  首次使用引导（设计见 docs/design/16“首次使用引导”）：整页，盖在主界面上。
    欢迎 → 1 接模型 → 2 登记这台机器 → 3 第一个问题 → 完成页
  - 欢迎页：要准备什么（一个 API Key 或内网 Ollama 地址、这台机器的 root 权限），根账号还在用默认密码时提醒一句（不强制）；
  - 1 接模型：嵌着设定 › 模型的编辑框（厂商预设、自动适配），“测试并保存”后显示模型自己的回复；
  - 2 登记这台机器：先给项目（一套 Agent 只管一个）和这台机器所在的环境起名字、选色点；服务器表单（名称 = 主机名，地址 127.0.0.1），
    Agent 生成钥匙、给出建只读账号的命令，测试连接通过才能保存；下面“再接一个（可选）”：Prometheus、别的服务器、MCP；
  - 3 第一个问题：按接上了什么给三个建议问题，点了就去对话页真问（引导条在顶部），答完回到完成页；
  - 完成页：三个勾（模型、这台机器、第一个带来源的回答），跳过的是空心圈 + “去补上”；三个下一步。
  每一步都可以跳过；右上角 × 是“先退出”（进度存在服务器上，横幅上留“继续上手引导 →”）。
-->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { changeInventory, getInventory, listResources } from '../../api/endpoints'
import type { HostItem, Scope, SkippableStep } from '../../api/types'
import { ENV_COLORS, envColorLabel, envColorOf, type EnvColor } from '../../shared/envColor'
import { locale, t } from '../../shared/i18n'
import { defaultModel, modelState, reloadModels } from '../../shared/models'
import {
  dismissOnboarding,
  gotoStep,
  isSkipped,
  onboarding,
  saveOnboarding,
  setSkipped,
} from '../../shared/onboarding'
import { modelCheck, type CheckTarget } from '../../shared/readiness'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import HostForm from '../resources/HostForm.vue'
import { mcpTemplates } from '../resources/mcpTemplates'
import ResourceEditor from '../resources/ResourceEditor.vue'
import { pretty } from '../resources/examples'
import ModelEditor from '../settings/ModelEditor.vue'

const props = defineProps<{ scope: Scope | null }>()
const emit = defineEmits<{
  ask: [question: string]
  go: [target: CheckTarget]
  changePassword: []
  scopesChanged: []
}>()

const info = computed(() => onboarding.info)
const step = computed(() => onboarding.step)

// —— 真实数据：模型能不能用、这个环境登记了什么 ——
const modelReady = computed(() => modelCheck(modelState.profiles).state === 'ok')
const counts = ref({ hosts: 0, prometheus: 0, middlewares: 0, mcp: 0 })
const hostNames = ref<string[]>([])
async function loadCounts() {
  if (!props.scope) return
  try {
    const r = await listResources(props.scope)
    counts.value = {
      hosts: r.hosts.length,
      prometheus: r.middlewares.filter((m) => m.type === 'prometheus').length,
      middlewares: r.middlewares.length,
      mcp: (r.mcp_servers ?? []).length,
    }
    hostNames.value = r.hosts.map((h) => h.name || h.id)
  } catch {
    /* 读不到就按没登记 */
  }
}
onMounted(() => {
  reloadModels(false)
  loadCounts()
})
watch(() => props.scope, loadCounts)

// —— 欢迎页 ——
async function start() {
  await gotoStep('model')
}

// —— 1 接模型 ——
const modelReply = ref('')
async function onModelSaved(_: unknown, reply: string) {
  modelReply.value = reply
  await reloadModels(true)
  if (isSkipped('model')) await setSkipped('model', false)
}

// —— 2 登记这台机器 ——
/** 默认项目 / 默认环境的名字（装好时的名字，界面语言不同时按界面语言预填） */
const DEFAULT_PROJECT = ['默认项目', 'Default project'] // i18n-ignore（安装包里两种语言的默认名字）
const DEFAULT_ENV = ['默认环境', 'Default environment'] // i18n-ignore
const projectName = ref('')
const envName = ref('')
const namesDirty = ref(false)
const savingNames = ref(false)
watch(
  () => props.scope,
  (s) => {
    if (!s) return
    const localized = (name: string, defaults: string[], zh: string, en: string) =>
      defaults.includes(name) ? (locale === 'en' ? en : zh) : name
    projectName.value = localized(s.project_name, DEFAULT_PROJECT, DEFAULT_PROJECT[0], DEFAULT_PROJECT[1])
    envName.value = localized(s.environment_name, DEFAULT_ENV, DEFAULT_ENV[0], DEFAULT_ENV[1])
    namesDirty.value = projectName.value !== s.project_name || envName.value !== s.environment_name
  },
  { immediate: true },
)

/** 改项目、环境的名字和色点：读出原始登记，改字段，整体保存（ID 不变） */
async function saveScope(patch: { project?: string; env?: string; color?: string }) {
  const s = props.scope
  if (!s) return
  const doc = JSON.parse((await getInventory()).document)
  const project = doc.projects.find((p: { id: string }) => p.id === s.project_id)
  const env = project?.environments.find((e: { id: string }) => e.id === s.environment)
  if (!project || !env) throw new Error(t('没有找到这个资源，可能已被别人修改，请刷新'))
  if (patch.env !== undefined || patch.color !== undefined) {
    if (patch.env) env.name = patch.env
    if (patch.color !== undefined) {
      if (patch.color && patch.color !== 'gray') env.color = patch.color
      else delete env.color
    }
    await changeInventory({ op: 'update', kind: 'environment', project_id: s.project_id, environment: s.environment, id: s.environment, item: env })
  }
  if (patch.project && patch.project !== project.name) {
    const fresh = JSON.parse((await getInventory()).document).projects.find((p: { id: string }) => p.id === s.project_id)
    fresh.name = patch.project
    await changeInventory({ op: 'update', kind: 'project', project_id: s.project_id, id: s.project_id, item: fresh })
  }
  emit('scopesChanged')
}
async function saveNames() {
  if (!projectName.value.trim() || !envName.value.trim()) return
  savingNames.value = true
  try {
    await saveScope({ project: projectName.value.trim(), env: envName.value.trim() })
    namesDirty.value = false
    toast(t('已保存'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    savingNames.value = false
  }
}
async function pickColor(c: EnvColor) {
  try {
    await saveScope({ color: c })
  } catch (e) {
    toast((e as Error).message)
  }
}

const hostForm = ref<InstanceType<typeof HostForm> | null>(null)
const hostTested = ref(false)
const savingHost = ref(false)
const hostError = ref('')
async function saveHost() {
  if (!props.scope || !hostForm.value) return
  savingHost.value = true
  hostError.value = ''
  try {
    if (namesDirty.value) await saveNames()
    const item: HostItem = hostForm.value.build()
    await changeInventory({ op: 'add', kind: 'host', project_id: props.scope.project_id, environment: props.scope.environment, item })
    await loadCounts()
    emit('scopesChanged')
    if (isSkipped('host')) await setSkipped('host', false)
    toast(t('这台机器登记好了'))
  } catch (e) {
    hostError.value = (e as Error).message
  } finally {
    savingHost.value = false
  }
}

/** “再接一个（可选）”：打开资源管理同一个编辑框 */
const extra = ref<null | { kind: 'host' | 'middleware' | 'mcp_server'; initial?: string }>(null)
const prometheusExample = {
  id: 'prometheus', type: 'prometheus', name: 'Prometheus', url: 'http://127.0.0.1:9090', auth: { method: 'none' },
}
function addExtra(kind: 'host' | 'middleware' | 'mcp_server') {
  extra.value = { kind, initial: kind === 'middleware' ? pretty(prometheusExample) : undefined }
}
async function onExtraSaved() {
  extra.value = null
  await loadCounts()
  emit('scopesChanged')
}
const mcpExample = computed(() => mcpTemplates[0]?.label ?? '')

// —— 3 第一个问题：按接上了什么给三个建议 ——
const suggestions = computed(() => {
  const list: string[] = []
  if (counts.value.hosts) {
    list.push(t('这台机器现在的 CPU、内存和磁盘怎么样？'))
    list.push(t('最近一小时系统日志里有没有报错？'))
  }
  if (counts.value.prometheus) list.push(t('Prometheus 里现在有哪些监控对象是 down 的？'))
  if (list.length < 3) list.push(t('SimpleOps Agent 能帮我做什么？'))
  if (list.length < 3) list.push(t('怎么把一台服务器交给 Agent 查看？'))
  if (list.length < 3) list.push(t('知识库里能放哪些资料？'))
  return list.slice(0, 3)
})
const ownQuestion = ref('')
function ask(question: string) {
  if (!question.trim()) return
  emit('ask', question.trim())
}

// —— 完成页 ——
const questionDone = computed(() => onboarding.answered || (!!info.value?.state.done_at && !isSkipped('question')))
const checks = computed(() => [
  { id: 'model' as SkippableStep, label: t('接上了大模型'), done: modelReady.value, detail: defaultModel.value?.display_name ?? '' },
  { id: 'host' as SkippableStep, label: t('登记了这台机器'), done: counts.value.hosts > 0, detail: hostNames.value.join(t('、')) },
  {
    id: 'question' as SkippableStep,
    label: onboarding.answerHasSources || !onboarding.answered ? t('第一个带来源的回答') : t('第一个回答'),
    done: questionDone.value,
    detail: '',
  },
])
const startedText = computed(() => {
  const at = info.value?.started_at ?? info.value?.state.done_at
  return at ? t('{date} 开始使用 SimpleOps Agent', { date: at.slice(0, 10) }) : ''
})
watch(step, async (value) => {
  if (value === 'done') {
    await saveOnboarding({ step: 'done' })
    await loadCounts()
  }
}, { immediate: true })

function next(target: CheckTarget) {
  onboarding.open = false
  emit('go', target)
}

async function skip(s: SkippableStep, to: 'host' | 'question' | 'done') {
  await setSkipped(s, true)
  await gotoStep(to)
}

const stepIndex = computed(() => ({ welcome: 0, model: 1, host: 2, question: 3, done: 4 })[step.value])
const steps = [
  { id: 'model' as const, label: t('接模型') },
  { id: 'host' as const, label: t('登记这台机器') },
  { id: 'question' as const, label: t('第一个问题') },
]
</script>

<template>
  <div class="wizard" role="dialog" :aria-label="t('首次使用引导')">
    <header class="top">
      <span class="brand"><Icon name="logo" :size="18" /> SimpleOps Agent</span>
      <ol v-if="step !== 'welcome'" class="progress">
        <li v-for="(s, i) in steps" :key="s.id" :class="{ current: stepIndex === i + 1, passed: stepIndex > i + 1 }">
          <span class="num">{{ i + 1 }}</span> {{ s.label }}
        </li>
      </ol>
      <span class="spacer"></span>
      <button class="plain small" :title="t('先退出，进度会保存，之后从横幅或头像菜单接着走')" @click="dismissOnboarding">
        {{ step === 'done' ? t('关闭') : t('先退出') }} <Icon name="x" :size="14" />
      </button>
    </header>

    <main class="content">
      <!-- 欢迎页 -->
      <section v-if="step === 'welcome'" class="welcome">
        <h1>{{ t('欢迎使用 SimpleOps Agent') }}</h1>
        <p class="lead">{{ t('三步：接上大模型、登记这台机器、问第一个问题。做完以后，Agent 就能查这台机器的状态，回答带着来源。') }}</p>
        <div class="card prep">
          <h3>{{ t('先准备好这两样') }}</h3>
          <ul>
            <li><Icon name="key" :size="15" /> {{ t('一个大模型的 API Key（DeepSeek、通义千问、OpenAI……），或者内网 Ollama 的地址') }}</li>
            <li><Icon name="server" :size="15" /> {{ t('这台机器的 root 权限：要运行一条命令，给 Agent 建一个只读账号') }}</li>
          </ul>
        </div>
        <p v-if="info?.default_password" class="pw muted small">
          <Icon name="lock" :size="14" /> {{ t('根账号还在用安装时的密码 SimpleOps，建议改成只有你知道的密码。') }}
          <button class="plain small link" @click="emit('changePassword')">{{ t('改密码') }}</button>
        </p>
        <div class="actions">
          <button class="primary big" @click="start">{{ t('开始（约 10 分钟）') }}</button>
          <button class="plain" @click="dismissOnboarding">{{ t('以后再说') }}</button>
        </div>
      </section>

      <!-- 1 接模型 -->
      <section v-else-if="step === 'model'">
        <h2>{{ t('1. 接上大模型') }}</h2>
        <p class="lead">{{ t('Agent 用它来理解问题、决定查什么、写回答。选厂商、填 API Key，点“测试并保存”。') }}</p>
        <div v-if="modelReady" class="banner ok-banner">
          <Icon name="check" :size="15" />
          <template v-if="modelReply">{{ t('接上了。{model} 说：“{reply}”', { model: defaultModel?.display_name ?? '', reply: modelReply }) }}</template>
          <template v-else>{{ t('已经接好了：{model}', { model: defaultModel?.display_name ?? '' }) }}</template>
        </div>
        <div v-else class="card editor-card">
          <ModelEditor :profile="null" :others="modelState.profiles" inline @saved="onModelSaved" />
        </div>
        <div class="actions">
          <button class="plain" @click="gotoStep('welcome')"><Icon name="arrow-left" :size="14" /> {{ t('上一步') }}</button>
          <span class="spacer"></span>
          <button v-if="!modelReady" class="plain" @click="skip('model', 'host')">{{ t('跳过这一步') }}</button>
          <button class="primary" :disabled="!modelReady" @click="gotoStep('host')">{{ t('下一步') }} <Icon name="arrow-right" :size="14" /></button>
        </div>
      </section>

      <!-- 2 登记这台机器 -->
      <section v-else-if="step === 'host'">
        <h2>{{ t('2. 登记这台机器') }}</h2>
        <p class="lead">{{ t('Agent 所在的这台机器也该被管起来。登记以后，Agent 能用只读账号查它的负载、磁盘、日志。') }}</p>

        <div v-if="scope" class="card scope-card">
          <h3>{{ t('这套 SimpleOps 管哪个项目、这台机器在哪个环境') }}</h3>
          <p class="muted small">{{ t('一套 SimpleOps Agent 只管一个项目，项目下可以有多个环境（开发、测试、生产……），以后在资源管理里新增环境、改名字。') }}</p>
          <div class="scope-row">
            <label class="field"><span>{{ t('项目') }}</span><input v-model="projectName" maxlength="60" @input="namesDirty = true" /></label>
            <label class="field"><span>{{ t('环境') }}</span><input v-model="envName" maxlength="60" @input="namesDirty = true" /></label>
            <button v-if="namesDirty" class="small" :disabled="savingNames" @click="saveNames">{{ savingNames ? t('保存中…') : t('保存名字') }}</button>
          </div>
          <div class="colors">
            <span class="muted small">{{ t('环境色点') }}</span>
            <button
              v-for="c in ENV_COLORS"
              :key="c"
              class="swatch"
              :class="{ on: envColorOf(scope.color) === c }"
              :title="envColorLabel[c]"
              :aria-label="envColorLabel[c]"
              :aria-pressed="envColorOf(scope.color) === c"
              @click="pickColor(c)"
            ><span class="env-dot" :class="c"></span></button>
          </div>
        </div>

        <div v-if="counts.hosts > 0" class="banner ok-banner">
          <Icon name="check" :size="15" /> {{ t('已经登记了：{names}', { names: hostNames.join(t('、')) }) }}
        </div>
        <div v-else class="card editor-card">
          <HostForm
            ref="hostForm"
            mode="add"
            compact
            :defaults="{ name: info?.hostname || 'simpleops-01', address: '127.0.0.1' }"
            @tested="hostTested = true"
          />
          <p v-if="hostError" class="banner error">{{ hostError }}</p>
          <div class="actions inner">
            <span class="muted small">{{ hostTested ? '' : t('测试连接通过后才能保存') }}</span>
            <span class="spacer"></span>
            <button class="primary" :disabled="!hostTested || savingHost" @click="saveHost">{{ savingHost ? t('保存中…') : t('保存这台机器') }}</button>
          </div>
        </div>

        <div class="more">
          <h3>{{ t('再接一个（可选）') }}</h3>
          <div class="more-row">
            <button @click="addExtra('middleware')"><Icon name="chart" :size="14" /> Prometheus</button>
            <button @click="addExtra('host')"><Icon name="server" :size="14" /> {{ t('别的服务器') }}</button>
            <button :title="mcpExample" @click="addExtra('mcp_server')"><Icon name="globe" :size="14" /> {{ t('MCP（Grafana、GitLab……）') }}</button>
          </div>
          <p class="muted small">{{ t('不是所有机器都有 Prometheus；没有的话跳过就好，以后在“资源管理”里随时加。') }}</p>
        </div>

        <div class="actions">
          <button class="plain" @click="gotoStep('model')"><Icon name="arrow-left" :size="14" /> {{ t('上一步') }}</button>
          <span class="spacer"></span>
          <button v-if="!counts.hosts" class="plain" @click="skip('host', 'question')">{{ t('跳过这一步') }}</button>
          <button class="primary" :disabled="!counts.hosts" @click="gotoStep('question')">{{ t('下一步') }} <Icon name="arrow-right" :size="14" /></button>
        </div>
      </section>

      <!-- 3 第一个问题 -->
      <section v-else-if="step === 'question'">
        <h2>{{ t('3. 问第一个问题') }}</h2>
        <p class="lead">{{ t('点一个试试，会在对话里真的去查。答复下面列着来源，点开能看原始数据（命令输出、查询结果）。') }}</p>
        <p v-if="!modelReady" class="banner warn-banner">
          {{ t('还没有能用的模型，Agent 回答不了。') }}
          <button class="plain small link" @click="gotoStep('model')">{{ t('回第 1 步接模型') }}</button>
        </p>
        <div class="suggestions">
          <button v-for="q in suggestions" :key="q" class="suggestion" :disabled="!modelReady" @click="ask(q)">
            <Icon name="chat" :size="15" /> {{ q }}
          </button>
        </div>
        <div class="own">
          <input v-model="ownQuestion" :placeholder="t('或者问你自己的问题…')" :disabled="!modelReady" @keydown.enter="ask(ownQuestion)" />
          <button :disabled="!modelReady || !ownQuestion.trim()" @click="ask(ownQuestion)"><Icon name="send" :size="14" /></button>
        </div>
        <div class="actions">
          <button class="plain" @click="gotoStep('host')"><Icon name="arrow-left" :size="14" /> {{ t('上一步') }}</button>
          <span class="spacer"></span>
          <button class="plain" @click="skip('question', 'done')">{{ t('跳过这一步') }}</button>
        </div>
      </section>

      <!-- 完成页 -->
      <section v-else class="done">
        <svg class="big-check" viewBox="0 0 52 52" aria-hidden="true">
          <circle cx="26" cy="26" r="24" />
          <path d="M15 27 l7 7 l15 -16" />
        </svg>
        <h1>{{ t('可以用了') }}</h1>
        <p v-if="startedText" class="muted">{{ startedText }}</p>
        <ul class="checks card">
          <li v-for="c in checks" :key="c.id" :class="{ done: c.done }">
            <span class="mark"><Icon v-if="c.done" name="check" :size="13" /></span>
            <span class="label">{{ c.label }}</span>
            <span class="muted small detail">{{ c.done ? c.detail : '' }}</span>
            <button v-if="!c.done" class="plain small link" @click="gotoStep(c.id)">{{ t('去补上') }}</button>
          </li>
        </ul>
        <h3>{{ t('接下来可以') }}</h3>
        <div class="next">
          <button class="card next-card" @click="next({ page: 'resources', section: 'middlewares' })">
            <Icon name="chart" :size="18" /><strong>{{ t('再接一个数据来源') }}</strong><span class="muted small">{{ t('Prometheus、日志、Grafana / GitLab 等 MCP') }}</span>
          </button>
          <button class="card next-card" @click="next({ page: 'settings', section: 'knowledge' })">
            <Icon name="book" :size="18" /><strong>{{ t('接知识库') }}</strong><span class="muted small">{{ t('自家知识库平台或已有的知识库；回答时会引用') }}</span>
          </button>
          <button class="card next-card" @click="next({ page: 'resources', section: 'alerts' })">
            <Icon name="alert" :size="18" /><strong>{{ t('接告警') }}</strong><span class="muted small">{{ t('告警来了自动调查，结论发给负责人') }}</span>
          </button>
        </div>
        <div class="actions center">
          <button class="primary big" @click="onboarding.open = false">{{ t('开始使用') }}</button>
        </div>
      </section>
    </main>

    <ResourceEditor
      v-if="extra && scope"
      mode="add"
      :kind="extra.kind"
      :initial="extra.initial"
      :project-id="scope.project_id"
      :environment="scope.environment"
      @close="extra = null"
      @saved="onExtraSaved"
    />
  </div>
</template>

<style scoped>
.wizard { position: fixed; inset: 0; z-index: 40; background: var(--color-bg); display: flex; flex-direction: column; overflow: auto; }
.top { display: flex; align-items: center; gap: 16px; padding: 12px 20px; border-bottom: 1px solid var(--color-border); position: sticky; top: 0; background: var(--color-bg); z-index: 1; }
.brand { display: inline-flex; align-items: center; gap: 6px; font-weight: 600; }
.progress { display: flex; gap: 14px; margin: 0; padding: 0; list-style: none; font-size: 13px; color: var(--color-text-muted); }
.progress li { display: inline-flex; align-items: center; gap: 6px; }
.progress .num { width: 20px; height: 20px; border-radius: 50%; display: inline-flex; align-items: center; justify-content: center; border: 1px solid var(--color-border-strong); font-size: 12px; }
.progress li.current { color: var(--color-text); font-weight: 500; }
.progress li.current .num { border-color: var(--color-accent); background: var(--color-accent); color: #fff; }
.progress li.passed .num { border-color: var(--color-ok); color: var(--color-ok); }
.content { width: min(760px, calc(100% - 40px)); margin: 0 auto; padding: 28px 0 60px; }
h1 { font-size: 26px; margin: 8px 0 10px; }
h2 { font-size: 20px; margin: 0 0 6px; }
h3 { font-size: 14px; margin: 0 0 10px; }
.lead { color: var(--color-text-muted); margin: 0 0 18px; line-height: 1.7; }
.card { padding: 16px 18px; }
.prep ul { margin: 0; padding: 0; list-style: none; display: flex; flex-direction: column; gap: 10px; }
.prep li { display: flex; gap: 8px; align-items: flex-start; line-height: 1.6; }
.prep li :deep(.icon) { margin-top: 3px; color: var(--color-accent); flex: none; }
.pw { display: flex; align-items: center; gap: 6px; margin: 14px 0 0; }
.link { color: var(--color-accent); }
.actions { display: flex; align-items: center; gap: 10px; margin-top: 22px; }
.actions.inner { margin-top: 12px; }
.actions.center { justify-content: center; }
.big { padding: 9px 22px; font-size: 15px; }
.editor-card { margin-top: 4px; }
.banner { margin: 10px 0 0; }
.ok-banner { border-color: var(--color-ok); }
.ok-banner :deep(.icon) { color: var(--color-ok); vertical-align: -2px; }
.warn-banner { border-color: var(--color-empty); }
.scope-card { margin-bottom: 14px; }
.scope-row { display: flex; gap: 12px; align-items: flex-end; flex-wrap: wrap; }
.scope-row .field { flex: 1; min-width: 180px; }
.field { display: flex; flex-direction: column; gap: 5px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.colors { display: flex; align-items: center; gap: 6px; margin-top: 12px; }
.swatch { display: inline-flex; align-items: center; justify-content: center; width: 22px; height: 22px; padding: 0; border-radius: 50%; border: 1px solid transparent; background: none; }
.swatch .env-dot { width: 10px; height: 10px; }
.swatch.on { border-color: var(--color-accent); box-shadow: 0 0 0 2px var(--color-accent-soft); }
.swatch:hover { border-color: var(--color-border-strong); }
.more { margin-top: 22px; }
.more-row { display: flex; gap: 8px; flex-wrap: wrap; margin-bottom: 6px; }
.suggestions { display: flex; flex-direction: column; gap: 8px; }
.suggestion { display: flex; align-items: center; gap: 8px; text-align: left; padding: 12px 14px; font-size: 14px; }
.suggestion :deep(.icon) { color: var(--color-accent); flex: none; }
.own { display: flex; gap: 8px; margin-top: 12px; }
.own input { flex: 1; }
.done { text-align: center; }
.done .checks, .done .next { text-align: left; }
.big-check { width: 64px; height: 64px; margin: 10px auto 0; display: block; }
.big-check circle { fill: none; stroke: var(--color-ok); stroke-width: 2.5; stroke-dasharray: 151; stroke-dashoffset: 151; animation: draw 0.6s ease-out forwards; }
.big-check path { fill: none; stroke: var(--color-ok); stroke-width: 3; stroke-linecap: round; stroke-linejoin: round; stroke-dasharray: 36; stroke-dashoffset: 36; animation: draw 0.3s 0.3s ease-out forwards; }
@keyframes draw { to { stroke-dashoffset: 0; } }
@media (prefers-reduced-motion: reduce) {
  .big-check circle, .big-check path { animation: none; stroke-dashoffset: 0; }
}
.checks { list-style: none; margin: 18px auto 24px; max-width: 520px; display: flex; flex-direction: column; gap: 4px; }
.checks li { display: flex; align-items: center; gap: 10px; padding: 6px 0; }
.mark { width: 20px; height: 20px; border-radius: 50%; border: 1.5px solid var(--color-border-strong); display: inline-flex; align-items: center; justify-content: center; flex: none; }
.checks li.done .mark { background: var(--color-ok); border-color: var(--color-ok); color: #fff; }
.checks .label { font-weight: 500; }
.checks .detail { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: right; }
.done h3 { text-align: left; margin: 0 0 10px; }
.next { display: grid; grid-template-columns: repeat(3, 1fr); gap: 10px; }
.next-card { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; text-align: left; cursor: pointer; }
.next-card :deep(.icon) { color: var(--color-accent); }
@media (max-width: 720px) { .next { grid-template-columns: 1fr; } .progress { display: none; } }
</style>
