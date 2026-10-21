import { describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/errors'
import { isPublishableMainResult, parseStreamFrame } from '@/stream/events'
import type { RunStreamEvent } from '@/stream/events'
import { RunStreamAccumulator, readRunStream } from '@/stream/runStream'
import { SseByteDecoder } from '@/stream/sseDecode'

const REQUEST_ID = '11111111-1111-4111-8111-111111111111'
const RUN_ID = '22222222-2222-4222-8222-222222222222'
const IDENTITY = { requestId: REQUEST_ID, runId: RUN_ID }

const encoder = new TextEncoder()

function frame(name: string, data: unknown): string {
  return `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`
}

/** 把一段文本按给定的字节切分点切开，模拟任意跨块位置。 */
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

function collect(): { events: RunStreamEvent[]; onEvent: (e: RunStreamEvent) => void } {
  const events: RunStreamEvent[] = []
  return { events, onEvent: (e) => events.push(e) }
}

describe('SSE 字节级解码', () => {
  it('中文与 emoji 在任意字节位置被切开都能正确解码', () => {
    const text = frame('delta', {
      run_id: RUN_ID,
      request_id: REQUEST_ID,
      content: '答案😀已经生成',
    })
    const total = encoder.encode(text).length
    // 逐个字节切：保证每一种可能的跨块位置都试过。
    for (let cut = 1; cut < total; cut += 1) {
      const decoder = new SseByteDecoder()
      const chunks = splitBytes(text, [cut])
      const frames = chunks.flatMap((chunk) => decoder.push(chunk))
      expect(frames).toHaveLength(1)
      expect(JSON.parse(frames[0]?.data ?? '{}')).toMatchObject({ content: '答案😀已经生成' })
    }
  })

  it('跨块保留帧边界：一块里有多个帧，一帧跨多块', () => {
    const payload =
      frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
      frame('progress', { run_id: RUN_ID, request_id: REQUEST_ID, stage: 'checking' }) +
      frame('completed', { run_id: RUN_ID, request_id: REQUEST_ID, main_result: {} })
    const decoder = new SseByteDecoder()
    const frames = splitBytes(payload, [7, 40, 41, 120]).flatMap((chunk) => decoder.push(chunk))
    expect(frames.map((f) => f.event)).toEqual(['started', 'progress', 'completed'])
    expect(decoder.pendingBytes()).toBe(0)
  })

  it('支持 CRLF 分帧', () => {
    const crlf = `event: started\r\ndata: ${JSON.stringify({ run_id: RUN_ID, request_id: REQUEST_ID })}\r\n\r\n`
    const decoder = new SseByteDecoder()
    const frames = decoder.push(encoder.encode(crlf))
    expect(frames).toHaveLength(1)
    expect(frames[0]?.event).toBe('started')
    expect(JSON.parse(frames[0]?.data ?? '{}')).toMatchObject({ run_id: RUN_ID })
  })

  it('多个 data 行按换行合并', () => {
    const raw = 'event: delta\ndata: {"a":1,\ndata: "b":2}\n\n'
    const decoder = new SseByteDecoder()
    const frames = decoder.push(encoder.encode(raw))
    expect(frames[0]?.data).toBe('{"a":1,\n"b":2}')
  })

  it('心跳是注释帧，不算消息', () => {
    const decoder = new SseByteDecoder()
    const frames = decoder.push(encoder.encode(': heartbeat\n\n'))
    expect(frames).toHaveLength(1)
    expect(frames[0]?.isCommentOnly).toBe(true)
    expect(frames[0]?.event).toBeNull()
  })

  it('未完成帧超过字节上限时受控停止', () => {
    const decoder = new SseByteDecoder(64)
    expect(() =>
      decoder.push(encoder.encode(`event: delta\ndata: ${'x'.repeat(200)}`)),
    ).toThrowError(expect.objectContaining({ code: 'stream_frame_too_large' }))
  })

  it('尾部半帧会被记为未消费字节', () => {
    const decoder = new SseByteDecoder()
    decoder.push(encoder.encode(frame('started', { run_id: RUN_ID, request_id: REQUEST_ID })))
    decoder.push(encoder.encode('event: delta\ndata: {"con'))
    expect(decoder.pendingBytes()).toBeGreaterThan(0)
  })
})

describe('事件归属与协议校验', () => {
  function parseOne(text: string): RunStreamEvent | null {
    const decoder = new SseByteDecoder()
    const frames = decoder.push(encoder.encode(text))
    const parsed = parseStreamFrame(frames[0]!, IDENTITY)
    return parsed.event
  }

  it('接受合法的一帧', () => {
    const event = parseOne(
      frame('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: 'hi' }),
    )
    expect(event).toMatchObject({ kind: 'delta', content: 'hi' })
  })

  it('拒绝未知业务事件', () => {
    expect(() =>
      parseOne(frame('mystery', { run_id: RUN_ID, request_id: REQUEST_ID })),
    ).toThrowError(expect.objectContaining({ code: 'stream_protocol_violation' }))
  })

  it('拒绝 request_id 不符的帧', () => {
    expect(() =>
      parseOne(frame('delta', { run_id: RUN_ID, request_id: 'other-id', content: 'x' })),
    ).toThrowError(expect.objectContaining({ code: 'stream_protocol_violation' }))
  })

  it('拒绝 run_id 不符的帧', () => {
    expect(() =>
      parseOne(frame('delta', { run_id: 'other-run', request_id: REQUEST_ID, content: 'x' })),
    ).toThrowError(expect.objectContaining({ code: 'stream_protocol_violation' }))
  })

  it('拒绝坏 JSON 与缺 event 的 data 帧', () => {
    expect(() => parseOne('event: delta\ndata: {not json}\n\n')).toThrowError(
      expect.objectContaining({ code: 'stream_protocol_violation' }),
    )
    expect(() => parseOne(`data: {"request_id":"${REQUEST_ID}"}\n\n`)).toThrowError(
      expect.objectContaining({ code: 'stream_protocol_violation' }),
    )
  })

  it('progress 不是答案，也不会带 body 进正式区', () => {
    const event = parseOne(
      frame('progress', { run_id: RUN_ID, request_id: REQUEST_ID, stage: 'generating_candidate' }),
    )
    expect(event?.kind).toBe('progress')
  })
})

describe('有界读取与终帧', () => {
  it('正常读到终帧后停止，并返回该终帧', async () => {
    const payload =
      frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
      frame('progress', { run_id: RUN_ID, request_id: REQUEST_ID, stage: 'checking' }) +
      frame('notice', {
        request_id: REQUEST_ID,
        code: 'trajectory_incomplete',
        message: '轨迹不完整',
      }) +
      frame('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        main_result: {
          result_kind: 'answer',
          execution_path: 'agent',
          check_strength: 'semantic',
          termination_reason: 'answer_released',
          body: '正式答案',
          upgraded_from_simple: false,
        },
      })
    const { events, onEvent } = collect()
    const terminal = await readRunStream(
      streamOf(splitBytes(payload, [10, 33, 90])),
      IDENTITY,
      onEvent,
    )

    expect(terminal?.kind).toBe('completed')
    expect(events.map((e) => e.kind)).toEqual(['started', 'progress', 'notice', 'completed'])
  })

  it('EOF 没有终帧时判为未读完，不冒充完成', async () => {
    const payload = frame('started', { run_id: RUN_ID, request_id: REQUEST_ID })
    const { onEvent } = collect()
    await expect(
      readRunStream(streamOf(splitBytes(payload, [])), IDENTITY, onEvent),
    ).rejects.toMatchObject({ code: 'stream_incomplete' })
  })

  it('EOF 时尾部还有半帧也判为未读完', async () => {
    const payload =
      frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) + 'event: delta\ndata: {"con'
    const { onEvent } = collect()
    await expect(
      readRunStream(streamOf(splitBytes(payload, [])), IDENTITY, onEvent),
    ).rejects.toMatchObject({ code: 'stream_incomplete' })
  })

  it('终帧之后还有业务事件：协议异常', async () => {
    const payload =
      frame('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        main_result: {
          result_kind: 'answer',
          execution_path: 'agent',
          check_strength: 'semantic',
          termination_reason: 'answer_released',
          body: '答案',
          upgraded_from_simple: false,
        },
      }) + frame('delta', { run_id: RUN_ID, request_id: REQUEST_ID, content: '迟到正文' })
    const { onEvent } = collect()
    await expect(
      readRunStream(streamOf(splitBytes(payload, [])), IDENTITY, onEvent),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
  })

  it('重复终帧：协议异常，不静默忽略第二个', async () => {
    const one = frame('error', {
      run_id: RUN_ID,
      request_id: REQUEST_ID,
      code: 'internal_error',
      message: 'x',
      retryable: true,
    })
    const { onEvent } = collect()
    await expect(
      readRunStream(streamOf(splitBytes(one + one, [])), IDENTITY, onEvent),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
  })

  it('步骤序号重复或逆序：协议异常；跳号允许', async () => {
    const step = (sequence: number): string =>
      frame('step', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        step: {
          sequence,
          role: 'solver',
          stage: 'calculating',
          status: 'started',
          evidence_refs: [],
        },
      })
    const completed = frame('completed', {
      run_id: RUN_ID,
      request_id: REQUEST_ID,
      main_result: {
        result_kind: 'answer',
        execution_path: 'agent',
        check_strength: 'semantic',
        termination_reason: 'answer_released',
        body: '答案',
        upgraded_from_simple: false,
      },
    })

    const jump = collect()
    await expect(
      readRunStream(
        streamOf(splitBytes(step(1) + step(5) + completed, [])),
        IDENTITY,
        jump.onEvent,
      ),
    ).resolves.toMatchObject({ kind: 'completed' })
    expect(jump.events.filter((e) => e.kind === 'step')).toHaveLength(2)

    const repeat = collect()
    await expect(
      readRunStream(
        streamOf(splitBytes(step(2) + step(2) + completed, [])),
        IDENTITY,
        repeat.onEvent,
      ),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })

    const backward = collect()
    await expect(
      readRunStream(
        streamOf(splitBytes(step(3) + step(1) + completed, [])),
        IDENTITY,
        backward.onEvent,
      ),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
  })

  it('读取失败归类为网络错误，不冒充完成', async () => {
    const broken = new ReadableStream<Uint8Array>({
      pull() {
        throw new Error('socket hang up')
      },
    })
    const { onEvent } = collect()
    await expect(readRunStream(broken, IDENTITY, onEvent)).rejects.toMatchObject({
      code: 'network_error',
    })
  })

  it('无字节进展会被判为卡住并停止', async () => {
    vi.useFakeTimers()
    const silent = new ReadableStream<Uint8Array>({
      start() {
        // 永不 enqueue、永不 close：模拟连接挂着不动。
      },
    })
    const { onEvent } = collect()
    const pending = readRunStream(silent, IDENTITY, onEvent, {
      limits: {
        noByteProgressMs: 1_000,
        totalMs: 60_000,
        maxFrameBytes: 1024,
        postTerminalDrainMs: 500,
      },
    })
    const assertion = expect(pending).rejects.toMatchObject({ code: 'stream_stalled' })
    await vi.advanceTimersByTimeAsync(1_000)
    await assertion
    vi.useRealTimers()
  })

  it('总时长超限会被判为超时并停止', async () => {
    vi.useFakeTimers()
    const silent = new ReadableStream<Uint8Array>({
      start() {},
    })
    const { onEvent } = collect()
    const pending = readRunStream(silent, IDENTITY, onEvent, {
      limits: {
        noByteProgressMs: 600_000,
        totalMs: 2_000,
        maxFrameBytes: 1024,
        postTerminalDrainMs: 500,
      },
    })
    const assertion = expect(pending).rejects.toMatchObject({ code: 'stream_total_timeout' })
    await vi.advanceTimersByTimeAsync(2_000)
    await assertion
    vi.useRealTimers()
  })

  it('心跳只更新存活，不进入事件序列', async () => {
    const payload =
      ': heartbeat\n\n' +
      frame('started', { run_id: RUN_ID, request_id: REQUEST_ID }) +
      ': heartbeat\n\n' +
      frame('error', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        code: 'internal_error',
        message: 'x',
        retryable: true,
      })
    const { events, onEvent } = collect()
    await readRunStream(streamOf(splitBytes(payload, [3])), IDENTITY, onEvent)
    expect(events.map((e) => e.kind)).toEqual(['started', 'error'])
  })
})

describe('事件归约', () => {
  it('delta 只进草稿，绝不成为正式答案', () => {
    const accumulator = new RunStreamAccumulator(REQUEST_ID)
    accumulator.apply({ kind: 'started', runId: RUN_ID, requestId: REQUEST_ID })
    accumulator.apply({ kind: 'delta', runId: RUN_ID, requestId: REQUEST_ID, content: '第一段' })
    accumulator.apply({ kind: 'delta', runId: RUN_ID, requestId: REQUEST_ID, content: '第二段' })

    expect(accumulator.draft).toBe('第一段第二段')
    // 还没有终帧，就没有任何正式结果。
    expect(accumulator.completed).toBeNull()
    expect(accumulator.terminal).toBeNull()
  })

  it('步骤与提示分开累积，不参与正文', () => {
    const accumulator = new RunStreamAccumulator(REQUEST_ID)
    accumulator.apply({
      kind: 'step',
      runId: RUN_ID,
      requestId: REQUEST_ID,
      step: {
        sequence: 1,
        role: 'solver',
        stage: 'calculating',
        action: null,
        status: 'started',
        durationMs: null,
        code: null,
        evidenceRefs: [],
      },
    })
    accumulator.apply({
      kind: 'notice',
      runId: RUN_ID,
      requestId: REQUEST_ID,
      code: 'trajectory_incomplete',
      message: '轨迹不完整',
    })

    expect(accumulator.steps).toHaveLength(1)
    expect(accumulator.notices).toHaveLength(1)
    expect(accumulator.draft).toBe('')
  })
})

describe('终帧的正式发布校验', () => {
  function mainResult(overrides: Record<string, unknown>): Record<string, unknown> {
    return {
      result_kind: 'answer',
      execution_path: 'agent',
      check_strength: 'semantic',
      termination_reason: 'answer_released',
      body: '答案正文',
      upgraded_from_simple: false,
      ...overrides,
    }
  }

  it('未知核查强度不得被当成 semantic，也不得进入正式答案区', () => {
    const decoder = new SseByteDecoder()
    const raw = frame('completed', {
      run_id: RUN_ID,
      request_id: REQUEST_ID,
      main_result: mainResult({ check_strength: 'unknown' }),
    })
    const frames = decoder.push(encoder.encode(raw))
    const event = parseStreamFrame(frames[0]!, IDENTITY).event
    expect(event?.kind).toBe('completed')
    if (event?.kind !== 'completed' || event.mainResult === null) {
      throw new Error('这一帧应当解析成带主结果的 completed')
    }
    // 结构合法所以解析放行，但强度**不会**被默认成任何一个值……
    expect(event.mainResult.checkStrength).toBeNull()
    // ……发布守卫因此拒绝把它当正式答案。
    expect(isPublishableMainResult(event.mainResult)).toBe(false)
  })

  it('回答强度与路径不匹配的组合不得发布', () => {
    const agentWithStructure = mainResult({
      execution_path: 'agent',
      check_strength: 'structure',
    })
    const simpleWithSemantic = mainResult({
      execution_path: 'simple_workflow',
      check_strength: 'semantic',
    })
    for (const raw of [agentWithStructure, simpleWithSemantic]) {
      const decoder = new SseByteDecoder()
      const frames = decoder.push(
        encoder.encode(
          frame('completed', { run_id: RUN_ID, request_id: REQUEST_ID, main_result: raw }),
        ),
      )
      const event = parseStreamFrame(frames[0]!, IDENTITY).event
      if (event?.kind !== 'completed' || event.mainResult === null) {
        throw new Error('应当解析成带主结果的 completed')
      }
      expect(isPublishableMainResult(event.mainResult)).toBe(false)
    }
  })

  it('拒绝「既有正式答案、又说图片还没满足」的自相矛盾终帧', () => {
    const decoder = new SseByteDecoder()
    const raw = frame('completed', {
      run_id: RUN_ID,
      request_id: REQUEST_ID,
      main_result: mainResult({}),
      vision_status: 'needs_reupload',
    })
    const frames = decoder.push(encoder.encode(raw))
    expect(() => parseStreamFrame(frames[0]!, IDENTITY)).toThrowError(
      expect.objectContaining({ code: 'stream_protocol_violation' }),
    )
  })

  it('没有主结果也没有视觉事实的 completed 是**合法**的 legacy 收口帧', () => {
    // 更正：早先把这一形状判成非法是**错误预期**。legacy 主线的正常收口帧
    // 本来就只有 run_id/request_id；「该不该有主结果」要由运行持久化的选择事实判断，
    // 那是工作台的事，解析层不越权。
    const decoder = new SseByteDecoder()
    const raw = frame('completed', { run_id: RUN_ID, request_id: REQUEST_ID })
    const frames = decoder.push(encoder.encode(raw))
    const event = parseStreamFrame(frames[0]!, IDENTITY).event
    expect(event?.kind).toBe('completed')
    if (event?.kind !== 'completed') {
      throw new Error('unexpected')
    }
    expect(event.legacy).toBe(true)
    expect(event.mainResult).toBeNull()
    expect(event.vision).toBeNull()
  })

  it('结果类别与终止原因不匹配时不得发布（budget_exhausted 不是 answer_released）', () => {
    const decoded = (payload: Record<string, unknown>) => {
      const decoder = new SseByteDecoder()
      const raw = frame('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        main_result: payload,
      })
      const event = parseStreamFrame(decoder.push(encoder.encode(raw))[0]!, IDENTITY).event
      if (event?.kind !== 'completed' || event.mainResult === null) {
        throw new Error('应当解析成带主结果的 completed')
      }
      return event.mainResult
    }

    // 负向：预算耗尽的答案不算正式发布。
    expect(
      isPublishableMainResult(decoded(mainResult({ termination_reason: 'budget_exhausted' }))),
    ).toBe(false)
    expect(isPublishableMainResult(decoded(mainResult({ termination_reason: 'cancelled' })))).toBe(
      false,
    )
    expect(isPublishableMainResult(decoded(mainResult({ termination_reason: 'run_closed' })))).toBe(
      false,
    )
    // 正向对照：同样形状换成 answer_released 就能发布。
    expect(isPublishableMainResult(decoded(mainResult({})))).toBe(true)
  })

  it('合法组合照常通过（正负对照）', () => {
    const decoder = new SseByteDecoder()
    const raw =
      frame('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        main_result: mainResult({ execution_path: 'simple_workflow', check_strength: 'structure' }),
      }) +
      frame('completed', {
        run_id: RUN_ID,
        request_id: REQUEST_ID,
        main_result: mainResult({
          result_kind: 'clarification',
          check_strength: undefined,
          termination_reason: 'clarification_released',
        }),
      })
    const frames = decoder.push(encoder.encode(raw))
    const first = parseStreamFrame(frames[0]!, IDENTITY).event
    const second = parseStreamFrame(frames[1]!, IDENTITY).event
    expect(first?.kind).toBe('completed')
    expect(second?.kind).toBe('completed')
    if (first?.kind !== 'completed' || first.mainResult === null) throw new Error('unexpected')
    if (second?.kind !== 'completed' || second.mainResult === null) throw new Error('unexpected')
    expect(isPublishableMainResult(first.mainResult)).toBe(true)
    expect(isPublishableMainResult(second.mainResult)).toBe(true)
  })
})

describe('ApiError 形状', () => {
  it('本地流错误都带可判定的 code', () => {
    const error = new ApiError({ reason: 'local', code: 'stream_stalled', message: 'x' })
    expect(error.code).toBe('stream_stalled')
    expect(error.reason).toBe('local')
  })
})
