import { computed, reactive } from 'vue'
import type { ComputedRef } from 'vue'

import type { AiApi } from '@/api/ai/aiApi'
import type { AnswerMode, EducationStage, RunStatus, Subject } from '@/api/ai/enums'
import type { Conversation, Message, Turn } from '@/api/ai/parse'
import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'
import { isPublishableMainResult, isTerminalEvent } from '@/stream/events'
import type { RunStep, RunStreamEvent, VisionCompletion } from '@/stream/events'
import { readRunStream } from '@/stream/runStream'

import { createAttachmentStore } from './attachments'
import type { AttachmentStore } from './attachments'
import { newRequestId } from './ids'

/** 一次写动作在**首次 await 之前**就冻结下来的全部事实。 */
export interface SendIntent {
  requestId: string
  /** 这是哪一种写动作，恢复时用来解释「未决的是哪一件事」。 */
  action: 'ask' | 'retry' | 'clarification'
  /** ask 需要：目标会话。 */
  conversationId: string | null
  /** retry 需要：**父运行**的 request_id（与新编号严格区分）。 */
  parentRequestId: string | null
  /** clarification 需要：专用入口的澄清编号。 */
  clarificationId: string | null
  content: string
  answerMode: AnswerMode
  /** 有序图组；通用补问继承来源时为空数组。 */
  imageIds: string[]
  /** 通用补问的来源运行号（run.id），不是 request_id。 */
  sourceRunId: string | null
}

export type RunPhase =
  'idle' | 'submitting' | 'streaming' | 'stopped' | 'reconciling' | 'unknown' | 'settled'

/**
 * 正式发布的三个阶段。收到终帧只是**候选** ——
 * 必须等这一条流读完且尾部校验通过（或权威事实明确确认），
 * 才允许把结果作为「正式结果」展示给用户。
 */
export type Publication = 'none' | 'candidate' | 'confirmed'

export interface ActiveRun {
  /** 本次意图编号：从冻结那一刻起不再变。 */
  requestId: string
  runId: string | null
  /** 这一轮对应的助手消息 ID —— 实时结果**按它**挂到气泡上，不靠猜。 */
  assistantMessageId: string | null
  phase: RunPhase
  /**
   * 本次运行**持久化**下来的回答偏好（来自 202 回执/历史，不是界面下拉框）。
   * 非 null 才说明这次真的走了 dual_path；legacy 是 null。
   */
  selectedAnswerMode: AnswerMode | null
  draft: string
  steps: RunStep[]
  notices: { code: string; message: string }[]
  lastStage: string | null
  completed: Extract<RunStreamEvent, { kind: 'completed' }> | null
  /**
   * `completed` 是不是已经**确认**可以正式展示。
   * 只收到终帧是 `'candidate'`，尾部没验完之前一律不得对外发布。
   */
  publication: Publication
  error: Extract<RunStreamEvent, { kind: 'error' }> | null
  status: RunStatus | null
  message: string | null
  autoReconciled: boolean
  canRetry: boolean
  /** 有未决的写意图：回执未确认时保留，阻止再次写。 */
  unresolved: boolean
}

export interface HistoryContinuation {
  messageId: string
  sourceRunId: string
  question: string
}

export interface WorkbenchState {
  conversations: Conversation[]
  listLoading: boolean
  listError: string
  listHasMore: boolean
  listOffset: number
  listTotal: number

  currentConversationId: string | null
  messages: Message[]
  historyLoading: boolean
  historyError: string
  historyHasMore: boolean
  historyOffset: number

  draftContent: string
  answerMode: AnswerMode
  newTitle: string
  newSubject: Subject | null
  newStage: EducationStage | null

  creating: boolean
  newConversationOpen: boolean
  createNotice: string
  deleting: boolean
  titleLoadingId: string | null
  renamingId: string | null
  renameNotice: string
  sendNotice: string
  /** 历史失败运行的只读预检；不是已发出的重试写请求。 */
  retryPreparingMessageId: string | null

  run: ActiveRun | null
  pendingIntent: SendIntent | null

  clarificationId: string
  clarificationQuestion: string
  clarificationInput: string
  clarificationPending: boolean
  clarificationNotice: string
}

export interface WorkbenchStore {
  readonly state: WorkbenchState
  readonly attachments: AttachmentStore
  readonly publishedAnswer: ComputedRef<ReturnType<typeof publishableOf>>
  readonly publishedClarification: ComputedRef<ReturnType<typeof publishableOf>>
  readonly visionOutcome: ComputedRef<VisionCompletion | null>
  readonly hasIllegalResult: ComputedRef<boolean>
  /** 历史里可以继续的补问（刷新后也还在）。 */
  readonly historyContinuations: ComputedRef<HistoryContinuation[]>
  readonly hasUnresolvedIntent: ComputedRef<boolean>

  mount: () => void
  dispose: () => void
  loadConversations: (reset?: boolean) => Promise<void>
  createConversation: () => Promise<boolean>
  selectConversation: (conversationId: string) => Promise<void>
  deleteConversation: (conversationId: string) => Promise<void>
  loadConversationForRename: (conversationId: string) => Promise<Conversation | null>
  renameConversation: (
    conversationId: string,
    title: string,
    expectedVersion: number,
  ) => Promise<boolean>
  loadOlderMessages: () => Promise<void>
  reloadHistory: () => Promise<void>
  send: () => Promise<void>
  stopReceiving: () => Promise<void>
  reconcile: () => Promise<void>
  retry: () => Promise<void>
  canRetryMessage: (messageId: string) => boolean
  retryMessage: (messageId: string) => Promise<void>
  submitClarification: () => Promise<void>
  startFollowUp: (sourceRunId: string, question: string, imageIds?: string[]) => Promise<void>
  /** 显式放弃未决意图：之后才允许用户重新开始一次新的写动作。 */
  abandonUnresolvedIntent: () => void
}

const LIST_PAGE_SIZE = 20
const HISTORY_PAGE_SIZE = 20

/**
 * 已确认的终帧：只有整条流读完、尾部校验通过（或权威事实确认）之后才非 null。
 * 「正式结果区」里的每一样东西（答案、视觉事实、非法组合提示）都必须走这道门，
 * 否则终帧后的非法尾部就会先展示再撤销，等于把候选泄漏给了用户。
 */
function confirmedOutcome(run: ActiveRun | null) {
  return run !== null && run.publication === 'confirmed' ? run.completed : null
}

function publishableOf(run: ActiveRun | null) {
  const result = confirmedOutcome(run)?.mainResult ?? null
  if (result === null || !isPublishableMainResult(result)) {
    return null
  }
  return result
}

function emptyRun(requestId: string): ActiveRun {
  return reactive<ActiveRun>({
    requestId,
    runId: null,
    assistantMessageId: null,
    phase: 'submitting',
    selectedAnswerMode: null,
    draft: '',
    steps: [],
    notices: [],
    lastStage: null,
    completed: null,
    publication: 'none',
    error: null,
    status: null,
    message: null,
    autoReconciled: false,
    canRetry: false,
    unresolved: false,
  })
}

function emptyState(): WorkbenchState {
  return reactive<WorkbenchState>({
    conversations: [],
    listLoading: false,
    listError: '',
    listHasMore: false,
    listOffset: 0,
    listTotal: 0,

    currentConversationId: null,
    messages: [],
    historyLoading: false,
    historyError: '',
    historyHasMore: false,
    historyOffset: 0,

    draftContent: '',
    answerMode: 'auto',
    newTitle: '',
    newSubject: null,
    newStage: null,

    creating: false,
    newConversationOpen: false,
    createNotice: '',
    deleting: false,
    titleLoadingId: null,
    renamingId: null,
    renameNotice: '',
    sendNotice: '',
    retryPreparingMessageId: null,

    run: null,
    pendingIntent: null,

    clarificationId: '',
    clarificationQuestion: '',
    clarificationInput: '',
    clarificationPending: false,
    clarificationNotice: '',
  })
}

export function createWorkbench(session: SessionStore, api: AiApi): WorkbenchStore {
  const state = reactive<WorkbenchState>(emptyState())

  const attachments = createAttachmentStore(api)
  // 只采纳已确认的子运行事实；跨会话保留、换账号清理。刷新依赖后端 has_retry。
  const retriedRunIds = reactive(new Set<string>())

  let authScope: RequestScope | null = null
  let viewEpoch = 0
  const liveOps = new Set<{ abort: () => void }>()
  let retryPreparation: Op | null = null
  let creationOp: Op | null = null
  let titleReader: Op | null = null
  let titleWriter: RequestScope | null = null

  interface Op {
    scope: RequestScope
    viewEpoch: number
    abort: () => void
    done: () => void
  }

  function beginOp(): Op {
    mount()
    const epoch = viewEpoch
    const controller = new AbortController()
    const entry = {
      abort: (): void => {
        if (!controller.signal.aborted) {
          controller.abort()
        }
      },
    }
    liveOps.add(entry)
    const scope: RequestScope = {
      generation: authScope?.generation ?? 0,
      signal: controller.signal,
      isCurrent: () => epoch === viewEpoch && authScope !== null && authScope.isCurrent(),
      dispose: entry.abort,
    }
    return { scope, viewEpoch: epoch, abort: entry.abort, done: () => liveOps.delete(entry) }
  }

  function opIsCurrent(op: Op): boolean {
    return op.viewEpoch === viewEpoch && op.scope.isCurrent()
  }

  function abortLiveOps(): void {
    for (const entry of liveOps) {
      entry.abort()
    }
    liveOps.clear()
  }

  function bumpViewEpoch(): void {
    viewEpoch += 1
    abortLiveOps()
    retryPreparation = null
    state.retryPreparingMessageId = null
    titleReader = null
    state.titleLoadingId = null
  }

  /** 清掉当前账号在工作台里的**全部私有数据**。 */
  function resetAccountPrivateState(): void {
    bumpViewEpoch()
    retriedRunIds.clear()
    creationOp = null
    titleWriter = null
    attachments.clear()
    const fresh = emptyState()
    Object.assign(state, fresh)
  }

  /**
   * 认证代次一变（重新登录/退出/明确失效），旧 scope 会中止。
   * 这时必须**立刻**清掉旧账号的私有数据并丢掉 scope 引用，
   * 否则下一次 mount 会继续用已经失效的 scope，新账号什么也读不出来。
   */
  function onAuthGenerationChanged(): void {
    resetAccountPrivateState()
    authScope = null
  }

  function mount(): void {
    if (authScope !== null && authScope.isCurrent()) {
      return
    }
    if (authScope !== null) {
      authScope.dispose()
      authScope = null
    }
    authScope = session.createScope()
    authScope.signal.addEventListener('abort', onAuthGenerationChanged, { once: true })
  }

  function dispose(): void {
    // 离开页面：作废在途动作、撤销本地图片引用。刻意**不**销毁 scope，
    // 也不清会话/历史 —— 同一账号回到页面时还能继续用；跨账号隔离由代次监听负责。
    bumpViewEpoch()
    attachments.clear()
    state.run = null
    state.pendingIntent = null
    state.clarificationId = ''
    state.clarificationQuestion = ''
  }

  function noteRetried(runId: string): void {
    retriedRunIds.add(runId)
    if (state.run?.runId === runId) state.run.canRetry = false
  }

  function mergeMessages(incoming: Message[]): void {
    const byId = new Map<string, Message>()
    for (const message of state.messages) {
      byId.set(message.id, message)
    }
    for (const message of incoming) {
      if (message.run?.hasRetry === true && message.run.runId !== null)
        noteRetried(message.run.runId)
      byId.set(message.id, message)
    }
    state.messages = [...byId.values()].sort((left, right) => {
      if (left.sequenceNumber !== right.sequenceNumber) {
        return left.sequenceNumber - right.sequenceNumber
      }
      return left.id < right.id ? -1 : left.id > right.id ? 1 : 0
    })
  }

  function applyTurn(turn: Turn): void {
    if (turn.run.hasRetry === true) noteRetried(turn.run.id)
    if (turn.run.retryOfRunId !== null) noteRetried(turn.run.retryOfRunId)
    mergeMessages([turn.userMessage, turn.assistantMessage])
    const run = state.run
    if (run !== null && run.requestId === turn.run.requestId) {
      run.runId = turn.run.id
      run.status = turn.run.status
      run.assistantMessageId = turn.assistantMessage.id || turn.run.assistantMessageId
      run.selectedAnswerMode = turn.run.answerMode
    }
    if (turn.imageClarification !== null) {
      // 图片澄清恢复入口：终帧丢失时也能从权威 turn 里拿回来。
      state.clarificationId = turn.imageClarification.id
      state.clarificationQuestion = turn.imageClarification.questionContent
    }
  }

  // ————————————————————— 会话列表 —————————————————————

  async function loadConversations(reset = false): Promise<void> {
    const op = beginOp()
    state.listLoading = true
    state.listError = ''
    try {
      const offset = reset ? 0 : state.listOffset
      const page = await api.listConversations({ limit: LIST_PAGE_SIZE, offset }, op.scope)
      if (!opIsCurrent(op)) {
        return
      }
      const byId = new Map(state.conversations.map((item) => [item.id, item]))
      for (const item of page.items) {
        const known = byId.get(item.id)
        if (known === undefined || known.version <= item.version) byId.set(item.id, item)
      }
      state.conversations = [...byId.values()]
      state.listOffset = offset + page.items.length
      state.listHasMore = page.hasMore
      state.listTotal = page.total
    } catch (error) {
      if (!opIsCurrent(op)) {
        return
      }
      state.listError = messageForApiError(error)
    } finally {
      op.done()
      if (op.viewEpoch === viewEpoch) {
        state.listLoading = false
      }
    }
  }

  async function createConversation(): Promise<boolean> {
    if (state.creating) {
      return false
    }
    const op = beginOp()
    creationOp = op
    state.creating = true
    state.createNotice = ''
    state.sendNotice = ''
    try {
      const created = await api.createConversation(
        {
          title: state.newTitle.trim() === '' ? undefined : state.newTitle.trim(),
          subject: state.newSubject ?? undefined,
          educationStage: state.newStage ?? undefined,
        },
        op.scope,
      )
      if (!opIsCurrent(op)) {
        return false
      }
      state.conversations = [
        created,
        ...state.conversations.filter((item) => item.id !== created.id),
      ]
      state.newTitle = ''
      await selectConversation(created.id)
      return true
    } catch (error) {
      if (!opIsCurrent(op)) {
        return false
      }
      state.sendNotice = `创建会话结果未确认：${messageForApiError(error)}请刷新列表核对后再决定是否重试。`
      state.createNotice = state.sendNotice
      return false
    } finally {
      op.done()
      if (creationOp === op) {
        creationOp = null
        state.creating = false
      }
    }
  }

  async function selectConversation(conversationId: string): Promise<void> {
    bumpViewEpoch()
    attachments.clear()
    state.currentConversationId = conversationId
    state.messages = []
    state.historyOffset = 0
    state.historyHasMore = false
    state.historyError = ''
    state.run = null
    state.pendingIntent = null
    state.sendNotice = ''
    state.clarificationId = ''
    state.clarificationQuestion = ''
    state.clarificationInput = ''
    state.clarificationNotice = ''
    await reloadHistory()
  }

  async function deleteConversation(conversationId: string): Promise<void> {
    const target = state.conversations.find((item) => item.id === conversationId)
    if (target === undefined || state.deleting) {
      return
    }
    const op = beginOp()
    state.deleting = true
    state.sendNotice = ''
    try {
      await api.deleteConversation(conversationId, target.version, op.scope)
      if (!opIsCurrent(op)) {
        return
      }
      state.conversations = state.conversations.filter((item) => item.id !== conversationId)
      if (state.currentConversationId === conversationId) {
        bumpViewEpoch()
        attachments.clear()
        state.currentConversationId = null
        state.messages = []
        state.run = null
        state.pendingIntent = null
      }
    } catch (error) {
      if (!opIsCurrent(op)) {
        return
      }
      if (error instanceof ApiError && error.code === ApiCode.conversationUpdateConflict) {
        state.sendNotice = '这个会话已被其他操作改动。已为你刷新列表，请重新确认后再删除。'
        await loadConversations(true)
      } else {
        state.sendNotice = `删除失败：${messageForApiError(error)}`
      }
    } finally {
      op.done()
      state.deleting = false
    }
  }

  /** 编辑前读最新版本；只更新列表元数据，不清消息、草稿或当前运行。 */
  async function loadConversationForRename(conversationId: string): Promise<Conversation | null> {
    const op = beginOp()
    titleReader = op
    state.titleLoadingId = conversationId
    state.renameNotice = ''
    try {
      const updated = await api.getConversation(conversationId, op.scope)
      if (!opIsCurrent(op) || titleReader !== op) return null
      const known = state.conversations.find((item) => item.id === conversationId)
      if (updated.id !== conversationId || known === undefined || updated.version < known.version) {
        throw new Error('invalid conversation receipt')
      }
      state.conversations = state.conversations.map((item) =>
        item.id === conversationId ? updated : item,
      )
      return updated
    } catch (error) {
      if (opIsCurrent(op) && titleReader === op)
        state.renameNotice = `读取会话名称失败：${messageForApiError(error)}`
      return null
    } finally {
      op.done()
      if (titleReader === op) {
        titleReader = null
        state.titleLoadingId = null
      }
    }
  }

  async function renameConversation(
    conversationId: string,
    title: string,
    expectedVersion: number,
  ): Promise<boolean> {
    const normalized = title.trim()
    if (normalized === '' || [...normalized].length > 200) {
      state.renameNotice = '会话名称请输入 1–200 个字符。'
      return false
    }
    if (titleWriter !== null || state.titleLoadingId !== null || state.deleting) return false
    const known = state.conversations.find((item) => item.id === conversationId)
    if (known === undefined) return false
    mount()
    // 标题更新属于账号下的原会话，不因切换聊天面板而借用新会话身份。
    const scope = session.createScope()
    titleWriter = scope
    state.renamingId = conversationId
    state.renameNotice = ''
    try {
      const updated = await api.renameConversation(
        conversationId,
        normalized,
        expectedVersion,
        scope,
      )
      if (!scope.isCurrent() || titleWriter !== scope) return false
      const latest = state.conversations.find((item) => item.id === conversationId)
      if (
        updated.id !== conversationId ||
        updated.title !== normalized ||
        updated.version <= expectedVersion ||
        latest === undefined ||
        updated.version < latest.version
      )
        throw new Error('invalid conversation receipt')
      state.conversations = state.conversations.map((item) =>
        item.id === conversationId ? updated : item,
      )
      state.renameNotice = '会话名称已保存。'
      return true
    } catch (error) {
      if (!scope.isCurrent() || titleWriter !== scope) return false
      state.renameNotice =
        error instanceof ApiError && error.code === ApiCode.conversationUpdateConflict
          ? '会话已被其他操作更新。请读取最新版本、核对名称后再次保存；你的输入已保留。'
          : `名称保存未确认：${messageForApiError(error)}请读取最新版本核对，不会自动重试。`
      return false
    } finally {
      scope.dispose()
      if (titleWriter === scope) {
        titleWriter = null
        state.renamingId = null
      }
    }
  }

  // ————————————————————— 历史 —————————————————————

  async function loadMessagesPage(offset: number): Promise<void> {
    const conversationId = state.currentConversationId
    if (conversationId === null) {
      return
    }
    const op = beginOp()
    state.historyLoading = true
    state.historyError = ''
    try {
      const page = await api.listMessages(
        conversationId,
        { limit: HISTORY_PAGE_SIZE, offset },
        op.scope,
      )
      if (!opIsCurrent(op) || state.currentConversationId !== conversationId) {
        return
      }
      mergeMessages(page.items)
      state.historyOffset = offset + page.items.length
      state.historyHasMore = page.hasMore
    } catch (error) {
      if (!opIsCurrent(op)) {
        return
      }
      state.historyError = messageForApiError(error)
    } finally {
      op.done()
      if (op.viewEpoch === viewEpoch) {
        state.historyLoading = false
      }
    }
  }

  async function reloadHistory(): Promise<void> {
    state.historyOffset = 0
    await loadMessagesPage(0)
  }

  async function loadOlderMessages(): Promise<void> {
    await loadMessagesPage(state.historyOffset)
  }

  // ————————————————————— 运行 —————————————————————

  function applyStreamEvent(run: ActiveRun, event: RunStreamEvent): void {
    switch (event.kind) {
      case 'started':
        run.runId = event.runId
        return
      case 'progress':
        run.lastStage = event.stage
        return
      case 'delta':
        run.draft += event.content
        return
      case 'notice':
        run.notices.push({ code: event.code, message: event.message })
        return
      case 'step':
        run.steps.push(event.step)
        return
      case 'completed':
        // 只是**候选**：这一批字节里后面还可能跟着非法事件或半帧，
        // 确认要等整条流读完（见 confirmPublication）。
        run.completed = event
        run.publication = 'candidate'
        run.status = 'completed'
        return
      case 'error':
        run.error = event
        run.canRetry = event.retryable && (run.runId === null || !retriedRunIds.has(run.runId))
        return
    }
  }

  /** 协议矛盾、断流等失败时：撤销这一流**尚未被权威确认**的候选展示。 */
  function revokeTentative(run: ActiveRun): void {
    run.completed = null
    run.publication = 'none'
    run.error = null
  }

  /**
   * 把这一条流的终帧候选提交为**正式发布**。
   * 只有整条流读完、尾部校验通过（或权威查询明确确认）之后才调用；
   * 步骤与明确标注的草稿不属于正式发布，仍然实时展示。
   * 澄清的**可提交入口**与答案正文受同一道门槛保护。
   */
  function confirmPublication(run: ActiveRun): void {
    if (run.publication !== 'candidate' || run.completed === null) {
      return
    }
    run.publication = 'confirmed'
    run.phase = 'settled'
    run.unresolved = false
    const vision = run.completed.vision
    if (vision?.clarificationId !== null && vision?.clarificationId !== undefined) {
      // 已确认的视觉事实 → 可提交的澄清状态（按 clarification_id 专用入口）。
      state.clarificationId = vision.clarificationId
      state.clarificationQuestion = vision.prompt ?? state.clarificationQuestion
    }
  }

  function settleFromTurn(run: ActiveRun, turn: Turn, pendingMessage: string | null): void {
    run.status = turn.run.status
    run.runId = turn.run.id
    run.assistantMessageId = turn.assistantMessage.id || run.assistantMessageId
    run.selectedAnswerMode = turn.run.answerMode
    run.canRetry =
      (turn.run.status === 'failed' || turn.run.status === 'cancelled') &&
      turn.run.hasRetry !== true &&
      !retriedRunIds.has(turn.run.id)
    if (turn.run.status === 'completed') {
      // 权威事实说这次运行完成了 → 运行状态收口（用户可以继续做事）。
      //
      // 但**不**据此把这一流的终帧候选转成正式发布：核对只能证明「服务端的上一次运行
      // 完成了」，证明不了「我们整条流读完了、尾部没有非法事件」。取消/中止之后
      // 复活一个没验完的候选，正是复核里「取消不复活旧候选」要禁止的事；
      // 这一轮的正文以**权威助手消息**为准（applyTurn 已经把它落到同一个气泡上）。
      run.phase = 'settled'
      run.unresolved = false
      run.message = null
      return
    }
    if (turn.run.status === 'failed' || turn.run.status === 'cancelled') {
      run.phase = 'settled'
      run.unresolved = false
      run.message =
        turn.run.status === 'cancelled'
          ? '这次运行已被取消。'
          : `运行失败${turn.run.errorCode === null ? '' : `（${turn.run.errorCode}）`}。`
      return
    }
    // pending / running：还没结束，意图仍未决，等用户显式动作或下一次核对。
    run.phase = 'unknown'
    run.unresolved = true
    run.message = pendingMessage ?? '运行仍在进行或状态未确认，可稍后重新查询。'
  }

  async function reconcileRun(
    run: ActiveRun,
    options: { automatic?: boolean; pendingMessage?: string | null } = {},
  ): Promise<void> {
    const op = beginOp()
    run.phase = 'reconciling'
    try {
      const turn = await api.getRun(run.requestId, op.scope)
      if (!opIsCurrent(op)) {
        return
      }
      if (turn.run.requestId !== run.requestId) {
        // 核对回来的**不是**这次请求的运行：绝不能据它收口，
        // 否则会把另一个运行的状态（甚至「已完成」）错安到这次意图上。
        run.phase = 'unknown'
        run.unresolved = true
        run.message = '核对返回的运行编号与本次请求不一致，已忽略这次结果；可以稍后重新查询。'
        return
      }
      applyTurn(turn)
      settleFromTurn(run, turn, options.pendingMessage ?? null)
    } catch (error) {
      if (!opIsCurrent(op)) {
        return
      }
      run.phase = 'unknown'
      run.unresolved = true
      if (error instanceof ApiError && error.status === 404) {
        // 单次 404 不证明原写请求永远不会落库。
        run.message = '暂时查不到这次运行的结果，这不代表提问没有提交。可以稍后重新查询。'
      } else {
        run.message = `核对运行状态失败：${messageForApiError(error)}`
      }
    } finally {
      op.done()
      if (options.automatic === true) {
        run.autoReconciled = true
      }
    }
  }

  async function streamRun(run: ActiveRun): Promise<void> {
    const op = beginOp()
    run.phase = 'streaming'
    run.message = null
    try {
      const response = await api.openRunStream(run.requestId, op.scope)
      if (!opIsCurrent(op)) {
        return
      }
      const terminal = await readRunStream(
        response.body,
        { requestId: run.requestId, runId: run.runId },
        (event) => {
          if (!opIsCurrent(op)) {
            return
          }
          // legacy 与 dual_path 的收口要求不同，按**本次运行持久化的选择事实**分：
          // 选中过 dual_path 却收到没有主结果也没有视觉事实的收口帧，是协议矛盾。
          if (event.kind === 'completed' && event.legacy && run.selectedAnswerMode !== null) {
            throw new ApiError({
              reason: 'local',
              code: ApiCode.streamProtocolViolation,
              message: 'dual_path run completed without a main result',
            })
          }
          applyStreamEvent(run, event)
        },
        { signal: op.scope.signal },
      )
      if (!opIsCurrent(op)) {
        return
      }
      if (terminal !== null && isTerminalEvent(terminal)) {
        if (terminal.kind === 'error') {
          run.phase = 'settled'
          run.unresolved = false
          run.canRetry = terminal.retryable
          run.message = terminal.message === '' ? '运行中途失败。' : terminal.message
        } else if (
          terminal.kind === 'completed' &&
          terminal.mainResult === null &&
          terminal.vision === null
        ) {
          // 没有主结果也没有视觉事实的合法 legacy 收口：它只说明「这一轮结束了」，
          // 正文必须来自**权威**事实，delta 草稿绝不能冒充最终答案。
          // 走一次权威读取：查到了就按权威正文/状态更新**同一个**助手气泡，
          // 查不到就停在可核对的受控状态，绝不假定完成。
          await reconcileRun(run, {
            pendingMessage: '这一轮已经收口，但还没查到权威结果。可以稍后重新查询。',
          })
        } else {
          // 整条流读完、尾部校验通过 → 现在才允许正式发布。
          confirmPublication(run)
        }
      }
    } catch (error) {
      if (!opIsCurrent(op)) {
        return
      }
      // 断流/超时/协议矛盾：撤销尚未被权威确认的候选展示，再去核对。
      revokeTentative(run)
      run.message = messageForApiError(error)
      await reconcileRun(run, { automatic: true })
    } finally {
      op.done()
    }
  }

  async function submitIntent(intent: SendIntent): Promise<void> {
    const run = emptyRun(intent.requestId)
    state.run = run
    const op = beginOp()
    try {
      let turn: Turn
      if (intent.action === 'retry') {
        if (intent.parentRequestId === null) {
          throw new ApiError({
            reason: 'local',
            code: ApiCode.invalidRequest,
            message: 'retry intent without a parent run',
          })
        }
        // 新编号只作为新运行的编号；父运行的编号单独传，两者绝不混用。
        turn = await api.retryRun(intent.parentRequestId, intent.requestId, op.scope)
      } else if (intent.action === 'clarification') {
        if (intent.clarificationId === null) {
          throw new ApiError({
            reason: 'local',
            code: ApiCode.invalidImageClarificationId,
            message: 'clarification intent without an id',
          })
        }
        const result = await api.answerClarification(
          intent.clarificationId,
          { requestId: intent.requestId, content: intent.content },
          op.scope,
        )
        turn = result.continuation
      } else {
        if (intent.conversationId === null) {
          throw new ApiError({
            reason: 'local',
            code: ApiCode.invalidConversationId,
            message: 'ask intent without a conversation',
          })
        }
        turn = await api.ask(
          intent.conversationId,
          {
            requestId: intent.requestId,
            content: intent.content,
            answerMode: intent.answerMode,
            imageIds: intent.imageIds.length === 0 ? undefined : intent.imageIds,
            sourceRunId: intent.sourceRunId ?? undefined,
          },
          op.scope,
        )
      }
      if (!opIsCurrent(op)) {
        return
      }
      if (
        intent.action === 'retry' &&
        (turn.run.requestId !== intent.requestId ||
          turn.run.conversationId !== intent.conversationId ||
          turn.run.mode !== 'main' ||
          turn.assistantMessage.conversationId !== intent.conversationId ||
          turn.userMessage.conversationId !== intent.conversationId ||
          turn.assistantMessage.role !== 'assistant' ||
          turn.userMessage.role !== 'user' ||
          turn.run.assistantMessageId !== turn.assistantMessage.id)
      ) {
        throw new ApiError({
          reason: 'local',
          code: ApiCode.malformedResponse,
          message: 'retry response identity mismatch',
        })
      }
      if (intent.action === 'retry') {
        const parent = state.messages.find(
          (entry) => entry.run?.requestId === intent.parentRequestId,
        )
        if (parent?.run?.runId != null) noteRetried(parent.run.runId)
      }
      applyTurn(turn)
      state.pendingIntent = null
      if (intent.action === 'ask') {
        state.draftContent = ''
      }
      if (intent.action === 'clarification') {
        state.clarificationInput = ''
      }
      await streamRun(run)
    } catch (error) {
      if (!opIsCurrent(op)) {
        return
      }
      // 无论哪种失败，都保留**同一个** request_id 与完整意图。
      state.pendingIntent = intent
      run.phase = 'unknown'
      run.unresolved = true
      if (
        intent.action === 'retry' &&
        error instanceof ApiError &&
        error.code === ApiCode.agentRunRetryConflict
      ) {
        const parent = state.messages.find(
          (entry) => entry.run?.requestId === intent.parentRequestId,
        )
        if (parent?.run?.runId != null) noteRetried(parent.run.runId)
      }
      if (error instanceof ApiError && error.status === 409) {
        run.message = `提交被拒绝：${messageForApiError(error)}`
        return
      }
      run.message = `提交结果未确认：${messageForApiError(error)}`
      if (!run.autoReconciled) {
        await reconcileRun(run, { automatic: true, pendingMessage: run.message })
      }
    } finally {
      op.done()
    }
  }

  /**
   * 图片就绪校验：**普通发送与所有补问入口共用同一份判定**。
   *
   * 只要用户选中的图里还有上传失败或尚未完成的，就不能发写请求 ——
   * 尤其是不能靠「把没就绪的过滤掉」把整组替换悄悄退化成继承原图组。
   * 返回 null 表示可以发；返回文案表示必须拦下（此时零写请求）。
   */
  function imageReadinessBlocker(): string | null {
    if (attachments.drafts.some((draft) => draft.status === 'failed')) {
      return '有图片上传失败。请重试上传或显式移除它们，再发送这次提问。'
    }
    if (attachments.busy) {
      return '图片还在上传，请等上传完成后再发送。'
    }
    return null
  }

  async function send(): Promise<void> {
    if (retryPreparation !== null) return
    const conversationId = state.currentConversationId
    const content = state.draftContent.trim()
    if (conversationId === null || content === '') {
      return
    }
    // 有图片没有确认成功时，绝不能悄悄降级成纯文本提问。
    const blocker = imageReadinessBlocker()
    if (blocker !== null) {
      state.sendNotice = blocker
      return
    }
    if (state.run?.unresolved === true) {
      state.sendNotice =
        '上一次提问的结果还没有确认。请先重新查询运行状态，或显式放弃那次提问，再发新问题。'
      return
    }
    if (
      state.run !== null &&
      (state.run.phase === 'submitting' || state.run.phase === 'streaming')
    ) {
      return
    }
    const intent: SendIntent = {
      requestId: newRequestId(),
      action: 'ask',
      conversationId,
      parentRequestId: null,
      clarificationId: null,
      content,
      answerMode: state.answerMode,
      imageIds: attachments.readyImageIds(),
      sourceRunId: null,
    }
    state.sendNotice = ''
    state.clarificationNotice = ''
    attachments.clear()
    await submitIntent(intent)
  }

  async function startFollowUp(
    sourceRunId: string,
    question: string,
    imageIds?: string[],
  ): Promise<void> {
    if (retryPreparation !== null) return
    const conversationId = state.currentConversationId
    const content = question.trim()
    if (conversationId === null || content === '') {
      return
    }
    // 与普通发送**共用**同一道图片就绪门槛：补问同样消费用户选中的图片，
    // 不能因为它走的是 continuation 入口就放行未就绪的图。
    const blocker = imageReadinessBlocker()
    if (blocker !== null) {
      state.sendNotice = blocker
      return
    }
    const ready = attachments.readyImageIds()
    if (imageIds !== undefined && imageIds.length > 0 && ready.length !== imageIds.length) {
      // 调用方声明了替换图组，但本地并没有一样多的就绪图（例如中途被判定失败）。
      // 绝不能过滤掉失败项凑数 —— 那会把「替换」悄悄变成「继承来源图组」。
      state.sendNotice = '已选择的替换图片尚未就绪。请重试上传，或显式移除它们后再继续。'
      return
    }
    if (state.run?.unresolved === true) {
      state.sendNotice =
        '上一次提问的结果还没有确认。请先重新查询运行状态，或显式放弃那次提问，再发新问题。'
      return
    }
    const intent: SendIntent = {
      requestId: newRequestId(),
      action: 'ask',
      conversationId,
      parentRequestId: null,
      clarificationId: null,
      content,
      answerMode: state.answerMode,
      // 本地选了图就是**整组有序替换**；一张没选才是继承来源图组（不能把 [] 当清空）。
      imageIds: ready,
      sourceRunId,
    }
    state.clarificationInput = ''
    await submitIntent(intent)
  }

  async function stopReceiving(): Promise<void> {
    const run = state.run
    if (run === null) {
      return
    }
    bumpViewEpoch()
    run.phase = 'stopped'
    const stoppedMessage = '已停止接收，正在确认运行状态。'
    run.message = stoppedMessage
    await reconcileRun(run, { pendingMessage: stoppedMessage })
  }

  async function reconcile(): Promise<void> {
    const run = state.run
    if (run === null) {
      return
    }
    await reconcileRun(run)
  }

  async function retry(): Promise<void> {
    if (retryPreparation !== null || runBusy()) return
    const run = state.run
    if (run === null || run.runId === null) {
      return
    }
    if (!run.canRetry || retriedRunIds.has(run.runId)) {
      state.sendNotice = '当前运行不满足主动重试的条件。'
      return
    }
    if (run.unresolved) {
      state.sendNotice = '上一次动作的结果还没有确认，请先重新查询或显式放弃。'
      return
    }
    const conversationId = state.currentConversationId
    if (conversationId === null) {
      return
    }
    const retryRequestId = newRequestId()
    const intent: SendIntent = {
      requestId: retryRequestId,
      action: 'retry',
      conversationId,
      parentRequestId: run.requestId,
      clarificationId: null,
      content: '',
      answerMode: run.selectedAnswerMode ?? state.answerMode,
      imageIds: [],
      sourceRunId: null,
    }
    state.sendNotice = ''
    await submitIntent(intent)
  }

  function runBusy(): boolean {
    return (
      state.run?.phase === 'submitting' ||
      state.run?.phase === 'streaming' ||
      state.run?.phase === 'reconciling'
    )
  }

  /** 历史投影只决定是否显示入口；真正的重试资格还要 GET 权威运行。 */
  function canRetryMessage(messageId: string): boolean {
    const message = state.messages.find((entry) => entry.id === messageId)
    return (
      message !== undefined &&
      message.conversationId === state.currentConversationId &&
      message.role === 'assistant' &&
      message.status === 'failed' &&
      message.run !== null &&
      message.run.runId !== null &&
      message.run.hasRetry !== true &&
      !retriedRunIds.has(message.run.runId) &&
      (message.run.status === 'failed' || message.run.status === 'cancelled')
    )
  }

  async function retryMessage(messageId: string): Promise<void> {
    if (
      retryPreparation !== null ||
      runBusy() ||
      state.run?.unresolved === true ||
      state.historyLoading
    )
      return
    if (!canRetryMessage(messageId)) return
    const message = state.messages.find((entry) => entry.id === messageId)!
    const target = {
      messageId: message.id,
      messageVersion: message.version,
      conversationId: message.conversationId,
      requestId: message.run!.requestId,
      runId: message.run!.runId,
    }
    const currentRun = state.run
    const op = beginOp()
    retryPreparation = op
    state.retryPreparingMessageId = messageId
    state.sendNotice = ''
    try {
      const turn = await api.getRun(target.requestId, op.scope)
      if (!opIsCurrent(op) || retryPreparation !== op || state.run !== currentRun) return
      const displayed = state.messages.find((entry) => entry.id === target.messageId)
      if (!canRetryMessage(target.messageId) || displayed === undefined) {
        state.sendNotice = '历史消息状态已更新，未发起新的重试。'
        return
      }
      if (
        turn.run.id !== target.runId ||
        turn.run.requestId !== target.requestId ||
        turn.run.conversationId !== target.conversationId ||
        turn.run.mode !== 'main' ||
        turn.run.assistantMessageId !== target.messageId ||
        turn.assistantMessage.id !== target.messageId ||
        turn.assistantMessage.conversationId !== target.conversationId ||
        turn.assistantMessage.role !== 'assistant' ||
        turn.assistantMessage.version < Math.max(target.messageVersion, displayed.version) ||
        turn.userMessage.conversationId !== target.conversationId ||
        turn.userMessage.role !== 'user' ||
        turn.userMessage.status !== 'completed'
      ) {
        state.sendNotice = '核对返回的运行与这条历史消息不一致，已停止重试。'
        return
      }
      if (
        (turn.run.status !== 'failed' && turn.run.status !== 'cancelled') ||
        turn.assistantMessage.status !== 'failed'
      ) {
        applyTurn(turn)
        state.sendNotice = '这次运行已不满足失败重试条件，已更新历史消息；没有发起新运行。'
        return
      }
      if (turn.run.hasRetry === true) {
        noteRetried(turn.run.id)
        state.sendNotice = '这次运行已经创建过一次重试，不能再次重试同一个运行。'
        return
      }
      // 唯一新编号只生成一次；原题、图组、模式、来源由后端继承，不读当前草稿。
      const intent: SendIntent = {
        requestId: newRequestId(),
        action: 'retry',
        conversationId: target.conversationId,
        parentRequestId: target.requestId,
        clarificationId: null,
        content: '',
        answerMode: turn.run.answerMode ?? 'auto',
        imageIds: [],
        sourceRunId: null,
      }
      retryPreparation = null
      state.retryPreparingMessageId = null
      await submitIntent(intent)
    } catch (error) {
      if (!opIsCurrent(op) || retryPreparation !== op) return
      state.sendNotice = `无法确认原运行状态，未发起重试：${messageForApiError(error)}`
    } finally {
      op.done()
      if (retryPreparation === op) {
        retryPreparation = null
        state.retryPreparingMessageId = null
      }
    }
  }

  async function submitClarification(): Promise<void> {
    if (retryPreparation !== null) return
    const clarificationId = state.clarificationId
    const content = state.clarificationInput.trim()
    const conversationId = state.currentConversationId
    if (
      clarificationId === '' ||
      content === '' ||
      conversationId === null ||
      state.clarificationPending
    ) {
      return
    }
    if (state.run?.unresolved === true) {
      state.clarificationNotice = '上一次动作的结果还没有确认，请先重新查询或显式放弃。'
      return
    }
    const intent: SendIntent = {
      requestId: newRequestId(),
      action: 'clarification',
      conversationId: null,
      parentRequestId: null,
      clarificationId,
      content,
      answerMode: state.answerMode,
      imageIds: [],
      sourceRunId: null,
    }
    state.clarificationPending = true
    state.clarificationNotice = ''
    try {
      await submitIntent(intent)
    } finally {
      state.clarificationPending = false
    }
  }

  function abandonUnresolvedIntent(): void {
    const run = state.run
    if (run === null || !run.unresolved) {
      return
    }
    // 用户的显式动作：旧意图就此作废，之后可以开始新的写动作。
    state.pendingIntent = null
    run.unresolved = false
    run.phase = 'settled'
    run.message = '已放弃这次未确认的提问；之前的运行仍可在服务端保留，可以随时用历史核对。'
  }

  const publishedAnswer = computed(() => {
    const result = publishableOf(state.run)
    return result !== null && result.resultKind === 'answer' ? result : null
  })

  const publishedClarification = computed(() => {
    const result = publishableOf(state.run)
    return result !== null && result.resultKind === 'clarification' ? result : null
  })

  const visionOutcome = computed<VisionCompletion | null>(() => {
    const vision = confirmedOutcome(state.run)?.vision ?? null
    if (vision === null) {
      return null
    }
    return vision.visionStatus === 'needs_clarification' || vision.visionStatus === 'needs_reupload'
      ? vision
      : null
  })

  const hasIllegalResult = computed<boolean>(() => {
    const result = confirmedOutcome(state.run)?.mainResult ?? null
    return result !== null && !isPublishableMainResult(result)
  })

  /** 历史里的补问入口：刷新后依然能从持久化事实恢复可继续的来源。 */
  const historyContinuations = computed<HistoryContinuation[]>(() =>
    state.messages
      .filter(
        (message) =>
          message.role === 'assistant' &&
          message.status === 'completed' &&
          message.run !== null &&
          message.run.resultKind === 'clarification' &&
          message.run.runId !== null,
      )
      .map((message) => ({
        messageId: message.id,
        sourceRunId: message.run?.runId as string,
        question: message.content,
      })),
  )

  const hasUnresolvedIntent = computed(() => state.run?.unresolved === true)

  return {
    state,
    attachments,
    publishedAnswer,
    publishedClarification,
    visionOutcome,
    hasIllegalResult,
    historyContinuations,
    hasUnresolvedIntent,
    mount,
    dispose,
    loadConversations,
    createConversation,
    selectConversation,
    deleteConversation,
    loadConversationForRename,
    renameConversation,
    loadOlderMessages,
    reloadHistory,
    send,
    stopReceiving,
    reconcile,
    retry,
    canRetryMessage,
    retryMessage,
    submitClarification,
    startFollowUp,
    abandonUnresolvedIntent,
  }
}

export type Workbench = ReturnType<typeof createWorkbench>
