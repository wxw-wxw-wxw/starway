import { computed, reactive, watch } from 'vue'

import { ApiCode, ApiError, isUnconfirmedFailure, messageForApiError } from '@/api/errors'
import type { ReviewPlan } from '@/api/learning/parse'
import type { ReviewSession, ReviewSessionSummary } from '@/api/review/parse'
import { createReviewApi } from '@/api/review/reviewApi'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  clearReviewIntent,
  loadReviewIntent,
  nextReviewOpId,
  reviewIntentsEpoch,
  saveReviewIntent,
} from './pendingIntents'
import { newReviewRequestId } from './requestId'

/**
 * 单个复习计划页：权威详情、暂停/恢复/推迟/删除、开始复习、历史场次。
 *
 * 与后端的真实契约绑定（源码核对过）：
 * - 暂停/恢复/推迟都带 `expected_version`，回执是完整计划；推迟**只写**
 *   `snoozed_until`，**不动** `next_review_at` 与阶段；
 * - 删除是 DELETE **带 JSON body**，成功只有 204；
 * - 开始是 202 + 完整场次；同计划已有未结束场次时服务端复用并**仍返回 202**，
 *   返回的运行编号不一定是本次提交的编号 —— 这是合法分支，不是坏回执；
 * - 未到期（409 `review_plan_not_due`）只有在用户明确选「提前复习」后才带
 *   `allow_early: true` 重新开始，绝不自动重发；
 * - 计划写没有幂等号：网络/超时/5xx/坏回执时**先 GET 核对**，不自动再 POST。
 */

export const HISTORY_PAGE_SIZE = 20

export interface UnresolvedStart {
  kind: 'start'
  requestId: string
  allowEarly: boolean
  baseVersion: number
  identity: number
  at: number
}

export interface UnresolvedPlanWrite {
  kind: 'pause' | 'resume' | 'snooze' | 'delete'
  baseVersion: number
  /** 发送前冻结的计划状态与推迟时间：核对必须按本次动作自身的副作用判断。 */
  baseStatus: 'active' | 'paused'
  baseSnoozedUntil: string | null
  identity: number
  at: number
}

export type PlanUnresolved = UnresolvedStart | UnresolvedPlanWrite

export interface PlanState {
  identity: number
  planId: string
  plan: ReviewPlan | null
  loading: boolean
  loaded: boolean
  /** 当前 plan 是否属于**已被接纳**的读取（写按钮据此开放）。 */
  ready: boolean
  error: string
  /** 计划已被服务端确认删除（204 或核对到 404）。 */
  deleted: boolean

  /** 正在进行的动作（同一时刻只允许一个计划级动作）。 */
  action: '' | 'pause' | 'resume' | 'snooze' | 'delete' | 'start'
  actionError: string
  actionNotice: string
  /** 删除二次确认绑定当前目标（由视图设置）。 */
  confirmDelete: boolean
  /** 服务端说「还没到期」：视图据此给出明确的提前复习确认。 */
  earlyPrompt: boolean
  /** 最近一次开始回执；`reused=true` 表示服务端复用了已有场次。 */
  startOutcome: { session: ReviewSession; reused: boolean } | null
  /** 在途/未知结果的计划写或开始（与页面提示分开；生命周期跨页面挂载）。 */
  unresolved: PlanUnresolved | null
  /** 这份登记的阶段：请求未回 / 结果未知（仅用于文案与操作说明）。 */
  intentPhase: '' | 'inflight' | 'unresolved'
  /** 核对过程中的提示。 */
  reconcileNotice: string

  history: ReviewSessionSummary[]
  historyLimit: number
  historyOffset: number
  historyTotal: number
  historyHasMore: boolean
  historyLoading: boolean
  historyLoaded: boolean
  historyReady: boolean
  historyError: string
}

export interface PlanStore {
  readonly state: PlanState
  readonly canWrite: boolean
  readonly canStart: boolean
  readonly canHistoryNext: boolean
  readonly canHistoryPrev: boolean
  load: () => Promise<void>
  refresh: () => Promise<void>
  pause: () => Promise<void>
  resume: () => Promise<void>
  snooze: () => Promise<void>
  requestDelete: () => void
  cancelDelete: () => void
  /** 用户放弃「提前复习」确认，不发出任何请求。 */
  cancelEarlyStart: () => void
  deletePlan: () => Promise<void>
  start: (options?: { allowEarly?: boolean }) => Promise<void>
  /** 同号重放这次开始（服务端按同一 request_id 幂等）。 */
  replayStart: () => Promise<void>
  /** 有界核对：开始 → 计划历史；计划写 → 单计划 GET。 */
  reconcile: () => Promise<void>
  discardUnresolved: () => void
  loadHistory: () => Promise<void>
  historyNext: () => Promise<void>
  historyPrev: () => Promise<void>
  clearMessages: () => void
  dispose: () => void
}

interface LoadTicket {
  identity: number
  epoch: number
  scope: RequestScope
}

interface PlanWriteTicket {
  /** 跨页面稳定的认证所有权（不是页面局部 identity）。 */
  authEpoch: number
  scope: RequestScope
  planId: string
  action: PlanUnresolved['kind']
  baseVersion: number
  requestId?: string
  allowEarly?: boolean
}

interface IntentOwner {
  authEpoch: number
  opId: number
}

export function createPlanStore(session: SessionStore, planId: string): PlanStore {
  const api = createReviewApi(session)
  let scope: RequestScope = session.createScope()
  let disposed = false
  let identity = 0
  let epoch = 0
  let historyEpoch = 0
  /** 已接纳的最高版本（回执或读取）：旧快照不得倒退覆盖。 */
  let acceptedVersion = 0
  /** 未被放弃的在途/未确认意图按「认证作用域 + 计划」跨页面挂载保留。 */
  const intentKey = `plan:${planId}`
  /** 稳定认证所有权：同一 SessionStore + 同一认证代次内跨页面挂载一致。 */
  let authEpoch = reviewIntentsEpoch(session, session.generation.value, session.state.user?.id)
  let intentOwner: IntentOwner | null = null
  /**
   * 每笔操作都有独立票据：旧身份/旧动作的 finally 只能释放自己的登记，
   * 不允许按动作名清掉新动作的锁。
   */
  let actionSeq = 0
  let activeActionId: number | null = null

  const state = reactive<PlanState>({
    identity: 0,
    planId,
    plan: null,
    loading: false,
    loaded: false,
    ready: false,
    error: '',
    deleted: false,

    action: '',
    actionError: '',
    actionNotice: '',
    confirmDelete: false,
    earlyPrompt: false,
    startOutcome: null,
    unresolved: null,
    intentPhase: '',
    reconcileNotice: '',

    history: [],
    historyLimit: HISTORY_PAGE_SIZE,
    historyOffset: 0,
    historyTotal: 0,
    historyHasMore: false,
    historyLoading: false,
    historyLoaded: false,
    historyReady: false,
    historyError: '',
  })

  const canWrite = computed(
    () =>
      !disposed &&
      state.ready &&
      !state.loading &&
      state.action === '' &&
      state.deleted === false &&
      state.unresolved === null,
  )
  const canStart = computed(() => canWrite.value && state.plan?.status === 'active')
  const canHistoryNext = computed(() => state.historyHasMore && !state.historyLoading)
  const canHistoryPrev = computed(() => state.historyOffset > 0 && !state.historyLoading)

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  function holds(t: LoadTicket, epochRef: number): boolean {
    return isCurrent() && t.identity === identity && t.scope === scope && t.epoch === epochRef
  }

  function writeTicket(kind: PlanUnresolved['kind'], baseVersion: number): PlanWriteTicket {
    return { authEpoch, scope, planId, action: kind, baseVersion }
  }

  /** 页面是否还能更新自己的界面（登记结算不受它限制）。 */
  function writeStillMine(t: PlanWriteTicket): boolean {
    return !disposed && t.authEpoch === authEpoch && t.scope === scope && scope.isCurrent()
  }

  /**
   * 首个有副作用的 await **之前**登记完整发送事实。
   * 阶段先记为 inflight：新页面据此阻止重新生成编号或改发不同事实。
   */
  function beginIntent(next: PlanUnresolved): boolean {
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

  /** 结果未知：保留同一操作号的完整事实，供新页面核对/同号恢复。 */
  function markIntentUnresolved(): void {
    if (intentOwner === null || state.unresolved === null) {
      return
    }
    saveReviewIntent(
      intentKey,
      intentOwner.authEpoch,
      intentOwner.opId,
      'unresolved',
      state.unresolved,
    )
    state.intentPhase = 'unresolved'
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

  const restoredIntent = loadReviewIntent<PlanUnresolved>(intentKey)
  if (restoredIntent !== null) {
    state.unresolved = restoredIntent.value
    state.intentPhase = restoredIntent.phase
    intentOwner = { authEpoch: restoredIntent.authEpoch, opId: restoredIntent.opId }
  }

  /**
   * 接纳一次计划（读取或回执）。返回是否被接纳。
   *
   * 读取与回执都受**已接纳最高版本**约束：迟到的合法旧回执可以证明动作发生过，
   * 但绝不能把当前显示退回旧状态，也不能据此派生新的下一步动作。
   */
  function acceptPlan(plan: ReviewPlan, fromReceipt: boolean): boolean {
    if (plan.id !== planId) {
      return false
    }
    if (plan.version < acceptedVersion) {
      if (!fromReceipt) {
        state.error = ''
        state.ready = false
        state.actionNotice =
          '这次读取的版本早于已经确认的计划状态，暂不作为权威结果；可以刷新再看。'
      }
      return false
    }
    acceptedVersion = Math.max(acceptedVersion, plan.version)
    state.plan = plan
    state.loaded = true
    state.ready = true
    return true
  }

  async function loadPlan(): Promise<void> {
    if (!isCurrent()) {
      return
    }
    epoch += 1
    const t: LoadTicket = { identity, epoch, scope }
    state.loading = true
    state.ready = false
    state.error = ''
    try {
      const plan = await api.getPlan(planId, t.scope)
      if (!holds(t, epoch)) {
        return
      }
      acceptPlan(plan, false)
    } catch (error) {
      if (!holds(t, epoch)) {
        return
      }
      state.loaded = false
      state.ready = false
      state.error = messageForApiError(error)
      if (error instanceof ApiError && error.code === ApiCode.reviewPlanNotFound) {
        // 单计划读取明确返回不存在：这是能拿到的、最强的删除证据。
        state.deleted = true
      }
    } finally {
      if (t.identity === identity && t.epoch === epoch) {
        state.loading = false
      }
    }
  }

  async function loadHistoryAt(offset: number): Promise<void> {
    if (!isCurrent()) {
      return
    }
    historyEpoch += 1
    const localEpoch = historyEpoch
    const t: LoadTicket = { identity, epoch: localEpoch, scope }
    state.historyLoading = true
    state.historyReady = false
    state.historyError = ''
    try {
      const page = await api.listPlanSessions(
        planId,
        { limit: state.historyLimit, offset },
        t.scope,
      )
      if (!holds(t, historyEpoch)) {
        return
      }
      state.history = page.items
      state.historyLimit = page.limit
      state.historyOffset = page.offset
      state.historyTotal = page.total
      state.historyHasMore = page.hasMore
      state.historyLoaded = true
      state.historyReady = true
      if (page.items.length === 0 && page.offset > 0 && page.total > 0) {
        // 末页变空（例如历史在其他端被整理）：有界回退一页。
        await loadHistoryAt(Math.max(0, page.offset - page.limit))
      }
    } catch (error) {
      if (!holds(t, historyEpoch)) {
        return
      }
      state.historyLoaded = false
      state.historyReady = false
      state.historyError = messageForApiError(error)
    } finally {
      if (t.identity === identity && t.epoch === historyEpoch) {
        state.historyLoading = false
      }
    }
  }

  async function loadHistory(): Promise<void> {
    await loadHistoryAt(state.historyOffset)
  }

  async function load(): Promise<void> {
    await Promise.all([loadPlan(), loadHistory()])
  }

  async function refresh(): Promise<void> {
    await loadPlan()
  }

  function beginAction(action: PlanState['action']): number | null {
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

  /** 只有**同一笔操作**才能释放锁；旧身份/旧动作的 finally 不得结算新登记。 */
  function endAction(id: number): void {
    if (activeActionId === id) {
      activeActionId = null
      state.action = ''
    }
  }

  /** 冻结足够的事实，核对时按**这次动作自身的副作用**判断。 */
  interface PlanFrozenFacts {
    baseStatus: 'active' | 'paused'
    baseSnoozedUntil: string | null
  }

  /** 明确未写（服务端拒绝）还是结果未知（可能已写）。 */
  function classifyWriteFailure(error: unknown): 'definite' | 'unknown' {
    const apiError = error instanceof ApiError ? error : null
    if (apiError !== null && apiError.reason === 'http' && apiError.status === 409) {
      return 'definite'
    }
    // 离页/销毁会 abort 在途请求（并让结果被标记为 superseded）：
    // 这既不证明服务端没有执行，也不是用户的明确放弃，必须按未知保留。
    if (apiError !== null && (apiError.reason === 'aborted' || apiError.reason === 'superseded')) {
      return 'unknown'
    }
    return isUnconfirmedFailure(error) ? 'unknown' : 'definite'
  }

  async function reconcilePlanWrite(): Promise<void> {
    const entry = state.unresolved
    if (entry === null || entry.kind === 'start') {
      return
    }
    if (!isCurrent()) {
      return
    }
    const target = entry.kind === 'pause' ? 'paused' : entry.kind === 'resume' ? 'active' : null // snooze 没有状态目标
    try {
      const plan = await api.getPlan(planId, scope)
      if (!isCurrent()) {
        return
      }
      if (state.unresolved !== entry) {
        return
      }
      if (plan.version < acceptedVersion) {
        state.reconcileNotice =
          '核对读取的版本比已经确认的状态更旧，不能据此下结论；继续保持未确认。'
        return
      }
      acceptedVersion = Math.max(acceptedVersion, plan.version)
      state.plan = plan
      state.loaded = true
      state.ready = true
      const advanced = plan.version > entry.baseVersion
      const satisfied =
        entry.kind === 'snooze'
          ? advanced &&
            plan.snoozedUntil !== null &&
            // 早已存在的推迟时间、或无关版本变化，不能证明**本次**推迟生效。
            plan.snoozedUntil !== entry.baseSnoozedUntil
          : target !== null && advanced && plan.status === target
      if (satisfied) {
        settleIntent()
        state.actionNotice = '已通过核对确认这次计划操作生效（按未确认处理期间已重新读取计划）。'
        return
      }
      state.reconcileNotice = '核对还没有看到这次操作的结果；继续保持未确认，可稍后再次核对。'
    } catch (error) {
      if (!isCurrent()) {
        return
      }
      if (state.unresolved !== entry) {
        return
      }
      if (error instanceof ApiError && error.code === ApiCode.reviewPlanNotFound) {
        // 单计划读取明确返回不存在：这是能拿到的、最强的删除证据。
        state.deleted = true
        settleIntent()
        state.actionNotice = '已确认这个计划不存在（可能已被删除）。'
        state.reconcileNotice = ''
        return
      }
      state.reconcileNotice = '核对读取没有成功，不能据此得出任何结论；这次操作继续保持未确认。'
    }
  }

  async function runPlanWrite(kind: 'pause' | 'resume' | 'snooze'): Promise<void> {
    if (!canWrite.value || state.plan === null) {
      return
    }
    const baseVersion = state.plan.version
    const frozen: PlanFrozenFacts = {
      baseStatus: state.plan.status,
      baseSnoozedUntil: state.plan.snoozedUntil,
    }
    if (state.plan.status === 'paused' && kind !== 'resume') {
      return
    }
    if (state.plan.status === 'active' && kind === 'resume') {
      return
    }
    if (kind === 'snooze' && state.plan.status !== 'active') {
      return
    }
    const actionId = beginAction(kind)
    if (actionId === null) {
      return
    }
    // 首个有副作用的 await **之前**登记完整发送事实（新页面据此阻止重发）。
    if (!beginIntent({ kind, baseVersion, ...frozen, identity: authEpoch, at: Date.now() })) {
      endAction(actionId)
      return
    }
    const t = writeTicket(kind, baseVersion)
    try {
      const updated = await api.planAction(planId, kind, baseVersion, t.scope)
      // 回执逐项绑定：同一计划、**版本必须前进**、目标状态正确。
      const statusOk =
        kind === 'pause'
          ? updated.status === 'paused'
          : kind === 'resume'
            ? updated.status === 'active'
            : true
      const snoozeOk = kind === 'snooze' ? updated.snoozedUntil !== null : true
      if (updated.id !== planId || updated.version <= baseVersion || !statusOk || !snoozeOk) {
        // 坏回执：可能已写，保留同一操作号，供新页面核对。
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = '服务端的回执与这次操作对不上，已按未确认处理。'
          await reconcilePlanWrite()
        }
        return
      }
      // 回执结构合法：这笔操作已结算。页面是否还在只影响界面更新。
      settleIntent()
      if (!writeStillMine(t)) {
        return
      }
      if (!acceptPlan(updated, true)) {
        // 合法回执，但当前权威状态已经更高：保持最新事实，不倒退、不宣称旧状态。
        state.actionNotice =
          '这次操作的回执早于已经确认的最新计划状态；当前显示保持最新读取，不倒退。'
        return
      }
      state.actionNotice =
        kind === 'pause'
          ? '已暂停这个计划（排期与阶段保持不变）。'
          : kind === 'resume'
            ? '已恢复这个计划。'
            : '已把提醒推迟 24 小时。'
    } catch (error) {
      const outcome = classifyWriteFailure(error)
      if (outcome === 'unknown') {
        markIntentUnresolved()
      } else {
        settleIntent()
      }
      if (!writeStillMine(t)) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      state.actionError = messageForApiError(error)
      if (outcome === 'unknown') {
        state.actionNotice = '结果未确认：计划写没有幂等号，先核对当前计划状态，不要自动重发。'
        await reconcilePlanWrite()
        return
      }
      if (apiError !== null && apiError.reason === 'http' && apiError.status === 409) {
        state.actionNotice = '计划已被其他操作改动，按最新版本重新读取后再决定。'
      }
    } finally {
      endAction(actionId)
    }
  }

  function pause(): Promise<void> {
    return runPlanWrite('pause')
  }

  function resume(): Promise<void> {
    return runPlanWrite('resume')
  }

  function snooze(): Promise<void> {
    return runPlanWrite('snooze')
  }

  function requestDelete(): void {
    if (!canWrite.value || state.plan === null) {
      return
    }
    state.confirmDelete = true
    state.actionError = ''
    state.actionNotice = ''
  }

  function cancelDelete(): void {
    state.confirmDelete = false
  }

  function cancelEarlyStart(): void {
    state.earlyPrompt = false
    state.actionError = ''
    state.actionNotice = ''
  }

  async function deletePlan(): Promise<void> {
    if (!state.confirmDelete || state.plan === null || !canWrite.value) {
      return
    }
    const baseVersion = state.plan.version
    const frozen: PlanFrozenFacts = {
      baseStatus: state.plan.status,
      baseSnoozedUntil: state.plan.snoozedUntil,
    }
    const actionId = beginAction('delete')
    if (actionId === null) {
      return
    }
    state.confirmDelete = false
    if (
      !beginIntent({ kind: 'delete', baseVersion, ...frozen, identity: authEpoch, at: Date.now() })
    ) {
      endAction(actionId)
      return
    }
    const t = writeTicket('delete', baseVersion)
    try {
      await api.deletePlan(planId, baseVersion, t.scope)
      // 只有 204 才算删除成功；api 层已把非 204 当坏回执。
      settleIntent()
      if (!writeStillMine(t)) {
        return
      }
      state.deleted = true
      state.actionNotice = '已删除这个复习计划。'
    } catch (error) {
      const outcome = classifyWriteFailure(error)
      if (outcome === 'unknown') {
        markIntentUnresolved()
      } else {
        settleIntent()
      }
      if (!writeStillMine(t)) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      state.actionError = messageForApiError(error)
      if (outcome === 'unknown') {
        state.actionNotice = '删除结果未确认：先获取计划状态核对，不自动重发。'
        await reconcileDelete()
        return
      }
      if (apiError !== null && apiError.reason === 'http' && apiError.status === 409) {
        state.actionNotice = '计划已被其他操作改动，按最新版本重新读取后再决定。'
      }
    } finally {
      endAction(actionId)
    }
  }

  async function reconcileDelete(): Promise<void> {
    const entry = state.unresolved
    if (entry === null || entry.kind !== 'delete' || !isCurrent()) {
      return
    }
    try {
      await api.getPlan(planId, scope)
      if (state.unresolved !== entry) {
        return
      }
      // 还能读到计划：不能断定删除失败（可能是旧快照），也没有 204。
      state.reconcileNotice = '仍能读到这个计划；没有拿到 204，不能断定删除已经生效。'
    } catch (error) {
      if (state.unresolved !== entry) {
        return
      }
      if (error instanceof ApiError && error.code === ApiCode.reviewPlanNotFound) {
        // 单计划读取明确返回不存在：这是能拿到的、最强的删除证据。
        state.deleted = true
        settleIntent()
        state.actionNotice = '已通过核对确认计划已被删除（单计划读取返回不存在）。'
        return
      }
      state.reconcileNotice = '核对读取没有成功，不能据此得出任何结论；删除继续保持未确认。'
    }
  }

  /** 开始复习（202 返回场次；可能复用已有场次）。 */
  async function start(options: { allowEarly?: boolean } = {}): Promise<void> {
    if (!canStart.value || state.plan === null) {
      return
    }
    const allowEarly = options.allowEarly === true
    const requestId = newReviewRequestId('review_start')
    const baseVersion = state.plan.version
    const actionId = beginAction('start')
    if (actionId === null) {
      return
    }
    state.earlyPrompt = false
    state.startOutcome = null
    if (
      !beginIntent({
        kind: 'start',
        requestId,
        allowEarly,
        baseVersion,
        identity: authEpoch,
        at: Date.now(),
      })
    ) {
      endAction(actionId)
      return
    }
    const t = writeTicket('start', baseVersion)
    t.requestId = requestId
    t.allowEarly = allowEarly
    try {
      const session = await api.startSession(planId, { requestId, allowEarly }, t.scope)
      if (!isOpenSession(session)) {
        // 冲突出现在终态场次：不接纳为「开始成功」，保留完整事实供核对。
        markIntentUnresolved()
        if (writeStillMine(t)) {
          state.actionError = '服务端返回的场次不是进行中的复习，已按未确认处理。'
          await reconcileStart()
        }
        return
      }
      settleIntent()
      if (!writeStillMine(t)) {
        return
      }
      const reused = session.activeRun?.requestId !== requestId
      state.startOutcome = { session, reused }
      state.actionNotice = reused
        ? '这个计划已有一场未结束的复习，本次直接继续那一场（不是新建）。'
        : '已开始这场复习。'
      // 开始成功后立刻重读历史，让「进行中的场次」出现在列表里；失败不影响开始本身。
      if (state.historyReady) {
        await loadHistory()
      }
    } catch (error) {
      const apiError = error instanceof ApiError ? error : null
      if (apiError !== null && apiError.code === ApiCode.reviewPlanNotDue) {
        // 明确未到期：这次开始没有发生；不要留下会锁住新动作的登记。
        settleIntent()
        if (!writeStillMine(t)) {
          return
        }
        state.actionError = messageForApiError(error)
        state.earlyPrompt = true
        state.actionNotice = '这个计划还没有到期；若要提前复习，请明确确认。'
        return
      }
      const outcome = classifyWriteFailure(error)
      if (outcome === 'unknown') {
        markIntentUnresolved()
      } else {
        settleIntent()
      }
      if (!writeStillMine(t)) {
        return
      }
      state.actionError = messageForApiError(error)
      if (outcome === 'unknown') {
        state.actionNotice =
          '开始结果未确认：已冻结这次请求编号与提前复习选择，可同号重放或先核对计划历史。'
        await reconcileStart()
        return
      }
      if (apiError !== null && apiError.reason === 'http' && apiError.status === 409) {
        state.actionNotice = '服务端明确拒绝了这次开始，没有创建新场次。'
      }
    } finally {
      endAction(actionId)
    }
  }

  /** 同号重放：编号与提前选择都沿用冻结事实，不生成新编号。 */
  async function replayStart(): Promise<void> {
    const entry = state.unresolved
    if (entry === null || entry.kind !== 'start' || !isCurrent() || intentOwner === null) {
      return
    }
    const actionId = beginAction('start')
    if (actionId === null) {
      return
    }
    const t = writeTicket('start', entry.baseVersion)
    t.requestId = entry.requestId
    t.allowEarly = entry.allowEarly
    try {
      const session = await api.startSession(
        planId,
        { requestId: entry.requestId, allowEarly: entry.allowEarly },
        t.scope,
      )
      if (!isOpenSession(session)) {
        // 同号重放仍拿到终态场次：保留原登记继续核对。
        if (writeStillMine(t) && state.unresolved === entry) {
          state.actionError = '重放返回的场次不是进行中的复习，继续保持未确认。'
        }
        return
      }
      settleIntent()
      if (!writeStillMine(t) || state.unresolved !== null) {
        return
      }
      state.startOutcome = { session, reused: session.activeRun?.requestId !== entry.requestId }
      state.actionNotice = state.startOutcome.reused
        ? '同号重放成功：服务端复用了已有的进行中场次。'
        : '同号重放成功：已开始这场复习。'
      if (state.historyReady) {
        await loadHistory()
      }
    } catch (error) {
      if (!writeStillMine(t) || state.unresolved !== entry) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      if (apiError !== null && apiError.code === ApiCode.reviewPlanNotDue) {
        // 同一编号不会因为这次重放而变得「到期」；原请求结果仍未知。
        markIntentUnresolved()
        state.actionError = messageForApiError(error)
        state.reconcileNotice = '服务端仍判定未到期；同号重放没有带提前复习选择。'
        return
      }
      markIntentUnresolved()
      state.actionError = messageForApiError(error)
      state.reconcileNotice = '重放仍没有拿到明确回执；未确认记录保留，可继续核对。'
    } finally {
      endAction(actionId)
    }
  }

  /** 有界核对开始：只读第一页历史（一次请求），找进行中的场次。 */
  async function reconcileStart(): Promise<void> {
    const entry = state.unresolved
    if (entry === null || entry.kind !== 'start' || !isCurrent()) {
      return
    }
    try {
      const page = await api.listPlanSessions(
        planId,
        { limit: HISTORY_PAGE_SIZE, offset: 0 },
        scope,
      )
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      state.history = page.items
      state.historyLimit = page.limit
      state.historyOffset = page.offset
      state.historyTotal = page.total
      state.historyHasMore = page.hasMore
      state.historyLoaded = true
      state.historyReady = true
      const open = page.items.find((item) => !isTerminalSummary(item))
      if (open === undefined) {
        state.reconcileNotice =
          '第一页历史里没有进行中的场次；这还不能证明请求一定没有生效，可以同号重放或稍后再核对。'
        return
      }
      // 有进行中的场次：对用户来说下一步一致，但不伪称「这次请求新建成功」。
      settleIntent()
      state.startOutcome = null
      state.actionNotice =
        '已核对：这个计划有一场未结束的复习，可以直接继续（无法仅凭历史确认是否由本次请求创建）。'
      state.reconcileNotice = ''
    } catch (error) {
      if (!isCurrent() || state.unresolved !== entry) {
        return
      }
      state.reconcileNotice = `核对读取没有成功（${messageForApiError(error)}），不能据此得出结论；未确认记录保留。`
    }
  }

  async function reconcile(): Promise<void> {
    const entry = state.unresolved
    if (entry === null) {
      return
    }
    if (entry.kind === 'start') {
      await reconcileStart()
      return
    }
    if (entry.kind === 'delete') {
      await reconcileDelete()
      return
    }
    await reconcilePlanWrite()
  }

  function discardUnresolved(): void {
    if (state.unresolved === null) {
      return
    }
    settleIntent()
    state.actionNotice = '已放弃这条未确认记录；服务端可能仍然保存了它，请以计划真实状态为准。'
  }

  async function historyNext(): Promise<void> {
    if (!state.historyHasMore) {
      return
    }
    // 目标页由服务端回执确认后才落到 state.historyOffset（读失败不推进行号）。
    await loadHistoryAt(state.historyOffset + state.historyLimit)
  }

  async function historyPrev(): Promise<void> {
    if (state.historyOffset <= 0) {
      return
    }
    await loadHistoryAt(Math.max(0, state.historyOffset - state.historyLimit))
  }

  function clearMessages(): void {
    state.actionError = ''
    state.actionNotice = ''
    state.reconcileNotice = ''
  }

  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    epoch += 1
    historyEpoch += 1
    acceptedVersion = 0
    // 旧票据一律作废：新身份开始同名动作时，旧 finally 不能解锁它。
    activeActionId = null
    // 认证作用域变化：跨页面保留的在途/未确认意图整体清空。
    authEpoch = reviewIntentsEpoch(session, session.generation.value, session.state.user?.id)
    intentOwner = null
    state.plan = null
    state.loading = false
    state.loaded = false
    state.ready = false
    state.error = ''
    state.deleted = false
    state.action = ''
    state.actionError = ''
    state.actionNotice = ''
    state.confirmDelete = false
    state.earlyPrompt = false
    state.startOutcome = null
    state.unresolved = null
    state.intentPhase = ''
    state.reconcileNotice = ''
    state.history = []
    state.historyLimit = HISTORY_PAGE_SIZE
    state.historyOffset = 0
    state.historyTotal = 0
    state.historyHasMore = false
    state.historyLoading = false
    state.historyLoaded = false
    state.historyReady = false
    state.historyError = ''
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
    stopGeneration()
    scope.dispose()
  }

  return {
    state,
    get canWrite(): boolean {
      return canWrite.value
    },
    get canStart(): boolean {
      return canStart.value
    },
    get canHistoryNext(): boolean {
      return canHistoryNext.value
    },
    get canHistoryPrev(): boolean {
      return canHistoryPrev.value
    },
    load,
    refresh,
    pause,
    resume,
    snooze,
    requestDelete,
    cancelDelete,
    cancelEarlyStart,
    deletePlan,
    start,
    replayStart,
    reconcile,
    discardUnresolved,
    loadHistory,
    historyNext,
    historyPrev,
    clearMessages,
    dispose,
  }
}

function isOpenSession(session: ReviewSession): boolean {
  return (
    session.status !== 'completed' && session.status !== 'failed' && session.status !== 'cancelled'
  )
}

function isTerminalSummary(summary: ReviewSessionSummary): boolean {
  return (
    summary.status === 'completed' || summary.status === 'failed' || summary.status === 'cancelled'
  )
}
