<!--
  普通账号（不是管理员）第一次登录时的小卡片：不弹整页引导，只告诉三件事——
  在下面输入问题就能问；答复下面有来源，点开能看原始数据；头像菜单里有使用手册。点“知道了”以后不再出现（记在服务器上）。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import { saveOnboarding } from '../../shared/onboarding'
import Icon from '../../shared/ui/Icon.vue'

const emit = defineEmits<{ close: [] }>()

async function close() {
  emit('close')
  await saveOnboarding({ first_visit_seen: true })
}
</script>

<template>
  <aside class="first-visit card" role="dialog" :aria-label="t('欢迎使用 SimpleOps Agent')">
    <div class="head">
      <Icon name="logo" :size="18" />
      <strong>{{ t('欢迎使用 SimpleOps Agent') }}</strong>
    </div>
    <ul>
      <li>{{ t('在下面的输入框里直接问，比如“这台机器的磁盘还剩多少？”') }}</li>
      <li>{{ t('答复下面列着来源，点开能看原始数据，不用只信结论。') }}</li>
      <li>{{ t('左下角头像菜单里有使用手册。') }}</li>
    </ul>
    <div class="actions"><button class="primary small" @click="close">{{ t('知道了') }}</button></div>
  </aside>
</template>

<style scoped>
.first-visit { position: fixed; right: 20px; bottom: 20px; z-index: 30; width: min(360px, calc(100% - 40px)); padding: 14px 16px; box-shadow: var(--shadow); }
.head { display: flex; align-items: center; gap: 8px; }
.head :deep(.icon) { color: var(--color-accent); }
ul { margin: 10px 0 0; padding-left: 18px; font-size: 13px; line-height: 1.7; }
.actions { display: flex; justify-content: flex-end; margin-top: 10px; }
</style>
