import { reactive } from 'vue'

import { ApiCode, ApiError } from '@/api/errors'
import type { AssignmentsApi } from '@/api/assignments/assignmentsApi'
import type { SubmissionResult } from '@/api/assignments/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'
// 复用 B 那个**规范 UUID** 生成器：后端要求 8-4-4-4-12 的十六进制文本，
// 这里不能再写第二份「像 UUID 就行」的实现，两份一旦漂移就是隐蔽的 400。
import { newRequestId } from '@/workbench/ids'

/**
 * 学生提交的**意图**与幂等重放。
 *
 * 后端契约（`internal/handler/submission.go`）：
 * - 同一个 `request_id` + 完全相同的正文/原版本/有序原文件 → 200 且 `replayed=true`；
 * - 同一编号但内容指纹不同 → 409 `submission_request_conflict`；
 * - 结果不确定（网络/超时/503 `submission_result_uncertain`）时，
 *   **必须用同一个编号重放**，换新编号等于新的一次提交。
 *
 * 因此这里把「一次意图」冻结成不可变对象：
 * 编号、正文、有序文件引用、期望版本、以及冻结时的账号身份全部锁死。
 * 用户在界面上继续编辑草稿、刷新了版本号，都**不会**改变已经发出去的那一次事实；
 * 重放走的永远是冻结的那一份。
 */

export type SubmissionPhase =
  /** 还没有本次意图。 */
  | 'idle'
  /** 正在发送（防双击）。 */
  | 'submitting'
  /** 权威回执已到（首次 201 或重放 200）。 */
  | 'succeeded'
  /** 结果不确定：保留原意图，等用户显式重放或显式放弃。 */
  | 'uncertain'
  /** 服务端明确拒绝（含同号冲突、版本冲突、校验失败）。 */
  | 'rejected'

export interface SubmissionIntent {
  requestId: string
  assignmentId: string
  /** 去首尾后的正文；`undefined` 表示这一次没有正文。 */
  content: string | undefined
  /** 有序文件；重放必须用这**同一批对象**，不能换成编辑后的草稿。 */
  files: File[]
  expectedSubmissionVersion: number
  /** 冻结时的账号身份：换账号后这个意图不再属于任何人。 */
  ownerId: string
}

export interface SubmissionState {
  phase: SubmissionPhase
  intent: SubmissionIntent | null
  result: SubmissionResult | null
  error: string
  notice: string
}

export interface CreateIntentInput {
  assignmentId: string
  content: string
  files: File[]
  /** 首次提交传 0；重交传最后权威读到的逻辑提交版本。 */
  expectedSubmissionVersion: number
}

export interface SubmissionIntentStore {
  readonly state: SubmissionState
  /** 是否可以发起一次**新的**提交（未确认或有未决意图时不允许）。 */
  readonly canStartNew: boolean
  prepare: (input: CreateIntentInput) => boolean
  submit: () => Promise<void>
  /** 用**同一个编号与同一份事实**重放。 */
  replay: () => Promise<void>
  /** 显式放弃未确认的意图（用户承认可能重复提交的风险）。 */
  discard: () => void
  /**
   * 页面换了作业（同一个组件实例换参数）：把上一份作业的意图与状态整体作废。
   * 服务端可能仍然保存了那一次写，所以提示里要说清楚「以历史记录为准」。
   */
  resetFor: (assignmentId: string) => void
  dispose: () => void
}

/**
 * 失败到底属于哪一类。这三类的处置完全不同，绝不能混成一类「随便再发」：
 *
 * - `uncertain`：**不知道服务端做了什么**（网络、超时、坏载荷、5xx、429、未知结果）。
 *   保留冻结的编号与事实，只允许**同号重放**。
 * - `conflict`：服务端明确拒绝，但冲突的是**这一份冻结事实本身**（同号异内容、版本过期）。
 *   保留意图，必须由用户**显式放弃**才能开始新的提交，绝不自动换号。
 * - `rejected`：服务端明确因**内容/权限/状态**拒绝，没有未知的写入。
 *   冻结的这份事实已经不可能成功 → 释放意图，保留用户的草稿让他改完再发。
 */
type FailureKind = 'uncertain' | 'conflict' | 'rejected'

function classifyFailure(error: unknown): FailureKind {
  if (!(error instanceof ApiError)) {
    return 'uncertain'
  }
  if (error.reason === 'network' || error.reason === 'timeout' || error.reason === 'aborted') {
    return 'uncertain'
  }
  if (
    error.code === ApiCode.malformedResponse ||
    error.code === ApiCode.submissionResultUncertain
  ) {
    // 2xx 却读不懂、或服务端自己说结果未知：都不证明写入没发生。
    return 'uncertain'
  }
  if (
    error.code === ApiCode.submissionRequestConflict ||
    error.code === ApiCode.submissionVersionConflict
  ) {
    return 'conflict'
  }
  if (error.status === 401 || error.status === 429 || error.status >= 500) {
    return 'uncertain'
  }
  if (error.status === 0) {
    return 'uncertain'
  }
  return 'rejected'
}

export function createSubmissionIntentStore(
  session: SessionStore,
  api: Pick<AssignmentsApi, 'submitAssignment'>,
  describeError: (error: unknown) => string,
): SubmissionIntentStore {
  const scope: RequestScope = session.createScope()
  const state = reactive<SubmissionState>({
    phase: 'idle',
    intent: null,
    result: null,
    error: '',
    notice: '',
  })
  let disposed = false
  /** 在途标记：任何一次网络往返都只能有一个。 */
  let inFlight = false
  /** 这个 store 当前服务的是哪个作业；页面换参数时必须同步换掉。 */
  let resourceId = ''

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  function currentOwnerId(): string | null {
    const user = session.state.user
    return user === null ? null : `${user.id}`
  }

  function ownerMatches(intent: SubmissionIntent): boolean {
    const owner = currentOwnerId()
    return owner !== null && owner === intent.ownerId
  }

  /**
   * 冻结一次**新**意图。已经有未确认的意图时**拒绝**再冻结 ——
   * 这是「未知结果不新增意图」的第一道门。
   */
  function prepare(input: CreateIntentInput): boolean {
    if (!isCurrent()) {
      return false
    }
    if (state.phase === 'uncertain' || state.intent !== null) {
      state.notice = '上一次提交的结果还没有确认。请先重放那次提交，或显式放弃它，再发起新的提交。'
      return false
    }
    const ownerId = currentOwnerId()
    if (ownerId === null) {
      state.notice = '当前登录状态不可用，请重新登录后再提交。'
      return false
    }
    const trimmed = input.content.trim()
    state.intent = {
      requestId: newRequestId(),
      assignmentId: input.assignmentId,
      // 冻结的就是这一份正文：之后编辑草稿也不会改变它。
      content: trimmed === '' ? undefined : trimmed,
      // 保留**有序**引用：重放要用原文件，不是当前草稿。
      files: [...input.files],
      expectedSubmissionVersion: input.expectedSubmissionVersion,
      ownerId,
    }
    state.phase = 'idle'
    state.result = null
    state.error = ''
    state.notice = ''
    return true
  }

  /**
   * 回执是不是**这一次意图**的回执。
   * 只有编号、作业、账号、以及嵌套的提交关联全都对上，才允许把它当成成功：
   * 一个对不上的 2xx 既不证明这次写成功了，也不能用来清掉还在待确认的原意图。
   */
  function receiptMatches(intent: SubmissionIntent, result: SubmissionResult): boolean {
    const owner = currentOwnerId()
    return (
      result.requestId === intent.requestId &&
      result.assignmentId === intent.assignmentId &&
      owner !== null &&
      result.studentId === owner &&
      result.attempt.submissionId === result.id &&
      result.attempt.attemptNumber === result.latestAttemptNumber
    )
  }

  async function send(intent: SubmissionIntent): Promise<void> {
    if (!isCurrent() || inFlight) {
      return
    }
    if (!ownerMatches(intent) || (resourceId !== '' && intent.assignmentId !== resourceId)) {
      // 账号换了、或者页面已经切到别的作业：这份意图不属于当前页面，绝不能拿它去写。
      state.notice = '当前页面或登录账号已经变化，这次提交已作废。'
      state.intent = null
      state.phase = 'idle'
      return
    }
    inFlight = true
    state.phase = 'submitting'
    state.error = ''
    state.notice = ''
    try {
      const result = await api.submitAssignment(
        intent.assignmentId,
        {
          requestId: intent.requestId,
          expectedSubmissionVersion: intent.expectedSubmissionVersion,
          content: intent.content,
          files: intent.files,
        },
        scope,
      )
      if (!isCurrent() || (resourceId !== '' && intent.assignmentId !== resourceId)) {
        return
      }
      if (!receiptMatches(intent, result)) {
        // 回执对不上原意图：这是「结果未确认」，不是成功。
        state.phase = 'uncertain'
        state.notice =
          '服务端回执与这次提交的编号/作业/账号不一致，已按「结果未确认」处理：请用同一编号重放，或先看历史记录核对。'
        return
      }
      state.result = result
      state.phase = 'succeeded'
      // 权威回执到了：这一次意图结束，**下一次**提交是新的编号与新版本。
      state.intent = null
      state.notice = result.replayed
        ? `服务端确认这是一次重放（第 ${result.latestAttemptNumber} 次提交）。`
        : `提交成功（第 ${result.latestAttemptNumber} 次提交）。`
    } catch (error) {
      if (!isCurrent() || (resourceId !== '' && intent.assignmentId !== resourceId)) {
        return
      }
      state.error = describeError(error)
      const kind = classifyFailure(error)
      if (kind === 'uncertain') {
        // 结果未知：保留原意图与文件，**不**自动重发，也不换编号。
        state.phase = 'uncertain'
        state.notice =
          '提交结果暂时无法确认。可以重放这次提交（同一编号、同一份内容），或先看历史记录。'
      } else if (kind === 'conflict') {
        // 冲突的是这一份冻结事实本身：保留意图，必须显式放弃才能开始新的提交。
        state.phase = 'rejected'
        state.notice =
          '这次提交被服务端拒绝（编号与内容冲突，或版本已变化）。草稿保留在输入框里：可以先显式放弃这次提交，再按最新版本重新发一次。'
      } else {
        // 明确的校验类拒绝：冻结的这份内容已经不可能成功，释放意图让用户改完再发。
        state.phase = 'rejected'
        state.intent = null
        state.notice = '这次提交被明确拒绝，内容没有写入。请按上面的原因修正后再提交一次。'
      }
    } finally {
      inFlight = false
    }
  }

  async function submit(): Promise<void> {
    const intent = state.intent
    if (intent === null || state.phase === 'submitting') {
      return
    }
    await send(intent)
  }

  /**
   * 同号重放：用的是冻结的那一份（同一个 request_id、同一份正文、
   * 同一批有序文件、同一个 expected_submission_version），**不新建意图**。
   */
  async function replay(): Promise<void> {
    const intent = state.intent
    if (intent === null || state.phase === 'submitting' || inFlight) {
      return
    }
    // 版本号刻意不刷新：刷新后就冒充不了原请求了（会变成「另一份提交」）。
    await send(intent)
  }

  function discard(): void {
    if (!isCurrent()) {
      return
    }
    state.intent = null
    state.phase = 'idle'
    state.result = null
    state.error = ''
    state.notice = '已放弃这次未确认的提交。服务端可能仍然保存了它，请以历史记录为准。'
  }

  /**
   * 页面换了作业：上一份作业的意图与结果都不再属于当前页面。
   * 冻结的写**不会**被自动重发；服务端可能仍然保存了它，所以说明里点明「以历史记录为准」。
   */
  function resetFor(assignmentId: string): void {
    if (assignmentId === resourceId) {
      return
    }
    const hadPending = state.intent !== null
    resourceId = assignmentId
    state.intent = null
    state.result = null
    state.error = ''
    state.phase = 'idle'
    state.notice = hadPending
      ? '已切换到另一份作业：上一份作业里未确认的提交已从本页作废。服务端可能仍保存了它，请以那份作业的历史记录为准。'
      : ''
  }

  function dispose(): void {
    disposed = true
    scope.dispose()
  }

  return {
    state,
    get canStartNew(): boolean {
      return state.phase !== 'submitting' && state.phase !== 'uncertain' && state.intent === null
    },
    prepare,
    submit,
    replay,
    discard,
    resetFor,
    dispose,
  }
}
