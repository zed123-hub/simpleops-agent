<!--
  在页面上新建一篇文档：填标题和 Markdown 内容，保存后成为第 1 版。发现敏感信息时先问。
  顶部写清楚放进哪个库；放进通用库时要勾选确认（LibraryTarget.vue）。不再看标题里的环境名。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { createKBDocument } from '../../api/endpoints'
import type { KBDocument, KBLibrary, Scope, SensitiveFinding, SensitiveMode } from '../../api/types'
import { t } from '../../shared/i18n'
import Modal from '../../shared/ui/Modal.vue'
import { sensitiveFindings, type EnvOption } from './folders'
import LibraryTarget from './LibraryTarget.vue'
import SensitiveConfirm from './SensitiveConfirm.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { kbUploadHelp } from './help'

const props = defineProps<{
  scope: Scope
  library: KBLibrary
  environments: EnvOption[]
  folderId: number | null
  folderName: string
}>()
const emit = defineEmits<{ close: []; created: [doc: KBDocument] }>()

const title = ref('')
const content = ref('')
const owner = ref('')
const busy = ref(false)
const error = ref('')
const findings = ref<SensitiveFinding[] | null>(null)
const ack = ref(false)
const needsAck = computed(() => !props.library.environment)

async function save(sensitive: SensitiveMode = '') {
  busy.value = true
  error.value = ''
  try {
    const res = await createKBDocument(props.library, {
      folder_id: props.folderId,
      title: title.value.trim(),
      content: content.value,
      services: [],
      owner: owner.value.trim(),
      review_days: 0,
      note: t('在页面上新建'),
      sensitive,
    })
    emit('created', res.document)
  } catch (e) {
    const list = sensitiveFindings(e)
    if (list) findings.value = list
    else error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Modal :title="t('新建文档')" width="720px" @close="emit('close')">
    <LibraryTarget v-model="ack" :scope="scope" :library="library" :environments="environments" :folder-name="folderName" />
    <p class="small lead-line">{{ t('其他属性') }} <HelpTip :text="kbUploadHelp.newDoc" :label="t('其他属性')" /></p>
    <label class="field"><span>{{ t('标题') }}</span><input v-model="title" maxlength="200" :placeholder="t('例如：Nginx 502 排查手册')" /></label>
    <label class="field">
      <span>{{ t('内容') }} <HelpTip :text="kbUploadHelp.content" /></span>
      <textarea v-model="content" class="code" rows="14" spellcheck="false"></textarea>
    </label>
    <label class="field"><span>{{ t('负责人') }} <HelpTip :text="kbUploadHelp.owner" /></span><input v-model="owner" maxlength="50" /></label>
    <SensitiveConfirm v-if="findings" :findings="findings" :busy="busy" @choose="save" @cancel="findings = null" />
    <p v-if="error" class="banner error">{{ error }}</p>
    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="busy || !title.trim() || !content.trim() || !!findings || (needsAck && !ack)" @click="save()">{{ busy ? t('保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>
