<!--
  侧栏的环境选择（代替原生下拉框）。一套 SimpleOps Agent 只管一个项目，所以平常只选环境：
    按钮：环境色点 + 环境名（项目名写在侧栏上面的小标题里）
    弹出菜单：列出项目下的环境；当前环境打勾；管理员在最下面单独一栏“管理环境…”
  以前的版本留下几个项目时，按钮显示“项目名 / 环境名”，菜单按项目分组。
  原生下拉框在深色、黑色主题下的高亮色由系统决定（浅蓝底白字），分组和分隔线也只能用禁用的选项凑，
  不好分辨，所以自己画。键盘可用：↑↓ 移动、Enter 或空格选中、Esc 关闭。

  环境色点的颜色由用户在资源管理的环境卡片上自己选（shared/envColor.ts），没选是灰点。
  只是提示，名字照样写在旁边。以前按名字猜（生产红、预发黄……），名字不一定是这些标识，猜错比不猜更误导。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import type { Scope } from '../../api/types'
import { t } from '../../shared/i18n'
import { envColorOf } from '../../shared/envColor'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{
  scopes: Scope[]
  modelValue: string // 当前环境的键：项目标识/环境标识
  canManage: boolean // 管理员才显示“管理项目和环境…”
}>()
const emit = defineEmits<{
  'update:modelValue': [value: string]
  manage: []
}>()

const keyOf = (s: Scope) => `${s.project_id}/${s.environment}`

/** 色点的颜色（用户在环境卡片上选的，没选是灰色） */
const colorOf = (s: Scope) => envColorOf(s.color)

/** 按项目分组，保持后端给的顺序 */
const groups = computed(() => {
  const list: { id: string; name: string; scopes: Scope[] }[] = []
  for (const s of props.scopes) {
    let g = list.find((x) => x.id === s.project_id)
    if (!g) list.push((g = { id: s.project_id, name: s.project_name, scopes: [] }))
    g.scopes.push(s)
  }
  return list
})
const current = computed(() => props.scopes.find((s) => keyOf(s) === props.modelValue) ?? null)
/** 只有一个项目（正常情况）：不分组、按钮上不写项目名 */
const single = computed(() => groups.value.length <= 1)

/** 菜单里能用键盘走到的项：各个环境，最后是“管理项目和环境…”（用 null 表示） */
const items = computed<(Scope | null)[]>(() => [...groups.value.flatMap((g) => g.scopes), ...(props.canManage ? [null] : [])])

const open = ref(false)
const active = ref(-1) // 键盘高亮的项
const root = ref<HTMLElement | null>(null)
const trigger = ref<HTMLButtonElement | null>(null)
const menu = ref<HTMLElement | null>(null)

function show() {
  open.value = true
  active.value = Math.max(0, items.value.findIndex((s) => s && keyOf(s) === props.modelValue))
  nextTick(focusActive)
}
function hide(focusTrigger = false) {
  open.value = false
  active.value = -1
  if (focusTrigger) trigger.value?.focus()
}
function choose(item: Scope | null) {
  hide(true)
  if (item === null) emit('manage')
  else if (keyOf(item) !== props.modelValue) emit('update:modelValue', keyOf(item))
}

/** 菜单打开后焦点在菜单项上：Enter / 空格就是按钮自己的点击，↑↓ 在菜单项之间移动焦点 */
function focusActive() {
  menu.value?.querySelector<HTMLElement>(`[data-index="${active.value}"]`)?.focus()
}
function move(step: number) {
  const n = items.value.length
  if (!n) return
  active.value = (active.value + step + n) % n
  focusActive()
}
function onTriggerKey(event: KeyboardEvent) {
  // Enter / 空格交给按钮自己的点击（打开或关上），这里只管方向键
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    event.preventDefault()
    if (!open.value) show()
    else focusActive()
  }
}
function onMenuKey(event: KeyboardEvent) {
  switch (event.key) {
    case 'ArrowDown': event.preventDefault(); move(1); break
    case 'ArrowUp': event.preventDefault(); move(-1); break
    case 'Home': event.preventDefault(); active.value = 0; focusActive(); break
    case 'End': event.preventDefault(); active.value = items.value.length - 1; focusActive(); break
    case 'Escape': event.preventDefault(); hide(true); break
    case 'Tab': hide(); break
  }
}

/** 点菜单外面关掉 */
function onDocumentDown(event: MouseEvent) {
  if (open.value && root.value && !root.value.contains(event.target as Node)) hide()
}
onMounted(() => document.addEventListener('mousedown', onDocumentDown))
onBeforeUnmount(() => document.removeEventListener('mousedown', onDocumentDown))

const indexOf = (s: Scope | null) => items.value.indexOf(s)
const titleOf = (s: Scope) =>
  t('{project}（{projectId}）/ {environment}（{environmentId}）', { project: s.project_name, projectId: s.project_id, environment: s.environment_name, environmentId: s.environment })
</script>

<template>
  <div ref="root" class="scope-picker">
    <button
      ref="trigger"
      type="button"
      class="trigger"
      :class="{ open }"
      :title="current ? titleOf(current) : t('选择环境')"
      aria-haspopup="listbox"
      :aria-expanded="open"
      @click="open ? hide() : show()"
      @keydown="onTriggerKey"
    >
      <template v-if="current">
        <span class="env-dot" :class="colorOf(current)"></span>
        <template v-if="!single">
          <span class="project">{{ current.project_name }}</span>
          <span class="slash">/</span>
        </template>
        <span class="env">{{ current.environment_name }}</span>
      </template>
      <span v-else class="muted">{{ t('还没有可用的环境') }}</span>
      <Icon name="chevron-down" :size="14" class="caret" />
    </button>

    <div v-if="open" ref="menu" class="menu" role="listbox" :aria-label="t('项目和环境')" @keydown="onMenuKey">
      <div v-for="g in groups" :key="g.id" class="group" role="group" :aria-label="g.name">
        <div v-if="!single" class="group-head">
          <Icon name="folder" :size="13" />
          <span class="group-name">{{ g.name }}</span>
          <code class="group-id">{{ g.id }}</code>
        </div>
        <button
          v-for="s in g.scopes"
          :key="keyOf(s)"
          type="button"
          class="option"
          :class="{ active: active === indexOf(s), selected: keyOf(s) === modelValue }"
          role="option"
          :aria-selected="keyOf(s) === modelValue"
          :data-index="indexOf(s)"
          :title="titleOf(s)"
          tabindex="-1"
          @mouseenter="active = indexOf(s)"
          @focus="active = indexOf(s)"
          @click="choose(s)"
        >
          <span class="env-dot" :class="colorOf(s)"></span>
          <span class="env-name">{{ s.environment_name }}</span>
          <code class="env-id">{{ s.environment }}</code>
          <Icon v-if="keyOf(s) === modelValue" name="check" :size="14" class="tick" />
        </button>
      </div>

      <div v-if="canManage" class="manage-row">
        <button
          type="button"
          class="option manage"
          :class="{ active: active === indexOf(null) }"
          :data-index="indexOf(null)"
          tabindex="-1"
          @mouseenter="active = indexOf(null)"
          @focus="active = indexOf(null)"
          @click="choose(null)"
        >
          <Icon name="settings" :size="14" />
          <span>{{ single ? t('管理环境…') : t('管理项目和环境…') }}</span>
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.scope-picker { position: relative; }

.trigger {
  width: 100%; justify-content: flex-start; gap: 7px; padding: 7px 10px; text-align: left;
  background: var(--color-surface); border-color: var(--color-border);
}
.trigger:hover, .trigger.open { border-color: var(--color-accent); }
.trigger:focus-visible { outline: none; border-color: var(--color-accent); box-shadow: 0 0 0 3px var(--color-accent-soft); }
.trigger .project { color: var(--color-text-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; flex: 0 1 auto; }
.trigger .slash { color: var(--color-text-muted); flex: none; }
.trigger .env { font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; flex: 0 1 auto; }
.trigger .caret { margin-left: auto; flex: none; color: var(--color-text-muted); transition: transform 0.15s; }
.trigger.open .caret { transform: rotate(180deg); }

/* 环境色点：生产红、预发黄、开发测试绿，猜不出来是灰 */

.menu {
  position: absolute; left: 0; right: 0; top: calc(100% + 4px); z-index: 45;
  max-height: min(60vh, 420px); overflow: auto;
  background: var(--color-surface); border: 1px solid var(--color-border-strong); border-radius: var(--radius); box-shadow: var(--shadow);
  padding: 4px;
}
.group + .group { margin-top: 2px; padding-top: 2px; border-top: 1px solid var(--color-border); }
.group-head {
  display: flex; align-items: center; gap: 6px; padding: 7px 8px 3px;
  font-size: 12px; color: var(--color-text-muted);
}
.group-name { font-weight: 600; color: var(--color-text); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.group-id, .env-id { font-size: 11px; color: var(--color-text-muted); background: none; padding: 0; }
.group-id { margin-left: auto; }

.option {
  width: 100%; justify-content: flex-start; gap: 8px; padding: 7px 8px 7px 14px; border-color: transparent;
  color: var(--color-text); text-align: left;
}
/* 键盘或鼠标停在哪一项：浅灰底；当前环境：强调色浅底 + 勾 */
.option:focus-visible { outline: none; }
.option.active { background: var(--color-surface-2); }
.option.selected { background: var(--color-accent-soft); }
.option.selected .env-name { font-weight: 600; }
.option.selected.active { background: var(--color-accent-soft); box-shadow: inset 0 0 0 1px var(--color-accent); }
.env-name { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.env-id { margin-left: auto; }
.tick { flex: none; color: var(--color-accent); }

.manage-row { margin-top: 4px; padding-top: 4px; border-top: 1px solid var(--color-border); }
.option.manage { padding-left: 8px; color: var(--color-text-muted); }
.option.manage.active { color: var(--color-text); }
.option.manage :deep(.icon) { color: inherit; }
</style>
