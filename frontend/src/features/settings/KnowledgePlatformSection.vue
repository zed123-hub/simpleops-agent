<!--
  设定 › 知识库（管理员）：接自家的知识库平台 SimpleOps Knowledge。
  知识库平台是单独安装的程序（自己的网页、账号、数据库）。在平台“设定 › 接口令牌”建一个“运维”角色的令牌，
  把平台地址和令牌填在这里：Agent 回答问题时经平台的 MCP（search / fetch）查资料，故障复盘、开发资料发布到平台，
  来源点开时由 Agent 转发去平台取原件（用户不用再登录一次）。
  别人的知识库（RAGFlow、Dify、WeKnora 等）不在这里：在资源管理登记成 MCP，勾“这是知识库”，选哪个工具是检索。
  也可以写在 config.yaml 的 knowledge 段（url、token_ref）；网页上保存过以后以网页为准。
  测试连接后选“对应知识库平台的哪个项目”（令牌能看到的项目；不选 = 自动：同 ID 的项目，或者只能看到一个时用它）。
  每个环境查哪个环境库在侧栏“知识库”页里选（那里也有“打开知识库平台”）。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getKnowledgePlatform, saveKnowledgePlatform, testKnowledgePlatform } from '../../api/endpoints'
import type { KnowledgePlatformInfo, KnowledgePlatformView } from '../../api/types'
import { t } from '../../shared/i18n'
import { reloadKnowledgeLink } from '../../shared/knowledgeLink'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'

const view = ref<KnowledgePlatformView | null>(null)
const url = ref('')
const token = ref('')
const error = ref('')
const busy = ref(false)
const tested = ref<KnowledgePlatformInfo | null>(null)
/** 选的知识库项目（空 = 自动） */
const project = ref('')
/** 下拉框里的项目：测试过就用测试结果，否则用已保存设置里读到的 */
const projects = computed(() => tested.value?.projects ?? view.value?.projects ?? [])

const roleNames: Record<string, string> = { viewer: t('只读'), operator: t('运维'), admin: t('管理员') }
const roleName = (r?: string) => (r ? roleNames[r] ?? r : '')

async function load() {
  error.value = ''
  try {
    view.value = await getKnowledgePlatform()
    url.value = view.value.url
    project.value = view.value.project ?? ''
    token.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
}

const canSubmit = computed(() => !!url.value.trim() && (!!token.value.trim() || !!view.value?.has_token))

async function test() {
  busy.value = true
  error.value = ''
  tested.value = null
  try {
    tested.value = await testKnowledgePlatform({ url: url.value.trim(), token: token.value.trim() })
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

async function save() {
  busy.value = true
  error.value = ''
  try {
    view.value = await saveKnowledgePlatform({ url: url.value.trim(), token: token.value.trim(), project: project.value })
    token.value = ''
    tested.value = null
    toast(t('已接上知识库平台'))
    await reloadKnowledgeLink()
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

async function disconnect() {
  if (!window.confirm(t('断开知识库平台？之后回答问题不再查自家知识库，故障复盘、开发资料也不能发布到知识库。平台里的资料不受影响。'))) return
  busy.value = true
  error.value = ''
  try {
    view.value = await saveKnowledgePlatform({ url: '', token: '', clear: true })
    url.value = view.value.url
    token.value = ''
    tested.value = null
    toast(t('已断开知识库平台'))
    await reloadKnowledgeLink()
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="kb-platform">
    <div class="head">
      <h3>{{ t('知识库') }}</h3>
      <HelpTip
        :text="t('接自家的知识库平台 SimpleOps Knowledge（单独安装，有自己的网页和账号）。接上后 Agent 回答问题时会查它，故障复盘、开发资料也发布到它。\n别人的知识库（RAGFlow、Dify、WeKnora 等）在资源管理登记成 MCP，勾“这是知识库”就能一起查。')"
      />
    </div>
    <p class="muted small intro">{{ t('不接知识库也能完整使用 Agent；接上后回答会带上知识库里的资料和来源。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>

    <div v-if="view?.configured" class="card status" :class="{ broken: view.error }">
      <Icon name="book" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">
          {{ view.version ? `SimpleOps Knowledge ${view.version}` : 'SimpleOps Knowledge' }}
          <span v-if="view.error" class="badge error">{{ t('连不上') }}</span>
          <span v-else class="badge ok">{{ t('已接上') }}</span>
        </div>
        <div class="muted small">{{ view.url }}<template v-if="view.token_hint"> · {{ t('令牌 …{hint}', { hint: view.token_hint }) }}</template><template v-if="view.role"> · {{ t('角色：{role}', { role: roleName(view.role) }) }}</template></div>
        <div v-if="view.public_url" class="muted small">{{ t('浏览器打开：{url}', { url: view.public_url }) }}</div>
        <div v-if="view.from_config" class="muted small">{{ t('来自配置文件 config.yaml 的 knowledge 段；在这里保存后以网页为准。') }}</div>
        <div v-if="view.error" class="error-text small">{{ view.error }}</div>
        <div v-else-if="view.role === 'viewer'" class="muted small">{{ t('令牌是只读角色：能查资料，但故障复盘、开发资料不能发布到知识库。') }}</div>
      </div>
      <button class="icon danger" :title="t('断开')" :disabled="busy" @click="disconnect"><Icon name="trash" :size="15" /></button>
    </div>

    <div class="card form">
      <h4>{{ view?.configured ? t('更换地址或令牌') : t('接上知识库平台') }}</h4>
      <label class="field">
        <span>{{ t('知识库平台地址') }}<HelpTip :text="t('Agent 服务器能访问到的地址，例如 http://10.0.0.5:18900。和浏览器打开平台的地址可以不同（平台配置 server.public_url）。')" /></span>
        <input v-model="url" type="text" placeholder="http://127.0.0.1:18900" />
      </label>
      <label class="field">
        <span>{{ t('接口令牌') }}<HelpTip :text="t('在知识库平台“设定 › 接口令牌”新建，角色选“运维”（只读也能查资料，但不能发布）。令牌以 sok_ 开头，只显示一次。')" /></span>
        <input v-model="token" type="password" autocomplete="off" :placeholder="view?.has_token ? t('留空表示沿用已保存的令牌') : 'sok_…'" />
      </label>
      <label v-if="projects.length" class="field">
        <span>{{ t('对应知识库平台的哪个项目') }}<HelpTip :text="t('一套 Agent 对应知识库平台上的一个项目（项目 ID 不必一样）。不选时自动：有同 ID 的项目就用它，令牌只能看到一个项目时用那一个。每个环境查哪个环境库，在侧栏“知识库”页里选。')" /></span>
        <select v-model="project">
          <option value="">{{ t('自动') }}</option>
          <option v-for="p in projects" :key="p.id" :value="p.id">{{ t('{name}（{id}）', { name: p.name, id: p.id }) }}</option>
        </select>
      </label>
      <div class="actions">
        <button :disabled="busy || !canSubmit" @click="test">{{ t('测试连接') }}</button>
        <button class="primary" :disabled="busy || !canSubmit" @click="save">{{ t('保存') }}</button>
      </div>
      <p v-if="tested" class="banner small">
        {{ t('连接成功：SimpleOps Knowledge {version}，令牌是 {name}（{role}）。', { version: tested.version, name: tested.principal.name, role: roleName(tested.principal.role) }) }}
        <template v-if="tested.principal.projects?.length">{{ t('令牌只允许项目：{list}。', { list: tested.principal.projects.join(t('、')) }) }}</template>
        <template v-if="!tested.projects.length">{{ t('这个令牌一个项目都看不到，先在知识库平台“项目和库”里建项目。') }}</template>
      </p>
    </div>
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; }
.head h3 { margin: 0; }
.intro { margin: 6px 0 14px; }
.status { display: flex; align-items: center; gap: 10px; margin-bottom: 14px; padding: 10px 12px 10px 14px; }
.status.broken { border-color: var(--color-error); }
.lead-icon { color: var(--color-text-muted); flex: none; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
.form { padding: 14px; display: flex; flex-direction: column; gap: 10px; }
.form h4 { margin: 0; font-size: 14px; }
.field { display: flex; flex-direction: column; gap: 4px; }
.field span { display: flex; align-items: center; gap: 4px; font-size: 13px; }
.actions { display: flex; gap: 8px; }
</style>
