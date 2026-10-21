import { describe, expect, it } from 'vitest'

import { ApiCode, ApiError } from '@/api/errors'
import {
  parseReviewDuePage,
  parseReviewSession,
  parseReviewSessionSummaryPage,
} from '@/api/review/parse'
import { createReviewApi, REVIEW_PATHS } from '@/api/review/reviewApi'

import { courseHarness } from './helpers/courseFixtures'
import { emptyResponse, errorResponse, jsonResponse } from './helpers/fetchStub'
import {
  activeRun,
  answeredSession,
  awaitingSelfAssessmentSession,
  completedSession,
  duePage,
  evaluatedSession,
  ITEM_1,
  ITEM_2,
  PLAN_ID,
  PLAN_ID_B,
  reviewItem,
  reviewPlan,
  reviewPlanPage,
  reviewSession,
  SESSION_ID,
  sessionSummary,
  sessionSummaryPage,
  sideThread,
} from './helpers/reviewFixtures'

function lastCall(
  stub: Awaited<ReturnType<typeof courseHarness>>['stub'],
  fragment: string,
): { url: string; method: string; body: unknown } {
  const hit = [...stub.calls].reverse().find((call) => call.url.includes(fragment))
  if (hit === undefined) {
    throw new Error(`没有发出请求：${fragment}`)
  }
  return { url: hit.url, method: hit.method, body: hit.body }
}

describe('复习 DTO：严格解析与公开边界', () => {
  it('解析完整场次，隐藏字段不进入模型', () => {
    const raw = reviewSession() as Record<string, unknown>
    const item = raw['items'] as Record<string, unknown>[]
    item[0] = {
      ...item[0],
      standard_answer: '不得展示的标准答案',
      grading_rules: { must: ['x'] },
      reason: '内部理由',
      confidence: 0.99,
      question_snapshot: { internal: true },
      user_id: 'u-should-not-leak',
      conversation_id: 'c-should-not-leak',
    }
    const parsed = parseReviewSession(raw)
    expect(parsed.status).toBe('awaiting_answer')
    expect(parsed.currentItem?.question).toContain('合成题目')
    const keys = Object.keys(parsed.items[0] as object)
    expect(keys).not.toContain('standardAnswer')
    expect(keys).not.toContain('gradingRules')
    expect(keys).not.toContain('reason')
    expect(keys).not.toContain('confidence')
    expect(keys).not.toContain('questionSnapshot')
    expect(keys).not.toContain('userId')
    expect(keys).not.toContain('conversationId')
    expect(JSON.stringify(parsed)).not.toContain('不得展示的标准答案')
    expect(JSON.stringify(parsed)).not.toContain('内部理由')
  })

  it('omitempty 缺省是 null，类型错误是报文损坏', () => {
    const raw = reviewItem({ status: 'pending_evaluation' }) as Record<string, unknown>
    delete raw['question']
    delete raw['answer']
    raw['result'] = 3
    expect(() => parseReviewSession(reviewSession({ items: [raw], current_item: raw }))).toThrow(
      ApiError,
    )
    delete raw['result']
    const parsed = parseReviewSession(reviewSession({ items: [raw], current_item: raw }))
    expect(parsed.items[0]?.question).toBeNull()
    expect(parsed.items[0]?.answer).toBeNull()
    expect(parsed.items[0]?.result).toBeNull()
  })

  it('跨字段自相矛盾一律拒绝：题不属于本场、当前题不在 items、next 引用不成立', () => {
    expect(() =>
      parseReviewSession(reviewSession({ items: [reviewItem({ session_id: 'other' })] })),
    ).toThrow(/items\.session_id/)

    expect(() =>
      parseReviewSession(reviewSession({ current_item: reviewItem({ id: ITEM_2, ordinal: 2 }) })),
    ).toThrow(/current_item/)

    expect(() =>
      parseReviewSession(
        reviewSession({
          items: [reviewItem({ ordinal: 4 })],
          current_item: reviewItem({ ordinal: 4 }),
        }),
      ),
    ).toThrow(/ordinal/)

    expect(() =>
      parseReviewSession(reviewSession({ next_action: 'stream', active_run: undefined })),
    ).toThrow(/next_action/)

    expect(() =>
      parseReviewSession(reviewSession({ next_action: 'answer', next_request_id: 'req-1' })),
    ).toThrow(/next_request_id/)

    expect(() =>
      parseReviewSession(
        reviewSession({
          next_action: 'stream_next_question',
          active_run: undefined,
        }),
      ),
    ).toThrow(/next_action/)

    expect(() =>
      parseReviewSession(
        reviewSession({
          next_action: 'stream',
          next_request_id: 'req-a',
          active_run: activeRun({ request_id: 'req-b' }),
        }),
      ),
    ).toThrow(/next_request_id/)
  })

  it('待复习页必须带合法的 poll_interval_seconds', () => {
    expect(parseReviewDuePage(duePage([reviewPlan()])).pollIntervalSeconds).toBe(600)
    expect(() => parseReviewDuePage({ ...duePage([]), poll_interval_seconds: 0 })).toThrow(ApiError)
  })

  it('历史摘要是摘要：没有题目正文，且必须属于这个计划', () => {
    const page = parseReviewSessionSummaryPage(sessionSummaryPage([sessionSummary()]))
    expect(page.items[0]?.id).toBe(SESSION_ID)
    expect(Object.keys(page.items[0] as object)).not.toContain('items')
  })
})

describe('复习 API：真实方法、路径与请求体', () => {
  it('待复习与计划列表：分页参数正确，「全部」不带 status', async () => {
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.due]: () => jsonResponse(duePage([reviewPlan()])),
      [REVIEW_PATHS.plans]: () => jsonResponse(reviewPlanPage([reviewPlan()])),
    })
    const api = createReviewApi(session)
    await api.listDue({ limit: 20, offset: 0 })
    expect(lastCall(stub, REVIEW_PATHS.due).method).toBe('GET')
    expect(lastCall(stub, REVIEW_PATHS.due).url).toContain('limit=20')
    expect(lastCall(stub, REVIEW_PATHS.due).url).toContain('offset=0')

    await api.listPlans({ limit: 20, offset: 0 })
    expect(lastCall(stub, REVIEW_PATHS.plans).url).not.toContain('status=')

    await api.listPlans({ status: 'paused', limit: 20, offset: 20 })
    expect(lastCall(stub, REVIEW_PATHS.plans).url).toContain('status=paused')
    expect(lastCall(stub, REVIEW_PATHS.plans).url).toContain('offset=20')
  })

  it('暂停/恢复/推迟：POST + expected_version，回执计划号必须一致', async () => {
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
        jsonResponse(reviewPlan({ status: 'paused', version: 4 })),
      [REVIEW_PATHS.planAction(PLAN_ID, 'resume')]: () => jsonResponse(reviewPlan({ version: 4 })),
      [REVIEW_PATHS.planAction(PLAN_ID, 'snooze')]: () =>
        jsonResponse(reviewPlan({ version: 4, snoozed_until: '2026-10-18T10:00:00Z' })),
      [REVIEW_PATHS.planAction(PLAN_ID_B, 'pause')]: () =>
        jsonResponse(reviewPlan({ id: PLAN_ID, status: 'paused', version: 4 })),
    })
    const api = createReviewApi(session)
    await api.planAction(PLAN_ID, 'pause', 3)
    const pause = lastCall(stub, `${PLAN_ID}/pause`)
    expect(pause.method).toBe('POST')
    expect(pause.body).toEqual({ expected_version: 3 })

    await api.planAction(PLAN_ID, 'resume', 4)
    expect(lastCall(stub, `${PLAN_ID}/resume`).body).toEqual({ expected_version: 4 })

    const snoozed = await api.planAction(PLAN_ID, 'snooze', 4)
    expect(lastCall(stub, `${PLAN_ID}/snooze`).body).toEqual({ expected_version: 4 })
    expect(snoozed.snoozedUntil).not.toBeNull()

    await expect(api.planAction(PLAN_ID_B, 'pause', 3)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('删除计划：DELETE 也带 JSON body，只有 204 算成功', async () => {
    let status = 204
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () =>
        status === 204 ? emptyResponse(204) : jsonResponse(reviewPlan()),
    })
    const api = createReviewApi(session)
    await api.deletePlan(PLAN_ID, 3)
    const call = lastCall(stub, REVIEW_PATHS.plan(PLAN_ID))
    expect(call.method).toBe('DELETE')
    expect(call.body).toEqual({ expected_version: 3 })

    status = 200
    await expect(api.deletePlan(PLAN_ID, 3)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('开始复习：默认不带 allow_early；明确提前才带 true；202 + 计划绑定', async () => {
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) =>
        call.method === 'POST'
          ? jsonResponse(reviewSession(), 202)
          : jsonResponse(sessionSummaryPage([sessionSummary()])),
    })
    const api = createReviewApi(session)
    await api.startSession(PLAN_ID, { requestId: 'req-start-1', allowEarly: false })
    const first = lastCall(stub, REVIEW_PATHS.planSessions(PLAN_ID))
    expect(first.method).toBe('POST')
    expect(first.body).toEqual({ request_id: 'req-start-1' })

    await api.startSession(PLAN_ID, { requestId: 'req-start-2', allowEarly: true })
    expect(lastCall(stub, REVIEW_PATHS.planSessions(PLAN_ID)).body).toEqual({
      request_id: 'req-start-2',
      allow_early: true,
    })

    const sessions = await api.listPlanSessions(PLAN_ID, { limit: 20, offset: 0 })
    expect(sessions.items).toHaveLength(1)
  })

  it('开始回执属于别的计划 → 不接纳', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () =>
        jsonResponse(reviewSession({ plan_id: PLAN_ID_B }), 202),
    })
    const api = createReviewApi(session)
    await expect(
      api.startSession(PLAN_ID, { requestId: 'req-start', allowEarly: false }),
    ).rejects.toMatchObject({ code: ApiCode.malformedResponse })
  })

  it('历史列表里混入别的计划的场次 → 坏数据，不接受', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () =>
        jsonResponse(sessionSummaryPage([sessionSummary({ plan_id: PLAN_ID_B })])),
    })
    const api = createReviewApi(session)
    await expect(api.listPlanSessions(PLAN_ID, { limit: 20, offset: 0 })).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('作答：202 + 回执必须包含被作答的题且答案已回显', async () => {
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.answer(ITEM_1)]: () => jsonResponse(answeredSession(), 202),
    })
    const api = createReviewApi(session)
    const updated = await api.answer(ITEM_1, { requestId: 'req-answer', answer: '我的合成答案' })
    expect(lastCall(stub, REVIEW_PATHS.answer(ITEM_1)).method).toBe('POST')
    expect(lastCall(stub, REVIEW_PATHS.answer(ITEM_1)).body).toEqual({
      request_id: 'req-answer',
      answer: '我的合成答案',
    })
    expect(updated.status).toBe('evaluating')
  })

  it('自评/取消/重试/追问的请求形状', async () => {
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () => jsonResponse(completedSession()),
      [REVIEW_PATHS.cancel(SESSION_ID)]: () =>
        jsonResponse(reviewSession({ status: 'cancelled', version: 6 })),
      [REVIEW_PATHS.retry('parent-req')]: () => jsonResponse(evaluatedSession(), 202),
      [REVIEW_PATHS.itemSideThreads(SESSION_ID, ITEM_1)]: () => jsonResponse(sideThread(), 201),
    })
    const api = createReviewApi(session)

    const assessed = await api.selfAssessment(SESSION_ID, 'mastered')
    expect(lastCall(stub, REVIEW_PATHS.selfAssessment(SESSION_ID)).body).toEqual({
      self_assessment: 'mastered',
    })
    expect(assessed.resultSource).toBe('self_assessment')

    await api.cancel(SESSION_ID)
    const cancel = lastCall(stub, REVIEW_PATHS.cancel(SESSION_ID))
    expect(cancel.method).toBe('POST')
    expect(cancel.body).toBeUndefined()

    await api.retryRun('parent-req', { requestId: 'child-req' })
    expect(lastCall(stub, REVIEW_PATHS.retry('parent-req')).body).toEqual({
      request_id: 'child-req',
    })

    const thread = await api.createItemSideThread(SESSION_ID, ITEM_1)
    const sideCall = lastCall(stub, REVIEW_PATHS.itemSideThreads(SESSION_ID, ITEM_1))
    expect(sideCall.method).toBe('POST')
    expect(sideCall.body).toBeUndefined()
    expect(thread.created).toBe(true)
  })

  it('教师的复习接口按后端 403 处理（前端不自行放行）', async () => {
    const { session } = await courseHarness('teacher', {
      [REVIEW_PATHS.due]: () => errorResponse(403, 'ai_conversation_forbidden', ''),
    })
    const api = createReviewApi(session)
    await expect(api.listDue({ limit: 20, offset: 0 })).rejects.toMatchObject({
      status: 403,
      code: 'ai_conversation_forbidden',
    })
  })
})

describe('复习 DTO：自评结算与整场结论', () => {
  it('自评后的场次结论来自 self_assessment，不是模型判断', () => {
    const parsed = parseReviewSession(awaitingSelfAssessmentSession())
    expect(parsed.status).toBe('awaiting_self_assessment')
    const settled = parseReviewSession(completedSession())
    expect(settled.result).toBe('passed')
    expect(settled.resultSource).toBe('self_assessment')
  })

  it('失败场次不会被解析成「通过」', () => {
    const failed = parseReviewSession(reviewSession({ status: 'failed' }))
    expect(failed.result).toBeNull()
    expect(failed.status).toBe('failed')
  })
})
