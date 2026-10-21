import { ApiCode, ApiError } from './errors'

export type HttpMethod = 'GET' | 'HEAD' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

export interface HttpRequestOptions {
  method?: HttpMethod
  /**
   * 会被 JSON.stringify 的对象，或一个 FormData。
   * FormData 原样交给 fetch —— **不设 Content-Type**，否则会破坏 multipart 的 boundary。
   */
  body?: unknown
  headers?: Record<string, string>
  signal?: AbortSignal
  /** 前端超时。默认 10s；超时表示结果未确认。 */
  timeoutMs?: number
}

export interface HttpResult {
  status: number
  /** 解析成功的 JSON；无正文（如 204）或非 JSON 时为 undefined。 */
  json: unknown
  hasBody: boolean
  retryAfterSeconds: number | null
}

export const DEFAULT_TIMEOUT_MS = 10_000

/**
 * 事件流的**响应头**等待上限。
 *
 * 这刻意不是 A 那个「整个交换 10 秒」：SSE 是长连接，
 * 正文阶段的等待策略（无字节进展、总时长）由 stream 层各自负责。
 * 这里只是一个可测的前端等待常量，不声称改动了后端运行期限。
 */
export const SSE_HEADER_TIMEOUT_MS = 15_000

/**
 * 读取「非 2xx 错误正文」的上限。
 *
 * 头阶段有超时、正文阶段却无界，是真实的挂起来源：服务端只给了响应头、
 * 正文一直不结束时，既等不到超时也无法被调用方取消。错误正文本来也很小。
 */
export const ERROR_BODY_TIMEOUT_MS = 5_000

function isFormData(value: unknown): value is FormData {
  return typeof FormData !== 'undefined' && value instanceof FormData
}

/**
 * 浏览器请求走的都是同源相对路径 `/api/v1/...`，由 Vite 代理转发到 Go。
 * 默认不加前缀；只有显式配置 VITE_API_BASE 时才改，且不得在其中放秘密。
 */
function buildUrl(path: string): string {
  const base = import.meta.env.VITE_API_BASE ?? ''
  if (base === '') {
    return path
  }
  return `${base.replace(/\/+$/, '')}${path.startsWith('/') ? path : `/${path}`}`
}

function parseRetryAfter(raw: string | null): number | null {
  if (raw === null) {
    return null
  }
  const seconds = Number.parseInt(raw.trim(), 10)
  if (!Number.isFinite(seconds) || seconds < 0) {
    return null
  }
  return seconds
}

export function parseErrorBody(rawText: string): { code: string; message: string } {
  if (rawText.trim() === '') {
    return { code: ApiCode.unexpectedStatus, message: '' }
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(rawText)
  } catch {
    return { code: ApiCode.unexpectedStatus, message: '' }
  }
  if (typeof parsed !== 'object' || parsed === null) {
    return { code: ApiCode.unexpectedStatus, message: '' }
  }
  const record = parsed as Record<string, unknown>
  const code =
    typeof record.code === 'string' && record.code !== '' ? record.code : ApiCode.unexpectedStatus
  const message = typeof record.message === 'string' ? record.message : ''
  return { code, message }
}

function parseJsonOrUndefined(rawText: string): unknown {
  if (rawText.trim() === '') {
    return undefined
  }
  try {
    return JSON.parse(rawText)
  } catch {
    return undefined
  }
}

function hasHeader(headers: Record<string, string>, name: string): boolean {
  const lower = name.toLowerCase()
  return Object.keys(headers).some((key) => key.toLowerCase() === lower)
}

interface PreparedRequest {
  method: HttpMethod
  headers: Record<string, string>
  body: BodyInit | undefined
}

/** 统一准备请求：FormData 不设 Content-Type，JSON 才设。 */
function prepareRequest(
  method: HttpMethod,
  body: unknown,
  headers: Record<string, string>,
  accept: string,
): PreparedRequest {
  const requestHeaders: Record<string, string> = { Accept: accept, ...headers }
  let payload: BodyInit | undefined
  if (body !== undefined) {
    if (isFormData(body)) {
      // 让浏览器自己生成含 boundary 的 Content-Type。
      payload = body
    } else {
      payload = JSON.stringify(body)
      if (!hasHeader(requestHeaders, 'content-type')) {
        requestHeaders['Content-Type'] = 'application/json'
      }
    }
  }
  return { method, headers: requestHeaders, body: payload }
}

/**
 * 单一 HTTP 边界：负责超时、同源 credentials、非 2xx 的扁平错误解析。
 *
 * 刻意不做认证、不做刷新、不做重试——那些只在 auth 层发生，
 * 以免任意 POST 被自动重放。
 */
export async function httpRequest(
  path: string,
  options: HttpRequestOptions = {},
): Promise<HttpResult> {
  const { method = 'GET', body, headers = {}, signal, timeoutMs = DEFAULT_TIMEOUT_MS } = options

  const controller = new AbortController()
  let timedOut = false
  let callerAborted = false

  const onCallerAbort = (): void => {
    callerAborted = true
    controller.abort()
  }

  if (signal !== undefined) {
    if (signal.aborted) {
      callerAborted = true
      controller.abort()
    } else {
      signal.addEventListener('abort', onCallerAbort, { once: true })
    }
  }

  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)

  const prepared = prepareRequest(method, body, headers, 'application/json')

  let response: Response
  let rawText: string
  try {
    response = await fetch(buildUrl(path), {
      method: prepared.method,
      headers: prepared.headers,
      body: prepared.body,
      // 同源语义：走 Vite 代理时登录/刷新/退出由浏览器处理 Set-Cookie。
      credentials: 'same-origin',
      signal: controller.signal,
    })
    // 在这里读完正文，让 10s 超时覆盖整个交换过程，而不是只覆盖响应头。
    rawText = await response.text()
  } catch {
    if (timedOut) {
      throw new ApiError({
        reason: 'timeout',
        code: ApiCode.requestTimeout,
        message: 'request timed out',
      })
    }
    if (callerAborted || controller.signal.aborted) {
      throw new ApiError({
        reason: 'aborted',
        code: ApiCode.requestAborted,
        message: 'request aborted',
      })
    }
    // 刻意不透传底层异常文本：它可能带有请求 URL 等细节。
    throw new ApiError({
      reason: 'network',
      code: ApiCode.networkError,
      message: 'network request failed',
    })
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onCallerAbort)
  }

  const retryAfterSeconds = parseRetryAfter(response.headers.get('Retry-After'))

  if (!response.ok) {
    const parsed = parseErrorBody(rawText)
    throw new ApiError({
      reason: 'http',
      status: response.status,
      code: parsed.code,
      message: parsed.message,
      retryAfterSeconds,
    })
  }

  return {
    status: response.status,
    json: parseJsonOrUndefined(rawText),
    hasBody: rawText.trim() !== '',
    retryAfterSeconds,
  }
}

export interface StreamOpenOptions {
  method?: HttpMethod
  body?: unknown
  headers?: Record<string, string>
  signal?: AbortSignal
  headerTimeoutMs?: number
}

export interface StreamResponse {
  status: number
  contentType: string | null
  /** 已确认是事件流；调用方负责取消与释放锁。 */
  body: ReadableStream<Uint8Array>
}

/**
 * 打开一个事件流：**不读正文**，把 Response 的 body 交给 stream 层。
 *
 * 与 httpRequest 的区别（这是本批允许的最小扩展，不是第二套请求栈）：
 * - 只等响应头（默认 15s），正文阶段的等待上限由调用方各自设置；
 * - 非 2xx 时后端的正文是普通 JSON，按 A 的扁平错误解析后抛错；
 * - 2xx 但 Content-Type 不是 text/event-stream（例如 200 HTML）也抛错，
 *   不把它当成流式成功。
 *
 * 调用方中止信号的关联会保留到流结束：取消时 fetch 的正文会一并失败。
 */
export async function httpOpenStream(
  path: string,
  options: StreamOpenOptions = {},
): Promise<StreamResponse> {
  const {
    method = 'POST',
    body,
    headers = {},
    signal,
    headerTimeoutMs = SSE_HEADER_TIMEOUT_MS,
  } = options

  const controller = new AbortController()
  let headerTimedOut = false
  let callerAborted = false

  const onCallerAbort = (): void => {
    callerAborted = true
    controller.abort()
  }

  if (signal !== undefined) {
    if (signal.aborted) {
      callerAborted = true
      controller.abort()
    } else {
      signal.addEventListener('abort', onCallerAbort, { once: true })
    }
  }

  const timer = setTimeout(() => {
    headerTimedOut = true
    controller.abort()
  }, headerTimeoutMs)

  const prepared = prepareRequest(method, body, headers, 'text/event-stream')

  let response: Response
  try {
    response = await fetch(buildUrl(path), {
      method: prepared.method,
      headers: prepared.headers,
      body: prepared.body,
      credentials: 'same-origin',
      signal: controller.signal,
    })
  } catch {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onCallerAbort)
    if (headerTimedOut) {
      throw new ApiError({
        reason: 'timeout',
        code: ApiCode.streamHeaderTimeout,
        message: 'stream header timeout',
      })
    }
    if (callerAborted || controller.signal.aborted) {
      throw new ApiError({
        reason: 'aborted',
        code: ApiCode.requestAborted,
        message: 'request aborted',
      })
    }
    throw new ApiError({
      reason: 'network',
      code: ApiCode.networkError,
      message: 'network request failed',
    })
  }

  // 响应头已经拿到：头阶段的定时器到此为止，流式正文阶段由调用方自己的上限负责。
  clearTimeout(timer)

  if (!response.ok) {
    // 错误正文也算「交换的一部分」：给它自己的有界上限，并且在这段读取期间
    // 保持调用方的取消关联。**必须竞速**：源不配合 abort 时（例如上游是自定义流），
    // `response.text()` 本身不会因为取消而结束，只有竞速才能保证一定有界。
    if (callerAborted) {
      controller.abort()
    }
    const outcome = await readTextBounded(response, signal, ERROR_BODY_TIMEOUT_MS)
    signal?.removeEventListener('abort', onCallerAbort)

    if (outcome.kind === 'aborted') {
      throw new ApiError({
        reason: 'aborted',
        code: ApiCode.requestAborted,
        message: 'request aborted',
      })
    }
    if (outcome.kind === 'timeout') {
      throw new ApiError({
        reason: 'timeout',
        code: ApiCode.requestTimeout,
        message: 'error body read timed out',
      })
    }
    const parsed = parseErrorBody(outcome.text)
    throw new ApiError({
      reason: 'http',
      status: response.status,
      code: parsed.code,
      message: parsed.message,
      retryAfterSeconds: parseRetryAfter(response.headers.get('Retry-After')),
    })
  }

  const contentType = response.headers.get('Content-Type')
  if (contentType === null || !contentType.toLowerCase().includes('text/event-stream')) {
    signal?.removeEventListener('abort', onCallerAbort)
    await cancelBodyBounded(response)
    throw new ApiError({
      reason: 'http',
      status: response.status,
      code: ApiCode.streamContentTypeInvalid,
      message: 'response is not an event stream',
    })
  }

  const body2 = response.body
  if (body2 === null) {
    signal?.removeEventListener('abort', onCallerAbort)
    throw new ApiError({
      reason: 'http',
      status: response.status,
      code: ApiCode.streamIncomplete,
      message: 'response body missing',
    })
  }

  return { status: response.status, contentType, body: body2 }
}

type BoundedText = { kind: 'text'; text: string } | { kind: 'timeout' } | { kind: 'aborted' }

// ————————————————————— 附件下载（有界二进制读取） —————————————————————

/**
 * 下载的默认上限。后端单个附件上限是 20 MiB，这里留出余量但**仍然有界**：
 * 「服务端说要给多少就给多少」不是一个可以接受的读取策略。
 */
export const MAX_DOWNLOAD_BYTES = 32 * 1024 * 1024
export const DOWNLOAD_TIMEOUT_MS = 60_000

export interface BinaryResponse {
  blob: Blob
  contentType: string
  /** **最终**响应上的 Content-Disposition（跨源时通常是 null，不代表失败）。 */
  contentDisposition: string | null
  byteLength: number
}

/**
 * 已授权附件的事实（来自 attempt/message DTO）。
 *
 * 有了它就不必按 Content-Type 猜「这到底是文件还是错误页」：
 * 后端允许的附件类型包括 `.json`、`.html` 等源码文件，JSON 不天然是 API 错误，
 * 所以真正的判据是「**长度与元数据一致**」+「不是扁平错误体」。
 */
export interface ExpectedAttachment {
  contentType: string
  sizeBytes: number
  /** 服务端登记的摘要（有就算，能算就核：这是最硬的「是不是同一个文件」证据）。 */
  sha256?: string
}

export interface DownloadOptions {
  headers?: Record<string, string>
  signal?: AbortSignal
  timeoutMs?: number
  maxBytes?: number
  /** 调用方从权威 DTO 拿到的附件事实；有它就能按事实校验，而不是按类型误拒。 */
  expected?: ExpectedAttachment
}

/**
 * 带认证的同源 GET，跟随真实重定向（后端在这里是 302 到短期签名地址），
 * 再把**有界**的字节读成一个临时 Blob。
 *
 * 刻意只用 `redirect: 'follow'` + 默认 CORS 行为：
 * - 浏览器自己处理重定向，**不会**把 Authorization 头复制给对象存储，
 *   我们也不手工把令牌/Cookie 塞进目标 URL；
 * - `redirect: 'manual'` 不能用来读跨源 Location（浏览器会给出 opaqueredirect，
 *   读不到内容），所以这里既不假装能读，也不绕过安全策略。
 *
 * 拒绝两类假成功：opaque 响应、以及内容其实是 JSON/HTML 的「错误正文冒充文件」。
 */
export async function httpDownload(
  path: string,
  options: DownloadOptions = {},
): Promise<BinaryResponse> {
  const {
    headers = {},
    signal,
    timeoutMs = DOWNLOAD_TIMEOUT_MS,
    maxBytes = MAX_DOWNLOAD_BYTES,
    expected,
  } = options

  const controller = new AbortController()
  let timedOut = false
  let callerAborted = false

  const onCallerAbort = (): void => {
    callerAborted = true
    controller.abort()
  }

  if (signal !== undefined) {
    if (signal.aborted) {
      callerAborted = true
      controller.abort()
    } else {
      signal.addEventListener('abort', onCallerAbort, { once: true })
    }
  }

  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)

  try {
    let response: Response
    try {
      response = await fetch(buildUrl(path), {
        method: 'GET',
        headers: { Accept: '*/*', ...headers },
        credentials: 'same-origin',
        // 默认就是 follow；显式写出来是为了表明这是有意行为。
        redirect: 'follow',
        signal: controller.signal,
      })
    } catch {
      throw downloadTransportError(timedOut, callerAborted, controller.signal.aborted)
    }

    if (response.type === 'opaque' || response.type === 'opaqueredirect') {
      throw new ApiError({
        reason: 'http',
        status: response.status,
        code: ApiCode.downloadOpaqueResponse,
        message: 'browser did not expose the downloaded response',
      })
    }

    if (!response.ok) {
      // 错误正文也必须**有界结算**：源不理会 abort 时，只 abort() 会让函数永远不返回。
      const read = await raceWithDeadline(
        readErrorTextSafe(response),
        controller,
        timeoutMs,
        signal,
      )
      if (read.kind !== 'text') {
        throw downloadTransportError(read.kind === 'timeout', read.kind === 'aborted', false)
      }
      const parsed = parseErrorBody(read.text)
      throw new ApiError({
        reason: 'http',
        status: response.status,
        code: parsed.code,
        message: parsed.message,
        retryAfterSeconds: parseRetryAfter(response.headers.get('Retry-After')),
      })
    }

    const contentType = response.headers.get('Content-Type') ?? ''

    const declared = Number.parseInt(response.headers.get('Content-Length') ?? '', 10)
    if (Number.isFinite(declared) && declared > maxBytes) {
      await cancelBodyBounded(response)
      throw new ApiError({
        reason: 'http',
        status: response.status,
        code: ApiCode.downloadTooLarge,
        message: 'attachment exceeds the local download limit',
      })
    }

    const bytes = await readBodyBounded(response, controller, maxBytes, timeoutMs, signal)

    /**
     * 200 之后到底是不是「文件」：
     * - 有权威元数据时，以**长度**为准（对象存储给的就是原对象字节）；
     * - 没有元数据时，只拦「扁平错误体」（`{code,message}`）——那才是 API 错误页冒充文件，
     *   而不是把所有 JSON/HTML 一概拒绝（后端本来就允许 .json/.html 源码附件）。
     */
    if (expected !== undefined) {
      /**
       * 有权威元数据时的判据，都是**可核对的既成事实**，不是按 MIME 一刀切：
       * 1. 长度必须等于登记长度（长度是必要条件，但**不是**身份证明）；
       * 2. 登记了 sha256 且运行环境能算摘要 → 逐字节等价性（最强的一条）；
       * 3. 正文是扁平错误体，而权威类型**本身不是** JSON/HTML 源码文件 → 判定为 API 错误页。
       *    （权威类型就是 json/html 时不做这条判断：合法的源码附件正文里完全可能出现 code 字段。）
       */
      if (bytes.byteLength !== expected.sizeBytes) {
        throw new ApiError({
          reason: 'http',
          status: response.status,
          code: ApiCode.downloadNotBinary,
          message: 'downloaded bytes do not match the attachment metadata',
        })
      }
      if (expected.sha256 !== undefined) {
        const digest = await sha256Hex(bytes)
        if (digest === null) {
          // 登记了摘要就不能无声跳过：缺能力/计算失败时**固定失败**，让用户重试，
          // 而不是把一个没校验过的字节当成已验证的文件保存下去。
          throw new ApiError({
            reason: 'local',
            status: response.status,
            code: ApiCode.downloadNotVerified,
            message: 'registered digest cannot be verified on this runtime',
          })
        }
        if (digest !== expected.sha256.toLowerCase()) {
          throw new ApiError({
            reason: 'http',
            status: response.status,
            code: ApiCode.downloadNotBinary,
            message: 'downloaded bytes do not match the registered digest',
          })
        }
      }
      if (!isSourceLikeType(expected.contentType) && looksLikeErrorEnvelope(bytes)) {
        throw new ApiError({
          reason: 'http',
          status: response.status,
          code: ApiCode.downloadNotBinary,
          message: 'response looks like an API error page, not an attachment',
        })
      }
    } else if (isSourceLikeType(contentType) && looksLikeErrorEnvelope(bytes)) {
      // 没有权威元数据时只按最保守的一条判：响应自称 JSON 且正文就是错误体。
      throw new ApiError({
        reason: 'http',
        status: response.status,
        code: ApiCode.downloadNotBinary,
        message: 'response looks like an API error page, not an attachment',
      })
    }

    const blob = new Blob([bytes as BlobPart], { type: contentType })
    return {
      blob,
      contentType,
      contentDisposition: response.headers.get('Content-Disposition'),
      byteLength: blob.size,
    }
  } catch (error) {
    if (error instanceof ApiError) {
      throw error
    }
    throw downloadTransportError(timedOut, callerAborted, controller.signal.aborted)
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onCallerAbort)
  }
}

function downloadTransportError(
  timedOut: boolean,
  callerAborted: boolean,
  aborted: boolean,
): ApiError {
  if (timedOut) {
    return new ApiError({
      reason: 'timeout',
      code: ApiCode.requestTimeout,
      message: 'download timed out',
    })
  }
  if (callerAborted || aborted) {
    return new ApiError({
      reason: 'aborted',
      code: ApiCode.requestAborted,
      message: 'download aborted',
    })
  }
  return new ApiError({
    reason: 'network',
    code: ApiCode.networkError,
    message: 'download failed',
  })
}

/** 错误正文本身也可能读不出来（跨源、被 abort）；读不到就当成空正文。 */
async function readErrorTextSafe(response: Response): Promise<string> {
  try {
    return await response.text()
  } catch {
    return ''
  }
}

type RacedText = { kind: 'text'; text: string } | { kind: 'timeout' } | { kind: 'aborted' }

/**
 * 让一个可能永远不 settle 的操作**一定有界结算**。
 *
 * 光调用 `controller.abort()` 是不够的：源（自定义流、不配合取消的实现）不会因此结束，
 * 于是函数永远挂在那里。这里与「超时」和「调用方取消」两条哨兵竞速 —— 与 SSE 边界同一套做法。
 */
async function raceWithDeadline(
  operation: Promise<string>,
  controller: AbortController,
  timeoutMs: number,
  signal: AbortSignal | undefined,
): Promise<RacedText> {
  let timer: ReturnType<typeof setTimeout> | null = null
  let onAbort: (() => void) | null = null
  const sentinel = new Promise<RacedText>((resolve) => {
    timer = setTimeout(() => {
      controller.abort()
      resolve({ kind: 'timeout' })
    }, timeoutMs)
    if (signal !== undefined) {
      if (signal.aborted) {
        resolve({ kind: 'aborted' })
        return
      }
      onAbort = () => {
        controller.abort()
        resolve({ kind: 'aborted' })
      }
      signal.addEventListener('abort', onAbort, { once: true })
    }
  })
  const wrapped = operation.then(
    (text): RacedText => ({ kind: 'text', text }),
    (): RacedText => ({ kind: 'text', text: '' }),
  )
  try {
    return await Promise.race([wrapped, sentinel])
  } finally {
    if (timer !== null) {
      clearTimeout(timer)
    }
    if (signal !== undefined && onAbort !== null) {
      signal.removeEventListener('abort', onAbort)
    }
  }
}

/** 字节读进内存（有上限）。读取本身也要与超时/取消竞速，不能只靠 abort。 */
async function readBodyBounded(
  response: Response,
  controller: AbortController,
  maxBytes: number,
  timeoutMs: number,
  signal: AbortSignal | undefined,
): Promise<Uint8Array> {
  const body = response.body
  if (body === null) {
    return new Uint8Array(0)
  }
  const reader = body.getReader()
  const chunks: Uint8Array[] = []
  let total = 0
  const collect = (async (): Promise<Uint8Array> => {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) {
        break
      }
      if (value === undefined) {
        continue
      }
      total += value.byteLength
      if (total > maxBytes) {
        // 先断掉传输，再报错：不把超大响应的剩余部分读完。
        controller.abort()
        throw new ApiError({
          reason: 'http',
          status: response.status,
          code: ApiCode.downloadTooLarge,
          message: 'attachment exceeds the local download limit',
        })
      }
      chunks.push(value)
    }
    const merged = new Uint8Array(total)
    let offset = 0
    for (const chunk of chunks) {
      merged.set(chunk, offset)
      offset += chunk.byteLength
    }
    return merged
  })()

  let timer: ReturnType<typeof setTimeout> | null = null
  let onAbort: (() => void) | null = null
  const sentinel = new Promise<Uint8Array>((_resolve, reject) => {
    timer = setTimeout(() => {
      controller.abort()
      reject(
        new ApiError({
          reason: 'timeout',
          code: ApiCode.requestTimeout,
          message: 'download stalled',
        }),
      )
    }, timeoutMs)
    if (signal !== undefined) {
      if (signal.aborted) {
        reject(
          new ApiError({ reason: 'aborted', code: ApiCode.requestAborted, message: 'aborted' }),
        )
        return
      }
      onAbort = () =>
        reject(
          new ApiError({ reason: 'aborted', code: ApiCode.requestAborted, message: 'aborted' }),
        )
      signal.addEventListener('abort', onAbort, { once: true })
    }
  })

  try {
    return await Promise.race([collect, sentinel])
  } finally {
    if (timer !== null) {
      clearTimeout(timer)
    }
    if (signal !== undefined && onAbort !== null) {
      signal.removeEventListener('abort', onAbort)
    }
    try {
      reader.releaseLock()
    } catch {
      // 释放锁失败不覆盖主结论。
    }
  }
}

/**
 * 「扁平错误体」的形状：`{"code": "...", "message": "..."}` —— 后端错误响应就是这样。
 * **只看形状**：是否该据此拒绝由调用方决定（权威类型本来就是 json/html 源码文件时不该拒）。
 */
function looksLikeErrorEnvelope(bytes: Uint8Array): boolean {
  const text = new TextDecoder().decode(bytes.slice(0, 512)).trim()
  return /^\{\s*"code"\s*:/.test(text)
}

/** 权威类型是否属于「本来就可能是 JSON/HTML 源码」的附件。 */
function isSourceLikeType(contentType: string): boolean {
  const normalized = contentType.toLowerCase()
  return normalized.includes('json') || normalized.includes('html')
}

/** 能算就算：拿不到 WebCrypto（例如某些测试环境）时返回 null，不假装校验过。 */
async function sha256Hex(bytes: Uint8Array): Promise<string | null> {
  const subtle = globalThis.crypto?.subtle
  if (subtle === undefined) {
    return null
  }
  try {
    const buffer = bytes.slice().buffer as ArrayBuffer
    const digest = await subtle.digest('SHA-256', buffer)
    return [...new Uint8Array(digest)].map((byte) => byte.toString(16).padStart(2, '0')).join('')
  } catch {
    return null
  }
}

/**
 * 有界地读一小段正文（错误响应体）。
 *
 * 与读取结果**竞速**的哨兵由「超时」和「调用方取消」两条路触发，
 * 因此哪怕响应体的来源完全不理会取消，这里也一定会结束 ——
 * 读取自身失败则当成空正文，交给调用方按状态码给出结论。
 */
async function readTextBounded(
  response: Response,
  signal: AbortSignal | undefined,
  timeoutMs: number,
): Promise<BoundedText> {
  let timer: ReturnType<typeof setTimeout> | null = null
  let onAbort: (() => void) | null = null

  const sentinel = new Promise<BoundedText>((resolve) => {
    timer = setTimeout(() => resolve({ kind: 'timeout' }), timeoutMs)
    if (signal !== undefined) {
      if (signal.aborted) {
        resolve({ kind: 'aborted' })
        return
      }
      onAbort = () => resolve({ kind: 'aborted' })
      signal.addEventListener('abort', onAbort, { once: true })
    }
  })

  const read = response.text().then(
    (text): BoundedText => ({ kind: 'text', text }),
    (): BoundedText => ({ kind: 'text', text: '' }),
  )

  try {
    return await Promise.race([read, sentinel])
  } finally {
    if (timer !== null) {
      clearTimeout(timer)
    }
    if (signal !== undefined && onAbort !== null) {
      signal.removeEventListener('abort', onAbort)
    }
  }
}

/**
 * 有界地取消一个我们不打算读的正文。
 *
 * `cancel()` 本身可能永远不 settle（源不配合时），所以用竞速给它一个上限；
 * 失败了也只算资源回收不完美，不覆盖「这不是事件流」这个主结论。
 */
async function cancelBodyBounded(response: Response, timeoutMs = 2_000): Promise<void> {
  const body = response.body
  if (body === null || body === undefined) {
    return
  }
  let timer: ReturnType<typeof setTimeout> | null = null
  try {
    await Promise.race([
      body.cancel().then(
        () => undefined,
        () => undefined,
      ),
      new Promise<void>((resolve) => {
        timer = setTimeout(resolve, timeoutMs)
      }),
    ])
  } finally {
    if (timer !== null) {
      clearTimeout(timer)
    }
  }
}
