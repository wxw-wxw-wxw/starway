/**
 * 后端 DTO 的运行时校验。
 *
 * 这些响应**没有** data 包装：成功时直接就是 DTO 本身。
 * 不写 `as UserProfile` 这种断言——非法 200、HTML、坏 JSON 必须校验失败，
 * 不能悄悄变成「已登录」。
 */

/** 与 internal/model/user.go 的 UserRoleStudent/Teacher/Admin 一一对应。 */
export const USER_ROLES = ['student', 'teacher', 'admin'] as const

export type UserRole = (typeof USER_ROLES)[number]

/** 与 internal/model/user.go 的 UserStatusActive/Disabled 对应。 */
export const USER_STATUSES = ['active', 'disabled'] as const

export type UserStatus = (typeof USER_STATUSES)[number]

/** GET /api/v1/me 与注册成功响应的字段（后端 json tag 为 snake_case）。 */
export interface UserProfile {
  id: string
  username: string
  role: UserRole
  status: UserStatus
  createdAt: string
}

export interface AccessTokenPayload {
  accessToken: string
  tokenType: string
}

function asRecord(input: unknown): Record<string, unknown> | null {
  if (typeof input !== 'object' || input === null || Array.isArray(input)) {
    return null
  }
  return input as Record<string, unknown>
}

function nonEmptyString(value: unknown): string | null {
  return typeof value === 'string' && value !== '' ? value : null
}

export function isUserRole(value: unknown): value is UserRole {
  return typeof value === 'string' && (USER_ROLES as readonly string[]).includes(value)
}

export function isUserStatus(value: unknown): value is UserStatus {
  return typeof value === 'string' && (USER_STATUSES as readonly string[]).includes(value)
}

/**
 * 校验 `{id, username, role, status, created_at}`。
 * 角色必须是已知枚举；未知/非法角色一律判为无效，不静默赋默认值。
 */
export function parseUserProfile(input: unknown): UserProfile | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const id = nonEmptyString(record.id)
  const username = nonEmptyString(record.username)
  const createdAt = nonEmptyString(record.created_at)
  if (id === null || username === null || createdAt === null) {
    return null
  }
  if (!isUserRole(record.role) || !isUserStatus(record.status)) {
    return null
  }
  return { id, username, role: record.role, status: record.status, createdAt }
}

/** 校验 `{access_token, token_type:"Bearer"}`。 */
export function parseAccessToken(input: unknown): AccessTokenPayload | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const accessToken = nonEmptyString(record.access_token)
  const tokenType = nonEmptyString(record.token_type)
  if (accessToken === null || tokenType === null) {
    return null
  }
  if (tokenType.toLowerCase() !== 'bearer') {
    return null
  }
  return { accessToken, tokenType }
}
