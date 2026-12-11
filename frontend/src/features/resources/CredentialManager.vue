<!--
  凭据：把私钥、令牌、密码交给 Agent。只能写入、覆盖、删除，保存后任何人都看不到内容（包括这个页面）。
  保存成功后得到一个引用（file:/var/lib/simpleops-agent/credentials/名字），把它填进资源的 credential_ref 等字段。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { deleteCredential, listCredentials, putCredential } from '../../api/endpoints'
import type { Credential } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { dateLocale, t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { credentialHelp } from './help'

const emit = defineEmits<{ close: [] }>()

const list = ref<Credential[]>([])
const name = ref('')
const value = ref('')
const saving = ref(false)
const error = ref('')
const lastRef = ref('')

async function refresh() {
  try {
    list.value = (await listCredentials()).credentials
  } catch (e) {
    error.value = (e as Error).message
  }
}
onMounted(refresh)

async function save() {
  error.value = ''
  saving.value = true
  try {
    const exists = list.value.some((c) => c.name === name.value.trim())
    if (exists && !window.confirm(t('凭据“{value}”已存在，覆盖它吗？', { value: name.value }))) return
    const saved = await putCredential(name.value.trim(), value.value)
    lastRef.value = saved.ref
    value.value = '' // 保存后立即清掉，页面上不再保留
    name.value = ''
    await refresh()
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}

async function remove(item: Credential) {
  if (!window.confirm(t('删除凭据“{name}”？还在引用它的资源会连不上。', { name: item.name }))) return
  try {
    await deleteCredential(item.name)
    await refresh()
  } catch (e) {
    error.value = (e as Error).message
  }
}

async function copyRef(ref: string) {
  toast((await copyText(ref)) ? t('已复制引用') : t('复制失败，请手动复制'))
}
</script>

<template>
  <Modal :title="t('凭据（只能写入，不能查看）')" width="720px" @close="emit('close')">
    <p class="lead-line">{{ t('把私钥、令牌或密码交给 Agent，保存后任何人都看不到内容。') }}<HelpTip :text="credentialHelp.lead" /></p>

    <div class="form">
      <input v-model="name" :placeholder="t('名字，例如 web-01_ed25519、grafana_viewer_token')" />
      <textarea v-model="value" class="code" rows="6" spellcheck="false" :placeholder="t('粘贴私钥、令牌或密码（保存后不会再显示）')"></textarea>
      <div class="row">
        <span v-if="lastRef" class="small">
          {{ t('已保存，引用：') }}<code>{{ lastRef }}</code>
          <button class="plain small" @click="copyRef(lastRef)"><Icon name="copy" :size="13" /> {{ t('复制') }}</button>
        </span>
        <span class="spacer"></span>
        <button class="primary" :disabled="saving || !name.trim() || !value.trim()" @click="save"><Icon name="key" /> {{ t('保存凭据') }}</button>
      </div>
      <p v-if="error" class="error-text small">{{ error }}</p>
    </div>

    <table v-if="list.length" class="list">
      <thead><tr><th>{{ t('名字') }}</th><th>{{ t('引用') }}</th><th>{{ t('大小') }}</th><th>{{ t('更新时间') }}</th><th></th></tr></thead>
      <tbody>
        <tr v-for="item in list" :key="item.name">
          <td>{{ item.name }}</td>
          <td>
            <code class="small">{{ item.ref }}</code>
            <button class="icon" :title="t('复制引用')" @click="copyRef(item.ref)"><Icon name="copy" :size="13" /></button>
          </td>
          <td class="muted">{{ t('{size} 字节', { size: item.size }) }}</td>
          <td class="muted">{{ new Date(item.updated_at).toLocaleString(dateLocale) }}</td>
          <td><button class="icon danger" :title="t('删除')" @click="remove(item)"><Icon name="trash" /></button></td>
        </tr>
      </tbody>
    </table>
    <p v-else class="muted small">{{ t('还没有通过网页交给 Agent 的凭据。') }}<HelpTip :text="credentialHelp.serverFiles" :label="t('服务器上的凭据文件')" /></p>
  </Modal>
</template>

<style scoped>
.form { display: flex; flex-direction: column; gap: 8px; margin: 12px 0 16px; padding: 12px; border: 1px solid var(--color-border); border-radius: var(--radius); background: var(--color-surface-2); }
.list td { vertical-align: middle; }
.list code { word-break: break-all; }
</style>
