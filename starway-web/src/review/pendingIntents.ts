/**
 * 未确认 / 在途意图的**页面寿命之外**登记。
 *
 * 目标很小：普通应用内 A→B→A 导航不能让「已经发出、但结果未知」的操作消失，
 * 也不能因此重新解锁同名动作生成新编号；在途请求在**发出前**就要登记完整的
 * 发送事实。它**不是**通用事务平台：
 *
 * - 只在内存里，键是计划/场次；不写 localStorage（答案等私有正文绝不落盘）；
 * - 同一认证作用域（同一个 SessionStore 实例 + 同一认证代次）内共享，并给该作用域
 *   一个稳定的 `authEpoch`；页面实例的局部计数不参与这份所有权；
 * - 认证代次变化或换了一个 SessionStore 实例立即整体清空，旧回调也不能重建；
 * - 整页刷新仍然会丢失（公开接口没有失败父运行编号，这是已披露的限制）。
 *
 * 每条登记带 `phase`：
 * - `inflight`：请求已发出、回执未到；
 * - `unresolved`：结果未知（网络/超时/5xx/坏回执），必须保留恢复入口。
 * 两者都会阻止新页面重新生成编号或改发不同事实。
 */
let activeOwner: object | null = null
let recordedGeneration: number | null = null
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

/**
 * 返回当前认证作用域的意图世代，并在作用域变化时清空全部登记。
 * 每创建一个 review store 都应先调用它。
 */
export function reviewIntentsEpoch(owner: object, generation: number): number {
  if (activeOwner !== owner || recordedGeneration !== generation) {
    activeOwner = owner
    recordedGeneration = generation
    epoch += 1
    entries.clear()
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
  const current = entries.get(key)
  if (current !== undefined && (current.authEpoch !== authEpoch || current.opId !== opId)) {
    // 另一笔更新（同挂载或新操作）已经拥有这个键：不能覆盖它。
    return false
  }
  entries.set(key, { authEpoch, opId, phase, value })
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
  return true
}
