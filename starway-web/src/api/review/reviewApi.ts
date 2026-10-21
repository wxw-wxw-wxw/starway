import type { HttpResult } from '@/api/http'
import { malformedResponseError } from '@/api/readers'
import { parseSideThread } from '@/api/side/parse'
import type { SideThread } from '@/api/side/parse'
import type { ReviewPlan } from '@/api/learning/parse'
import { parseReviewPlan } from '@/api/learning/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  assertSessionBelongs,
  parseReviewDuePage,
  parseReviewPlanPage,
  parseReviewSession,
  parseReviewSessionSummaryPage,
} from './parse'
import type {
  ReviewDuePage,
  ReviewPlanPage,
  ReviewSession,
  ReviewSessionSummaryPage,
} from './parse'
import type { PlanStatus, SelfAssessment } from './enums'

/** 复习中心真实路径（后端 `internal/router/router.go`）。 */
export const REVIEW_PATHS = {
  due: '/api/v1/me/reviews/due',
  plans: '/api/v1/me/review-plans',
  plan: (planId: string) => `/api/v1/me/review-plans/${encodeURIComponent(planId)}`,
  planAction: (planId: string, action: 'pause' | 'resume' | 'snooze') =>
    `/api/v1/me/review-plans/${encodeURIComponent(planId)}/${action}`,
  planSessions: (planId: string) =>
    `/api/v1/me/review-plans/${encodeURIComponent(planId)}/sessions`,
  session: (sessionId: string) => `/api/v1/me/review-sessions/${encodeURIComponent(sessionId)}`,
  answer: (itemId: string) => `/api/v1/me/review-items/${encodeURIComponent(itemId)}/answer`,
  selfAssessment: (sessionId: string) =>
    `/api/v1/me/review-sessions/${encodeURIComponent(sessionId)}/self-assessment`,
  cancel: (sessionId: string) =>
    `/api/v1/me/review-sessions/${encodeURIComponent(sessionId)}/cancel`,
  retry: (parentRequestId: string) =>
    `/api/v1/agent-runs/${encodeURIComponent(parentRequestId)}/review-retries`,
  stream: (requestId: string) => `/api/v1/agent-runs/${encodeURIComponent(requestId)}/stream`,
  /** 复习专属旁路：服务端按反馈消息选锚点，**不传 anchor_message_id**。 */
  itemSideThreads: (sessionId: string, itemId: string) =>
    `/api/v1/me/review-sessions/${encodeURIComponent(sessionId)}/items/${encodeURIComponent(itemId)}/side-threads`,
} as const

export interface PlanListQuery {
  /** 只在明确选择 active/paused 时发送；空串会被后端判 `invalid_review_plan_filter`。 */
  status?: PlanStatus
  limit: number
  offset: number
}

function expectStatus(result: HttpResult, allowed: number[], where: string): void {
  if (!allowed.includes(result.status)) {
    throw malformedResponseError(`${where} unexpected success status ${result.status}`)
  }
}

function paginationQuery(limit: number, offset: number): string {
  const params = new URLSearchParams()
  params.set('limit', `${limit}`)
  params.set('offset', `${offset}`)
  return params.toString()
}

export function createReviewApi(session: SessionStore) {
  /** 待复习：服务端给出 `poll_interval_seconds`（当前固定 600）。 */
  async function listDue(
    page: { limit: number; offset: number },
    scope?: RequestScope,
  ): Promise<ReviewDuePage> {
    const result = await session.authedRequestJson(
      `${REVIEW_PATHS.due}?${paginationQuery(page.limit, page.offset)}`,
      { scope },
    )
    expectStatus(result, [200], 'reviews due')
    return parseReviewDuePage(result.json)
  }

  async function listPlans(query: PlanListQuery, scope?: RequestScope): Promise<ReviewPlanPage> {
    const params = new URLSearchParams()
    // 只有明确的状态筛选才带 status；「全部」不是 status=''。
    if (query.status !== undefined) {
      params.set('status', query.status)
    }
    params.set('limit', `${query.limit}`)
    params.set('offset', `${query.offset}`)
    const result = await session.authedRequestJson(`${REVIEW_PATHS.plans}?${params.toString()}`, {
      scope,
    })
    expectStatus(result, [200], 'review plans')
    return parseReviewPlanPage(result.json)
  }

  async function getPlan(planId: string, scope?: RequestScope): Promise<ReviewPlan> {
    const result = await session.authedRequestJson(REVIEW_PATHS.plan(planId), { scope })
    expectStatus(result, [200], 'review plan')
    const plan = parseReviewPlan(result.json)
    if (plan.id !== planId) {
      throw malformedResponseError('review_plan.id')
    }
    return plan
  }

  /** 暂停/恢复/推迟（固定 24 小时）：带真实读取到的版本。 */
  async function planAction(
    planId: string,
    action: 'pause' | 'resume' | 'snooze',
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<ReviewPlan> {
    const result = await session.authedRequestJson(REVIEW_PATHS.planAction(planId, action), {
      method: 'POST',
      body: { expected_version: expectedVersion },
      scope,
    })
    expectStatus(result, [200], `review plan ${action}`)
    const plan = parseReviewPlan(result.json)
    if (plan.id !== planId) {
      throw malformedResponseError(`review_plan_${action}.id`)
    }
    return plan
  }

  /** 删除计划：**DELETE 也带 JSON body**（`expected_version`），成功只有 204。 */
  async function deletePlan(
    planId: string,
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<void> {
    const result = await session.authedRequestJson(REVIEW_PATHS.plan(planId), {
      method: 'DELETE',
      body: { expected_version: expectedVersion },
      scope,
    })
    if (result.status !== 204) {
      throw malformedResponseError(`review plan delete unexpected success status ${result.status}`)
    }
  }

  /**
   * 开始复习：202 返回**完整场次**。
   *
   * 服务端可能复用同计划已有的活跃场次：返回的 `active_run.request_id` 不一定是
   * 本次提交的编号。这个差异是合法分支，由调用方判断，不要在这里当作坏回执。
   */
  async function startSession(
    planId: string,
    input: { requestId: string; allowEarly: boolean },
    scope?: RequestScope,
  ): Promise<ReviewSession> {
    const body: Record<string, unknown> = { request_id: input.requestId }
    // allow_early 是布尔、不是指针；只在明确提前复习时才带 true。
    if (input.allowEarly) {
      body.allow_early = true
    }
    const result = await session.authedRequestJson(REVIEW_PATHS.planSessions(planId), {
      method: 'POST',
      body,
      scope,
    })
    expectStatus(result, [202], 'start review session')
    return assertSessionBelongs(parseReviewSession(result.json), null, planId)
  }

  async function listPlanSessions(
    planId: string,
    page: { limit: number; offset: number },
    scope?: RequestScope,
  ): Promise<ReviewSessionSummaryPage> {
    const result = await session.authedRequestJson(
      `${REVIEW_PATHS.planSessions(planId)}?${paginationQuery(page.limit, page.offset)}`,
      { scope },
    )
    expectStatus(result, [200], 'review plan sessions')
    const parsed = parseReviewSessionSummaryPage(result.json)
    for (const item of parsed.items) {
      // 历史摘要必须属于这个计划；跨计划混入不是「别的页」而是坏数据。
      if (item.planId !== planId) {
        throw malformedResponseError('review_session_summary.plan_id')
      }
    }
    return parsed
  }

  async function getSession(sessionId: string, scope?: RequestScope): Promise<ReviewSession> {
    const result = await session.authedRequestJson(REVIEW_PATHS.session(sessionId), { scope })
    expectStatus(result, [200], 'review session')
    return assertSessionBelongs(parseReviewSession(result.json), sessionId)
  }

  /** 作答：202 返回场次；**没有 expected_version**，幂等靠 request_id。 */
  async function answer(
    itemId: string,
    input: { requestId: string; answer: string },
    scope?: RequestScope,
  ): Promise<ReviewSession> {
    const result = await session.authedRequestJson(REVIEW_PATHS.answer(itemId), {
      method: 'POST',
      body: { request_id: input.requestId, answer: input.answer },
      scope,
    })
    expectStatus(result, [202], 'submit review answer')
    const parsed = parseReviewSession(result.json)
    const item = parsed.items.find((entry) => entry.id === itemId)
    if (item === undefined) {
      throw malformedResponseError('review_session.items (answered item missing)')
    }
    return parsed
  }

  /** 自评：200 返回场次；这是复习自评，不是 E 的事件 review-decision。 */
  async function selfAssessment(
    sessionId: string,
    decision: SelfAssessment,
    scope?: RequestScope,
  ): Promise<ReviewSession> {
    const result = await session.authedRequestJson(REVIEW_PATHS.selfAssessment(sessionId), {
      method: 'POST',
      body: { self_assessment: decision },
      scope,
    })
    expectStatus(result, [200], 'review self assessment')
    return assertSessionBelongs(parseReviewSession(result.json), sessionId)
  }

  /** 取消：**无 body**；200 返回权威场次。 */
  async function cancel(sessionId: string, scope?: RequestScope): Promise<ReviewSession> {
    const result = await session.authedRequestJson(REVIEW_PATHS.cancel(sessionId), {
      method: 'POST',
      scope,
    })
    expectStatus(result, [200], 'cancel review session')
    return assertSessionBelongs(parseReviewSession(result.json), sessionId)
  }

  /**
   * 主动重试：URL 是**父运行**的 request_id，正文只带**新子运行**编号。
   * 202 返回场次（新的 active_run = 子运行）。
   */
  async function retryRun(
    parentRequestId: string,
    input: { requestId: string },
    scope?: RequestScope,
  ): Promise<ReviewSession> {
    const result = await session.authedRequestJson(REVIEW_PATHS.retry(parentRequestId), {
      method: 'POST',
      body: { request_id: input.requestId },
      scope,
    })
    expectStatus(result, [202], 'retry review run')
    return assertSessionBelongs(parseReviewSession(result.json), null)
  }

  /** 打开复习运行的事件流：与主线同一公开入口，载荷不同。 */
  async function openRunStream(
    requestId: string,
    scope: RequestScope,
  ): Promise<{ status: number; contentType: string | null; body: ReadableStream<Uint8Array> }> {
    return session.authedOpenStream(REVIEW_PATHS.stream(requestId), { scope })
  }

  /**
   * 复习题目的旁路线程：**无 body**；201 新建 / 200 复用。
   * 锚点由服务端按 `feedback_message_id` 选，前端不伪造。
   */
  async function createItemSideThread(
    sessionId: string,
    itemId: string,
    scope?: RequestScope,
  ): Promise<{ thread: SideThread; created: boolean }> {
    const result = await session.authedRequestJson(
      REVIEW_PATHS.itemSideThreads(sessionId, itemId),
      { method: 'POST', scope },
    )
    expectStatus(result, [201, 200], 'review item side thread')
    return { thread: parseSideThread(result.json), created: result.status === 201 }
  }

  return {
    listDue,
    listPlans,
    getPlan,
    planAction,
    deletePlan,
    startSession,
    listPlanSessions,
    getSession,
    answer,
    selfAssessment,
    cancel,
    retryRun,
    openRunStream,
    createItemSideThread,
  }
}

export type ReviewApi = ReturnType<typeof createReviewApi>
