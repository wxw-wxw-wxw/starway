import { flushPromises } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

import { ApiCode } from '@/api/errors'
import { createSessionStore } from '@/auth/sessionStore'

import {
  createDeferred,
  createFetchStub,
  emptyResponse,
  errorResponse,
  hangingResponse,
} from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import { PATHS, dispatch, profileResponse, setCsrfCookie, tokenResponse } from './helpers/fixtures'
import { ACCESS_TOKEN, LOGIN_PASSWORD, LOGIN_USERNAME, signedInStore } from './helpers/signedIn'

const tick = async (): Promise<void> => {
  await flushPromises()
}

describe('退出当前设备', () => {
  it('204 才算成功：清内存、回访客态，且请求带 Bearer 与 CSRF', async () => {
    const { store, stub } = await signedInStore({ [PATHS.logout]: emptyResponse(204) })

    const outcome = await store.logout()

    expect(outcome.status).toBe('revoked')
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(store.state.logoutPending).toBe(false)

    const call = stub.callsTo(PATHS.logout)[0]
    expect(call?.method).toBe('POST')
    expect(call?.headers.Authorization).toBe(`Bearer ${ACCESS_TOKEN}`)
    expect(call?.headers['X-Starway-CSRF']).toBeTruthy()
    expect(call?.credentials).toBe('same-origin')
  })

  it('退出后内存中的访问令牌被清空，读请求连发都不发', async () => {
    const { store, stub } = await signedInStore({ [PATHS.logout]: emptyResponse(204) })

    await store.logout()
    const callsAfterLogout = stub.calls.length

    await expect(store.authedReadJson(PATHS.me)).rejects.toMatchObject({
      code: ApiCode.sessionInvalid,
    })
    expect(stub.calls.length).toBe(callsAfterLogout)
  })

  it('退出遇到明确 401 时，最多一次受控刷新后重试一次', async () => {
    let logoutAttempt = 0
    const { store, stub } = await signedInStore({
      [PATHS.logout]: () => {
        logoutAttempt += 1
        return logoutAttempt === 1
          ? errorResponse(401, 'missing_token', '缺少认证信息')
          : emptyResponse(204)
      },
      [PATHS.refresh]: tokenResponse('access-token-2'),
    })

    const outcome = await store.logout()

    expect(outcome.status).toBe('revoked')
    expect(stub.countOf(PATHS.logout)).toBe(2)
    expect(stub.countOf(PATHS.refresh)).toBe(1)
    // 重试用的是刷新拿到的新令牌。
    expect(stub.callsTo(PATHS.logout)[1]?.headers.Authorization).toBe('Bearer access-token-2')
  })

  it('刷新只是暂时不可用时整体判为未确认，而不是拿最初的 401 当确定结论', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.logout]: errorResponse(401, 'missing_token', ''),
      [PATHS.refresh]: errorResponse(503, 'auth_unavailable', ''),
    })

    const outcome = await store.logout()

    expect(outcome.status).toBe('unconfirmed')
    expect(stub.countOf(PATHS.logout)).toBe(1)
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.unconfirmedKind).toBe('logout')
    expect(store.state.notice).toContain('未确认')
    // 不宣称服务端已撤销：账号信息仍然保留。
    expect(store.state.user).not.toBeNull()
    expect(store.isAuthenticated.value).toBe(true)
  })

  it('刷新凭据明确失效时清内存离开，但不声称「已成功退出」', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.logout]: errorResponse(401, 'missing_token', ''),
      [PATHS.refresh]: errorResponse(401, 'invalid_refresh_credentials', '刷新凭据无效'),
    })

    const outcome = await store.logout()

    expect(outcome.status).toBe('left')
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(store.state.notice).toContain('失效')
    // 明确说明没能在服务端执行退出，而不是说「已退出」。
    expect(store.state.notice).not.toContain('已成功')
    expect(stub.countOf(PATHS.logout)).toBe(1)
    // 不是死循环：再来一次也只会是同样的明确结论，且不会请求退出接口。
    const second = await store.logout()
    expect(second.status).toBe('revoked')
    expect(stub.countOf(PATHS.logout)).toBe(1)
  })

  it('退出 5xx 不假成功，也不自动重发', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.logout]: errorResponse(500, 'internal_error', ''),
    })

    const outcome = await store.logout()

    expect(outcome.status).toBe('unconfirmed')
    expect(stub.countOf(PATHS.logout)).toBe(1)
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.notice).toContain('未确认')
    expect(store.state.user).not.toBeNull()
  })

  it('退出网络失败说明未确认，不冒充已注销', async () => {
    setCsrfCookie()
    let logoutSeen = false
    const stub = createFetchStub(
      dispatch({
        [PATHS.login]: tokenResponse(ACCESS_TOKEN),
        [PATHS.me]: profileResponse(),
        [PATHS.logout]: () => {
          logoutSeen = true
          throw new TypeError('Failed to fetch')
        },
      }),
    )
    const store = createSessionStore()
    await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)

    const outcome = await store.logout()

    expect(logoutSeen).toBe(true)
    expect(outcome.status).toBe('unconfirmed')
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.notice).toContain('未确认')
    expect(store.state.user).not.toBeNull()
    expect(stub.countOf(PATHS.logout)).toBe(1)
  })

  it('退出超时说明未确认，不假成功', async () => {
    const { store } = await signedInStore({
      [PATHS.logout]: (call) => hangingResponse(call.signal),
    })

    vi.useFakeTimers()
    const pending = store.logout()
    await vi.advanceTimersByTimeAsync(10_000)
    const outcome = await pending
    vi.useRealTimers()

    expect(outcome.status).toBe('unconfirmed')
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.notice).toContain('未确认')
  })

  it('后端若不是 204 就不算退出成功', async () => {
    const { store } = await signedInStore({ [PATHS.logout]: emptyResponse(200) })

    const outcome = await store.logout()

    expect(outcome.status).toBe('unconfirmed')
    expect(store.state.phase).toBe('unconfirmed')
    expect(store.state.user).not.toBeNull()
  })

  it('退出被明确拒绝时说明未成功，而不是未确认', async () => {
    const { store } = await signedInStore({
      [PATHS.logout]: errorResponse(403, 'refresh_csrf_mismatch', '刷新请求校验失败'),
    })

    const outcome = await store.logout()

    expect(outcome.status).toBe('unconfirmed')
    expect(store.state.notice).toContain('未成功')
    expect(store.state.notice).toContain('localhost:5173')
    expect(store.state.user).not.toBeNull()
  })

  it('退出进行中阻止重复提交', async () => {
    const logoutDeferred = createDeferred<StubResponse>()
    const { store, stub } = await signedInStore({ [PATHS.logout]: () => logoutDeferred.promise })

    const first = store.logout()
    expect(store.state.logoutPending).toBe(true)

    const second = await store.logout()
    expect(second.status).toBe('unconfirmed')
    expect(stub.countOf(PATHS.logout)).toBe(1)

    logoutDeferred.resolve(emptyResponse(204))
    expect((await first).status).toBe('revoked')
    expect(store.state.logoutPending).toBe(false)
  })

  it('退出失败后可以显式重试并成功', async () => {
    let attempt = 0
    const { store, stub } = await signedInStore({
      [PATHS.logout]: () => {
        attempt += 1
        return attempt === 1 ? errorResponse(500, 'internal_error', '') : emptyResponse(204)
      },
    })

    const failed = await store.logout()
    expect(failed.status).toBe('unconfirmed')
    expect(store.state.phase).toBe('unconfirmed')

    const retried = await store.logout()

    expect(retried.status).toBe('revoked')
    expect(store.state.phase).toBe('anonymous')
    expect(store.state.user).toBeNull()
    expect(stub.countOf(PATHS.logout)).toBe(2)
  })

  it('退出过程中不会有 /me 之类的多余请求', async () => {
    const { store, stub } = await signedInStore({ [PATHS.logout]: emptyResponse(204) })
    const before = stub.calls.length

    await store.logout()
    await tick()

    expect(stub.calls.length).toBe(before + 1)
    expect(stub.countOf(PATHS.me)).toBe(1)
  })
})
