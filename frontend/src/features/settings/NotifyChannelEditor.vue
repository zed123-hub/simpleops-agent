<!--
  添加 / 编辑通知渠道（设定 › 通知；后端 internal/notify）。
    - 新建时先选种类（8 种），编辑时种类不能改；
    - 地址、签名密钥、邮箱密码只写不读：编辑时输入框是空的，留空表示沿用已保存的；
    - “发测试消息”按表单里现在的内容发（还没保存也能测），编辑时没改的机密用已保存的；
    - 地址的格式（是不是飞书 / 钉钉的地址）由后端检查，错了保存时直接告诉原因。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { createNotifyChannel, testNotifyChannel, updateNotifyChannel } from '../../api/endpoints'
import type { NotifyChannel, NotifyChannelInput, NotifyKind, NotifyKindId } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { notifyHelp } from './help'

const props = defineProps<{ channel: NotifyChannel | null; kinds: NotifyKind[] }>()
const emit = defineEmits<{ close: []; saved: [channel: NotifyChannel] }>()

const kindId = ref<NotifyKindId | ''>(props.channel?.kind ?? '')
const kind = computed(() => props.kinds.find((k) => k.kind === kindId.value))
const isEmail = computed(() => kindId.value === 'email')

const name = ref(props.channel?.name ?? '')
const enabled = ref(props.channel?.enabled ?? true)
const url = ref('')
const showURL = ref(false)
const signSecret = ref('')
const smtpHost = ref(props.channel?.settings.smtp_host ?? '')
const smtpPort = ref<number | ''>(props.channel?.settings.smtp_port ?? '')
const smtpUser = ref(props.channel?.settings.smtp_username ?? '')
const smtpFrom = ref(props.channel?.settings.smtp_from ?? '')
const smtpTLS = ref(props.channel?.settings.smtp_tls ?? '')
const password = ref('')
const testTo = ref('')

const busy = ref<'' | 'save' | 'test'>('')
const error = ref('')
const testResult = ref<{ ok: boolean; text: string } | null>(null)

/** 常用邮箱的 SMTP 服务器（点一下填好地址和端口） */
const smtpPresets = [
  { label: t('QQ 邮箱'), host: 'smtp.qq.com', port: 465 },
  { label: t('网易 163'), host: 'smtp.163.com', port: 465 },
  { label: t('腾讯企业邮'), host: 'smtp.exmail.qq.com', port: 465 },
  { label: t('阿里企业邮'), host: 'smtp.qiye.aliyun.com', port: 465 },
  { label: 'Gmail', host: 'smtp.gmail.com', port: 587 },
  { label: 'Outlook / Microsoft 365', host: 'smtp.office365.com', port: 587 },
]

function pickKind(k: NotifyKindId) {
  kindId.value = k
  testResult.value = null
  error.value = ''
  if (!name.value.trim()) name.value = props.kinds.find((x) => x.kind === k)?.name ?? ''
}

function input(): NotifyChannelInput {
  return {
    name: name.value.trim(),
    kind: kindId.value as NotifyKindId,
    enabled: enabled.value,
    settings: isEmail.value
      ? {
          smtp_host: smtpHost.value.trim(),
          smtp_port: smtpPort.value === '' ? 0 : Number(smtpPort.value),
          smtp_username: smtpUser.value.trim(),
          smtp_from: smtpFrom.value.trim(),
          smtp_tls: smtpTLS.value,
        }
      : {},
    secret: isEmail.value ? { password: password.value } : { url: url.value.trim(), sign_secret: signSecret.value.trim() },
  }
}

/** 新建时地址（或邮件服务器）必须填；编辑时机密可以留空 */
const ready = computed(() => {
  if (!kindId.value) return false
  if (isEmail.value) return !!smtpHost.value.trim() && smtpPort.value !== '' && Number(smtpPort.value) > 0
  return !!props.channel || !!url.value.trim()
})

async function test() {
  busy.value = 'test'
  error.value = ''
  testResult.value = null
  try {
    const res = await testNotifyChannel({
      id: props.channel?.id,
      channel: input(),
      to: isEmail.value ? [testTo.value.trim()] : undefined,
    })
    testResult.value = res.ok ? { ok: true, text: t('已发出，请到群里或邮箱里看看有没有收到') } : { ok: false, text: res.error }
  } catch (e) {
    testResult.value = { ok: false, text: (e as Error).message }
  } finally {
    busy.value = ''
  }
}

async function save() {
  busy.value = 'save'
  error.value = ''
  try {
    const saved = props.channel ? await updateNotifyChannel(props.channel.id, input()) : await createNotifyChannel(input())
    toast(props.channel ? t('已保存') : t('已添加渠道「{name}」', { name: saved.name }))
    emit('saved', saved)
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = ''
  }
}
</script>

<template>
  <Modal :title="channel ? t('编辑通知渠道：{name}', { name: channel.name }) : t('添加通知渠道')" width="620px" @close="emit('close')">
    <!-- 选种类 -->
    <div v-if="!channel" class="field">
      <span>{{ t('种类') }}</span>
      <div class="kinds">
        <button v-for="k in kinds" :key="k.kind" class="kind" :class="{ active: kindId === k.kind }" @click="pickKind(k.kind)">
          <Icon :name="k.kind === 'email' ? 'mail' : k.kind === 'webhook' ? 'code' : 'chat'" :size="15" />
          {{ k.name }}
        </button>
      </div>
    </div>
    <p v-else class="muted small kind-fixed">{{ t('种类：{name}（不能修改；要换种类请新建一个渠道）', { name: kind?.name ?? channel.kind }) }}</p>

    <template v-if="kind">
      <p class="banner setup">
        <Icon name="book" :size="14" class="inline" />
        <span>{{ notifyHelp.setup[kind.kind] }}</span>
      </p>

      <label class="field">
        <span>{{ t('名称') }} <HelpTip :text="notifyHelp.name" /></span>
        <input v-model="name" maxlength="40" :placeholder="t('例如 运维值班群')" />
      </label>

      <!-- 邮件 -->
      <template v-if="isEmail">
        <div class="presets">
          <button v-for="p in smtpPresets" :key="p.host" class="chip small" :class="{ active: smtpHost === p.host }" @click="(smtpHost = p.host), (smtpPort = p.port)">
            {{ p.label }}
          </button>
        </div>
        <div class="row2">
          <label class="field grow">
            <span>{{ t('SMTP 服务器') }}</span>
            <input v-model="smtpHost" spellcheck="false" placeholder="smtp.example.com" />
          </label>
          <label class="field port">
            <span>{{ t('端口') }}</span>
            <input v-model.number="smtpPort" type="number" min="1" max="65535" placeholder="465" />
          </label>
          <label class="field tls">
            <span>{{ t('加密') }}</span>
            <select v-model="smtpTLS">
              <option value="">{{ t('自动（465 用 SSL，其它用 STARTTLS）') }}</option>
              <option value="tls">SSL/TLS</option>
              <option value="starttls">STARTTLS</option>
              <option value="none">{{ t('不加密（只限内网中继）') }}</option>
            </select>
          </label>
        </div>
        <div class="row2">
          <label class="field grow">
            <span>{{ t('账号') }}</span>
            <input v-model="smtpUser" spellcheck="false" autocomplete="off" :placeholder="t('例如 alerts@example.com；内网中继不用登录时留空')" />
          </label>
          <label class="field grow">
            <span>{{ t('密码 / 授权码') }}</span>
            <input
              v-model="password"
              type="password"
              autocomplete="new-password"
              :placeholder="channel ? t('留空表示沿用已保存的密码') : t('邮箱的授权码')"
            />
          </label>
        </div>
        <label class="field">
          <span>{{ t('发件人地址（可选）') }}</span>
          <input v-model="smtpFrom" spellcheck="false" :placeholder="t('不填用账号')" />
        </label>
      </template>

      <!-- 群机器人 / Webhook -->
      <template v-else>
        <label class="field">
          <span class="url-label">
            {{ t('Webhook 地址') }}
            <button type="button" class="plain small" @click="showURL = !showURL">{{ showURL ? t('隐藏') : t('显示') }}</button>
          </span>
          <input
            v-model="url"
            :type="showURL ? 'text' : 'password'"
            autocomplete="off"
            spellcheck="false"
            :placeholder="channel ? t('留空表示沿用已保存的地址（{hint}）', { hint: channel.secret_hint }) : kind.example"
          />
        </label>
        <label v-if="kind.sign_secret" class="field">
          <span>{{ t('签名密钥（可选）') }} <HelpTip :text="notifyHelp.signSecret[kind.kind] ?? ''" /></span>
          <input
            v-model="signSecret"
            type="password"
            autocomplete="off"
            :placeholder="channel?.sign_secret_set ? t('留空表示沿用已保存的签名密钥') : kind.kind === 'dingtalk' ? 'SEC…' : ''"
          />
        </label>
      </template>

      <label class="check">
        <input v-model="enabled" type="checkbox" />
        {{ t('启用') }} <HelpTip :text="notifyHelp.enabled" />
      </label>

      <div class="test card">
        <div class="test-row">
          <input v-if="isEmail" v-model="testTo" type="email" spellcheck="false" :placeholder="t('测试收件人，例如 you@example.com')" />
          <button :disabled="busy !== '' || !ready || (isEmail && !testTo.trim())" @click="test">
            <Icon name="send" :size="14" /> {{ busy === 'test' ? t('发送中…') : t('发测试消息') }}
          </button>
          <HelpTip :text="notifyHelp.test" />
        </div>
        <p v-if="testResult" class="small" :class="testResult.ok ? 'ok-text' : 'error-text'">{{ testResult.text }}</p>
      </div>
    </template>

    <p v-if="error" class="banner error">{{ error }}</p>

    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="busy !== '' || !ready || !name.trim()" @click="save">{{ busy === 'save' ? t('保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.field { display: flex; flex-direction: column; gap: 5px; margin-top: 12px; font-size: 13px; min-width: 0; }
.field > span { color: var(--color-text-muted); display: flex; align-items: center; gap: 4px; }
.kinds { display: grid; grid-template-columns: repeat(auto-fill, minmax(180px, 1fr)); gap: 6px; }
.kind { justify-content: flex-start; gap: 8px; padding: 7px 10px; font-size: 13px; text-align: left; white-space: normal; line-height: 1.3; }
.kind.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
.kind-fixed { margin: 0; }
.setup { display: flex; gap: 8px; align-items: flex-start; margin-top: 12px; font-size: 12.5px; white-space: pre-line; }
.setup .inline { flex: none; margin-top: 2px; }
.presets { display: flex; gap: 6px; flex-wrap: wrap; margin-top: 12px; }
.chip { padding: 3px 10px; border-radius: 999px; font-size: 12px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
.row2 { display: flex; gap: 10px; flex-wrap: wrap; }
.row2 .grow { flex: 1 1 200px; }
.row2 .port { width: 90px; }
.row2 .tls { flex: 1 1 160px; }
.url-label .plain { margin-left: auto; padding: 0 4px; }
.check { display: flex; align-items: center; gap: 6px; margin-top: 14px; font-size: 13px; }
.check input { width: auto; }
.test { margin-top: 14px; padding: 10px 12px; }
.test-row { display: flex; align-items: center; gap: 8px; }
.test-row input { flex: 1; }
.test p { margin: 8px 0 0; overflow-wrap: anywhere; }
.ok-text { color: var(--color-ok); }
.banner.error { margin-top: 14px; }
</style>
