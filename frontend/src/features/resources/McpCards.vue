<!--
  资源管理 › MCP 接入：一个接入一张卡片（原来“设定 › MCP”的开关和检查连接并到这里）。
    - 卡片上的工具 = 登记时勾选允许调用的工具（allowed_tools）；要增减工具点“编辑”，连接后重新勾选；
    - 右上角开关暂停整个接入，工具旁的开关临时停用单个工具（两层先都保留，卡片上一起显示，看到的就是最终结果）；
    - “检查连接”在上一级（ResourcePanel）的标题栏，结果（连得上 / 出错 / 少了哪些工具）显示在每张卡片上；
    - 卡片可以折叠，默认收起只看一行概要，点标题展开工具列表；展开了哪些记在浏览器里。
      连接出错、少了工具的提示收起时也显示。
    - 列表（view = 'list'）：一行一个接入，点行首箭头在下面展开同样的工具列表，展开状态和卡片共用。
    - 传进来的是当前这一页要显示的接入（搜索、分页、没有接入时的提示都在 ResourcePanel）。
  数据：登记信息来自 /resources，开关和检查结果来自 /capabilities，由 ResourcePanel 读好传进来。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import type { CapabilityKind, MCPServer, MCPServerSwitch } from '../../api/types'
import { t } from '../../shared/i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Switch from '../../shared/ui/Switch.vue'
import { resourceHelp } from './help'
import type { ViewMode } from './useListView'

const props = defineProps<{
  servers: MCPServer[]
  /** 开关和检查结果；还没读到时为空，卡片只按登记显示工具名 */
  switches: MCPServerSwitch[]
  writable: boolean
  /** 正在保存的开关（接入 ID 或 “接入/工具”） */
  saving: string
  view: ViewMode
}>()
const emit = defineEmits<{
  toggle: [kind: CapabilityKind, target: string, enabled: boolean, label: string]
  edit: [id: string]
  remove: [id: string]
}>()

// —— 折叠：展开的接入 ID 记在 localStorage，换页面回来还是原样 ——
const OPEN_KEY = 'simpleops-agent-mcp-open'
function readOpen(): Set<string> {
  try {
    return new Set(JSON.parse(localStorage.getItem(OPEN_KEY) ?? '[]'))
  } catch {
    return new Set()
  }
}
const open = ref(readOpen())
function toggleOpen(id: string) {
  const next = new Set(open.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  open.value = next
  localStorage.setItem(OPEN_KEY, JSON.stringify([...next]))
}

const cards = computed(() =>
  props.servers.map((server) => {
    const sw = props.switches.find((s) => s.id === server.id)
    const tools = sw?.tools ?? server.allowed_tools.map((name) => ({ name, enabled: true, description: undefined }))
    return { server, sw, tools, enabledCount: tools.filter((tool) => tool.enabled).length, on: sw?.enabled ?? true }
  }),
)
type Card = (typeof cards.value)[number]

/** “工具 启用 3 / 允许 5”；整个接入暂停时只写允许几个 */
function toolCount(c: Card): string {
  return c.on
    ? t('工具 启用 {enabled} / 允许 {allowed}', { enabled: c.enabledCount, allowed: c.tools.length })
    : t('工具 允许 {allowed}（整个接入已暂停）', { allowed: c.tools.length })
}
</script>

<template>
  <div v-if="view === 'list'" class="card table-card">
    <table class="res-table">
      <thead>
        <tr>
          <th class="chev-col"></th>
          <th>{{ t('名称') }}</th>
          <th>{{ t('连接方式') }}</th>
          <th>{{ t('状态') }}</th>
          <th>{{ t('工具') }}</th>
          <th class="ops">{{ t('启用') }}</th>
          <th class="ops"></th>
        </tr>
      </thead>
      <tbody>
        <template v-for="c in cards" :key="c.server.id">
          <tr :class="{ off: !c.on }">
            <td class="chev-col">
              <button
                class="icon chev-btn"
                :class="{ open: open.has(c.server.id) }"
                :title="open.has(c.server.id) ? t('收起工具列表') : t('展开工具列表')"
                :aria-expanded="open.has(c.server.id)"
                @click="toggleOpen(c.server.id)"
              >
                <Icon name="chevron-right" :size="15" class="chev" />
              </button>
            </td>
            <td class="name-cell" :title="c.server.description || undefined">
              <strong>{{ c.server.name }}</strong> <code class="muted">{{ c.server.id }}</code>
              <span v-if="c.server.knowledge_search_tool" class="badge kb">{{ t('知识库') }}</span>
            </td>
            <td class="nowrap"><span class="badge">{{ c.server.transport }}</span></td>
            <td class="nowrap">
              <template v-if="c.sw?.probe">
                <span v-if="c.sw.probe.ok && !c.sw.probe.missing?.length" class="badge ok"><Icon name="check" :size="11" /> {{ t('连接正常') }}</span>
                <span v-else-if="c.sw.probe.ok" class="badge empty" :title="c.sw.probe.missing?.join(t('、'))">{{ t('缺 {n} 个工具', { n: c.sw.probe.missing?.length }) }}</span>
                <span v-else class="badge error" :title="c.sw.probe.error">{{ t('连不上') }}</span>
              </template>
              <span v-else-if="!c.on" class="badge">{{ t('已暂停') }}</span>
              <span v-else class="muted small">{{ t('未检查') }}</span>
            </td>
            <td class="nowrap small">{{ c.on ? t('启用 {enabled} / 允许 {allowed}', { enabled: c.enabledCount, allowed: c.tools.length }) : t('允许 {allowed}', { allowed: c.tools.length }) }}</td>
            <td class="ops">
              <Switch
                :model-value="c.on"
                :disabled="!c.sw || saving === c.server.id"
                :label="t('{name}开关', { name: c.server.name })"
                @update:model-value="(v) => emit('toggle', 'mcp_server', c.server.id, v, c.server.name)"
              />
            </td>
            <td class="ops">
              <button class="icon" :title="t('编辑（改连接、重新勾选工具）')" :disabled="!writable" @click="emit('edit', c.server.id)"><Icon name="edit" /></button>
              <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="emit('remove', c.server.id)"><Icon name="trash" /></button>
            </td>
          </tr>
          <tr v-if="open.has(c.server.id)" class="tools-row" :class="{ off: !c.on }">
            <td></td>
            <td colspan="6">
              <p v-if="c.sw?.probe?.error" class="small error-text">{{ c.sw.probe.error }}</p>
              <div class="tools flat">
                <div v-for="tool in c.tools" :key="tool.name" class="tool">
                  <code>{{ tool.name }}</code>
                  <span v-if="tool.description" class="muted small tdesc" :title="tool.description">{{ tool.description }}</span>
                  <span class="spacer"></span>
                  <Switch
                    :model-value="tool.enabled && c.on"
                    :disabled="!c.sw || !c.on || saving === `${c.server.id}/${tool.name}`"
                    :label="t('{name}开关', { name: tool.name })"
                    @update:model-value="(v) => emit('toggle', 'mcp_tool', `${c.server.id}/${tool.name}`, v, tool.name)"
                  />
                </div>
              </div>
            </td>
          </tr>
        </template>
      </tbody>
    </table>
  </div>

  <template v-else>
  <div v-for="c in cards" :key="c.server.id" class="card mcp" :class="{ off: !c.on, open: open.has(c.server.id) }">
    <div class="mcp-head">
      <button
        class="icon chev-btn"
        :title="open.has(c.server.id) ? t('收起工具列表') : t('展开工具列表')"
        :aria-expanded="open.has(c.server.id)"
        @click="toggleOpen(c.server.id)"
      >
        <Icon name="chevron-right" :size="15" class="chev" />
      </button>
      <div class="title" @click="toggleOpen(c.server.id)">
        <div class="name">
          <strong>{{ c.server.name }}</strong>
          <code class="muted">{{ c.server.id }}</code>
          <span class="badge">{{ c.server.transport }}</span>
          <span v-if="c.server.knowledge_search_tool" class="badge" :title="t('登记成了知识库：回答问题时和自家知识库一起查（检索工具 {tool}）', { tool: c.server.knowledge_search_tool })">{{ t('知识库') }}</span>
          <template v-if="c.sw?.probe">
            <span v-if="c.sw.probe.ok && !c.sw.probe.missing?.length" class="badge ok"><Icon name="check" :size="11" /> {{ t('连接正常') }}</span>
            <span v-else-if="c.sw.probe.ok" class="badge empty">{{ t('缺 {n} 个工具', { n: c.sw.probe.missing?.length }) }}</span>
            <span v-else class="badge error">{{ t('连不上') }}</span>
          </template>
          <span v-if="!c.on" class="badge">{{ t('已暂停') }}</span>
        </div>
        <div v-if="c.server.description" class="muted small desc">{{ c.server.description }}</div>
        <div v-if="!open.has(c.server.id)" class="muted small">
          {{ toolCount(c) }}{{ t(' · 点开查看和开关') }}
        </div>
      </div>
      <Switch
        :model-value="c.on"
        :disabled="!c.sw || saving === c.server.id"
        :label="t('{name}开关', { name: c.server.name })"
        @update:model-value="(v) => emit('toggle', 'mcp_server', c.server.id, v, c.server.name)"
      />
      <button class="icon" :title="t('编辑（改连接、重新勾选工具）')" :disabled="!writable" @click="emit('edit', c.server.id)"><Icon name="edit" /></button>
      <button class="icon danger" :title="t('删除')" :disabled="!writable" @click="emit('remove', c.server.id)"><Icon name="trash" /></button>
    </div>

    <p v-if="c.sw?.probe?.error" class="small error-text probe">{{ c.sw.probe.error }}</p>
    <p v-if="c.sw?.probe?.missing?.length" class="small warn probe">
      {{ t('登记了但 MCP 服务没有提供：{names}。多半是名字写错或服务升级改了名字，点“编辑”重新连接勾选。', { names: c.sw.probe.missing.join(t('、')) }) }}
    </p>

    <template v-if="open.has(c.server.id)">
    <div class="tools-head small muted">
      {{ toolCount(c) }}
      <HelpTip :text="resourceHelp.mcpTools" />
    </div>
    <div class="tools">
      <div v-for="tool in c.tools" :key="tool.name" class="tool">
        <code>{{ tool.name }}</code>
        <span v-if="tool.description" class="muted small tdesc" :title="tool.description">{{ tool.description }}</span>
        <span class="spacer"></span>
        <Switch
          :model-value="tool.enabled && c.on"
          :disabled="!c.sw || !c.on || saving === `${c.server.id}/${tool.name}`"
          :label="t('{name}开关', { name: tool.name })"
          @update:model-value="(v) => emit('toggle', 'mcp_tool', `${c.server.id}/${tool.name}`, v, tool.name)"
        />
      </div>
    </div>
    </template>
  </div>
  </template>
</template>

<style scoped>
.mcp { padding: 10px 14px 10px 8px; margin-bottom: 10px; }
.mcp.open { padding-bottom: 6px; }
.chev-btn { align-self: flex-start; margin-top: 1px; }
.chev { transition: transform 0.15s; color: var(--color-text-muted); }
.mcp.open .chev { transform: rotate(90deg); }
.title { cursor: pointer; }
.mcp.off .tools { opacity: 0.55; }
.mcp-head { display: flex; align-items: center; gap: 6px; }
.title { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; margin-right: 10px; }
.name { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.name code { font-size: 12px; }
.badge { display: inline-flex; align-items: center; gap: 3px; }
.desc { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.probe { margin: 6px 0 0 34px; }
.warn { color: var(--color-empty); }
.tools-head { display: flex; align-items: center; margin: 10px 0 0 34px; padding-bottom: 4px; border-bottom: 1px solid var(--color-border); }
.tools { margin-left: 34px; }
/* 工具多的时候分两列（宽屏三列），每格一个工具名 + 开关 */
.tools { display: grid; grid-template-columns: repeat(auto-fill, minmax(320px, 1fr)); column-gap: 28px; }
.tool { display: flex; align-items: center; gap: 10px; padding: 6px 0 6px 2px; border-bottom: 1px dashed var(--color-border); min-width: 0; }
.tool code { font-size: 12.5px; flex: none; }
.tdesc { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
/* 列表模式 */
.chev-col { width: 1%; padding-right: 0; }
.chev-btn.open .chev { transform: rotate(90deg); }
tr.off td:not(.ops) { opacity: 0.6; }
.tools-row td { padding-top: 0; }
.tools.flat { margin-left: 0; }
.badge.kb { margin-left: 4px; }
</style>
