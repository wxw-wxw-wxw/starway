import { describe, expect, it } from 'vitest'

import { createSessionStore } from '@/auth/sessionStore'

import {
  createDeferred,
  createFetchStub,
  emptyResponse,
  errorResponse,
  jsonResponse,
} from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  dispatch,
  profileResponse,
  setCsrfCookie,
  tokenResponse,
} from './helpers/fixtures'
import { ACCESS_TOKEN, signedInStore } from './helpers/signedIn'

/**
 * 交付审查（2026-10-16）里 R1–R7 七条边界的正式用例。
 *
 * 这些是承重的：读请求的刷新必须落回会话状态，旧代次的结果既不能交付旧数据、
 * 也不能拿新会话去刷新，排队中的过时 Cookie 操作不能触网。
 */

const READ = '/api/v1/isolation-read'

const USER_B = { ...STUDENT_PROFILE, username: 'review_user_b' }

describe('R1–R3：读请求触发刷新之后的完整状态转移', () => {
  it('R1：新令牌要存回会话，后续读请求直接用新令牌、不再重复刷新', async () => {
    const { store, stub } = await signedInStore({
      [PATHS.refresh]: tokenResponse('review-new-token'),
      [READ]: (call) =>
        call.headers.Authorization === 'Bearer review-new-token'
          ? jsonResponse({ ok: true })
          : errorResponse(401, 'invalid_token'),
    })

    await store.authedReadJson(READ)
    await store.authedReadJson(READ)

    expect(stub.callsTo(READ).map((call) => call.headers.Authorization)).toEqual([
      `Bearer ${ACCESS_TOKEN}`,
      'Bearer review-new-token',
      'Bearer review-new-token',
    ])
    expect(stub.countOf(PATHS.refresh)).toBe(1)
  })

  it('R2：刷新明确失效后必须清掉已认证身份', async () => {
    const { store } = await signedInStore({
      [READ]: errorResponse(401, 'invalid_token'),
      [PATHS.refresh]: errorResponse(401, 'invalid_refresh_credentials'),
    })

    await store.authedReadJson(READ).catch(() => undefined)

    expect(store.isAuthenticated.value).toBe(false)
    expect(store.state.user).toBeNull()
  })

  it('R3：刷新暂不可用时不得被最初的 401 顶替', async () => {
    const { store } = await signedInStore({
      [READ]: errorResponse(401, 'invalid_token'),
      [PATHS.refresh]: errorResponse(503, 'auth_unavailable'),
    })

    const result = await store.authedReadJson(READ).catch((error: unknown) => error)

    expect(result).toMatchObject({ status: 503, code: 'auth_unavailable' })
  })

  it('R3 补充：刷新 409 冲突同样保留可恢复分类，不冒充会话失效', async () => {
    const { store } = await signedInStore({
      [READ]: errorResponse(401, 'invalid_token'),
      [PATHS.refresh]: errorResponse(409, 'refresh_conflict'),
    })

    const result = await store.authedReadJson(READ).catch((error: unknown) => error)

    expect(result).toMatchObject({ status: 409, code: 'refresh_conflict' })
    expect(store.isAuthenticated.value).toBe(true)
  })
})

describe('R4–R5：迟到的读请求不得影响新会话', () => {
  function isolationRoutes(plus: Record<string, unknown>) {
    let loginCount = 0
    return {
      ...plus,
      [PATHS.login]: () => tokenResponse(++loginCount === 1 ? 'review-A' : 'review-B'),
      [PATHS.me]: (call: { headers: Record<string, string> }) =>
        profileResponse(
          call.headers.Authorization === 'Bearer review-B' ? USER_B : STUDENT_PROFILE,
        ),
    }
  }

  it('R4：A 的读请求迟到成功，不得在登录 B 之后作为当前结果交付', async () => {
    const arrived = createDeferred<void>()
    const response = createDeferred<StubResponse>()
    const { store } = await signedInStore(
      isolationRoutes({
        [READ]: () => {
          arrived.resolve()
          return response.promise
        },
      }),
    )

    const old = store.authedReadJson(READ).then(
      (value) => ({ kind: 'success' as const, value }),
      (error: unknown) => ({ kind: 'error' as const, error }),
    )
    await arrived.promise
    expect((await store.login('review_user_b', 'review-password-b')).ok).toBe(true)
    response.resolve(jsonResponse({ privateOwner: 'A' }))

    expect((await old).kind).toBe('error')
    expect(store.state.user?.username).toBe(USER_B.username)
  })

  it('R5：A 的读请求迟到 401，不得触发 B 会话的刷新', async () => {
    const arrived = createDeferred<void>()
    const response = createDeferred<StubResponse>()
    const { store, stub } = await signedInStore(
      isolationRoutes({
        [PATHS.refresh]: errorResponse(401, 'invalid_refresh_credentials'),
        [READ]: () => {
          arrived.resolve()
          return response.promise
        },
      }),
    )

    const old = store.authedReadJson(READ).catch((error: unknown) => error)
    await arrived.promise
    await store.login('review_user_b', 'review-password-b')
    response.resolve(errorResponse(401, 'invalid_token'))
    await old

    expect(stub.countOf(PATHS.refresh)).toBe(0)
    expect(store.state.user?.username).toBe(USER_B.username)
  })
})

describe('R6–R7：退出与 Cookie 队列的生命周期', () => {
  it('R6：登录进行中调用退出必须作废它，不能先宣称已撤销再被登录复活', async () => {
    setCsrfCookie()
    const arrived = createDeferred<void>()
    const response = createDeferred<StubResponse>()
    createFetchStub(
      dispatch({
        [PATHS.login]: () => {
          arrived.resolve()
          return response.promise
        },
        [PATHS.me]: profileResponse(),
        [PATHS.logout]: emptyResponse(204),
      }),
    )
    const store = createSessionStore()

    const pending = store.login('review_user_a', 'review-password-a')
    await arrived.promise
    const outcome = await store.logout()
    response.resolve(tokenResponse('review-A'))
    await pending

    // 没有收到任何 204，所以不能宣称服务端会话已撤销。
    expect(outcome.status).not.toBe('revoked')
    expect(store.isAuthenticated.value).toBe(false)
    expect(store.state.user).toBeNull()
  })

  it('R7：排队期间被作废的 Cookie 操作出队后不得再发请求', async () => {
    setCsrfCookie()
    const arrived = createDeferred<void>()
    const response = createDeferred<StubResponse>()
    let refreshCount = 0
    const stub = createFetchStub(
      dispatch({
        [PATHS.refresh]: () => {
          refreshCount += 1
          if (refreshCount === 1) {
            arrived.resolve()
            return response.promise
          }
          return tokenResponse('review-new-session')
        },
        [PATHS.login]: tokenResponse('review-obsolete-login'),
        [PATHS.me]: profileResponse(),
      }),
    )
    const store = createSessionStore()

    const oldRestore = store.bootstrap()
    await arrived.promise
    const obsoleteLogin = store.login('review_user_a', 'review-password-a')
    const latestRestore = store.retryRestore()
    response.resolve(tokenResponse('review-old-session'))
    await Promise.all([oldRestore, obsoleteLogin, latestRestore])

    // 过时的登录请求根本没有发出去，也就无从改浏览器 Cookie。
    expect(stub.countOf(PATHS.login)).toBe(0)
    // 而最新一次恢复照常完成。
    expect(store.state.phase).toBe('authenticated')
  })

  it('R7 对照：正常顺序下登录请求照常发出，串行边界没有被误伤', async () => {
    setCsrfCookie()
    const { store, stub } = await signedInStore()
    expect(stub.countOf(PATHS.login)).toBe(1)
    expect(store.state.phase).toBe('authenticated')
  })
})

/**
 * 第二轮复核（`review_increment_02.md`）：旧退出的迟到结果。
 *
 * 旧退出 A 的请求还阻塞着，用户已经登录了 B。A 那个迟到的 401
 * 绝不能拿 B 的会话去刷新 —— 更不能借那次刷新清掉 B。
 */
describe('旧退出的迟到结果不得作废新登录', () => {
  type RouteValue = StubHandler | StubResponse

  async function runOldLogoutRace(refreshRoute: RouteValue) {
    const arrived = createDeferred<void>()
    const response = createDeferred<StubResponse>()
    let loginCount = 0
    const { store, stub } = await signedInStore({
      [PATHS.login]: () => tokenResponse(++loginCount === 1 ? 'review-A' : 'review-B'),
      [PATHS.me]: (call) =>
        profileResponse(
          call.headers.Authorization === 'Bearer review-B' ? USER_B : STUDENT_PROFILE,
        ),
      [PATHS.refresh]: refreshRoute,
      [READ]: (call) =>
        call.headers.Authorization === 'Bearer review-B'
          ? jsonResponse({ owner: 'B' })
          : errorResponse(401, 'invalid_token'),
      [PATHS.logout]: () => {
        arrived.resolve()
        return response.promise
      },
    })

    const oldLogout = store.logout()
    await arrived.promise
    // 用户不等旧退出有结果，直接登录 B（立刻作废旧代次）。
    const newLogin = store.login('review_user_b', 'review-password-b')
    response.resolve(errorResponse(401, 'invalid_token'))
    const [logoutOutcome] = await Promise.all([oldLogout, newLogin])

    return { store, stub, logoutOutcome }
  }

  /** 无论那次刷新本来会是什么结果，都不该发生。 */
  async function expectOldLogoutInert(refreshRoute: RouteValue): Promise<void> {
    const { store, stub, logoutOutcome } = await runOldLogoutRace(refreshRoute)

    // 旧退出不宣称任何结论，也不碰当前身份与提示。
    expect(logoutOutcome.status).toBe('unconfirmed')
    expect(stub.countOf(PATHS.refresh)).toBe(0)
    expect(stub.countOf(PATHS.logout)).toBe(1)

    expect(store.isAuthenticated.value).toBe(true)
    expect(store.state.user?.username).toBe(USER_B.username)
    expect(store.state.notice).toBe('')

    // 新账号的后续读取不受影响。
    const read = await store.authedReadJson(READ)
    expect(read.json).toEqual({ owner: 'B' })
    expect(stub.callsTo(READ)).toHaveLength(1)
  }

  it('对照：正常收到 204 的退出仍然是 revoked', async () => {
    const { store } = await signedInStore({ [PATHS.logout]: emptyResponse(204) })
    expect((await store.logout()).status).toBe('revoked')
    expect(store.isAuthenticated.value).toBe(false)
  })

  it('旧退出迟到 401，而那次刷新本来会「明确失效」：不得刷新，也不得清掉 B', async () => {
    await expectOldLogoutInert(errorResponse(401, 'invalid_refresh_credentials'))
  })

  it('旧退出迟到 401，而那次刷新本来会成功：同样不得刷新', async () => {
    await expectOldLogoutInert(tokenResponse('refresh-would-have-worked'))
  })

  it('旧退出迟到 401，而那次刷新本来会「暂不可用」：同样不得刷新', async () => {
    await expectOldLogoutInert(errorResponse(503, 'auth_unavailable'))
  })

  it('本操作自己的「刷新明确失效」结论仍然有效：正常退出链路没有被挡死', async () => {
    const { store } = await signedInStore({
      [PATHS.logout]: errorResponse(401, 'missing_token'),
      [PATHS.refresh]: errorResponse(401, 'invalid_refresh_credentials'),
    })

    const outcome = await store.logout()

    // 这一支是本次退出自己在代次仍归属自己时确认的，必须照常完成。
    expect(outcome.status).toBe('left')
    expect(store.isAuthenticated.value).toBe(false)
    expect(store.state.user).toBeNull()
  })
})
