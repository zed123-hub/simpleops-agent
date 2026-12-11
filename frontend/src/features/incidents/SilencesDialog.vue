<!--
  维护静默列表：这个环境的静默，生效中和还没开始的在前（最近 100 条）。
  每条显示条件、时间段、原因、命中了几条告警、谁设的；运维以上角色可以提前结束、新建。
-->
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { cancelSilence, listSilences } from '../../api/endpoints'
import type { Scope, Silence } from '../../api/types'
import { t } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { incidentHelp } from './help'
import { describeMatchers, silenceStateClass, silenceStateText } from './labels'
import SilenceForm from './SilenceForm.vue'

const props = defineProps<{ scope: Scope; timezone: string }>()
const emit = defineEmits<{ close: [] }>()

const silences = ref<Silence[]>([])
const loading = ref(false)
const error = ref('')
const showForm = ref(false)
const confirming = ref<Silence | null>(null)

async function refresh() {
  loading.value = true
  try {
    silences.value = (await listSilences(props.scope)).silences
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    loading.value = false
  }
}
onMounted(refresh)

function onSaved() {
  showForm.value = false
  refresh()
}

async function cancel() {
  if (!confirming.value) return
  try {
    await cancelSilence(confirming.value.id)
    toast(t('维护静默已提前结束'))
    confirming.value = null
    await refresh()
  } catch (e) {
    toast((e as Error).message)
  }
}

const live = (s: Silence) => s.state === 'active' || s.state === 'pending'
</script>

<template>
  <Modal :title="t('维护静默')" width="820px" @close="emit('close')">
    <p class="muted small intro">{{ t('维护、发布、压测期间不调查、不通知的告警条件。') }} <HelpTip :text="incidentHelp.silence" /></p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <div class="table-card">
      <table>
        <thead>
          <tr><th>{{ t('条件') }}</th><th>{{ t('状态') }}</th><th>{{ t('时间') }}</th><th>{{ t('命中') }}</th><th v-if="canOperate"></th></tr>
        </thead>
        <tbody>
          <tr v-for="s in silences" :key="s.id" :class="{ dim: !live(s) }">
            <td class="wide">
              <div class="mono small">{{ describeMatchers(s.matchers) }}</div>
              <div class="small">{{ s.reason }}</div>
              <div class="muted small">
                #{{ s.id }} · {{ s.created_by }}<template v-if="s.from_incident_id"> · <a :href="`#/incidents/${s.from_incident_id}`" @click="emit('close')">{{ t('故障 #{id}', { id: s.from_incident_id }) }}</a></template>
                <template v-if="s.cancelled_by"> · {{ t('{who} 提前结束', { who: s.cancelled_by }) }}</template>
              </div>
            </td>
            <td><span class="badge" :class="silenceStateClass[s.state]">{{ silenceStateText[s.state] ?? s.state }}</span></td>
            <td class="muted small nowrap">
              {{ formatTime(s.starts_at, timezone) }}<br />{{ t('到 {time}', { time: formatTime(s.cancelled_at ?? s.ends_at, timezone) }) }}
            </td>
            <td class="small nowrap">{{ t('{n} 条告警', { n: s.matched_count }) }}</td>
            <td v-if="canOperate" class="nowrap">
              <button v-if="live(s)" class="plain small" @click="confirming = s">{{ t('提前结束') }}</button>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-if="!silences.length && !loading" class="empty-state muted">{{ t('还没有维护静默。计划维护前在这里设一条，期间的告警就不会去调查和通知。') }}</p>
    </div>
    <template #footer>
      <button v-if="canOperate" class="plain" @click="showForm = true"><Icon name="plus" /> {{ t('新建维护静默') }}</button>
      <span class="spacer"></span>
      <button @click="emit('close')">{{ t('关闭') }}</button>
    </template>
  </Modal>

  <SilenceForm v-if="showForm" :scope="scope" :timezone="timezone" @close="showForm = false" @saved="onSaved" />

  <Modal v-if="confirming" :title="t('提前结束维护静默')" width="440px" @close="confirming = null">
    <p>{{ t('现在结束维护静默 #{id}？之后命中条件的告警会照常调查和通知；静默期间建的故障不会补调查。', { id: confirming.id }) }}</p>
    <template #footer>
      <button @click="confirming = null">{{ t('取消') }}</button>
      <button class="primary" @click="cancel">{{ t('提前结束') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.intro { margin: 0 0 10px; display: flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.mono { font-family: var(--font-mono); }
tr.dim td { opacity: 0.6; }
.empty-state { padding: 24px 16px; text-align: center; margin: 0; }
.spacer { flex: 1; }
</style>
