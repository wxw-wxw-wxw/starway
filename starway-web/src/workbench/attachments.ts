import { reactive } from 'vue'

import type { AiApi } from '@/api/ai/aiApi'
import { messageForApiError } from '@/api/errors'
import type { RequestScope } from '@/auth/sessionStore'

import { newRequestId } from './ids'

/**
 * 待提问图片的本地草稿状态。
 *
 * 三条硬约束：
 * 1. 每个上传有**独立**的 request_id；失败/结果未知时保持同一个意图，
 *    换号重试会不断制造新对象，是不允许的；
 * 2. 只把「已确认可用」且属于**当前会话草稿**的 image.id 发给提问；
 * 3. 本地 ObjectURL 在移除、切会话、卸载时一律 revoke，
 *    不把 Base64/URL 落到任何持久化或日志。
 */

/** 与后端 `MaxConversationMessageImages` 一致：单条消息最多三张。 */
export const MAX_IMAGES_PER_MESSAGE = 3

/** 前端预检用的上限；后端配置可以更严，最终以后端校验为准。 */
export const MAX_IMAGE_BYTES = 10 * 1024 * 1024

export const ALLOWED_IMAGE_TYPES = ['image/jpeg', 'image/png', 'image/webp'] as const

export type ImageDraftStatus = 'pending' | 'uploading' | 'uploaded' | 'failed'

export interface ImageDraft {
  localId: string
  fileName: string
  objectUrl: string
  status: ImageDraftStatus
  /** 冻结的上传意图编号：这一次上传无论重试几次都用它。 */
  uploadRequestId: string
  imageId: string | null
  replayed: boolean
  errorMessage: string | null
}

export interface PrecheckResult {
  ok: boolean
  message: string
}

/**
 * 本地预检：只是提前把明显不合规的文件挡下来，不是授权判定。
 * 真正的裁决在后端（伪造内容、动画 WebP、像素上限都由它拒绝）。
 */
export function precheckImageFile(file: File, existingCount: number): PrecheckResult {
  if (existingCount >= MAX_IMAGES_PER_MESSAGE) {
    return { ok: false, message: `最多只能带 ${MAX_IMAGES_PER_MESSAGE} 张图片。` }
  }
  const type = file.type.toLowerCase()
  if (!(ALLOWED_IMAGE_TYPES as readonly string[]).includes(type)) {
    return { ok: false, message: '只支持 JPEG、PNG 与静态 WebP 图片。' }
  }
  if (file.size <= 0) {
    return { ok: false, message: '这个文件是空的。' }
  }
  if (file.size > MAX_IMAGE_BYTES) {
    return { ok: false, message: '单张图片不能超过 10MiB。' }
  }
  return { ok: true, message: '' }
}

export interface AttachmentStore {
  readonly drafts: ImageDraft[]
  /** 有草稿尚未就绪（pending/uploading）时不能发送。 */
  readonly busy: boolean
  /** 可以随下一次提问发出的图片编号，顺序即用户选择顺序。 */
  readyImageIds: () => string[]
  addFiles: (files: File[], scope: RequestScope) => Promise<PrecheckResult>
  retryUpload: (localId: string, scope: RequestScope) => Promise<void>
  removeDraft: (localId: string) => void
  /** 切会话 / 退出登录 / 卸载：撤销本地引用，**不**批量删服务端对象。 */
  clear: () => void
}

export function createAttachmentStore(api: AiApi): AttachmentStore {
  const drafts = reactive<ImageDraft[]>([])
  /** 原文件只留在内存里（重试上传要用），刻意不放进响应式结构。 */
  const heldFiles = new Map<string, File>()

  function revoke(draft: ImageDraft): void {
    URL.revokeObjectURL(draft.objectUrl)
  }

  async function performUpload(draft: ImageDraft, file: File, scope: RequestScope): Promise<void> {
    draft.status = 'uploading'
    draft.errorMessage = null
    try {
      const result = await api.uploadImage(draft.uploadRequestId, file, scope)
      if (!scope.isCurrent() || !drafts.includes(draft)) {
        // 归属已经变了：结果只回收，不落进新页面。
        return
      }
      draft.imageId = result.image.id
      draft.replayed = result.replayed
      draft.status = 'uploaded'
    } catch (error) {
      if (!scope.isCurrent() || !drafts.includes(draft)) {
        return
      }
      // 失败与未知都保留**同一个** uploadRequestId：
      // 用户可以显式重试这一次上传，而不是换号再造一个对象。
      draft.status = 'failed'
      draft.errorMessage = messageForApiError(error)
    }
  }

  async function addFiles(files: File[], scope: RequestScope): Promise<PrecheckResult> {
    for (const [index, file] of files.entries()) {
      // 注意要算上**本次一起选的**前几张：否则一次选 4 张会绕过 3 张上限。
      const precheck = precheckImageFile(file, drafts.length + index)
      if (!precheck.ok) {
        // 预检不通过：零请求，也不留下任何草稿。
        return precheck
      }
    }
    const created: { draft: ImageDraft; file: File }[] = []
    for (const file of files) {
      // 必须是 reactive 的：后面在异步回调里直接改 `draft.status`，
      // 如果是裸对象，改动不会通知到模板 —— 上传失败会永远停在「上传中…」。
      const draft = reactive<ImageDraft>({
        localId: newRequestId(),
        fileName: file.name,
        objectUrl: URL.createObjectURL(file),
        status: 'pending',
        uploadRequestId: newRequestId(),
        imageId: null,
        replayed: false,
        errorMessage: null,
      })
      drafts.push(draft)
      heldFiles.set(draft.localId, file)
      created.push({ draft, file })
    }
    for (const { draft, file } of created) {
      // 每个上传**真正开始之前**再核对一次归属：
      // 排在后面的那些可能在等待期间被移除、或者会话/账号已经换了 ——
      // 那样就不该再启动它的上传（只在返回后检查是不够的）。
      if (!drafts.includes(draft) || !scope.isCurrent()) {
        continue
      }
      await performUpload(draft, file, scope)
    }
    return { ok: true, message: '' }
  }

  async function retryUpload(localId: string, scope: RequestScope): Promise<void> {
    const draft = drafts.find((item) => item.localId === localId)
    if (draft === undefined || draft.status === 'uploading') {
      return
    }
    const file = heldFiles.get(localId)
    if (file === undefined) {
      draft.status = 'failed'
      draft.errorMessage = '本地文件已不可用，请重新选择。'
      return
    }
    await performUpload(draft, file, scope)
  }

  function removeDraft(localId: string): void {
    const index = drafts.findIndex((draft) => draft.localId === localId)
    if (index < 0) {
      return
    }
    const [draft] = drafts.splice(index, 1)
    if (draft !== undefined) {
      revoke(draft)
    }
    heldFiles.delete(localId)
  }

  function clear(): void {
    for (const draft of drafts) {
      revoke(draft)
    }
    drafts.splice(0, drafts.length)
    heldFiles.clear()
  }

  return {
    drafts,
    get busy(): boolean {
      return drafts.some((draft) => draft.status === 'uploading' || draft.status === 'pending')
    },
    readyImageIds: (): string[] =>
      drafts
        .filter((draft) => draft.status === 'uploaded' && draft.imageId !== null)
        .map((draft) => draft.imageId as string),
    addFiles,
    retryUpload,
    removeDraft,
    clear,
  }
}
