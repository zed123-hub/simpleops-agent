<!--
  登录页：用户名 + 密码。登录成功后后端发一个 7 天有效的会话令牌，保存在这个浏览器里。
  同一个用户名在同一台电脑上连续输错 5 次会锁 5 分钟（后端限制，这里只显示提示）。
  根账号 SimpleOps 新建的账号，第一次登录后必须先改密码（ForcePasswordView）。
-->
<script setup lang="ts">
import { nextTick, onMounted, ref } from 'vue'
import { login } from '../../api/endpoints'
import { ApiError, setToken } from '../../api/http'
import type { Me } from '../../api/types'
import logoUrl from '../../assets/brand/logo.png'
import { t } from '../../shared/i18n'
import LanguageSwitch from '../../shared/ui/LanguageSwitch.vue'

defineProps<{ notice?: string; /** 产品名（知识库平台写 Knowledge），显示在 SimpleOps 后面 */ product?: string }>()
const emit = defineEmits<{ loggedIn: [me: Me] }>()

const username = ref(localStorage.getItem('simpleops-agent-last-user') ?? '')
const password = ref('')
const error = ref('')
const busy = ref(false)
const userInput = ref<HTMLInputElement | null>(null)
const passwordInput = ref<HTMLInputElement | null>(null)

async function submit() {
  if (!username.value.trim() || !password.value) {
    error.value = t('请填写用户名和密码')
    return
  }
  busy.value = true
  error.value = ''
  try {
    const result = await login(username.value.trim(), password.value)
    setToken(result.token)
    localStorage.setItem('simpleops-agent-last-user', result.me.name)
    password.value = ''
    emit('loggedIn', result.me)
  } catch (e) {
    error.value = e instanceof ApiError || e instanceof Error ? e.message : String(e)
    password.value = ''
    await nextTick()
    passwordInput.value?.focus()
  } finally {
    busy.value = false
  }
}

onMounted(() => (username.value ? passwordInput.value : userInput.value)?.focus())
</script>

<template>
  <div class="auth-page">
    <form class="auth-card" @submit.prevent="submit">
      <div class="brand">
        <img class="logo" :src="logoUrl" alt="" />
        <strong>{{ product ? `SimpleOps ${product}` : 'SimpleOps' }}</strong>
      </div>
      <div class="title">
        <h2>{{ t('登录') }}</h2>
        <LanguageSwitch />
      </div>
      <p v-if="notice" class="banner">{{ notice }}</p>

      <label class="field">
        <span>{{ t('用户名') }}</span>
        <input ref="userInput" v-model="username" autocomplete="username" autocapitalize="off" spellcheck="false" maxlength="32" />
      </label>
      <label class="field">
        <span>{{ t('密码') }}</span>
        <input ref="passwordInput" v-model="password" type="password" autocomplete="current-password" maxlength="200" />
      </label>

      <p v-if="error" class="error-text small" role="alert">{{ error }}</p>
      <button class="primary submit" type="submit" :disabled="busy">{{ busy ? t('登录中…') : t('登录') }}</button>

      <p class="muted small hint">
        {{ t('账号由根账号 SimpleOps 在“用户管理”里创建，新账号第一次登录后要先改密码。') }}
      </p>
    </form>
  </div>
</template>

<style scoped>
.auth-page { flex: 1; display: flex; align-items: center; justify-content: center; padding: 24px; background: var(--color-bg); min-height: 100vh; }
.auth-card { width: 360px; max-width: 100%; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 28px 28px 22px; display: flex; flex-direction: column; }
.brand { display: flex; align-items: center; gap: 8px; font-size: 15px; }
.logo { width: 40px; height: 40px; flex: none; }
.title { display: flex; align-items: baseline; margin: 18px 0 4px; }
h2 { margin: 0; font-size: 20px; }
.banner { margin: 8px 0 0; }
.field input { width: 100%; }
.error-text { margin: 12px 0 0; }
.submit { margin-top: 18px; justify-content: center; padding: 9px 12px; }
.hint { margin: 16px 0 0; line-height: 1.6; }
</style>
