import { describe, expect, it, vi } from 'vitest'

// 从批次 C 集中审查（.claude/frontend-batch-c-review-20261016）迁入的八类集成边界用例。
// 全部使用合成 fetch 与可控 Promise：不登录、不连数据库、不碰对象存储。
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createRouter, createMemoryHistory } from 'vue-router'
import AssignmentDetailView from '@/views/AssignmentDetailView.vue'
import TeachingAssignmentView from '@/views/TeachingAssignmentView.vue'
import TeachingCourseView from '@/views/TeachingCourseView.vue'
import CourseLearnView from '@/views/CourseLearnView.vue'
import { sessionKey } from '@/auth/useSession'
import { createSubmissionIntentStore } from '@/submissions/intent'
import { parseSubmissionResult } from '@/api/assignments/parse'
import { httpDownload } from '@/api/http'
import {
  ASSIGNMENT_ID,
  COURSE_ID,
  LESSON_ID,
  SUBMISSION_ID,
  ATTEMPT_ID,
  courseHarness,
  assignment,
  course,
  lesson,
  lessonList,
  lessonProgress,
  studentHistory,
  submissionAttempt,
  submissionResult,
  managedList,
  managedListItem,
  managedAttempt,
  submissionHistory,
  attemptDetail,
} from './helpers/courseFixtures'
import { jsonResponse, errorResponse, createDeferred } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'

const ASSIGNMENT = `/api/v1/assignments/${ASSIGNMENT_ID}`
const COURSE = `/api/v1/courses/${COURSE_ID}`
const LESSON_B = '11111111-1111-4111-8111-111111111119'
const ASSIGNMENT_B = '11111111-1111-4111-8111-111111111118'

async function view(
  component: unknown,
  role: 'student' | 'teacher',
  path: string,
  routes: Record<string, StubHandler>,
  throughRouter = false,
) {
  const { session, stub } = await courseHarness(role, routes)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path, component: component as never }],
  })
  await router.push(path.replace(':assignmentId', ASSIGNMENT_ID).replace(':courseId', COURSE_ID))
  await router.isReady()
  const wrapper = mount((throughRouter ? { template: '<router-view />' } : component) as never, {
    global: { plugins: [ElementPlus, router], provide: { [sessionKey as symbol]: session } },
  })
  await flushPromises()
  return { wrapper, router, session, stub }
}

/**
 * 读输入框的当前值。`wrapper.find(...).element` 的类型是 `VueNode<Element>`（含文本节点），
 * 所以按正式类型收窄，而不是用 any 绕过去。
 */
function inputValue(
  wrapper: { find: (selector: string) => { element: unknown } },
  selector: string,
): string {
  const node = wrapper.find(selector).element
  return node instanceof HTMLInputElement ? node.value : ''
}

function teacherRoutes(handler?: StubHandler) {
  return {
    [`${ASSIGNMENT}/submissions`]: () =>
      jsonResponse({ items: [], limit: 20, offset: 0, total: 0, has_more: false }),
    [ASSIGNMENT]: handler ?? (() => jsonResponse(assignment({ status: 'draft' }))),
  }
}

describe('批次 C 集中审查：八类集成边界', () => {
  it('C1: parameter-only route change loads the new assignment, not old data under a new URL', async () => {
    const { wrapper, router, stub } = await view(
      AssignmentDetailView,
      'student',
      '/app/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions/mine`]: () => errorResponse(404, 'submission_not_found'),
        [`/api/v1/assignments/${ASSIGNMENT_B}/submissions/mine`]: () =>
          errorResponse(404, 'submission_not_found'),
        [`/api/v1/assignments/${ASSIGNMENT_B}`]: () =>
          jsonResponse(
            assignment({ id: ASSIGNMENT_B, title: 'NEW-ASSIGNMENT-B', status: 'published' }),
          ),
        [ASSIGNMENT]: () =>
          jsonResponse(assignment({ title: 'OLD-ASSIGNMENT-A', status: 'published' })),
      },
      true,
    )
    expect(wrapper.text()).toContain('OLD-ASSIGNMENT-A')
    await router.push(`/app/assignments/${ASSIGNMENT_B}`)
    await flushPromises()
    expect({
      fetchedB: stub.calls.some(
        (c) => c.method === 'GET' && c.url === `/api/v1/assignments/${ASSIGNMENT_B}`,
      ),
      oldVisible: wrapper.text().includes('OLD-ASSIGNMENT-A'),
    }).toEqual({ fetchedB: true, oldVisible: false })
  })

  it('C2: delayed save of lesson A cannot replace already selected lesson B progress', async () => {
    const delayed = createDeferred<StubResponse>()
    const { wrapper } = await view(CourseLearnView, 'student', '/app/my-courses/:courseId', {
      [`${COURSE}/assignments`]: () => jsonResponse({ items: [], limit: 50, offset: 0 }),
      [`${COURSE}/lessons`]: () =>
        jsonResponse(
          lessonList([
            lesson({ title: 'LESSON-A' }),
            lesson({ id: LESSON_B, title: 'LESSON-B', position: 2 }),
          ]),
        ),
      [COURSE]: () => jsonResponse(course({ status: 'published' })),
      [`/api/v1/lessons/${LESSON_ID}/progress`]: (call) =>
        call.method === 'PUT'
          ? delayed.promise
          : jsonResponse(lessonProgress({ progress_seconds: 10 })),
      [`/api/v1/lessons/${LESSON_B}/progress`]: () =>
        jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 20 })),
    })
    const save = wrapper.findAll('button').find((b) => b.text() === '保存进度')!
    await save.trigger('click')
    await flushPromises()
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 300"]')).toBe('20')
    delayed.resolve(jsonResponse(lessonProgress({ progress_seconds: 99 })))
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 300"]')).toBe('20')
  })

  it('C3: automatic conflict read must not erase the assignment edit draft', async () => {
    let gets = 0
    const { wrapper } = await view(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      teacherRoutes((call) => {
        if (call.method === 'PATCH') return errorResponse(409, 'assignment_update_conflict')
        gets += 1
        return jsonResponse(
          assignment({ title: gets === 1 ? 'SERVER-ORIGINAL' : 'SERVER-NEWER', version: gets }),
        )
      }),
    )
    await wrapper.findAll('input')[0]!.setValue('MY-UNSAVED-DRAFT')
    await wrapper.findAll('form')[0]!.trigger('submit')
    await flushPromises()
    expect(wrapper.findAll('input')[0]!.element.value).toBe('MY-UNSAVED-DRAFT')
  })

  it('C2: delayed grade receipt for student A must not replace student B detail and form', async () => {
    const subB = '11111111-1111-4111-8111-111111111117'
    const attemptB = '11111111-1111-4111-8111-111111111116'
    const delayed = createDeferred<StubResponse>()
    const { wrapper } = await view(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions`]: () =>
          jsonResponse(
            managedList([
              managedListItem(),
              managedListItem({
                submission_id: subB,
                latest_attempt_id: attemptB,
                student_username: 'synthetic-student-B',
              }),
            ]),
          ),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100.00' })),
        [`/api/v1/submissions/${SUBMISSION_ID}/attempts`]: () =>
          jsonResponse(submissionHistory([managedAttempt()])),
        [`/api/v1/submissions/${subB}/attempts`]: () =>
          jsonResponse(
            submissionHistory([managedAttempt({ id: attemptB, submission_id: subB })], {
              id: subB,
            }),
          ),
        [`/api/v1/submission-attempts/${ATTEMPT_ID}`]: (call) =>
          call.method === 'PUT' ? delayed.promise : jsonResponse(attemptDetail({ score: '10.00' })),
        [`/api/v1/submission-attempts/${attemptB}`]: () => {
          const value = attemptDetail({ id: attemptB, submission_id: subB, score: '20.00' })
          value.submission = { ...(value.submission as Record<string, unknown>), id: subB }
          return jsonResponse(value)
        },
      },
    )
    await wrapper
      .findAll('button')
      .filter((b) => b.text() === '查看次数')[0]!
      .trigger('click')
    await flushPromises()
    await wrapper.find('input[placeholder="例如 85.5"]').setValue('88.00')
    await wrapper.findAll('form').at(-1)!.trigger('submit')
    await flushPromises()
    await wrapper
      .findAll('button')
      .filter((b) => b.text() === '查看次数')[1]!
      .trigger('click')
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 85.5"]')).toBe('20.00')
    delayed.resolve(jsonResponse(attemptDetail({ score: '88.00', status: 'graded', version: 2 })))
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 85.5"]')).toBe('20.00')
  })

  it('C4: invalid nonempty deadline is rejected instead of silently clearing it with null', async () => {
    const { wrapper, stub } = await view(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      teacherRoutes((call) =>
        jsonResponse(
          assignment({
            due_at: '2026-12-01T09:12:34.123456Z',
            version: call.method === 'PATCH' ? 2 : 1,
          }),
        ),
      ),
    )
    await wrapper.findAll('input')[1]!.setValue('NOT-A-DATE')
    await wrapper.findAll('form')[0]!.trigger('submit')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(0)
  })

  it('C4: editing only the title must not truncate an unchanged deadline', async () => {
    const due = '2026-12-01T09:12:34.123456Z'
    const { wrapper, stub } = await view(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      teacherRoutes((call) =>
        jsonResponse(assignment({ due_at: due, version: call.method === 'PATCH' ? 2 : 1 })),
      ),
    )
    await wrapper.findAll('input')[0]!.setValue('NEW-TITLE-ONLY')
    await wrapper.findAll('form')[0]!.trigger('submit')
    await flushPromises()
    const call = stub.calls.find((c) => c.method === 'PATCH')!
    expect(call).toBeDefined()
    expect((call.body as Record<string, unknown>).due_at ?? due).toBe(due)
  })

  it('C5: mismatched successful request receipt cannot retire the pending submission', async () => {
    const { session } = await courseHarness('student')
    const store = createSubmissionIntentStore(
      session,
      {
        submitAssignment: async () =>
          parseSubmissionResult(
            submissionResult({
              request_id: '99999999-9999-4999-8999-999999999999',
              student_id: session.state.user!.id,
            }),
          ),
      },
      () => 'safe failure',
    )
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'synthetic answer',
      files: [],
      expectedSubmissionVersion: 0,
    })
    const id = store.state.intent!.requestId
    await store.submit()
    expect({
      confirmed: store.state.phase === 'succeeded',
      retained: store.state.intent?.requestId === id,
    }).toEqual({ confirmed: false, retained: true })
    store.dispose()
  })

  it('C5 control: a matching receipt completes the original submission', async () => {
    const { session } = await courseHarness('student')
    const store = createSubmissionIntentStore(
      session,
      {
        submitAssignment: async (assignmentId, intent) =>
          parseSubmissionResult(
            submissionResult({
              request_id: intent.requestId,
              assignment_id: assignmentId,
              student_id: session.state.user!.id,
            }),
          ),
      },
      () => 'safe failure',
    )
    store.prepare({
      assignmentId: ASSIGNMENT_ID,
      content: 'synthetic answer',
      files: [],
      expectedSubmissionVersion: 0,
    })
    await store.submit()
    expect(store.state.phase).toBe('succeeded')
    expect(store.state.intent).toBeNull()
    store.dispose()
  })

  it('C5: user can correct a definitively rejected submission without a page reload', async () => {
    let posted = 0
    const { wrapper } = await view(
      AssignmentDetailView,
      'student',
      '/app/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions/mine`]: () => errorResponse(404, 'submission_not_found'),
        [ASSIGNMENT]: (call) => {
          if (call.method === 'POST') {
            posted += 1
            return errorResponse(415, 'unsupported_submission_file_type')
          }
          return jsonResponse(assignment({ status: 'published' }))
        },
      },
    )
    await wrapper.find('textarea').setValue('FIRST-ANSWER')
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '提交作业')!
      .trigger('click')
    await flushPromises()
    expect(posted).toBe(1)
    await wrapper.find('textarea').setValue('CORRECTED-ANSWER')
    // A visible explicit release/recovery action is acceptable; unlike uncertain submissions,
    // a definite rejection must not leave the only enabled Submit button silently inert.
    const recovery = wrapper.findAll('button').find((b) => /修正|放弃|重新编辑/.test(b.text()))
    if (recovery) await recovery.trigger('click')
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '提交作业')!
      .trigger('click')
    await flushPromises()
    expect(posted).toBe(2)
  })

  it('C6: a legitimate JSON assignment attachment is downloadable', async () => {
    const bytes = new TextEncoder().encode('{"synthetic":true}')
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, {
            status: 200,
            headers: {
              'Content-Type': 'application/json',
              'Content-Disposition': 'attachment; filename="answer.json"',
            },
          }),
      ),
    )
    const result = await httpDownload('/api/v1/submission-attachments/synthetic/download')
    expect(result.byteLength).toBe(bytes.byteLength)
  })

  it('C6 control: a legitimate plain text attachment is downloadable', async () => {
    const bytes = new TextEncoder().encode('synthetic')
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () => new Response(bytes, { status: 200, headers: { 'Content-Type': 'text/plain' } }),
      ),
    )
    expect(
      (await httpDownload('/api/v1/submission-attachments/synthetic/download')).byteLength,
    ).toBe(bytes.byteLength)
  })

  it('C6: timeout settles even when the error body ignores abort', async () => {
    vi.useFakeTimers()
    const text = createDeferred<string>()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: false,
        status: 503,
        type: 'basic',
        headers: new Headers(),
        body: null,
        text: () => text.promise,
      })),
    )
    let done = false
    const pending = httpDownload('/api/v1/submission-attachments/synthetic/download', {
      timeoutMs: 20,
    }).then(
      () => {
        done = true
      },
      () => {
        done = true
      },
    )
    await Promise.resolve()
    await Promise.resolve()
    await vi.advanceTimersByTimeAsync(30)
    const atDeadline = done
    // Resolve after observing the failure so this probe never leaves an infinite task behind.
    text.resolve('{}')
    await pending
    vi.useRealTimers()
    expect(atDeadline).toBe(true)
  })

  it('C7: a nonfinal page of student attempts has a usable history page control', async () => {
    const attempts = Array.from({ length: 20 }, (_, i) =>
      submissionAttempt({ id: `synthetic-${21 - i}`, attempt_number: 21 - i }),
    )
    const { wrapper } = await view(
      AssignmentDetailView,
      'student',
      '/app/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions/mine`]: () =>
          jsonResponse(
            studentHistory(attempts, {
              total: 21,
              latest_attempt_number: 21,
              version: 21,
              has_more: true,
            }),
          ),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published' })),
      },
    )
    expect(wrapper.text()).toContain('共 21 次提交记录')
    expect(
      wrapper
        .findAll('button')
        .some((b) => /下一页|加载更多/.test(b.text()) && b.attributes('disabled') === undefined),
    ).toBe(true)
  })

  it('C8: irreversibly archiving from course detail requires explicit confirmation', async () => {
    const { wrapper, stub } = await view(
      TeachingCourseView,
      'teacher',
      '/app/teaching/courses/:courseId',
      {
        [`${COURSE}/assignments`]: () => jsonResponse({ items: [], limit: 50, offset: 0 }),
        [`${COURSE}/lessons`]: () => jsonResponse(lessonList([])),
        [COURSE]: (call) =>
          jsonResponse(course({ status: call.method === 'PATCH' ? 'archived' : 'published' })),
      },
    )
    const archive = wrapper.findAll('button').find((b) => b.text().includes('归档'))!
    expect(archive).toBeDefined()
    await archive.trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(0)
  })
})
