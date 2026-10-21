import { ApiCode, ApiError } from '@/api/errors'

import { isTerminalEvent, parseStreamFrame } from './events'
import type { RunStep, RunStreamEvent, StreamIdentity } from './events'
import { DEFAULT_SSE_STREAM_LIMITS, readSseStream } from './sseTransport'
import type { SseStreamLimits } from './sseTransport'

/**
 * 主线运行事件的读取。
 *
 * 读取纪律（上限、取消、终帧后收尾、EOF 判定）已抽到 `readSseStream`，
 * 这里只保留**主线专属**的帧解析与校验（步骤序号严格递增）。
 */
export type RunStreamLimits = SseStreamLimits

export const DEFAULT_RUN_STREAM_LIMITS = DEFAULT_SSE_STREAM_LIMITS

export interface ReadRunStreamOptions {
  signal?: AbortSignal
  limits?: RunStreamLimits
  /** 便于测试注入时钟；默认用全局定时器。 */
  now?: () => number
}

/**
 * 读取一条主线运行事件流，逐条回调受控事件，返回终帧。
 *
 * 正常结束的唯一标志是收到 `completed` 或 `error`；EOF 时没有终帧、
 * 或尾部还剩半帧，都判为「没读完」，绝不冒充完成。
 */
export async function readRunStream(
  body: ReadableStream<Uint8Array>,
  identity: StreamIdentity,
  onEvent: (event: RunStreamEvent) => void,
  options: ReadRunStreamOptions = {},
): Promise<RunStreamEvent | null> {
  let lastStepSequence = 0
  return readSseStream<RunStreamEvent>({
    body,
    signal: options.signal,
    limits: options.limits,
    now: options.now,
    // 调用方已知的运行号是**基线**：第一帧与后续帧都必须与它一致。
    initialRunId: identity.runId,
    parseFrame: (frame, knownRunId) =>
      parseStreamFrame(frame, {
        requestId: identity.requestId,
        runId: knownRunId,
      }),
    isTerminal: isTerminalEvent,
    validate: (event) => {
      if (event.kind === 'step') {
        if (event.step.sequence <= lastStepSequence) {
          // 允许跳号，不允许重复或逆序。
          throw new ApiError({
            reason: 'local',
            code: ApiCode.streamProtocolViolation,
            message: 'step sequence not strictly increasing',
          })
        }
        lastStepSequence = event.step.sequence
      }
    },
    onEvent,
  })
}

/**
 * 事件归约：把一串受控事件折叠成工作台要显示的运行视图。
 *
 * 关键在于**不越权**：
 * - delta 只累积成「生成中草稿」，永远不是正式答案；
 * - step 只进步骤面板，不参与拼答案；
 * - 正式答案只可能来自 completed 里通过发布校验的 main_result。
 */
export class RunStreamAccumulator {
  readonly requestId: string

  runId: string | null = null

  draft = ''

  steps: RunStep[] = []

  notices: { code: string; message: string }[] = []

  lastStage: string | null = null

  completed: Extract<RunStreamEvent, { kind: 'completed' }> | null = null

  error: Extract<RunStreamEvent, { kind: 'error' }> | null = null

  constructor(requestId: string) {
    this.requestId = requestId
  }

  get terminal(): RunStreamEvent | null {
    return this.completed ?? this.error
  }

  apply(event: RunStreamEvent): void {
    switch (event.kind) {
      case 'started':
        this.runId = event.runId
        return
      case 'progress':
        this.lastStage = event.stage
        return
      case 'delta':
        // 只作为草稿累积，绝不进入正式答案区。
        this.draft += event.content
        return
      case 'notice':
        this.notices.push({ code: event.code, message: event.message })
        return
      case 'step':
        this.steps.push(event.step)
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
