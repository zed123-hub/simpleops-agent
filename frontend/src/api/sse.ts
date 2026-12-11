// 读取后端用 SSE 格式推送的事件流。
//
// 浏览器自带的 EventSource 不能带登录令牌（也不能发 POST），所以这里用 fetch，
// 再一段段读取响应体，按 SSE 格式（event: 类型 / data: JSON / 空行结束）拆成事件。
// 以冒号开头的行是心跳注释（后端每 20 秒发一次，防止连接因“空闲”被断开），直接忽略。

import { t } from '../shared/i18n'
import { ApiError, authHeaders, notifyAuthProblem } from './http'

/** 一条事件：type 是事件类型，data 是解析后的 JSON */
export interface StreamEvent {
  type: string
  data: any
}

/** openStream 的请求选项：不给 body 时发 GET */
export interface StreamOptions {
  body?: unknown
  /** 用来中途断开（例如切换到别的会话）。断开只是不看了，后端的回答照常进行。 */
  signal?: AbortSignal
}

/**
 * 打开一个事件流并逐条回调收到的事件，流结束（后端关闭连接）时返回。
 * 后端返回错误时抛出 ApiError（data 里带 code，例如 turn_running、no_turn）。
 */
export async function openStream(path: string, options: StreamOptions, onEvent: (event: StreamEvent) => void): Promise<void> {
  const post = options.body !== undefined
  const response = await fetch(path, {
    method: post ? 'POST' : 'GET',
    headers: authHeaders(post ? { 'Content-Type': 'application/json', Accept: 'text/event-stream' } : { Accept: 'text/event-stream' }),
    body: post ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
  })
  if (!response.ok || !response.body) {
    const data = await response.json().catch(() => ({}))
    notifyAuthProblem(path, response.status, data)
    throw new ApiError(response.status, data.error ?? t('请求失败（HTTP {status}）', { status: response.status }), data.problems ?? [], data)
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''

  while (true) {
    const { value, done } = await reader.read()
    if (done) break
    buffer += decoder.decode(value, { stream: true })

    // 每条事件以空行结束；最后一段可能不完整，留到下次再处理。
    const blocks = buffer.split('\n\n')
    buffer = blocks.pop() ?? ''
    for (const block of blocks) {
      const event = parseBlock(block)
      if (event) onEvent(event)
    }
  }
}

/** 解析一条事件文本，例如 "event: tool_start\ndata: {...}" */
function parseBlock(block: string): StreamEvent | null {
  let type = 'message'
  const dataLines: string[] = []
  for (const line of block.split('\n')) {
    if (line.startsWith('event:')) type = line.slice(6).trim()
    else if (line.startsWith('data:')) dataLines.push(line.slice(5).trim())
  }
  if (dataLines.length === 0) return null
  try {
    return { type, data: JSON.parse(dataLines.join('\n')) }
  } catch {
    return null
  }
}
