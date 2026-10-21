import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { describe, expect, it, vi } from 'vitest'
import { readHealth, HEALTH_TIMEOUT_MS } from '@/api/healthApi'
import { sessionKey } from '@/auth/useSession'
import CourseSquareView from '@/views/CourseSquareView.vue'
import SystemStatusView from '@/views/SystemStatusView.vue'
import { createDeferred, createFetchStub, jsonResponse } from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  profileResponse,
  tokenResponse,
} from './helpers/fixtures'
import { mountApp } from './helpers/appHarness'
import { COURSE_ID, COURSE_ID_B, course, courseHarness, coursePage } from './helpers/courseFixtures'

const health = (status = 'available') => ({
  status: status === 'available' ? 'ok' : 'unavailable',
  dependencies: {
    database: status,
    redis: 'available',
    object_storage: 'available',
    agent_runtime: 'available',
  },
})

describe('师生注册与登录入口', () => {
  it('教师注册真实发送 teacher，回到教师登录，不自动登录', async () => {
    const stub = createFetchStub(dispatch({ [PATHS.register]: jsonResponse(TEACHER_PROFILE, 201) }))
    const { wrapper, router, store, settle } = await mountApp('/register?role=teacher')
    expect(wrapper.find('input[value="teacher"]').element).toHaveProperty('checked', true)
    await wrapper.find('#register-username').setValue('teacher_new')
    await wrapper.find('#register-password').setValue('synthetic-password-123')
    await wrapper.find('#register-confirmation').setValue('synthetic-password-123')
    await wrapper.find('form').trigger('submit')
    await settle()
    expect(stub.callsTo(PATHS.register)[0]?.body).toEqual({
      username: 'teacher_new',
      password: 'synthetic-password-123',
      role: 'teacher',
    })
    expect(router.currentRoute.value.query.role).toBe('teacher')
    expect(router.currentRoute.value.name).toBe('login')
    expect(store.isAuthenticated.value).toBe(false)
  })

  it('教师入口不伪造角色，教师进入真实教学管理', async () => {
    const stub = createFetchStub(
      dispatch({ [PATHS.login]: tokenResponse(), [PATHS.me]: profileResponse(TEACHER_PROFILE) }),
    )
    const { wrapper, router, settle } = await mountApp('/login?role=teacher')
    await wrapper.find('#login-username').setValue('teacher_new')
    await wrapper.find('#login-password').setValue('synthetic-password-123')
    await wrapper.find('form').trigger('submit')
    await settle()
    expect(router.currentRoute.value.path).toBe('/app/teacher')
    expect(wrapper.text()).toContain('教学管理')
    expect(stub.callsTo(PATHS.login)[0]?.body).not.toHaveProperty('role')
  })

  it('学生账号选择教师入口也不会升级权限', async () => {
    createFetchStub(
      dispatch({ [PATHS.login]: tokenResponse(), [PATHS.me]: profileResponse(STUDENT_PROFILE) }),
    )
    const { wrapper, router, settle } = await mountApp('/login?role=teacher')
    await wrapper.find('#login-username').setValue('student_new')
    await wrapper.find('#login-password').setValue('synthetic-password-123')
    await wrapper.find('form').trigger('submit')
    await settle()
    expect(router.currentRoute.value.path).toBe('/app/student')
    expect(wrapper.text()).not.toContain('教学管理')
  })

  it('教师注册回执不能冒充学生或管理员，也不建立会话', async () => {
    createFetchStub(dispatch({ [PATHS.register]: jsonResponse(STUDENT_PROFILE, 201) }))
    const { wrapper, store, router, settle } = await mountApp('/register?role=teacher')
    await wrapper.find('#register-username').setValue('teacher_new')
    await wrapper.find('#register-password').setValue('synthetic-password-123')
    await wrapper.find('#register-confirmation').setValue('synthetic-password-123')
    await wrapper.find('form').trigger('submit')
    await settle()
    expect(router.currentRoute.value.name).toBe('register')
    expect(store.isAuthenticated.value).toBe(false)
  })
})

async function square(routes: Parameters<typeof courseHarness>[1]) {
  const { session, stub } = await courseHarness('student', {
    '/api/v1/courses?limit=20&offset=0': () =>
      jsonResponse(coursePage([course({ title: '全量列表课程', status: 'published' })])),
    '/api/v1/enrollments/mine': () => jsonResponse({ items: [], limit: 100, offset: 0 }),
    ...routes,
  })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/app/courses', component: CourseSquareView }],
  })
  await router.push('/app/courses')
  await router.isReady()
  const wrapper = mount(CourseSquareView, {
    global: { plugins: [router, ElementPlus], provide: { [sessionKey as symbol]: session } },
  })
  await flushPromises()
  return { wrapper, stub }
}

describe('课程广场按后端课程 UUID 查询', () => {
  it('查询完整编号，清空后恢复分页列表', async () => {
    const { wrapper, stub } = await square({
      [`/api/v1/courses/${COURSE_ID}`]: () =>
        jsonResponse(course({ title: '编号命中的课', status: 'published' })),
    })
    await wrapper.find('#course-id-search').setValue(` ${COURSE_ID.toUpperCase()} `)
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(stub.callsTo(`/api/v1/courses/${COURSE_ID}`)).toHaveLength(1)
    expect(wrapper.text()).toContain('编号命中的课')
    expect(wrapper.text()).not.toContain('全量列表课程')
    const reset = wrapper.findAll('button').find((b) => b.text() === '查看全部')!
    await reset.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('全量列表课程')
  })

  it('非法短号零查询；不能静默当作名称搜索', async () => {
    const { wrapper, stub } = await square({})
    const before = stub.calls.length
    await wrapper.find('#course-id-search').setValue('12345')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(stub.calls.length).toBe(before)
    expect(wrapper.text()).toContain('完整的课程编号')
  })

  it('A→B 查询乱序返回时只展示 B', async () => {
    const old = createDeferred<StubResponse>()
    const { wrapper } = await square({
      [`/api/v1/courses/${COURSE_ID}`]: () => old.promise,
      [`/api/v1/courses/${COURSE_ID_B}`]: () =>
        jsonResponse(course({ id: COURSE_ID_B, title: '新查询 B', status: 'published' })),
    })
    await wrapper.find('#course-id-search').setValue(COURSE_ID)
    await wrapper.find('form').trigger('submit')
    await wrapper.find('#course-id-search').setValue(COURSE_ID_B)
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    old.resolve(jsonResponse(course({ title: '旧查询 A', status: 'published' })))
    await flushPromises()
    expect(wrapper.text()).toContain('新查询 B')
    expect(wrapper.text()).not.toContain('旧查询 A')
  })

  it('返回别的编号拒绝接纳；未发布课程不混入广场', async () => {
    const { wrapper } = await square({
      [`/api/v1/courses/${COURSE_ID}`]: () =>
        jsonResponse(course({ id: COURSE_ID_B, title: '错号课程', status: 'published' })),
      [`/api/v1/courses/${COURSE_ID_B}`]: () =>
        jsonResponse(course({ id: COURSE_ID_B, title: '草稿不展示', status: 'draft' })),
    })
    await wrapper.find('#course-id-search').setValue(COURSE_ID)
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).not.toContain('错号课程')
    expect(wrapper.text()).toContain('课程列表读取失败')
    await wrapper.find('#course-id-search').setValue(COURSE_ID_B)
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).not.toContain('草稿不展示')
    expect(wrapper.text()).toContain('未找到可展示')
  })
})

describe('只读健康检查', () => {
  it('真实状态组件展示依赖及本机日志命令，不展示额外敏感字段', async () => {
    createFetchStub(() => jsonResponse({ ...health(), private_value: 'SYNTHETIC-DO-NOT-RENDER' }))
    const wrapper = mount(SystemStatusView, { global: { plugins: [ElementPlus] } })
    await flushPromises()
    expect(wrapper.text()).toContain('全部依赖可用')
    expect(wrapper.text()).toContain('PostgreSQL 数据库：可用')
    expect(wrapper.text()).toContain('logs --service runtime')
    expect(wrapper.text()).not.toContain('SYNTHETIC-DO-NOT-RENDER')
  })

  it('网络异常原文即使冒充健康提示也不展示', async () => {
    createFetchStub(() => {
      throw new Error('健康SYNTHETIC-PRIVATE-URL')
    })
    await expect(readHealth()).rejects.toThrow('无法读取健康状态')
  })
  it('正常与 503 降级快照都可读，不发送凭据', async () => {
    const stub = createFetchStub(() => jsonResponse(health('unavailable'), 503))
    expect((await readHealth()).status).toBe('unavailable')
    expect(stub.calls[0]?.credentials).toBe('omit')
    expect(stub.calls[0]?.headers.authorization).toBeUndefined()
    createFetchStub(() => jsonResponse(health()))
    expect((await readHealth()).status).toBe('ok')
  })

  it('HTML/无依赖的 200 不是健康成功', async () => {
    createFetchStub(() => jsonResponse({ status: 'ok' }))
    await expect(readHealth()).rejects.toThrow('格式异常')
  })

  it('即使依赖吞取消不返回，也在总期限内结束', async () => {
    vi.useFakeTimers()
    createFetchStub(() => new Promise<never>(() => {}))
    const pending = expect(readHealth()).rejects.toThrow('超时')
    await vi.advanceTimersByTimeAsync(HEALTH_TIMEOUT_MS)
    await pending
    vi.useRealTimers()
  })

  it('调用方取消不等待网络，预取消零请求', async () => {
    const stub = createFetchStub(() => new Promise<never>(() => {}))
    const controller = new AbortController()
    controller.abort()
    await expect(readHealth(controller.signal)).rejects.toThrow('取消')
    expect(stub.calls).toHaveLength(0)
  })
})
