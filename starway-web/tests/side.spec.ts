import { describe, expect, it } from 'vitest'

import { createSideApi } from '@/api/side/sideApi'
import { ApiCode } from '@/api/errors'
import { createSideStore } from '@/side/store'
import { courseHarness } from './helpers/courseFixtures'
import {
  errorResponse,
  jsonResponse,
  sseResponse,
  controlledSse,
  createDeferred,
} from './helpers/fetchStub'
import type { FetchStub, RecordedCall, StubHandler, StubResponse } from './helpers/fetchStub'
import {
  CONVERSATION_ID_D,
  SIDE_INTERACTION_ID,
  SIDE_REQUEST_ID,
  SIDE_THREAD_ID,
  SIDE_THREAD_ID_B,
  createdSideInteraction,
  pinDriftFrame,
  sideCompletedFrame,
  sideFrame,
  sideInteraction,
  sideInteractionPage,
  sideRunObject,
  sideErrorFrame,
  sideRunQuery,
  sideThread,
  sideCompletedFrameWithMainResult,
} from './helpers/sideFixtures'
import { deltaFrame } from './helpers/aiFixtures'

const THREADS = `/api/v1/conversations/${CONVERSATION_ID_D}/side-threads`
const THREAD = `/api/v1/side-threads/${SIDE_THREAD_ID}`
const INTERACTIONS = `${THREAD}/interactions`
const INTERACTION = `/api/v1/side-interactions/${SIDE_INTERACTION_ID}`
const RUNS = '/api/v1/agent-runs/'

/**
 * 真实服务端会把**创建时那个编号**原样带回（run.request_id 就是这次请求）。
 * 夹具必须镜像这一点：以前固定返回 SIDE_REQUEST_ID，会让严格守卫缺席却全绿。
 */
function echoPosted(call: RecordedCall): string {
  return (call.body as { request_id: string }).request_id
}

/** 旁路运行端点：流按给定帧返回，查询按 URL 上的编号返回权威运行摘要。 */
function runHandler(
  status: 'completed' | 'running' | 'failed',
  frames: (requestId: string) => string[],
) {
  return (call: RecordedCall) =>
    call.url.endsWith('/stream')
      ? sseResponse(frames(call.url.split('/').at(-2) as string))
      : jsonResponse(sideRunQuery({ status, request_id: call.url.split('/').at(-1) as string }))
}

/**
 * 权威轮次响应：`latest_run` 必须就是**这次请求**的运行（镜像真实关联）。
 * 编号从最近一次 POST 出去的事实里取，而不是写死。
 */
function authoritativeInteraction(
  stub: FetchStub,
  interactionOverrides: Record<string, unknown>,
  runOverrides: Record<string, unknown> = {},
) {
  const post = [...stub.calls]
    .reverse()
    .find((call) => call.method === 'POST' && call.url === INTERACTIONS)
  const requestId = post === undefined ? SIDE_REQUEST_ID : echoPosted(post)
  return jsonResponse(
    sideInteraction(
      interactionOverrides,
      sideRunObject({ status: 'completed', request_id: requestId, ...runOverrides }),
    ),
  )
}

/** 创建回执：编号回显本次请求，线程/轮次保持自洽。 */
function createdEcho(call: RecordedCall, interaction: Record<string, unknown> = {}) {
  return jsonResponse(
    createdSideInteraction({}, interaction, { request_id: echoPosted(call) }),
    202,
  )
}

async function harness(
  routes: Record<string, StubHandler>,
  options: { onPinDrift?: (m: string) => void } = {},
) {
  const { session, stub } = await courseHarness('student', routes)
  const store = createSideStore(session, options)
  return { session, stub, store }
}

describe('旁路：真实 DTO 形状', () => {
  it('创建线程：201 新建、200 已有，都返回线程本身', async () => {
    const { session } = await courseHarness('student', {
      [THREADS]: () => jsonResponse(sideThread(), 201),
    })
    const api = createSideApi(session)
    const created = await api.createOrGetThread(CONVERSATION_ID_D, 'msg-anchor-1')
    expect(created.created).toBe(true)
    expect(created.thread.anchorMessageId).toBe('msg-anchor-1')
    expect(created.thread.version).toBe(1)
  })

  it('202 的三段联合响应：thread + interaction（含 latest_run）+ run', async () => {
    const { session, stub } = await courseHarness('student', {
      [INTERACTIONS]: () => jsonResponse(createdSideInteraction(), 202),
    })
    const api = createSideApi(session)
    const created = await api.createInteraction(SIDE_THREAD_ID, {
      requestId: SIDE_REQUEST_ID,
      content: '合成旁路问题',
    })
    expect(created.interaction.answerContent).toBe('')
    expect(created.interaction.latestRun?.run.status).toBe('running')
    expect(created.run.mode).toBe('side')
    expect(created.run.sideInteractionId).toBe(SIDE_INTERACTION_ID)
    // 提交体：只带 request_id/content（可选 mode 省略）
    expect(stub.calls.at(-1)?.body).toEqual({
      request_id: SIDE_REQUEST_ID,
      content: '合成旁路问题',
    })
  })

  it('轮次历遍：`latest_run` 缺席是合法的', async () => {
    const { session } = await courseHarness('student', {
      [INTERACTIONS]: () => jsonResponse(sideInteractionPage([sideInteraction()])),
    })
    const api = createSideApi(session)
    const page = await api.listInteractions(SIDE_THREAD_ID, { limit: 20, offset: 0 })
    expect(page.items[0]?.latestRun).toBeNull()
    expect(page.total).toBe(1)
  })

  it('通用运行查询：旁路的两条消息是零值对象，不能按主线双消息硬读', async () => {
    const { session } = await courseHarness('student', {
      [`${RUNS}${SIDE_REQUEST_ID}`]: () => jsonResponse(sideRunQuery()),
    })
    const api = createSideApi(session)
    const query = await api.getRun(SIDE_REQUEST_ID)
    expect(query.run.mode).toBe('side')
    expect(query.hasUserMessage).toBe(false)
    expect(query.hasAssistantMessage).toBe(false)
    expect(query.run.run.requestId).toBe(SIDE_REQUEST_ID)
  })

  it('坏载荷（answer_content 类型不对）算报文损坏，不当未知', async () => {
    const { session } = await courseHarness('student', {
      [INTERACTION]: () => jsonResponse(sideInteraction({ answer_content: 42 })),
    })
    const api = createSideApi(session)
    await expect(api.getInteraction(SIDE_INTERACTION_ID)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('删除线程是 200 且返回被删线程（不是 204）', async () => {
    const { session, stub } = await courseHarness('student', {
      [THREAD]: () =>
        jsonResponse(sideThread({ version: 2, deleted_at: '2026-10-16T10:00:00Z' }), 200),
    })
    const api = createSideApi(session)
    const deleted = await api.deleteThread(SIDE_THREAD_ID, 1)
    expect(deleted.deletedAt).not.toBeNull()
    expect(stub.calls.at(-1)?.body).toEqual({ expected_version: 1 })
  })

  it('重试走 side-retries：URL 是父 request_id，正文只有新编号（不重传问题）', async () => {
    const { session, stub } = await courseHarness('student', {
      [`${RUNS}${SIDE_REQUEST_ID}/side-retries`]: () =>
        jsonResponse(
          sideInteraction({}, sideRunObject({ request_id: 'x'.repeat(36), retry_of_run_id: 'r' })),
          202,
        ),
    })
    const api = createSideApi(session)
    await api.retrySideRun(SIDE_REQUEST_ID, { requestId: 'y'.repeat(36) })
    const call = stub.calls.at(-1)
    expect(call?.url).toContain(`${SIDE_REQUEST_ID}/side-retries`)
    expect(call?.body).toEqual({ request_id: 'y'.repeat(36) })
    expect(JSON.stringify(call?.body)).not.toContain('合成旁路问题')
  })
})

describe('旁路：发布纪律（终帧候选 vs 正式答案）', () => {
  it('正常 side delta + completed：正式答案来自权威 answer_content，草稿不进正式区', async () => {
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'GET' ? jsonResponse(sideInteractionPage([])) : createdEcho(call),
      [RUNS]: runHandler('completed', (id) => [
        sideFrame('started', {}, id),
        sideFrame('delta', { content: '草稿片段' }, id),
        sideCompletedFrame(id),
      ]),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        authoritativeInteraction(stub, { answer_content: '权威答案' }),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(store.state.draft).toBe('')
    expect(store.publishedAnswer).toBe('权威答案')
    expect(store.state.interactions[0]?.answerContent).toBe('权威答案')
  })

  it('终帧里混入 main_result：按协议矛盾拒绝，绝不接纳为正式答案', async () => {
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'GET' ? jsonResponse(sideInteractionPage([])) : createdEcho(call),
      [RUNS]: runHandler('running', (id) => [
        sideFrame('delta', { content: '旁路草稿' }, id),
        // 旁路 completed 不该带主结果：带了就是矛盾
        sideCompletedFrameWithMainResult(id),
      ]),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        authoritativeInteraction(stub, {}, { status: 'running' }),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(store.publishedAnswer).toBeNull()
    expect(store.state.phase).toBe('unknown')
    expect(store.state.unresolved).toBe(true)
  })

  it('错误终帧：不发布，且给出可重试事实', async () => {
    const { store } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'GET' ? jsonResponse(sideInteractionPage([])) : createdEcho(call),
      [RUNS]: runHandler('failed', (id) => [
        sideFrame('delta', { content: '半截' }, id),
        sideErrorFrame('internal_error', true, id),
      ]),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(store.publishedAnswer).toBeNull()
    expect(store.state.canRetry).toBe(true)
    expect(store.state.draft).toBe('半截')
  })

  it('缺终帧（空 EOF）：不发布，转为按原编号核对', async () => {
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'GET' ? jsonResponse(sideInteractionPage([])) : createdEcho(call),
      [RUNS]: runHandler('running', (id) => [sideFrame('delta', { content: '草稿' }, id)]),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        authoritativeInteraction(stub, {}, { status: 'running' }),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(store.publishedAnswer).toBeNull()
    expect(store.state.unresolved).toBe(true)
  })

  it('已持久化完成可核对恢复：answer_content 到达即正式答案', async () => {
    const { store } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: () => jsonResponse(sideInteractionPage([])),
      [`${RUNS}${SIDE_REQUEST_ID}`]: () => jsonResponse(sideRunQuery({ status: 'completed' })),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        jsonResponse(
          sideInteraction(
            { answer_content: '核对回来的答案' },
            sideRunObject({ status: 'completed' }),
          ),
        ),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    // 直接把活跃运行设成这次请求，模拟“上次断流后重新查询”
    store.state.activeRequestId = SIDE_REQUEST_ID
    await store.reconcile()
    expect(store.publishedAnswer).toBe('核对回来的答案')
  })
})

describe('旁路：写意图与归属', () => {
  it('双击只发一次写请求（在途时第二次直接返回）', async () => {
    const gate = createDeferred<StubResponse>()
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [`${RUNS}`]: (call) =>
        call.url.endsWith('/stream')
          ? sseResponse([sideCompletedFrame(call.url.split('/').at(-2) as string)])
          : jsonResponse(sideRunQuery({ status: 'completed' })),
      [INTERACTION]: () =>
        jsonResponse(
          sideInteraction({ answer_content: '答案' }, sideRunObject({ status: 'completed' })),
        ),
      [INTERACTIONS]: (call) =>
        call.method === 'POST' ? gate.promise : jsonResponse(sideInteractionPage([])),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    const first = store.send('合成旁路问题')
    const second = store.send('合成旁路问题')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url === INTERACTIONS),
    ).toHaveLength(1)
    gate.resolve(jsonResponse(createdSideInteraction(), 202))
    await Promise.all([first, second])
  })

  it('结果未知且拿不到 interaction.id 时，仍能按原 request_id 核对并采纳权威答案', async () => {
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'POST'
          ? errorResponse(503, 'internal_error')
          : jsonResponse(sideInteractionPage([])),
      [RUNS]: (call) =>
        jsonResponse(
          sideRunQuery({ status: 'completed', request_id: call.url.split('/').at(-1) as string }),
        ),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        authoritativeInteraction(stub, { answer_content: '未知之后核对到的答案' }),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    // 结果未知时会自动按**冻结的原编号**核对；查到权威完成就当场采纳（不再停在未知）。
    const posted = stub.calls.filter((call) => call.method === 'POST' && call.url === INTERACTIONS)
    expect(posted).toHaveLength(1)
    // 核对用的是**同一个** request_id
    const queried = stub.calls.filter((call) => call.url.startsWith(RUNS) && call.method === 'GET')
    expect(queried[0]?.url).toBe(
      `${RUNS}${posted[0]?.body && (posted[0]?.body as { request_id: string }).request_id}`,
    )
    expect(store.publishedAnswer).toBe('未知之后核对到的答案')
  })

  it('核对回来的轮次不属于这条线程：拒绝采纳', async () => {
    const { store } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: () => jsonResponse(sideInteractionPage([])),
      [`${RUNS}${SIDE_REQUEST_ID}`]: () => jsonResponse(sideRunQuery({ status: 'completed' })),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        jsonResponse(
          sideInteraction(
            { answer_content: '别的线程的答案', side_thread_id: SIDE_THREAD_ID_B },
            sideRunObject({ status: 'completed' }),
          ),
        ),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    store.state.activeRequestId = SIDE_REQUEST_ID
    await store.reconcile()
    expect(store.publishedAnswer).toBeNull()
    expect(store.state.error).toContain('不属于这条旁路线程')
  })

  it('明确校验拒绝（内容非法）释放意图，可以改完再发', async () => {
    let posted = 0
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) => {
        if (call.method !== 'POST') {
          return jsonResponse(sideInteractionPage([]))
        }
        posted += 1
        return posted === 1 ? errorResponse(400, 'invalid_side_question') : createdEcho(call)
      },
      [RUNS]: runHandler('completed', (id) => [sideCompletedFrame(id)]),
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        authoritativeInteraction(stub, { answer_content: '答案' }),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(store.state.unresolved).toBe(false)
    await store.send('改好的问题')
    expect(posted).toBe(2)
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url === INTERACTIONS),
    ).toHaveLength(2)
  })

  it('主动重试用新编号且不改问题；只对失败/取消的终态可用', async () => {
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'GET'
          ? jsonResponse(sideInteractionPage([]))
          : createdEcho(call, { id: SIDE_INTERACTION_ID }),
      [RUNS]: runHandler('failed', (id) => [sideErrorFrame('internal_error', true, id)]),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(store.state.canRetry).toBe(true)

    const retryGate = createDeferred<StubResponse>()
    const retryStore = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) =>
        call.method === 'GET'
          ? jsonResponse(sideInteractionPage([]))
          : createdEcho(call, { id: SIDE_INTERACTION_ID }),
      [RUNS]: (call) =>
        call.url.endsWith('/side-retries')
          ? retryGate.promise
          : sseResponse([
              sideErrorFrame('internal_error', true, call.url.split('/').at(-2) as string),
            ]),
    })
    await retryStore.store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await retryStore.store.send('合成旁路问题')
    void retryStore.store.retry()
    const retryCall = retryStore.stub.calls.find((call) => call.url.endsWith('/side-retries'))
    expect(retryCall).toBeDefined()
    const body = retryCall?.body as Record<string, unknown>
    expect(body['request_id']).not.toBe(SIDE_REQUEST_ID)
    expect('content' in body).toBe(false)
    retryGate.resolve(
      jsonResponse(sideInteraction({}, sideRunObject({ request_id: 'z'.repeat(36) })), 202),
    )
    await Promise.resolve()
    expect(stub.calls.some((call) => call.url.endsWith('/side-retries'))).toBe(false)
  })
})

describe('旁路：取消、切换与迟到', () => {
  it('停止接收只释放前端，并去核对权威状态', async () => {
    const controlled = controlledSse()
    const opened = createDeferred<void>()
    let request = ''
    const { store, stub } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: (call) => {
        request = (call.body as { request_id: string }).request_id
        return jsonResponse(
          createdSideInteraction({}, { id: SIDE_INTERACTION_ID }, { request_id: request }),
          202,
        )
      },
      [RUNS]: (call) => {
        if (call.url.endsWith('/stream')) {
          opened.resolve()
          return controlled.response
        }
        return jsonResponse(sideRunQuery({ status: 'running', request_id: request }))
      },
      [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
        jsonResponse(sideInteraction({}, sideRunObject({ status: 'running' }))),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    const sending = store.send('合成旁路问题')
    await opened.promise
    controlled.push(deltaFrame('半截草稿', request))
    await Promise.resolve()
    await store.stopReceiving()
    controlled.close()
    await sending
    expect(store.state.notice).toContain('不代表服务端已经取消')
    expect(store.publishedAnswer).toBeNull()
    expect(
      stub.calls.some(
        (call) => call.method === 'GET' && call.url === `/api/v1/agent-runs/${request}`,
      ),
    ).toBe(true)
  })

  it('关闭面板不等于删除：线程与历史仍在，且可以重新打开', async () => {
    const { store } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: () =>
        jsonResponse(sideInteractionPage([sideInteraction({ answer_content: '旧答案' })])),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    expect(store.state.interactions).toHaveLength(1)
    store.close()
    expect(store.state.open).toBe(false)
    expect(store.state.thread?.id).toBe(SIDE_THREAD_ID)
    expect(store.state.interactions).toHaveLength(1)
  })

  it('切到另一条线程：旧线程的历史与答案不残留', async () => {
    const { store } = await harness({
      [THREADS]: () => jsonResponse(sideThread(), 201),
      [INTERACTIONS]: () =>
        jsonResponse(sideInteractionPage([sideInteraction({ answer_content: 'A 的答案' })])),
      [`/api/v1/side-threads/${SIDE_THREAD_ID_B}/interactions`]: () =>
        jsonResponse(sideInteractionPage([])),
    })
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    expect(store.state.interactions[0]?.answerContent).toBe('A 的答案')
    await store.reopenThread({
      id: SIDE_THREAD_ID_B,
      conversationId: CONVERSATION_ID_D,
      anchorMessageId: 'msg-anchor-2',
      nextTurnNumber: 1,
      summaryContent: null,
      summaryThroughTurnNumber: 0,
      version: 1,
      createdAt: '2026-10-16T09:00:00Z',
      updatedAt: '2026-10-16T09:00:00Z',
      closedAt: null,
      deletedAt: null,
    })
    expect(store.state.thread?.id).toBe(SIDE_THREAD_ID_B)
    // 新线程的历史是自己的：旧线程的答案不会残留
    expect(store.state.interactions).toHaveLength(0)
  })

  it('pin_drift 只转成提醒，不改任何 Pin 事实', async () => {
    const drifts: string[] = []
    const { store, stub } = await harness(
      {
        [THREADS]: () => jsonResponse(sideThread(), 201),
        [INTERACTIONS]: (call) =>
          call.method === 'GET' ? jsonResponse(sideInteractionPage([])) : createdEcho(call),
        [RUNS]: runHandler('completed', (id) => [
          pinDriftFrame(undefined, id),
          sideFrame('delta', { content: '答案' }, id),
          sideCompletedFrame(id),
        ]),
        [`/api/v1/side-interactions/${SIDE_INTERACTION_ID}`]: () =>
          authoritativeInteraction(stub, { answer_content: '答案' }),
      },
      { onPinDrift: (message) => drifts.push(message) },
    )
    await store.openThreadFor(CONVERSATION_ID_D, 'msg-anchor-1')
    await store.send('合成旁路问题')
    expect(drifts).toHaveLength(1)
    expect(drifts[0]).toContain('偏离')
    expect(store.state.notices.some((notice) => notice.code === 'pin_drift')).toBe(true)
  })
})
