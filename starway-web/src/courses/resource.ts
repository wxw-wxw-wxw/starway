import { reactive } from 'vue'

import type { RequestScope, SessionStore } from '@/auth/sessionStore'

/**
 * 页面级只读资源。
 *
 * 本批刻意**不做**一个和 B 一样大的通用状态机：每个页面自己持有自己的
 * 作用域与资源，离开页面即作废。这里只把「等一下再回来」的那部分抽出来：
 *
 * - 每次加载都用**同一个作用域**（页面自己的）发起；作用域一旦不再当前
 *   （离页、换账号、代次变化），迟到的成功与失败**都不落地**；
 * - 同时只认最后一次加载的结果（`token` 递增），先发后到的旧响应不能覆盖新状态；
 * - `loading` 只在仍属当前作用域时复位，避免旧请求把新页面的转圈关掉。
 */
export interface ResourceState<T> {
  data: T | null
  loading: boolean
  error: string
  loaded: boolean
}

export interface Resource<T> {
  readonly state: ResourceState<T>
  readonly scope: RequestScope
  load: () => Promise<void>
  /**
   * 换资源：把这一份数据整个作废（清数据与错误、让在途加载的旧回执失效）。
   * 参数化路由切换时必须先做这一步，否则新 URL 下会短暂显示旧资源的内容。
   */
  reset: () => void
  /** 本地替换权威数据（例如创建/更新成功后直接采纳响应，不额外发一次 GET）。 */
  setData: (value: T | null) => void
  /** 只清错误，不动数据。 */
  clearError: () => void
  dispose: () => void
}

export function createResource<T>(
  session: SessionStore,
  loader: (scope: RequestScope) => Promise<T>,
  describe: (error: unknown) => string,
): Resource<T> {
  const scope = session.createScope()
  // `reactive` 会把泛型数据解成 UnwrapRef<T>，对「存服务端 DTO」的容器没有意义：
  // 这里保留 T 本身，读写都按 ResourceState<T> 走。
  const state = reactive({
    data: null,
    loading: false,
    error: '',
    loaded: false,
  }) as unknown as ResourceState<T>
  let token = 0
  let disposed = false

  async function load(): Promise<void> {
    if (disposed || !scope.isCurrent()) {
      return
    }
    token += 1
    const mine = token
    state.loading = true
    state.error = ''
    try {
      const data = (await loader(scope)) as T
      // 归属先于数据：作用域作废或已有更新的加载时，这次结果整个丢掉。
      if (disposed || !scope.isCurrent() || mine !== token) {
        return
      }
      state.data = data
      state.loaded = true
    } catch (error) {
      if (disposed || !scope.isCurrent() || mine !== token) {
        return
      }
      state.error = describe(error)
      state.loaded = true
    } finally {
      // 转圈属于**这个页面**的本地状态：只要页面还在、这次又仍是最新一次加载，
      // 就把转圈关掉（哪怕结果因为归属已变而被丢掉）。
      // 不这么做的话，换账号之后页面上会永远转下去 —— 那是假的「还在加载」。
      if (!disposed && mine === token) {
        state.loading = false
      }
    }
  }

  function reset(): void {
    // 递增 token：在途的旧加载回来时会被当成过期结果丢掉。
    token += 1
    state.data = null
    state.loading = false
    state.error = ''
    state.loaded = false
  }

  function setData(value: T | null): void {
    if (disposed || !scope.isCurrent()) {
      return
    }
    token += 1
    state.data = value
    state.loaded = true
    state.error = ''
    state.loading = false
  }

  function clearError(): void {
    state.error = ''
  }

  function dispose(): void {
    disposed = true
    scope.dispose()
  }

  return { state, scope, load, reset, setData, clearError, dispose }
}

/**
 * 写操作的页面归属守卫：在**首个 await 之前**拿到的作用域，
 * 回来时按它判断这次结果还算不算数。
 */
export function createWriteGuard(session: SessionStore): {
  scope: RequestScope
  dispose: () => void
  isCurrent: () => boolean
} {
  const scope = session.createScope()
  let disposed = false
  return {
    scope,
    dispose: () => {
      disposed = true
      scope.dispose()
    },
    isCurrent: () => !disposed && scope.isCurrent(),
  }
}
