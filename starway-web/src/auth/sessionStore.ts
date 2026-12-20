import { computed, reactive, ref } from 'vue'
import type { ComputedRef, Ref } from 'vue'

import {
  changeAccountPassword,
  fetchCurrentUser,
  loginUser,
  logoutAllSessions,
  logoutSession,
  refreshSessionToken,
  registerUser,
} from '@/api/authApi'
import type { UserProfile } from '@/api/contracts'
import {
  ApiCode,
  ApiError,
  isExplicitSessionExpiry,
  isUnconfirmedFailure,
  messageForApiError,
} from '@/api/errors'
import { normalizeUsername } from '@/api/fieldRules'
import { httpDownload, httpOpenStream, httpRequest } from '@/api/http'
import type {
  BinaryResponse,
  ExpectedAttachment,
  HttpMethod,
  HttpResult,
  StreamResponse,
} from '@/api/http'

import { hasReadableCsrfCookie } from './csrf'
import { clearPrivateRecovery } from './privateRecovery'
import { createCookieCoordinator } from './cookieCoordinator'

/**
 * 会话相位。刻意不用单个 isLoggedIn 布尔值：
 * 「初始化中」「未登录」「认证中」「已认证」「恢复/退出结果待确认」必须分得清，
 * 否则网络错误会被当成「密码错误」，或者把未确认的结果说成已注销。
 */
export type SessionPhase =
  'initializing' | 'anonymous' | 'authenticating' | 'authenticated' | 'unconfirmed'

/** 「待确认」的两种情况：启动恢复待确认（未登录），退出待确认（仍持有会话）。 */
export type UnconfirmedKind = 'restore' | 'logout'

export interface SessionState {
  phase: SessionPhase
  user: UserProfile | null
  unconfirmedKind: UnconfirmedKind | null
  /** 受控提示文案；永远不含令牌、Cookie 或密码。 */
  notice: string
  logoutPending: boolean
  securityPending: boolean
}

export type ActionResult = { ok: true } | { ok: false; message: string }

/**
 * 退出的三种结局。刻意不给「已退出」以外的成功口径：
 * - revoked：后端真的回了 204，内存已清。
 * - left：刷新凭据已明确失效，服务端已没有可撤销的会话；清内存并离开，
 *   但**不**声称「已成功退出」。
 * - unconfirmed：结果未确认（网络/超时/5xx/冲突/明确拒绝）。会话保留，允许显式重试。
 */
export type LogoutOutcome =
  | { status: 'revoked' }
  | { status: 'left'; message: string }
  | { status: 'unconfirmed'; message: string }

export type SecurityActionOutcome =
  | { status: 'completed'; message: string }
  | { status: 'rejected'; message: string; retryAfterSeconds: number | null }
  | { status: 'reauthenticate'; message: string }
  | { status: 'unknown'; message: string }
  | { status: 'superseded'; message: string }
  | { status: 'busy'; message: string }

export type RefreshOutcome =
  | { kind: 'success'; token: string; epoch: number }
  /** 明确 401：刷新凭据确实失效。 */
  | { kind: 'invalid'; error: ApiError }
  /** 403 user_disabled：账号被禁用，与「凭据失效」分开。 */
  | { kind: 'disabled'; error: ApiError }
  /** 网络/超时/409/429/503/来源或 CSRF 配置问题：结果未确认。 */
  | { kind: 'unconfirmed'; error: ApiError }
  /** 结果属于旧代次：必须整个丢弃，不落任何状态。 */
  | { kind: 'stale' }

export interface AuthedReadOptions {
  signal?: AbortSignal
  timeoutMs?: number
  headers?: Record<string, string>
}

/**
 * 一次页面/组件级操作的归属作用域。
 *
 * 工作台里所有异步结果（正文、错误、图片上传/预览、核对、列表、finally 的 pending 标记）
 * 都要靠它来判定「还该不该落地」：认证代次变了、或这次操作被显式释放了，就一律作废。
 * 组件不读会话内部的私有字段，只用这里公开的 isCurrent / signal。
 */
export interface RequestScope {
  /** 创建时所属的认证代次。 */
  readonly generation: number
  /** 作用域被释放、或认证代次变化时触发。 */
  readonly signal: AbortSignal
  isCurrent: () => boolean
  /** 释放：取消自己在途的读取并断开全部关联。 */
  dispose: () => void
}

export interface AuthedRequestOptions {
  method?: HttpMethod
  body?: unknown
  headers?: Record<string, string>
  timeoutMs?: number
  /** 归属作用域；给了它就按它判断当前性与取消。 */
  scope?: RequestScope
  /** A 的旧式裸信号；与 scope 二选一，scope 优先。 */
  signal?: AbortSignal
}

export interface AuthedStreamOptions {
  method?: HttpMethod
  body?: unknown
  headers?: Record<string, string>
  headerTimeoutMs?: number
  /** 事件流必须带作用域：取消与归属都直接由它负责，不再叠加别的信号。 */
  scope: RequestScope
}

export interface SessionStore {
  /** Release browser coordination resources when an app instance is disposed. */
  dispose?: () => void
  readonly state: SessionState
  readonly isAuthenticated: ComputedRef<boolean>
  readonly hasPendingLogout: ComputedRef<boolean>
  /** 启动恢复。整个应用生命周期只真正执行一次，多处并发调用共享同一个 promise。 */
  bootstrap: () => Promise<void>
  /** 用户显式点击「重试恢复」时才再试一次；不做任何自动循环。 */
  retryRestore: () => Promise<void>
  register: (
    rawUsername: string,
    password: string,
    role?: 'student' | 'teacher',
  ) => Promise<ActionResult>
  login: (rawUsername: string, password: string) => Promise<ActionResult>
  logout: () => Promise<LogoutOutcome>
  changePassword: (currentPassword: string, newPassword: string) => Promise<SecurityActionOutcome>
  logoutAll: () => Promise<SecurityActionOutcome>
  refresh: () => Promise<RefreshOutcome>
  /** 通用读请求：GET 认证失败时至多一次受控刷新后重试，绝不重放任意 POST。 */
  authedReadJson: (path: string, options?: AuthedReadOptions) => Promise<HttpResult>
  /** 创建一个归属作用域；认证代次变化时会被自动作废并中止。 */
  createScope: () => RequestScope
  /**
   * 当前认证代次（可响应）。
   *
   * 页面级单例（Pin / 旁路）**不能**只在构造时建一次作用域：登录、退出、失效
   * 都会推进代次，旧作用域从此永远 `!isCurrent()`。这些单例靠观察这个值
   * 同步完成「作废旧作用域 → 清私有状态 → 为新代次建可用作用域」，
   * 而不是让用户整页刷新。
   */
  readonly generation: Ref<number>
  /**
   * 已认证 JSON 请求。GET/HEAD 沿用「最多一次单飞刷新后重试」；
   * 写操作（POST/DELETE/…）**绝不自动重发**，只协调一次刷新后把 401 交回调用方，
   * 让用户显式重试时手上已经有可用令牌。
   */
  authedRequestJson: (path: string, options?: AuthedRequestOptions) => Promise<HttpResult>
  /** 打开已认证事件流。不自动刷新后重发，也不在 401 时重开。 */
  authedOpenStream: (path: string, options: AuthedStreamOptions) => Promise<StreamResponse>
  /**
   * 已认证附件下载：同源 GET + Bearer，跟随真实重定向，有界读成临时 Blob。
   * 同样不自动刷新后重发；归属（代次/作用域）在读完后再核一次。
   */
  authedDownload: (
    path: string,
    options: {
      scope: RequestScope
      timeoutMs?: number
      maxBytes?: number
      expected?: ExpectedAttachment
    },
  ) => Promise<BinaryResponse>
}

/** 出队时发现操作已作废，就不再触网。 */
const COOKIE_OP_CANCELLED = Symbol('cookie-op-cancelled')

type CookieOpResult<T> = T | typeof COOKIE_OP_CANCELLED

function unknownError(): ApiError {
  return new ApiError({
    reason: 'http',
    status: 0,
    code: ApiCode.unexpectedStatus,
    message: 'unknown failure',
  })
}

function sessionMissingError(): ApiError {
  return new ApiError({
    reason: 'local',
    code: ApiCode.sessionInvalid,
    message: 'no in-memory access token',
  })
}

/** 结果已经不属于当前认证代次：丢弃它，而不是把它伪装成这次会话的失败。 */
function staleGenerationError(): ApiError {
  return new ApiError({
    reason: 'superseded',
    code: ApiCode.staleGeneration,
    message: 'stale generation result discarded',
  })
}

function asApiError(error: unknown): ApiError {
  return error instanceof ApiError ? error : unknownError()
}

/** 把刷新失败归到四种结局之一 —— 只有明确 401 才算「已失效」。 */
function classifyRefreshFailure(error: unknown): RefreshOutcome {
  const apiError = asApiError(error)
  if (isExplicitSessionExpiry(apiError)) {
    return { kind: 'invalid', error: apiError }
  }
  if (
    apiError.reason === 'http' &&
    apiError.status === 403 &&
    apiError.code === ApiCode.userDisabled
  ) {
    return { kind: 'disabled', error: apiError }
  }
  return { kind: 'unconfirmed', error: apiError }
}

/**
 * 刷新没能给出新令牌时，调用者该收到什么错误。
 *
 * 关键：暂不可用/冲突/限流**不得**被最初那个 401 顶替 ——
 * 那会把「刷新服务暂时挂了」说成「你的会话确定失效」。
 */
function errorForRefreshOutcome(outcome: RefreshOutcome, fallback: unknown): ApiError {
  switch (outcome.kind) {
    case 'invalid':
    case 'disabled':
    case 'unconfirmed':
      return outcome.error
    case 'stale':
      // 刷新本身被更新的一次会话动作作废了：这次读请求的原始失败才是事实。
      return asApiError(fallback)
    case 'success':
      return asApiError(fallback)
  }
}

/**
 * 一次退出尝试的内部结论，带**归属标记**。
 *
 * 关键是区分两种「代次推进」：
 * - `sessionGone`：本次退出自己在代次仍归属自己时确认了刷新凭据失效，
 *   随后的代次推进是它自己清身份造成的 —— 这条自证结论可以清当前身份。
 * - `superseded`：更新的会话意图（新登录 / 新恢复）作废了本次退出 ——
 *   不触网、不改身份、不改提示，也不发起任何导航。
 */
type LogoutAttempt =
  | { kind: 'revoked' }
  | { kind: 'sessionGone'; error: ApiError }
  | { kind: 'failed'; error: ApiError }
  | { kind: 'superseded'; error: ApiError }

export function createSessionStore(): SessionStore {
  const state = reactive<SessionState>({
    phase: 'initializing',
    user: null,
    unconfirmedKind: null,
    notice: '',
    logoutPending: false,
    securityPending: false,
  })

  /**
   * 访问令牌只在内存里。刻意不做成响应式，避免被模板或 devtools 顺手渲染出去；
   * 也绝不写入 localStorage / sessionStorage。
   */
  let accessToken: string | null = null

  /** 认证代次。开始新登录、退出或清空会话时自增，用来作废所有在途的旧结果。 */
  let epoch = 0

  /** 对外广播的代次（见 SessionStore.generation）。 */
  const generation = ref(0)
  const cookieCoordinator = createCookieCoordinator(() => {
    invalidateIdentity('另一个标签页更改了登录状态；本页私有内容已清除，请重新确认登录。')
  })

  let bootstrapPromise: Promise<void> | null = null

  /**
   * 会写 Cookie 的操作（login / refresh / logout / logout-all / password change）的串行边界。
   *
   * epoch 只能挡住 JS 状态，挡不住浏览器处理旧响应的 Set-Cookie，
   * 所以这些 Cookie 写操作不能在途交错。这里只是"上一次有界结束再放下一次"，
   * 不是任务队列；每个请求自身有 10s 超时，因此排队是有界的。
   */
  let cookieOpChain: Promise<unknown> = Promise.resolve()

  let inflightRefresh: { epoch: number; promise: Promise<RefreshOutcome> } | null = null
  let activeSecurityOperation: number | null = null
  let nextSecurityOperation = 0
  let activeLogoutOperation: number | null = null
  let nextLogoutOperation = 0

  /**
   * 仍然存活的请求作用域。
   *
   * 认证代次一变（重新登录 / 退出 / 明确失效），这些作用域要立刻作废**并中止**：
   * 只把代次号加一而不取消在途读取，旧页面的请求会继续占着连接、继续回写结果。
   */
  const liveScopes = new Set<{ abort: () => void }>()

  const isAuthenticated = computed(
    () =>
      state.phase === 'authenticated' ||
      (state.phase === 'unconfirmed' && state.unconfirmedKind === 'logout'),
  )

  const hasPendingLogout = computed(() => state.logoutPending)

  /**
   * 排队执行一个会改 Cookie 的操作。
   *
   * 出队时会**再核对一次归属**：排队期间被作废的操作直接取消，不触网。
   * 只忽略返回后的 JS 状态不算数 —— 一个过时的 login 一旦发出去，
   * 浏览器仍会照它的 Set-Cookie 改掉 Cookie。
   *
   * 已经发出的请求则按原有的有界完成/超时规则处理：
   * AbortController 回滚不了服务端已执行的动作，也回滚不了已经收到的 Set-Cookie。
   */
  function enqueueCookieOp<T>(
    generation: number,
    operation: () => Promise<T>,
  ): Promise<CookieOpResult<T>> {
    const run = async (): Promise<CookieOpResult<T>> => {
      if (generation !== epoch) {
        return COOKIE_OP_CANCELLED
      }
      return await cookieCoordinator.run(
        async () => {
          if (generation !== epoch) return COOKIE_OP_CANCELLED
          return operation()
        },
        () => COOKIE_OP_CANCELLED,
      )
    }
    const result = cookieOpChain.then(run, run)
    cookieOpChain = result.then(
      () => undefined,
      () => undefined,
    )
    return result
  }

  /**
   * 作废所有在途旧结果，并返回新代次。
   *
   * 同时中止全部存活作用域：换了账号/会话之后，旧页面在途的读取必须被真正取消，
   * 而不是只靠 isCurrent() 忽略结果。
   */
  function beginGeneration(preserveSavedRecovery = false): number {
    clearPrivateRecovery(preserveSavedRecovery)
    epoch += 1
    activeSecurityOperation = null
    state.securityPending = false
    activeLogoutOperation = null
    state.logoutPending = false
    for (const scope of liveScopes) {
      scope.abort()
    }
    liveScopes.clear()
    // 通知必须放在**作废之后**：订阅者会在这里为新代次建新作用域，
    // 若在此之前通知，新作用域会被上面的循环当场中止。
    generation.value = epoch
    return epoch
  }

  /** 公开的归属作用域。组件只依赖它，不读内部字段。 */
  function createScope(): RequestScope {
    const generation = epoch
    const controller = new AbortController()
    let disposed = false

    const entry = {
      abort: (): void => {
        if (!controller.signal.aborted) {
          controller.abort()
        }
      },
    }
    liveScopes.add(entry)

    return {
      generation,
      signal: controller.signal,
      isCurrent: () => !disposed && cookieCoordinator.isCurrent() && generation === epoch,
      dispose: () => {
        if (disposed) {
          return
        }
        disposed = true
        liveScopes.delete(entry)
        entry.abort()
      },
    }
  }

  function resetStateToAnonymous(): void {
    accessToken = null
    state.user = null
    state.unconfirmedKind = null
    state.notice = ''
    state.phase = 'anonymous'
  }

  /**
   * 明确失效：作废当前代次、清掉访问令牌与身份。
   * 这样受保护界面会立刻停摆，而不是继续显示成已登录、等下一次导航才发现。
   */
  function invalidateIdentity(notice: string): void {
    beginGeneration()
    accessToken = null
    state.user = null
    state.unconfirmedKind = null
    state.notice = notice
    state.phase = 'anonymous'
  }

  /**
   * 发布身份。只有「登录/刷新响应结构合法 **且** /me 成功」才会走到这里，
   * 并且必须通过代次校验，否则旧结果不得恢复任何人。
   */
  function publishIdentity(profile: UserProfile, token: string, generation: number): boolean {
    if (!cookieCoordinator.isCurrent() || generation !== epoch) {
      return false
    }
    accessToken = token
    state.user = profile
    state.unconfirmedKind = null
    state.notice = ''
    state.phase = 'authenticated'
    return true
  }

  /**
   * 单飞刷新：同一代次的并发失效请求共用一个 in-flight promise。
   *
   * 刷新成功会**把新令牌存回当前会话**（否则后续请求会继续拿旧令牌、
   * 每次都先失败再刷一次）；刷新明确失效会作废代次并清身份。
   */
  function refresh(): Promise<RefreshOutcome> {
    if (inflightRefresh !== null && inflightRefresh.epoch === epoch) {
      return inflightRefresh.promise
    }
    const generation = epoch
    const promise = enqueueCookieOp(generation, refreshSessionToken).then(
      (payload): RefreshOutcome => {
        if (payload === COOKIE_OP_CANCELLED || generation !== epoch) {
          return { kind: 'stale' }
        }
        // 采纳新令牌：后续请求直接用它，不再重复刷新。
        accessToken = payload.accessToken
        return { kind: 'success', token: payload.accessToken, epoch: generation }
      },
      (error: unknown): RefreshOutcome => {
        if (generation !== epoch) {
          return { kind: 'stale' }
        }
        const outcome = classifyRefreshFailure(error)
        if (outcome.kind === 'invalid' || outcome.kind === 'disabled') {
          // 明确失效：不能让界面继续显示为已登录。
          invalidateIdentity(outcome.kind === 'disabled' ? messageForApiError(outcome.error) : '')
        } else if (outcome.kind === 'unconfirmed') {
          // 未确认：既不冒充失效，也不静默 —— 保留会话，留下受控提示，绝不循环重试。
          state.notice = messageForApiError(outcome.error)
        }
        return outcome
      },
    )
    inflightRefresh = { epoch: generation, promise }
    void promise.then(() => {
      if (inflightRefresh !== null && inflightRefresh.promise === promise) {
        inflightRefresh = null
      }
    })
    return promise
  }

  /** 用刷新得到的 token 取真实 /me；失败时按「确认失效」与「未确认」分开处理。 */
  async function adoptRefreshedToken(token: string, generation: number): Promise<void> {
    let profile: UserProfile
    try {
      profile = await fetchCurrentUser(token)
    } catch (error) {
      if (generation !== epoch) {
        return
      }
      if (isExplicitSessionExpiry(error)) {
        invalidateIdentity('')
      } else {
        accessToken = null
        state.user = null
        state.unconfirmedKind = 'restore'
        state.notice = messageForApiError(error)
        state.phase = 'unconfirmed'
      }
      return
    }
    publishIdentity(profile, token, generation)
  }

  async function doBootstrap(): Promise<void> {
    if (!hasReadableCsrfCookie()) {
      // 没有任何可读的刷新凭据线索：直接、安全地进入访客态，不猜也不重试。
      resetStateToAnonymous()
      return
    }

    state.phase = 'initializing'
    const generation = epoch
    const outcome = await refresh()

    if (generation !== epoch) {
      return
    }

    // invalid / disabled 的「清身份」已由 refresh() 落定；stale 不落任何状态。
    switch (outcome.kind) {
      case 'stale':
      case 'invalid':
      case 'disabled':
        return
      case 'unconfirmed': {
        accessToken = null
        state.user = null
        state.unconfirmedKind = 'restore'
        state.notice = messageForApiError(outcome.error)
        state.phase = 'unconfirmed'
        return
      }
      case 'success': {
        await adoptRefreshedToken(outcome.token, generation)
        return
      }
    }
  }

  function bootstrap(): Promise<void> {
    if (bootstrapPromise !== null) {
      return bootstrapPromise
    }
    bootstrapPromise = doBootstrap()
    return bootstrapPromise
  }

  function retryRestore(): Promise<void> {
    // 显式的用户动作，不是自动重试：只有点了「重试恢复」才再走一次。
    // 恢复暂时失败不等于换账号；仍须 /me 确认同一账号后才能恢复记录。
    beginGeneration(true)
    bootstrapPromise = doBootstrap()
    return bootstrapPromise
  }

  /**
   * 注册。仅允许 student/teacher，省略时兼容学生注册。
   * 成功也不发布身份、不写任何会话状态 —— 注册不等于登录。
   */
  async function register(
    rawUsername: string,
    password: string,
    role?: 'student' | 'teacher',
  ): Promise<ActionResult> {
    try {
      await registerUser({ username: normalizeUsername(rawUsername), password, role })
      return { ok: true }
    } catch (error) {
      return { ok: false, message: messageForApiError(error) }
    }
  }

  async function login(rawUsername: string, password: string): Promise<ActionResult> {
    if (state.phase === 'authenticating') {
      return { ok: false, message: '正在登录，请稍候。' }
    }

    // 立刻作废旧代次：旧的 refresh / /me / 登录结果不得恢复任何人、覆盖新账号或触发导航。
    const generation = beginGeneration()
    cookieCoordinator.announceIdentityChange()
    accessToken = null
    state.user = null
    state.unconfirmedKind = null
    state.notice = ''
    state.phase = 'authenticating'

    const superseded: ActionResult = { ok: false, message: '本次登录结果已作废，请重试。' }

    try {
      const result = await enqueueCookieOp(generation, () =>
        // 用户名去首尾空白；密码原样提交。
        loginUser({ username: normalizeUsername(rawUsername), password }),
      )
      // 排队期间被作废的登录：请求根本没发出去，直接作罢。
      if (result === COOKIE_OP_CANCELLED || generation !== epoch) {
        return superseded
      }

      // 身份只在 /me 成功之后才发布 —— 不从登录响应或 JWT 猜角色。
      const profile = await fetchCurrentUser(result.accessToken)
      if (generation !== epoch) {
        return superseded
      }

      publishIdentity(profile, result.accessToken, generation)
      return { ok: true }
    } catch (error) {
      if (generation !== epoch) {
        return superseded
      }
      resetStateToAnonymous()
      return { ok: false, message: messageForApiError(error) }
    }
  }

  async function runSecurityAction(
    kind: 'password' | 'logout-all',
    operation: (token: string) => Promise<void>,
  ): Promise<SecurityActionOutcome> {
    const userId = state.user?.id
    if (userId === undefined || accessToken === null) {
      return { status: 'reauthenticate', message: '请重新登录后再进行账号安全操作。' }
    }
    // 单设备退出结果未确认时，服务端会话可能仍有效。保持既有身份契约，
    // 但不让账号安全操作返回 reauthenticate（路由守卫会把仍认证的用户送回首页）。
    // 用户可先显式重试当前设备退出；只有退出被确认后再重新登录并执行安全操作。
    if (state.phase === 'unconfirmed' && state.unconfirmedKind === 'logout') {
      return {
        status: 'rejected',
        message:
          '当前设备退出尚未确认。请先重试退出当前设备；确认退出并重新登录后，再进行此安全操作。',
        retryAfterSeconds: null,
      }
    }
    if (state.phase !== 'authenticated') {
      return { status: 'reauthenticate', message: '请重新登录后再进行账号安全操作。' }
    }
    if (activeSecurityOperation !== null || state.logoutPending) {
      return { status: 'busy', message: '另一个账号安全操作正在进行，请稍候。' }
    }

    const generation = epoch
    const operationId = ++nextSecurityOperation
    cookieCoordinator.announceIdentityChange()
    activeSecurityOperation = operationId
    state.securityPending = true
    state.notice = ''

    const stillOwned = (): boolean =>
      activeSecurityOperation === operationId && generation === epoch && state.user?.id === userId

    try {
      const queued = await enqueueCookieOp(generation, async () => {
        const token = accessToken
        if (token === null) {
          throw sessionMissingError()
        }
        await operation(token)
        return true
      })
      if (queued === COOKIE_OP_CANCELLED || !stillOwned()) {
        return { status: 'superseded', message: '本次操作已被更新的登录状态取代。' }
      }

      const message =
        kind === 'password'
          ? '密码已修改，所有设备会话均已退出，请使用新密码重新登录。'
          : '已退出所有设备（包含当前设备），请重新登录。'
      beginGeneration()
      resetStateToAnonymous()
      state.notice = message
      return { status: 'completed', message }
    } catch (error) {
      if (!stillOwned()) {
        return { status: 'superseded', message: '本次操作已被更新的登录状态取代。' }
      }
      const apiError = asApiError(error)
      const message = messageForApiError(apiError)
      const requiresLogin =
        apiError.reason === 'http' &&
        (apiError.status === 401 ||
          (apiError.status === 403 && apiError.code === ApiCode.userDisabled) ||
          (kind === 'password' &&
            apiError.status === 409 &&
            apiError.code === ApiCode.passwordChangeConflict))

      if (requiresLogin) {
        invalidateIdentity(message)
        return { status: 'reauthenticate', message }
      }

      const resultUnknown =
        apiError.reason === 'network' ||
        apiError.reason === 'timeout' ||
        (apiError.reason === 'http' && apiError.status >= 500) ||
        apiError.code === ApiCode.malformedResponse ||
        apiError.code === ApiCode.unexpectedStatus

      if (resultUnknown) {
        const notice = `操作结果未确认。为保护账号，本地登录状态已清除；浏览器中的刷新 Cookie 未由页面主动删除。${message}请重新登录并核对账号状态。`
        invalidateIdentity(notice)
        return { status: 'unknown', message: notice }
      }

      return {
        status: 'rejected',
        message,
        retryAfterSeconds: apiError.retryAfterSeconds,
      }
    } finally {
      if (activeSecurityOperation === operationId) {
        activeSecurityOperation = null
        state.securityPending = false
      }
    }
  }

  function changePassword(
    currentPassword: string,
    newPassword: string,
  ): Promise<SecurityActionOutcome> {
    return runSecurityAction('password', (token) =>
      changeAccountPassword(token, { currentPassword, newPassword }),
    )
  }

  function logoutAll(): Promise<SecurityActionOutcome> {
    return runSecurityAction('logout-all', logoutAllSessions)
  }

  /** 退出请求：仅在明确 401 时做一次受控刷新后重试一次。 */
  async function performLogoutRequest(generation: number): Promise<LogoutAttempt> {
    const token = accessToken
    if (token === null) {
      return generation === epoch
        ? { kind: 'sessionGone', error: sessionMissingError() }
        : { kind: 'superseded', error: staleGenerationError() }
    }

    try {
      const result = await enqueueCookieOp(generation, () => logoutSession(token).then(() => true))
      if (result === COOKIE_OP_CANCELLED) {
        return { kind: 'superseded', error: staleGenerationError() }
      }
      // 请求已经发出，但返回时代次可能已被更新的会话意图取代。
      if (generation !== epoch) {
        return { kind: 'superseded', error: staleGenerationError() }
      }
      return { kind: 'revoked' }
    } catch (error) {
      const apiError = asApiError(error)

      // 决定要不要刷新**之前**先核对归属：旧退出的迟到 401
      // 绝不能拿新会话去刷新 —— 更不能借那次刷新清掉新账号。
      if (generation !== epoch) {
        return { kind: 'superseded', error: staleGenerationError() }
      }
      if (!isExplicitSessionExpiry(apiError)) {
        // 网络/5xx/明确拒绝：绝不自动重发。
        return { kind: 'failed', error: apiError }
      }

      const outcome = await refresh()
      switch (outcome.kind) {
        case 'success': {
          if (generation !== epoch) {
            return { kind: 'superseded', error: staleGenerationError() }
          }
          try {
            const retried = await enqueueCookieOp(generation, () =>
              logoutSession(outcome.token).then(() => true),
            )
            if (retried === COOKIE_OP_CANCELLED) {
              return { kind: 'superseded', error: staleGenerationError() }
            }
            // 第二次退出也已发出：返回时再核对一次归属。
            if (generation !== epoch) {
              return { kind: 'superseded', error: staleGenerationError() }
            }
            return { kind: 'revoked' }
          } catch (retryError) {
            if (generation !== epoch) {
              return { kind: 'superseded', error: staleGenerationError() }
            }
            return { kind: 'failed', error: asApiError(retryError) }
          }
        }
        case 'invalid':
        case 'disabled':
          // 刷新凭据已明确失效：服务端已没有可撤销的会话。
          // refresh() 只在代次仍归属本操作时才判定失效，所以这是本次退出
          // **自己**确认出来的结论，可以据此清身份（代次推进也是它自己造成的）。
          return { kind: 'sessionGone', error: outcome.error }
        case 'unconfirmed':
          // 连刷新都没结论，整体结果就是未确认 —— 不能用最初那个 401 冒充确定结论。
          return { kind: 'failed', error: outcome.error }
        case 'stale':
          // 刷新自己被更新的会话动作作废了：本次退出整体作废。
          return { kind: 'superseded', error: staleGenerationError() }
      }
    }
  }

  async function logout(): Promise<LogoutOutcome> {
    if (state.securityPending) {
      return { status: 'unconfirmed', message: '账号安全操作正在进行，请稍候。' }
    }
    if (state.logoutPending) {
      return { status: 'unconfirmed', message: '正在退出，请稍候。' }
    }
    cookieCoordinator.announceIdentityChange()

    if (!isAuthenticated.value) {
      // 当下没有已认证会话，但可能有一个还没落地的登录结果在途。
      // 必须作废它：否则那个响应会在「退出」之后把用户重新变成已登录。
      const pendingLogin = state.phase === 'authenticating'
      beginGeneration()
      resetStateToAnonymous()
      if (pendingLogin) {
        // 没有收到任何 204，就不能宣称服务端会话已撤销。
        const message = '已取消进行中的登录；服务端是否已建立会话未能确认。'
        state.notice = message
        return { status: 'unconfirmed', message }
      }
      return { status: 'revoked' }
    }

    const generation = beginGeneration()
    const logoutOperationId = ++nextLogoutOperation
    activeLogoutOperation = logoutOperationId
    state.logoutPending = true
    state.notice = ''

    try {
      const attempt = await performLogoutRequest(generation)

      if (attempt.kind === 'superseded') {
        // 本次退出已被更新的会话意图（新登录 / 新恢复）作废：
        // 不碰当前身份、不碰提示、不发起任何导航，也不宣称任何退出结论。
        return { status: 'unconfirmed', message: '退出结果已作废。' }
      }

      if (attempt.kind === 'sessionGone') {
        // 刷新凭据明确失效，服务端已无可撤销的会话：清内存并离开。
        // 但仍然不写「已成功退出」，也不留一个怎么点都出不去/退不掉的按钮。
        //
        // 这一支刻意放在代次检查**之前**：这里的代次变化是 refresh() 在确认失效后
        // 清身份时自己造成的（refresh() 只在代次仍属于自己时才判定失效），
        // 属于本轮退出自己的结论，不是外部动作作废了本次尝试。
        // 除此之外没有任何分支可以绕过下面这次代次检查。
        resetStateToAnonymous()
        const message = `登录状态已失效，未能由本设备执行退出。${messageForApiError(attempt.error)}`
        state.notice = message
        return { status: 'left', message }
      }

      if (generation !== epoch) {
        return { status: 'unconfirmed', message: '退出结果已作废。' }
      }

      if (attempt.kind === 'revoked') {
        // 成功只认后端 204（由 authApi 断言）；随后才清内存。
        resetStateToAnonymous()
        return { status: 'revoked' }
      }

      const apiError = attempt.error
      if (isUnconfirmedFailure(apiError)) {
        state.notice = `退出未确认：${messageForApiError(apiError)}服务端可能仍保留本次会话。`
      } else {
        state.notice = `退出未成功：${messageForApiError(apiError)}`
      }
      // 不宣称服务端已撤销，也不"仅清 UI"：保留会话状态，等用户显式重试。
      state.unconfirmedKind = 'logout'
      state.phase = 'unconfirmed'
      return { status: 'unconfirmed', message: state.notice }
    } finally {
      if (activeLogoutOperation === logoutOperationId) {
        activeLogoutOperation = null
        state.logoutPending = false
      }
    }
  }

  /**
   * 已认证 JSON 请求的核心。
   *
   * 代次在**发起前**捕获，并在每个检查点核对；给了作用域还要额外看 isCurrent()。
   * 这样迟到的旧结果既不会交付数据，也不会拿新会话去刷新。
   */
  async function runAuthedJson(
    path: string,
    method: HttpMethod,
    body: unknown,
    headers: Record<string, string> | undefined,
    timeoutMs: number | undefined,
    rawSignal: AbortSignal | undefined,
    scope: RequestScope | undefined,
    refreshRetryAllowed: boolean,
  ): Promise<HttpResult> {
    const generation = epoch
    const scopeCurrent = (): boolean =>
      cookieCoordinator.isCurrent() &&
      generation === epoch &&
      (scope === undefined || scope.isCurrent())

    const initialToken = accessToken
    if (initialToken === null) {
      throw sessionMissingError()
    }
    if (!scopeCurrent()) {
      throw staleGenerationError()
    }

    // scope 优先：它的 signal 就是这次请求唯一的取消来源，不再叠加别的信号。
    const signal = scope !== undefined ? scope.signal : rawSignal

    const send = (token: string): Promise<HttpResult> =>
      httpRequest(path, {
        method,
        body,
        headers: { Authorization: `Bearer ${token}`, ...headers },
        signal,
        timeoutMs,
      })

    let firstResult: HttpResult | null = null
    let firstError: unknown = null
    try {
      firstResult = await send(initialToken)
    } catch (error) {
      firstError = error
    }

    if (!scopeCurrent()) {
      throw staleGenerationError()
    }
    if (firstResult !== null) {
      return firstResult
    }
    if (!isExplicitSessionExpiry(firstError)) {
      throw firstError
    }

    if (!refreshRetryAllowed) {
      // 写操作绝不自动重发。仍然协调一次刷新，让用户显式重试时手上已有可用令牌，
      // 然后把原来的 401 交回调用方 —— 是否再次提交由用户决定。
      await refresh()
      if (!scopeCurrent()) {
        throw staleGenerationError()
      }
      throw firstError
    }

    const outcome = await refresh()
    if (outcome.kind !== 'success') {
      throw errorForRefreshOutcome(outcome, firstError)
    }
    if (!scopeCurrent()) {
      throw staleGenerationError()
    }

    let retried: HttpResult | null = null
    let retryError: unknown = null
    try {
      retried = await send(outcome.token)
    } catch (error) {
      retryError = error
    }
    if (!scopeCurrent()) {
      throw staleGenerationError()
    }
    if (retried !== null) {
      return retried
    }
    throw retryError
  }

  function authedReadJson(path: string, options: AuthedReadOptions = {}): Promise<HttpResult> {
    // A 的公开形态保持不变：GET，最多一次刷新重试。
    return runAuthedJson(
      path,
      'GET',
      undefined,
      options.headers,
      options.timeoutMs,
      options.signal,
      undefined,
      true,
    )
  }

  function authedRequestJson(
    path: string,
    options: AuthedRequestOptions = {},
  ): Promise<HttpResult> {
    const method = options.method ?? 'GET'
    // 只有幂等的读取才允许「刷新后重试一次」；写操作一律不自动重放。
    const refreshRetryAllowed = method === 'GET' || method === 'HEAD'
    return runAuthedJson(
      path,
      method,
      options.body,
      options.headers,
      options.timeoutMs,
      options.signal,
      options.scope,
      refreshRetryAllowed,
    )
  }

  /** 打开已认证事件流。不自动刷新后重发，也不在 401 时重开。 */
  async function authedOpenStream(
    path: string,
    options: AuthedStreamOptions,
  ): Promise<StreamResponse> {
    const { scope } = options
    const generation = epoch
    const token = accessToken
    if (token === null) {
      throw sessionMissingError()
    }
    if (generation !== epoch || !scope.isCurrent()) {
      throw staleGenerationError()
    }

    const response = await httpOpenStream(path, {
      method: options.method ?? 'POST',
      body: options.body,
      headers: { Authorization: `Bearer ${token}`, ...options.headers },
      signal: scope.signal,
      headerTimeoutMs: options.headerTimeoutMs,
    })

    if (generation !== epoch || !scope.isCurrent()) {
      // 响应头回来了但归属已经变了：立刻丢掉这个流，不留着它继续读下去。
      try {
        await response.body.cancel()
      } catch {
        // 取消失败只是资源回收不完美，不覆盖「结果已作废」这个主结论。
      }
      throw staleGenerationError()
    }

    return response
  }

  /**
   * 已认证的**附件下载**：带 Bearer 的同源 GET，跟随真实重定向（后端 302 到短期签名地址），
   * 有界地读成临时 Blob。
   *
   * 与事件流同一套纪律：代次在发起前捕获、读完再核一次；
   * **不自动刷新后重发**（与 `authedOpenStream` 一致）—— 401 交回调用方，
   * 由用户显式重试，绝不把写/读悄悄重放一遍。
   * 令牌只加在同源请求头上：重定向到对象存储由浏览器自己处理，
   * 我们既不复制 Authorization/Cookie，也不把签名地址落到日志或路由里。
   */
  async function authedDownload(
    path: string,
    options: {
      scope: RequestScope
      timeoutMs?: number
      maxBytes?: number
      expected?: ExpectedAttachment
    },
  ): Promise<BinaryResponse> {
    const { scope } = options
    const generation = epoch
    const token = accessToken
    if (token === null) {
      throw sessionMissingError()
    }
    if (generation !== epoch || !scope.isCurrent()) {
      throw staleGenerationError()
    }

    const response = await httpDownload(path, {
      headers: { Authorization: `Bearer ${token}` },
      signal: scope.signal,
      timeoutMs: options.timeoutMs,
      maxBytes: options.maxBytes,
      expected: options.expected,
    })

    if (generation !== epoch || !scope.isCurrent()) {
      // 字节已经读进来了，但归属已变：直接丢弃这个 Blob，不交给页面。
      throw staleGenerationError()
    }

    return response
  }

  return {
    dispose: () => {
      beginGeneration()
      resetStateToAnonymous()
      cookieCoordinator.close()
    },
    state,
    isAuthenticated,
    hasPendingLogout,
    bootstrap,
    retryRestore,
    register,
    login,
    logout,
    changePassword,
    logoutAll,
    refresh,
    authedReadJson,
    createScope,
    generation,
    authedRequestJson,
    authedOpenStream,
    authedDownload,
  }
}
