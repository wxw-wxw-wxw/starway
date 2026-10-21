import { computed, reactive, watch } from 'vue'

import type { MemorySearchMode } from '@/api/ai/enums'
import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { createSideApi } from '@/api/side/sideApi'
import { MAX_SIDE_QUESTION_CHARS } from '@/api/side/sideApi'
import type { SideInteraction, SideThread } from '@/api/side/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'
import { createPendingRegistry } from '@/courses/pendingOps'
import { newRequestId } from '@/workbench/ids'
import { isTerminalEvent } from '@/stream/events'
import { readRunStream } from '@/stream/runStream'

/**
 * AI 旁路追问的页面状态。
 *
 * 与主线**分账**：旁路结果永不写进主线 activeRun / message（主线由 workbench 管）。
 *
 * 五条与真实契约绑定的规矩：
 * 1. 旁路的合法 `completed` **不带 main_result、不带视觉事实**；一旦出现就是协议矛盾，
 *    候选作废并去核对 —— 绝不发布。
 * 2. 正式正文来自权威 `answer_content`，而且**只在这条请求自己的运行确实完成**时才算
 *    本次成功（查询运行状态 + 冻结 request_id + 关联一致）；历史里能展示别人的轮次，
 *    但不能拿它冒充本次成功。
 * 3. 创建/重试在首个 await 前冻结**新 request_id**；回执必须逐项对上冻结事实
 *    （request_id / thread / interaction / run 的关联）才算被接纳；结果未知时保留同号意图，
 *    按原 request_id 核对或同号重放（**没有 interaction.id 也要能核对**）。
 * 4. 归属不是一个共享布尔，而是**票据**：认证代次 + 面板代次 + 会话 + 锚点 + 线程。
 *    正常/错误/finally/后续 await 都按它判定，A→B→A、同会话换锚点、关闭面板都不能让
 *    旧回执继续发流、取证或写提示。
 * 5. 就绪状态只来自被接纳的资源读结果；pending 按操作票据登记。
 */

const SIDE_HISTORY_PAGE_SIZE = 20
const SIDE_THREAD_PAGE_SIZE = 20

export type SidePhase =
  'idle' | 'opening' | 'loading' | 'sending' | 'streaming' | 'unknown' | 'settled'

/** 终帧候选与正式接纳分离：只有尾部验完才 `confirmed`。 */
export type SidePublication = 'none' | 'candidate' | 'confirmed'

export interface SideNotice {
  code: string
  message: string
}

export interface SideState {
  open: boolean
  /**
   * 认证身份代次：登录/退出/失效都会推进。
   * 组件用它判断「我的草稿与确认态还属不属于当前这个人」，据此清干净。
   */
  identity: number
  conversationId: string | null
  /** 锚点消息 id：打开面板时固定下来的那条已完成助手消息。 */
  anchorMessageId: string | null

  threads: SideThread[]
  threadsLoading: boolean
  threadsError: string
  threadsHasMore: boolean
  threadsTotal: number
  threadsOffset: number

  thread: SideThread | null
  threadLoading: boolean
  threadError: string

  interactions: SideInteraction[]
  historyLoading: boolean
  historyError: string
  historyHasMore: boolean
  historyTotal: number
  historyOffset: number

  phase: SidePhase
  /** 当前这一轮：轮次 id 可能还不知道（创建结果未知时）。 */
  activeInteractionId: string | null
  activeRequestId: string | null
  /** 生成中的 delta 草稿：**不是**答案。 */
  draft: string
  /** 终帧候选（还没确认）。 */
  publication: SidePublication
  notices: SideNotice[]
  error: string
  notice: string
  unresolved: boolean
  canRetry: boolean
  /**
   * 尚未确认的那次写入的请求编号（可响应）。
   * 界面据此在**列表之外**给出恢复入口 —— 没有 interaction.id 时也要能用。
   */
  outstandingRequestId: string | null
  /** 这一轮权威回答（来自 answer_content）。 */
  answer: string | null
}

export interface SideStore {
  readonly state: SideState
  /** 权威回答：只有它在，界面上才算「正式答案」。 */
  readonly publishedAnswer: string | null
  readonly canSend: boolean
  /** 还有一条**未被确认**的写入意图：界面必须在列表之外给出恢复入口。 */
  readonly hasOutstandingIntent: boolean
  /** 未确认那一次的请求编号（用于显示与核对；不是凭据）。 */
  readonly outstandingRequestId: string | null
  /** 已经加载过更早的一页：可以用来返回更新的那一页。 */
  readonly hasNewerHistory: boolean
  openThreadFor: (conversationId: string, anchorMessageId: string) => Promise<void>
  reopenThread: (thread: SideThread) => Promise<void>
  close: () => void
  /**
   * 主线切到别的会话：把不属于它的旁路上下文收起来
   * （面板关掉、私有状态清掉；不声称服务端取消了任何运行）。
   */
  syncConversation: (conversationId: string | null) => void
  /**
   * 读这条会话的线程列表（界面上的显式入口）。
   * 刻意**不**塞进 openThreadFor：打开旁路只需要线程本身，
   * 多打一次列表请求会改变「打开一次 = 一次创建/读取」的真实调用形状。
   */
  loadThreads: () => Promise<void>
  /** 返回「这次提问是否已被冻结并发出」：界面据此决定要不要清输入框。 */
  send: (question: string, memorySearchMode?: MemorySearchMode) => Promise<boolean>
  stopReceiving: () => Promise<void>
  reconcile: () => Promise<void>
  /** 同号重放：严格复用冻结的请求事实，绝不换编号。 */
  replayFrozen: () => Promise<void>
  retry: () => Promise<void>
  discardIntent: () => void
  loadMoreHistory: () => Promise<void>
  loadNewerHistory: () => Promise<void>
  loadMoreThreads: () => Promise<void>
  refresh: () => Promise<void>
  deleteThread: () => Promise<void>
  dispose: () => void
}

function emptyState(): SideState {
  return {
    open: false,
    identity: 0,
    conversationId: null,
    anchorMessageId: null,
    threads: [],
    threadsLoading: false,
    threadsError: '',
    threadsHasMore: false,
    threadsTotal: 0,
    threadsOffset: 0,
    thread: null,
    threadLoading: false,
    threadError: '',
    interactions: [],
    historyLoading: false,
    historyError: '',
    historyHasMore: false,
    historyTotal: 0,
    historyOffset: 0,
    phase: 'idle',
    activeInteractionId: null,
    activeRequestId: null,
    draft: '',
    publication: 'none',
    notices: [],
    error: '',
    notice: '',
    unresolved: false,
    canRetry: false,
    outstandingRequestId: null,
    answer: null,
  }
}

export interface SideStoreOptions {
  /** 收到 `pin_drift` 时通知 Pin 区（只提示，不改 Pin）。 */
  onPinDrift?: (message: string) => void
}

/**
 * 一次异步操作的归属票据。
 *
 * 只比一个布尔或一个 id 都不够：同一条会话里换锚点、A→B→A、关闭面板后重开，
 * 都可能让「同一个 conversationId」变成另一个操作身份。票据把这些身份一起冻结下来。
 */
interface Ticket {
  identity: number
  panel: number
  scope: RequestScope
  conversationId: string | null
  anchorMessageId: string | null
  threadId: string | null
}

/** 冻结的这一次写入意图（创建或重试）。 */
interface FrozenIntent {
  requestId: string
  threadId: string
  content: string
  memorySearchMode: MemorySearchMode | undefined
  kind: 'create' | 'retry'
  parentRequestId: string | null
  ownerId: string
}

export function createSideStore(session: SessionStore, options: SideStoreOptions = {}): SideStore {
  const api = createSideApi(session)
  let scope: RequestScope = session.createScope()
  const pending = createPendingRegistry()
  const state = reactive<SideState>(emptyState())

  let disposed = false
  let identity = 0
  /** 面板身份代次：换锚点 / 关面板 / 换身份都会推进，用来作废「已经不在这个面板里」的回执。 */
  let panelGeneration = 0
  let readToken = 0
  let streamToken = 0
  const liveOps = new Set<{ abort: () => void }>()
  let intent: FrozenIntent | null = null

  /** intent 是纯逻辑变量；同时镜像到 state，界面才能响应地给出恢复入口。 */
  function setIntent(next: FrozenIntent | null): void {
    intent = next
    state.outstandingRequestId = next === null ? null : next.requestId
  }

  /**
   * 失去归属的回执（换锚点/换线程/关面板/换身份后才回来）：
   *
   * 它的未确认事实按**原账号 + 原会话 + 原线程**存起来，等用户显式回到那个资源时再恢复；
   * 当前共享状态一个字都不改 —— 用「把新资源锁成未知」来保存旧未知是错的。
   */
  const staleIntents = new Map<string, FrozenIntent>()

  function staleKey(t: Ticket): string {
    return `${t.identity}|${t.conversationId ?? ''}|${t.threadId ?? ''}`
  }

  function retainStaleIntent(t: Ticket, frozen: FrozenIntent): void {
    staleIntents.set(staleKey(t), frozen)
    if (intent === frozen) {
      setIntent(null)
    }
  }

  /** 回到某个资源时恢复属于它的未确认意图（显式提示，不静默）。 */
  function restoreStaleIntent(): void {
    if (intent !== null || state.thread === null) {
      return
    }
    const key = `${identity}|${state.conversationId ?? ''}|${state.thread.id}`
    const stashed = staleIntents.get(key)
    if (stashed === undefined) {
      return
    }
    staleIntents.delete(key)
    setIntent(stashed)
    state.unresolved = true
    state.phase = 'unknown'
    state.notice = '这次追问的结果还没确认（回到原来的线程后恢复）。可以按原编号核对或同号重放。'
  }

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  /** 冻结当前归属。 */
  function ticket(): Ticket {
    return {
      identity,
      panel: panelGeneration,
      scope,
      conversationId: state.conversationId,
      anchorMessageId: state.anchorMessageId,
      threadId: state.thread?.id ?? null,
    }
  }

  /** 回执还属于这张票据吗？认证、面板、会话、锚点、线程任何一项变了都算不属于。 */
  function holds(t: Ticket): boolean {
    return (
      !disposed &&
      t.identity === identity &&
      t.panel === panelGeneration &&
      t.scope === scope &&
      t.scope.isCurrent() &&
      t.conversationId === state.conversationId &&
      t.anchorMessageId === state.anchorMessageId &&
      t.threadId === (state.thread?.id ?? null)
    )
  }

  function ownerId(): string | null {
    const user = session.state.user
    return user === null ? null : `${user.id}`
  }

  function conversationKey(): string {
    return `${state.conversationId ?? ''}:${state.thread?.id ?? ''}`
  }

  /** 在途操作的取消关联：stop / close / dispose 都要能立刻切断流读取。 */
  function trackOp(): { abort: () => void; signal: AbortSignal; done: () => void } {
    const controller = new AbortController()
    const entry = { abort: () => controller.abort() }
    liveOps.add(entry)
    return {
      abort: entry.abort,
      signal: controller.signal,
      done: () => liveOps.delete(entry),
    }
  }

  function abortLiveOps(): void {
    for (const op of liveOps) {
      op.abort()
    }
    liveOps.clear()
  }

  const publishedAnswer = computed(() => (state.publication === 'confirmed' ? state.answer : null))

  const canSend = computed(
    () =>
      state.thread !== null &&
      state.thread.deletedAt === null &&
      state.thread.closedAt === null &&
      state.phase !== 'sending' &&
      state.phase !== 'streaming' &&
      !state.unresolved,
  )

  const hasOutstandingIntent = computed(
    () => state.outstandingRequestId !== null || state.unresolved,
  )

  function clearThreadPrivate(): void {
    state.thread = null
    state.interactions = []
    state.historyLoading = false
    state.historyError = ''
    state.historyHasMore = false
    state.historyTotal = 0
    state.historyOffset = 0
    state.threadLoading = false
    state.threadError = ''
    state.phase = 'idle'
    state.activeInteractionId = null
    state.activeRequestId = null
    state.draft = ''
    state.publication = 'none'
    state.notices = []
    state.error = ''
    state.notice = ''
    state.unresolved = false
    state.canRetry = false
    state.answer = null
    setIntent(null)
  }

  /**
   * 认证代次变了：旧作用域已由会话作废，这里把**私有内容**一起收干净，
   * 并为新代次建一个可用作用域（而不是从此永远 !isCurrent()）。
   */
  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    panelGeneration += 1
    streamToken += 1
    readToken += 1
    staleIntents.clear()
    abortLiveOps()
    clearThreadPrivate()
    state.open = false
    state.conversationId = null
    state.anchorMessageId = null
    state.threads = []
    state.threadsLoading = false
    state.threadsError = ''
    state.threadsHasMore = false
    state.threadsTotal = 0
    state.threadsOffset = 0
    const previous = scope
    scope = session.createScope()
    previous.dispose()
  }

  // 同步监听：登录/退出一发生就清干净，不等下一次操作，也不要求用户整页刷新。
  const stopGeneration = watch(
    () => session.generation.value,
    () => {
      if (!disposed) {
        resetForNewIdentity()
      }
    },
    { flush: 'sync' },
  )

  /** 用权威轮次替换/插入历史里的同一条，而不是重复插一行。 */
  function mergeInteraction(updated: SideInteraction): void {
    const index = state.interactions.findIndex((item) => item.id === updated.id)
    if (index === -1) {
      state.interactions = [...state.interactions, updated].sort(
        (left, right) => left.turnNumber - right.turnNumber,
      )
      return
    }
    const next = [...state.interactions]
    next[index] = updated
    state.interactions = next
  }

  /** 分页取回的并集：按轮次排序，已存在的条目不让旧页覆盖（权威结果优先）。 */
  function mergePage(items: SideInteraction[]): void {
    const byId = new Map(state.interactions.map((item) => [item.id, item]))
    for (const item of items) {
      if (!byId.has(item.id)) {
        byId.set(item.id, item)
      }
    }
    state.interactions = [...byId.values()].sort(
      (left, right) => left.turnNumber - right.turnNumber,
    )
  }

  /**
   * 把权威轮次接纳进历史。
   *
   * `evidence` 描述**这次请求自己的运行**事实：只有它确实完成、并且轮次上挂的运行摘要
   * 就是这次请求时，非空 `answer_content` 才算本次成功。否则只进历史列表（展示用途），
   * 不写 `publishedAnswer`。
   */
  function adoptAuthoritative(
    interaction: SideInteraction,
    expectedId: string | null,
    evidence: { requestId: string; runCompleted: boolean },
  ): void {
    if (expectedId !== null && interaction.id !== expectedId) {
      return
    }
    state.activeInteractionId = interaction.id
    mergeInteraction(interaction)

    const latest = interaction.latestRun
    if (latest !== null) {
      state.canRetry = latest.run.status === 'failed' || latest.run.status === 'cancelled'
      if (state.canRetry) {
        state.phase = 'settled'
        state.unresolved = false
      }
    }

    if (interaction.answerContent === '') {
      return
    }
    // 轮次上的运行摘要必须就是这次请求（缺席无法证伪，按一致处理）。
    const latestMatches = latest === null || latest.run.requestId === evidence.requestId
    if (!latestMatches) {
      state.phase = 'unknown'
      state.unresolved = true
      state.error =
        '这一轮已经有更新的运行；下面的历史内容不代表本次追问成功。需要的话可以显式切换到那次运行。'
      return
    }
    if (!evidence.runCompleted) {
      state.phase = 'unknown'
      state.unresolved = true
      state.error = '这次追问的运行还没有确认完成，暂时不把它的正文当作正式答案。'
      return
    }
    state.answer = interaction.answerContent
    state.publication = 'confirmed'
    state.phase = 'settled'
    state.unresolved = false
    state.draft = ''
  }

  async function loadThreads(): Promise<void> {
    const t = ticket()
    if (!isCurrent() || t.conversationId === null) {
      return
    }
    const mine = ++readToken
    state.threadsLoading = true
    state.threadsError = ''
    try {
      const page = await api.listThreads(
        t.conversationId,
        { limit: SIDE_THREAD_PAGE_SIZE, offset: state.threadsOffset },
        t.scope,
      )
      if (!holds(t) || mine !== readToken) {
        return
      }
      state.threads = page.items
      state.threadsHasMore = page.hasMore
      state.threadsTotal = page.total
    } catch (error) {
      if (!holds(t) || mine !== readToken) {
        return
      }
      state.threadsError = messageForApiError(error)
    } finally {
      if (holds(t) && mine === readToken) {
        state.threadsLoading = false
      }
    }
  }

  /** 读第一页历史（换锚点/换线程后才用；分页追加走 loadMoreHistory）。 */
  async function loadHistory(): Promise<void> {
    const t = ticket()
    if (!isCurrent() || t.threadId === null) {
      return
    }
    const mine = ++readToken
    state.historyLoading = true
    state.historyError = ''
    try {
      const page = await api.listInteractions(
        t.threadId,
        { limit: SIDE_HISTORY_PAGE_SIZE, offset: 0 },
        t.scope,
      )
      if (!holds(t) || mine !== readToken) {
        return
      }
      state.interactions = page.items
      state.historyHasMore = page.hasMore
      state.historyTotal = page.total
      state.historyOffset = 0
    } catch (error) {
      if (!holds(t) || mine !== readToken) {
        return
      }
      state.historyError = messageForApiError(error)
    } finally {
      if (holds(t) && mine === readToken) {
        state.historyLoading = false
      }
    }
  }

  async function openThreadFor(conversationId: string, anchorMessageId: string): Promise<void> {
    if (!isCurrent()) {
      return
    }
    if (state.conversationId !== conversationId || state.anchorMessageId !== anchorMessageId) {
      // 换会话或换锚点 = 换面板身份：旧的在途回执一律作废。
      clearThreadPrivate()
      abortLiveOps()
      panelGeneration += 1
      state.conversationId = conversationId
      state.anchorMessageId = anchorMessageId
    }
    state.open = true
    state.phase = 'opening'
    state.error = ''
    state.notice = ''
    const op = trackOp()
    const t = ticket()
    const key = `open:${conversationId}:${anchorMessageId}`
    const opId = pending.begin(key)
    try {
      const { thread, created } = await api.createOrGetThread(
        conversationId,
        anchorMessageId,
        t.scope,
      )
      if (!holds(t)) {
        return
      }
      if (thread.conversationId !== conversationId || thread.anchorMessageId !== anchorMessageId) {
        state.error = '服务端返回的旁路线程与这次锚点不一致，已忽略这次结果。'
        state.phase = 'idle'
        return
      }
      state.thread = thread
      state.notice = created ? '已为这条回答建立旁路。' : '已打开这条回答已有的旁路。'
      // 回到这个线程时，如果它还有「失去归属」的未确认意图，就在**这里**显式恢复。
      restoreStaleIntent()
      state.historyOffset = 0
      state.phase = 'idle'
      await loadHistory()
    } catch (error) {
      if (!holds(t)) {
        return
      }
      state.error = messageForApiError(error)
      state.phase = 'idle'
    } finally {
      pending.end(key, opId)
      op.done()
    }
  }

  async function reopenThread(thread: SideThread): Promise<void> {
    if (!isCurrent()) {
      return
    }
    clearThreadPrivate()
    abortLiveOps()
    panelGeneration += 1
    state.thread = thread
    // 切到别的线程时，会话也要跟着它自己的归属走，不能沿用上一个会话。
    state.conversationId = thread.conversationId
    state.anchorMessageId = thread.anchorMessageId
    state.open = true
    restoreStaleIntent()
    await loadHistory()
  }

  function close(): void {
    // 只关界面与接收：不等于删除，也不承诺服务端已取消。
    panelGeneration += 1
    streamToken += 1
    abortLiveOps()
    state.open = false
    if (state.phase === 'streaming' || state.phase === 'sending') {
      state.notice = '已打开/关闭旁路面板并停止接收；这不代表服务端已经取消这次运行。'
    }
  }

  /** 打开这一次运行的流并读到终帧。 */
  async function streamActive(): Promise<void> {
    const requestId = state.activeRequestId
    if (!isCurrent() || requestId === null) {
      return
    }
    const t = ticket()
    const mine = ++streamToken
    state.phase = 'streaming'
    state.draft = ''
    state.publication = 'none'
    state.notices = []
    state.error = ''
    const op = trackOp()
    const stillMine = (): boolean => holds(t) && mine === streamToken && !op.signal.aborted
    try {
      const response = await api.openRunStream(requestId, t.scope)
      if (!stillMine()) {
        return
      }
      const terminal = await readRunStream(
        response.body,
        { requestId, runId: null },
        (event) => {
          if (!stillMine()) {
            return
          }
          if (event.kind === 'delta') {
            state.draft += event.content
            return
          }
          if (event.kind === 'notice') {
            state.notices.push({ code: event.code, message: event.message })
            if (event.code === 'pin_drift') {
              options.onPinDrift?.(event.message)
            }
            return
          }
          if (event.kind === 'completed') {
            // 旁路合法 completed **不带**主结果与视觉事实；带了就是协议矛盾。
            if (event.mainResult !== null || event.vision !== null) {
              throw new ApiError({
                reason: 'local',
                code: ApiCode.streamProtocolViolation,
                message: 'side run completed with a main result',
              })
            }
            state.publication = 'candidate'
          }
        },
        { signal: op.signal },
      )
      if (!stillMine()) {
        return
      }
      if (terminal !== null && isTerminalEvent(terminal)) {
        if (terminal.kind === 'error') {
          state.phase = 'settled'
          state.unresolved = false
          state.canRetry = terminal.retryable
          state.error = terminal.message === '' ? '这次旁路运行失败。' : terminal.message
          state.publication = 'none'
          return
        }
        // 尾部校验通过：候选可以接纳，但**正式正文仍以权威 answer_content 为准**。
        state.publication = 'confirmed'
        await refreshActiveAuthoritatively()
      }
    } catch (error) {
      if (!stillMine()) {
        return
      }
      // 断流/取消/协议矛盾：撤销候选，改为按原 request_id 核对。
      state.publication = 'none'
      state.unresolved = true
      state.phase = 'unknown'
      state.error = messageForApiError(error)
      await reconcile()
    } finally {
      op.done()
    }
  }

  /** 用权威事实刷新当前这一轮：先查运行（校验 mode/关联/完成），再读轮次拿 answer_content。 */
  async function refreshActiveAuthoritatively(): Promise<void> {
    const requestId = state.activeRequestId
    if (!isCurrent() || requestId === null) {
      return
    }
    const t = ticket()
    try {
      const query = await api.getRun(requestId, t.scope)
      if (!holds(t) || state.activeRequestId !== requestId) {
        return
      }
      if (query.run.mode !== 'side' || query.run.run.requestId !== requestId) {
        state.error = '服务端返回的运行与这次旁路追问不一致，已忽略这次结果。'
        return
      }
      const interactionId = query.run.sideInteractionId ?? state.activeInteractionId
      if (interactionId === null) {
        state.error = '暂时拿不到这次追问的权威结果，可以稍后重新查询。'
        return
      }
      const interaction = await api.getInteraction(interactionId, t.scope)
      if (!holds(t) || state.activeRequestId !== requestId) {
        return
      }
      adoptAuthoritative(interaction, interactionId, {
        requestId,
        runCompleted: query.run.run.status === 'completed',
      })
    } catch (error) {
      if (!holds(t) || state.activeRequestId !== requestId) {
        return
      }
      state.error = messageForApiError(error)
    }
  }

  /**
   * 冻结一次写入意图，并在首个 await 前把归属票据取好。
   * 返回 false 表示**没有发出去**（本地拒绝 / 已有在途写 / 身份不可用）。
   */
  function freezeIntent(frozen: FrozenIntent, key: string): { opId: number } | null {
    if (pending.isPending(key)) {
      return null
    }
    setIntent(frozen)
    const opId = pending.begin(key)
    state.phase = 'sending'
    state.error = ''
    state.notice = ''
    state.answer = null
    state.publication = 'none'
    state.draft = ''
    state.canRetry = false
    return { opId }
  }

  async function send(question: string, memorySearchMode?: MemorySearchMode): Promise<boolean> {
    const thread = state.thread
    const content = question.trim()
    if (!isCurrent() || thread === null || content === '' || !canSend.value) {
      return false
    }
    if ([...content].length > MAX_SIDE_QUESTION_CHARS) {
      state.error = `追问内容最多 ${MAX_SIDE_QUESTION_CHARS} 个字符。`
      return false
    }
    const owner = ownerId()
    if (owner === null) {
      state.error = '当前登录状态不可用，请重新登录后再追问。'
      return false
    }
    const key = `write:${conversationKey()}`
    // 冻结：新 request_id + 完整请求事实（首个 await 之前）。
    const frozen: FrozenIntent = {
      requestId: newRequestId(),
      threadId: thread.id,
      content,
      memorySearchMode,
      kind: 'create',
      parentRequestId: null,
      ownerId: owner,
    }
    const ticketAtStart = ticket()
    const started = freezeIntent(frozen, key)
    if (started === null) {
      return false
    }
    try {
      const created = await api.createInteraction(
        frozen.threadId,
        {
          requestId: frozen.requestId,
          content: frozen.content,
          memorySearchMode: frozen.memorySearchMode,
        },
        ticketAtStart.scope,
      )
      if (!holds(ticketAtStart) || intent !== frozen) {
        // 失效票据：这次回执**不属于当前资源**，因此绝不动当前的 phase/error/notice/unresolved
        // —— 否则旧 A 迟到会把刚打开的 B 重新锁成「未知」。
        // 服务端可能已经创建了它，所以按**原账号/原线程**把冻结意图存起来，
        // 等用户回到那个资源时再显式恢复；丢弃与否由那一边决定。
        retainStaleIntent(ticketAtStart, frozen)
        return true
      }
      // 回执必须逐项对上冻结事实，否则不许启动流、不许发布。
      const bindingError = bindingProblem(created, frozen, ticketAtStart.conversationId)
      if (bindingError !== '') {
        state.unresolved = true
        state.phase = 'unknown'
        state.error = bindingError
        state.notice = '这次追问的回执与请求对不上，已按未确认处理；可以按原编号核对或同号重放。'
        return true
      }
      state.activeInteractionId = created.interaction.id
      state.activeRequestId = frozen.requestId
      state.thread = created.thread
      mergeInteraction(created.interaction)
      setIntent(null)
      await streamActive()
      return true
    } catch (error) {
      if (!holds(ticketAtStart) || intent !== frozen) {
        // 同样是失效票据：不改当前资源的状态（连错误也不写）。
        retainStaleIntent(ticketAtStart, frozen)
        return true
      }
      const code = error instanceof ApiError ? error.code : ''
      if (code === ApiCode.invalidSideQuestion || code === ApiCode.invalidAnchorMessageId) {
        // 明确校验拒绝：服务端确定没创建，释放意图，保留事实让用户改。
        state.error = messageForApiError(error)
        state.phase = 'idle'
        setIntent(null)
        return false
      }
      // 结果未知：保留同号意图，允许按 request_id 核对/同号重放。
      state.unresolved = true
      state.phase = 'unknown'
      state.error = messageForApiError(error)
      state.notice = '这次追问的结果暂时无法确认。可以用同一编号核对状态或重放，不要换编号重发。'
      await reconcile()
      return true
    } finally {
      pending.end(key, started.opId)
    }
  }

  /**
   * 回执与冻结事实的一致性检查。
   *
   * 真实契约里这三段是一起的：`thread` / `interaction` / `run`，而且
   * `run.request_id` 就是创建时那个编号、`run.side_interaction_id` 就是这一轮。
   * 有一处对不上就不是这次请求的回执。
   */
  function bindingProblem(
    created: {
      thread: SideThread
      interaction: SideInteraction
      run: { run: { requestId: string; mode: string }; sideInteractionId: string | null }
    },
    frozen: FrozenIntent,
    expectedConversationId: string | null,
  ): string {
    if (created.run.run.requestId !== frozen.requestId) {
      return '服务端返回的请求编号与这次追问不一致，已忽略这次回执。'
    }
    if (created.run.run.mode !== 'side') {
      return '服务端返回的运行不是旁路运行，已忽略这次回执。'
    }
    if (created.thread.id !== frozen.threadId) {
      return '服务端返回的线程不是这次追问的线程，已忽略这次回执。'
    }
    if (
      expectedConversationId !== null &&
      created.thread.conversationId !== expectedConversationId
    ) {
      return '服务端返回的线程不属于这个会话，已忽略这次回执。'
    }
    if (created.interaction.sideThreadId !== frozen.threadId) {
      return '服务端返回的轮次不属于这条旁路线程，已忽略这次回执。'
    }
    if (created.interaction.id === '') {
      return '服务端返回的轮次没有编号，已忽略这次回执。'
    }
    // 三段必须自洽：这次运行关联的轮次**就是**回执里的那一条。
    if (created.run.sideInteractionId !== created.interaction.id) {
      return '服务端返回的运行关联的是另一轮追问，已忽略这次回执。'
    }
    return ''
  }

  /**
   * 按冻结的原 request_id 核对：**没有 interaction.id 也要能用**
   * （旁路运行的 side_interaction_id 就是权威关联）。
   */
  async function reconcile(): Promise<void> {
    const requestId = intent?.requestId ?? state.activeRequestId
    if (!isCurrent() || requestId === null) {
      return
    }
    const t = ticket()
    const expectedThread = intent?.threadId ?? state.thread?.id ?? null
    const op = trackOp()
    state.notice = ''
    try {
      const query = await api.getRun(requestId, t.scope)
      if (!holds(t)) {
        return
      }
      if (query.run.mode !== 'side' || query.run.run.requestId !== requestId) {
        state.error = '核对返回的运行不是这次旁路追问，已忽略。'
        return
      }
      const interactionId = query.run.sideInteractionId
      if (interactionId === null) {
        state.error = '这个运行暂时没有关联到追问轮次，可以稍后重新查询。'
        return
      }
      const interaction = await api.getInteraction(interactionId, t.scope)
      if (!holds(t)) {
        return
      }
      if (expectedThread !== null && interaction.sideThreadId !== expectedThread) {
        state.error = '核对回来的轮次不属于这条旁路线程，已忽略这次结果。'
        return
      }
      if (interaction.id !== interactionId || query.run.sideInteractionId !== interaction.id) {
        // 不能拿「读回哪条 ID 就把它当 expectedId」自证：运行与轮次必须互指同一条。
        state.error = '核对回来的运行与轮次对不上，已忽略这次结果。'
        return
      }
      state.activeInteractionId = interaction.id
      state.activeRequestId = requestId
      adoptAuthoritative(interaction, interaction.id, {
        requestId,
        runCompleted: query.run.run.status === 'completed',
      })
      if (interaction.answerContent === '') {
        const latest = interaction.latestRun
        if (latest === null || latest.run.status === 'pending' || latest.run.status === 'running') {
          state.phase = 'unknown'
          state.unresolved = true
          state.notice = '这次追问仍在进行或尚未确认，可以稍后重新查询。'
        }
      }
    } catch (error) {
      if (!holds(t)) {
        return
      }
      if (error instanceof ApiError && error.status === 404) {
        state.phase = 'unknown'
        state.unresolved = true
        state.error = '暂时查不到这次追问的结果，这不代表它没有被创建。可以稍后重新查询。'
        return
      }
      state.error = messageForApiError(error)
    } finally {
      op.done()
    }
  }

  /** 同号重放：严格复用冻结的请求事实（编号、线程、内容、模式），绝不换号。 */
  async function replayFrozen(): Promise<void> {
    const frozen = intent
    if (!isCurrent() || frozen === null || frozen.kind !== 'create') {
      return
    }
    if (frozen.requestId === state.activeRequestId && state.phase === 'streaming') {
      return
    }
    const key = `write:${conversationKey()}`
    if (pending.isPending(key)) {
      return
    }
    const t = ticket()
    const opId = pending.begin(key)
    state.phase = 'sending'
    state.error = ''
    state.notice = ''
    try {
      const created = await api.createInteraction(
        frozen.threadId,
        {
          requestId: frozen.requestId,
          content: frozen.content,
          memorySearchMode: frozen.memorySearchMode,
        },
        t.scope,
      )
      if (!holds(t) || intent !== frozen) {
        return
      }
      const problem = bindingProblem(created, frozen, t.conversationId)
      if (problem !== '') {
        state.unresolved = true
        state.phase = 'unknown'
        state.error = problem
        return
      }
      state.activeInteractionId = created.interaction.id
      state.activeRequestId = frozen.requestId
      state.thread = created.thread
      mergeInteraction(created.interaction)
      setIntent(null)
      await streamActive()
    } catch (error) {
      if (!holds(t) || intent !== frozen) {
        return
      }
      state.unresolved = true
      state.phase = 'unknown'
      state.error = messageForApiError(error)
      state.notice = '同号重放的结果仍未确认；编号没有变，可以再核对一次。'
    } finally {
      pending.end(key, opId)
    }
  }

  async function stopReceiving(): Promise<void> {
    if (!isCurrent()) {
      return
    }
    const t = ticket()
    // 只承诺前端释放：不假装服务端预算已关闭。
    streamToken += 1
    abortLiveOps()
    state.phase = 'unknown'
    await reconcile()
    if (!holds(t)) {
      // 等待期间换了资源/身份：这句话属于上一个资源，不写进新资源。
      return
    }
    // 这句话必须留在最后：核对会写自己的提示，而「只释放了前端」是用户最需要知道的事实。
    state.notice =
      '已停止接收。这只释放了前端连接，不代表服务端已经取消这次运行；已按原编号核对状态。'
  }

  /** 主动重试：只对服务端允许的终态；新 request_id，URL 用父 request_id，不重传问题。 */
  async function retry(): Promise<void> {
    const interaction = state.interactions.find((item) => item.id === state.activeInteractionId)
    if (!isCurrent() || interaction === undefined || !state.canRetry || state.unresolved) {
      return
    }
    const latest = interaction.latestRun
    if (latest === null) {
      return
    }
    const owner = ownerId()
    if (owner === null) {
      return
    }
    const key = `write:${conversationKey()}`
    const frozen: FrozenIntent = {
      requestId: newRequestId(),
      threadId: interaction.sideThreadId,
      content: '',
      memorySearchMode: undefined,
      kind: 'retry',
      parentRequestId: latest.run.requestId,
      ownerId: owner,
    }
    const t = ticket()
    const retriedInteractionId = interaction.id
    const started = freezeIntent(frozen, key)
    if (started === null) {
      return
    }
    try {
      const updated = await api.retrySideRun(
        frozen.parentRequestId as string,
        { requestId: frozen.requestId, memorySearchMode: frozen.memorySearchMode },
        t.scope,
      )
      if (!holds(t) || intent !== frozen) {
        // 失效票据：不改当前资源的状态，只把意图按原资源存起来。
        retainStaleIntent(t, frozen)
        return
      }
      const runRequestId = updated.latestRun?.run.requestId ?? null
      if (
        updated.id !== retriedInteractionId ||
        updated.sideThreadId !== frozen.threadId ||
        runRequestId !== frozen.requestId ||
        (updated.latestRun !== null && updated.latestRun.run.mode !== 'side')
      ) {
        // 重试必须**继承原来那一轮**，而不是同线程里的任意轮次。
        state.unresolved = true
        state.phase = 'unknown'
        state.error = '重试的回执与这次请求对不上，已按未确认处理。'
        retainStaleIntent(t, frozen)
        return
      }
      state.activeInteractionId = updated.id
      state.activeRequestId = frozen.requestId
      mergeInteraction(updated)
      setIntent(null)
      await streamActive()
    } catch (error) {
      if (!holds(t) || intent !== frozen) {
        return
      }
      const code = error instanceof ApiError ? error.code : ''
      if (code === ApiCode.sideRetryNotAllowed || code === ApiCode.sideRetryConflict) {
        state.error = messageForApiError(error)
        state.phase = 'settled'
        state.canRetry = false
        setIntent(null)
        return
      }
      state.unresolved = true
      state.phase = 'unknown'
      state.error = messageForApiError(error)
      state.notice = '重试的结果暂时无法确认。可以用同一编号核对，不要换编号重发。'
      await reconcile()
    } finally {
      pending.end(key, started.opId)
    }
  }

  /** 显式放弃未确认的意图（用户承认可能重复提交的风险）。 */
  function discardIntent(): void {
    if (!isCurrent() || intent === null) {
      return
    }
    // 残留的 activeRequestId 必须一起清掉：否则下一次新写的未知核对会指向上一轮。
    if (state.activeRequestId === intent.requestId) {
      state.activeRequestId = null
      state.activeInteractionId = null
    }
    setIntent(null)
    state.unresolved = false
    state.phase = 'settled'
    state.notice = '已放弃这次未确认的追问；服务端可能仍然保存了它，请以历史记录为准。'
  }

  async function loadMoreHistory(): Promise<void> {
    const t = ticket()
    if (!isCurrent() || !state.historyHasMore || t.threadId === null) {
      return
    }
    const mine = ++readToken
    const nextOffset = state.historyOffset + SIDE_HISTORY_PAGE_SIZE
    state.historyLoading = true
    state.historyError = ''
    try {
      const page = await api.listInteractions(
        t.threadId,
        { limit: SIDE_HISTORY_PAGE_SIZE, offset: nextOffset },
        t.scope,
      )
      if (!holds(t) || mine !== readToken) {
        return
      }
      // 追加而不是整页替换：已经显示的新一轮不能被更早的一页顶掉。
      mergePage(page.items)
      state.historyOffset = nextOffset
      state.historyHasMore = page.hasMore
      state.historyTotal = page.total
    } catch (error) {
      if (!holds(t) || mine !== readToken) {
        return
      }
      state.historyError = messageForApiError(error)
    } finally {
      if (holds(t) && mine === readToken) {
        state.historyLoading = false
      }
    }
  }

  /** 回到更新的一页（已经加载过更早的页时才有意义）。 */
  async function loadNewerHistory(): Promise<void> {
    const t = ticket()
    if (!isCurrent() || state.historyOffset === 0 || t.threadId === null) {
      return
    }
    const mine = ++readToken
    const nextOffset = Math.max(0, state.historyOffset - SIDE_HISTORY_PAGE_SIZE)
    state.historyLoading = true
    state.historyError = ''
    try {
      const page = await api.listInteractions(
        t.threadId,
        { limit: SIDE_HISTORY_PAGE_SIZE, offset: nextOffset },
        t.scope,
      )
      if (!holds(t) || mine !== readToken) {
        return
      }
      mergePage(page.items)
      state.historyOffset = nextOffset
      state.historyTotal = page.total
    } catch (error) {
      if (!holds(t) || mine !== readToken) {
        return
      }
      state.historyError = messageForApiError(error)
    } finally {
      if (holds(t) && mine === readToken) {
        state.historyLoading = false
      }
    }
  }

  async function loadMoreThreads(): Promise<void> {
    if (!isCurrent() || !state.threadsHasMore) {
      return
    }
    state.threadsOffset += SIDE_THREAD_PAGE_SIZE
    await loadThreads()
  }

  async function refresh(): Promise<void> {
    if (!isCurrent()) {
      return
    }
    if (state.thread !== null) {
      await loadHistory()
      if (state.activeInteractionId !== null) {
        await refreshActiveAuthoritatively()
      }
      return
    }
    await loadThreads()
  }

  /** 删除线程：二次确认由界面负责；这里用**最新版本**，冲突时不自动重试。 */
  async function deleteThread(): Promise<void> {
    const thread = state.thread
    if (!isCurrent() || thread === null) {
      return
    }
    const t = ticket()
    const key = `delete:${conversationKey()}`
    if (pending.isPending(key) || pending.isPending(`write:${conversationKey()}`)) {
      return
    }
    const opId = pending.begin(key)
    state.error = ''
    state.notice = ''
    try {
      await api.deleteThread(thread.id, thread.version, t.scope)
      if (!holds(t)) {
        return
      }
      state.notice = '已删除这条旁路线程。'
      clearThreadPrivate()
      state.open = false
    } catch (error) {
      if (!holds(t)) {
        return
      }
      const code = error instanceof ApiError ? error.code : ''
      if (code === ApiCode.sideThreadConflict) {
        state.error = '这条旁路线程已被其他操作改动，请先刷新读取最新版本，再决定是否删除。'
        return
      }
      state.error = messageForApiError(error)
    } finally {
      pending.end(key, opId)
    }
  }

  /** 主线切会话：不属于新会话的旁路上下文一律收起。 */
  function syncConversation(conversationId: string | null): void {
    if (disposed || state.conversationId === null || state.conversationId === conversationId) {
      return
    }
    panelGeneration += 1
    streamToken += 1
    abortLiveOps()
    clearThreadPrivate()
    state.open = false
    state.conversationId = null
    state.anchorMessageId = null
    state.threads = []
    state.threadsLoading = false
    state.threadsError = ''
    state.threadsHasMore = false
    state.threadsTotal = 0
    state.threadsOffset = 0
  }

  function dispose(): void {
    disposed = true
    stopGeneration()
    abortLiveOps()
    scope.dispose()
  }

  return {
    state,
    get publishedAnswer(): string | null {
      return publishedAnswer.value
    },
    get canSend(): boolean {
      return canSend.value
    },
    get hasOutstandingIntent(): boolean {
      return hasOutstandingIntent.value
    },
    get outstandingRequestId(): string | null {
      return state.outstandingRequestId
    },
    get hasNewerHistory(): boolean {
      return state.historyOffset > 0
    },
    openThreadFor,
    reopenThread,
    close,
    syncConversation,
    send,
    stopReceiving,
    reconcile,
    replayFrozen,
    retry,
    discardIntent,
    loadMoreHistory,
    loadNewerHistory,
    loadThreads,
    loadMoreThreads,
    refresh,
    deleteThread,
    dispose,
  }
}
