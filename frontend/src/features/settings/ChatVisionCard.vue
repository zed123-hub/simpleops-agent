<!--
  设定 › 模型 › 聊天图片理解模型（可选）。
  对话里粘贴、上传的图片在点发送时交给它识别成文字，再交给对话模型（对话模型本身不用支持看图）。
  没配置时对话里不能发图片。知识库里的图片由知识库平台自己配的图片理解模型识别，两边各配各的。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { getChatVision, saveChatVision } from '../../api/endpoints'
import type { ChatVisionView } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { settingsHelp } from './help'
import KnowledgeVisionEditor from './KnowledgeVisionEditor.vue'

const view = ref<ChatVisionView | null>(null)
const error = ref('')
const editing = ref(false)
const busy = ref(false)

async function load() {
  try {
    view.value = await getChatVision()
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
}

function onSaved(message: string) {
  editing.value = false
  toast(message)
  load()
}

async function clear() {
  if (!view.value || !window.confirm(t('不用图片理解模型？之后对话里不能发图片。'))) return
  busy.value = true
  try {
    view.value = await saveChatVision({ provider: '', base_url: '', model: '', api_key: '', clear: true })
    toast(t('已关闭图片理解'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="group-head">
    <h4>{{ t('图片理解模型') }}</h4>
    <span class="muted small">{{ t('可选') }}</span>
    <HelpTip :text="settingsHelp.chatVision" />
    <span class="spacer"></span>
    <button v-if="isAdmin && view && !view.enabled" class="small" @click="editing = true"><Icon name="plus" :size="14" /> {{ t('配置图片理解模型') }}</button>
  </div>
  <p v-if="error" class="banner error">{{ error }}</p>
  <template v-if="view">
    <div v-if="view.enabled" class="card item">
      <Icon name="image" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">{{ tb(view.vendor) }} · {{ view.model }} <span class="badge ok">{{ t('使用中') }}</span></div>
        <div class="muted small">{{ t('图片会发送给 {vendor} · {base_url}', { vendor: tb(view.vendor), base_url: view.base_url }) }}</div>
        <div class="muted small">{{ view.has_key ? t('key 已加密保存') : t('没有 key') }}</div>
      </div>
      <template v-if="isAdmin">
        <button class="icon" :title="t('编辑')" :disabled="busy" @click="editing = true"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('不用图片理解')" :disabled="busy" @click="clear"><Icon name="trash" :size="15" /></button>
      </template>
    </div>
    <div v-else class="card item empty">
      <div class="text"><div class="name">{{ t('未配置') }} <span class="muted small">{{ t('对话里不能发图片，图片不会发给任何厂商') }}</span></div></div>
    </div>
  </template>

  <KnowledgeVisionEditor
    v-if="view && editing"
    target="chat"
    :saved="view"
    :presets="view.providers"
    @close="editing = false"
    @saved="onSaved"
  />
</template>

<style scoped>
.group-head { display: flex; align-items: center; gap: 6px; margin: 26px 0 8px; }
h4 { margin: 0; font-size: 14px; }
.item { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; padding: 10px 12px 10px 14px; }
.item.empty { border-style: dashed; }
.lead-icon { color: var(--color-text-muted); flex: none; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.text .muted.small { overflow: hidden; text-overflow: ellipsis; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.name .muted { font-weight: 400; }
</style>
