<!--
  绑定 Git / 同步设置（docs/design/26-知识库更新策略.md，只有管理员）。
  知识库的一个文件夹绑定 Git 仓库的一个目录，按同步时间（默认每天 03:00，环境时区）单向同步进来：
  新文件建文档、改过的存新版本、仓库里删掉的进回收站；文件夹结构和仓库一致，内容只能在 Git 上改。
    仓库地址只收 https://（或 http://），令牌从“凭据”里选（也可以在这里新增，保存后页面看不到内容），公开仓库不用选；
    默认收 Word、Excel、PPT、PDF、Markdown、文本、CSV、draw.io / Visio 图，代码和脚本要勾选才收（代码一般用 Git MCP 现查）；
    “测试连接”会真的连一次仓库，告诉你分支、目录在不在、会收几个文件，不导入任何东西。
  新建时：从文件夹菜单点进来就绑定那个文件夹（要是空的）；从目录树上方的按钮点进来就新建一个文件夹。
-->
<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { createGitSource, listCredentials, putCredential, testGitSource, updateGitSource } from '../../api/endpoints'
import type { Credential, KBFolder, KBGitInput, KBGitRun, KBGitSource, KBGitTestResult, KBLibrary } from '../../api/types'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import type { EnvOption } from './folders'
import { libraryName } from './library'

const props = defineProps<{
  library: KBLibrary
  environments: EnvOption[]
  /** 修改已有来源时传 */
  source?: KBGitSource | null
  /** 新建时绑定这个已有文件夹（为空就新建文件夹） */
  folder?: KBFolder | null
}>()
const emit = defineEmits<{ close: []; saved: [source: KBGitSource, run: KBGitRun | null] }>()

const editing = computed(() => !!props.source)
const common = computed(() => props.library.environment === '')
const weekdayNames = [t('周一'), t('周二'), t('周三'), t('周四'), t('周五'), t('周六'), t('周日')]

const s = props.source
const form = reactive({
  name: s?.name ?? '',
  new_folder: '',
  repo_url: s?.repo_url ?? '',
  branch: s?.branch ?? 'main',
  path: s?.path ?? '',
  platform: s?.platform ?? '',
  include_code: s?.include_code ?? false,
  username: s?.username ?? '',
  credential_ref: s?.credential_ref ?? '',
  every: s?.schedule.every ?? 'day',
  time: s?.schedule.time || '03:00',
  weekdays: s?.schedule.weekdays?.length ? [...s.schedule.weekdays] : [1],
  notify_mode: s?.notify_mode ?? 'failure',
  notify_environment: s?.notify_environment ?? '',
  enabled: s?.enabled ?? true,
})
const showAdvanced = ref(!!(s?.username || s?.platform))
const saving = ref(false)
const error = ref('')

// 新文件夹的名字默认跟着仓库名走，用户改过就不再跟。
const folderTouched = ref(false)
const repoName = computed(() => {
  const m = /([^/]+?)(\.git)?\/?$/.exec(form.repo_url.trim())
  return m ? decodeURIComponent(m[1]) : ''
})
watch([repoName, () => form.path], () => {
  if (folderTouched.value || editing.value || props.folder) return
  const last = form.path.split('/').filter(Boolean).pop()
  form.new_folder = last || repoName.value
})

// —— 凭据（只读令牌）——
const credentials = ref<Credential[]>([])
async function refreshCredentials() {
  try {
    credentials.value = (await listCredentials()).credentials
  } catch {
    credentials.value = []
  }
}
onMounted(refreshCredentials)
const credentialOptions = computed(() => {
  const list = credentials.value.map((c) => ({ value: c.ref, label: c.name }))
  if (form.credential_ref && !list.some((o) => o.value === form.credential_ref)) list.unshift({ value: form.credential_ref, label: t('当前：{ref}', { ref: form.credential_ref }) })
  return list
})
const newCred = reactive({ open: false, name: '', value: '', saving: false, error: '' })
function openNewCredential() {
  const base = (repoName.value || 'git').replace(/[^A-Za-z0-9._-]/g, '-').replace(/^[^A-Za-z0-9]+/, '') || 'git'
  Object.assign(newCred, { open: true, name: `${base}-read-token`, value: '', error: '' })
}
async function saveNewCredential() {
  newCred.saving = true
  newCred.error = ''
  try {
    const info = await putCredential(newCred.name.trim(), newCred.value)
    await refreshCredentials()
    form.credential_ref = info.ref
    Object.assign(newCred, { open: false, value: '' })
  } catch (e) {
    newCred.error = (e as Error).message
  } finally {
    newCred.saving = false
  }
}

function toggleWeekday(d: number) {
  form.weekdays = form.weekdays.includes(d) ? form.weekdays.filter((x) => x !== d) : [...form.weekdays, d].sort()
}

function input(): KBGitInput {
  const out: KBGitInput = {
    name: form.name.trim(),
    repo_url: form.repo_url.trim(),
    branch: form.branch.trim(),
    path: form.path.trim(),
    platform: form.platform,
    include_code: form.include_code,
    username: form.username.trim(),
    credential_ref: form.credential_ref,
    schedule: form.every === 'manual' ? { every: 'manual' } : form.every === 'week' ? { every: 'week', time: form.time, weekdays: form.weekdays } : { every: 'day', time: form.time },
    notify_mode: form.notify_mode,
    notify_environment: common.value ? form.notify_environment : '',
    enabled: form.enabled,
  }
  if (!editing.value) {
    if (props.folder) out.folder_id = props.folder.id
    else out.new_folder = form.new_folder.trim()
  }
  return out
}

// —— 测试连接 ——
const testing = ref(false)
const test = ref<{ ok: boolean; error?: string; result?: KBGitTestResult } | null>(null)
async function runTest() {
  testing.value = true
  test.value = null
  error.value = ''
  try {
    test.value = await testGitSource(props.library, input())
  } catch (e) {
    test.value = { ok: false, error: (e as Error).message }
  } finally {
    testing.value = false
  }
}

async function save() {
  saving.value = true
  error.value = ''
  try {
    if (props.source) emit('saved', await updateGitSource(props.source.id, input()), null)
    else {
      const res = await createGitSource(props.library, input())
      emit('saved', res.source, res.run)
    }
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}

const tzHint = computed(() =>
  common.value
    ? t('按“按哪个环境的通知规则发”选的那个环境的时区算；没选时按服务器时区')
    : t('按{v}的时区算', { v: props.environments.find((e) => e.id === props.library.environment)?.name || props.library.environment }),
)
const canSave = computed(() => form.repo_url.trim() !== '' && (editing.value || !!props.folder || form.new_folder.trim() !== '') && (form.every !== 'week' || form.weekdays.length > 0))
</script>

<template>
  <Modal :title="editing ? t('同步设置：{name}', { name: source?.name ?? '' }) : t('绑定 Git 仓库')" width="620px" @close="emit('close')">
    <p class="small muted intro">
      {{ t('Git 上的设计书、参数表按同步时间单向同步进{v}：新文件建文档，改过的存新版本，仓库里删掉的进回收站。文件夹结构和仓库一致，内容只能在 Git 上改。', { v: libraryName(library.environment, environments) }) }}
    </p>

    <div class="grid">
      <label class="field wide">
        <span>{{ t('仓库地址') }}</span>
        <input v-model="form.repo_url" :placeholder="t('https://gitlab.example.com/组/设计书.git')" spellcheck="false" />
      </label>
      <label class="field">
        <span>{{ t('分支') }}</span>
        <input v-model="form.branch" placeholder="main" spellcheck="false" />
      </label>
      <label class="field">
        <span>{{ t('仓库里的目录') }}</span>
        <input v-model="form.path" :placeholder="t('不填就是整个仓库，例如 docs/设计')" spellcheck="false" />
      </label>
      <div class="field wide">
        <span>{{ t('只读令牌（凭据）') }}</span>
        <div class="row cred-row">
          <select v-model="form.credential_ref" class="cred">
            <option value="">{{ t('不需要（公开仓库）') }}</option>
            <option v-for="o in credentialOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
          </select>
          <button type="button" class="plain small" @click="openNewCredential"><Icon name="plus" :size="13" /> {{ t('新增凭据') }}</button>
        </div>
        <p class="small muted">{{ t('请项目方建一个只有读权限的令牌（GitLab：read_repository；GitHub：Contents 只读），不要用个人的全权限令牌。') }}</p>
        <div v-if="newCred.open" class="new-cred">
          <input v-model="newCred.name" :placeholder="t('凭据名称')" spellcheck="false" />
          <input v-model="newCred.value" type="password" autocomplete="new-password" :placeholder="t('令牌（保存后页面上看不到）')" />
          <button type="button" class="small" :disabled="newCred.saving || !newCred.name.trim() || !newCred.value" @click="saveNewCredential">{{ t('保存凭据') }}</button>
          <button type="button" class="plain small" @click="newCred.open = false">{{ t('取消') }}</button>
          <p v-if="newCred.error" class="small error-text">{{ newCred.error }}</p>
        </div>
      </div>

      <div class="field wide">
        <span>{{ t('收哪些文件') }}</span>
        <p class="small muted">{{ t('默认收 Word、Excel、PPT、PDF、Markdown、文本、CSV、draw.io 和 Visio 图；图片、压缩包、程序不收，单个文件超过 50MB 跳过。') }}</p>
        <label class="check"><input v-model="form.include_code" type="checkbox" /> {{ t('也收代码、脚本、配置文件（一般不用：代码用 Git MCP 现查更准）') }}</label>
      </div>

      <div class="field wide">
        <span>{{ t('同步时间') }}</span>
        <div class="row sched">
          <select v-model="form.every">
            <option value="day">{{ t('每天') }}</option>
            <option value="week">{{ t('每周') }}</option>
            <option value="manual">{{ t('只手动同步') }}</option>
          </select>
          <template v-if="form.every === 'week'">
            <button v-for="(n, i) in weekdayNames" :key="i" type="button" class="day" :class="{ on: form.weekdays.includes(i + 1) }" @click="toggleWeekday(i + 1)">{{ n }}</button>
          </template>
          <input v-if="form.every !== 'manual'" v-model="form.time" type="time" class="time" />
        </div>
        <p class="small muted">{{ form.every === 'manual' ? t('不定时同步，需要时在文件夹菜单里点“立即同步”。') : tzHint }}</p>
        <label v-if="editing && form.every !== 'manual'" class="check"><input v-model="form.enabled" type="checkbox" /> {{ t('开启定时同步（关掉后只能手动同步）') }}</label>
      </div>

      <div class="field">
        <span>{{ t('通知') }}</span>
        <select v-model="form.notify_mode">
          <option value="failure">{{ t('只在失败时通知') }}</option>
          <option value="always">{{ t('每次同步都通知') }}</option>
          <option value="none">{{ t('不通知') }}</option>
        </select>
      </div>
      <label v-if="common && form.notify_mode !== 'none'" class="field">
        <span>{{ t('按哪个环境的通知规则发') }}</span>
        <select v-model="form.notify_environment">
          <option value="">{{ t('不发（没选环境）') }}</option>
          <option v-for="e in environments" :key="e.id" :value="e.id">{{ e.name }}</option>
        </select>
      </label>
      <p v-if="form.notify_mode !== 'none'" class="small muted wide">{{ t('发到环境里“任务结果”通知规则对应的渠道；通知里不写仓库地址。') }}</p>

      <label v-if="!editing && !folder" class="field">
        <span>{{ t('放进新文件夹') }}</span>
        <input v-model="form.new_folder" :placeholder="t('文件夹名称')" @input="folderTouched = true" />
      </label>
      <p v-else-if="!editing && folder" class="small wide">{{ t('绑定到文件夹「{name}」（要是空文件夹）。', { name: folder.name }) }}</p>
      <label class="field">
        <span>{{ t('名称') }}</span>
        <input v-model="form.name" :placeholder="t('不填用“仓库名/目录”')" />
      </label>

      <button type="button" class="plain small wide adv-toggle" @click="showAdvanced = !showAdvanced">
        <Icon :name="showAdvanced ? 'chevron-down' : 'chevron-right'" :size="12" /> {{ t('高级') }}
      </button>
      <template v-if="showAdvanced">
        <label class="field">
          <span>{{ t('HTTPS 用户名') }}</span>
          <input v-model="form.username" placeholder="oauth2" spellcheck="false" />
        </label>
        <label class="field">
          <span>{{ t('“在 Git 中打开”的链接格式') }}</span>
          <select v-model="form.platform">
            <option value="">{{ t('按地址自动判断') }}</option>
            <option value="gitlab">GitLab</option>
            <option value="github">GitHub</option>
            <option value="gitea">{{ t('Gitea / Forgejo') }}</option>
            <option value="none">{{ t('不生成链接') }}</option>
          </select>
        </label>
      </template>
    </div>

    <div v-if="test" class="test" :class="test.ok ? 'ok' : 'bad'">
      <template v-if="test.ok && test.result">
        <strong>{{ t('连接成功') }}</strong>
        <span>{{ t('最新提交 {c}，会收 {n} 个文件，不收 {m} 个', { c: test.result.commit.slice(0, 8), n: test.result.files, m: test.result.ignored }) }}</span>
        <span v-if="test.result.too_large">{{ t('，{n} 个超过 50MB 会跳过', { n: test.result.too_large }) }}</span>
        <ul v-if="test.result.samples.length" class="samples">
          <li v-for="p in test.result.samples" :key="p"><code>{{ p }}</code></li>
        </ul>
        <a v-if="test.result.link" :href="test.result.link" target="_blank" rel="noopener noreferrer" class="small">{{ t('试试“在 Git 中打开”的链接') }} <Icon name="external" :size="12" /></a>
      </template>
      <template v-else>
        <strong>{{ t('连接失败') }}</strong> <span>{{ test.error }}</span>
      </template>
    </div>
    <p v-if="error" class="banner error">{{ error }}</p>

    <template #footer>
      <button :disabled="testing || !form.repo_url.trim()" @click="runTest"><Icon name="refresh" :size="13" /> {{ testing ? t('正在连接…') : t('测试连接') }}</button>
      <span class="spacer"></span>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="saving || !canSave" @click="save">{{ editing ? t('保存') : t('绑定并同步') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.intro { line-height: 1.7; margin-bottom: 10px; }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px 14px; }
.field { display: flex; flex-direction: column; gap: 4px; font-size: 13.5px; min-width: 0; }
.field > span { font-weight: 500; }
.wide { grid-column: 1 / -1; }
.cred-row { gap: 8px; }
.cred { flex: 1; min-width: 0; }
.new-cred { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; margin-top: 6px; }
.new-cred input { flex: 1; min-width: 160px; }
.sched { gap: 6px; flex-wrap: wrap; }
.day { padding: 3px 8px; font-size: 12.5px; }
.day.on { border-color: var(--color-accent); background: var(--color-accent-soft); }
.time { width: 110px; }
.adv-toggle { justify-self: start; display: inline-flex; align-items: center; gap: 4px; }
.test { margin-top: 12px; padding: 8px 10px; border-radius: var(--radius-sm); font-size: 13px; line-height: 1.7; border: 1px solid var(--color-border); }
.test.ok { border-color: var(--color-ok); }
.test.bad { border-color: var(--color-error); }
.samples { margin: 4px 0; padding-left: 18px; }
.error-text { color: var(--color-error); width: 100%; }
.check input { width: auto; }
@media (max-width: 640px) { .grid { grid-template-columns: 1fr; } }
</style>
