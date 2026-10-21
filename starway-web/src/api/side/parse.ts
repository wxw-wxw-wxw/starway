import { MEMORY_SEARCH_MODES } from '@/api/ai/enums'
import type { MemorySearchMode } from '@/api/ai/enums'
import { parseRun } from '@/api/ai/parse'
import type { Run } from '@/api/ai/parse'
import {
  expectObject,
  malformedResponseError,
  readArray,
  readNonEmptyString,
  readStrictOptionalInt,
  readStrictOptionalString,
} from '@/api/readers'

/**
 * AI 旁路（side thread / side interaction）DTO 的严格解析。
 *
 * 与主线**刻意不同**的三处（都来自真实契约）：
 * 1. 线程、轮次是**旁路自己的形状**，不能拿主线 turn 硬套：
 *    轮次正文叫 `answer_content`，运行摘要叫 `latest_run`（`omitempty`，可整段缺席）。
 * 2. `latest_run` 缺席是**合法**的（运行还没建/已过期），不等于「这次追问没有发生过」。
 * 3. 运行查询对旁路返回的 `user_message` / `assistant_message` 是**零值对象**
 *    （id 为空、字段全在），所以这里**只解析 run**，两条消息按「是否有非空 id」判定存在性 ——
 *    拿 B 的 `parseTurn`（要求两条消息都有 id）会直接把合法响应判成坏报文。
 */

const SIDE_RUN_MODES = ['side', 'main'] as const

export interface SideThread {
  id: string
  conversationId: string
  anchorMessageId: string
  nextTurnNumber: number
  /** `omitempty`：可以整段缺席。 */
  summaryContent: string | null
  summaryThroughTurnNumber: number
  version: number
  createdAt: string
  updatedAt: string
  closedAt: string | null
  deletedAt: string | null
}

/** 旁路运行：复用主线的 run 解析（字段同一形状），但另外记住 mode 与关联轮次。 */
export interface SideRun {
  run: Run
  mode: string
  sideInteractionId: string | null
  retryOfRunId: string | null
}

export interface SideInteraction {
  id: string
  sideThreadId: string
  turnNumber: number
  questionContent: string
  /** 未完成/失败时是空串；旁路**没有** main_result。 */
  answerContent: string
  version: number
  createdAt: string
  updatedAt: string
  /** `omitempty`：缺席就是「这次追问还没有运行摘要」。 */
  latestRun: SideRun | null
}

/** 202 新建轮次的联合响应：三段一起回来。 */
export interface CreatedSideInteraction {
  thread: SideThread
  interaction: SideInteraction
  run: SideRun
}

export interface SidePage<T> {
  items: T[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
}

function requiredInt(record: Record<string, unknown>, key: string, where: string): number {
  const value = readStrictOptionalInt(record, key, where)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredString(record: Record<string, unknown>, key: string, where: string): string {
  const value = readNonEmptyString(record, key)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredBool(record: Record<string, unknown>, key: string, where: string): boolean {
  const value = record[key]
  if (typeof value !== 'boolean') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

export function parseSideThread(input: unknown): SideThread {
  const record = expectObject(input, 'side_thread')
  return {
    id: requiredString(record, 'id', 'side_thread'),
    conversationId: requiredString(record, 'conversation_id', 'side_thread'),
    anchorMessageId: requiredString(record, 'anchor_message_id', 'side_thread'),
    nextTurnNumber: requiredInt(record, 'next_turn_number', 'side_thread'),
    summaryContent: readStrictOptionalString(record, 'summary_content', 'side_thread'),
    summaryThroughTurnNumber: requiredInt(record, 'summary_through_turn_number', 'side_thread'),
    version: requiredInt(record, 'version', 'side_thread'),
    createdAt: requiredString(record, 'created_at', 'side_thread'),
    updatedAt: requiredString(record, 'updated_at', 'side_thread'),
    closedAt: readStrictOptionalString(record, 'closed_at', 'side_thread'),
    deletedAt: readStrictOptionalString(record, 'deleted_at', 'side_thread'),
  }
}

export function parseSideRun(input: unknown, where = 'side_run'): SideRun {
  const record = expectObject(input, where)
  const run = parseRun(record)
  if (run === null) {
    throw malformedResponseError(`${where}.run`)
  }
  const mode = readNonEmptyString(record, 'mode') ?? ''
  if (!SIDE_RUN_MODES.includes(mode as (typeof SIDE_RUN_MODES)[number])) {
    throw malformedResponseError(`${where}.mode`)
  }
  const memoryMode = record['memory_search_mode']
  if (memoryMode !== undefined && memoryMode !== null) {
    if (
      typeof memoryMode !== 'string' ||
      !MEMORY_SEARCH_MODES.includes(memoryMode as MemorySearchMode)
    ) {
      throw malformedResponseError(`${where}.memory_search_mode`)
    }
  }
  return {
    run,
    mode,
    sideInteractionId: readStrictOptionalString(record, 'side_interaction_id', where),
    retryOfRunId: readStrictOptionalString(record, 'retry_of_run_id', where),
  }
}

export function parseSideInteraction(input: unknown): SideInteraction {
  const record = expectObject(input, 'side_interaction')
  const latest = record['latest_run']
  const answer = record['answer_content']
  if (typeof answer !== 'string') {
    throw malformedResponseError('side_interaction.answer_content')
  }
  return {
    id: requiredString(record, 'id', 'side_interaction'),
    sideThreadId: requiredString(record, 'side_thread_id', 'side_interaction'),
    turnNumber: requiredInt(record, 'turn_number', 'side_interaction'),
    questionContent:
      typeof record['question_content'] === 'string' ? record['question_content'] : '',
    answerContent: answer,
    version: requiredInt(record, 'version', 'side_interaction'),
    createdAt: requiredString(record, 'created_at', 'side_interaction'),
    updatedAt: requiredString(record, 'updated_at', 'side_interaction'),
    // 缺席是合法的：那是「这次追问还没有运行」，不是坏报文。
    latestRun:
      latest === undefined || latest === null
        ? null
        : parseSideRun(latest, 'side_interaction.latest_run'),
  }
}

export function parseCreatedSideInteraction(input: unknown): CreatedSideInteraction {
  const record = expectObject(input, 'created_side_interaction')
  return {
    thread: parseSideThread(record['thread']),
    interaction: parseSideInteraction(record['interaction']),
    run: parseSideRun(record['run'], 'created_side_interaction.run'),
  }
}

export function parseSideThreadPage(input: unknown): SidePage<SideThread> {
  const record = expectObject(input, 'side_thread_page')
  return {
    items: readArray(record, 'items', 'side_thread_page').map(parseSideThread),
    limit: requiredInt(record, 'limit', 'side_thread_page'),
    offset: requiredInt(record, 'offset', 'side_thread_page'),
    total: requiredInt(record, 'total', 'side_thread_page'),
    hasMore: requiredBool(record, 'has_more', 'side_thread_page'),
  }
}

export function parseSideInteractionPage(input: unknown): SidePage<SideInteraction> {
  const record = expectObject(input, 'side_interaction_page')
  return {
    items: readArray(record, 'items', 'side_interaction_page').map(parseSideInteraction),
    limit: requiredInt(record, 'limit', 'side_interaction_page'),
    offset: requiredInt(record, 'offset', 'side_interaction_page'),
    total: requiredInt(record, 'total', 'side_interaction_page'),
    hasMore: requiredBool(record, 'has_more', 'side_interaction_page'),
  }
}

export interface SideRunQuery {
  run: SideRun
  /**
   * 旁路的 user/assistant 消息是**零值对象**（id 为空）。
   * 这里只报告「有没有一条真实存在的消息」，不解析主线 turn 的双消息结构。
   */
  hasUserMessage: boolean
  hasAssistantMessage: boolean
}

export function parseSideRunQuery(input: unknown): SideRunQuery {
  const record = expectObject(input, 'side_run_query')
  const userMessage = expectObject(record['user_message'], 'side_run_query.user_message')
  const assistantMessage = expectObject(
    record['assistant_message'],
    'side_run_query.assistant_message',
  )
  return {
    run: parseSideRun(record['run'], 'side_run_query.run'),
    hasUserMessage: readNonEmptyString(userMessage, 'id') !== null,
    hasAssistantMessage: readNonEmptyString(assistantMessage, 'id') !== null,
  }
}
