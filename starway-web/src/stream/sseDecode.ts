import { ApiCode, ApiError } from '@/api/errors'

/**
 * 事件流的**字节级**增量解码器。
 *
 * 刻意在字节上找帧边界，而不是先整段 decode 再 `split('\n\n')`：
 *
 * - 跨块被切断的 UTF-8 序列（中文、emoji）不会在半途被解码。帧边界必然是
 *   ASCII 的换行，不可能落在多字节序列内部，所以「先切出完整帧、再整帧解码」
 *   天然避免了半个字符的问题；
 * - 未完成帧的**字节**上限可以在真正吃进内存之前判定。
 */

const LF = 0x0a
const CR = 0x0d

/**
 * 单个未完成帧的字节上限。
 *
 * 1 MiB 足以容纳合法的 512 KiB 主结果载荷加上帧头、JSON 转义等开销；
 * 超出即受控停止（由调用方去核对权威状态），不继续把字节吃进内存。
 */
export const DEFAULT_MAX_FRAME_BYTES = 1024 * 1024

export interface SseFrame {
  /** `event:` 字段的值；没有该字段时为 null（按规范是 message）。 */
  event: string | null
  /** 多行 `data:` 用换行连接；没有 data 字段时为空串。 */
  data: string
  /** 这一帧是否出现过 data 字段。 */
  hasData: boolean
  /** 只含注释（心跳）的帧：既没有事件名也没有数据。 */
  isCommentOnly: boolean
}

function concatBytes(left: Uint8Array, right: Uint8Array): Uint8Array {
  if (left.length === 0) {
    return right.slice()
  }
  if (right.length === 0) {
    return left
  }
  const merged = new Uint8Array(left.length + right.length)
  merged.set(left, 0)
  merged.set(right, left.length)
  return merged
}

function decodeFrameBytes(bytes: Uint8Array): string {
  try {
    // 整帧解码 + fatal：帧内若真有非法 UTF-8，宁可判为协议异常，
    // 也不要把它悄悄变成 U+FFFD 混进正文。
    return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    throw new ApiError({
      reason: 'local',
      code: ApiCode.streamProtocolViolation,
      message: 'sse frame is not valid utf-8',
    })
  }
}

/** 按 SSE 规范解析一个完整帧的字段（不含结尾空行）。 */
export function parseSseFrame(bytes: Uint8Array): SseFrame {
  const text = decodeFrameBytes(bytes)
  let event: string | null = null
  const dataParts: string[] = []
  let hasData = false
  let hasComment = false

  for (const rawLine of text.split('\n')) {
    const line = rawLine.endsWith('\r') ? rawLine.slice(0, -1) : rawLine
    if (line === '') {
      continue
    }
    if (line.startsWith(':')) {
      // 注释行（心跳就是这一类），只说明连接还活着，不是消息。
      hasComment = true
      continue
    }
    const separator = line.indexOf(':')
    let field: string
    let value: string
    if (separator < 0) {
      field = line
      value = ''
    } else {
      field = line.slice(0, separator)
      value = line.slice(separator + 1)
      if (value.startsWith(' ')) {
        value = value.slice(1)
      }
    }
    if (field === 'event') {
      event = value
    } else if (field === 'data') {
      hasData = true
      dataParts.push(value)
    }
    // id / retry 等常见字段本批不用，按规范忽略。
  }

  return {
    event,
    data: dataParts.join('\n'),
    hasData,
    isCommentOnly: hasComment && !hasData && event === null,
  }
}

export class SseByteDecoder {
  private pending: Uint8Array = new Uint8Array(0)

  constructor(private readonly maxFrameBytes: number = DEFAULT_MAX_FRAME_BYTES) {}

  /**
   * 吃进一块字节，返回其中已经完整的帧。
   *
   * 上限按**每一帧**判：完整帧在被解码/物化**之前**就检查长度，
   * 否则一整块送进来的超大帧会先被消费掉，检查形同虚设。
   * 多条各自合法的小帧一次抵达不会因为总长被误拒。
   * 未完成的尾帧留在缓冲里等下一块，同样受上限约束。
   */
  push(chunk: Uint8Array): SseFrame[] {
    this.pending = concatBytes(this.pending, chunk)
    const frames: SseFrame[] = []

    let consumed = 0
    let lineStart = 0
    let cursor = 0

    while (cursor < this.pending.length) {
      if (this.pending[cursor] !== LF) {
        cursor += 1
        continue
      }
      const lineEnd = cursor > lineStart && this.pending[cursor - 1] === CR ? cursor - 1 : cursor
      if (lineEnd === lineStart) {
        // 空行 = 帧结束。帧内容不含这行空行。
        const frameLength = lineStart - consumed
        if (frameLength > this.maxFrameBytes) {
          throw new ApiError({
            reason: 'local',
            code: ApiCode.streamFrameTooLarge,
            message: 'sse frame exceeds byte limit',
          })
        }
        frames.push(parseSseFrame(this.pending.subarray(consumed, lineStart)))
        consumed = cursor + 1
        lineStart = consumed
        cursor = consumed
        continue
      }
      lineStart = cursor + 1
      cursor = lineStart
    }

    if (consumed > 0) {
      this.pending = this.pending.slice(consumed)
    }

    if (this.pending.length > this.maxFrameBytes) {
      throw new ApiError({
        reason: 'local',
        code: ApiCode.streamFrameTooLarge,
        message: 'sse frame exceeds byte limit',
      })
    }

    return frames
  }

  /** 流结束时还剩多少字节没构成完整帧（>0 表示尾部有半帧）。 */
  pendingBytes(): number {
    return this.pending.length
  }
}
