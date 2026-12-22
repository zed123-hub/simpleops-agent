<!--
  答复底部的“来源”。内容全部来自后端根据真实查询生成的证据，不是模型写的。
  - 整个来源区域可以一键收起/展开（标题行）；
  - 每条来源默认只占一行（编号、类型、标题、状态），点这一行展开时间、摘要、失败原因和原始结果；
  - 正文里的引用标签 [E1] 会自动展开对应的来源并滚动过去（见 reveal）；
  - 有链接时点击在右侧内置浏览器打开（例如已选好时间段的 Grafana 图表、知识库原文），
    右键可以“在系统默认浏览器打开”或“复制链接”；
  - 一条证据都没有时显示“未知”；
  - 用到的技能（排查步骤）列在来源上方。技能不是事实来源，不占 E 编号，悬停可以看适用场景和来历。
  - 用到的个人记忆（答复里的 [M12]）也列在来源上方：记忆只是用户自己说过的线索，不是证据，
    不占 E 编号；点一下在右侧“记忆”页签里看这一条（见 features/memory）。
  - 知识库来源标出出自哪个库（“dev 环境库”或“通用库”，文档后来被换了库时显示它现在在哪）；
  - 知识库来源记着引用的是第几版：打开时看的是当时那一版；文档后来更新或删除了会提示，
    引用时已经超过核实周期的标“可能过期”；上传的文件打开时跳到引用的页、幻灯片或表格区域。
  - 附件来源（用户在会话里传的文件）打开时在右侧显示附件，高亮引用的几行。
  - 打开来源时带上答复里引用它的那几句话：Excel 里按这几句话标出具体是哪几行（见 shared/quote.ts）。
  - 前几轮引用过的资料会带到这一轮（标“沿用”和当时的查询时间）：模型凭记忆回答时引用它们，
    这样记忆里的内容也有来源。本轮没用上的收在最后，默认不展开（每轮自动检索的旧答复同样处理）。
    答复没引用的其它来源标“未引用”。
  - SimpleOps 官方文档是产品说明，不是本环境的资料：排在本环境的来源后面，前面有一行分隔说明；
    标版本和来源（GitHub / 安装包副本），点“打开”在右侧只读显示，GitHub 原文在预览里的按钮打开。
-->
<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import type { Evidence, KBCitationState, MemoryUse, SkillUse, SourceReport, ToolUse } from '../../api/types'
import { openLink, openPage } from '../../shared/browser'
import { kindLabels } from '../memory/memory'
import { openPanelTab } from '../../shared/panel'
import { citationStates } from '../../shared/citations'
import { linkMenu, showContextMenu } from '../../shared/contextMenu'
import { dateLocale, t, tb } from '../../shared/i18n'
import { locatorLabel, parseLocator } from '../../shared/locator'
import { formatTime } from '../../shared/markdown'
import { copyText } from '../../shared/clipboard'
import { citedQuote } from '../../shared/quote'
import { envColorOf } from '../../shared/envColor'
import { scopeOfEnv } from '../../shared/scopes'
import { printable } from '../../shared/text'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{ report: SourceReport; answer?: string; messageId: number; timezone: string }>()

const statusText: Record<string, string> = { ok: t('成功'), empty: t('无数据'), error: t('查询失败'), denied: t('已拒绝执行') }
const kindText: Record<string, string> = {
  inventory: t('资源登记'),
  prometheus: 'Prometheus',
  logs: t('日志'),
  command: t('只读命令'),
  knowledge: t('知识库'),
  mcp: 'MCP',
  attachment: t('附件'),
  product_doc: t('官方文档'),
  vendor_doc: t('外部官方资料'),
}

/** 整个来源区域是否展开 */
const sectionOpen = ref(true)
/** 哪些来源展开了详情（时间、摘要、原因） */
const detailOpen = ref<Record<string, boolean>>({})
/** 哪些来源展开了“查询与原始结果” */
const rawOpen = ref<Record<string, boolean>>({})
/** 刚被引用标签定位到的来源，短暂高亮 */
const flashing = ref('')

const allItems = computed(() => props.report.items ?? [])
/** 答复引用了的编号；旧答复没有这个字段，当作全部引用了（null） */
const cited = computed(() => (props.report.cited ? new Set(props.report.cited) : null))
const isCited = (item: Evidence) => !cited.value || cited.value.has(item.id)
/** 带过来的（沿用之前的，或旧答复里自动检索的），不是本轮模型自己查的 */
const carried = (item: Evidence) => !!(item.reused || item.auto)
/** 带过来、本轮没用上的：默认收起 */
const unusedAuto = computed(() => allItems.value.filter((item) => carried(item) && !isCited(item)))
const autoOpen = ref(false)
const unusedLabel = computed(() => {
  const list = unusedAuto.value
  if (list.every((item) => item.reused)) return t('之前查到、本轮没有用上的资料')
  if (list.every((item) => item.auto)) return t('自动检索到、答复没有用上的知识库段落')
  return t('带过来、本轮没有用上的资料')
})
/** 官方文档是产品说明，不是本环境的资料 */
const isProductDoc = (item: Evidence) => item.kind === 'product_doc'
/** 外部官方资料：软件官方的发布说明和漏洞，说明的是软件本身，也不是本环境的资料 */
const isVendorDoc = (item: Evidence) => item.kind === 'vendor_doc'
/** 列表里显示的来源：本环境的在前，外部官方资料其次，SimpleOps 官方文档最后（各自保持原来的顺序） */
const items = computed(() => {
  const shown = autoOpen.value ? allItems.value : allItems.value.filter((item) => !(carried(item) && !isCited(item)))
  return [
    ...shown.filter((item) => !isProductDoc(item) && !isVendorDoc(item)),
    ...shown.filter(isVendorDoc),
    ...shown.filter(isProductDoc),
  ]
})
/** 第一条官方文档的编号：在它前面放分隔说明（前面没有本环境的来源时也放，说明这些是什么） */
const firstProductDoc = computed(() => items.value.find(isProductDoc)?.id ?? '')
/** 第一条外部官方资料的编号：同样放一句分隔说明 */
const firstVendorDoc = computed(() => items.value.find(isVendorDoc)?.id ?? '')
const skills = computed(() => props.report.skills ?? [])
/** 答复引用了的个人记忆（答复那一刻的内容） */
const memories = computed(() => props.report.memories ?? [])
function memoryTitle(m: MemoryUse): string {
  return (kindLabels[m.kind] ?? m.kind) + '\n' + m.content + '\n' + t('记忆只是你说过的线索，不是证据')
}
function openMemory(m: MemoryUse) {
  openPanelTab('memory', { kind: 'memory', id: `memory:${m.id}` })
}

/** 技能的来历 */
function skillHow(s: SkillUse): string {
  if (s.how === 'folder') return s.from ? t('文件夹「{from}」默认', { from: s.from }) : t('文件夹默认')
  if (s.how === 'conversation') return t('本会话指定')
  return t('按适用场景自动加载')
}
/** 技能标签的悬停说明 */
function skillTitle(s: SkillUse): string {
  const scene = s.description ? '\n' + t('适用场景：{description}', { description: s.description }) : ''
  return skillHow(s) + scene + '\n' + t('技能是排查思路，不是事实来源')
}

/** 带了完整说明的工具：开头带上的在前，查的过程中加载的在后 */
const tools = computed(() => {
  const list = props.report.tools ?? []
  return [...list.filter((u) => u.how !== 'loaded'), ...list.filter((u) => u.how === 'loaded')]
})
/** 工具的来历 */
function toolHow(u: ToolUse): string {
  if (u.how === 'skill') return t('技能里提到')
  if (u.how === 'learned') return t('以前常用')
  return t('查的时候加载')
}
/** 工具标签的悬停说明 */
function toolTitle(u: ToolUse): string {
  const why = u.why ? '\n' + tb(u.why) : ''
  return u.name + '\n' + toolHow(u) + why + '\n' + t('接的工具多时，其余工具只给模型看目录，用到才加载完整说明')
}
const allDetailsOpen = computed(() => items.value.length > 0 && items.value.every((item) => detailOpen.value[item.id]))

/** 标题行收起时显示的概况，例如“7 条：6 成功 · 1 无数据” */
const overview = computed(() => {
  const skillNote =
    (skills.value.length ? t(' · 用到 {n} 个技能', { n: skills.value.length }) : '') +
    (memories.value.length ? t(' · 用到 {n} 条记忆', { n: memories.value.length }) : '')
  if (props.report.unknown) return t('未知') + (unusedAuto.value.length ? t(' · {n} 条之前查到的没用上', { n: unusedAuto.value.length }) : '') + skillNote
  const counts = new Map<string, number>()
  for (const item of items.value) counts.set(item.status, (counts.get(item.status) ?? 0) + 1)
  const parts = [...counts].map(([status, n]) => `${n} ${statusText[status] ?? status}`)
  const autoNote = unusedAuto.value.length && !autoOpen.value ? t(' · 另有 {n} 条之前查到的没用上', { n: unusedAuto.value.length }) : ''
  return t('{n} 条', { n: items.value.length }) + (parts.length ? t('：') + parts.join(' · ') : '') + autoNote + skillNote
})

function toggleDetail(id: string) {
  detailOpen.value[id] = !detailOpen.value[id]
}

function toggleAllDetails() {
  const open = !allDetailsOpen.value
  for (const item of items.value) detailOpen.value[item.id] = open
}

function open(event: MouseEvent, item: Evidence) {
  event.preventDefault()
  const ref = item.knowledge
  if (item.product_doc) {
    // 官方文档在右侧只读显示（GitHub 不允许内嵌），带上小节就滚动过去。
    openPage({ kind: 'manual', page: item.product_doc.page, section: item.product_doc.section || undefined })
  } else if (ref) {
    // 打开当时引用的那一版，并带上行号（旧版本的片段位置可能已经清理掉了）。
    openPage({
      kind: 'doc',
      documentId: ref.document_id,
      versionNo: ref.version_no,
      chunkSeq: ref.chunk_seq,
      startLine: ref.start_line,
      endLine: ref.end_line,
      locator: ref.locator,
      quote: citedQuote(props.answer, item.id),
    })
  } else if (item.attachment) {
    const att = item.attachment
    openPage({
      kind: 'attachment',
      attachmentId: att.id,
      name: att.name,
      startLine: att.start_line || undefined,
      endLine: att.end_line || undefined,
      locator: att.locator,
      quote: citedQuote(props.answer, item.id),
    })
  } else if (item.link) {
    openLink(item.link)
  }
}

/** 引用过的知识库文档现在的状态 */
const citations = ref(new Map<number, KBCitationState | null>())
onMounted(async () => {
  const ids = [...new Set(allItems.value.map((i) => i.knowledge?.document_id).filter((id): id is number => !!id))]
  if (ids.length) citations.value = await citationStates(ids)
})

/** 库的名字（和后端 rag.LibraryLabel 一样）：环境库“dev 环境库”，通用库“通用库” */
const libraryLabel = (environment: string) => (environment ? t('{environment} 环境库', { environment }) : t('通用库'))
/** 引用时后端记下的库名（中文原文，例如“通用库”“dev 环境库”）换成当前语言 */
function localLibrary(label: string): string {
  if (label === '通用库') return libraryLabel('') // i18n-ignore
  const m = label.match(/^(.+) 环境库$/) // i18n-ignore
  return m ? libraryLabel(m[1]) : label
}

/** 知识库来源的提示：所在的库 / 原件位置 / 已删除 / 已更新到第 N 版 / 可能过期；附件来源的位置；官方文档的版本和来源 */
function knowledgeNotes(item: Evidence): { text: string; warn: boolean; hint?: string }[] {
  const doc = item.product_doc
  if (doc) return [{ text: [doc.version, tb(doc.source_label)].filter(Boolean).join(' · '), warn: false }]
  const att = item.attachment
  if (att?.kind === 'image') return [{ text: t('图片的识别结果'), warn: false, hint: t('对话模型看不到图片本身，看到的是图片理解模型识别出的文字；点“打开”看原图和识别结果') }]
  if (att) {
    const where = locatorLabel(parseLocator(att.locator)) || (att.start_line ? t('第 {start_line}–{end_line} 行', { start_line: att.start_line, end_line: att.end_line }) : '')
    return where ? [{ text: where, warn: false }] : []
  }
  const ref = item.knowledge
  if (!ref) return []
  const notes: { text: string; warn: boolean; hint?: string }[] = [{ text: t('第 {version_no} 版', { version_no: ref.version_no }), warn: false }]
  const where = locatorLabel(parseLocator(ref.locator))
  if (where) notes.unshift({ text: where, warn: false })
  const now = citations.value.get(ref.document_id)
  // 所在的库：优先用文档现在所在的库（可能被管理员换过），老版本后端没有时用引用时记下的
  const citedIn = ref.library ? localLibrary(ref.library) : ''
  const library = now && now.environment !== undefined ? libraryLabel(now.environment) : citedIn
  if (library) {
    const moved = !!citedIn && citedIn !== library
    notes.unshift({
      text: moved ? t('已移到{library}', { library }) : library,
      warn: moved,
      hint: moved ? t('引用时在{from}，后来被移到了{library}', { from: citedIn, library }) : library === libraryLabel('') ? t('项目通用库：各环境都查得到') : t('只有这个环境查得到'),
    })
  }
  if (citations.value.has(ref.document_id)) {
    if (!now || now.deleted) notes.push({ text: t('文档已删除'), warn: true })
    else if (now.current_version_no > ref.version_no) notes.push({ text: t('已更新到第 {current_version_no} 版', { current_version_no: now.current_version_no }), warn: true })
  }
  if (ref.outdated) notes.push({ text: t('可能过期'), warn: true })
  return notes
}

/** 引用标签跳转：展开来源区域和这条来源，滚动过去并短暂高亮 */
async function reveal(id: string) {
  sectionOpen.value = true
  detailOpen.value[id] = true
  await nextTick()
  document.getElementById(`src-${props.messageId}-${id}`)?.scrollIntoView({ behavior: 'smooth', block: 'center' })
  flashing.value = id
  setTimeout(() => {
    if (flashing.value === id) flashing.value = ''
  }, 1600)
}

defineExpose({ reveal })

const time = (iso?: string) => formatTime(iso, props.timezone)
// 跨环境查询的来源标着来自哪个环境；颜色用环境自己选的（生产一般选红色）
const envOf = (item: Evidence) => {
  const s = item.environment ? scopeOfEnv(item.environment) : undefined
  return { name: s?.environment_name || item.environment_name || item.environment || '', color: envColorOf(s?.color) }
}
/** “沿用”标签里的时间：只到分钟 */
const shortTime = (iso?: string) =>
  iso ? new Date(iso).toLocaleTimeString(dateLocale, { timeZone: props.timezone, hour: '2-digit', minute: '2-digit', hour12: false }) : ''

/** 复制文档在知识库里的路径（以知识库为根，照着在知识库页找到这篇文档） */
async function copyPath(path: string) {
  toast((await copyText(path)) ? t('已复制知识库路径') : t('复制失败，请手动选中复制'))
}
</script>

<template>
  <section class="sources" :class="{ closed: !sectionOpen }">
    <div class="head">
      <button class="plain head-toggle" :aria-expanded="sectionOpen" @click="sectionOpen = !sectionOpen">
        <Icon :name="sectionOpen ? 'chevron-down' : 'chevron-right'" :size="14" />
        <span class="head-title">{{ t('来源') }}</span>
        <span class="overview">{{ overview }}</span>
      </button>
      <span class="spacer"></span>
      <button v-if="sectionOpen && items.length > 1" class="plain small all-toggle" @click="toggleAllDetails">
        {{ allDetailsOpen ? t('全部收起') : t('全部展开') }}
      </button>
    </div>

    <template v-if="sectionOpen">
      <div v-if="skills.length" class="skills">
        <span class="skills-label muted">{{ t('用到的技能') }}</span>
        <span
          v-for="s in skills"
          :key="s.id"
          class="skill-chip"
          :title="skillTitle(s)"
        >
          <Icon name="book" :size="12" /> {{ s.name }} <span class="how">{{ skillHow(s) }}</span>
        </span>
      </div>
      <div v-if="memories.length" class="skills">
        <span class="skills-label muted">{{ t('用到的记忆') }}</span>
        <button
          v-for="m in memories"
          :key="m.id"
          class="skill-chip memory-chip"
          :title="memoryTitle(m)"
          @click="openMemory(m)"
        >
          <Icon name="memory" :size="12" /> M{{ m.id }} <span class="how">{{ m.content.length > 24 ? m.content.slice(0, 24) + '…' : m.content }}</span>
        </button>
      </div>
      <div v-if="tools.length" class="skills">
        <span class="skills-label muted">{{ t('带完整说明的工具') }}</span>
        <span
          v-for="u in tools"
          :key="u.name"
          class="skill-chip"
          :title="toolTitle(u)"
        >
          <Icon name="code" :size="12" /> {{ u.label || u.name }} <span class="how">{{ toolHow(u) }}</span>
        </span>
      </div>
      <p v-if="report.unknown" class="unknown">{{ t('未知 —— {note}', { note: tb(report.note) }) }}</p>

      <ol v-if="items.length">
        <template v-for="item in items" :key="item.id">
        <li v-if="item.id === firstVendorDoc" class="group-note">
          <Icon name="globe" :size="12" /> {{ t('以下是联网取的软件官方资料：说明的是软件版本本身，不是你环境里的情况') }}
        </li>
        <li v-if="item.id === firstProductDoc" class="group-note">
          <Icon name="book" :size="12" /> {{ t('以下是 SimpleOps 官方文档：产品的使用说明，不是你环境里的资料') }}
        </li>
        <li
          :id="`src-${messageId}-${item.id}`"
          :class="{ expanded: detailOpen[item.id], flash: flashing === item.id, unused: !isCited(item), 'product-doc': isProductDoc(item) || isVendorDoc(item) }"
        >
          <div
            class="line"
            role="button"
            tabindex="0"
            :aria-expanded="!!detailOpen[item.id]"
            :title="detailOpen[item.id] ? t('收起详情') : t('展开详情')"
            @click="toggleDetail(item.id)"
            @keydown.enter.prevent="toggleDetail(item.id)"
            @keydown.space.prevent="toggleDetail(item.id)"
          >
            <Icon class="chevron" :name="detailOpen[item.id] ? 'chevron-down' : 'chevron-right'" :size="13" />
            <span class="cite-tag">{{ item.id }}</span>
            <span class="kind">{{ kindText[item.kind] ?? item.kind }}</span>
            <span v-if="item.environment" class="env-tag" :class="envOf(item).color" :title="t('这条是在别的环境查的：{env}', { env: envOf(item).name })"><span class="env-dot" :class="envOf(item).color"></span>{{ envOf(item).name }}</span>
            <span class="title" :title="item.knowledge?.path ? t('{title}\n知识库路径：{path}', { title: tb(item.title), path: item.knowledge.path }) : tb(item.title)">{{ tb(item.title) }}</span>
            <span class="badge" :class="item.status">{{ statusText[item.status] }}</span>
            <span v-if="item.reused" class="kb-note reused" :title="t('前几轮查到、答复引用过的资料，带到了这一轮；查询时间 {time}', { time: time(item.queried_at) })">
              {{ t('沿用 · {time} 查到', { time: shortTime(item.queried_at) }) }}{{ isCited(item) ? '' : t(' · 未用上') }}
            </span>
            <span v-else-if="item.auto && !isCited(item)" class="kb-note" :title="t('系统在回答前按问题自动检索到的，答复没有用上')">{{ t('自动检索 · 未用上') }}</span>
            <span v-else-if="!isCited(item)" class="kb-note" :title="t('查过，但答复里没有引用这一条')">{{ t('未引用') }}</span>
            <span
              v-for="note in knowledgeNotes(item)"
              :key="note.text"
              class="kb-note"
              :class="{ warn: note.warn }"
              :title="note.hint ?? (note.warn ? t('点“打开”看答复引用时的那一版；文档现在的内容可能不同') : t('答复引用的是这一版'))"
            >{{ note.text }}</span>
            <a
              v-if="item.product_doc && item.status === 'ok'"
              class="open-link"
              href="#"
              :title="item.link ? t('在右侧查看；原文：{link}', { link: item.link }) : t('在右侧查看（安装包里的副本）')"
              @click.stop="open($event, item)"
              @keydown.stop
            >
              {{ t('打开') }} <Icon name="panel" :size="13" />
            </a>
            <a
              v-else-if="item.link"
              class="open-link"
              :href="item.link"
              :title="t('{link}\n点击在右侧打开，右键可用系统浏览器打开或复制链接', { link: item.link })"
              @click.stop="open($event, item)"
              @keydown.stop
              @contextmenu.stop="showContextMenu($event, linkMenu(item.link))"
            >
              {{ tb(item.link_label) || t('打开') }} <Icon name="panel" :size="13" />
            </a>
            <a v-else-if="item.attachment" class="open-link" href="#" :title="t('在右侧显示附件')" @click.stop="open($event, item)" @keydown.stop>
              {{ t('打开') }} <Icon name="panel" :size="13" />
            </a>
          </div>

          <div v-if="detailOpen[item.id]" class="detail">
            <div class="meta muted small">
              {{ t('{target} · 查询于 {v}', { target: item.target, v: time(item.queried_at) }) }}
              <template v-if="item.range_start && item.range_end"> {{ t('· 数据 {v} ~ {v2}', { v: time(item.range_start), v2: time(item.range_end) }) }}</template>
              <template v-else-if="item.range_end"> {{ t('· 数据时间点 {v}', { v: time(item.range_end) }) }}</template>
            </div>
            <div v-if="item.knowledge?.path" class="source-path small">
              <span class="muted">{{ t('知识库路径：') }}</span><code>{{ item.knowledge.path }}</code>
              <button class="plain small" :title="t('复制知识库路径')" @click.stop="copyPath(item.knowledge.path)"><Icon name="copy" :size="12" /></button>
            </div>
            <div class="summary small">{{ printable(tb(item.summary)) }}</div>
            <div v-if="item.error" class="small error-text">{{ t('原因：{v}', { v: printable(item.error) }) }}</div>
            <button v-if="item.query || item.detail" class="plain small toggle" @click="rawOpen[item.id] = !rawOpen[item.id]">
              <Icon :name="rawOpen[item.id] ? 'chevron-down' : 'chevron-right'" :size="13" /> {{ t('查询与原始结果') }}
            </button>
            <div v-if="rawOpen[item.id]" class="raw">
              <pre v-if="item.query">{{ item.query }}</pre>
              <pre v-if="item.detail">{{ printable(item.detail) }}</pre>
            </div>
          </div>
        </li>
        </template>
      </ol>

      <button v-if="unusedAuto.length" class="plain small auto-toggle" @click="autoOpen = !autoOpen">
        <Icon :name="autoOpen ? 'chevron-down' : 'chevron-right'" :size="13" />
        {{ t(autoOpen ? '收起 {n} 条{label}' : '还有 {n} 条{label}', { n: unusedAuto.length, label: unusedLabel }) }}
      </button>

      <p v-if="!report.unknown && report.note" class="unknown">{{ tb(report.note) }}</p>
    </template>
  </section>
</template>

<style scoped>
.sources { margin-top: 16px; border: 1px solid var(--color-border); border-radius: var(--radius); background: var(--color-surface); padding: 8px 12px; min-width: 0; }
.sources.closed { padding-bottom: 8px; }
/* 命令输出、URL 等可能是一长串不带空格的字符，强制换行，不能把页面撑出横向滚动条 */
.summary, .error-text, .meta, li.expanded .title { overflow-wrap: anywhere; }
.head { display: flex; align-items: center; gap: 6px; }
.head-toggle { display: inline-flex; align-items: center; gap: 6px; padding: 2px 6px 2px 2px; margin-left: -2px; border-color: transparent; color: var(--color-text-muted); font-size: 12.5px; min-width: 0; }
.head-title { font-weight: 600; }
.overview { font-weight: 400; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.all-toggle { padding: 2px 6px; border-color: transparent; color: var(--color-text-muted); font-size: 12px; }
ol { list-style: none; margin: 6px 0 0; padding: 0; }
li { border-top: 1px solid var(--color-border); }
li.flash { background: var(--color-accent-soft); border-radius: var(--radius-sm); }
li.unused .title, li.unused .cite-tag { opacity: 0.6; }
.auto-toggle { display: inline-flex; align-items: center; gap: 4px; margin-top: 4px; padding: 2px 6px; border-color: transparent; color: var(--color-text-muted); font-size: 12px; }
.line { display: flex; align-items: center; flex-wrap: wrap; gap: 4px 6px; padding: 6px 4px; margin: 0 -4px; border-radius: var(--radius-sm); cursor: pointer; min-width: 0; }
.line:hover { background: var(--color-surface-2); }
.line:focus-visible { outline: 2px solid var(--color-accent); outline-offset: -2px; }
.chevron { flex: none; color: var(--color-text-muted); }
.line .cite-tag, .kind, .badge, .open-link, .kb-note { flex: none; }
.kb-note { font-size: 11px; color: var(--color-text-muted); }
.kb-note.reused { color: var(--color-accent); }
.kb-note.warn { color: var(--color-empty); }
.kind { font-size: 11px; color: var(--color-text-muted); }
/* 收起时标题只占一行，放不下用省略号；展开后完整换行显示 */
/* 标题至少留 8 个字宽，地方不够时状态和链接按钮换到下一行，标题不会被挤成一列 */
.env-tag { flex: none; display: inline-flex; align-items: center; gap: 4px; font-size: 11px; padding: 0 6px; border-radius: 9px; border: 1px solid var(--color-border); color: var(--color-text-muted); white-space: nowrap; }
.env-tag.red { border-color: #d9453d; color: #d9453d; font-weight: 600; }
.title { flex: 1 1 6em; min-width: 5em; font-weight: 500; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
li.expanded .title { white-space: normal; }
.open-link { display: inline-flex; align-items: center; gap: 4px; font-size: 12.5px; padding: 2px 8px; border-radius: var(--radius-sm); background: var(--color-accent-soft); }
.open-link:hover { text-decoration: none; filter: brightness(0.97); }
.detail { padding: 0 0 8px 19px; }
.meta { margin-top: 0; }
.summary { margin-top: 3px; line-height: 1.6; }
.source-path { margin-top: 3px; display: flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.source-path code { font-family: var(--font-mono); font-size: 12px; overflow-wrap: anywhere; }
.source-path button { padding: 1px 4px; border-color: transparent; color: var(--color-text-muted); }
.toggle { padding: 2px 4px; margin-top: 2px; margin-left: -4px; color: var(--color-text-muted); border-color: transparent; font-size: 12px; }
.raw pre { max-height: 320px; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; }
.unknown { color: var(--color-empty); font-size: 13px; margin: 6px 0 2px; }
.group-note { display: flex; align-items: center; gap: 5px; padding: 8px 4px 4px; font-size: 12px; color: var(--color-text-muted); }
li.product-doc .kind { color: var(--color-accent); }
.skills { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; margin: 6px 0 2px; font-size: 12.5px; }
.skills-label { font-size: 12px; }
.skill-chip { display: inline-flex; align-items: center; gap: 4px; padding: 1px 8px; border-radius: 999px; border: 1px solid var(--color-border); background: var(--color-surface-2); cursor: default; }
.skill-chip .how { color: var(--color-text-muted); font-size: 11.5px; }
.memory-chip { cursor: pointer; border-style: dashed; font: inherit; color: inherit; }
.memory-chip:hover { border-color: var(--color-border-strong); }
</style>
