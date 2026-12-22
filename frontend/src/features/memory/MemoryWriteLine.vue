<!--
  “记住了 / 记了一笔候选 / 收到纠正”这类小字提示：和普通的一样（点开在右侧“记忆”页签看这条记忆），
  行尾多一个“撤销”：删掉这条记忆（和在“我的记忆”页上删一样，整理员不会再记回来），提示变成“已撤销”。
  答复还在生成时（还没存下来）不显示撤销；“没记住”的提示没有记忆可撤。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { undoMemoryActivity } from '../../api/endpoints'
import type { Activity } from '../../api/types'
import { t } from '../../shared/i18n'
import { toast } from '../../shared/toast'
import ActivityLine from '../../shared/ui/ActivityLine.vue'

const props = defineProps<{ activity: Activity; messageId: number | string; conversationId?: number }>()

/** 撤销以后换上的提示（后端返回的，状态是“已撤销”） */
const updated = ref<Activity | null>(null)
const busy = ref(false)
const shown = computed(() => updated.value ?? props.activity)
const undoable = computed(
  () =>
    typeof props.messageId === 'number' &&
    props.messageId > 0 &&
    !!props.conversationId &&
    shown.value.ref?.id.startsWith('memory:') &&
    shown.value.status !== '已撤销', // i18n-ignore（后端的状态）
)

async function undo() {
  if (!props.conversationId || typeof props.messageId !== 'number') return
  busy.value = true
  try {
    updated.value = await undoMemoryActivity(props.conversationId, props.messageId, props.activity.id)
  } catch (err) {
    toast(t('撤销失败：{error}', { error: (err as Error).message }))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <ActivityLine :activity="shown">
    <template v-if="undoable" #actions>
      <button type="button" :disabled="busy" :title="t('删掉这条记忆，以后不再用它')" @click.stop="undo">{{ t('撤销') }}</button>
    </template>
  </ActivityLine>
</template>
