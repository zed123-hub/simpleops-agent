<!-- 全局右键菜单。内容由 shared/contextMenu.ts 的 showContextMenu 设置。 -->
<script setup lang="ts">
import { onBeforeUnmount, onMounted } from 'vue'
import { hideContextMenu, menuState, type MenuItem } from '../contextMenu'
import Icon from './Icon.vue'

function run(item: MenuItem) {
  if (item.disabled || item.children) return
  hideContextMenu()
  item.action?.()
}

function onKey(event: KeyboardEvent) {
  if (event.key === 'Escape') hideContextMenu()
}
onMounted(() => {
  window.addEventListener('mousedown', hideContextMenu)
  window.addEventListener('blur', hideContextMenu)
  window.addEventListener('resize', hideContextMenu)
  window.addEventListener('keydown', onKey)
})
onBeforeUnmount(() => {
  window.removeEventListener('mousedown', hideContextMenu)
  window.removeEventListener('blur', hideContextMenu)
  window.removeEventListener('resize', hideContextMenu)
  window.removeEventListener('keydown', onKey)
})
</script>

<template>
  <ul v-if="menuState.visible" class="menu" :style="{ left: `${menuState.x}px`, top: `${menuState.y}px` }" @mousedown.stop @contextmenu.prevent>
    <template v-for="item in menuState.items" :key="item.label">
      <li v-if="item.separator" class="sep"></li>
      <li :class="{ danger: item.danger, disabled: item.disabled, parent: item.children }" @click="run(item)">
        <Icon v-if="item.icon" :name="item.icon" :size="15" />
        <span class="label">{{ item.label }}</span>
        <Icon v-if="item.children" name="chevron-right" :size="14" />
        <ul v-if="item.children" class="menu sub">
          <li v-for="child in item.children" :key="child.label" :class="{ disabled: child.disabled }" @click.stop="run(child)">
            <Icon v-if="child.icon" :name="child.icon" :size="15" />
            <span class="label">{{ child.label }}</span>
          </li>
        </ul>
      </li>
    </template>
  </ul>
</template>

<style scoped>
.menu { position: fixed; z-index: 100; min-width: 200px; margin: 0; padding: 5px; list-style: none; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius); box-shadow: var(--shadow); }
li { position: relative; display: flex; align-items: center; gap: 8px; padding: 7px 10px; border-radius: var(--radius-sm); cursor: pointer; white-space: nowrap; }
li:hover:not(.disabled) { background: var(--color-surface-2); }
li.danger { color: var(--color-error); }
li.disabled { opacity: 0.45; cursor: default; }
li.sep { height: 1px; padding: 0; margin: 4px 6px; background: var(--color-border); cursor: default; }
.label { flex: 1; }
.sub { display: none; position: absolute; left: calc(100% - 4px); top: -6px; max-height: 60vh; overflow: auto; }
li.parent:hover > .sub { display: block; }
</style>
