import { describe, expect, it } from 'vitest'

import { ApiCode } from '@/api/errors'
import { createLearningApi, LEARNING_PATHS } from '@/api/learning/learningApi'
import {
  parseLearningEvent,
  parseLearningEventPage,
  parseLearningProfile,
  parseReviewDecisionResult,
} from '@/api/learning/parse'
import { courseHarness } from './helpers/courseFixtures'
import { emptyResponse, errorResponse, jsonResponse } from './helpers/fetchStub'
import {
  defaultLearningProfile,
  EVENT_ID,
  learningEvent,
  learningEventPage,
  learningProfile,
  PLAN_ID,
  PROFILE_PATH,
  reviewDecisionResult,
  reviewPlan,
} from './helpers/learningFixtures'

describe('学习画像：DTO 与默认值', () => {
  it('默认画像：version=0、四个文本为 null、时间字段缺省（不伪造时间）', () => {
    const profile = parseLearningProfile(defaultLearningProfile())
    expect(profile.version).toBe(0)
    expect(profile.educationStage).toBeNull()
    expect(profile.gradeLevel).toBeNull()
    expect(profile.primarySubject).toBeNull()
    expect(profile.learningGoal).toBeNull()
    expect(profile.detailLevel).toBe('standard')
    expect(profile.guidanceMode).toBe('hint_first')
    expect(profile.personalizationEnabled).toBe(true)
    expect(profile.preferExamples).toBe(false)
    expect(profile.createdAt).toBeNull()
    expect(profile.updatedAt).toBeNull()
  })

  it('枚举/布尔/类型不合法都是报文损坏，不当成默认值放过去', () => {
    expect(() =>
      parseLearningProfile(defaultLearningProfile({ detail_level: 'verbose' })),
    ).toThrow()
    expect(() => parseLearningProfile(defaultLearningProfile({ guidance_mode: null }))).toThrow()
    expect(() => parseLearningProfile(defaultLearningProfile({ prefer_examples: 'yes' }))).toThrow()
    expect(() => parseLearningProfile(defaultLearningProfile({ version: '2' }))).toThrow()
  })
})

describe('学习事件：DTO 与可缺省字段', () => {
  it('可选字段缺席与新 event_type 都能安全解析（未知类型原样保留）', () => {
    const raw = learningEvent({
      event_type: 'brand_new_signal_type',
      knowledge_point_id: undefined,
      subject: undefined,
      education_stage: undefined,
      conversation_id: undefined,
      source_agent_run_id: undefined,
      resolved_at: undefined,
    })
    // 真实形状：可选字段是 omitempty，缺失时键不存在。
    for (const key of [
      'knowledge_point_id',
      'subject',
      'education_stage',
      'conversation_id',
      'source_agent_run_id',
      'resolved_at',
    ]) {
      delete raw[key]
    }
    const event = parseLearningEvent(raw)
    expect(event.eventType).toBe('brand_new_signal_type')
    expect(event.knowledgePointId).toBeNull()
    expect(event.subject).toBeNull()
    expect(event.conversationId).toBeNull()
    expect(event.resolvedAt).toBeNull()
    expect(event.sourceType).toBe('main')
    expect(event.confidence).toBeCloseTo(0.72)
  })

  it('未知 source_type 也原样保留（不把非 AI 来源归成可删除）', () => {
    const event = parseLearningEvent(learningEvent({ source_type: 'external_import' }))
    expect(event.sourceType).toBe('external_import')
  })

  it('置信度越界或非法枚举是报文损坏', () => {
    expect(() => parseLearningEvent(learningEvent({ confidence: 1.2 }))).toThrow()
    expect(() => parseLearningEvent(learningEvent({ confidence: -0.1 }))).toThrow()
    expect(() => parseLearningEvent(learningEvent({ confidence: '0.5' }))).toThrow()
    expect(() => parseLearningEvent(learningEvent({ status: 'deleted' }))).toThrow()
    expect(() => parseLearningEvent(learningEvent({ evidence_direction: 'up' }))).toThrow()
    expect(() => parseLearningEvent(learningEvent({ evidence_strength: 'extreme' }))).toThrow()
  })

  it('列表包装按 {items,limit,offset,total,has_more} 解析', () => {
    const page = parseLearningEventPage(
      learningEventPage([learningEvent()], { limit: 20, offset: 20, total: 41, has_more: true }),
    )
    expect(page.items).toHaveLength(1)
    expect(page.total).toBe(41)
    expect(page.hasMore).toBe(true)
  })
})

describe('复习判断：两种回执形状', () => {
  it('带 plan 的回执', () => {
    const result = parseReviewDecisionResult(reviewDecisionResult())
    expect(result.planCreated).toBe(true)
    expect(result.plan?.id).toBe(PLAN_ID)
    expect(result.plan?.stage).toBe(1)
  })

  it('无 plan 时字段整个缺省，assessment_event_id 可为空串', () => {
    const raw = reviewDecisionResult({
      assessment_event_id: '',
      plan_created: false,
      plan_updated: false,
    })
    delete raw['plan']
    const result = parseReviewDecisionResult(raw)
    expect(result.plan).toBeNull()
    expect(result.assessmentEventId).toBe('')
    expect(result.planCreated).toBe(false)
  })
})

describe('学习接口：请求形状与状态码', () => {
  it('PATCH 只带改动字段；false 与 null 都会如实发出', async () => {
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? jsonResponse(
              learningProfile({
                prefer_examples: false,
                learning_goal: null,
                version: 3,
              }),
              200,
            )
          : jsonResponse(learningProfile()),
    })
    const api = createLearningApi(session)
    await api.patchProfile({
      expectedVersion: 2,
      preferExamples: false,
      learningGoal: null,
      detailLevel: 'detailed',
    })
    const patch = stub.calls.find((call) => call.method === 'PATCH' && call.url === PROFILE_PATH)
    expect(patch?.body).toEqual({
      expected_version: 2,
      prefer_examples: false,
      learning_goal: null,
      detail_level: 'detailed',
    })
  })

  it('保存回执的 user_id 不属于当前账号 → 报文损坏（不覆盖本页）', async () => {
    const { session } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? jsonResponse(learningProfile({ user_id: 'someone-else', version: 3 }))
          : jsonResponse(learningProfile()),
    })
    const api = createLearningApi(session)
    await expect(
      api.patchProfile({ expectedVersion: 2, detailLevel: 'detailed' }),
    ).rejects.toMatchObject({ code: ApiCode.malformedResponse })
  })

  it('列表只用后端支持的 query 参数，并带上 limit/offset', async () => {
    const { session, stub } = await courseHarness('student', {
      [LEARNING_PATHS.events]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const api = createLearningApi(session)
    await api.listEvents({
      subject: '数学',
      educationStage: '',
      knowledgePointKey: 'function.linear',
      status: 'active',
      limit: 20,
      offset: 40,
    })
    const call = stub.calls.find((item) => item.url.startsWith(LEARNING_PATHS.events))
    expect(call?.url).toContain('subject=' + encodeURIComponent('数学'))
    expect(call?.url).toContain('knowledge_point_key=function.linear')
    expect(call?.url).toContain('status=active')
    expect(call?.url).toContain('limit=20')
    expect(call?.url).toContain('offset=40')
    // 空筛选不发送（后端把空串当不筛选，但少发一个空参数更明确）。
    expect(call?.url).not.toContain('education_stage=')
  })

  it('resolve 发 POST + expected_version，返回更新后的原事件', async () => {
    const { session, stub } = await courseHarness('student', {
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () =>
        jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 })),
    })
    const api = createLearningApi(session)
    const updated = await api.eventAction(EVENT_ID, 'resolve', 3)
    const call = stub.calls.find(
      (item) => item.method === 'POST' && item.url.includes('/learning-events/'),
    )
    expect(call?.url).toBe(`/api/v1/me/learning-events/${EVENT_ID}/resolve`)
    expect(call?.body).toEqual({ expected_version: 3 })
    expect(updated.status).toBe('resolved_by_user')
    expect(updated.version).toBe(4)
  })

  it('删除只接受 204（200 算契约不符）', async () => {
    const ok = await courseHarness('student', {
      [LEARNING_PATHS.event(EVENT_ID)]: () => emptyResponse(204),
    })
    await createLearningApi(ok.session).deleteEvent(EVENT_ID)
    expect(ok.stub.calls.find((call) => call.method === 'DELETE')?.url).toBe(
      `/api/v1/me/learning-events/${EVENT_ID}`,
    )

    const bad = await courseHarness('student', {
      [LEARNING_PATHS.event(EVENT_ID)]: () => jsonResponse(learningEvent()),
    })
    await expect(createLearningApi(bad.session).deleteEvent(EVENT_ID)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('review-decision 用 decision + event_version（不是 expected_version）', async () => {
    const { session, stub } = await courseHarness('student', {
      [LEARNING_PATHS.eventAction(EVENT_ID, 'review-decision')]: () =>
        jsonResponse(reviewDecisionResult({ plan_created: false, plan_updated: true })),
    })
    const api = createLearningApi(session)
    const result = await api.submitReviewDecision(EVENT_ID, 'needs_review', 3)
    const call = stub.calls.find(
      (item) => item.method === 'POST' && item.url.includes('/review-decision'),
    )
    expect(call?.body).toEqual({ decision: 'needs_review', event_version: 3 })
    expect(call?.body).not.toHaveProperty('expected_version')
    expect(result.planCreated).toBe(false)
    expect(result.planUpdated).toBe(true)
  })

  it('复习计划 GET 与错误码透传', async () => {
    const { session } = await courseHarness('student', {
      [LEARNING_PATHS.reviewPlan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
    })
    const plan = await createLearningApi(session).getReviewPlan(PLAN_ID)
    expect(plan.status).toBe('active')

    const failing = await courseHarness('student', {
      [LEARNING_PATHS.reviewPlan(PLAN_ID)]: () =>
        errorResponse(409, 'review_decision_knowledge_point_missing'),
    })
    await expect(createLearningApi(failing.session).getReviewPlan(PLAN_ID)).rejects.toMatchObject({
      code: 'review_decision_knowledge_point_missing',
    })
  })
})
