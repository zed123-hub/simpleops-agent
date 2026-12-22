<!--
  故障、任务运行页底部的追问框（这两页的对话全队共用，一次答一个）：Enter 发送，Shift+Enter 换行。
  自己问的还在回答时，和对话页一样能再说一句（补充、改口、“先不查这个”），主管下一步就能看到。
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { t } from '../../shared/i18n'
import Icon from '../../shared/ui/Icon.vue'

const props = defineProps<{
  /** 现在能不能问（故障解决了、正在自动调查、任务还在跑时不能） */
  canAsk: boolean
  /** 现在不能问的原因，写在输入框里；能问时为空 */
  hint: string
  /** 能问时输入框里的例子 */
  example: string
  sending: boolean
  /** 正在回答的那一问我能不能停（能停就能插话） */
  canStop: boolean
  stopping: boolean
  /** 提问，或者回答途中补充一句；返回 false 表示没被接受，把字放回输入框 */
  send: (text: string) => Promise<boolean>
}>()
const emit = defineEmits<{ stop: [] }>()

const input = ref('')
/** 自己问的还在回答：这时发的是补充，不是新问题 */
const adding = computed(() => props.canAsk && props.sending && props.canStop)
const canSend = computed(() => props.canAsk && (!props.sending || props.canStop) && !!input.value.trim())

async function submit() {
  if (!canSend.value) return
  const text = input.value.trim()
  input.value = ''
  if (!(await props.send(text))) input.value ||= text
}

function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    void submit()
  }
}
</script>

<template>
  <div class="composer-wrap">
    <div class="composer" :class="{ disabled: !canAsk }">
      <textarea
        v-model="input"
        :disabled="!canAsk"
        :placeholder="hint || (adding ? t('回答途中可以补充或改口，例如：先不查这个') : example)"
        rows="1"
        @keydown="onKeydown"
      ></textarea>
      <div class="composer-bar">
        <span class="muted small">{{ hint || t('Enter 发送 · Shift+Enter 换行 · 追问不限轮数，可随时停止') }}</span>
        <span class="spacer"></span>
        <button
          v-if="!sending || (adding && input.trim())"
          class="round primary"
          :title="adding ? t('回答途中补充或改口（例如“先不查这个”），主管下一步就能看到') : t('发送')"
          :disabled="!canSend"
          @click="submit"
        >
          <Icon name="send" :size="16" />
        </button>
        <button v-if="sending && canStop" class="round stop" :disabled="stopping" :title="stopping ? t('正在停止……') : t('停止')" @click="emit('stop')">
          <Icon name="stop" :size="14" />
        </button>
        <button v-else-if="sending" class="round" disabled :title="t('正在回答，答完才能继续问')"><span class="spinner"></span></button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.composer-wrap { position: sticky; bottom: 0; padding: 10px 0 18px; background: linear-gradient(transparent, var(--color-bg) 30%); }
.composer { max-width: 1100px; margin: 0 auto; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 10px 12px 8px 16px; }
.composer.disabled { opacity: 0.65; }
.composer textarea { width: 100%; border: none; box-shadow: none; resize: none; padding: 2px 0; background: transparent; font-size: 15px; line-height: 1.6; max-height: 200px; }
.composer-bar { display: flex; align-items: center; gap: 8px; margin-top: 4px; }
.round { flex: none; width: 32px; height: 32px; padding: 0; justify-content: center; border-radius: 50%; }
.round.stop { background: var(--color-text); border-color: var(--color-text); color: var(--color-bg); }
.spinner { width: 14px; height: 14px; border-radius: 50%; border: 2px solid var(--color-border); border-top-color: var(--color-accent); animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
</style>
