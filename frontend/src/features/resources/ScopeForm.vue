<!--
  项目和环境的表单（资源管理“新增环境”“编辑环境”“编辑项目”；JSON 留作高级模式，两边可以来回切）。
    项目：名字、说明。ID 只显示不能改——一套 SimpleOps Agent 只管一个项目，建好后只能改名字和描述。
    环境：名字、ID（新增时填，之后不能改）、时区、色点、说明、没人提问时的答复语言、
          “不允许别的环境来查”（默认可以跨环境查看，凭据和写入仍然各管各的）。
  父组件保存时调用 build() 拿到登记 JSON。表单不管的字段（服务器、中间件、MCP、告警来源等）原样保留。
-->
<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { t } from '../../shared/i18n'
import { ENV_COLORS, envColorLabel, envColorOf } from '../../shared/envColor'
import HelpTip from '../../shared/ui/HelpTip.vue'

const props = defineProps<{
  kind: 'project' | 'environment'
  mode: 'add' | 'update'
  initial?: Record<string, unknown>
  /** 新增环境时的默认时区（当前环境的） */
  defaultTimezone?: string
  /** 已有的环境 ID（新增时查重） */
  takenIds?: string[]
}>()

const ID_PATTERN = /^[a-z0-9][a-z0-9._-]{0,62}$/
const KNOWN = ['id', 'name', 'description', 'timezone', 'color', 'answer_language', 'isolated']

const init = props.initial ?? {}
const form = reactive({
  id: String(init.id ?? ''),
  name: String(init.name ?? ''),
  description: String(init.description ?? ''),
  timezone: String(init.timezone ?? props.defaultTimezone ?? Intl.DateTimeFormat().resolvedOptions().timeZone ?? 'UTC'),
  color: envColorOf(init.color as string | undefined) as string,
  answerLanguage: String(init.answer_language ?? ''),
  isolated: init.isolated === true,
})
/** 表单不管的字段：原样带回去 */
const extra: Record<string, unknown> = Object.fromEntries(Object.entries(init).filter(([k]) => !KNOWN.includes(k)))
const idTouched = ref(props.mode === 'update')

/** 浏览器认识的全部时区（给输入框做候选；老浏览器没有就只能手填） */
const timezones: string[] = (() => {
  try {
    return (Intl as unknown as { supportedValuesOf?: (key: string) => string[] }).supportedValuesOf?.('timeZone') ?? []
  } catch {
    return []
  }
})()

/** 名字里的英文和数字拼成 ID 建议（中文名字拼不出来就留空让人填） */
function suggestId(name: string) {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+|-+$/g, '')
    .slice(0, 63)
}
function onName() {
  if (props.kind === 'environment' && props.mode === 'add' && !idTouched.value) form.id = suggestId(form.name)
}

const problems = computed(() => {
  const list: string[] = []
  if (!form.name.trim()) list.push(t('名字不能空'))
  if (props.kind === 'environment') {
    if (!ID_PATTERN.test(form.id)) list.push(t('ID 只能用小写字母、数字和 . _ -，以字母或数字开头'))
    else if (props.mode === 'add' && props.takenIds?.includes(form.id)) list.push(t('ID {id} 已经有了', { id: form.id }))
    if (!form.timezone.trim()) list.push(t('时区不能空'))
    else if (timezones.length && !timezones.includes(form.timezone.trim()) && form.timezone.trim() !== 'UTC') list.push(t('时区“{tz}”浏览器不认识，确认是 IANA 时区名（例如 Asia/Tokyo）', { tz: form.timezone.trim() }))
  }
  return list
})

/** 组装登记 JSON */
function build(): Record<string, unknown> {
  const item: Record<string, unknown> = { ...extra, id: form.id.trim(), name: form.name.trim() }
  if (form.description.trim()) item.description = form.description.trim()
  if (props.kind === 'environment') {
    item.timezone = form.timezone.trim()
    if (form.color !== 'gray') item.color = form.color
    if (form.answerLanguage) item.answer_language = form.answerLanguage
    if (form.isolated) item.isolated = true
    if (!Array.isArray(item.hosts)) item.hosts = []
    if (!Array.isArray(item.middlewares)) item.middlewares = []
  }
  return item
}

defineExpose({ build, problems })
</script>

<template>
  <div class="scope-form">
    <div class="grid">
      <label class="field">
        <span>{{ kind === 'project' ? t('项目名字') : t('环境名字') }}</span>
        <input v-model="form.name" maxlength="60" :placeholder="kind === 'project' ? t('例如 电商平台') : t('例如 生产环境')" @input="onName" />
      </label>
      <label class="field">
        <span>ID <HelpTip :text="kind === 'project' ? t('项目 ID 在安装时就定了，会话、任务、操作日志都用它指向项目，不能改。') : t('环境 ID 建好后不能改：会话、任务、证据都用它指向环境。只能用小写字母、数字和 . _ -。')" /></span>
        <input v-model="form.id" :disabled="mode === 'update' || kind === 'project'" maxlength="63" :placeholder="t('例如 prod')" @input="idTouched = true" />
      </label>
    </div>

    <template v-if="kind === 'environment'">
      <div class="grid">
        <label class="field">
          <span>{{ t('时区') }} <HelpTip :text="t('Agent 理解“昨天下午三点”、显示查询时间都按这个时区。')" /></span>
          <input v-model="form.timezone" list="scope-form-timezones" autocomplete="off" placeholder="Asia/Tokyo" />
          <datalist id="scope-form-timezones"><option v-for="tz in timezones" :key="tz" :value="tz" /></datalist>
        </label>
        <label class="field">
          <span>{{ t('自动调查的语言') }}</span>
          <select v-model="form.answerLanguage">
            <option value="">{{ t('中文') }}</option>
            <option value="en">English</option>
          </select>
        </label>
      </div>
      <div class="field">
        <span>{{ t('色点') }}</span>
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
    </template>

    <label class="field">
      <span>{{ t('说明（可选）') }} <HelpTip :text="t('写给人看，也会告诉 Agent，例如“生产环境，两台 web、一台数据库，对外的支付在这里”。')" /></span>
      <textarea v-model="form.description" rows="2" maxlength="500"></textarea>
    </label>

    <label v-if="kind === 'environment'" class="check">
      <input v-model="form.isolated" type="checkbox" />
      <span>
        {{ t('不允许别的环境来查这个环境') }}
        <span class="muted small block">{{ t('默认可以在别的环境里问这个环境的情况（只看不改，用这个环境自己的只读账号）。勾上后只能切到这个环境再问。') }}</span>
      </span>
    </label>

    <p v-if="kind === 'project'" class="muted small">{{ t('一套 SimpleOps Agent 只管一个项目。要管别的项目，另装一套（可以共用同一个数据库服务和知识库平台）。') }}</p>
    <p v-else-if="mode === 'add'" class="muted small">{{ t('服务器、中间件、MCP 保存后在这个环境里逐个新增。') }}</p>

    <ul v-if="problems.length" class="problems small">
      <li v-for="p in problems" :key="p" class="error-text">{{ p }}</li>
    </ul>
  </div>
</template>

<style scoped>
.scope-form { display: flex; flex-direction: column; gap: 10px; }
.grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
@media (max-width: 640px) { .grid { grid-template-columns: 1fr; } }
.colors { display: flex; flex-wrap: wrap; gap: 6px; }
.swatch { display: inline-flex; align-items: center; gap: 5px; padding: 4px 9px; border-radius: 999px; }
.swatch.on { border-color: var(--color-accent); background: var(--color-accent-soft); }
.check { display: flex; gap: 8px; align-items: flex-start; font-size: 13.5px; }
.check input { margin-top: 3px; }
.block { display: block; margin-top: 2px; }
.problems { margin: 0; padding-left: 18px; }
</style>
