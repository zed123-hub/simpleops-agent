<!--
  厂商预设的一排按钮（知识库的向量、重排、图片理解模型弹窗共用）。
  本地开源模型（local）单独一行，写明“数据不出内网”，和云端厂商分开，方便一眼找到。
-->
<script setup lang="ts" generic="P extends { id: string; name: string; note?: string; local?: boolean }">
import { computed } from 'vue'
import { t } from '../../shared/i18n'

const props = defineProps<{ presets: P[]; selected: string }>()
const emit = defineEmits<{ pick: [preset: P] }>()

const cloud = computed(() => props.presets.filter((p) => !p.local))
const local = computed(() => props.presets.filter((p) => p.local))
</script>

<template>
  <div class="groups">
    <div class="row">
      <span v-if="local.length" class="group muted small">{{ t('云端') }}</span>
      <div class="presets">
        <button v-for="p in cloud" :key="p.id" class="chip" :class="{ active: selected === p.id }" :title="p.note" @click="emit('pick', p)">
          {{ p.name }}
        </button>
      </div>
    </div>
    <div v-if="local.length" class="row">
      <span class="group muted small" :title="t('模型跑在自己的机器上，数据不出内网')">{{ t('本地开源模型') }}</span>
      <div class="presets">
        <button v-for="p in local" :key="p.id" class="chip" :class="{ active: selected === p.id }" :title="p.note" @click="emit('pick', p)">
          {{ p.name }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.groups { display: flex; flex-direction: column; gap: 6px; }
.row { display: flex; gap: 8px; align-items: flex-start; }
.group { flex: 0 0 84px; padding-top: 4px; }
.presets { display: flex; gap: 6px; flex-wrap: wrap; align-items: center; }
.chip { padding: 3px 10px; border-radius: 999px; font-size: 12px; }
.chip.active { border-color: var(--color-accent); color: var(--color-accent); background: var(--color-accent-soft); }
</style>
