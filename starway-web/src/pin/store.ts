import { computed, reactive, watch } from 'vue'

import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { createPinApi } from '@/api/pin/pinApi'
import { isNoPinError } from '@/api/pin/pinApi'
import type { ConversationPin } from '@/api/pin/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'
import { createPendingRegistry } from '@/courses/pendingOps'
import type { PendingRegistry } from '@/courses/pendingOps'

/**
 * 会话 Pin 的页面状态。
 *
 * 四条硬规矩（都来自真实契约）：
 * 1. **只有明确的 404 `conversation_pin_not_found` 才算「没有 Pin」**。
 *    其它 404（会话不存在/非本人/非主线）、403、网络失败、尚未读取都**不是**「无 Pin」，
 *    也就绝不允许用 `expected_version = 0` 去写（那会变成「首次固定」，可能顶掉真实 Pin）。
 * 2. **两个版本号不混用**：`messageVersion` 是被固定消息自己的版本，`expectedVersion`
 *    是 Pin 自己的乐观锁版本；本地绝不自增。
 * 3. **归属按操作代次**：读和写都带「这次操作开始时是哪一代资源」，
 *    A 写在途 → 切到 B → 回到 A 并读到新版本时，那份旧 A 的回执不许覆盖新读取
 *    （只比会话字符串挡不住 A-B-A）。
 * 4. 写回执丢失 / 409 冲突都**不自动重写**：前者先重读权威事实并标「未确认」；
 *    后者保留用户的选择，直到用户显式重读，期间**不再发**同样的过期写。
 */
export interface PinState {
  /** 权威 Pin；`null` 且 `resolved` 为真才表示「确实没有 Pin」。 */
  pin: ConversationPin | null
  /** 是否有**权威结论**（读到 Pin 或明确 not_found）。读取中/失败都不算。 */
  resolved: boolean
  loading: boolean
  error: string
  notice: string
  /** 409：Pin 被别处改过，等用户显式重读。 */
  conflict: boolean
  /** PUT/DELETE 回执丢失或回执不可信：先核对，不显示成功。 */
  unconfirmed: boolean
  /** `pin_drift` 的非阻塞提醒；不改变 Pin 本身。 */
  driftNotice: string
  /** 当前会话是否有在途的读/写（由票据推导，不由旧 finally 改）。 */
  busy: boolean
  /** 认证身份代次：组件用它清掉自己的确认态与草稿。 */
  identity: number
}

export interface PinAction {
  messageId: string
  messageVersion: number
}

export interface PinStore {
  readonly state: PinState
  readonly hasPin: boolean
  /** 无 Pin 且已拿到权威结论：此时才允许用 expected_version=0 去创建。 */
  readonly canCreate: boolean
  loadFor: (conversationId: string | null) => Promise<void>
  reload: () => Promise<void>
  /** 首次固定或替换：无 Pin（权威结论）用 0，有 Pin 用当前 version。 */
  pinMessage: (action: PinAction) => Promise<void>
  /** 替换确认：用当前 Pin 的 version。 */
  replaceWith: (action: PinAction) => Promise<void>
  release: () => Promise<void>
  /** SSE `notice` 的 `pin_drift`：只提示，不改 Pin。 */
  noteDrift: (message: string) => void
  clearDrift: () => void
  /** 409 之后，用户显式重读；这也是重新放行写入的唯一入口。 */
  resolveConflict: () => Promise<void>
  dispose: () => void
}

export function createPinStore(session: SessionStore): PinStore {
  const api = createPinApi(session)
  let scope: RequestScope = session.createScope()
  const pending: PendingRegistry = createPendingRegistry()
  const state = reactive<PinState>({
    pin: null,
    resolved: false,
    loading: false,
    error: '',
    notice: '',
    conflict: false,
    unconfirmed: false,
    driftNotice: '',
    busy: false,
    identity: 0,
  })

  let conversationId: string | null = null
  let disposed = false
  let identity = 0
  /** 读取代次：换会话后旧读取的回执不得落地。 */
  let readToken = 0
  /**
   * 资源代次：换会话、或任何一次被接纳的读/写都会推进。
   * 写操作只把结果落到「开始时那一代」上，A-B-A 的旧回执自然失效。
   */
  let resourceGen = 0

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  const hasPin = computed(() => state.pin !== null)
  const canCreate = computed(() => state.resolved && state.pin === null)

  /**
   * `busy` 与 `loading` 都只由**当前会话**的在途票据推导。
   *
   * 绝不在异步回执的 finally 里命令式地写它们：被作废的那次读取如果只由
   * 「自己的 finally」负责复位，就会把标志永久卡在 true —— 而「无 Pin」分支的界面
   * 又不会显示 loading，于是用户看到按钮可用、点下去却什么都不发。
   */
  function syncBusy(): void {
    const target = conversationId
    const reading = target !== null && pending.isPending(`read:${target}`)
    const writing = target !== null && pending.isPending(`pin:${target}`)
    state.busy = reading || writing
    state.loading = reading
  }

  /** 「结果未确认」：网络/超时/5xx —— 都不知道服务端到底执行了没有。 */
  function isUnconfirmedFailure(error: unknown): boolean {
    return (
      error instanceof ApiError &&
      (error.reason === 'network' || error.reason === 'timeout' || error.status >= 500)
    )
  }

  /** 读结果落地前的瞬时清理（读成功/明确 not_found 时用）。 */
  function clearTransient(): void {
    state.error = ''
    state.notice = ''
    state.conflict = false
    state.unconfirmed = false
  }

  /** 读之前只动在途票据（loading 由 syncBusy 推导），不动 409 冲突标记。 */
  function beginRead(): void {
    syncBusy()
  }

  /**
   * 认证代次变了：旧作用域已由会话作废；这里把私有结论一起收干净，
   * 并为新代次建一个可用作用域。
   */
  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    readToken += 1
    resourceGen += 1
    conversationId = null
    state.pin = null
    state.resolved = false
    state.error = ''
    state.notice = ''
    state.conflict = false
    state.unconfirmed = false
    state.driftNotice = ''
    const previous = scope
    scope = session.createScope()
    previous.dispose()
    syncBusy()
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

  async function load(): Promise<void> {
    const target = conversationId
    if (!isCurrent() || target === null) {
      return
    }
    readToken += 1
    const mine = readToken
    const key = `read:${target}`
    const opId = pending.begin(key)
    beginRead()
    try {
      const pin = await api.getPin(target, scope)
      // 归属：换会话或已有更新的读取时，这次结果整个丢掉。
      if (!isCurrent() || mine !== readToken || target !== conversationId) {
        return
      }
      resourceGen += 1
      state.pin = pin
      state.resolved = true
      clearTransient()
    } catch (error) {
      if (!isCurrent() || mine !== readToken || target !== conversationId) {
        return
      }
      if (isNoPinError(error)) {
        // 唯一可以断定「没有 Pin」的情况。
        resourceGen += 1
        state.pin = null
        state.resolved = true
        clearTransient()
      } else {
        // 读取失败**不是**「无 Pin」：保持 resolved=false，界面按「未知」展示。
        state.resolved = false
        state.error = messageForApiError(error)
      }
    } finally {
      pending.end(key, opId)
      // loading/busy 一律由票据推导：被作废的那次读取也照样把它清掉。
      syncBusy()
    }
  }

  /** 写入前的准入：未知/读取中/冲突/在途都不发不安全的新写。 */
  function writeBlocked(target: string): boolean {
    return (
      !isCurrent() ||
      target !== conversationId ||
      !state.resolved ||
      state.conflict ||
      state.loading ||
      pending.isPending(`pin:${target}`)
    )
  }

  async function pinMessage(action: PinAction): Promise<void> {
    const target = conversationId
    if (target === null || writeBlocked(target)) {
      return
    }
    const expectedVersion = state.pin === null ? 0 : state.pin.version
    const firstTime = state.pin === null
    const gen = resourceGen
    // 冻结这次写入的输入副本：await 期间调用方改写 action 对象也不能改变比较基准。
    const frozenAction = { messageId: action.messageId, messageVersion: action.messageVersion }
    const key = `pin:${target}`
    const opId = pending.begin(key)
    state.notice = ''
    state.unconfirmed = false
    syncBusy()
    try {
      const pin = await api.putPin(
        target,
        {
          messageId: frozenAction.messageId,
          // 被固定消息自己的版本：由调用方从权威消息取，绝不猜 1。
          messageVersion: frozenAction.messageVersion,
          expectedVersion,
        },
        scope,
      )
      if (!isCurrent() || target !== conversationId) {
        return
      }
      if (
        gen !== resourceGen ||
        pin.conversationId !== target ||
        pin.messageId !== frozenAction.messageId ||
        // Pin.version（乐观锁）与 messageVersion（被固定消息自己的版本）分开核对，不混用。
        pin.messageVersion !== frozenAction.messageVersion
      ) {
        // 回执不可信（期间已有别的读/写改了这一代资源，或回执对不上这次写入）：
        // 只按权威重读，绝不直接当成成功。
        await markUnconfirmed(target, '这次固定的回执与当前状态不一致，已重新读取权威事实。')
        return
      }
      state.pin = pin
      state.resolved = true
      state.conflict = false
      state.error = ''
      state.unconfirmed = false
      state.notice = firstTime ? '已固定为上下文。' : '已替换固定上下文。'
    } catch (error) {
      if (gen !== resourceGen || !isCurrent() || target !== conversationId) {
        // 这一代资源已经被新的读取代替：这是**旧写**的失败，不属于当前资源。
        // （A-B-A 之后旧 A 的 409 不能把刚重读过的 A 污染成冲突。）
        return
      }
      const code = error instanceof ApiError ? error.code : ''
      if (code === ApiCode.conversationPinVersionConflict) {
        state.conflict = true
        state.error = messageForApiError(error)
        return
      }
      if (isUnconfirmedFailure(error)) {
        await markUnconfirmed(target, messageForApiError(error))
        return
      }
      state.error = messageForApiError(error)
    } finally {
      pending.end(key, opId)
      syncBusy()
    }
  }

  /**
   * 回执丢失或不可信：**按冻结的会话**读回权威事实，再把「未确认」标上去。
   * 重读会清瞬时状态，所以标记必须落在重读之后；换过会话就不动新会话的状态。
   */
  async function markUnconfirmed(target: string, message: string): Promise<void> {
    if (target !== conversationId) {
      return
    }
    await load()
    if (!isCurrent() || target !== conversationId) {
      return
    }
    state.unconfirmed = true
    if (state.error === '') {
      state.error = message
    }
  }

  async function replaceWith(action: PinAction): Promise<void> {
    await pinMessage(action)
  }

  async function release(): Promise<void> {
    const target = conversationId
    if (target === null || state.pin === null || writeBlocked(target)) {
      return
    }
    const expectedVersion = state.pin.version
    const gen = resourceGen
    const key = `pin:${target}`
    const opId = pending.begin(key)
    state.notice = ''
    state.unconfirmed = false
    syncBusy()
    try {
      await api.deletePin(target, expectedVersion, scope)
      if (!isCurrent() || target !== conversationId) {
        return
      }
      if (gen !== resourceGen) {
        await markUnconfirmed(target, '解除的回执与当前状态不一致，已重新读取权威事实。')
        return
      }
      state.pin = null
      state.resolved = true
      state.conflict = false
      state.error = ''
      state.unconfirmed = false
      state.notice = '已解除固定上下文。'
    } catch (error) {
      if (gen !== resourceGen || !isCurrent() || target !== conversationId) {
        // 这一代资源已经被新的读取代替：这是**旧写**的失败，不属于当前资源。
        // （A-B-A 之后旧 A 的 409 不能把刚重读过的 A 污染成冲突。）
        return
      }
      const code = error instanceof ApiError ? error.code : ''
      if (code === ApiCode.conversationPinVersionConflict) {
        state.conflict = true
        state.error = messageForApiError(error)
        return
      }
      if (isUnconfirmedFailure(error)) {
        // 204 丢了：先读权威 Pin 再决定，不凭页面上的旧消息宣称已解除。
        await markUnconfirmed(target, messageForApiError(error))
        return
      }
      state.error = messageForApiError(error)
    } finally {
      pending.end(key, opId)
      syncBusy()
    }
  }

  async function loadFor(next: string | null): Promise<void> {
    if (next === conversationId) {
      return
    }
    conversationId = next
    readToken += 1
    // 换会话 = 换一代资源：旧会话的在途回执（含 A-B-A 的旧写）从此不许落地。
    resourceGen += 1
    // 先清干净，绝不拿上一个会话的 Pin 显示成当前会话的。
    state.pin = null
    state.resolved = false
    clearTransient()
    state.driftNotice = ''
    syncBusy()
    if (next === null) {
      return
    }
    await load()
  }

  async function reload(): Promise<void> {
    await load()
  }

  /** 409 之后的显式重读：这是重新放行写入的唯一入口。 */
  async function resolveConflict(): Promise<void> {
    if (!isCurrent()) {
      return
    }
    await load()
  }

  function noteDrift(message: string): void {
    if (!isCurrent()) {
      return
    }
    // 只提示：不改 pin、不自动解除、不重发问题。
    state.driftNotice = message
  }

  function clearDrift(): void {
    state.driftNotice = ''
  }

  function dispose(): void {
    disposed = true
    stopGeneration()
    scope.dispose()
  }

  return {
    state,
    get hasPin(): boolean {
      return hasPin.value
    },
    get canCreate(): boolean {
      return canCreate.value
    },
    loadFor,
    reload,
    pinMessage,
    replaceWith,
    release,
    noteDrift,
    clearDrift,
    resolveConflict,
    dispose,
  }
}
