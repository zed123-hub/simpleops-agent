<!--
  设定 › 模型 › 配置图片理解模型（弹窗，可选功能，docs/design/18）。
  图片理解模型读知识库里的图片：单独的图片、Word / PPT / Excel / PDF 里的图片和扫描页。
  弹窗上写明“图片会发送给 X”；“测试”发一张带随机数字的图片，模型认出数字才算能用；“保存”也会先测一次。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { saveKBVision, testKBVision } from '../../api/endpoints'
import type { KBSettings, KBVisionPreset } from '../../api/types'
import { t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Modal from '../../shared/ui/Modal.vue'
import PresetChips from './PresetChips.vue'
import { kbModelFormHelp } from './help'

const props = defineProps<{ settings: KBSettings }>()
const emit = defineEmits<{ close: []; saved: [message: string] }>()

const saved = props.settings.vision
const presets = props.settings.vision_providers
const first = presets[0]
const form = ref(
  saved.enabled
    ? { provider: saved.provider, base_url: saved.base_url, model: saved.model, api_key: '' }
    : { provider: first?.id ?? 'custom', base_url: first?.base_url ?? '', model: first?.model ?? '', api_key: '' },
)
const busy = ref<'' | 'test' | 'save'>('')
const message = ref<{ ok: boolean; text: string } | null>(null)

const preset = computed(() => presets.find((p) => p.id === form.value.provider))

function pick(p: KBVisionPreset) {
  form.value = { provider: p.id, base_url: p.base_url, model: p.model, api_key: '' }
  message.value = null
}

/** 图片会发送给谁：选了厂商就是厂商名，自定义时是接口地址的域名 */
const vendor = computed(() => {
  if (preset.value?.local) return t('本地的 {name}', { name: preset.value.name })
  if (preset.value && preset.value.id !== 'custom') return preset.value.name
  try {
    return new URL(form.value.base_url).host || t('这个接口')
  } catch {
    return t('这个接口')
  }
})
const local = computed(() => /^(https?:\/\/)?(127\.0\.0\.1|localhost|\[::1\])(:|\/|$)/.test(form.value.base_url.trim()))

const keyPlaceholder = computed(() =>
  saved.has_key && saved.base_url === form.value.base_url ? t('已保存，留空沿用') : preset.value?.need_key === false ? t('本机模型一般不用填') : t('粘贴 API Key'),
)
const ready = computed(() => form.value.base_url.trim() !== '' && form.value.model.trim() !== '')

async function test() {
  busy.value = 'test'
  message.value = null
  try {
    const r = await testKBVision(form.value)
    message.value = { ok: true, text: t('可以用：测试图片里的数字 {code} 认对了（{seconds} 秒，{tokens} token）', { code: r.code, seconds: (r.latency_ms / 1000).toFixed(1), tokens: r.tokens }) }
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
    const v = await saveKBVision(form.value)
    emit('saved', t('已保存图片理解模型，之后上传的图片会发送给 {vendor} 识别', { vendor: v.vendor }))
  } catch (e) {
    message.value = { ok: false, text: (e as Error).message }
  } finally {
    busy.value = ''
  }
}
</script>

<template>
  <Modal :title="saved.enabled ? t('编辑图片理解模型') : t('配置图片理解模型')" width="620px" @close="emit('close')">
    <div class="field">
      <span>{{ t('厂商') }} <HelpTip :text="kbModelFormHelp.visionProvider" /></span>
      <PresetChips :presets="presets" :selected="form.provider" @pick="pick" />
      <p v-if="preset?.note" class="muted small note">{{ preset.note }}</p>
    </div>

    <label class="field">
      <span>{{ t('接口地址') }} <HelpTip :text="kbModelFormHelp.visionURL" /></span>
      <input v-model="form.base_url" placeholder="https://…/v1" />
    </label>
    <label class="field">
      <span>{{ t('模型') }} <HelpTip :text="kbModelFormHelp.visionModel" /></span>
      <input v-model="form.model" :placeholder="t('支持看图的模型，例如 qwen3-vl-plus')" />
    </label>
    <label class="field">
      <span>API Key <HelpTip :text="kbModelFormHelp.apiKey" /></span>
      <input v-model="form.api_key" type="password" autocomplete="off" :placeholder="keyPlaceholder" />
    </label>

    <p class="banner send-to">
      <template v-if="local">{{ t('图片在这台服务器上识别，不会发给外部厂商。') }}</template>
      <template v-else>{{ t('知识库里的图片会发送给') }} <b>{{ vendor }}</b> {{ t('识别。') }}</template>
    </p>
    <p v-if="message" class="banner" :class="{ error: !message.ok }">{{ message.text }}</p>

    <template #footer>
      <span class="muted small foot-help">{{ t('测试') }} <HelpTip :text="kbModelFormHelp.visionTest" /></span>
      <button :disabled="busy !== '' || !ready" @click="test">{{ busy === 'test' ? t('测试中…') : t('用测试图片试一下') }}</button>
      <button class="primary" :disabled="busy !== '' || !ready" @click="save">{{ busy === 'save' ? t('测试并保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 12px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
.note { margin: 5px 0 0; }
.banner { margin-top: 14px; }
.send-to { font-size: 13px; }
.foot-help { margin-right: auto; display: inline-flex; align-items: center; gap: 4px; }
</style>
