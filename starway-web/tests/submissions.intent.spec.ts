import { describe, expect, it } from 'vitest'

import type { SubmissionResult } from '@/api/assignments/parse'
import { parseSubmissionResult } from '@/api/assignments/parse'
import type { AssignmentsApi } from '@/api/assignments/assignmentsApi'
import { ApiError } from '@/api/errors'
import { createSubmissionIntentStore } from '@/submissions/intent'
import { courseHarness } from './helpers/courseFixtures'
import { submissionResult, ASSIGNMENT_ID } from './helpers/courseFixtures'

interface SentCall {
  requestId: string
  expectedSubmissionVersion: number
  content: string | undefined
  files: File[]
  assignmentId: string
}

interface Recorded {
  calls: SentCall[]
  api: Pick<AssignmentsApi, 'submitAssignment'>
}

/**
 * 只实现提交这一个方法：意图层与 api 层的契约就是这四个参数。
 * 脚本函数拿到**刚发出的那次请求事实**，因此可以构造「镜像回执」或故意构造错配回执。
 */
type ScriptStep = (sent: SentCall, studentId: string) => Promise<SubmissionResult>

function recordingApi(script: ScriptStep[], studentId: string): Recorded {
  const calls: SentCall[] = []
  let index = 0
  return {
    calls,
    api: {
      submitAssignment: (assignmentId, intent) => {
        const sent: SentCall = {
          assignmentId,
          requestId: intent.requestId,
          expectedSubmissionVersion: intent.expectedSubmissionVersion,
          content: intent.content,
          files: intent.files,
        }
        calls.push(sent)
        const next = script[index]
        index += 1
        if (next === undefined) {
          return Promise.reject(new Error('测试脚本没有更多响应'))
        }
        return next(sent, studentId)
      },
    },
  }
}

/** 标准成功：回执镜像请求。 */
function accepts(overrides: Record<string, unknown> = {}): ScriptStep {
  return (sent, studentId) => Promise.resolve(mirrorReceipt({ ...sent, studentId }, overrides))
}

/**
 * 用**真实解析器**把夹具变成 SubmissionResult：假回执与线上形状不允许漂移。
 * 回执必须**镜像这一次请求**（编号/作业/账号/嵌套关联都一致），
 * 否则它就该被当成「结果未确认」而不是成功。
 */
function asResult(raw: Record<string, unknown>): SubmissionResult {
  return parseSubmissionResult(raw)
}

interface MirrorInput {
  assignmentId: string
  requestId: string
  studentId: string
}

/** 一次真实形状的成功回执：编号/作业/账号与请求逐项一致。 */
function mirrorReceipt(
  input: MirrorInput,
  overrides: Record<string, unknown> = {},
): SubmissionResult {
  return asResult(
    submissionResult({
      request_id: input.requestId,
      assignment_id: input.assignmentId,
      student_id: input.studentId,
      ...overrides,
    }),
  )
}

const uncertainError = new ApiError({
  reason: 'http',
  status: 503,
  code: 'submission_result_uncertain',
  message: '',
})

const conflictError = new ApiError({
  reason: 'http',
  status: 409,
  code: 'submission_request_conflict',
  message: '',
})

function uuidLike(value: string): boolean {
  return /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(value)
}

describe('提交意图：冻结、幂等与未知恢复', () => {
  it('首次提交传 expected_submission_version=0，成功后采纳权威版本并结束这次意图', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi([accepts()], session.state.user!.id)
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')

    const prepared = store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: '  我的作答  ',
      files: [new File(['a'], 'a.txt', { type: 'text/plain' })],
      expectedSubmissionVersion: 0,
    })
    expect(prepared).toBe(true)
    expect(uuidLike(store.state.intent?.requestId ?? '')).toBe(true)

    await store.submit()

    expect(recorded.calls).toHaveLength(1)
    expect(recorded.calls[0]?.expectedSubmissionVersion).toBe(0)
    // 正文按后端口径去首尾。
    expect(recorded.calls[0]?.content).toBe('我的作答')
    expect(store.state.phase).toBe('succeeded')
    expect(store.state.result?.version).toBe(1)
    expect(store.state.intent).toBeNull()
    expect(store.state.notice).toContain('第 1 次提交')
  })

  it('重复点击只发一次（在途时第二次 submit 直接返回）', async () => {
    const { session } = await courseHarness('student')
    let release: () => void = () => undefined
    const recorded = recordingApi(
      [
        () =>
          new Promise<SubmissionResult>((resolve) => {
            release = () => resolve(asResult(submissionResult()))
          }),
      ],
      session.state.user!.id,
    )
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })

    const first = store.submit()
    const second = store.submit()
    expect(store.state.phase).toBe('submitting')
    release()
    await Promise.all([first, second])

    expect(recorded.calls).toHaveLength(1)
  })

  it('在途编辑不改变已发出的事实：改草稿与换文件都不影响这次提交', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi([accepts()], session.state.user!.id)
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')

    let draftContent = '第一版正文'
    const files = [new File(['a'], 'a.txt', { type: 'text/plain' })]
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: draftContent,
      files,
      expectedSubmissionVersion: 0,
    })

    // 冻结之后用户继续编辑草稿、又换了一个文件。
    draftContent = '编辑后的正文'
    files.length = 0
    files.push(new File(['b'], 'b.txt', { type: 'text/plain' }))

    await store.submit()

    expect(recorded.calls[0]?.content).toBe('第一版正文')
    expect(recorded.calls[0]?.files.map((file) => file.name)).toEqual(['a.txt'])
  })

  it('有序文件在冻结时整组保留（顺序即用户选择顺序）', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi([accepts()], session.state.user!.id)
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [
        new File(['1'], '1.txt', { type: 'text/plain' }),
        new File(['2'], '2.txt', { type: 'text/plain' }),
        new File(['3'], '3.txt', { type: 'text/plain' }),
      ],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    expect(recorded.calls[0]?.files.map((file) => file.name)).toEqual(['1.txt', '2.txt', '3.txt'])
  })

  it('结果不确定时进入待确认：**重放用的是同一个 request_id 与同一份事实**，不新增意图', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi(
      [() => Promise.reject(uncertainError), accepts({ replayed: true })],
      session.state.user!.id,
    )
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    const files = [new File(['a'], 'a.txt', { type: 'text/plain' })]
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: '待确认的正文',
      files,
      expectedSubmissionVersion: 0,
    })

    await store.submit()
    expect(store.state.phase).toBe('uncertain')
    expect(store.state.intent).not.toBeNull()
    const frozenId = store.state.intent?.requestId

    await store.replay()

    expect(recorded.calls).toHaveLength(2)
    // 核心断言：编号没变、正文没变、文件还是那一批、版本没被刷新。
    expect(recorded.calls[1]?.requestId).toBe(frozenId)
    expect(recorded.calls[0]?.requestId).toBe(recorded.calls[1]?.requestId)
    expect(recorded.calls[1]?.content).toBe(recorded.calls[0]?.content)
    expect(recorded.calls[1]?.expectedSubmissionVersion).toBe(
      recorded.calls[0]?.expectedSubmissionVersion,
    )
    expect(recorded.calls[1]?.files[0]).toBe(recorded.calls[0]?.files[0])
    expect(store.state.phase).toBe('succeeded')
    expect(store.state.notice).toContain('重放')
  })

  it('待确认时不允许再冻结一份新意图（不会悄悄多出第二次提交）', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi([() => Promise.reject(uncertainError)], session.state.user!.id)
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    expect(store.state.phase).toBe('uncertain')

    const again = store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: '另一次提交',
      files: [],
      expectedSubmissionVersion: 3,
    })
    expect(again).toBe(false)
    expect(recorded.calls).toHaveLength(1)
    expect(store.state.notice).toContain('还没有确认')
  })

  it('网络失败也算结果不确定（保留意图，不自动重发）', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi(
      [
        () =>
          Promise.reject(new ApiError({ reason: 'network', code: 'network_error', message: '' })),
      ],
      session.state.user!.id,
    )
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    expect(store.state.phase).toBe('uncertain')
    expect(recorded.calls).toHaveLength(1)
  })

  it('同号冲突是明确拒绝：保留冲突事实，不换编号自动重交', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi([() => Promise.reject(conflictError)], session.state.user!.id)
    const store = createSubmissionIntentStore(session, recorded.api, () => '编号已被别的提交用过')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    expect(store.state.phase).toBe('rejected')
    expect(store.state.error).toContain('编号')
    // 没有第二次请求：不换号重交。
    expect(recorded.calls).toHaveLength(1)
    // 意图仍在，用户可以选择显式放弃或重放。
    expect(store.state.intent).not.toBeNull()
  })

  it('显式放弃后不再持有意图（服务端可能仍有记录，以历史为准）', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi([() => Promise.reject(uncertainError)], session.state.user!.id)
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    store.discard()
    expect(store.state.intent).toBeNull()
    expect(store.state.phase).toBe('idle')
    expect(recorded.calls).toHaveLength(1)
  })

  it('换账号之后，旧意图不再属于当前用户：重放零请求且意图作废', async () => {
    const { session, stub } = await courseHarness('student')
    const recorded = recordingApi(
      [() => Promise.reject(uncertainError), accepts({ replayed: true })],
      session.state.user!.id,
    )
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    expect(store.state.phase).toBe('uncertain')

    // 同一代次内模拟身份变化：意图冻结时的账号与现在的账号不再一致。
    await session.logout().catch(() => undefined)

    await store.replay()
    expect(recorded.calls).toHaveLength(1)
    expect(stub.calls.length).toBeGreaterThan(0)
  })

  it('提交成功之后再次 prepare 会用新的编号与**最新的**期望版本', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi(
      [accepts(), accepts({ version: 2, replayed: false })],
      session.state.user!.id,
    )
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: '第一次',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()

    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: '第二次',
      files: [],
      expectedSubmissionVersion: 1,
    })
    await store.submit()

    expect(recorded.calls).toHaveLength(2)
    expect(recorded.calls[1]?.requestId).not.toBe(recorded.calls[0]?.requestId)
    expect(recorded.calls[1]?.expectedSubmissionVersion).toBe(1)
  })

  it('未确认时也不能刷新版本号再冒充原请求（重放永远用冻结的版本）', async () => {
    const { session } = await courseHarness('student')
    const recorded = recordingApi(
      [() => Promise.reject(uncertainError), accepts({ replayed: true })],
      session.state.user!.id,
    )
    const store = createSubmissionIntentStore(session, recorded.api, () => '失败')
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'x',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    // 外部读到权威版本变成 2 之后，重放仍然用冻结的 0。
    await store.replay()
    expect(recorded.calls[1]?.expectedSubmissionVersion).toBe(0)
  })

  it('夹具经真实解析器可用（假回执与线上形状不允许漂移）', () => {
    const result = asResult(submissionResult())
    expect(result.replayed).toBe(false)
    expect(result.attempt.attemptNumber).toBe(1)
    expect(result.latestAttemptNumber).toBe(1)
  })
})
