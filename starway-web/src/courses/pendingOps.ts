import { reactive } from 'vue'

/**
 * 在途操作登记。
 *
 * 为什么不能只用「资源键」当 pending：返回同一个资源时（A→B→A）按键比较会把
 * **两次不同的操作**混成一次 —— 旧 A 的 finally 会把新 A 的标记清掉，
 * 于是新 A 还在途、按钮却已经重新可点。
 *
 * 所以这里按**操作票据身份**记账：`begin(key)` 拿一个自增编号，
 * `end(key, id)` 只移除自己那一张；同一个键下可以同时有多张票。
 */
export interface PendingRegistry {
  /** 这个键上有没有在途操作（响应式：可在 computed 里用）。 */
  readonly isPending: (key: string) => boolean
  /** 登记一次操作，返回它的票据编号。 */
  readonly begin: (key: string) => number
  /** 只移除自己那一张票；不是自己的票不动。 */
  readonly end: (key: string, id: number) => void
}

export function createPendingRegistry(): PendingRegistry {
  const tickets = reactive(new Map<string, Set<number>>())
  let nextId = 1

  return {
    isPending: (key: string): boolean => (tickets.get(key)?.size ?? 0) > 0,
    begin: (key: string): number => {
      const id = nextId
      nextId += 1
      const existing = tickets.get(key)
      if (existing === undefined) {
        tickets.set(key, new Set([id]))
      } else {
        existing.add(id)
      }
      return id
    },
    end: (key: string, id: number): void => {
      const existing = tickets.get(key)
      if (existing === undefined) {
        return
      }
      existing.delete(id)
      if (existing.size === 0) {
        tickets.delete(key)
      }
    },
  }
}
