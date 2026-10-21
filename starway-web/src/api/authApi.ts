import { CSRF_HEADER_NAME, readCsrfToken } from '@/auth/csrf'

import { parseAccessToken, parseUserProfile } from './contracts'
import type { AccessTokenPayload, UserProfile } from './contracts'
import { ApiCode, ApiError } from './errors'
import { httpRequest } from './http'

export const AUTH_ENDPOINTS = {
  register: '/api/v1/auth/register',
  login: '/api/v1/auth/login',
  refresh: '/api/v1/auth/refresh',
  logout: '/api/v1/auth/logout',
  logoutAll: '/api/v1/auth/logout-all',
  changePassword: '/api/v1/me/password',
  me: '/api/v1/me',
} as const

export interface CredentialsInput {
  /** 已去首尾空白。 */
  username: string
  /** 原样提交：不 trim、不做 Unicode 规范化。 */
  password: string
}

export type RegistrationRole = 'student' | 'teacher'

function malformedResponseError(): ApiError {
  return new ApiError({
    reason: 'http',
    status: 200,
    code: ApiCode.malformedResponse,
    message: 'malformed success payload',
  })
}

function missingCsrfError(): ApiError {
  return new ApiError({
    reason: 'local',
    code: ApiCode.csrfCookieMissing,
    message: 'csrf cookie missing',
  })
}

function requireAccessToken(json: unknown): AccessTokenPayload {
  const payload = parseAccessToken(json)
  if (payload === null) {
    throw malformedResponseError()
  }
  return payload
}

/**
 * 公开注册仅允许 student/teacher；省略 role 兼容旧客户端的学生注册。
 * 最终角色由后端核验并返回，管理员不开放注册；注册成功不等于登录。
 */
export async function registerUser(
  input: CredentialsInput & { role?: RegistrationRole },
): Promise<UserProfile> {
  const result = await httpRequest(AUTH_ENDPOINTS.register, {
    method: 'POST',
    body: {
      username: input.username,
      password: input.password,
      ...(input.role === undefined ? {} : { role: input.role }),
    },
  })
  const profile = parseUserProfile(result.json)
  if (profile === null || profile.role !== (input.role ?? 'student')) {
    throw malformedResponseError()
  }
  return profile
}

/** POST /api/v1/auth/login —— 成功只返回访问令牌；刷新令牌由响应 Set-Cookie 写入。 */
export async function loginUser(input: CredentialsInput): Promise<AccessTokenPayload> {
  const result = await httpRequest(AUTH_ENDPOINTS.login, {
    method: 'POST',
    body: { username: input.username, password: input.password },
  })
  return requireAccessToken(result.json)
}

/**
 * POST /api/v1/auth/refresh —— 浏览器 Cookie + X-Starway-CSRF。
 * 不依赖访问令牌，因此这个请求本身不经任何自动刷新拦截。
 */
export async function refreshSessionToken(): Promise<AccessTokenPayload> {
  const csrf = readCsrfToken()
  if (csrf === null) {
    throw missingCsrfError()
  }
  const result = await httpRequest(AUTH_ENDPOINTS.refresh, {
    method: 'POST',
    headers: { [CSRF_HEADER_NAME]: csrf },
  })
  return requireAccessToken(result.json)
}

/**
 * POST /api/v1/auth/logout —— Bearer + Cookie + X-Starway-CSRF。
 * 成功是 204 且**没有正文**：这里绝不调用 response.json()。
 */
export async function logoutSession(accessToken: string): Promise<void> {
  const csrf = readCsrfToken()
  if (csrf === null) {
    throw missingCsrfError()
  }
  const result = await httpRequest(AUTH_ENDPOINTS.logout, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${accessToken}`,
      [CSRF_HEADER_NAME]: csrf,
    },
  })
  // 成功只认 204。这里不读正文：204 本来就没有正文，调 response.json() 会炸。
  if (result.status !== 204) {
    throw new ApiError({
      reason: 'http',
      status: result.status,
      code: ApiCode.malformedResponse,
      message: 'logout did not return 204',
    })
  }
}

/** POST /api/v1/auth/logout-all —— Bearer + Cookie + X-Starway-CSRF。 */
export async function logoutAllSessions(accessToken: string): Promise<void> {
  await requireEmpty204(AUTH_ENDPOINTS.logoutAll, accessToken)
}

/** POST /api/v1/me/password —— confirmation is deliberately local-only. */
export async function changeAccountPassword(
  accessToken: string,
  input: { currentPassword: string; newPassword: string },
): Promise<void> {
  await requireEmpty204(AUTH_ENDPOINTS.changePassword, accessToken, {
    current_password: input.currentPassword,
    new_password: input.newPassword,
  })
}

async function requireEmpty204(
  path: string,
  accessToken: string,
  body?: Record<string, string>,
): Promise<void> {
  const csrf = readCsrfToken()
  if (csrf === null) {
    throw missingCsrfError()
  }
  const result = await httpRequest(path, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${accessToken}`,
      [CSRF_HEADER_NAME]: csrf,
    },
    body,
  })
  if (result.status !== 204 || result.hasBody) {
    throw new ApiError({
      reason: 'http',
      status: result.status,
      code: ApiCode.malformedResponse,
      message: 'security operation did not return an empty 204',
    })
  }
}

/** GET /api/v1/me —— 真实身份的唯一来源。 */
export async function fetchCurrentUser(
  accessToken: string,
  signal?: AbortSignal,
): Promise<UserProfile> {
  const result = await httpRequest(AUTH_ENDPOINTS.me, {
    method: 'GET',
    headers: { Authorization: `Bearer ${accessToken}` },
    signal,
  })
  const profile = parseUserProfile(result.json)
  if (profile === null) {
    throw malformedResponseError()
  }
  return profile
}
