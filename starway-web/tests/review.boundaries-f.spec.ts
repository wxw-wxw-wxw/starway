import { describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'

import { parseReviewSession } from '@/api/review/parse'
import { REVIEW_PATHS as P } from '@/api/review/reviewApi'
import { createPlanStore } from '@/review/planStore'
import { createReviewSessionStore } from '@/review/sessionStore'
import { readReviewStream } from '@/review/reviewStream'
import { readRunStream } from '@/stream/runStream'

import { mountApp } from './helpers/appHarness'
import { courseHarness } from './helpers/courseFixtures'
import {
  createDeferred,
  createFetchStub,
  errorResponse,
  jsonResponse,
  sseResponse,
} from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import {
  answeredSession,
  awaitingSelfAssessmentSession,
  completedSession,
  evaluatedSession,
  ITEM_1,
  pendingSession,
  PLAN_ID,
  PLAN_ID_B,
  reviewItem,
  reviewPlan,
  reviewSession,
  REQUEST_ID,
  retryableFailedSession,
  RUN_ID,
  SESSION_ID,
  sessionSummaryPage,
  sideThread,
  sseEvent,
} from './helpers/reviewFixtures'

/**
 * 批次 F 审查（2026-10-17）五组缺口的正式回归。
 * 每组都带同族**合法对照**：修复不能只让旧结果不污染数据，正常路径仍要可操作。
 */

function button(wrapper: VueWrapper, label: string) {
  const found = wrapper.findAll('button').find((entry) => entry.text().trim() === label)
  if (!found) {
    throw new Error(`missing actual component button: ${label}`)
  }
  return found
}

async function harness(path: string, routes: Record<string, StubHandler>) {
  setCsrfCookie()
  const ordered = Object.fromEntries(
    Object.entries(routes).sort((left, right) => right[0].length - left[0].length),
  )
  const stub = createFetchStub(
    dispatch({
      ...ordered,
      [PATHS.refresh]: tokenResponse('synthetic-restored'),
      [PATHS.me]: profileResponse(STUDENT_PROFILE),
    }),
  )
  const app = await mountApp(path)
  await app.settle()
  return { ...app, stub }
}

describe('F1 共享 SSE：已知运行身份不被第一帧覆盖', () => {
  it('主线：已知 run_id 错配时零事件交付并拒绝', async () => {
    const request = 'synthetic-main-request'
    const seen: string[] = []
    const response = sseResponse([
      sseEvent('started', { request_id: request, run_id: 'wrong-main-run' }),
      sseEvent('completed', { request_id: request, run_id: 'wrong-main-run' }),
    ])
    await expect(
      readRunStream(response.body!, { requestId: request, runId: 'expected-main-run' }, (event) => {
        seen.push(event.kind)
      }),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
    expect(seen).toEqual([])
  })

  it('主线：已知 run_id 正确的合法对照仍完成', async () => {
    const request = 'synthetic-main-request'
    const seen: string[] = []
    const response = sseResponse([
      sseEvent('started', { request_id: request, run_id: 'expected-main-run' }),
      sseEvent('completed', { request_id: request, run_id: 'expected-main-run' }),
    ])
    const terminal = await readRunStream(
      response.body!,
      { requestId: request, runId: 'expected-main-run' },
      (event) => seen.push(event.kind),
    )
    expect(terminal?.kind).toBe('completed')
    expect(seen).toEqual(['started', 'completed'])
  })

  it('主线：未知身份由第一帧绑定，同流后续换 run_id 在回调前拒绝', async () => {
    const request = 'synthetic-main-request'
    const seen: string[] = []
    const response = sseResponse([
      sseEvent('started', { request_id: request, run_id: 'run-a' }),
      sseEvent('progress', { request_id: request, run_id: 'run-b', stage: 'planning' }),
    ])
    await expect(
      readRunStream(response.body!, { requestId: request, runId: null }, (event) => {
        seen.push(event.kind)
      }),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
    expect(seen).toEqual(['started'])
  })

  it('复习流同样：已知 run_id 错配零事件，正确对照完成', async () => {
    const bad = sseResponse([
      sseEvent('started', { request_id: REQUEST_ID, run_id: 'wrong-review-run' }),
      sseEvent('completed', {
        request_id: REQUEST_ID,
        run_id: 'wrong-review-run',
        content: 'x',
        next_action: 'answer',
      }),
    ])
    const seen: string[] = []
    await expect(
      readReviewStream(bad.body!, { requestId: REQUEST_ID, runId: RUN_ID }, (event) =>
        seen.push(event.kind),
      ),
    ).rejects.toMatchObject({ code: 'stream_protocol_violation' })
    expect(seen).toEqual([])

    const good = sseResponse([
      sseEvent('started', { request_id: REQUEST_ID, run_id: RUN_ID }),
      sseEvent('completed', {
        request_id: REQUEST_ID,
        run_id: RUN_ID,
        content: 'x',
        next_action: 'answer',
      }),
    ])
    const terminal = await readReviewStream(
      good.body!,
      { requestId: REQUEST_ID, runId: RUN_ID },
      () => undefined,
    )
    expect(terminal?.kind).toBe('completed')
  })
})

describe('F2 操作票据与未决意图寿命', () => {
  it('旧身份的 pause finally 不能解锁新身份的 pause；新动作结束后正常释放', async () => {
    const oldGate = createDeferred<StubResponse>()
    const newGate = createDeferred<StubResponse>()
    let posts = 0
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [P.planAction(PLAN_ID, 'pause')]: () => (++posts === 1 ? oldGate.promise : newGate.promise),
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    const old = store.pause()
    await flushPromises()
    await session.login('stu_alice', 'a-valid-looking-password')
    await store.load()
    const current = store.pause()
    await flushPromises()
    expect(posts).toBe(2)

    oldGate.resolve(errorResponse(503, 'internal_error'))
    await old
    expect(store.state.action).toBe('pause')

    newGate.resolve(jsonResponse(reviewPlan({ status: 'paused', version: 4 })))
    await current
    expect(store.state.action).toBe('')
    expect(store.state.plan?.status).toBe('paused')
    store.dispose()
  })

  it('旧身份的作答 finally 不能解锁新身份的作答；新动作结束后正常释放', async () => {
    const oldGate = createDeferred<StubResponse>()
    const newGate = createDeferred<StubResponse>()
    let posts = 0
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () => jsonResponse(reviewSession()),
      [P.answer(ITEM_1)]: () => (++posts === 1 ? oldGate.promise : newGate.promise),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = 'old'
    const old = store.submitAnswer()
    await flushPromises()
    await session.login('stu_alice', 'a-valid-looking-password')
    await store.load()
    store.state.draftAnswer = 'new'
    const current = store.submitAnswer()
    await flushPromises()
    expect(posts).toBe(2)

    oldGate.resolve(errorResponse(503, 'internal_error'))
    await old
    expect(store.state.action).toBe('answer')

    newGate.resolve(errorResponse(400, 'invalid_review_answer'))
    await current
    expect(store.state.action).toBe('')
    store.dispose()
  })

  it('旧身份的追问 finally 不能清掉新身份的 sideBusy；新动作结束后正常释放', async () => {
    const oldGate = createDeferred<StubResponse>()
    const newGate = createDeferred<StubResponse>()
    let posts = 0
    const { session } = await courseHarness('student', {
      [P.itemSideThreads(SESSION_ID, ITEM_1)]: () =>
        ++posts === 1 ? oldGate.promise : newGate.promise,
      [P.session(SESSION_ID)]: () => jsonResponse(completedSession()),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    const old = store.openSideThread(ITEM_1)
    await flushPromises()
    await session.login('stu_alice', 'a-valid-looking-password')
    await store.load()
    const current = store.openSideThread(ITEM_1)
    await flushPromises()
    expect(posts).toBe(2)

    oldGate.resolve(errorResponse(503, 'internal_error'))
    await old
    expect(store.state.sideBusy).toBe(true)

    newGate.resolve(jsonResponse(sideThread(), 201))
    await current
    expect(store.state.sideBusy).toBe(false)
    expect(store.state.sideThread?.id).toBe(sideThread()['id'])
    store.dispose()
  })

  it('计划 A→B→A：未知开始保留冻结编号且阻止新号；显式放弃后才可新发', async () => {
    let starts = 0
    const app = await harness(`/app/reviews/plans/${PLAN_ID}`, {
      [P.planSessions(PLAN_ID)]: (call) => {
        if (call.method === 'POST') {
          starts += 1
          return errorResponse(503, 'internal_error')
        }
        return jsonResponse(sessionSummaryPage([]))
      },
      [P.planSessions(PLAN_ID_B)]: () => jsonResponse(sessionSummaryPage([])),
      [P.plan(PLAN_ID_B)]: () => jsonResponse(reviewPlan({ id: PLAN_ID_B })),
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    try {
      await button(app.wrapper, '开始复习').trigger('click')
      await app.settle()
      expect(starts).toBe(1)
      expect(app.wrapper.text()).toContain('冻结的请求编号')

      await app.router.push(`/app/reviews/plans/${PLAN_ID_B}`)
      await app.settle()
      await app.router.push(`/app/reviews/plans/${PLAN_ID}`)
      await app.settle()

      const start = button(app.wrapper, '开始复习')
      if (start.attributes('disabled') === undefined) {
        await start.trigger('click')
        await app.settle()
      }
      expect(starts).toBe(1)
      expect(app.wrapper.text()).toContain('冻结的请求编号')

      // 合法对照：用户显式放弃后，新动作重新可用并发出新编号。
      await button(app.wrapper, '放弃这条未确认记录').trigger('click')
      await app.settle()
      await button(app.wrapper, '开始复习').trigger('click')
      await app.settle()
      expect(starts).toBe(2)
    } finally {
      app.wrapper.unmount()
    }
  })
})

describe('F3 回执版本不得绕过已接纳的最高版本', () => {
  it('迟到的合法计划回执不覆盖更高版本；正常更高回执仍被接纳', async () => {
    const gate = createDeferred<StubResponse>()
    const secondGate = createDeferred<StubResponse>()
    let gets = 0
    let posts = 0
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [P.planAction(PLAN_ID, 'pause')]: () => (++posts === 1 ? gate.promise : secondGate.promise),
      [P.plan(PLAN_ID)]: () =>
        jsonResponse(reviewPlan({ version: ++gets === 1 ? 3 : 5, status: 'active' })),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    const write = store.pause()
    await flushPromises()
    await store.refresh()
    expect(store.state.plan?.version).toBe(5)

    gate.resolve(jsonResponse(reviewPlan({ version: 4, status: 'paused' })))
    await write
    expect(store.state.plan?.version).toBe(5)
    expect(store.state.plan?.status).toBe('active')
    expect(store.state.actionNotice).toContain('不倒退')

    // 合法对照：版本确实更高的回执被接纳。
    const accepted = store.pause()
    await flushPromises()
    secondGate.resolve(jsonResponse(reviewPlan({ version: 6, status: 'paused' })))
    await accepted
    expect(store.state.plan?.version).toBe(6)
    expect(store.state.plan?.status).toBe('paused')
    store.dispose()
  })

  it('迟到的作答回执不启动旧评价流；正常作答仍启动一次', async () => {
    const gate = createDeferred<StubResponse>()
    let gets = 0
    let requestId = ''
    let streamPosts = 0
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () =>
        jsonResponse(
          ++gets === 1 ? reviewSession({ version: 4 }) : evaluatedSession({ version: 6 }),
        ),
      [P.answer(ITEM_1)]: (call) => {
        requestId = (call.body as { request_id: string }).request_id
        return gate.promise
      },
      ['/api/v1/agent-runs/']: () => {
        streamPosts += 1
        return errorResponse(409, 'agent_run_not_streamable')
      },
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '我的合成答案'
    const answer = store.submitAnswer()
    await flushPromises()
    await store.refresh()
    expect(store.state.session?.version).toBe(6)

    gate.resolve(
      jsonResponse(
        answeredSession({
          version: 5,
          active_run: {
            id: 'synthetic-evaluation-run',
            request_id: requestId,
            mode: 'review_evaluate',
            status: 'pending',
            created_at: '2026-10-17T09:00:00Z',
            updated_at: '2026-10-17T09:00:00Z',
          },
          next_request_id: requestId,
        }),
        202,
      ),
    )
    await answer
    expect(streamPosts).toBe(0)
    expect(store.state.session?.version).toBe(6)
    store.dispose()
  })

  it('合法的正常作答（无并发更高版本）仍接收一次评价流', async () => {
    let requestId = ''
    let streams = 0
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () => jsonResponse(reviewSession({ version: 4 })),
      [P.answer(ITEM_1)]: (call) => {
        requestId = (call.body as { request_id: string }).request_id
        return jsonResponse(
          answeredSession({
            version: 5,
            active_run: {
              id: 'run-eval',
              request_id: requestId,
              mode: 'review_evaluate',
              status: 'running',
              created_at: '2026-10-17T09:00:00Z',
              updated_at: '2026-10-17T09:00:00Z',
            },
            next_request_id: requestId,
          }),
          202,
        )
      },
      ['/api/v1/agent-runs/']: () => {
        streams += 1
        return sseResponse([
          sseEvent('started', { request_id: requestId, run_id: 'run-eval' }),
          sseEvent('error', {
            request_id: requestId,
            run_id: 'run-eval',
            code: 'review_timeout',
            retryable: true,
            session_status: 'retryable_failed',
          }),
        ])
      },
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '我的合成答案'
    await store.submitAnswer()
    expect(streams).toBe(1)
    store.dispose()
  })

  it('迟到的自评回执不倒退显示', async () => {
    let reads = 0
    const assessGate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () =>
        jsonResponse(
          ++reads === 1
            ? awaitingSelfAssessmentSession({ version: 7 })
            : awaitingSelfAssessmentSession({ version: 9 }),
        ),
      [P.selfAssessment(SESSION_ID)]: () => assessGate.promise,
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    const pending = store.assess('mastered')
    await flushPromises()
    await store.refresh()
    expect(store.state.session?.version).toBe(9)
    assessGate.resolve(jsonResponse(completedSession({ version: 8 })))
    await pending
    expect(store.state.session?.version).toBe(9)
    expect(store.state.actionNotice).toContain('不倒退')
    store.dispose()
  })
})

describe('F4 未知结果的判据与恢复入口', () => {
  it('无关版本上升 + 原有推迟时间不变，不确认本次 snooze；真正变化才结算', async () => {
    const until = '2026-10-18T09:00:00Z'
    let snoozedUntil = until
    let version = 3
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [P.planAction(PLAN_ID, 'snooze')]: () => errorResponse(503, 'internal_error'),
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan({ version, snoozed_until: snoozedUntil })),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.snooze()
    expect(store.state.unresolved?.kind).toBe('snooze')
    expect(store.state.actionNotice).not.toContain('确认这次计划操作生效')

    // 合法对照：版本前进且推迟时间真的变了 → 结算。
    version = 5
    snoozedUntil = '2026-10-19T09:00:00Z'
    await store.reconcile()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.actionNotice).toContain('确认这次计划操作生效')
    store.dispose()
  })

  it('未知重试可以同号重放父/子编号；不生成新的子编号', async () => {
    let reads = 0
    let retries = 0
    let child = ''
    const failedItem = reviewItem({ status: 'retryable_failed', question: undefined })
    const failed = () =>
      retryableFailedSession({ version: 2, current_item: failedItem, items: [failedItem] })
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () => jsonResponse(++reads === 1 ? pendingSession() : failed()),
      [P.stream(REQUEST_ID)]: () =>
        sseResponse([
          sseEvent('started', { request_id: REQUEST_ID, run_id: RUN_ID }),
          sseEvent('error', {
            request_id: REQUEST_ID,
            run_id: RUN_ID,
            code: 'review_model_unavailable',
            retryable: true,
            session_status: 'retryable_failed',
          }),
        ]),
      [P.retry(REQUEST_ID)]: (call) => {
        retries += 1
        const submitted = (call.body as { request_id: string }).request_id
        if (retries === 1) {
          child = submitted
          return errorResponse(503, 'internal_error')
        }
        return jsonResponse(
          reviewSession({
            version: 3,
            active_run: {
              id: 'run-retry',
              request_id: submitted,
              mode: 'review_generate',
              status: 'pending',
              created_at: '2026-10-17T09:00:00Z',
              updated_at: '2026-10-17T09:00:00Z',
            },
            next_action: 'stream',
            next_request_id: submitted,
          }),
          202,
        )
      },
      ['/api/v1/agent-runs/']: (call) =>
        call.url.endsWith('/stream')
          ? sseResponse([
              sseEvent('started', { request_id: child, run_id: 'run-retry' }),
              sseEvent('completed', {
                request_id: child,
                run_id: 'run-retry',
                content: '重试后的题面',
                session_status: 'awaiting_answer',
                next_action: 'answer',
              }),
            ])
          : errorResponse(404, 'unplanned'),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.continueStream()
    expect(store.state.unresolved).toBeNull()
    await store.retryFailedRun()
    expect(store.state.unresolved?.kind).toBe('retry')
    const frozenChild = child
    await store.replayRetry()
    expect(retries).toBe(2)
    expect(store.state.unresolved).toBeNull()
    expect(child).toBe(frozenChild)
    store.dispose()
  })

  it('未知重试的恢复区在真实页面上可达（同号重放按钮）', async () => {
    let reads = 0
    const failedItem = reviewItem({ status: 'retryable_failed', question: undefined })
    const failed = () =>
      retryableFailedSession({ version: 2, current_item: failedItem, items: [failedItem] })
    const app = await harness(`/app/reviews/sessions/${SESSION_ID}`, {
      [P.session(SESSION_ID)]: () => jsonResponse(++reads === 1 ? pendingSession() : failed()),
      [P.stream(REQUEST_ID)]: () =>
        sseResponse([
          sseEvent('started', { request_id: REQUEST_ID, run_id: RUN_ID }),
          sseEvent('error', {
            request_id: REQUEST_ID,
            run_id: RUN_ID,
            code: 'review_model_unavailable',
            retryable: true,
            session_status: 'retryable_failed',
          }),
        ]),
      [P.retry(REQUEST_ID)]: () => errorResponse(503, 'internal_error'),
    })
    try {
      await button(app.wrapper, '继续接收结果').trigger('click')
      await app.settle()
      await flushPromises()
      await button(app.wrapper, '重试失败运行').trigger('click')
      await app.settle()
      const replay = app.wrapper
        .findAll('button')
        .find((entry) => /同号.*(重试|重放)|(重试|重放).*子运行/.test(entry.text()))
      expect(replay, 'frozen retry needs a same-id replay entry').toBeDefined()
    } finally {
      app.wrapper.unmount()
    }
  })
})

describe('F5 current_item 与 items 只能有一份权威题目', () => {
  it('同 id 不同题面/题号被拒绝', () => {
    const real = reviewItem({ question: 'AUTHORITY', ordinal: 1 })
    expect(() =>
      parseReviewSession(
        reviewSession({
          items: [real],
          current_item: reviewItem({ question: 'OTHER_QUESTION', ordinal: 2 }),
        }),
      ),
    ).toThrow(/current_item\.contradiction/)
  })

  it('合法对照：同一公开事实的两份副本被规范化为 items 里的唯一对象', () => {
    const item = reviewItem({ question: 'AUTHORITY', ordinal: 1 })
    const parsed = parseReviewSession(
      reviewSession({
        items: [item],
        current_item: reviewItem({ question: 'AUTHORITY', ordinal: 1 }),
      }),
    )
    expect(parsed.currentItem).toBe(parsed.items[0])
    expect(parsed.currentItem?.question).toBe('AUTHORITY')
    expect(parsed.currentItem?.ordinal).toBe(1)
  })
})
