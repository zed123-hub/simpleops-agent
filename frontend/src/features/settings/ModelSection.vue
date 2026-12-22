<!--
  设定 › 模型：Agent 要填 API Key 的模型都在这一页——对话模型、聊天图片理解模型。
  （知识库的向量、重排、图片理解模型在知识库平台自己的“设定 › 模型”里配，Agent 不用管。）
  对话模型：可以配多个（不同厂商、不同版本、各自的 API Key），其中一个是默认模型。
    - 对话页输入框左下角可以给每个会话选模型；没选的会话、告警自动调查都用默认模型；
    - 新增、修改都会先真实调用一次模型，通过才保存，立即生效（不用重启）；
    - 删除后，选了它的会话自动改用默认模型；删默认模型要先选好新的默认。至少要保留一个能用的模型。
    - 可以把一个模型设为“查询模型”（docs/design/31-按阶段选模型.md）：Agent 查的每一步用它（快、便宜，
      可以是本地模型），查完由默认模型或会话选的模型写结论。只能有一个，可以取消。
  聊天图片理解模型的卡片在 ChatVisionCard.vue。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { clearQueryModel, setDefaultModel, setQueryModel } from '../../api/endpoints'
import type { ModelProfile } from '../../api/types'
import { t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import { modelState, reloadModels } from '../../shared/models'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import ChatVisionCard from './ChatVisionCard.vue'
import DeleteModelDialog from './DeleteModelDialog.vue'
import { settingsHelp } from './help'
import ModelEditor from './ModelEditor.vue'

const emit = defineEmits<{ changed: [] }>()

/** undefined：没在编辑；null：新增；对象：编辑这个模型 */
const editing = ref<ModelProfile | null | undefined>(undefined)
const busyId = ref(0)

onMounted(() => reloadModels())

async function makeDefault(profile: ModelProfile) {
  busyId.value = profile.id
  try {
    modelState.profiles = (await setDefaultModel(profile.id)).profiles
    toast(t('默认模型改为 {display_name}', { display_name: profile.display_name }))
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busyId.value = 0
  }
}

/** 设为查询模型；已经是查询模型时取消 */
async function toggleQuery(profile: ModelProfile) {
  busyId.value = profile.id
  try {
    if (profile.is_query) {
      modelState.profiles = (await clearQueryModel()).profiles
      toast(t('已取消查询模型，查和写结论都用同一个模型'))
    } else {
      modelState.profiles = (await setQueryModel(profile.id)).profiles
      toast(t('查询模型改为 {display_name}', { display_name: profile.display_name }))
    }
    emit('changed')
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busyId.value = 0
  }
}

/** 正在确认删除的模型（见 DeleteModelDialog.vue） */
const deleting = ref<ModelProfile | null>(null)
function onDeleted() {
  deleting.value = null
  emit('changed')
}

async function onSaved(profile: ModelProfile) {
  const isNew = editing.value === null
  editing.value = undefined
  await reloadModels()
  toast(isNew ? t('已添加 {display_name}', { display_name: profile.display_name }) : t('已保存 {display_name}', { display_name: profile.display_name }))
  emit('changed')
}

/** 编辑时“其它模型”：用来判断 key 能不能沿用 */
function othersOf(profile: ModelProfile | null) {
  return modelState.profiles.filter((p) => p.id !== profile?.id)
}
</script>

<template>
  <section class="model-section">
    <div class="head">
      <h3>{{ t('模型') }}</h3>
      <HelpTip :text="settingsHelp.models" :label="t('模型说明')" />
    </div>
    <p v-if="!isAdmin" class="banner">{{ settingsHelp.modelReadonly }}</p>

    <div class="group-head">
      <h4>{{ t('对话模型') }}</h4>
      <HelpTip :text="settingsHelp.chatModels" />
      <span class="spacer"></span>
      <button v-if="isAdmin" class="small" @click="editing = null"><Icon name="plus" :size="14" /> {{ t('添加对话模型') }}</button>
    </div>

    <p v-if="modelState.error" class="banner error">{{ modelState.error }}</p>

    <div v-for="p in modelState.profiles" :key="p.id" class="card profile" :class="{ broken: p.error }">
      <Icon name="model" :size="18" class="lead-icon" />
      <div class="text">
        <div class="name">
          {{ p.display_name }}
          <span v-if="p.is_default" class="badge ok">{{ t('默认') }}</span>
          <span v-if="p.is_query" class="badge running" :title="t('Agent 查的每一步用这个模型，查完由默认模型或会话选的模型写结论')">{{ t('查询用') }}</span>
          <span v-if="p.error" class="badge error">{{ t('用不了') }}</span>
          <span v-if="p.local" class="badge" :title="t('模型跑在自己的机器上，提问内容不出内网')">{{ t('本地') }}</span>
        </div>
        <div class="muted small">
          {{ p.provider_name }}<template v-if="p.provider !== 'demo'"> · {{ p.model }} · {{ p.base_url }}</template>
        </div>
        <div class="muted small">
          <template v-if="p.provider === 'demo'">{{ t('不需要 key，只用于联调') }}</template>
          <template v-else-if="p.key_from_config">{{ t('key 来自配置文件（用 set-model-key.sh 更换）') }}</template>
          <template v-else-if="p.api_key_set">{{ t('key 已加密保存') }}</template>
          <template v-else>{{ t('没有 key（本机服务）') }}</template>
          <template v-if="p.context_window"> · {{ t('上下文 {n} token', { n: p.context_window.toLocaleString() }) }}</template>
        </div>
        <div v-if="p.error" class="error-text small">{{ p.error }}</div>
      </div>
      <template v-if="isAdmin">
        <button v-if="!p.is_default && !p.error" class="small" :disabled="busyId === p.id" @click="makeDefault(p)">{{ t('设为默认') }}</button>
        <button v-if="p.is_query || (!p.error && modelState.profiles.length > 1)" class="small" :disabled="busyId === p.id"
          :title="p.is_query ? t('回到只用一个模型') : t('Agent 查的每一步用这个模型（快、便宜，可以是本地模型），查完由默认模型或会话选的模型写结论')"
          @click="toggleQuery(p)">{{ p.is_query ? t('取消查询模型') : t('设为查询模型') }}</button>
        <button class="icon" :title="t('编辑')" @click="editing = p"><Icon name="edit" :size="15" /></button>
        <button class="icon danger" :title="t('删除')" :disabled="busyId === p.id" @click="deleting = p"><Icon name="trash" :size="15" /></button>
      </template>
    </div>

    <ChatVisionCard />

    <ModelEditor
      v-if="editing !== undefined"
      :profile="editing"
      :others="othersOf(editing)"
      @close="editing = undefined"
      @saved="onSaved"
    />
    <DeleteModelDialog v-if="deleting" :profile="deleting" :others="othersOf(deleting)" @close="deleting = null" @deleted="onDeleted" />
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 6px; }
.head h3 { margin: 0; }
.group-head { display: flex; align-items: center; gap: 6px; margin: 18px 0 8px; }
.group-head h4 { margin: 0; font-size: 14px; }
.profile { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; padding: 10px 12px 10px 14px; }
.profile.broken { border-color: var(--color-error); }
.lead-icon { color: var(--color-text-muted); flex: none; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.text .small { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
</style>
