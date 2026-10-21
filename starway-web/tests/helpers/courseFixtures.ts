import { createSessionStore } from '@/auth/sessionStore'
import type { SessionStore } from '@/auth/sessionStore'

import { createFetchStub } from './fetchStub'
import type { FetchStub, StubHandler } from './fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './fixtures'

/**
 * 课程域的合成夹具。字段名与类型严格按后端真实 JSON tag
 * （`internal/handler/course.go|lesson.go|lesson_progress.go|assignment.go|submission.go`），
 * 时间一律 RFC3339 带 6 位微秒 —— 课程乐观锁的令牌就是这个字符串，
 * 夹具里也要用**真的像微秒**的值，否则测不出「经 Date 重编码会丢精度」。
 */

export const COURSE_ID = 'c0000000-0000-4000-8000-000000000001'
export const COURSE_ID_B = 'c0000000-0000-4000-8000-000000000002'
export const LESSON_ID = 'l0000000-0000-4000-8000-000000000001'
export const ASSIGNMENT_ID = 'a0000000-0000-4000-8000-000000000001'
export const SUBMISSION_ID = 's0000000-0000-4000-8000-000000000001'
export const ATTEMPT_ID = 't0000000-0000-4000-8000-000000000001'
export const ATTACHMENT_ID = 'f0000000-0000-4000-8000-000000000001'
export const TEACHER_USER_ID = 'u0000000-0000-4000-8000-000000000001'
export const STUDENT_USER_ID = 'u0000000-0000-4000-8000-000000000002'

/** 微秒级时间戳：用它验证「原样回传」而不是经 Date 变成毫秒。 */
export const COURSE_UPDATED_AT = '2026-10-16T09:12:34.123456Z'

export function course(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: COURSE_ID,
    teacher_id: TEACHER_USER_ID,
    title: '合成课程',
    description: null,
    status: 'draft',
    capacity: null,
    created_at: '2026-10-16T09:00:00.000001Z',
    updated_at: COURSE_UPDATED_AT,
    ...overrides,
  }
}

export function lesson(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: LESSON_ID,
    course_id: COURSE_ID,
    title: '合成课时',
    description: null,
    video_url: null,
    position: 1,
    duration_seconds: null,
    created_at: '2026-10-16T09:05:00.000001Z',
    updated_at: '2026-10-16T09:05:00.000002Z',
    ...overrides,
  }
}

export function lessonProgress(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'p0000000-0000-4000-8000-000000000001',
    lesson_id: LESSON_ID,
    student_id: STUDENT_USER_ID,
    progress_seconds: 120,
    completed: false,
    completed_at: null,
    created_at: '2026-10-16T09:10:00.000001Z',
    updated_at: '2026-10-16T09:11:00.000001Z',
    ...overrides,
  }
}

export function enrollment(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'e0000000-0000-4000-8000-000000000001',
    course_id: COURSE_ID,
    student_id: STUDENT_USER_ID,
    status: 'active',
    created_at: '2026-10-16T09:20:00.000001Z',
    updated_at: '2026-10-16T09:20:00.000002Z',
    ...overrides,
  }
}

export function enrolledCourse(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    enrollment: enrollment(),
    course: course({ status: 'published' }),
    ...overrides,
  }
}

export function coursePage(
  items: Record<string, unknown>[],
  limit = 20,
  offset = 0,
): Record<string, unknown> {
  // 课程/选课列表**没有** total / has_more，夹具也不能凭空给。
  return { items, limit, offset }
}

export function lessonList(items: Record<string, unknown>[]): Record<string, unknown> {
  // 课时列表连分页字段都没有。
  return { items }
}

export function assignment(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: ASSIGNMENT_ID,
    course_id: COURSE_ID,
    creator_id: TEACHER_USER_ID,
    title: '合成作业',
    description: null,
    status: 'draft',
    due_at: null,
    max_score: null,
    version: 1,
    created_at: '2026-10-16T10:00:00.000001Z',
    updated_at: '2026-10-16T10:00:00.000002Z',
    ...overrides,
  }
}

export function assignmentPage(
  items: Record<string, unknown>[],
  limit = 20,
  offset = 0,
): Record<string, unknown> {
  return { items, limit, offset }
}

export function attachment(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: ATTACHMENT_ID,
    attempt_id: ATTEMPT_ID,
    original_filename: 'answer.txt',
    content_type: 'text/plain',
    size_bytes: 12,
    sha256: 'a'.repeat(64),
    created_at: '2026-10-16T10:30:00.000001Z',
    ...overrides,
  }
}

export function submissionAttempt(
  overrides: Record<string, unknown> = {},
  attachments: Record<string, unknown>[] = [],
): Record<string, unknown> {
  return {
    id: ATTEMPT_ID,
    submission_id: SUBMISSION_ID,
    attempt_number: 1,
    content: '合成作答',
    status: 'submitted',
    submitted_at: '2026-10-16T10:30:00.000001Z',
    version: 1,
    attachments,
    created_at: '2026-10-16T10:30:00.000001Z',
    updated_at: '2026-10-16T10:30:00.000002Z',
    ...overrides,
  }
}

export function submissionResult(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: SUBMISSION_ID,
    assignment_id: ASSIGNMENT_ID,
    student_id: STUDENT_USER_ID,
    request_id: 'r0000000-0000-4000-8000-000000000001',
    replayed: false,
    latest_attempt_number: 1,
    version: 1,
    attempt: submissionAttempt(),
    created_at: '2026-10-16T10:30:00.000001Z',
    updated_at: '2026-10-16T10:30:00.000003Z',
    ...overrides,
  }
}

/** 学生历史：有 total / has_more / limit / offset；未发布成绩的字段**整个省略**。 */
export function studentHistory(
  attempts: Record<string, unknown>[],
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    id: SUBMISSION_ID,
    assignment_id: ASSIGNMENT_ID,
    student_id: STUDENT_USER_ID,
    latest_attempt_number: attempts.length === 0 ? 0 : attempts.length,
    version: attempts.length,
    attempts,
    limit: 20,
    offset: 0,
    total: attempts.length,
    has_more: false,
    created_at: '2026-10-16T10:30:00.000001Z',
    updated_at: '2026-10-16T10:31:00.000001Z',
    ...overrides,
  }
}

/** 教师提交列表项：用 `grade_published` 布尔 + `latest_attempt_status` 两个字段。 */
export function managedListItem(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    submission_id: SUBMISSION_ID,
    student_id: STUDENT_USER_ID,
    student_username: 'stu_alice',
    submission_version: 1,
    latest_attempt_number: 1,
    latest_attempt_id: ATTEMPT_ID,
    latest_submitted_at: '2026-10-16T10:30:00.000001Z',
    latest_attempt_status: 'submitted',
    score: null,
    grade_published: false,
    attachment_count: 0,
    ...overrides,
  }
}

export function managedList(
  items: Record<string, unknown>[],
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    items,
    limit: 20,
    offset: 0,
    total: items.length,
    has_more: false,
    ...overrides,
  }
}

export function managedAttempt(
  overrides: Record<string, unknown> = {},
  attachments: Record<string, unknown>[] = [],
): Record<string, unknown> {
  return {
    id: ATTEMPT_ID,
    submission_id: SUBMISSION_ID,
    attempt_number: 1,
    content: '合成作答',
    status: 'submitted',
    submitted_at: '2026-10-16T10:30:00.000001Z',
    score: null,
    feedback: null,
    graded_by: null,
    graded_at: null,
    grade_published_at: null,
    version: 1,
    attachments,
    created_at: '2026-10-16T10:30:00.000001Z',
    updated_at: '2026-10-16T10:30:00.000002Z',
    ...overrides,
  }
}

export function attemptDetail(
  attemptOverrides: Record<string, unknown> = {},
  attachments: Record<string, unknown>[] = [],
): Record<string, unknown> {
  return {
    submission: {
      id: SUBMISSION_ID,
      assignment_id: ASSIGNMENT_ID,
      student_id: STUDENT_USER_ID,
      latest_attempt_number: 1,
      version: 1,
    },
    attempt: managedAttempt(attemptOverrides, attachments),
  }
}

export function submissionHistory(
  attempts: Record<string, unknown>[],
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    id: SUBMISSION_ID,
    assignment_id: ASSIGNMENT_ID,
    student_id: STUDENT_USER_ID,
    latest_attempt_number: attempts.length === 0 ? 0 : attempts.length,
    version: attempts.length,
    attempts,
    limit: 20,
    offset: 0,
    total: attempts.length,
    has_more: false,
    created_at: '2026-10-16T10:30:00.000001Z',
    updated_at: '2026-10-16T10:31:00.000001Z',
    ...overrides,
  }
}

export interface CourseHarness {
  session: SessionStore
  stub: FetchStub
}

/**
 * 已登录的课程域夹具：把所有未显式声明的请求当成「计划外请求」，
 * 逼着每个用例把自己关心的请求写清楚（漏声明会立刻失败，而不是悄悄通过）。
 *
 * 路由用**子串**匹配，并且**最长片段优先**：这样 `/courses/:id/lessons` 不会被
 * `/courses/:id` 抢走，用例里也不依赖书写顺序。
 */
export async function courseHarness(
  role: 'student' | 'teacher',
  routes: Record<string, StubHandler> = {},
): Promise<CourseHarness> {
  setCsrfCookie()
  const profile = role === 'teacher' ? TEACHER_PROFILE : STUDENT_PROFILE
  const ordered = Object.entries(routes).sort((left, right) => right[0].length - left[0].length)
  const stub = createFetchStub((call) => {
    for (const [fragment, handler] of ordered) {
      if (call.url.includes(fragment)) {
        return handler(call)
      }
    }
    if (call.url === PATHS.login) {
      return tokenResponse('course-access-token')
    }
    if (call.url === PATHS.me) {
      return profileResponse(profile)
    }
    throw new Error(`unplanned course request: ${call.method} ${call.url}`)
  })
  const session = createSessionStore()
  await session.login(
    role === 'teacher' ? 'tea_synthetic' : 'stu_alice',
    'a-valid-looking-password',
  )
  return { session, stub }
}
