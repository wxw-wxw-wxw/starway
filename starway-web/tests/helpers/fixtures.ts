import { jsonResponse } from './fetchStub'
import type { StubHandler, StubResponse } from './fetchStub'

/** 合成用户名/口令：绝不使用真实账号或真实秘密当金丝雀。 */
export const STUDENT_PROFILE = {
  id: '11111111-1111-4111-8111-111111111111',
  username: 'stu_alice',
  role: 'student',
  status: 'active',
  created_at: '2026-10-16T02:03:04Z',
}

export const TEACHER_PROFILE = {
  id: '22222222-2222-4222-8222-222222222222',
  username: 'tea_bob',
  role: 'teacher',
  status: 'active',
  created_at: '2026-09-01T08:00:00Z',
}

export const ADMIN_PROFILE = {
  id: '33333333-3333-4333-8333-333333333333',
  username: 'adm_root',
  role: 'admin',
  status: 'active',
  created_at: '2026-08-01T08:00:00Z',
}

export const CSRF_VALUE = 'csrf-synthetic-value'

/**
 * 写入 CSRF Cookie。
 *
 * 必须显式带 `path=/`：后端的 CSRF Cookie 就是 `Path=/`，
 * 而 jsdom 在不指定 path 时会按当前文档目录推断（例如 /app/admin → /app），
 * 那会让 Cookie 在别的路由下读不到，制造出与浏览器行为不符的假象。
 */
export function setCsrfCookie(value: string = CSRF_VALUE): void {
  document.cookie = `starway_csrf=${value}; path=/`
}

export function tokenResponse(accessToken = 'access-token-1'): StubResponse {
  // 后端真实形状：扁平 DTO，没有 data 包装。
  return jsonResponse({ access_token: accessToken, token_type: 'Bearer' }, 200)
}

export function profileResponse(profile: Record<string, unknown> = STUDENT_PROFILE): StubResponse {
  return jsonResponse(profile, 200)
}

/**
 * 按路径分派的 fetch 替身。没有匹配的处理器会抛错，
 * 免得测试在「请求根本没发出去」的情况下悄悄通过。
 */
export function dispatch(routes: Record<string, StubHandler | StubResponse>): StubHandler {
  return (call) => {
    // Match the most specific path first (for example /me/password before /me).
    for (const [fragment, handler] of Object.entries(routes).sort(
      ([a], [b]) => b.length - a.length,
    )) {
      if (call.url.includes(fragment)) {
        return typeof handler === 'function' ? handler(call) : handler
      }
    }
    throw new Error(`fetch 替身没有匹配的处理器：${call.method} ${call.url}`)
  }
}

export const PATHS = {
  register: '/api/v1/auth/register',
  login: '/api/v1/auth/login',
  refresh: '/api/v1/auth/refresh',
  logout: '/api/v1/auth/logout',
  logoutAll: '/api/v1/auth/logout-all',
  changePassword: '/api/v1/me/password',
  me: '/api/v1/me',
} as const
