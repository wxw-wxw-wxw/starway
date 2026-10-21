/**
 * 表单规则，与后端 handler 的校验保持一致：
 *
 * - 用户名：去首尾空白后，3～32 个 Unicode 码点（后端 strings.TrimSpace + RuneCountInString）。
 * - 注册密码：15～128 码点。
 * - 登录密码：1～128 码点 —— 不要把注册的 15 位下限强加给登录。
 * - 密码原样提交：不 trim、不做 Unicode 规范化。
 *
 * 码点数用 Array.from(...).length 计算，不用 UTF-16 的字符串 .length 冒充。
 * 这些只是前端先手提示；最终判定权在后端。
 */

export const USERNAME_MIN_LENGTH = 3
export const USERNAME_MAX_LENGTH = 32
export const REGISTER_PASSWORD_MIN_LENGTH = 15
export const REGISTER_PASSWORD_MAX_LENGTH = 128
export const LOGIN_PASSWORD_MIN_LENGTH = 1
export const LOGIN_PASSWORD_MAX_LENGTH = 128
export const CHANGE_PASSWORD_MIN_LENGTH = 15
export const CHANGE_PASSWORD_MAX_LENGTH = 128

/** Unicode 码点数量（不是 UTF-16 码元数量）。 */
export function countCodePoints(value: string): number {
  return Array.from(value).length
}

/** 用户名提交前去掉首尾空白；密码绝不走这个函数。 */
export function normalizeUsername(raw: string): string {
  return raw.trim()
}

export function validateUsername(raw: string): string | null {
  const length = countCodePoints(normalizeUsername(raw))
  if (length < USERNAME_MIN_LENGTH || length > USERNAME_MAX_LENGTH) {
    return `用户名长度必须为 ${USERNAME_MIN_LENGTH} 到 ${USERNAME_MAX_LENGTH} 个字符。`
  }
  return null
}

export function validateRegisterPassword(raw: string): string | null {
  const length = countCodePoints(raw)
  if (length < REGISTER_PASSWORD_MIN_LENGTH || length > REGISTER_PASSWORD_MAX_LENGTH) {
    return `密码长度必须为 ${REGISTER_PASSWORD_MIN_LENGTH} 到 ${REGISTER_PASSWORD_MAX_LENGTH} 个字符。`
  }
  return null
}

export function validateLoginPassword(raw: string): string | null {
  const length = countCodePoints(raw)
  if (length < LOGIN_PASSWORD_MIN_LENGTH || length > LOGIN_PASSWORD_MAX_LENGTH) {
    return `请输入密码（不超过 ${LOGIN_PASSWORD_MAX_LENGTH} 个字符）。`
  }
  return null
}

/** 改密时当前密码按登录规则校验，新密码按注册规则校验；二者都不做规范化。 */
export function validateCurrentPasswordForChange(raw: string): string | null {
  const length = countCodePoints(raw)
  if (length < LOGIN_PASSWORD_MIN_LENGTH || length > LOGIN_PASSWORD_MAX_LENGTH) {
    return `当前密码长度必须为 ${LOGIN_PASSWORD_MIN_LENGTH} 到 ${LOGIN_PASSWORD_MAX_LENGTH} 个字符。`
  }
  return null
}

export function validateNewPasswordForChange(current: string, next: string): string | null {
  const length = countCodePoints(next)
  if (length < CHANGE_PASSWORD_MIN_LENGTH || length > CHANGE_PASSWORD_MAX_LENGTH) {
    return `新密码长度必须为 ${CHANGE_PASSWORD_MIN_LENGTH} 到 ${CHANGE_PASSWORD_MAX_LENGTH} 个字符。`
  }
  if (next === current) {
    return '新密码不能与当前密码相同。'
  }
  return null
}

/** 确认密码只在前端比对，永不提交给后端。 */
export function validatePasswordConfirmation(
  password: string,
  confirmation: string,
): string | null {
  if (confirmation === '') {
    return '请再次输入密码。'
  }
  if (password !== confirmation) {
    return '两次输入的密码不一致。'
  }
  return null
}
