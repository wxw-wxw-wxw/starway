import { vi } from 'vitest'

/**
 * 前端边界的 fetch 替身。
 *
 * 它只模拟 HTTP 交换本身：状态码、扁平错误体、超时/中止信号。
 * 它**不**模拟浏览器对 Set-Cookie 的处理，因此任何基于它的测试
 * 都不能用来宣称「真实 Cookie 联调通过」。
 */

export interface RecordedCall {
  url: string
  method: string
  headers: Record<string, string>
  body: unknown
  hasBody: boolean
  credentials: string | undefined
  signal: AbortSignal | null | undefined
  /** 请求体是 FormData 时的**字段名**（不记录文件内容）。 */
  formFields?: string[]
  /** FormData 里文件字段的文件名，用于断言「恰好一个 file」。 */
  formFileNames?: string[]
}

export interface StubResponse {
  ok: boolean
  status: number
  headers: { get(name: string): string | null }
  text(): Promise<string>
  /** 事件流替身才需要；普通 JSON 响应为 null。 */
  body?: ReadableStream<Uint8Array> | null
}

export interface StubResponseInit {
  status?: number
  body?: unknown
  rawBody?: string
  headers?: Record<string, string>
  /** 0 表示没有正文（例如 204）。 */
  contentType?: string
  stream?: ReadableStream<Uint8Array>
}

export type StubHandler = (call: RecordedCall) => StubResponse | Promise<StubResponse>

export function makeResponse(init: StubResponseInit = {}): StubResponse {
  const status = init.status ?? 200
  const rawBody = init.rawBody ?? (init.body === undefined ? '' : JSON.stringify(init.body))
  const entries: Record<string, string> = { ...(init.headers ?? {}) }
  // 事件流响应本身没有 text 正文，但只要带了 stream 就必须给出 Content-Type，
  // 否则 httpOpenStream 会把它判成「不是事件流」。
  if (init.contentType !== undefined && (rawBody !== '' || init.stream !== undefined)) {
    entries['Content-Type'] = init.contentType
  }
  const headers = new Map(Object.entries(entries).map(([key, value]) => [key.toLowerCase(), value]))
  const response: StubResponse = {
    ok: status >= 200 && status < 300,
    status,
    headers: { get: (name) => headers.get(name.toLowerCase()) ?? null },
    text: () => Promise.resolve(rawBody),
    body: init.stream ?? null,
  }
  return response
}

/** 一个正常结束的事件流响应：把给定文本块按顺序推出去就关闭。 */
export function sseResponse(chunks: string[], status = 200): StubResponse {
  const encoder = new TextEncoder()
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(encoder.encode(chunk))
      }
      controller.close()
    },
  })
  return makeResponse({ status, contentType: 'text/event-stream; charset=utf-8', stream })
}

export interface ControlledSse {
  response: StubResponse
  push: (text: string) => void
  close: () => void
  /** 让流在 push 之前一直挂着，用来确定性地验证「停止接收」。 */
  fail: (error: Error) => void
}

/** 可手动推进的事件流：测试自己决定什么时候出下一帧、什么时候断。 */
export function controlledSse(): ControlledSse {
  const encoder = new TextEncoder()
  let controllerRef: ReadableStreamDefaultController<Uint8Array> | null = null
  let closed = false

  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      controllerRef = controller
    },
    cancel() {
      closed = true
    },
  })

  return {
    response: makeResponse({
      status: 200,
      contentType: 'text/event-stream; charset=utf-8',
      stream,
    }),
    push: (text) => {
      if (!closed && controllerRef !== null) {
        controllerRef.enqueue(encoder.encode(text))
      }
    },
    close: () => {
      if (!closed && controllerRef !== null) {
        closed = true
        controllerRef.close()
      }
    },
    fail: (error) => {
      if (!closed && controllerRef !== null) {
        closed = true
        controllerRef.error(error)
      }
    },
  }
}

export function jsonResponse(body: unknown, status = 200): StubResponse {
  return makeResponse({ body, status })
}

export function emptyResponse(status: number): StubResponse {
  return makeResponse({ status, rawBody: '' })
}

/** 后端失败响应的真实形状：扁平的 {code, message}，没有 error/data 包装。 */
export function errorResponse(status: number, code: string, message = ''): StubResponse {
  return makeResponse({ status, body: { code, message } })
}

export function rawResponse(rawBody: string, status = 200): StubResponse {
  return makeResponse({ rawBody, status })
}

function readHeaders(init: RequestInit | undefined): Record<string, string> {
  const raw = init?.headers
  if (raw === undefined) {
    return {}
  }
  if (Array.isArray(raw)) {
    return Object.fromEntries(raw)
  }
  if (typeof (raw as { forEach?: unknown }).forEach === 'function') {
    const out: Record<string, string> = {}
    ;(raw as Headers).forEach((value, key) => {
      out[key] = value
    })
    return out
  }
  return { ...(raw as Record<string, string>) }
}

interface ReadBodyResult {
  body: unknown
  hasBody: boolean
  formFields?: string[]
  formFileNames?: string[]
}

function readBody(init: RequestInit | undefined): ReadBodyResult {
  const raw = init?.body
  if (raw === undefined || raw === null) {
    return { body: undefined, hasBody: false }
  }
  if (typeof FormData !== 'undefined' && raw instanceof FormData) {
    const fields: string[] = []
    const fileNames: string[] = []
    for (const [key, value] of raw.entries()) {
      fields.push(key)
      if (typeof value !== 'string') {
        fileNames.push(value.name)
      }
    }
    // FormData 只记字段名与文件名，绝不把文件内容搬进断言。
    return { body: undefined, hasBody: true, formFields: fields, formFileNames: fileNames }
  }
  if (typeof raw !== 'string') {
    return { body: raw, hasBody: true }
  }
  try {
    return { body: JSON.parse(raw), hasBody: true }
  } catch {
    return { body: raw, hasBody: true }
  }
}

export function abortError(): Error {
  const error = new Error('The operation was aborted.')
  error.name = 'AbortError'
  return error
}

export interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (error: unknown) => void
}

/** 手动控制释放时机的 promise —— 用它确定性地验证竞态，而不是靠 sleep 赌先后。 */
export function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

/** 永不答复，直到请求自己的 AbortSignal 触发 —— 用来确定性地验证超时与竞态。 */
export function hangingResponse(signal: AbortSignal | null | undefined): Promise<StubResponse> {
  return new Promise<StubResponse>((_resolve, reject) => {
    if (signal === null || signal === undefined) {
      return
    }
    if (signal.aborted) {
      reject(abortError())
      return
    }
    signal.addEventListener('abort', () => reject(abortError()), { once: true })
  })
}

export interface FetchStub {
  calls: RecordedCall[]
  /** 只统计某个路径的调用次数，便于断言「只有一次 refresh」。 */
  countOf(pathFragment: string): number
  callsTo(pathFragment: string): RecordedCall[]
}

export function createFetchStub(handler: StubHandler): FetchStub {
  const calls: RecordedCall[] = []

  const fetchImpl = async (input: unknown, init?: RequestInit): Promise<StubResponse> => {
    const parsed = readBody(init)
    const call: RecordedCall = {
      url: String(input),
      method: (init?.method ?? 'GET').toUpperCase(),
      headers: readHeaders(init),
      body: parsed.body,
      hasBody: parsed.hasBody,
      credentials: init?.credentials,
      signal: init?.signal,
    }
    if (parsed.formFields !== undefined) {
      call.formFields = parsed.formFields
      call.formFileNames = parsed.formFileNames ?? []
    }
    calls.push(call)
    return await handler(call)
  }

  vi.stubGlobal('fetch', fetchImpl)

  return {
    calls,
    countOf: (pathFragment) => calls.filter((call) => call.url.includes(pathFragment)).length,
    callsTo: (pathFragment) => calls.filter((call) => call.url.includes(pathFragment)),
  }
}

/** 按顺序消费响应；用完后抛错，避免测试悄悄漏掉一次请求。 */
export function sequenceHandler(
  responses: Array<StubResponse | (() => StubResponse)>,
): StubHandler {
  let index = 0
  return () => {
    const next = responses[index]
    index += 1
    if (next === undefined) {
      throw new Error(`fetch stub 收到了计划外的第 ${index} 次请求`)
    }
    return typeof next === 'function' ? next() : next
  }
}
