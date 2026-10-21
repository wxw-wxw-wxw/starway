import { describe, expect, it, vi } from 'vitest'

import { createSessionStore } from '@/auth/sessionStore'

import {
  createDeferred,
  createFetchStub,
  emptyResponse,
  errorResponse,
  makeResponse,
} from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  TEACHER_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import { ACCESS_TOKEN, LOGIN_PASSWORD, LOGIN_USERNAME, signedInStore } from './helpers/signedIn'

describe('账号安全写操作', () => {
  it('改密只发送精确字段并共用认证、CSRF、同源请求边界；204 后清本地身份', async () => {
    const { store, stub } = await signedInStore({ [PATHS.changePassword]: emptyResponse(204) })

    const outcome = await store.changePassword(' current raw ', 'a new password long enough')

    expect(outcome.status).toBe('completed')
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(store.state.notice).toContain('密码已修改')
    const call = stub.callsTo(PATHS.changePassword)[0]
    expect(call?.method).toBe('POST')
    expect(call?.headers.Authorization).toBe(`Bearer ${ACCESS_TOKEN}`)
    expect(call?.headers['X-Starway-CSRF']).toBeTruthy()
    expect(call?.credentials).toBe('same-origin')
    expect(call?.body).toEqual({
      current_password: ' current raw ',
      new_password: 'a new password long enough',
    })
    expect(stub.callsTo(PATHS.refresh)).toHaveLength(0)
  })

  it('退出全部设备使用无正文 POST，204 后清本地身份', async () => {
    const { store, stub } = await signedInStore({ [PATHS.logoutAll]: emptyResponse(204) })

    const outcome = await store.logoutAll()

    expect(outcome.status).toBe('completed')
    expect(outcome.message).toContain('包含当前设备')
    expect(store.state.user).toBeNull()
    const call = stub.callsTo(PATHS.logoutAll)[0]
    expect(call?.method).toBe('POST')
    expect(call?.headers.Authorization).toBe(`Bearer ${ACCESS_TOKEN}`)
    expect(call?.headers['X-Starway-CSRF']).toBeTruthy()
    expect(call?.credentials).toBe('same-origin')
    expect(call?.hasBody).toBe(false)
  })

  it('旧密码错误保留身份、固定提示且不刷新或自动重发', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.changePassword]: errorResponse(
        400,
        'current_password_incorrect',
        'do not render this',
      ),
    })

    const outcome = await store.changePassword('wrong-current', 'a new password long enough')

    expect(outcome.status).toBe('rejected')
    expect(outcome.message).toContain('当前密码不正确')
    expect(outcome.message).not.toContain('do not render this')
    expect(store.state.user).not.toBeNull()
    expect(store.state.phase).toBe('authenticated')
    expect(stub.countOf(PATHS.changePassword)).toBe(1)
    expect(stub.countOf(PATHS.refresh)).toBe(0)
  })

  it('429 保留身份并把 Retry-After 交给调用方，不自动重发', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.logoutAll]: makeResponse({
        status: 429,
        body: { code: 'rate_limited', message: '' },
        headers: { 'Retry-After': '17' },
      }),
    })

    const outcome = await store.logoutAll()

    expect(outcome).toMatchObject({ status: 'rejected', retryAfterSeconds: 17 })
    expect(store.state.user).not.toBeNull()
    expect(stub.countOf(PATHS.logoutAll)).toBe(1)
  })

  it('服务端结果未知时仅清本地身份、保留 Cookie 且明确不确定', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.logoutAll]: errorResponse(503, 'auth_unavailable', ''),
    })
    const cookiesBefore = document.cookie

    const outcome = await store.logoutAll()

    expect(outcome.status).toBe('unknown')
    expect(outcome.message).toContain('结果未确认')
    expect(store.state.user).toBeNull()
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.notice).toContain('刷新 Cookie 未由页面主动删除')
    expect(document.cookie).toBe(cookiesBefore)
    expect(stub.countOf(PATHS.logoutAll)).toBe(1)
  })

  it('密码并发冲突要求重登，但不宣称改密成功', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.changePassword]: errorResponse(409, 'password_change_conflict', ''),
    })

    const outcome = await store.changePassword('old password', 'a new password long enough')

    expect(outcome.status).toBe('reauthenticate')
    expect(outcome.message).toContain('重新登录')
    expect(outcome.message).not.toContain('已修改')
    expect(store.state.user).toBeNull()
    expect(stub.countOf(PATHS.changePassword)).toBe(1)
    expect(stub.countOf(PATHS.refresh)).toBe(0)
  })

  it('安全写期间双击只发一个请求', async () => {
    const deferred = createDeferred<StubResponse>()
    const { store, stub } = await signedInStore({ [PATHS.logoutAll]: () => deferred.promise })

    const first = store.logoutAll()
    await vi.waitFor(() => expect(stub.countOf(PATHS.logoutAll)).toBe(1))
    expect(store.state.securityPending).toBe(true)
    const second = await store.logoutAll()
    expect(second.status).toBe('busy')
    expect(stub.countOf(PATHS.logoutAll)).toBe(1)

    deferred.resolve(emptyResponse(204))
    expect((await first).status).toBe('completed')
    expect(store.state.securityPending).toBe(false)
  })

  it.each(['password', 'logout-all'] as const)(
    '当前设备退出未确认时明确拒绝 %s，不发送安全写且保留可恢复身份',
    async (kind) => {
      const path = kind === 'password' ? PATHS.changePassword : PATHS.logoutAll
      const { store, stub } = await signedInStore({
        [PATHS.logout]: errorResponse(503, 'auth_unavailable'),
        [path]: emptyResponse(204),
      })

      expect((await store.logout()).status).toBe('unconfirmed')
      const outcome =
        kind === 'password'
          ? await store.changePassword('synthetic old password', 'synthetic new password')
          : await store.logoutAll()

      expect(outcome.status).toBe('rejected')
      if (outcome.status === 'rejected') {
        expect(outcome.message).toContain('请先重试退出当前设备')
      }
      expect(stub.countOf(path)).toBe(0)
      expect(store.state.phase).toBe('unconfirmed')
      expect(store.isAuthenticated.value).toBe(true)
    },
  )

  it('A 的迟到 204 不会清掉排队接管的 B 身份', async () => {
    const deferred = createDeferred<StubResponse>()
    let meCalls = 0
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({
        [PATHS.login]: tokenResponse('token-a'),
        [PATHS.me]: () => {
          meCalls += 1
          return profileResponse(meCalls === 1 ? STUDENT_PROFILE : TEACHER_PROFILE)
        },
        [PATHS.changePassword]: () => deferred.promise,
      }),
    )
    const store = createSessionStore()
    await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)

    const oldAction = store.changePassword('old synthetic password', 'new synthetic password long')
    await vi.waitFor(() => expect(stub.countOf(PATHS.changePassword)).toBe(1))
    const loginB = store.login('tea_bob', 'another synthetic password')
    deferred.resolve(emptyResponse(204))

    expect((await oldAction).status).toBe('superseded')
    expect((await loginB).ok).toBe(true)
    expect(store.state.user?.id).toBe(TEACHER_PROFILE.id)
    expect(store.state.phase).toBe('authenticated')
    expect(store.state.securityPending).toBe(false)
  })

  it.each([
    { status: 401, code: 'session_invalid' },
    { status: 503, code: 'auth_unavailable' },
  ])('A 的迟到 $status 不会清掉 B，也不会替 B 刷新', async ({ status, code }) => {
    const deferred = createDeferred<StubResponse>()
    let meCalls = 0
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({
        [PATHS.login]: tokenResponse('token-a'),
        [PATHS.me]: () => {
          meCalls += 1
          return profileResponse(meCalls === 1 ? STUDENT_PROFILE : TEACHER_PROFILE)
        },
        [PATHS.changePassword]: () => deferred.promise,
      }),
    )
    const store = createSessionStore()
    await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
    const oldAction = store.changePassword('old synthetic password', 'new synthetic password long')
    await vi.waitFor(() => expect(stub.countOf(PATHS.changePassword)).toBe(1))
    const loginB = store.login('tea_bob', 'another synthetic password')
    deferred.resolve(errorResponse(status, code, 'synthetic backend text'))

    expect((await oldAction).status).toBe('superseded')
    expect((await loginB).ok).toBe(true)
    expect(store.state.user?.id).toBe(TEACHER_PROFILE.id)
    expect(store.state.notice).toBe('')
    expect(store.state.securityPending).toBe(false)
    expect(stub.countOf(PATHS.refresh)).toBe(0)
  })

  it('401 或禁用账号清除本地身份，但不把服务端动作说成成功', async () => {
    const { store } = await signedInStore({
      [PATHS.logoutAll]: errorResponse(403, 'user_disabled', ''),
    })

    const outcome = await store.logoutAll()

    expect(outcome.status).toBe('reauthenticate')
    expect(store.state.user).toBeNull()
    expect(outcome.message).not.toContain('已退出所有设备')
  })
})
