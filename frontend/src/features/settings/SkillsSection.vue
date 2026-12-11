<!--
  设定 › 技能：运维人员写好的“某类问题的排查步骤”，Agent 遇到符合的问题时按步骤查。
  技能是全局的（所有项目环境共用），在哪些对话里生效按三层决定：
    1. 这里的开关：停用的技能任何对话都不用；
    2. 文件夹默认：在左侧会话文件夹上右键 → “默认技能”，文件夹里的会话都固定加载；
    3. 单个会话：在会话右上角“技能”里指定或排除。
  其余启用的技能由 Agent 按“适用场景”自己挑（自动匹配）。用到的技能会显示在答复的来源上方。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { deleteSkill, listSkills, switchSkill } from '../../api/endpoints'
import type { Skill } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { renderMarkdown } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import SkillEditor from '../skills/SkillEditor.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { skillHelp } from '../skills/help'

const skills = ref<Skill[]>([])
const error = ref('')
const editing = ref<Skill | null | undefined>(undefined) // undefined：没打开；null：新建
const expanded = ref<Record<number, boolean>>({})

async function load() {
  error.value = ''
  try {
    skills.value = (await listSkills()).skills
  } catch (e) {
    error.value = (e as Error).message
  }
}

async function toggle(skill: Skill, enabled: boolean) {
  try {
    const saved = await switchSkill(skill.id, enabled)
    skills.value = skills.value.map((s) => (s.id === saved.id ? saved : s))
    toast(t(enabled ? '技能「{name}」已启用' : '技能「{name}」已停用', { name: skill.name }))
  } catch (e) {
    toast((e as Error).message)
  }
}

async function remove(skill: Skill) {
  if (!window.confirm(t('删除技能「{name}」？文件夹和会话上对它的设置会一起删除，不能恢复。', { name: skill.name }))) return
  try {
    await deleteSkill(skill.id)
    skills.value = skills.value.filter((s) => s.id !== skill.id)
    toast(t('已删除'))
  } catch (e) {
    toast((e as Error).message)
  }
}

function onSaved(skill: Skill) {
  const exists = skills.value.some((s) => s.id === skill.id)
  skills.value = exists ? skills.value.map((s) => (s.id === skill.id ? skill : s)) : [...skills.value, skill]
  skills.value.sort((a, b) => a.name.localeCompare(b.name, 'zh'))
  toast(exists ? t('已保存') : t('已新建技能「{name}」', { name: skill.name }))
  editing.value = undefined
}

onMounted(load)
</script>

<template>
  <section>
    <div class="head">
      <h3>{{ t('技能') }}</h3>
      <HelpTip :text="skillHelp.page" :label="t('技能说明')" />
      <span class="spacer"></span>
      <button v-if="canOperate" class="primary" @click="editing = null"><Icon name="plus" :size="14" /> {{ t('新建技能') }}</button>
    </div>
    <p v-if="!canOperate" class="banner">{{ t('只读角色只能查看技能；新建、修改、开关需要运维或管理员角色。') }}</p>

    <details class="layers-box">
      <summary>{{ t('技能在哪些会话生效') }}</summary>
      <div class="layers card">
      <div class="layer"><b>{{ t('1 · 全局开关') }}</b><span class="muted small">{{ t('下面每个技能的开关。停用的技能任何对话都不用。') }}</span></div>
      <div class="layer"><b>{{ t('2 · 文件夹默认') }}</b><span class="muted small">{{ t('左侧会话文件夹上右键 →“默认技能”。文件夹里的会话都固定加载，新建的会话自动继承。') }}</span></div>
      <div class="layer"><b>{{ t('3 · 单个会话') }}</b><span class="muted small">{{ t('会话右上角“技能”：指定（固定加载）或排除。故障的调查会话也一样。') }}</span></div>
      <div class="layer"><b>{{ t('其余 · 自动匹配') }}</b><span class="muted small">{{ t('没被指定、也没被排除的启用技能，由 Agent 按适用场景自己挑。') }}</span></div>
      </div>
    </details>

    <p v-if="error" class="banner error">{{ error }}</p>
    <div v-if="!skills.length && !error" class="card empty-state">
      <p>{{ t('还没有技能。') }}</p>
      <p class="muted small">{{ t('例如把“Pod 反复重启怎么查”“磁盘满了怎么查”的经验写成技能，Agent 以后遇到同类问题就按这个步骤来。') }}</p>
    </div>

    <div v-for="skill in skills" :key="skill.id" class="card skill" :class="{ off: !skill.enabled }">
      <div class="skill-head">
        <button class="icon" :title="expanded[skill.id] ? t('收起步骤') : t('展开步骤')" @click="expanded[skill.id] = !expanded[skill.id]">
          <Icon :name="expanded[skill.id] ? 'chevron-down' : 'chevron-right'" :size="14" />
        </button>
        <div class="text" @click="expanded[skill.id] = !expanded[skill.id]">
          <div class="name">{{ skill.name }} <span v-if="!skill.enabled" class="badge">{{ t('已停用') }}</span></div>
          <div class="muted small">{{ t('适用场景：{description}', { description: skill.description }) }}</div>
        </div>
        <template v-if="canOperate">
          <button class="icon" :title="t('修改')" @click="editing = skill"><Icon name="edit" :size="15" /></button>
          <button class="icon danger" :title="t('删除')" @click="remove(skill)"><Icon name="trash" :size="15" /></button>
        </template>
        <Switch :model-value="skill.enabled" :disabled="!canOperate" :label="t('{name}开关', { name: skill.name })" @update:model-value="(v) => toggle(skill, v)" />
      </div>
      <div v-if="expanded[skill.id]" class="body">
        <div class="markdown" v-html="renderMarkdown(skill.content, `skill-${skill.id}`)"></div>
        <p class="muted small meta">
          {{ t('最后修改 {v}', { v: new Date(skill.updated_at).toLocaleString(dateLocale) }) }}<template v-if="skill.updated_by"> · {{ skill.updated_by }}</template>
        </p>
      </div>
    </div>

    <SkillEditor v-if="editing !== undefined" :skill="editing" @close="editing = undefined" @saved="onSaved" />
  </section>
</template>

<style scoped>
.head { display: flex; align-items: center; }
.head h3 { margin-bottom: 6px; }
.layers-box { margin: 10px 0 14px; font-size: 13px; }
.layers-box summary { cursor: pointer; color: var(--color-accent); width: fit-content; margin-bottom: 8px; }
.layers { display: grid; grid-template-columns: 1fr 1fr; gap: 10px 20px; padding: 12px 16px; margin-bottom: 16px; }
.layer { display: flex; flex-direction: column; gap: 2px; }
.layer b { font-size: 13px; font-weight: 500; }
.skill { margin-bottom: 10px; padding: 8px 14px 8px 8px; }
.skill.off .text { opacity: 0.6; }
.skill-head { display: flex; align-items: center; gap: 8px; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; cursor: pointer; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
.body { padding: 8px 6px 4px 36px; border-top: 1px solid var(--color-border); margin-top: 8px; }
.meta { margin: 10px 0 0; }
.empty-state { padding: 20px; text-align: center; }
.empty-state p { margin: 0 0 6px; }
</style>
