import type { BinaryResponse, ExpectedAttachment, HttpResult } from '@/api/http'
import { malformedResponseError } from '@/api/readers'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import {
  parseAssignment,
  parseCourseAssignmentPage,
  parseManagedAttemptDetail,
  parseManagedSubmissionHistory,
  parseManagedSubmissionList,
  parsePublishResult,
  parseStudentSubmissionHistory,
  parseSubmissionResult,
} from './parse'
import type {
  Assignment,
  ManagedAttemptDetail,
  ManagedSubmissionHistory,
  ManagedSubmissionList,
  Page,
  StudentSubmissionHistory,
  SubmissionResult,
} from './parse'
import type { AssignmentStatusTarget } from './enums'

export const ASSIGNMENT_PATHS = {
  courseAssignments: (courseId: string) =>
    `/api/v1/courses/${encodeURIComponent(courseId)}/assignments`,
  assignment: (id: string) => `/api/v1/assignments/${encodeURIComponent(id)}`,
  assignmentStatus: (id: string) => `/api/v1/assignments/${encodeURIComponent(id)}/status`,
  submissions: (id: string) => `/api/v1/assignments/${encodeURIComponent(id)}/submissions`,
  mySubmissions: (id: string) => `/api/v1/assignments/${encodeURIComponent(id)}/submissions/mine`,
  publishGrades: (id: string) => `/api/v1/assignments/${encodeURIComponent(id)}/grades/publish`,
  submissionAttempts: (submissionId: string) =>
    `/api/v1/submissions/${encodeURIComponent(submissionId)}/attempts`,
  attempt: (attemptId: string) => `/api/v1/submission-attempts/${encodeURIComponent(attemptId)}`,
  attemptGrade: (attemptId: string) =>
    `/api/v1/submission-attempts/${encodeURIComponent(attemptId)}/grade`,
  attachmentDownload: (attachmentId: string) =>
    `/api/v1/submission-attachments/${encodeURIComponent(attachmentId)}/download`,
} as const

/**
 * 提交上传的超时是**单独**的：默认 10s 对「最多 100 MiB 的 multipart」太短。
 * 超时只表示结果未确认，**不代表**可以换个编号重发。
 */
export const SUBMISSION_UPLOAD_TIMEOUT_MS = 120_000

export interface CreateAssignmentInput {
  title: string
  description?: string
  dueAt?: string
  maxScore?: string
}

/** undefined = 不改；null = 明确清空；值 = 覆盖。三态绝不混用。 */
export interface UpdateAssignmentInput {
  expectedVersion: number
  title?: string
  description?: string | null
  dueAt?: string | null
  maxScore?: string | null
}

export interface SubmissionIntent {
  requestId: string
  /** 首次提交是 0，重交用最后权威读到的**逻辑提交版本**。 */
  expectedSubmissionVersion: number
  content?: string
  /** 有序文件；重放时必须用同一批 File 引用，不能换成编辑后的草稿。 */
  files: File[]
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

export function createAssignmentsApi(session: SessionStore) {
  /** 课程内作业列表：只有 `{items, limit, offset}`，没有 total/has_more。 */
  async function listCourseAssignments(
    courseId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<Page<Assignment>> {
    const result = await session.authedRequestJson(
      `${ASSIGNMENT_PATHS.courseAssignments(courseId)}${pageQuery(page)}`,
      { scope },
    )
    return parseOrThrow(parseCourseAssignmentPage(result.json), 'assignment list')
  }

  async function getAssignment(id: string, scope?: RequestScope): Promise<Assignment> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.assignment(id), { scope })
    return parseOrThrow(parseAssignment(result.json), 'assignment')
  }

  async function createAssignment(
    courseId: string,
    input: CreateAssignmentInput,
    scope?: RequestScope,
  ): Promise<Assignment> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.courseAssignments(courseId), {
      method: 'POST',
      body: compactBody({
        title: input.title,
        description: input.description,
        due_at: input.dueAt,
        max_score: input.maxScore,
      }),
      scope,
    })
    expectStatus(result, [201], 'create assignment')
    return parseOrThrow(parseAssignment(result.json), 'assignment')
  }

  /** 作业编辑：只有草稿能改，版本号用 assignment.version。 */
  async function updateAssignment(
    id: string,
    input: UpdateAssignmentInput,
    scope?: RequestScope,
  ): Promise<Assignment> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.assignment(id), {
      method: 'PATCH',
      body: compactBody({
        expected_version: input.expectedVersion,
        title: input.title,
        description: input.description,
        due_at: input.dueAt,
        max_score: input.maxScore,
      }),
      scope,
    })
    return parseOrThrow(parseAssignment(result.json), 'assignment')
  }

  async function updateAssignmentStatus(
    id: string,
    input: { expectedVersion: number; status: AssignmentStatusTarget },
    scope?: RequestScope,
  ): Promise<Assignment> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.assignmentStatus(id), {
      method: 'PATCH',
      body: { expected_version: input.expectedVersion, status: input.status },
      scope,
    })
    return parseOrThrow(parseAssignment(result.json), 'assignment')
  }

  /**
   * 学生提交：**一个** multipart 表单。
   *
   * - `request_id` 与 `expected_submission_version` 各出现且仅出现一次；
   * - `content` 只在真有正文时出现（空正文不塞空字符串）；
   * - 文件按冻结顺序 append，且不手设 Content-Type（boundary 由浏览器生成）；
   * - 首次 201 / 同编号重放 200 都算成功，`replayed` 由响应给出，不靠状态码猜。
   */
  async function submitAssignment(
    assignmentId: string,
    intent: SubmissionIntent,
    scope?: RequestScope,
  ): Promise<SubmissionResult> {
    const form = new FormData()
    form.append('request_id', intent.requestId)
    form.append('expected_submission_version', String(intent.expectedSubmissionVersion))
    if (intent.content !== undefined) {
      form.append('content', intent.content)
    }
    for (const file of intent.files) {
      form.append('files', file, file.name)
    }

    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.submissions(assignmentId), {
      method: 'POST',
      body: form,
      timeoutMs: SUBMISSION_UPLOAD_TIMEOUT_MS,
      scope,
    })
    expectStatus(result, [201, 200], 'submit assignment')
    return parseOrThrow(parseSubmissionResult(result.json), 'submission')
  }

  /** 学生自己的提交历史；**没有任何提交记录时是 404 `submission_not_found`**。 */
  async function getMySubmissions(
    assignmentId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<StudentSubmissionHistory> {
    const result = await session.authedRequestJson(
      `${ASSIGNMENT_PATHS.mySubmissions(assignmentId)}${pageQuery(page)}`,
      { scope },
    )
    return parseOrThrow(parseStudentSubmissionHistory(result.json), 'my submissions')
  }

  async function listManagedSubmissions(
    assignmentId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<ManagedSubmissionList> {
    const result = await session.authedRequestJson(
      `${ASSIGNMENT_PATHS.submissions(assignmentId)}${pageQuery(page)}`,
      { scope },
    )
    return parseOrThrow(parseManagedSubmissionList(result.json), 'managed submissions')
  }

  async function getSubmissionAttempts(
    submissionId: string,
    page: { limit?: number; offset?: number },
    scope?: RequestScope,
  ): Promise<ManagedSubmissionHistory> {
    const result = await session.authedRequestJson(
      `${ASSIGNMENT_PATHS.submissionAttempts(submissionId)}${pageQuery(page)}`,
      { scope },
    )
    return parseOrThrow(parseManagedSubmissionHistory(result.json), 'submission attempts')
  }

  async function getAttempt(
    attemptId: string,
    scope?: RequestScope,
  ): Promise<ManagedAttemptDetail> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.attempt(attemptId), { scope })
    return parseOrThrow(parseManagedAttemptDetail(result.json), 'attempt detail')
  }

  /**
   * 评分。`expected_version` 是 **attempt** 的版本；
   * `score` 是十进制字符串（传数字会被后端拒绝），`null` 表示清空、省略表示不改。
   */
  async function gradeAttempt(
    attemptId: string,
    input: { expectedVersion: number; score?: string | null; feedback?: string | null },
    scope?: RequestScope,
  ): Promise<ManagedAttemptDetail> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.attemptGrade(attemptId), {
      method: 'PUT',
      body: compactBody({
        expected_version: input.expectedVersion,
        score: input.score,
        feedback: input.feedback,
      }),
      scope,
    })
    return parseOrThrow(parseManagedAttemptDetail(result.json), 'grade result')
  }

  /** 发布成绩：无请求体；`published_count` 为 0 也是合法成功。 */
  async function publishGrades(
    assignmentId: string,
    scope?: RequestScope,
  ): Promise<{ publishedCount: number }> {
    const result = await session.authedRequestJson(ASSIGNMENT_PATHS.publishGrades(assignmentId), {
      method: 'POST',
      scope,
    })
    return parseOrThrow(parsePublishResult(result.json), 'publish result')
  }

  /**
   * 附件下载：带认证的同源 GET，浏览器自己跟随 302 到对象存储。
   * 传入权威附件元数据后，下载边界可以按**长度事实**校验拿到的字节，
   * 而不是按 Content-Type 猜类型（后端本来就允许 .json/.html 源码附件）。
   */
  async function downloadAttachment(
    attachmentId: string,
    scope: RequestScope,
    expected?: ExpectedAttachment,
  ): Promise<BinaryResponse> {
    return await session.authedDownload(ASSIGNMENT_PATHS.attachmentDownload(attachmentId), {
      scope,
      expected,
    })
  }

  return {
    listCourseAssignments,
    getAssignment,
    createAssignment,
    updateAssignment,
    updateAssignmentStatus,
    submitAssignment,
    getMySubmissions,
    listManagedSubmissions,
    getSubmissionAttempts,
    getAttempt,
    gradeAttempt,
    publishGrades,
    downloadAttachment,
  }
}

export type AssignmentsApi = ReturnType<typeof createAssignmentsApi>
