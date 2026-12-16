<!--
  设定 › 数据库（管理员可见；设计见 docs/design/12 2.10、2.11 节）：用的是内置还是外部数据库、连接情况、版本、
  表结构版本、大小、连接池、自检发现的问题；内置数据库再显示最近一次备份和备份列表。
  最上面是地址：安装时的还是换过的、最近一次更换的结果，根账号在这里更换数据库地址、换回上一个。
  页面上不提供“恢复”按钮：恢复会覆盖现有数据，要由管理员在服务器上确认后执行 restore-db.sh。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { getDatabaseInfo } from '../../api/endpoints'
import type { DatabaseInfo } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { isAdmin } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import DatabaseLocationCard from './DatabaseLocationCard.vue'

const info = ref<DatabaseInfo | null>(null)
const error = ref('')
const loading = ref(false)

async function load() {
  loading.value = true
  error.value = ''
  try {
    info.value = await getDatabaseInfo()
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
onMounted(() => isAdmin.value && load())

const size = (bytes: number) =>
  bytes >= 1 << 30 ? `${(bytes / (1 << 30)).toFixed(1)} GB` : bytes >= 1 << 20 ? `${(bytes / (1 << 20)).toFixed(1)} MB` : `${Math.ceil(bytes / 1024)} KB`
const time = (iso?: string) => (iso ? new Date(iso).toLocaleString(dateLocale) : '')
</script>

<template>
  <div class="db-section">
    <div class="row">
      <h3>{{ t('数据库') }}</h3>
      <span class="spacer"></span>
      <button v-if="isAdmin" class="plain small" :disabled="loading" @click="load"><Icon name="refresh" :size="14" /> {{ loading ? t('检查中…') : t('重新检查') }}</button>
    </div>
    <p v-if="!isAdmin" class="banner">{{ t('数据库信息只有管理员能查看。') }}</p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <template v-if="info">
      <DatabaseLocationCard :info="info" @changed="load" />
      <section class="card">
        <table class="kv">
          <tbody>
            <tr>
              <th>{{ t('方式') }}</th>
              <td>
                <template v-if="info.location?.source === 'switched'">{{ t('网页上接的地址（加密存在数据目录里），备份和高可用由数据库管理员负责') }}</template>
                <template v-else-if="info.mode === 'builtin'">{{ t('内置：本机容器 simpleops-postgres，只监听本机，每天 03:30 自动备份') }}</template>
                <template v-else>{{ t('外部：你们自己的 PostgreSQL（高可用和备份由数据库管理员负责）') }}</template>
              </td>
            </tr>
            <tr><th>{{ t('连接') }}</th><td>{{ t('{target}（账号 {user}，schema {schema}），一次查询 {latency_ms} ms', { target: info.report.target, user: info.report.user, schema: info.report.schema, latency_ms: info.latency_ms }) }}</td></tr>
            <tr><th>{{ t('版本') }}</th><td>{{ info.report.server }}<template v-if="info.report.vector_version"> · pgvector {{ info.report.vector_version }}</template><span v-if="info.report.vector_version && info.report.vector_on_disk && info.report.vector_on_disk !== info.report.vector_version" class="muted">{{ t('（服务器上可升级到 {vector_on_disk}）', { vector_on_disk: info.report.vector_on_disk }) }}</span></td></tr>
            <tr><th>{{ t('字符集 / 时区') }}</th><td>{{ info.report.encoding }} / {{ info.report.timezone }}</td></tr>
            <tr>
              <th>{{ t('表结构版本') }}</th>
              <td>
                {{ t('{current}（程序认识到 {latest}）', { current: info.migrations?.current ?? '?', latest: info.migrations?.latest ?? '?' }) }}
                <span v-if="info.migrations?.pending?.length" class="muted">{{ t('，还有 {n} 个迁移脚本没执行（下次启动时自动执行）', { n: info.migrations.pending.length }) }}</span>
              </td>
            </tr>
            <tr><th>{{ t('大小') }}</th><td>{{ size(info.size_bytes) }}</td></tr>
            <tr><th>{{ t('连接池') }}</th><td>{{ t('最多 {max_open} 个，现在打开 {open} 个（使用中 {in_use}，空闲 {idle}）', { max_open: info.pool.max_open, open: info.pool.open, in_use: info.pool.in_use, idle: info.pool.idle }) }}</td></tr>
            <tr><th>{{ t('检查时间') }}</th><td class="muted">{{ time(info.checked_at) }}</td></tr>
          </tbody>
        </table>
      </section>

      <section v-if="info.report.problems?.length">
        <h4>{{ t('自检发现的问题') }}</h4>
        <ul class="problems">
          <li v-for="(p, i) in info.report.problems" :key="i" :class="p.level === 'fail' ? 'error-text' : 'warn'">
            {{ t(p.level === 'fail' ? '必须处理：{message}' : '建议处理：{message}', { message: p.message }) }}
          </li>
        </ul>
      </section>
      <p v-else class="muted small"><Icon name="check" :size="13" /> {{ t('自检全部通过。') }}</p>

      <section v-if="info.mode === 'builtin'">
        <h4>{{ t('备份') }}</h4>
        <p v-if="info.location?.source === 'switched'" class="banner">{{ t('现在用的是换过的库：下面的自动备份备的是安装时的内置库，不是现在这个库。新库的备份由它的管理员负责。') }}</p>
        <p v-if="!info.backup" class="banner">{{ t('还没有备份记录。每天 03:30 自动备份到 {backup_dir}；也可以在服务器上手动执行', { backup_dir: info.backup_dir }) }} <code>bash /usr/share/simpleops-agent/deploy/backup-db.sh</code>{{ t('。') }}</p>
        <p v-else class="banner" :class="{ error: !info.backup.ok }">
          {{ t('最近一次备份：{time}，{result}。目录里留着 {kept} 份。', { time: time(info.backup.at), result: info.backup.ok ? t('成功，{size}', { size: size(info.backup.bytes) }) : info.backup.message, kept: info.backup.kept }) }}
        </p>
        <div v-if="info.backups?.length" class="card table-card">
          <table>
            <thead><tr><th>{{ t('备份文件') }}</th><th>{{ t('大小') }}</th><th>{{ t('时间') }}</th></tr></thead>
            <tbody>
              <tr v-for="b in info.backups" :key="b.name">
                <td><code>{{ b.name }}</code></td>
                <td class="small">{{ size(b.bytes) }}</td>
                <td class="muted small">{{ time(b.at) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <p class="muted small">
          {{ t('恢复会用备份覆盖现有数据，只能在服务器上执行（会先确认、并自动把现在的数据再备份一份）：') }}<br />
          <code>bash /usr/share/simpleops-agent/deploy/restore-db.sh {{ info.backup_dir }}/{{ t('备份文件名') }}</code>
        </p>
      </section>
    </template>
  </div>
</template>

<style scoped>
section { margin-bottom: 20px; }
h4 { margin: 4px 0 8px; font-size: 14px; }
.kv th { width: 120px; }
.kv td, .kv th { font-size: 13px; }
.problems { margin: 0; padding-left: 18px; line-height: 1.8; font-size: 13px; }
.warn { color: var(--color-empty); }
code { font-size: 12px; }
</style>
