/**
 * 作业与提交的状态口径。
 * 取值来自后端 `internal/model/assignment.go`、`submission.go`。
 */

export const ASSIGNMENT_STATUSES = ['draft', 'published', 'closed'] as const
export type AssignmentStatus = (typeof ASSIGNMENT_STATUSES)[number]

export const ATTEMPT_STATUSES = ['submitted', 'graded'] as const
export type AttemptStatus = (typeof ATTEMPT_STATUSES)[number]

const ASSIGNMENT_STATUS_LABELS: Record<AssignmentStatus, string> = {
  draft: '草稿',
  published: '已发布',
  closed: '已关闭',
}

const ATTEMPT_STATUS_LABELS: Record<AttemptStatus, string> = {
  submitted: '已提交',
  graded: '已评分',
}

export function assignmentStatusLabel(status: AssignmentStatus): string {
  return ASSIGNMENT_STATUS_LABELS[status]
}

export function attemptStatusLabel(status: AttemptStatus): string {
  return ATTEMPT_STATUS_LABELS[status]
}

/** 作业状态只能 `draft → published → closed`；`draft` 不是合法目标值。 */
export type AssignmentStatusTarget = 'published' | 'closed'

export function allowedAssignmentTargets(current: AssignmentStatus): AssignmentStatusTarget[] {
  switch (current) {
    case 'draft':
      return ['published']
    case 'published':
      return ['closed']
    case 'closed':
      return []
  }
}

export function assignmentTargetLabel(target: AssignmentStatusTarget): string {
  return target === 'published' ? '发布作业' : '关闭作业'
}

/**
 * 作业正文**只有草稿**能改（后端 409 assignment_not_editable）。
 * 已发布的作业在前端就不该出现会失败的保存入口。
 */
export function canEditAssignment(status: AssignmentStatus): boolean {
  return status === 'draft'
}

/** 只有已发布/已关闭的作业能收提交（后端 409 assignment_not_open_for_submission）。 */
export function acceptsSubmissions(status: AssignmentStatus): boolean {
  return status === 'published' || status === 'closed'
}

/** 只有已发布/已关闭的作业能评分（后端 409 assignment_not_gradable）。 */
export function isGradable(status: AssignmentStatus): boolean {
  return status === 'published' || status === 'closed'
}

// —— 提交边界（后端 internal/service/submission_service.go 的实际常量） ——

/** 正文上限，按 **Unicode 字符**计（后端用 utf8.RuneCountInString）。 */
export const MAX_SUBMISSION_CONTENT_CHARS = 100_000
export const MAX_SUBMISSION_FILES = 5
export const MAX_SUBMISSION_FILE_BYTES = 20 * 1024 * 1024
export const MAX_SUBMISSION_TOTAL_BYTES = 100 * 1024 * 1024
