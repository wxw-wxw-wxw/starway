import {
  expectObject,
  malformedResponseError,
  readArray,
  readEnum,
  readNonEmptyString,
  readStrictOptionalBool,
  readStrictOptionalInt,
  readStrictOptionalString,
} from '@/api/readers'

import { COURSE_STATUSES, ENROLLMENT_STATUSES } from './enums'
import type { CourseStatus, EnrollmentStatus } from './enums'

/**
 * 课程域 DTO 的严格运行时解析（后端 `internal/handler/course.go|enrollment.go|lesson.go|
 * lesson_progress.go` 的响应结构）。
 *
 * 两条硬要求：
 * 1. `updated_at` **保留服务端返回的原始字符串**。课程乐观锁的令牌就是这个时间戳，
 *    经 JS `Date` 重编码会丢掉微秒精度（服务端按数据库值比较），必然 409。
 * 2. 分页信息只使用服务端明确返回的字段。
 *
 * 所有「必填字段」用非空读取器：缺失、null、类型不对都是报文损坏，不静默降级。
 */

export interface Course {
  id: string
  teacherId: string
  title: string
  description: string | null
  status: CourseStatus
  capacity: number | null
  createdAt: string
  /** 原始字符串，直接回传给 PATCH 的 expected_updated_at。 */
  updatedAtRaw: string
}

export interface Enrollment {
  id: string
  courseId: string
  studentId: string
  status: EnrollmentStatus
  createdAt: string
  updatedAtRaw: string
}

export interface EnrolledCourse {
  enrollment: Enrollment
  course: Course
}

export interface Lesson {
  id: string
  courseId: string
  title: string
  description: string | null
  videoUrl: string | null
  position: number
  durationSeconds: number | null
  createdAt: string
  updatedAtRaw: string
}

export interface LessonProgress {
  id: string
  lessonId: string
  studentId: string
  progressSeconds: number
  completed: boolean
  completedAt: string | null
  createdAt: string
  updatedAtRaw: string
}

/** 只有服务端明确给出的分页信息；没有 total 就是没有。 */
export interface Page<T> {
  items: T[]
  limit: number
  offset: number
}

export interface PublishedCoursePage extends Page<Course> {
  nextCursor?: string
}

/** 课时列表接口连分页字段都不给，只有 items。 */
export interface ItemList<T> {
  items: T[]
}

function readRequired(record: Record<string, unknown>, key: string, where: string): string {
  const value = readNonEmptyString(record, key)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function readRequiredInt(record: Record<string, unknown>, key: string, where: string): number {
  const value = readStrictOptionalInt(record, key, where)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function readPageShape(
  record: Record<string, unknown>,
  where: string,
): { limit: number; offset: number } {
  return {
    limit: readRequiredInt(record, 'limit', where),
    offset: readRequiredInt(record, 'offset', where),
  }
}

export function parseCourse(input: unknown): Course {
  const record = expectObject(input, 'course')
  return {
    id: readRequired(record, 'id', 'course'),
    teacherId: readRequired(record, 'teacher_id', 'course'),
    title: readRequired(record, 'title', 'course'),
    description: readStrictOptionalString(record, 'description', 'course'),
    status: readEnum(record, 'status', COURSE_STATUSES, 'course'),
    capacity: readStrictOptionalInt(record, 'capacity', 'course'),
    createdAt: readRequired(record, 'created_at', 'course'),
    updatedAtRaw: readRequired(record, 'updated_at', 'course'),
  }
}

export function parseEnrollment(input: unknown): Enrollment {
  const record = expectObject(input, 'enrollment')
  return {
    id: readRequired(record, 'id', 'enrollment'),
    courseId: readRequired(record, 'course_id', 'enrollment'),
    studentId: readRequired(record, 'student_id', 'enrollment'),
    status: readEnum(record, 'status', ENROLLMENT_STATUSES, 'enrollment'),
    createdAt: readRequired(record, 'created_at', 'enrollment'),
    updatedAtRaw: readRequired(record, 'updated_at', 'enrollment'),
  }
}

export function parseEnrolledCourse(input: unknown): EnrolledCourse {
  const record = expectObject(input, 'enrolled_course')
  return {
    enrollment: parseEnrollment(record['enrollment']),
    course: parseCourse(record['course']),
  }
}

export function parseLesson(input: unknown): Lesson {
  const record = expectObject(input, 'lesson')
  return {
    id: readRequired(record, 'id', 'lesson'),
    courseId: readRequired(record, 'course_id', 'lesson'),
    title: readRequired(record, 'title', 'lesson'),
    description: readStrictOptionalString(record, 'description', 'lesson'),
    videoUrl: readStrictOptionalString(record, 'video_url', 'lesson'),
    position: readRequiredInt(record, 'position', 'lesson'),
    durationSeconds: readStrictOptionalInt(record, 'duration_seconds', 'lesson'),
    createdAt: readRequired(record, 'created_at', 'lesson'),
    updatedAtRaw: readRequired(record, 'updated_at', 'lesson'),
  }
}

export function parseLessonProgress(input: unknown): LessonProgress {
  const record = expectObject(input, 'lesson_progress')
  const completed = readStrictOptionalBool(record, 'completed', 'lesson_progress')
  if (completed === null) {
    throw malformedResponseError('lesson_progress.completed')
  }
  return {
    id: readRequired(record, 'id', 'lesson_progress'),
    lessonId: readRequired(record, 'lesson_id', 'lesson_progress'),
    studentId: readRequired(record, 'student_id', 'lesson_progress'),
    progressSeconds: readRequiredInt(record, 'progress_seconds', 'lesson_progress'),
    completed,
    completedAt: readStrictOptionalString(record, 'completed_at', 'lesson_progress'),
    createdAt: readRequired(record, 'created_at', 'lesson_progress'),
    updatedAtRaw: readRequired(record, 'updated_at', 'lesson_progress'),
  }
}

export function parseCoursePage(input: unknown): Page<Course> {
  const record = expectObject(input, 'course_page')
  return {
    items: readArray(record, 'items', 'course_page').map(parseCourse),
    ...readPageShape(record, 'course_page'),
  }
}

export function parsePublishedCoursePage(input: unknown): PublishedCoursePage {
  const record = expectObject(input, 'course_page')
  const page = parseCoursePage(record)
  const nextCursor = readStrictOptionalString(record, 'next_cursor', 'course_page')
  if (nextCursor === null) return page
  if (!/^[A-Za-z0-9_-]{1,256}$/.test(nextCursor)) {
    throw malformedResponseError('course_page.next_cursor')
  }
  return { ...page, nextCursor }
}

export function parseEnrolledCoursePage(input: unknown): Page<EnrolledCourse> {
  const record = expectObject(input, 'enrolled_course_page')
  return {
    items: readArray(record, 'items', 'enrolled_course_page').map(parseEnrolledCourse),
    ...readPageShape(record, 'enrolled_course_page'),
  }
}

/** 课时列表只有 items —— 不假装有 limit/offset，更不假装有总数。 */
export function parseLessonList(input: unknown): ItemList<Lesson> {
  const record = expectObject(input, 'lesson_list')
  return { items: readArray(record, 'items', 'lesson_list').map(parseLesson) }
}
