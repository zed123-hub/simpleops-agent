<!--
  设定 › 用户管理（只有根账号 SimpleOps 能看到；设计见 docs/design/12 4.2 节）。
    新建账号：用户名、显示名、角色、初始密码（可以随机生成），对方第一次登录必须改密码。
    编辑：改显示名和角色；重置密码：对方下次登录必须再改；停用：马上退出登录、不能再登录，可以随时启用。
  根账号自己不能改角色、不能停用，也不能在这里重置密码（忘了密码在服务器上运行
  /usr/share/simpleops-agent/deploy/reset-root-password.sh，恢复成 SimpleOps）。根账号自己不要求改密码。
  服务器端也会检查：这些接口只有根账号能调。
-->
<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { createUser, listUsers, resetUserPassword, updateUser } from '../../api/endpoints'
import type { Role, User } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { dateLocale, t } from '../../shared/i18n'
import { isRoot, roleHints, roleLabels } from '../../shared/me'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { generatePassword, passwordProblem } from '../auth/password'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { usersHelp } from './help'

const users = ref<User[]>([])
const error = ref('')
const loading = ref(false)
const roles: Role[] = ['viewer', 'operator', 'admin']
const usernamePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$/

/** 当前打开的弹窗：新建 / 编辑 / 重置密码 / 停用确认 */
type Dialog =
  | { kind: 'create' }
  | { kind: 'edit'; user: User }
  | { kind: 'password'; user: User }
  | { kind: 'disable'; user: User }
const dialog = ref<Dialog | null>(null)
const busy = ref(false)
const formError = ref('')
const form = reactive({ username: '', displayName: '', role: 'operator' as Role, password: '' })
/** 刚设好的初始密码：保存成功后留在弹窗里给根账号复制，关掉就看不到了 */
const handover = ref<{ username: string; password: string } | null>(null)
/** 窗口里显示的用户名和初始密码（两行） */
const handoverText = computed(() =>
  handover.value ? t('用户名：{username}\n初始密码：{password}', { username: handover.value.username, password: handover.value.password }) : '',
)

async function load() {
  loading.value = true
  error.value = ''
  try {
    users.value = (await listUsers()).users
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
onMounted(() => isRoot.value && load())

const activeCount = computed(() => users.value.filter((u) => !u.disabled_at).length)

function openCreate() {
  Object.assign(form, { username: '', displayName: '', role: 'operator', password: generatePassword() })
  formError.value = ''
  handover.value = null
  dialog.value = { kind: 'create' }
}
function openEdit(user: User) {
  Object.assign(form, { displayName: user.display_name, role: user.role })
  formError.value = ''
  dialog.value = { kind: 'edit', user }
}
function openPassword(user: User) {
  form.password = generatePassword()
  formError.value = ''
  handover.value = null
  dialog.value = { kind: 'password', user }
}
function close() {
  dialog.value = null
  handover.value = null
}

async function run(action: () => Promise<void>) {
  busy.value = true
  formError.value = ''
  try {
    await action()
    await load()
  } catch (e) {
    formError.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

function submitCreate() {
  const username = form.username.trim()
  if (!usernamePattern.test(username)) return void (formError.value = t('用户名 3～32 位，只能用字母、数字和 . _ -，以字母或数字开头'))
  const problem = passwordProblem(form.password, username)
  if (problem) return void (formError.value = problem)
  run(async () => {
    await createUser({ username, display_name: form.displayName.trim(), role: form.role, password: form.password })
    handover.value = { username, password: form.password }
    toast(t('已创建账号 {username}', { username }))
  })
}

function submitEdit(user: User) {
  run(async () => {
    const patch: { display_name?: string; role?: Role } = {}
    if (form.displayName.trim() !== user.display_name) patch.display_name = form.displayName.trim()
    if (!user.is_root && form.role !== user.role) patch.role = form.role
    if (Object.keys(patch).length) await updateUser(user.id, patch)
    toast(t('已保存'))
    close()
  })
}

function submitPassword(user: User) {
  const problem = passwordProblem(form.password, user.username)
  if (problem) return void (formError.value = problem)
  run(async () => {
    await resetUserPassword(user.id, form.password)
    handover.value = { username: user.username, password: form.password }
    toast(t('已重置 {username} 的密码', { username: user.username }))
  })
}

function setDisabled(user: User, disabled: boolean) {
  run(async () => {
    await updateUser(user.id, { disabled })
    toast(disabled ? t('已停用 {username}', { username: user.username }) : t('已启用 {username}', { username: user.username }))
    close()
  })
}

async function copyHandover() {
  if (!handover.value) return
  const text = t('用户名：{username}\n初始密码：{password}\n第一次登录后需要修改密码。', { username: handover.value.username, password: handover.value.password })
  toast((await copyText(text)) ? t('已复制，发给对方即可') : t('复制失败，请手动选中复制'))
}

const time = (iso?: string | null) =>
  iso ? new Date(iso).toLocaleString(dateLocale, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) : '—'

function status(user: User): { label: string; cls: string } {
  if (user.disabled_at) return { label: t('已停用'), cls: '' }
  if (user.must_change_password) return { label: t('待改初始密码'), cls: 'empty' }
  return { label: t('正常'), cls: 'ok' }
}
</script>

<template>
  <div class="users-section">
    <div class="title-row">
      <h3>{{ t('用户管理') }}</h3>
      <HelpTip :text="usersHelp.lead" :label="t('用户管理说明')" />
      <span class="spacer"></span>
      <button v-if="isRoot" class="primary" @click="openCreate"><Icon name="plus" :size="15" /> {{ t('新建账号') }}</button>
    </div>

    <p v-if="!isRoot" class="banner">{{ t('只有根账号 SimpleOps 能管理用户。') }}</p>
    <template v-else>
      <p v-if="error" class="banner error">{{ error }}</p>
      <div class="card table-card">
        <table>
          <thead>
            <tr><th>{{ t('账号') }}</th><th>{{ t('角色') }}</th><th>{{ t('状态') }}</th><th>{{ t('最近登录') }}</th><th>{{ t('创建') }}</th><th></th></tr>
          </thead>
          <tbody>
            <tr v-for="u in users" :key="u.id" :class="{ disabled: u.disabled_at }">
              <td class="wide">
                <strong>{{ u.display_name || u.username }}</strong>
                <div v-if="u.display_name" class="muted small">{{ u.username }}</div>
              </td>
              <td class="nowrap">
                {{ roleLabels[u.role] }}
                <span v-if="u.is_root" class="badge running">{{ t('根账号') }}</span>
              </td>
              <td class="nowrap"><span class="badge" :class="status(u).cls">{{ status(u).label }}</span></td>
              <td class="muted small nowrap">{{ time(u.last_login_at) }}</td>
              <td class="muted small nowrap">{{ u.created_by || t('系统') }} · {{ time(u.created_at) }}</td>
              <td class="actions nowrap">
                <template v-if="u.is_root">
                  <button class="icon" :title="t('改显示名')" @click="openEdit(u)"><Icon name="edit" :size="15" /></button>
                </template>
                <template v-else>
                  <button class="icon" :title="t('编辑显示名和角色')" @click="openEdit(u)"><Icon name="edit" :size="15" /></button>
                  <button class="icon" :title="t('重置密码')" @click="openPassword(u)"><Icon name="key" :size="15" /></button>
                  <button v-if="!u.disabled_at" class="plain small danger" @click="dialog = { kind: 'disable', user: u }">{{ t('停用') }}</button>
                  <button v-else class="plain small" :disabled="busy" @click="setDisabled(u, false)">{{ t('启用') }}</button>
                </template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <p class="muted small foot">
        {{ t('共 {n} 个账号，{activeCount} 个可以登录。根账号改过密码又忘了：在服务器上运行', { n: users.length, activeCount }) }}
        <code>/usr/share/simpleops-agent/deploy/reset-root-password.sh</code> {{ t('恢复成 SimpleOps。') }}
      </p>
    </template>

    <!-- 新建账号 -->
    <Modal v-if="dialog?.kind === 'create'" :title="handover ? t('账号已创建') : t('新建账号')" width="520px" @close="close">
      <template v-if="!handover">
        <label class="field">
          <span>{{ t('用户名') }} <HelpTip :text="usersHelp.username" /></span>
          <input v-model="form.username" maxlength="32" autocomplete="off" autocapitalize="off" spellcheck="false" :placeholder="t('例如 zhangsan')" />
        </label>
        <label class="field">
          <span>{{ t('显示名') }} <HelpTip :text="usersHelp.displayName" /></span>
          <input v-model="form.displayName" maxlength="40" :placeholder="t('例如 张三')" />
        </label>
        <div class="field">
          <span>{{ t('角色') }}</span>
          <div class="roles">
            <label v-for="r in roles" :key="r" class="role-option" :class="{ active: form.role === r }">
              <input v-model="form.role" type="radio" :value="r" />
              <strong>{{ roleLabels[r] }}</strong>
              <small class="muted">{{ roleHints[r] }}</small>
            </label>
          </div>
        </div>
        <label class="field">
          <span>{{ t('初始密码') }}</span>
          <div class="row">
            <input v-model="form.password" class="grow mono" maxlength="72" autocomplete="new-password" spellcheck="false" />
            <button type="button" @click="form.password = generatePassword()"><Icon name="refresh" :size="14" /> {{ t('随机生成') }}</button>
          </div>
          <small class="muted">{{ t('对方第一次登录后必须改成自己的密码') }}</small>
        </label>
        <p v-if="formError" class="error-text small">{{ formError }}</p>
      </template>
      <template v-else>
        <p>{{ t('把下面的用户名和初始密码发给对方。') }}<strong>{{ t('关掉这个窗口后就看不到密码了') }}</strong>{{ t('（服务器只存加密后的结果）。') }}</p>
        <pre class="secret">{{ handoverText }}</pre>
      </template>
      <template #footer>
        <template v-if="!handover">
          <button @click="close">{{ t('取消') }}</button>
          <button class="primary" :disabled="busy" @click="submitCreate">{{ busy ? t('创建中…') : t('创建') }}</button>
        </template>
        <template v-else>
          <button @click="copyHandover"><Icon name="copy" :size="14" /> {{ t('复制') }}</button>
          <button class="primary" @click="close">{{ t('完成') }}</button>
        </template>
      </template>
    </Modal>

    <!-- 编辑显示名和角色 -->
    <Modal v-if="dialog?.kind === 'edit'" :title="t('编辑 {username}', { username: dialog.user.username })" width="480px" @close="close">
      <label class="field">
        <span>{{ t('显示名') }}</span>
        <input v-model="form.displayName" maxlength="40" />
      </label>
      <div v-if="!dialog.user.is_root" class="field">
        <span>{{ t('角色') }}</span>
        <div class="roles">
          <label v-for="r in roles" :key="r" class="role-option" :class="{ active: form.role === r }">
            <input v-model="form.role" type="radio" :value="r" />
            <strong>{{ roleLabels[r] }}</strong>
            <small class="muted">{{ roleHints[r] }}</small>
          </label>
        </div>
        <small class="muted">{{ t('改角色马上生效，对方刷新页面后按新角色显示。') }}</small>
      </div>
      <p v-else class="muted small">{{ t('根账号的角色固定是管理员。') }}</p>
      <p v-if="formError" class="error-text small">{{ formError }}</p>
      <template #footer>
        <button @click="close">{{ t('取消') }}</button>
        <button class="primary" :disabled="busy" @click="submitEdit(dialog.user)">{{ t('保存') }}</button>
      </template>
    </Modal>

    <!-- 重置密码 -->
    <Modal v-if="dialog?.kind === 'password'" :title="handover ? t('密码已重置') : t('重置 {username} 的密码', { username: dialog.user.username })" width="480px" @close="close">
      <template v-if="!handover">
        <p class="muted small">{{ t('重置后对方马上退出登录，用新密码登录后还要再改成自己的密码。') }}</p>
        <label class="field">
          <span>{{ t('新的初始密码') }}</span>
          <div class="row">
            <input v-model="form.password" class="grow mono" maxlength="72" autocomplete="new-password" spellcheck="false" />
            <button type="button" @click="form.password = generatePassword()"><Icon name="refresh" :size="14" /> {{ t('随机生成') }}</button>
          </div>
        </label>
        <p v-if="formError" class="error-text small">{{ formError }}</p>
      </template>
      <template v-else>
        <p>{{ t('把新密码发给对方。') }}<strong>{{ t('关掉这个窗口后就看不到了') }}</strong>{{ t('。') }}</p>
        <pre class="secret">{{ handoverText }}</pre>
      </template>
      <template #footer>
        <template v-if="!handover">
          <button @click="close">{{ t('取消') }}</button>
          <button class="primary" :disabled="busy" @click="submitPassword(dialog.user)">{{ t('重置') }}</button>
        </template>
        <template v-else>
          <button @click="copyHandover"><Icon name="copy" :size="14" /> {{ t('复制') }}</button>
          <button class="primary" @click="close">{{ t('完成') }}</button>
        </template>
      </template>
    </Modal>

    <!-- 停用确认 -->
    <Modal v-if="dialog?.kind === 'disable'" :title="t('停用 {username}？', { username: dialog.user.username })" width="440px" @close="close">
      <p>{{ t('停用后对方马上退出登录，也不能再登录。账号和操作记录都保留，可以随时启用。') }}</p>
      <p v-if="formError" class="error-text small">{{ formError }}</p>
      <template #footer>
        <button @click="close">{{ t('取消') }}</button>
        <button class="primary danger-fill" :disabled="busy" @click="setDisabled(dialog.user, true)">{{ t('停用') }}</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.title-row { display: flex; align-items: center; gap: 8px; margin-bottom: 4px; }
.title-row h3 { margin: 0; }
.lead-text { margin: 0 0 14px; line-height: 1.6; font-size: 13px; }
tr.disabled td { color: var(--color-text-muted); }
td .badge { margin-left: 4px; }
td.nowrap .badge:first-child { margin-left: 0; }
.actions { text-align: right; }
.actions button { vertical-align: middle; }
.foot { margin-top: 10px; line-height: 1.6; }
.grow { flex: 1; }
.mono { font-family: var(--font-mono); }
.field small { font-size: 12px; }
.roles { display: grid; grid-template-columns: repeat(3, 1fr); gap: 8px; }
.role-option { display: flex; flex-direction: column; gap: 3px; padding: 9px 10px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); cursor: pointer; line-height: 1.45; }
.role-option input { display: none; }
.role-option.active { border-color: var(--color-accent); background: var(--color-accent-soft); }
.role-option small { font-size: 11.5px; }
.secret { user-select: all; font-size: 13px; font-family: var(--font-mono); }
.danger-fill { background: var(--color-error); border-color: var(--color-error); }
.danger-fill:hover:not(:disabled) { background: var(--color-error); filter: brightness(0.92); }
@media (max-width: 560px) { .roles { grid-template-columns: 1fr; } }
</style>
