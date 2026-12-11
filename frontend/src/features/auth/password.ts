// 密码规则（和后端 access/users.go 的 checkPassword 保持一致，后端会再查一次）：
//   至少 8 个字符、最多 72 字节（bcrypt 的上限）、不能和用户名相同、不能用 SimpleOps（不分大小写，它是根账号的默认密码，大家都知道）。

import { t } from '../../shared/i18n'

export const MIN_PASSWORD_LENGTH = 8
const MAX_PASSWORD_BYTES = 72
const DEFAULT_ROOT_PASSWORD = 'simpleops'

/** 返回密码不合格的原因；合格时返回空字符串 */
export function passwordProblem(password: string, username: string): string {
  if ([...password].length < MIN_PASSWORD_LENGTH) return t('密码至少 {MIN_PASSWORD_LENGTH} 个字符', { MIN_PASSWORD_LENGTH })
  if (new TextEncoder().encode(password).length > MAX_PASSWORD_BYTES) return t('密码太长了（最多 72 字节，约 24 个汉字）')
  const lower = password.toLowerCase()
  if (username && lower === username.toLowerCase()) return t('密码不能和用户名相同')
  if (lower === DEFAULT_ROOT_PASSWORD) return t('不能用 SimpleOps（大家都知道的默认密码）')
  return ''
}

/** 生成一个随机密码（14 位，去掉了 0/O、1/l/I 这类容易看错的字符），给根账号新建账号、重置密码时用 */
export function generatePassword(length = 14): string {
  const alphabet = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789'
  const bytes = new Uint32Array(length)
  crypto.getRandomValues(bytes)
  return Array.from(bytes, (b) => alphabet[b % alphabet.length]).join('')
}
