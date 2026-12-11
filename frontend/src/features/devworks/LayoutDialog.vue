<!--
  开发资料的类别设置（管理员）：根文件夹名、放在哪个库、类别的名字 / 种类 / 顺序。
  改名时知识库里已有的文件夹跟着改名；已经在用的类别不能换种类；删掉的类别不会删文件夹和文档。
-->
<script setup lang="ts">
import { ref } from 'vue'
import { saveDevLayout, type DevCategory, type DevLayout } from '../../api/devworks'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { devHelp, stageKindText } from './labels'

const props = defineProps<{ layout: DevLayout }>()
const emit = defineEmits<{ close: []; saved: [] }>()

interface Row extends DevCategory {
  key: number
  /** 已经保存过的类别：不能换种类 */
  existing: boolean
}

let nextKey = 1
const root = ref(props.layout.root)
const library = ref(props.layout.library)
const rows = ref<Row[]>(props.layout.categories.map((c) => ({ ...c, key: nextKey++, existing: true })))
const saving = ref(false)

function add() {
  const n = String(rows.value.length + 1).padStart(2, '0')
  rows.value.push({ key: nextKey++, id: '', name: `${n}-`, kind: 'doc', existing: false })
}
function move(i: number, delta: number) {
  const list = rows.value
  ;[list[i], list[i + delta]] = [list[i + delta], list[i]]
}
const remove = (i: number) => rows.value.splice(i, 1)

async function save() {
  if (saving.value) return
  saving.value = true
  try {
    const res = await saveDevLayout(props.layout.project_id, {
      root: root.value.trim(),
      library: library.value,
      categories: rows.value.map((r) => ({ id: r.id, name: r.name.trim(), kind: r.kind })),
    })
    if (res.warnings.length) toast(res.warnings.join('\n'))
    else if (res.renamed.length) toast(t('已保存，知识库里改名的文件夹：{list}', { list: res.renamed.join(' · ') }))
    else toast(t('已保存'))
    emit('saved')
  } catch (e) {
    toast((e as Error).message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="t('开发资料的类别')" width="620px" @close="emit('close')">
    <p class="lead-line">{{ t('整个项目共用一套类别，新开发单按类别各建一个阶段。') }} <HelpTip :text="devHelp.layout" /></p>
    <label class="field">
      <span>{{ t('根文件夹') }}</span>
      <input v-model="root" maxlength="100" :placeholder="t('开发资料')" />
    </label>
    <div class="field">
      <span>{{ t('放在哪个库') }}</span>
      <label class="check-inline"><input v-model="library" type="radio" value="environment" /> {{ t('各环境的环境库（每个环境的现状各管各的）') }}</label>
      <label class="check-inline"><input v-model="library" type="radio" value="common" /> {{ t('项目通用库（所有环境共用一套，合并要管理员）') }}</label>
    </div>
    <div class="field">
      <span>{{ t('类别') }}</span>
      <div class="rows">
        <div v-for="(row, i) in rows" :key="row.key" class="row-line">
          <Icon name="folder" class="muted" />
          <input v-model="row.name" maxlength="50" :placeholder="t('例如：04-测试方案')" />
          <select v-model="row.kind" :disabled="row.existing" :title="row.existing ? t('已经在用的类别不能换种类') : ''">
            <option value="doc">{{ stageKindText.doc }}</option>
            <option value="params">{{ stageKindText.params }}</option>
          </select>
          <button class="icon" :title="t('上移')" :disabled="i === 0" @click="move(i, -1)"><Icon name="chevron-down" class="up" /></button>
          <button class="icon" :title="t('下移')" :disabled="i === rows.length - 1" @click="move(i, 1)"><Icon name="chevron-down" /></button>
          <button class="icon danger" :title="t('删掉这个类别（知识库里的文件夹和文档不删）')" :disabled="rows.length <= 1" @click="remove(i)"><Icon name="trash" /></button>
        </div>
      </div>
      <div><button class="plain small add" :disabled="rows.length >= 12" @click="add"><Icon name="plus" :size="14" /> {{ t('加一个类别') }}</button></div>
    </div>
    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="saving || !rows.length || rows.some((r) => !r.name.trim())" @click="save">{{ saving ? t('保存中…') : t('保存') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.check-inline { display: flex; align-items: center; gap: 6px; color: var(--color-text); font-size: 13.5px; }
.check-inline input { width: auto; }
.rows { border: 1px solid var(--color-border); border-radius: var(--radius-sm); }
.row-line { display: flex; align-items: center; gap: 6px; padding: 6px 10px; border-bottom: 1px solid var(--color-border); }
.row-line:last-child { border-bottom: none; }
.row-line input { flex: 1; min-width: 0; }
.row-line select { width: 100px; }
.up { transform: rotate(180deg); }
.add { margin-top: 6px; }
</style>
