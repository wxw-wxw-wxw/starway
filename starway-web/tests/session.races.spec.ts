import { flushPromises } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import { createSessionStore } from '@/auth/sessionStore'

import { createDeferred, createFetchStub, emptyResponse, errorResponse } from './helpers/fetchStub'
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

const tick = async (): Promise<void> => {
  await flushPromises()
}

const READ_PATH = '/api/v1/reads'

describe('迟到结果隔离', () => {
  it('旧恢复刷新在途时开始新登录：旧结果不得发布身份，也不得覆盖新账号', async () => {
    setCsrfCookie()
    const refreshDeferred = createDeferred<StubResponse>()
    const loginDeferred = createDeferred<StubResponse>()

    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: () => refreshDeferred.promise,
        [PATHS.login]: () => loginDeferred.promise,
        // A（旧会话）与 B（新登录）返回不同角色，便于分辨谁被发布了。
        [PATHS.me]: (call) =>
          call.headers.Authorization === 'Bearer token-A'
            ? profileResponse(TEACHER_PROFILE)
            : profileResponse(STUDENT_PROFILE),
      }),
    )
    const store = createSessionStore()

    // A 的启动恢复刷新一直挂着。
    const bootstrapPromise = store.bootstrap()
    await tick()
    expect(stub.countOf(PATHS.refresh)).toBe(1)
    expect(store.state.phase).toBe('initializing')

    // 用户直接发起新登录 B。它必须排在旧刷新之后，不能同时在途。
    const loginPromise = store.login('b_user', 'b-password-123456')
    await tick()
    expect(stub.countOf(PATHS.login)).toBe(0)

    // 释放旧的 A 刷新：它成功了，但已经是旧代次。
    refreshDeferred.resolve(tokenResponse('token-A'))
    await tick()
    await tick()

    // 旧令牌绝不能被拿去取 /me。
    expect(stub.callsTo(PATHS.me).some((c) => c.headers.Authorization === 'Bearer token-A')).toBe(
      false,
    )

    // 现在 B 的登录才真正发出。
    expect(stub.countOf(PATHS.login)).toBe(1)
    loginDeferred.resolve(tokenResponse('token-B'))
    await tick()

    const outcome = await loginPromise
    await bootstrapPromise

    expect(outcome.ok).toBe(true)
    expect(store.state.phase).toBe('authenticated')
    // B 是学生；旧会话的教师身份绝不能被发布出来。
    expect(store.state.user?.role).toBe('student')
    expect(store.state.user?.username).toBe(STUDENT_PROFILE.username)
  })

  it('旧刷新在途时开始退出：旧刷新不得恢复会话', async () => {
    const refreshDeferred = createDeferred<StubResponse>()
    const { store, stub } = await signedInStore({
      [PATHS.refresh]: () => refreshDeferred.promise,
      [PATHS.logout]: emptyResponse(204),
    })

    // 模拟一次在途的令牌刷新。
    const refreshPromise = store.refresh()
    await tick()
    expect(stub.countOf(PATHS.refresh)).toBe(1)

    // 刷新还没回来，用户就点了退出 —— 退出必须等旧操作有界结束再发。
    const logoutPromise = store.logout()
    await tick()
    expect(stub.countOf(PATHS.logout)).toBe(0)

    refreshDeferred.resolve(tokenResponse('token-A2'))
    await tick()
    await tick()

    // 旧代次的刷新结果被整个丢弃。
    expect((await refreshPromise).kind).toBe('stale')

    const logoutOutcome = await logoutPromise
    expect(logoutOutcome.status).toBe('revoked')
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    // 新令牌没有被拿去取 /me，会话没有被悄悄恢复。
    expect(stub.callsTo(PATHS.me).some((c) => c.headers.Authorization === 'Bearer token-A2')).toBe(
      false,
    )
    expect(stub.countOf(PATHS.me)).toBe(1)
  })

  it('等待旧刷新的读请求不会拿旧令牌重发', async () => {
    const refreshDeferred = createDeferred<StubResponse>()
    let readCount = 0

    const { store, stub } = await signedInStore({
      [PATHS.refresh]: () => refreshDeferred.promise,
      [PATHS.logout]: emptyResponse(204),
      [READ_PATH]: () => {
        readCount += 1
        // 前两次读都因为访问令牌失效而 401，触发共享刷新。
        return readCount <= 2 ? errorResponse(401, 'invalid_token', '认证失败') : profileResponse()
      },
    })

    const firstOutcome = store.authedReadJson(READ_PATH).catch((error: unknown) => error)
    const secondOutcome = store.authedReadJson(READ_PATH).catch((error: unknown) => error)
    await tick()

    expect(stub.countOf(READ_PATH)).toBe(2)
    expect(stub.countOf(PATHS.refresh)).toBe(1)

    // 刷新还在飞的时候会话被作废。
    const logoutPromise = store.logout()
    await tick()
    expect(stub.countOf(PATHS.logout)).toBe(0)

    refreshDeferred.resolve(tokenResponse('token-A2'))
    await tick()
    await tick()

    const [firstError, secondError] = await Promise.all([firstOutcome, secondOutcome])

    // 两个等待者都按原始 401 失败，而不是拿旧令牌重发。
    expect(firstError).toMatchObject({ status: 401, code: 'invalid_token' })
    expect(secondError).toMatchObject({ status: 401, code: 'invalid_token' })
    expect(stub.countOf(READ_PATH)).toBe(2)
    expect(stub.callsTo(READ_PATH).some((c) => c.headers.Authorization === 'Bearer token-A2')).toBe(
      false,
    )

    await logoutPromise
    expect(store.state.phase).toBe('anonymous')
  })

  it('会改 Cookie 的三个操作不会同时在途', async () => {
    const logoutDeferred = createDeferred<StubResponse>()
    const loginDeferred = createDeferred<StubResponse>()
    let loginCount = 0

    const { store, stub } = await signedInStore({
      [PATHS.logout]: () => logoutDeferred.promise,
      [PATHS.login]: () => {
        loginCount += 1
        return loginCount === 1 ? tokenResponse(ACCESS_TOKEN) : loginDeferred.promise
      },
    })

    expect(stub.countOf(PATHS.login)).toBe(1)

    const logoutPromise = store.logout()
    await tick()
    expect(stub.countOf(PATHS.logout)).toBe(1)
    expect(store.state.logoutPending).toBe(true)

    // 退出还挂着时发起新登录：它的请求必须排队，而不是并发写 Cookie。
    const loginPromise = store.login('b_user', 'b-password-123456')
    await tick()
    expect(stub.countOf(PATHS.login)).toBe(1)

    logoutDeferred.resolve(emptyResponse(204))
    await tick()
    await tick()

    // 退出有界结束后，新登录的请求才发出去。
    expect(stub.countOf(PATHS.login)).toBe(2)

    loginDeferred.resolve(tokenResponse('token-B'))
    await tick()

    const loginOutcome = await loginPromise
    const logoutOutcome = await logoutPromise

    expect(loginOutcome.ok).toBe(true)
    // 退出结果属于被作废的旧代次，不得据此清掉刚建立的新会话。
    expect(logoutOutcome.status).toBe('unconfirmed')
    expect(store.state.phase).toBe('authenticated')
    expect(store.state.user).not.toBeNull()
  })
})

describe('读取路径的刷新协调', () => {
  it('并发的读请求失效只触发一次共享刷新', async () => {
    const refreshDeferred = createDeferred<StubResponse>()
    let readCount = 0

    const { store, stub } = await signedInStore({
      [PATHS.refresh]: () => refreshDeferred.promise,
      [READ_PATH]: () => {
        readCount += 1
        // 前两次是初始读，都 401；之后的两次是重试，应当成功。
        return readCount <= 2 ? errorResponse(401, 'invalid_token', '认证失败') : profileResponse()
      },
    })

    const firstOutcome = store.authedReadJson(READ_PATH).then(
      () => 'ok',
      (error: unknown) => error,
    )
    const secondOutcome = store.authedReadJson(READ_PATH).then(
      () => 'ok',
      (error: unknown) => error,
    )
    await tick()

    expect(stub.countOf(READ_PATH)).toBe(2)
    expect(stub.countOf(PATHS.refresh)).toBe(1)

    refreshDeferred.resolve(tokenResponse('token-refreshed'))
    await tick()
    await tick()

    const outcomes = await Promise.all([firstOutcome, secondOutcome])

    expect(outcomes).toEqual(['ok', 'ok'])
    expect(stub.countOf(PATHS.refresh)).toBe(1)
    expect(stub.countOf(READ_PATH)).toBe(4)
    // 两个重试都用刷新后的新令牌。
    expect(stub.callsTo(READ_PATH)[2]?.headers.Authorization).toBe('Bearer token-refreshed')
    expect(stub.callsTo(READ_PATH)[3]?.headers.Authorization).toBe('Bearer token-refreshed')
    expect(store.state.phase).toBe('authenticated')
  })

  it('读请求认证失败时最多只重试一次，不产生无限环', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.refresh]: tokenResponse('token-refreshed'),
      [READ_PATH]: errorResponse(401, 'invalid_token', '认证失败'),
    })

    const error = await store.authedReadJson(READ_PATH).catch((caught: unknown) => caught)

    expect(error).toMatchObject({ status: 401 })
    expect(stub.countOf(READ_PATH)).toBe(2)
    expect(stub.countOf(PATHS.refresh)).toBe(1)
  })

  it('刷新失败时不重放读请求，且保留刷新的失败分类', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.refresh]: errorResponse(503, 'auth_unavailable', ''),
      [READ_PATH]: errorResponse(401, 'invalid_token', '认证失败'),
    })

    const error = await store.authedReadJson(READ_PATH).catch((caught: unknown) => caught)

    // 交付审查 R3：最初的 401 不得顶替刷新的 503，否则等于把
    //「刷新服务暂时挂了」说成「你的会话确定失效」。
    expect(error).toMatchObject({ status: 503, code: 'auth_unavailable' })
    expect(stub.countOf(READ_PATH)).toBe(1)
    expect(stub.countOf(PATHS.refresh)).toBe(1)
  })

  it('读请求的非 401 失败不会被刷新逻辑接管', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.refresh]: tokenResponse(),
      [READ_PATH]: errorResponse(500, 'internal_error', ''),
    })

    const error = await store.authedReadJson(READ_PATH).catch((caught: unknown) => caught)

    expect(error).toMatchObject({ status: 500 })
    expect(stub.countOf(PATHS.refresh)).toBe(0)
    expect(stub.countOf(READ_PATH)).toBe(1)
  })
})

describe('登录凭据不进入持久化', () => {
  it('登录只保存无身份的协调标记，不持久化任何登录凭据', async () => {
    await signedInStore()
    expect(window.localStorage.length).toBe(1)
    expect(window.localStorage.key(0)).toBe('starway.auth-intent-revision.v1')
    const marker = window.localStorage.getItem('starway.auth-intent-revision.v1') ?? ''
    expect(marker).toMatch(/^[a-z0-9]+-[a-z0-9]+$/)
    expect(marker).not.toContain(LOGIN_PASSWORD)
    expect(marker).not.toContain(LOGIN_USERNAME)
    expect(marker).not.toContain(ACCESS_TOKEN)
    expect(window.sessionStorage.length).toBe(0)
  })

  it('登录口令不会出现在任何请求 URL 上', async () => {
    const { stub } = await signedInStore()
    expect(stub.calls.every((call) => !call.url.includes(LOGIN_PASSWORD))).toBe(true)
    expect(stub.calls.every((call) => !call.url.includes(LOGIN_USERNAME))).toBe(true)
  })
})
