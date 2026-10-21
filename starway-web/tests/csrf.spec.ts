import { describe, expect, it } from 'vitest'

import {
  CSRF_COOKIE_NAME,
  CSRF_HEADER_NAME,
  hasReadableCsrfCookie,
  readCsrfToken,
} from '@/auth/csrf'

describe('CSRF 读取', () => {
  it('请求头名与后端常量一致', () => {
    expect(CSRF_HEADER_NAME).toBe('X-Starway-CSRF')
  })

  it('本批固定使用 local 模式的 Cookie 名', () => {
    expect(CSRF_COOKIE_NAME).toBe('starway_csrf')
  })

  it('按完整 Cookie 名精确取值', () => {
    expect(readCsrfToken('starway_csrf=abc123')).toBe('abc123')
    expect(readCsrfToken('a=1; starway_csrf=abc123; b=2')).toBe('abc123')
    expect(readCsrfToken('a=1;starway_csrf=abc123;b=2')).toBe('abc123')
    // 名字两侧的分隔空白被归一化，但值一字不改。
    expect(readCsrfToken('  starway_csrf =abc123')).toBe('abc123')
  })

  it('不用包含关系误取相似名字', () => {
    expect(readCsrfToken('starway_csrf_extra=evil')).toBeNull()
    expect(readCsrfToken('x_starway_csrf=evil')).toBeNull()
    expect(readCsrfToken('notstarway_csrf=evil')).toBeNull()
  })

  it('不从两种模式里随便挑一枚', () => {
    // production 的 __Host- 名字不属于本批，必须被忽略。
    expect(readCsrfToken('__Host-starway_csrf=prod')).toBeNull()
  })

  it('缺值与空值都返回 null', () => {
    expect(readCsrfToken('')).toBeNull()
    expect(readCsrfToken('other=1')).toBeNull()
    expect(readCsrfToken('starway_csrf=')).toBeNull()
    expect(readCsrfToken('starway_csrf')).toBeNull()
  })

  it('保留值里的等号', () => {
    expect(readCsrfToken('starway_csrf=ab=c=')).toBe('ab=c=')
  })

  it('默认读取 document.cookie', () => {
    expect(hasReadableCsrfCookie()).toBe(false)
    document.cookie = 'starway_csrf=from-document'
    expect(hasReadableCsrfCookie()).toBe(true)
    expect(readCsrfToken()).toBe('from-document')
  })

  it('只有相似名字时视为没有可读 CSRF Cookie', () => {
    document.cookie = 'starway_csrf_extra=evil'
    expect(hasReadableCsrfCookie()).toBe(false)
  })
})
