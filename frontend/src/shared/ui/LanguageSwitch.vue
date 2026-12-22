<!--
  登录前的页面（登录、连接数据库）右上角的语言切换：登录以后在头像菜单里换，登录之前也要能换。
  选择记在这个浏览器里，换了会刷新一下页面（见 shared/i18n.ts）。
-->
<script setup lang="ts">
import { LOCALES, locale, setLocale } from '../i18n'
</script>

<template>
  <div class="language-switch">
    <button v-for="l in LOCALES" :key="l.id" type="button" class="plain small" :class="{ active: locale === l.id }" :lang="l.id" :aria-pressed="locale === l.id" @click="setLocale(l.id)">{{ l.label }}</button>
  </div>
</template>

<style scoped>
.language-switch { margin-left: auto; display: inline-flex; gap: 2px; }
.language-switch button { padding: 2px 6px; font-size: 12px; font-weight: 400; color: var(--color-text-muted); }
.language-switch button.active { color: var(--color-text); font-weight: 600; }
</style>
