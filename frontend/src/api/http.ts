// 调用后端接口的公共方法：自动带上登录凭证，统一处理错误。
//
// 登录成功后后端发一个会话令牌（7 天有效），保存在这个浏览器里，之后每个请求都带上。
// 任何接口返回 401（没登录、登录过期、账号被停用）时发出 auth-expired 事件，
// App.vue 收到后回到登录页；返回 403 且 code 是 must_change_password 时发出 password-change-required。

import { locale, t } from '../shared/i18n'

const TOKEN_KEY = 'simpleops-agent-session'

/** 登录失效时发的浏览器事件名 */
export const AUTH_EXPIRED_EVENT = 'simpleops-auth-expired'
/** 还没改初始密码时发的浏览器事件名 */
export const PASSWORD_CHANGE_EVENT = 'simpleops-password-change-required'

/** 读取保存在浏览器里的登录令牌 */
export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) ?? ''
}

/** 保存登录令牌（登录成功后调用） */
export function setToken(token: string): void {
  localStorage.setItem(TOKEN_KEY, token.trim())
}

/** 清掉登录令牌（退出登录、登录过期时调用） */
export function clearToken(): void {
  localStorage.removeItem(TOKEN_KEY)
}

/** 组装请求头：带上登录令牌；英文等非中文界面再带上界面语言（提问时答复用这种语言，见后端 LanguageHeader） */
export function authHeaders(extra: Record<string, string> = {}): Record<string, string> {
  const headers: Record<string, string> = { ...extra }
  const token = getToken()
  if (token) headers.Authorization = `Bearer ${token}`
  if (locale !== 'zh-CN') headers['X-UI-Language'] = locale
  return headers
}

/**
 * 后端返回错误时抛出的异常：message 是后端给的中文原因，problems 是校验不通过时的问题列表，
 * data 是完整的返回内容（例如知识库发现敏感信息时的 409 里带着 sensitive 列表）。
 */
export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    public problems: string[] = [],
    public data: Record<string, unknown> = {},
  ) {
    super(message)
  }
}

/**
 * 更换数据库地址期间先不因为 401 跳回登录页：换到别的库后这次登录在新库里不存在，
 * 页面上别的请求会先收到 401，直接跳走就看不到切换结果了。由切换弹窗显示“请重新登录”。
 */
let holdAuthRedirect = false
export function setHoldAuthRedirect(hold: boolean): void {
  holdAuthRedirect = hold
}

/**
 * 统一检查登录相关的错误：401 → 回登录页；403 must_change_password → 去改密码。
 * 登录接口自己的 401（用户名或密码不对）不算登录过期，由登录页直接显示。
 */
export function notifyAuthProblem(path: string, status: number, data: Record<string, unknown>): void {
  if (status === 401 && holdAuthRedirect) return
  if (status === 401 && !path.startsWith('/api/v1/auth/login')) {
    window.dispatchEvent(new CustomEvent(AUTH_EXPIRED_EVENT))
  } else if (status === 403 && data.code === 'must_change_password') {
    window.dispatchEvent(new CustomEvent(PASSWORD_CHANGE_EVENT))
  }
}

/** 发送请求并解析 JSON。出错时抛出 ApiError。 */
export async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  const isForm = options.body instanceof FormData
  const response = await fetch(path, {
    ...options,
    headers: authHeaders(isForm ? {} : { 'Content-Type': 'application/json' }),
  })
  if (response.status === 204) return undefined as T

  const data = await response.json().catch(() => ({}))
  if (!response.ok) {
    notifyAuthProblem(path, response.status, data)
    throw new ApiError(response.status, data.error ?? t('请求失败（HTTP {status}）', { status: response.status }), data.problems ?? [], data)
  }
  return data as T
}

/** 取二进制内容（原件预览用）。出错时抛出 ApiError（例如 403：原件里有敏感信息、只读角色不能看）。 */
export async function requestBytes(path: string): Promise<ArrayBuffer> {
  const response = await fetch(path, { headers: authHeaders() })
  if (!response.ok) {
    const data = await response.json().catch(() => ({}))
    notifyAuthProblem(path, response.status, data)
    throw new ApiError(response.status, data.error ?? t('请求失败（HTTP {status}）', { status: response.status }), [], data)
  }
  return response.arrayBuffer()
}

/**
 * 下载文件：带着登录令牌取回来，再让浏览器保存（直接用链接下载带不上令牌）。
 * name 是保存的文件名；后端会记操作日志。
 */
export async function downloadFile(path: string, name: string): Promise<void> {
  const data = await requestBytes(path)
  const url = URL.createObjectURL(new Blob([data]))
  const link = document.createElement('a')
  link.href = url
  link.download = name
  document.body.appendChild(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(url), 30_000)
}

/**
 * 上传表单并报告进度（fetch 拿不到上传进度，所以用 XMLHttpRequest）。返回解析后的 JSON，出错时抛出 ApiError。
 * signal 取消时中止上传。
 */
export function uploadWithProgress<T>(path: string, form: FormData, onProgress?: (ratio: number) => void, signal?: AbortSignal): Promise<T> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', path)
    const token = getToken()
    if (token) xhr.setRequestHeader('Authorization', `Bearer ${token}`)
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onProgress?.(e.loaded / e.total)
    }
    xhr.onload = () => {
      let data: Record<string, unknown> = {}
      try {
        data = JSON.parse(xhr.responseText || '{}')
      } catch {
        /* 不是 JSON */
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(data as T)
        return
      }
      notifyAuthProblem(path, xhr.status, data)
      reject(new ApiError(xhr.status, (data.error as string) ?? t('上传失败（HTTP {status}）', { status: xhr.status }), [], data))
    }
    xhr.onerror = () => reject(new ApiError(0, t('网络出错，上传没有完成')))
    xhr.onabort = () => reject(new ApiError(0, t('已取消上传')))
    signal?.addEventListener('abort', () => xhr.abort())
    xhr.send(form)
  })
}
