// 首次使用引导的状态（设计见 docs/design/16“首次使用引导”）。
//
// 引导：欢迎 → 1 接模型 → 2 登记这台机器 → 3 第一个问题 → 完成页。
//   - 什么时候自动打开：管理员、新装的系统（不是升级来的账号）、没走完也没点“以后再说”、上手检查的必需项还没配齐；
//   - 进度存在服务器上（GET/PUT /me/onboarding），中途退出后横幅上留“继续上手引导 →”；
//   - 每一步做没做完看真实数据（有没有能用的模型、这个环境有没有服务器），不看点没点过“下一步”；
//   - 第 3 步在真正的对话页里问，页面顶部有一条引导条（GuideBar），答完再回到完成页。
// 普通账号不弹引导，第一次登录只出一张小卡片（FirstVisitCard）。

import { computed, reactive } from 'vue'
import { getOnboarding, updateOnboarding } from '../api/endpoints'
import type { ModelProfile, OnboardingInfo, OnboardingStep, OnboardingUpdate, SkippableStep } from '../api/types'
import { isAdmin } from './me'
import { modelCheck } from './readiness'

export const onboarding = reactive({
  info: null as OnboardingInfo | null,
  /** 引导的整页是不是开着（第 3 步在对话页里问时关着，显示引导条） */
  open: false,
  step: 'welcome' as OnboardingStep,
  /** 第 3 步在哪个会话里问的；答完了没有、答复带没带来源 */
  questionConversation: null as number | null,
  answered: false,
  answerHasSources: false,
})

/** 引导条（第 3 步在对话页里）：问了问题、还没回到完成页 */
export const guideBarVisible = computed(() => !onboarding.open && onboarding.step === 'question' && onboarding.questionConversation !== null)

/** 点过“以后再说”或中途退出、还没走完：横幅上显示“继续上手引导 →”（在欢迎页就退出的，从欢迎页接着走） */
export const canResume = computed(() => {
  const s = onboarding.info?.state
  return !!s && isAdmin.value && !s.done_at && !!s.dismissed_at && s.step !== 'done'
})

export async function loadOnboarding(): Promise<OnboardingInfo | null> {
  try {
    onboarding.info = await getOnboarding()
  } catch {
    onboarding.info = null // 读不到就当没有引导，不影响使用
  }
  return onboarding.info
}

/** 保存进度（本机开发模式不保存，只改页面上的状态） */
export async function saveOnboarding(update: OnboardingUpdate) {
  const info = onboarding.info
  if (!info) return
  if (!info.persist) {
    Object.assign(info.state, update.step ? { step: update.step } : {}, update.skipped ? { skipped: update.skipped } : {})
    return
  }
  try {
    info.state = (await updateOnboarding(update)).state
  } catch {
    // 进度没存上不影响往下走，下次打开从上一次存上的地方开始
  }
}

export function isSkipped(step: SkippableStep) {
  return !!onboarding.info?.state.skipped?.includes(step)
}

/** 跳过或补上一步：跳过的步骤在完成页上是空心圈 + “去补上” */
export async function setSkipped(step: SkippableStep, skipped: boolean) {
  const current = onboarding.info?.state.skipped ?? []
  const next = skipped ? [...new Set([...current, step])] : current.filter((s) => s !== step)
  await saveOnboarding({ skipped: next })
}

/** 打开引导。restart：从上手检查页或头像菜单重新打开，从欢迎页开始 */
export async function openOnboarding(options: { restart?: boolean; step?: OnboardingStep } = {}) {
  if (options.restart) await saveOnboarding({ restart: true })
  const saved = onboarding.info?.state.step
  onboarding.step = options.step ?? (options.restart ? 'welcome' : saved && saved !== 'done' ? saved : 'welcome')
  onboarding.open = true
  if (onboarding.info?.state.dismissed_at) await saveOnboarding({ dismissed: false })
}

/** 走到某一步（记进服务器） */
export async function gotoStep(step: OnboardingStep) {
  onboarding.step = step
  onboarding.open = step !== 'question' || onboarding.questionConversation === null
  await saveOnboarding({ step })
}

/** “以后再说”或中途关掉：不再自动弹，横幅上留“继续上手引导” */
export async function dismissOnboarding() {
  onboarding.open = false
  onboarding.questionConversation = null
  await saveOnboarding({ dismissed: true })
}

/** 第 3 步：问题发出去了，切到对话页、显示引导条 */
export function startQuestion(conversationId: number) {
  onboarding.questionConversation = conversationId
  onboarding.answered = false
  onboarding.answerHasSources = false
  onboarding.open = false
}

/**
 * 进主界面时判断要不要自动打开引导（只看管理员）：
 * 新装（不是升级来的账号）、没走完、没点“以后再说”，并且上手检查的必需项（模型、可查询的数据来源）还没配齐。
 * 已经在用的系统（例如升级上来的）不会弹。
 */
export function shouldAutoOpen(profiles: ModelProfile[], sourceCount: number | null): boolean {
  const s = onboarding.info?.state
  if (!onboarding.info || !s || !isAdmin.value) return false
  if (s.upgraded || s.done_at || s.dismissed_at) return false
  const modelReady = modelCheck(profiles).state === 'ok'
  return !modelReady || sourceCount === 0
}

/** 普通账号第一次登录：出一张小卡片（升级上来的账号、管理员不出） */
export function shouldShowFirstVisit(): boolean {
  const s = onboarding.info?.state
  return !!onboarding.info?.persist && !!s && !isAdmin.value && !s.upgraded && !s.first_visit_seen
}
