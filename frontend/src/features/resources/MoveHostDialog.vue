<!--
  搬服务器：新装时 Agent 所在的机器先登记在“默认项目 / 默认环境”，以后搬到真正的项目和环境。
    - 中间件没有“在哪台服务器上”这一项，所以列出本环境的中间件、MCP 接入、告警来源让人勾：
      默认勾上地址指向这台服务器的中间件，以及关联着它们的 MCP 和告警来源；
    - 一次性保存：要么全搬，要么都不动；关联断开（例如搬了 MCP 没搬它对应的中间件）会列出来，不保存；
    - 故障、对话、知识库这些历史记录留在原环境；告警来源搬走后推送地址会变，要去监控系统里改。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getInventory, listScopes, moveInventory } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Modal from '../../shared/ui/Modal.vue'

const props = defineProps<{ scope: Scope; hostId: string }>()
const emit = defineEmits<{ close: []; moved: [] }>()

interface RawItem { id: string; name?: string; type?: string; url?: string; middleware_id?: string; address?: string }

const scopes = ref<Scope[]>([])
const host = ref<RawItem | null>(null)
const middlewares = ref<RawItem[]>([])
const mcpServers = ref<RawItem[]>([])
const alertSources = ref<RawItem[]>([])
const target = ref('')
const pickedMw = ref<string[]>([])
const pickedMcp = ref<string[]>([])
const pickedAlert = ref<string[]>([])
const saving = ref(false)
const error = ref('')
const problems = ref<string[]>([])
const done = ref<Record<string, string> | null>(null)

const LOCAL = ['127.0.0.1', 'localhost', '::1', '[::1]']
/** 网址里的主机名，例如 http://127.0.0.1:9090 → 127.0.0.1 */
function urlHost(url?: string) {
  if (!url) return ''
  try {
    return new URL(url).hostname
  } catch {
    return ''
  }
}
/** 地址指向这台服务器：一样，或者服务器是本机、网址也是本机 */
function pointsTo(url?: string) {
  const a = host.value?.address ?? ''
  const h = urlHost(url)
  if (!h || !a) return false
  return h === a || (LOCAL.includes(a) && LOCAL.includes(h))
}

const targets = computed(() => scopes.value.filter((s) => !(s.project_id === props.scope.project_id && s.environment === props.scope.environment)))

onMounted(async () => {
  try {
    const [list, inv] = await Promise.all([listScopes(), getInventory()])
    scopes.value = list.scopes
    const doc = JSON.parse(inv.document)
    const env = doc.projects.find((p: any) => p.id === props.scope.project_id)?.environments.find((e: any) => e.id === props.scope.environment)
    host.value = (env?.hosts ?? []).find((h: RawItem) => h.id === props.hostId) ?? null
    middlewares.value = env?.middlewares ?? []
    mcpServers.value = env?.mcp_servers ?? []
    alertSources.value = env?.alert_sources ?? []
    // 默认勾：地址指向这台服务器的中间件，以及关联着它们（或者地址也指向这台服务器）的 MCP、告警来源
    pickedMw.value = middlewares.value.filter((m) => pointsTo(m.url)).map((m) => m.id)
    pickedMcp.value = mcpServers.value.filter((s) => (s.middleware_id && pickedMw.value.includes(s.middleware_id)) || pointsTo(s.url)).map((s) => s.id)
    pickedAlert.value = alertSources.value.filter((a) => a.middleware_id && pickedMw.value.includes(a.middleware_id)).map((a) => a.id)
    if (targets.value.length === 1) target.value = `${targets.value[0].project_id}/${targets.value[0].environment}`
  } catch (e) {
    error.value = (e as Error).message
  }
})

async function save() {
  const to = targets.value.find((s) => `${s.project_id}/${s.environment}` === target.value)
  if (!to) return
  saving.value = true
  error.value = ''
  problems.value = []
  try {
    const r = await moveInventory({
      from_project: props.scope.project_id, from_env: props.scope.environment,
      to_project: to.project_id, to_env: to.environment, host_id: props.hostId,
      middlewares: pickedMw.value, mcp_servers: pickedMcp.value, alert_sources: pickedAlert.value,
    })
    toast(t('已搬到 {project} / {env}', { project: to.project_name, env: to.environment_name }))
    if (Object.keys(r.alert_source_url ?? {}).length) done.value = r.alert_source_url
    else emit('moved')
  } catch (e) {
    error.value = (e as Error).message
    problems.value = e instanceof ApiError ? e.problems : []
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="t('把服务器搬到别的环境')" width="620px" @close="done ? emit('moved') : emit('close')">
    <template v-if="done">
      <p>{{ t('搬好了。告警来源的推送地址变了，请到监控系统（Alertmanager、Grafana……）里改成新的地址：') }}</p>
      <ul class="urls">
        <li v-for="(url, id) in done" :key="id"><code>{{ id }}</code> → <code>{{ url }}</code></li>
      </ul>
    </template>
    <template v-else-if="host">
      <p class="muted small">
        {{ t('服务器 {name}（{address}）现在在 {project} / {env}。', { name: host.name || host.id, address: host.address, project: scope.project_name, env: scope.environment_name }) }}
      </p>
      <label class="field">
        <span>{{ t('搬到') }}</span>
        <select v-model="target">
          <option value="" disabled>{{ targets.length ? t('选择环境…') : t('还没有别的环境：先在“环境与项目”里新增一个') }}</option>
          <option v-for="s in targets" :key="`${s.project_id}/${s.environment}`" :value="`${s.project_id}/${s.environment}`">{{ s.project_name }} / {{ s.environment_name }}</option>
        </select>
      </label>

      <template v-if="middlewares.length || mcpServers.length || alertSources.length">
        <p class="hint small">{{ t('跟着一起搬（默认勾上地址指向这台服务器的；关联着的要一起搬）：') }}</p>
        <div v-if="middlewares.length" class="group">
          <h4>{{ t('中间件') }}</h4>
          <label v-for="m in middlewares" :key="m.id" class="check">
            <input v-model="pickedMw" type="checkbox" :value="m.id" /> {{ m.name || m.id }} <span class="muted small">{{ m.type }} {{ m.url }}</span>
          </label>
        </div>
        <div v-if="mcpServers.length" class="group">
          <h4>{{ t('MCP 接入') }}</h4>
          <label v-for="s in mcpServers" :key="s.id" class="check">
            <input v-model="pickedMcp" type="checkbox" :value="s.id" /> {{ s.name || s.id }}
            <span v-if="s.middleware_id" class="muted small">{{ t('关联中间件 {id}', { id: s.middleware_id }) }}</span>
          </label>
        </div>
        <div v-if="alertSources.length" class="group">
          <h4>{{ t('告警来源') }}</h4>
          <label v-for="a in alertSources" :key="a.id" class="check">
            <input v-model="pickedAlert" type="checkbox" :value="a.id" /> {{ a.name || a.id }}
            <span v-if="a.middleware_id" class="muted small">{{ t('关联中间件 {id}', { id: a.middleware_id }) }}</span>
          </label>
        </div>
      </template>
      <ul class="notes muted small">
        <li>{{ t('故障、对话、知识库这些历史记录留在原环境，不跟着搬。') }}</li>
        <li>{{ t('告警来源搬走后推送地址会变，搬完会告诉你新地址。') }}</li>
        <li>{{ t('任务里指定了原环境的，要自己去改。') }}</li>
      </ul>
    </template>

    <div v-if="error" class="banner error">
      <strong>{{ error }}</strong>
      <ul v-if="problems.length"><li v-for="p in problems" :key="p">{{ p }}</li></ul>
    </div>

    <template #footer>
      <template v-if="done"><button class="primary" @click="emit('moved')">{{ t('知道了') }}</button></template>
      <template v-else>
        <button @click="emit('close')">{{ t('取消') }}</button>
        <button class="primary" :disabled="saving || !target || !host" @click="save">{{ saving ? t('搬迁中…') : t('搬过去') }}</button>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 10px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.hint { margin: 14px 0 4px; }
.group h4 { margin: 10px 0 4px; font-size: 12.5px; color: var(--color-text-muted); font-weight: 500; }
.check { display: flex; align-items: center; gap: 8px; padding: 3px 0; font-size: 13px; }
.check input { width: auto; }
.notes { margin: 14px 0 0; padding-left: 18px; }
.urls { padding-left: 18px; }
.banner { margin-top: 12px; }
.banner ul { margin: 6px 0 0; padding-left: 20px; }
</style>
