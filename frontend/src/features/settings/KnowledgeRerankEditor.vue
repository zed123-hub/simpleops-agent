<!--
  设定 › 知识库 › 配置重排模型（弹窗，可选功能）。
  重排：对关键词和向量找出的候选段落，再按和问题的相关度排一次序。效果通常更好，但每次检索多一次模型调用。
  接口格式是常见的 {model, query, documents, top_n}；“保存”会先真实调用一次，通过才保存。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { saveKBRerank, testKBRerank } from '../../api/endpoints'
import type { KBRerankPreset, KBSettings } from '../../api/types'
import { t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Modal from '../../shared/ui/Modal.vue'
import PresetChips from './PresetChips.vue'
import { kbModelFormHelp } from './help'

const props = defineProps<{ settings: KBSettings }>()
const emit = defineEmits<{ close: []; saved: [message: string] }>()

const saved = props.settings.rerank
const form = ref({
  provider: props.settings.rerank_providers.find((p) => p.url === saved.url)?.id ?? (saved.url ? 'custom' : ''),
  url: saved.url,
  model: saved.model,
  api_key: '',
})
const busy = ref<'' | 'test' | 'save'>('')
const message = ref<{ ok: boolean; text: string } | null>(null)

function pick(p: KBRerankPreset) {
  form.value = { provider: p.id, url: p.url, model: p.model, api_key: '' }
  message.value = null
}

const rerankPreset = computed(() => props.settings.rerank_providers.find((p) => p.id === form.value.provider) ?? null)
const keyPlaceholder = computed(() =>
  saved.has_key && saved.url === form.value.url ? t('已保存，留空沿用') : rerankPreset.value?.local ? t('本机模型一般不用填') : t('粘贴 API Key'),
)
const ready = computed(() => form.value.url.trim() !== '' && form.value.model.trim() !== '')

async function test() {
  busy.value = 'test'
  message.value = null
  try {
    await testKBRerank(form.value)
    message.value = { ok: true, text: t('重排模型可以用') }
  } catch (e) {
    message.value = { ok: false, text: (e as Error).message }
  } finally {
    busy.value = ''
  }
}

async function save() {
  busy.value = 'save'
  message.value = null
  try {
    await saveKBRerank(form.value)
    emit('saved', t('已保存重排模型'))
  } catch (e) {
    message.value = { ok: false, text: (e as Error).message }
  } finally {
    busy.value = ''
  }
}
</script>

<template>
  <Modal :title="saved.url ? t('编辑重排模型') : t('配置重排模型')" width="600px" @close="emit('close')">
    <div class="field">
      <span>{{ t('厂商') }} <HelpTip :text="kbModelFormHelp.rerankProvider" /></span>
      <PresetChips :presets="settings.rerank_providers" :selected="form.provider" @pick="pick" />
      <p v-if="rerankPreset?.note" class="muted small note">{{ rerankPreset.note }}</p>
    </div>

    <label class="field"><span>{{ t('接口地址') }} <HelpTip :text="kbModelFormHelp.rerankURL" /></span><input v-model="form.url" placeholder="https://…/rerank" /></label>
    <label class="field"><span>{{ t('模型') }}</span><input v-model="form.model" :placeholder="t('例如 rerank')" /></label>
    <label class="field">
      <span>API Key <HelpTip :text="kbModelFormHelp.apiKey" /></span>
      <input v-model="form.api_key" type="password" autocomplete="off" :placeholder="keyPlaceholder" />
    </label>

    <p v-if="message" class="banner" :class="{ error: !message.ok }">{{ message.text }}</p>

    <template #footer>
      <button :disabled="busy !== '' || !form.url.trim()" @click="test">{{ busy === 'test' ? t('测试中…') : t('测试连接') }}</button>
      <button class="primary" :disabled="busy !== '' || !ready" @click="save">{{ busy === 'save' ? t('测试并保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 12px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.note { margin: 5px 0 0; }
.banner { margin-top: 14px; }
</style>
