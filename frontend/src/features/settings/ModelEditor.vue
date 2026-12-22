<!--
  新增 / 编辑一个模型（弹窗）。
    - 版本以厂商那边为准：选好厂商、填好 key 时自动取模型列表（先问厂商，取不到读公开模型目录 models.dev），
      列出能对话的模型、新的在前，点一下填入；两边都取不到时才列内置的几个常用版本；也可以直接手填；
    - “测试连接”真实调用一次模型；“保存”会先测试，通过后才保存，立即生效（不用重启）；
    - 本地开源模型（Ollama、vLLM 等）单独一组：key 可以不填；测试时后端会查服务的上下文长度和模型能力，
      太小不让保存，查到的长度填进“高级 › 上下文长度”一起保存（查不到时可以手填）；
    - API Key 只进不出：后端加密保存，任何接口都不会返回它。留空表示沿用“接口地址相同”的已保存 key
      （编辑时沿用它自己的，新增时沿用同一地址的其它模型的）；换了接口地址必须重新填写，
      防止有人把已保存的 key 发到别的服务器。
  inline（首次使用引导第 1 步）：不弹窗、直接嵌在页面里；“测试并保存”先测试，把模型的回复显示出来，通过了再保存，默认设为默认模型。
-->
<script setup lang="ts">
import type { ModelRuntimeInfo } from '../../api/types'
import { computed, onMounted, ref, watch } from 'vue'
import { createModelProfile, listProviders, listRemoteModels, testModelSettings, updateModelProfile } from '../../api/endpoints'
import type { ModelList, ModelProfile, ModelRequest, ModelTestResult, Provider } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import InlineFrame from '../../shared/ui/InlineFrame.vue'
import Modal from '../../shared/ui/Modal.vue'
import { modelFormHelp } from './help'

/** profile 为空表示新增；others 是已有的模型，用来判断 key 能不能沿用 */
const props = defineProps<{ profile: ModelProfile | null; others: ModelProfile[]; inline?: boolean }>()
const emit = defineEmits<{ saved: [profile: ModelProfile, reply: string]; close: [] }>()

const providers = ref<Provider[]>([])
const name = ref(props.profile?.name ?? '')
const providerId = ref(props.profile?.provider ?? '')
const model = ref(props.profile?.model ?? '')
const baseURL = ref(props.profile?.base_url ?? '')
const apiKey = ref('')
const extraText = ref(props.profile?.extra_fields ? JSON.stringify(props.profile.extra_fields, null, 2) : '')
/** 用哪种接口：'' = Chat Completions（默认），'responses' = OpenAI Responses 接口。一般由测试时自动判断 */
const api = ref(props.profile?.api ?? '')
const makeDefault = ref(!!props.inline)
/** 上下文长度（token）：本地模型测试时自动填；空表示不知道 */
const contextWindow = ref<number | ''>(props.profile?.context_window || '')
/** 取到的模型列表；null 表示还没取到（没取过、正在取或取失败），这时列内置的常用版本 */
const modelList = ref<ModelList | null>(null)
const listError = ref('')
const listing = ref(false)
/** 模型列表默认只列最新的几个，点“全部”展开 */
const showAllModels = ref(false)
const showAdvanced = ref(false)
const busy = ref<'' | 'test' | 'save'>('')
const result = ref<ModelTestResult | null>(null)
const error = ref('')

const provider = computed(() => providers.value.find((p) => p.id === providerId.value) ?? null)
const isDemo = computed(() => providerId.value === 'demo')
/** 下拉框分组：云端厂商、本地开源模型、其它（自定义接口、演示模型） */
const providerGroups = computed(() => [
  { label: t('云端厂商'), items: providers.value.filter((p) => !p.local && p.id !== 'custom' && p.id !== 'demo') },
  { label: t('本地开源模型（数据不出内网）'), items: providers.value.filter((p) => p.local) },
  { label: t('其它'), items: providers.value.filter((p) => p.id === 'custom' || p.id === 'demo') },
].filter((g) => g.items.length))
/** 上下文长度只对本地模型和自定义接口有意义（云端大模型都够长） */
const showContext = computed(() => !!provider.value?.local || providerId.value === 'custom')
/** 有接口地址相同、已经保存了 key 的模型时，可以不填 key 沿用它的 */
const reusableFrom = computed(() => {
  const url = normalize(baseURL.value || provider.value?.base_url || '')
  const candidates = props.profile ? [props.profile, ...props.others] : props.others
  return candidates.find((p) => p.api_key_set && normalize(p.base_url) === url) ?? null
})
const FEW_MODELS = 8
const listedModels = computed(() => {
  const all = modelList.value?.models ?? []
  return showAllModels.value ? all : all.slice(0, FEW_MODELS)
})
const moreModels = computed(() => Math.max(0, (modelList.value?.models.length ?? 0) - FEW_MODELS) + (modelList.value?.others?.length ?? 0))
/** 填的模型名不在厂商的列表里（大小写、横线写错最常见）。公开目录可能比厂商晚几天，不提醒 */
const notInVendorList = computed(() => {
  const list = modelList.value
  const id = model.value.trim()
  if (!list || list.source !== 'vendor' || !id) return false
  return !list.models.some((m) => m.id === id) && !(list.others ?? []).includes(id)
})
/** 填错的名字在列表里最像的那个（只差大小写、空格、横线），给出“是不是 xxx”一键改正 */
const suggestedID = computed(() => {
  if (!notInVendorList.value || !modelList.value) return ''
  const norm = (v: string) => v.toLowerCase().replace(/[\s_-]/g, '')
  const want = norm(model.value)
  return modelList.value.models.find((m) => norm(m.id) === want)?.id ?? ''
})
/** 输入框的下拉提示：取到的列表 + 内置常用版本 */
const modelOptions = computed(() => {
  const seen = new Set<string>()
  const out: { id: string; label: string }[] = []
  for (const m of modelList.value?.models ?? []) {
    seen.add(m.id)
    out.push({ id: m.id, label: m.name && m.name !== m.id ? m.name : '' })
  }
  for (const m of provider.value?.models ?? []) {
    if (!seen.has(m.id)) out.push({ id: m.id, label: m.label + (m.note ? ' — ' + m.note : '') })
    seen.add(m.id)
  }
  for (const id of modelList.value?.others ?? []) if (!seen.has(id)) out.push({ id, label: '' })
  return out
})

/** 上一次取列表用的厂商、地址和 key：没变就不重复取 */
let listedFor = ''
let listTimer: ReturnType<typeof setTimeout> | undefined

/** 取模型列表。force 为 false 时，厂商、地址、key 和上次一样就不再取（换厂商、填完 key 时自动调用） */
async function fetchModelList(force = false) {
  if (!providerId.value || isDemo.value) return
  const key = [providerId.value, baseURL.value.trim(), apiKey.value.trim(), props.profile?.id ?? 0].join('|')
  if (!force && key === listedFor) return
  listedFor = key
  listing.value = true
  listError.value = ''
  try {
    const list = await listRemoteModels({ ...buildRequest(), model: '' })
    if (key !== listedFor) return // 取的时候又换了厂商或 key，以最新的为准
    modelList.value = list.models.length || list.others?.length ? list : null
    showAllModels.value = false
    if (!modelList.value) listError.value = t('厂商没有返回任何模型')
  } catch (e) {
    if (key !== listedFor) return
    modelList.value = null
    listError.value = tb((e as Error).message)
  } finally {
    if (key === listedFor) listing.value = false
  }
}

/** 换厂商、改地址时稍等一下再取，连着改只取一次 */
function fetchModelListSoon() {
  clearTimeout(listTimer)
  listTimer = setTimeout(() => void fetchModelList(), 400)
}

onMounted(async () => {
  try {
    providers.value = (await listProviders()).providers
    // 新增时默认选第一个厂商，并填上它的默认设置。
    if (!providerId.value && providers.value.length) applyProvider(providers.value[0].id)
    else void fetchModelList() // 编辑已有的模型：用它保存的 key 取列表
  } catch (e) {
    error.value = (e as Error).message
  }
})

// 换厂商时：填上它的默认地址、第一个推荐版本和默认附加参数。
watch(providerId, (id, old) => {
  if (old) applyProvider(id)
})

function applyProvider(id: string) {
  const p = providers.value.find((x) => x.id === id)
  providerId.value = id
  baseURL.value = p?.base_url ?? ''
  model.value = p?.models[0]?.id ?? ''
  extraText.value = p?.extra_fields ? JSON.stringify(p.extra_fields, null, 2) : ''
  api.value = ''
  contextWindow.value = ''
  modelList.value = null
  listError.value = ''
  showAllModels.value = false
  result.value = null
  fetchModelListSoon()
}

function normalize(url: string) {
  return url.trim().replace(/\/+$/, '')
}

/** 组装请求；附加参数留空表示用厂商默认值，JSON 写错时抛出错误 */
function buildRequest(): ModelRequest {
  let extra: Record<string, unknown> | null = null
  if (extraText.value.trim()) {
    try {
      extra = JSON.parse(extraText.value)
    } catch {
      throw new Error(t('附加参数不是有效的 JSON'))
    }
  }
  return {
    profile_id: props.profile?.id,
    name: name.value,
    provider: providerId.value,
    base_url: baseURL.value,
    model: model.value,
    api_key: apiKey.value,
    extra_fields: extra,
    api: api.value,
    make_default: makeDefault.value,
    context_window: showContext.value ? Number(contextWindow.value) || 0 : 0,
  }
}

/** 本地服务报告的信息写成一句话 */
function runtimeText(info: ModelRuntimeInfo) {
  const parts: string[] = []
  if (info.context_length) {
    parts.push(t('上下文长度 {n} token', { n: info.context_length.toLocaleString() }))
    if (info.max_context_length && info.max_context_length > info.context_length) {
      parts.push(t('模型最多支持 {n}', { n: info.max_context_length.toLocaleString() }))
    }
  }
  if (info.capabilities?.length) parts.push(t('模型能力：{caps}', { caps: info.capabilities.join(', ') }))
  return parts.join(t('；'))
}

async function run(kind: 'test' | 'save') {
  error.value = ''
  result.value = null
  busy.value = kind
  try {
    const req = buildRequest()
    if (kind === 'test') {
      result.value = await testModelSettings(req)
      // 后端自动适配了这个模型的限制（例如关闭推理模式）：把新参数填回“附加参数”，保存时就会带上。
      if (result.value.ok && result.value.adjusted) {
        extraText.value = JSON.stringify(result.value.extra_fields ?? {}, null, 2)
        api.value = result.value.api === 'responses' ? 'responses' : ''
        showAdvanced.value = true
      }
      // 本地模型：查到的上下文长度填进“高级”，保存时一并提交。
      if (result.value.ok && result.value.context_window) contextWindow.value = result.value.context_window
    } else {
      // 嵌在引导里时先测试一次：把模型自己的回复给人看，测试没通过就不保存。
      let reply = ''
      if (props.inline) {
        const tested = await testModelSettings(req)
        result.value = tested
        if (!tested.ok) return
        reply = tested.reply ?? ''
        if (tested.adjusted) {
          extraText.value = JSON.stringify(tested.extra_fields ?? {}, null, 2)
          api.value = tested.api === 'responses' ? 'responses' : ''
        }
        if (tested.context_window) contextWindow.value = tested.context_window
      }
      const saved = props.profile ? await updateModelProfile(props.profile.id, buildRequest()) : await createModelProfile(buildRequest())
      apiKey.value = ''
      emit('saved', saved, reply)
    }
  } catch (e) {
    error.value = tb((e as Error).message)
  } finally {
    busy.value = ''
  }
}
</script>

<template>
  <component :is="inline ? InlineFrame : Modal" :title="profile ? t('编辑模型：{display_name}', { display_name: profile.display_name }) : t('添加模型')" width="600px" @close="emit('close')">
    <p v-if="profile?.error" class="banner error">{{ t('这个模型现在用不了：{error}。请重新填写 API Key 后保存。', { error: profile.error }) }}</p>

    <label class="field">
      <span>{{ t('名称') }} <HelpTip :text="modelFormHelp.name" /></span>
      <input v-model="name" maxlength="40" :placeholder="t('例如 DeepSeek 备用 key')" />
    </label>

    <label class="field">
      <span>{{ t('模型厂商') }} <HelpTip v-if="provider?.note" :text="provider.note" :label="t('{name}说明', { name: provider.name })" /></span>
      <select v-model="providerId">
        <optgroup v-for="g in providerGroups" :key="g.label" :label="g.label">
          <option v-for="p in g.items" :key="p.id" :value="p.id">{{ p.name }}</option>
        </optgroup>
      </select>
    </label>
    <p v-if="provider?.local && provider.note" class="muted small note local-note">{{ provider.note }}</p>

    <template v-if="!isDemo">
      <label class="field">
        <span>{{ t('模型版本') }} <HelpTip :text="modelFormHelp.model" /></span>
        <div class="row">
          <input v-model="model" list="model-options" :placeholder="t('选择或填写模型名，例如 deepseek-flash')" />
          <datalist id="model-options">
            <option v-for="m in modelOptions" :key="m.id" :value="m.id">{{ m.label }}</option>
          </datalist>
          <button :disabled="listing" :title="t('重新向厂商取一次模型列表')" @click="fetchModelList(true)">
            <Icon name="refresh" :size="14" /> {{ listing ? t('获取中…') : t('获取模型列表') }}
          </button>
        </div>
      </label>
      <p v-if="notInVendorList" class="small warn-line">
        <template v-if="suggestedID">
          {{ t('厂商的模型列表里没有“{id}”，模型名区分大小写。', { id: model.trim() }) }}
          <button class="plain small fix" @click="model = suggestedID">{{ t('改成 {id}', { id: suggestedID }) }}</button>
        </template>
        <template v-else>{{ t('厂商的模型列表里没有“{id}”，检查一下拼写（区分大小写）', { id: model.trim() }) }}</template>
      </p>
      <!-- 取到列表：以它为准；取不到才列内置的常用版本 -->
      <template v-if="modelList">
        <p class="muted small list-title">
          <template v-if="modelList.source === 'vendor'">{{ t('厂商现有的模型（新的在前），点一下填入：') }}</template>
          <template v-else>{{ t('没问到厂商：{reason}。先按公开模型目录 models.dev 列出，点一下填入：', { reason: tb(modelList.vendor_error ?? '') }) }}</template>
        </p>
        <div class="presets models">
          <button
            v-for="m in listedModels"
            :key="m.id"
            class="chip small"
            :class="{ active: model === m.id, dim: m.no_tools }"
            :title="[m.name && m.name !== m.id ? m.name : '', m.released ? t('发布于 {date}', { date: m.released }) : '', m.no_tools ? t('公开目录里标着不支持调用工具，Agent 用不了') : ''].filter(Boolean).join(' · ')"
            @click="model = m.id"
          >
            {{ m.id }}
          </button>
          <button v-if="moreModels && !showAllModels" class="plain small more" @click="showAllModels = true">{{ t('全部（还有 {n} 个）', { n: moreModels }) }}</button>
        </div>
        <template v-if="showAllModels && modelList.others?.length">
          <p class="muted small list-title">{{ t('不能用来对话的（向量、语音、画图等）：') }}</p>
          <div class="presets models">
            <button v-for="id in modelList.others" :key="id" class="chip small dim" :class="{ active: model === id }" @click="model = id">{{ id }}</button>
          </div>
        </template>
        <button v-if="showAllModels" class="plain small more" @click="showAllModels = false">{{ t('收起') }}</button>
      </template>
      <template v-else>
        <div v-if="provider?.models.length" class="presets">
          <button v-for="m in provider.models" :key="m.id" class="chip small" :class="{ active: model === m.id }" :title="m.note" @click="model = m.id">
            {{ m.label }}
          </button>
        </div>
        <p v-if="listing" class="muted small list-title">{{ t('正在取模型列表…') }}</p>
        <p v-else-if="listError" class="muted small list-title">{{ t('没取到模型列表：{error}。先列内置的常用版本，也可以直接填模型名。', { error: listError }) }}</p>
        <p v-else-if="provider?.needs_key && !apiKey.trim() && !reusableFrom" class="muted small list-title">{{ t('填好 API Key 后会自动取这家现有的模型') }}</p>
      </template>

      <label class="field">
        <span class="key-label">
          API Key <HelpTip :text="modelFormHelp.apiKey" />
          <a v-if="provider?.key_url" :href="provider.key_url" target="_blank" rel="noopener">{{ t('去申请 key') }} <Icon name="external" :size="12" class="inline" /></a>
        </span>
        <input
          v-model="apiKey"
          type="password"
          @change="fetchModelList()"
          autocomplete="off"
          :placeholder="
            reusableFrom
              ? reusableFrom.id === profile?.id
                ? t('留空表示沿用已保存的 key（这个模型自己的）')
                : t('留空表示沿用已保存的 key（来自“{name}”）', { name: reusableFrom.display_name })
              : provider?.needs_key
                ? t('粘贴 API Key')
                : provider?.local
                  ? t('可以不填（模型服务启动时设了 API Key 才需要）')
                  : t('本机服务可以不填')
          "
        />
      </label>

      <button class="plain small advanced" @click="showAdvanced = !showAdvanced">
        <Icon :name="showAdvanced ? 'chevron-down' : 'chevron-right'" :size="13" /> {{ t('高级：接口地址、附加参数') }}
      </button>
      <template v-if="showAdvanced">
        <label class="field">
          <span>{{ t('接口地址') }} <HelpTip :text="modelFormHelp.baseURL" /></span>
          <input v-model="baseURL" :placeholder="provider?.base_url || 'https://…/v1'" @change="fetchModelListSoon()" />
        </label>
        <label class="field">
          <span>{{ t('接口') }} <HelpTip :text="modelFormHelp.api" /></span>
          <select v-model="api">
            <option value="">{{ t('Chat Completions（各家通用，默认）') }}</option>
            <option value="responses">{{ t('Responses（只有 OpenAI 支持）') }}</option>
          </select>
        </label>
        <label v-if="showContext" class="field">
          <span>{{ t('上下文长度（token）') }} <HelpTip :text="modelFormHelp.contextWindow" /></span>
          <input v-model.number="contextWindow" type="number" min="0" step="1024" :placeholder="t('测试连接时自动查；查不到时填模型服务实际的长度')" />
        </label>
        <label class="field">
          <span>{{ t('附加参数（JSON）') }}<HelpTip :text="modelFormHelp.extra" /></span>
          <textarea v-model="extraText" class="code" rows="4" spellcheck="false" :placeholder="t('例如 {example}', { example: '{&quot;thinking&quot;: {&quot;type&quot;: &quot;disabled&quot;}}' })"></textarea>
        </label>
      </template>
    </template>

    <label v-if="!profile" class="check">
      <input v-model="makeDefault" type="checkbox" /> {{ t('设为默认模型（没选模型的会话和告警自动调查都用它）') }}
    </label>

    <div v-if="result" class="banner" :class="{ error: !result.ok }">
      <template v-if="result.ok">{{ t('连接成功（{latency_ms} ms），模型回复：{reply}', { latency_ms: result.latency_ms, reply: result.reply }) }}</template>
      <template v-else>{{ t('连接失败：{error}', { error: tb(result.error) }) }}</template>
      <p v-if="result.adjusted" class="small adjusted">{{ t('自动适配：{adjusted}（已填进“高级 › 附加参数”）', { adjusted: result.adjusted }) }}</p>
      <p v-if="result.runtime" class="small adjusted">{{ t('模型服务报告：{info}', { info: runtimeText(result.runtime) }) }}</p>
    </div>
    <div v-for="w in result?.warnings ?? []" :key="w" class="banner warn">{{ tb(w) }}</div>
    <div v-if="error" class="banner error">{{ error }}</div>

    <template #footer>
      <button :disabled="busy !== ''" @click="run('test')">{{ busy === 'test' ? t('测试中…') : t('测试连接') }}</button>
      <button class="primary" :disabled="busy !== '' || !providerId || (!isDemo && !model.trim())" @click="run('save')">
        {{ busy === 'save' ? t('测试并保存中…') : inline ? t('测试并保存') : t('保存') }}
      </button>
    </template>
  </component>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 12px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.field .row input { flex: 1; }
.note { margin: 5px 0 0; }
.note .inline, .key-label .inline { display: inline-block; vertical-align: -1px; }
.key-label a { margin-left: 8px; font-size: 12px; }
.presets { display: flex; gap: 6px; flex-wrap: wrap; margin-top: 8px; }
.presets.models { max-height: 156px; overflow-y: auto; align-items: center; }
.list-title { margin: 8px 0 0; }
.chip.dim { opacity: 0.6; }
.more { padding: 3px 6px; color: var(--color-accent); }
.warn-line { margin: 5px 0 0; color: var(--color-empty); }
.warn-line .fix { padding: 0 4px; color: var(--color-accent); }
.chip { padding: 3px 10px; border-radius: 999px; font-size: 12px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
.advanced { margin-top: 12px; padding: 3px 4px; margin-left: -4px; color: var(--color-text-muted); }
.check { display: flex; align-items: center; gap: 8px; margin-top: 14px; font-size: 13px; }
.check input { width: auto; }
.banner { margin-top: 14px; }
.adjusted { margin: 6px 0 0; }
.local-note { margin: 6px 0 0; line-height: 1.6; }
.banner.warn { color: var(--color-empty); }
</style>
