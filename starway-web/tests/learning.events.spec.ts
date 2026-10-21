import { describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'

import { LEARNING_PATHS } from '@/api/learning/learningApi'
import {
  canDecide,
  canDelete,
  canDispute,
  canResolve,
  canRestore,
  createEventsStore,
  EVENTS_PAGE_SIZE,
} from '@/learning/eventsStore'
import type { EventFilters } from '@/learning/eventsStore'
import { parseLearningEvent } from '@/api/learning/parse'
import { courseHarness } from './helpers/courseFixtures'
import { createDeferred, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  EVENT_ID,
  learningEvent,
  learningEventPage,
  reviewDecisionResult,
} from './helpers/learningFixtures'

const EVENTS = LEARNING_PATHS.events

function filters(overrides: Partial<EventFilters> = {}): EventFilters {
  return { subject: '', educationStage: '', knowledgePointKey: '', status: '', ...overrides }
}

describe('学习记录：准入矩阵（与后端源码一致）', () => {
  it('resolve 只对 active 且非用户自评生效', () => {
    expect(canResolve(parseLearningEvent(learningEvent()))).toBe(true)
    expect(
      canResolve(parseLearningEvent(learningEvent({ event_type: 'user_self_assessment' }))),
    ).toBe(false)
    expect(canResolve(parseLearningEvent(learningEvent({ status: 'resolved_by_user' })))).toBe(
      false,
    )
    expect(canResolve(parseLearningEvent(learningEvent({ status: 'disputed' })))).toBe(false)
  })

  it('restore 只对 resolved_by_user 生效', () => {
    expect(canRestore(parseLearningEvent(learningEvent()))).toBe(false)
    expect(canRestore(parseLearningEvent(learningEvent({ status: 'resolved_by_user' })))).toBe(true)
  })

  it('dispute 只对 active 且来源为 main/side 生效', () => {
    expect(canDispute(parseLearningEvent(learningEvent()))).toBe(true)
    expect(canDispute(parseLearningEvent(learningEvent({ source_type: 'side' })))).toBe(true)
    expect(
      canDispute(parseLearningEvent(learningEvent({ source_type: 'assignment_submission' }))),
    ).toBe(false)
    expect(canDispute(parseLearningEvent(learningEvent({ status: 'hidden' })))).toBe(false)
  })

  it('删除只对 main/side 派生记录开放（不看状态）', () => {
    expect(canDelete(parseLearningEvent(learningEvent({ status: 'disputed' })))).toBe(true)
    expect(canDelete(parseLearningEvent(learningEvent({ source_type: 'teacher_feedback' })))).toBe(
      false,
    )
    expect(canDelete(parseLearningEvent(learningEvent({ source_type: 'review' })))).toBe(false)
  })

  it('复习判断只给学生、且必须有规范知识点', () => {
    const withKp = parseLearningEvent(learningEvent())
    const missing = learningEvent()
    // 真实形状：没有知识点时键根本不存在。
    delete missing['knowledge_point_id']
    const withoutKp = parseLearningEvent(missing)
    expect(canDecide(withKp, 'student')).toBe(true)
    expect(canDecide(withKp, 'teacher')).toBe(false)
    expect(canDecide(withoutKp, 'student')).toBe(false)
  })
})

describe('学习记录：列表、筛选与分页', () => {
  it('带上筛选与分页参数，按返回的 limit/offset/total/has_more 记账', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () =>
        jsonResponse(
          learningEventPage([learningEvent()], {
            limit: 20,
            offset: 0,
            total: 41,
            has_more: true,
          }),
        ),
    })
    const store = createEventsStore(session)
    await store.load()
    const url = stub.calls.find((call) => call.url.startsWith(EVENTS))?.url ?? ''
    expect(url).toContain('limit=20')
    expect(url).toContain('offset=0')
    expect(store.state.total).toBe(41)
    expect(store.state.hasMore).toBe(true)
    expect(store.state.items).toHaveLength(1)
  })

  it('切筛选回到第 0 页；翻页按下限/上限有界', async () => {
    const offsets: string[] = []
    const { session } = await courseHarness('student', {
      [EVENTS]: (call) => {
        const match = /offset=(\d+)/.exec(call.url)
        offsets.push(match?.[1] ?? '?')
        const offset = Number(match?.[1] ?? 0)
        return jsonResponse(
          learningEventPage(offset === 0 ? [learningEvent()] : [], {
            limit: EVENTS_PAGE_SIZE,
            offset,
            total: 41,
            has_more: offset === 0,
          }),
        )
      },
    })
    const store = createEventsStore(session)
    await store.load()
    await store.nextPage()
    expect(store.state.offset).toBe(EVENTS_PAGE_SIZE)
    // 末页没有更多：再点 next 不发请求。
    await store.nextPage()
    expect(offsets.filter((value) => value === '40')).toHaveLength(0)
    await store.prevPage()
    expect(store.state.offset).toBe(0)
    await store.setFilters(filters({ status: 'active' }))
    expect(store.state.offset).toBe(0)
    expect(offsets[offsets.length - 1]).toBe('0')
  })

  it('A→B→A：旧的慢读取不覆盖新筛选的结果', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [EVENTS]: (call) => {
        // 只有 A（数学）这次读取挂住；B（物理）必须正常返回。
        if (call.url.includes(`subject=${encodeURIComponent('数学')}`)) {
          return gate.promise
        }
        return jsonResponse(
          learningEventPage([learningEvent({ id: 'event-b', summary: 'B 的结果' })]),
        )
      },
    })
    const store = createEventsStore(session)
    const slow = store.setFilters(filters({ subject: '数学' }))
    await flushPromises()
    await store.setFilters(filters({ subject: '物理' }))
    gate.resolve(jsonResponse(learningEventPage([learningEvent({ id: 'event-a', summary: 'A' })])))
    await slow
    expect(store.state.items.map((item) => item.id)).toEqual(['event-b'])
  })

  it('换代次后清空私有状态，新身份可继续读取', async () => {
    const { session } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    expect(store.state.items).toHaveLength(1)
    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    expect(store.state.items).toHaveLength(0)
    expect(store.state.loaded).toBe(false)
    await store.load()
    expect(store.state.items).toHaveLength(1)
  })
})

describe('学习记录：动作与未知', () => {
  it('resolve 发正确路径与版本；成功后替换这一行', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () =>
        jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 })),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(EVENT_ID, 'resolve')
    const post = stub.calls.find(
      (call) => call.method === 'POST' && call.url.includes('/learning-events/'),
    )
    expect(post?.url).toBe(`/api/v1/me/learning-events/${EVENT_ID}/resolve`)
    expect(post?.body).toEqual({ expected_version: 3 })
    expect(store.state.items[0]?.status).toBe('resolved_by_user')
    expect(store.state.items[0]?.version).toBe(4)
    expect(store.state.rows[EVENT_ID]?.notice).toContain('已把这条记录标记为已掌握')
  })

  it('不合格的动作零请求：自评事件不能 resolve、非 AI 来源不能 dispute/delete', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () =>
        jsonResponse(
          learningEventPage([
            learningEvent({ id: 'self', event_type: 'user_self_assessment' }),
            learningEvent({ id: 'teacher', source_type: 'teacher_feedback' }),
          ]),
        ),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction('self', 'resolve')
    await store.runAction('teacher', 'dispute')
    await store.deleteEvent('teacher')
    expect(
      stub.calls.filter((call) => call.method !== 'GET' && call.url.includes('/me/learning')),
    ).toHaveLength(0)
  })

  it('409 版本冲突：保留旧值、显示真实原因、不自动重试', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () =>
        errorResponse(409, 'learning_event_version_conflict'),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(EVENT_ID, 'resolve')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.includes('/me/learning')),
    ).toHaveLength(1)
    expect(store.state.items[0]?.status).toBe('active')
    expect(store.state.items[0]?.version).toBe(3)
    expect(store.state.rows[EVENT_ID]?.error).toContain('已被其他操作改动')
  })

  it('未知结果：保留这一行并给出核对入口，不自动重发', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () => errorResponse(503, 'internal_error'),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(EVENT_ID, 'resolve')
    expect(store.state.items).toHaveLength(1)
    expect(store.state.rows[EVENT_ID]?.unconfirmed).toBe('resolve')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.includes('/me/learning')),
    ).toHaveLength(1)
  })

  it('删除成功才移出列表；不可删除时保留并说明真实原因', async () => {
    // 204 之后再读列表：服务端已经不含这条记录（镜像真实语义）。
    let deleted = false
    const ok = await courseHarness('student', {
      [EVENTS]: () =>
        jsonResponse(
          learningEventPage(deleted ? [] : [learningEvent()], { total: deleted ? 0 : 1 }),
        ),
      [LEARNING_PATHS.event(EVENT_ID)]: () => {
        deleted = true
        return jsonResponse({}, 204)
      },
    })
    const store = createEventsStore(ok.session)
    await store.load()
    await store.deleteEvent(EVENT_ID)
    expect(store.state.items).toHaveLength(0)
    expect(store.state.total).toBe(0)
    expect(store.state.notice).toContain('已删除')

    const refused = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()], { total: 1 })),
      [LEARNING_PATHS.event(EVENT_ID)]: () => errorResponse(409, 'learning_event_not_deletable'),
    })
    const store2 = createEventsStore(refused.session)
    await store2.load()
    await store2.deleteEvent(EVENT_ID)
    expect(store2.state.items).toHaveLength(1)
    expect(store2.state.rows[EVENT_ID]?.notice).toContain('只有主对话或旁路追问派生的记录可以删除')
  })

  it('状态筛选下动作后当前页读空：有界回退一页', async () => {
    let acted = false
    const { session } = await courseHarness('student', {
      [EVENTS]: (call) => {
        const match = /offset=(\d+)/.exec(call.url)
        const offset = Number(match?.[1] ?? 0)
        if (offset === 0) {
          return jsonResponse(
            learningEventPage(
              [acted ? learningEvent({ status: 'resolved_by_user', version: 4 }) : learningEvent()],
              {
                limit: 20,
                offset: 0,
                total: 21,
                has_more: true,
              },
            ),
          )
        }
        // 第 2 页：动作之前还有这条记录，动作之后它就离开了 active 集合。
        return acted
          ? jsonResponse(
              learningEventPage([], { limit: 20, offset: 20, total: 20, has_more: false }),
            )
          : jsonResponse(
              learningEventPage([learningEvent()], {
                limit: 20,
                offset: 20,
                total: 21,
                has_more: false,
              }),
            )
      },
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () => {
        acted = true
        return jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 }))
      },
    })
    const store = createEventsStore(session)
    await store.setFilters(filters({ status: 'active' }))
    await store.nextPage()
    expect(store.state.offset).toBe(20)
    expect(store.state.items).toHaveLength(1)
    await store.runAction(EVENT_ID, 'resolve')
    // 空页自动回退到第 0 页（有界一次），不会永久空页。
    expect(store.state.offset).toBe(0)
    expect(store.state.items).toHaveLength(1)
  })

  it('有界核对：重读当前页，找不到就保持未确认并说明不扫全库', async () => {
    let page = [learningEvent()]
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage(page)),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () => errorResponse(503, 'internal_error'),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(EVENT_ID, 'resolve')
    const before = stub.calls.filter((call) => call.method === 'GET').length

    page = []
    await store.reconcile(EVENT_ID)
    expect(stub.calls.filter((call) => call.method === 'GET').length).toBe(before + 1)
    // 目标不在当前页：**继续未确认**（冻结记录还在），并说明不会为此扫描全库。
    expect(store.state.unresolved[EVENT_ID]?.action).toBe('resolve')
    expect(store.state.notice).toContain('不扫描全部记录')
  })
})

describe('学习记录：知识点自评（复习判断）', () => {
  it('教师入口不成立：零请求', async () => {
    const { session, stub } = await courseHarness('teacher', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.submitDecision(EVENT_ID, 'mastered')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.includes('/me/learning')),
    ).toHaveLength(0)
  })

  it('无规范知识点：零请求并保留原记录', async () => {
    const raw = learningEvent()
    delete raw['knowledge_point_id']
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([raw])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.submitDecision(EVENT_ID, 'needs_review')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.includes('/me/learning')),
    ).toHaveLength(0)
    expect(store.state.items).toHaveLength(1)
  })

  it('学生：请求 event_version，回执布尔与可选 plan 如实展示，且不自动调用 resolve', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'review-decision')]: () =>
        jsonResponse(reviewDecisionResult({ plan_created: false, plan_updated: true })),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.submitDecision(EVENT_ID, 'mastered')
    const post = stub.calls.find(
      (call) => call.method === 'POST' && call.url.includes('/review-decision'),
    )
    expect(post?.url).toBe(`/api/v1/me/learning-events/${EVENT_ID}/review-decision`)
    expect(post?.body).toEqual({ decision: 'mastered', event_version: 3 })
    const row = store.state.rows[EVENT_ID]
    expect(row?.decision?.planCreated).toBe(false)
    expect(row?.decision?.planUpdated).toBe(true)
    expect(row?.decision?.plan?.stage).toBe(1)
    expect(row?.notice).toContain('复习判断已记录')
    // 不能顺手调用 resolve（两套接口不能串行调用）。
    expect(stub.calls.some((call) => call.url.endsWith('/resolve'))).toBe(false)
  })

  it('未知结果：不自动重发、不伪造计划', async () => {
    const { session, stub } = await courseHarness('student', {
      [EVENTS]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'review-decision')]: () =>
        errorResponse(503, 'internal_error'),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.submitDecision(EVENT_ID, 'mastered')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.includes('/me/learning')),
    ).toHaveLength(1)
    expect(store.state.rows[EVENT_ID]?.unconfirmed).toBe('review-decision')
    expect(store.state.rows[EVENT_ID]?.decision).toBeNull()
  })
})
