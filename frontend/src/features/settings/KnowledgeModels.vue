<!--
  设定 › 模型 里的“知识库向量模型”“重排模型”“图片理解模型”三组卡片（从“设定 › 知识库”搬过来：所有要填 API Key 的模型集中一处）。
  图片理解模型见 docs/design/18：卡片写明图片发送给谁、缓存了几张、有几篇在识别或出错，可以把已有文档里的图片排上识别。
  检索参数（每次给几段、核实周期、回收站天数）搬到了知识库页的“设置”标签。设计见 docs/design/12 3.5～3.7 节。
    - 平时只显示配置好的卡片，点“配置 / 编辑”才弹出填写框（KnowledgeEmbeddingEditor / KnowledgeRerankEditor / KnowledgeVisionEditor）；
    - 向量模型和对话模型分开配置；没配置时只用关键词检索；
    - 换向量模型会在后台把全部文档重新算一遍向量，算完自动切换，正在重建时每 5 秒刷新一次进度；
    - 查看谁都可以，修改要管理员。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { describeKBImages, disableKBEmbedding, getKBSettings, saveKBRerank, saveKBVision } from '../../api/endpoints'
import type { KBGeneration, KBSettings } from '../../api/types'
import { dateLocale, t, tb } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { settingsHelp } from './help'
import KnowledgeEmbeddingEditor from './KnowledgeEmbeddingEditor.vue'
import KnowledgeRerankEditor from './KnowledgeRerankEditor.vue'
import KnowledgeVisionEditor from './KnowledgeVisionEditor.vue'

const settings = ref<KBSettings | null>(null)
const error = ref('')
const busy = ref(false)
/** 正在打开的弹窗 */
const editing = ref<'' | 'embedding' | 'rerank' | 'vision'>('')

const active = computed(() => settings.value?.active ?? null)
const building = computed(() => settings.value?.building ?? null)
const rerank = computed(() => settings.value?.rerank ?? null)
const vision = computed(() => settings.value?.vision ?? null)
const progress = computed(() => (building.value?.total ? Math.round((building.value.done / building.value.total) * 100) : 0))

let timer = 0
async function load() {
  error.value = ''
  try {
    const s = await getKBSettings()
    settings.value = s
    window.clearTimeout(timer)
    if (s.building || s.vision?.pending_docs) timer = window.setTimeout(load, 5000)
  } catch (e) {
    error.value = (e as Error).message
  }
}
onMounted(load)
onBeforeUnmount(() => window.clearTimeout(timer))

async function onSaved(message: string) {
  editing.value = ''
  toast(message)
  await load()
}

/** 厂商预设的名字（例如“智谱”），找不到就显示原值 */
function embeddingProviderName(g: KBGeneration) {
  return settings.value?.embedding_providers.find((p) => p.id === g.provider)?.name ?? g.provider
}
const rerankProviderName = computed(() => {
  const url = rerank.value?.url
  return settings.value?.rerank_providers.find((p) => p.url === url)?.name ?? t('自定义')
})

async function disableEmbedding() {
  if (!window.confirm(t('停用向量检索？之后只用关键词检索；以后重新启用要把全部文档的向量重新算一遍。'))) return
  busy.value = true
  try {
    await disableKBEmbedding()
    toast(t('已停用向量检索，现在只用关键词检索'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

async function clearRerank() {
  if (!window.confirm(t('不用重排模型了？检索会少一次模型调用，排序只靠关键词和向量的融合。'))) return
  busy.value = true
  try {
    await saveKBRerank({ url: '', model: '', api_key: '', clear: true })
    toast(t('已关闭重排'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

async function clearVision() {
  if (!window.confirm(t('不用图片理解模型了？之后上传的图片不会再发给厂商，单独的图片和扫描件不能导入；已经识别好的内容保留在文档里。'))) return
  busy.value = true
  try {
    await saveKBVision({ provider: '', base_url: '', model: '', api_key: '', clear: true })
    toast(t('已关闭图片理解'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

async function describeExisting() {
  if (!window.confirm(t('把已有文档里还没识别的图片发送给 {vendor} 识别？识别完各自保存成新版本，会产生模型用量。', { vendor: tb(vision.value?.vendor) }))) return
  busy.value = true
  try {
    const r = await describeKBImages()
    toast(r.documents ? t('已排上 {documents} 篇文档，在后台一张一张识别', { documents: r.documents }) : t('没有需要识别的文档'))
    await load()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

const dateText = (iso?: string | null) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')
</script>

<template>
  <p v-if="error" class="banner error">{{ error }}</p>

  <!-- 向量模型 -->
  <div class="group-head">
    <h4>{{ t('知识库向量模型') }}</h4>
    <HelpTip :text="settingsHelp.embedding" />
    <span class="spacer"></span>
    <button v-if="isAdmin && settings && !active && !building" class="small" @click="editing = 'embedding'">
      <Icon name="plus" :size="14" /> {{ t('配置向量模型') }}
    </button>
  </div>
  <template v-if="settings">
    <div v-if="active" class="card item">
      <Icon name="model" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">{{ embeddingProviderName(active) }} · {{ active.model }} <span class="badge ok">{{ t('使用中') }}</span></div>
        <div class="muted small">{{ t('{dims} 维 · {base_url}', { dims: active.dims, base_url: active.base_url }) }}</div>
        <div class="muted small">{{ active.has_key ? t('key 已加密保存') : t('没有 key') }}{{ t(' · 启用于 {time}', { time: dateText(active.activated_at) }) }}</div>
      </div>
      <template v-if="isAdmin">
        <button class="icon" :title="t('编辑')" :disabled="busy" @click="editing = 'embedding'"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('停用向量检索')" :disabled="busy" @click="disableEmbedding"><Icon name="trash" :size="15" /></button>
      </template>
    </div>
    <div v-if="building" class="card item">
      <Icon name="refresh" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">{{ embeddingProviderName(building) }} · {{ building.model }} <span class="badge running">{{ active ? t('正在换成它') : t('正在建向量') }}</span></div>
        <div class="muted small">
          {{ t('{done} / {total} 段（{progress}%），完成后自动启用', { done: building.done, total: building.total, progress }) }}<template v-if="active">{{ t('，期间检索照常用 {model}', { model: active.model }) }}</template>
        </div>
        <div class="bar"><div class="fill" :style="{ width: `${progress}%` }"></div></div>
        <div v-if="building.error" class="small error-text">{{ t('最近一次出错（会自动重试）：{error}', { error: building.error }) }}</div>
      </div>
      <template v-if="isAdmin">
        <button class="icon" :title="t('编辑')" :disabled="busy" @click="editing = 'embedding'"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('停用向量检索')" :disabled="busy" @click="disableEmbedding"><Icon name="trash" :size="15" /></button>
      </template>
    </div>
    <div v-if="!active && !building" class="card item empty">
      <div class="text"><div class="name">{{ t('未配置') }} <span class="muted small">{{ t('现在只用关键词检索') }}</span></div></div>
    </div>
    <p v-if="settings.last_failed" class="small error-text">{{ t('上次换成 {model} 失败：{error}', { model: settings.last_failed.model, error: settings.last_failed.error }) }}</p>
    <p v-if="!settings.iterative_scan && active" class="muted small">
      {{ t('pgvector 版本较低') }} <HelpTip :text="settingsHelp.pgvectorOld" />
    </p>
  </template>

  <!-- 重排模型 -->
  <div class="group-head">
    <h4>{{ t('重排模型') }}</h4>
    <span class="muted small">{{ t('可选') }}</span>
    <HelpTip :text="settingsHelp.rerank" />
    <span class="spacer"></span>
    <button v-if="isAdmin && settings && !rerank?.url" class="small" @click="editing = 'rerank'"><Icon name="plus" :size="14" /> {{ t('配置重排模型') }}</button>
  </div>
  <template v-if="settings">
    <div v-if="rerank?.url" class="card item">
      <Icon name="chart" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">{{ rerankProviderName }} · {{ rerank.model }} <span class="badge ok">{{ t('使用中') }}</span></div>
        <div class="muted small">{{ rerank.url }}</div>
        <div class="muted small">{{ rerank.has_key ? t('key 已加密保存') : t('没有 key') }}</div>
      </div>
      <template v-if="isAdmin">
        <button class="icon" :title="t('编辑')" :disabled="busy" @click="editing = 'rerank'"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('不用重排')" :disabled="busy" @click="clearRerank"><Icon name="trash" :size="15" /></button>
      </template>
    </div>
    <div v-else class="card item empty">
      <div class="text"><div class="name">{{ t('未配置') }} <span class="muted small">{{ t('排序只靠关键词和向量的融合') }}</span></div></div>
    </div>
  </template>

  <!-- 图片理解模型 -->
  <div class="group-head">
    <h4>{{ t('图片理解模型') }}</h4>
    <span class="muted small">{{ t('可选') }}</span>
    <HelpTip :text="settingsHelp.vision" />
    <span class="spacer"></span>
    <button v-if="isAdmin && settings && !vision?.enabled" class="small" @click="editing = 'vision'"><Icon name="plus" :size="14" /> {{ t('配置图片理解模型') }}</button>
  </div>
  <template v-if="settings && vision">
    <div v-if="vision.enabled" class="card item">
      <Icon name="image" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">{{ tb(vision.vendor) }} · {{ vision.model }} <span class="badge ok">{{ t('使用中') }}</span></div>
        <div class="muted small">{{ t('图片会发送给 {vendor} · {base_url}', { vendor: tb(vision.vendor), base_url: vision.base_url }) }}</div>
        <div class="muted small">
          {{ vision.has_key ? t('key 已加密保存') : t('没有 key') }}{{ t(' · 已识别 {n} 张图片', { n: vision.cached_images }) }}
          <template v-if="vision.pending_docs"> · <span class="running-text">{{ t('{pending_docs} 篇正在识别', { pending_docs: vision.pending_docs }) }}</span></template>
          <template v-if="vision.failed_docs"> · <span class="error-text">{{ t('{failed_docs} 篇识别出错', { failed_docs: vision.failed_docs }) }}</span></template>
        </div>
      </div>
      <template v-if="isAdmin">
        <button class="small" :disabled="busy" :title="t('把配置之前上传的文档里的图片排上识别')" @click="describeExisting">{{ t('识别已有文档里的图片') }}</button>
        <HelpTip :text="settingsHelp.visionExisting" />
        <button class="icon" :title="t('编辑')" :disabled="busy" @click="editing = 'vision'"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('不用图片理解')" :disabled="busy" @click="clearVision"><Icon name="trash" :size="15" /></button>
      </template>
    </div>
    <div v-else class="card item empty">
      <div class="text"><div class="name">{{ t('未配置') }} <span class="muted small">{{ t('图片不会发给任何厂商，文件里的图片只留占位') }}</span></div></div>
    </div>
  </template>

  <KnowledgeEmbeddingEditor v-if="settings && editing === 'embedding'" :settings="settings" @close="editing = ''" @saved="onSaved" />
  <KnowledgeRerankEditor v-if="settings && editing === 'rerank'" :settings="settings" @close="editing = ''" @saved="onSaved" />
  <KnowledgeVisionEditor v-if="settings && editing === 'vision'" :saved="settings.vision" :presets="settings.vision_providers" @close="editing = ''" @saved="onSaved" />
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
.bar { height: 6px; background: var(--color-surface-2); border-radius: 3px; overflow: hidden; margin-top: 4px; }
.fill { height: 100%; background: var(--color-accent); transition: width 0.4s; }
.running-text { color: var(--color-accent); }
</style>
