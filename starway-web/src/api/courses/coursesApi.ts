import { malformedResponseError } from '@/api/readers'
import type { HttpResult } from '@/api/http'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  parseCourse,
  parseCoursePage,
  parsePublishedCoursePage,
  parseEnrollment,
  parseEnrolledCoursePage,
  parseLesson,
  parseLessonList,
  parseLessonProgress,
} from './parse'
import type {
  Course,
  Enrollment,
  EnrolledCourse,
  ItemList,
  Lesson,
  LessonProgress,
  Page,
  PublishedCoursePage,
} from './parse'
import type { CourseStatusTarget } from './enums'

export const COURSE_PATHS = {
  courses: '/api/v1/courses',
  myCoursesAsTeacher: '/api/v1/courses/mine',
  course: (id: string) => `/api/v1/courses/${encodeURIComponent(id)}`,
  courseStatus: (id: string) => `/api/v1/courses/${encodeURIComponent(id)}/status`,
  enrollments: (id: string) => `/api/v1/courses/${encodeURIComponent(id)}/enrollments`,
  myEnrollments: '/api/v1/enrollments/mine',
  lessons: (id: string) => `/api/v1/courses/${encodeURIComponent(id)}/lessons`,
  lessonProgress: (id: string) => `/api/v1/lessons/${encodeURIComponent(id)}/progress`,
} as const

export interface CreateCourseInput {
  title: string
  description?: string
  capacity?: number
}

export interface CourseDetailsInput {
  /** 服务端返回的 **原始** updated_at 字符串，不经 Date 重编码。 */
  expectedUpdatedAt: string
  title?: string
  description?: string | null
  capacity?: number | null
}

export type CourseListSearchField = 'course_name' | 'teacher_name' | 'teacher_id'
export type TeacherNameMatch = 'exact' | 'partial'

type PublishedCourseQuery = {
  limit?: number
  search?: { field: CourseListSearchField; keyword: string; match?: TeacherNameMatch }
} & ({ offset?: number; cursor?: never } | { offset?: never; cursor: string })

export interface CreateLessonInput {
  title: string
  position: number
  description?: string
  videoUrl?: string
  durationSeconds?: number
}

function expectStatus(result: HttpResult, allowed: number[], where: string): void {
  if (!allowed.includes(result.status)) {
    throw malformedResponseError(`${where} unexpected success status ${result.status}`)
  }
}

function parseOrThrow<T>(value: T | null, where: string): T {
  if (value === null) {
    throw malformedResponseError(where)
  }
  return value
}

/** 只写真正给过的字段：省略 = 不改，显式 null = 清空，两者不能混。 */
function compactBody(entries: Record<string, unknown>): Record<string, unknown> {
  const body: Record<string, unknown> = {}
  for (const [key, value] of Object.entries(entries)) {
    if (value !== undefined) {
      body[key] = value
    }
  }
  return body
}

function pageQuery(page: { limit?: number; offset?: number }): string {
  const query = new URLSearchParams()
  if (page.limit !== undefined) {
    query.set('limit', String(page.limit))
  }
  if (page.offset !== undefined) {
    query.set('offset', String(page.offset))
  }
  return query.size > 0 ? `?${query.toString()}` : ''
}

export function createCoursesApi(session: SessionStore) {
  /** 课程广场：已发布课程，任何 active 用户都能读。 */
  async function listPublishedCourses(
    page: PublishedCourseQuery,
    scope?: RequestScope,
  ): Promise<PublishedCoursePage> {
    const query = new URLSearchParams(pageQuery(page))
    if (page.cursor !== undefined) query.set('cursor', page.cursor)
    if (page.search !== undefined) {
      query.set('search_by', page.search.field)
      query.set('q', page.search.keyword)
      if (page.search.match !== undefined) query.set('match', page.search.match)
    }
    const suffix = query.size === 0 ? '' : `?${query.toString()}`
    const result = await session.authedRequestJson(`${COURSE_PATHS.courses}${suffix}`, {
      scope,
    })
    return parsePublishedCoursePage(result.json)
  }

  /** 教师自己的课程（`/courses/mine` 只对 teacher 开放，admin 也会被拒）。 */
  async function listOwnCourses(
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<Page<Course>> {
    const result = await session.authedRequestJson(
      `${COURSE_PATHS.myCoursesAsTeacher}${pageQuery(page)}`,
      { scope },
    )
    return parseOrThrow(parseCoursePage(result.json), 'own course list')
  }

  async function getCourse(id: string, scope?: RequestScope): Promise<Course> {
    const result = await session.authedRequestJson(COURSE_PATHS.course(id), { scope })
    return parseOrThrow(parseCourse(result.json), 'course')
  }

  async function createCourse(input: CreateCourseInput, scope?: RequestScope): Promise<Course> {
    const result = await session.authedRequestJson(COURSE_PATHS.courses, {
      method: 'POST',
      body: compactBody({
        title: input.title,
        description: input.description,
        capacity: input.capacity,
      }),
      scope,
    })
    expectStatus(result, [201], 'create course')
    return parseOrThrow(parseCourse(result.json), 'course')
  }

  /**
   * 课程资料更新。并发令牌是**原始 updated_at 字符串**：
   * 这里只把它原样放回请求体，绝不经过 Date 再序列化。
   */
  async function updateCourseDetails(
    id: string,
    input: CourseDetailsInput,
    scope?: RequestScope,
  ): Promise<Course> {
    const result = await session.authedRequestJson(COURSE_PATHS.course(id), {
      method: 'PATCH',
      body: compactBody({
        expected_updated_at: input.expectedUpdatedAt,
        title: input.title,
        description: input.description,
        capacity: input.capacity,
      }),
      scope,
    })
    return parseOrThrow(parseCourse(result.json), 'course')
  }

  /** 课程状态：后端只接受 `published` / `archived`，没有版本号。 */
  async function updateCourseStatus(
    id: string,
    status: CourseStatusTarget,
    scope?: RequestScope,
  ): Promise<Course> {
    const result = await session.authedRequestJson(COURSE_PATHS.courseStatus(id), {
      method: 'PATCH',
      body: { status },
      scope,
    })
    return parseOrThrow(parseCourse(result.json), 'course')
  }

  /** 选课：无业务正文，成功 201。 */
  async function enrollCourse(id: string, scope?: RequestScope): Promise<Enrollment> {
    const result = await session.authedRequestJson(COURSE_PATHS.enrollments(id), {
      method: 'POST',
      scope,
    })
    expectStatus(result, [201], 'enroll')
    return parseOrThrow(parseEnrollment(result.json), 'enrollment')
  }

  /** 学生「我的课程」：`/enrollments/mine`，与教师的 `/courses/mine` 不是一回事。 */
  async function listMyEnrollments(
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<Page<EnrolledCourse>> {
    const result = await session.authedRequestJson(
      `${COURSE_PATHS.myEnrollments}${pageQuery(page)}`,
      { scope },
    )
    return parseOrThrow(parseEnrolledCoursePage(result.json), 'my enrollment list')
  }

  /** 课时列表没有分页字段，也没有单独的课时详情接口。 */
  async function listLessons(courseId: string, scope?: RequestScope): Promise<ItemList<Lesson>> {
    const result = await session.authedRequestJson(COURSE_PATHS.lessons(courseId), { scope })
    return parseOrThrow(parseLessonList(result.json), 'lesson list')
  }

  async function createLesson(
    courseId: string,
    input: CreateLessonInput,
    scope?: RequestScope,
  ): Promise<Lesson> {
    const result = await session.authedRequestJson(COURSE_PATHS.lessons(courseId), {
      method: 'POST',
      body: compactBody({
        title: input.title,
        description: input.description,
        video_url: input.videoUrl,
        position: input.position,
        duration_seconds: input.durationSeconds,
      }),
      scope,
    })
    expectStatus(result, [201], 'create lesson')
    return parseOrThrow(parseLesson(result.json), 'lesson')
  }

  /**
   * 读取自己的学习进度。**首次没有记录是 404 `lesson_progress_not_found`**，
   * 那是「尚无记录」而不是故障 —— 由调用方按错误码区分，这里不吞异常。
   */
  async function getLessonProgress(
    lessonId: string,
    scope?: RequestScope,
  ): Promise<LessonProgress> {
    const result = await session.authedRequestJson(COURSE_PATHS.lessonProgress(lessonId), { scope })
    return parseOrThrow(parseLessonProgress(result.json), 'lesson progress')
  }

  async function saveLessonProgress(
    lessonId: string,
    input: { progressSeconds: number; completed?: boolean },
    scope?: RequestScope,
  ): Promise<LessonProgress> {
    const result = await session.authedRequestJson(COURSE_PATHS.lessonProgress(lessonId), {
      method: 'PUT',
      body: compactBody({
        progress_seconds: input.progressSeconds,
        completed: input.completed,
      }),
      scope,
    })
    return parseOrThrow(parseLessonProgress(result.json), 'lesson progress')
  }

  return {
    listPublishedCourses,
    listOwnCourses,
    getCourse,
    createCourse,
    updateCourseDetails,
    updateCourseStatus,
    enrollCourse,
    listMyEnrollments,
    listLessons,
    createLesson,
    getLessonProgress,
    saveLessonProgress,
  }
}

export type CoursesApi = ReturnType<typeof createCoursesApi>
