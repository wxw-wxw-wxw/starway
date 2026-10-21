/**
 * CSRF Cookie 读取。
 *
 * 本批只跑 localhost 开发环境，因此固定使用 **local** 模式的名字 `starway_csrf`
 * （production 是 `__Host-starway_csrf`）。不做「两种名字里随便挑一个」的模糊匹配。
 *
 * 只按**完整 Cookie 名**精确取值，绝不用包含关系误取 `starway_csrf_extra` 这类相似名字。
 * 返回值只用于填请求头；不打印、不保存、不转发整串 document.cookie。
 */

export const CSRF_HEADER_NAME = 'X-Starway-CSRF'

export const CSRF_COOKIE_NAME = 'starway_csrf'

/**
 * 从 Cookie 串里精确取出 CSRF 值；缺值/空值返回 null。
 *
 * 名字两侧的分隔空白会归一化后再做**完整名字**比较（所以 `starway_csrf_extra` 仍然不匹配）；
 * 值保持原样，一字不改 —— 后端要拿它做定时安全比较。
 */
export function readCsrfToken(cookieString: string = document.cookie): string | null {
  for (const segment of cookieString.split(';')) {
    const item = segment.trim()
    if (item === '') {
      continue
    }
    const separator = item.indexOf('=')
    if (separator <= 0) {
      continue
    }
    if (item.slice(0, separator).trim() !== CSRF_COOKIE_NAME) {
      continue
    }
    const value = item.slice(separator + 1)
    return value === '' ? null : value
  }
  return null
}

/** 是否有一枚可读的 CSRF Cookie —— 启动恢复据此决定要不要尝试 refresh。 */
export function hasReadableCsrfCookie(): boolean {
  return readCsrfToken() !== null
}
