/**
 * 未确认 / 在途意图的**页面寿命之外**登记。
 *
 * 目标很小：普通应用内 A→B→A 导航不能让「已经发出、但结果未知」的操作消失，
 * 也不能因此重新解锁同名动作生成新编号；在途请求在**发出前**就要登记完整的
 * 发送事实。它**不是**通用事务平台：
 *
 * - 当前标签页 sessionStorage 保留冻结事实（含复习答案），不保存任何令牌／密码；
 *   不写 localStorage，退出／换身份清除，关闭标签页由浏览器清除；
 * - 同一认证作用域（同一个 SessionStore 实例 + 同一认证代次）内共享，并给该作用域
 *   一个稳定的 `authEpoch`；页面实例的局部计数不参与这份所有权；
 * - 认证代次变化或换了一个 SessionStore 实例立即整体清空，旧回调也不能重建；
 * - 整页刷新后只按 /me 确认的同一账号恢复，inflight 改为 unresolved，绝不自动重发。
 *
 * 每条登记带 `phase`：
 * - `inflight`：请求已发出、回执未到；
 * - `unresolved`：结果未知（网络/超时/5xx/坏回执），必须保留恢复入口。
 * 两者都会阻止新页面重新生成编号或改发不同事实。
 */
import { onPrivateIdentityReset, REVIEW_RECOVERY_KEY } from '@/auth/privateRecovery'
import { ref } from 'vue'

let activeOwner: object | null = null
let recordedGeneration: number | null = null
let accountId: string | null = null
let epoch = 0
/** 操作号在进程内单调递增，不随认证变化重置，避免旧回调与新操作撞号。 */
let opSeq = 0

export type IntentPhase = 'inflight' | 'unresolved'

export interface StoredIntent<T> {
  /** 跨页面稳定的认证作用域标识（不是页面局部 identity）。 */
  authEpoch: number
  /** 这笔操作的唯一号；登记/结算都要核对。 */
  opId: number
  phase: IntentPhase
  value: T
}

const entries = new Map<string, StoredIntent<unknown>>()
const MAX_RECOVERY_CHARS = 128 * 1024
const MAX_RECOVERY_RECORDS = 32
const recoveryError = ref('')

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}
function exact(value: Record<string, unknown>, keys: string[]): boolean {
  return Object.keys(value).sort().join('|') === keys.sort().join('|')
}
function id(value: unknown): value is string {
  return typeof value === 'string' && /^[A-Za-z0-9_-]{1,160}$/.test(value)
}
function integer(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}
function nullableDate(value: unknown): boolean {
  return (
    value === null ||
    (typeof value === 'string' && value.length <= 40 && Number.isFinite(Date.parse(value)))
  )
}

/** Strict, bounded frozen fact shapes, never arbitrary hydrated application state. */
function validValue(key: string, value: unknown): value is Record<string, unknown> {
  if (!record(value) || !integer(value.identity)) return false
  const parts = key.split(':')
  if (!['plan', 'session'].includes(parts[0] ?? '') || !id(parts[1])) return false
  if (parts[2] === 'failed' && parts.length === 3 && parts[0] === 'session') {
    return (
      exact(value, ['sessionId', 'identity', 'requestId', 'runId', 'mode', 'retryable']) &&
      value.sessionId === parts[1] &&
      id(value.requestId) &&
      (value.runId === null || id(value.runId)) &&
      ['review_generate', 'review_evaluate'].includes(String(value.mode)) &&
      typeof value.retryable === 'boolean'
    )
  }
  if (parts.length !== 2 || !integer(value.baseVersion) || !integer(value.at)) return false
  const common = ['kind', 'identity', 'baseVersion', 'at']
  if (parts[0] === 'plan') {
    if (value.kind === 'start')
      return (
        exact(value, [...common, 'requestId', 'allowEarly']) &&
        id(value.requestId) &&
        typeof value.allowEarly === 'boolean'
      )
    return (
      ['pause', 'resume', 'snooze', 'delete'].includes(String(value.kind)) &&
      exact(value, [...common, 'baseStatus', 'baseSnoozedUntil']) &&
      ['active', 'paused'].includes(String(value.baseStatus)) &&
      nullableDate(value.baseSnoozedUntil)
    )
  }
  if (value.sessionId !== parts[1]) return false
  if (value.kind === 'answer')
    return (
      exact(value, [...common, 'sessionId', 'itemId', 'requestId', 'answer']) &&
      id(value.itemId) &&
      id(value.requestId) &&
      typeof value.answer === 'string' &&
      value.answer.length <= 10000
    )
  if (value.kind === 'retry')
    return (
      exact(value, [...common, 'sessionId', 'parentRequestId', 'parentMode', 'requestId']) &&
      id(value.parentRequestId) &&
      id(value.requestId) &&
      ['review_generate', 'review_evaluate'].includes(String(value.parentMode))
    )
  if (value.kind === 'cancel') return exact(value, [...common, 'sessionId'])
  return (
    value.kind === 'self-assessment' &&
    exact(value, [...common, 'sessionId', 'decision']) &&
    ['mastered', 'needs_review'].includes(String(value.decision))
  )
}

function persist(): boolean {
  if (accountId === null) return true // Unauthenticated test/SSR owners stay memory-only.
  try {
    const rows = [...entries].map(([key, entry]) => ({ key, value: entry.value }))
    const raw = JSON.stringify({ version: 1, accountId, rows })
    if (rows.length > MAX_RECOVERY_RECORDS || raw.length > MAX_RECOVERY_CHARS) {
      recoveryError.value = '恢复记录达到容量上限；请先核对已有操作，不会发出新请求。'
      return false
    }
    window.sessionStorage.setItem(REVIEW_RECOVERY_KEY, raw)
    recoveryError.value = ''
    return true
  } catch {
    recoveryError.value = '无法保存操作恢复记录；请核对服务端状态，勿重复提交。'
    return false
  }
}

function restore(): void {
  if (accountId === null) return
  try {
    const raw = window.sessionStorage.getItem(REVIEW_RECOVERY_KEY)
    if (raw === null) return
    if (raw.length > MAX_RECOVERY_CHARS) throw new Error('bounded')
    const data: unknown = JSON.parse(raw)
    if (
      !record(data) ||
      !exact(data, ['version', 'accountId', 'rows']) ||
      data.version !== 1 ||
      !id(data.accountId)
    )
      throw new Error('shape')
    if (data.accountId !== accountId) {
      window.sessionStorage.removeItem(REVIEW_RECOVERY_KEY)
      return
    }
    if (!Array.isArray(data.rows) || data.rows.length > MAX_RECOVERY_RECORDS)
      throw new Error('rows')
    const restored = new Map<string, StoredIntent<unknown>>()
    for (const row of data.rows) {
      if (
        !record(row) ||
        !exact(row, ['key', 'value']) ||
        typeof row.key !== 'string' ||
        restored.has(row.key) ||
        !validValue(row.key, row.value)
      )
        throw new Error('entry')
      restored.set(row.key, {
        authEpoch: epoch,
        opId: nextReviewOpId(),
        phase: 'unresolved',
        value: { ...row.value, identity: epoch },
      })
    }
    for (const [key, entry] of restored) entries.set(key, entry)
  } catch {
    recoveryError.value = '恢复记录损坏或不可读取；已停止新操作，请核对服务端状态后显式清理。'
  }
}

export function reviewRecoveryError(): string {
  return recoveryError.value
}

/** Explicit recovery-only abandonment; it does not cancel a server operation. */
export function discardBrokenReviewRecovery(): void {
  if (!recoveryError.value) return
  window.sessionStorage.removeItem(REVIEW_RECOVERY_KEY)
  recoveryError.value = ''
}

onPrivateIdentityReset(() => {
  epoch += 1
  activeOwner = null
  recordedGeneration = null
  accountId = null
  entries.clear()
  recoveryError.value = ''
})

/**
 * 返回当前认证作用域的意图世代，并在作用域变化时清空全部登记。
 * 每创建一个 review store 都应先调用它。
 */
export function reviewIntentsEpoch(owner: object, generation: number, userId?: string): number {
  if (activeOwner !== owner || recordedGeneration !== generation) {
    const firstOwner = activeOwner === null
    activeOwner = owner
    recordedGeneration = generation
    epoch += 1
    entries.clear()
    recoveryError.value = ''
    accountId = id(userId) ? userId : null
    if (firstOwner) restore()
    else {
      try {
        window.sessionStorage.removeItem(REVIEW_RECOVERY_KEY)
      } catch {
        /* no identity leak */
      }
    }
  }
  return epoch
}

export function nextReviewOpId(): number {
  opSeq += 1
  return opSeq
}

/** 只在登记时使用：认证变化后旧回调不得重建登记。 */
export function saveReviewIntent<T>(
  key: string,
  authEpoch: number,
  opId: number,
  phase: IntentPhase,
  value: T,
): boolean {
  if (authEpoch !== epoch) {
    return false
  }
  if (recoveryError.value) return false
  if (accountId !== null && !validValue(key, value)) return false
  const current = entries.get(key)
  if (current !== undefined && (current.authEpoch !== authEpoch || current.opId !== opId)) {
    // 另一笔更新（同挂载或新操作）已经拥有这个键：不能覆盖它。
    return false
  }
  entries.set(key, { authEpoch, opId, phase, value })
  if (!persist()) {
    if (current === undefined) entries.delete(key)
    else entries.set(key, current)
    return false
  }
  return true
}

export function loadReviewIntent<T>(key: string): StoredIntent<T> | null {
  const entry = entries.get(key)
  if (entry === undefined || entry.authEpoch !== epoch) {
    return null
  }
  return entry as StoredIntent<T>
}

/** 只有同一认证作用域、同一操作号才能结算自己的登记。 */
export function clearReviewIntent(key: string, authEpoch: number, opId: number): boolean {
  if (authEpoch !== epoch) {
    return false
  }
  const current = entries.get(key)
  if (current === undefined) {
    return false
  }
  if (current.authEpoch !== authEpoch || current.opId !== opId) {
    return false
  }
  entries.delete(key)
  persist()
  return true
}
