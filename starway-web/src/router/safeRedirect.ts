import type { Router } from 'vue-router'

import type { UserRole } from '@/api/contracts'
import { homePathForRole } from '@/auth/roles'

const MAX_REDIRECT_LENGTH = 512

/**
 * 纯语法层面的站内路径判定。
 *
 * 只接受「单个 / 开头且不含反斜杠」的路径：
 * 绝对 URL（`https://evil`）、协议相对 URL（`//evil`）、
 * 反斜杠绕过（`/\evil`、`/..\..`）与控制字符一律拒绝。
 */
export function isSafeInternalPath(raw: unknown): raw is string {
  if (typeof raw !== 'string') {
    return false
  }
  if (raw === '' || raw.length > MAX_REDIRECT_LENGTH) {
    return false
  }
  if (!raw.startsWith('/')) {
    return false
  }
  if (raw.startsWith('//')) {
    return false
  }
  if (raw.includes('\\')) {
    return false
  }
  if (/[\u0000-\u001f\u007f]/.test(raw)) {
    return false
  }
  return true
}

export interface ResolvedInternalRoute {
  matched: boolean
  name: string | undefined
  fullPath: string
  roles: readonly UserRole[] | undefined
}

/**
 * 解析登录后的回跳目标。
 *
 * 三重把关：语法上是站内路径 → 真的匹配到已知路由（不是 404 兜底）→ 目标角色边界允许当前角色。
 * 任何一关不过就返回 null，调用方回落到角色首页。前端回跳不能成为绕过角色边界的通道。
 */
export function pickPostLoginRedirect(
  raw: unknown,
  role: UserRole,
  resolveRoute: (path: string) => ResolvedInternalRoute,
): string | null {
  if (!isSafeInternalPath(raw)) {
    return null
  }
  const resolved = resolveRoute(raw)
  if (!resolved.matched) {
    return null
  }
  if (resolved.name === undefined || resolved.name === 'not-found') {
    return null
  }
  if (resolved.roles !== undefined && !resolved.roles.includes(role)) {
    return null
  }
  return resolved.fullPath
}

/** 存进 query 的回跳值：不安全就干脆不写，免得把攻击串带到 URL 上。 */
export function sanitizeRedirectQuery(raw: unknown): string | undefined {
  return isSafeInternalPath(raw) ? raw : undefined
}

/**
 * 登录成功后的落点：回跳目标通过全部校验就用它，否则回角色首页。
 * 传入真实 router 实例，避免这里再依赖单例。
 */
export function resolvePostLoginPath(router: Router, role: UserRole, raw: unknown): string {
  const target = pickPostLoginRedirect(raw, role, (path) => {
    const location = router.resolve(path)
    return {
      matched: location.matched.length > 0,
      name: typeof location.name === 'string' ? location.name : undefined,
      fullPath: location.fullPath,
      roles: location.meta.roles,
    }
  })
  return target ?? homePathForRole(role)
}
