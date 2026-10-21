import { flushPromises } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import { ApiCode } from '@/api/errors'
import { createSessionStore } from '@/auth/sessionStore'

import {
  createDeferred,
  createFetchStub,
  errorResponse,
  jsonResponse,
  rawResponse,
} from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  profileResponse,
  tokenResponse,
} from './helpers/fixtures'

const tick = async (): Promise<void> => {
  await flushPromises()
}

const LOGIN_USERNAME = 'stu_alice'
const LOGIN_PASSWORD = 'a-valid-looking-password'

describe('登录与身份', () => {
  it('登录后真实调用 /me，并且在 /me 成功之前不发布身份', async () => {
    const meDeferred = createDeferred<StubResponse>()
    const stub = createFetchStub(
      dispatch({
        [PATHS.login]: tokenResponse('access-login'),
        [PATHS.me]: () => meDeferred.promise,
      }),
    )
    const store = createSessionStore()

    const pending = store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    await tick()

    // 登录响应已经回来了，但身份还没发布。
    expect(store.state.phase).toBe('authenticating')
    expect(store.state.user).toBeNull()
    expect(stub.countOf(PATHS.login)).toBe(1)
    expect(stub.countOf(PATHS.me)).toBe(1)

    meDeferred.resolve(profileResponse())
    const result = await pending

    expect(result.ok).toBe(true)
    expect(store.state.phase).toBe('authenticated')
    expect(store.state.user?.username).toBe(STUDENT_PROFILE.username)
    expect(store.state.user?.role).toBe('student')
  })

  it('身份取自 /me，不从登录响应或 JWT 猜角色', async () => {
    const stub = createFetchStub(
      dispatch({
        // 登录响应里根本没有 role 字段。
        [PATHS.login]: tokenResponse(),
        [PATHS.me]: profileResponse(TEACHER_PROFILE),
      }),
    )
    const store = createSessionStore()

    await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)

    expect(store.state.user?.role).toBe('teacher')
    const loginCall = stub.callsTo(PATHS.login)[0]
    expect(loginCall?.body).not.toHaveProperty('role')
  })

  it('用户名去首尾空白，密码原样提交（不 trim、不做规范化）', async () => {
    const stub = createFetchStub(
      dispatch({ [PATHS.login]: tokenResponse(), [PATHS.me]: profileResponse() }),
    )
    const store = createSessionStore()

    await store.login(`   ${LOGIN_USERNAME}   `, '  spaced password  ')

    const call = stub.callsTo(PATHS.login)[0]
    expect(call?.body).toEqual({
      username: LOGIN_USERNAME,
      password: '  spaced password  ',
    })
    expect(call?.method).toBe('POST')
    expect(call?.credentials).toBe('same-origin')
  })

  it('错误密码按登录凭据错误提示', async () => {
    createFetchStub(
      dispatch({
        [PATHS.login]: errorResponse(401, 'invalid_credentials', '用户名或密码错误'),
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    const result = await store.login(LOGIN_USERNAME, 'wrong-password-1234')

    expect(result.ok).toBe(false)
    if (!result.ok) {
      expect(result.message).toContain('用户名或密码错误')
    }
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
  })

  it('账号被禁用与密码错误分开提示', async () => {
    createFetchStub(
      dispatch({ [PATHS.login]: errorResponse(403, 'user_disabled', '用户已被禁用') }),
    )
    const store = createSessionStore()

    const result = await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)

    expect(result.ok).toBe(false)
    if (!result.ok) {
      expect(result.message).toContain('禁用')
      expect(result.message).not.toContain('密码错误')
    }
  })

  it('503 与网络失败分别提示，不冒充凭据错误', async () => {
    createFetchStub(dispatch({ [PATHS.login]: errorResponse(503, 'auth_unavailable', '') }))
    const store = createSessionStore()
    const unavailable = await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    expect(unavailable.ok).toBe(false)
    if (!unavailable.ok) {
      expect(unavailable.message).toContain('暂不可用')
    }

    const store2 = createSessionStore()
    createFetchStub(() => {
      throw new TypeError('Failed to fetch')
    })
    const offline = await store2.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    expect(offline.ok).toBe(false)
    if (!offline.ok) {
      expect(offline.message).toContain('无法连接后端服务')
      expect(offline.message).not.toContain('密码')
    }
  })

  it('登录返回非法 200 或 HTML 时绝不放行', async () => {
    createFetchStub(dispatch({ [PATHS.login]: jsonResponse({ token_type: 'Bearer' }, 200) }))
    const store = createSessionStore()
    const missingToken = await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    expect(missingToken.ok).toBe(false)
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()

    const store2 = createSessionStore()
    createFetchStub(dispatch({ [PATHS.login]: rawResponse('<html>proxy error</html>', 200) }))
    const html = await store2.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    expect(html.ok).toBe(false)
    expect(store2.state.user).toBeNull()
  })

  it('登录响应合法但 /me 非法时也不发布身份', async () => {
    const stub = createFetchStub(
      dispatch({
        [PATHS.login]: tokenResponse(),
        [PATHS.me]: jsonResponse({ id: 'x', username: 'who', role: 'root', status: 'active' }),
      }),
    )
    const store = createSessionStore()

    const result = await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)

    expect(result.ok).toBe(false)
    expect(store.state.user).toBeNull()
    expect(store.state.phase).not.toBe('authenticated')
    expect(stub.countOf(PATHS.login)).toBe(1)
  })

  it('认证中重复提交不会发出第二次登录请求', async () => {
    const loginDeferred = createDeferred<StubResponse>()
    const stub = createFetchStub(
      dispatch({ [PATHS.login]: () => loginDeferred.promise, [PATHS.me]: profileResponse() }),
    )
    const store = createSessionStore()

    const first = store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    await tick()

    const second = await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    expect(second.ok).toBe(false)
    expect(stub.countOf(PATHS.login)).toBe(1)

    loginDeferred.resolve(tokenResponse())
    expect((await first).ok).toBe(true)
  })

  it('登录期间相位是「认证中」，不会同时显示成已登录', async () => {
    const loginDeferred = createDeferred<StubResponse>()
    createFetchStub(
      dispatch({ [PATHS.login]: () => loginDeferred.promise, [PATHS.me]: profileResponse() }),
    )
    const store = createSessionStore()

    const pending = store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    await tick()
    expect(store.state.phase).toBe('authenticating')
    expect(store.isAuthenticated.value).toBe(false)

    loginDeferred.resolve(tokenResponse())
    await pending
    expect(store.isAuthenticated.value).toBe(true)
  })
})

describe('注册', () => {
  it('只提交用户名与密码，不传 role', async () => {
    const stub = createFetchStub(dispatch({ [PATHS.register]: jsonResponse(STUDENT_PROFILE, 201) }))
    const store = createSessionStore()

    const result = await store.register(`  ${LOGIN_USERNAME}  `, LOGIN_PASSWORD)

    expect(result.ok).toBe(true)
    const call = stub.callsTo(PATHS.register)[0]
    expect(call?.body).toEqual({ username: LOGIN_USERNAME, password: LOGIN_PASSWORD })
    expect(call?.body).not.toHaveProperty('role')
    expect(call?.method).toBe('POST')
  })

  it('注册成功不等于登录：不发布身份、不取 /me、没有令牌', async () => {
    const stub = createFetchStub(
      dispatch({
        [PATHS.register]: jsonResponse(STUDENT_PROFILE, 201),
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    // 应用里守卫总会先跑完启动恢复，这里如实复现该前提。
    await store.bootstrap()
    expect(store.state.phase).toBe('anonymous')

    await store.register(LOGIN_USERNAME, LOGIN_PASSWORD)

    // 相位保持未登录，注册没有顺手把人登进去。
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(stub.countOf(PATHS.me)).toBe(0)
    await expect(store.authedReadJson(PATHS.me)).rejects.toMatchObject({
      code: ApiCode.sessionInvalid,
    })
    expect(stub.countOf(PATHS.me)).toBe(0)
  })

  it('用户名被占用时提示可见', async () => {
    createFetchStub(
      dispatch({ [PATHS.register]: errorResponse(409, 'username_already_exists', '用户名已存在') }),
    )
    const store = createSessionStore()

    const result = await store.register(LOGIN_USERNAME, LOGIN_PASSWORD)

    expect(result.ok).toBe(false)
    if (!result.ok) {
      expect(result.message).toContain('已被占用')
    }
  })

  it('注册失败时不会留下任何已登录痕迹', async () => {
    createFetchStub(dispatch({ [PATHS.register]: errorResponse(400, 'invalid_password', '') }))
    const store = createSessionStore()

    await store.register(LOGIN_USERNAME, LOGIN_PASSWORD)

    expect(store.state.user).toBeNull()
    expect(store.isAuthenticated.value).toBe(false)
  })
})
