<!--
  设定 › 知识库 › 配置向量模型（弹窗）。
  - 上面选厂商预设，自动填好接口地址、模型、维度；也可以选“自定义”自己填；
  - “测试”真实调用一次接口，看返回几维、耗时多少；“保存”也会先测试，通过才保存；
  - 换了模型或维度会在后台把全部文档重新算一遍向量，算完自动切换，期间检索照常用旧的；
  - API Key 加密保存，页面不会再显示；接口地址不变时留空表示沿用已保存的。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { saveKBEmbedding, testKBEmbedding } from '../../api/endpoints'
import type { KBEmbeddingPreset, KBSettings } from '../../api/types'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Modal from '../../shared/ui/Modal.vue'
import PresetChips from './PresetChips.vue'
import { kbModelFormHelp } from './help'

const props = defineProps<{ settings: KBSettings }>()
const emit = defineEmits<{ close: []; saved: [message: string] }>()

/** 现在用的（或正在换成的）向量模型，编辑时以它为准 */
const current = computed(() => props.settings.building ?? props.settings.active)
const form = ref(initialForm())
const busy = ref<'' | 'test' | 'save'>('')
const message = ref<{ ok: boolean; text: string } | null>(null)
const preset = computed(() => props.settings.embedding_providers.find((p) => p.id === form.value.provider) ?? null)
// 自定义厂商没有预设地址，直接展开高级选项。
const showAdvanced = ref(form.value.provider === 'custom')

function initialForm() {
  const g = current.value
  if (g) return { provider: g.provider, base_url: g.base_url, model: g.model, dims: g.dims, batch_size: g.batch_size, api_key: '' }
  const p = props.settings.embedding_providers[0]
  return { provider: p?.id ?? '', base_url: p?.base_url ?? '', model: p?.model ?? '', dims: p?.dims ?? 0, batch_size: p?.batch_size ?? 0, api_key: '' }
}

function pick(p: KBEmbeddingPreset) {
  form.value = { provider: p.id, base_url: p.base_url, model: p.model, dims: p.dims, batch_size: p.batch_size, api_key: '' }
  if (p.id === 'custom') showAdvanced.value = true
  message.value = null
}

/** 和现在用的比，换了接口地址、模型或维度：保存后要重建全部向量 */
const willRebuild = computed(() => {
  const a = props.settings.active
  if (!a) return false
  const f = form.value
  return a.model !== f.model || a.base_url !== f.base_url || (f.dims > 0 && a.dims !== f.dims)
})

const keyPlaceholder = computed(() => {
  if (current.value?.has_key && current.value.base_url === form.value.base_url) return t('已保存，留空沿用')
  return preset.value?.need_key === false ? t('这个服务不需要 key') : t('粘贴 API Key')
})

async function test() {
  busy.value = 'test'
  message.value = null
  try {
    const r = await testKBEmbedding(form.value)
    message.value = { ok: true, text: t('可以用：返回 {dims} 维，耗时 {latency_ms} ms', { dims: r.dims, latency_ms: r.latency_ms }) }
  } catch (e) {
    message.value = { ok: false, text: (e as Error).message }
  } finally {
    busy.value = ''
  }
}

async function save() {
  if (willRebuild.value && !window.confirm(t('换了向量模型，后台要把全部文档重新算一遍向量（会产生模型调用费用），算完自动切换，期间检索照常用旧的。继续吗？'))) return
  busy.value = 'save'
  message.value = null
  try {
    const r = await saveKBEmbedding(form.value)
    emit('saved', r.rebuild ? t('已保存，正在后台计算全部文档的向量，卡片上可以看进度') : t('已保存向量模型'))
  } catch (e) {
    message.value = { ok: false, text: (e as Error).message }
  } finally {
    busy.value = ''
  }
}
</script>

<template>
  <Modal :title="current ? t('编辑向量模型') : t('配置向量模型')" width="600px" @close="emit('close')">
    <div class="field">
      <span>{{ t('厂商') }} <HelpTip :text="kbModelFormHelp.embeddingProvider" /></span>
      <PresetChips :presets="settings.embedding_providers" :selected="form.provider" @pick="pick" />
    </div>
    <p v-if="preset?.note" class="muted small note">{{ preset.note }}</p>

    <div class="grid">
      <label class="field"><span>{{ t('模型') }}</span><input v-model="form.model" :placeholder="t('例如 embedding-3')" /></label>
      <label class="field"><span>{{ t('维度') }} <HelpTip :text="kbModelFormHelp.dims" /></span><input v-model.number="form.dims" type="number" min="0" /></label>
    </div>

    <label class="field">
      <span>API Key <HelpTip :text="kbModelFormHelp.apiKey" /></span>
      <input v-model="form.api_key" type="password" autocomplete="off" :placeholder="keyPlaceholder" />
    </label>

    <button class="plain small advanced" @click="showAdvanced = !showAdvanced">
      <Icon :name="showAdvanced ? 'chevron-down' : 'chevron-right'" :size="13" /> {{ t('高级：接口地址、每批几段') }}
    </button>
    <div v-if="showAdvanced" class="grid">
      <label class="field"><span>{{ t('接口地址') }} <HelpTip :text="kbModelFormHelp.embeddingURL" /></span><input v-model="form.base_url" placeholder="https://…/v1" /></label>
      <label class="field"><span>{{ t('每批几段') }} <HelpTip :text="kbModelFormHelp.batch" /></span><input v-model.number="form.batch_size" type="number" min="0" /></label>
    </div>

    <p v-if="willRebuild" class="banner warn">{{ t('保存后会在后台把全部文档重新算一遍向量，算完自动切换，期间检索照常用旧的。') }}</p>
    <p v-if="message" class="banner" :class="{ error: !message.ok }">{{ message.text }}</p>

    <template #footer>
      <button :disabled="busy !== '' || !form.model.trim()" @click="test">{{ busy === 'test' ? t('测试中…') : t('测试连接') }}</button>
      <button class="primary" :disabled="busy !== '' || !form.model.trim()" @click="save">{{ busy === 'save' ? t('测试并保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 12px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.note { margin: 5px 0 0; }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.advanced { margin-top: 12px; padding: 3px 4px; margin-left: -4px; color: var(--color-text-muted); }
.banner { margin-top: 14px; }
@media (max-width: 640px) { .grid { grid-template-columns: 1fr; } }
</style>
