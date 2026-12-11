<!--
  设定 › 联网资料（管理员可见；后端 internal/vendordocs，说明 docs/design/28-联网查官方资料.md）：
    中间件升级时内部资料可能过时，打开后 Agent 可以按环境里实际跑的版本，去软件的官方来源读发布说明和已知漏洞。
  - 总开关默认关；无人值守（任务、故障自动调查）另有一个开关，也默认关；
  - 来源目录：每种软件写死官方地址（GitHub Releases、变更记录、发布说明页、OSV.dev 漏洞库），可以停用，也可以自己加；
    出站白名单就是启用的来源会连的主机，发出去的只有软件名和版本号；
  - GitHub 只读令牌（可选，从凭据里选）和出站代理（可选）；
  - 试查：保存前先试一下某个来源能不能取到（总开关关着也能试）。
-->
<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { getVendorDocs, listCredentials, saveVendorDocs, testVendorDocs } from '../../api/endpoints'
import type { Credential, VendorDocsSettings, VendorDocsSettingsValues, VendorKind, VendorResult, VendorSource } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'

const settings = ref<VendorDocsSettings | null>(null)
const form = ref<VendorDocsSettingsValues>({ enabled: false, unattended: false, disabled: [], custom: [], github_token_ref: '', proxy_url: '' })
const error = ref('')
const busy = ref(false)
const credentials = ref<Credential[]>([])

function valuesOf(s: VendorDocsSettings): VendorDocsSettingsValues {
  return {
    enabled: s.enabled,
    unattended: s.unattended,
    disabled: [...(s.disabled ?? [])],
    custom: (s.custom ?? []).map((c) => ({ ...c })),
    github_token_ref: s.github_token_ref ?? '',
    proxy_url: s.proxy_url ?? '',
  }
}

async function load() {
  error.value = ''
  try {
    settings.value = await getVendorDocs()
    form.value = valuesOf(settings.value)
  } catch (e) {
    error.value = (e as Error).message
  }
  try {
    credentials.value = (await listCredentials()).credentials
  } catch {
    credentials.value = []
  }
}
onMounted(() => {
  if (isAdmin.value) load()
})

const changed = computed(() => !!settings.value && JSON.stringify(valuesOf(settings.value)) !== JSON.stringify(form.value))

async function save() {
  busy.value = true
  error.value = ''
  try {
    settings.value = await saveVendorDocs(form.value)
    form.value = valuesOf(settings.value)
    toast(t('已保存，立即生效'))
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

const credentialOptions = computed(() => {
  const list = credentials.value.map((c) => ({ value: c.ref, label: c.name }))
  const cur = form.value.github_token_ref
  if (cur && !list.some((o) => o.value === cur)) list.unshift({ value: cur, label: t('当前：{ref}', { ref: cur }) })
  return list
})

// —— 来源目录 ——
/** 页面上列出的来源：内置的按保存的启用情况，自己加的按表单（还没保存的也显示） */
const rows = computed(() => {
  const builtin = (settings.value?.sources ?? []).filter((s) => !s.custom && !form.value.custom.some((c) => c.id === s.id))
  const custom = form.value.custom.map((c) => {
    const saved = settings.value?.sources.find((s) => s.custom && s.id === c.id)
    return { ...c, custom: true, hosts: saved?.hosts ?? [], kinds: saved?.kinds ?? kindsOf(c), enabled: true }
  })
  return [...builtin, ...custom].map((s) => ({ ...s, enabled: !form.value.disabled.includes(s.id) }))
})
function kindsOf(s: VendorSource): VendorKind[] {
  const out: VendorKind[] = []
  if (s.github || s.changelog || s.notes_page) out.push('releases')
  if (s.github || (s.changelog && !s.changelog.includes('{minor}'))) out.push('versions')
  if (s.osv?.length) out.push('security')
  return out
}
const kindText: Record<VendorKind, string> = { releases: t('发布说明'), versions: t('版本列表'), security: t('漏洞') }
function toggleSource(id: string, on: boolean) {
  const set = new Set(form.value.disabled)
  if (on) set.delete(id)
  else set.add(id)
  form.value.disabled = [...set]
}

/** 加 / 改自己的来源 */
const editor = reactive<{ open: boolean; index: number; src: VendorSource }>({ open: false, index: -1, src: blankSource() })
function blankSource(): VendorSource {
  return { id: '', name: '', github: '', tag_format: '', changelog: '', heading: '', notes_page: '', security_page: '' }
}
function openEditor(index = -1) {
  editor.index = index
  editor.src = index >= 0 ? { ...blankSource(), ...form.value.custom[index] } : blankSource()
  editor.open = true
}
function applyEditor() {
  const src: VendorSource = { id: editor.src.id.trim().toLowerCase(), name: editor.src.name.trim() }
  for (const key of ['github', 'tag_format', 'changelog', 'heading', 'notes_page', 'security_page'] as const) {
    const v = (editor.src[key] ?? '').trim()
    if (v) src[key] = v
  }
  if (editor.index >= 0) form.value.custom.splice(editor.index, 1, src)
  else form.value.custom.push(src)
  editor.open = false
}
function removeCustom(id: string) {
  form.value.custom = form.value.custom.filter((c) => c.id !== id)
  form.value.disabled = form.value.disabled.filter((d) => d !== id)
}
const editorValid = computed(
  () => /^[a-z0-9][a-z0-9_.-]{0,39}$/.test(editor.src.id.trim().toLowerCase()) && !!editor.src.name.trim() &&
    !!(editor.src.github?.trim() || editor.src.changelog?.trim() || editor.src.notes_page?.trim()),
)

// —— 试查 ——
const trial = reactive({ product: '', kind: 'releases' as VendorKind, from_version: '', to_version: '', keyword: '' })
const trialBusy = ref(false)
const trialError = ref('')
const trialResult = ref<VendorResult | null>(null)
async function runTrial() {
  trialBusy.value = true
  trialError.value = ''
  trialResult.value = null
  try {
    const res = await testVendorDocs({ ...trial })
    if (res.ok && res.result) trialResult.value = res.result
    else trialError.value = res.error || t('没有取到')
  } catch (e) {
    trialError.value = (e as Error).message
  } finally {
    trialBusy.value = false
  }
}
const time = (iso?: string) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')
const firstLines = (s?: string) => (s ?? '').split('\n').slice(0, 6).join('\n')
</script>

<template>
  <div class="vendor-section">
    <h3>{{ t('联网资料') }}</h3>
    <p v-if="!isAdmin" class="muted">{{ t('只有管理员能查看和修改。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>

    <template v-if="settings">
      <p class="muted intro">
        {{ t('中间件升级时内部资料可能过时。打开后，Agent 会先查清环境里实际跑的版本，再去软件的官方来源读这个版本到目标版本之间的发布说明和已知漏洞。只按下面目录里写死的官方地址读，不搜索；发出去的只有软件名和版本号，不带问题原文、主机名、IP。') }}
      </p>

      <div class="card switches">
        <label class="check">
          <input v-model="form.enabled" type="checkbox" />
          <span>{{ t('打开联网查官方资料') }}</span>
          <span class="muted small">{{ t('默认关。打开后有人看着的对话里可以用') }}</span>
        </label>
        <label class="check" :class="{ dim: !form.enabled }">
          <input v-model="form.unattended" type="checkbox" :disabled="!form.enabled" />
          <span>{{ t('无人值守的任务和故障自动调查也能用') }}</span>
          <span class="muted small">{{ t('默认关：没有人看着时不出站') }}</span>
        </label>
        <div class="grid">
          <label class="field">
            <span>{{ t('GitHub 只读令牌（可选）') }}<HelpTip :text="t('不带令牌时 GitHub 接口每小时只能查 60 次（按服务器的出口 IP 算），带了是 5000 次。令牌只发给 GitHub 接口，不需要任何权限（公开仓库只读）。在资源管理的凭据里存好再选。')" /></span>
            <select v-model="form.github_token_ref">
              <option value="">{{ t('不用令牌') }}</option>
              <option v-for="o in credentialOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
            </select>
          </label>
          <label class="field">
            <span>{{ t('出站代理（可选）') }}<HelpTip :text="t('服务器要经代理才能上外网时填，例如 http://proxy.example.com:3128。不能带账号密码；要认证的代理请在服务的 HTTPS_PROXY 环境变量里配。不填时按 HTTPS_PROXY。')" /></span>
            <input v-model.trim="form.proxy_url" type="text" placeholder="http://proxy.example.com:3128" />
          </label>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <h4>{{ t('官方来源') }}</h4>
          <span class="muted small">{{ t('{n} 种软件，启用 {m} 种', { n: rows.length, m: rows.filter((r) => r.enabled).length }) }}</span>
          <span class="spacer"></span>
          <button class="plain small" @click="openEditor()"><Icon name="plus" :size="13" /> {{ t('添加来源') }}</button>
        </div>
        <table class="sources">
          <thead>
            <tr>
              <th>{{ t('软件') }}</th>
              <th>{{ t('能查') }}</th>
              <th>{{ t('连哪些主机') }}</th>
              <th>{{ t('启用') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in rows" :key="s.id" :class="{ off: !s.enabled }">
              <td>
                <strong>{{ s.name }}</strong> <code class="muted">{{ s.id }}</code>
                <span v-if="s.custom" class="badge">{{ t('自己加的') }}</span>
                <span v-if="s.custom" class="row-actions">
                  <button class="plain small" @click="openEditor(form.custom.findIndex((c) => c.id === s.id))">{{ t('编辑') }}</button>
                  <button class="plain small" @click="removeCustom(s.id)">{{ t('删除') }}</button>
                </span>
              </td>
              <td><span v-for="k in s.kinds" :key="k" class="chip">{{ kindText[k] }}</span></td>
              <td class="hosts muted small">{{ s.hosts.join(t('、')) || t('保存后显示') }}</td>
              <td><input type="checkbox" :checked="s.enabled" @change="toggleSource(s.id, ($event.target as HTMLInputElement).checked)" /></td>
            </tr>
          </tbody>
        </table>

        <div v-if="editor.open" class="editor">
          <div class="grid">
            <label class="field"><span>{{ t('编号') }}</span><input v-model="editor.src.id" type="text" placeholder="tomcat" /></label>
            <label class="field"><span>{{ t('名称') }}</span><input v-model="editor.src.name" type="text" placeholder="Apache Tomcat" /></label>
            <label class="field"><span>{{ t('GitHub 仓库') }}</span><input v-model="editor.src.github" type="text" placeholder="owner/repo" /></label>
            <label class="field"><span>{{ t('标签格式') }}</span><input v-model="editor.src.tag_format" type="text" placeholder="v{version}" /></label>
            <label class="field wide"><span>{{ t('变更记录文件地址') }}</span><input v-model="editor.src.changelog" type="text" placeholder="https://example.com/CHANGELOG.md" /></label>
            <label class="field wide"><span>{{ t('版本标题格式（正则，可选）') }}<HelpTip :text="t('变更记录里每个版本标题行的正则，用 (?P<v>…) 标出版本号。不填按 Markdown 标题认（## 1.2.3）。')" /></span><input v-model="editor.src.heading" type="text" placeholder="^## \[?(?P<v>\d+\.\d+\S*)" /></label>
            <label class="field wide"><span>{{ t('一个版本一页的发布说明地址') }}</span><input v-model="editor.src.notes_page" type="text" placeholder="https://example.com/release-notes/{version}.html" /></label>
            <label class="field wide"><span>{{ t('官方安全公告页') }}</span><input v-model="editor.src.security_page" type="text" placeholder="https://example.com/security" /></label>
          </div>
          <p class="muted small">{{ t('地址只能是 https，可以用 {version}、{major}、{minor}、{patch} 代替版本号；三种发布说明来源至少填一种。漏洞库（OSV.dev）的包名目前只有内置来源有。') }}</p>
          <div class="foot">
            <span class="spacer"></span>
            <button class="plain small" @click="editor.open = false">{{ t('取消') }}</button>
            <button class="small" :disabled="!editorValid" @click="applyEditor">{{ editor.index >= 0 ? t('改好了') : t('加入列表') }}</button>
          </div>
        </div>

        <p class="muted small allow">
          {{ t('出站白名单（保存后的启用来源）：') }}<code v-for="h in settings.allowlist" :key="h">{{ h }}</code>
        </p>
      </div>

      <div class="foot">
        <span v-if="settings.updated_by" class="muted small">{{ t('上次修改：{updated_by}，{v}', { updated_by: settings.updated_by, v: time(settings.updated_at) }) }}</span>
        <span class="spacer"></span>
        <button v-if="changed" @click="form = valuesOf(settings)">{{ t('还原') }}</button>
        <button class="primary" :disabled="busy || !changed" @click="save">{{ busy ? t('保存中…') : t('保存') }}</button>
      </div>

      <div class="card trial">
        <h4>{{ t('试查') }}</h4>
        <p class="muted small">{{ t('按保存后的来源查一次，看能不能取到（总开关关着也能试）。会真的连官方网站。') }}</p>
        <div class="trial-row">
          <select v-model="trial.product">
            <option value="" disabled>{{ t('选软件') }}</option>
            <option v-for="s in settings.sources.filter((x) => x.enabled)" :key="s.id" :value="s.id">{{ s.name }}</option>
          </select>
          <select v-model="trial.kind">
            <option value="releases">{{ t('发布说明') }}</option>
            <option value="versions">{{ t('版本列表') }}</option>
            <option value="security">{{ t('漏洞') }}</option>
          </select>
          <input v-model.trim="trial.from_version" type="text" :placeholder="t('当前版本，例如 1.24.0')" />
          <input v-if="trial.kind === 'releases'" v-model.trim="trial.to_version" type="text" :placeholder="t('目标版本（不填是最新）')" />
          <input v-if="trial.kind === 'releases'" v-model.trim="trial.keyword" type="text" :placeholder="t('关键字（可选，只在本地筛）')" />
          <button :disabled="trialBusy || !trial.product" @click="runTrial">{{ trialBusy ? t('查询中…') : t('试查') }}</button>
        </div>
        <p v-if="trialError" class="banner error">{{ trialError }}</p>
        <div v-if="trialResult" class="result">
          <p>
            <strong>{{ trialResult.product_name }}</strong> · {{ trialResult.source_type }}
            <template v-if="trialResult.latest"> · {{ t('最新正式版 {v}', { v: trialResult.latest }) }}</template>
            <a v-if="trialResult.link" :href="trialResult.link" target="_blank" rel="noopener noreferrer" class="small">{{ t('打开官方原文') }}</a>
          </p>
          <div v-for="r in trialResult.releases ?? []" :key="r.version" class="rel">
            <div><strong>{{ r.version }}</strong> <span class="muted small">{{ r.date }}</span></div>
            <pre v-if="r.notes">{{ firstLines(r.notes) }}</pre>
          </div>
          <ul v-if="trialResult.kind === 'security'" class="vulns">
            <li v-for="v in trialResult.vulns ?? []" :key="v.id">
              <a :href="v.url" target="_blank" rel="noopener noreferrer">{{ v.id }}</a>
              <span v-if="v.aliases?.length" class="muted"> {{ v.aliases.join(t('、')) }}</span>
              <span v-if="v.severity" class="chip">{{ v.severity }}</span>
              {{ v.summary }}
              <span v-if="v.fixed?.length" class="muted small">{{ t('修复版本 {v}', { v: v.fixed.join(t('、')) }) }}</span>
            </li>
            <li v-if="!(trialResult.vulns ?? []).length" class="muted">{{ t('漏洞库里没有查到影响这个版本的记录') }}</li>
          </ul>
          <p v-for="n in trialResult.notes ?? []" :key="n" class="muted small">{{ n }}</p>
          <p class="muted small">
            {{ t('读过的地址：') }}
            <span v-for="f in trialResult.fetched" :key="f.url" class="fetched">{{ f.url }}{{ f.cached ? t('（缓存）') : '' }}</span>
          </p>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.vendor-section { display: flex; flex-direction: column; gap: 12px; }
.vendor-section h3 { margin: 0; }
.intro { margin: 0; line-height: 1.6; }
.card { border: 1px solid var(--color-border); border-radius: 10px; padding: 12px 14px; display: flex; flex-direction: column; gap: 10px; background: var(--color-surface); }
.card h4 { margin: 0; font-size: 14px; }
.card-head { display: flex; align-items: center; gap: 8px; }
.check { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.check.dim { opacity: 0.6; }
.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 10px; }
.field { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.field.wide { grid-column: 1 / -1; }
.spacer { flex: 1; }
.foot { display: flex; align-items: center; gap: 8px; }
table.sources { width: 100%; border-collapse: collapse; font-size: 13px; }
table.sources th { text-align: left; font-weight: 500; color: var(--color-text-muted); padding: 4px 6px; border-bottom: 1px solid var(--color-border); }
table.sources td { padding: 6px; border-bottom: 1px solid var(--color-border); vertical-align: top; }
table.sources tr.off td { opacity: 0.55; }
table.sources td.hosts { word-break: break-all; }
.chip { display: inline-block; font-size: 11.5px; padding: 0 6px; margin: 0 4px 2px 0; border-radius: 8px; background: var(--color-bg-subtle, rgba(127, 127, 127, 0.12)); }
.badge { font-size: 11px; padding: 0 6px; border-radius: 8px; border: 1px solid var(--color-border); margin-left: 4px; }
.row-actions { margin-left: 6px; }
.editor { border-top: 1px dashed var(--color-border); padding-top: 10px; display: flex; flex-direction: column; gap: 8px; }
.allow { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 6px; }
.trial-row { display: flex; flex-wrap: wrap; gap: 6px; }
.trial-row input { flex: 1; min-width: 140px; }
.result { display: flex; flex-direction: column; gap: 6px; }
.result a { margin-left: 8px; }
.rel pre { margin: 4px 0 0; white-space: pre-wrap; font-size: 12px; max-height: 140px; overflow: auto; }
.vulns { margin: 0; padding-left: 18px; display: flex; flex-direction: column; gap: 4px; }
.fetched { display: block; word-break: break-all; }
</style>
