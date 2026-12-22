<!-- 按需加载的页面没下载成时显示（见 shared/lazyPage.ts） -->
<script setup lang="ts">
import { reloadPage, t } from '../i18n'
</script>

<template>
  <div class="page-load-failed">
    <p class="title">{{ t('这个页面没有加载出来') }}</p>
    <p class="hint">{{ t('SimpleOps 可能刚升级过，或者网络断了一下。刷新后会回到这一页，正在进行的回答不受影响。') }}</p>
    <button class="primary" @click="reloadPage">{{ t('刷新页面') }}</button>
  </div>
</template>

<style scoped>
.page-load-failed { margin: auto; padding: 48px 24px; max-width: 420px; text-align: center; }
.title { margin: 0 0 8px; font-size: 16px; font-weight: 600; }
.hint { margin: 0 0 20px; color: var(--color-text-muted); line-height: 1.6; }
</style>
