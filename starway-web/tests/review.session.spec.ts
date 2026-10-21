import { describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'

import { REVIEW_PATHS } from '@/api/review/reviewApi'
import { createReviewSessionStore } from '@/review/sessionStore'

import { courseHarness } from './helpers/courseFixtures'
import { createDeferred, errorResponse, jsonResponse, sseResponse } from './helpers/fetchStub'
import type { RecordedCall, StubResponse } from './helpers/fetchStub'
import {
  answeredSession,
  firstItemOf,
  awaitingSelfAssessmentSession,
  completedSession,
  evaluatedSession,
  ITEM_1,
  pendingSession,
  reviewSession,
  retryableFailedSession,
  REQUEST_ID,
  RUN_ID,
  SESSION_ID,
  sseEvent,
} from './helpers/reviewFixtures'

function bodyOf(call: RecordedCall | undefined): Record<string, unknown> {
  return (call?.body ?? {}) as Record<string, unknown>
}

function streamCall(
  stub: Awaited<ReturnType<typeof courseHarness>>['stub'],
  requestId: string,
): RecordedCall | undefined {
  return stub.calls.find(
    (call) => call.method === 'POST' && call.url === REVIEW_PATHS.stream(requestId),
  )
}

function completedFrames(requestId: string, runId: string): string[] {
  return [
    sseEvent('started', { run_id: runId, request_id: requestId }),
    sseEvent('progress', { run_id: runId, request_id: requestId, stage: 'planning' }),
    sseEvent('delta', { run_id: runId, request_id: requestId, content: '公开反馈前半' }),
    sseEvent('delta', { run_id: runId, request_id: requestId, content: '，后半。' }),
    sseEvent('completed', {
      run_id: runId,
      request_id: requestId,
      content: '公开反馈前半，后半。',
      item_ordinal: 1,
      item_difficulty: 'medium',
      result: 'passed',
      session_status: 'awaiting_answer',
      next_action: 'stream_next_question',
      next_request_id: 'review_generate_next_2',
    }),
  ]
}

describe('场次：作答 → 评价 → 下一题', () => {
  it('提交答案后自动接收评价流，再用权威 GET 统一题面与反馈', async () => {
    let reads = 0
    let submitted = ''
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(reviewSession({ version: 4 }))
        }
        return jsonResponse(evaluatedSession({ version: 6 }))
      },
      [REVIEW_PATHS.answer(ITEM_1)]: (call) => {
        submitted = bodyOf(call)['request_id'] as string
        return jsonResponse(
          answeredSession({
            version: 5,
            active_run: {
              id: 'run-eval',
              request_id: submitted,
              mode: 'review_evaluate',
              status: 'running',
              created_at: '2026-10-17T09:01:00Z',
              updated_at: '2026-10-17T09:01:00Z',
            },
            next_action: 'stream',
            next_request_id: submitted,
          }),
          202,
        )
      },
      ['/api/v1/agent-runs/']: (call) =>
        call.url.endsWith('/stream')
          ? sseResponse(completedFrames(submitted, 'run-eval'))
          : errorResponse(404, 'unplanned', ''),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '  我的合成答案  '
    await store.submitAnswer()

    const post = stub.calls.find((call) => call.url === REVIEW_PATHS.answer(ITEM_1))
    // 发出去的是 trim 后的文本（与服务端存储口径一致）。
    expect(bodyOf(post)).toEqual({ request_id: submitted, answer: '我的合成答案' })
    expect(submitted.startsWith('review_answer_')).toBe(true)

    // 评价流被订阅一次，且草稿文本只累积一次。
    expect(streamCall(stub, submitted)).toBeDefined()
    expect(store.state.stream.draft).toBe('公开反馈前半，后半。')
    expect(store.state.stream.finalText).toBe('公开反馈前半，后半。')
    expect(store.state.stream.completed?.nextRequestId).toBe('review_generate_next_2')

    // 权威 GET 已经把场次统一到下一题；正式题面来自 GET，不是 delta。
    expect(reads).toBe(2)
    expect(store.state.session?.currentItem?.id).toBe('i0000000-0000-4000-8000-000000000002')
    expect(store.state.session?.currentItem?.question).toBe('第二道合成题')
    expect(store.state.session?.items[0]?.feedback).toBe('合成公开反馈：思路正确。')
    expect(store.state.draftAnswer).toBe('')
    expect(store.state.unresolved).toBeNull()
    store.dispose()
  })

  it('回执里的答案不是这一份 → 不接纳，并在核对时明确「另一份答案」', async () => {
    let reads = 0
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(reviewSession({ version: 4 }))
        }
        return jsonResponse(
          answeredSession({
            version: 5,
            items: [
              {
                ...firstItemOf(answeredSession()),
                answer: '别人的答案',
              },
            ],
            current_item: {
              ...firstItemOf(answeredSession()),
              answer: '别人的答案',
            },
            active_run: undefined,
            next_request_id: undefined,
            next_action: 'answer',
          }),
        )
      },
      [REVIEW_PATHS.answer(ITEM_1)]: () =>
        jsonResponse(
          answeredSession({
            version: 5,
            items: [{ ...firstItemOf(answeredSession()), answer: '别人的答案' }],
            current_item: { ...firstItemOf(answeredSession()), answer: '别人的答案' },
            active_run: undefined,
            next_request_id: undefined,
            next_action: 'answer',
          }),
          202,
        ),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '我的合成答案'
    await store.submitAnswer()

    expect(store.state.actionError).toContain('对不上')
    expect(store.state.unresolved?.kind).toBe('answer')
    expect(store.state.reconcileNotice).toContain('另一份')
    expect(store.state.actionNotice).not.toContain('已提交')
    // 没有打开任何评价流。
    expect(stub.calls.filter((call) => call.url.includes('/agent-runs/'))).toHaveLength(0)
    store.dispose()
  })

  it('409「已经提交过」也先核对：保存的是这一份才结算', async () => {
    let reads = 0
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(reviewSession({ version: 4 }))
        }
        return jsonResponse(
          answeredSession({
            version: 5,
            items: [firstItemOf(answeredSession())],
            current_item: firstItemOf(answeredSession()),
            active_run: undefined,
            next_request_id: undefined,
            next_action: 'answer',
          }),
        )
      },
      [REVIEW_PATHS.answer(ITEM_1)]: () => errorResponse(409, 'review_answer_conflict', ''),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '我的合成答案'
    await store.submitAnswer()

    expect(store.state.actionError).toContain('已经提交过正式答案')
    expect(store.state.unresolved).toBeNull()
    expect(store.state.actionNotice).toContain('保存的就是这份答案')
    store.dispose()
  })

  it('双击只发一次作答（操作票据在途互斥）', async () => {
    const gate = createDeferred<StubResponse>()
    let posts = 0
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => jsonResponse(reviewSession({ version: 4 })),
      [REVIEW_PATHS.answer(ITEM_1)]: () => {
        posts += 1
        return gate.promise
      },
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '我的合成答案'
    const first = store.submitAnswer()
    await flushPromises()
    const second = store.submitAnswer()
    await flushPromises()
    expect(posts).toBe(1)

    gate.resolve(
      jsonResponse(
        answeredSession({
          version: 5,
          active_run: undefined,
          next_request_id: undefined,
          next_action: 'answer',
        }),
        202,
      ),
    )
    await Promise.all([first, second])
    store.dispose()
  })

  it('晚回的作答回执只清本次草稿快照，不清用户后来输入的新草稿', async () => {
    const gate = createDeferred<StubResponse>()
    let submitted = ''
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => jsonResponse(reviewSession({ version: 4 })),
      [REVIEW_PATHS.answer(ITEM_1)]: (call) => {
        submitted = bodyOf(call)['request_id'] as string
        return gate.promise
      },
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '答案A'
    const pending = store.submitAnswer()
    await flushPromises()
    // 发送期间用户又写了新内容（例如为下一题准备）。
    store.state.draftAnswer = '新草稿'
    gate.resolve(
      jsonResponse(
        answeredSession({
          version: 5,
          active_run: undefined,
          next_request_id: undefined,
          next_action: 'answer',
        }),
        202,
      ),
    )
    await pending
    expect(store.state.draftAnswer).toBe('新草稿')
    // 回执里没有本编号的评价运行：不擅自接收别的运行。
    expect(submitted).not.toBe('')
    expect(store.state.stream.active).toBe(false)
    store.dispose()
  })
})

describe('场次：自评、取消与重试', () => {
  it('自评成功只认「completed + self_assessment + 对应结论」', async () => {
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () =>
        jsonResponse(awaitingSelfAssessmentSession({ version: 7 })),
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () =>
        jsonResponse(completedSession({ version: 8 })),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.assess('mastered')

    const post = stub.calls.find((call) => call.url === REVIEW_PATHS.selfAssessment(SESSION_ID))
    expect(bodyOf(post)).toEqual({ self_assessment: 'mastered' })
    expect(store.state.session?.status).toBe('completed')
    expect(store.state.session?.resultSource).toBe('self_assessment')
    expect(store.state.unresolved).toBeNull()
    store.dispose()
  })

  it('自评回执结论文不对 → 未确认，不显示成功', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () =>
        jsonResponse(awaitingSelfAssessmentSession({ version: 7 })),
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () =>
        // 选的是 needs_review，回执却是 passed。
        jsonResponse(completedSession({ version: 8 })),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.assess('needs_review')
    expect(store.state.unresolved?.kind).toBe('self-assessment')
    expect(store.state.actionNotice).not.toContain('已记录')
    store.dispose()
  })

  it('未知自评：只用 GET 核对，明确已写入才结算，不自动重发', async () => {
    let reads = 0
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(awaitingSelfAssessmentSession({ version: 7 }))
        }
        return jsonResponse(completedSession({ version: 8 }))
      },
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () => errorResponse(500, 'internal_error', ''),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.assess('mastered')

    expect(
      stub.calls.filter((call) => call.url === REVIEW_PATHS.selfAssessment(SESSION_ID)),
    ).toHaveLength(1)
    expect(store.state.unresolved).toBeNull()
    expect(store.state.actionNotice).toContain('自评已经写入')
    store.dispose()
  })

  it('取消：200 cancelled 才算；未知时核对到 cancelled 才结算', async () => {
    let cancelFails = true
    let reads = 0
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (cancelFails || reads === 1) {
          return jsonResponse(reviewSession({ version: 4 }))
        }
        return jsonResponse(reviewSession({ status: 'cancelled', version: 9 }))
      },
      [REVIEW_PATHS.cancel(SESSION_ID)]: () =>
        cancelFails
          ? errorResponse(500, 'internal_error', '')
          : jsonResponse(reviewSession({ status: 'cancelled', version: 9 })),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.cancelSession()
    expect(store.state.unresolved?.kind).toBe('cancel')
    expect(stub.calls.filter((call) => call.url === REVIEW_PATHS.cancel(SESSION_ID))).toHaveLength(
      1,
    )

    cancelFails = false
    await store.reconcile()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.session?.status).toBe('cancelled')
    store.dispose()
  })

  it('刷新后场次可重试但没有失败父编号时，重试被禁用', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () =>
        jsonResponse(retryableFailedSession({ version: 8 })),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    expect(store.state.session?.status).toBe('retryable_failed')
    expect(store.state.session?.nextAction).toBe('retry')
    expect(store.hasVerifiedFailure).toBe(false)
    expect(store.canRetry).toBe(false)
    store.dispose()
  })

  it('本页收过 retryable 错误后，用父编号 + 新子编号显式重试', async () => {
    let reads = 0
    let submittedChild = ''
    const { session, stub } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(pendingSession({ version: 4 }))
        }
        if (reads === 2) {
          return jsonResponse(retryableFailedSession({ version: 8 }))
        }
        if (reads === 3) {
          return jsonResponse(
            reviewSession({
              version: 9,
              active_run: {
                id: 'run-retry',
                request_id: submittedChild,
                mode: 'review_generate',
                status: 'pending',
                created_at: '2026-10-17T09:02:00Z',
                updated_at: '2026-10-17T09:02:00Z',
              },
              next_action: 'stream',
              next_request_id: submittedChild,
            }),
          )
        }
        return jsonResponse(reviewSession({ version: 10 }))
      },
      ['/api/v1/agent-runs/']: (call) => {
        if (call.url.endsWith('/stream')) {
          const requestId = decodeURIComponent(call.url.split('/agent-runs/')[1] ?? '').replace(
            /\/stream$/,
            '',
          )
          if (requestId === REQUEST_ID) {
            return sseResponse([
              sseEvent('started', { run_id: RUN_ID, request_id: REQUEST_ID }),
              sseEvent('error', {
                run_id: RUN_ID,
                request_id: REQUEST_ID,
                code: 'review_timeout',
                message: '复习模型响应超时',
                retryable: true,
                session_status: 'retryable_failed',
              }),
            ])
          }
          return sseResponse([
            sseEvent('started', { run_id: 'run-retry', request_id: requestId }),
            sseEvent('completed', {
              run_id: 'run-retry',
              request_id: requestId,
              content: '重试后的合成题面',
              item_ordinal: 1,
              item_difficulty: 'medium',
              session_status: 'awaiting_answer',
              next_action: 'answer',
            }),
          ])
        }
        // review-retries
        submittedChild = bodyOf(call)['request_id'] as string
        return jsonResponse(
          reviewSession({
            version: 9,
            active_run: {
              id: 'run-retry',
              request_id: submittedChild,
              mode: 'review_generate',
              status: 'pending',
              created_at: '2026-10-17T09:02:00Z',
              updated_at: '2026-10-17T09:02:00Z',
            },
            next_action: 'stream',
            next_request_id: submittedChild,
          }),
          202,
        )
      },
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    // 显式接收当前活跃运行（不是自动开始的）。
    await store.continueStream()
    expect(store.state.stream.errorCode).toBe('review_timeout')
    expect(store.state.failedRun?.requestId).toBe(REQUEST_ID)
    expect(store.state.session?.status).toBe('retryable_failed')
    expect(store.canRetry).toBe(true)

    await store.retryFailedRun()
    const retryPost = stub.calls.find((call) => call.url === REVIEW_PATHS.retry(REQUEST_ID))
    expect(bodyOf(retryPost)['request_id']).toBe(submittedChild)
    expect(submittedChild).not.toBe(REQUEST_ID)
    expect(submittedChild.startsWith('review_retry_')).toBe(true)
    // 重试后的新子运行也被接收（最终 GET 回到等待作答）。
    expect(store.state.session?.status).toBe('awaiting_answer')
    store.dispose()
  })
})

describe('场次：读写顺序与身份', () => {
  it('写后旧快照不倒灌：版本更低的 GET 不被接纳', async () => {
    let reads = 0
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        if (reads === 1) {
          return jsonResponse(awaitingSelfAssessmentSession({ version: 7 }))
        }
        // 之后的刷新返回更旧的快照。
        return jsonResponse(reviewSession({ version: 4 }))
      },
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () =>
        jsonResponse(completedSession({ version: 8 })),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.assess('mastered')
    expect(store.state.session?.version).toBe(8)

    await store.refresh()
    expect(store.state.session?.version).toBe(8)
    expect(store.state.ready).toBe(false)
    expect(store.state.notice).toContain('早于')
    store.dispose()
  })

  it('换身份清空私有状态与未确认意图，新身份可继续读取', async () => {
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () =>
        jsonResponse(awaitingSelfAssessmentSession({ version: 7 })),
      [REVIEW_PATHS.selfAssessment(SESSION_ID)]: () => errorResponse(500, 'internal_error', ''),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    await store.assess('mastered')
    expect(store.state.unresolved).not.toBeNull()

    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    expect(store.state.session).toBeNull()
    expect(store.state.unresolved).toBeNull()
    expect(store.state.loaded).toBe(false)

    await store.load()
    expect(store.state.session?.status).toBe('awaiting_self_assessment')
    store.dispose()
  })

  it('账号 A→B：A 的慢读取回来后不得写入 B 的场次状态', async () => {
    const gate = createDeferred<StubResponse>()
    let reads = 0
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => {
        reads += 1
        return reads === 1 ? gate.promise : jsonResponse(reviewSession({ version: 50 }))
      },
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    const pending = store.load()
    await flushPromises()

    // 切换账号（认证代次推进）：旧作用域被作废。
    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    gate.resolve(jsonResponse(reviewSession({ version: 4 })))
    await pending

    expect(store.state.session).toBeNull()
    expect(store.state.loaded).toBe(false)

    // 新身份下仍可正常读取。
    await store.load()
    expect(store.state.session?.version).toBe(50)
    store.dispose()
  })

  it('账号 A→B：A 的晚到作答回执不修改 B 的未确认状态', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => jsonResponse(reviewSession({ version: 4 })),
      [REVIEW_PATHS.answer(ITEM_1)]: () => gate.promise,
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    store.state.draftAnswer = '我的合成答案'
    const pending = store.submitAnswer()
    await flushPromises()

    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    gate.resolve(jsonResponse(answeredSession({ version: 5 }), 202))
    await pending

    expect(store.state.unresolved).toBeNull()
    expect(store.state.session).toBeNull()
    store.dispose()
  })

  it('未知下一步时 store 不擅自发起任何动作', async () => {
    let posts = 0
    const unknown = reviewSession()
    delete unknown['next_action']
    const { session } = await courseHarness('student', {
      [REVIEW_PATHS.session(SESSION_ID)]: () => jsonResponse(unknown),
    })
    const store = createReviewSessionStore(session, SESSION_ID)
    await store.load()
    expect(store.state.session?.nextAction).toBeNull()
    expect(store.canAnswer).toBe(false)
    expect(store.canContinueStream).toBe(false)
    expect(store.canSelfAssess).toBe(false)
    expect(posts).toBe(0)
    store.dispose()
  })
})
