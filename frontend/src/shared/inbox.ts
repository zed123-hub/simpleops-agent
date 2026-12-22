// 网页提醒（侧栏的铃铛，设计见 docs/design/30-任务通知与网页提醒.md）的状态和定时检查。
//
// 像聊天软件收消息一样：
//   - 每隔一会儿问一次后端“有几条未读、最新一条是几号”（GET /inbox/status，很轻）；页面在后台时问得慢一些，
//     切回前台马上问一次；
//   - 来了新消息：铃铛上的红色数字变化，浏览器标签页标题前面加“(3)”，页面右下角弹一张小卡片（点了直接打开）；
//     打开了“桌面通知”的话再发一条系统通知（浏览器只允许在 HTTPS 或本机地址上用）；
//   - 点开一条就算已读，也可以“全部标为已读”；说的就是眼前这一页的（例如正看着的故障又答完一问），不弹、直接算已读。
//     已读状态存在后端、按账号记，换浏览器、换电脑也一样。
//
// 第一次检查只记下“现在最新是几号”，不弹卡片（刚登录时把旧消息当新消息弹出来会很吵）。

import { reactive } from 'vue'
import { getInboxStatus, listInbox, markInboxRead } from '../api/endpoints'
import type { InboxMessage } from '../api/types'
import { t, tb } from './i18n'

/** 页面在前台 / 后台时多久问一次 */
const FOREGROUND_MS = 20_000
const BACKGROUND_MS = 60_000
/** 右下角小卡片显示多久 */
const POPUP_MS = 8_000
const DESKTOP_KEY = 'simpleops-agent-desktop-notify'

export const inbox = reactive({
  /** 未读数（铃铛上的数字） */
  unread: 0,
  /** 最新一条的编号：变大了说明来了新消息 */
  latestId: 0,
  /** 铃铛弹出的列表（最新的在前），打开时才拉 */
  messages: [] as InboxMessage[],
  hasMore: false,
  loading: false,
  error: '',
  /** 右下角的小卡片：刚到的新消息 */
  popup: null as InboxMessage | null,
  /** 新消息到了还有几条没在卡片里显示（“还有 2 条”） */
  popupMore: 0,
  /** 用户打开了桌面通知（还要浏览器允许） */
  desktop: localStorage.getItem(DESKTOP_KEY) === '1',
})

let timer: number | undefined
let popupTimer: number | undefined
let running = false
let baseTitle = ''

/** 进入主界面后开始定时检查（退出登录会刷新页面，不用专门停） */
export function startInbox() {
  if (running) return
  running = true
  baseTitle = document.title.replace(/^\(\d+\+?\) /, '')
  document.addEventListener('visibilitychange', onVisibility)
  window.addEventListener('hashchange', readHere)
  void check(true)
}

/** 停止定时检查（回到登录页时） */
export function stopInbox() {
  running = false
  window.clearTimeout(timer)
  document.removeEventListener('visibilitychange', onVisibility)
  window.removeEventListener('hashchange', readHere)
  inbox.unread = 0
  inbox.latestId = 0
  inbox.messages = []
  inbox.popup = null
  updateTitle()
}

function onVisibility() {
  if (document.visibilityState !== 'visible' || !running) return
  readHere()
  void check(false)
}

function schedule() {
  window.clearTimeout(timer)
  if (!running) return
  timer = window.setTimeout(() => void check(false), document.visibilityState === 'visible' ? FOREGROUND_MS : BACKGROUND_MS)
}

/** 问一次后端；first 为 true 时只记下基准，不弹卡片（有未读的话先把列表拉下来，打开对应的页面时才知道哪条算看过） */
async function check(first: boolean) {
  try {
    const st = await getInboxStatus()
    const previous = inbox.latestId
    inbox.unread = st.unread
    inbox.latestId = st.latest_id
    updateTitle()
    if (first && st.unread > 0) {
      await reload()
      readHere()
    } else if (!first && previous > 0 && st.latest_id > previous) await announce(previous)
    else if (!first && previous === 0 && st.latest_id > 0 && st.unread > 0) await announce(0)
  } catch {
    // 网络断了、登录过期：等下次再问（登录过期时 http.ts 会让页面回到登录页）
  } finally {
    schedule()
  }
}

/** 来了新消息：刷新列表，弹卡片和桌面通知（只提醒还没读过的） */
async function announce(after: number) {
  await reload()
  readHere()
  const fresh = inbox.messages.filter((m) => m.id > after && !m.read)
  if (!fresh.length) return
  showPopup(fresh[0], fresh.length - 1)
  if (inbox.desktop && desktopAllowed() && Notification.permission === 'granted') {
    const n = new Notification(fresh.length > 1 ? t('SimpleOps：{n} 条新提醒', { n: fresh.length }) : 'SimpleOps', {
      body: tb(fresh[0].title),
      tag: `simpleops-inbox-${fresh[0].id}`,
    })
    n.onclick = () => {
      window.focus()
      openHandler?.(fresh[0])
      n.close()
    }
  }
}

function showPopup(m: InboxMessage, more: number) {
  inbox.popup = m
  inbox.popupMore = more
  window.clearTimeout(popupTimer)
  popupTimer = window.setTimeout(() => (inbox.popup = null), POPUP_MS)
}

/** 关掉右下角的小卡片 */
export function closePopup() {
  window.clearTimeout(popupTimer)
  inbox.popup = null
}

/** 标签页标题前面加未读数，切到别的标签页也看得见 */
function updateTitle() {
  if (!baseTitle) return
  const n = inbox.unread
  document.title = n > 0 ? `(${n > 99 ? '99+' : n}) ${baseTitle}` : baseTitle
}

/** 重新拉第一页（打开铃铛、来了新消息时） */
export async function reload() {
  inbox.loading = true
  inbox.error = ''
  try {
    const page = await listInbox(0, 30)
    inbox.messages = page.messages
    inbox.hasMore = page.has_more
    inbox.unread = page.unread
    if (page.messages.length && page.messages[0].id > inbox.latestId) inbox.latestId = page.messages[0].id
    updateTitle()
  } catch (e) {
    inbox.error = (e as Error).message
  } finally {
    inbox.loading = false
  }
}

/** 列表和小卡片里显示的正文：只有两行，去掉空行，不然第二行常常是空的 */
export const brief = (m: InboxMessage) => m.summary.replace(/\n\s*\n/g, '\n')

/** 往下翻：拉更早的一页 */
export async function loadMore() {
  const last = inbox.messages[inbox.messages.length - 1]
  if (!last || inbox.loading) return
  inbox.loading = true
  try {
    const page = await listInbox(last.id, 30)
    inbox.messages = [...inbox.messages, ...page.messages]
    inbox.hasMore = page.has_more
  } catch (e) {
    inbox.error = (e as Error).message
  } finally {
    inbox.loading = false
  }
}

/** 把这几条标成已读。先改页面再告诉后端，网络慢也不卡 */
async function markRead(messages: InboxMessage[]) {
  const unread = messages.filter((m) => !m.read)
  if (!unread.length) return
  unread.forEach((m) => (m.read = true))
  inbox.unread = Math.max(0, inbox.unread - unread.length)
  if (unread.some((m) => m.id === inbox.popup?.id)) closePopup()
  updateTitle()
  try {
    inbox.unread = (await markInboxRead({ ids: unread.map((m) => m.id) })).unread
    updateTitle()
  } catch {
    // 没标上也不要紧，下次打开还是未读
  }
}

/** 说的就是眼前这一页的提醒算看过了：和聊天软件一样，进了会话红点就没了（页面在后台时不算） */
function readHere() {
  if (document.visibilityState !== 'visible') return
  void markRead(inbox.messages.filter((m) => m.route && m.route === window.location.hash))
}

/** 全部标为已读 */
export async function markAllRead() {
  inbox.messages.forEach((m) => (m.read = true))
  inbox.unread = 0
  updateTitle()
  try {
    inbox.unread = (await markInboxRead({ all: true })).unread
    updateTitle()
  } catch (e) {
    inbox.error = (e as Error).message
  }
}

// —— 点开一条消息：App 负责切环境、跳页面（setOpenHandler），这里先标已读 ——

let openHandler: ((m: InboxMessage) => void) | null = null

/** App 告诉这里“点开一条消息”时怎么跳转 */
export function setOpenHandler(fn: (m: InboxMessage) => void) {
  openHandler = fn
}

/** 点开一条消息：标已读、关掉小卡片，再交给 App 跳到对应页面 */
export function openMessage(m: InboxMessage) {
  void markRead([m])
  if (inbox.popup?.id === m.id) closePopup()
  openHandler?.(m)
}

// —— 桌面通知（系统通知）——

/** 浏览器支不支持桌面通知：只在 HTTPS 或本机地址（localhost）上可用 */
export function desktopAllowed(): boolean {
  return typeof window !== 'undefined' && 'Notification' in window && window.isSecureContext
}

/** 打开 / 关掉桌面通知。打开时请浏览器授权，用户拒绝了就保持关闭，返回给页面一句原因 */
export async function setDesktop(on: boolean): Promise<string> {
  if (!on) {
    inbox.desktop = false
    localStorage.setItem(DESKTOP_KEY, '0')
    return ''
  }
  if (!desktopAllowed()) return t('浏览器只在 HTTPS 或本机地址上允许桌面通知')
  const permission = Notification.permission === 'default' ? await Notification.requestPermission() : Notification.permission
  if (permission !== 'granted') return t('浏览器没有允许通知：在地址栏左边的网站设置里把“通知”改成允许')
  inbox.desktop = true
  localStorage.setItem(DESKTOP_KEY, '1')
  return ''
}
