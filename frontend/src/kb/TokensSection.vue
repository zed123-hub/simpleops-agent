<!--
  知识库平台 › 设定 › 接口令牌（管理员）：给 SimpleOps Agent、别的 Agent 或工具用。
    - 角色“只读”：只能经 MCP 检索、取全文；“运维”：再加上写入接口（Agent 发布故障复盘草稿、开发资料）；
    - 令牌以 sok_ 开头，建好时只显示一次（服务器只存哈希），丢了就作废再建一个；
    - 作废后马上不能用；已作废的留在“已作废”里备查，不需要了可以从列表里删掉（一个个删或全部删）；
    - 可选“只允许这些项目”：一个知识库平台给几套 SimpleOps Agent 共用时，每套只能看自己的项目（服务端按它拒绝）。
  下面写着 MCP 地址和 SimpleOps Agent 里怎么填，复制就能用。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { createAPIToken, deleteAPITokenRecord, listAPITokens, listScopes, revokeAPIToken } from '../api/endpoints'
import type { APIToken } from '../api/types'
import { copyText } from '../shared/clipboard'
import { dateLocale, t } from '../shared/i18n'
import { toast } from '../shared/toast'
import HelpTip from '../shared/ui/HelpTip.vue'
import Icon from '../shared/ui/Icon.vue'
import Modal from '../shared/ui/Modal.vue'

const props = defineProps<{ publicURL: string }>()

const tokens = ref<APIToken[]>([])
const error = ref('')
const busy = ref(false)
const creating = ref(false)
const form = ref({ name: 'simpleops-agent', role: 'operator', projects: [] as string[] })
/** 平台上的项目（给“只允许这些项目”勾选） */
const projects = ref<{ id: string; name: string }[]>([])
/** 刚建好的令牌原文（只显示这一次） */
const created = ref('')

const base = computed(() => (props.publicURL || window.location.origin).replace(/\/+$/, ''))
const mcpURL = computed(() => `${base.value}/mcp`)
const active = computed(() => tokens.value.filter((x) => !x.revoked_at))
const revoked = computed(() => tokens.value.filter((x) => x.revoked_at))
const roleNames: Record<string, string> = { viewer: t('只读'), operator: t('运维') }

async function load() {
  try {
    tokens.value = (await listAPITokens()).tokens
    error.value = ''
    const seen = new Map<string, string>()
    for (const sc of (await listScopes()).scopes) if (!seen.has(sc.project_id)) seen.set(sc.project_id, sc.project_name || sc.project_id)
    projects.value = [...seen].map(([id, name]) => ({ id, name }))
  } catch (e) {
    error.value = (e as Error).message
  }
}

async function create() {
  busy.value = true
  try {
    const r = await createAPIToken(form.value.name.trim(), form.value.role, form.value.projects)
    created.value = r.raw
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

function closeCreate() {
  creating.value = false
  created.value = ''
  form.value = { name: 'simpleops-agent', role: 'operator', projects: [] }
}
const projectName = (id: string) => projects.value.find((p) => p.id === id)?.name ?? id

async function revoke(tok: APIToken) {
  if (!window.confirm(t('作废令牌“{name}”？用它的 Agent 或工具会马上连不上。', { name: tok.name }))) return
  try {
    await revokeAPIToken(tok.id)
    toast(t('已作废'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  }
}

/** 从列表里删掉已作废的令牌（只删记录，令牌早就不能用了） */
async function purge(list: APIToken[]) {
  const question = list.length === 1
    ? t('从列表里删掉已作废的令牌“{name}”？', { name: list[0].name })
    : t('从列表里删掉全部 {n} 个已作废的令牌？', { n: list.length })
  if (!window.confirm(question)) return
  try {
    for (const tok of list) await deleteAPITokenRecord(tok.id)
    toast(t('已删除'))
  } catch (e) {
    toast((e as Error).message)
  }
  await load()
}

async function copy(text: string) {
  if (await copyText(text)) toast(t('已复制'))
}

const time = (iso?: string | null) => (iso ? new Date(iso).toLocaleString(dateLocale) : t('从未'))
onMounted(load)
</script>

<template>
  <section>
    <div class="head">
      <h3>{{ t('接口令牌') }}</h3>
      <HelpTip :text="t('给 SimpleOps Agent、别的 Agent 或工具用的令牌。只读：经 MCP 检索、取全文；运维：再加上写入（Agent 发布故障复盘草稿、开发资料）。\n令牌只在建好时显示一次，服务器只存哈希；丢了就作废再建一个。')" />
      <span class="spacer"></span>
      <button class="small" @click="creating = true"><Icon name="plus" :size="14" /> {{ t('新建令牌') }}</button>
    </div>
    <p v-if="error" class="banner error">{{ error }}</p>

    <div class="card how">
      <div class="row"><span class="muted">{{ t('MCP 地址') }}</span><code>{{ mcpURL }}</code><button class="icon" :title="t('复制')" @click="copy(mcpURL)"><Icon name="copy" :size="13" /></button></div>
      <div class="row"><span class="muted">{{ t('平台地址') }}</span><code>{{ base }}</code><button class="icon" :title="t('复制')" @click="copy(base)"><Icon name="copy" :size="13" /></button></div>
      <p class="muted small">{{ t('SimpleOps Agent：在“设定 › 知识库”填平台地址和一个“运维”令牌。别的 Agent 或工具：按 MCP（Streamable HTTP）接上面的地址，请求头 Authorization: Bearer 令牌，工具是 search 和 fetch。') }}</p>
    </div>

    <div v-for="tok in active" :key="tok.id" class="card item">
      <Icon name="key" :size="17" class="lead-icon" />
      <div class="text">
        <div class="name">{{ tok.name }} <span class="badge">{{ roleNames[tok.role] ?? tok.role }}</span>
          <span v-if="tok.projects?.length" class="badge" :title="t('这个令牌只能看这些项目')">{{ t('只限 {list}', { list: tok.projects.map(projectName).join(t('、')) }) }}</span></div>
        <div class="muted small">{{ t('…{hint} · {by} 建于 {at} · 最近使用 {used}', { hint: tok.token_hint, by: tok.created_by, at: time(tok.created_at), used: time(tok.last_used_at) }) }}</div>
      </div>
      <button class="icon danger" :title="t('作废')" @click="revoke(tok)"><Icon name="trash" :size="15" /></button>
    </div>
    <p v-if="!active.length && !error" class="muted small">{{ t('还没有令牌。') }}</p>
    <details v-if="revoked.length" class="revoked">
      <summary class="muted small">{{ t('已作废的 {n} 个', { n: revoked.length }) }}</summary>
      <div v-for="tok in revoked" :key="tok.id" class="muted small revoked-row">
        <span>{{ t('{name}（…{hint}），{at} 作废', { name: tok.name, hint: tok.token_hint, at: time(tok.revoked_at) }) }}</span>
        <button class="icon" :title="t('从列表里删掉')" @click="purge([tok])"><Icon name="x" :size="13" /></button>
      </div>
      <button v-if="revoked.length > 1" class="plain small" @click="purge(revoked)"><Icon name="trash" :size="13" /> {{ t('全部删掉') }}</button>
    </details>

    <Modal v-if="creating" :title="created ? t('令牌已建好') : t('新建令牌')" width="520px" @close="closeCreate">
      <template v-if="!created">
        <label class="field">
          <span>{{ t('名字') }}</span>
          <input v-model="form.name" maxlength="64" :placeholder="t('例如 simpleops-agent')" />
        </label>
        <label class="field">
          <span>{{ t('角色') }}</span>
          <select v-model="form.role">
            <option value="operator">{{ t('运维：检索 + 发布故障复盘、开发资料（给 SimpleOps Agent 用）') }}</option>
            <option value="viewer">{{ t('只读：只能检索、取全文（给别的 Agent 或工具用）') }}</option>
          </select>
        </label>
        <fieldset v-if="projects.length > 1" class="field projects">
          <legend>{{ t('只允许这些项目（可选）') }}</legend>
          <label v-for="p in projects" :key="p.id" class="check"><input v-model="form.projects" type="checkbox" :value="p.id" /> {{ p.name }} <span class="muted small">{{ p.id }}</span></label>
          <p class="muted small">{{ t('不勾 = 能看所有项目。一个知识库平台给几套 SimpleOps Agent 共用时，给每套发一个只限它项目的令牌，它就看不到别的项目。用哪个项目、各环境查哪个库，在 SimpleOps Agent 里选。') }}</p>
        </fieldset>
      </template>
      <template v-else>
        <p class="banner">{{ t('令牌只显示这一次，请现在复制保存。') }}</p>
        <div class="raw"><code>{{ created }}</code><button class="small" @click="copy(created)"><Icon name="copy" :size="13" /> {{ t('复制') }}</button></div>
      </template>
      <template #footer>
        <button v-if="!created" @click="closeCreate">{{ t('取消') }}</button>
        <button v-if="!created" class="primary" :disabled="busy || !form.name.trim()" @click="create">{{ t('新建') }}</button>
        <button v-else class="primary" @click="closeCreate">{{ t('完成') }}</button>
      </template>
    </Modal>
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; }
.head h3 { margin: 0; }
.projects { border: none; padding: 0; margin: 0; display: flex; flex-direction: column; gap: 4px; }
.projects legend { font-size: 13px; margin-bottom: 4px; padding: 0; }
.projects .check { display: flex; align-items: center; gap: 6px; font-size: 13px; }
.projects p { margin: 2px 0 0; }
.how { padding: 12px 14px; margin-bottom: 14px; display: flex; flex-direction: column; gap: 6px; }
.how .row { display: flex; align-items: center; gap: 8px; }
.how .row > span { width: 72px; flex: none; font-size: 13px; }
.how code { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.how p { margin: 4px 0 0; }
.item { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; padding: 10px 12px 10px 14px; }
.lead-icon { color: var(--color-text-muted); flex: none; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
.revoked { margin-top: 8px; }
.revoked-row { display: flex; align-items: center; gap: 6px; }
.field { display: flex; flex-direction: column; gap: 4px; margin-bottom: 10px; }
.raw { display: flex; align-items: center; gap: 8px; }
.raw code { flex: 1; word-break: break-all; padding: 8px; background: var(--color-surface-2); border-radius: var(--radius-sm); }
</style>
