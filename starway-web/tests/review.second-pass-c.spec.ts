import { describe, expect, it, vi } from 'vitest'

// 从批次 C 第二次复核（.claude/frontend-batch-c-review-20261016）迁入的五类续段用例。
// 全部使用合成 fetch 与可控 Promise：不登录、不连数据库、不碰对象存储。
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createRouter, createMemoryHistory } from 'vue-router'
import TeachingAssignmentView from '@/views/TeachingAssignmentView.vue'
import TeachingCourseView from '@/views/TeachingCourseView.vue'
import CourseLearnView from '@/views/CourseLearnView.vue'
import AssignmentDetailView from '@/views/AssignmentDetailView.vue'
import { sessionKey } from '@/auth/useSession'
import { httpDownload } from '@/api/http'
import {
  courseHarness,
  assignment,
  course,
  lesson,
  lessonList,
  lessonProgress,
  managedList,
  managedListItem,
  managedAttempt,
  submissionHistory,
  attemptDetail,
  submissionResult,
  submissionAttempt,
  studentHistory,
  ASSIGNMENT_ID,
  COURSE_ID,
  LESSON_ID,
  SUBMISSION_ID,
  ATTEMPT_ID,
} from './helpers/courseFixtures'
import { jsonResponse, errorResponse, createDeferred } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'

/** 读输入框当前值：`.element` 是 VueNode<Element>，按正式类型收窄而不是用 any。 */
function inputValue(
  wrapper: { find: (selector: string) => { element: unknown } },
  selector: string,
): string {
  const node = wrapper.find(selector).element
  return node instanceof HTMLInputElement ? node.value : ''
}

function textareaValue(
  wrapper: { find: (selector: string) => { element: unknown } },
  selector: string,
): string {
  const node = wrapper.find(selector).element
  return node instanceof HTMLTextAreaElement ? node.value : ''
}

const ASSIGNMENT = `/api/v1/assignments/${ASSIGNMENT_ID}`
const COURSE = `/api/v1/courses/${COURSE_ID}`
const LESSON_B = '11111111-1111-4111-8111-111111111119'

async function view(
  component: unknown,
  role: 'student' | 'teacher',
  path: string,
  routes: Record<string, StubHandler>,
) {
  const { session, stub } = await courseHarness(role, routes)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path, component: component as never }],
  })
  await router.push(path.replace(':assignmentId', ASSIGNMENT_ID).replace(':courseId', COURSE_ID))
  await router.isReady()
  const wrapper = mount(component as never, {
    global: { plugins: [ElementPlus, router], provide: { [sessionKey as symbol]: session } },
  })
  await flushPromises()
  return { wrapper, stub, session }
}

function learningRoutes(first: StubHandler, second: StubHandler) {
  return {
    [`${COURSE}/assignments`]: () => jsonResponse({ items: [], limit: 20, offset: 0 }),
    [`${COURSE}/lessons`]: () =>
      jsonResponse(
        lessonList([
          lesson({ title: 'LESSON-A' }),
          lesson({ id: LESSON_B, title: 'LESSON-B', position: 2 }),
        ]),
      ),
    [COURSE]: () => jsonResponse(course({ status: 'published' })),
    [`/api/v1/lessons/${LESSON_ID}/progress`]: first,
    [`/api/v1/lessons/${LESSON_B}/progress`]: second,
  }
}

describe('批次 C 第二次复核：五类续段', () => {
  it('C2: switching from a pending save leaves the new lesson usable after the old receipt settles', async () => {
    const delayed = createDeferred<StubResponse>()
    const { wrapper } = await view(
      CourseLearnView,
      'student',
      '/app/my-courses/:courseId',
      learningRoutes(
        (c) =>
          c.method === 'PUT'
            ? delayed.promise
            : jsonResponse(lessonProgress({ progress_seconds: 10 })),
        () => jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 20 })),
      ),
    )
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    delayed.resolve(jsonResponse(lessonProgress({ progress_seconds: 99 })))
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 300"]')).toBe('20')
    expect(
      wrapper
        .findAll('button')
        .find((b) => b.text() === '保存进度')!
        .attributes('disabled'),
    ).toBeUndefined()
  })

  it('C2: a newly selected lesson cannot submit the previous lesson progress before its own read resolves', async () => {
    const delayed = createDeferred<StubResponse>()
    const { wrapper, stub } = await view(
      CourseLearnView,
      'student',
      '/app/my-courses/:courseId',
      learningRoutes(
        () => jsonResponse(lessonProgress({ progress_seconds: 10 })),
        (c) =>
          c.method === 'GET'
            ? delayed.promise
            : jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 10 })),
      ),
    )
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    const writesBeforeAuthority = stub.calls.filter(
      (c) => c.method === 'PUT' && c.url.includes(LESSON_B),
    )
    delayed.resolve(jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 20 })))
    await flushPromises()
    expect(writesBeforeAuthority).toHaveLength(0)
  })

  it('C2: after discarding student A late grade receipt, student B grade button must not stay permanently pending', async () => {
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
        [`/api/v1/submission-attempts/${ATTEMPT_ID}`]: (c) =>
          c.method === 'PUT' ? delayed.promise : jsonResponse(attemptDetail({ score: '10.00' })),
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
    delayed.resolve(jsonResponse(attemptDetail({ score: '88.00', status: 'graded', version: 2 })))
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 85.5"]')).toBe('20.00')
    expect(
      wrapper
        .findAll('button')
        .find((b) => b.text() === '保存评分')!
        .attributes('disabled'),
    ).toBeUndefined()
  })

  it('C3: explicit latest-server reload actually fetches a newer version instead of reinstalling stale cached data', async () => {
    let gets = 0
    const { wrapper } = await view(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions`]: () => jsonResponse(managedList([])),
        [ASSIGNMENT]: (c) => {
          if (c.method === 'PATCH') return errorResponse(409, 'assignment_update_conflict')
          gets += 1
          return jsonResponse(
            assignment({ title: gets === 1 ? 'SERVER-OLD' : 'SERVER-NEW', version: gets }),
          )
        },
      },
    )
    await wrapper.findAll('input')[0]!.setValue('MY-DRAFT')
    await wrapper.findAll('form')[0]!.trigger('submit')
    await flushPromises()
    expect(inputValue(wrapper, 'input')).toBe('MY-DRAFT')
    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('用服务端最新版本覆盖表单'))!
      .trigger('click')
    await flushPromises()
    expect({ fetchedNew: gets >= 2, title: inputValue(wrapper, 'input') }).toEqual({
      fetchedNew: true,
      title: 'SERVER-NEW',
    })
  })

  it('C4: invalid nonempty deadline is rejected on create as well as edit', async () => {
    const { wrapper, stub } = await view(
      TeachingCourseView,
      'teacher',
      '/app/teaching/courses/:courseId',
      {
        [`${COURSE}/assignments`]: (c) =>
          c.method === 'POST'
            ? jsonResponse(assignment(), 201)
            : jsonResponse({ items: [], limit: 20, offset: 0 }),
        [`${COURSE}/lessons`]: () => jsonResponse(lessonList([])),
        [COURSE]: () => jsonResponse(course({ status: 'published' })),
      },
    )
    const form = wrapper.findAll('form').at(-1)!
    await form.findAll('input')[0]!.setValue('SYNTHETIC-NEW-ASSIGNMENT')
    await form.find('input[placeholder="2026-10-20T18:00"]').setValue('NOT-A-DATE')
    await form.trigger('submit')
    await flushPromises()
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url === `${COURSE}/assignments`),
    ).toHaveLength(0)
  })

  it('C6: expected length alone cannot turn a 200 API error JSON into a valid PDF attachment', async () => {
    const bytes = new TextEncoder().encode(
      '{"code":"internal_error","message":"synthetic failure"}',
    )
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    let accepted = false
    try {
      await httpDownload('/api/v1/submission-attachments/synthetic/download', {
        expected: { sizeBytes: bytes.length, contentType: 'application/pdf' },
      })
      accepted = true
    } catch {
      /* expected controlled rejection */
    }
    expect(accepted).toBe(false)
  })

  it('C5: a confirmed file submission clears its unchanged draft rather than retaining the already submitted file', async () => {
    let posted = 0
    let owner = ''
    let sentForm: FormData | null = null
    const { wrapper, session } = await view(
      AssignmentDetailView,
      'student',
      '/app/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions/mine`]: () =>
          posted === 0
            ? errorResponse(404, 'submission_not_found')
            : jsonResponse(studentHistory([submissionAttempt({ content: 'SUBMITTED-ANSWER' })])),
        [ASSIGNMENT]: (c) => {
          if (c.method === 'POST') {
            posted += 1
            return jsonResponse(
              submissionResult({
                request_id: sentForm!.get('request_id'),
                student_id: owner,
                attempt: submissionAttempt({ content: 'SUBMITTED-ANSWER' }),
              }),
              201,
            )
          }
          return jsonResponse(assignment({ status: 'published' }))
        },
      },
    )
    owner = session.state.user!.id
    const originalFetch = globalThis.fetch
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.body instanceof FormData) sentForm = init.body
      return originalFetch(input, init)
    })
    const fileInput = wrapper.find('input[type="file"]')
    Object.defineProperty(fileInput.element, 'files', {
      configurable: true,
      value: [new File(['synthetic file'], 'ALREADY-SUBMITTED.txt', { type: 'text/plain' })],
    })
    await fileInput.trigger('change')
    await wrapper.find('textarea').setValue('SUBMITTED-ANSWER')
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '提交作业')!
      .trigger('click')
    await flushPromises()
    expect(posted).toBe(1)
    expect(wrapper.text()).toContain('提交成功')
    expect({
      draft: textareaValue(wrapper, 'textarea'),
      selectedOldFileVisible: wrapper.text().includes('ALREADY-SUBMITTED.txt'),
    }).toEqual({ draft: '', selectedOldFileVisible: false })
  })

  it('control: a legitimate JSON file with matching authoritative metadata remains downloadable', async () => {
    const bytes = new TextEncoder().encode('{"synthetic":true}')
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    expect(
      (
        await httpDownload('/api/v1/submission-attachments/synthetic/download', {
          expected: { sizeBytes: bytes.length, contentType: 'application/json' },
        })
      ).byteLength,
    ).toBe(bytes.length)
  })

  it('control: without a resource switch, a successful progress save releases its own button', async () => {
    const { wrapper } = await view(
      CourseLearnView,
      'student',
      '/app/my-courses/:courseId',
      learningRoutes(
        () => jsonResponse(lessonProgress({ progress_seconds: 10 })),
        () => jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 20 })),
      ),
    )
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    expect(
      wrapper
        .findAll('button')
        .find((b) => b.text() === '保存进度')!
        .attributes('disabled'),
    ).toBeUndefined()
  })
})

describe('批次 C 第二次复核：同族对照与后续动作', () => {
  /** 学生提交页的「填表 → 附文件 → 提交」三步，供多条用例共用。 */
  async function submitPage(routes: Record<string, StubHandler>) {
    const { session, stub } = await courseHarness('student', routes)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/app/assignments/:assignmentId', component: AssignmentDetailView }],
    })
    await router.push(`/app/assignments/${ASSIGNMENT_ID}`)
    await router.isReady()
    const wrapper = mount(AssignmentDetailView, {
      global: { plugins: [ElementPlus, router], provide: { [sessionKey as symbol]: session } },
    })
    await flushPromises()
    return { wrapper, stub, session }
  }

  type SubmitWrapper = Awaited<ReturnType<typeof submitPage>>['wrapper']

  function attach(wrapper: SubmitWrapper, name: string): void {
    const input = wrapper.find('input[type="file"]')
    Object.defineProperty(input.element, 'files', {
      configurable: true,
      value: [new File(['synthetic'], name, { type: 'text/plain' })],
    })
    void input.trigger('change')
  }

  async function clickSubmit(wrapper: SubmitWrapper): Promise<void> {
    const button = wrapper.findAll('button').find((item) => /提交作业|再次提交/.test(item.text()))
    await button?.trigger('click')
    await flushPromises()
  }

  it('C2 对照：旧保存失败被丢弃后，新课时不被旧错误污染且仍可保存', async () => {
    const delayed = createDeferred<StubResponse>()
    const { wrapper, stub } = await view(
      CourseLearnView,
      'student',
      '/app/my-courses/:courseId',
      learningRoutes(
        (c) =>
          c.method === 'PUT'
            ? delayed.promise
            : jsonResponse(lessonProgress({ progress_seconds: 10 })),
        (c) =>
          c.method === 'PUT'
            ? jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 25 }))
            : jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 20 })),
      ),
    )
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    delayed.resolve(errorResponse(500, 'internal_error'))
    await flushPromises()

    expect(inputValue(wrapper, 'input[placeholder="例如 300"]')).toBe('20')
    expect(wrapper.text()).not.toContain('服务器内部错误')

    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PUT' && c.url.includes(LESSON_B))).toHaveLength(1)
    expect(wrapper.text()).toContain('进度已保存')
  })

  it('C2：旧回执结算不得清掉新课时刚开始的那次保存', async () => {
    const oldSave = createDeferred<StubResponse>()
    const newSave = createDeferred<StubResponse>()
    const { wrapper } = await view(
      CourseLearnView,
      'student',
      '/app/my-courses/:courseId',
      learningRoutes(
        (c) =>
          c.method === 'PUT'
            ? oldSave.promise
            : jsonResponse(lessonProgress({ progress_seconds: 10 })),
        (c) =>
          c.method === 'PUT'
            ? newSave.promise
            : jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 20 })),
      ),
    )
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()

    oldSave.resolve(jsonResponse(lessonProgress({ progress_seconds: 99 })))
    await flushPromises()
    const pendingButton = wrapper.findAll('button').find((b) => b.text() === '保存进度')!
    expect(pendingButton.attributes('disabled')).toBeDefined()

    newSave.resolve(jsonResponse(lessonProgress({ lesson_id: LESSON_B, progress_seconds: 30 })))
    await flushPromises()
    expect(
      wrapper
        .findAll('button')
        .find((b) => b.text() === '保存进度')!
        .attributes('disabled'),
    ).toBeUndefined()
  })

  it('C2：新课时自己的权威进度读取失败时，保存被拒绝且显示错误', async () => {
    const { wrapper, stub } = await view(
      CourseLearnView,
      'student',
      '/app/my-courses/:courseId',
      learningRoutes(
        () => jsonResponse(lessonProgress({ progress_seconds: 10 })),
        () => errorResponse(500, 'internal_error'),
      ),
    )
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PUT')).toHaveLength(0)
    expect(wrapper.text()).toContain('进度读取失败')
  })

  it('C5：纯附件提交成功后，已提交的文件也被清掉', async () => {
    let posted = 0
    let owner = ''
    let sentForm: FormData | null = null
    const { wrapper, session } = await submitPage({
      [`${ASSIGNMENT}/submissions/mine`]: () => errorResponse(404, 'submission_not_found'),
      [ASSIGNMENT]: (c) => {
        if (c.method === 'POST') {
          posted += 1
          return jsonResponse(
            submissionResult({
              request_id: sentForm!.get('request_id'),
              student_id: owner,
              attempt: submissionAttempt({ content: null }),
            }),
            201,
          )
        }
        return jsonResponse(assignment({ status: 'published' }))
      },
    })
    owner = session.state.user!.id
    const originalFetch = globalThis.fetch
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.body instanceof FormData) sentForm = init.body
      return originalFetch(input, init)
    })
    attach(wrapper, 'ONLY-FILE.txt')
    await clickSubmit(wrapper)
    expect(posted).toBe(1)
    expect(wrapper.text()).not.toContain('ONLY-FILE.txt')
    vi.unstubAllGlobals()
  })

  it('C5：结果未知后显式重放成功，也会清掉未被改动的草稿', async () => {
    let posted = 0
    let owner = ''
    let sentForm: FormData | null = null
    const { wrapper, session } = await submitPage({
      [`${ASSIGNMENT}/submissions/mine`]: () => errorResponse(404, 'submission_not_found'),
      [ASSIGNMENT]: (c) => {
        if (c.method === 'POST') {
          posted += 1
          if (posted === 1) {
            return errorResponse(503, 'submission_result_uncertain')
          }
          return jsonResponse(
            submissionResult({
              request_id: sentForm!.get('request_id'),
              student_id: owner,
              replayed: true,
              attempt: submissionAttempt({ content: 'REPLAYED-ANSWER' }),
            }),
            200,
          )
        }
        return jsonResponse(assignment({ status: 'published' }))
      },
    })
    owner = session.state.user!.id
    const originalFetch = globalThis.fetch
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.body instanceof FormData) sentForm = init.body
      return originalFetch(input, init)
    })
    await wrapper.find('textarea').setValue('REPLAYED-ANSWER')
    await clickSubmit(wrapper)
    expect(posted).toBe(1)
    expect(wrapper.text()).toContain('结果暂时无法确认')

    const replay = wrapper.findAll('button').find((b) => b.text().includes('重放'))
    await replay?.trigger('click')
    await flushPromises()
    expect(posted).toBe(2)
    expect(textareaValue(wrapper, 'textarea')).toBe('')
    vi.unstubAllGlobals()
  })

  it('C5：未知结果后用户改了草稿，重放仍用冻结事实，成功后保留新草稿', async () => {
    let posted = 0
    let owner = ''
    let sentForm: FormData | null = null
    const { wrapper, session } = await submitPage({
      [`${ASSIGNMENT}/submissions/mine`]: () => errorResponse(404, 'submission_not_found'),
      [ASSIGNMENT]: (c) => {
        if (c.method === 'POST') {
          posted += 1
          if (posted === 1) {
            return errorResponse(503, 'submission_result_uncertain')
          }
          return jsonResponse(
            submissionResult({
              request_id: sentForm!.get('request_id'),
              student_id: owner,
              replayed: true,
              attempt: submissionAttempt({ content: 'FIRST-ANSWER' }),
            }),
            200,
          )
        }
        return jsonResponse(assignment({ status: 'published' }))
      },
    })
    owner = session.state.user!.id
    const sentForms: FormData[] = []
    const originalFetch = globalThis.fetch
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.body instanceof FormData) {
        sentForms.push(init.body)
        sentForm = init.body
      }
      return originalFetch(input, init)
    })
    await wrapper.find('textarea').setValue('FIRST-ANSWER')
    await clickSubmit(wrapper)
    expect(posted).toBe(1)
    expect(wrapper.text()).toContain('结果暂时无法确认')

    // 未知之后用户继续编辑：改正文、换附件
    await wrapper.find('textarea').setValue('NEXT-ANSWER')
    attach(wrapper, 'NEXT-FILE.txt')

    const replay = wrapper.findAll('button').find((b) => b.text().includes('重放'))
    await replay?.trigger('click')
    await flushPromises()

    expect(posted).toBe(2)
    // 重放发出去的是**冻结**的正文与文件，不是用户刚改的草稿
    expect(sentForms[1]?.get('content')).toBe('FIRST-ANSWER')
    // 成功后新草稿必须保留，不能被「已提交」名义清掉
    expect(textareaValue(wrapper, 'textarea')).toBe('NEXT-ANSWER')
    expect(wrapper.text()).toContain('NEXT-FILE.txt')
    vi.unstubAllGlobals()
  })

  it('C6：权威类型就是 JSON 的源码附件，正文出现 code 字段也必须可下载', async () => {
    const bytes = new TextEncoder().encode(
      '{\n  "code": "synthetic-source-config",\n  "ok": true\n}',
    )
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    const result = await httpDownload('/api/v1/submission-attachments/synthetic/download', {
      expected: { sizeBytes: bytes.length, contentType: 'application/json' },
    })
    expect(result.byteLength).toBe(bytes.length)
    vi.unstubAllGlobals()
  })

  it('C6：登记 sha256 时按摘要核对——匹配接受、不匹配拒绝', async () => {
    const bytes = new TextEncoder().encode('{"synthetic":"digest"}')
    const digest = await globalThis.crypto.subtle.digest(
      'SHA-256',
      bytes.slice().buffer as ArrayBuffer,
    )
    const hex = [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, '0')).join('')
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    const good = await httpDownload('/x/download', {
      expected: { sizeBytes: bytes.length, contentType: 'application/json', sha256: hex },
    })
    expect(good.byteLength).toBe(bytes.length)

    await expect(
      httpDownload('/x/download', {
        expected: {
          sizeBytes: bytes.length,
          contentType: 'application/json',
          sha256: 'f'.repeat(64),
        },
      }),
    ).rejects.toBeDefined()
    vi.unstubAllGlobals()
  })
})
