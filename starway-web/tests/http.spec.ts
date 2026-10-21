import { describe, expect, it, vi } from 'vitest'

import { ApiCode, ApiError, isExplicitSessionExpiry, isUnconfirmedFailure } from '@/api/errors'
import { httpRequest } from '@/api/http'

import {
  abortError,
  createFetchStub,
  emptyResponse,
  errorResponse,
  hangingResponse,
  jsonResponse,
  rawResponse,
} from './helpers/fetchStub'

describe('HTTP 边界', () => {
  it('成功响应解析 JSON 并带状态码', async () => {
    createFetchStub(() => jsonResponse({ ok: true }, 200))
    const result = await httpRequest('/api/v1/me')
    expect(result.status).toBe(200)
    expect(result.json).toEqual({ ok: true })
    expect(result.hasBody).toBe(true)
  })

  it('204 无正文不报错', async () => {
    createFetchStub(() => emptyResponse(204))
    const result = await httpRequest('/api/v1/auth/logout', { method: 'POST' })
    expect(result.status).toBe(204)
    expect(result.hasBody).toBe(false)
    expect(result.json).toBeUndefined()
  })

  it('同源 credentials', async () => {
    const stub = createFetchStub(() => jsonResponse({}))
    await httpRequest('/api/v1/me')
    expect(stub.calls[0]?.credentials).toBe('same-origin')
  })

  it('带 body 时设置 JSON Content-Type 并保留自定义头', async () => {
    const stub = createFetchStub(() => jsonResponse({}))
    await httpRequest('/api/v1/auth/login', {
      method: 'POST',
      body: { username: 'alice', password: 'x' },
      headers: { 'X-Starway-CSRF': 'token-value' },
    })
    const call = stub.calls[0]
    expect(call?.headers['Content-Type']).toBe('application/json')
    expect(call?.headers['X-Starway-CSRF']).toBe('token-value')
    expect(call?.body).toEqual({ username: 'alice', password: 'x' })
  })

  it('非 2xx 抛出扁平的 {code,message} 错误', async () => {
    createFetchStub(() => errorResponse(401, 'invalid_credentials', '用户名或密码错误'))
    await expect(httpRequest('/api/v1/auth/login', { method: 'POST' })).rejects.toMatchObject({
      name: 'ApiError',
      reason: 'http',
      status: 401,
      code: 'invalid_credentials',
    })
  })

  it('失败响应是 HTML 或空正文时给出合成错误码，不声称知道原因', async () => {
    createFetchStub(() => rawResponse('<html>bad gateway</html>', 502))
    await expect(httpRequest('/api/v1/me')).rejects.toMatchObject({
      reason: 'http',
      status: 502,
      code: ApiCode.unexpectedStatus,
    })
  })

  it('解析 Retry-After', async () => {
    createFetchStub(() =>
      makeWithHeaders(429, { code: 'rate_limited', message: '' }, { 'Retry-After': '7' }),
    )
    await expect(httpRequest('/api/v1/auth/login', { method: 'POST' })).rejects.toMatchObject({
      status: 429,
      code: 'rate_limited',
      retryAfterSeconds: 7,
    })
  })

  it('网络失败归类为 network，且不透传底层异常文本', async () => {
    createFetchStub(() => {
      throw new TypeError('Failed to fetch http://127.0.0.1:8080/secret?token=abc')
    })
    const error = await httpRequest('/api/v1/me').catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(ApiError)
    expect((error as ApiError).reason).toBe('network')
    expect((error as ApiError).message).not.toContain('token=abc')
  })

  it('默认 10 秒超时，且结果标记为未确认', async () => {
    vi.useFakeTimers()
    createFetchStub((call) => hangingResponse(call.signal))

    const pending = httpRequest('/api/v1/me')
    const assertion = expect(pending).rejects.toMatchObject({
      reason: 'timeout',
      code: ApiCode.requestTimeout,
    })

    await vi.advanceTimersByTimeAsync(9_999)
    await vi.advanceTimersByTimeAsync(1)
    await assertion
  })

  it('调用方中止归类为 aborted', async () => {
    createFetchStub((call) => hangingResponse(call.signal))
    const controller = new AbortController()
    const pending = httpRequest('/api/v1/me', { signal: controller.signal })
    const assertion = expect(pending).rejects.toMatchObject({ reason: 'aborted' })
    controller.abort()
    await assertion
  })

  it('传入已中止的 signal 立即失败', async () => {
    createFetchStub((call) => hangingResponse(call.signal))
    const controller = new AbortController()
    controller.abort()
    await expect(httpRequest('/api/v1/me', { signal: controller.signal })).rejects.toMatchObject({
      reason: 'aborted',
    })
  })

  it('超时后即使请求稍后失败也不改变超时归类', async () => {
    vi.useFakeTimers()
    createFetchStub(
      (call) =>
        new Promise((_resolve, reject) => {
          call.signal?.addEventListener('abort', () => reject(abortError()), { once: true })
        }),
    )
    const pending = httpRequest('/api/v1/me', { timeoutMs: 50 })
    const assertion = expect(pending).rejects.toMatchObject({ reason: 'timeout' })
    await vi.advanceTimersByTimeAsync(50)
    await assertion
  })
})

describe('错误分类口径', () => {
  function apiError(init: {
    reason: 'network' | 'timeout' | 'http'
    status?: number
    code: string
  }) {
    return new ApiError({
      reason: init.reason,
      status: init.status ?? 0,
      code: init.code,
      message: 'test',
    })
  }

  it('只有 401 算明确失效', () => {
    expect(isExplicitSessionExpiry(apiError({ reason: 'http', status: 401, code: 'x' }))).toBe(true)
    expect(isExplicitSessionExpiry(apiError({ reason: 'http', status: 403, code: 'x' }))).toBe(
      false,
    )
    expect(isExplicitSessionExpiry(apiError({ reason: 'network', code: 'x' }))).toBe(false)
  })

  it('网络、超时、409/429/5xx 都算未确认', () => {
    expect(isUnconfirmedFailure(apiError({ reason: 'network', code: ApiCode.networkError }))).toBe(
      true,
    )
    expect(
      isUnconfirmedFailure(apiError({ reason: 'timeout', code: ApiCode.requestTimeout })),
    ).toBe(true)
    expect(
      isUnconfirmedFailure(apiError({ reason: 'http', status: 409, code: 'refresh_conflict' })),
    ).toBe(true)
    expect(
      isUnconfirmedFailure(apiError({ reason: 'http', status: 429, code: 'rate_limited' })),
    ).toBe(true)
    expect(
      isUnconfirmedFailure(apiError({ reason: 'http', status: 503, code: 'auth_unavailable' })),
    ).toBe(true)
    expect(
      isUnconfirmedFailure(
        apiError({ reason: 'http', status: 502, code: ApiCode.unexpectedStatus }),
      ),
    ).toBe(true)
  })

  it('明确的 4xx 拒绝不是未确认', () => {
    expect(
      isUnconfirmedFailure(apiError({ reason: 'http', status: 401, code: 'invalid_credentials' })),
    ).toBe(false)
    expect(
      isUnconfirmedFailure(apiError({ reason: 'http', status: 403, code: 'user_disabled' })),
    ).toBe(false)
  })
})

function makeWithHeaders(
  status: number,
  body: unknown,
  headers: Record<string, string>,
): ReturnType<typeof jsonResponse> {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: {
      get: (name: string) => {
        const hit = Object.entries(headers).find(
          ([key]) => key.toLowerCase() === name.toLowerCase(),
        )
        return hit === undefined ? null : hit[1]
      },
    },
    text: () => Promise.resolve(JSON.stringify(body)),
  }
}
