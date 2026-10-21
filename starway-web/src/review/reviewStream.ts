import { ApiCode, ApiError } from '@/api/errors'
import {
  DIFFICULTIES,
  REVIEW_RESULTS,
  REVIEW_STAGES,
  SESSION_STATUSES,
  STREAM_NEXT_ACTIONS,
} from '@/api/review/enums'
import type {
  Difficulty,
  ReviewResult,
  ReviewStage,
  SessionStatus,
  StreamNextAction,
} from '@/api/review/enums'
import { DEFAULT_SSE_STREAM_LIMITS, readSseStream } from '@/stream/sseTransport'
import type { SseStreamLimits } from '@/stream/sseTransport'
import type { SseFrame } from '@/stream/sseDecode'

/**
 * 复习运行的专属 SSE 载荷与归约。
 *
 * 读取纪律（字节解码、上限、取消、终帧后尾部检查）复用 B 抽出的通用 transport；
 * 这里只做**复习专属**的校验：
 * - 公开事件名只有 started/progress/delta/completed/error（心跳是 `: heartbeat` 注释）；
 * - `request_id` 必须与本次一致，`run_id` 必须存在、一次流内一致，且**不能等于** request_id；
 * - 未知事件、重复 started、终帧后事件都失败关闭；
 * - 只保留白名单字段，标准答案/grading_rules/内部 reason/confidence 即使替身夹带也不保留。
 *
 * `completed` 只表示**这一条出题/评价运行**结束，不代表整场结束。真正的下一步
 * 以随后权威 GET 的场次为准；这里只记录服务端在终帧里给出的事实。
 */

export const REVIEW_STREAM_EVENT_NAMES = [
  'started',
  'progress',
  'delta',
  'completed',
  'error',
] as const

export type ReviewStreamEvent =
  | { kind: 'started'; runId: string; requestId: string }
  | { kind: 'progress'; runId: string; requestId: string; stage: ReviewStage }
  | { kind: 'delta'; runId: string; requestId: string; content: string }
  | {
      kind: 'completed'
      runId: string
      requestId: string
      /** 公开题面或公开反馈（本次运行产出的完整文本）。 */
      content: string
      itemOrdinal: number | null
      itemDifficulty: Difficulty | null
      /** 本题评价结论。 */
      result: ReviewResult | null
      /** 整场结论（只有结算时才有）。 */
      sessionResult: ReviewResult | null
      sessionStatus: SessionStatus | null
      nextAction: StreamNextAction | null
      nextRequestId: string | null
      nextReviewAt: string | null
    }
  | {
      kind: 'error'
      runId: string | null
      requestId: string
      code: string
      message: string
      retryable: boolean
      sessionStatus: SessionStatus | null
    }

export function isReviewTerminal(event: ReviewStreamEvent): boolean {
  return event.kind === 'completed' || event.kind === 'error'
}

export interface ReviewStreamIdentity {
  /** 发起 stream 时已知的 request_id（必须完全一致）。 */
  requestId: string
  /** 已知的 run_id；为 null 时以第一帧为准。 */
  runId: string | null
}

export interface ParsedReviewFrame {
  event: ReviewStreamEvent | null
  runId: string | null
}

function protocolViolation(message: string): ApiError {
  return new ApiError({
    reason: 'local',
    code: ApiCode.streamProtocolViolation,
    message,
  })
}

function asRecord(input: unknown): Record<string, unknown> | null {
  if (typeof input !== 'object' || input === null || Array.isArray(input)) {
    return null
  }
  return input as Record<string, unknown>
}

function optionalString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'string') {
    throw protocolViolation(`${key} must be a string when present`)
  }
  return value
}

function optionalInt(record: Record<string, unknown>, key: string): number | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw protocolViolation(`${key} must be an integer when present`)
  }
  return value
}

function optionalEnum<T extends readonly string[]>(
  record: Record<string, unknown>,
  key: string,
  allowed: T,
): T[number] | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'string' || !allowed.includes(value)) {
    throw protocolViolation(`${key} is not a recognized value`)
  }
  return value as T[number]
}

/**
 * 解析一帧。`identity.runId` 只用于核对；返回的 `runId` 是新出现的运行号。
 *
 * 任何身份错配、未知事件、字段缺失或类型错误都抛协议异常，由上层受控停止并去核对状态。
 */
export function parseReviewFrame(
  frame: SseFrame,
  identity: ReviewStreamIdentity,
  /** 本流内是否已经出现过 started（重复 started 是自相矛盾）。 */
  startedSeen = false,
): ParsedReviewFrame {
  if (frame.isCommentOnly) {
    // 心跳就是 `: heartbeat` 注释帧：只说明连接还活着。
    return { event: null, runId: null }
  }
  if (frame.event === null) {
    throw protocolViolation('frame has data but no event name')
  }
  if (
    !REVIEW_STREAM_EVENT_NAMES.includes(frame.event as (typeof REVIEW_STREAM_EVENT_NAMES)[number])
  ) {
    // 未知动作（包括主线/旁路的 notice/step）在这条流里都不合法：失败关闭。
    throw protocolViolation(`unknown review stream event: ${frame.event}`)
  }
  const name = frame.event as (typeof REVIEW_STREAM_EVENT_NAMES)[number]
  if (!frame.hasData) {
    throw protocolViolation(`event ${name} has no data field`)
  }

  let parsed: unknown
  try {
    parsed = JSON.parse(frame.data)
  } catch {
    throw protocolViolation(`event ${name} data is not valid JSON`)
  }
  const record = asRecord(parsed)
  if (record === null) {
    throw protocolViolation(`event ${name} data is not a JSON object`)
  }

  const requestId = record['request_id']
  if (typeof requestId !== 'string' || requestId === '' || requestId !== identity.requestId) {
    throw protocolViolation(`event ${name} request_id mismatch`)
  }

  const runIdRaw = record['run_id']
  let runId: string | null = null
  if (runIdRaw !== undefined && runIdRaw !== null) {
    if (typeof runIdRaw !== 'string' || runIdRaw === '') {
      throw protocolViolation(`event ${name} run_id is invalid`)
    }
    runId = runIdRaw
  }

  // run_id 不是 request_id：二者相同说明身份口径被搞混了。
  if (runId !== null && runId === requestId) {
    throw protocolViolation(`event ${name} run_id equals request_id`)
  }
  if (runId !== null && identity.runId !== null && runId !== identity.runId) {
    throw protocolViolation(`event ${name} run_id mismatch`)
  }

  if (name === 'error') {
    // 错误帧的运行号可以缺省（建流前失败时会走普通 HTTP，不会到这里）。
    const code = record['code']
    const retryable = record['retryable']
    if (typeof code !== 'string' || code === '') {
      throw protocolViolation('error.code missing')
    }
    if (typeof retryable !== 'boolean') {
      throw protocolViolation('error.retryable must be a boolean')
    }
    return {
      event: {
        kind: 'error',
        runId,
        requestId,
        code,
        message: optionalString(record, 'message') ?? '',
        retryable,
        sessionStatus: optionalEnum(record, 'session_status', SESSION_STATUSES),
      },
      runId,
    }
  }

  // 其余四类事件的运行号必须存在。
  if (runId === null) {
    throw protocolViolation(`event ${name} is missing run_id`)
  }

  switch (name) {
    case 'started': {
      if (startedSeen) {
        throw protocolViolation('duplicate started event')
      }
      return { event: { kind: 'started', runId, requestId }, runId }
    }

    case 'progress': {
      const stage = record['stage']
      if (typeof stage !== 'string' || !REVIEW_STAGES.includes(stage as ReviewStage)) {
        throw protocolViolation('progress.stage missing or not recognized')
      }
      return { event: { kind: 'progress', runId, requestId, stage: stage as ReviewStage }, runId }
    }

    case 'delta': {
      const content = record['content']
      if (typeof content !== 'string') {
        throw protocolViolation('delta.content must be a string')
      }
      return { event: { kind: 'delta', runId, requestId, content }, runId }
    }

    case 'completed': {
      const content = record['content']
      if (content !== undefined && typeof content !== 'string') {
        throw protocolViolation('completed.content must be a string when present')
      }
      const itemOrdinal = optionalInt(record, 'item_ordinal')
      if (itemOrdinal !== null && (itemOrdinal < 1 || itemOrdinal > 3)) {
        throw protocolViolation('completed.item_ordinal out of range')
      }
      const nextAction = optionalEnum(record, 'next_action', STREAM_NEXT_ACTIONS)
      const nextRequestId = optionalString(record, 'next_request_id')
      if (nextAction === 'stream_next_question' && nextRequestId === null) {
        throw protocolViolation('completed next_action requires next_request_id')
      }
      if (nextRequestId !== null && nextAction !== 'stream_next_question') {
        throw protocolViolation('completed next_request_id without stream_next_question')
      }
      return {
        event: {
          kind: 'completed',
          runId,
          requestId,
          content: content ?? '',
          itemOrdinal,
          itemDifficulty: optionalEnum(record, 'item_difficulty', DIFFICULTIES),
          result: optionalEnum(record, 'result', REVIEW_RESULTS),
          sessionResult: optionalEnum(record, 'session_result', REVIEW_RESULTS),
          sessionStatus: optionalEnum(record, 'session_status', SESSION_STATUSES),
          nextAction,
          nextRequestId,
          nextReviewAt: optionalString(record, 'next_review_at'),
        },
        runId,
      }
    }
  }
}

export type ReviewStreamLimits = SseStreamLimits
export const DEFAULT_REVIEW_STREAM_LIMITS = DEFAULT_SSE_STREAM_LIMITS

export interface ReadReviewStreamOptions {
  signal?: AbortSignal
  limits?: ReviewStreamLimits
  now?: () => number
}

/**
 * 读取一条复习运行事件流，逐条回调受控事件，返回终帧。
 *
 * 与主线共用同一套有界读取；EOF 没有终帧、半帧、终帧后再来事件都判「没读完」。
 */
export async function readReviewStream(
  body: ReadableStream<Uint8Array>,
  identity: ReviewStreamIdentity,
  onEvent: (event: ReviewStreamEvent) => void,
  options: ReadReviewStreamOptions = {},
): Promise<ReviewStreamEvent | null> {
  let startedSeen = false
  return readSseStream<ReviewStreamEvent>({
    body,
    signal: options.signal,
    limits: options.limits,
    now: options.now,
    // 已知的复习运行号同样是基线，不由第一帧覆盖。
    initialRunId: identity.runId,
    parseFrame: (frame, knownRunId) => {
      const parsed = parseReviewFrame(
        frame,
        { requestId: identity.requestId, runId: knownRunId },
        startedSeen,
      )
      if (parsed.event?.kind === 'started') {
        startedSeen = true
      }
      return parsed
    },
    isTerminal: isReviewTerminal,
    onEvent,
  })
}

/**
 * 归约：只保留展示需要的事实，不把 delta 与 completed 拼成两份文本。
 *
 * `draft` 只作「正在生成」的可见文本；权威文本是 `completed.content`。
 */
export class ReviewStreamAccumulator {
  readonly requestId: string

  runId: string | null = null

  /** 生成中的可见文本（只用于展示进度，不进入权威题面/反馈）。 */
  draft = ''

  lastStage: ReviewStage | null = null

  completed: Extract<ReviewStreamEvent, { kind: 'completed' }> | null = null

  error: Extract<ReviewStreamEvent, { kind: 'error' }> | null = null

  constructor(requestId: string) {
    this.requestId = requestId
  }

  get terminal(): ReviewStreamEvent | null {
    return this.completed ?? this.error
  }

  /** 权威公开文本：只来自 completed，缺失就是 null（不拿 delta 冒充）。 */
  get publicText(): string | null {
    return this.completed === null ? null : this.completed.content
  }

  apply(event: ReviewStreamEvent): void {
    switch (event.kind) {
      case 'started':
        this.runId = event.runId
        return
      case 'progress':
        this.lastStage = event.stage
        return
      case 'delta':
        this.draft += event.content
        return
      case 'completed':
        this.completed = event
        return
      case 'error':
        this.error = event
        return
    }
  }
}
