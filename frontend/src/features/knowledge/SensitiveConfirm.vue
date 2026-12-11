<!--
  保存时发现疑似敏感信息（密码、密钥、令牌……）：列出是哪几行（已打码显示），让用户选
  “打码后保存”（推荐，原文里换成 ****）或“原样保存”。后端在 409 里返回这些信息。
-->
<script setup lang="ts">
import type { SensitiveFinding, SensitiveMode } from '../../api/types'
import { t } from '../../shared/i18n'

defineProps<{ findings: SensitiveFinding[]; busy?: boolean }>()
const emit = defineEmits<{ choose: [mode: SensitiveMode]; cancel: [] }>()
</script>

<template>
  <div class="sensitive banner">
    <strong>{{ t('发现 {n} 处疑似敏感信息', { n: findings.length }) }}</strong>
    <p class="small muted">{{ t('知识库里的内容会被检索出来给 Agent 和其他人看，密码、密钥一般不应该放进来。') }}</p>
    <ul>
      <li v-for="(f, i) in findings.slice(0, 8)" :key="i" class="small">
        {{ t('第 {line} 行 · {kind}：', { line: f.line, kind: f.kind }) }}<code>{{ f.preview }}</code>
      </li>
      <li v-if="findings.length > 8" class="small muted">{{ t('……还有 {v} 处', { v: findings.length - 8 }) }}</li>
    </ul>
    <div class="row">
      <button class="primary" :disabled="busy" @click="emit('choose', 'mask')">{{ t('打码后保存（推荐）') }}</button>
      <button :disabled="busy" @click="emit('choose', 'keep')">{{ t('原样保存') }}</button>
      <button class="plain" :disabled="busy" @click="emit('cancel')">{{ t('返回修改') }}</button>
    </div>
  </div>
</template>

<style scoped>
.sensitive { border-color: var(--color-empty); margin-top: 12px; }
.sensitive p { margin: 4px 0; }
ul { margin: 6px 0 10px; padding-left: 18px; }
code { font-size: 12px; overflow-wrap: anywhere; }
</style>
