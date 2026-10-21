import type { MemorySearchMode } from '@/api/ai/enums'
import type { HttpResult } from '@/api/http'
import { malformedResponseError } from '@/api/readers'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  parseCreatedSideInteraction,
  parseSideInteraction,
  parseSideInteractionPage,
  parseSideRunQuery,
  parseSideThread,
  parseSideThreadPage,
} from './parse'
import type {
  CreatedSideInteraction,
  SideInteraction,
  SidePage,
  SideRun,
  SideRunQuery,
  SideThread,
} from './parse'

export const SIDE_PATHS = {
  /** 会话的旁路线程集合：POST 建/取，GET 列。 */
  threads: (conversationId: string) =>
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/side-threads`,
  thread: (sideThreadId: string) => `/api/v1/side-threads/${encodeURIComponent(sideThreadId)}`,
  interactions: (sideThreadId: string) =>
    `/api/v1/side-threads/${encodeURIComponent(sideThreadId)}/interactions`,
  interaction: (interactionId: string) =>
    `/api/v1/side-interactions/${encodeURIComponent(interactionId)}`,
  /** 主动重试：URL 是**父运行**的 request_id。 */
  sideRetries: (parentRequestId: string) =>
    `/api/v1/agent-runs/${encodeURIComponent(parentRequestId)}/side-retries`,
  run: (requestId: string) => `/api/v1/agent-runs/${encodeURIComponent(requestId)}`,
  stream: (requestId: string) => `/api/v1/agent-runs/${encodeURIComponent(requestId)}/stream`,
} as const

/** 旁路追问内容：去首尾后 1..5000 个 Unicode 字符（后端按 rune 计）。 */
export const MAX_SIDE_QUESTION_CHARS = 5000

function expectStatus(result: HttpResult, allowed: number[], where: string): void {
  if (!allowed.includes(result.status)) {
    throw malformedResponseError(`${where} unexpected success status ${result.status}`)
  }
}

function pageQuery(page: { limit?: number; offset?: number }): string {
  const query = new URLSearchParams()
  if (page.limit !== undefined) {
    query.set('limit', String(page.limit))
  }
  if (page.offset !== undefined) {
    query.set('offset', String(page.offset))
  }
  return query.size > 0 ? `?${query.toString()}` : ''
}

function compactBody(entries: Record<string, unknown>): Record<string, unknown> {
  const body: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(entries)) {
    if (value !== undefined) {
      body[key] = value
    }
  }
  return body
}

export function createSideApi(session: SessionStore) {
  /**
   * 创建或取得锚点线程。
   * 新建 201 / 已有 200，两者都算成功；返回体**就是线程**，不是主线 turn。
   */
  async function createOrGetThread(
    conversationId: string,
    anchorMessageId: string,
    scope?: RequestScope,
  ): Promise<{ thread: SideThread; created: boolean }> {
    const result = await session.authedRequestJson(SIDE_PATHS.threads(conversationId), {
      method: 'POST',
      body: { anchor_message_id: anchorMessageId },
      scope,
    })
    expectStatus(result, [201, 200], 'create side thread')
    return { thread: parseSideThread(result.json), created: result.status === 201 }
  }

  async function listThreads(
    conversationId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<SidePage<SideThread>> {
    const result = await session.authedRequestJson(
      `${SIDE_PATHS.threads(conversationId)}${pageQuery(page)}`,
      { scope },
    )
    return parseSideThreadPage(result.json)
  }

  async function getThread(sideThreadId: string, scope?: RequestScope): Promise<SideThread> {
    const result = await session.authedRequestJson(SIDE_PATHS.thread(sideThreadId), { scope })
    return parseSideThread(result.json)
  }

  /** 删除线程：**200 并返回被删线程**（不是 204），必须带 `expected_version`。 */
  async function deleteThread(
    sideThreadId: string,
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<SideThread> {
    const result = await session.authedRequestJson(SIDE_PATHS.thread(sideThreadId), {
      method: 'DELETE',
      body: { expected_version: expectedVersion },
      scope,
    })
    expectStatus(result, [200], 'delete side thread')
    return parseSideThread(result.json)
  }

  /** 新建一次旁路追问：202，返回 {thread, interaction, run} 三段。 */
  async function createInteraction(
    sideThreadId: string,
    input: { requestId: string; content: string; memorySearchMode?: MemorySearchMode },
    scope?: RequestScope,
  ): Promise<CreatedSideInteraction> {
    const result = await session.authedRequestJson(SIDE_PATHS.interactions(sideThreadId), {
      method: 'POST',
      body: compactBody({
        request_id: input.requestId,
        content: input.content,
        memory_search_mode: input.memorySearchMode,
      }),
      scope,
    })
    expectStatus(result, [202], 'create side interaction')
    return parseCreatedSideInteraction(result.json)
  }

  async function listInteractions(
    sideThreadId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<SidePage<SideInteraction>> {
    const result = await session.authedRequestJson(
      `${SIDE_PATHS.interactions(sideThreadId)}${pageQuery(page)}`,
      { scope },
    )
    return parseSideInteractionPage(result.json)
  }

  /** 单轮次：返回的就是 interaction（不是 `{user_message,assistant_message,run}`）。 */
  async function getInteraction(
    interactionId: string,
    scope?: RequestScope,
  ): Promise<SideInteraction> {
    const result = await session.authedRequestJson(SIDE_PATHS.interaction(interactionId), { scope })
    return parseSideInteraction(result.json)
  }

  /**
   * 主动重试：URL 用**父运行**的 request_id，正文只带**新** request_id
   * （和后端会忽略的 memory_search_mode 之前的可选项）——**不重传问题**。
   * 202，返回复用同一 interaction + `latest_run` = 新重试运行。
   */
  async function retrySideRun(
    parentRequestId: string,
    input: { requestId: string; memorySearchMode?: MemorySearchMode },
    scope?: RequestScope,
  ): Promise<SideInteraction> {
    const result = await session.authedRequestJson(SIDE_PATHS.sideRetries(parentRequestId), {
      method: 'POST',
      body: compactBody({
        request_id: input.requestId,
        memory_search_mode: input.memorySearchMode,
      }),
      scope,
    })
    expectStatus(result, [202], 'retry side run')
    return parseSideInteraction(result.json)
  }

  /**
   * 通用运行查询。旁路的 user/assistant 消息是零值对象，
   * 所以这里只返回「运行 + 两条消息是否存在」，调用方必须自己核对
   * `mode === 'side'`、`side_interaction_id` 与 request_id。
   */
  async function getRun(requestId: string, scope?: RequestScope): Promise<SideRunQuery> {
    const result = await session.authedRequestJson(SIDE_PATHS.run(requestId), { scope })
    return parseSideRunQuery(result.json)
  }

  /** 打开旁路运行的输出流：与主线同一入口，按后端 mode 分流。 */
  async function openRunStream(
    requestId: string,
    scope: RequestScope,
  ): Promise<{ status: number; contentType: string | null; body: ReadableStream<Uint8Array> }> {
    const response = await session.authedOpenStream(SIDE_PATHS.stream(requestId), { scope })
    return response
  }

  return {
    createOrGetThread,
    listThreads,
    getThread,
    deleteThread,
    createInteraction,
    listInteractions,
    getInteraction,
    retrySideRun,
    getRun,
    openRunStream,
  }
}

export type SideApi = ReturnType<typeof createSideApi>

export type { CreatedSideInteraction, SideInteraction, SidePage, SideRun, SideRunQuery, SideThread }
