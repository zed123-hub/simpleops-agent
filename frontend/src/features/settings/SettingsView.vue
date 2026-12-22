<!--
  “设定”页面：从左下角头像菜单进入。左边一列分区，右边内容。设定里只放“全局和个人”的东西，
  和左侧栏选的环境无关（只对当前环境生效的 MCP、内置工具开关挪到了资源管理）：
    常用    上手检查（Agent 能不能用、还缺什么）、模型（对话模型、聊天图片理解模型）、用量
    Agent   技能、知识库（管理员：接自家的知识库平台）、并发与重试（管理员：同时回答几个、模型限流时自动重试几次）、
            联网资料（管理员：按版本查官方发布说明和漏洞）
    系统    通知（管理员：邮件、飞书、企业微信、钉钉等渠道）、用户管理（只有根账号）、数据库、操作日志（管理员）
  外观（浅色 / 深色 / 黑色）只在头像菜单里改；知识库自己的模型、检索参数在知识库平台里改。
  看不到的分区：没有权限的直接不显示（后端每个接口也会再查一次）。
  分区说明放在鼠标悬停提示里，左栏只占一行，内容区靠左、不居中；内容最大宽度随屏幕变宽（theme.css 的 --page-width）。
-->
<script setup lang="ts">
import { computed, watch } from 'vue'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { isAdmin, isRoot } from '../../shared/me'
import type { CheckTarget } from '../../shared/readiness'
import Icon from '../../shared/ui/Icon.vue'
import AuditSection from './AuditSection.vue'
import DatabaseSection from './DatabaseSection.vue'
import KnowledgePlatformSection from './KnowledgePlatformSection.vue'
import ModelSection from './ModelSection.vue'
import NotifySection from './NotifySection.vue'
import OnboardingSection from './OnboardingSection.vue'
import RuntimeSection from './RuntimeSection.vue'
import SkillsSection from './SkillsSection.vue'
import UsageSection from './UsageSection.vue'
import UsersSection from './UsersSection.vue'
import VendorDocsSection from './VendorDocsSection.vue'

export type SettingsSection = 'onboarding' | 'model' | 'usage' | 'skills' | 'knowledge' | 'runtime' | 'vendor' | 'notify' | 'users' | 'database' | 'audit'

const props = defineProps<{ section: SettingsSection; scope: Scope | null }>()
const emit = defineEmits<{
  'update:section': [value: SettingsSection]
  /** 上手检查里点了去别的页面（资源管理某一栏、知识库） */
  go: [target: CheckTarget]
  close: []
}>()

interface Item {
  id: SettingsSection
  label: string
  icon: string
  hint: string
  /** 谁能看到：不写就是所有人 */
  visible?: () => boolean
}
const groups: { label: string; items: Item[] }[] = [
  {
    label: t('常用'),
    items: [
      { id: 'onboarding', label: t('上手检查'), icon: 'check', hint: t('Agent 能不能用、还缺什么') },
      { id: 'model', label: t('模型'), icon: 'model', hint: t('对话模型、图片理解模型和各自的 API Key') },
      { id: 'usage', label: t('用量'), icon: 'chart', hint: t('各模型的 token 输入 / 输出') },
    ],
  },
  {
    label: 'Agent',
    items: [
      { id: 'skills', label: t('技能'), icon: 'book', hint: t('排查步骤') },
      { id: 'knowledge', label: t('知识库'), icon: 'database', hint: t('接自家的知识库平台 SimpleOps Knowledge'), visible: () => isAdmin.value },
      { id: 'runtime', label: t('并发与重试'), icon: 'settings', hint: t('同时回答几个、模型限流时自动重试几次'), visible: () => isAdmin.value },
      { id: 'vendor', label: t('联网资料'), icon: 'globe', hint: t('按实际版本查软件官方的发布说明和已知漏洞（默认关）'), visible: () => isAdmin.value },
    ],
  },
  {
    label: t('系统'),
    items: [
      { id: 'notify', label: t('通知'), icon: 'mail', hint: t('通知方式：网页提醒、邮件、飞书、企业微信、钉钉等'), visible: () => isAdmin.value },
      { id: 'users', label: t('用户管理'), icon: 'users', hint: t('账号和角色（只有根账号）'), visible: () => isRoot.value },
      { id: 'database', label: t('数据库'), icon: 'database', hint: t('版本、表结构、备份、更换地址'), visible: () => isAdmin.value },
      { id: 'audit', label: t('操作日志'), icon: 'edit', hint: t('谁在什么时候改了什么'), visible: () => isAdmin.value },
    ],
  },
]

const visibleGroups = computed(() =>
  groups.map((g) => ({ ...g, items: g.items.filter((i) => !i.visible || i.visible()) })).filter((g) => g.items.length > 0),
)
const current = computed(() => visibleGroups.value.flatMap((g) => g.items).find((i) => i.id === props.section))

// 没有权限的分区（例如换了账号）、旧版本留下的分区名，退回到“上手检查”
watch(
  () => [props.section, visibleGroups.value] as const,
  () => {
    if (!current.value) emit('update:section', 'onboarding')
  },
  { immediate: true },
)

/** 上手检查的链接：设定里的分区直接切换，别的页面交给外层 */
function go(target: CheckTarget) {
  if (target.page === 'settings') emit('update:section', target.section)
  else emit('go', target)
}
</script>

<template>
  <div class="settings">
    <nav class="sub-nav">
      <div class="nav-head">
        <button class="icon" :title="t('返回')" @click="emit('close')"><Icon name="arrow-left" :size="16" /></button>
        <h2>{{ t('设定') }}</h2>
      </div>
      <div v-for="g in visibleGroups" :key="g.label" class="group">
        <span class="group-label">{{ g.label }}</span>
        <button
          v-for="s in g.items"
          :key="s.id"
          class="nav-item"
          :class="{ active: section === s.id }"
          :title="s.hint"
          @click="emit('update:section', s.id)"
        >
          <Icon :name="s.icon" :size="15" />
          {{ s.label }}
        </button>
      </div>
    </nav>

    <div class="content">
      <div class="content-inner">
        <OnboardingSection v-if="section === 'onboarding'" :scope="scope" @go="go" />
        <ModelSection v-else-if="section === 'model'" />
        <UsageSection v-else-if="section === 'usage'" />
        <SkillsSection v-else-if="section === 'skills'" />
        <KnowledgePlatformSection v-else-if="section === 'knowledge'" />
        <RuntimeSection v-else-if="section === 'runtime'" />
        <VendorDocsSection v-else-if="section === 'vendor'" />
        <NotifySection v-else-if="section === 'notify'" @go="go" />
        <UsersSection v-else-if="section === 'users'" />
        <DatabaseSection v-else-if="section === 'database'" />
        <AuditSection v-else-if="section === 'audit'" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.settings { display: flex; min-height: 0; min-width: 0; }
.sub-nav { width: 184px; flex: none; display: flex; flex-direction: column; gap: 10px; padding: 16px 10px; border-right: 1px solid var(--color-border); overflow: auto; }
.nav-head { display: flex; align-items: center; gap: 4px; padding: 0 2px 2px; }
.nav-head h2 { margin: 0; font-size: 17px; }
.group { display: flex; flex-direction: column; gap: 1px; }
.group-label { font-size: 11.5px; color: var(--color-text-muted); padding: 4px 10px 3px; }
.nav-item { justify-content: flex-start; gap: 9px; border-color: transparent; padding: 6px 10px; color: var(--color-text); }
.nav-item.active { background: var(--color-surface-2); font-weight: 500; }
.nav-item.active :deep(.icon) { color: var(--color-accent); }
.content { flex: 1; min-width: 0; overflow: auto; padding: 20px 32px 40px; }
.content-inner { max-width: var(--page-width); }
.content :deep(h3) { margin-top: 0; font-size: 18px; }
@media (max-width: 860px) {
  .settings { flex-direction: column; }
  .sub-nav { width: auto; flex-direction: row; flex-wrap: wrap; border-right: none; border-bottom: 1px solid var(--color-border); overflow: visible; }
  .group { flex-direction: row; flex-wrap: wrap; }
  .group-label { display: none; }
  .content { padding: 16px; }
}
</style>
