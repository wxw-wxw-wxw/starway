import { describe, expect, it, vi } from 'vitest'
import type { VueWrapper } from '@vue/test-utils'

import { createFetchStub, emptyResponse, errorResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import { mountApp } from './helpers/appHarness'

type Harness = Awaited<ReturnType<typeof mountApp>>

async function mountSignedIn(
  path: string,
  profile: Record<string, unknown> = STUDENT_PROFILE,
  routes: Record<string, StubHandler | StubResponse> = {},
): Promise<Harness & { stub: ReturnType<typeof createFetchStub> }> {
  setCsrfCookie()
  const stub = createFetchStub(
    dispatch({
      [PATHS.refresh]: tokenResponse('restored-token'),
      [PATHS.me]: profileResponse(profile),
      ...routes,
    }),
  )
  const harness = await mountApp(path)
  return { ...harness, stub }
}

function buttonByText(wrapper: VueWrapper, text: string) {
  const hit = wrapper.findAll('button').find((button) => button.text().includes(text))
  if (hit === undefined) {
    throw new Error(`页面上找不到按钮：${text}`)
  }
  return hit
}

describe('应用外壳', () => {
  it('窄屏默认收起导航，展开后切换页面自动收起', async () => {
    const compact = window.matchMedia('(max-width: 800px)')
    vi.stubGlobal('matchMedia', () => ({ ...compact, matches: true }))
    const { wrapper, router, settle } = await mountSignedIn('/app/student')
    expect(wrapper.get('.app-shell').classes()).toContain('app-shell--collapsed')
    await wrapper.get('button[aria-label="展开导航"]').trigger('click')
    expect(wrapper.get('.app-shell').classes()).not.toContain('app-shell--collapsed')
    await router.push('/app/account')
    await settle()
    expect(wrapper.get('.app-shell').classes()).toContain('app-shell--collapsed')
  })

  it('只显示本批真实可用的导航，不放未实现的假入口', async () => {
    const { wrapper } = await mountSignedIn('/app/student')

    // 批次 C 交付了课程与作业闭环，E 交付了学习偏好与学习记录，
    // 批次 F 交付了学生复习中心：侧栏只列这些真实页面。
    const links = wrapper.findAll('.app-sidebar__link').map((link) => link.text())
    expect(links).toEqual([
      '学习概览',
      '课程广场',
      '我的课程',
      'Polaris',
      '学习偏好',
      '学习记录',
      '复习中心',
      '系统状态',
      '账号信息',
    ])
    // 侧栏里没有任何假装可点的按钮。
    expect(wrapper.find('.app-sidebar').findAll('button')).toHaveLength(0)
  })

  it('侧栏只放已实现的页面，未实现的批次不出现在导航里', async () => {
    const { wrapper } = await mountSignedIn('/app/student')
    const links = wrapper.findAll('.app-sidebar__link').map((link) => link.text())
    // 仍未做的能力不许出现在导航里（改密/全设备退出、记忆后台、管理员后台留给后续批次）。
    for (const notYet of ['记忆', '管理员后台', '出题']) {
      expect(links.some((label) => label.includes(notYet))).toBe(false)
    }
    // 课程、学习与复习入口确实指向真实路由。
    const hrefs = wrapper.findAll('.app-sidebar__link').map((link) => link.attributes('href'))
    expect(hrefs).toContain('/app/courses')
    expect(hrefs).toContain('/app/my-courses')
    expect(hrefs).toContain('/app/learning-profile')
    expect(hrefs).toContain('/app/learning-records')
    expect(hrefs).toContain('/app/reviews')
  })

  it('顶部显示真实账号与角色', async () => {
    const { wrapper } = await mountSignedIn('/app/student')

    expect(wrapper.find('.app-header__name').text()).toBe(STUDENT_PROFILE.username)
    expect(wrapper.find('.app-header__role').text()).toBe('学生')
  })

  it('教师外壳显示教师导航与角色标签', async () => {
    const { wrapper } = await mountSignedIn('/app/teacher', TEACHER_PROFILE)

    // 教师的课程入口是「教学管理」，与学生侧的「课程广场/我的课程」不是同一批页面。
    expect(wrapper.findAll('.app-sidebar__link').map((link) => link.text())).toEqual([
      '教学概览',
      '教学管理',
      'Polaris',
      '学习偏好',
      '学习记录',
      '系统状态',
      '账号信息',
    ])
    // 教师没有复习管理入口（后端也会对复习接口返回 403）。
    expect(wrapper.findAll('.app-sidebar__link').map((link) => link.text())).not.toContain(
      '复习中心',
    )
    expect(wrapper.find('.app-header__role').text()).toBe('教师')
    expect(wrapper.get('.app-header .polaris-link').attributes('href')).toBe('/app/ai')
    expect(wrapper.get('.home-links a[href="/app/ai"]').text()).toContain('Polaris')
    expect(wrapper.get('.home-welcome a').attributes('href')).toBe('/app/teaching')
    expect(wrapper.find('.home-links a[href="/app/reviews"]').exists()).toBe(false)
  })

  it('角色首页展示真实身份与明确的入口，不伪造业务数据', async () => {
    const { wrapper } = await mountSignedIn('/app/student')

    expect(wrapper.text()).toContain('学生工作台')
    expect(wrapper.text()).toContain(STUDENT_PROFILE.username)
    // 首页给出真实存在的入口，而不是「本批没有数据」或编造的数字。
    expect(wrapper.get('.home-welcome a').attributes('href')).toBe('/app/my-courses')
    expect(wrapper.get('.home-welcome a').text()).toContain('我的课程')
    expect(wrapper.get('.home-links a[href="/app/courses"]').text()).toContain('课程广场')
    expect(wrapper.get('.home-links a[href="/app/reviews"]').text()).toContain('复习中心')
    expect(wrapper.text()).not.toContain('本批没有可展示的业务数据')
    expect(wrapper.text()).not.toContain('暂无课程')
  })
})

describe('账号页', () => {
  it('展示真实 /me 字段及三种边界清楚的安全操作', async () => {
    const { wrapper } = await mountSignedIn('/app/account')

    expect(wrapper.text()).toContain(STUDENT_PROFILE.username)
    expect(wrapper.text()).toContain(STUDENT_PROFILE.id)
    expect(wrapper.text()).toContain('学生（student）')
    expect(wrapper.text()).toContain('正常（active）')
    expect(wrapper.find('.info-grid').exists()).toBe(true)
    expect(wrapper.text()).toContain('修改密码')
    expect(wrapper.text()).toContain('退出所有设备')
    expect(wrapper.text()).toContain('退出当前设备')
  })

  it('退出成功只认 204，随后清内存并跳登录页', async () => {
    const { wrapper, router, store, stub, settle } = await mountSignedIn(
      '/app/account',
      STUDENT_PROFILE,
      {
        [PATHS.logout]: emptyResponse(204),
      },
    )

    await buttonByText(wrapper, '退出当前设备').trigger('click')
    await settle()

    expect(stub.countOf(PATHS.logout)).toBe(1)
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(router.currentRoute.value.name).toBe('login')
  })

  it('退出失败时留在原地、说明未确认，并把按钮换成显式重试', async () => {
    const { wrapper, router, store, settle } = await mountSignedIn(
      '/app/account',
      STUDENT_PROFILE,
      {
        [PATHS.logout]: errorResponse(500, 'internal_error', ''),
      },
    )

    await buttonByText(wrapper, '退出当前设备').trigger('click')
    await settle()

    // 没有跳转，也没有假装已退出。
    expect(router.currentRoute.value.name).toBe('app-account')
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.user).not.toBeNull()
    expect(wrapper.text()).toContain('退出未确认')
    expect(wrapper.text()).toContain('重试退出当前设备')
  })

  it('退出失败后重试成功', async () => {
    let attempt = 0
    const { wrapper, router, settle } = await mountSignedIn('/app/account', STUDENT_PROFILE, {
      [PATHS.logout]: () => {
        attempt += 1
        return attempt === 1 ? errorResponse(500, 'internal_error', '') : emptyResponse(204)
      },
    })

    await buttonByText(wrapper, '退出当前设备').trigger('click')
    await settle()

    await buttonByText(wrapper, '重试退出当前设备').trigger('click')
    await settle()

    expect(router.currentRoute.value.name).toBe('login')
  })

  it('顶栏的退出按钮同样只在成功后离开', async () => {
    const { wrapper, router, store, settle } = await mountSignedIn(
      '/app/student',
      STUDENT_PROFILE,
      {
        [PATHS.logout]: errorResponse(503, 'auth_unavailable', ''),
      },
    )

    await buttonByText(wrapper, '退出当前设备').trigger('click')
    await settle()

    expect(router.currentRoute.value.name).toBe('app-student')
    expect(store.isAuthenticated.value).toBe(true)
    expect(wrapper.text()).toContain('退出未确认')
  })
})

describe('管理员页面', () => {
  it('管理员看到明确说明，且没有管理入口可点', async () => {
    const { wrapper } = await mountSignedIn('/app/admin', {
      id: '33333333-3333-4333-8333-333333333333',
      username: 'adm_root',
      role: 'admin',
      status: 'active',
      created_at: '2026-08-01T08:00:00Z',
    })

    expect(wrapper.text()).toContain('本展示版未提供管理员工作台')
    const links = wrapper.findAll('.app-sidebar__link').map((link) => link.text())
    expect(links).toEqual(['管理员说明', '系统状态', '账号信息'])
    // 管理员不显示 AI 入口，也不因此被前端当成别的角色放行。
    expect(wrapper.find('a[href="/app/ai"]').exists()).toBe(false)
  })
})

describe('会话恢复失败时的登录页', () => {
  it('恢复未确认时给出可重试的受控提示，而不是「密码错误」', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({ [PATHS.refresh]: errorResponse(503, 'auth_unavailable', '') }),
    )
    const { wrapper, settle } = await mountApp('/login')

    expect(wrapper.text()).toContain('认证服务暂不可用')
    expect(wrapper.text()).not.toContain('用户名或密码错误')
    expect(buttonByText(wrapper, '重试恢复登录状态').exists()).toBe(true)

    await buttonByText(wrapper, '重试恢复登录状态').trigger('click')
    await settle()

    expect(stub.countOf(PATHS.refresh)).toBe(2)
  })
})

describe('会话在受保护页面上失效（组件/路由级断言）', () => {
  const READ_PATH = '/api/v1/shell-read'

  /** 第一次刷新（启动恢复）成功，之后的刷新按用例给定结果。 */
  function refreshing(
    later: () => ReturnType<typeof errorResponse>,
  ): () => ReturnType<typeof tokenResponse> | ReturnType<typeof errorResponse> {
    let count = 0
    return () => {
      count += 1
      return count === 1 ? tokenResponse('restored-token') : later()
    }
  }

  it('刷新明确失效后立刻停止展示受保护内容，并回到登录页', async () => {
    const { store, router, wrapper, settle } = await mountSignedIn(
      '/app/student',
      STUDENT_PROFILE,
      {
        [PATHS.refresh]: refreshing(() => errorResponse(401, 'invalid_refresh_credentials', '')),
        [READ_PATH]: errorResponse(401, 'invalid_token', ''),
      },
    )

    expect(wrapper.text()).toContain(STUDENT_PROFILE.username)
    expect(wrapper.text()).toContain('学习概览')

    await store.authedReadJson(READ_PATH).catch(() => undefined)
    await settle()

    expect(store.isAuthenticated.value).toBe(false)
    // 不能只改布尔值求绿：界面必须确实不再展示任何受保护内容。
    expect(wrapper.text()).not.toContain(STUDENT_PROFILE.username)
    expect(wrapper.text()).not.toContain('学习概览')
    expect(router.currentRoute.value.name).toBe('login')
    expect(router.currentRoute.value.query.redirect).toBe('/app/student')
  })

  it('刷新暂不可用时保留会话，但给出可见的受控提示', async () => {
    const { store, router, wrapper, settle } = await mountSignedIn(
      '/app/student',
      STUDENT_PROFILE,
      {
        [PATHS.refresh]: refreshing(() => errorResponse(503, 'auth_unavailable', '')),
        [READ_PATH]: errorResponse(401, 'invalid_token', ''),
      },
    )

    const error = await store.authedReadJson(READ_PATH).catch((caught: unknown) => caught)
    await settle()

    expect(error).toMatchObject({ status: 503 })
    // 不冒充会话失效：仍然已登录，也没被踢回登录页。
    expect(store.isAuthenticated.value).toBe(true)
    expect(router.currentRoute.value.name).toBe('app-student')
    expect(wrapper.text()).toContain(STUDENT_PROFILE.username)
    // 但必须看得见提示，而不是静默吞掉。
    expect(wrapper.text()).toContain('认证服务暂不可用')
  })
})

describe('账号安全页面', () => {
  it('改密表单按 Unicode 码点校验，确认只在本地比对且取消不发请求', async () => {
    const { wrapper, stub, settle } = await mountSignedIn('/app/account')
    await wrapper.find('input#account-current-password').setValue('x')
    await wrapper.find('input#account-new-password').setValue('😀'.repeat(15))
    await wrapper.find('input#account-confirm-password').setValue('😀'.repeat(15))
    await wrapper.find('form').trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('确认修改并退出所有设备')
    expect(stub.countOf(PATHS.changePassword)).toBe(0)
    await buttonByText(wrapper, '返回修改').trigger('click')
    expect(stub.countOf(PATHS.changePassword)).toBe(0)
  })

  it('本地非法新密码零请求', async () => {
    const { wrapper, stub, settle } = await mountSignedIn('/app/account')
    await wrapper.find('input#account-current-password').setValue('old')
    await wrapper.find('input#account-new-password').setValue('short')
    await wrapper.find('input#account-confirm-password').setValue('short')
    await wrapper.find('form').trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('新密码长度必须为 15 到 128 个字符')
    expect(stub.countOf(PATHS.changePassword)).toBe(0)
  })

  it('新旧密码相同在本地拒绝，确认密码不进入请求', async () => {
    const { wrapper, stub, settle } = await mountSignedIn('/app/account')
    const samePassword = 'same synthetic password long'
    await wrapper.find('input#account-current-password').setValue(samePassword)
    await wrapper.find('input#account-new-password').setValue(samePassword)
    await wrapper.find('input#account-confirm-password').setValue(samePassword)
    await wrapper.find('form').trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('新密码不能与当前密码相同')
    expect(stub.countOf(PATHS.changePassword)).toBe(0)
  })

  it('改密需二次确认，成功后安全提示在登录页仍可见', async () => {
    const { wrapper, router, stub, settle } = await mountSignedIn('/app/account', STUDENT_PROFILE, {
      [PATHS.changePassword]: emptyResponse(204),
    })
    const newPassword = 'new synthetic password 123'
    await wrapper.find('input#account-current-password').setValue('current')
    await wrapper.find('input#account-new-password').setValue(newPassword)
    await wrapper.find('input#account-confirm-password').setValue(newPassword)
    await wrapper.find('form').trigger('submit')
    await settle()
    expect(stub.countOf(PATHS.changePassword)).toBe(0)

    await buttonByText(wrapper, '确认修改并退出所有设备').trigger('click')
    await settle()

    expect(stub.countOf(PATHS.changePassword)).toBe(1)
    expect(stub.callsTo(PATHS.changePassword)[0]?.body).toEqual({
      current_password: 'current',
      new_password: newPassword,
    })
    expect(JSON.stringify(stub.calls)).not.toContain('确认新密码')
    expect(router.currentRoute.value.name).toBe('login')
    expect(wrapper.text()).toContain('密码已修改')
    expect(wrapper.text()).not.toContain(newPassword)
  })

  it('全部设备退出先确认；取消零请求，确认后说明包含当前设备', async () => {
    const { wrapper, router, stub, settle } = await mountSignedIn('/app/account', STUDENT_PROFILE, {
      [PATHS.logoutAll]: emptyResponse(204),
    })

    await buttonByText(wrapper, '退出所有设备…').trigger('click')
    expect(wrapper.text()).toContain('确认撤销所有设备会话')
    expect(stub.countOf(PATHS.logoutAll)).toBe(0)
    await buttonByText(wrapper, '取消').trigger('click')
    expect(stub.countOf(PATHS.logoutAll)).toBe(0)

    await buttonByText(wrapper, '退出所有设备…').trigger('click')
    await buttonByText(wrapper, '确认退出所有设备').trigger('click')
    await settle()

    expect(stub.countOf(PATHS.logoutAll)).toBe(1)
    expect(router.currentRoute.value.name).toBe('login')
    expect(wrapper.text()).toContain('包含当前设备')
  })

  it('旧密码明确错误时保留账号页与身份，允许修改后再次提交', async () => {
    const { wrapper, router, store, stub, settle } = await mountSignedIn(
      '/app/account',
      STUDENT_PROFILE,
      {
        [PATHS.changePassword]: errorResponse(400, 'current_password_incorrect', ''),
      },
    )
    await wrapper.find('input#account-current-password').setValue('wrong')
    await wrapper.find('input#account-new-password').setValue('a new password long enough')
    await wrapper.find('input#account-confirm-password').setValue('a new password long enough')
    await wrapper.find('form').trigger('submit')
    await buttonByText(wrapper, '确认修改并退出所有设备').trigger('click')
    await settle()

    expect(stub.countOf(PATHS.changePassword)).toBe(1)
    expect(router.currentRoute.value.name).toBe('app-account')
    expect(store.state.user).not.toBeNull()
    expect(wrapper.text()).toContain('当前密码不正确')
  })

  it('未知结果要求重新登录并保留未确认提示', async () => {
    const { wrapper, router, store, stub, settle } = await mountSignedIn(
      '/app/account',
      STUDENT_PROFILE,
      {
        [PATHS.logoutAll]: errorResponse(503, 'auth_unavailable', ''),
      },
    )
    await buttonByText(wrapper, '退出所有设备…').trigger('click')
    await buttonByText(wrapper, '确认退出所有设备').trigger('click')
    await settle()

    expect(stub.countOf(PATHS.logoutAll)).toBe(1)
    expect(router.currentRoute.value.name).toBe('login')
    expect(store.state.user).toBeNull()
    expect(wrapper.text()).toContain('操作结果未确认')
  })

  it.each(['password', 'logout-all'] as const)(
    '当前设备退出未确认后，%s 在账号页给出可恢复提示而不触发守卫往返',
    async (kind) => {
      const securityPath = kind === 'password' ? PATHS.changePassword : PATHS.logoutAll
      const { wrapper, router, store, stub, settle } = await mountSignedIn(
        '/app/account',
        STUDENT_PROFILE,
        {
          [PATHS.logout]: errorResponse(503, 'auth_unavailable'),
          [securityPath]: emptyResponse(204),
        },
      )

      try {
        expect((await store.logout()).status).toBe('unconfirmed')
        await settle()
        if (kind === 'logout-all') {
          await buttonByText(wrapper, '退出所有设备…').trigger('click')
          await buttonByText(wrapper, '确认退出所有设备').trigger('click')
        } else {
          await wrapper.find('input#account-current-password').setValue('synthetic current')
          await wrapper.find('input#account-new-password').setValue('synthetic new password long')
          await wrapper
            .find('input#account-confirm-password')
            .setValue('synthetic new password long')
          await wrapper.find('form').trigger('submit')
          await settle()
          await buttonByText(wrapper, '确认修改并退出所有设备').trigger('click')
        }
        await settle()

        expect(stub.countOf(securityPath)).toBe(0)
        expect(router.currentRoute.value.name).toBe('app-account')
        expect(store.isAuthenticated.value).toBe(true)
        expect(store.state.phase).toBe('unconfirmed')
        expect(wrapper.text()).toContain('请先重试退出当前设备')
        expect(wrapper.text()).toContain('重试退出当前设备')
      } finally {
        wrapper.unmount()
      }
    },
  )
})
