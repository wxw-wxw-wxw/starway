/**
 * 请求编号生成。
 *
 * 后端的 `request_id` / `source_run_id` 必须是**规范 UUID 文本**
 * （36 字符、8/13/18/23 位是连字符、其余为十六进制），
 * 所以这里不做「像 UUID 就行」的近似实现：拿不到可靠随机源就直接报错，
 * 而不是悄悄退化成一个会被后端拒绝的字符串。
 */
export function newRequestId(): string {
  const source = globalThis.crypto
  if (source !== undefined && typeof source.randomUUID === 'function') {
    return source.randomUUID()
  }
  throw new Error('crypto.randomUUID 不可用，无法生成规范请求编号')
}
