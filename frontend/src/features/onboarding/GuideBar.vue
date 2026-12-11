<!--
  首次使用引导第 3 步的引导条：在对话页顶部，问题已经发出去了。
    - 答着的时候：“Agent 正在查……”；
    - 答完了：“答好了。点答复下面的来源，可以看原始数据。”（这句提示只出现一次）+“完成引导 →”回到完成页；
  答复带不带来源看真实的消息（最后一条回答的 sources），完成页据此打勾。
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { listMessages } from '../../api/endpoints'
import { t } from '../../shared/i18n'
import { dismissOnboarding, gotoStep, onboarding, saveOnboarding } from '../../shared/onboarding'
import Icon from '../../shared/ui/Icon.vue'

/** finished：引导里问的那个会话每答完一次加一 */
const props = defineProps<{ finished: number }>()

const checking = ref(false)
watch(
  () => props.finished,
  async () => {
    const id = onboarding.questionConversation
    if (id === null) return
    checking.value = true
    try {
      const { messages } = await listMessages(id)
      const last = [...messages].reverse().find((m) => m.role === 'assistant')
      if (last && !last.error) {
        onboarding.answered = true
        onboarding.answerHasSources = (last.sources?.items?.length ?? 0) > 0
      }
    } catch {
      onboarding.answered = true // 读不到消息也让人能往下走
    } finally {
      checking.value = false
    }
  },
)

const showHint = computed(() => onboarding.answered && onboarding.answerHasSources && !onboarding.info?.state.hint_sources_seen)

async function finish() {
  if (showHint.value) await saveOnboarding({ hint_sources_seen: true })
  onboarding.questionConversation = null
  await gotoStep('done')
}
</script>

<template>
  <div class="guide-bar" role="status">
    <span class="tag">{{ t('上手引导 3/3') }}</span>
    <span class="text">
      <template v-if="!onboarding.answered">{{ checking ? t('看看答得怎么样…') : t('Agent 正在查，答完会在这里提示你。') }}</template>
      <template v-else-if="showHint">{{ t('答好了。点答复下面的来源，可以看原始数据（命令输出、查询结果）。') }}</template>
      <template v-else>{{ t('答好了。') }}</template>
    </span>
    <button class="primary small" @click="finish">{{ onboarding.answered ? t('完成引导') : t('不等了，完成引导') }} <Icon name="arrow-right" :size="13" /></button>
    <button class="icon" :title="t('先退出引导')" @click="dismissOnboarding"><Icon name="x" :size="14" /></button>
  </div>
</template>

<style scoped>
.guide-bar {
  display: flex; align-items: center; gap: 10px; flex: none;
  margin: 10px auto 0; width: min(var(--chat-width), calc(100% - 48px));
  padding: 6px 6px 6px 12px; border: 1px solid var(--color-accent); border-radius: var(--radius-sm);
  background: var(--color-accent-soft); font-size: 13px;
}
.tag { font-weight: 600; color: var(--color-accent); flex: none; }
.text { flex: 1; min-width: 0; }
</style>
