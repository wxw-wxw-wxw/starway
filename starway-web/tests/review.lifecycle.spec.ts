import { describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'

import { REVIEW_PATHS as P } from '@/api/review/reviewApi'
import { createPlanStore } from '@/review/planStore'
import { createReviewSessionStore } from '@/review/sessionStore'

import { mountApp } from './helpers/appHarness'
import { courseHarness } from './helpers/courseFixtures'
import {
  createDeferred,
  createFetchStub,
  errorResponse,
  jsonResponse,
  sseResponse,
} from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import {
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
  sseEvent,
} from './helpers/reviewFixtures'

/**
 * 批次 F 复审（2026-10-17 follow-through）：意图的寿命不是页面实例的寿命。
 *
 * 覆盖：在途请求在回执到达前就登记、离页重挂不重新生成编号、认证作用域所有权
 * 稳定、旧认证回调不复活登记、成功结算不永久锁住资源。
 */

function button(wrapper: VueWrapper, label: string) {
  const found = wrapper.findAll('button').find((entry) => entry.text().trim() === label)
  if (!found) {
    throw new Error(`missing actual component button: ${label}`)
  }
  return found
}

describe('F 生命周期：在途请求跨页面挂载', () => {
  it('真实路由 A→B→A：开始响应被扣住时不得生成第二个编号', async () => {
    const gate = createDeferred<StubResponse>()
    const ids: string[] = []
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [P.planSessions(PLAN_ID_B)]: () => jsonResponse(sessionSummaryPage([])),
        [P.planSessions(PLAN_ID)]: (call) => {
          if (call.method !== 'POST') {
            return jsonResponse(sessionSummaryPage([]))
          }
          ids.push((call.body as { request_id: string }).request_id)
          return ids.length === 1 ? gate.promise : errorResponse(400, 'invalid_request')
        },
        [P.plan(PLAN_ID_B)]: () => jsonResponse(reviewPlan({ id: PLAN_ID_B })),
        [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
        [PATHS.refresh]: () => tokenResponse('synthetic-restored'),
        [PATHS.me]: () => profileResponse(STUDENT_PROFILE),
      }),
    )
    const app = await mountApp(`/app/reviews/plans/${PLAN_ID}`)
    try {
      await button(app.wrapper, '开始复习').trigger('click')
      await app.settle()
      expect(ids).toHaveLength(1)

      await app.router.push(`/app/reviews/plans/${PLAN_ID_B}`)
      await app.settle()
      await app.router.push(`/app/reviews/plans/${PLAN_ID}`)
      await app.settle()

      const start = button(app.wrapper, '开始复习')
      if (start.attributes('disabled') === undefined) {
        await start.trigger('click')
        await app.settle()
      }
      expect(ids).toHaveLength(1)
      expect(app.wrapper.text()).toContain('冻结的请求编号')
    } finally {
      gate.resolve(errorResponse(503, 'internal_error'))
      await app.settle()
      app.wrapper.unmount()
    }
  })

  it('计划 store：离页时开始仍在途，新页面看到冻结编号且不再发新号', async () => {
    const gate = createDeferred<StubResponse>()
    const ids: string[] = []
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: (call) => {
        if (call.method !== 'POST') {
          return jsonResponse(sessionSummaryPage([]))
        }
        ids.push((call.body as { request_id: string }).request_id)
        return ids.length === 1 ? gate.promise : errorResponse(400, 'invalid_request')
      },
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    const old = createPlanStore(session, PLAN_ID)
    await old.load()
    const task = old.start()
    await flushPromises()
    expect(ids).toHaveLength(1)
    old.dispose()

    const current = createPlanStore(session, PLAN_ID)
    try {
      await current.load()
      await current.start()
      expect(ids).toHaveLength(1)
      expect(current.state.unresolved?.kind).toBe('start')
      if (current.state.unresolved?.kind === 'start') {
        expect(current.state.unresolved.requestId).toBe(ids[0])
      }
    } finally {
      gate.resolve(errorResponse(503, 'internal_error'))
      await task
      current.dispose()
    }
  })

  it('作答：离页时答案仍在途，新页面保留同一答案与编号并拒绝改发', async () => {
    const gate = createDeferred<StubResponse>()
    const sent: Record<string, unknown>[] = []
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () => jsonResponse(reviewSession()),
      [P.answer(ITEM_1)]: (call) => {
        sent.push(call.body as Record<string, unknown>)
        return sent.length === 1 ? gate.promise : errorResponse(400, 'invalid_review_answer')
      },
    })
    const old = createReviewSessionStore(session, SESSION_ID)
    await old.load()
    old.state.draftAnswer = 'first frozen answer'
    const task = old.submitAnswer()
    await flushPromises()
    expect(sent).toHaveLength(1)
    old.dispose()

    const current = createReviewSessionStore(session, SESSION_ID)
    try {
      await current.load()
      current.state.draftAnswer = 'different new answer'
      await current.submitAnswer()
      expect(sent).toHaveLength(1)
      expect(current.state.unresolved?.kind).toBe('answer')
      if (current.state.unresolved?.kind === 'answer') {
        expect(current.state.unresolved.requestId).toBe(sent[0]?.['request_id'])
        expect(current.state.unresolved.answer).toBe('first frozen answer')
      }
    } finally {
      gate.resolve(errorResponse(503, 'internal_error'))
      await task
      current.dispose()
    }
  })

  it('关键对照：成功回执正常结算，不留下会锁住资源的登记', async () => {
    const gate = createDeferred<StubResponse>()
    const ids: string[] = []
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: (call) => {
        if (call.method !== 'POST') {
          return jsonResponse(sessionSummaryPage([]))
        }
        ids.push((call.body as { request_id: string }).request_id)
        if (ids.length === 1) {
          return gate.promise
        }
        return jsonResponse(pendingSession({ version: 1 }), 202)
      },
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    const old = createPlanStore(session, PLAN_ID)
    await old.load()
    const task = old.start()
    await flushPromises()
    expect(ids).toHaveLength(1)

    // 页面仍在时收到成功回执：登记按同一操作号结算。
    gate.resolve(jsonResponse(pendingSession({ version: 1 }), 202))
    await task
    old.dispose()

    const fresh = createPlanStore(session, PLAN_ID)
    try {
      await fresh.load()
      expect(fresh.state.unresolved).toBeNull()
      await fresh.start()
      expect(ids.length).toBeGreaterThanOrEqual(2)
    } finally {
      fresh.dispose()
    }
  })

  it('对照：离页后结果未知时，新页面可显式放弃并恢复操作', async () => {
    const gate = createDeferred<StubResponse>()
    const ids: string[] = []
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: (call) => {
        if (call.method !== 'POST') {
          return jsonResponse(sessionSummaryPage([]))
        }
        ids.push((call.body as { request_id: string }).request_id)
        if (ids.length === 1) {
          return gate.promise
        }
        return jsonResponse(pendingSession({ version: 1 }), 202)
      },
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    const old = createPlanStore(session, PLAN_ID)
    await old.load()
    const task = old.start()
    await flushPromises()
    old.dispose()
    gate.resolve(errorResponse(503, 'internal_error'))
    await task

    const current = createPlanStore(session, PLAN_ID)
    try {
      await current.load()
      expect(current.state.unresolved?.kind).toBe('start')
      current.discardUnresolved()
      expect(current.state.unresolved).toBeNull()
      await current.start()
      expect(ids.length).toBe(2)
    } finally {
      current.dispose()
    }
  })
})

describe('F 生命周期：认证所有权与恢复', () => {
  for (const advanceGeneration of [false, true]) {
    it(`恢复的开始在重挂后仍可同号重放（挂载期间认证变化：${advanceGeneration}）`, async () => {
      const ids: string[] = []
      const { session } = await courseHarness('student', {
        [P.planSessions(PLAN_ID)]: (call) => {
          if (call.method !== 'POST') {
            return jsonResponse(sessionSummaryPage([]))
          }
          ids.push((call.body as { request_id: string }).request_id)
          return errorResponse(503, 'internal_error')
        },
        [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      })
      const old = createPlanStore(session, PLAN_ID)
      await old.load()
      if (advanceGeneration) {
        await session.login('stu_alice', 'a-valid-looking-password')
        await old.load()
      }
      await old.start()
      expect(ids).toHaveLength(1)
      expect(old.state.unresolved?.kind).toBe('start')
      old.dispose()

      const current = createPlanStore(session, PLAN_ID)
      try {
        await current.load()
        expect(current.state.unresolved?.kind).toBe('start')
        await current.replayStart()
        expect(ids, 'visible frozen intent must actually permit a same-id replay').toHaveLength(2)
        expect(ids[1]).toBe(ids[0])
      } finally {
        current.dispose()
      }
    })
  }

  it('认证变化后确认的失败父运行，重挂后仍允许重试', async () => {
    let reads = 0
    const failedItem = reviewItem({ status: 'retryable_failed', question: undefined })
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () =>
        jsonResponse(
          ++reads <= 2
            ? pendingSession()
            : retryableFailedSession({ version: 2, current_item: failedItem, items: [failedItem] }),
        ),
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
    })
    const old = createReviewSessionStore(session, SESSION_ID)
    await old.load()
    await session.login('stu_alice', 'a-valid-looking-password')
    await old.load()
    await old.continueStream()
    expect(old.state.failedRun?.requestId).toBe(REQUEST_ID)
    expect(old.canRetry).toBe(true)
    old.dispose()

    const current = createReviewSessionStore(session, SESSION_ID)
    try {
      await current.load()
      expect(current.state.failedRun?.requestId).toBe(REQUEST_ID)
      expect(
        current.canRetry,
        'restored fact must use durable auth ownership, not the previous view local counter',
      ).toBe(true)
    } finally {
      current.dispose()
    }
  })

  it('关键对照：普通可重试失败在重挂后同样可重试', async () => {
    let reads = 0
    const failedItem = reviewItem({ status: 'retryable_failed', question: undefined })
    const { session } = await courseHarness('student', {
      [P.session(SESSION_ID)]: () =>
        jsonResponse(
          ++reads === 1
            ? pendingSession()
            : retryableFailedSession({ version: 2, current_item: failedItem, items: [failedItem] }),
        ),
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
    })
    const old = createReviewSessionStore(session, SESSION_ID)
    await old.load()
    await old.continueStream()
    expect(old.canRetry).toBe(true)
    old.dispose()

    const current = createReviewSessionStore(session, SESSION_ID)
    try {
      await current.load()
      expect(current.canRetry).toBe(true)
    } finally {
      current.dispose()
    }
  })

  it('旧认证的迟到回执不能在新认证作用域里复活登记', async () => {
    const gate = createDeferred<StubResponse>()
    const ids: string[] = []
    const { session } = await courseHarness('student', {
      [P.planSessions(PLAN_ID)]: (call) => {
        if (call.method !== 'POST') {
          return jsonResponse(sessionSummaryPage([]))
        }
        ids.push((call.body as { request_id: string }).request_id)
        return gate.promise
      },
      [P.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    const old = createPlanStore(session, PLAN_ID)
    await old.load()
    const task = old.start()
    await flushPromises()
    expect(ids).toHaveLength(1)

    // 认证代次推进：旧作用域的登记整体清空。
    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    gate.resolve(errorResponse(503, 'internal_error'))
    await task

    const current = createPlanStore(session, PLAN_ID)
    try {
      await current.load()
      expect(current.state.unresolved).toBeNull()
      // 新作用域可以正常开始（旧回调没有把旧登记写回来）。
      await current.start()
      expect(ids.length).toBe(2)
    } finally {
      current.dispose()
    }
  })
})
