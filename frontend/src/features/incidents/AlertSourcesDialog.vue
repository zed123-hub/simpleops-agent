<!--
  “告警接入”说明：这个环境登记了哪些告警来源、推送地址是什么、故障通知发到哪里。
  令牌不在网页上显示（由项目管理者在服务器上生成并分别交给监控系统和 Agent）。
  通知：按环境的通知规则（资源管理 › 环境卡片），这里只读显示每种事件发到哪里。
-->
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { listAlertSources } from '../../api/endpoints'
import type { AlertSourceInfo, NotifyEventId, NotifyPlan, Scope } from '../../api/types'
import { copyText } from '../../shared/clipboard'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { incidentHelp } from './help'
import { groupingText } from './labels'

const props = defineProps<{ scope: Scope }>()
const emit = defineEmits<{ close: [] }>()

const sources = ref<AlertSourceInfo[]>([])
const types = ref<string[]>([])
const plan = ref<NotifyPlan | null>(null)
const eventNames: { id: NotifyEventId; name: string }[] = [
  { id: 'incident_new', name: t('新故障') },
  { id: 'investigated', name: t('调查完成') },
  { id: 'investigated_manual', name: t('手动调查完成') },
  { id: 'resolved', name: t('已解决') },
  { id: 'task_result', name: t('任务结果') },
]
const loaded = ref(false)
const error = ref('')

const typeText: Record<string, string> = {
  alertmanager: 'Prometheus Alertmanager',
  grafana: t('Grafana 告警'),
  generic: t('通用 JSON'),
}

const origin = computed(() => window.location.origin)

onMounted(async () => {
  try {
    const data = await listAlertSources(props.scope)
    sources.value = data.sources
    types.value = data.types
    plan.value = data.notify ?? null
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loaded.value = true
  }
})

async function copy(text: string) {
  toast((await copyText(text)) ? t('已复制') : t('复制失败，请手动选择复制'))
}
</script>

<template>
  <Modal :title="t('告警接入')" width="680px" @close="emit('close')">
    <p class="lead-line small">{{ t('监控系统通过 webhook 把告警推给 Agent。') }}<HelpTip :text="incidentHelp.sources" /></p>
    <p v-if="error" class="banner error">{{ error }}</p>

    <h4>{{ t('告警来源') }}</h4>
    <div v-if="sources.length" class="sources">
      <div v-for="s in sources" :key="s.id" class="source card">
        <div class="row">
          <strong>{{ s.name }}</strong>
          <span class="badge">{{ typeText[s.type] ?? s.type }}</span>
          <span class="badge" :class="s.auto_investigate ? 'ok' : ''">{{ s.auto_investigate ? t('自动调查') : t('只记录，不自动调查') }}</span>
        </div>
        <p v-if="s.description" class="muted small">{{ s.description }}</p>
        <p v-if="s.grouping" class="muted small">{{ t('归并：{text}', { text: groupingText(s.grouping) }) }}</p>
        <div class="url">
          <code>POST {{ origin }}{{ s.webhook_path }}</code>
          <button class="icon" :title="t('复制地址')" @click="copy(origin + s.webhook_path)"><Icon name="copy" :size="14" /></button>
        </div>
      </div>
    </div>
    <p v-else-if="loaded" class="muted">
      {{ t('这个环境还没有登记告警来源。在“资源管理”里给环境加上') }} <code>alert_sources</code>{{ t('（每项写 id、type、name、token_ref）， 再把推送地址和令牌配置到监控系统里。') }}
    </p>

    <h4>{{ t('故障通知') }}</h4>
    <template v-if="plan">
      <dl class="plan">
        <template v-for="e in eventNames" :key="e.id">
          <dt>{{ e.name }}</dt>
          <dd :class="{ muted: !plan.events[e.id]?.length }">{{ plan.events[e.id]?.length ? plan.events[e.id].join(t('；')) : t('不发') }}</dd>
        </template>
      </dl>
      <p v-if="plan.problem" class="banner error">{{ plan.problem }}</p>
    </template>
    <p class="muted small">{{ t('在“资源管理 › 环境卡片 › 通知规则”里设置；渠道（邮件、飞书、企业微信、钉钉等）在“设定 › 通知”里添加。') }}</p>

    <h4>{{ t('支持的告警格式') }}</h4>
    <p class="muted small">
      {{ types.map((ty) => typeText[ty] ?? ty).join(t('、')) }} <HelpTip :text="incidentHelp.formats" :label="t('其他系统')" />
    </p>
  </Modal>
</template>

<style scoped>
h4 { margin: 16px 0 8px; font-size: 13.5px; }
.sources { display: flex; flex-direction: column; gap: 8px; }
.source { padding: 10px 12px; }
.source .row { gap: 8px; flex-wrap: wrap; }
.source p { margin: 6px 0 0; }
.url { display: flex; align-items: center; gap: 6px; margin-top: 8px; }
.plan { display: grid; grid-template-columns: max-content 1fr; gap: 4px 14px; margin: 0; font-size: 13px; }
.plan dt { color: var(--color-text-muted); }
.plan dd { margin: 0; overflow-wrap: anywhere; }
.url code { flex: 1; min-width: 0; overflow-wrap: anywhere; font-size: 12.5px; background: var(--color-code-bg); padding: 4px 8px; border-radius: 4px; }
</style>
