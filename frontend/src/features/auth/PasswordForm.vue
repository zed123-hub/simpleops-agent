<!--
  修改自己的密码：原密码 + 新密码 + 再输一次。第一次登录强制改密码的页面和头像菜单里的“修改密码”都用它。
  改成功后，这个账号在其它浏览器上的登录会被作废（当前这个保留）。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { changeMyPassword } from '../../api/endpoints'
import type { Me } from '../../api/types'
import { t } from '../../shared/i18n'
import { MIN_PASSWORD_LENGTH, passwordProblem } from './password'

const props = defineProps<{ username: string; submitLabel?: string }>()
const emit = defineEmits<{ changed: [me: Me] }>()

const oldPassword = ref('')
const newPassword = ref('')
const confirmPassword = ref('')
const error = ref('')
const busy = ref(false)
const firstInput = ref<HTMLInputElement | null>(null)

/** 输入时就提示的问题（还没输完时不提示） */
const liveProblem = computed(() => (newPassword.value ? passwordProblem(newPassword.value, props.username) : ''))
const mismatch = computed(() => !!confirmPassword.value && confirmPassword.value !== newPassword.value)

async function submit() {
  error.value = ''
  if (!oldPassword.value) return void (error.value = t('请填写原密码'))
  const problem = passwordProblem(newPassword.value, props.username)
  if (problem) return void (error.value = problem)
  if (newPassword.value !== confirmPassword.value) return void (error.value = t('两次输入的新密码不一样'))
  if (newPassword.value === oldPassword.value) return void (error.value = t('新密码不能和原密码一样'))
  busy.value = true
  try {
    const me = await changeMyPassword(oldPassword.value, newPassword.value)
    oldPassword.value = newPassword.value = confirmPassword.value = ''
    emit('changed', me)
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}

onMounted(() => firstInput.value?.focus())
defineExpose({ submit, busy })
</script>

<template>
  <form class="password-form" @submit.prevent="submit">
    <!-- 让浏览器的密码管理器知道是哪个账号 -->
    <input class="hidden-user" type="text" autocomplete="username" :value="username" readonly tabindex="-1" aria-hidden="true" />
    <label class="field">
      <span>{{ t('原密码') }}</span>
      <input ref="firstInput" v-model="oldPassword" type="password" autocomplete="current-password" maxlength="200" />
    </label>
    <label class="field">
      <span>{{ t('新密码') }}</span>
      <input v-model="newPassword" type="password" autocomplete="new-password" maxlength="200" />
      <small :class="liveProblem ? 'error-text' : 'muted'">{{ liveProblem || t('至少 {MIN_PASSWORD_LENGTH} 个字符，不能和用户名相同，不能用 SimpleOps', { MIN_PASSWORD_LENGTH }) }}</small>
    </label>
    <label class="field">
      <span>{{ t('再输一次新密码') }}</span>
      <input v-model="confirmPassword" type="password" autocomplete="new-password" maxlength="200" />
      <small v-if="mismatch" class="error-text">{{ t('两次输入的新密码不一样') }}</small>
    </label>
    <p v-if="error" class="error-text small" role="alert">{{ error }}</p>
    <slot name="actions" :busy="busy">
      <button class="primary submit" type="submit" :disabled="busy">{{ busy ? t('保存中…') : submitLabel || t('保存新密码') }}</button>
    </slot>
  </form>
</template>

<style scoped>
.password-form { display: flex; flex-direction: column; }
.field input { width: 100%; }
.field small { font-size: 12px; }
.hidden-user { position: absolute; width: 1px; height: 1px; opacity: 0; pointer-events: none; }
.error-text.small { margin: 12px 0 0; }
.submit { margin-top: 18px; justify-content: center; padding: 9px 12px; }
</style>
