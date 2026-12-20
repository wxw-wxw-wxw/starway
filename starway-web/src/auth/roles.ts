import type { UserRole, UserStatus } from '@/api/contracts'

/** 角色显示名。未知角色到不了这里 —— 响应校验会先把非法角色判为无效。 */
const ROLE_LABELS: Record<UserRole, string> = {
  student: '学生',
  teacher: '教师',
  admin: '管理员',
}

const STATUS_LABELS: Record<UserStatus, string> = {
  active: '正常',
  disabled: '已禁用',
}

export function roleLabelFor(role: UserRole): string {
  return ROLE_LABELS[role]
}

export function canUsePolaris(role: UserRole | undefined): boolean {
  return role === 'student' || role === 'teacher'
}

export function statusLabelFor(status: UserStatus): string {
  return STATUS_LABELS[status]
}

/**
 * 角色首页。用穷尽 switch：新增角色时类型检查会报错，
 * 而不是静默回落到某个默认页（默认值会让未知角色冒充成学生或教师）。
 */
export function homePathForRole(role: UserRole): string {
  switch (role) {
    case 'student':
      return '/app/student'
    case 'teacher':
      return '/app/teacher'
    case 'admin':
      return '/app/admin'
  }
}
