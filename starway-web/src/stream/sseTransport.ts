import { ApiCode, ApiError } from '@/api/errors'

import { DEFAULT_MAX_FRAME_BYTES, SseByteDecoder } from './sseDecode'
import type { SseFrame } from './sseDecode'

/**
 * 有界 SSE 读取的**通用传输**：只负责「怎么读、什么时候必须停、停下来算什么结论」，
 * 帧内容由调用方解析与校验。
 *
 * 从主线 `readRunStream` 抽出（批次 F 的复习流需要另一套载荷，但读取纪律必须一致）：
 * - 三个上限都是**前端等待策略**，不声称改动了后端运行期限；
 * - 终帧后仍要看一小段尾部（终帧后事件 / 残帧），窗口有界；
 * - 取消是**监听**信号并主动 cancel reader，而不是只在 catch 里回头看；
 * - EOF 没有终帧、或尾部有半帧，都判为「没读完」，绝不冒充完成。
 */
export interface SseStreamLimits {
  /** 多久没有任何字节进展就认为卡住。 */
  noByteProgressMs: number
  /** 整个正文读取的总时长上限。 */
  totalMs: number
  /** 单个未完成帧的字节上限。 */
  maxFrameBytes: number
  /** 收到终帧后，还愿意再读多久来校验尾部。 */
  postTerminalDrainMs: number
}

export const DEFAULT_SSE_STREAM_LIMITS: SseStreamLimits = {
  noByteProgressMs: 60_000,
  totalMs: 15 * 60_000,
  maxFrameBytes: DEFAULT_MAX_FRAME_BYTES,
  postTerminalDrainMs: 2_000,
}

export interface SseStreamOptions<TEvent> {
  body: ReadableStream<Uint8Array>
  signal?: AbortSignal
  limits?: SseStreamLimits
  /** 便于测试注入时钟；默认用全局定时器。 */
  now?: () => number
  /**
   * 调用方**已知**的运行身份。读取器从它开始核对，绝不允许第一帧覆盖它。
   * 为 null/缺省时，以第一帧带 run_id 的事件为准（之后不得再变）。
   */
  initialRunId?: string | null
  /** 把一帧解析成事件；`event === null` 表示合法但无需回调（例如心跳）。 */
  parseFrame: (
    frame: SseFrame,
    knownRunId: string | null,
  ) => { runId: string | null; event: TEvent | null }
  /** 终帧判定（每个流只有一个终帧）。 */
  isTerminal: (event: TEvent) => boolean
  /** 业务校验：可以在其中抛 ApiError（例如步骤序号必须严格递增）。 */
  validate?: (event: TEvent) => void
  onEvent: (event: TEvent) => void
}

function timedOutError(code: string, where: string): ApiError {
  return new ApiError({ reason: 'timeout', code, message: where })
}

export async function readSseStream<TEvent>(
  options: SseStreamOptions<TEvent>,
): Promise<TEvent | null> {
  const limits = options.limits ?? DEFAULT_SSE_STREAM_LIMITS
  const decoder = new SseByteDecoder(limits.maxFrameBytes)
  const reader = options.body.getReader()

  // 已知身份从一开始就参与校验：不能等到第一帧到达才建立基线。
  let knownRunId: string | null = options.initialRunId ?? null
  let terminal: TEvent | null = null

  let stalled = false
  let totalExpired = false
  let callerAborted = false
  let noProgressTimer: ReturnType<typeof setTimeout> | null = null
  let totalTimer: ReturnType<typeof setTimeout> | null = null
  let drainTimer: ReturnType<typeof setTimeout> | null = null

  const clearTimers = (): void => {
    if (noProgressTimer !== null) {
      clearTimeout(noProgressTimer)
      noProgressTimer = null
    }
    if (totalTimer !== null) {
      clearTimeout(totalTimer)
      totalTimer = null
    }
    if (drainTimer !== null) {
      clearTimeout(drainTimer)
      drainTimer = null
    }
  }

  const stopReading = (): void => {
    void reader.cancel().catch(() => undefined)
  }

  const onCallerAbort = (): void => {
    callerAborted = true
    stopReading()
  }

  if (options.signal !== undefined) {
    if (options.signal.aborted) {
      callerAborted = true
    } else {
      options.signal.addEventListener('abort', onCallerAbort, { once: true })
    }
  }

  const armNoProgress = (): void => {
    if (noProgressTimer !== null) {
      clearTimeout(noProgressTimer)
    }
    noProgressTimer = setTimeout(() => {
      stalled = true
      stopReading()
    }, limits.noByteProgressMs)
  }

  const handleEvent = (event: TEvent): void => {
    if (terminal !== null) {
      // 终帧之后再出现任何业务事件（包括第二个终帧）都是自相矛盾。
      throw new ApiError({
        reason: 'local',
        code: ApiCode.streamProtocolViolation,
        message: 'event after terminal frame',
      })
    }
    options.validate?.(event)
    if (options.isTerminal(event)) {
      terminal = event
    }
    options.onEvent(event)
  }

  try {
    totalTimer = setTimeout(() => {
      totalExpired = true
      stopReading()
    }, limits.totalMs)
    armNoProgress()

    while (true) {
      const { done, value } = await reader.read()

      if (stalled || totalExpired || callerAborted) {
        break
      }
      if (done) {
        break
      }
      if (value !== undefined && value.byteLength > 0) {
        // 终帧之后不再刷新「无字节进展」——那段时间由收尾窗口负责。
        if (terminal === null) {
          armNoProgress()
        }
        const frames = decoder.push(value)
        for (const frame of frames) {
          const parsed = options.parseFrame(frame, knownRunId)
          if (parsed.runId !== null) {
            knownRunId = parsed.runId
          }
          if (parsed.event !== null) {
            handleEvent(parsed.event)
          }
        }
      }
      if (terminal !== null && drainTimer === null) {
        // 终帧已到，但**不能立刻停**：还要看完这一批之后的字节，
        // 才能发现「终帧后又来事件」和「尾部半帧」。窗口本身是有界的。
        drainTimer = setTimeout(() => {
          drainTimer = null
          stopReading()
        }, limits.postTerminalDrainMs)
      }
    }
  } catch (error) {
    clearTimers()
    stopReading()
    try {
      reader.releaseLock()
    } catch {
      // 释放锁失败不覆盖主故障。
    }
    if (error instanceof ApiError) {
      throw error
    }
    if (stalled) {
      throw timedOutError(ApiCode.streamStalled, 'no byte progress')
    }
    if (totalExpired) {
      throw timedOutError(ApiCode.streamTotalTimeout, 'total read time exceeded')
    }
    if (callerAborted || options.signal?.aborted === true) {
      throw new ApiError({
        reason: 'aborted',
        code: ApiCode.requestAborted,
        message: 'stream aborted',
      })
    }
    throw new ApiError({
      reason: 'network',
      code: ApiCode.networkError,
      message: 'stream read failed',
    })
  } finally {
    clearTimers()
    try {
      reader.releaseLock()
    } catch {
      // 同上：资源回收不完美不能覆盖主结论。
    }
  }

  if (stalled) {
    throw timedOutError(ApiCode.streamStalled, 'no byte progress')
  }
  if (totalExpired) {
    throw timedOutError(ApiCode.streamTotalTimeout, 'total read time exceeded')
  }
  if (callerAborted || options.signal?.aborted === true) {
    throw new ApiError({
      reason: 'aborted',
      code: ApiCode.requestAborted,
      message: 'stream aborted',
    })
  }
  if (decoder.pendingBytes() > 0) {
    // 尾部还有半截帧：哪怕已经收到过终帧，这次也没有读完。
    throw new ApiError({
      reason: 'local',
      code: ApiCode.streamIncomplete,
      message: 'eof with a partial frame',
    })
  }
  if (terminal === null) {
    // EOF 却没有终帧：这次没有读完。
    throw new ApiError({
      reason: 'local',
      code: ApiCode.streamIncomplete,
      message: 'eof without a terminal frame',
    })
  }
  return terminal
}
