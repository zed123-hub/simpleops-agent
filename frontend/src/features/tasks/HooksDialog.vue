<!--
  外部 job 推送入口：项目自己的发布、备份 job 跑完后把结果推给 SimpleOps，触发事件任务。
    列表：入口名、名称、令牌末 4 位、最近一次推送、哪些事件任务在用（运维能看）；
    新建：入口名 + 名称，建好后令牌只显示这一次，附推送地址和 curl 示例（管理员）；
    删除：还有事件任务在用时后端会拒绝（管理员）。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { createTaskHook, deleteTaskHook, listTaskHooks } from '../../api/endpoints'
import type { Scope, TaskHook } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { t } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { taskHelp } from './help'

const props = defineProps<{ scope: Scope; timezone: string }>()
const emit = defineEmits<{ close: [] }>()

const hooks = ref<TaskHook[]>([])
const error = ref('')
const loading = ref(false)

async function refresh() {
  loading.value = true
  try {
    hooks.value = (await listTaskHooks(props.scope)).hooks
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
onMounted(refresh)

// —— 新建 ——
const showForm = ref(false)
const hookId = ref('')
const name = ref('')
const saving = ref(false)
const created = ref<{ hook: TaskHook; token: string; url: string } | null>(null)
const idValid = computed(() => /^[a-z0-9][a-z0-9-]{0,39}$/.test(hookId.value.trim()))

async function create() {
  saving.value = true
  try {
    const res = await createTaskHook(props.scope, hookId.value.trim(), name.value.trim())
    created.value = { hook: res.hook, token: res.token, url: window.location.origin + res.path }
    showForm.value = false
    hookId.value = ''
    name.value = ''
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}

/** 推送示例（令牌只在刚建好时有） */
const curlExample = computed(() => {
  if (!created.value) return ''
  return [
    `curl -X POST '${created.value.url}' \\`,
    `  -H 'Authorization: Bearer ${created.value.token}' \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -d '{"job":"deploy storefront","status":"failed","message":"...","url":"..."}'`,
  ].join('\n')
})

async function copy(text: string) {
  toast((await copyText(text)) ? t('已复制') : t('复制失败，请手动选中复制'))
}

// —— 删除 ——
const confirming = ref<TaskHook | null>(null)
async function remove() {
  if (!confirming.value) return
  try {
    await deleteTaskHook(confirming.value.id)
    toast(t('推送入口已删除'))
    confirming.value = null
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  }
}
</script>

<template>
  <Modal :title="t('推送入口')" width="760px" @close="emit('close')">
    <div class="hooks">
      <p class="muted small intro">{{ t('项目自己的发布、备份 job 跑完后，把结果推到这里，触发“外部 job 推送结果”的事件任务。') }} <HelpTip :text="taskHelp.hooks" /></p>

      <section v-if="created" class="card created">
        <strong>{{ t('推送入口“{name}”已建好。令牌只显示这一次，请现在复制保存：', { name: created.hook.name }) }}</strong>
        <div class="row">
          <code class="token">{{ created.token }}</code>
          <button class="plain small" @click="copy(created.token)"><Icon name="copy" :size="14" /> {{ t('复制令牌') }}</button>
        </div>
        <div class="muted small">{{ t('推送示例（status 写 success 或 failed，其它字段都是给 Agent 看的线索）：') }}</div>
        <pre class="example">{{ curlExample }}</pre>
        <div class="row">
          <button class="plain small" @click="copy(curlExample)"><Icon name="copy" :size="14" /> {{ t('复制示例') }}</button>
          <span class="spacer"></span>
          <button class="small" @click="created = null">{{ t('我已保存') }}</button>
        </div>
      </section>

      <p v-if="error" class="banner error">{{ error }}</p>

      <div class="table-card">
        <table>
          <thead>
            <tr><th>{{ t('入口') }}</th><th>{{ t('令牌') }}</th><th>{{ t('最近一次推送') }}</th><th>{{ t('在用的任务') }}</th><th v-if="isAdmin"></th></tr>
          </thead>
          <tbody>
            <tr v-for="h in hooks" :key="h.id">
              <td>
                <strong>{{ h.name }}</strong>
                <div class="muted small mono">{{ h.hook_id }}</div>
              </td>
              <td class="muted small mono nowrap">…{{ h.token_hint }}</td>
              <td class="muted small nowrap">{{ h.last_received_at ? formatTime(h.last_received_at, timezone) : t('还没收到过') }}</td>
              <td class="small">{{ h.used_by.length ? h.used_by.join(t('、')) : '—' }}</td>
              <td v-if="isAdmin" class="nowrap">
                <button class="icon danger" :title="t('删除推送入口')" @click="confirming = h"><Icon name="trash" :size="15" /></button>
              </td>
            </tr>
          </tbody>
        </table>
        <p v-if="!hooks.length && !loading" class="empty-state muted">{{ t('还没有推送入口。') }}</p>
      </div>

      <section v-if="isAdmin && showForm" class="card form">
        <label class="field">
          <span>{{ t('入口名（出现在推送地址里：小写字母、数字、-）') }}</span>
          <input v-model="hookId" maxlength="40" :placeholder="t('例如 deploy-storefront')" />
        </label>
        <label class="field">
          <span>{{ t('名称') }}</span>
          <input v-model="name" maxlength="60" :placeholder="t('例如：发布 storefront')" />
        </label>
        <p v-if="hookId && !idValid" class="error-text small">{{ t('入口名只能用小写字母、数字和 -，以字母或数字开头，最长 40 个字符') }}</p>
        <div class="row">
          <span class="spacer"></span>
          <button class="small" @click="showForm = false">{{ t('取消') }}</button>
          <button class="primary small" :disabled="saving || !idValid || !name.trim()" @click="create">{{ saving ? t('保存中…') : t('新建') }}</button>
        </div>
      </section>
    </div>
    <template #footer>
      <button v-if="isAdmin && !showForm" class="plain" @click="showForm = true"><Icon name="plus" /> {{ t('新建推送入口') }}</button>
      <span class="spacer"></span>
      <button @click="emit('close')">{{ t('关闭') }}</button>
    </template>
  </Modal>

  <Modal v-if="confirming" :title="t('删除推送入口')" width="440px" @close="confirming = null">
    <p>{{ t('删除推送入口“{name}”？之后用它的令牌推送会被拒绝。', { name: confirming.name }) }}</p>
    <template #footer>
      <button @click="confirming = null">{{ t('取消') }}</button>
      <button class="primary danger" @click="remove">{{ t('删除') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.hooks { display: flex; flex-direction: column; gap: 12px; }
.intro { margin: 0; display: flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.row { display: flex; align-items: center; gap: 8px; }
.spacer { flex: 1; }
.created { padding: 12px 14px; display: flex; flex-direction: column; gap: 8px; border-color: var(--color-accent); }
.token { font-size: 13px; padding: 4px 8px; background: var(--color-surface-2); border-radius: var(--radius-sm); word-break: break-all; }
.example { margin: 0; padding: 8px 10px; background: var(--color-surface-2); border-radius: var(--radius-sm); font-size: 12px; white-space: pre-wrap; word-break: break-all; }
.form { padding: 12px 14px; display: flex; flex-direction: column; gap: 10px; }
.field { display: flex; flex-direction: column; gap: 5px; }
.field > span { font-size: 13px; color: var(--color-text-muted); }
.mono { font-family: var(--font-mono); }
.empty-state { padding: 20px 16px; text-align: center; margin: 0; }
button.danger { color: var(--color-error); }
button.primary.danger { background: var(--color-error); border-color: var(--color-error); color: #fff; }
</style>
