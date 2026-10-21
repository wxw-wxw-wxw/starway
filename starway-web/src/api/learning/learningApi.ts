import type { HttpResult } from '@/api/http'
import { malformedResponseError } from '@/api/readers'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  parseLearningEvent,
  parseLearningEventPage,
  parseLearningProfile,
  parseLearningProfileForUser,
  parseReviewDecisionResult,
  parseReviewPlan,
} from './parse'
import type {
  LearningEvent,
  LearningEventPage,
  LearningProfile,
  ReviewDecisionResult,
  ReviewPlan,
} from './parse'
import type { ReviewDecision } from './enums'

/** 学习画像 / 学习事件 / 复习计划的真实路径（后端 `internal/router/router.go`）。 */
export const LEARNING_PATHS = {
  profile: '/api/v1/me/learning-profile',
  events: '/api/v1/me/learning-events',
  event: (eventId: string) => `/api/v1/me/learning-events/${encodeURIComponent(eventId)}`,
  eventAction: (eventId: string, action: 'resolve' | 'restore' | 'dispute' | 'review-decision') =>
    `/api/v1/me/learning-events/${encodeURIComponent(eventId)}/${action}`,
  reviewPlan: (planId: string) => `/api/v1/me/review-plans/${encodeURIComponent(planId)}`,
} as const

export interface ProfileTextPatch {
  /** 省略 = 不修改；`null` = 明确清空；字符串 = 新值（空串由后端当清空处理）。 */
  educationStage?: string | null
  gradeLevel?: string | null
  primarySubject?: string | null
  learningGoal?: string | null
}

export interface ProfilePatchInput extends ProfileTextPatch {
  /** 真实读取到的版本：首次保存用 0，绝不本地自增。 */
  expectedVersion: number
  detailLevel?: string
  guidanceMode?: string
  preferExamples?: boolean
  preferFormulas?: boolean
  preferVisuals?: boolean
  proactiveCorrection?: boolean
  reviewReminders?: boolean
  personalizationEnabled?: boolean
}

export interface EventListQuery {
  subject?: string
  educationStage?: string
  knowledgePointKey?: string
  status?: string
  limit: number
  offset: number
}

function expectStatus(result: HttpResult, allowed: number[], where: string): void {
  if (!allowed.includes(result.status)) {
    throw malformedResponseError(`${where} unexpected success status ${result.status}`)
  }
}

export function createLearningApi(session: SessionStore) {
  async function getProfile(scope?: RequestScope): Promise<LearningProfile> {
    const result = await session.authedRequestJson(LEARNING_PATHS.profile, { scope })
    expectStatus(result, [200], 'learning profile')
    return parseLearningProfile(result.json)
  }

  /**
   * PATCH 只带**真正改动**的字段：省略 = 不改，显式 null = 清空。
   * 请求体里绝不塞 `undefined`（JSON 会直接丢掉它，但保留下来会掩盖「到底改了哪些」）。
   */
  async function patchProfile(
    input: ProfilePatchInput,
    scope?: RequestScope,
  ): Promise<LearningProfile> {
    const body: Record<string, unknown> = { expected_version: input.expectedVersion }
    const put = (key: string, value: unknown): void => {
      if (value !== undefined) {
        body[key] = value
      }
    }
    put('education_stage', input.educationStage)
    put('grade_level', input.gradeLevel)
    put('primary_subject', input.primarySubject)
    put('learning_goal', input.learningGoal)
    put('detail_level', input.detailLevel)
    put('guidance_mode', input.guidanceMode)
    put('prefer_examples', input.preferExamples)
    put('prefer_formulas', input.preferFormulas)
    put('prefer_visuals', input.preferVisuals)
    put('proactive_correction', input.proactiveCorrection)
    put('review_reminders', input.reviewReminders)
    put('personalization_enabled', input.personalizationEnabled)

    const result = await session.authedRequestJson(LEARNING_PATHS.profile, {
      method: 'PATCH',
      body,
      scope,
    })
    expectStatus(result, [200], 'learning profile patch')
    const userId = session.state.user?.id
    if (userId === undefined) {
      throw malformedResponseError('learning profile patch without session')
    }
    // 回执必须属于当前账号（不接受别处返回的画像覆盖本页）。
    return parseLearningProfileForUser(result.json, `${userId}`)
  }

  async function listEvents(
    query: EventListQuery,
    scope?: RequestScope,
  ): Promise<LearningEventPage> {
    const params = new URLSearchParams()
    if (query.subject !== undefined && query.subject !== '') {
      params.set('subject', query.subject)
    }
    if (query.educationStage !== undefined && query.educationStage !== '') {
      params.set('education_stage', query.educationStage)
    }
    if (query.knowledgePointKey !== undefined && query.knowledgePointKey !== '') {
      params.set('knowledge_point_key', query.knowledgePointKey)
    }
    if (query.status !== undefined && query.status !== '') {
      params.set('status', query.status)
    }
    params.set('limit', `${query.limit}`)
    params.set('offset', `${query.offset}`)

    const result = await session.authedRequestJson(
      `${LEARNING_PATHS.events}?${params.toString()}`,
      { scope },
    )
    expectStatus(result, [200], 'learning events')
    return parseLearningEventPage(result.json)
  }

  async function eventAction(
    eventId: string,
    action: 'resolve' | 'restore' | 'dispute',
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<LearningEvent> {
    const result = await session.authedRequestJson(LEARNING_PATHS.eventAction(eventId, action), {
      method: 'POST',
      body: { expected_version: expectedVersion },
      scope,
    })
    expectStatus(result, [200], `learning event ${action}`)
    return parseLearningEvent(result.json)
  }

  /** 删除：后端不读 body、不需要版本；成功只有 204。 */
  async function deleteEvent(eventId: string, scope?: RequestScope): Promise<void> {
    const result = await session.authedRequestJson(LEARNING_PATHS.event(eventId), {
      method: 'DELETE',
      scope,
    })
    if (result.status !== 204) {
      throw malformedResponseError(
        `learning event delete unexpected success status ${result.status}`,
      )
    }
  }

  /** 学生自己的复习判断：字段是 `event_version`（不是 expected_version）。 */
  async function submitReviewDecision(
    eventId: string,
    decision: ReviewDecision,
    eventVersion: number,
    scope?: RequestScope,
  ): Promise<ReviewDecisionResult> {
    const result = await session.authedRequestJson(
      LEARNING_PATHS.eventAction(eventId, 'review-decision'),
      {
        method: 'POST',
        body: { decision, event_version: eventVersion },
        scope,
      },
    )
    expectStatus(result, [200], 'review decision')
    return parseReviewDecisionResult(result.json)
  }

  async function getReviewPlan(planId: string, scope?: RequestScope): Promise<ReviewPlan> {
    const result = await session.authedRequestJson(LEARNING_PATHS.reviewPlan(planId), { scope })
    expectStatus(result, [200], 'review plan')
    return parseReviewPlan(result.json)
  }

  return {
    getProfile,
    patchProfile,
    listEvents,
    eventAction,
    deleteEvent,
    submitReviewDecision,
    getReviewPlan,
  }
}

export type LearningApi = ReturnType<typeof createLearningApi>
