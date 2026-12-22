<!--
  一个阶段的审阅页。
    顶部：开发单的各阶段（点击切换），这一段的状态和操作按钮；
    左边：当前版本（或选中的旧版本）的内容：文档渲染成 Markdown，参数表是表格；检查结果；和上一版对比；人工编辑；
          文档里的 [E3] 和参数表出处里的来源编号，点开定位到下面的来源列表（Agent 起草时查到的资料）；
    右边：让 Agent 起草 / 按意见修改（写要求），起草过程（这一版的起草对话，实时显示），版本列表。
  起草在后台跑，起草中每 3 秒刷新；跑完自动显示新版本。定稿时还有待确认参数、检查错误或和前面阶段对不上，会先弹出问题清单。
  检查结果按组显示；网络、组织约束、前后阶段一致是后端每次现算的，改了约束（可以从这里打开）关掉后马上重算。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import {
  draftDevStage,
  startDevStageFromBase,
  exportDevParams,
  finalizeDevStage,
  getDevArtifact,
  getDevStage,
  getDevWork,
  keepDevStage,
  reopenDevStage,
  reviseDevStage,
  saveDevStage,
  stopDevStage,
  type DevArtifact,
  type DevCheck,
  type DevConfirm,
  type DevStageDetail,
  type DevWorkDetail,
  type ParamRow,
} from '../../api/devworks'
import { ApiError } from '../../api/http'
import type { Scope } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime, renderMarkdown } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import { scopeNav } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import ErrorText from '../../shared/ui/ErrorText.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import MessageItem from '../chat/MessageItem.vue'
import SourceList from '../chat/SourceList.vue'
import { useChat } from '../chat/useChat'
import { diffLines, foldDiff } from './diff'
import ConstraintsDialog from './ConstraintsDialog.vue'
import {
  checkGroupOrder,
  checkGroupText,
  checkLevelClass,
  checkLevelText,
  devHelp,
  stageBadge,
  stageKindText,
  stageStatusClass,
  stageStatusText,
} from './labels'
import ParamsTable from './ParamsTable.vue'

const props = defineProps<{ workId: number; stageId: number; scope: Scope; timezone: string }>()
const emit = defineEmits<{ back: []; list: []; openStage: [stageId: number] }>()

const work = ref<DevWorkDetail | null>(null)
const detail = ref<DevStageDetail | null>(null)
const error = ref('')
/** 正在看的旧版本（null 表示当前版本） */
const viewVersion = ref<number | null>(null)
const oldArtifact = ref<DevArtifact | null>(null)
const busy = ref(false)
let timer: number | undefined

const stage = computed(() => detail.value?.stage ?? null)
/** 开发单详情里的这一段：能不能起草、待确认和检查问题的个数 */
const view = computed(() => work.value?.stages.find((s) => s.id === props.stageId) ?? null)
const drafting = computed(() => stage.value?.status === 'drafting')
const viewed = computed<DevArtifact | null>(() => (viewVersion.value === null ? detail.value?.current ?? null : oldArtifact.value))
const isCurrent = computed(() => viewVersion.value === null || viewVersion.value === stage.value?.current_version)
const checks = computed<DevCheck[]>(() => viewed.value?.checks ?? [])
/** 检查结果按组显示（组织约束、前后阶段一致、网络、出处和内容），组里按错误、提醒、说明和行号排 */
const checkGroups = computed(() => {
  const rank: Record<string, number> = { error: 0, warn: 1, info: 2 }
  return checkGroupOrder
    .map((id) => ({
      id,
      label: checkGroupText[id],
      items: checks.value
        .filter((c) => (c.group ?? 'source') === id)
        .sort((a, b) => (rank[a.level] ?? 3) - (rank[b.level] ?? 3) || (a.row ?? 0) - (b.row ?? 0)),
    }))
    .filter((g) => g.items.length)
})
/** 要处理的检查结果（错误和提醒）：可以一键写进修改意见交给 Agent */
const actionableChecks = computed(() => checkGroups.value.flatMap((g) => g.items).filter((c) => c.level !== 'info'))
function checksToInstruction() {
  const lines = actionableChecks.value.map((c) => `- ${tb(c.message)}`)
  let text = `${t('请按下面的检查结果修改；确实不用改的地方说明原因：')}\n${lines.join('\n')}`
  if (text.length > 2000) text = `${text.slice(0, 1995)}…`
  instruction.value = text
}
const showConstraints = ref(false)
function closeConstraints() {
  showConstraints.value = false
  refresh() // 约束改了，检查结果按新约束重算
}

async function refresh() {
  try {
    const wasDrafting = drafting.value
    const [w, d] = await Promise.all([getDevWork(props.workId), getDevStage(props.workId, props.stageId)])
    if (!work.value) scopeNav.follow(w)
    work.value = w
    detail.value = d
    error.value = ''
    if (wasDrafting && d.stage.status !== 'drafting') {
      viewVersion.value = null // 起草完了，显示新版本
      if (d.stage.status === 'review' && !d.stage.last_error) toast(t('新版本已生成，请审阅'))
    }
  } catch (e) {
    error.value = (e as Error).message
  }
  window.clearTimeout(timer)
  if (drafting.value) timer = window.setTimeout(refresh, 3000)
}


// —— 看旧版本、对比 ——
async function pickVersion(v: number) {
  if (v === stage.value?.current_version) {
    viewVersion.value = null
    return
  }
  try {
    oldArtifact.value = await getDevArtifact(props.workId, props.stageId, v)
    viewVersion.value = v
  } catch (e) {
    toast((e as Error).message)
  }
}
const compare = ref(false)
const baseArtifact = ref<DevArtifact | null>(null)
watch([compare, viewed], async () => {
  baseArtifact.value = null
  const v = viewed.value?.version ?? 0
  if (!compare.value || v <= 1) return
  try {
    baseArtifact.value = await getDevArtifact(props.workId, props.stageId, v - 1)
  } catch (e) {
    toast((e as Error).message)
  }
})
const diff = computed(() => {
  if (!compare.value || !baseArtifact.value || !viewed.value) return null
  const lines = diffLines(baseArtifact.value.content, viewed.value.content)
  return lines ? foldDiff(lines) : 'too-long'
})

// —— 起草对话：起草中看正在跑的那段，否则看这一版是在哪段对话里起草的（失败的也留着） ——
const { messages, sending, load, detach } = useChat()
/** 这一版的来源在哪一版的起草对话里：Agent 起草的就是它自己；人工编辑的沿用它之前最近一次 Agent 起草（正文里的 [E3] 是那时查到的） */
const sourceVersion = computed(() => {
  const a = viewed.value
  if (!a) return null
  if (a.conversation_id) return { version: a.version, conversation_id: a.conversation_id }
  const prev = (detail.value?.versions ?? []).filter((v) => v.version < a.version && v.author_kind === 'agent' && v.conversation_id).sort((x, y) => y.version - x.version)[0]
  return prev ? { version: prev.version, conversation_id: prev.conversation_id } : null
})
const conversationId = computed(() => {
  if (!stage.value) return null
  if (drafting.value) return stage.value.gen_conversation_id
  if (sourceVersion.value) return sourceVersion.value.conversation_id
  if (stage.value.last_error) return stage.value.gen_conversation_id
  return null
})
watch(conversationId, async (id) => {
  detach()
  messages.value = []
  if (id) {
    try {
      await load(id)
    } catch {
      /* 对话删了就不显示 */
    }
  }
}, { immediate: true })
/** 这一版对应的那条答复（有来源列表） */
const sourceMessage = computed(() => {
  if (drafting.value || !sourceVersion.value) return null
  const id = viewed.value?.message_id
  if (id) return messages.value.find((m) => m.id === id && m.role === 'assistant') ?? null
  // 人工编辑的版本：起草对话里只有一问一答，取那条答复
  return [...messages.value].reverse().find((m) => m.role === 'assistant') ?? null
})
const sourceList = ref<InstanceType<typeof SourceList> | null>(null)
function revealSource(id: string) {
  if (!sourceList.value) {
    toast(t('这一版没有来源列表（不是 Agent 起草的，或起草对话已删除）'))
    return
  }
  sourceList.value.reveal(id)
}
/** 文档正文里的点击：[E3] 定位来源，其他链接不跳走（地址栏用来记当前页面） */
function onDocClick(event: MouseEvent) {
  const link = (event.target as HTMLElement).closest<HTMLAnchorElement>('a[href]')
  if (!link) return
  event.preventDefault()
  if (link.classList.contains('cite')) revealSource(link.textContent?.trim() ?? '')
  else window.open(link.href, '_blank', 'noopener')
}
const docHtml = computed(() => (viewed.value && viewed.value.kind === 'doc' ? renderMarkdown(viewed.value.content, `dev${viewed.value.id}`) : ''))

// —— 参数表：点检查结果定位到那一行 ——
const highlight = ref<number | null>(null)
async function focusRow(row?: number) {
  if (!row) return
  highlight.value = row
  await nextTick()
  document.querySelector(`tr[data-row="${row}"]`)?.scrollIntoView({ block: 'center', behavior: 'smooth' })
}

// —— 人工编辑 ——
const editing = ref(false)
const editContent = ref('')
const editParams = ref<ParamRow[]>([])
const editNote = ref('')
function startEdit() {
  const cur = detail.value?.current
  editContent.value = cur?.content ?? ''
  editParams.value = (cur?.params ?? []).map((r) => ({ ...r }))
  if (stage.value?.kind === 'params' && !editParams.value.length) editParams.value = [{ category: '', name: '', value: '', source: '', source_kind: 'manual', note: '' }]
  editNote.value = ''
  viewVersion.value = null
  compare.value = false
  editing.value = true
}
async function saveEdit() {
  if (!stage.value || busy.value) return
  busy.value = true
  try {
    const body =
      stage.value.kind === 'params'
        ? { base_version: stage.value.current_version, params: editParams.value.filter((r) => r.name.trim() || r.value.trim()), note: editNote.value }
        : { base_version: stage.value.current_version, content: editContent.value, note: editNote.value }
    const a = await saveDevStage(props.workId, props.stageId, body)
    toast(t('已保存为第 {v} 版', { v: a.version }))
    editing.value = false
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

// —— 起草、修改、停止、定稿、重新打开、保持不变 ——
const instruction = ref('')
async function act(fn: () => Promise<unknown>, done?: string) {
  if (busy.value) return
  busy.value = true
  try {
    await fn()
    if (done) toast(done)
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}
const draft = () =>
  act(async () => {
    await draftDevStage(props.workId, props.stageId, instruction.value)
    instruction.value = ''
  }, t('已交给 Agent 起草，几分钟后回来看'))
const revise = () =>
  act(async () => {
    await reviseDevStage(props.workId, props.stageId, instruction.value)
    instruction.value = ''
  }, t('已交给 Agent 修改'))
const stop = () => act(() => stopDevStage(props.workId, props.stageId), t('已停止'))
/** 从要合并到的那篇开发资料的现状开始（存成一版，然后直接编辑） */
const startFromBase = () =>
  act(async () => {
    await startDevStageFromBase(props.workId, props.stageId)
  }, t('已把现状存成第一版，可以直接编辑了'))
const reopen = () => {
  if (!window.confirm(t('重新打开“{name}”？后面已经有版本的阶段会标成“需要更新”。', { name: tb(stage.value?.name) }))) return
  act(() => reopenDevStage(props.workId, props.stageId), t('已重新打开，可以修改了'))
}
const keep = () => act(() => keepDevStage(props.workId, props.stageId), t('已确认不用更新'))

const confirm = ref<DevConfirm | null>(null)
async function finalize(accept = false) {
  if (busy.value) return
  busy.value = true
  try {
    await finalizeDevStage(props.workId, props.stageId, accept)
    confirm.value = null
    toast(t('已定稿'))
    await refresh()
  } catch (e) {
    if (e instanceof ApiError && e.status === 409 && e.data.confirm) confirm.value = e.data.confirm as DevConfirm
    else toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

function exportCSV() {
  const a = viewed.value
  if (!a || !work.value) return
  exportDevParams(props.workId, props.stageId, a.version, `${work.value.name}-${stage.value?.name ?? ''}-v${a.version}.csv`).catch((e) => toast((e as Error).message))
}

const versionLabel = (v: { version: number; author_kind: string; author: string }) =>
  v.author_kind === 'agent' ? t('第 {v} 版 · Agent（{by} 发起）', { v: v.version, by: v.author }) : t('第 {v} 版 · {by}', { v: v.version, by: v.author })
const canStartDraft = computed(() => !!view.value?.can_draft && canOperate.value)
const canRevise = computed(() => canStartDraft.value && stage.value?.status === 'review' && (stage.value?.current_version ?? 0) > 0)
const canEdit = computed(() => canOperate.value && (stage.value?.status === 'pending' || stage.value?.status === 'review') && !!view.value?.can_draft)

// 换了开发单或阶段：清掉上一个阶段的状态再载入（放在最后，上面的状态都声明好了才能用）
watch(
  () => [props.workId, props.stageId],
  () => {
    detail.value = null
    viewVersion.value = null
    oldArtifact.value = null
    editing.value = false
    compare.value = false
    instruction.value = ''
    refresh()
  },
  { immediate: true },
)
onBeforeUnmount(() => window.clearTimeout(timer))
</script>

<template>
  <div class="page">
    <div class="page-inner wide">
      <nav class="crumb sticky">
        <button class="plain small" @click="emit('list')"><Icon name="arrow-left" :size="14" /> {{ t('开发单列表') }}</button>
        <span class="muted small">/</span>
        <button class="plain small" @click="emit('back')">{{ work?.name ?? t('开发单 #{id}', { id: workId }) }}</button>
        <span class="muted small">/ {{ tb(stage?.name) }}</span>
      </nav>
      <p v-if="error" class="banner error">{{ error }}</p>

      <div v-if="work" class="strip">
        <button
          v-for="s in work.stages"
          :key="s.id"
          class="strip-item"
          :class="{ active: s.id === stageId }"
          @click="s.id !== stageId && emit('openStage', s.id)"
        >
          <span class="seq">{{ s.seq }}</span>
          <span>{{ tb(s.name) }}</span>
          <span class="badge" :class="stageBadge({ ...s, version: s.current_version }).cls">{{ stageBadge({ ...s, version: s.current_version }).text }}</span>
        </button>
        <span class="strip-item future" :title="t('下一版提供')"><span class="seq">{{ work.stages.length + 1 }}</span>{{ t('自动化代码') }}<span class="badge">{{ t('下一版') }}</span></span>
      </div>

      <template v-if="stage && view">
        <header class="head">
          <h2>{{ tb(stage.name) }}</h2>
          <span class="muted small">{{ stageKindText[stage.kind] }}</span>
          <span class="badge" :class="stageStatusClass[stage.status]">{{ stageStatusText[stage.status] ?? stage.status }}</span>
          <span v-if="stage.status === 'final' && stage.finalized_by" class="muted small">{{ t('{by} 定稿于 {time}', { by: stage.finalized_by, time: formatTime(stage.finalized_at ?? '', timezone) }) }}</span>
          <span class="spacer"></span>
          <template v-if="canOperate && !editing">
            <button v-if="stage.status === 'review'" class="primary" :disabled="busy || !stage.current_version" @click="finalize(false)"><Icon name="check" /> {{ t('定稿') }}</button>
            <HelpTip v-if="stage.status === 'review'" :text="devHelp.finalize" />
            <button v-if="stage.status === 'final'" :disabled="busy" @click="reopen"><Icon name="undo" /> {{ t('重新打开') }}</button>
          </template>
        </header>

        <p v-if="stage.stale" class="banner warn-banner">
          <strong>{{ t('需要更新：') }}</strong>{{ tb(stage.stale_reason) || t('前面的阶段改过') }}
          <HelpTip :text="devHelp.stale" />
          <span class="banner-actions" v-if="canOperate">
            <button class="small" :disabled="busy" @click="keep">{{ t('确认不用改') }}</button>
            <button v-if="stage.status === 'final'" class="small" :disabled="busy" @click="reopen">{{ t('重新打开修改') }}</button>
          </span>
        </p>
        <p v-if="!view.can_draft && view.block_reason && stage.status === 'pending'" class="banner">{{ tb(view.block_reason) }}</p>
        <ErrorText v-if="stage.last_error && !drafting" v-slot="{ reason }" :text="stage.last_error" class="banner error">{{ t('上次起草没有成功：{error}', { error: reason }) }}</ErrorText>

        <div class="layout">
          <!-- 左边：内容 -->
          <section class="main">
            <!-- 编辑 -->
            <div v-if="editing" class="card pane">
              <div class="pane-head">
                <strong>{{ stage.current_version ? t('在第 {v} 版上编辑', { v: stage.current_version }) : t('自己写第一版') }}</strong>
                <HelpTip v-if="stage.kind === 'params'" :text="devHelp.params" />
              </div>
              <textarea v-if="stage.kind !== 'params'" v-model="editContent" class="editor" spellcheck="false"></textarea>
              <ParamsTable v-else v-model:rows="editParams" :checks="[]" :editable="true" />
              <div class="edit-bar">
                <input v-model="editNote" maxlength="500" :placeholder="t('改了什么（可选），例如“补上备份章节”')" />
                <button @click="editing = false">{{ t('取消') }}</button>
                <button class="primary" :disabled="busy" @click="saveEdit">{{ t('保存为新版本') }}</button>
              </div>
            </div>

            <!-- 查看 -->
            <div v-else class="card pane">
              <div class="pane-head">
                <template v-if="viewed">
                  <strong>{{ t('第 {v} 版', { v: viewed.version }) }}</strong>
                  <span v-if="!isCurrent" class="badge empty">{{ t('旧版本') }}</span>
                  <span class="muted small">{{ viewed.author_kind === 'agent' ? 'Agent' : viewed.author }} · {{ formatTime(viewed.created_at, timezone) }}</span>
                  <span v-if="viewed.note" class="muted small note">· {{ tb(viewed.note) }}</span>
                </template>
                <strong v-else>{{ t('还没有版本') }}</strong>
                <span class="spacer"></span>
                <label v-if="viewed && viewed.version > 1" class="check-inline small"><input v-model="compare" type="checkbox" /> {{ t('和上一版对比') }}</label>
                <button v-if="viewed && stage.kind === 'params'" class="plain small" @click="exportCSV"><Icon name="download" :size="14" /> {{ t('导出 CSV') }}</button>
                <button v-if="!isCurrent" class="plain small" @click="viewVersion = null">{{ t('回到当前版本') }}</button>
                <button v-if="canEdit && isCurrent && viewed" class="plain small" @click="startEdit"><Icon name="edit" :size="14" /> {{ t('编辑') }}</button>
              </div>

              <div v-if="drafting && !viewed" class="placeholder muted"><span class="spinner"></span>{{ t('Agent 正在起草，右边可以看到它查了什么、写到哪了……') }}</div>
              <div v-else-if="!viewed" class="placeholder muted">
                <template v-if="view.can_draft">{{ t('在右边让 Agent 起草，或者自己写第一版。') }}</template>
                <template v-else>{{ t('前面的阶段定稿后才能开始这一段。') }}</template>
                <div v-if="canEdit" class="placeholder-actions">
                  <button v-if="view.target_doc_id" :disabled="busy" :title="view.target_path" @click="startFromBase"><Icon name="folder" /> {{ t('从开发资料的现状开始改') }}</button>
                  <button @click="startEdit"><Icon name="edit" /> {{ t('自己写第一版') }}</button>
                </div>
              </div>

              <template v-else-if="diff">
                <p v-if="diff === 'too-long'" class="muted">{{ t('内容太长，没法在页面上对比。') }}</p>
                <div v-else class="diff">
                  <div v-for="(line, i) in diff" :key="i" :class="line ? `d-${line.kind}` : 'd-skip'">
                    <template v-if="line">{{ line.kind === 'add' ? '+ ' : line.kind === 'del' ? '- ' : '  ' }}{{ line.text }}</template>
                    <template v-else>⋯</template>
                  </div>
                </div>
              </template>

              <template v-else>
                <div v-if="viewed.kind === 'doc'" class="markdown doc" @click="onDocClick" v-html="docHtml"></div>
                <ParamsTable v-else :rows="viewed.params ?? []" :checks="checks" :editable="false" :highlight="highlight" @cite="revealSource" />
              </template>
            </div>

            <!-- 检查结果 -->
            <div v-if="viewed && !editing && checkGroups.length" class="card checks">
              <div class="pane-head">
                <strong>{{ t('检查结果') }}</strong>
                <HelpTip :text="devHelp.checks" />
                <span class="spacer"></span>
                <button
                  v-if="canRevise && isCurrent && actionableChecks.length"
                  class="plain small"
                  :title="t('把错误和提醒写进右边的修改意见，可以删改后再交给 Agent')"
                  @click="checksToInstruction"
                >
                  <Icon name="edit" :size="13" /> {{ t('写进修改意见') }}
                </button>
                <button class="plain small" @click="showConstraints = true"><Icon name="lock" :size="13" /> {{ t('组织约束') }}</button>
              </div>
              <section v-for="g in checkGroups" :key="g.id" class="check-group">
                <div class="group-title muted small">{{ g.label }}</div>
                <ul>
                  <li v-for="(c, i) in g.items" :key="i" :class="{ clickable: !!c.row }" @click="focusRow(c.row)">
                    <span class="badge" :class="checkLevelClass[c.level]">{{ checkLevelText[c.level] ?? c.level }}</span>
                    <span v-if="c.row" class="muted small nowrap">{{ t('第 {n} 行', { n: c.row }) }}</span>
                    <span>{{ tb(c.message) }}</span>
                  </li>
                </ul>
              </section>
            </div>

            <!-- 来源：Agent 起草这一版时查到的资料（[E3] 点开定位到这里） -->
            <div v-if="viewed && !editing && sourceMessage?.sources?.items?.length" class="sources">
              <SourceList ref="sourceList" :report="sourceMessage.sources" :answer="viewed.content" :message-id="sourceMessage.id" :timezone="timezone" />
            </div>
          </section>

          <!-- 右边：让 Agent 干活、起草过程、版本 -->
          <aside class="side">
            <div v-if="canOperate" class="card side-box">
              <template v-if="drafting">
                <div class="working"><span class="spinner"></span>{{ stage.gen_mode === 'revise' ? t('Agent 正在按意见修改……') : t('Agent 正在起草……') }}</div>
                <p v-if="stage.gen_instruction" class="muted small instr">{{ t('要求：{text}', { text: stage.gen_instruction }) }}</p>
                <button class="stop" :disabled="busy" @click="stop"><Icon name="stop" :size="14" /> {{ t('停止') }}</button>
              </template>
              <template v-else-if="view.can_draft">
                <strong class="side-title">{{ stage.current_version ? t('让 Agent 修改') : t('让 Agent 起草') }}</strong>
                <textarea
                  v-model="instruction"
                  rows="4"
                  maxlength="2000"
                  :placeholder="stage.current_version ? t('写修改意见，例如“超时改成 30 秒”“第 3 节按范本拆成两节”') : t('补充要求（可选），例如“重点写网络和安全组”')"
                ></textarea>
                <div class="side-actions">
                  <button v-if="canRevise" class="primary" :disabled="busy || !instruction.trim()" @click="revise">{{ t('按意见修改') }}</button>
                  <button :class="{ primary: !canRevise }" :disabled="busy" :title="stage.current_version ? t('不看当前版本，按范本和前面的定稿重新写一版') : ''" @click="draft">
                    {{ stage.current_version ? t('重新起草') : t('开始起草') }}
                  </button>
                </div>
                <p class="muted small">
                  {{ t('每次在一段新对话里起草，只读查询环境和知识库。') }}
                  <template v-if="work && work.token_limit">{{ t('已用 {used} / {limit} token。', { used: work.tokens_used.toLocaleString(), limit: work.token_limit.toLocaleString() }) }}</template>
                </p>
              </template>
              <p v-else class="muted small">{{ stage.status === 'final' ? t('已定稿。要修改先点“重新打开”。') : tb(view.block_reason) }}</p>
            </div>

            <div class="card side-box">
              <strong class="side-title">{{ t('版本') }}</strong>
              <ul v-if="detail?.versions.length" class="versions">
                <li v-for="v in detail.versions" :key="v.version" :class="{ active: (viewed?.version ?? -1) === v.version }" @click="pickVersion(v.version)">
                  <div>{{ versionLabel(v) }}<span v-if="v.version === stage.current_version" class="badge ok cur">{{ t('当前') }}</span></div>
                  <div class="muted small">{{ formatTime(v.created_at, timezone) }}<template v-if="v.input_tokens + v.output_tokens"> · {{ (v.input_tokens + v.output_tokens).toLocaleString() }} token</template></div>
                  <div v-if="v.note" class="muted small vnote">{{ tb(v.note) }}</div>
                </li>
              </ul>
              <p v-else class="muted small">{{ t('还没有版本') }}</p>
            </div>

            <div v-if="conversationId" class="card side-box conv">
              <strong class="side-title">
                <template v-if="drafting">{{ t('起草过程') }}</template>
                <template v-else-if="sourceVersion && viewed && sourceVersion.version !== viewed.version">{{ t('第 {v} 版的起草对话（这一版是在它之后人工修改的）', { v: sourceVersion.version }) }}</template>
                <template v-else>{{ t('这一版的起草对话') }}</template>
              </strong>
              <template v-for="(m, i) in messages" :key="m.id">
                <details v-if="i === 0 && m.role === 'user'" class="prompt">
                  <summary class="muted small">{{ t('交给 Agent 的说明（程序按开发单生成，点开查看）') }}</summary>
                  <pre>{{ m.content }}</pre>
                </details>
                <!-- 起草中实时显示；起草完了正文和左边一样，默认收起，要看查询步骤再点开 -->
                <MessageItem v-else-if="m.role === 'assistant' && drafting" :message="m" :running="sending && i === messages.length - 1" :timezone="timezone" />
                <details v-else-if="m.role === 'assistant'" class="prompt">
                  <summary class="muted small">{{ t('Agent 的完整答复和查询步骤（点开查看）') }}</summary>
                  <MessageItem :message="m" :running="false" :timezone="timezone" />
                </details>
              </template>
              <p v-if="drafting && !messages.length" class="muted small">{{ t('排队等待……') }}</p>
            </div>
          </aside>
        </div>
      </template>
    </div>

    <ConstraintsDialog v-if="showConstraints" :scope="scope" :timezone="timezone" @close="closeConstraints" />
    <Modal v-if="confirm" :title="t('还有问题，确定定稿吗？')" width="560px" @close="confirm = null">
      <p v-if="confirm.pending">{{ t('还有 {n} 个参数待确认（没有出处）。', { n: confirm.pending }) }}</p>
      <template v-if="confirm.errors.length">
        <p>{{ t('检查出的错误：') }}</p>
        <ul class="confirm-list">
          <li v-for="(m, i) in confirm.errors" :key="i">{{ tb(m) }}</li>
        </ul>
      </template>
      <template v-if="confirm.mismatches?.length">
        <p>{{ t('和前面阶段、需求对不上的地方：') }}</p>
        <ul class="confirm-list">
          <li v-for="(m, i) in confirm.mismatches" :key="i">{{ tb(m) }}</li>
        </ul>
      </template>
      <p class="muted small">{{ t('定稿后这一版就是下一阶段的依据。待确认的参数会原样带进后面的阶段和知识库。') }}</p>
      <template #footer>
        <button @click="confirm = null">{{ t('回去处理') }}</button>
        <button class="primary" :disabled="busy" @click="finalize(true)">{{ t('确认定稿') }}</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.page-inner.wide { max-width: 1440px; }
.crumb { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; flex-wrap: wrap; }
.crumb button { padding: 3px 8px; }
.strip { display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 14px; }
.strip-item { display: inline-flex; align-items: center; gap: 6px; padding: 5px 10px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); background: var(--color-surface); font-size: 13px; }
.strip-item.active { border-color: var(--color-accent); background: var(--color-accent-soft); }
.strip-item.future { opacity: 0.6; }
.seq { width: 20px; height: 20px; border-radius: 50%; background: var(--color-surface-2); border: 1px solid var(--color-border); display: inline-flex; align-items: center; justify-content: center; font-size: 11.5px; flex: none; }
.head { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 12px; }
.head h2 { margin: 0; line-height: 1.4; }
.warn-banner { color: var(--color-empty); display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.warn-banner strong { color: var(--color-empty); }
.banner-actions { margin-left: auto; display: inline-flex; gap: 6px; }
.layout { display: grid; grid-template-columns: minmax(0, 1fr) 360px; gap: 16px; align-items: start; }
@media (max-width: 1100px) { .layout { grid-template-columns: 1fr; } }
.main { min-width: 0; display: flex; flex-direction: column; gap: 12px; }
.pane { padding: 12px 16px; min-width: 0; }
.pane-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 10px; }
.note { overflow-wrap: anywhere; }
.check-inline { display: inline-flex; align-items: center; gap: 4px; color: var(--color-text-muted); }
.check-inline input { width: auto; }
.placeholder { padding: 36px 12px; text-align: center; display: flex; flex-direction: column; align-items: center; gap: 12px; }
.placeholder-actions { display: flex; gap: 8px; }
.doc { max-width: 920px; }
.editor { width: 100%; min-height: 520px; font-family: var(--font-mono); font-size: 13px; line-height: 1.6; resize: vertical; }
.edit-bar { display: flex; gap: 8px; margin-top: 10px; align-items: center; }
.edit-bar input { flex: 1; }
.diff { font-family: var(--font-mono); font-size: 12.5px; line-height: 1.6; white-space: pre-wrap; overflow-wrap: anywhere; border: 1px solid var(--color-border); border-radius: var(--radius-sm); max-height: 70vh; overflow: auto; }
.diff > div { padding: 0 10px; }
.d-add { background: color-mix(in srgb, var(--color-ok) 14%, transparent); }
.d-del { background: color-mix(in srgb, var(--color-error) 14%, transparent); text-decoration: line-through; text-decoration-color: color-mix(in srgb, var(--color-error) 50%, transparent); }
.d-skip { color: var(--color-text-muted); text-align: center; background: var(--color-surface-2); }
.checks { padding: 12px 16px; }
.checks ul { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; font-size: 13px; }
.checks li { display: flex; gap: 8px; align-items: baseline; }
.checks li.clickable { cursor: pointer; }
.checks li.clickable:hover { color: var(--color-accent); }
.checks .pane-head { display: flex; align-items: center; gap: 6px; }
.checks .pane-head .spacer { flex: 1; }
.check-group + .check-group { margin-top: 10px; }
.group-title { margin: 4px 0 6px; font-weight: 500; letter-spacing: 0.02em; }
.nowrap { white-space: nowrap; }
.side { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.side-box { padding: 12px 14px; display: flex; flex-direction: column; gap: 8px; min-width: 0; }
.side-title { font-size: 13.5px; }
.side-box textarea { resize: vertical; line-height: 1.6; }
.side-actions { display: flex; gap: 8px; flex-wrap: wrap; }
.side-box p { margin: 0; }
.instr { overflow-wrap: anywhere; }
.working { display: flex; align-items: center; gap: 8px; color: var(--color-accent); }
.stop { align-self: flex-start; }
.versions { list-style: none; margin: 0; padding: 0; max-height: 300px; overflow: auto; }
.versions li { padding: 6px 8px; border-radius: var(--radius-sm); cursor: pointer; font-size: 13px; }
.versions li:hover { background: var(--color-surface-2); }
.versions li.active { background: var(--color-accent-soft); }
.cur { margin-left: 6px; }
.vnote { overflow-wrap: anywhere; }
.conv { max-height: 70vh; overflow: auto; }
.prompt summary { cursor: pointer; }
.prompt pre { white-space: pre-wrap; font-size: 12px; line-height: 1.6; background: var(--color-surface-2); border-radius: var(--radius-sm); padding: 8px 10px; margin: 6px 0 0; max-height: 300px; overflow: auto; }
.spinner { width: 14px; height: 14px; border-radius: 50%; border: 2px solid var(--color-border); border-top-color: var(--color-accent); animation: spin 0.9s linear infinite; flex: none; }
@keyframes spin { to { transform: rotate(360deg); } }
.confirm-list { margin: 0 0 10px; padding-left: 18px; line-height: 1.7; }
</style>
