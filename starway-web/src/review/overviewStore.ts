import { computed, reactive, watch } from 'vue'

import { messageForApiError } from '@/api/errors'
import type { ReviewPlan } from '@/api/learning/parse'
import type { PlanStatus } from '@/api/review/enums'
import { POLL_INTERVAL_MAX, POLL_INTERVAL_MIN } from '@/api/review/enums'
import { createReviewApi } from '@/api/review/reviewApi'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

/**
 * 复习中心首页：待复习 + 全部计划。
 *
 * 到期提醒只做**读**：
 * - 间隔完全由服务端的 `poll_interval_seconds` 决定（只把它夹到 60–600，不擅自缩短）；
 * - 全程只有一个计时器，切页/注销/换身份都清掉；
 * - 页面重新可见时做一次有界刷新，并与计时器合并（10 秒内不重复打）。
 * 提醒绝不自动 POST 开始/出题/评价。
 */

export const REVIEW_PAGE_SIZE = 20

export type PlanStatusFilter = '' | PlanStatus

export interface OverviewState {
  identity: number
  dueItems: ReviewPlan[]
  dueLimit: number
  dueOffset: number
  dueTotal: number
  dueHasMore: boolean
  dueLoading: boolean
  dueLoaded: boolean
  /** 当前 dueItems 是否属于**已被接纳**的读取（按钮据此开放）。 */
  dueReady: boolean
  dueError: string
  /** 服务端建议的刷新间隔；还没读到时为 null。 */
  pollIntervalSeconds: number | null

  planStatus: PlanStatusFilter
  planItems: ReviewPlan[]
  planLimit: number
  planOffset: number
  planTotal: number
  planHasMore: boolean
  planLoading: boolean
  planLoaded: boolean
  planReady: boolean
  planError: string

  notice: string
}

export interface OverviewStore {
  readonly state: OverviewState
  readonly canDueNext: boolean
  readonly canDuePrev: boolean
  readonly canPlanNext: boolean
  readonly canPlanPrev: boolean
  load: () => Promise<void>
  refreshDue: () => Promise<void>
  dueNext: () => Promise<void>
  duePrev: () => Promise<void>
  setPlanStatus: (status: PlanStatusFilter) => Promise<void>
  planNext: () => Promise<void>
  planPrev: () => Promise<void>
  /** 页面重新可见：与计时器合并的有界刷新。 */
  pokeVisible: () => void
  dispose: () => void
}

interface LoadTicket {
  identity: number
  epoch: number
  scope: RequestScope
}

function clampPoll(seconds: number): number {
  const effective = Math.min(POLL_INTERVAL_MAX, Math.max(POLL_INTERVAL_MIN, Math.round(seconds)))
  return effective * 1000
}

export function createOverviewStore(session: SessionStore): OverviewStore {
  const api = createReviewApi(session)
  let scope: RequestScope = session.createScope()
  let disposed = false
  let identity = 0
  let dueEpoch = 0
  let planEpoch = 0

  let pollTimer: ReturnType<typeof setTimeout> | null = null
  /** 最近一次 due 读取**开始**的时间（毫秒），用于合并可见性刷新。 */
  let lastDueStartedAt = 0
  let visibilityBound = false
  let pendingTimerRefresh = false

  const state = reactive<OverviewState>({
    identity: 0,
    dueItems: [],
    dueLimit: REVIEW_PAGE_SIZE,
    dueOffset: 0,
    dueTotal: 0,
    dueHasMore: false,
    dueLoading: false,
    dueLoaded: false,
    dueReady: false,
    dueError: '',
    pollIntervalSeconds: null,

    planStatus: '',
    planItems: [],
    planLimit: REVIEW_PAGE_SIZE,
    planOffset: 0,
    planTotal: 0,
    planHasMore: false,
    planLoading: false,
    planLoaded: false,
    planReady: false,
    planError: '',

    notice: '',
  })

  const canDueNext = computed(() => state.dueHasMore && !state.dueLoading)
  const canDuePrev = computed(() => state.dueOffset > 0 && !state.dueLoading)
  const canPlanNext = computed(() => state.planHasMore && !state.planLoading)
  const canPlanPrev = computed(() => state.planOffset > 0 && !state.planLoading)

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  function holds(t: LoadTicket, epochRef: number): boolean {
    return isCurrent() && t.identity === identity && t.scope === scope && t.epoch === epochRef
  }

  function clearPoll(): void {
    if (pollTimer !== null) {
      clearTimeout(pollTimer)
      pollTimer = null
    }
  }

  /**
   * 安排**唯一**计时器。到期后只刷新待复习列表，并且刷新完再重新排下一次 ——
   * 不用 setInterval，避免慢响应时请求叠加。
   */
  function schedulePoll(): void {
    clearPoll()
    if (disposed || state.pollIntervalSeconds === null) {
      return
    }
    pollTimer = setTimeout(() => {
      pollTimer = null
      void (async () => {
        await refreshDue()
        schedulePoll()
      })()
    }, clampPoll(state.pollIntervalSeconds))
  }

  async function loadDueAt(offset: number): Promise<void> {
    if (!isCurrent()) {
      return
    }
    dueEpoch += 1
    const epoch = dueEpoch
    const t: LoadTicket = { identity, epoch, scope }
    state.dueLoading = true
    state.dueReady = false
    state.dueError = ''
    lastDueStartedAt = Date.now()
    try {
      const page = await api.listDue({ limit: state.dueLimit, offset }, t.scope)
      if (!holds(t, dueEpoch)) {
        return
      }
      state.dueItems = page.items
      state.dueLimit = page.limit
      state.dueOffset = page.offset
      state.dueTotal = page.total
      state.dueHasMore = page.hasMore
      state.pollIntervalSeconds = page.pollIntervalSeconds
      state.dueLoaded = true
      state.dueReady = true
      if (page.items.length === 0 && page.offset > 0 && page.total > 0) {
        // 末页变空：有界回退一页，而不是显示一个空白页。
        await loadDueAt(Math.max(0, page.offset - page.limit))
      }
    } catch (error) {
      if (!holds(t, dueEpoch)) {
        return
      }
      state.dueLoaded = false
      state.dueReady = false
      state.dueError = messageForApiError(error)
    } finally {
      if (t.identity === identity && t.epoch === dueEpoch) {
        state.dueLoading = false
      }
    }
  }

  async function loadPlansAt(offset: number): Promise<void> {
    if (!isCurrent()) {
      return
    }
    planEpoch += 1
    const epoch = planEpoch
    const t: LoadTicket = { identity, epoch, scope }
    state.planLoading = true
    state.planReady = false
    state.planError = ''
    try {
      const page = await api.listPlans(
        {
          // 空串不是「全部」：后端把它当非法筛选，所以「全部」时干脆不带 status。
          status: state.planStatus === '' ? undefined : state.planStatus,
          limit: state.planLimit,
          offset,
        },
        t.scope,
      )
      if (!holds(t, planEpoch)) {
        return
      }
      state.planItems = page.items
      state.planLimit = page.limit
      state.planOffset = page.offset
      state.planTotal = page.total
      state.planHasMore = page.hasMore
      state.planLoaded = true
      state.planReady = true
      if (page.items.length === 0 && page.offset > 0 && page.total > 0) {
        // 计划可能在其他地方被删除：末页空时有界回退一页。
        await loadPlansAt(Math.max(0, page.offset - page.limit))
      }
    } catch (error) {
      if (!holds(t, planEpoch)) {
        return
      }
      state.planLoaded = false
      state.planReady = false
      state.planError = messageForApiError(error)
    } finally {
      if (t.identity === identity && t.epoch === planEpoch) {
        state.planLoading = false
      }
    }
  }

  async function load(): Promise<void> {
    await Promise.all([loadDueAt(state.dueOffset), loadPlansAt(state.planOffset)])
    schedulePoll()
  }

  async function refreshDue(): Promise<void> {
    await loadDueAt(state.dueOffset)
    // 读到合法间隔后按它重新排；读失败时保持原计时器节奏。
    if (state.dueReady) {
      schedulePoll()
    }
  }

  async function dueNext(): Promise<void> {
    if (!state.dueHasMore) {
      return
    }
    await loadDueAt(state.dueOffset + state.dueLimit)
  }

  async function duePrev(): Promise<void> {
    if (state.dueOffset <= 0) {
      return
    }
    await loadDueAt(Math.max(0, state.dueOffset - state.dueLimit))
  }

  async function setPlanStatus(status: PlanStatusFilter): Promise<void> {
    if (status === state.planStatus && state.planOffset === 0) {
      return
    }
    state.planStatus = status
    // 旧计划列表只作参考：ready=false 直到新筛选被接纳。
    await loadPlansAt(0)
  }

  async function planNext(): Promise<void> {
    if (!state.planHasMore) {
      return
    }
    await loadPlansAt(state.planOffset + state.planLimit)
  }

  async function planPrev(): Promise<void> {
    if (state.planOffset <= 0) {
      return
    }
    await loadPlansAt(Math.max(0, state.planOffset - state.planLimit))
  }

  /**
   * 页面重新可见：只在已就绪且 10 秒内没读过时刷新一次；
   * 计时器仍然保留，下一次到期照常执行（两个入口合并，不叠加）。
   */
  function pokeVisible(): void {
    if (disposed || document.visibilityState !== 'visible') {
      return
    }
    if (pendingTimerRefresh) {
      return
    }
    if (Date.now() - lastDueStartedAt < 10_000) {
      return
    }
    pendingTimerRefresh = true
    void refreshDue().finally(() => {
      pendingTimerRefresh = false
    })
  }

  function onVisibility(): void {
    pokeVisible()
  }

  function bindVisibility(): void {
    if (visibilityBound || typeof document === 'undefined') {
      return
    }
    document.addEventListener('visibilitychange', onVisibility)
    visibilityBound = true
  }

  function unbindVisibility(): void {
    if (!visibilityBound || typeof document === 'undefined') {
      return
    }
    document.removeEventListener('visibilitychange', onVisibility)
    visibilityBound = false
  }

  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    dueEpoch += 1
    planEpoch += 1
    clearPoll()
    pendingTimerRefresh = false
    state.dueItems = []
    state.dueLimit = REVIEW_PAGE_SIZE
    state.dueOffset = 0
    state.dueTotal = 0
    state.dueHasMore = false
    state.dueLoading = false
    state.dueLoaded = false
    state.dueReady = false
    state.dueError = ''
    state.pollIntervalSeconds = null
    state.planStatus = ''
    state.planItems = []
    state.planLimit = REVIEW_PAGE_SIZE
    state.planOffset = 0
    state.planTotal = 0
    state.planHasMore = false
    state.planLoading = false
    state.planLoaded = false
    state.planReady = false
    state.planError = ''
    state.notice = ''
    const previous = scope
    scope = session.createScope()
    previous.dispose()
  }

  bindVisibility()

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
    unbindVisibility()
    clearPoll()
    scope.dispose()
  }

  return {
    state,
    get canDueNext(): boolean {
      return canDueNext.value
    },
    get canDuePrev(): boolean {
      return canDuePrev.value
    },
    get canPlanNext(): boolean {
      return canPlanNext.value
    },
    get canPlanPrev(): boolean {
      return canPlanPrev.value
    },
    load,
    refreshDue,
    dueNext,
    duePrev,
    setPlanStatus,
    planNext,
    planPrev,
    pokeVisible,
    dispose,
  }
}
