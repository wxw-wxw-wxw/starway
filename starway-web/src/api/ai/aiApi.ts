import { ApiCode, ApiError } from '@/api/errors'
import type { HttpResult } from '@/api/http'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  parseClarificationAnswerResult,
  parseConversation,
  parseDeleteResult,
  parseMessage,
  parsePage,
  parsePreviewResult,
  parseTurn,
  parseUploadResult,
  malformedResponseError,
} from './parse'
import type {
  ClarificationAnswerResult,
  Conversation,
  DeleteResult,
  Message,
  Page,
  PreviewResult,
  Turn,
  UploadResult,
} from './parse'
import type { AnswerMode, EducationStage, MemorySearchMode, Subject } from './enums'

export const AI_PATHS = {
  conversations: '/api/v1/conversations',
  conversation: (id: string) => `/api/v1/conversations/${encodeURIComponent(id)}`,
  messages: (id: string) => `/api/v1/conversations/${encodeURIComponent(id)}/messages`,
  run: (requestId: string) => `/api/v1/agent-runs/${encodeURIComponent(requestId)}`,
  retries: (requestId: string) => `/api/v1/agent-runs/${encodeURIComponent(requestId)}/retries`,
  stream: (requestId: string) => `/api/v1/agent-runs/${encodeURIComponent(requestId)}/stream`,
  images: '/api/v1/ai-images',
  imagePreview: (id: string) => `/api/v1/ai-images/${encodeURIComponent(id)}/preview`,
  image: (id: string) => `/api/v1/ai-images/${encodeURIComponent(id)}`,
  clarificationAnswers: (id: string) =>
    `/api/v1/image-clarifications/${encodeURIComponent(id)}/answers`,
} as const

export interface CreateConversationInput {
  title?: string
  subject?: Subject
  educationStage?: EducationStage
}

export interface AskInput {
  requestId: string
  content: string
  answerMode?: AnswerMode
  imageIds?: string[]
  /** 通用补问的来源：必须是来源运行的 **run.id**，不是 request_id。 */
  sourceRunId?: string
  memorySearchMode?: MemorySearchMode
}

/**
 * 成功的状态码断言。
 *
 * 后端有些接口会返回「首次 / 重放」两种成功码（上传 201/200、删除 202/200、
 * 澄清回答 201/200），这两类都算成功；除此之外的成功码说明对方行为与契约不符，
 * 宁可报错也不猜。
 */
function expectStatus(result: HttpResult, allowed: number[], where: string): void {
  if (!allowed.includes(result.status)) {
    throw malformedResponseError(`${where} unexpected success status ${result.status}`)
  }
}

function parseOrThrow<T>(value: T | null, where: string): T {
  if (value === null) {
    throw malformedResponseError(where)
  }
  return value
}

/**
 * 只写入真正给过的字段。
 *
 * 后端的 `answer_mode` / `source_run_id` 是「缺失合法、显式 null 非法」，
 * 所以这里绝不能为了省事塞 null 进去 —— 那会直接把一个好请求变成 400。
 */
function compactBody(entries: Record<string, unknown>): Record<string, unknown> {
  const body: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(entries)) {
    if (value !== undefined) {
      body[key] = value
    }
  }
  return body
}

export function createAiApi(session: SessionStore) {
  async function createConversation(
    input: CreateConversationInput,
    scope?: RequestScope,
  ): Promise<Conversation> {
    const result = await session.authedRequestJson(AI_PATHS.conversations, {
      method: 'POST',
      body: compactBody({
        title: input.title,
        subject: input.subject,
        education_stage: input.educationStage,
      }),
      scope,
    })
    expectStatus(result, [201], 'create conversation')
    return parseOrThrow(parseConversation(result.json), 'conversation')
  }

  async function listConversations(
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<Page<Conversation>> {
    const query = new URLSearchParams()
    if (page.limit !== undefined) query.set('limit', String(page.limit))
    if (page.offset !== undefined) query.set('offset', String(page.offset))
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    const result = await session.authedRequestJson(`${AI_PATHS.conversations}${suffix}`, { scope })
    return parseOrThrow(
      parsePage(result.json, parseConversation, 'conversations'),
      'conversation list',
    )
  }

  async function getConversation(id: string, scope?: RequestScope): Promise<Conversation> {
    const result = await session.authedRequestJson(AI_PATHS.conversation(id), { scope })
    return parseOrThrow(parseConversation(result.json), 'conversation')
  }

  /** 只改标题，使用编辑时取得的版本；冲突时不自动覆盖。 */
  async function renameConversation(
    id: string,
    title: string,
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<Conversation> {
    const result = await session.authedRequestJson(AI_PATHS.conversation(id), {
      method: 'PATCH',
      body: { title, expected_version: expectedVersion },
      scope,
    })
    expectStatus(result, [200], 'rename conversation')
    return parseOrThrow(parseConversation(result.json), 'renamed conversation')
  }

  /** 删除必须带最新版本号；版本冲突由调用方刷新，**不**自动用新版本号重删。 */
  async function deleteConversation(
    id: string,
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<void> {
    const result = await session.authedRequestJson(AI_PATHS.conversation(id), {
      method: 'DELETE',
      body: { expected_version: expectedVersion },
      scope,
    })
    expectStatus(result, [200], 'delete conversation')
  }

  async function ask(conversationId: string, input: AskInput, scope?: RequestScope): Promise<Turn> {
    const result = await session.authedRequestJson(AI_PATHS.messages(conversationId), {
      method: 'POST',
      body: compactBody({
        request_id: input.requestId,
        content: input.content,
        answer_mode: input.answerMode,
        image_ids: input.imageIds,
        source_run_id: input.sourceRunId,
        memory_search_mode: input.memorySearchMode,
      }),
      scope,
    })
    expectStatus(result, [202], 'ask')
    return parseOrThrow(parseTurn(result.json), 'turn')
  }

  /** 历史消息。注意 offset 0 是**最新一页**，页内按序号从旧到新排。 */
  async function listMessages(
    conversationId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<Page<Message>> {
    const query = new URLSearchParams()
    if (page.limit !== undefined) query.set('limit', String(page.limit))
    if (page.offset !== undefined) query.set('offset', String(page.offset))
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    const result = await session.authedRequestJson(
      `${AI_PATHS.messages(conversationId)}${suffix}`,
      { scope },
    )
    return parseOrThrow(parsePage(result.json, parseMessage, 'messages'), 'message list')
  }

  /** 用原 request_id 核对运行：这是断流、超时、结果未知时的权威来源。 */
  async function getRun(requestId: string, scope?: RequestScope): Promise<Turn> {
    const result = await session.authedRequestJson(AI_PATHS.run(requestId), { scope })
    return parseOrThrow(parseTurn(result.json), 'run turn')
  }

  /**
   * 主动重试：只发 `{request_id}`，**绝不**带上正文/模式/来源/图片 ——
   * 后端会继承父运行，多带任何字段（包括 null/[]）都会被拒。
   */
  async function retryRun(
    parentRequestId: string,
    newRequestId: string,
    scope?: RequestScope,
  ): Promise<Turn> {
    const result = await session.authedRequestJson(AI_PATHS.retries(parentRequestId), {
      method: 'POST',
      body: { request_id: newRequestId },
      scope,
    })
    expectStatus(result, [202], 'retry run')
    return parseOrThrow(parseTurn(result.json), 'retry turn')
  }

  async function uploadImage(
    requestId: string,
    file: File,
    scope?: RequestScope,
  ): Promise<UploadResult> {
    const form = new FormData()
    // 字段名与数量都被后端严格校验：只能有 request_id 与 file 两个。
    form.append('request_id', requestId)
    form.append('file', file)
    const result = await session.authedRequestJson(AI_PATHS.images, {
      method: 'POST',
      body: form,
      scope,
    })
    expectStatus(result, [201, 200], 'upload image')
    return parseOrThrow(parseUploadResult(result.json), 'upload result')
  }

  /** 预览 URL 是对象存储的**短期签名地址**，只许短期展示，不附 Bearer。 */
  async function previewImage(imageId: string, scope?: RequestScope): Promise<PreviewResult> {
    const result = await session.authedRequestJson(AI_PATHS.imagePreview(imageId), { scope })
    return parseOrThrow(parsePreviewResult(result.json), 'preview')
  }

  /** 撤销「未被引用」的上传。被引用时后端拒绝，前端不重试、不猜。 */
  async function deleteImage(imageId: string, scope?: RequestScope): Promise<DeleteResult> {
    const result = await session.authedRequestJson(AI_PATHS.image(imageId), {
      method: 'DELETE',
      scope,
    })
    expectStatus(result, [202, 200], 'delete image')
    return parseOrThrow(parseDeleteResult(result.json), 'delete result')
  }

  /** 图片澄清：只提交本次回答与新意图编号，正文之外的字段一个都不给。 */
  async function answerClarification(
    clarificationId: string,
    input: { requestId: string; content: string },
    scope?: RequestScope,
  ): Promise<ClarificationAnswerResult> {
    const result = await session.authedRequestJson(AI_PATHS.clarificationAnswers(clarificationId), {
      method: 'POST',
      body: { request_id: input.requestId, content: input.content },
      scope,
    })
    expectStatus(result, [201, 200], 'clarification answer')
    return parseOrThrow(parseClarificationAnswerResult(result.json), 'clarification answer')
  }

  /**
   * 启动输出流。
   *
   * 只有这一条路径会拿到 Response 的 body；HTTP 状态与 Content-Type
   * 已经由 httpOpenStream 判过（401/429/503 的 JSON、200 HTML 都不是流式成功）。
   * 这里**不做**刷新后重发：重发 stream POST 会在服务端有副作用。
   */
  async function openRunStream(requestId: string, scope: RequestScope) {
    const response = await session.authedOpenStream(AI_PATHS.stream(requestId), { scope })
    if (response.status !== 200) {
      throw new ApiError({
        reason: 'http',
        status: response.status,
        code: ApiCode.unexpectedStatus,
        message: 'unexpected stream status',
      })
    }
    return response
  }

  return {
    createConversation,
    listConversations,
    getConversation,
    renameConversation,
    deleteConversation,
    ask,
    listMessages,
    getRun,
    retryRun,
    uploadImage,
    previewImage,
    deleteImage,
    answerClarification,
    openRunStream,
  }
}

export type AiApi = ReturnType<typeof createAiApi>
