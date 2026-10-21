import { describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'

import { REVIEW_PATHS } from '@/api/review/reviewApi'
import { createFetchStub, errorResponse, jsonResponse, sseResponse } from './helpers/fetchStub'
import type { RecordedCall, StubHandler } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import { mountApp } from './helpers/appHarness'
import {
  activeRun,
  awaitingSelfAssessmentSession,
  completedSession,
  duePage,
  ITEM_1,
  ITEM_2,
  PLAN_ID,
  reviewPlan,
  reviewPlanPage,
  reviewSession,
  SESSION_ID,
  sessionSummary,
  sessionSummaryPage,
  sideThread,
  sseEvent,
} from './helpers/reviewFixtures'

type Harness = Awaited<ReturnType<typeof mountApp>>

async function mountSignedIn(
  path: string,
  routes: Record<string, StubHandler>,
  profile: Record<string, unknown> = STUDENT_PROFILE,
): Promise<Harness & { stub: ReturnType<typeof createFetchStub> }> {
  setCsrfCookie()
  // 路由片段按长度降序匹配：更具体的路径（含子资源）永远先于父路径。
  const ordered = Object.fromEntries(
    Object.entries(routes).sort((left, right) => right[0].length - left[0].length),
  )
  const stub = createFetchStub(
    dispatch({
      // 复习接口都以 `/api/v1/me` 开头：必须排在 `/api/v1/me` 这个最短路由之前，
      // 否则会先命中「当前用户」处理器。
      ...ordered,
      [PATHS.refresh]: tokenResponse('restored-token'),
      [PATHS.me]: profileResponse(profile),
    }),
  )
  const harness = await mountApp(path)
  await harness.settle()
  return { ...harness, stub }
}

function buttonByText(wrapper: VueWrapper, text: string) {
  const hit = wrapper.findAll('button').find((button) => button.text().includes(text))
  if (hit === undefined) {
    throw new Error(`页面上找不到按钮：${text}`)
  }
  return hit
}

function bodiesOf(stub: ReturnType<typeof createFetchStub>, fragment: string): RecordedCall[] {
  return stub.calls.filter((call) => call.url.includes(fragment))
}

describe('复习中心首页（真实组件 + 路由）', () => {
  it('展示待复习与全部计划，刷新间隔来自服务端', async () => {
    const { wrapper } = await mountSignedIn('/app/reviews', {
      [REVIEW_PATHS.due]: () => jsonResponse(duePage([reviewPlan()])),
      [REVIEW_PATHS.plans]: () => jsonResponse(reviewPlanPage([reviewPlan()])),
    })

    expect(wrapper.text()).toContain('复习中心')
    expect(wrapper.text()).toContain('知识点 k0000000')
    expect(wrapper.text()).toContain('S2 短期稳定')
    expect(wrapper.text()).toContain('每 600 秒刷新一次')
    // 提醒只做读：页面没有自动创建任何场次。
    expect(wrapper.findAll('button').some((button) => button.text().includes('开始复习'))).toBe(
      false,
    )
  })

  it('空态与失败态都有明确出口', async () => {
    const { wrapper } = await mountSignedIn('/app/reviews', {
      [REVIEW_PATHS.due]: () => jsonResponse(duePage([])),
      [REVIEW_PATHS.plans]: () => jsonResponse(reviewPlanPage([])),
    })
    expect(wrapper.text()).toContain('现在没有到期需要复习的计划')
    expect(wrapper.text()).toContain('当前条件下还没有复习计划')
  })

  it('教师直达复习路由被角色守卫拒绝（后端也会 403）', async () => {
    const { wrapper, router } = await mountSignedIn('/app/reviews', {}, TEACHER_PROFILE)
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('forbidden')
    expect(wrapper.text()).toContain('无权访问这个页面')
  })
})

describe('计划页（真实组件）', () => {
  function planRoutes(overrides: Record<string, StubHandler> = {}): Record<string, StubHandler> {
    // 更长的路径必须排在前面（dispatch 按插入顺序匹配）。
    return {
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      ...overrides,
    }
  }

  it('展示权威计划事实，暂停后按回执更新', async () => {
    const { wrapper, stub } = await mountSignedIn(
      `/app/reviews/plans/${PLAN_ID}`,
      planRoutes({
        [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
          jsonResponse(reviewPlan({ status: 'paused', version: 4 })),
      }),
    )

    expect(wrapper.text()).toContain('复习计划')
    expect(wrapper.text()).toContain('进行中')
    expect(wrapper.text()).toContain('v3')

    await buttonByText(wrapper, '暂停计划').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('已暂停')
    const pause = bodiesOf(stub, `${PLAN_ID}/pause`)[0]
    expect(pause?.body).toEqual({ expected_version: 3 })
  })

  it('开始成功（新建）：请求编号来自页面，进入场次入口指向真实路由', async () => {
    let submitted = ''
    const { wrapper, router } = await mountSignedIn(
      `/app/reviews/plans/${PLAN_ID}`,
      planRoutes({
        [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) => {
          if (call.method === 'POST') {
            submitted = (call.body as Record<string, unknown>)['request_id'] as string
            return jsonResponse(
              reviewSession({
                status: 'pending',
                active_run: activeRun({ request_id: submitted }),
                next_action: 'stream',
                next_request_id: submitted,
              }),
              202,
            )
          }
          return jsonResponse(sessionSummaryPage([]))
        },
      }),
    )

    await buttonByText(wrapper, '开始复习').trigger('click')
    await flushPromises()
    expect(submitted.startsWith('review_start_')).toBe(true)
    expect(wrapper.text()).toContain('已开始这场复习')

    await buttonByText(wrapper, '进入复习场次').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(`/app/reviews/sessions/${SESSION_ID}`)
  })

  it('复用已有场次：明确显示「已继续」，不伪称新建', async () => {
    const { wrapper } = await mountSignedIn(
      `/app/reviews/plans/${PLAN_ID}`,
      planRoutes({
        [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) =>
          call.method === 'POST'
            ? jsonResponse(reviewSession({ status: 'awaiting_answer' }), 202)
            : jsonResponse(sessionSummaryPage([sessionSummary({ status: 'awaiting_answer' })])),
      }),
    )
    await buttonByText(wrapper, '开始复习').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('已继续这场已有的复习')
    expect(wrapper.text()).not.toContain('已开始这场复习')
  })

  it('未到期 → 明确确认后才带 allow_early 再发', async () => {
    const bodies: Record<string, unknown>[] = []
    const { wrapper } = await mountSignedIn(
      `/app/reviews/plans/${PLAN_ID}`,
      planRoutes({
        [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) => {
          if (call.method !== 'POST') {
            return jsonResponse(sessionSummaryPage([]))
          }
          const body = call.body as Record<string, unknown>
          bodies.push(body)
          if (body['allow_early'] !== true) {
            return errorResponse(409, 'review_plan_not_due', '')
          }
          return jsonResponse(
            reviewSession({
              status: 'pending',
              active_run: activeRun({ request_id: body['request_id'] }),
              next_action: 'stream',
              next_request_id: body['request_id'],
            }),
            202,
          )
        },
      }),
    )

    await buttonByText(wrapper, '开始复习').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('这个计划还没有到期')
    expect(bodies).toHaveLength(1)

    await buttonByText(wrapper, '确认提前开始复习').trigger('click')
    await flushPromises()
    expect(bodies).toHaveLength(2)
    expect(bodies[1]?.['allow_early']).toBe(true)
    expect(wrapper.text()).toContain('已开始这场复习')
  })

  it('删除需要目标绑定的一次确认，204 后显示已删除', async () => {
    const { wrapper, stub } = await mountSignedIn(
      `/app/reviews/plans/${PLAN_ID}`,
      planRoutes({
        [REVIEW_PATHS.plan(PLAN_ID)]: (call) =>
          call.method === 'DELETE' ? jsonResponse(undefined, 204) : jsonResponse(reviewPlan()),
      }),
    )
    await buttonByText(wrapper, '删除计划…').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('确认删除计划')
    expect(bodiesOf(stub, `review-plans/${PLAN_ID}`).some((call) => call.method === 'DELETE')).toBe(
      false,
    )

    await buttonByText(wrapper, '确认删除计划').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('已经被删除')
  })

  it('历史场次可以打开到真实场次路由', async () => {
    const { wrapper, router } = await mountSignedIn(
      `/app/reviews/plans/${PLAN_ID}`,
      planRoutes({
        [REVIEW_PATHS.planSessions(PLAN_ID)]: () =>
          jsonResponse(sessionSummaryPage([sessionSummary({ status: 'completed' })])),
      }),
    )
    await buttonByText(wrapper, '查看场次').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe(`/app/reviews/sessions/${SESSION_ID}`)
  })
})

describe('场次页（真实组件）', () => {
  it('作答 → 评价流 → 权威 GET → 下一题', async () => {
    let reads = 0
    let submitted = ''
    const { wrapper } = await mountSignedIn(`/app/reviews/sessions/${SESSION_ID}`, {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(reviewSession({ version: 4 }))
        }
        const feedbackItem = {
          id: ITEM_1,
          session_id: SESSION_ID,
          ordinal: 1,
          difficulty: 'medium',
          status: 'completed',
          question: '合成题目：求一次函数在给定区间的取值。',
          answer: '我的合成答案',
          feedback: '合成公开反馈：思路正确。',
          result: 'passed',
          hint_count: 0,
          created_at: '2026-10-17T09:00:01Z',
          updated_at: '2026-10-17T09:10:00Z',
        }
        const second = {
          id: ITEM_2,
          session_id: SESSION_ID,
          ordinal: 2,
          difficulty: 'medium',
          status: 'awaiting_answer',
          question: '第二道合成题',
          hint_count: 0,
          created_at: '2026-10-17T09:10:01Z',
          updated_at: '2026-10-17T09:10:01Z',
        }
        return jsonResponse(
          reviewSession({
            status: 'awaiting_answer',
            item_count: 2,
            items: [feedbackItem, second],
            current_item: second,
            next_action: 'answer',
            version: 6,
          }),
        )
      },
      [REVIEW_PATHS.answer(ITEM_1)]: (call) => {
        submitted = (call.body as Record<string, unknown>)['request_id'] as string
        return jsonResponse(
          reviewSession({
            status: 'evaluating',
            version: 5,
            items: [
              {
                id: ITEM_1,
                session_id: SESSION_ID,
                ordinal: 1,
                difficulty: 'medium',
                status: 'pending_evaluation',
                question: '合成题目：求一次函数在给定区间的取值。',
                answer: '我的合成答案',
                hint_count: 0,
                created_at: '2026-10-17T09:00:01Z',
                updated_at: '2026-10-17T09:01:00Z',
              },
            ],
            current_item: {
              id: ITEM_1,
              session_id: SESSION_ID,
              ordinal: 1,
              difficulty: 'medium',
              status: 'pending_evaluation',
              question: '合成题目：求一次函数在给定区间的取值。',
              answer: '我的合成答案',
              hint_count: 0,
              created_at: '2026-10-17T09:00:01Z',
              updated_at: '2026-10-17T09:01:00Z',
            },
            active_run: activeRun({
              id: 'run-eval',
              request_id: submitted,
              mode: 'review_evaluate',
              status: 'running',
            }),
            next_action: 'stream',
            next_request_id: submitted,
          }),
          202,
        )
      },
      '/api/v1/agent-runs/': () =>
        sseResponse([
          sseEvent('started', { run_id: 'run-eval', request_id: submitted }),
          sseEvent('delta', { run_id: 'run-eval', request_id: submitted, content: '反馈草稿' }),
          sseEvent('completed', {
            run_id: 'run-eval',
            request_id: submitted,
            content: '合成公开反馈：思路正确。',
            item_ordinal: 1,
            item_difficulty: 'medium',
            result: 'passed',
            session_status: 'awaiting_answer',
            next_action: 'stream_next_question',
            next_request_id: 'review_generate_next_2',
          }),
        ]),
    })

    expect(wrapper.text()).toContain('合成题目：求一次函数在给定区间的取值。')
    const textarea = wrapper.find('textarea')
    expect(textarea.exists()).toBe(true)
    await textarea.setValue('我的合成答案')
    await buttonByText(wrapper, '提交答案并开始评价').trigger('click')
    await flushPromises()
    await flushPromises()

    // 第二题由权威 GET 提供；当前题卡与之前的题列表都能看到第 1 题的公开反馈。
    expect(wrapper.text()).toContain('第二道合成题')
    expect(wrapper.text()).toContain('合成公开反馈：思路正确。')
    // completed 只是运行结束：页面仍显示「等待作答」，不是「整场完成」。
    expect(wrapper.text()).not.toContain('这场复习已完成')
  })

  it('自评需要二次确认，成功后显示整场结论与来源', async () => {
    const { wrapper, stub } = await mountSignedIn(`/app/reviews/sessions/${SESSION_ID}`, {
      [REVIEW_PATHS.session(SESSION_ID)]: () =>
        jsonResponse(awaitingSelfAssessmentSession({ version: 7 })),
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () =>
        jsonResponse(completedSession({ version: 8 })),
    })

    expect(wrapper.text()).toContain('这是**你的自评**')
    await buttonByText(wrapper, '我已掌握').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('确认：我已掌握')
    expect(bodiesOf(stub, `${SESSION_ID}/self-assessment`).length).toBe(0)

    await buttonByText(wrapper, '确认：我已掌握').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('这场复习已完成')
    expect(wrapper.text()).toContain('本人自评')
    expect(bodiesOf(stub, `${SESSION_ID}/self-assessment`)[0]?.body).toEqual({
      self_assessment: 'mastered',
    })
  })

  it('失败场次显示失败，不冒充「复习通过」', async () => {
    const { wrapper } = await mountSignedIn(`/app/reviews/sessions/${SESSION_ID}`, {
      [REVIEW_PATHS.session(SESSION_ID)]: () =>
        jsonResponse(reviewSession({ status: 'failed', next_action: 'completed', version: 9 })),
    })
    expect(wrapper.text()).toContain('这场复习已失败')
    expect(wrapper.text()).not.toContain('这场复习已完成')
  })

  it('已完成评价的题可以打开复习专属追问线程，并复用 D 的面板', async () => {
    const { wrapper, stub } = await mountSignedIn(`/app/reviews/sessions/${SESSION_ID}`, {
      [REVIEW_PATHS.session(SESSION_ID)]: () => jsonResponse(completedSession({ version: 9 })),
      [REVIEW_PATHS.itemSideThreads(SESSION_ID, ITEM_1)]: () => jsonResponse(sideThread(), 201),
      '/side-threads/': (call) =>
        call.url.endsWith('/interactions')
          ? jsonResponse({
              items: [],
              limit: 20,
              offset: 0,
              total: 0,
              has_more: false,
            })
          : jsonResponse(sideThread()),
    })

    await buttonByText(wrapper, '针对这道题追问…').trigger('click')
    await flushPromises()
    await flushPromises()

    const created = bodiesOf(stub, REVIEW_PATHS.itemSideThreads(SESSION_ID, ITEM_1))
    expect(created).toHaveLength(1)
    expect(created[0]?.method).toBe('POST')
    expect(created[0]?.hasBody).toBe(false)
    expect(wrapper.text()).toContain('围绕这条回答追问')
  })
})
