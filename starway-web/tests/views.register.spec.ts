import { describe, expect, it } from 'vitest'

import { createFetchStub, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  dispatch,
  profileResponse,
  tokenResponse,
} from './helpers/fixtures'
import { mountApp } from './helpers/appHarness'

const USERNAME = 'new_comer'
const PASSWORD = 'a-registration-password'
const MARKER = 'canary-must-not-leak'

type Harness = Awaited<ReturnType<typeof mountApp>>

async function mountRegisterPage(
  routes: Record<string, StubHandler | StubResponse> = {},
): Promise<Harness & { stub: ReturnType<typeof createFetchStub> }> {
  const stub = createFetchStub(
    dispatch({
      [PATHS.register]: jsonResponse(STUDENT_PROFILE, 201),
      [PATHS.login]: tokenResponse('token-1'),
      [PATHS.me]: profileResponse(),
      ...routes,
    }),
  )
  const harness = await mountApp('/register')
  return { ...harness, stub }
}

function fields(wrapper: Harness['wrapper']) {
  return {
    username: wrapper.find('input#register-username'),
    password: wrapper.find('input#register-password'),
    confirmation: wrapper.find('input#register-confirmation'),
    form: wrapper.find('form'),
  }
}

async function fill(
  wrapper: Harness['wrapper'],
  values: { username: string; password: string; confirmation: string },
): Promise<void> {
  const f = fields(wrapper)
  await f.username.setValue(values.username)
  await f.password.setValue(values.password)
  await f.confirmation.setValue(values.confirmation)
}

describe('注册页表单', () => {
  it('三个字段与标签可访问', async () => {
    const { wrapper } = await mountRegisterPage()
    const f = fields(wrapper)

    expect(f.username.exists()).toBe(true)
    expect(f.password.exists()).toBe(true)
    expect(f.confirmation.exists()).toBe(true)
    expect(wrapper.find('label[for="register-username"]').text()).toContain('用户名')
    expect(wrapper.find('label[for="register-confirmation"]').text()).toContain('确认密码')
    expect(wrapper.find('button[type="submit"]').exists()).toBe(true)
  })

  it('用户名太短时零请求', async () => {
    const { wrapper, stub, settle } = await mountRegisterPage()

    await fill(wrapper, { username: 'ab', password: PASSWORD, confirmation: PASSWORD })
    await fields(wrapper).form.trigger('submit')
    await settle()

    expect(stub.calls).toHaveLength(0)
  })

  it('注册密码不足 15 位时零请求', async () => {
    const { wrapper, stub, settle } = await mountRegisterPage()

    await fill(wrapper, {
      username: USERNAME,
      password: 'a'.repeat(14),
      confirmation: 'a'.repeat(14),
    })
    await fields(wrapper).form.trigger('submit')
    await settle()

    expect(stub.calls).toHaveLength(0)
    expect(wrapper.text()).toContain('密码长度必须为 15 到 128 个字符')
  })

  it('两次密码不一致时零请求', async () => {
    const { wrapper, stub, settle } = await mountRegisterPage()

    await fill(wrapper, { username: USERNAME, password: PASSWORD, confirmation: `${PASSWORD}x` })
    await fields(wrapper).form.trigger('submit')
    await settle()

    expect(stub.calls).toHaveLength(0)
    expect(wrapper.text()).toContain('两次输入的密码不一致')
  })

  it('合法提交发送学生身份，不发送确认密码', async () => {
    const { wrapper, stub, settle } = await mountRegisterPage()

    await fill(wrapper, {
      username: `  ${USERNAME}  `,
      password: ` ${PASSWORD} `,
      confirmation: ` ${PASSWORD} `,
    })
    await fields(wrapper).form.trigger('submit')
    await settle()

    const call = stub.callsTo(PATHS.register)[0]
    expect(call?.body).toEqual({ username: USERNAME, password: ` ${PASSWORD} `, role: 'student' })
    expect(call?.body).not.toHaveProperty('password_confirmation')
    expect(call?.body).not.toHaveProperty('confirmation')
  })

  it('注册成功回到登录页并带上用户名，绝不带密码、也不自动登录', async () => {
    const { wrapper, router, store, stub, settle } = await mountRegisterPage()

    await fill(wrapper, { username: USERNAME, password: PASSWORD, confirmation: PASSWORD })
    await fields(wrapper).form.trigger('submit')
    await settle()

    expect(stub.countOf(PATHS.register)).toBe(1)
    // 不自动登录：没有 /me，也没有已认证状态。
    expect(stub.countOf(PATHS.me)).toBe(0)
    expect(store.isAuthenticated.value).toBe(false)

    expect(router.currentRoute.value.name).toBe('login')
    expect(router.currentRoute.value.query.username).toBe(USERNAME)
    expect(router.currentRoute.value.fullPath).not.toContain(PASSWORD)

    // 登录页把用户名预填好，密码框是空的。
    expect((wrapper.find('input#login-username').element as HTMLInputElement).value).toBe(USERNAME)
    expect((wrapper.find('input#login-password').element as HTMLInputElement).value).toBe('')
    expect(wrapper.html()).not.toContain(PASSWORD)
  })

  it('用户名被占用时给出可见提示', async () => {
    const { wrapper, settle } = await mountRegisterPage({
      [PATHS.register]: errorResponse(409, 'username_already_exists', '用户名已存在'),
    })

    await fill(wrapper, { username: USERNAME, password: PASSWORD, confirmation: PASSWORD })
    await fields(wrapper).form.trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('已被占用')
    expect(wrapper.text()).not.toContain(PASSWORD)
  })

  it('提示文案不暴露后端原文', async () => {
    const { wrapper, settle } = await mountRegisterPage({
      [PATHS.register]: errorResponse(500, 'internal_error', `stack trace ${MARKER}`),
    })

    await fill(wrapper, { username: USERNAME, password: PASSWORD, confirmation: PASSWORD })
    await fields(wrapper).form.trigger('submit')
    await settle()

    expect(wrapper.text()).toContain('服务器内部错误')
    expect(wrapper.text()).not.toContain(MARKER)
  })
})
