<!--
  设定 › 操作日志（管理员；设计见 docs/design/12 4.3 节）：谁在什么时候做了什么修改。
  日志只增不改（数据库里禁止修改和删除），包括知识库增删改、发布草稿、解决故障、改设定、登录和账号管理等。
  可以按人、按操作类型、按日期筛选；每次读 100 条，往下点“更早的”。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { listAuditLogs } from '../../api/endpoints'
import type { AuditLog } from '../../api/types'
import { dateLocale, t } from '../../shared/i18n'
import { isAdmin, roleLabels } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { usageHelp } from './help'

const PAGE = 100
const logs = ref<AuditLog[]>([])
const error = ref('')
const loading = ref(false)
const more = ref(false)
const actor = ref('')
const action = ref('')
const from = ref('')
const to = ref('')
const open = ref<Record<number, boolean>>({})

// 按操作类型的前缀筛选（例如 knowledge 匹配 knowledge.document.create 等）。
const actions: { id: string; label: string }[] = [
  { id: '', label: t('全部操作') },
  { id: 'knowledge', label: t('知识库') },
  { id: 'incident', label: t('故障') },
  { id: 'task', label: t('任务') },
  { id: 'auth', label: t('登录、退出和改密码') },
  { id: 'auth.login.failed', label: t('只看登录失败') },
  { id: 'access', label: t('账号管理') },
  { id: 'model', label: t('模型') },
  { id: 'skill', label: t('技能') },
  { id: 'capabilities', label: t('工具开关') },
  { id: 'inventory', label: t('资源登记') },
  { id: 'credentials', label: t('凭据') },
  { id: 'conversations', label: t('删除会话') },
]

async function load(append = false) {
  loading.value = true
  error.value = ''
  try {
    const { logs: page } = await listAuditLogs({
      actor: actor.value,
      action: action.value,
      from: from.value ? new Date(`${from.value}T00:00:00`) : undefined,
      to: to.value ? new Date(`${to.value}T23:59:59`) : undefined,
      beforeId: append ? logs.value[logs.value.length - 1]?.id : undefined,
      limit: PAGE,
    })
    logs.value = append ? [...logs.value, ...page] : page
    more.value = page.length === PAGE
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
onMounted(() => isAdmin.value && load())

const time = (iso: string) => new Date(iso).toLocaleString(dateLocale)
const hasDetail = (log: AuditLog) => log.detail !== null && log.detail !== undefined && JSON.stringify(log.detail) !== '{}'
</script>

<template>
  <div class="audit">
    <h3>{{ t('操作日志') }} <HelpTip :text="usageHelp.audit" :label="t('操作日志说明')" /></h3>
    <p v-if="!isAdmin" class="banner">{{ t('操作日志只有管理员能查看。') }}</p>
    <template v-else>
      <div class="row filters">
        <input v-model="actor" :placeholder="t('谁（名字）')" @keydown.enter="load()" />
        <select v-model="action" @change="load()">
          <option v-for="a in actions" :key="a.id" :value="a.id">{{ a.label }}</option>
        </select>
        <input v-model="from" type="date" :title="t('从哪天')" @change="load()" />
        <span class="muted">{{ t('到') }}</span>
        <input v-model="to" type="date" :title="t('到哪天')" @change="load()" />
        <button :disabled="loading" @click="load()"><Icon name="refresh" :size="14" /> {{ t('查询') }}</button>
      </div>
      <p v-if="error" class="banner error">{{ error }}</p>
      <div v-if="logs.length" class="card table-card">
        <table>
          <thead><tr><th>{{ t('时间') }}</th><th>{{ t('谁') }}</th><th>{{ t('做了什么') }}</th><th>{{ t('来源 IP') }}</th></tr></thead>
          <tbody>
            <template v-for="log in logs" :key="log.id">
              <tr>
                <td class="muted small nowrap">{{ time(log.at) }}</td>
                <td class="small">{{ log.actor }}<div class="muted">{{ roleLabels[log.role] ?? log.role }}</div></td>
                <td class="wide">
                  {{ log.summary }}
                  <div class="muted small">
                    {{ log.action }}<template v-if="log.target_id"> · {{ log.target_type }} #{{ log.target_id }}</template>
                    <button v-if="hasDetail(log)" class="plain small" @click="open[log.id] = !open[log.id]">{{ open[log.id] ? t('收起') : t('详情') }}</button>
                  </div>
                  <pre v-if="open[log.id]">{{ JSON.stringify(log.detail, null, 2) }}</pre>
                </td>
                <td class="muted small nowrap">{{ log.ip }}</td>
              </tr>
            </template>
          </tbody>
        </table>
      </div>
      <p v-else-if="!loading && !error" class="muted">{{ t('没有符合条件的记录。') }}</p>
      <button v-if="more" class="load-more" :disabled="loading" @click="load(true)">{{ loading ? t('读取中…') : t('更早的') }}</button>
    </template>
  </div>
</template>

<style scoped>
.filters { flex-wrap: wrap; margin-bottom: 12px; }
.filters input:not([type='date']) { width: 160px; }
pre { max-height: 240px; overflow: auto; }
.load-more { margin-top: 10px; }
</style>
