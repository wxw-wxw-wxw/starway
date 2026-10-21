/**
 * 课程与选课的状态口径。
 * 取值来自后端 `internal/model/course.go`、`enrollment.go`，不做前端自造。
 */

export const COURSE_STATUSES = ['draft', 'published', 'archived'] as const
export type CourseStatus = (typeof COURSE_STATUSES)[number]

export const ENROLLMENT_STATUSES = ['active', 'withdrawn'] as const
export type EnrollmentStatus = (typeof ENROLLMENT_STATUSES)[number]

const COURSE_STATUS_LABELS: Record<CourseStatus, string> = {
  draft: '草稿',
  published: '已发布',
  archived: '已归档',
}

const ENROLLMENT_STATUS_LABELS: Record<EnrollmentStatus, string> = {
  active: '在读',
  withdrawn: '已退课',
}

export function courseStatusLabel(status: CourseStatus): string {
  return COURSE_STATUS_LABELS[status]
}

export function enrollmentStatusLabel(status: EnrollmentStatus): string {
  return ENROLLMENT_STATUS_LABELS[status]
}

/**
 * 课程状态只允许 `draft → published`、`draft → archived`、`published → archived`；
 * 没有恢复发布，也不接受把 `draft` 当目标值（后端 400 invalid_course_target_status）。
 */
export type CourseStatusTarget = 'published' | 'archived'

export function allowedCourseTargets(current: CourseStatus): CourseStatusTarget[] {
  switch (current) {
    case 'draft':
      return ['published', 'archived']
    case 'published':
      return ['archived']
    case 'archived':
      return []
  }
}

export function courseTargetLabel(target: CourseStatusTarget): string {
  return target === 'published' ? '发布课程' : '归档课程'
}

/** 归档课程不能改资料（后端 409 archived_course_update），前端提前禁掉入口。 */
export function canEditCourseDetails(status: CourseStatus): boolean {
  return status !== 'archived'
}

/** 已归档课程不能再加课时（后端 409 archived_course_lesson_creation）。 */
export function canCreateLesson(status: CourseStatus): boolean {
  return status !== 'archived'
}
