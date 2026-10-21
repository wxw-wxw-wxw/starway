import type { RequestScope, SessionStore } from '@/auth/sessionStore'

/**
 * 页面身份守卫：把「这次写操作属于**哪个资源/哪一次选择**」固定下来。
 *
 * 为什么光有 `scope.isCurrent()` 不够：页面内切换课时、切换学生、切换提交次数**不会离页**，
 * 作用域一直是当前的 —— 于是「课时 A 的保存」或「学生 A 的评分」的迟到回执
 * 会被当成当前资源的结果写回去，把用户已经切过去的 B 的表单覆盖掉。
 *
 * 这里用「资源键 + 代次」补上这一层：
 * - 页面（或选择）变化时 `setKey()`，代次自增；
 * - 每个写操作在**首个 await 之前** `begin()` 拿到票；
 * - 回执回来（成功、错误、续段、finally）一律用 `isCurrent(ticket)` 复核；
 * - 票过期就**整个丢弃**：不写数据、不写错误、不动表单，也不再把 loading 关掉。
 */
export interface ResourceTicket {
  readonly epoch: number
  readonly scope: RequestScope
}

export interface ResourceGuard {
  /** 当前资源身份（用于调试与断言，不参与判断）。 */
  readonly key: string
  readonly epoch: number
  /** 当前资源/选择是否仍是页面正在展示的那个。 */
  isCurrent: () => boolean
  /** 资源或选择变化：作废所有旧票，并换掉资源键。 */
  setKey: (key: string) => void
  /** 开始一次写操作；返回 null 表示当前页面归属已经不成立，调用方应直接放弃。 */
  begin: () => ResourceTicket | null
  /** 回执是否仍属于发起它的那次资源/选择。 */
  settled: (ticket: ResourceTicket) => boolean
  dispose: () => void
}

export function createResourceGuard(session: SessionStore): ResourceGuard {
  const scope: RequestScope = session.createScope()
  let disposed = false
  let key = ''
  let epoch = 0

  function isCurrent(): boolean {
    return !disposed && scope.isCurrent()
  }

  return {
    get key() {
      return key
    },
    get epoch() {
      return epoch
    },
    isCurrent,
    setKey: (next: string) => {
      if (next === key) {
        return
      }
      key = next
      // 换资源就是换一代：旧票从此不再算数。
      epoch += 1
    },
    begin: (): ResourceTicket | null => {
      if (!isCurrent()) {
        return null
      }
      return { epoch, scope }
    },
    settled: (ticket: ResourceTicket): boolean => isCurrent() && ticket.epoch === epoch,
    dispose: () => {
      disposed = true
      scope.dispose()
    },
  }
}
