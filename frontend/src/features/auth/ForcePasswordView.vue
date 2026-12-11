<!--
  根账号新建的账号第一次登录（或根账号重置过密码）时必须先改密码，改完才能用别的功能。根账号自己不要求改。
  后端在改密码之前只放行 GET /me、PUT /me/password 和退出登录，这个页面只是把要求说清楚。
-->
<script setup lang="ts">
import type { Me } from '../../api/types'
import { t } from '../../shared/i18n'
import { displayName } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import PasswordForm from './PasswordForm.vue'

const props = defineProps<{ me: Me }>()
const emit = defineEmits<{ changed: [me: Me]; logout: [] }>()
</script>

<template>
  <div class="auth-page">
    <div class="auth-card">
      <div class="brand">
        <span class="logo"><Icon name="lock" :size="16" /></span>
        <strong>{{ t('先设置新密码') }}</strong>
      </div>
      <p class="muted lead">
        {{ displayName(props.me) }}<template v-if="props.me.display_name">{{ t('（{name}）', { name: props.me.name }) }}</template>{{ t('，你现在用的是初始密码。为了安全，请先换成只有你自己知道的密码，改完就能正常使用。') }}
      </p>
      <PasswordForm :username="props.me.name" :submit-label="t('保存并进入')" @changed="(me) => emit('changed', me)" />
      <button class="plain small logout" type="button" @click="emit('logout')"><Icon name="logout" :size="14" /> {{ t('换个账号登录') }}</button>
    </div>
  </div>
</template>

<style scoped>
.auth-page { flex: 1; display: flex; align-items: center; justify-content: center; padding: 24px; background: var(--color-bg); min-height: 100vh; }
.auth-card { width: 380px; max-width: 100%; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 26px 28px 18px; display: flex; flex-direction: column; }
.brand { display: flex; align-items: center; gap: 8px; font-size: 16px; }
.logo { display: inline-flex; width: 26px; height: 26px; align-items: center; justify-content: center; border-radius: 7px; background: var(--color-accent); color: var(--color-on-accent); }
.lead { margin: 12px 0 2px; line-height: 1.6; font-size: 13px; }
.logout { align-self: center; margin-top: 12px; color: var(--color-text-muted); gap: 4px; }
</style>
