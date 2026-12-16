<!--
  知识库平台 › 项目和库：每个项目一个通用库（项目的所有环境都查得到），每个环境一个环境库（只有这个环境查得到）。
  项目、环境的 ID 和 SimpleOps Agent 里的一样时，Agent 在那个环境里自动查对应的库（新装时两边都是 default，不用设置）。
  管理员可以新建、改名、选环境的色点颜色、删除；只读和运维只能看。色点和 Agent 里一样自己选，没选是灰色。改动写进平台的 libraries.json（和 Agent 资源登记同一种格式，只有项目和环境）。
  删除项目或环境不会删文档：文档还在数据库里，只是看不到；以后再建一个同样 ID 的项目或环境，文档就回来了。
-->
<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { changeKBLibraries, listKBProjects } from '../api/endpoints'
import type { KBProject } from '../api/types'
import { ENV_COLORS, envColorLabel, envColorOf } from '../shared/envColor'
import { t } from '../shared/i18n'
import { isAdmin } from '../shared/me'
import { toast } from '../shared/toast'
import HelpTip from '../shared/ui/HelpTip.vue'
import Icon from '../shared/ui/Icon.vue'
import Modal from '../shared/ui/Modal.vue'

const emit = defineEmits<{ changed: [] }>()

const projects = ref<KBProject[]>([])
const error = ref('')
const busy = ref(false)
const idPattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/

type Env = KBProject['environments'][number]
/** 弹窗：新建项目（带第一个环境）/ 改项目 / 新建环境 / 改环境 */
type Dialog =
  | { kind: 'project'; edit: KBProject | null }
  | { kind: 'env'; project: KBProject; edit: Env | null }
const dialog = ref<Dialog | null>(null)
const form = reactive({ id: '', name: '', description: '', envId: '', envName: '', timezone: 'UTC', color: 'gray' as string })
const problems = ref<string[]>([])

async function load() {
  try {
    projects.value = (await listKBProjects()).projects
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
}

/** 环境写回 libraries.json 的样子；色点选灰色等于没选，不写 color */
const envItem = (e: { id: string; name: string; timezone: string; color?: string }) => ({
  id: e.id, name: e.name, timezone: e.timezone || 'UTC', ...(e.color && e.color !== 'gray' ? { color: e.color } : {}), hosts: [], middlewares: [],
})
const projectItem = (p: KBProject, patch: Partial<KBProject> = {}) => {
  const next = { ...p, ...patch }
  return { id: next.id, name: next.name, ...(next.description ? { description: next.description } : {}), environments: next.environments.map(envItem) }
}

function openProject(edit: KBProject | null) {
  Object.assign(form, { id: edit?.id ?? '', name: edit?.name ?? '', description: edit?.description ?? '', envId: 'default', envName: t('默认环境'), timezone: 'UTC', color: 'gray' })
  problems.value = []
  dialog.value = { kind: 'project', edit }
}
function openEnv(project: KBProject, edit: Env | null) {
  Object.assign(form, { id: edit?.id ?? '', name: edit?.name ?? '', timezone: edit?.timezone ?? 'UTC', color: envColorOf(edit?.color) })
  problems.value = []
  dialog.value = { kind: 'env', project, edit }
}

async function run(change: Record<string, unknown>, done: string) {
  busy.value = true
  problems.value = []
  try {
    await changeKBLibraries(change)
    toast(done)
    dialog.value = null
    await load()
    emit('changed')
  } catch (e) {
    const err = e as Error & { problems?: string[] }
    problems.value = err.problems?.length ? err.problems : [err.message]
  } finally {
    busy.value = false
  }
}

function submit() {
  const d = dialog.value
  if (!d) return
  if (d.kind === 'project') {
    if (d.edit) {
      run({ op: 'update', kind: 'project', id: d.edit.id, item: projectItem(d.edit, { name: form.name.trim(), description: form.description.trim() }) }, t('已保存'))
      return
    }
    if (!idPattern.test(form.id.trim()) || !idPattern.test(form.envId.trim())) {
      problems.value = [t('ID 只能用英文、数字和 . _ -，以英文或数字开头')]
      return
    }
    const item = {
      id: form.id.trim(), name: form.name.trim() || form.id.trim(),
      ...(form.description.trim() ? { description: form.description.trim() } : {}),
      environments: [envItem({ id: form.envId.trim(), name: form.envName.trim() || form.envId.trim(), timezone: form.timezone.trim(), color: form.color })],
    }
    run({ op: 'add', kind: 'project', item }, t('已新建项目'))
    return
  }
  if (d.edit) {
    run({ op: 'update', kind: 'environment', project_id: d.project.id, id: d.edit.id, item: envItem({ ...d.edit, name: form.name.trim(), timezone: form.timezone.trim(), color: form.color }) }, t('已保存'))
    return
  }
  if (!idPattern.test(form.id.trim())) {
    problems.value = [t('ID 只能用英文、数字和 . _ -，以英文或数字开头')]
    return
  }
  run({ op: 'add', kind: 'environment', project_id: d.project.id, item: envItem({ id: form.id.trim(), name: form.name.trim() || form.id.trim(), timezone: form.timezone.trim(), color: form.color }) }, t('已新建环境'))
}

async function removeProject(p: KBProject) {
  if (projects.value.length <= 1) {
    toast(t('至少要留一个项目'))
    return
  }
  if (!window.confirm(t('删除项目“{name}”？它的通用库和各环境库里的文档不会删，只是看不到；以后再建 ID 为 {id} 的项目就回来了。', { name: p.name, id: p.id }))) return
  await run({ op: 'delete', kind: 'project', id: p.id }, t('已删除'))
}
async function removeEnv(p: KBProject, e: Env) {
  if (!window.confirm(t('删除环境“{name}”？这个环境库里的文档不会删，只是看不到；以后再建 ID 为 {id} 的环境就回来了。', { name: e.name, id: e.id }))) return
  await run({ op: 'delete', kind: 'environment', project_id: p.id, id: e.id }, t('已删除'))
}

onMounted(load)
</script>

<template>
  <div class="libraries">
    <div class="inner">
      <div class="head">
        <h2>{{ t('项目和库') }}</h2>
        <HelpTip :text="t('每个项目一个通用库（项目的所有环境都查得到），每个环境一个环境库（只有这个环境查得到）。\n项目、环境的 ID 和 SimpleOps Agent 里的一样时，Agent 在那个环境里自动查对应的库。新装时两边都是 default，不用设置。')" />
        <span class="spacer"></span>
        <button v-if="isAdmin" class="small" @click="openProject(null)"><Icon name="plus" :size="14" /> {{ t('新建项目') }}</button>
      </div>
      <p v-if="error" class="banner error">{{ error }}</p>

      <div v-for="p in projects" :key="p.id" class="card project">
        <div class="project-head">
          <Icon name="folder" :size="17" class="lead-icon" />
          <div class="text">
            <div class="name">{{ p.name }} <code class="muted small">{{ p.id }}</code></div>
            <div v-if="p.description" class="muted small">{{ p.description }}</div>
          </div>
          <template v-if="isAdmin">
            <button class="small plain" @click="openEnv(p, null)"><Icon name="plus" :size="13" /> {{ t('加环境') }}</button>
            <button class="icon" :title="t('编辑')" @click="openProject(p)"><Icon name="edit" :size="15" /></button>
            <button class="icon danger" :title="t('删除')" @click="removeProject(p)"><Icon name="trash" :size="15" /></button>
          </template>
        </div>
        <ul class="libs">
          <li><Icon name="book" :size="14" /> <span>{{ t('通用库') }}</span> <span class="muted small">{{ t('项目的所有环境都查得到') }}</span></li>
          <li v-for="e in p.environments" :key="e.id">
            <span class="env-dot" :class="envColorOf(e.color)" :title="envColorLabel[envColorOf(e.color)]"></span>
            <Icon name="book" :size="14" /> <span>{{ t('环境库：{name}', { name: e.name }) }}</span> <code class="muted small">{{ e.id }}</code>
            <span class="muted small">{{ e.timezone }}</span>
            <span class="spacer"></span>
            <template v-if="isAdmin">
              <button class="icon" :title="t('编辑')" @click="openEnv(p, e)"><Icon name="edit" :size="14" /></button>
              <button class="icon danger" :title="t('删除')" @click="removeEnv(p, e)"><Icon name="trash" :size="14" /></button>
            </template>
          </li>
        </ul>
      </div>
    </div>

    <Modal
      v-if="dialog"
      :title="dialog.kind === 'project' ? (dialog.edit ? t('编辑项目') : t('新建项目')) : dialog.edit ? t('编辑环境') : t('在 {name} 下加环境', { name: dialog.project.name })"
      width="480px"
      @close="dialog = null"
    >
      <label class="field">
        <span>ID <HelpTip :text="t('和 SimpleOps Agent 里的项目或环境 ID 一样，Agent 才会查这个库。只能用英文、数字和 . _ -，建好后不能改。')" /></span>
        <input v-model="form.id" class="mono" :disabled="!!dialog.edit" placeholder="default" />
      </label>
      <label class="field"><span>{{ t('名称') }}</span><input v-model="form.name" maxlength="64" /></label>
      <label v-if="dialog.kind === 'project'" class="field"><span>{{ t('说明') }}</span><input v-model="form.description" maxlength="200" /></label>
      <template v-if="dialog.kind === 'project' && !dialog.edit">
        <p class="muted small">{{ t('项目至少要有一个环境：') }}</p>
        <div class="grid">
          <label class="field"><span>{{ t('环境 ID') }}</span><input v-model="form.envId" class="mono" /></label>
          <label class="field"><span>{{ t('环境名称') }}</span><input v-model="form.envName" maxlength="64" /></label>
        </div>
      </template>
      <label v-if="dialog.kind === 'env' || !dialog.edit" class="field">
        <span>{{ t('时区') }}</span><input v-model="form.timezone" class="mono" placeholder="Asia/Shanghai" />
      </label>
      <div v-if="dialog.kind === 'env' || !dialog.edit" class="field">
        <span>{{ t('色点') }} <HelpTip :text="t('左上角选环境时名字前面的小圆点，用来一眼分清环境。红色一般给生产：往红色环境库上传时会醒目提醒。')" /></span>
        <div class="colors">
          <button
            v-for="c in ENV_COLORS"
            :key="c"
            type="button"
            class="swatch"
            :class="{ on: form.color === c }"
            :title="envColorLabel[c]"
            :aria-label="envColorLabel[c]"
            :aria-pressed="form.color === c"
            @click="form.color = c"
          ><span class="env-dot" :class="c"></span><span class="small">{{ envColorLabel[c] }}</span></button>
        </div>
      </div>
      <ul v-if="problems.length" class="error-text small"><li v-for="x in problems" :key="x">{{ x }}</li></ul>
      <template #footer>
        <button @click="dialog = null">{{ t('取消') }}</button>
        <button class="primary" :disabled="busy" @click="submit">{{ t('保存') }}</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.libraries { overflow: auto; }
.colors { display: flex; flex-wrap: wrap; gap: 6px; }
.swatch { display: inline-flex; align-items: center; gap: 5px; padding: 4px 9px; border-radius: 999px; }
.swatch.on { border-color: var(--color-accent); background: var(--color-accent-soft); }
.inner { max-width: var(--page-width, 960px); padding: 20px 24px; }
.head { display: flex; align-items: center; gap: 6px; margin-bottom: 14px; }
.head h2 { margin: 0; font-size: 18px; }
.project { padding: 12px 14px; margin-bottom: 12px; }
.project-head { display: flex; align-items: center; gap: 10px; }
.lead-icon { color: var(--color-text-muted); flex: none; }
.text { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.name { font-weight: 500; display: flex; align-items: center; gap: 8px; }
.libs { list-style: none; margin: 10px 0 0 27px; padding: 0; display: flex; flex-direction: column; gap: 4px; }
.libs li { display: flex; align-items: center; gap: 6px; min-height: 28px; }
.field { display: flex; flex-direction: column; gap: 4px; margin-bottom: 10px; }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 12px; }
.mono { font-family: var(--font-mono); }
</style>
