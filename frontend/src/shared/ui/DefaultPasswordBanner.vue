<!--
  页面顶部的红色提醒：根账号 SimpleOps 还在用初始密码。
  不强制改（用户定的），但只要还是初始密码就一直显示，不能收起；改完密码自动消失。
  只给根账号和管理员看（GET /me 的 root_default_password），普通账号管不了这件事。
  根账号看到的是“修改密码”按钮；别的管理员看到的是“请根账号去改”。
-->
<script setup lang="ts">
import { t } from '../i18n'
import { isRoot } from '../me'
import Icon from './Icon.vue'

const emit = defineEmits<{ change: [] }>()
</script>

<template>
  <div class="default-password" role="alert">
    <Icon name="lock" :size="15" class="icon-alert" />
    <span class="text">
      {{ t('根账号 SimpleOps 还在用初始密码，知道初始密码的人都能登录并管理用户。') }}
      <template v-if="!isRoot">{{ t('请让根账号尽快修改密码。') }}</template>
    </span>
    <button v-if="isRoot" class="small danger" @click="emit('change')">{{ t('修改密码') }}</button>
  </div>
</template>

<style scoped>
.default-password {
  display: flex; align-items: center; gap: 8px; flex: none;
  padding: 7px 16px; font-size: 13px;
  color: var(--color-error); background: var(--color-surface);
  border-bottom: 1px solid var(--color-error);
}
.icon-alert { flex: none; }
.text { flex: 1; min-width: 0; }
.danger { flex: none; color: var(--color-error); border-color: var(--color-error); }
</style>
