import { afterEach, describe, expect, it, vi } from 'vitest'
import { COOKIE_LOCK_WAIT_MS, createCookieCoordinator } from '@/auth/cookieCoordinator'
import { createSessionStore } from '@/auth/sessionStore'
import { createDeferred, createFetchStub, errorResponse } from './helpers/fetchStub'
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
import { flushPromises } from '@vue/test-utils'

function locks() {
  let tail = Promise.resolve()
  const request = vi.fn(
    (_name: string, options: { signal: AbortSignal }, callback: () => Promise<unknown>) => {
      const acquired = tail.then(async () => {
        if (options.signal.aborted) throw new DOMException('aborted', 'AbortError')
        return callback()
      })
      tail = acquired.then(
        () => undefined,
        () => undefined,
      )
      return new Promise((resolve, reject) => {
        options.signal.addEventListener(
          'abort',
          () => reject(new DOMException('aborted', 'AbortError')),
          { once: true },
        )
        acquired.then(resolve, reject)
      })
    },
  )
  Object.defineProperty(navigator, 'locks', { configurable: true, value: { request } })
  return request
}
afterEach(() => {
  Reflect.deleteProperty(navigator, 'locks')
  vi.unstubAllGlobals()
})

describe('origin-scoped cookie coordination', () => {
  it('an obsolete queued broadcast cannot invalidate a newer login intent', () => {
    locks()
    const channels: { onmessage: ((event: MessageEvent) => void) | null }[] = []
    class Channel {
      onmessage: ((event: MessageEvent) => void) | null = null
      constructor() {
        channels.push(this)
      }
      postMessage = vi.fn()
      close = vi.fn()
    }
    vi.stubGlobal('BroadcastChannel', Channel)
    const invalidated = vi.fn()
    const a = createCookieCoordinator(vi.fn())
    const b = createCookieCoordinator(invalidated)
    a.announceIdentityChange()
    const old = localStorage.getItem('starway.auth-intent-revision.v1')
    b.announceIdentityChange()
    channels[1]?.onmessage?.(
      new MessageEvent('message', {
        data: {
          version: 1,
          type: 'identity_changed',
          revision: old,
        },
      }),
    )
    expect(invalidated).not.toHaveBeenCalled()
    expect(b.isCurrent()).toBe(true)
    a.close()
    b.close()
  })

  it('a delivered peer broadcast invalidates work already running under the old marker', async () => {
    locks()
    const channels: { onmessage: ((event: MessageEvent) => void) | null }[] = []
    class Channel {
      onmessage: ((event: MessageEvent) => void) | null = null
      constructor() {
        channels.push(this)
      }
      postMessage = vi.fn()
      close = vi.fn()
    }
    vi.stubGlobal('BroadcastChannel', Channel)
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const invalidated = vi.fn()
    const a = createCookieCoordinator(invalidated)
    const b = createCookieCoordinator(vi.fn())
    const old = a.run(
      async () => {
        await gate
        return 'old-token'
      },
      () => 'cancelled',
    )
    await Promise.resolve()
    await Promise.resolve()
    b.announceIdentityChange()
    channels[0]?.onmessage?.(
      new MessageEvent('message', {
        data: {
          version: 1,
          type: 'identity_changed',
          revision: localStorage.getItem('starway.auth-intent-revision.v1'),
        },
      }),
    )
    expect(invalidated).toHaveBeenCalledTimes(1)
    release()
    expect(await old).toBe('cancelled')
    a.close()
    b.close()
  })

  it('a late refresh 401 cannot clear the account established in another simulated tab', async () => {
    locks()
    setCsrfCookie()
    const gate = createDeferred<StubResponse>()
    let logins = 0
    createFetchStub(
      dispatch({
        [PATHS.login]: () => tokenResponse(++logins === 1 ? 'token-A' : 'token-B'),
        [PATHS.me]: (call) =>
          profileResponse(
            call.headers.Authorization === 'Bearer token-A' ? STUDENT_PROFILE : TEACHER_PROFILE,
          ),
        [PATHS.refresh]: () => gate.promise,
      }),
    )
    const a = createSessionStore()
    let b: ReturnType<typeof createSessionStore> | null = null
    try {
      await a.login('account-a', 'synthetic-password')
      b = createSessionStore()
      const old = a.refresh()
      await flushPromises()
      const next = b.login('account-b', 'synthetic-password')
      await flushPromises()
      expect(logins).toBe(1)
      gate.resolve(errorResponse(401, 'invalid_refresh_credentials'))
      expect((await old).kind).toBe('stale')
      expect((await next).ok).toBe(true)
      expect(b.state.user?.id).toBe(TEACHER_PROFILE.id)
      expect(b.isAuthenticated.value).toBe(true)
      expect(a.state.user).toBeNull()
    } finally {
      a.dispose?.()
      b?.dispose?.()
    }
  })

  it('two coordinators serialize cookie writes and read latest state only after lock acquisition', async () => {
    const request = locks()
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const a = createCookieCoordinator(vi.fn())
    const b = createCookieCoordinator(vi.fn())
    let cookie = 'old'
    const second = vi.fn(async () => cookie)
    const first = a.run(
      async () => {
        await gate
        cookie = 'rotated'
        return 'a'
      },
      () => 'cancelled',
    )
    const waiting = b.run(second, () => 'cancelled')
    await Promise.resolve()
    await Promise.resolve()
    expect(second).not.toHaveBeenCalled()
    release()
    expect(await first).toBe('a')
    expect(await waiting).toBe('rotated')
    expect(request).toHaveBeenCalledTimes(2)
    expect(request.mock.calls.map((call) => call[0])).toEqual([
      'starway.auth-cookie.v1',
      'starway.auth-cookie.v1',
    ])
    a.close()
    b.close()
  })

  it.each([false, true])(
    'a peer identity intent invalidates a late success/failure even before a channel message: throws=%s',
    async (throws) => {
      locks()
      let release!: () => void
      const gate = new Promise<void>((resolve) => {
        release = resolve
      })
      const invalidated = vi.fn()
      const a = createCookieCoordinator(invalidated)
      const b = createCookieCoordinator(vi.fn())
      const first = a.run(
        async () => {
          await gate
          if (throws) throw new Error('old')
          return 'old-token'
        },
        () => 'cancelled',
      )
      await Promise.resolve()
      await Promise.resolve()
      b.announceIdentityChange()
      release()
      expect(await first).toBe('cancelled')
      expect(invalidated).toHaveBeenCalledTimes(1)
      expect(
        [...Array(localStorage.length)]
          .map((_, index) => localStorage.getItem(localStorage.key(index)!))
          .join(''),
      ).not.toContain('old-token')
      a.close()
      b.close()
    },
  )

  it('lock acquisition timeout is bounded and never runs the waiting network callback', async () => {
    vi.useFakeTimers()
    locks()
    let release!: () => void
    const a = createCookieCoordinator(vi.fn())
    const b = createCookieCoordinator(vi.fn())
    const first = a.run(
      () =>
        new Promise<string>((resolve) => {
          release = () => resolve('done')
        }),
      () => 'cancelled',
    )
    await Promise.resolve()
    await Promise.resolve()
    const network = vi.fn(async () => 'unexpected')
    const second = b.run(network, () => 'cancelled').catch((error: unknown) => error)
    await vi.advanceTimersByTimeAsync(COOKIE_LOCK_WAIT_MS + 1)
    expect(await second).toMatchObject({ code: 'request_timeout' })
    expect(network).not.toHaveBeenCalled()
    release()
    await first
    await Promise.resolve()
    expect(network).not.toHaveBeenCalled()
    a.close()
    b.close()
  })
})
