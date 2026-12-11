<!--
  组织约束：团队对所有开发单的统一要求（网段规划、命名规范、安全基线……）。
  两份：本环境约束（运维能改）和项目通用约束（对所有环境生效，管理员能改）。起草时两份合在一起交给 Agent，
  “规则”几项程序直接拿来检查参数表（后端 backend/internal/devwork/constraints.go）。
-->
<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { getDevConstraints, saveDevConstraints, type DevConstraint, type DevConstraints } from '../../api/devworks'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { canOperate, isAdmin } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Modal from '../../shared/ui/Modal.vue'
import { devHelp } from './labels'

const props = defineProps<{ scope: Scope; timezone: string }>()
const emit = defineEmits<{ close: [] }>()

type Which = 'environment' | 'project'

/** 编辑中的一份：列表类的规则用多行文字编辑（一行一个），保存时再拆开 */
interface Form {
  content: string
  allowed: string
  reserved: string
  ports: string
  required: string
}

const tab = ref<Which>('environment')
const data = ref<DevConstraints | null>(null)
const forms = reactive<Record<Which, Form>>({
  environment: { content: '', allowed: '', reserved: '', ports: '', required: '' },
  project: { content: '', allowed: '', reserved: '', ports: '', required: '' },
})
const error = ref('')
const saving = ref(false)

const current = computed<DevConstraint | null>(() => data.value?.[tab.value] ?? null)
const editable = computed(() => (tab.value === 'project' ? isAdmin.value : canOperate.value))
const form = computed(() => forms[tab.value])

function fill(which: Which, c: DevConstraint) {
  forms[which] = {
    content: c.content,
    allowed: c.rules.allowed_cidrs.join('\n'),
    reserved: c.rules.reserved_cidrs.join('\n'),
    ports: c.rules.forbidden_public_ports.join(', '),
    required: c.rules.required_params.join('\n'),
  }
}

async function load() {
  try {
    data.value = await getDevConstraints(props.scope)
    fill('environment', data.value.environment)
    fill('project', data.value.project)
  } catch (e) {
    error.value = (e as Error).message
  }
}
load()

const lines = (text: string) => text.split(/[\n,，、]+/).map((s) => s.trim()).filter(Boolean)

async function save() {
  if (saving.value || !data.value) return
  const f = form.value
  const ports: number[] = []
  for (const p of lines(f.ports.replace(/\s+/g, ','))) {
    const n = Number(p)
    if (!Number.isInteger(n)) {
      toast(t('端口要写数字：{value}', { value: p }))
      return
    }
    ports.push(n)
  }
  saving.value = true
  try {
    const saved = await saveDevConstraints(props.scope.project_id, tab.value === 'project' ? '' : props.scope.environment, {
      content: f.content,
      rules: { allowed_cidrs: lines(f.allowed), reserved_cidrs: lines(f.reserved), forbidden_public_ports: ports, required_params: lines(f.required) },
    })
    data.value = { ...data.value, [tab.value]: saved }
    fill(tab.value, saved)
    toast(t('已保存，之后起草和检查都按新的约束'))
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="t('组织约束')" width="680px" @close="emit('close')">
    <p class="lead-line">
      {{ t('网段规划、命名规范、安全基线这类每张开发单都要遵守的要求，写一次，所有阶段起草时都交给 Agent，检查参数表时也按它判断。') }}
      <HelpTip :text="devHelp.constraints" />
    </p>
    <p v-if="error" class="banner error">{{ error }}</p>
    <template v-if="data">
      <div class="seg" role="tablist">
        <button role="tab" :class="{ active: tab === 'environment' }" @click="tab = 'environment'">{{ t('本环境（{env}）', { env: scope.environment }) }}</button>
        <button role="tab" :class="{ active: tab === 'project' }" @click="tab = 'project'">{{ t('项目通用') }}</button>
      </div>
      <p class="muted small scope-note">
        <span>{{ tab === 'project' ? t('对项目的所有环境生效，只有管理员能改。') : t('只对这个环境生效，和项目通用约束合在一起用。') }}</span>
        <span class="updated">
          {{ current?.id ? t('{by} 更新于 {time}', { by: current.updated_by, time: formatTime(current.updated_at, timezone) }) : t('还没写过。') }}
        </span>
      </p>

      <div class="field">
        <label>{{ t('说明（原样交给 Agent）') }}</label>
        <textarea
          v-model="form.content"
          rows="7"
          maxlength="20000"
          :readonly="!editable"
          :placeholder="t('例如：\n- 主机名用 项目-角色-序号（demo-k8s-01）\n- 只用 Rocky Linux 9；时区 Asia/Tokyo\n- 数据库只允许应用子网访问；SSH 只对堡垒机开放')"
        ></textarea>
      </div>

      <div class="rules">
        <div class="field">
          <label>{{ t('允许的网段') }}</label>
          <textarea v-model="form.allowed" rows="3" :readonly="!editable" :placeholder="t('一行一个，例如 10.0.0.0/8；空表示不限')"></textarea>
          <span class="muted small">{{ t('新划分的网段（VPC、子网、Pod / Service 网段）都要在这里面，否则提醒。') }}</span>
        </div>
        <div class="field">
          <label>{{ t('保留网段') }}</label>
          <textarea v-model="form.reserved" rows="3" :readonly="!editable" :placeholder="t('一行一个，例如办公网 172.16.0.0/16')"></textarea>
          <span class="muted small">{{ t('已经被占用的网段，新网段和它重叠是错误。') }}</span>
        </div>
        <div class="field">
          <label>{{ t('禁止对全网开放的端口') }}</label>
          <input v-model="form.ports" :readonly="!editable" :placeholder="t('例如 22, 3306, 5432, 6443')" />
          <span class="muted small">{{ t('安全组、防火墙规则对 0.0.0.0/0 开放这些端口是错误。') }}</span>
        </div>
        <div class="field">
          <label>{{ t('参数表必须有的参数') }}</label>
          <textarea v-model="form.required" rows="3" :readonly="!editable" :placeholder="t('一行一个，例如 NTP 服务器、DNS 服务器、备份保留天数')"></textarea>
          <span class="muted small">{{ t('没有依据也要列出来写“待确认”，缺了是错误。') }}</span>
        </div>
      </div>
      <p v-if="!editable" class="muted small">
        {{ tab === 'project' ? t('项目通用约束只有管理员能改。') : t('只读账号只能查看。') }}
      </p>
    </template>
    <template #footer>
      <button @click="emit('close')">{{ t('关闭') }}</button>
      <button v-if="editable" class="primary" :disabled="saving || !data" @click="save">{{ t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.seg { display: inline-flex; border: 1px solid var(--color-border); border-radius: var(--radius-sm); overflow: hidden; margin-bottom: 6px; }
.seg button { border: none; border-radius: 0; padding: 4px 14px; background: transparent; color: var(--color-text-muted); font-size: 13px; }
.seg button + button { border-left: 1px solid var(--color-border); }
.seg button.active { background: var(--color-accent-soft); color: var(--color-accent); font-weight: 500; }
.scope-note { margin: 0 0 10px; }
.scope-note .updated { margin-left: 6px; }
.rules { display: grid; grid-template-columns: 1fr 1fr; gap: 0 16px; }
.rules .field span { display: block; margin-top: 3px; }
textarea { width: 100%; font-family: inherit; }
@media (max-width: 720px) { .rules { grid-template-columns: 1fr; } }
</style>
