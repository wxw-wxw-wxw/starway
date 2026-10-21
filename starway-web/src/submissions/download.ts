import { reactive } from 'vue'

import type { ExpectedAttachment } from '@/api/http'
import type { AssignmentsApi } from '@/api/assignments/assignmentsApi'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

/**
 * 附件下载。
 *
 * 后端在这里是 **302** 到对象存储的短期签名地址（不是 `{url}` JSON），
 * 而且签名地址**只能出现在内存里**：不写日志、不入路由、不做持久化。
 * 因此流程是：
 *
 * 1. 带 Bearer 的同源 GET（`session.authedDownload`，浏览器自己跟随重定向，
 *    我们既不复制令牌给对象存储，也不手工拼签名 URL）；
 * 2. 有界读成 Blob，并拒绝 opaque 响应与「JSON/HTML 冒充文件」；
 * 3. 生成临时 ObjectURL 触发一次保存，**用完或离页立刻 revoke**。
 */
export interface DownloadState {
  busyAttachmentId: string | null
  error: string
  notice: string
}

export interface AttachmentDownloader {
  readonly state: DownloadState
  /** 取回字节（不触碰 DOM），便于确定性测试。 */
  fetchBlob: (input: { id: string; expected?: ExpectedAttachment }) => Promise<Blob | null>
  /** 保存：生成临时 ObjectURL 并立刻释放。 */
  save: (blob: Blob, filename: string) => void
  download: (input: {
    id: string
    filename: string
    expected?: ExpectedAttachment
  }) => Promise<void>
  dispose: () => void
}

/** 从 Content-Disposition 里取文件名；跨源时通常读不到（那时用元数据里的原名）。 */
export function filenameFromDisposition(header: string | null): string | null {
  if (header === null) {
    return null
  }
  const utf8 = /filename\*=UTF-8''([^;]+)/i.exec(header)
  if (utf8 !== null && utf8[1] !== undefined) {
    try {
      return sanitizeFilename(decodeURIComponent(utf8[1]))
    } catch {
      return null
    }
  }
  const plain = /filename="?([^";]+)"?/i.exec(header)
  if (plain !== null && plain[1] !== undefined) {
    return sanitizeFilename(plain[1])
  }
  return null
}

/** 去掉路径分隔符与控制字符：文件名不参与任何路径拼接。 */
export function sanitizeFilename(name: string): string {
  const cleaned = name
    // eslint-disable-next-line no-control-regex
    .replace(/[\u0000-\u001f\u007f]/g, '')
    .replace(/[\\/]+/g, '_')
    .trim()
  return cleaned === '' ? 'attachment' : cleaned
}

export function createAttachmentDownloader(
  session: SessionStore,
  api: Pick<AssignmentsApi, 'downloadAttachment'>,
  describeError: (error: unknown) => string,
): AttachmentDownloader {
  const scope: RequestScope = session.createScope()
  const state = reactive<DownloadState>({ busyAttachmentId: null, error: '', notice: '' })
  const urls = new Set<string>()
  let disposed = false

  function revokeAll(): void {
    for (const url of urls) {
      URL.revokeObjectURL(url)
    }
    urls.clear()
  }

  async function fetchBlob(input: {
    id: string
    expected?: ExpectedAttachment
  }): Promise<Blob | null> {
    const attachmentId = input.id
    if (disposed || !scope.isCurrent() || state.busyAttachmentId !== null) {
      return null
    }
    state.busyAttachmentId = attachmentId
    state.error = ''
    state.notice = ''
    try {
      const response = await api.downloadAttachment(attachmentId, scope, input.expected)
      if (disposed || !scope.isCurrent()) {
        return null
      }
      state.notice = `已取回 ${(response.byteLength / 1024).toFixed(0)} KiB。`
      return response.blob
    } catch (error) {
      if (disposed || !scope.isCurrent()) {
        return null
      }
      state.error = describeError(error)
      return null
    } finally {
      if (!disposed && scope.isCurrent()) {
        state.busyAttachmentId = null
      }
    }
  }

  function save(blob: Blob, filename: string): void {
    const url = URL.createObjectURL(blob)
    urls.add(url)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = sanitizeFilename(filename)
    anchor.rel = 'noopener'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
    // 立刻释放：这一份字节已经交给浏览器下载了，页面不再持有它。
    URL.revokeObjectURL(url)
    urls.delete(url)
  }

  async function download(input: {
    id: string
    filename: string
    expected?: ExpectedAttachment
  }): Promise<void> {
    const blob = await fetchBlob({ id: input.id, expected: input.expected })
    if (blob === null) {
      return
    }
    save(blob, input.filename)
  }

  function dispose(): void {
    disposed = true
    revokeAll()
    scope.dispose()
  }

  return { state, fetchBlob, save, download, dispose }
}
