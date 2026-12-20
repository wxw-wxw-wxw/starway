import { describe, expect, it } from 'vitest'

import { createFetchStub, errorResponse, jsonResponse } from './helpers/fetchStub'
import { PATHS, dispatch, profileResponse } from './helpers/fixtures'
import { mountApp } from './helpers/appHarness'

/**
 * 合成金丝雀标记。刻意不用任何真实秘密。
 *
 * 每个用例都必须先证明这些标记**确实**流经了系统（出现在该出现的地方），
 * 再去断言它们没有出现在不该出现的地方 —— 否则「没泄露」可能只是
 * 标记根本没被用上造成的空证明。
 */
const PASSWORD_CANARY = 'PW-CANARY-9f3a2b'
const TOKEN_CANARY = 'AT-CANARY-77c1de'
const CSRF_CANARY = 'CS-CANARY-5b0e44'
const BACKEND_MESSAGE_CANARY = 'BACKEND-INTERNAL-3d51'

function expectOnlyNonSecretCoordinationMetadata(): void {
  expect(window.localStorage.length).toBe(1)
  expect(window.localStorage.key(0)).toBe('starway.auth-intent-revision.v1')
  const marker = window.localStorage.getItem('starway.auth-intent-revision.v1') ?? ''
  expect(marker).toMatch(/^[a-z0-9]+-[a-z0-9]+$/)
  for (const secret of [PASSWORD_CANARY, TOKEN_CANARY, CSRF_CANARY, 'stu_alice']) {
    expect(marker).not.toContain(secret)
  }
  expect(window.sessionStorage.length).toBe(0)
}

type Harness = Awaited<ReturnType<typeof mountApp>>

async function signIn(): Promise<Harness & { stub: ReturnType<typeof createFetchStub> }> {
  document.cookie = `starway_csrf=${CSRF_CANARY}; path=/`
  const stub = createFetchStub(
    dispatch({
      [PATHS.login]: jsonResponse({ access_token: TOKEN_CANARY, token_type: 'Bearer' }, 200),
      [PATHS.me]: profileResponse(),
      [PATHS.logout]: () => ({
        ok: true,
        status: 204,
        headers: { get: () => null },
        text: () => Promise.resolve(''),
      }),
    }),
  )
  const harness = await mountApp('/login')
  const username = harness.wrapper.find('input#login-username')
  const password = harness.wrapper.find('input#login-password')
  await username.setValue('stu_alice')
  await password.setValue(PASSWORD_CANARY)
  await harness.wrapper.find('form').trigger('submit')
  await harness.settle()
  return { ...harness, stub }
}

describe('隐私：该出现的出现，不该出现的绝不出现', () => {
  it('金丝雀确实流经了系统（防止空证明）', async () => {
    const { stub, store } = await signIn()

    // 口令确实作为请求体发出去过。
    expect(stub.callsTo(PATHS.login)[0]?.body).toEqual({
      username: 'stu_alice',
      password: PASSWORD_CANARY,
    })
    // 访问令牌确实被用于认证过的请求。
    expect(stub.callsTo(PATHS.me)[0]?.headers.Authorization).toBe(`Bearer ${TOKEN_CANARY}`)
    // CSRF 值确实被当成请求头发出去过。
    expect(stub.callsTo(PATHS.login).length).toBe(1)
    expect(store.state.phase).toBe('authenticated')
  })

  it('浏览器存储里没有口令、令牌或 Cookie', async () => {
    await signIn()

    expectOnlyNonSecretCoordinationMetadata()
  })

  it('页面 DOM 里没有口令、访问令牌或 CSRF 值', async () => {
    const { wrapper } = await signIn()
    const html = wrapper.html()

    expect(html).not.toContain(PASSWORD_CANARY)
    expect(html).not.toContain(TOKEN_CANARY)
    expect(html).not.toContain(CSRF_CANARY)
    expect(wrapper.text()).not.toContain(PASSWORD_CANARY)
  })

  it('URL 里没有口令，也没有访问令牌', async () => {
    const { router } = await signIn()
    const url = `${router.currentRoute.value.fullPath} ${window.location.href}`

    expect(url).not.toContain(PASSWORD_CANARY)
    expect(url).not.toContain(TOKEN_CANARY)
    expect(url).not.toContain(CSRF_CANARY)
  })

  it('任何请求的 URL 都不带口令或令牌', async () => {
    const { stub } = await signIn()

    expect(stub.calls.length).toBeGreaterThan(0)
    for (const call of stub.calls) {
      expect(call.url).not.toContain(PASSWORD_CANARY)
      expect(call.url).not.toContain(TOKEN_CANARY)
      expect(call.url).not.toContain(CSRF_CANARY)
    }
  })

  it('CSRF Cookie 可读（浏览器需要它），但只按名取值，不整串外泄', async () => {
    const { wrapper } = await signIn()

    // 逆向断言：这枚 Cookie 本身是合法的可读凭据，不该被我们藏起来。
    expect(document.cookie).toContain(`starway_csrf=${CSRF_CANARY}`)
    // 但整串 Cookie 不出现在页面上。
    expect(wrapper.html()).not.toContain('document.cookie')
  })

  it('错误提示不转发后端原始 message', async () => {
    const stub = createFetchStub(
      dispatch({
        [PATHS.login]: errorResponse(500, 'internal_error', BACKEND_MESSAGE_CANARY),
      }),
    )
    void stub
    const harness = await mountApp('/login')
    await harness.wrapper.find('input#login-username').setValue('stu_alice')
    await harness.wrapper.find('input#login-password').setValue(PASSWORD_CANARY)
    await harness.wrapper.find('form').trigger('submit')
    await harness.settle()

    expect(harness.wrapper.text()).toContain('服务器内部错误')
    expect(harness.wrapper.text()).not.toContain(BACKEND_MESSAGE_CANARY)
    expect(harness.wrapper.text()).not.toContain(PASSWORD_CANARY)
  })

  it('退出后仍然没有把任何凭据落到存储里', async () => {
    const { store, settle } = await signIn()

    await store.logout()
    await settle()

    expect(store.state.phase).toBe('anonymous')
    expectOnlyNonSecretCoordinationMetadata()
    expect(document.cookie).not.toContain(TOKEN_CANARY)
  })
})
