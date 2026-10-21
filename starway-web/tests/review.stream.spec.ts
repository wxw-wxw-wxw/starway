import { describe, expect, it, vi } from 'vitest'

import { parseSseFrame } from '@/stream/sseDecode'
import { parseReviewFrame, readReviewStream, ReviewStreamAccumulator } from '@/review/reviewStream'
import type { ReviewStreamEvent } from '@/review/reviewStream'

import { REQUEST_ID, RUN_ID } from './helpers/reviewFixtures'

const encoder = new TextEncoder()
const IDENTITY = { requestId: REQUEST_ID, runId: null as string | null }

function frame(name: string, data: Record<string, unknown>): string {
  return `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`
}

function parse(name: string, data: Record<string, unknown>, started = false) {
  return parseReviewFrame(parseSseFrame(encoder.encode(frame(name, data))), IDENTITY, started)
}

function streamOf(chunks: Uint8Array[]): ReadableStream<Uint8Array> {
  let index = 0
  return new ReadableStream<Uint8Array>({
    pull(controller) {
      if (index < chunks.length) {
        controller.enqueue(chunks[index])
        index += 1
        return
      }
      controller.close()
    },
  })
}

function splitBytes(text: string, cuts: number[]): Uint8Array[] {
  const bytes = encoder.encode(text)
  const chunks: Uint8Array[] = []
  let start = 0
  for (const cut of cuts) {
    chunks.push(bytes.subarray(start, cut))
    start = cut
  }
  chunks.push(bytes.subarray(start))
  return chunks
}

async function readAll(
  body: ReadableStream<Uint8Array>,
  options: {
    signal?: AbortSignal
    limits?: {
      noByteProgressMs: number
      totalMs: number
      maxFrameBytes: number
      postTerminalDrainMs: number
    }
  } = {},
) {
  const events: ReviewStreamEvent[] = []
  const terminal = await readReviewStream(
    body,
    { requestId: REQUEST_ID, runId: null },
    (event) => events.push(event),
    options,
  )
  return { terminal, events }
}

describe('复习流：帧解析与身份', () => {
  it('心跳注释不产生事件，合法序列按顺序解析', () => {
    expect(
      parseReviewFrame(parseSseFrame(encoder.encode(': heartbeat\n\n')), IDENTITY).event,
    ).toBeNull()
    expect(parse('started', { run_id: RUN_ID, request_id: REQUEST_ID }).event?.kind).toBe('started')
    expect(
      parse('progress', { run_id: RUN_ID, request_id: REQUEST_ID, stage: 'planning' }).event,
    ).toMatchObject({ kind: 'progress', stage: 'planning' })
    expect(
      parse('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: '题目' }).event,
    ).toMatchObject({ kind: 'delta', content: '题目' })
    expect(
      parse('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        content: '公开反馈',
        item_ordinal: 1,
        item_difficulty: 'medium',
        result: 'passed',
        session_status: 'awaiting_answer',
        next_action: 'stream_next_question',
        next_request_id: 'review_generate_next',
      }).event,
    ).toMatchObject({
      kind: 'completed',
      nextAction: 'stream_next_question',
      nextRequestId: 'review_generate_next',
    })
    expect(
      parse('error', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        code: 'review_timeout',
        message: 'x',
        retryable: true,
      }).event,
    ).toMatchObject({ kind: 'error', code: 'review_timeout', retryable: true })
  })

  it('身份错配一律失败关闭：request_id 不符、run_id 等于 request_id、未知事件、未知阶段', () => {
    expect(() => parse('delta', { run_id: RUN_ID, request_id: 'another', content: 'x' })).toThrow(
      /request_id/,
    )
    expect(() =>
      parse('delta', { run_id: REQUEST_ID, request_id: REQUEST_ID, content: 'x' }),
    ).toThrow(/equals request_id/)
    expect(() => parse('notice', { run_id: RUN_ID, request_id: REQUEST_ID })).toThrow(
      /unknown review stream event/,
    )
    expect(() =>
      parse('progress', { run_id: RUN_ID, request_id: REQUEST_ID, stage: 'thinking' }),
    ).toThrow(/stage/)
  })

  it('重复 started、终帧后事件、未知动作都是协议异常', () => {
    expect(() => parse('started', { run_id: RUN_ID, request_id: REQUEST_ID }, true)).toThrow(
      /duplicate started/,
    )
    expect(() =>
      parse('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        next_action: 'stream_next_question',
      }),
    ).toThrow(/next_request_id/)
    expect(() =>
      parse('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        next_request_id: 'req',
        next_action: 'answer',
      }),
    ).toThrow(/next_request_id/)
  })
})

describe('复习流：有界读取', () => {
  it('UTF-8 跨块 + 多帧 + 心跳：完整读完且终帧是 completed', async () => {
    const text =
      ': heartbeat\n' +
      frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
      frame('progress', { run_id: RUN_ID, request_id: REQUEST_ID, stage: 'generating_answer' }) +
      frame('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: '中文题面😀' }) +
      frame('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: '与反馈' }) +
      frame('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        content: '中文题面😀与反馈',
        session_status: 'awaiting_answer',
        next_action: 'answer',
      })
    const bytes = encoder.encode(text)
    // 在每一个字节位置切一次：覆盖所有可能的跨块位置。
    const cuts = Array.from({ length: bytes.length - 1 }, (_, index) => index + 1)
    const { terminal, events } = await readAll(streamOf(splitBytes(text, cuts)))
    expect(terminal?.kind).toBe('completed')
    expect(events.map((event) => event.kind)).toEqual([
      'started',
      'progress',
      'delta',
      'delta',
      'completed',
    ])

    const accumulator = new ReviewStreamAccumulator(REQUEST_ID)
    for (const event of events) {
      accumulator.apply(event)
    }
    // delta 只累积一次，completed 不会把完整文本再拼一遍。
    expect(accumulator.draft).toBe('中文题面😀与反馈')
    expect(accumulator.publicText).toBe('中文题面😀与反馈')
  })

  it('EOF 没有终帧 → stream_incomplete，不能冒充完成', async () => {
    await expect(
      readAll(
        streamOf([
          encoder.encode(
            frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
              frame('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: '半截' }),
          ),
        ]),
      ),
    ).rejects.toMatchObject({ code: 'stream_incomplete' })
  })

  it('EOF 时还有半帧 → stream_incomplete', async () => {
    await expect(
      readAll(
        streamOf([
          encoder.encode(
            frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
              'event: completed\ndata: {"run_id":"x"',
          ),
        ]),
      ),
    ).rejects.toMatchObject({ code: 'stream_incomplete' })
  })

  it('终帧之后再出现业务事件 → stream_protocol_violation', async () => {
    await expect(
      readAll(
        streamOf([
          encoder.encode(
            frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
              frame('completed', {
                run_id: RUN_ID,
                request_id: REQUEST_ID,
                content: '完成',
                next_action: 'answer',
              }) +
              frame('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: '多余' }),
          ),
        ]),
      ),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
  })

  it('没有字节进展 → stream_stalled（有界）', async () => {
    vi.useFakeTimers()
    try {
      // 永不推字节的源：终止必须来自读取层的上限，而不是对端配合。
      const body = new ReadableStream<Uint8Array>({
        start() {
          // 刻意不 enqueue、不 close。
        },
      })
      const pending = readAll(body, {
        limits: {
          noByteProgressMs: 1_000,
          totalMs: 60_000,
          maxFrameBytes: 1024,
          postTerminalDrainMs: 10,
        },
      })
      const assertion = expect(pending).rejects.toMatchObject({ code: 'stream_stalled' })
      await vi.advanceTimersByTimeAsync(1_000)
      await assertion
    } finally {
      vi.useRealTimers()
    }
  })

  it('调用方取消 → aborted，不冒充未读完或运行失败', async () => {
    const abort = new AbortController()
    const body = new ReadableStream<Uint8Array>({
      start() {
        // 同上：源不主动结束，取消必须由调用方信号驱动。
      },
    })
    const pending = readAll(body, { signal: abort.signal })
    abort.abort()
    await expect(pending).rejects.toMatchObject({ reason: 'aborted' })
  })
})
