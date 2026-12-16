<!--
  侧栏“知识库”（Agent 里的一页，用户 12-14 定）：
    - 自家知识库（SimpleOps Knowledge，单独安装的平台）：这套 Agent 对应平台上的哪个项目，每个环境查哪个环境库
      （加上项目通用库总是一起查）。默认同 ID 的环境库，管理员可以在表里换；当前环境那一行标出来。
      每行“打开”在新标签页打开知识库平台的那个库（平台有自己的登录）。
    - 别家知识库：当前环境在资源管理里登记成知识库的 MCP，只读列出，点了去资源管理看；
      别家的只做检索（也能跨环境查），原件预览、版本、过期提醒、复盘草稿这些只有自家知识库有。
    - 没接自家知识库：说明不接也能完整用，管理员有“去接”。
  “设定 › 知识库”只放地址、令牌、选项目。
-->
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { getKnowledgeBinding, setKnowledgeLibrary } from '../../api/endpoints'
import type { KnowledgeBinding, Scope } from '../../api/types'
import { envColorOf } from '../../shared/envColor'
import { t } from '../../shared/i18n'
import { knowledgeLink, knowledgePlatformURL } from '../../shared/knowledgeLink'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{ scope: Scope; scopes: Scope[] }>()
const emit = defineEmits<{ openSettings: []; openResources: [] }>()

const NO_LIBRARY = '-'
const binding = ref<KnowledgeBinding | null>(null)
const error = ref('')
const saving = ref('')

async function load() {
  error.value = ''
  try {
    binding.value = await getKnowledgeBinding()
  } catch (e) {
    error.value = (e as Error).message
  }
}
onMounted(load)
watch(() => knowledgeLink.configured, load)

/** 这套 Agent 的环境（一个项目下的） */
const envs = computed(() => props.scopes.filter((s) => s.project_id === props.scope.project_id))
const project = computed(() => binding.value?.project ?? null)
const libraryName = (id: string) => project.value?.environments.find((e) => e.id === id)?.name ?? id

/** 下拉框现在的值：选过的环境库、只查通用库，或默认 */
function choiceOf(env: string): string {
  const target = binding.value?.targets[env]
  if (!target?.chosen) return ''
  return target.library || NO_LIBRARY
}
/** “默认”那一项写明默认是什么 */
function defaultLabel(env: string): string {
  const same = project.value?.environments.some((e) => e.id === env)
  return same ? t('默认：同 ID 的环境库 {name}', { name: libraryName(env) }) : t('默认：没有同 ID 的环境库，只查通用库')
}

async function choose(env: string, library: string) {
  saving.value = env
  try {
    await setKnowledgeLibrary(env, library)
    toast(t('已保存'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = ''
  }
}

/** 知识库平台里打开某个库的地址（library 空是项目通用库） */
function libraryURL(library: string): string {
  const base = binding.value?.public_url?.replace(/\/+$/, '')
  if (!base || !project.value) return ''
  return `${base}/#/library/${encodeURIComponent(project.value.id)}/${encodeURIComponent(library)}`
}
function open(library: string) {
  const url = libraryURL(library)
  if (url) window.open(url, '_blank', 'noopener')
}

const current = computed(() => binding.value?.targets[props.scope.environment] ?? null)
const others = computed(() => binding.value?.others[props.scope.environment] ?? [])
const platformHome = computed(() => knowledgePlatformURL())
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('知识库') }}</h2>
        <span class="scope-chip">{{ t('当前环境：{name}', { name: scope.environment_name }) }}</span>
      </div>
      <p v-if="error" class="banner error">{{ error }}</p>

      <!-- 自家知识库 -->
      <section class="block">
        <h3><Icon name="book" :size="16" /> {{ t('自家知识库（SimpleOps Knowledge）') }}</h3>

        <div v-if="binding && !binding.configured" class="card body">
          <p>{{ t('还没有接自家知识库。不接也能完整使用 Agent；接上后回答会带上知识库里的资料和来源，故障复盘、开发资料也能发布到知识库。') }}</p>
          <p class="muted small">{{ t('知识库平台是单独安装的程序（有自己的网页和账号），装好后在平台“设定 › 接口令牌”里发一个令牌，填进 Agent 的“设定 › 知识库”。') }}</p>
          <button v-if="isAdmin" class="primary small" @click="emit('openSettings')"><Icon name="settings" :size="13" /> {{ t('去接（设定 › 知识库）') }}</button>
          <p v-else class="muted small">{{ t('请管理员接上。') }}</p>
        </div>

        <template v-else-if="binding">
          <p v-if="binding.error" class="banner error">{{ t('连不上知识库平台：{message}', { message: binding.error }) }}</p>

          <div v-if="current" class="card body now">
            <div class="now-text">
              <template v-if="current.library">{{ t('这个环境查：环境库「{library}」+ 项目通用库', { library: libraryName(current.library) }) }}</template>
              <template v-else>{{ t('这个环境只查项目通用库（没有对应的环境库）') }}</template>
              <div class="muted small">
                {{ t('知识库平台上的项目：{name}', { name: project ? t('{name}（{id}）', { name: project.name, id: project.id }) : current.project }) }}
                <template v-if="isAdmin"> · <a href="#" @click.prevent="emit('openSettings')">{{ t('换项目') }}</a></template>
              </div>
              <div v-if="current.problem" class="error-text small">{{ current.problem }}</div>
            </div>
            <div class="now-actions">
              <button class="primary small" :disabled="!libraryURL(current.library)" @click="open(current.library)">
                <Icon name="external" :size="13" /> {{ t('打开知识库平台') }}
              </button>
              <button v-if="current.library" class="small" :disabled="!libraryURL('')" @click="open('')">{{ t('打开通用库') }}</button>
            </div>
          </div>
          <p v-if="!binding.public_url && !binding.error" class="muted small">{{ t('知识库平台没有设置浏览器地址（平台配置 server.public_url），打不开它的网页；检索不受影响。') }}</p>

          <table class="map card">
            <thead>
              <tr><th>{{ t('Agent 的环境') }}</th><th>{{ t('查知识库平台的哪个环境库') }}</th><th></th></tr>
            </thead>
            <tbody>
              <tr v-for="e in envs" :key="e.environment" :class="{ current: e.environment === scope.environment }">
                <td><span class="env-dot" :class="envColorOf(e.color)"></span> {{ e.environment_name }} <code class="muted">{{ e.environment }}</code></td>
                <td>
                  <select v-if="isAdmin && project" :value="choiceOf(e.environment)" :disabled="saving === e.environment" @change="choose(e.environment, ($event.target as HTMLSelectElement).value)">
                    <option value="">{{ defaultLabel(e.environment) }}</option>
                    <option v-for="lib in project.environments" :key="lib.id" :value="lib.id">{{ t('{name}（{id}）', { name: lib.name, id: lib.id }) }}</option>
                    <option :value="NO_LIBRARY">{{ t('只查通用库') }}</option>
                  </select>
                  <span v-else>{{ binding.targets[e.environment]?.library ? libraryName(binding.targets[e.environment].library) : t('只查通用库') }}</span>
                  <div v-if="binding.targets[e.environment]?.problem" class="error-text small">{{ binding.targets[e.environment].problem }}</div>
                </td>
                <td class="right">
                  <button class="plain small" :disabled="!libraryURL(binding.targets[e.environment]?.library ?? '')" @click="open(binding.targets[e.environment]?.library ?? '')">{{ t('打开') }}</button>
                </td>
              </tr>
            </tbody>
          </table>
          <p class="muted small">{{ t('项目通用库每个环境都会一起查。环境库默认用同 ID 的；ID 不一样或想换，管理员在上面选。') }}</p>
          <p v-if="platformHome" class="muted small"><a :href="platformHome" target="_blank" rel="noopener">{{ t('打开知识库平台首页') }}</a></p>
        </template>
      </section>

      <!-- 别家知识库 -->
      <section class="block">
        <h3><Icon name="globe" :size="16" /> {{ t('别家知识库（在资源管理里登记的 MCP）') }}</h3>
        <div v-if="others.length" class="card body">
          <ul class="others">
            <li v-for="o in others" :key="o.id">
              <strong>{{ o.name }}</strong> <code class="muted">{{ o.id }}</code>
              <span class="muted small">{{ t('检索工具：{tool}', { tool: o.tool }) }}</span>
            </li>
          </ul>
          <p class="muted small">{{ t('别家知识库只做检索（也能在别的环境里查）；原件预览、版本、过期提醒、复盘草稿这些只有自家知识库有。') }}</p>
          <button v-if="isAdmin" class="small" @click="emit('openResources')">{{ t('在资源管理里看') }}</button>
        </div>
        <div v-else class="card body">
          <p class="muted">{{ t('这个环境没有登记别家知识库。要接 RAGFlow、Dify、WeKnora 等，在资源管理 › MCP 接入里登记，勾“这是知识库”。') }}</p>
          <button v-if="isAdmin" class="small" @click="emit('openResources')">{{ t('去资源管理') }}</button>
        </div>
      </section>
    </div>
  </div>
</template>

<style scoped>
.head { gap: 8px; margin-bottom: 12px; flex-wrap: wrap; align-items: center; }
.head h2 { margin: 0; }
.scope-chip { font-size: 12.5px; padding: 2px 10px; border-radius: 999px; background: var(--color-accent-soft); color: var(--color-accent); }
.block { margin-bottom: 22px; }
.block h3 { display: flex; align-items: center; gap: 6px; font-size: 15px; margin: 0 0 10px; }
.body { padding: 12px 14px; display: flex; flex-direction: column; gap: 8px; align-items: flex-start; }
.body p { margin: 0; }
.now { flex-direction: row; justify-content: space-between; align-items: center; flex-wrap: wrap; margin-bottom: 10px; }
.now-text { display: flex; flex-direction: column; gap: 3px; font-weight: 500; }
.now-text .small { font-weight: 400; }
.now-actions { display: flex; gap: 8px; flex-wrap: wrap; }
.map { width: 100%; border-collapse: collapse; margin: 4px 0 6px; padding: 0; }
.map th, .map td { text-align: left; padding: 8px 12px; font-size: 13px; border-bottom: 1px solid var(--color-border); vertical-align: top; }
.map th { font-weight: 500; color: var(--color-text-muted); }
.map tr:last-child td { border-bottom: none; }
.map tr.current td { background: var(--color-accent-soft); }
.map select { max-width: 100%; }
.right { text-align: right; width: 1%; white-space: nowrap; }
.others { margin: 0; padding-left: 18px; display: flex; flex-direction: column; gap: 4px; }
</style>
