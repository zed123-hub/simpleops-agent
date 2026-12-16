<!--
  存储位置：数据存在哪个库、是安装时的地址还是换过的、最近一次更换的结果；
  根账号在这里“更换数据库地址”“换回上一个”（弹窗见 DatabaseSwitchDialog）。管理员只能看。
  知识库平台的网页里一样能换（换的是平台自己的库）。
  两处用到：
    - 知识库 › 设置（details）：再显示版本、大小、最近备份和知识库的文档/向量数；
    - 设定 › 数据库：那里已经有连接、版本、大小，只显示地址来源、上一个地址和按钮。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getDatabaseInfo } from '../../api/endpoints'
import type { DatabaseInfo, KBSettings } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { knowledgeLink } from '../../shared/knowledgeLink'
import { isAdmin, isRoot } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import DatabaseSwitchDialog from './DatabaseSwitchDialog.vue'

const props = defineProps<{ info?: DatabaseInfo | null; details?: boolean; stats?: KBSettings['stats'] }>()
const emit = defineEmits<{ changed: [] }>()

const own = ref<DatabaseInfo | null>(null)
const error = ref('')
const data = computed(() => props.info ?? own.value)
const loc = computed(() => data.value?.location ?? null)
const dialog = ref<'' | 'new' | 'previous'>('')

async function load() {
  if (props.info !== undefined || !isAdmin.value) return
  try {
    own.value = await getDatabaseInfo()
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
}
onMounted(load)

function finished() {
  dialog.value = ''
  if (props.info === undefined) load()
  emit('changed')
}

const size = (bytes: number) =>
  bytes >= 1 << 30 ? `${(bytes / (1 << 30)).toFixed(1)} GB` : bytes >= 1 << 20 ? `${(bytes / (1 << 20)).toFixed(1)} MB` : `${Math.ceil(bytes / 1024)} KB`
const time = (iso?: string) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')

/** 备份这一行：内置库且没换过时看最近一次备份；换过、外部库由各自的管理员负责 */
const backupLine = computed(() => {
  const d = data.value
  if (!d || !loc.value) return ''
  if (d.mode !== 'builtin') return t('由数据库管理员负责')
  if (loc.value.source === 'switched') return t('新库的备份由它的管理员负责（内置数据库的自动备份备的是安装时的库）')
  if (!d.backup) return t('还没有备份记录（每天 03:30 自动备份）')
  return d.backup.ok ? t('最近一次 {time}，{size}', { time: time(d.backup.at), size: size(d.backup.bytes) }) : t('最近一次失败：{message}', { message: d.backup.message })
})
</script>

<template>
  <div v-if="isAdmin" class="db-location">
    <p v-if="error" class="banner error">{{ error }}</p>
    <div v-if="loc" class="card body">
      <div class="head">
        <div class="where">
          <div class="name"><Icon name="database" :size="14" /> {{ details ? t('存储位置') : t('地址') }}</div>
          <div class="target">
            <strong>{{ loc.host }}:{{ loc.port }}</strong> / <strong>{{ loc.database }}</strong>
            <span class="muted small">{{ t('（账号 {user}）', { user: loc.user }) }}</span>
          </div>
          <div class="muted small">
            <template v-if="loc.source === 'install'">{{ t('安装时写进的地址（{path}）', { path: knowledgeLink.inPlatform ? '/etc/simpleops-knowledge/credentials/db_url' : '/etc/simpleops-agent/credentials/db_url' }) }}</template>
            <template v-else-if="loc.install_target">{{ t('换过的地址：{at} 由 {by} 更换；安装时的地址是 {install}', { at: time(loc.set_at), by: loc.by || '-', install: loc.install_target }) }}</template>
            <template v-else>{{ t('网页上接的地址：{at}，{by}', { at: time(loc.set_at), by: loc.by || '-' }) }}</template>
          </div>
        </div>
        <div v-if="isRoot" class="actions">
          <button class="small" :disabled="!!loc.progress.phase" @click="dialog = 'new'">{{ t('更换数据库地址') }}</button>
          <button v-if="loc.previous" class="small plain" :disabled="!!loc.progress.phase" :title="loc.previous.target" @click="dialog = 'previous'">
            {{ t('换回上一个（{target}）', { target: loc.previous.target }) }}
          </button>
        </div>
      </div>

      <table v-if="details && data" class="kv">
        <tbody>
          <tr><th>{{ t('版本') }}</th><td>{{ data.report.server }} · pgvector {{ data.report.vector_version || t('没装') }}</td></tr>
          <tr><th>{{ t('大小') }}</th><td>{{ size(data.size_bytes) }}<span v-if="stats" class="muted">{{ t('，知识库文档 {documents} 篇、向量 {embeddings} 条', { documents: stats.documents, embeddings: stats.embeddings }) }}</span></td></tr>
          <tr><th>{{ t('备份') }}</th><td>{{ backupLine }}</td></tr>
        </tbody>
      </table>

      <p v-if="loc.progress.phase" class="banner small"><Icon name="refresh" :size="13" /> {{ t('正在更换数据库地址（换到 {to}），服务马上重启。', { to: loc.progress.to }) }}</p>
      <p v-else-if="loc.last && !loc.last.ok" class="banner error small">
        {{ t('最近一次更换没成功（{at}，{from} → {to}），已自动换回。原因：{message}', { at: time(loc.last.at), from: loc.last.from, to: loc.last.to, message: loc.last.message || '-' }) }}
      </p>
      <p v-else-if="loc.last" class="muted small last">
        {{ t('最近一次更换：{at}，{from} → {to}，{by}', { at: time(loc.last.at), from: loc.last.from, to: loc.last.to, by: loc.last.by }) }}
      </p>
      <p v-if="details && !isRoot" class="muted small">{{ t('只有根账号能更换数据库地址。') }}</p>
    </div>
    <DatabaseSwitchDialog v-if="dialog && loc" :location="loc" :previous="dialog === 'previous'" @close="dialog = ''" @finished="finished" />
  </div>
</template>

<style scoped>
.body { padding: 12px 14px; margin-bottom: 16px; }
.head { display: flex; gap: 12px; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; }
.name { font-weight: 600; font-size: 13px; display: flex; align-items: center; gap: 6px; margin-bottom: 4px; }
.target { font-size: 13px; margin-bottom: 2px; word-break: break-all; }
.actions { display: flex; flex-direction: column; gap: 6px; align-items: flex-end; }
.kv { margin-top: 10px; }
.kv th { width: 80px; font-size: 13px; }
.kv td { font-size: 13px; }
.banner { margin: 10px 0 0; }
.last { margin: 8px 0 0; }
</style>
