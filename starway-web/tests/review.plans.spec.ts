import { afterEach, describe, expect, it, vi } from 'vitest'

import type { RecordedCall } from './helpers/fetchStub'
import { errorResponse, jsonResponse } from './helpers/fetchStub'
import { courseHarness } from './helpers/courseFixtures'
import {
  activeRun,
  duePage,
  PLAN_ID,
  reviewPlan,
  reviewPlanPage,
  reviewSession,
  sessionSummary,
  sessionSummaryPage,
} from './helpers/reviewFixtures'
import { REVIEW_PATHS } from '@/api/review/reviewApi'
import { createOverviewStore } from '@/review/overviewStore'
import { createPlanStore } from '@/review/planStore'

afterEach(() => {
  vi.useRealTimers()
})

function planCalls(stub: Awaited<ReturnType<typeof courseHarness>>['stub'], fragment: string) {
  return stub.calls.filter((call) => call.url.includes(fragment))
}

function postBody(call: RecordedCall): Record<string, unknown> {
  return call.body as Record<string, unknown>
}

describe('复习首页：待复习与全部计划', () => {
  it('按服务端间隔安排唯一计时器，dispose 后彻底清掉', async () => {
    vi.useFakeTimers()
    let dueCount = 0
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.due]: () => {
        dueCount += 1
        return jsonResponse(duePage([reviewPlan()]))
      },
      [REVIEW_PATHS.plans]: () => jsonResponse(reviewPlanPage([reviewPlan()])),
    })
    const store = createOverviewStore(session)
    await store.load()
    expect(dueCount).toBe(1)
    expect(store.state.pollIntervalSeconds).toBe(600)

    await vi.advanceTimersByTimeAsync(600_000)
    expect(dueCount).toBe(2)

    store.dispose()
    await vi.advanceTimersByTimeAsync(1_800_000)
    expect(dueCount).toBe(2)
    expect(planCalls(stub, REVIEW_PATHS.plans)).toHaveLength(1)
  })

  it('全部计划不带 status；active/paused 才带；翻页失败不推进行号', async () => {
    const urls: string[] = []
    let failSecond = true
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.due]: () => jsonResponse(duePage([])),
      [REVIEW_PATHS.plans]: (call) => {
        urls.push(call.url)
        const offset = Number(/offset=(\d+)/.exec(call.url)?.[1] ?? 0)
        if (offset === 20 && failSecond) {
          return errorResponse(500, 'internal_error', '')
        }
        // 服务端回显的是**本次请求**的 offset；夹具不能固定回 0。
        return jsonResponse(
          reviewPlanPage([reviewPlan()], { limit: 20, offset, total: 41, has_more: true }),
        )
      },
    })
    const store = createOverviewStore(session)
    await store.load()
    expect(urls[0]).not.toContain('status=')

    await store.setPlanStatus('paused')
    expect(urls[urls.length - 1]).toContain('status=paused')
    expect(store.state.planOffset).toBe(0)

    await store.planNext()
    // 第二页读失败：不能把 offset 推到 20。
    expect(store.state.planOffset).toBe(0)
    expect(store.state.planError).not.toBe('')

    failSecond = false
    await store.planNext()
    expect(store.state.planOffset).toBe(20)

    store.dispose()
  })

  it('末页变空：有界回退一页，不显示空白页', async () => {
    const urls: string[] = []
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.due]: () => jsonResponse(duePage([])),
      [REVIEW_PATHS.plans]: (call) => {
        urls.push(call.url)
        const offset = Number(/offset=(\d+)/.exec(call.url)?.[1] ?? 0)
        if (offset === 20) {
          // 计划在这一页之前被删光了：总数 20，但这一页为空。
          return jsonResponse(
            reviewPlanPage([], { limit: 20, offset: 20, total: 20, has_more: false }),
          )
        }
        return jsonResponse(
          reviewPlanPage([reviewPlan()], { limit: 20, offset: 0, total: 20, has_more: true }),
        )
      },
    })
    const store = createOverviewStore(session)
    await store.load()
    await store.planNext()
    // 自动回退：第二次请求 offset=0，最终停留在有效页。
    expect(urls.some((url) => url.includes('offset=20'))).toBe(true)
    expect(store.state.planOffset).toBe(0)
    expect(store.state.planItems).toHaveLength(1)
    store.dispose()
  })
})

describe('计划详情：暂停/恢复/推迟/删除', () => {
  it('暂停成功只认目标状态与不倒退的版本', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
        jsonResponse(reviewPlan({ status: 'paused', version: 4 })),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.pause()
    expect(store.state.plan?.status).toBe('paused')
    expect(store.state.plan?.version).toBe(4)
    expect(store.state.unresolved).toBeNull()
    expect(store.state.actionNotice).toContain('已暂停')
    store.dispose()
  })

  it('回执状态/版本不符 → 未确认，不显示成功', async () => {
    let version = 4
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
        jsonResponse(reviewPlan({ status: 'active', version })),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.pause()
    expect(store.state.plan?.status).toBe('active')
    expect(store.state.unresolved?.kind).toBe('pause')
    expect(store.state.actionError).toContain('对不上')

    // 更旧的版本也不接受。
    version = 1
    store.discardUnresolved()
    await store.pause()
    expect(store.state.unresolved?.kind).toBe('pause')
    store.dispose()
  })

  it('409 是明确拒绝：给真实原因、保留显式重读，不登记未确认', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
        errorResponse(409, 'review_plan_version_conflict', ''),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.pause()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.plan?.status).toBe('active')
    expect(store.state.actionNotice).toContain('重新读取')
    store.dispose()
  })

  it('推迟：只写 snoozed_until，核验的是版本前进 + 该字段出现', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.planAction(PLAN_ID, 'snooze')]: () =>
        jsonResponse(
          reviewPlan({
            version: 4,
            snoozed_until: '2026-10-18T10:00:00Z',
            // 不动排期：next_review_at 保持原值。
          }),
        ),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.snooze()
    expect(store.state.plan?.snoozedUntil).not.toBeNull()
    expect(store.state.plan?.nextReviewAt).toBe('2026-10-17T10:00:00Z')
    expect(store.state.unresolved).toBeNull()
    store.dispose()
  })

  it('未知写：自动核对到目标状态才结算；看不到就保持未确认', async () => {
    let reconcileStatus = 'active'
    let pauseFails = true
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () =>
        jsonResponse(
          reviewPlan({ status: reconcileStatus, version: reconcileStatus === 'paused' ? 4 : 3 }),
        ),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
        pauseFails ? errorResponse(500, 'internal_error', '') : jsonResponse(reviewPlan()),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.pause()
    expect(store.state.unresolved?.kind).toBe('pause')
    expect(store.state.reconcileNotice).toContain('继续保持未确认')

    // 稍后显式核对：读到 paused → 结算。
    reconcileStatus = 'paused'
    pauseFails = false
    await store.reconcile()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.plan?.status).toBe('paused')
    store.dispose()
  })

  it('删除：只有 204 算成功；未知时单计划 404 才确认已删除', async () => {
    let mode: 'ok' | 'unknown' | 'gone' = 'ok'
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: (call) => {
        if (call.method === 'DELETE') {
          return mode === 'ok'
            ? jsonResponse(undefined, 204)
            : errorResponse(500, 'internal_error', '')
        }
        if (mode === 'gone') {
          return errorResponse(404, 'review_plan_not_found', '')
        }
        return jsonResponse(reviewPlan())
      },
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    store.requestDelete()
    // 第一次点「删除计划…」只进入确认态；deletePlan 才发请求。
    expect(store.state.confirmDelete).toBe(true)
    await store.deletePlan()
    expect(store.state.deleted).toBe(true)
    const deletes = stub.calls.filter((call) => call.method === 'DELETE')
    expect(postBody(deletes[0] as RecordedCall)).toEqual({ expected_version: 3 })
    store.dispose()

    mode = 'unknown'
    const second = createPlanStore(session, PLAN_ID)
    await second.load()
    second.requestDelete()
    await second.deletePlan()
    expect(second.state.deleted).toBe(false)
    expect(second.state.unresolved?.kind).toBe('delete')

    mode = 'gone'
    await second.reconcile()
    expect(second.state.deleted).toBe(true)
    expect(second.state.unresolved).toBeNull()
    second.dispose()
  })

  it('写后旧快照不倒灌：版本更低的 GET 不被接纳', async () => {
    let pauseNow = false
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () =>
        jsonResponse(
          reviewPlan({ version: pauseNow ? 4 : 3, status: pauseNow ? 'paused' : 'active' }),
        ),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: () => jsonResponse(sessionSummaryPage([])),
      [REVIEW_PATHS.planAction(PLAN_ID, 'pause')]: () =>
        jsonResponse(reviewPlan({ status: 'paused', version: 4 })),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.pause()
    expect(store.state.plan?.version).toBe(4)
    pauseNow = false
    await store.refresh()
    expect(store.state.plan?.version).toBe(4)
    expect(store.state.ready).toBe(false)
    expect(store.state.actionNotice).toContain('早于')
    store.dispose()
  })
})

describe('开始复习：新建/复用/提前/未知', () => {
  it('新建：请求编号由前端生成，回执的运行编号等于它才算新建', async () => {
    let submitted = ''
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) => {
        if (call.method === 'POST') {
          submitted = postBody(call)['request_id'] as string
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
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.start()
    expect(submitted.startsWith('review_start_')).toBe(true)
    expect(store.state.startOutcome?.reused).toBe(false)
    expect(store.state.actionNotice).toContain('已开始')
    const post = stub.calls.filter(
      (call) => call.method === 'POST' && call.url.includes(REVIEW_PATHS.planSessions(PLAN_ID)),
    )[0]
    expect(postBody(post as RecordedCall)).not.toHaveProperty('allow_early')
    store.dispose()
  })

  it('复用已有场次是合法分支：如实显示「继续已有复习」', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) =>
        call.method === 'POST'
          ? jsonResponse(reviewSession({ status: 'awaiting_answer' }), 202)
          : jsonResponse(sessionSummaryPage([sessionSummary({ status: 'awaiting_answer' })])),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.start()
    expect(store.state.startOutcome?.reused).toBe(true)
    expect(store.state.actionNotice).toContain('继续那一场')
    store.dispose()
  })

  it('已有另一场未结束复习：409 冲突是明确拒绝，不留未确认', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) =>
        call.method === 'POST'
          ? errorResponse(409, 'review_session_conflict', '')
          : jsonResponse(sessionSummaryPage([])),
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.start()
    expect(store.state.startOutcome).toBeNull()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.actionError).toContain('已经有一场未结束的复习')
    expect(store.state.actionNotice).toContain('没有创建新场次')
    store.dispose()
  })

  it('未到期：不自动重发，先给明确确认；确认后才带 allow_early', async () => {
    const bodies: Record<string, unknown>[] = []
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) => {
        if (call.method === 'POST') {
          const body = postBody(call)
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
        }
        return jsonResponse(sessionSummaryPage([]))
      },
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.start()
    expect(store.state.earlyPrompt).toBe(true)
    expect(bodies).toHaveLength(1)

    await store.start({ allowEarly: true })
    expect(bodies).toHaveLength(2)
    expect(bodies[1]?.['allow_early']).toBe(true)
    expect(store.state.earlyPrompt).toBe(false)
    store.dispose()
  })

  it('未知开始：核对历史有进行中场次则结算，但不伪称本次新建', async () => {
    let historyItems: Record<string, unknown>[] = []
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) => {
        if (call.method === 'POST') {
          return errorResponse(503, 'agent_runtime_unavailable', '')
        }
        return jsonResponse(sessionSummaryPage(historyItems))
      },
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.start()
    expect(store.state.unresolved?.kind).toBe('start')
    expect(store.state.reconcileNotice).toContain('不能证明')

    historyItems = [sessionSummary({ status: 'awaiting_answer' })]
    await store.reconcile()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.actionNotice).toContain('无法仅凭历史确认')
    expect(store.state.actionNotice).not.toContain('新建成功')
    store.dispose()
  })

  it('未知开始 + 核对无结果：保留未确认；同号重放严格复用冻结编号', async () => {
    const bodies: Record<string, unknown>[] = []
    let startFails = true
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.plan(PLAN_ID)]: () => jsonResponse(reviewPlan()),
      [REVIEW_PATHS.planSessions(PLAN_ID)]: (call) => {
        if (call.method === 'POST') {
          const body = postBody(call)
          bodies.push(body)
          if (startFails) {
            return errorResponse(503, 'agent_runtime_unavailable', '')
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
        }
        return jsonResponse(sessionSummaryPage([]))
      },
    })
    const store = createPlanStore(session, PLAN_ID)
    await store.load()
    await store.start()
    expect(store.state.unresolved?.kind).toBe('start')
    const frozen = (store.state.unresolved as { requestId: string }).requestId
    expect(bodies).toHaveLength(1)

    startFails = false
    await store.replayStart()
    expect(bodies).toHaveLength(2)
    expect(bodies[1]?.['request_id']).toBe(frozen)
    expect(store.state.unresolved).toBeNull()
    expect(store.state.startOutcome?.reused).toBe(false)
    store.dispose()
  })
})
