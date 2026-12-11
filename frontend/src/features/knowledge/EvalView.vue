<!--
  检索测试与评估：
    检索测试：输入一个问题，看 Agent 会检索到哪些段落、用的是哪种方式、每段是怎么命中的；
    评估题：一组“问题 → 应该检索到哪几篇文档”，一键跑一遍，对比关键词 / 向量 / 混合 / 混合+重排
            四种方式的命中率（前 5 条里有没有正确文档）和 MRR（正确文档排得越靠前越接近 1）。
  换向量模型、调检索参数前后各跑一次，就知道效果是变好还是变差。
  按库分（docs/design/19）：环境库标签下按当前环境检索（环境库 + 通用库），评估题属于这个环境；
  通用库标签下只查通用库，评估题也只算通用库的。
-->
<script setup lang="ts">
import { dateLocale, t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { kbMetaHelp } from './help'
import { computed, ref, watch } from 'vue'
import {
  createKBEvalCase,
  deleteKBEvalCase,
  listKBDocuments,
  listKBEvalCases,
  runKBEval,
  searchKB,
  updateKBEvalCase,
} from '../../api/endpoints'
import type { KBDocument, KBEvalCase, KBEvalReport, KBLibrary, KBSearchMode, KBSearchResult, Scope } from '../../api/types'
import { openPage } from '../../shared/browser'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { headingBelowTitle, withExtension, type EnvOption } from './folders'
import { libraryName } from './library'

const props = defineProps<{ scope: Scope; library: KBLibrary; environments: EnvOption[]; editable: boolean }>()
/** 检索范围：环境库标签按当前环境（环境库 + 通用库），通用库标签只查通用库 */
const searchScope = computed<Scope>(() => ({ ...props.scope, environment: props.library.environment }))
const libKey = computed(() => `${props.library.project_id}/${props.library.environment}`)

const modes: { id: KBSearchMode; label: string }[] = [
  { id: '', label: t('自动（按设定）') },
  { id: 'keyword', label: t('只用关键词') },
  { id: 'vector', label: t('只用向量') },
  { id: 'hybrid', label: t('关键词 + 向量') },
  { id: 'hybrid_rerank', label: t('关键词 + 向量 + 重排') },
]
const modeLabel = (m: string) => modes.find((x) => x.id === m)?.label ?? m
const matchText: Record<string, string> = { keyword: t('关键词'), vector: t('向量'), rerank: t('重排') }

// —— 检索测试 ——
const query = ref('')
const mode = ref<KBSearchMode>('')
const searching = ref(false)
const result = ref<KBSearchResult | null>(null)

async function search() {
  if (!query.value.trim()) return
  searching.value = true
  try {
    result.value = await searchKB(searchScope.value, query.value.trim(), mode.value)
  } catch (e) {
    toast((e as Error).message)
  } finally {
    searching.value = false
  }
}

// —— 评估题 ——
const cases = ref<KBEvalCase[]>([])
const docs = ref<KBDocument[]>([])
const report = ref<KBEvalReport | null>(null)
const running = ref(false)
const editing = ref<{ id: number; question: string; expected: number[]; note: string; filter: string } | null>(null)

const docTitle = computed(() => new Map(docs.value.map((d) => [d.id, d.title])))
const filteredDocs = computed(() => {
  const text = editing.value?.filter.trim().toLowerCase() ?? ''
  return docs.value.filter((d) => !text || d.title.toLowerCase().includes(text))
})

async function load() {
  try {
    // 应该检索到的文档可以在本库或通用库里（环境库的检索也查通用库）
    const common = { project_id: props.library.project_id, environment: '' }
    const [c, d, shared] = await Promise.all([
      listKBEvalCases(props.library),
      listKBDocuments(props.library),
      props.library.environment ? listKBDocuments(common) : Promise.resolve({ documents: [] }),
    ])
    cases.value = c.cases
    docs.value = [...d.documents, ...shared.documents]
  } catch (e) {
    toast((e as Error).message)
  }
}
watch(libKey, () => {
  result.value = null
  report.value = null
  load()
}, { immediate: true })

function edit(c?: KBEvalCase) {
  editing.value = c
    ? { id: c.id, question: c.question, expected: [...c.expected_doc_ids], note: c.note, filter: '' }
    : { id: 0, question: query.value.trim(), expected: [], note: '', filter: '' }
}

function toggleExpected(id: number) {
  const e = editing.value
  if (!e) return
  e.expected = e.expected.includes(id) ? e.expected.filter((x) => x !== id) : [...e.expected, id]
}

async function saveCase() {
  const e = editing.value
  if (!e) return
  const input = {
    project_id: props.library.project_id,
    environment: props.library.environment,
    question: e.question.trim(),
    expected_doc_ids: e.expected,
    note: e.note.trim(),
  }
  try {
    if (e.id) await updateKBEvalCase(e.id, input)
    else await createKBEvalCase(input)
    editing.value = null
    await load()
  } catch (err) {
    toast((err as Error).message)
  }
}

async function removeCase(c: KBEvalCase) {
  if (!window.confirm(t('删除评估题「{question}」？', { question: c.question }))) return
  try {
    await deleteKBEvalCase(c.id)
    await load()
  } catch (e) {
    toast((e as Error).message)
  }
}

async function run() {
  running.value = true
  try {
    report.value = await runKBEval(props.library)
  } catch (e) {
    toast((e as Error).message)
  } finally {
    running.value = false
  }
}

const percent = (n: number) => `${Math.round(n * 100)}%`

/** 某道题在某种方式下，第一个正确文档排第几 */
function rankText(caseId: number, mode: string): string {
  const r = report.value?.cases.find((x) => x.case_id === caseId)
  if (!r) return '—'
  return r.ranks[mode] ? t('第 {v} 名', { v: r.ranks[mode] }) : t('没检索到')
}
</script>

<template>
  <div class="eval">
    <section>
      <h4>{{ t('检索测试') }}</h4>
      <p class="muted small">
        <template v-if="library.environment">{{ t('按当前环境检索：{v} + 项目通用库，和 Agent 回答问题时用的是同一套检索。', { v: libraryName(library.environment, environments) }) }}</template>
        <template v-else>{{ t('只查项目通用库。要连环境库一起测，切到环境库标签。') }}</template>
      </p>
      <div class="row">
        <input v-model="query" class="grow" :placeholder="t('输入一个问题，例如：nginx 502 怎么排查')" @keydown.enter="search" />
        <select v-model="mode">
          <option v-for="m in modes" :key="m.id" :value="m.id">{{ m.label }}</option>
        </select>
        <button class="primary" :disabled="searching || !query.trim()" @click="search">{{ searching ? t('检索中…') : t('检索') }}</button>
        <button v-if="editable && query.trim()" :title="t('把这个问题加为评估题')" @click="edit()">{{ t('加为评估题') }}</button>
      </div>
      <template v-if="result">
        <p class="small muted">
          {{ t('实际方式：{v}', { v: modeLabel(result.mode) }) }}<template v-for="n in result.notes ?? []" :key="n"> · {{ n }}</template>
        </p>
        <ol v-if="result.hits?.length" class="hits">
          <li v-for="hit in result.hits" :key="hit.chunk_id" class="card hit">
            <div class="row">
              <a href="#" class="hit-title" @click.prevent="openPage({ kind: 'doc', documentId: hit.document_id, versionNo: hit.version_no, chunkSeq: hit.seq, startLine: hit.start_line, endLine: hit.end_line })">
                {{ withExtension(hit.title, hit.file_name) }}<template v-if="headingBelowTitle(hit.title, hit.heading)"> › {{ headingBelowTitle(hit.title, hit.heading) }}</template>
              </a>
              <span v-for="m in hit.matched_by ?? []" :key="m" class="badge running">{{ matchText[m] ?? m }}</span>
              <span v-if="hit.outdated" class="badge warn">{{ t('可能过期') }}</span>
              <span class="badge" :title="hit.environment ? t('只有这个环境查得到') : t('项目的所有环境都查得到')">{{ libraryName(hit.environment ?? '', environments) }}</span>
              <span class="spacer"></span>
              <span class="muted small" :title="t('分数只在同一次检索里可以比较')">{{ t('分数 {score}', { score: hit.score.toFixed(3) }) }}</span>
            </div>
            <p class="snippet small">{{ hit.content.slice(0, 220) }}{{ hit.content.length > 220 ? '…' : '' }}</p>
            <p class="muted small">{{ t('第 {version} 版 · 第 {from}–{to} 行 · 负责人 {owner}', { version: hit.version_no, from: hit.start_line, to: hit.end_line, owner: hit.owner || t('未指定') }) }}</p>
          </li>
        </ol>
        <p v-else class="muted">{{ t('没有检索到相关内容。') }}</p>
      </template>
    </section>

    <section>
      <div class="row">
        <h4>{{ t('评估题') }}</h4>
        <span class="spacer"></span>
        <button v-if="editable" @click="edit()"><Icon name="plus" :size="14" /> {{ t('新增') }}</button>
        <button class="primary" :disabled="running || !cases.length" @click="run">{{ running ? t('评估中…') : t('运行评估') }}</button>
      </div>
      <p class="muted small">{{ t('每道题写一个真实会问的问题，并选出“应该检索到”的文档。题目越贴近实际越有参考价值，建议至少 10 道。') }}</p>

      <div v-if="report" class="card report">
        <p class="small muted">{{ t('{v} 运行，看前 {top_k} 条结果', { v: new Date(report.ran_at).toLocaleString(dateLocale), top_k: report.top_k }) }}</p>
        <table>
          <thead><tr><th>{{ t('检索方式') }}</th><th>{{ t('命中率') }}</th><th>MRR</th><th>{{ t('说明') }}</th></tr></thead>
          <tbody>
            <tr v-for="m in report.modes" :key="m.mode" :class="{ muted: !m.available }">
              <td>{{ m.label }}</td>
              <td>{{ m.available ? percent(m.hit_rate) : '—' }}</td>
              <td>{{ m.available ? m.mrr.toFixed(2) : '—' }}</td>
              <td class="small">{{ m.note }}</td>
            </tr>
          </tbody>
        </table>
      </div>

      <div v-if="cases.length" class="card table-card">
        <table>
          <thead>
            <tr>
              <th>{{ t('问题') }}</th>
              <th>{{ t('应该检索到') }}</th>
              <th v-for="m in report?.modes.filter((x) => x.available) ?? []" :key="m.mode" :title="m.label">{{ m.label }}</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="c in cases" :key="c.id">
              <td class="wide">{{ c.question }}<div v-if="c.note" class="muted small">{{ c.note }}</div></td>
              <td class="small">{{ c.expected_doc_ids.map((id) => docTitle.get(id) ?? t('#{id}（已删除）', { id })).join(t('、')) || '—' }}</td>
              <td v-for="m in report?.modes.filter((x) => x.available) ?? []" :key="m.mode" class="small nowrap">
                {{ rankText(c.id, m.mode) }}
              </td>
              <td class="nowrap">
                <template v-if="editable">
                  <button class="icon" :title="t('修改')" @click="edit(c)"><Icon name="edit" /></button>
                  <button class="icon danger" :title="t('删除')" @click="removeCase(c)"><Icon name="trash" /></button>
                </template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="muted">{{ t('还没有评估题。') }}</p>
    </section>

    <Modal v-if="editing" :title="editing.id ? t('修改评估题') : t('新增评估题')" width="600px" @close="editing = null">
      <label class="field"><span>{{ t('问题') }}</span><input v-model="editing.question" maxlength="500" /></label>
      <div class="field">
        <span>{{ t('应该检索到的文档') }} <HelpTip :text="kbMetaHelp.expected" /> <span class="muted small">{{ t('已选 {n} 篇', { n: editing.expected.length }) }}</span></span>
        <input v-model="editing.filter" :placeholder="t('按标题筛选')" />
        <div class="doc-list">
          <label v-for="d in filteredDocs" :key="d.id" class="check doc-option">
            <input type="checkbox" :checked="editing.expected.includes(d.id)" @change="toggleExpected(d.id)" /> {{ d.title }}
          </label>
        </div>
      </div>
      <label class="field"><span>{{ t('备注') }} <HelpTip :text="kbMetaHelp.note" /></span><input v-model="editing.note" maxlength="200" /></label>
      <template #footer>
        <button @click="editing = null">{{ t('取消') }}</button>
        <button class="primary" :disabled="!editing.question.trim() || !editing.expected.length" @click="saveCase">{{ t('保存') }}</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
section { margin-bottom: 26px; }
h4 { margin: 0 0 4px; font-size: 15px; }
.grow { flex: 1; }
.hits { list-style: none; padding: 0; margin: 10px 0 0; display: flex; flex-direction: column; gap: 8px; }
.hit { padding: 8px 12px; }
.hit-title { font-weight: 500; }
.hit .badge { margin-left: 4px; }
.snippet { margin: 4px 0; white-space: pre-wrap; overflow-wrap: anywhere; line-height: 1.6; }
.hit p { margin: 2px 0; }
.report { padding: 6px 12px 4px; margin: 10px 0; }
.doc-list { max-height: 240px; overflow: auto; border: 1px solid var(--color-border); border-radius: var(--radius-sm); padding: 4px 8px; }
.doc-option { margin-top: 4px; }
</style>
