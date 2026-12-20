import { ApiCode, ApiError } from '@/api/errors'

const LOCK = 'starway.auth-cookie.v1'
const CHANNEL = 'starway.auth-intent.v1'
const REVISION = 'starway.auth-intent-revision.v1'
export const COOKIE_LOCK_WAIT_MS = 15000

/** No access/refresh tokens, passwords, or account data are stored or broadcast. */
export function createCookieCoordinator(onOtherIdentityIntent: () => void) {
  let closed = false
  function readRevision(): string | null {
    try {
      return window.localStorage.getItem(REVISION)
    } catch {
      return null
    }
  }
  let revision = readRevision()
  let channel: BroadcastChannel | null = null
  try {
    if (
      typeof navigator.locks?.request === 'function' &&
      typeof window.BroadcastChannel === 'function'
    ) {
      channel = new window.BroadcastChannel(CHANNEL)
    }
  } catch {
    /* Storage-denied browsers retain conservative local behavior. */
  }
  function changed(next = readRevision()): void {
    if (closed) return
    revision = next
    onOtherIdentityIntent()
  }
  if (channel !== null)
    channel.onmessage = (event: MessageEvent<unknown>) => {
      const value = event.data
      if (
        value !== null &&
        typeof value === 'object' &&
        Object.keys(value).sort().join('|') === 'revision|type|version' &&
        'version' in value &&
        value.version === 1 &&
        'type' in value &&
        value.type === 'identity_changed' &&
        'revision' in value &&
        typeof value.revision === 'string' &&
        value.revision.length <= 100 &&
        value.revision !== revision
      ) {
        // A queued channel message may predate this tab's own newer login.
        // Storage is the current marker; an obsolete message is not a new intent.
        const latest = readRevision()
        if (latest !== null) {
          if (latest !== revision) changed(latest)
        } else changed(value.revision)
      }
    }

  function announceIdentityChange(): void {
    revision = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2) || '0'}`
    try {
      window.localStorage.setItem(REVISION, revision)
    } catch {
      /* Broadcast still invalidates peers. */
    }
    try {
      channel?.postMessage({ version: 1, type: 'identity_changed', revision })
    } catch {
      /* Revision guard remains active. */
    }
  }

  function isCurrent(): boolean {
    const latest = readRevision()
    if (latest !== null && latest !== revision) {
      changed()
      return false
    }
    return !closed
  }

  async function run<T>(operation: () => Promise<T>, cancelled: () => T): Promise<T> {
    const execute = async (): Promise<T> => {
      if (!isCurrent()) return cancelled()
      const startedRevision = revision
      try {
        const result = await operation()
        return isCurrent() && revision === startedRevision ? result : cancelled()
      } catch (error) {
        if (!isCurrent() || revision !== startedRevision) return cancelled()
        throw error
      }
    }
    // Older/non-browser environments keep the existing per-page queue. The
    // supported demonstration browser uses real origin-scoped Web Locks.
    if (typeof navigator.locks?.request !== 'function') return execute()
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), COOKIE_LOCK_WAIT_MS)
    try {
      return await navigator.locks.request(
        LOCK,
        { mode: 'exclusive', signal: controller.signal },
        async () => {
          clearTimeout(timer) // Acquisition is bounded; HTTP has its own timeout.
          return execute()
        },
      )
    } catch (error) {
      if (controller.signal.aborted)
        throw new ApiError({
          reason: 'timeout',
          code: ApiCode.requestTimeout,
          message: 'cookie coordination wait timed out',
        })
      // Even an explicit failure belongs to an obsolete identity after a peer
      // login/logout; it must not invalidate the replacement identity.
      if (!isCurrent()) return cancelled()
      throw error
    } finally {
      clearTimeout(timer)
    }
  }

  function close(): void {
    closed = true
    channel?.close()
  }
  return { run, announceIdentityChange, isCurrent, close }
}
