import type { UserRole } from '@/api/contracts'

export {}

declare module 'vue-router' {
  interface RouteMeta {
    /** 无需登录即可访问。 */
    public?: boolean
    /** 允许访问的角色。不写表示「已登录即可」，但写了就必须命中。 */
    roles?: readonly UserRole[]
  }
}
