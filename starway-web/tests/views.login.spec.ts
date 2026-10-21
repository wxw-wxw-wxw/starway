import { describe, expect, it } from 'vitest'

import { createDeferred, createFetchStub, errorResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  dispatch,
  profileResponse,
  tokenResponse,
} from './helpers/fixtures'
import { mountApp } from './helpers/appHarness'

const VALID_PASSWORD = 'login-password-1'
const VALID_USERNAME = 'stu_alice'

/** 访客态（没有 CSRF Cookie）打开登录页。 */
async function mountLoginPage(
  path = '/login',
  routes: Record<string, StubHandler | StubResponse> = {},
): Promise<Awaited<ReturnType<typeof mountApp>> & { stub: ReturnType<typeof createFetchStub> }> {
  const stub = createFetchStub(
    dispatch({
      [PATHS.login]: tokenResponse('token-1'),
      [PATHS.me]: profileResponse(),
      ...routes,
    }),
  )
  const harness = await mountApp(path)
  return { ...harness, stub }
}

type Harness = Awaited<ReturnType<typeof mountApp>>

function fields(wrapper: Harness['wrapper']) {
  return {
    username: wrapper.find('input#login-username'),
    password: wrapper.find('input#login-password'),
    form: wrapper.find('form'),
  }
}

describe('登录页表单', () => {
  it('标签与输入框可访问且关联', async () => {
    const { wrapper } = await mountLoginPage()
    const { username, password } = fields(wrapper)

    expect(username.exists()).toBe(true)
    expect(password.exists()).toBe(true)
    expect(wrapper.find('label[for="login-username"]').text()).toContain('用户名')
    expect(wrapper.find('label[for="login-password"]').text()).toContain('密码')
    expect(wrapper.find('button[type="submit"]').exists()).toBe(true)
  })

  it('用户名太短时不发任何请求，并给出字段错误', async () => {
    const { wrapper, stub, settle } = await mountLoginPage()
    const { username, password, form } = fields(wrapper)

    await username.setValue('ab')
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()

    expect(stub.calls).toHaveLength(0)
    expect(wrapper.text()).toContain('用户名长度必须为 3 到 32 个字符')
  })

  it('密码为空时不发任何请求', async () => {
    const { wrapper, stub, settle } = await mountLoginPage()
    const { username, form } = fields(wrapper)

    await username.setValue(VALID_USERNAME)
    await form.trigger('submit')
    await settle()

    expect(stub.calls).toHaveLength(0)
    expect(wrapper.text()).toContain('请输入密码')
  })

  it('登录没有注册那样的 15 位下限：短密码照常提交', async () => {
    const { wrapper, stub, settle } = await mountLoginPage()
    const { username, password, form } = fields(wrapper)

    await username.setValue(VALID_USERNAME)
    await password.setValue('short')
    await form.trigger('submit')
    await settle()

    expect(stub.countOf(PATHS.login)).toBe(1)
  })

  it('表单提交（浏览器里 Enter 走的正是这条路径）会登录一次', async () => {
    const { wrapper, stub, settle } = await mountLoginPage()
    const { username, password, form } = fields(wrapper)

    await username.setValue(`  ${VALID_USERNAME}  `)
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()

    expect(stub.countOf(PATHS.login)).toBe(1)
    // 用户名去空白后提交，密码原样。
    expect(stub.callsTo(PATHS.login)[0]?.body).toEqual({
      username: VALID_USERNAME,
      password: VALID_PASSWORD,
    })
  })

  it('连点两次只产生一次登录请求，且提交中按钮被禁用', async () => {
    const loginDeferred = createDeferred<StubResponse>()
    const { wrapper, stub, settle } = await mountLoginPage('/login', {
      [PATHS.login]: () => loginDeferred.promise,
    })
    const { username, password, form } = fields(wrapper)

    await username.setValue(VALID_USERNAME)
    await password.setValue(VALID_PASSWORD)

    await form.trigger('submit')
    await wrapper.vm.$nextTick()

    expect(wrapper.find('button[type="submit"]').attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('正在登录…')

    await form.trigger('submit')
    await settle()

    expect(stub.countOf(PATHS.login)).toBe(1)

    loginDeferred.resolve(tokenResponse('token-1'))
    await settle()
  })

  it('凭据错误显示固定文案，且口令不出现在页面上', async () => {
    const { wrapper, settle } = await mountLoginPage('/login', {
      [PATHS.login]: errorResponse(401, 'invalid_credentials', '用户名或密码错误'),
    })
    const { username, password, form } = fields(wrapper)

    await username.setValue(VALID_USERNAME)
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('用户名或密码错误')
    expect(wrapper.text()).not.toContain(VALID_PASSWORD)
  })

  it('服务不可用与凭据错误给出不同提示', async () => {
    const { wrapper, settle } = await mountLoginPage('/login', {
      [PATHS.login]: errorResponse(503, 'auth_unavailable', ''),
    })
    const { username, password, form } = fields(wrapper)

    await username.setValue(VALID_USERNAME)
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('认证服务暂不可用')
    expect(wrapper.text()).not.toContain('用户名或密码错误')
  })

  it('登录成功后进入真实角色首页，并清掉输入框里的口令', async () => {
    const { wrapper, router, settle } = await mountLoginPage()
    const { username, password, form } = fields(wrapper)

    await username.setValue(VALID_USERNAME)
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()

    expect(router.currentRoute.value.name).toBe('app-student')
    expect(wrapper.text()).toContain(STUDENT_PROFILE.username)
    expect(wrapper.text()).not.toContain(VALID_PASSWORD)
  })
})

describe('登录后的回跳目标', () => {
  async function loginThrough(path: string): Promise<{
    router: Harness['router']
    wrapper: Harness['wrapper']
    settle: Harness['settle']
  }> {
    const { wrapper, router, settle } = await mountLoginPage(path)
    const { username, password, form } = fields(wrapper)
    await username.setValue(VALID_USERNAME)
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()
    return { router, wrapper, settle }
  }

  it('站内且角色允许的回跳被尊重', async () => {
    const { router } = await loginThrough('/login?redirect=/app/account')
    expect(router.currentRoute.value.name).toBe('app-account')
  })

  it('绝对 URL 回跳被拒绝，回落到角色首页', async () => {
    const { router } = await loginThrough('/login?redirect=https://evil.example/steal')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('协议相对 URL 回跳被拒绝', async () => {
    const { router } = await loginThrough('/login?redirect=//evil.example')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('反斜杠绕过被拒绝', async () => {
    const { router } = await loginThrough('/login?redirect=/\\evil.example')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('越过角色边界的回跳被拒绝', async () => {
    const { router } = await loginThrough('/login?redirect=/app/teacher')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('未知路径的回跳被拒绝', async () => {
    const { router } = await loginThrough('/login?redirect=/no-such-page')
    expect(router.currentRoute.value.name).toBe('app-student')
  })

  it('守卫写入的回跳在跨角色时同样被拒绝', async () => {
    // 访客先试图直接访问教师页，守卫把他送到登录页并记下回跳。
    const { wrapper, router, settle } = await mountLoginPage('/app/teacher')
    expect(router.currentRoute.value.name).toBe('login')
    expect(router.currentRoute.value.query.redirect).toBe('/app/teacher')

    const { username, password, form } = fields(wrapper)
    await username.setValue(VALID_USERNAME)
    await password.setValue(VALID_PASSWORD)
    await form.trigger('submit')
    await settle()

    // 学生登录后不能借回跳摸到教师页。
    expect(router.currentRoute.value.name).toBe('app-student')
  })
})
