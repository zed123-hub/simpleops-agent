<!--
  “开发资料”页签：项目的现状，按类别（01-概要设计、02-详细设计、03-参数表……）列出知识库里的文档，
  每篇显示当前版本和最近一次是哪张开发单改的。可以导出给 Git（zip），管理员可以改类别。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { exportDevDocs, getDevDocs, type DevDocs } from '../../api/devworks'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { openKnowledgeDocument } from '../../shared/knowledgeLink'
import { formatTime } from '../../shared/markdown'
import { isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import { ago } from '../incidents/labels'
import DevTabs from './DevTabs.vue'
import LayoutDialog from './LayoutDialog.vue'
import { devHelp, stageKindText } from './labels'

const props = defineProps<{ scope: Scope; timezone: string }>()

const docs = ref<DevDocs | null>(null)
const loading = ref(false)
const error = ref('')
const exporting = ref(false)
const showLayout = ref(false)

const libraryText = computed(() =>
  docs.value?.environment ? t('{env}的环境库', { env: props.scope.environment_name || docs.value.environment }) : t('项目通用库'),
)
const total = computed(() => (docs.value ? docs.value.categories.reduce((n, c) => n + c.documents.length, 0) + docs.value.other.length : 0))

async function refresh() {
  loading.value = true
  try {
    docs.value = await getDevDocs(props.scope)
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
watch(() => props.scope, refresh, { immediate: true })

async function exportZip() {
  if (exporting.value || !docs.value) return
  exporting.value = true
  try {
    // 文件名只用英文：有的浏览器下载时不认中文名，会存成没有扩展名的“download”
    const suffix = docs.value.environment ? `-${props.scope.environment}` : ''
    await exportDevDocs(props.scope, `dev-docs-${props.scope.project_id}${suffix}.zip`)
  } catch (e) {
    toast((e as Error).message)
  } finally {
    exporting.value = false
  }
}

function onLayoutSaved() {
  showLayout.value = false
  refresh()
}
</script>

<template>
  <div class="page">
    <div class="page-inner">
      <div class="row head">
        <h2>{{ t('开发') }}</h2>
        <DevTabs active="docs" />
        <HelpTip :text="devHelp.devDocs" :label="t('开发资料说明')" />
        <span class="spacer"></span>
        <button class="icon" :title="t('刷新')" :disabled="loading" @click="refresh"><Icon name="refresh" /></button>
        <button v-if="isAdmin" :disabled="!docs" @click="showLayout = true"><Icon name="settings" /> {{ t('类别设置') }}</button>
        <button :disabled="!total || exporting" :title="t('打成 zip：解压到 Git 仓库里覆盖后提交')" @click="exportZip">
          <Icon name="download" /> {{ exporting ? t('导出中…') : t('导出给 Git') }}
        </button>
      </div>
      <p v-if="docs" class="lead-line">
        {{ t('项目的现状，放在{lib}的“{root}”文件夹里，一类一个文件夹。开发单定稿后合并进来，每次合并出一个新版本。', { lib: libraryText, root: docs.layout.root }) }}
      </p>
      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="docs">
        <section v-for="cat in docs.categories" :key="cat.id" class="card category">
          <header class="cat-head">
            <Icon name="folder" />
            <strong>{{ cat.name }}</strong>
            <span class="muted small">{{ stageKindText[cat.kind] }}</span>
            <span class="spacer"></span>
            <span class="muted small">{{ t('{n} 篇', { n: cat.documents.length }) }}</span>
          </header>
          <table v-if="cat.documents.length">
            <tbody>
              <tr v-for="doc in cat.documents" :key="doc.id">
                <td class="wide">
                  <a href="#" class="title" @click.prevent="openKnowledgeDocument(doc.id)">{{ doc.title }}</a>
                  <div class="muted small">{{ doc.note || t('（没有版本说明）') }}</div>
                </td>
                <td class="nowrap small">{{ t('第 {v} 版', { v: doc.version }) }}</td>
                <td class="nowrap muted small" :title="formatTime(doc.updated_at, timezone)">{{ ago(doc.updated_at) }}<div>{{ doc.updated_by }}</div></td>
              </tr>
            </tbody>
          </table>
          <p v-else class="empty muted small">{{ t('还没有文档：开发单的阶段选这个类别，定稿合并后会出现在这里。') }}</p>
        </section>
        <section v-if="docs.other.length" class="card category">
          <header class="cat-head">
            <Icon name="folder" />
            <strong>{{ t('其他') }}</strong>
            <span class="muted small">{{ t('“{root}”根文件夹里、不属于任何类别的文档（例如以前发布的）', { root: docs.layout.root }) }}</span>
          </header>
          <table>
            <tbody>
              <tr v-for="doc in docs.other" :key="doc.id">
                <td class="wide">
                  <a href="#" class="title" @click.prevent="openKnowledgeDocument(doc.id)">{{ doc.title }}</a>
                  <div class="muted small">{{ doc.note }}</div>
                </td>
                <td class="nowrap small">{{ t('第 {v} 版', { v: doc.version }) }}</td>
                <td class="nowrap muted small" :title="formatTime(doc.updated_at, timezone)">{{ ago(doc.updated_at) }}<div>{{ doc.updated_by }}</div></td>
              </tr>
            </tbody>
          </table>
        </section>
      </template>
    </div>
    <LayoutDialog v-if="showLayout && docs" :layout="docs.layout" @close="showLayout = false" @saved="onLayoutSaved" />
  </div>
</template>

<style scoped>
.head { margin-bottom: 4px; gap: 10px; }
.category { padding: 0; margin-bottom: 10px; overflow: hidden; }
.cat-head { display: flex; align-items: center; gap: 8px; padding: 9px 14px; border-bottom: 1px solid var(--color-border); background: var(--color-surface-2); }
.category table { width: 100%; }
.title { font-weight: 500; }
.empty { margin: 0; padding: 12px 14px; }
</style>
