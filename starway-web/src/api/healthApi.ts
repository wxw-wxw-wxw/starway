/** Public, same-origin health snapshot: no tokens, log text or provider calls. */
export type DependencyStatus = 'available' | 'unavailable' | 'disabled'
export interface HealthSnapshot {
  status: 'ok' | 'degraded' | 'unavailable'
  dependencies: Record<'database' | 'object_storage' | 'redis' | 'agent_runtime', DependencyStatus>
}

export const HEALTH_TIMEOUT_MS = 5_000
class HealthReadError extends Error {}

export async function readHealth(signal?: AbortSignal): Promise<HealthSnapshot> {
  const controller = new AbortController()
  let timer: ReturnType<typeof setTimeout> | undefined
  let onAbort = (): void => {}
  const stopped = new Promise<never>((_, reject) => {
    onAbort = () => {
      controller.abort()
      reject(new HealthReadError('健康检查已取消。'))
    }
    timer = setTimeout(() => {
      controller.abort()
      reject(new HealthReadError('健康检查超时，请确认 Docker 和后端服务是否已启动。'))
    }, HEALTH_TIMEOUT_MS)
    signal?.addEventListener('abort', onAbort, { once: true })
    if (signal?.aborted) onAbort()
  })
  const request = async (): Promise<HealthSnapshot> => {
    if (controller.signal.aborted) throw new HealthReadError('健康检查已取消。')
    const response = await fetch('/health', {
      method: 'GET',
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      signal: controller.signal,
    })
    if (response.status !== 200 && response.status !== 503)
      throw new HealthReadError('无法读取健康状态，请检查服务或代理。')
    const raw = await response.text()
    if (raw.length > 16_384) throw new HealthReadError('健康状态响应格式异常。')
    let value: unknown
    try {
      value = JSON.parse(raw)
    } catch {
      throw new HealthReadError('健康状态响应格式异常。')
    }
    if (value === null || typeof value !== 'object')
      throw new HealthReadError('健康状态响应格式异常。')
    const data = value as Record<string, unknown>
    if (!['ok', 'degraded', 'unavailable'].includes(String(data.status)))
      throw new HealthReadError('健康状态响应格式异常。')
    if (data.dependencies === null || typeof data.dependencies !== 'object')
      throw new HealthReadError('健康状态响应格式异常。')
    const dependencies = data.dependencies as Record<string, unknown>
    const safe = {} as HealthSnapshot['dependencies']
    for (const key of ['database', 'object_storage', 'redis', 'agent_runtime'] as const) {
      const status = dependencies[key]
      if (status !== 'available' && status !== 'unavailable' && status !== 'disabled')
        throw new HealthReadError('健康状态响应格式异常。')
      safe[key] = status
    }
    if ((response.status === 503) !== (data.status === 'unavailable'))
      throw new HealthReadError('健康状态与 HTTP 响应不一致。')
    return { status: data.status as HealthSnapshot['status'], dependencies: safe }
  }
  try {
    return await Promise.race([stopped, request()])
  } catch (error) {
    // Never render arbitrary browser/network error text or server bodies.
    if (error instanceof HealthReadError) throw error
    throw new Error('无法读取健康状态，请检查服务或代理。')
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onAbort)
  }
}
