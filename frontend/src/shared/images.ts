/**
 * 图片的公共小工具（对话里的图片、知识库里的图片）：
 *   - 图片要带着登录令牌取回来，再用 blob: 地址显示（CSP 只允许 blob: / data: 图片，<img src> 带不上令牌）；
 *   - 同一张附件图片在缩略图、放大查看里只取一次。
 */
import { attachmentFilePath } from '../api/endpoints'
import { requestBytes } from '../api/http'
import { t } from './i18n'

/** 按文件头认出浏览器能显示的图片类型；TIFF 等浏览器显示不了的返回空 */
export function imageMime(buf: ArrayBuffer): string {
  const b = new Uint8Array(buf.slice(0, 12))
  if (b[0] === 0x89 && b[1] === 0x50) return 'image/png'
  if (b[0] === 0xff && b[1] === 0xd8) return 'image/jpeg'
  if (b[0] === 0x47 && b[1] === 0x49) return 'image/gif'
  if (b[0] === 0x42 && b[1] === 0x4d) return 'image/bmp'
  if (b[8] === 0x57 && b[9] === 0x45 && b[10] === 0x42 && b[11] === 0x50) return 'image/webp'
  return ''
}

/** 浏览器显示不了时的说明 */
export const UNSUPPORTED_IMAGE = t('浏览器显示不了这种图片（例如 TIFF），可以下载原件查看，或看图片理解的识别结果')

/** 把图片字节变成 blob: 地址；浏览器显示不了时抛出错误 */
export function imageURL(buf: ArrayBuffer): string {
  const type = imageMime(buf)
  if (!type) throw new Error(UNSUPPORTED_IMAGE)
  return URL.createObjectURL(new Blob([buf], { type }))
}

const attachmentURLs = new Map<number, Promise<string>>()

/** 聊天附件图片的 blob: 地址（同一张只取一次，页面关掉前一直有效） */
export function attachmentImageURL(id: number): Promise<string> {
  let url = attachmentURLs.get(id)
  if (!url) {
    url = requestBytes(attachmentFilePath(id)).then(imageURL)
    url.catch(() => attachmentURLs.delete(id)) // 失败了下次重试
    attachmentURLs.set(id, url)
  }
  return url
}

/** 图片文件的扩展名（对话里能发的图片） */
export const IMAGE_ACCEPT = '.png,.jpg,.jpeg,.gif,.webp,.bmp'

/** 是不是图片文件（按类型或扩展名） */
export function isImageFile(file: File): boolean {
  return file.type.startsWith('image/') || /\.(png|jpe?g|gif|webp|bmp|tiff?)$/i.test(file.name)
}

/** 粘贴的截图在剪贴板里都叫 image.png：换成“截图-时分秒.png”，在附件和来源里好认 */
export function pastedImageName(file: File, now = new Date()): string {
  const ext = (file.type.split('/')[1] || 'png').replace('jpeg', 'jpg')
  const pad = (n: number) => String(n).padStart(2, '0')
  const time = `${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`
  return t('截图-{time}.{ext}', { time, ext })
}
