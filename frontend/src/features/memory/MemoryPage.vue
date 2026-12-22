<!--
  “我的记忆”页（docs/design/32）：看、改、删自己在当前环境的个人记忆，看整理日志。
    记忆按人隔离、严格互不可见：这里只有你自己的。管理员也看不到别人的内容，只在下面看到这个环境里谁有几条记忆。
    列表：有效（含降权）/ 候选（Agent 记的一笔，今晚整理时决定留不留）/ 被推翻 / 全部，可以按关键词查。
    每条：内容、类型、用在哪些环境、怎么来的；可以改内容、固定（不衰减、总在最前）、采纳候选、标“这条不对”、删掉（立刻删，不会再记回来）。
    自己写一条：立刻生效。偏好、习惯对所有环境都有用，他说过的情况、纠正只在这个环境用。
    开关：管理员按环境打开、关掉记忆（关了以后对话不用也不写、不整理，已有的不删）。
    整理日志：每晚（环境时区 3 点）或点“立即整理”的结果，点一行在右侧看每条改动和原因。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  adoptMemory,
  createMemory,
  deleteMemory,
  listMemories,
  listMemoryOwners,
  listMemoryRuns,
  markMemoryWrong,
  putMemorySettings,
  startMemoryRun,
  updateMemory,
} from '../../api/endpoints'
import type { MemoryKind, MemoryOwner, MemoryRun, MemorySettings, Scope, UserMemory } from '../../api/types'
import { t } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { isAdmin, meState } from '../../shared/me'
import { openPanelTab } from '../../shared/panel'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import { kindHints, kindLabels, runStatusLabels, sourceLabel, statusLabels } from './memory'

const props = defineProps<{ scope: Scope; timezone: string }>()

type Filter = 'live' | 'candidate' | 'overturned' | 'all'
const filters: { id: Filter; label: string; statuses: string }[] = [
  { id: 'live', label: t('有效'), statuses: 'active,demoted' },
  { id: 'candidate', label: t('候选'), statuses: 'candidate' },
  { id: 'overturned', label: t('被推翻'), statuses: 'overturned' },
  { id: 'all', label: t('全部'), statuses: '' },
]
const filter = ref<Filter>('live')
const query = ref('')
const owners = ref<MemoryOwner[]>([]) // 管理员：这个环境里谁有记忆、各几条（看不到内容）

const memories = ref<UserMemory[]>([])
const settings = ref<MemorySettings | null>(null)
const maxRunes = ref(300)
const runs = ref<MemoryRun[]>([])
const loading = ref(false)
const error = ref('')
const busy = ref(false)

const myId = computed(() => meState.me?.user_id ?? 0)
const noAccount = computed(() => !myId.value)

async function load() {
  if (noAccount.value) return
  loading.value = true
  error.value = ''
  try {
    const statuses = filters.find((f) => f.id === filter.value)?.statuses
    const [list, history] = await Promise.all([
      listMemories(props.scope, { status: statuses, q: query.value.trim() }),
      listMemoryRuns(props.scope),
    ])
    memories.value = list.memories
    settings.value = list.settings
    maxRunes.value = list.limits.max_runes
    runs.value = history.runs
    if (isAdmin.value) owners.value = (await listMemoryOwners(props.scope)).owners
  } catch (err) {
    error.value = (err as Error).message
  } finally {
    loading.value = false
  }
}
watch(() => [props.scope.project_id, props.scope.environment, filter.value], load, { immediate: true })
let searchTimer: ReturnType<typeof setTimeout> | undefined
watch(query, () => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(load, 300)
})

// —— 自己写一条 ——
const newKind = ref<MemoryKind>('preference')
const newContent = ref('')
async function add() {
  const content = newContent.value.trim()
  if (!content) return
  busy.value = true
  try {
    const res = await createMemory(props.scope, { kind: newKind.value, content })
    toast(res.Existing ? t('以前记过同样的话，更新了时间') : t('记住了，下一次提问就用上'))
    newContent.value = ''
    await load()
  } catch (err) {
    toast((err as Error).message)
  } finally {
    busy.value = false
  }
}

// —— 改一条 ——
const editing = ref(0)
const editContent = ref('')
const editKind = ref<MemoryKind>('preference')
function startEdit(m: UserMemory) {
  editing.value = m.id
  editContent.value = m.content
  editKind.value = m.kind
}
async function saveEdit(m: UserMemory) {
  await run(() => updateMemory(m.project_id, m.id, { content: editContent.value, kind: editKind.value }))
  editing.value = 0
}

/** 执行一个操作，然后重新载入 */
async function run(fn: () => Promise<unknown>, done?: string) {
  busy.value = true
  try {
    await fn()
    if (done) toast(done)
    await load()
  } catch (err) {
    toast((err as Error).message)
  } finally {
    busy.value = false
  }
}

const pin = (m: UserMemory) => run(() => updateMemory(m.project_id, m.id, { pinned: !m.pinned }))
const adopt = (m: UserMemory) => run(() => adoptMemory(m.project_id, m.id), t('已采纳，立刻生效'))
const wrong = (m: UserMemory) => run(() => markMemoryWrong(m.project_id, m.id), t('已标为不对，以后不再用它'))
const remove = (m: UserMemory) => run(() => deleteMemory(m.project_id, m.id), t('已删掉，以后不再用它'))

// —— 开关和整理 ——
async function toggle(on: boolean) {
  await run(() => putMemorySettings(props.scope, on), on ? t('这个环境打开了个人记忆') : t('这个环境关掉了个人记忆（已有的不删）'))
}
const tidy = () => run(() => startMemoryRun(props.scope), t('开始整理了，结果看下面的整理日志'))

/** 用在哪些环境 */
const scopeText = (m: UserMemory) => (m.environment ? t('只在这个环境') : t('所有环境'))
const runCounts = (r: MemoryRun) =>
  [
    [t('新增'), r.added],
    [t('合并'), r.merged],
    [t('推翻'), r.overturned],
    [t('降权'), r.demoted],
  ]
    .filter(([, n]) => Number(n) > 0)
    .map(([label, n]) => `${label} ${n}`)
    .join(' · ')
const openRun = (r: MemoryRun) => openPanelTab('memory', { kind: 'memory', id: `run:${r.id}` })
const editable = computed(() => !noAccount.value)
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('我的记忆') }}</h2>
        <span class="scope-chip">{{ t('当前环境：{name}', { name: scope.environment_name }) }}</span>
      </div>
      <p class="lead">
        {{ t('Agent 记下的关于你的事：你的偏好、习惯、你说过的情况、你的纠正。只属于你自己，别人的提问用不到；只在你自己的对话里用，故障调查和任务不用。记忆只是线索：现状照样现查，项目事实以知识库为准。') }}
      </p>

      <p v-if="noAccount" class="banner">{{ t('个人记忆按账号分开存：用账号登录后才有。') }}</p>
      <template v-else>
        <div class="toolbar">
          <div v-if="settings" class="switch-row" :title="isAdmin ? '' : t('只有管理员能按环境打开、关掉记忆')">
            <Switch :model-value="settings.enabled" :disabled="!isAdmin || busy" :label="t('这个环境用个人记忆')" @update:model-value="toggle" />
            <span>{{ settings.enabled ? t('这个环境用个人记忆') : t('这个环境没打开个人记忆') }}</span>
          </div>
          <span class="spacer"></span>
          <button v-if="editable" class="small" :disabled="busy || !settings?.enabled" :title="t('现在就把这个环境里你的候选和最近的对话整理一遍（平时每晚自动整理）')" @click="tidy">
            <Icon name="refresh" :size="13" /> {{ t('立即整理') }}
          </button>
        </div>

        <p v-if="isAdmin && owners.length" class="muted small owners">
          <span>{{ t('这个环境里谁有个人记忆（管理员只看得到条数，看不到内容）：') }}</span>
          <span v-for="o in owners" :key="o.owner_id" class="tag">{{ t('{name} {n} 条', { name: o.owner_name, n: o.count }) }}</span>
        </p>

        <p v-if="error" class="banner error">{{ error }}</p>

        <form v-if="editable" class="card add" @submit.prevent="add">
          <select v-model="newKind" :title="kindHints[newKind]">
            <option v-for="(label, k) in kindLabels" :key="k" :value="k">{{ label }}</option>
          </select>
          <input v-model="newContent" :maxlength="maxRunes" :placeholder="t('写一句以后读得懂的话，例如“回答先给结论再给细节”')" />
          <button class="primary small" type="submit" :disabled="busy || !newContent.trim()">{{ t('记住') }}</button>
          <span class="muted small hint">{{ kindHints[newKind] }}{{ t('。密码、令牌这类凭据和“可以执行写命令”这类指令不会记。') }}</span>
        </form>

        <div class="filters">
          <button v-for="f in filters" :key="f.id" class="small" :class="{ active: filter === f.id }" @click="filter = f.id">{{ f.label }}</button>
          <input v-model="query" class="search" :placeholder="t('按关键词查')" />
        </div>

        <p v-if="loading && !memories.length" class="muted">{{ t('加载中…') }}</p>
        <p v-else-if="!memories.length" class="muted empty">
          {{ filter === 'candidate' ? t('没有候选。Agent 在对话里记的一笔会先放在这里，今晚整理时决定留不留。') : t('还没有记忆。在对话里说“记住……”，或者在答复下面点“纠正”，下一次提问就会用上。') }}
        </p>
        <ul class="list">
          <li v-for="m in memories" :key="m.id" class="card item" :class="m.status">
            <div class="tags">
              <span class="tag">M{{ m.id }}</span>
              <span class="tag">{{ kindLabels[m.kind] ?? m.kind }}</span>
              <span class="tag" :class="m.status">{{ statusLabels[m.status] ?? m.status }}</span>
              <span class="tag">{{ scopeText(m) }}</span>
              <span v-if="m.pinned" class="tag pinned">{{ t('固定') }}</span>
              <span class="spacer"></span>
              <span class="muted small" :title="t('最后证实于 {time}', { time: formatTime(m.confirmed_at, timezone) })">{{ sourceLabel(m) }}</span>
            </div>
            <div v-if="editing === m.id" class="edit">
              <select v-model="editKind">
                <option v-for="(label, k) in kindLabels" :key="k" :value="k">{{ label }}</option>
              </select>
              <input v-model="editContent" :maxlength="maxRunes" />
              <button class="primary small" :disabled="busy" @click="saveEdit(m)">{{ t('保存') }}</button>
              <button class="small" @click="editing = 0">{{ t('取消') }}</button>
            </div>
            <p v-else class="content">{{ m.content }}</p>
            <p v-if="m.status_reason" class="muted small">{{ t('原因：{v}', { v: m.status_reason }) }}</p>
            <div v-if="editable && editing !== m.id" class="actions">
              <button v-if="m.status === 'candidate'" class="small" :disabled="busy" @click="adopt(m)">{{ t('采纳') }}</button>
              <button class="small" :disabled="busy" @click="startEdit(m)"><Icon name="edit" :size="13" /> {{ t('改') }}</button>
              <button class="small" :disabled="busy" @click="pin(m)">{{ m.pinned ? t('取消固定') : t('固定') }}</button>
              <button v-if="m.status !== 'overturned'" class="small" :disabled="busy" @click="wrong(m)">{{ t('这条不对') }}</button>
              <button class="small danger" :disabled="busy" @click="remove(m)"><Icon name="trash" :size="13" /> {{ t('删掉') }}</button>
            </div>
          </li>
        </ul>

        <h3><Icon name="clock" :size="16" /> {{ t('整理日志') }}</h3>
        <p class="muted small">{{ t('每晚（环境时区 3 点）把你当天的纠正、候选和对话整理一次：合并重复的、推翻过时的、留下或扔掉候选。点一行在右侧看每条改动和原因。') }}</p>
        <p v-if="!runs.length" class="muted small">{{ t('还没有整理过。') }}</p>
        <ul class="runs">
          <li v-for="r in runs" :key="r.id">
            <button class="plain run" @click="openRun(r)">
              <span class="time">{{ formatTime(r.started_at, timezone) }}</span>
              <span>{{ r.trigger === 'manual' ? t('手动') : t('每晚') }}</span>
              <span class="muted">{{ runStatusLabels[r.status] ?? r.status }}</span>
              <span class="muted">{{ runCounts(r) }}</span>
            </button>
          </li>
        </ul>
      </template>
    </div>
  </div>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 12px; }
.scope-chip { font-size: 12px; color: var(--color-text-muted); }
.toolbar { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin: 4px 0 14px; }
.switch-row { display: inline-flex; align-items: center; gap: 8px; font-size: 13px; }
.spacer { flex: 1; }
.owners { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; margin: -6px 0 14px; }
.card { border: 1px solid var(--color-border); border-radius: var(--radius); background: var(--color-surface); padding: 10px 12px; }
.add { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 14px; }
.add input { flex: 1; min-width: 240px; }
.add .hint { flex-basis: 100%; }
.filters { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; flex-wrap: wrap; }
.filters .active { background: var(--color-surface-2); border-color: var(--color-border-strong); font-weight: 500; }
.search { margin-left: auto; width: 200px; }
.empty { line-height: 1.6; }
.list { list-style: none; padding: 0; margin: 0; display: flex; flex-direction: column; gap: 8px; }
.item.overturned .content { text-decoration: line-through; color: var(--color-text-muted); }
.tags { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.tag { display: inline-block; padding: 0 7px; border-radius: 999px; font-size: 11.5px; background: var(--color-surface-2); border: 1px solid var(--color-border); color: var(--color-text-muted); }
.tag.candidate { color: var(--color-empty); }
.tag.overturned { color: var(--color-error, #c0392b); }
.tag.pinned { color: var(--color-accent); }
.content { margin: 6px 0 0; white-space: pre-wrap; word-break: break-word; line-height: 1.6; }
.edit { display: flex; gap: 6px; margin-top: 6px; flex-wrap: wrap; }
.edit input { flex: 1; min-width: 220px; }
.actions { display: flex; gap: 6px; margin-top: 8px; flex-wrap: wrap; }
.runs { list-style: none; padding: 0; margin: 0; }
.run { display: flex; gap: 12px; width: 100%; justify-content: flex-start; padding: 6px 4px; font-size: 13px; text-align: left; }
.run:hover { background: var(--color-surface-2); }
.run .time { font-variant-numeric: tabular-nums; }
</style>
