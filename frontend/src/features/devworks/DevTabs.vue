<!--
  “开发”页面顶部的两个页签：开发单（一次次改动）/ 开发资料（按类别放的项目现状）。地址栏 #/devworks 和 #/devworks/docs。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'

defineProps<{ active: 'works' | 'docs' }>()
</script>

<template>
  <div class="tabs" role="tablist">
    <a role="tab" href="#/devworks" :class="{ active: active === 'works' }">{{ t('开发单') }}</a>
    <a role="tab" href="#/devworks/docs" :class="{ active: active === 'docs' }">{{ t('开发资料') }}</a>
  </div>
</template>

<style scoped>
.tabs { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; }
.tabs a { padding: 4px 14px; color: var(--color-text-muted); text-decoration: none; font-size: 13.5px; }
.tabs a + a { border-left: 1px solid var(--color-border); }
.tabs a.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
</style>
