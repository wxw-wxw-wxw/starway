import { flushPromises } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import { ApiCode } from '@/api/errors'
import { createSessionStore } from '@/auth/sessionStore'

import { createFetchStub, errorResponse, jsonResponse, rawResponse } from './helpers/fetchStub'
import {
  CSRF_VALUE,
  PATHS,
  STUDENT_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'

const tick = async (): Promise<void> => {
  await flushPromises()
}

describe('启动恢复', () => {
  it('没有可读 CSRF Cookie 时直接进入访客态，且不发任何请求', async () => {
    const stub = createFetchStub(
      dispatch({ [PATHS.refresh]: tokenResponse(), [PATHS.me]: profileResponse() }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(stub.calls).toHaveLength(0)
  })

  it('有 CSRF Cookie 时先共享刷新，再用新令牌取真实 /me 后才发布身份', async () => {
    setCsrfCookie(CSRF_VALUE)
    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse('access-restored'),
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('authenticated')
    expect(store.state.user?.username).toBe(STUDENT_PROFILE.username)
    expect(store.state.user?.role).toBe('student')
    expect(stub.calls).toHaveLength(2)

    const refreshCall = stub.callsTo(PATHS.refresh)[0]
    expect(refreshCall?.method).toBe('POST')
    expect(refreshCall?.headers['X-Starway-CSRF']).toBe(CSRF_VALUE)
    expect(refreshCall?.headers.Authorization).toBeUndefined()
    expect(refreshCall?.credentials).toBe('same-origin')

    const meCall = stub.callsTo(PATHS.me)[0]
    expect(meCall?.headers.Authorization).toBe('Bearer access-restored')
  })

  it('refresh 明确 401 才按失效处理，且不再去取 /me', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: errorResponse(401, 'invalid_refresh_credentials', '刷新凭据无效'),
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(store.state.notice).toBe('')
    expect(stub.countOf(PATHS.me)).toBe(0)
  })

  it('refresh 503 显示受控恢复提示，而不是「密码错误」', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({ [PATHS.refresh]: errorResponse(503, 'auth_unavailable', '认证服务暂不可用') }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.unconfirmedKind).toBe('restore')
    expect(store.state.notice).toContain('认证服务暂不可用')
    expect(store.state.notice).not.toContain('密码')
    expect(stub.countOf(PATHS.refresh)).toBe(1)
  })

  it('refresh 409 冲突保留可恢复提示，不循环重试', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({ [PATHS.refresh]: errorResponse(409, 'refresh_conflict', '刷新请求冲突') }),
    )
    const store = createSessionStore()

    await store.bootstrap()
    await tick()

    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.notice).toContain('冲突')
    expect(stub.countOf(PATHS.refresh)).toBe(1)
  })

  it('refresh 403 user_disabled 与凭据失效分开处理', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({ [PATHS.refresh]: errorResponse(403, 'user_disabled', '用户已被禁用') }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('anonymous')
    expect(store.state.notice).toContain('禁用')
  })

  it('refresh 403 来源不被允许按配置问题提示，不进访客态', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({ [PATHS.refresh]: errorResponse(403, 'origin_not_allowed', '请求来源不被允许') }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.notice).toContain('localhost:5173')
  })

  it('refresh 非法 200（坏 JSON / HTML）不得变成已登录', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: rawResponse('<html>not json</html>', 200),
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.user).toBeNull()
    expect(stub.countOf(PATHS.me)).toBe(0)
  })

  it('refresh 合法但 /me 明确 401 时按失效处理', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse(),
        [PATHS.me]: errorResponse(401, 'session_invalid', '会话无效或已过期'),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
  })

  it('/me 返回未知角色时不发布身份', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse(),
        [PATHS.me]: jsonResponse({
          id: 'x',
          username: 'who',
          role: 'superadmin',
          status: 'active',
          created_at: '2026-10-16T02:03:04Z',
        }),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.user).toBeNull()
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.notice).toContain('无法识别')
  })

  it('/me 暫时不可用时给出未确认提示而非登出', async () => {
    setCsrfCookie()
    createFetchStub(
      dispatch({
        [PATHS.refresh]: tokenResponse(),
        [PATHS.me]: errorResponse(503, 'auth_unavailable', ''),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()

    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.unconfirmedKind).toBe('restore')
  })

  it('并发与后续调用都只触发一次启动恢复', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({ [PATHS.refresh]: tokenResponse(), [PATHS.me]: profileResponse() }),
    )
    const store = createSessionStore()

    await Promise.all([store.bootstrap(), store.bootstrap(), store.bootstrap()])
    await store.bootstrap()

    expect(stub.countOf(PATHS.refresh)).toBe(1)
    expect(stub.countOf(PATHS.me)).toBe(1)
  })

  it('未确认状态下不会自动再试，也不会循环刷新', async () => {
    setCsrfCookie()
    const stub = createFetchStub(
      dispatch({ [PATHS.refresh]: errorResponse(503, 'auth_unavailable', '') }),
    )
    const store = createSessionStore()

    await store.bootstrap()
    await tick()
    await tick()

    expect(stub.countOf(PATHS.refresh)).toBe(1)
    expect(store.state.phase).toBe('unconfirmed')
  })

  it('retryRestore 是显式动作，只重试一次并且可以成功', async () => {
    setCsrfCookie()
    let attempt = 0
    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: () => {
          attempt += 1
          return attempt === 1 ? errorResponse(503, 'auth_unavailable', '') : tokenResponse()
        },
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    await store.bootstrap()
    expect(store.state.phase).toBe('unconfirmed')

    await store.retryRestore()

    expect(store.state.phase).toBe('authenticated')
    expect(stub.countOf(PATHS.refresh)).toBe(2)
  })
})

describe('刷新协调', () => {
  it('没有 CSRF Cookie 时刷新在本地被挡住，不发请求', async () => {
    const stub = createFetchStub(dispatch({ [PATHS.refresh]: tokenResponse() }))
    const store = createSessionStore()

    const outcome = await store.refresh()

    expect(outcome.kind).toBe('unconfirmed')
    if (outcome.kind === 'unconfirmed') {
      expect(outcome.error.code).toBe(ApiCode.csrfCookieMissing)
    }
    expect(stub.calls).toHaveLength(0)
  })

  it('刷新成功后协调状态被清理，可以再次显式使用', async () => {
    setCsrfCookie()
    const stub = createFetchStub(dispatch({ [PATHS.refresh]: tokenResponse() }))
    const store = createSessionStore()

    await store.refresh()
    await store.refresh()

    expect(stub.countOf(PATHS.refresh)).toBe(2)
  })

  it('刷新失败后不会永久锁死，下一次显式刷新仍会发出请求', async () => {
    setCsrfCookie()
    let attempt = 0
    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: () => {
          attempt += 1
          return attempt === 1 ? errorResponse(503, 'auth_unavailable', '') : tokenResponse()
        },
      }),
    )
    const store = createSessionStore()

    const first = await store.refresh()
    const second = await store.refresh()

    expect(first.kind).toBe('unconfirmed')
    expect(second.kind).toBe('success')
    expect(stub.countOf(PATHS.refresh)).toBe(2)
  })
})
