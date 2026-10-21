import {
  expectObject,
  malformedResponseError,
  readArray,
  readEnum,
  readOptionalEnum,
  readStrictOptionalString,
} from '@/api/readers'
import type { ReviewPlan } from '@/api/learning/parse'
import { parseReviewPlan } from '@/api/learning/parse'

import {
  DIFFICULTIES,
  ITEM_STATUSES,
  MAX_REVIEW_ITEMS,
  NEXT_ACTIONS,
  PLAN_STAGES,
  RESULT_SOURCES,
  REVIEW_RESULTS,
  REVIEW_RUN_MODES,
  SELF_ASSESSMENTS,
  SESSION_STATUSES,
} from './enums'
import type {
  Difficulty,
  ItemStatus,
  NextAction,
  ReviewResult,
  ResultSource,
  ReviewRunMode,
  SelfAssessment,
  SessionStatus,
} from './enums'

/**
 * 复习中心 DTO 的严格运行时解析（后端 `internal/handler/review_plan.go`、
 * `review_session.go`、`review_agent_stream.go`）。
 *
 * 与学习域同一条纪律：
 * - `omitempty` 的字段（question/answer/feedback/result/result_source/
 *   next_action/next_request_id/finished_at/current_item/active_run）缺失即「服务端
 *   还没给」，统一解析成 `null`；**类型错了却算报文损坏**，不能悄悄当未知。
 * - 公开 DTO 里没有的字段（标准答案、grading_rules、内部 reason/confidence、
 *   user_id、conversation_id、消息 ID）这里**不解析、不保留**，替身多夹带也不展示。
 * - 跨字段一致性（归属、题号、成员关系）在这里就核，不留给页面「看着差不多」。
 */

export interface ReviewItem {
  id: string
  sessionId: string
  ordinal: number
  difficulty: Difficulty
  status: ItemStatus
  question: string | null
  answer: string | null
  feedback: string | null
  result: ReviewResult | null
  selfAssessment: SelfAssessment | null
  hintCount: number
  createdAt: string
  updatedAt: string
}

export interface ReviewActiveRun {
  id: string
  requestId: string
  mode: ReviewRunMode
  status: 'pending' | 'running'
  createdAt: string
  updatedAt: string
}

export interface ReviewSession {
  id: string
  planId: string
  status: SessionStatus
  startStage: number
  result: ReviewResult | null
  resultSource: ResultSource | null
  itemCount: number
  currentItem: ReviewItem | null
  items: ReviewItem[]
  activeRun: ReviewActiveRun | null
  nextAction: NextAction | null
  nextRequestId: string | null
  finishedAt: string | null
  version: number
  createdAt: string
  updatedAt: string
}

/** 历史列表的一场：只有摘要，没有题目正文。 */
export interface ReviewSessionSummary {
  id: string
  planId: string
  status: SessionStatus
  startStage: number
  result: ReviewResult | null
  resultSource: ResultSource | null
  itemCount: number
  finishedAt: string | null
  createdAt: string
  updatedAt: string
}

export interface ReviewPlanPage {
  items: ReviewPlan[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
}

export interface ReviewDuePage extends ReviewPlanPage {
  /** 服务端建议的刷新间隔（秒）；当前固定 600。 */
  pollIntervalSeconds: number
}

export interface ReviewSessionSummaryPage {
  items: ReviewSessionSummary[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
}

/** 同一道题的两份公开事实必须逐项一致（时间戳也属于公开事实）。 */
function samePublicItem(left: ReviewItem, right: ReviewItem): boolean {
  return (
    left.id === right.id &&
    left.sessionId === right.sessionId &&
    left.ordinal === right.ordinal &&
    left.difficulty === right.difficulty &&
    left.status === right.status &&
    left.question === right.question &&
    left.answer === right.answer &&
    left.feedback === right.feedback &&
    left.result === right.result &&
    left.selfAssessment === right.selfAssessment &&
    left.hintCount === right.hintCount &&
    left.createdAt === right.createdAt &&
    left.updatedAt === right.updatedAt
  )
}

function requiredString(record: Record<string, unknown>, key: string, where: string): string {
  const value = record[key]
  if (typeof value !== 'string' || value === '') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredInt(record: Record<string, unknown>, key: string, where: string): number {
  const value = record[key]
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredTime(record: Record<string, unknown>, key: string, where: string): string {
  const value = record[key]
  if (typeof value !== 'string' || value === '') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function stage(record: Record<string, unknown>, key: string, where: string): number {
  const value = requiredInt(record, key, where)
  if (!(PLAN_STAGES as readonly number[]).includes(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

export function parseReviewItem(input: unknown): ReviewItem {
  const record = expectObject(input, 'review_item')
  const where = 'review_item'
  const ordinal = requiredInt(record, 'ordinal', where)
  if (ordinal < 1 || ordinal > MAX_REVIEW_ITEMS) {
    throw malformedResponseError(`${where}.ordinal`)
  }
  const hintCount = requiredInt(record, 'hint_count', where)
  if (hintCount < 0) {
    throw malformedResponseError(`${where}.hint_count`)
  }
  return {
    id: requiredString(record, 'id', where),
    sessionId: requiredString(record, 'session_id', where),
    ordinal,
    difficulty: readEnum(record, 'difficulty', DIFFICULTIES, where),
    status: readEnum(record, 'status', ITEM_STATUSES, where),
    question: readStrictOptionalString(record, 'question', where),
    answer: readStrictOptionalString(record, 'answer', where),
    feedback: readStrictOptionalString(record, 'feedback', where),
    result: readOptionalEnum(record, 'result', REVIEW_RESULTS, where),
    selfAssessment: readOptionalEnum(record, 'self_assessment', SELF_ASSESSMENTS, where),
    hintCount,
    createdAt: requiredTime(record, 'created_at', where),
    updatedAt: requiredTime(record, 'updated_at', where),
  }
}

export function parseReviewActiveRun(input: unknown): ReviewActiveRun {
  const record = expectObject(input, 'review_active_run')
  const where = 'review_active_run'
  return {
    id: requiredString(record, 'id', where),
    requestId: requiredString(record, 'request_id', where),
    mode: readEnum(record, 'mode', REVIEW_RUN_MODES, where),
    status: readEnum(record, 'status', ['pending', 'running'] as const, where),
    createdAt: requiredTime(record, 'created_at', where),
    updatedAt: requiredTime(record, 'updated_at', where),
  }
}

export function parseReviewSession(input: unknown): ReviewSession {
  const record = expectObject(input, 'review_session')
  const where = 'review_session'
  const id = requiredString(record, 'id', where)
  const itemCount = requiredInt(record, 'item_count', where)
  if (itemCount < 0 || itemCount > MAX_REVIEW_ITEMS) {
    throw malformedResponseError(`${where}.item_count`)
  }

  const items = readArray(record, 'items', where).map((item) => parseReviewItem(item))
  // 题目必须属于本场、题号不重复、最多 3 题 —— 任何一条不成立都是自相矛盾。
  const seen = new Set<string>()
  const ordinals = new Set<number>()
  for (const item of items) {
    if (item.sessionId !== id) {
      throw malformedResponseError(`${where}.items.session_id`)
    }
    if (seen.has(item.id) || ordinals.has(item.ordinal)) {
      throw malformedResponseError(`${where}.items.duplicate`)
    }
    seen.add(item.id)
    ordinals.add(item.ordinal)
  }

  const currentInput = record['current_item']
  const currentItem =
    currentInput === undefined || currentInput === null ? null : parseReviewItem(currentInput)
  let canonicalCurrent: ReviewItem | null = null
  if (currentItem !== null) {
    if (currentItem.sessionId !== id) {
      throw malformedResponseError(`${where}.current_item.session_id`)
    }
    // 当前题必须是本场题目之一；而且**不能是同 id 的两份不同事实**。
    // 题面、题号、状态、答案、反馈等任一项矛盾都算报文损坏，绝不让显示、
    // 作答目标与回执核对分别依赖不同副本。
    const canonical = items.find((item) => item.id === currentItem.id)
    if (canonical === undefined) {
      throw malformedResponseError(`${where}.current_item`)
    }
    if (!samePublicItem(canonical, currentItem)) {
      throw malformedResponseError(`${where}.current_item.contradiction`)
    }
    // 只保留 items 里的唯一规范对象。
    canonicalCurrent = canonical
  }

  const activeInput = record['active_run']
  const activeRun =
    activeInput === undefined || activeInput === null ? null : parseReviewActiveRun(activeInput)

  const nextAction = readOptionalEnum(record, 'next_action', NEXT_ACTIONS, where)
  const nextRequestId = readStrictOptionalString(record, 'next_request_id', where)
  // next_request_id 只在 next_action=stream 时有意义；其他动作带着编号是自相矛盾。
  if (nextRequestId !== null && nextAction !== 'stream') {
    throw malformedResponseError(`${where}.next_request_id`)
  }
  if (nextAction === 'stream') {
    // 需要消费流时，必须能说出是哪条运行（active_run 或 next_request_id 至少一个）。
    if (activeRun === null && nextRequestId === null) {
      throw malformedResponseError(`${where}.next_action`)
    }
    if (activeRun !== null && nextRequestId !== null && activeRun.requestId !== nextRequestId) {
      throw malformedResponseError(`${where}.next_request_id`)
    }
  }
  // 有活跃运行时下一步只能是消费它；别的动作是有运行在跑却让客户端去干别的。
  if (activeRun !== null && nextAction !== null && nextAction !== 'stream') {
    throw malformedResponseError(`${where}.next_action`)
  }

  return {
    id,
    planId: requiredString(record, 'plan_id', where),
    status: readEnum(record, 'status', SESSION_STATUSES, where),
    startStage: stage(record, 'start_stage', where),
    result: readOptionalEnum(record, 'result', REVIEW_RESULTS, where),
    resultSource: readOptionalEnum(record, 'result_source', RESULT_SOURCES, where),
    itemCount,
    currentItem: canonicalCurrent,
    items,
    activeRun,
    nextAction,
    nextRequestId,
    finishedAt: readStrictOptionalString(record, 'finished_at', where),
    version: requiredInt(record, 'version', where),
    createdAt: requiredTime(record, 'created_at', where),
    updatedAt: requiredTime(record, 'updated_at', where),
  }
}

export function parseReviewSessionSummary(input: unknown): ReviewSessionSummary {
  const record = expectObject(input, 'review_session_summary')
  const where = 'review_session_summary'
  const itemCount = requiredInt(record, 'item_count', where)
  if (itemCount < 0 || itemCount > MAX_REVIEW_ITEMS) {
    throw malformedResponseError(`${where}.item_count`)
  }
  return {
    id: requiredString(record, 'id', where),
    planId: requiredString(record, 'plan_id', where),
    status: readEnum(record, 'status', SESSION_STATUSES, where),
    startStage: stage(record, 'start_stage', where),
    result: readOptionalEnum(record, 'result', REVIEW_RESULTS, where),
    resultSource: readOptionalEnum(record, 'result_source', RESULT_SOURCES, where),
    itemCount,
    finishedAt: readStrictOptionalString(record, 'finished_at', where),
    createdAt: requiredTime(record, 'created_at', where),
    updatedAt: requiredTime(record, 'updated_at', where),
  }
}

function readPageFields(
  record: Record<string, unknown>,
  where: string,
): { limit: number; offset: number; total: number; hasMore: boolean } {
  const limit = requiredInt(record, 'limit', where)
  const offset = requiredInt(record, 'offset', where)
  const total = requiredInt(record, 'total', where)
  const hasMore = record['has_more']
  if (typeof hasMore !== 'boolean') {
    throw malformedResponseError(`${where}.has_more`)
  }
  if (limit < 0 || offset < 0 || total < 0) {
    throw malformedResponseError(`${where}.pagination`)
  }
  return { limit, offset, total, hasMore }
}

export function parseReviewPlanPage(input: unknown): ReviewPlanPage {
  const record = expectObject(input, 'review_plan_page')
  const where = 'review_plan_page'
  const items = readArray(record, 'items', where).map((item) => parseReviewPlan(item))
  return { items, ...readPageFields(record, where) }
}

export function parseReviewDuePage(input: unknown): ReviewDuePage {
  const record = expectObject(input, 'review_due_page')
  const where = 'review_due_page'
  const items = readArray(record, 'items', where).map((item) => parseReviewPlan(item))
  const poll = requiredInt(record, 'poll_interval_seconds', where)
  if (poll <= 0) {
    throw malformedResponseError(`${where}.poll_interval_seconds`)
  }
  return { items, ...readPageFields(record, where), pollIntervalSeconds: poll }
}

export function parseReviewSessionSummaryPage(input: unknown): ReviewSessionSummaryPage {
  const record = expectObject(input, 'review_session_summary_page')
  const where = 'review_session_summary_page'
  const items = readArray(record, 'items', where).map((item) => parseReviewSessionSummary(item))
  return { items, ...readPageFields(record, where) }
}

/**
 * 单场读取的业务核对：`expectedId` 是路由里的场次，`expectedPlanId`（可选）
 * 是计划页/开始回执里的计划。返回别处的场次 = 不可接纳。
 */
export function assertSessionBelongs(
  session: ReviewSession,
  expectedId: string | null,
  expectedPlanId?: string,
): ReviewSession {
  if (expectedId !== null && session.id !== expectedId) {
    throw malformedResponseError('review_session.id')
  }
  if (expectedPlanId !== undefined && session.planId !== expectedPlanId) {
    throw malformedResponseError('review_session.plan_id')
  }
  return session
}
