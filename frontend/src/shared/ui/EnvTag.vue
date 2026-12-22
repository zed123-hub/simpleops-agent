<!--
  标题旁的环境标签：色点 + 环境名。只有一个环境时不显示（没什么可分的）。
  从通知链接直接打开故障、任务时，靠它看清这是哪个环境的。
-->
<script setup lang="ts">
import { computed } from 'vue'
import { envColorOf } from '../envColor'
import { t } from '../i18n'
import { knownScopes, scopeOfEnv } from '../scopes'

const props = defineProps<{ env: string }>()

const scope = computed(() => scopeOfEnv(props.env))
</script>

<template>
  <span v-if="knownScopes.length > 1 || !scope" class="badge env-tag" :title="t('环境')">
    <span class="env-dot" :class="envColorOf(scope?.color)"></span>{{ scope?.environment_name ?? env }}
  </span>
</template>

<style scoped>
.env-tag { display: inline-flex; align-items: center; gap: 5px; }
</style>
