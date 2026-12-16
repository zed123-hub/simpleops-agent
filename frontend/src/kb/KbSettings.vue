<!--
  知识库平台 › 设定：左边一列分区，右边内容。
    模型（管理员看能改，别人只看）：向量模型、重排模型、图片理解模型（读知识库里的图片）
    接口令牌（管理员）：给 SimpleOps Agent、别的 Agent 或工具用
    用量：各模型的 token
    用户管理（只有根账号）、数据库（管理员）、操作日志（管理员）
  知识库的检索参数在“知识库”页的“设置”标签。
-->
<script setup lang="ts">
import { computed, watch } from 'vue'
import { t } from '../shared/i18n'
import { isAdmin, isRoot } from '../shared/me'
import Icon from '../shared/ui/Icon.vue'
import AuditSection from '../features/settings/AuditSection.vue'
import DatabaseSection from '../features/settings/DatabaseSection.vue'
import KnowledgeModels from '../features/settings/KnowledgeModels.vue'
import UsageSection from '../features/settings/UsageSection.vue'
import UsersSection from '../features/settings/UsersSection.vue'
import TokensSection from './TokensSection.vue'

export type KbSection = 'model' | 'tokens' | 'usage' | 'users' | 'database' | 'audit'

const props = defineProps<{ section: KbSection; publicURL: string }>()
const emit = defineEmits<{ 'update:section': [value: KbSection]; close: [] }>()

const items: { id: KbSection; label: string; icon: string; hint: string; visible?: () => boolean }[] = [
  { id: 'model', label: t('模型'), icon: 'model', hint: t('向量、重排、图片理解模型和各自的 API Key') },
  { id: 'tokens', label: t('接口令牌'), icon: 'key', hint: t('给 SimpleOps Agent、别的 Agent 或工具用'), visible: () => isAdmin.value },
  { id: 'usage', label: t('用量'), icon: 'chart', hint: t('各模型的 token 输入 / 输出') },
  { id: 'users', label: t('用户管理'), icon: 'users', hint: t('账号和角色（只有根账号）'), visible: () => isRoot.value },
  { id: 'database', label: t('数据库'), icon: 'database', hint: t('版本、表结构、备份'), visible: () => isAdmin.value },
  { id: 'audit', label: t('操作日志'), icon: 'edit', hint: t('谁在什么时候改了什么'), visible: () => isAdmin.value },
]
const visible = computed(() => items.filter((i) => !i.visible || i.visible()))
watch(
  () => [props.section, visible.value] as const,
  () => {
    if (!visible.value.some((i) => i.id === props.section)) emit('update:section', 'model')
  },
  { immediate: true },
)
</script>

<template>
  <div class="settings">
    <nav class="sub-nav">
      <div class="nav-head">
        <button class="icon" :title="t('返回')" @click="emit('close')"><Icon name="arrow-left" :size="16" /></button>
        <h2>{{ t('设定') }}</h2>
      </div>
      <button
        v-for="s in visible"
        :key="s.id"
        class="nav-item"
        :class="{ active: section === s.id }"
        :title="s.hint"
        @click="emit('update:section', s.id)"
      >
        <Icon :name="s.icon" :size="15" /> {{ s.label }}
      </button>
    </nav>
    <div class="content">
      <div class="content-inner">
        <section v-if="section === 'model'">
          <h3>{{ t('模型') }}</h3>
          <KnowledgeModels />
        </section>
        <TokensSection v-else-if="section === 'tokens'" :public-u-r-l="publicURL" />
        <UsageSection v-else-if="section === 'usage'" />
        <UsersSection v-else-if="section === 'users'" />
        <DatabaseSection v-else-if="section === 'database'" />
        <AuditSection v-else-if="section === 'audit'" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.settings { display: flex; min-height: 0; min-width: 0; }
.sub-nav { width: 184px; flex: none; display: flex; flex-direction: column; gap: 1px; padding: 16px 10px; border-right: 1px solid var(--color-border); overflow: auto; }
.nav-head { display: flex; align-items: center; gap: 4px; padding: 0 2px 10px; }
.nav-head h2 { margin: 0; font-size: 17px; }
.nav-item { justify-content: flex-start; gap: 9px; border-color: transparent; padding: 6px 10px; color: var(--color-text); }
.nav-item.active { background: var(--color-surface-2); font-weight: 500; }
.nav-item.active :deep(.icon) { color: var(--color-accent); }
.content { flex: 1; min-width: 0; overflow: auto; padding: 20px 32px 40px; }
.content-inner { max-width: var(--page-width); }
.content :deep(h3) { margin-top: 0; font-size: 18px; }
@media (max-width: 860px) {
  .settings { flex-direction: column; }
  .sub-nav { width: auto; flex-direction: row; flex-wrap: wrap; border-right: none; border-bottom: 1px solid var(--color-border); overflow: visible; }
  .content { padding: 16px; }
}
</style>
