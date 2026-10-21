import { expect } from 'vitest'

import { createSessionStore } from '@/auth/sessionStore'
import type { SessionStore } from '@/auth/sessionStore'

import { createFetchStub } from './fetchStub'
import type { FetchStub, StubHandler, StubResponse } from './fetchStub'
import { PATHS, dispatch, profileResponse, setCsrfCookie, tokenResponse } from './fixtures'

export const ACCESS_TOKEN = 'access-token-1'
export const LOGIN_USERNAME = 'stu_alice'
export const LOGIN_PASSWORD = 'a-valid-looking-password'

export interface SignedIn {
  store: SessionStore
  stub: FetchStub
}

/** 先真实登录到已认证态，再叠加本次用例关心的路由。 */
export async function signedInStore(
  extraRoutes: Record<string, StubHandler | StubResponse> = {},
): Promise<SignedIn> {
  setCsrfCookie()
  const stub = createFetchStub(
    dispatch({
      [PATHS.login]: tokenResponse(ACCESS_TOKEN),
      [PATHS.me]: profileResponse(),
      ...extraRoutes,
    }),
  )
  const store = createSessionStore()
  const result = await store.login(LOGIN_USERNAME, LOGIN_PASSWORD)
  expect(result.ok).toBe(true)
  expect(store.state.phase).toBe('authenticated')
  return { store, stub }
}
