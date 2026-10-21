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

import { ASSIGNMENT_STATUSES, ATTEMPT_STATUSES } from './enums'
import type { AssignmentStatus, AttemptStatus } from './enums'

/**
 * 作业 / 提交 / 评分的严格解析（后端 `internal/handler/assignment.go`、
 * `submission.go` 的响应结构，字段名按真实 JSON tag）。
 *
 * 三处必须原样保真的地方：
 * 1. `max_score` / `score` 是**十进制字符串**（`"100.00"`、`"0"`）；
 *    经 Number 转换会丢精度，也会把 `"0"` 与「未评分(null)」混掉。
 * 2. 学生历史里未发布的成绩字段**整个字段被省略**（omitempty），
 *    读到就是「未发布」，绝不能显示成 0 分。
 * 3. 三种版本号不能混：assignment.version（作业编辑/状态）、
 *    submission.version（逻辑提交）、attempt.version（评分）。
 */

export interface Assignment {
  id: string
  courseId: string
  creatorId: string
  title: string
  description: string | null
  status: AssignmentStatus
  dueAt: string | null
  /** 十进制字符串；null = 未设置满分（此时只能给评语、不能给分）。 */
  maxScore: string | null
  version: number
  createdAt: string
  updatedAtRaw: string
}

export interface SubmissionAttachment {
  id: string
  attemptId: string
  originalFilename: string
  contentType: string
  sizeBytes: number
  sha256: string
  createdAt: string
}

/** 学生视角的一次提交次数。 */
export interface StudentAttempt {
  id: string
  submissionId: string
  attemptNumber: number
  content: string | null
  status: AttemptStatus
  submittedAt: string
  /** 省略/null = 尚未发布（对学生不可见）；`"0"` 是合法分数。 */
  score: string | null
  feedback: string | null
  gradedAt: string | null
  gradePublishedAt: string | null
  version: number
  attachments: SubmissionAttachment[]
  createdAt: string
  updatedAtRaw: string
}

/** 教师/管理员视角的一次提交次数（未评分时这些字段是显式 null）。 */
export interface ManagedAttempt {
  id: string
  submissionId: string
  attemptNumber: number
  content: string | null
  status: AttemptStatus
  submittedAt: string
  score: string | null
  feedback: string | null
  gradedBy: string | null
  gradedAt: string | null
  gradePublishedAt: string | null
  version: number
  attachments: SubmissionAttachment[]
  createdAt: string
  updatedAtRaw: string
}

/** POST 提交的回执。 */
export interface SubmissionResult {
  id: string
  assignmentId: string
  studentId: string
  requestId: string
  replayed: boolean
  latestAttemptNumber: number
  version: number
  attempt: {
    id: string
    submissionId: string
    attemptNumber: number
    content: string | null
    status: AttemptStatus
    submittedAt: string
    version: number
    attachments: SubmissionAttachment[]
    createdAt: string
    updatedAtRaw: string
  }
  createdAt: string
  updatedAtRaw: string
}

export interface StudentSubmissionHistory {
  id: string
  assignmentId: string
  studentId: string
  latestAttemptNumber: number
  /** 逻辑提交版本 —— 下一次提交要回传的 expected_submission_version。 */
  version: number
  attempts: StudentAttempt[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
  createdAt: string
  updatedAtRaw: string
}

export interface Page<T> {
  items: T[]
  limit: number
  offset: number
}

export interface ManagedSubmissionListItem {
  submissionId: string
  studentId: string
  studentUsername: string
  submissionVersion: number
  latestAttemptNumber: number
  latestAttemptId: string
  latestSubmittedAt: string
  latestAttemptStatus: AttemptStatus
  score: string | null
  gradePublished: boolean
  attachmentCount: number
}

export interface ManagedSubmissionList {
  items: ManagedSubmissionListItem[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
}

export interface ManagedSubmissionHistory {
  id: string
  assignmentId: string
  studentId: string
  latestAttemptNumber: number
  version: number
  attempts: ManagedAttempt[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
  createdAt: string
  updatedAtRaw: string
}

export interface ManagedAttemptDetail {
  submission: {
    id: string
    assignmentId: string
    studentId: string
    latestAttemptNumber: number
    /** 逻辑提交版本。 */
    version: number
  }
  attempt: ManagedAttempt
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

function readRequiredBool(record: Record<string, unknown>, key: string, where: string): boolean {
  const value = readStrictOptionalBool(record, key, where)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function readCount(record: Record<string, unknown>, key: string, where: string): number {
  // Go 的 int64 在 JSON 里是数字；不接受字符串以免悄悄容错。
  const value = record[key]
  if (typeof value !== 'number' || !Number.isFinite(value) || !Number.isInteger(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function parseAttachment(input: unknown): SubmissionAttachment {
  const record = expectObject(input, 'attachment')
  return {
    id: readRequired(record, 'id', 'attachment'),
    attemptId: readRequired(record, 'attempt_id', 'attachment'),
    originalFilename: readRequired(record, 'original_filename', 'attachment'),
    contentType: readRequired(record, 'content_type', 'attachment'),
    sizeBytes: readCount(record, 'size_bytes', 'attachment'),
    sha256: readRequired(record, 'sha256', 'attachment'),
    createdAt: readRequired(record, 'created_at', 'attachment'),
  }
}

function parseAttachments(record: Record<string, unknown>): SubmissionAttachment[] {
  return readArray(record, 'attachments', 'attempt').map(parseAttachment)
}

export function parseAssignment(input: unknown): Assignment {
  const record = expectObject(input, 'assignment')
  return {
    id: readRequired(record, 'id', 'assignment'),
    courseId: readRequired(record, 'course_id', 'assignment'),
    creatorId: readRequired(record, 'creator_id', 'assignment'),
    title: readRequired(record, 'title', 'assignment'),
    description: readStrictOptionalString(record, 'description', 'assignment'),
    status: readEnum(record, 'status', ASSIGNMENT_STATUSES, 'assignment'),
    dueAt: readStrictOptionalString(record, 'due_at', 'assignment'),
    maxScore: readStrictOptionalString(record, 'max_score', 'assignment'),
    version: readRequiredInt(record, 'version', 'assignment'),
    createdAt: readRequired(record, 'created_at', 'assignment'),
    updatedAtRaw: readRequired(record, 'updated_at', 'assignment'),
  }
}

function parseAttemptCore(record: Record<string, unknown>, where: string) {
  return {
    id: readRequired(record, 'id', where),
    submissionId: readRequired(record, 'submission_id', where),
    attemptNumber: readRequiredInt(record, 'attempt_number', where),
    content: readStrictOptionalString(record, 'content', where),
    status: readEnum(record, 'status', ATTEMPT_STATUSES, where),
    submittedAt: readRequired(record, 'submitted_at', where),
    version: readRequiredInt(record, 'version', where),
    attachments: parseAttachments(record),
    createdAt: readRequired(record, 'created_at', where),
    updatedAtRaw: readRequired(record, 'updated_at', where),
  }
}

export function parseStudentAttempt(input: unknown): StudentAttempt {
  const record = expectObject(input, 'student_attempt')
  return {
    ...parseAttemptCore(record, 'student_attempt'),
    // 省略即「未发布」：这里读到 null 就代表学生看不到成绩，不是 0 分。
    score: readStrictOptionalString(record, 'score', 'student_attempt'),
    feedback: readStrictOptionalString(record, 'feedback', 'student_attempt'),
    gradedAt: readStrictOptionalString(record, 'graded_at', 'student_attempt'),
    gradePublishedAt: readStrictOptionalString(record, 'grade_published_at', 'student_attempt'),
  }
}

export function parseManagedAttempt(input: unknown): ManagedAttempt {
  const record = expectObject(input, 'managed_attempt')
  return {
    ...parseAttemptCore(record, 'managed_attempt'),
    score: readStrictOptionalString(record, 'score', 'managed_attempt'),
    feedback: readStrictOptionalString(record, 'feedback', 'managed_attempt'),
    gradedBy: readStrictOptionalString(record, 'graded_by', 'managed_attempt'),
    gradedAt: readStrictOptionalString(record, 'graded_at', 'managed_attempt'),
    gradePublishedAt: readStrictOptionalString(record, 'grade_published_at', 'managed_attempt'),
  }
}

export function parseSubmissionResult(input: unknown): SubmissionResult {
  const record = expectObject(input, 'submission')
  const attempt = expectObject(record['attempt'], 'submission.attempt')
  return {
    id: readRequired(record, 'id', 'submission'),
    assignmentId: readRequired(record, 'assignment_id', 'submission'),
    studentId: readRequired(record, 'student_id', 'submission'),
    requestId: readRequired(record, 'request_id', 'submission'),
    replayed: readRequiredBool(record, 'replayed', 'submission'),
    latestAttemptNumber: readRequiredInt(record, 'latest_attempt_number', 'submission'),
    version: readRequiredInt(record, 'version', 'submission'),
    attempt: {
      ...parseAttemptCore(attempt, 'submission.attempt'),
    },
    createdAt: readRequired(record, 'created_at', 'submission'),
    updatedAtRaw: readRequired(record, 'updated_at', 'submission'),
  }
}

export function parseStudentSubmissionHistory(input: unknown): StudentSubmissionHistory {
  const record = expectObject(input, 'student_history')
  return {
    id: readRequired(record, 'id', 'student_history'),
    assignmentId: readRequired(record, 'assignment_id', 'student_history'),
    studentId: readRequired(record, 'student_id', 'student_history'),
    latestAttemptNumber: readRequiredInt(record, 'latest_attempt_number', 'student_history'),
    version: readRequiredInt(record, 'version', 'student_history'),
    attempts: readArray(record, 'attempts', 'student_history').map(parseStudentAttempt),
    limit: readRequiredInt(record, 'limit', 'student_history'),
    offset: readRequiredInt(record, 'offset', 'student_history'),
    total: readCount(record, 'total', 'student_history'),
    hasMore: readRequiredBool(record, 'has_more', 'student_history'),
    createdAt: readRequired(record, 'created_at', 'student_history'),
    updatedAtRaw: readRequired(record, 'updated_at', 'student_history'),
  }
}

export function parseManagedSubmissionList(input: unknown): ManagedSubmissionList {
  const record = expectObject(input, 'managed_list')
  const items = readArray(record, 'items', 'managed_list').map((raw) => {
    const item = expectObject(raw, 'managed_list_item')
    return {
      submissionId: readRequired(item, 'submission_id', 'managed_list_item'),
      studentId: readRequired(item, 'student_id', 'managed_list_item'),
      studentUsername: readRequired(item, 'student_username', 'managed_list_item'),
      submissionVersion: readRequiredInt(item, 'submission_version', 'managed_list_item'),
      latestAttemptNumber: readRequiredInt(item, 'latest_attempt_number', 'managed_list_item'),
      latestAttemptId: readRequired(item, 'latest_attempt_id', 'managed_list_item'),
      latestSubmittedAt: readRequired(item, 'latest_submitted_at', 'managed_list_item'),
      latestAttemptStatus: readEnum(
        item,
        'latest_attempt_status',
        ATTEMPT_STATUSES,
        'managed_list_item',
      ),
      score: readStrictOptionalString(item, 'score', 'managed_list_item'),
      gradePublished: readRequiredBool(item, 'grade_published', 'managed_list_item'),
      attachmentCount: readRequiredInt(item, 'attachment_count', 'managed_list_item'),
    }
  })
  return {
    items,
    limit: readRequiredInt(record, 'limit', 'managed_list'),
    offset: readRequiredInt(record, 'offset', 'managed_list'),
    total: readCount(record, 'total', 'managed_list'),
    hasMore: readRequiredBool(record, 'has_more', 'managed_list'),
  }
}

export function parseManagedSubmissionHistory(input: unknown): ManagedSubmissionHistory {
  const record = expectObject(input, 'managed_history')
  return {
    id: readRequired(record, 'id', 'managed_history'),
    assignmentId: readRequired(record, 'assignment_id', 'managed_history'),
    studentId: readRequired(record, 'student_id', 'managed_history'),
    latestAttemptNumber: readRequiredInt(record, 'latest_attempt_number', 'managed_history'),
    version: readRequiredInt(record, 'version', 'managed_history'),
    attempts: readArray(record, 'attempts', 'managed_history').map(parseManagedAttempt),
    limit: readRequiredInt(record, 'limit', 'managed_history'),
    offset: readRequiredInt(record, 'offset', 'managed_history'),
    total: readCount(record, 'total', 'managed_history'),
    hasMore: readRequiredBool(record, 'has_more', 'managed_history'),
    createdAt: readRequired(record, 'created_at', 'managed_history'),
    updatedAtRaw: readRequired(record, 'updated_at', 'managed_history'),
  }
}

export function parseManagedAttemptDetail(input: unknown): ManagedAttemptDetail {
  const record = expectObject(input, 'attempt_detail')
  const submission = expectObject(record['submission'], 'attempt_detail.submission')
  return {
    submission: {
      id: readRequired(submission, 'id', 'attempt_detail.submission'),
      assignmentId: readRequired(submission, 'assignment_id', 'attempt_detail.submission'),
      studentId: readRequired(submission, 'student_id', 'attempt_detail.submission'),
      latestAttemptNumber: readRequiredInt(
        submission,
        'latest_attempt_number',
        'attempt_detail.submission',
      ),
      version: readRequiredInt(submission, 'version', 'attempt_detail.submission'),
    },
    attempt: parseManagedAttempt(record['attempt']),
  }
}

/** 发布成绩的回执：`published_count` 是数字，**0 是合法成功**。 */
export function parsePublishResult(input: unknown): { publishedCount: number } {
  const record = expectObject(input, 'publish_result')
  return { publishedCount: readCount(record, 'published_count', 'publish_result') }
}

/** 课程内作业列表：`{items, limit, offset}`，没有 total / has_more。 */
export function parseCourseAssignmentPage(input: unknown): Page<Assignment> {
  const record = expectObject(input, 'assignment_page')
  return {
    items: readArray(record, 'items', 'assignment_page').map(parseAssignment),
    limit: readRequiredInt(record, 'limit', 'assignment_page'),
    offset: readRequiredInt(record, 'offset', 'assignment_page'),
  }
}
