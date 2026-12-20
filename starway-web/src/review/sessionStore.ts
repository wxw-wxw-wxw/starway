import { computed, reactive, watch } from 'vue'

import { ApiCode, ApiError, isUnconfirmedFailure, messageForApiError } from '@/api/errors'
import { MAX_REVIEW_ANSWER_CHARS } from '@/api/review/enums'
import type { ReviewRunMode, ReviewStage, SelfAssessment } from '@/api/review/enums'
import type { ReviewItem, ReviewSession } from '@/api/review/parse'
import { createReviewApi } from '@/api/review/reviewApi'
import type { SideThread } from '@/api/side/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  clearReviewIntent,
  loadReviewIntent,
  nextReviewOpId,
  reviewIntentsEpoch,
  saveReviewIntent,
} from './pendingIntents'
import { newReviewRequestId } from './requestId'
import { ReviewStreamAccumulator, readReviewStream } from './reviewStream'
import type { ReviewStreamEvent } from './reviewStream'

/**
 * 一场复习的完整闭环：权威场次、作答、自评、取消、重试、流与追问入口。
 *
 * 真实契约要点（后端源码核对过）：
 * - 场次 DTO 的 `next_action` 是**服务端**的下一步；`completed` 只表示**这条运行**结束，
 *   整场是否结束必须再看场次 status（失败/取消不能显示成「复习通过」）；
 * - `stream_next_question` 只出现在 SSE completed 帧，`next_request_id` 由服务端生成，
 *   前端**不生成**下一题编号，也不再次 POST 开始；
 * - 一道题只有一次正式答案：重复提交是 409 `review_answer_conflict`，不是成功；
 * - 自评/取消没有幂等号：未知时只 GET 核对，不自动再 POST；
 * - 重试只在「可核验的失败父请求」上开放；整页刷新后若无法用公开事实定位父编号，
 *   就明确禁用并解释限制，不猜编号。
 */

export interface FailedRunFact {
  sessionId: string
  identity: number
  requestId: string
  runId: string | null
  mode: ReviewRunMode
  retryable: boolean
}

export interface UnresolvedAnswer {
  kind: 'answer'
  identity: number
  sessionId: string
  itemId: string
  requestId: string
  /** 冻结的学生答案（trim 后；与服务端存储口径一致）。 */
  answer: string
  baseVersion: number
  at: number
}

export interface UnresolvedRetry {
  kind: 'retry'
  identity: number
  sessionId: string
  parentRequestId: string
  /** 冻结的父运行模式：重放回执里的子运行必须与它一致。 */
  parentMode: ReviewRunMode
  requestId: string
  baseVersion: number
  at: number
}

export interface UnresolvedNoReplay {
  kind: 'self-assessment' | 'cancel'
  identity: number
  sessionId: string
  /** self-assessment 的具体选择（用于核对是否已经生效）。 */
  decision?: SelfAssessment
  baseVersion: number
  at: number
}

export type UnresolvedSessionIntent = UnresolvedAnswer | UnresolvedRetry | UnresolvedNoReplay

export interface SessionStreamState {
  active: boolean
  requestId: string | null
  runId: string | null
  mode: ReviewRunMode | null
  stage: ReviewStage | null
  draft: string
  /** 本次运行 completed 帧里的公开文本（尚未与权威场次统一）。 */
  finalText: string | null
  /** 本次运行 completed 的完整公开事实。 */
  completed: Extract<ReviewStreamEvent, { kind: 'completed' }> | null
  errorCode: string
  errorMessage: string
  notice: string
  /** 读取层（协议/超时/网络）的错误；不是运行失败结论。 */
  readError: string
}

export interface ReviewSessionState {
  identity: number
  sessionId: string
  session: ReviewSession | null
  loading: boolean
  loaded: boolean
  /** 当前 session 是否属于**已被接纳**的读取（写按钮据此开放）。 */
  ready: boolean
  error: string
  notice: string

  action: '' | 'answer' | 'self-assessment' | 'cancel' | 'retry'
  actionError: string
  actionNotice: string

  draftAnswer: string

  stream: SessionStreamState
  /** 可核验的失败父请求（来自本会话收到的流；跨页面挂载保留）。 */
  failedRun: FailedRunFact | null
  /** 在途/未知结果的写或重试（与页面提示分开；生命周期跨页面挂载）。 */
  unresolved: UnresolvedSessionIntent | null
  /** 这份登记的阶段：请求未回 / 结果未知。 */
  intentPhase: '' | 'inflight' | 'unresolved'
  reconcileNotice: string

  sideItemId: string
  sideBusy: boolean
  sideThread: SideThread | null
  sideCreated: boolean
  sideError: string
  sideNotice: string
}

export interface SessionStoreView {
  readonly state: ReviewSessionState
  readonly canAnswer: boolean
  readonly canSelfAssess: boolean
  readonly canCancel: boolean
  readonly canRetry: boolean
  readonly canContinueStream: boolean
  readonly hasVerifiedFailure: boolean
  load: () => Promise<void>
  refresh: () => Promise<void>
  submitAnswer: () => Promise<void>
  assess: (decision: SelfAssessment) => Promise<void>
  cancelSession: () => Promise<void>
  retryFailedRun: () => Promise<void>
  continueStream: () => Promise<void>
  replayAnswer: () => Promise<void>
  /** 同号重放这次重试：父编号、子编号与模式都沿用冻结事实。 */
  replayRetry: () => Promise<void>
  reconcile: () => Promise<void>
  discardUnresolved: () => void
  stopReading: () => void
  openSideThread: (itemId: string) => Promise<void>
  clearSideThread: () => void
  clearMessages: () => void
  dispose: () => void
}

interface LoadTicket {
  identity: number
  epoch: number
  scope: RequestScope
}

interface WriteTicket {
  /** 跨页面稳定的认证所有权（不是页面局部 identity）。 */
  authEpoch: number
  scope: RequestScope
  sessionId: string
  planId: string | null
  kind: 'answer' | 'self-assessment' | 'cancel' | 'retry'
}

interface IntentOwner {
  authEpoch: number
  opId: number
}

interface StreamTicket {
  identity: number
  pageScope: RequestScope
  streamScope: RequestScope
  sessionId: string
  requestId: string
  runId: string | null
  mode: ReviewRunMode | null
}

function emptyStream(): SessionStreamState {
  return {
    active: false,
    requestId: null,
    runId: null,
    mode: null,
    stage: null,
    draft: '',
    finalText: null,
    completed: null,
    errorCode: '',
    errorMessage: '',
    notice: '',
    readError: '',
  }
}

/** 复习流错误码的本地文案（不直接渲染服务端 message）。 */
export function reviewStreamErrorMessage(code: string): string {
  switch (code) {
    case 'review_model_unavailable':
      return '复习模型暂时不可用，可以稍后重试这次运行。'
    case 'review_timeout':
      return '复习模型响应超时，可以显式重试这次运行。'
    case 'runtime_protocol_error':
      return 'AI 服务返回了无效响应，可以重试这次运行。'
    case 'review_output_invalid':
      return '复习模型返回的内容不符合要求，可以重试这次运行。'
    case 'review_persistence_failed':
      return '复习结果保存失败，可以重试这次运行。'
    case 'review_interrupted':
      return '复习运行中断了，可以重试这次运行。'
    case 'agent_runtime_unavailable':
      return 'AI 服务暂时不可用，请稍后重试。'
    case 'internal_error':
      return '复习运行失败了，请重试。'
    default:
      return '复习运行失败了（无法识别的错误码），请核对场次后再决定。'
  }
}

export function createReviewSessionStore(
  session: SessionStore,
  sessionId: string,
): SessionStoreView {
  const api = createReviewApi(session)
  let scope: RequestScope = session.createScope()
  let disposed = false
  let identity = 0
  let epoch = 0
  /** 已接纳的最高场次版本：回执与读取都不得倒退覆盖。 */
  let settledVersion = 0
  let streamRunCounter = 0
  let activeStream: StreamTicket | null = null
  /** 在途/未确认意图与失败父运行按「认证作用域 + 场次」跨页面挂载保留。 */
  const intentKey = `session:${sessionId}`
  /** 稳定认证所有权：同一 SessionStore + 同一认证代次内跨页面挂载一致。 */
  let authEpoch = reviewIntentsEpoch(session, session.generation.value, session.state.user?.id)
  let intentOwner: IntentOwner | null = null
  /** 操作票据：旧身份/旧动作的 finally 不能解锁新动作。 */
  let actionSeq = 0
  let activeActionId: number | null = null
  /** 追问操作票据：同一道题的 A→B→A 也不能让旧 finally 清掉新登记。 */
  let sideSeq = 0

  const state = reactive<ReviewSessionState>({
    identity: 0,
    sessionId,
    session: null,
    loading: false,
    loaded: false,
    ready: false,
    error: '',
    notice: '',

    action: '',
    actionError: '',
    actionNotice: '',

    draftAnswer: '',

    stream: emptyStream(),
    failedRun: null,
    unresolved: null,
    intentPhase: '',
    reconcileNotice: '',

    sideItemId: '',
    sideBusy: false,
    sideThread: null,
    sideCreated: false,
    sideError: '',
    sideNotice: '',
  })

  const canAnswer = computed(
    () =>
      !disposed &&
      state.ready &&
      state.action === '' &&
      state.unresolved === null &&
      !state.stream.active &&
      state.session?.status === 'awaiting_answer' &&
      state.session?.nextAction === 'answer' &&
      state.session?.currentItem?.status === 'awaiting_answer',
  )

  const canSelfAssess = computed(
    () =>
      !disposed &&
      state.ready &&
      state.action === '' &&
      state.unresolved === null &&
      !state.stream.active &&
      state.session?.status === 'awaiting_self_assessment' &&
      state.session?.nextAction === 'self_assessment' &&
      state.session?.currentItem?.status === 'awaiting_self_assessment',
  )

  const canCancel = computed(
    () =>
      !disposed &&
      state.ready &&
      state.action === '' &&
      state.session !== null &&
      state.session.status !== 'completed' &&
      state.session.status !== 'failed' &&
      state.session.status !== 'cancelled',
  )

  const hasVerifiedFailure = computed(
    () =>
      state.failedRun !== null &&
      state.failedRun.sessionId === sessionId &&
      state.failedRun.identity === authEpoch &&
      state.failedRun.retryable,
  )

  const canRetry = computed(
    () =>
      !disposed &&
      state.ready &&
      state.action === '' &&
      state.unresolved === null &&
      !state.stream.active &&
      state.session?.status === 'retryable_failed' &&
      hasVerifiedFailure.value,
  )

  const canContinueStream = computed(
    () =>
      !disposed &&
      state.ready &&
      state.action === '' &&
      !state.stream.active &&
      state.session?.nextAction === 'stream' &&
      streamRequestOf(state.session) !== null &&
      state.unresolved === null,
  )

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  function holds(t: LoadTicket, epochRef: number): boolean {
    return isCurrent() && t.identity === identity && t.scope === scope && t.epoch === epochRef
  }

  function writeTicket(kind: WriteTicket['kind']): WriteTicket {
    return {
      authEpoch,
      scope,
      sessionId,
      planId: state.session?.planId ?? null,
      kind,
    }
  }

  /** 页面是否还能更新自己的界面（登记结算不受它限制）。 */
  function writeStillMine(t: WriteTicket): boolean {
    return (
      !disposed &&
      t.authEpoch === authEpoch &&
      t.scope === scope &&
      t.sessionId === sessionId &&
      scope.isCurrent() &&
      (t.planId === null || state.session === null || state.session.planId === t.planId)
    )
  }

  /**
   * 写结果是否未知。离页/销毁会 abort 在途请求：这不证明服务端没有执行，
   * 必须按未知保留完整事实，不能当成「确定没写」清掉登记。
   */
  function writeOutcomeUnknown(error: unknown): boolean {
    if (
      error instanceof ApiError &&
      (error.reason === 'aborted' || error.reason === 'superseded')
    ) {
      return true
    }
    return isUnconfirmedFailure(error)
  }

  /**
   * 失败父运行是**独立事实**：它不属于某一次写意图，单独占一个键。
   * 否则一次新的重试无法在失败事实仍存在时登记。
   */
  const failedKey = `${intentKey}:failed`
  let failedOwner: IntentOwner | null = null

  /** 写出当前意图（同一操作号）；认证作用域已变时寄存器会拒绝。 */
  function persistEnvelope(phase: 'inflight' | 'unresolved'): void {
    if (intentOwner === null) {
      return
    }
    saveReviewIntent(intentKey, intentOwner.authEpoch, intentOwner.opId, phase, state.unresolved)
  }

  /**
   * 首个有副作用的 await **之前**登记完整发送事实。
   * 新页面据此阻止重新生成编号或改发不同答案。
   */
  function beginIntent(next: UnresolvedSessionIntent): boolean {
    const opId = nextReviewOpId()
    // 另一个页面/另一笔操作已经拥有这个键：不能覆盖，也不能再发一份。
    if (!saveReviewIntent(intentKey, authEpoch, opId, 'inflight', next)) {
      state.actionError = '已有未确认操作或无法保存恢复记录；本次请求未发出，请先核对。'
      return false
    }
    intentOwner = { authEpoch, opId }
    state.unresolved = next
    state.intentPhase = 'inflight'
    return true
  }

  /** 结果未知：同一操作号保留完整事实，供新页面核对/同号恢复。 */
  function markIntentUnresolved(): void {
    if (intentOwner === null) {
      return
    }
    state.intentPhase = 'unresolved'
    persistEnvelope('unresolved')
  }

  /** 明确结算（成功或确定未写）：只清理自己的登记。 */
  function settleIntent(): void {
    if (intentOwner !== null) {
      clearReviewIntent(intentKey, intentOwner.authEpoch, intentOwner.opId)
    }
    intentOwner = null
    state.unresolved = null
    state.intentPhase = ''
  }

  /** 失败父运行是独立事实：可核验后跨页面保留，认证变化由寄存器清空。 */
  function setFailedRun(next: FailedRunFact | null): void {
    state.failedRun = next
    if (next === null) {
      if (failedOwner !== null) {
        clearReviewIntent(failedKey, failedOwner.authEpoch, failedOwner.opId)
      }
      failedOwner = null
      return
    }
    if (failedOwner === null) {
      failedOwner = { authEpoch, opId: nextReviewOpId() }
    }
    saveReviewIntent(failedKey, failedOwner.authEpoch, failedOwner.opId, 'unresolved', next)
  }

  const restoredIntent = loadReviewIntent<UnresolvedSessionIntent>(intentKey)
  if (restoredIntent !== null) {
    state.unresolved = restoredIntent.value
    state.intentPhase = restoredIntent.phase
    intentOwner = { authEpoch: restoredIntent.authEpoch, opId: restoredIntent.opId }
  }
  const restoredFailure = loadReviewIntent<FailedRunFact>(failedKey)
  if (restoredFailure !== null) {
    state.failedRun = restoredFailure.value
    failedOwner = { authEpoch: restoredFailure.authEpoch, opId: restoredFailure.opId }
  }

  function streamRequestOf(current: ReviewSession | null): string | null {
    if (current === null) {
      return null
    }
    return current.nextRequestId ?? current.activeRun?.requestId ?? null
  }

  /**
   * 接纳一次场次（读取或回执）。返回是否被接纳。
   *
   * 旧快照不得覆盖已确认的写：版本低于已结算版本时只提示，不改权威内容。
   */
  function acceptSession(next: ReviewSession, fromReceipt: boolean): boolean {
    if (next.id !== sessionId) {
      return false
    }
    if (next.version < settledVersion) {
      state.notice = fromReceipt
        ? ''
        : '这次读取的场次版本早于已经确认的状态，暂不作为权威结果；可以刷新再看。'
      if (!fromReceipt) {
        state.ready = false
      }
      return false
    }
    const previousItemId = state.session?.currentItem?.id ?? null
    settledVersion = Math.max(settledVersion, next.version)
    state.session = next
    state.loaded = true
    state.ready = true
    state.error = ''
    const nextItemId = next.currentItem?.id ?? null
    if (nextItemId !== previousItemId) {
      // 换题了：上一题的草稿不属于这一题。
      state.draftAnswer = ''
    }
    if (next.currentItem === null) {
      state.draftAnswer = ''
    }
    if (isTerminal(next.status)) {
      // 终态场次不再需要保留失败父运行：重试入口随之关闭。
      setFailedRun(null)
    }
    if (isTerminal(next.status) && state.stream.active) {
      // 场次已经收口，继续读这条运行没有意义；这只停前端 reader，不代表后端取消。
      stopReadingInternal('场次已经结束，已停止接收该运行的流。')
    }
    return true
  }

  async function loadAt(): Promise<void> {
    if (!isCurrent()) {
      return
    }
    epoch += 1
    const t: LoadTicket = { identity, epoch, scope }
    state.loading = true
    state.ready = false
    state.error = ''
    try {
      const next = await api.getSession(sessionId, t.scope)
      if (!holds(t, epoch)) {
        return
      }
      acceptSession(next, false)
    } catch (error) {
      if (!holds(t, epoch)) {
        return
      }
      state.loaded = false
      state.ready = false
      state.error = messageForApiError(error)
    } finally {
      if (t.identity === identity && t.epoch === epoch) {
        state.loading = false
      }
    }
  }

  async function load(): Promise<void> {
    await loadAt()
  }

  async function refresh(): Promise<void> {
    await loadAt()
  }

  function beginAction(action: NonNullable<ReviewSessionState['action']>): number | null {
    if (activeActionId !== null) {
      return null
    }
    const id = ++actionSeq
    activeActionId = id
    state.action = action
    state.actionError = ''
    state.actionNotice = ''
    state.reconcileNotice = ''
    return id
  }

  /** 只释放**本次操作**的登记：旧 finally 不得结算新动作。 */
  function endAction(id: number): void {
    if (activeActionId === id) {
      activeActionId = null
      state.action = ''
    }
  }

  // ————————————————————— 作答 —————————————————————

  async function submitAnswer(): Promise<void> {
    const current = state.session
    const item = current?.currentItem
    if (!canAnswer.value || current === null || item === null || item === undefined) {
      return
    }
    const answer = state.draftAnswer.trim()
    if (answer === '') {
      state.actionError = '答案不能为空。'
      return
    }
    if (Array.from(answer).length > MAX_REVIEW_ANSWER_CHARS) {
      state.actionError = `答案最多 ${MAX_REVIEW_ANSWER_CHARS} 个字符。`
      return
    }
    const actionId = beginAction('answer')
    if (actionId === null) {
      return
    }
    const requestId = newReviewRequestId('review_answer')
    const baseVersion = current.version
    // 首个有副作用的 await 之前登记完整事实：离页/重挂也不能改发另一份答案。
    if (
      !beginIntent({
        kind: 'answer',
        identity: authEpoch,
        sessionId,
        itemId: item.id,
        requestId,
        answer,
        baseVersion,
        at: Date.now(),
      })
    ) {
      endAction(actionId)
      return
    }
    const t = writeTicket('answer')
    try {
      const updated = await api.answer(item.id, { requestId, answer }, t.scope)
      const observed = updated.items.find((entry) => entry.id === item.id)
      const receiptOk =
        updated.id === sessionId &&
        updated.planId === current.planId &&
        updated.version >= baseVersion &&
        observed !== undefined &&
        observed.answer !== null &&
        observed.answer.trim() === answer &&
        (observed.status === 'pending_evaluation' ||
          observed.status === 'awaiting_self_assessment' ||
          observed.status === 'completed')
      if (!receiptOk) {
        // 坏回执同样按「可能已写」处理：保留同一操作号，供新页面核对。
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = '服务端的回执与这次作答对不上，已按未确认处理。'
          await reconcileAnswer()
        }
        return
      }
      // 回执结构正确，但若当前权威状态已更高，接受会被拒绝：
      // 这时不覆盖新题/新草稿，也不启动这份旧回执带来的评价运行。
      if (!acceptSession(updated, true)) {
        settleIntent()
        if (writeStillMine(t)) {
          state.actionNotice =
            '这次作答的回执早于已经确认的最新场次状态；当前显示保持最新读取，不启动旧的评价运行。'
        }
        return
      }
      settleIntent()
      if (!writeStillMine(t)) {
        return
      }
      if (state.draftAnswer === answer || state.draftAnswer.trim() === answer) {
        // 只清本次发送的草稿快照：用户之后输入的新内容不受影响。
        state.draftAnswer = ''
      }
      state.actionNotice = '答案已提交，正在评价。'
      const run = updated.activeRun
      if (run !== null && run.mode === 'review_evaluate' && run.requestId === requestId) {
        // 这是一次明确作答带来的评价运行：立即接收它的进度。
        await beginStream(run.requestId, 'review_evaluate', run.id)
      } else if (run !== null) {
        state.stream.notice =
          '服务端报告的评价运行编号与本次提交不一致；请用场次的下一步显式继续接收。'
      }
    } catch (error) {
      const apiError = error instanceof ApiError ? error : null
      if (apiError !== null && apiError.code === ApiCode.reviewAnswerConflict) {
        // 一道题只有一次正式答案：先核对服务端保存的是不是这一份。
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = messageForApiError(error)
          state.actionNotice = '这道题已经有正式答案；正在读取场次核对是不是这一份。'
          await reconcileAnswer()
        }
        return
      }
      if (!writeOutcomeUnknown(error)) {
        // 明确拒绝：本次没有写；释放登记，允许用户改正后再发。
        settleIntent()
        if (writeStillMine(t)) {
          state.actionError = messageForApiError(error)
        }
        return
      }
      markIntentUnresolved()
      if (!writeStillMine(t)) {
        return
      }
      state.actionError = messageForApiError(error)
      state.actionNotice = '作答结果未确认：已冻结请求编号与答案原文，可同号重放或先核对场次。'
      await reconcileAnswer()
    } finally {
      endAction(actionId)
    }
  }

  /** 同号重放作答：编号与答案都沿用冻结事实。 */
  async function replayAnswer(): Promise<void> {
    const entry = state.unresolved
    if (
      entry === null ||
      entry.kind !== 'answer' ||
      entry.identity !== authEpoch ||
      intentOwner === null ||
      !isCurrent()
    ) {
      return
    }
    const actionId = beginAction('answer')
    if (actionId === null) {
      return
    }
    const t = writeTicket('answer')
    try {
      const updated = await api.answer(
        entry.itemId,
        { requestId: entry.requestId, answer: entry.answer },
        t.scope,
      )
      const observed = updated.items.find((item) => item.id === entry.itemId)
      if (
        updated.id !== sessionId ||
        observed === undefined ||
        observed.answer === null ||
        observed.answer.trim() !== entry.answer
      ) {
        markIntentUnresolved()
        if (writeStillMine(t) && state.unresolved === entry) {
          state.actionError = '重放返回的场次仍然与冻结的答案对不上，继续保持未确认。'
        }
        return
      }
      if (!acceptSession(updated, true)) {
        markIntentUnresolved()
        if (writeStillMine(t) && state.unresolved === entry) {
          state.reconcileNotice =
            '这次重放的回执早于已经确认的最新场次状态；保持最新读取，不启动旧运行。'
        }
        return
      }
      settleIntent()
      if (!writeStillMine(t) || state.unresolved !== null) {
        return
      }
      if (state.draftAnswer.trim() === entry.answer) {
        state.draftAnswer = ''
      }
      state.actionNotice = '同号重放成功：服务端已记录这份答案。'
      const run = updated.activeRun
      if (run !== null && run.mode === 'review_evaluate' && run.requestId === entry.requestId) {
        await beginStream(run.requestId, 'review_evaluate', run.id)
      }
    } catch (error) {
      if (!writeStillMine(t) || state.unresolved !== entry) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      if (apiError !== null && apiError.code === ApiCode.reviewAnswerConflict) {
        markIntentUnresolved()
        state.actionError = messageForApiError(error)
        await reconcileAnswer()
        return
      }
      markIntentUnresolved()
      state.actionError = messageForApiError(error)
      state.reconcileNotice = '重放仍没有拿到明确回执；未确认记录保留。'
    } finally {
      endAction(actionId)
    }
  }

  /** 作答复核：只 GET 一次，按「这道题现在的正式答案」下结论。 */
  async function reconcileAnswer(): Promise<void> {
    // 从 state 里取（响应式代理）而不是用刚赋值的原始对象：
    // 之后每次比较 `state.unresolved === entry` 必须是同一个代理身份。
    const entry = state.unresolved
    if (!isCurrent() || entry === null || entry.kind !== 'answer') {
      return
    }
    try {
      const next = await api.getSession(sessionId, scope)
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      if (!acceptSession(next, false)) {
        state.reconcileNotice = '核对读取没有被接纳（可能早于已知版本），不能据此下结论。'
        return
      }
      const item = next.items.find((candidate) => candidate.id === entry.itemId)
      if (item !== undefined && item.answer !== null && item.answer.trim() === entry.answer) {
        settleIntent()
        state.actionNotice = '已核对：服务端保存的就是这份答案。'
        state.reconcileNotice = ''
        const run = next.activeRun
        if (run !== null && run.mode === 'review_evaluate' && run.requestId === entry.requestId) {
          await beginStream(run.requestId, 'review_evaluate', run.id)
        }
        return
      }
      if (item !== undefined && item.answer !== null && item.answer.trim() !== entry.answer) {
        state.reconcileNotice =
          '服务端保存的是**另一份**答案；这次提交没有被采纳为正式答案，不能当成成功。'
        return
      }
      state.reconcileNotice = '场次里还没有正式答案；无法确认这次提交，保留未确认记录。'
    } catch (error) {
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      state.reconcileNotice = `核对读取没有成功（${messageForApiError(error)}），不能据此得出结论。`
    }
  }

  // ————————————————————— 自评 —————————————————————

  async function assess(decision: SelfAssessment): Promise<void> {
    const current = state.session
    if (!canSelfAssess.value || current === null) {
      return
    }
    const baseVersion = current.version
    const actionId = beginAction('self-assessment')
    if (actionId === null) {
      return
    }
    // 无幂等号的写也要在 await 之前登记：重挂后只保留核对入口，不自动重发。
    if (
      !beginIntent({
        kind: 'self-assessment',
        identity: authEpoch,
        sessionId,
        decision,
        baseVersion,
        at: Date.now(),
      })
    ) {
      endAction(actionId)
      return
    }
    const t = writeTicket('self-assessment')
    try {
      const updated = await api.selfAssessment(sessionId, decision, t.scope)
      const expectedResult = decision === 'mastered' ? 'passed' : 'failed'
      const item = updated.currentItem
      const receiptOk =
        updated.id === sessionId &&
        updated.planId === current.planId &&
        updated.version >= baseVersion &&
        updated.status === 'completed' &&
        updated.result === expectedResult &&
        updated.resultSource === 'self_assessment' &&
        item !== null &&
        item.selfAssessment === decision
      if (!receiptOk) {
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = '服务端的回执与这次自评对不上，已按未确认处理。'
          await reconcileNoReplay()
        }
        return
      }
      if (!acceptSession(updated, true)) {
        settleIntent()
        if (writeStillMine(t)) {
          state.actionNotice =
            '这次自评的回执早于已经确认的最新场次状态；保持最新读取，不倒退显示。'
        }
        return
      }
      settleIntent()
      if (!writeStillMine(t)) {
        return
      }
      state.actionNotice = '自评已记录，整场复习已结算。'
    } catch (error) {
      const apiError = error instanceof ApiError ? error : null
      if (!writeOutcomeUnknown(error)) {
        // 明确拒绝：本次没有写；释放登记。
        settleIntent()
        if (writeStillMine(t)) {
          state.actionError = messageForApiError(error)
          if (apiError !== null && apiError.code === ApiCode.reviewSessionInvalidState) {
            state.actionNotice = '当前状态已经不允许自评，请刷新场次后查看真实状态。'
          }
        }
        return
      }
      markIntentUnresolved()
      if (!writeStillMine(t)) {
        return
      }
      state.actionError = messageForApiError(error)
      state.actionNotice = '自评结果未确认：自评没有幂等号，先读取场次核对，不自动重发。'
      await reconcileNoReplay()
    } finally {
      endAction(actionId)
    }
  }

  // ————————————————————— 取消 —————————————————————

  async function cancelSession(): Promise<void> {
    if (!canCancel.value) {
      return
    }
    const current = state.session
    if (current === null) {
      return
    }
    const baseVersion = current.version
    const actionId = beginAction('cancel')
    if (actionId === null) {
      return
    }
    // 先停前端读取（不等于后端取消），再发真正的取消。
    if (state.stream.active) {
      stopReadingInternal('已停止接收；正在请求服务端取消这场复习。')
    }
    // 取消没有幂等号：在 await 之前登记，重挂后只保留核对入口。
    if (
      !beginIntent({
        kind: 'cancel',
        identity: authEpoch,
        sessionId,
        baseVersion,
        at: Date.now(),
      })
    ) {
      endAction(actionId)
      return
    }
    const t = writeTicket('cancel')
    try {
      const updated = await api.cancel(sessionId, t.scope)
      const receiptOk =
        updated.id === sessionId &&
        updated.planId === current.planId &&
        updated.version >= baseVersion &&
        updated.status === 'cancelled'
      if (!receiptOk) {
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = '服务端的回执与这次取消对不上，已按未确认处理。'
          await reconcileNoReplay()
        }
        return
      }
      if (!acceptSession(updated, true)) {
        settleIntent()
        if (writeStillMine(t)) {
          state.actionNotice =
            '这次取消的回执早于已经确认的最新场次状态；保持最新读取，不倒退显示。'
        }
        return
      }
      settleIntent()
      if (!writeStillMine(t)) {
        return
      }
      state.actionNotice = '这场复习已取消。'
    } catch (error) {
      const apiError = error instanceof ApiError ? error : null
      if (!writeOutcomeUnknown(error)) {
        settleIntent()
        if (writeStillMine(t)) {
          state.actionError = messageForApiError(error)
          if (apiError !== null && apiError.code === ApiCode.reviewSessionInvalidState) {
            state.actionNotice = '当前状态已经不允许取消，请刷新场次后查看真实状态。'
          }
        }
        return
      }
      markIntentUnresolved()
      if (!writeStillMine(t)) {
        return
      }
      state.actionError = messageForApiError(error)
      state.actionNotice = '取消结果未确认：先读取场次核对，不自动重发。'
      await reconcileNoReplay()
    } finally {
      endAction(actionId)
    }
  }

  /** 自评/取消都没有幂等号：只用一次 GET 核对是否已经生效。 */
  async function reconcileNoReplay(): Promise<void> {
    const entry = state.unresolved
    if (
      !isCurrent() ||
      entry === null ||
      (entry.kind !== 'self-assessment' && entry.kind !== 'cancel')
    ) {
      return
    }
    try {
      const next = await api.getSession(sessionId, scope)
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      if (!acceptSession(next, false)) {
        state.reconcileNotice = '核对读取没有被接纳（可能早于已知版本），不能据此下结论。'
        return
      }
      if (entry.kind === 'cancel') {
        if (next.status === 'cancelled' && next.version > entry.baseVersion) {
          settleIntent()
          state.actionNotice = '已核对：这场复习已经是取消状态。'
          state.reconcileNotice = ''
          return
        }
        state.reconcileNotice =
          '场次还不是取消状态；没有幂等号，不能断定第一次请求是否仍在处理，请稍后再核对。'
        return
      }
      const decision = entry.decision
      const item = next.currentItem
      const applied =
        decision !== undefined &&
        next.status === 'completed' &&
        next.resultSource === 'self_assessment' &&
        next.version > entry.baseVersion &&
        item !== null &&
        item.selfAssessment === decision
      if (applied) {
        settleIntent()
        state.actionNotice = '已核对：自评已经写入并完成结算。'
        state.reconcileNotice = ''
        return
      }
      state.reconcileNotice =
        '场次里还没有这次自评的结果；没有幂等号，不能断定请求失败，请稍后再核对。'
    } catch (error) {
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      state.reconcileNotice = `核对读取没有成功（${messageForApiError(error)}），不能据此得出结论。`
    }
  }

  // ————————————————————— 重试 —————————————————————

  async function retryFailedRun(): Promise<void> {
    const failed = state.failedRun
    const current = state.session
    if (!canRetry.value || failed === null || current === null) {
      return
    }
    const baseVersion = current.version
    const actionId = beginAction('retry')
    if (actionId === null) {
      return
    }
    const requestId = newReviewRequestId('review_retry')
    // 重试有幂等号：await 之前登记父/子编号与模式，新页面可同号重放。
    if (
      !beginIntent({
        kind: 'retry',
        identity: authEpoch,
        sessionId,
        parentRequestId: failed.requestId,
        parentMode: failed.mode,
        requestId,
        baseVersion,
        at: Date.now(),
      })
    ) {
      endAction(actionId)
      return
    }
    const t = writeTicket('retry')
    try {
      const updated = await api.retryRun(failed.requestId, { requestId }, t.scope)
      const run = updated.activeRun
      const receiptOk =
        updated.id === sessionId &&
        updated.planId === current.planId &&
        updated.version >= baseVersion &&
        run !== null &&
        run.requestId === requestId &&
        run.mode === failed.mode
      if (!receiptOk) {
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = '服务端的回执与这次重试对不上，已按未确认处理。'
          await reconcileRetry()
        }
        return
      }
      if (!acceptSession(updated, true)) {
        settleIntent()
        setFailedRun(null)
        if (writeStillMine(t)) {
          state.actionNotice =
            '这次重试的回执早于已经确认的最新场次状态；保持最新读取，不重复接收旧运行。'
        }
        return
      }
      settleIntent()
      setFailedRun(null)
      if (!writeStillMine(t)) {
        return
      }
      state.actionNotice = '已按新的子运行编号重试；正在接收结果。'
      await beginStream(run.requestId, run.mode, run.id)
    } catch (error) {
      const apiError = error instanceof ApiError ? error : null
      if (!writeOutcomeUnknown(error)) {
        // 明确拒绝：没有创建子运行；释放登记，父运行事实仍在独立键里。
        settleIntent()
        if (writeStillMine(t)) {
          state.actionError = messageForApiError(error)
          if (apiError !== null && apiError.code === ApiCode.reviewRunConflict) {
            state.actionNotice = '服务端明确拒绝了这个父运行的重试，没有创建子运行。'
          }
          if (apiError !== null && apiError.code === 'review_session_invalid_state') {
            state.actionNotice = '当前状态已经不允许重试，请刷新场次后查看真实状态。'
          }
        }
        return
      }
      markIntentUnresolved()
      if (!writeStillMine(t)) {
        return
      }
      state.actionError = messageForApiError(error)
      state.actionNotice = '重试结果未确认：已冻结父编号与新的子编号，可同号重放或先核对场次。'
      await reconcileRetry()
    } finally {
      endAction(actionId)
    }
  }

  /** 同号重放这次重试：父/子编号与模式完全沿用冻结事实。 */
  async function replayRetry(): Promise<void> {
    const entry = state.unresolved
    if (
      entry === null ||
      entry.kind !== 'retry' ||
      entry.identity !== authEpoch ||
      intentOwner === null ||
      !isCurrent()
    ) {
      return
    }
    const actionId = beginAction('retry')
    if (actionId === null) {
      return
    }
    const t = writeTicket('retry')
    try {
      const updated = await api.retryRun(
        entry.parentRequestId,
        { requestId: entry.requestId },
        t.scope,
      )
      const run = updated.activeRun
      if (
        updated.id !== sessionId ||
        run === null ||
        run.requestId !== entry.requestId ||
        run.mode !== entry.parentMode
      ) {
        markIntentUnresolved()
        if (writeStillMine(t) && state.unresolved === entry) {
          state.actionError = '重放返回的场次仍然与冻结的父/子运行对不上，继续保持未确认。'
        }
        return
      }
      if (!acceptSession(updated, true)) {
        markIntentUnresolved()
        if (writeStillMine(t) && state.unresolved === entry) {
          state.reconcileNotice =
            '这次重放的回执早于已经确认的最新场次状态；保持最新读取，不重复接收旧运行。'
        }
        return
      }
      settleIntent()
      setFailedRun(null)
      if (!writeStillMine(t) || state.unresolved !== null) {
        return
      }
      state.actionNotice = '同号重放成功：服务端已经在跑这次重试的子运行。'
      await beginStream(run.requestId, run.mode, run.id)
    } catch (error) {
      if (!writeStillMine(t) || state.unresolved !== entry) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      if (apiError !== null && apiError.code === ApiCode.reviewRunConflict) {
        markIntentUnresolved()
        state.actionError = messageForApiError(error)
        await reconcileRetry()
        return
      }
      markIntentUnresolved()
      state.actionError = messageForApiError(error)
      state.reconcileNotice = '重放仍没有拿到明确回执；未确认记录保留。'
    } finally {
      endAction(actionId)
    }
  }

  /** 重试的核对：只看场次的 active_run 是否已经是冻结的子编号。 */
  async function reconcileRetry(): Promise<void> {
    const entry = state.unresolved
    if (!isCurrent() || entry === null || entry.kind !== 'retry') {
      return
    }
    try {
      const next = await api.getSession(sessionId, scope)
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      if (!acceptSession(next, false)) {
        state.reconcileNotice = '核对读取没有被接纳（可能早于已知版本），不能据此下结论。'
        return
      }
      const run = next.activeRun
      if (run !== null && run.requestId === entry.requestId && run.mode === entry.parentMode) {
        settleIntent()
        setFailedRun(null)
        state.actionNotice = '已核对：服务端已经在跑这次重试的子运行。'
        state.reconcileNotice = ''
        await beginStream(run.requestId, run.mode, run.id)
        return
      }
      state.reconcileNotice = '场次里还没有这次重试的子运行；无法确认结果，保留未确认记录。'
    } catch (error) {
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      state.reconcileNotice = `核对读取没有成功（${messageForApiError(error)}），不能据此得出结论。`
    }
  }

  async function reconcile(): Promise<void> {
    const entry = state.unresolved
    if (entry === null) {
      return
    }
    if (entry.kind === 'answer') {
      await reconcileAnswer()
      return
    }
    if (entry.kind === 'retry') {
      await reconcileRetry()
      return
    }
    await reconcileNoReplay()
  }

  function discardUnresolved(): void {
    if (state.unresolved === null) {
      return
    }
    // 失败父运行在独立键里：放弃一条写意图不等于放弃重试资格。
    settleIntent()
    state.actionNotice = '已放弃这条未确认记录；服务端可能仍然处理了它，请以场次真实状态为准。'
  }

  // ————————————————————— 流 —————————————————————

  function stopReadingInternal(notice: string): void {
    const ticket = activeStream
    activeStream = null
    if (ticket !== null) {
      ticket.streamScope.dispose()
    }
    if (state.stream.active) {
      state.stream.active = false
      state.stream.notice = notice
    }
  }

  /** 用户点「停止接收」：只断前端 reader，不声称服务端已取消。 */
  function stopReading(): void {
    stopReadingInternal('已停止接收这次运行的事件；这不代表服务端已经取消，可核对场次状态。')
  }

  function continueStream(): Promise<void> {
    const current = state.session
    if (!canContinueStream.value || current === null) {
      return Promise.resolve()
    }
    const requestId = streamRequestOf(current)
    if (requestId === null) {
      return Promise.resolve()
    }
    const mode = current.activeRun?.mode ?? 'review_generate'
    const runId = current.activeRun?.requestId === requestId ? current.activeRun.id : null
    return beginStream(requestId, mode, runId)
  }

  /**
   * 打开并读完一条运行的事件流。
   *
   * 每次接收都有独立的子作用域（停止接收/换身份都能真正断掉 reader），
   * 终帧之后统一用权威 GET 收口；读取层错误不冒充运行失败。
   */
  async function beginStream(
    requestId: string,
    mode: ReviewRunMode,
    runId: string | null,
  ): Promise<void> {
    if (disposed || !isCurrent()) {
      return
    }
    if (activeStream !== null) {
      // 同一时刻只接收一条运行。
      return
    }
    const streamScope = session.createScope()
    const ticket: StreamTicket = {
      identity,
      pageScope: scope,
      streamScope,
      sessionId,
      requestId,
      runId,
      mode,
    }
    activeStream = ticket
    const counter = ++streamRunCounter
    const stillMine = (): boolean =>
      !disposed &&
      counter === streamRunCounter &&
      ticket.identity === identity &&
      ticket.pageScope === scope &&
      ticket.pageScope.isCurrent()

    state.stream = {
      ...emptyStream(),
      active: true,
      requestId,
      runId,
      mode,
    }
    state.actionError = ''

    const accumulator = new ReviewStreamAccumulator(requestId)
    try {
      const response = await api.openRunStream(requestId, streamScope)
      if (!stillMine()) {
        await response.body.cancel().catch(() => undefined)
        return
      }
      await readReviewStream(
        response.body,
        { requestId, runId },
        (event) => {
          if (!stillMine()) {
            return
          }
          accumulator.apply(event)
          applyStreamEvent(event, ticket)
        },
        { signal: streamScope.signal },
      )
    } catch (error) {
      if (!stillMine()) {
        return
      }
      if (error instanceof ApiError && error.reason === 'aborted') {
        state.stream.notice = '已停止接收这次运行的事件；这不代表服务端已经取消。'
        return
      }
      state.stream.readError = messageForApiError(error)
    } finally {
      if (stillMine()) {
        state.stream.active = false
      }
      if (activeStream === ticket) {
        activeStream = null
      }
      streamScope.dispose()

      if (!stillMine()) {
        return
      }
      // 无论正常终帧还是读取层失败，都用**权威场次**收口（一次有界读取）。
      await loadAt()
      if (!stillMine()) {
        return
      }
      if (state.stream.readError === '') {
        if (accumulator.error !== null) {
          state.stream.errorCode = accumulator.error.code
          state.stream.errorMessage = reviewStreamErrorMessage(accumulator.error.code)
          state.stream.notice = '本次运行以错误事件结束；能否重试以场次状态为准，不会自动重连。'
        } else if (accumulator.completed !== null) {
          state.stream.finalText = accumulator.completed.content
          state.stream.completed = accumulator.completed
          state.stream.notice = '本次运行已经结束；正式题面与反馈以场次为准。'
          if (accumulator.completed.sessionStatus === 'retryable_failed') {
            state.stream.notice = '本次运行失败，场次进入可重试状态。'
          }
        }
      }
    }
  }

  function applyStreamEvent(event: ReviewStreamEvent, ticket: StreamTicket): void {
    switch (event.kind) {
      case 'started':
        state.stream.runId = event.runId
        return
      case 'progress':
        state.stream.stage = event.stage
        return
      case 'delta':
        state.stream.draft += event.content
        return
      case 'completed':
        state.stream.completed = event
        state.stream.finalText = event.content
        // completed 只是这条运行结束；整场结论以随后 GET 的 status 为准。
        return
      case 'error':
        state.stream.errorCode = event.code
        state.stream.errorMessage = reviewStreamErrorMessage(event.code)
        if (event.retryable) {
          // 模式来自我们实际订阅的那条运行；未知模式不登记，避免拿错事实去重试。
          setFailedRun(
            ticket.mode === null
              ? null
              : {
                  sessionId,
                  identity: authEpoch,
                  requestId: ticket.requestId,
                  runId: event.runId ?? ticket.runId,
                  mode: ticket.mode,
                  retryable: true,
                },
          )
        }
        return
    }
  }

  // ————————————————————— 复习追问 —————————————————————

  /**
   * 为一道**已完成评价且反馈已写回**的题目打开旁路线程。
   *
   * 创建走复习专属入口（服务端按 feedback_message_id 选锚点，前端不传 anchor），
   * 拿到线程回执后交给 D 的线程/交互设施继续（`sideStore.reopenThread` 由页面完成）。
   */
  async function openSideThread(itemId: string): Promise<void> {
    const item = state.session?.items.find((candidate) => candidate.id === itemId)
    if (
      disposed ||
      !isCurrent() ||
      // 追问入口同样必须先有被接纳的权威读取。
      !state.ready ||
      state.loading ||
      item === undefined ||
      item.status !== 'completed' ||
      item.feedback === null ||
      item.feedback.trim() === '' ||
      state.sideBusy
    ) {
      return
    }
    const op = ++sideSeq
    state.sideBusy = true
    state.sideItemId = itemId
    state.sideError = ''
    state.sideNotice = ''
    state.sideThread = null
    state.sideCreated = false
    try {
      const { thread, created } = await api.createItemSideThread(sessionId, itemId, scope)
      if (!isCurrent() || op !== sideSeq || state.sideItemId !== itemId) {
        return
      }
      // 回执必须是一条真实、未删除、带锚点的线程。
      if (
        thread.deletedAt !== null ||
        thread.conversationId === '' ||
        thread.anchorMessageId === ''
      ) {
        state.sideError = '服务端返回的旁路线程不完整，已忽略这次结果。'
        return
      }
      state.sideThread = thread
      state.sideCreated = created
      state.sideNotice = created
        ? '已为这道题建立旁路追问线程。'
        : '已打开这道题已有的旁路追问线程。'
    } catch (error) {
      if (!isCurrent() || op !== sideSeq || state.sideItemId !== itemId) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      if (apiError !== null && apiError.code === 'side_review_not_settled') {
        state.sideError = '这道题的评价反馈还没有写回，暂时不能追问；等场次显示反馈后再试。'
        return
      }
      if (apiError !== null && apiError.code === ApiCode.sideResourceNotFound) {
        state.sideError = '找不到这道题对应的反馈消息，无法建立旁路。'
        return
      }
      if (apiError !== null && apiError.code === 'side_interaction_forbidden') {
        state.sideError = '当前账号不能为这道题发起旁路追问。'
        return
      }
      state.sideError = messageForApiError(error)
    } finally {
      // 只释放**本次追问**的登记：旧身份/旧题目的 finally 不能清掉新登记。
      if (op === sideSeq) {
        state.sideBusy = false
      }
    }
  }

  function clearSideThread(): void {
    state.sideItemId = ''
    state.sideThread = null
    state.sideCreated = false
    state.sideError = ''
    state.sideNotice = ''
  }

  function clearMessages(): void {
    state.actionError = ''
    state.actionNotice = ''
    state.reconcileNotice = ''
  }

  function isTerminal(status: ReviewSession['status']): boolean {
    return status === 'completed' || status === 'failed' || status === 'cancelled'
  }

  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    epoch += 1
    settledVersion = 0
    streamRunCounter += 1
    // 旧票据一律作废：新身份开始同名动作时，旧 finally 不能解锁它。
    activeActionId = null
    sideSeq += 1
    // 认证作用域变化：跨页面保留的在途/未确认意图与失败父运行整体清空。
    authEpoch = reviewIntentsEpoch(session, session.generation.value, session.state.user?.id)
    intentOwner = null
    failedOwner = null
    const ticket = activeStream
    activeStream = null
    ticket?.streamScope.dispose()
    state.session = null
    state.loading = false
    state.loaded = false
    state.ready = false
    state.error = ''
    state.notice = ''
    state.action = ''
    state.actionError = ''
    state.actionNotice = ''
    state.draftAnswer = ''
    state.stream = emptyStream()
    state.failedRun = null
    state.unresolved = null
    state.intentPhase = ''
    state.reconcileNotice = ''
    state.sideItemId = ''
    state.sideBusy = false
    state.sideThread = null
    state.sideCreated = false
    state.sideError = ''
    state.sideNotice = ''
    const previous = scope
    scope = session.createScope()
    previous.dispose()
  }

  const stopGeneration = watch(
    () => session.generation.value,
    () => {
      if (!disposed) {
        resetForNewIdentity()
      }
    },
    { flush: 'sync' },
  )

  function dispose(): void {
    disposed = true
    streamRunCounter += 1
    stopGeneration()
    const ticket = activeStream
    activeStream = null
    ticket?.streamScope.dispose()
    scope.dispose()
  }

  return {
    state,
    get canAnswer(): boolean {
      return canAnswer.value
    },
    get canSelfAssess(): boolean {
      return canSelfAssess.value
    },
    get canCancel(): boolean {
      return canCancel.value
    },
    get canRetry(): boolean {
      return canRetry.value
    },
    get canContinueStream(): boolean {
      return canContinueStream.value
    },
    get hasVerifiedFailure(): boolean {
      return hasVerifiedFailure.value
    },
    load,
    refresh,
    submitAnswer,
    assess,
    cancelSession,
    retryFailedRun,
    continueStream,
    replayAnswer,
    replayRetry,
    reconcile,
    discardUnresolved,
    stopReading,
    openSideThread,
    clearSideThread,
    clearMessages,
    dispose,
  }
}

export type { ReviewItem }
