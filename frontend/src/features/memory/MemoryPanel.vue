<!--
  右侧面板的“记忆”页签：点开答复里记忆类的小字提示、或者 [M12] 引用标签时，在这里看详情。
    memory:12       一条记忆：内容、类型、用在哪些环境、怎么来的；可以标“这条不对”、删掉、固定
    memories:12,15  这次答复用到的几条记忆
    fold:会话:3     一次会话压缩：并进去几条、压缩前后约多少 token、那一次的摘要
    run:5           一次整理（每晚或手动）：新增、合并、推翻、降权了哪些，各自的原因
  记忆按人隔离、严格互不可见：只看得到自己的，管理员也看不到别人的（别人的记忆编号在这里显示成“不是你的记忆”）。记忆只是线索：现状照样现查，项目事实以知识库为准。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { deleteMemory, getMemory, getMemoryFold, getMemoryRun, markMemoryWrong, updateMemory } from '../../api/endpoints'
import type { ActivityRef, MemoryFold, MemoryRun, UserMemory } from '../../api/types'
import { t } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { formatTokens } from '../../shared/models'
import { currentScope, knownScopes } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import { actionLabels, kindLabels, memoryNav, runStatusLabels, sourceLabel, statusLabels } from './memory'

const props = defineProps<{ target?: ActivityRef; targetKey: number }>()

type View =
  | { kind: 'none' }
  | { kind: 'loading' }
  | { kind: 'error'; message: string }
  | { kind: 'memories'; list: { id: number; memory: UserMemory | null }[] }
  | { kind: 'fold'; fold: MemoryFold }
  | { kind: 'run'; run: MemoryRun }

const view = ref<View>({ kind: 'none' })
const busy = ref(false)
const projectId = computed(() => currentScope.value?.project_id ?? knownScopes.value[0]?.project_id ?? '')
const timezone = computed(() => currentScope.value?.timezone ?? 'Asia/Tokyo')

async function load() {
  const id = props.target?.id ?? ''
  const [what, rest = ''] = id.split(/:(.*)/s)
  try {
    if (what === 'memory' || what === 'memories') {
      const ids = rest.split(',').map(Number).filter((n) => n > 0)
      if (!ids.length) return void (view.value = { kind: 'none' })
      view.value = { kind: 'loading' }
      const results = await Promise.allSettled(ids.map((n) => getMemory(projectId.value, n)))
      view.value = {
        kind: 'memories',
        list: ids.map((n, i) => {
          const r = results[i]
          return { id: n, memory: r.status === 'fulfilled' ? r.value.memory : null }
        }),
      }
    } else if (what === 'fold') {
      const [conv, fold] = rest.split(':').map(Number)
      view.value = { kind: 'loading' }
      view.value = { kind: 'fold', fold: await getMemoryFold(conv, fold) }
    } else if (what === 'run') {
      view.value = { kind: 'loading' }
      view.value = { kind: 'run', run: await getMemoryRun(projectId.value, Number(rest)) }
    } else {
      view.value = { kind: 'none' }
    }
  } catch (err) {
    view.value = { kind: 'error', message: (err as Error).message }
  }
}
watch(() => props.targetKey, load, { immediate: true })

/** 用在哪些环境 */
function scopeText(m: UserMemory): string {
  return m.environment ? t('只在 {env} 环境用', { env: m.environment }) : t('所有环境都用')
}

/** 换掉列表里的一条（改过以后） */
function replace(m: UserMemory | null, id: number) {
  if (view.value.kind !== 'memories') return
  view.value = { kind: 'memories', list: view.value.list.map((x) => (x.id === id ? { ...x, memory: m } : x)) }
}

async function act(id: number, action: 'wrong' | 'delete' | 'pin' | 'unpin') {
  busy.value = true
  try {
    if (action === 'delete') {
      await deleteMemory(projectId.value, id)
      replace(null, id)
      toast(t('已删掉，以后不再用它'))
    } else if (action === 'wrong') {
      replace(await markMemoryWrong(projectId.value, id), id)
      toast(t('已标为不对，以后不再用它'))
    } else {
      replace(await updateMemory(projectId.value, id, { pinned: action === 'pin' }), id)
    }
  } catch (err) {
    toast((err as Error).message)
  } finally {
    busy.value = false
  }
}

const runCounts = (r: MemoryRun) =>
  [
    [t('新增'), r.added],
    [t('合并'), r.merged],
    [t('推翻'), r.overturned],
    [t('降权'), r.demoted],
    [t('证实'), r.confirmed],
    [t('被规则挡下'), r.dropped],
  ].filter(([, n]) => Number(n) > 0) as [string, number][]
</script>

<template>
  <div class="memory-panel">
    <p class="intro muted small">
      {{ t('个人记忆只属于你自己，用来让回答更合你的习惯。它只是你说过的线索：现状照样现查，项目事实以知识库为准。') }}
      <button class="plain small link" @click="memoryNav.open()">{{ t('去我的记忆') }}</button>
    </p>

    <p v-if="view.kind === 'loading'" class="muted">{{ t('加载中…') }}</p>
    <p v-else-if="view.kind === 'error'" class="error-text">{{ view.message }}</p>

    <template v-else-if="view.kind === 'memories'">
      <article v-for="item in view.list" :key="item.id" class="card">
        <template v-if="item.memory">
          <header>
            <span class="tag">M{{ item.id }}</span>
            <span class="tag">{{ kindLabels[item.memory.kind] ?? item.memory.kind }}</span>
            <span class="tag" :class="item.memory.status">{{ statusLabels[item.memory.status] ?? item.memory.status }}</span>
            <span v-if="item.memory.pinned" class="tag">{{ t('固定') }}</span>
          </header>
          <p class="content">{{ item.memory.content }}</p>
          <dl>
            <dt>{{ t('用在') }}</dt><dd>{{ scopeText(item.memory) }}</dd>
            <dt>{{ t('来历') }}</dt><dd>{{ sourceLabel(item.memory) }}</dd>
            <dt>{{ t('记下于') }}</dt><dd>{{ formatTime(item.memory.created_at, timezone) }}</dd>
            <dt>{{ t('最后证实') }}</dt><dd>{{ formatTime(item.memory.confirmed_at, timezone) }}</dd>
            <template v-if="item.memory.status_reason"><dt>{{ t('原因') }}</dt><dd>{{ item.memory.status_reason }}</dd></template>
          </dl>
          <div class="actions">
            <button class="small" :disabled="busy" @click="act(item.id, item.memory.pinned ? 'unpin' : 'pin')">
              {{ item.memory.pinned ? t('取消固定') : t('固定') }}
            </button>
            <button v-if="item.memory.status !== 'overturned'" class="small" :disabled="busy" @click="act(item.id, 'wrong')">{{ t('这条不对') }}</button>
            <button class="small danger" :disabled="busy" @click="act(item.id, 'delete')"><Icon name="trash" :size="13" /> {{ t('删掉') }}</button>
          </div>
        </template>
        <p v-else class="muted">{{ t('M{id} 已经删掉了（或者不是你的记忆）', { id: item.id }) }}</p>
      </article>
    </template>

    <article v-else-if="view.kind === 'fold'" class="card">
      <header><Icon name="memory" :size="14" /> <strong>{{ t('压缩了前面的对话') }}</strong></header>
      <p class="muted small">
        {{ t('较早的 {n} 条消息并进了摘要：约 {before} tokens → {after} tokens（{time}）。之后提问时，Agent 读到的是这份摘要加上最近的原话；原消息仍然完整保留在会话里。', { n: view.fold.folded, before: formatTokens(view.fold.tokens_before), after: formatTokens(view.fold.tokens_after), time: formatTime(view.fold.created_at, timezone) }) }}
      </p>
      <pre class="summary">{{ view.fold.summary }}</pre>
    </article>

    <article v-else-if="view.kind === 'run'" class="card">
      <header>
        <Icon name="memory" :size="14" />
        <strong>{{ view.run.trigger === 'manual' ? t('手动整理') : t('每晚整理') }}</strong>
        <span class="muted small">{{ formatTime(view.run.started_at, timezone) }} · {{ runStatusLabels[view.run.status] ?? view.run.status }}</span>
      </header>
      <p class="muted small">
        {{ t('读了 {m} 份材料，调用模型 {c} 次，输入 {i} · 输出 {o} tokens（{model}）', { m: view.run.materials, c: view.run.calls, i: formatTokens(view.run.input_tokens), o: formatTokens(view.run.output_tokens), model: view.run.model || '-' }) }}
      </p>
      <p v-if="runCounts(view.run).length" class="counts">
        <span v-for="[label, n] in runCounts(view.run)" :key="label" class="tag">{{ label }} {{ n }}</span>
      </p>
      <p v-if="view.run.error" class="error-text small">{{ view.run.error }}</p>
      <ol class="details">
        <li v-for="(d, i) in view.run.details ?? []" :key="i">
          <span class="tag" :class="d.action">{{ actionLabels[d.action] ?? d.action }}</span>
          <span v-if="d.memory_id" class="muted">M{{ d.memory_id }}</span>
          <span v-if="d.content" class="content">{{ d.content }}</span>
          <div v-if="d.reason" class="muted small">{{ d.reason }}</div>
          <div v-if="d.sources?.length" class="muted small">{{ t('依据：{v}', { v: d.sources.join(' · ') }) }}</div>
        </li>
      </ol>
    </article>

    <p v-else class="muted small">{{ t('点答复里记忆类的小字提示（↪ 记住了、用到 N 条记忆、压缩了前面的对话……）或 [M] 引用，在这里看详情。') }}</p>
  </div>
</template>

<style scoped>
.memory-panel { padding: 12px 14px; overflow: auto; height: 100%; box-sizing: border-box; }
.intro { line-height: 1.6; margin: 0 0 12px; }
.link { padding: 0 2px; color: var(--color-accent); }
.card { border: 1px solid var(--color-border); border-radius: var(--radius); padding: 10px 12px; margin-bottom: 10px; background: var(--color-surface); }
.card header { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; margin-bottom: 6px; }
.tag { display: inline-block; padding: 0 7px; border-radius: 999px; font-size: 11.5px; background: var(--color-surface-2); border: 1px solid var(--color-border); color: var(--color-text-muted); }
.tag.overturned, .tag.drop, .tag.rejected { color: var(--color-error, #c0392b); }
.tag.candidate { color: var(--color-empty); }
.content { white-space: pre-wrap; word-break: break-word; margin: 4px 0 8px; line-height: 1.6; }
dl { display: grid; grid-template-columns: auto 1fr; gap: 2px 10px; margin: 0; font-size: 12.5px; }
dt { color: var(--color-text-muted); }
dd { margin: 0; }
.actions { display: flex; gap: 6px; margin-top: 10px; flex-wrap: wrap; }
.summary { white-space: pre-wrap; word-break: break-word; font-family: inherit; font-size: 13.5px; line-height: 1.7; background: var(--color-surface-2); border-radius: var(--radius); padding: 10px 12px; margin: 8px 0 0; }
.counts { display: flex; flex-wrap: wrap; gap: 6px; margin: 6px 0; }
.details { padding-left: 18px; margin: 8px 0 0; display: flex; flex-direction: column; gap: 8px; font-size: 13px; }
.details .content { margin: 0 0 0 4px; }
</style>
