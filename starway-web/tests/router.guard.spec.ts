import { describe, expect, it } from 'vitest'

import { createFetchStub, jsonResponse } from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  ADMIN_PROFILE,
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import { createDeferred } from './helpers/fetchStub'
import { mountApp } from './helpers/appHarness'

async function mountWithRestoredSession(
  path: string,
  profile: Record<string, unknown> = STUDENT_PROFILE,
): Promise<Awaited<ReturnType<typeof mountApp>>> {
  setCsrfCookie()
  createFetchStub(
    dispatch({
      [PATHS.refresh]: tokenResponse('restored-token'),
      [PATHS.me]: profileResponse(profile),
    }),
  )
  return await mountApp(path)
}

async function mountAsGuest(path: string): Promise<Awaited<ReturnType<typeof mountApp>>> {
  createFetchStub(dispatch({ [PATHS.refresh]: tokenResponse(), [PATHS.me]: profileResponse() }))
  return await mountApp(path)
}

describe('启动恢复与路由守卫', () => {
  it('访客访问受保护页被送到登录页，且从未渲染受保护内容', async () => {
    const { router, wrapper } = await mountAsGuest('/app/student')

    expect(router.currentRoute.value.name).toBe('login')
    expect(router.currentRoute.value.query.redirect).toBe('/app/student')
    expect(wrapper.text()).not.toContain('学生工作台')
    expect(wrapper.find('input#login-username').exists()).toBe(true)
  })

  it('访客访问 /app 同样被送到登录页', async () => {
    const { router } = await mountAsGuest('/app')
    expect(router.currentRoute.value.name).toBe('login')
  })

  it('恢复进行中先显示启动加载，不闪现受保护内容', async () => {
    setCsrfCookie()
    const refreshDeferred = createDeferred<StubResponse>()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: () => refreshDeferred.promise,
        [PATHS.me]: profileResponse(),
      }),
    )

    // 不给 isReady 等待机会：此刻恢复还挂着，正是要观察的画面。
    const { wrapper, router, store, settle } = await mountApp('/app/student', {
      waitForReady: false,
    })

    expect(store.state.phase).toBe('initializing')
    expect(wrapper.text()).toContain('正在确认登录状态')
    expect(wrapper.text()).not.toContain('学生工作台')

    refreshDeferred.resolve(tokenResponse('restored-token'))
    await settle()
    await router.isReady()
    await settle()

    // 恢复完成后才进入受保护页面。
    expect(store.state.phase).toBe('authenticated')
    expect(router.currentRoute.value.name).toBe('app-student')
    expect(wrapper.text()).toContain('学生工作台')
  })

  it('恢复成功后直接进入对应角色首页，不经过登录页', async () => {
    const { router, wrapper } = await mountWithRestoredSession('/app')

    expect(router.currentRoute.value.name).toBe('app-student')
    expect(wrapper.text()).toContain('学生工作台')
    expect(wrapper.text()).toContain(STUDENT_PROFILE.username)
  })

  it('已登录访问登录页会被送回角色首页', async () => {
    const { router } = await mountWithRestoredSession('/login')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('/app 按真实角色分流', async () => {
    const teacher = await mountWithRestoredSession('/app', TEACHER_PROFILE)
    expect(teacher.router.currentRoute.value.name).toBe('app-teacher')

    const admin = await mountWithRestoredSession('/app', ADMIN_PROFILE)
    expect(admin.router.currentRoute.value.name).toBe('app-admin')
  })
})

describe('角色边界', () => {
  it('学生可以进入自己的首页', async () => {
    const { router } = await mountWithRestoredSession('/app/student')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('学生访问教师路由被受控拒绝', async () => {
    const { router, wrapper } = await mountWithRestoredSession('/app/teacher')

    expect(router.currentRoute.value.name).toBe('forbidden')
    expect(wrapper.text()).toContain('403')
    expect(wrapper.text()).not.toContain('教师工作台')
  })

  it('教师不会被前端伪装成学生', async () => {
    const { router, wrapper } = await mountWithRestoredSession('/app/student', TEACHER_PROFILE)

    expect(router.currentRoute.value.name).toBe('forbidden')
    expect(wrapper.text()).not.toContain('学生工作台')
  })

  it('真实教师访问教师路由是正例', async () => {
    const { router, wrapper } = await mountWithRestoredSession('/app/teacher', TEACHER_PROFILE)

    expect(router.currentRoute.value.name).toBe('app-teacher')
    expect(wrapper.text()).toContain('教师工作台')
    expect(wrapper.text()).toContain(TEACHER_PROFILE.username)
  })

  it('管理员不会被当成教师放行，也没有管理后台', async () => {
    const { router } = await mountWithRestoredSession('/app/teacher', ADMIN_PROFILE)
    expect(router.currentRoute.value.name).toBe('forbidden')

    const adminHome = await mountWithRestoredSession('/app/admin', ADMIN_PROFILE)
    expect(adminHome.router.currentRoute.value.name).toBe('app-admin')
    expect(adminHome.wrapper.text()).toContain('未提供管理员工作台')
    expect(adminHome.wrapper.text()).not.toContain('教师工作台')
  })

  it('未知角色不会被静默当成任何角色', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse('restored-token'),
        [PATHS.me]: jsonResponse({
          id: 'x',
          username: 'who',
          role: 'root',
          status: 'active',
          created_at: '2026-10-16T02:03:04Z',
        }),
      }),
    )
    const { router, wrapper, store } = await mountApp('/app/student')

    expect(store.state.user).toBeNull()
    expect(router.currentRoute.value.name).toBe('login')
    expect(wrapper.text()).not.toContain('学生工作台')
  })
})

describe('404 与返回入口', () => {
  it('未知路径落到 404 页面并给出返回入口', async () => {
    const { router, wrapper } = await mountWithRestoredSession('/no-such-page')

    expect(router.currentRoute.value.name).toBe('not-found')
    expect(wrapper.text()).toContain('404')
    expect(wrapper.text()).toContain('返回我的工作台')
  })

  it('访客看到 404 时的返回入口指向登录页', async () => {
    const { wrapper } = await mountAsGuest('/no-such-page')
    expect(wrapper.text()).toContain('404')
    expect(wrapper.text()).toContain('返回登录')
  })
})
