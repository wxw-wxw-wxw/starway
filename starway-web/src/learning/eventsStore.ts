import { computed, reactive, watch } from 'vue'

import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { createLearningApi } from '@/api/learning/learningApi'
import { DELETABLE_SOURCES, SELF_ASSESSMENT_EVENT_TYPE } from '@/api/learning/enums'
import type { EventStatus, ReviewDecision } from '@/api/learning/enums'
import type { LearningEvent, ReviewDecisionResult } from '@/api/learning/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

/**
 * 学习记录列表与允许动作。
 *
 * 与真实契约绑定的规矩（都在后端源码里核过）：
 * 1. **没有单事件 GET、也没有创建接口**：核对只能用列表的筛选/分页，而且必须**有界**。
 * 2. 准入矩阵：`active` 可 resolve（`user_self_assessment` 不可）；`resolved_by_user` 可 restore；
 *    `active` 且来源 `main`/`side` 才可 dispute；`hidden/disputed/superseded` 只展示；
 *    DELETE 只给 `main`/`side` 派生记录，且**不需要版本**。
 * 3. 每条记录的动作按**行身份**互斥；不同记录之间不串行。
 * 4. **就绪只由被接纳的结果推导**：新筛选/新页的读取还没回来时，旧行只作参考，
 *    既不能当「新条件已生效」，也不允许对它们发起写操作。
 * 5. 动作回执必须**就是目标事件**、并且状态符合该动作的成功语义；坏回执不改任何行。
 * 6. 未知写（网络/超时/5xx/不可信回执）按「可能已写」处理：保留**冻结的未确认记录**
 *    （账号 + 事件 + 动作 + 原版本），与行内提示分离，切页/切筛选不遗忘；认证变化才清理。
 * 7. 一次列表重读只证明「当前观察到的事件状态」：只有看到该动作的**成功目标状态**才结算；
 *    复习判断涉及计划事务，读不到计划就继续保持未确认。
 * 8. 状态变更/删除可能让当前页变空：无论有没有状态筛选都要有界回收（回退一页）。
 */

export const EVENTS_PAGE_SIZE = 20

export interface EventFilters {
  subject: string
  educationStage: string
  knowledgePointKey: string
  status: '' | EventStatus
}

export interface EventRowState {
  pending: boolean
  error: string
  notice: string
  /** 未确认的动作（非空时给出核对入口）。 */
  unconfirmed: string
  /** 该行最近一次复习判断的回执（用于展示「已记录/新建计划」事实）。 */
  decision: ReviewDecisionResult | null
}

/** 冻结的未确认写：属于哪个事件、做的什么动作、基于哪个版本。 */
export interface UnresolvedAction {
  eventId: string
  action: 'resolve' | 'restore' | 'dispute' | 'delete' | 'review-decision'
  /** review-decision 的具体判断（用于向用户说明可能发生了哪种写）。 */
  decision?: ReviewDecision
  baseVersion: number
  identity: number
}

export interface EventsState {
  identity: number
  filters: EventFilters
  items: LearningEvent[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
  loading: boolean
  loaded: boolean
  /** 当前 items 是否属于**已被接纳**的当前筛选/页。写入必须先满足它。 */
  ready: boolean
  error: string
  notice: string
  rows: Record<string, EventRowState>
  /** 冻结的未确认写（与行内提示分开，切页/切筛选不丢）。 */
  unresolved: Record<string, UnresolvedAction>
}

export interface EventsStore {
  readonly state: EventsState
  readonly canApply: boolean
  readonly canNext: boolean
  readonly canPrev: boolean
  load: () => Promise<void>
  setFilters: (next: EventFilters) => Promise<void>
  refresh: () => Promise<void>
  nextPage: () => Promise<void>
  prevPage: () => Promise<void>
  runAction: (eventId: string, action: 'resolve' | 'restore' | 'dispute') => Promise<void>
  deleteEvent: (eventId: string) => Promise<void>
  submitDecision: (eventId: string, decision: ReviewDecision) => Promise<void>
  /** 有界核对：只重读当前这一页，按动作语义解释观察到的状态。 */
  reconcile: (eventId: string) => Promise<void>
  /** 隐藏行内提示（不撤销服务端的未确认事实）。 */
  clearRow: (eventId: string) => void
  /** 用户显式放弃这条未确认记录（说明服务端可能仍然保存了它）。 */
  discardUnresolved: (eventId: string) => void
  dispose: () => void
}

export function canResolve(event: LearningEvent): boolean {
  return event.status === 'active' && event.eventType !== SELF_ASSESSMENT_EVENT_TYPE
}

export function canRestore(event: LearningEvent): boolean {
  return event.status === 'resolved_by_user'
}

export function canDispute(event: LearningEvent): boolean {
  return event.status === 'active' && DELETABLE_SOURCES.includes(event.sourceType)
}

export function canDelete(event: LearningEvent): boolean {
  return DELETABLE_SOURCES.includes(event.sourceType)
}

/** 复习判断：仅学生、且这条记录有规范知识点。教师由界面隐藏，后端也会 403。 */
export function canDecide(event: LearningEvent, role: string | undefined): boolean {
  return role === 'student' && event.knowledgePointId !== null
}

/** 每个动作「成功」时事件应处的状态（用于核验回执）。 */
function successStatusOf(action: 'resolve' | 'restore' | 'dispute'): EventStatus {
  if (action === 'resolve') {
    return 'resolved_by_user'
  }
  return action === 'restore' ? 'active' : 'disputed'
}

function emptyFilters(): EventFilters {
  return { subject: '', educationStage: '', knowledgePointKey: '', status: '' }
}

function emptyRow(): EventRowState {
  return { pending: false, error: '', notice: '', unconfirmed: '', decision: null }
}

/**
 * 一次**已发出的写**的身份票据。
 *
 * 它和「列表响应是否仍归属当前页面」是两件事：
 * 用户刷新/切页/切筛选改变了列表读取代次，但**这笔已经发出的写**仍然属于同一个账号，
 * 它的未知结果必须登记下来（不能因为读 epoch 变了就把写结果抹掉），
 * 只是不能再改当前页面的行与提示。
 */
interface WriteTicket {
  identity: number
  scope: RequestScope
  eventId: string
  action: UnresolvedAction['action']
  baseVersion: number
  /** 发写时的筛选窗口（用于决定能不能改当前页的行/提示）。 */
  filterKey: string
  decision?: ReviewDecision
}

interface ResourceTicket {
  identity: number
  scope: RequestScope
  filterKey: string
}

interface LoadTicket {
  identity: number
  epoch: number
  scope: RequestScope
  filterKey: string
}

function filterKeyOf(filters: EventFilters): string {
  return [filters.subject, filters.educationStage, filters.knowledgePointKey, filters.status].join(
    '\u0000',
  )
}

export function createEventsStore(session: SessionStore): EventsStore {
  const api = createLearningApi(session)
  let scope: RequestScope = session.createScope()
  let disposed = false
  let identity = 0
  /** 列表读取代次：筛选/翻页/身份变化时推进。 */
  let epoch = 0
  /** 行级在途登记：同一行只允许一个动作。 */
  const pendingRows = reactive(new Map<string, number>())
  let nextPendingId = 1
  /**
   * 本页已**确认成功**的写事实（事件 id → 版本 / 是否已删除）。
   *
   * 列表 GET 可能在我们确认写之前就取好了快照、只是回执晚到；
   * 这种旧快照不得覆盖更新的事实，也不能把已删除的记录放回来。
   * 这是一小块「写结算事实」，不是缓存或事务框架；换身份即清空。
   */
  const confirmedWrites = new Map<string, { version: number; deleted: boolean }>()

  const state = reactive<EventsState>({
    identity: 0,
    filters: emptyFilters(),
    items: [],
    limit: EVENTS_PAGE_SIZE,
    offset: 0,
    total: 0,
    hasMore: false,
    loading: false,
    loaded: false,
    ready: false,
    error: '',
    notice: '',
    rows: {},
    unresolved: {},
  })

  const canApply = computed(() => !state.loading)
  const canNext = computed(() => state.hasMore && !state.loading)
  const canPrev = computed(() => state.offset > 0 && !state.loading)

  function rowOf(eventId: string): EventRowState {
    let row = state.rows[eventId]
    if (row === undefined) {
      row = emptyRow()
      state.rows[eventId] = row
    }
    return row
  }

  function rowPending(eventId: string): boolean {
    return (pendingRows.get(eventId) ?? 0) > 0
  }

  function beginRow(eventId: string): number | null {
    if (rowPending(eventId)) {
      return null
    }
    const id = nextPendingId++
    pendingRows.set(eventId, id)
    rowOf(eventId).pending = true
    return id
  }

  function endRow(eventId: string, id: number): void {
    if (pendingRows.get(eventId) === id) {
      pendingRows.delete(eventId)
    }
    const row = state.rows[eventId]
    if (row !== undefined && !rowPending(eventId)) {
      row.pending = false
    }
  }

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  /** 资源票据（不含读取代次）：用于「每个 await 之后复核是不是同一个身份/筛选」。 */
  function resourceTicket(): ResourceTicket {
    return { identity, scope, filterKey: filterKeyOf(state.filters) }
  }

  function sameResource(t: ResourceTicket): boolean {
    return (
      isCurrent() &&
      t.identity === identity &&
      t.scope === scope &&
      t.filterKey === filterKeyOf(state.filters)
    )
  }

  function writeTicketFor(
    eventId: string,
    action: UnresolvedAction['action'],
    baseVersion: number,
    decision?: ReviewDecision,
  ): WriteTicket {
    return {
      identity,
      scope,
      eventId,
      action,
      baseVersion,
      filterKey: filterKeyOf(state.filters),
      decision,
    }
  }

  /** 这笔写仍属于当前账号吗？（换身份/作用域作废就不属于） */
  function writeStillMine(t: WriteTicket): boolean {
    return !disposed && t.identity === identity && t.scope === scope && scope.isCurrent()
  }

  /** 当前页面还是发写时那个筛选窗口吗？（决定能不能改行/写提示） */
  function sameView(t: WriteTicket): boolean {
    return writeStillMine(t) && t.filterKey === filterKeyOf(state.filters)
  }

  function loadTicket(): LoadTicket {
    return { identity, epoch, scope, filterKey: filterKeyOf(state.filters) }
  }

  function holdsLoad(t: LoadTicket): boolean {
    return sameResource(t) && t.epoch === epoch
  }

  function queryFor(filters: EventFilters, offset: number) {
    return {
      subject: filters.subject.trim(),
      educationStage: filters.educationStage.trim(),
      knowledgePointKey: filters.knowledgePointKey.trim(),
      status: filters.status,
      limit: state.limit,
      offset,
    }
  }

  /** 未确认写是否挡着这条记录的新动作。 */
  function blockedByUnresolved(eventId: string): boolean {
    return state.unresolved[eventId] !== undefined
  }

  function recordUnresolved(
    eventId: string,
    action: UnresolvedAction['action'],
    baseVersion: number,
    decision?: ReviewDecision,
    withRow = true,
  ): void {
    state.unresolved[eventId] = { eventId, action, baseVersion, identity, decision }
    // 页面已经不是发写时的窗口：只登记冻结记录，不改当前行/提示。
    if (withRow) {
      const row = rowOf(eventId)
      row.unconfirmed = action
    }
  }

  function clearUnresolved(eventId: string): void {
    delete state.unresolved[eventId]
    const row = state.rows[eventId]
    if (row !== undefined) {
      row.unconfirmed = ''
    }
  }

  async function loadAt(offset: number): Promise<void> {
    if (!isCurrent()) {
      return
    }
    // 允许新读取取代旧读取（换筛选/翻页/刷新）：epoch 递增，旧回执自然作废。
    epoch += 1
    const t = loadTicket()
    state.loading = true
    // 新条件/新页还没被接纳：旧行只作参考，写操作同步被 store 拦下。
    state.ready = false
    state.error = ''
    try {
      const page = await api.listEvents(queryFor(state.filters, offset), t.scope)
      if (!holdsLoad(t)) {
        return
      }
      // 快照是否**早于**我们已确认的写：版本更低、或已删除的记录又出现。
      const contradicted = page.items.some((item) => {
        const known = confirmedWrites.get(item.id)
        return known !== undefined && (known.deleted || item.version < known.version)
      })
      if (contradicted) {
        // 旧快照不得覆盖已确认事实：不接纳（保持当前 items），并要求用户刷新。
        state.ready = false
        state.notice = '这份列表快照早于刚确认的写操作，暂不作为权威结果；可以刷新查看最新状态。'
        return
      }
      // 快照已经包含这些写：对应的事实标记可以退休。
      for (const item of page.items) {
        const known = confirmedWrites.get(item.id)
        if (known !== undefined && item.version >= known.version) {
          confirmedWrites.delete(item.id)
        }
      }
      state.items = page.items
      state.limit = page.limit
      state.offset = page.offset
      state.total = page.total
      state.hasMore = page.hasMore
      state.loaded = true
      state.ready = true
      // 行内提示是瞬态的；未确认标记从**冻结记录**恢复（切页/切筛选不遗忘）。
      const nextRows: Record<string, EventRowState> = {}
      for (const event of page.items) {
        const unresolvedEntry = state.unresolved[event.id]
        const previous = state.rows[event.id]
        nextRows[event.id] = {
          ...emptyRow(),
          // 仍在途的写不能被一次列表重读「假显示成不在途」。
          pending: rowPending(event.id),
          unconfirmed: unresolvedEntry === undefined ? '' : unresolvedEntry.action,
          decision: previous?.decision ?? null,
        }
      }
      state.rows = nextRows
    } catch (error) {
      if (!holdsLoad(t)) {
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
    await loadAt(state.offset)
  }

  async function setFilters(next: EventFilters): Promise<void> {
    const normalized: EventFilters = {
      subject: next.subject,
      educationStage: next.educationStage,
      knowledgePointKey: next.knowledgePointKey,
      status: next.status,
    }
    if (filterKeyOf(normalized) === filterKeyOf(state.filters) && state.offset === 0) {
      return
    }
    state.filters = normalized
    // 旧行保留展示，但**不**代表新条件已被接受（store 用 ready 拦写）。
    state.offset = 0
    await loadAt(0)
  }

  async function refresh(): Promise<void> {
    await loadAt(state.offset)
  }

  async function nextPage(): Promise<void> {
    if (!state.hasMore) {
      return
    }
    await loadAt(state.offset + state.limit)
  }

  async function prevPage(): Promise<void> {
    if (state.offset <= 0) {
      return
    }
    await loadAt(Math.max(0, state.offset - state.limit))
  }

  /** 重读会把行内瞬态提示清空；本次动作的提示/回执在目标仍在页面上时重新挂回。 */
  function restoreRowFeedback(
    eventId: string,
    notice: string,
    decision: ReviewDecisionResult | null = null,
  ): void {
    const row = state.rows[eventId]
    if (row === undefined) {
      return
    }
    row.notice = notice
    if (decision !== null) {
      row.decision = decision
    }
  }

  function replaceEvent(updated: LearningEvent): void {
    const index = state.items.findIndex((item) => item.id === updated.id)
    if (index !== -1) {
      state.items[index] = updated
    }
  }

  /**
   * 动作之后让「当前页」重新自洽（每一步都复核归属，失效就停）：
   * - 有状态筛选时：记录可能已离开集合 → 重读当前页；
   * - 当前页读空且 offset>0 → 有界回退一页（**与有没有筛选无关**）。
   */
  async function settleAfterMutation(eventId: string, t: ResourceTicket): Promise<void> {
    if (state.filters.status !== '') {
      await loadAt(state.offset)
      if (!sameResource(t)) {
        return
      }
    }
    if (state.items.length === 0 && state.offset > 0) {
      await loadAt(Math.max(0, state.offset - state.limit))
      if (!sameResource(t)) {
        return
      }
    }
    // 目标已不在当前集合：行内提示随行消失即可（冻结的未确认记录不在这里处理）。
    if (!state.items.some((item) => item.id === eventId)) {
      const row = state.rows[eventId]
      if (row !== undefined && row.unconfirmed === '') {
        delete state.rows[eventId]
      }
    }
  }

  /** 动作前的统一门禁：就绪、非在途、且没有被冻结的未确认写挡着。 */
  function writable(event: LearningEvent): boolean {
    return (
      isCurrent() &&
      state.ready &&
      !state.loading &&
      !blockedByUnresolved(event.id) &&
      !rowPending(event.id)
    )
  }

  async function runAction(
    eventId: string,
    action: 'resolve' | 'restore' | 'dispute',
  ): Promise<void> {
    const event = state.items.find((item) => item.id === eventId)
    if (event === undefined || !writable(event)) {
      return
    }
    const allowed =
      action === 'resolve'
        ? canResolve(event)
        : action === 'restore'
          ? canRestore(event)
          : canDispute(event)
    if (!allowed) {
      return
    }
    const id = beginRow(eventId)
    if (id === null) {
      return
    }
    const row = rowOf(eventId)
    row.error = ''
    row.notice = ''
    const wt = writeTicketFor(eventId, action, event.version)
    try {
      const updated = await api.eventAction(eventId, action, wt.baseVersion, wt.scope)
      // 写结果只按**账号/作用域**归属：列表刷新/切页不抹掉这笔写。
      if (!writeStillMine(wt)) {
        return
      }
      const observedVersion =
        state.items.find((item) => item.id === eventId)?.version ?? wt.baseVersion
      if (
        updated.id !== eventId ||
        updated.status !== successStatusOf(action) ||
        // 回执版本不能倒退，也不能覆盖已被接纳的更新版本；不强制精确 +1（幂等返回允许等值）。
        updated.version < observedVersion
      ) {
        // 不可信回执：不改权威行、不报成功，保留同账号/目标/动作/基础版本的未确认记录。
        if (sameView(wt)) {
          row.error = '服务端的回执与这次操作对不上，已按未确认处理。'
        }
        recordUnresolved(eventId, action, wt.baseVersion, undefined, sameView(wt))
        return
      }
      clearUnresolved(eventId)
      confirmedWrites.set(eventId, { version: updated.version, deleted: false })
      if (sameView(wt) && state.items.some((item) => item.id === eventId)) {
        replaceEvent(updated)
        const successNotice =
          action === 'resolve'
            ? '已把这条记录标记为已掌握。'
            : action === 'restore'
              ? '已恢复这条记录。'
              : '已提出异议。'
        row.notice = successNotice
        await settleAfterMutation(eventId, resourceTicket())
        restoreRowFeedback(eventId, successNotice)
      } else {
        state.notice = '这次操作已生效；当前列表还没刷新，可以手动刷新查看最新状态。'
      }
    } catch (error) {
      if (!writeStillMine(wt)) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      const unconfirmed =
        apiError === null ||
        apiError.reason === 'network' ||
        apiError.reason === 'timeout' ||
        (apiError.reason === 'http' && apiError.status >= 500) ||
        apiError.code === ApiCode.malformedResponse
      if (unconfirmed) {
        // 未知写：即使列表已经刷新/切页，也必须进入独立未确认登记。
        if (sameView(wt)) {
          row.error = messageForApiError(error)
        }
        recordUnresolved(eventId, action, wt.baseVersion, undefined, sameView(wt))
        return
      }
      if (!sameView(wt)) {
        return
      }
      row.error = messageForApiError(error)
      if (
        apiError !== null &&
        (apiError.code === ApiCode.learningEventVersionConflict ||
          apiError.code === ApiCode.learningEventInvalidTransition ||
          apiError.code === ApiCode.learningEventSourceUnavailable)
      ) {
        // 明确的状态/版本/来源拒绝：服务端肯定没执行，给真实原因并提示刷新。
        row.notice = '这条记录的状态可能已经变化，刷新列表后再试。'
      }
      if (apiError !== null && apiError.code === ApiCode.learningEventNotFound) {
        row.notice = '这条记录已经不存在或不属于当前账号；刷新列表后再看。'
      }
    } finally {
      endRow(eventId, id)
    }
  }

  async function deleteEvent(eventId: string): Promise<void> {
    const event = state.items.find((item) => item.id === eventId)
    if (event === undefined || !writable(event) || !canDelete(event)) {
      return
    }
    const id = beginRow(eventId)
    if (id === null) {
      return
    }
    const row = rowOf(eventId)
    row.error = ''
    row.notice = ''
    const wt = writeTicketFor(eventId, 'delete', event.version)
    try {
      await api.deleteEvent(eventId, wt.scope)
      if (!writeStillMine(wt)) {
        return
      }
      // 只有服务端确认 204 才算删除成功（不靠列表里找不找得到）。
      clearUnresolved(eventId)
      confirmedWrites.set(eventId, { version: wt.baseVersion, deleted: true })
      if (sameView(wt)) {
        state.items = state.items.filter((item) => item.id !== eventId)
        delete state.rows[eventId]
        state.notice = '已删除这条学习记录（会话与提交不受影响）。'
        // 总数与 items 必须来自**同一份有效事实**：重读当前页（有界一次），
        // 如果刷新已经包含删除结果，也不会再对 total 二次扣减。
        await loadAt(state.offset)
        const rt = resourceTicket()
        if (sameResource(rt) && state.items.length === 0 && state.offset > 0) {
          await loadAt(Math.max(0, state.offset - state.limit))
        }
      } else {
        state.notice = '这次删除已生效；当前列表还没刷新，可以手动刷新查看最新状态。'
      }
    } catch (error) {
      if (!writeStillMine(wt)) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      const unconfirmed =
        apiError === null ||
        apiError.reason === 'network' ||
        apiError.reason === 'timeout' ||
        (apiError.reason === 'http' && apiError.status >= 500) ||
        apiError.code === ApiCode.malformedResponse
      if (unconfirmed) {
        // delete 也会「可能已经写了」：必须留恢复入口，不能当普通拒绝。
        if (sameView(wt)) {
          row.error = messageForApiError(error)
        }
        recordUnresolved(eventId, 'delete', wt.baseVersion, undefined, sameView(wt))
        return
      }
      if (!sameView(wt)) {
        return
      }
      row.error = messageForApiError(error)
      if (apiError !== null && apiError.code === ApiCode.learningEventNotDeletable) {
        row.notice = '只有主对话或旁路追问派生的记录可以删除。'
      }
      if (apiError !== null && apiError.code === ApiCode.learningEventNotFound) {
        row.notice = '这条记录已经不存在或不属于当前账号。'
      }
    } finally {
      endRow(eventId, id)
    }
  }

  async function submitDecision(eventId: string, decision: ReviewDecision): Promise<void> {
    const event = state.items.find((item) => item.id === eventId)
    const role = session.state.user?.role
    if (event === undefined || !writable(event) || !canDecide(event, role)) {
      return
    }
    const id = beginRow(eventId)
    if (id === null) {
      return
    }
    const row = rowOf(eventId)
    row.error = ''
    row.notice = ''
    const wt = writeTicketFor(eventId, 'review-decision', event.version, decision)
    try {
      const result = await api.submitReviewDecision(eventId, decision, wt.baseVersion, wt.scope)
      if (!writeStillMine(wt)) {
        return
      }
      clearUnresolved(eventId)
      confirmedWrites.set(eventId, { version: wt.baseVersion, deleted: false })
      if (sameView(wt) && state.items.some((item) => item.id === eventId)) {
        row.decision = result
        const decisionNotice =
          result.planCreated || result.planUpdated
            ? '复习判断已记录，并更新了复习计划。'
            : '复习判断已记录。'
        row.notice = decisionNotice
        // 自评可能改变来源事件（如补解析知识点）：重读当前页拿真实状态。
        await loadAt(state.offset)
        restoreRowFeedback(eventId, decisionNotice, result)
      } else {
        state.notice = '复习判断已记录；当前列表还没刷新，可以手动刷新查看最新状态。'
      }
    } catch (error) {
      if (!writeStillMine(wt)) {
        return
      }
      const apiError = error instanceof ApiError ? error : null
      const unconfirmed =
        apiError === null ||
        apiError.reason === 'network' ||
        apiError.reason === 'timeout' ||
        (apiError.reason === 'http' && apiError.status >= 500) ||
        apiError.code === ApiCode.malformedResponse
      if (unconfirmed) {
        // 未知：不自动重发、不换事件、不改版本重试。冻结到核对区。
        if (sameView(wt)) {
          row.error = messageForApiError(error)
        }
        recordUnresolved(eventId, 'review-decision', wt.baseVersion, decision, sameView(wt))
        return
      }
      if (!sameView(wt)) {
        return
      }
      row.error = messageForApiError(error)
      if (apiError !== null && apiError.code === ApiCode.reviewDecisionKnowledgePointMissing) {
        row.notice = '这条记录还没有规范的知识点，暂时不能安排复习。'
      }
      if (apiError !== null && apiError.code === ApiCode.learningEventVersionConflict) {
        row.notice = '这条记录已经变化，刷新列表后再做复习判断。'
      }
    } finally {
      endRow(eventId, id)
    }
  }

  /**
   * 有界核对：只重新读**当前这一页**（一次请求），按动作语义解释观察到的状态。
   *
   * - resolve / restore / dispute：只有看到该动作的**成功目标状态**才结算；
   *   没看到就继续未确认（一次列表读数证明不了事务是否提交）。
   * - delete：这一页里还有它 → 没删掉，继续未确认；不在了 → 按已删除结算。
   * - review-decision：涉及自评事件与复习计划的事务，读事件本身**不能**证明它完成 → 继续保持未确认。
   */
  async function reconcile(eventId: string): Promise<void> {
    const entry = state.unresolved[eventId]
    if (!isCurrent() || entry === undefined) {
      return
    }
    const t = resourceTicket()
    // 核对期间用户放弃/替换了这条未确认记录：旧核对不得改动新记录。
    const entryRef = entry
    await loadAt(state.offset)
    if (!sameResource(t) || state.identity !== entry.identity) {
      return
    }
    if (state.unresolved[eventId] !== entryRef) {
      return
    }
    // **只有本次被接纳且成功的读取才能参与核对**：读失败/被更新读取取代时不得下结论。
    if (!state.ready) {
      state.notice = '核对读取没有成功，不能据此得出任何结论；这次操作继续保持未确认。'
      return
    }
    const observed = state.items.find((item) => item.id === eventId)
    const row = state.rows[eventId]

    const settle = (message: string): void => {
      clearUnresolved(eventId)
      if (row !== undefined) {
        row.notice = message
        row.error = ''
      }
      state.notice = message
    }

    if (entry.action === 'review-decision') {
      // 列表读不到自评/计划事务的结果：明确保持未确认。
      if (row !== undefined) {
        row.notice =
          '这次复习判断的结果仍未确认：记录列表看不到自评事件与复习计划是否写入，需要保留未确认。'
      }
      state.notice = '复习判断属于写事务；只重读记录列表无法确认它是否完成，继续保持未确认。'
      return
    }

    if (entry.action === 'delete') {
      // 当前筛选/页看不到它**不等于**全局已删除：没有单事件 GET，不能据此确认成功。
      if (row !== undefined) {
        row.notice =
          observed === undefined
            ? '当前这一页里没有这条记录，但这不能证明它已被全局删除（没有单事件查询）。继续保持未确认。'
            : '当前仍观察到这条记录；这不代表之前的删除请求一定没生效，继续保持未确认。'
      }
      state.notice = '删除只能用 204 回执确认；列表窗口不足以证明删除是否生效，继续保持未确认。'
      return
    }

    const expected = successStatusOf(entry.action)
    if (observed !== undefined && observed.status === expected) {
      settle('已确认这次操作生效（记录状态已经是目标状态）。')
      return
    }
    if (row !== undefined) {
      row.notice =
        observed === undefined
          ? '当前这一页里没有找到这条记录；不会为此扫描全部记录。请调整筛选条件后再核对。'
          : '这条记录还没有变成目标状态，暂时不能断定这次操作已经完成。'
    }
    state.notice = '只重读了当前这一页；没有看到目标状态，继续保持未确认（不扫描全部记录）。'
  }

  function clearRow(eventId: string): void {
    // 只隐藏行内提示：冻结的未确认事实仍然存在（不能当成撤销服务端事实）。
    const row = state.rows[eventId]
    if (row !== undefined) {
      row.notice = ''
      row.error = ''
      row.unconfirmed = ''
    }
  }

  function discardUnresolved(eventId: string): void {
    const entry = state.unresolved[eventId]
    if (entry === undefined) {
      return
    }
    delete state.unresolved[eventId]
    const row = state.rows[eventId]
    if (row !== undefined) {
      row.unconfirmed = ''
      row.notice = '已放弃这条未确认记录；服务端可能仍然保存了它，请以列表的真实状态为准。'
    }
    state.notice = '已放弃这条未确认记录；服务端可能仍然保存了它。'
  }

  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    epoch += 1
    pendingRows.clear()
    state.filters = emptyFilters()
    state.items = []
    state.limit = EVENTS_PAGE_SIZE
    state.offset = 0
    state.total = 0
    state.hasMore = false
    state.loading = false
    state.loaded = false
    state.ready = false
    state.error = ''
    state.notice = ''
    state.rows = {}
    // 另一个账号看不到上一个账号的未确认事实。
    state.unresolved = {}
    confirmedWrites.clear()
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
    get canApply(): boolean {
      return canApply.value
    },
    get canNext(): boolean {
      return canNext.value
    },
    get canPrev(): boolean {
      return canPrev.value
    },
    load,
    setFilters,
    refresh,
    nextPage,
    prevPage,
    runAction,
    deleteEvent,
    submitDecision,
    reconcile,
    clearRow,
    discardUnresolved,
    dispose,
  }
}
