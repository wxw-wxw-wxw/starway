/**
 * 本地请求编号：服务端用它做幂等与冲突判定，所以一旦发出就必须**冻结**，
 * 重放时原样复用，绝不换号。编号本身不携带账号、题目或任何凭据。
 */
export function newReviewRequestId(
  prefix: 'review_start' | 'review_answer' | 'review_retry',
): string {
  const cryptoApi = globalThis.crypto
  if (typeof cryptoApi?.randomUUID === 'function') {
    return `${prefix}_${cryptoApi.randomUUID()}`
  }
  const random = Math.random().toString(36).slice(2)
  return `${prefix}_${Date.now().toString(36)}_${random}`
}
