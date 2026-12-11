<!--
  上传文档到知识库：可以一次选多个文件、整个文件夹，也可以传 zip（文件夹和压缩包里的目录会变成知识库目录）。
  支持 Word、Excel、PPT、PDF（有文字层的）、Markdown、纯文字、CSV、代码和脚本（见 docs/design/15），
  单个 50MB 以内，一次合计 200MB 以内；原件原样保存，点开来源能看原样。旧版 .doc/.xls/.ppt 不支持。
  配置了图片理解模型（设定 › 模型）后，单独的图片和文件里的图片在后台逐张识别，结果里显示有几张在识别（docs/design/18）。
  同一目录里标题相同的文档会更新成新版本，内容没变的跳过。上传完逐个文件显示结果。
  知识库只记以知识库为根的路径（文档所在目录 + 文件名），不记原件在本地或压缩包里的位置；
  整个文件夹或 zip 上传时，所有文件共用的最外层目录（所选文件夹本身、项目根目录）不建，里面的内容直接放到当前目录下。
  压缩包里的压缩包和软件包不解开，在结果里列成跳过。
  上传固定进一个库（侧栏当前环境的环境库，或管理员在“项目通用库”标签里传），顶部写清楚导入到哪里；
  放进通用库时要勾选确认（LibraryTarget.vue，docs/design/19）。不再检查文件名、路径里的环境名。
-->
<script setup lang="ts">
import { t } from '../../shared/i18n'
import { kbMetaHelp } from './help'
import { computed, ref } from 'vue'
import { uploadKBFiles, type KBUploadFile } from '../../api/endpoints'
import type { KBLibrary, KBUploadResult, Scope, SensitiveFinding, SensitiveMode } from '../../api/types'
import Modal from '../../shared/ui/Modal.vue'
import { sensitiveFindings, type EnvOption } from './folders'
import { libraryTarget } from './library'
import LibraryTarget from './LibraryTarget.vue'
import SensitiveConfirm from './SensitiveConfirm.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { kbUploadHelp } from './help'

const props = defineProps<{
  scope: Scope
  library: KBLibrary
  environments: EnvOption[]
  folderId: number | null
  folderName: string
}>()
const emit = defineEmits<{ close: []; uploaded: [] }>()

const files = ref<KBUploadFile[]>([])
const skippedInFolder = ref(0) // 文件夹里不支持的、隐藏的文件，没有加进来
const owner = ref('')
const keepSensitive = ref(false)
const busy = ref(false)
const error = ref('')
const findings = ref<SensitiveFinding[] | null>(null)
const result = ref<KBUploadResult | null>(null)
const dragging = ref(false)
const ack = ref(false) // 放进通用库时的确认
/** 这次上传导入到哪里（结果里也写一遍） */
const targetText = computed(() => libraryTarget(props.scope, props.library, props.environments))
const needsAck = computed(() => !props.library.environment)

const actionText: Record<string, string> = {
  created: t('新建'),
  updated: t('更新为新版本'),
  unchanged: t('内容没变，跳过'),
  skipped: t('跳过'),
  failed: t('失败'),
}
/** 选择文件时的类型过滤（只是方便挑选，真正的判断在后端按文件内容做） */
const EXTENSIONS = ('.docx,.docm,.xlsx,.xlsm,.pptx,.pdf,.drawio,.dio,.drawio.svg,.vsdx,.vsdm,.md,.markdown,.txt,.log,.csv,.tsv,.json,.yaml,.yml,.xml,.ini,.conf,.cfg,' +
  '.toml,.properties,.sh,.bash,.ps1,.bat,.py,.go,.java,.js,.ts,.vue,.c,.h,.cpp,.cs,.rs,.rb,.php,.pl,.lua,.sql,.tf,.hcl,.groovy,.kt,.proto,.dockerfile,' +
  '.png,.jpg,.jpeg,.gif,.webp,.bmp,.tif,.tiff').split(',')
const ACCEPT = ['.zip', ...EXTENSIONS].join(',')
const MAX_TOTAL_MB = 200
const MAX_FILES = 1000
const kindNames: Record<string, string> = { docx: 'Word', xlsx: 'Excel', pptx: 'PPT', pdf: 'PDF', code: t('代码'), csv: 'CSV', markdown: t('文字'), image: t('图片'), drawio: 'draw.io', visio: 'Visio' }
/** 这次上传一共有几张图片要在后台识别 */
const imagesPending = computed(() => result.value?.items.reduce((n, i) => n + (i.images_pending ?? 0), 0) ?? 0)
const totalMB = computed(() => files.value.reduce((n, f) => n + f.file.size, 0) / 1024 / 1024)
const tooBig = computed(() => totalMB.value > MAX_TOTAL_MB || files.value.length > MAX_FILES)
const SHOWN = 50 // 文件很多时列表只显示前 50 个

/** 文件夹里所有文件共用的最外层目录（和后端 rag.commonTopDir 一样），上传时这一层不建；没有就是空 */
const commonTop = computed(() => {
  let top = ''
  for (const f of files.value) {
    if (!f.path) continue
    const i = f.path.indexOf('/')
    const first = i > 0 ? f.path.slice(0, i) : ''
    if (!first || (top && top !== first)) return ''
    top = first
  }
  return top
})

/** 文件夹里的文件要不要：跳过隐藏文件（.git、.DS_Store……）、系统文件和不支持的类型；文件夹里的 zip 也跳过 */
function wanted(relPath: string): boolean {
  const parts = relPath.split('/')
  if (parts.some((p) => p.startsWith('.') || p === '__MACOSX') || parts[parts.length - 1] === 'Thumbs.db') return false
  const name = parts[parts.length - 1].toLowerCase()
  return EXTENSIONS.some((ext) => name.endsWith(ext)) || name === 'dockerfile' || name === 'makefile'
}

function add(list: KBUploadFile[]) {
  const seen = new Set(files.value.map((f) => f.path || f.file.name))
  files.value = [...files.value, ...list.filter((f) => !seen.has(f.path || f.file.name))]
  result.value = null
}

/** 选择或拖进来的单个文件 */
function addFiles(list: FileList | File[] | null | undefined) {
  if (list) add(Array.from(list).map((file) => ({ file, path: '' })))
}

/** 选择的整个文件夹：浏览器给出每个文件的相对路径（webkitRelativePath，带所选文件夹的名字） */
function addFolder(list: FileList | null) {
  if (!list) return
  const picked: KBUploadFile[] = []
  for (const file of Array.from(list)) {
    const path = file.webkitRelativePath || file.name
    if (wanted(path)) picked.push({ file, path })
    else skippedInFolder.value++
  }
  add(picked)
}

/** 读出拖进来的文件夹里的全部文件（readEntries 一次最多给 100 个，要读到空为止） */
async function walkEntry(entry: FileSystemEntry, out: KBUploadFile[]) {
  if (entry.isFile) {
    const file = await new Promise<File>((resolve, reject) => (entry as FileSystemFileEntry).file(resolve, reject))
    const path = entry.fullPath.replace(/^\/+/, '')
    if (wanted(path)) out.push({ file, path })
    else skippedInFolder.value++
    return
  }
  const reader = (entry as FileSystemDirectoryEntry).createReader()
  for (;;) {
    const batch = await new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject))
    if (!batch.length) break
    for (const child of batch) await walkEntry(child, out)
  }
}

/** 拖进来的东西：文件夹按目录结构展开，文件照常加入 */
async function onDrop(event: DragEvent) {
  dragging.value = false
  const items = Array.from(event.dataTransfer?.items ?? [])
  // 必须在事件处理函数返回前取出 entry，之后 dataTransfer 就不能用了
  const entries = items.map((item) => item.webkitGetAsEntry?.() ?? null)
  if (!entries.some((e) => e?.isDirectory)) {
    addFiles(event.dataTransfer?.files)
    return
  }
  const plain: File[] = []
  const fromFolders: KBUploadFile[] = []
  try {
    for (let i = 0; i < entries.length; i++) {
      const entry = entries[i]
      if (entry?.isDirectory) await walkEntry(entry, fromFolders)
      else {
        const file = items[i].getAsFile()
        if (file) plain.push(file)
      }
    }
  } catch {
    error.value = t('读取拖进来的文件夹失败，请改用“选择文件夹”')
  }
  addFiles(plain)
  add(fromFolders)
}

/** 上传。一个文件时发现敏感信息会先问；多个文件时按选项统一处理（默认打码）。 */
async function upload(mode?: SensitiveMode) {
  busy.value = true
  error.value = ''
  try {
    const sensitive: SensitiveMode = mode ?? (keepSensitive.value ? 'keep' : files.value.length > 1 ? 'mask' : '')
    result.value = await uploadKBFiles(props.library, props.folderId, files.value, sensitive, owner.value.trim())
    findings.value = null
    files.value = []
    skippedInFolder.value = 0
    ack.value = false
    emit('uploaded')
  } catch (e) {
    const list = sensitiveFindings(e)
    if (list) findings.value = list
    else error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Modal :title="t('上传文档')" width="640px" @close="emit('close')">
    <LibraryTarget v-model="ack" :scope="scope" :library="library" :environments="environments" :folder-name="folderName" />
    <p class="small lead-line">{{ t('支持的格式和大小') }} <HelpTip :text="kbUploadHelp.formats" :label="t('支持的格式')" /></p>
    <label
      class="drop"
      :class="{ dragging }"
      @dragover.prevent="dragging = true"
      @dragleave="dragging = false"
      @drop.prevent="onDrop"
    >
      <input type="file" multiple :accept="ACCEPT" @change="addFiles(($event.target as HTMLInputElement).files)" />
      {{ t('把文件或文件夹拖到这里，或者') }}<span class="link">{{ t('点击选择文件') }}</span>
    </label>
    <div class="pick-folder small">
      <label class="link">
        <input
          type="file"
          webkitdirectory
          @change="addFolder(($event.target as HTMLInputElement).files); ($event.target as HTMLInputElement).value = ''"
        />{{ t('选择整个文件夹') }}
      </label>
      <HelpTip :text="kbUploadHelp.folder" />
    </div>
    <ul v-if="files.length" class="files small">
      <li v-for="f in files.slice(0, SHOWN)" :key="f.path || f.file.name">
        {{ f.path || f.file.name }} <span class="muted">{{ t('（{v} KB）', { v: (f.file.size / 1024).toFixed(1) }) }}</span>
        <button class="plain small" @click="files = files.filter((x) => x !== f)">{{ t('移除') }}</button>
      </li>
      <li v-if="files.length > SHOWN" class="muted">{{ t('……还有 {v} 个', { v: files.length - SHOWN }) }}</li>
      <li class="muted" :class="{ 'error-text': tooBig }">
        {{ t('共 {n} 个，{v} MB', { n: files.length, v: totalMB.toFixed(2) }) }}<template v-if="tooBig">{{ t('，超过一次 {MAX_TOTAL_MB}MB / {MAX_FILES} 个的上限，请分几次传', { MAX_TOTAL_MB, MAX_FILES }) }}</template>
        <template v-if="skippedInFolder">{{ t('；文件夹里有 {skippedInFolder} 个不支持或隐藏的文件没有加进来', { skippedInFolder }) }}</template>
      </li>
      <li v-if="commonTop" class="muted top-hint">
        {{ t('“{commonTop}”这一层不建目录，里面的文件和子目录直接放到“{folderName}”下', { commonTop, folderName }) }}
      </li>
    </ul>
    <label class="field"><span>{{ t('负责人') }} <HelpTip :text="kbMetaHelp.uploadOwner" /></span><input v-model="owner" maxlength="50" :placeholder="t('例如：张三')" /></label>
    <label class="check">
      <input v-model="keepSensitive" type="checkbox" /> {{ t('发现疑似密码、密钥时原样保存（默认打码；只传一个文件时会先问你）') }}
    </label>

    <SensitiveConfirm v-if="findings" :findings="findings" :busy="busy" @choose="upload" @cancel="findings = null" />
    <p v-if="error" class="banner error">{{ error }}</p>

    <div v-if="result" class="result">
      <p class="small">
        {{ t('已导入到') }} <strong>{{ targetText }}</strong>{{ t('（{folderName}）：新建 {v}、更新 {v2}、没变 {v3}、跳过 {v4}、失败 {v5}', { folderName, v: result.counts.created ?? 0, v2: result.counts.updated ?? 0, v3: result.counts.unchanged ?? 0, v4: result.counts.skipped ?? 0, v5: result.counts.failed ?? 0 }) }}
      </p>
      <p v-if="imagesPending" class="small banner">
        {{ t('共 {imagesPending} 张图片在后台交给图片理解模型识别，识别完自动保存成新版本；文档列表里能看到进度。', { imagesPending }) }}
      </p>
      <table class="small">
        <tbody>
          <tr v-for="item in result.items" :key="item.name">
            <td>{{ item.name }}</td>
            <td :class="{ 'error-text': item.action === 'failed' }">
              {{ actionText[item.action] ?? item.action }}<template v-if="item.version_no">{{ t('（第 {version_no} 版）', { version_no: item.version_no }) }}</template>
              <template v-if="item.kind"> · {{ kindNames[item.kind] ?? item.kind }}</template>
              <template v-if="item.reason">{{ t('：{reason}', { reason: item.reason }) }}</template>
              <div v-for="w in item.warnings ?? []" :key="w" class="warn-line">{{ w }}</div>
              <div v-if="item.images_pending" class="muted">{{ t('{images_pending} 张图片在后台识别', { images_pending: item.images_pending }) }}</div>
              <div v-if="item.sensitive?.length" class="muted">
                {{ t('敏感信息：{list}', { list: item.sensitive.map((s) => t(s.masked ? '{kind} {count} 处已打码' : '{kind} {count} 处原样保留', { kind: s.kind, count: s.count })).join(t('、')) }) }}
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <template #footer>
      <button @click="emit('close')">{{ result ? t('关闭') : t('取消') }}</button>
      <button class="primary" :disabled="busy || !files.length || tooBig || !!findings || (needsAck && !ack)" @click="upload()">{{ busy ? t('上传中…') : t('上传') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.drop { display: block; margin-top: 10px; padding: 26px; text-align: center; border: 1.5px dashed var(--color-border-strong); border-radius: var(--radius); color: var(--color-text-muted); cursor: pointer; }
.drop.dragging { border-color: var(--color-accent); background: var(--color-accent-soft); }
.drop input { display: none; }
.link { color: var(--color-accent); margin-left: 2px; }
.files { margin: 10px 0 0; padding-left: 18px; line-height: 1.8; max-height: 240px; overflow: auto; }
.pick-folder { margin-top: 6px; }
.pick-folder input { display: none; }
.pick-folder .link { cursor: pointer; margin-left: 0; }
.result { margin-top: 14px; }
.result td { padding: 5px 8px; }
.warn-line { color: var(--color-empty); }
</style>
