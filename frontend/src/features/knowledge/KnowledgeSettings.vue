<!--
  知识库 › 设置（从“设定 › 知识库”搬过来，和“检索测试与评估”挨着，调完马上能测）：
    - 上面一行显示现在的检索方式（关键词 / + 向量 / + 重排），模型本身在“设定 › 模型”里配置；
    - 下面是检索参数：每次给 Agent 几段、每一路取多少候选、默认核实周期、回收站保留天数；
    - 谁都能看，修改要管理员（后端也会检查）；
    - 最下面是存储位置（管理员可见）：数据存在哪个库，根账号可以更换数据库地址（知识库跟着整个库一起换）。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getKBSettings, saveKBRetrieval } from '../../api/endpoints'
import type { KBRetrieval, KBSettings } from '../../api/types'
import { t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import DatabaseLocationCard from '../settings/DatabaseLocationCard.vue'
import { kbHelp } from './help'

const emit = defineEmits<{ openModels: []; saved: [retrieval: KBRetrieval] }>()

const settings = ref<KBSettings | null>(null)
const form = ref<KBRetrieval>({ top_k: 6, candidates: 30, review_days: 180, purge_days: 30 })
const error = ref('')
const busy = ref(false)

async function load() {
  error.value = ''
  try {
    settings.value = await getKBSettings()
    form.value = { ...settings.value.retrieval }
  } catch (e) {
    error.value = (e as Error).message
  }
}
onMounted(load)

const mode = computed(() => {
  const s = settings.value
  if (!s) return ''
  return [t('关键词'), s.active ? t('向量') : '', s.rerank?.url ? t('重排') : ''].filter(Boolean).join(' + ')
})
const changed = computed(() => {
  const r = settings.value?.retrieval
  return !!r && (Object.keys(r) as (keyof KBRetrieval)[]).some((k) => r[k] !== form.value[k])
})

async function save() {
  busy.value = true
  error.value = ''
  try {
    await saveKBRetrieval(form.value)
    toast(t('已保存检索参数'))
    if (settings.value) settings.value.retrieval = { ...form.value }
    emit('saved', { ...form.value })
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="kb-settings">
    <p v-if="error" class="banner error">{{ error }}</p>
    <template v-if="settings">
      <div class="card mode">
        <div class="text">
          <div class="name">{{ t('检索方式：{mode}', { mode }) }} <HelpTip :text="kbHelp.settingsMode" /></div>
          <div class="muted small">
            {{ t('文档 {documents} 篇（草稿 {drafts}）· 片段 {chunks} · 向量 {embeddings}', { documents: settings.stats.documents, drafts: settings.stats.drafts, chunks: settings.stats.chunks, embeddings: settings.stats.embeddings }) }}
          </div>
        </div>
        <button class="plain small" @click="emit('openModels')">{{ t('向量 / 重排模型') }} <Icon name="arrow-right" :size="13" /></button>
      </div>

      <h4>{{ t('检索参数') }}</h4>
      <div class="card params">
        <label class="field">
          <span>{{ t('每次给 Agent 几段') }} <HelpTip :text="kbHelp.topK" /></span>
          <input v-model.number="form.top_k" type="number" min="1" max="20" :disabled="!isAdmin" />
        </label>
        <label class="field">
          <span>{{ t('每一路取多少候选') }} <HelpTip :text="kbHelp.candidates" /></span>
          <input v-model.number="form.candidates" type="number" min="10" max="100" :disabled="!isAdmin" />
        </label>
        <label class="field">
          <span>{{ t('默认核实周期（天）') }}<HelpTip :text="kbHelp.reviewDays" /></span>
          <input v-model.number="form.review_days" type="number" min="1" :disabled="!isAdmin" />
        </label>
        <label class="field">
          <span>{{ t('回收站保留（天）') }}<HelpTip :text="kbHelp.purgeDays" /></span>
          <input v-model.number="form.purge_days" type="number" min="1" :disabled="!isAdmin" />
        </label>
      </div>
      <div class="foot">
        <span v-if="!isAdmin" class="muted small">{{ t('修改需要管理员角色') }}</span>
        <span class="spacer"></span>
        <button v-if="isAdmin && changed" @click="form = { ...settings.retrieval }">{{ t('还原') }}</button>
        <button v-if="isAdmin" class="primary" :disabled="busy || !changed" @click="save">{{ busy ? t('保存中…') : t('保存') }}</button>
      </div>

      <!-- 存储位置（管理员可见；根账号能更换数据库地址）：知识库和其它数据在同一个库里，换地址整个库一起换 -->
      <template v-if="isAdmin">
        <h4>{{ t('存储位置') }} <HelpTip :text="kbHelp.storage" /></h4>
        <DatabaseLocationCard details :stats="settings.stats" />
      </template>
    </template>
  </div>
</template>

<style scoped>
.kb-settings { max-width: 760px; }
.mode { display: flex; align-items: center; gap: 12px; padding: 12px 14px 12px 16px; }
.mode .text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
.mode .name { font-weight: 500; display: flex; align-items: center; }
.mode button { color: var(--color-accent); gap: 4px; }
h4 { margin: 20px 0 8px; font-size: 14px; }
.params { display: grid; grid-template-columns: 1fr 1fr; gap: 0 18px; padding: 4px 16px 16px; }
.params .field > span { display: flex; align-items: center; }
.params input { width: 100%; }
.foot { display: flex; align-items: center; gap: 8px; margin-top: 12px; }
@media (max-width: 640px) { .params { grid-template-columns: 1fr; } }
</style>
