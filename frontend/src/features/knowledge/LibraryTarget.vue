<!--
  上传、新建文档弹窗顶部的“导入到哪个库”（docs/design/19）：
    - 写清楚是哪个项目、哪个环境的环境库，还是项目通用库；
    - 红色环境（用户在环境卡片上把色点选成红色，一般是生产）和通用库用醒目的颜色；
    - 放进通用库要勾选确认才能继续（v-model 是这个勾选）。
  不检查文件名、路径里的环境名（项目的环境不一定叫这些名字，提醒过于激进）。
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { KBLibrary, Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import type { EnvOption } from './folders'
import { isProduction, libraryName, libraryTarget } from './library'

const props = defineProps<{
  scope: Scope
  library: KBLibrary
  environments: EnvOption[]
  folderName: string
}>()
const ack = defineModel<boolean>({ default: false })

const common = computed(() => !props.library.environment)
const production = computed(() => isProduction(props.environments.find((e) => e.id === props.library.environment)))
const target = computed(() => libraryTarget(props.scope, props.library, props.environments))
</script>

<template>
  <div class="target" :class="{ common, production }">
    <div>
      {{ t('导入到：') }}<strong>{{ target }}</strong>
      <span class="where">{{ t('· 目录：{folderName}', { folderName }) }}</span>
    </div>
    <div v-if="common" class="small">{{ t('通用库的资料项目的所有环境都会查到。只跟一个环境有关的，请回到那个环境的环境库上传。') }}</div>
    <div v-else-if="production" class="small">{{ t('这个环境的色点是红色（一般是生产），只有这个环境查得到。') }}</div>
    <div v-else class="small">{{ t('只有这个环境查得到。要放进别的环境，先在左边栏切换环境。') }}</div>
  </div>
  <label v-if="common" class="check ack">
    <input v-model="ack" type="checkbox" />
    {{ t('确认这些资料对所有环境都适用，放进{v}', { v: libraryName('', environments) }) }}
  </label>
</template>

<style scoped>
/* 通用库用提醒色（琥珀）、红色环境用错误色（红）做浅底和边框，其余用强调色浅底。 */
.target { padding: 10px 12px; border-radius: var(--radius); background: var(--color-accent-soft); border: 1px solid var(--color-border); line-height: 1.7; }
.target.common { background: color-mix(in srgb, var(--color-empty) 12%, var(--color-surface)); border-color: var(--color-empty); }
.target.production { background: color-mix(in srgb, var(--color-error) 10%, var(--color-surface)); border-color: var(--color-error); }
.target.production strong { color: var(--color-error); }
.where { color: var(--color-text-muted); }
.ack { margin-top: 8px; font-weight: 500; }
</style>
