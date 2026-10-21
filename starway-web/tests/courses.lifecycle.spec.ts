import { describe, expect, it, vi } from 'vitest'

import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { sessionKey } from '@/auth/useSession'
import { createCoursesApi } from '@/api/courses/coursesApi'
import {
  MAX_SUBMISSION_FILES,
  MAX_SUBMISSION_FILE_BYTES,
  MAX_SUBMISSION_TOTAL_BYTES,
  acceptsSubmissions,
  allowedAssignmentTargets,
  canEditAssignment,
  isGradable,
} from '@/api/assignments/enums'
import { allowedCourseTargets, canCreateLesson, canEditCourseDetails } from '@/api/courses/enums'
import {
  validateMaxScore,
  validatePosition,
  validateScore,
  validateSubmissionContent,
  validateSubmissionFiles,
  validateSubmissionIsNotEmpty,
  validateTitle,
} from '@/api/courses/formRules'
import CourseSquareView from '@/views/CourseSquareView.vue'
import CourseLearnView from '@/views/CourseLearnView.vue'
import SafeVideoLink from '@/components/courses/SafeVideoLink.vue'
import { createResource } from '@/courses/resource'
import { createAttachmentDownloader } from '@/submissions/download'
import { createDeferred, jsonResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import {
  COURSE_ID,
  LESSON_ID,
  course,
  courseHarness,
  coursePage,
  enrolledCourse,
  lesson,
  lessonList,
  lessonProgress,
} from './helpers/courseFixtures'
import { mountApp } from './helpers/appHarness'
import {
  ADMIN_PROFILE,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  PATHS,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import { createFetchStub } from './helpers/fetchStub'

const COURSES = '/api/v1/courses'
const COURSE = `${COURSES}/${COURSE_ID}`
const LESSONS = `${COURSE}/lessons`
const MY_ENROLLMENTS = '/api/v1/enrollments/mine'

function errorStatus(status: number, code: string): StubResponse {
  return {
    ok: false,
    status,
    headers: { get: () => 'application/json' },
    text: () => Promise.resolve(JSON.stringify({ code, message: '' })),
    body: null,
  }
}

describe('页面级资源的归属与迟到结果', () => {
  it('作用域作废后，迟到的成功结果不落地', async () => {
    const { session } = await courseHarness('student')
    const deferred = createDeferred<string>()
    const resource = createResource(
      session,
      () => deferred.promise,
      () => '失败',
    )

    const loading = resource.load()
    resource.dispose()
    deferred.resolve('迟到的课程列表')
    await loading

    expect(resource.state.data).toBeNull()
    expect(resource.state.loaded).toBe(false)
  })

  it('换账号后结果被丢弃，但转圈会停（不会永远显示「加载中」）', async () => {
    const { session } = await courseHarness('student')
    const deferred = createDeferred<string>()
    const resource = createResource(
      session,
      () => deferred.promise,
      () => '失败',
    )

    const loading = resource.load()
    await session.logout().catch(() => undefined)
    deferred.resolve('旧账号的课程')
    await loading

    expect(resource.state.data).toBeNull()
    expect(resource.state.loading).toBe(false)
  })

  it('作用域作废后，迟到的失败也不写进错误态', async () => {
    const { session } = await courseHarness('student')
    const deferred = createDeferred<string>()
    const resource = createResource(
      session,
      () => deferred.promise,
      (error) => `失败：${String(error)}`,
    )

    const loading = resource.load()
    resource.dispose()
    deferred.reject(new Error('旧账号的 403'))
    await loading

    expect(resource.state.error).toBe('')
    expect(resource.state.loaded).toBe(false)
  })

  it('换账号（认证代次变化）后，旧作用域一样不落地', async () => {
    const { session } = await courseHarness('student')
    const deferred = createDeferred<string>()
    const resource = createResource(
      session,
      () => deferred.promise,
      () => '失败',
    )
    const loading = resource.load()

    await session.logout().catch(() => undefined)
    deferred.resolve('旧账号的数据')
    await loading

    expect(resource.state.data).toBeNull()
  })

  it('同一资源上后发的请求获胜：先发后到的旧响应不覆盖新状态', async () => {
    const { session } = await courseHarness('student')
    const first = createDeferred<string>()
    const second = createDeferred<string>()
    const queue = [first, second]
    const resource = createResource(
      session,
      () => {
        const next = queue.shift()
        return next === undefined ? Promise.resolve('没有更多') : next.promise
      },
      () => '失败',
    )

    const firstLoad = resource.load()
    const secondLoad = resource.load()
    second.resolve('第二次的结果')
    await secondLoad
    expect(resource.state.data).toBe('第二次的结果')

    // 第一次的响应现在才回来：必须被丢掉，而不是把新页面状态改回旧值。
    first.resolve('第一次的结果')
    await firstLoad
    expect(resource.state.data).toBe('第二次的结果')
  })

  it('资源被 dispose 之后 setData 不再改动状态', async () => {
    const { session } = await courseHarness('student')
    const resource = createResource(
      session,
      () => Promise.resolve('x'),
      () => '失败',
    )
    await resource.load()
    resource.setData('改了')
    expect(resource.state.data).toBe('改了')
    resource.dispose()
    resource.setData('再改')
    expect(resource.state.data).toBe('改了')
  })
})

describe('课程与作业的状态规则（前端守卫与后端一致）', () => {
  it('课程只允许 draft→published / draft→archived / published→archived', () => {
    expect(allowedCourseTargets('draft')).toEqual(['published', 'archived'])
    expect(allowedCourseTargets('published')).toEqual(['archived'])
    expect(allowedCourseTargets('archived')).toEqual([])
  })

  it('归档课程不能改资料、不能加课时', () => {
    expect(canEditCourseDetails('draft')).toBe(true)
    expect(canEditCourseDetails('published')).toBe(true)
    expect(canEditCourseDetails('archived')).toBe(false)
    expect(canCreateLesson('archived')).toBe(false)
  })

  it('作业只允许 draft→published→closed，且只有草稿能改内容', () => {
    expect(allowedAssignmentTargets('draft')).toEqual(['published'])
    expect(allowedAssignmentTargets('published')).toEqual(['closed'])
    expect(allowedAssignmentTargets('closed')).toEqual([])
    expect(canEditAssignment('draft')).toBe(true)
    expect(canEditAssignment('published')).toBe(false)
  })

  it('提交与评分只对已发布/已关闭的作业开放', () => {
    expect(acceptsSubmissions('draft')).toBe(false)
    expect(acceptsSubmissions('published')).toBe(true)
    expect(acceptsSubmissions('closed')).toBe(true)
    expect(isGradable('draft')).toBe(false)
    expect(isGradable('published')).toBe(true)
  })
})

describe('表单校验与不可信内容', () => {
  it('标题：空与超长都拦下', () => {
    expect(validateTitle('   ').ok).toBe(false)
    expect(validateTitle('a'.repeat(121)).ok).toBe(false)
    expect(validateTitle('正常标题').ok).toBe(true)
  })

  it('课时序号必须是正整数', () => {
    expect(validatePosition('0').ok).toBe(false)
    expect(validatePosition('1.5').ok).toBe(false)
    expect(validatePosition('3').ok).toBe(true)
  })

  it('满分：空是「不设满分」，0 不是合法满分', () => {
    expect(validateMaxScore('').ok).toBe(true)
    expect(validateMaxScore('0').ok).toBe(false)
    expect(validateMaxScore('100.00').ok).toBe(true)
    expect(validateMaxScore('1.234').ok).toBe(false)
  })

  it('分数：没设满分的作业不能给分；超出满分也拦下', () => {
    expect(validateScore('10', null).ok).toBe(false)
    expect(validateScore('120', '100').ok).toBe(false)
    expect(validateScore('0', '100').ok).toBe(true)
    expect(validateScore('', '100').ok).toBe(false)
    expect(validateScore('', null).ok).toBe(true)
  })

  it('提交正文按 Unicode 字符计，超长拦下', () => {
    expect(validateSubmissionContent('a'.repeat(100_000)).ok).toBe(true)
    expect(validateSubmissionContent('a'.repeat(100_001)).ok).toBe(false)
  })

  it('附件数量、单文件与总量上限都提前提示', () => {
    const file = (size: number, name = 'a.txt'): File => {
      const value = new File(['x'], name, { type: 'text/plain' })
      Object.defineProperty(value, 'size', { value: size })
      return value
    }
    const limits = {
      maxCount: MAX_SUBMISSION_FILES,
      maxFileBytes: MAX_SUBMISSION_FILE_BYTES,
      maxTotalBytes: MAX_SUBMISSION_TOTAL_BYTES,
    }
    expect(validateSubmissionFiles([file(10)], limits).ok).toBe(true)
    expect(validateSubmissionFiles([file(0)], limits).ok).toBe(false)
    expect(validateSubmissionFiles([file(21 * 1024 * 1024)], limits).ok).toBe(false)
    expect(
      validateSubmissionFiles(
        Array.from({ length: 6 }, (_, i) => file(10, `${i}.txt`)),
        limits,
      ).ok,
    ).toBe(false)
    expect(
      validateSubmissionFiles([file(60 * 1024 * 1024, 'a'), file(50 * 1024 * 1024, 'b')], limits)
        .ok,
    ).toBe(false)
  })

  it('正文与附件至少要有一个', () => {
    expect(validateSubmissionIsNotEmpty('  ', []).ok).toBe(false)
    expect(validateSubmissionIsNotEmpty('', [new File(['x'], 'a.txt')]).ok).toBe(true)
    expect(validateSubmissionIsNotEmpty('作答', []).ok).toBe(true)
  })

  it('危险视频地址不渲染成可点链接', () => {
    const wrapper = mount(SafeVideoLink, { props: { url: 'javascript:alert(1)' } })
    expect(wrapper.find('a').exists()).toBe(false)
    expect(wrapper.text()).toContain('不是可安全打开的')
  })

  it('http/https 视频地址渲染成外链，并带 noopener', () => {
    const wrapper = mount(SafeVideoLink, { props: { url: 'https://example.test/v.mp4' } })
    const anchor = wrapper.find('a')
    expect(anchor.exists()).toBe(true)
    expect(anchor.attributes('rel')).toContain('noopener')
    expect(anchor.attributes('target')).toBe('_blank')
  })

  it('页面里的课程标题按文本渲染：HTML 不会被当成标记执行', async () => {
    const { session } = await courseHarness('student', {
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
      [COURSES]: () =>
        jsonResponse(
          coursePage([course({ status: 'published', title: '<img src=x onerror=alert(1)>' })]),
        ),
    })
    const wrapper = mount(CourseSquareView, {
      global: { plugins: [ElementPlus], provide: { [sessionKey as symbol]: session } },
    })
    await flushPromises()
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.text()).toContain('<img src=x onerror=alert(1)>')
  })
})

describe('选课冲突的真实处理', () => {
  async function mountSquare(routes: Record<string, StubHandler>) {
    const { session, stub } = await courseHarness('student', routes)
    const wrapper = mount(CourseSquareView, {
      global: { plugins: [ElementPlus], provide: { [sessionKey as symbol]: session } },
    })
    await flushPromises()
    return { wrapper, stub }
  }

  it('重复选课不是故障：给出「已经选过」并标记已选课', async () => {
    const { wrapper, stub } = await mountSquare({
      [COURSES]: () => jsonResponse(coursePage([course({ status: 'published' })])),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
      [`${COURSE}/enrollments`]: () => errorStatus(409, 'enrollment_already_exists'),
    })
    const button = wrapper.findAll('button').find((item) => item.text().includes('选这门课'))
    await button?.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('已经选过这门课')
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.includes('/enrollments')),
    ).toHaveLength(1)
  })

  it('名额已满：显示服务端结论并重新读一次课程列表（不靠本地推算）', async () => {
    const { wrapper, stub } = await mountSquare({
      [COURSES]: () => jsonResponse(coursePage([course({ status: 'published' })])),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
      [`${COURSE}/enrollments`]: () => errorStatus(409, 'course_capacity_reached'),
    })
    const button = wrapper.findAll('button').find((item) => item.text().includes('选这门课'))
    await button?.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('名额已经满了')
    // 初始一次 + 冲突后一次。
    expect(
      stub.calls.filter((call) => call.method === 'GET' && call.url.includes(COURSES)),
    ).toHaveLength(2)
  })

  it('未开放选课：显示服务端结论', async () => {
    const { wrapper } = await mountSquare({
      [COURSES]: () => jsonResponse(coursePage([course({ status: 'published' })])),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
      [`${COURSE}/enrollments`]: () => errorStatus(409, 'course_not_open_for_enrollment'),
    })
    const button = wrapper.findAll('button').find((item) => item.text().includes('选这门课'))
    await button?.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('没有开放选课')
  })

  it('已经选过的课直接显示已选课，不再提供重复入口', async () => {
    const { wrapper } = await mountSquare({
      [COURSES]: () => jsonResponse(coursePage([course({ status: 'published' })])),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([enrolledCourse()])),
    })
    expect(wrapper.text()).toContain('已选课')
    expect(wrapper.findAll('button').some((item) => item.text().includes('选这门课'))).toBe(false)
  })
})

describe('学习进度：保存失败不假装成功', () => {
  async function mountLearn(routes: Record<string, StubHandler>) {
    const { session, stub } = await courseHarness('student', routes)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/app/my-courses/:courseId', component: CourseLearnView }],
    })
    await router.push(`/app/my-courses/${COURSE_ID}`)
    await router.isReady()
    const wrapper = mount(CourseLearnView, {
      global: { plugins: [ElementPlus, router], provide: { [sessionKey as symbol]: session } },
    })
    await flushPromises()
    return { wrapper, stub }
  }

  const baseRoutes = (progressHandler: StubHandler): Record<string, StubHandler> => ({
    [`${COURSE}/assignments`]: () => jsonResponse({ items: [], limit: 20, offset: 0 }),
    [LESSONS]: () => jsonResponse(lessonList([lesson({ duration_seconds: 600 })])),
    [`/api/v1/lessons/${LESSON_ID}/progress`]: progressHandler,
    [COURSE]: () => jsonResponse(course({ status: 'published' })),
  })

  it('首次没有进度记录时显示「尚无进度记录」，不报错', async () => {
    const { wrapper } = await mountLearn(
      baseRoutes(() => errorStatus(404, 'lesson_progress_not_found')),
    )
    expect(wrapper.text()).toContain('尚无进度记录')
  })

  it('保存失败时显示错误，绝不显示「已保存」', async () => {
    const { wrapper, stub } = await mountLearn(
      baseRoutes((call) =>
        call.method === 'PUT' ? errorStatus(500, 'internal_error') : jsonResponse(lessonProgress()),
      ),
    )
    const saveButton = wrapper.findAll('button').find((item) => item.text().includes('保存进度'))
    await saveButton?.trigger('click')
    await flushPromises()

    expect(wrapper.text()).not.toContain('已保存')
    expect(wrapper.text()).toContain('服务器内部错误')
    expect(stub.calls.some((call) => call.method === 'PUT')).toBe(true)
  })

  it('保存成功才显示已保存，并采纳服务端返回的进度', async () => {
    const { wrapper } = await mountLearn(
      baseRoutes((call) =>
        call.method === 'PUT'
          ? jsonResponse(lessonProgress({ progress_seconds: 300, completed: false }))
          : errorStatus(404, 'lesson_progress_not_found'),
      ),
    )
    const input = wrapper.find('input')
    await input.setValue('300')
    const saveButton = wrapper.findAll('button').find((item) => item.text().includes('保存进度'))
    await saveButton?.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('进度已保存')
    expect(wrapper.text()).toContain('300 秒')
  })

  it('标记载完成为完成时，把 completed 一起发出去', async () => {
    const { wrapper, stub } = await mountLearn(
      baseRoutes((call) =>
        call.method === 'PUT'
          ? jsonResponse(lessonProgress({ progress_seconds: 600, completed: true }))
          : errorStatus(404, 'lesson_progress_not_found'),
      ),
    )
    const button = wrapper.findAll('button').find((item) => item.text().includes('标记完成'))
    await button?.trigger('click')
    await flushPromises()

    const put = stub.calls.find((call) => call.method === 'PUT')
    expect((put?.body as Record<string, unknown>)['completed']).toBe(true)
    expect(wrapper.text()).toContain('已标记完成')
  })
})

describe('角色入口：手工改地址也进不去', () => {
  async function restore(profile: Record<string, unknown>, path: string) {
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse('restored-token'),
        [PATHS.me]: profileResponse(profile),
      }),
    )
    return await mountApp(path)
  }

  it('学生访问教师的教学管理被挡到 403', async () => {
    const { router } = await restore(STUDENT_PROFILE, '/app/teaching')
    expect(router.currentRoute.value.name).toBe('forbidden')
  })

  it('学生访问教师课程维护页被挡到 403', async () => {
    const { router } = await restore(STUDENT_PROFILE, `/app/teaching/courses/${COURSE_ID}`)
    expect(router.currentRoute.value.name).toBe('forbidden')
  })

  it('学生访问教师作业管理页被挡到 403', async () => {
    const { router } = await restore(STUDENT_PROFILE, '/app/teaching/assignments/whatever')
    expect(router.currentRoute.value.name).toBe('forbidden')
  })

  it('教师访问学生课程广场被挡到 403', async () => {
    const { router } = await restore(TEACHER_PROFILE, '/app/courses')
    expect(router.currentRoute.value.name).toBe('forbidden')
  })

  it('教师访问学生作业提交页被挡到 403', async () => {
    const { router } = await restore(TEACHER_PROFILE, '/app/assignments/whatever')
    expect(router.currentRoute.value.name).toBe('forbidden')
  })

  it('管理员访问课程与作业页面同样被挡（后端也不允许管理员建课）', async () => {
    const courses = await restore(ADMIN_PROFILE, '/app/courses')
    expect(courses.router.currentRoute.value.name).toBe('forbidden')
    const teaching = await restore(ADMIN_PROFILE, '/app/teaching')
    expect(teaching.router.currentRoute.value.name).toBe('forbidden')
  })

  it('学生自己的入口可以正常进入', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse('restored-token'),
        [PATHS.me]: profileResponse(STUDENT_PROFILE),
        [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
        [COURSES]: () => jsonResponse(coursePage([])),
      }),
    )
    const { router } = await mountApp('/app/courses')
    expect(router.currentRoute.value.name).toBe('app-course-square')
  })
})

describe('附件下载的归属与资源回收', () => {
  function binaryApi(chunks: Uint8Array[]) {
    return {
      downloadAttachment: () => {
        return Promise.resolve({
          blob: new Blob(chunks as BlobPart[], { type: 'text/plain' }),
          contentType: 'text/plain',
          contentDisposition: 'attachment; filename="answer.txt"',
          byteLength: chunks.reduce((sum, chunk) => sum + chunk.byteLength, 0),
        })
      },
    }
  }

  it('取回字节后生成临时 ObjectURL，并在触发保存后立刻回收', async () => {
    const { session } = await courseHarness('student')
    const createUrl = vi.fn(() => 'blob:starway-temp')
    const revokeUrl = vi.fn()
    vi.stubGlobal('URL', { ...URL, createObjectURL: createUrl, revokeObjectURL: revokeUrl })
    const downloader = createAttachmentDownloader(
      session,
      binaryApi([new TextEncoder().encode('bytes')]),
      () => '失败',
    )

    await downloader.download({ id: 'attachment-1', filename: 'answer.txt' })

    expect(createUrl).toHaveBeenCalledTimes(1)
    expect(revokeUrl).toHaveBeenCalledTimes(1)
    expect(downloader.state.error).toBe('')
    vi.unstubAllGlobals()
  })

  it('下载失败只写错误，不留任何 ObjectURL', async () => {
    const { session } = await courseHarness('student')
    const createUrl = vi.fn(() => 'blob:never')
    const revokeUrl = vi.fn()
    vi.stubGlobal('URL', { ...URL, createObjectURL: createUrl, revokeObjectURL: revokeUrl })
    const downloader = createAttachmentDownloader(
      session,
      { downloadAttachment: () => Promise.reject(new Error('storage 503')) },
      () => '存储暂时不可用',
    )

    await downloader.download({ id: 'attachment-1', filename: 'answer.txt' })

    expect(createUrl).not.toHaveBeenCalled()
    expect(downloader.state.error).toBe('存储暂时不可用')
    vi.unstubAllGlobals()
  })

  it('离页 dispose 之后不再发起新的下载', async () => {
    const { session } = await courseHarness('student')
    const downloader = createAttachmentDownloader(
      session,
      binaryApi([new TextEncoder().encode('bytes')]),
      () => '失败',
    )
    downloader.dispose()
    const blob = await downloader.fetchBlob({ id: 'attachment-1' })
    expect(blob).toBeNull()
  })

  it('同一时刻只允许一个下载在途（第二个直接返回 null）', async () => {
    const { session } = await courseHarness('student')
    const deferred = createDeferred<{
      blob: Blob
      contentType: string
      contentDisposition: string | null
      byteLength: number
    }>()
    const downloader = createAttachmentDownloader(
      session,
      { downloadAttachment: () => deferred.promise },
      () => '失败',
    )
    const first = downloader.fetchBlob({ id: 'a' })
    const second = await downloader.fetchBlob({ id: 'b' })
    expect(second).toBeNull()
    deferred.resolve({
      blob: new Blob(['x'], { type: 'text/plain' }),
      contentType: 'text/plain',
      contentDisposition: null,
      byteLength: 1,
    })
    expect(await first).not.toBeNull()
  })
})

describe('列表空态与组件挂载的最小对照', () => {
  it('没有已发布课程时显示空态，而不是错误', async () => {
    const { session } = await courseHarness('student', {
      [COURSES]: () => jsonResponse(coursePage([])),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
    })
    const wrapper = mount(CourseSquareView, {
      global: { plugins: [ElementPlus], provide: { [sessionKey as symbol]: session } },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('暂时没有已发布的课程')
  })

  it('课程列表读取失败时给出错误与重试，而不是空态', async () => {
    const { session } = await courseHarness('student', {
      [COURSES]: () => errorStatus(500, 'internal_error'),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
    })
    const wrapper = mount(CourseSquareView, {
      global: { plugins: [ElementPlus], provide: { [sessionKey as symbol]: session } },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('课程列表读取失败')
    expect(wrapper.findAll('button').some((item) => item.text().includes('重试'))).toBe(true)
  })

  it('一个页面的作用域释放不会取消另一个页面的在途请求', async () => {
    const { session } = await courseHarness('student', {
      [COURSES]: () => jsonResponse(coursePage([course({ status: 'published' })])),
      [MY_ENROLLMENTS]: () => jsonResponse(coursePage([])),
    })
    const api = createCoursesApi(session)
    const scopeA = session.createScope()
    const scopeB = session.createScope()

    const pending = api.listPublishedCourses({ limit: 20, offset: 0 }, scopeA)
    // 另一个页面（例如切到了别的路由）释放自己的作用域。
    scopeB.dispose()

    const page = await pending
    expect(page.items).toHaveLength(1)
    scopeA.dispose()
  })
})
