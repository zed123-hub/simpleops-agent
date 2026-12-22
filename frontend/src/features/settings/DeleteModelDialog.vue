<!--
  删除对话模型的确认弹窗。
    删默认模型：先选好删除后用哪个当默认模型（没选模型的会话、告警自动调查、任务都用它），不会悄悄换一个；
      演示模型的答复是假的，排在最后并写明；只剩一个可选时直接选好，多个时由人选。
    删别的模型：写清楚选了它的会话会改用哪个模型。
  没有别的能用的模型时不能删，先去添加一个。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { deleteModelProfile } from '../../api/endpoints'
import type { ModelProfile } from '../../api/types'
import { t } from '../../shared/i18n'
import { reloadModels } from '../../shared/models'
import { toast } from '../../shared/toast'
import Modal from '../../shared/ui/Modal.vue'

const props = defineProps<{ profile: ModelProfile; others: ModelProfile[] }>()
const emit = defineEmits<{ close: []; deleted: [] }>()

const isDemo = (p?: ModelProfile) => p?.provider === 'demo'
/** 能接替的模型：能用的，演示模型排最后 */
const choices = computed(() => props.others.filter((p) => !p.error).sort((a, b) => Number(isDemo(a)) - Number(isDemo(b))))
const newDefault = ref(choices.value.length === 1 ? choices.value[0].id : 0)
const chosen = computed(() => choices.value.find((p) => p.id === newDefault.value))
const currentDefault = computed(() => props.others.find((p) => p.is_default))

const deleting = ref(false)
const error = ref('')
const blocked = computed(() => !choices.value.length || (props.profile.is_default && !chosen.value))

async function submit() {
  if (blocked.value || deleting.value) return
  deleting.value = true
  error.value = ''
  try {
    await deleteModelProfile(props.profile.id, props.profile.is_default ? newDefault.value : 0)
    await reloadModels()
    const name = props.profile.display_name
    toast(chosen.value && props.profile.is_default
      ? t('已删除 {name}，默认模型换成了 {next}', { name, next: chosen.value.display_name })
      : t('已删除 {name}', { name }))
    emit('deleted')
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <Modal :title="t('删除模型「{display_name}」', { display_name: profile.display_name })" width="520px" @close="emit('close')">
    <p v-if="!choices.length" class="banner">{{ t('没有别的能用的模型了，至少要保留一个。先添加一个新的，再来删除这个。') }}</p>
    <template v-else-if="profile.is_default">
      <p>{{ t('它是现在的默认模型：没选模型的会话、告警自动调查、任务都在用它。先选好删除后用哪个：') }}</p>
      <label class="field">
        <span>{{ t('新的默认模型') }}</span>
        <select v-model.number="newDefault">
          <option :value="0" disabled>{{ t('请选择') }}</option>
          <option v-for="p in choices" :key="p.id" :value="p.id">
            {{ isDemo(p) ? t('{name}（只用于联调，答复是假的）', { name: p.display_name }) : p.display_name.includes(p.provider_name) ? p.display_name : `${p.display_name} · ${p.provider_name}` }}
          </option>
        </select>
      </label>
      <p v-if="isDemo(chosen)" class="banner error">{{ t('演示模型不会真的查：换成它以后，自动调查和任务的结论都是假的。建议先添加一个真的模型。') }}</p>
    </template>
    <p v-else>{{ t('选了它的会话会改用默认模型「{name}」。', { name: currentDefault?.display_name ?? '' }) }}</p>
    <p v-if="choices.length && profile.is_query" class="muted small">{{ t('它也是查询模型：删除后查和写结论用同一个模型。') }}</p>
    <p v-if="choices.length" class="muted small">{{ t('它的 API Key 也一起删除。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <template #footer>
      <button class="plain" @click="emit('close')">{{ t('取消') }}</button>
      <button class="danger" :disabled="blocked || deleting" @click="submit">{{ deleting ? t('正在删除……') : t('删除') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
p { margin: 0 0 10px; line-height: 1.6; }
.field { display: flex; flex-direction: column; gap: 5px; margin-bottom: 12px; font-size: 13px; }
.field > span { color: var(--color-text-muted); }
</style>
