<!--
  新增 / 编辑一个模型（弹窗）。
    - 版本可以从推荐列表里选，也可以点“获取模型列表”从厂商实时拉取，或者直接手动填写；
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
import type { ModelProfile, ModelRequest, ModelTestResult, Provider } from '../../api/types'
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
const remoteModels = ref<string[]>([])
const showAdvanced = ref(false)
const busy = ref<'' | 'test' | 'save' | 'list'>('')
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
const modelOptions = computed(() => {
  const ids = new Set((provider.value?.models ?? []).map((m) => m.id))
  return [
    ...(provider.value?.models ?? []).map((m) => ({ id: m.id, label: t('{label}（{id}）', { label: m.label, id: m.id }) + (m.note ? ' — ' + m.note : '') })),
    ...remoteModels.value.filter((id) => !ids.has(id)).map((id) => ({ id, label: id })),
  ]
})

onMounted(async () => {
  try {
    providers.value = (await listProviders()).providers
    // 新增时默认选第一个厂商，并填上它的默认设置。
    if (!providerId.value && providers.value.length) applyProvider(providers.value[0].id)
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
  remoteModels.value = []
  result.value = null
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

async function run(kind: 'test' | 'save' | 'list') {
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
    } else if (kind === 'list') {
      remoteModels.value = (await listRemoteModels(req)).models
      if (!remoteModels.value.length) error.value = t('厂商没有返回任何模型')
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
          <button :disabled="busy !== ''" :title="t('用下面的地址和 key 从厂商获取可用模型')" @click="run('list')">
            <Icon name="refresh" :size="14" /> {{ busy === 'list' ? t('获取中…') : t('获取模型列表') }}
          </button>
        </div>
      </label>
      <div v-if="provider?.models.length" class="presets">
        <button v-for="m in provider.models" :key="m.id" class="chip small" :class="{ active: model === m.id }" :title="m.note" @click="model = m.id">
          {{ m.label }}
        </button>
      </div>

      <label class="field">
        <span class="key-label">
          API Key <HelpTip :text="modelFormHelp.apiKey" />
          <a v-if="provider?.key_url" :href="provider.key_url" target="_blank" rel="noopener">{{ t('去申请 key') }} <Icon name="external" :size="12" class="inline" /></a>
        </span>
        <input
          v-model="apiKey"
          type="password"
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
          <input v-model="baseURL" :placeholder="provider?.base_url || 'https://…/v1'" />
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
