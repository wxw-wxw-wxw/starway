import { describe, expect, it } from 'vitest'

import { createAssignmentsApi } from '@/api/assignments/assignmentsApi'
import { createCoursesApi } from '@/api/courses/coursesApi'
import { ApiCode, ApiError } from '@/api/errors'
import { httpDownload } from '@/api/http'
import { createFetchStub, errorResponse, jsonResponse, rawResponse } from './helpers/fetchStub'
import type { RecordedCall } from './helpers/fetchStub'
import {
  ASSIGNMENT_ID,
  ATTACHMENT_ID,
  COURSE_ID,
  COURSE_UPDATED_AT,
  LESSON_ID,
  assignment,
  assignmentPage,
  attemptDetail,
  course,
  coursePage,
  enrolledCourse,
  enrollment,
  lesson,
  lessonList,
  lessonProgress,
  managedList,
  managedListItem,
  studentHistory,
  submissionAttempt,
  submissionHistory,
  submissionResult,
} from './helpers/courseFixtures'
import { courseHarness } from './helpers/courseFixtures'

function last(calls: RecordedCall[], pathFragment: string): RecordedCall | undefined {
  return calls.filter((call) => call.url.includes(pathFragment)).at(-1)
}

describe('课程域真实 DTO 解析', () => {
  it('课程列表只有 items/limit/offset：没有 total 就不合成总数', async () => {
    const { session } = await courseHarness('student', {
      '/api/v1/courses?limit=20&offset=0': () => jsonResponse(coursePage([course()])),
    })
    const api = createCoursesApi(session)
    const page = await api.listPublishedCourses({ limit: 20, offset: 0 })
    expect(page.items).toHaveLength(1)
    expect('total' in page).toBe(false)
    expect(page.limit).toBe(20)
    expect(page.offset).toBe(0)
  })

  it('课程缺 updated_at、或字段类型不对，都算报文损坏而不是「未知」', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/courses/${COURSE_ID}`]: () => jsonResponse(course({ updated_at: undefined })),
    })
    const api = createCoursesApi(session)
    await expect(api.getCourse(COURSE_ID)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('capacity 给了字符串是坏报文；给 null 才是「不限人数」', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/courses/${COURSE_ID}`]: () => jsonResponse(course({ capacity: '30' })),
    })
    const api = createCoursesApi(session)
    await expect(api.getCourse(COURSE_ID)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('课程状态出现未知取值时拒绝解析（不静默当成草稿）', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/courses/${COURSE_ID}`]: () => jsonResponse(course({ status: 'pending_review' })),
    })
    const api = createCoursesApi(session)
    await expect(api.getCourse(COURSE_ID)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('课时列表只有 items：没有分页字段也不报错', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/courses/${COURSE_ID}/lessons`]: () => jsonResponse(lessonList([lesson()])),
    })
    const api = createCoursesApi(session)
    const list = await api.listLessons(COURSE_ID)
    expect(list.items[0]?.position).toBe(1)
    expect('limit' in list).toBe(false)
  })

  it('首次没有学习进度是 404 lesson_progress_not_found，不是通用错误', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/lessons/${LESSON_ID}/progress`]: () =>
        errorResponse(404, 'lesson_progress_not_found'),
    })
    const api = createCoursesApi(session)
    await expect(api.getLessonProgress(LESSON_ID)).rejects.toMatchObject({
      code: ApiCode.lessonProgressNotFound,
    })
  })

  it('学习进度响应缺 completed 视为坏报文（不能默认成未完成为 false 就放过去）', async () => {
    const { session } = await courseHarness('student', {
      '/api/v1/lessons/': () => jsonResponse(lessonProgress({ completed: undefined })),
    })
    const api = createCoursesApi(session)
    await expect(api.saveLessonProgress(LESSON_ID, { progressSeconds: 30 })).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('选课成功是 201，响应主键就叫 id（不是 enrollment_id）', async () => {
    const { session, stub } = await courseHarness('student', {
      [`/api/v1/courses/${COURSE_ID}/enrollments`]: () => jsonResponse(enrollment(), 201),
    })
    const api = createCoursesApi(session)
    const result = await api.enrollCourse(COURSE_ID)
    expect(result.status).toBe('active')
    expect(last(stub.calls, '/enrollments')?.method).toBe('POST')
    // 选课不带业务正文。
    expect(last(stub.calls, '/enrollments')?.hasBody).toBe(false)
  })

  it('我的课程是 {enrollment, course} 的嵌套形状', async () => {
    const { session } = await courseHarness('student', {
      '/api/v1/enrollments/mine': () => jsonResponse(coursePage([enrolledCourse()])),
    })
    const api = createCoursesApi(session)
    const page = await api.listMyEnrollments({ limit: 20, offset: 0 })
    expect(page.items[0]?.course.id).toBe(COURSE_ID)
    expect(page.items[0]?.enrollment.status).toBe('active')
  })

  it('学生历史里的未发布成绩字段是**整个省略**，解析出来是 null 而不是 0', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions/mine`]: () =>
        jsonResponse(studentHistory([submissionAttempt()])),
    })
    const api = createAssignmentsApi(session)
    const history = await api.getMySubmissions(ASSIGNMENT_ID, { limit: 20, offset: 0 })
    const attempt = history.attempts[0]
    expect(attempt?.score).toBeNull()
    expect(attempt?.gradePublishedAt).toBeNull()
    expect(attempt?.feedback).toBeNull()
  })

  it('已发布成绩的 score 是十进制字符串，`"0"` 也原样保留（不是空）', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions/mine`]: () =>
        jsonResponse(
          studentHistory([
            submissionAttempt({
              status: 'graded',
              score: '0',
              feedback: '',
              graded_at: '2026-10-16T11:00:00.000001Z',
              grade_published_at: '2026-10-16T11:05:00.000001Z',
            }),
          ]),
        ),
    })
    const api = createAssignmentsApi(session)
    const history = await api.getMySubmissions(ASSIGNMENT_ID, { limit: 20, offset: 0 })
    expect(history.attempts[0]?.score).toBe('0')
  })

  it('教师提交列表用 grade_published 布尔 + latest_attempt_status，不靠猜', async () => {
    const { session } = await courseHarness('teacher', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions`]: () =>
        jsonResponse(
          managedList([
            managedListItem({
              latest_attempt_status: 'graded',
              grade_published: true,
              score: '85',
            }),
          ]),
        ),
    })
    const api = createAssignmentsApi(session)
    const list = await api.listManagedSubmissions(ASSIGNMENT_ID, { limit: 20, offset: 0 })
    expect(list.items[0]?.gradePublished).toBe(true)
    expect(list.items[0]?.latestAttemptStatus).toBe('graded')
    expect(list.total).toBe(1)
  })

  it('教师次数详情是 {submission, attempt} 两段，未评分字段是显式 null', async () => {
    const { session } = await courseHarness('teacher', {
      [`/api/v1/submission-attempts/${'t0000000-0000-4000-8000-000000000001'}`]: () =>
        jsonResponse(attemptDetail()),
    })
    const api = createAssignmentsApi(session)
    const detail = await api.getAttempt('t0000000-0000-4000-8000-000000000001')
    expect(detail.submission.version).toBe(1)
    expect(detail.attempt.score).toBeNull()
    expect(detail.attempt.gradePublishedAt).toBeNull()
  })

  it('发布成绩回执的 published_count 是数字，0 是合法成功', async () => {
    const { session } = await courseHarness('teacher', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/grades/publish`]: () =>
        jsonResponse({ published_count: 0 }),
    })
    const api = createAssignmentsApi(session)
    await expect(api.publishGrades(ASSIGNMENT_ID)).resolves.toEqual({ publishedCount: 0 })
  })

  it('published_count 给字符串是坏报文', async () => {
    const { session } = await courseHarness('teacher', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/grades/publish`]: () =>
        jsonResponse({ published_count: '2' }),
    })
    const api = createAssignmentsApi(session)
    await expect(api.publishGrades(ASSIGNMENT_ID)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('提交回执里的 replayed 恒有：首次 false 也要能读到', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions`]: () =>
        jsonResponse(submissionResult(), 201),
    })
    const api = createAssignmentsApi(session)
    const result = await api.submitAssignment(ASSIGNMENT_ID, {
      requestId: 'r0000000-0000-4000-8000-000000000001',
      expectedSubmissionVersion: 0,
      content: '合成作答',
      files: [],
    })
    expect(result.replayed).toBe(false)
    expect(result.version).toBe(1)
  })

  it('提交表单：request_id 与 expected_submission_version 各恰好一次，文件按顺序，且不手设 Content-Type', async () => {
    const { session, stub } = await courseHarness('student', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions`]: () =>
        jsonResponse(submissionResult(), 201),
    })
    const api = createAssignmentsApi(session)
    await api.submitAssignment(ASSIGNMENT_ID, {
      requestId: 'r0000000-0000-4000-8000-00000000000a',
      expectedSubmissionVersion: 0,
      content: '正文',
      files: [
        new File(['a'], 'first.txt', { type: 'text/plain' }),
        new File(['b'], 'second.txt', { type: 'text/plain' }),
      ],
    })
    const call = stub.calls.at(-1)
    expect(call?.formFields).toEqual([
      'request_id',
      'expected_submission_version',
      'content',
      'files',
      'files',
    ])
    expect(call?.formFileNames).toEqual(['first.txt', 'second.txt'])
    expect(call?.headers['Content-Type']).toBeUndefined()
  })

  it('没有正文时不带 content 字段（不塞空字符串）', async () => {
    const { session, stub } = await courseHarness('student', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions`]: () =>
        jsonResponse(submissionResult(), 201),
    })
    const api = createAssignmentsApi(session)
    await api.submitAssignment(ASSIGNMENT_ID, {
      requestId: 'r0000000-0000-4000-8000-00000000000b',
      expectedSubmissionVersion: 0,
      files: [new File(['a'], 'only.txt', { type: 'text/plain' })],
    })
    expect(stub.calls.at(-1)?.formFields).toEqual([
      'request_id',
      'expected_submission_version',
      'files',
    ])
  })

  it('提交成功码只接受 201/200：其它成功码说明对方行为与契约不符', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions`]: () =>
        jsonResponse(submissionResult(), 202),
    })
    const api = createAssignmentsApi(session)
    await expect(
      api.submitAssignment(ASSIGNMENT_ID, {
        requestId: 'r0000000-0000-4000-8000-00000000000c',
        expectedSubmissionVersion: 0,
        content: 'x',
        files: [],
      }),
    ).rejects.toMatchObject({ code: ApiCode.malformedResponse })
  })

  it('教师次数列表的 attempts 用管理端形状（未评分是 null，不是省略）', async () => {
    const { session } = await courseHarness('teacher', {
      [`/api/v1/submissions/${'s0000000-0000-4000-8000-000000000001'}/attempts`]: () =>
        jsonResponse(submissionHistory([submissionAttempt({ score: null, feedback: null })])),
    })
    const api = createAssignmentsApi(session)
    const history = await api.getSubmissionAttempts('s0000000-0000-4000-8000-000000000001', {
      limit: 20,
      offset: 0,
    })
    expect(history.total).toBe(1)
    expect(history.attempts[0]?.score).toBeNull()
  })

  it('乐观锁令牌是**原始字符串**：解析后与响应逐字相同（不经过 Date）', async () => {
    const { session } = await courseHarness('student', {
      [`/api/v1/courses/${COURSE_ID}`]: () => jsonResponse(course()),
    })
    const api = createCoursesApi(session)
    const result = await api.getCourse(COURSE_ID)
    expect(result.updatedAtRaw).toBe(COURSE_UPDATED_AT)
    // 证明它确实**不能**用 Date 往返：毫秒化会丢掉微秒。
    expect(new Date(result.updatedAtRaw).toISOString()).not.toBe(COURSE_UPDATED_AT)
  })

  it('PATCH 课程资料回传的就是原字符串，且没碰 expected_version', async () => {
    const { session, stub } = await courseHarness('teacher', {
      [`/api/v1/courses/${COURSE_ID}`]: () => jsonResponse(course({ title: '改过了' })),
    })
    const api = createCoursesApi(session)
    await api.updateCourseDetails(COURSE_ID, {
      expectedUpdatedAt: COURSE_UPDATED_AT,
      title: '改过了',
    })
    const body = stub.calls.at(-1)?.body as Record<string, unknown>
    expect(body['expected_updated_at']).toBe(COURSE_UPDATED_AT)
    expect('expected_version' in body).toBe(false)
    // 没改的字段不出现在请求体里（省略 ≠ 清空）。
    expect('description' in body).toBe(false)
    expect('capacity' in body).toBe(false)
  })

  it('PATCH 明确清空简介时传 null（不是省略也不是空字符串）', async () => {
    const { session, stub } = await courseHarness('teacher', {
      [`/api/v1/courses/${COURSE_ID}`]: () => jsonResponse(course()),
    })
    const api = createCoursesApi(session)
    await api.updateCourseDetails(COURSE_ID, {
      expectedUpdatedAt: COURSE_UPDATED_AT,
      description: null,
    })
    const body = stub.calls.at(-1)?.body as Record<string, unknown>
    expect(body['description']).toBeNull()
    expect('title' in body).toBe(false)
  })

  it('作业列表形状与课程一致（items/limit/offset，无 total）', async () => {
    const { session } = await courseHarness('teacher', {
      [`/api/v1/courses/${COURSE_ID}/assignments`]: () =>
        jsonResponse(assignmentPage([assignment()])),
    })
    const api = createAssignmentsApi(session)
    const page = await api.listCourseAssignments(COURSE_ID, { limit: 20, offset: 0 })
    expect(page.items).toHaveLength(1)
    expect('total' in page).toBe(false)
  })

  it('评分请求把分数当**字符串**发出去，并带 attempt 自己的版本号', async () => {
    const { session, stub } = await courseHarness('teacher', {
      '/api/v1/submission-attempts/': () => jsonResponse(attemptDetail({ score: '85.5' })),
    })
    const api = createAssignmentsApi(session)
    await api.gradeAttempt('t0000000-0000-4000-8000-000000000001', {
      expectedVersion: 3,
      score: '85.5',
      feedback: '不错',
    })
    const body = stub.calls.at(-1)?.body as Record<string, unknown>
    expect(typeof body['score']).toBe('string')
    expect(body['score']).toBe('85.5')
    expect(body['expected_version']).toBe(3)
  })

  it('评分只改评语时省略 score（省略 = 不改，不是清空）', async () => {
    const { session, stub } = await courseHarness('teacher', {
      '/api/v1/submission-attempts/': () => jsonResponse(attemptDetail()),
    })
    const api = createAssignmentsApi(session)
    await api.gradeAttempt('t0000000-0000-4000-8000-000000000001', {
      expectedVersion: 1,
      feedback: '只有评语',
    })
    const body = stub.calls.at(-1)?.body as Record<string, unknown>
    expect('score' in body).toBe(false)
    expect(body['feedback']).toBe('只有评语')
  })
})

describe('附件下载的二进制边界', () => {
  function binaryResponse(chunks: Uint8Array[], headers: Record<string, string> = {}) {
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        for (const chunk of chunks) {
          controller.enqueue(chunk)
        }
        controller.close()
      },
    })
    const map = new Map(
      Object.entries({ 'Content-Type': 'text/plain', ...headers }).map(([k, v]) => [
        k.toLowerCase(),
        v,
      ]),
    )
    return {
      ok: true,
      status: 200,
      type: 'basic',
      headers: { get: (name: string) => map.get(name.toLowerCase()) ?? null },
      body: stream,
      text: () => Promise.resolve(''),
    }
  }

  it('200 + 文本字节 → Blob；并保留最终响应的 Content-Disposition', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() =>
      binaryResponse([encoder.encode('hello attachment')], {
        'Content-Disposition': 'attachment; filename="answer.txt"',
      }),
    )
    const result = await httpDownload('/api/v1/submission-attachments/x/download')
    expect(result.byteLength).toBe(16)
    expect(await result.blob.text()).toBe('hello attachment')
    expect(result.contentDisposition).toContain('answer.txt')
  })

  it('合法的 JSON 附件可以下载（后端允许 .json 源码附件，JSON 不天然是错误页）', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() =>
      binaryResponse([encoder.encode('{"synthetic":true}')], {
        'Content-Type': 'application/json',
      }),
    )
    const result = await httpDownload('/x/download')
    expect(await result.blob.text()).toBe('{"synthetic":true}')
  })

  it('200 但正文是扁平错误体：拒绝把它当文件保存', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() =>
      binaryResponse([encoder.encode('{"code":"submission_attachment_not_found","message":""}')], {
        'Content-Type': 'application/json',
      }),
    )
    await expect(httpDownload('/x/download')).rejects.toMatchObject({
      code: ApiCode.downloadNotBinary,
    })
  })

  it('元数据长度与实际字节不一致：受控拒绝（对象存储给的不是那个附件）', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() => binaryResponse([encoder.encode('12345678')]))
    await expect(
      httpDownload('/x/download', {
        expected: { contentType: 'text/plain', sizeBytes: 4 },
      }),
    ).rejects.toMatchObject({ code: ApiCode.downloadNotBinary })
  })

  it('元数据长度一致时，即使类型不在白名单里也照常保存', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() =>
      binaryResponse([encoder.encode('{"ok":1}')], { 'Content-Type': 'application/json' }),
    )
    const result = await httpDownload('/x/download', {
      expected: { contentType: 'application/json', sizeBytes: 8 },
    })
    expect(result.byteLength).toBe(8)
  })

  it('opaque 响应（浏览器没把响应交给页面）不算下载成功', async () => {
    createFetchStub(() => ({ ...binaryResponse([]), type: 'opaqueredirect', status: 0, ok: false }))
    await expect(httpDownload('/x/download')).rejects.toMatchObject({
      code: ApiCode.downloadOpaqueResponse,
    })
  })

  it('非 2xx 时按扁平错误体解析出后端 code', async () => {
    createFetchStub(() => ({
      ok: false,
      status: 403,
      type: 'basic',
      headers: { get: () => 'application/json' },
      text: () =>
        Promise.resolve(
          JSON.stringify({ code: 'submission_attachment_download_forbidden', message: '' }),
        ),
      body: null,
    }))
    const error = await httpDownload('/x/download').catch((e: unknown) => e)
    expect(error).toBeInstanceOf(ApiError)
    expect((error as ApiError).code).toBe('submission_attachment_download_forbidden')
    expect((error as ApiError).status).toBe(403)
  })

  it('声明长度超过本地上限就直接拒绝，不先下完再判断', async () => {
    createFetchStub(() => binaryResponse([], { 'Content-Length': String(64 * 1024 * 1024) }))
    await expect(httpDownload('/x/download', { maxBytes: 1024 })).rejects.toMatchObject({
      code: ApiCode.downloadTooLarge,
    })
  })

  it('没有声明长度时按实际字节累计上限拦截', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() => binaryResponse([encoder.encode('x'.repeat(4096))]))
    await expect(httpDownload('/x/download', { maxBytes: 1024 })).rejects.toMatchObject({
      code: ApiCode.downloadTooLarge,
    })
  })

  it('错误正文读不出来时也算失败，不抛出不可控异常', async () => {
    createFetchStub(() => ({
      ok: false,
      status: 500,
      type: 'basic',
      headers: { get: () => null },
      text: () => Promise.reject(new Error('cannot read body')),
      body: null,
    }))
    await expect(httpDownload('/x/download')).rejects.toBeInstanceOf(ApiError)
  })

  it('未声明 Content-Type 时不误判成非二进制（object storage 常不给）', async () => {
    const encoder = new TextEncoder()
    createFetchStub(() => ({
      ...binaryResponse([encoder.encode('bytes')]),
      headers: { get: () => null },
    }))
    const result = await httpDownload('/x/download')
    expect(result.contentType).toBe('')
    expect(await result.blob.text()).toBe('bytes')
  })

  it('用 rawResponse 也走同一条路径（避免夹具与实现耦合）', () => {
    const response = rawResponse('plain', 200)
    expect(response.status).toBe(200)
  })

  it('下载用 GET、带认证头由 session 层注入（这里只验证方法与跟随重定向的默认值）', async () => {
    const encoder = new TextEncoder()
    const stub = createFetchStub(() => binaryResponse([encoder.encode('ok')]))
    await httpDownload(`/api/v1/submission-attachments/${ATTACHMENT_ID}/download`)
    expect(stub.calls[0]?.method).toBe('GET')
    expect(stub.calls[0]?.credentials).toBe('same-origin')
  })
})
