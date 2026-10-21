import { describe, expect, it } from 'vitest'

import type { UserRole } from '@/api/contracts'
import {
  isSafeInternalPath,
  pickPostLoginRedirect,
  sanitizeRedirectQuery,
} from '@/router/safeRedirect'
import type { ResolvedInternalRoute } from '@/router/safeRedirect'

function resolverFor(
  table: Record<string, { name: string; roles?: readonly UserRole[] }>,
): (path: string) => ResolvedInternalRoute {
  return (path) => {
    const hit = table[path]
    if (hit === undefined) {
      return {
        matched: true,
        name: 'not-found',
        fullPath: '/404',
        roles: undefined,
      }
    }
    return {
      matched: true,
      name: hit.name,
      fullPath: path,
      roles: hit.roles,
    }
  }
}

describe('站内路径判定', () => {
  it('接受普通站内路径', () => {
    expect(isSafeInternalPath('/app/student')).toBe(true)
    expect(isSafeInternalPath('/login?redirect=%2Fapp')).toBe(true)
  })

  it('拒绝绝对 URL', () => {
    expect(isSafeInternalPath('https://evil.example')).toBe(false)
    expect(isSafeInternalPath('http://evil.example/x')).toBe(false)
    expect(isSafeInternalPath('javascript:alert(1)')).toBe(false)
    expect(isSafeInternalPath('app/student')).toBe(false)
  })

  it('拒绝协议相对 URL 与反斜杠绕过', () => {
    expect(isSafeInternalPath('//evil.example')).toBe(false)
    expect(isSafeInternalPath('/\\evil.example')).toBe(false)
    expect(isSafeInternalPath('/app\\..\\..\\etc')).toBe(false)
    expect(isSafeInternalPath('\\\\evil.example')).toBe(false)
  })

  it('拒绝空值、非字符串、控制字符与超长值', () => {
    expect(isSafeInternalPath('')).toBe(false)
    expect(isSafeInternalPath(null)).toBe(false)
    expect(isSafeInternalPath(undefined)).toBe(false)
    expect(isSafeInternalPath(['/app'])).toBe(false)
    expect(isSafeInternalPath('/app\u0000')).toBe(false)
    expect(isSafeInternalPath(`/${'a'.repeat(600)}`)).toBe(false)
  })

  it('存进 query 前先过滤', () => {
    expect(sanitizeRedirectQuery('/app/account')).toBe('/app/account')
    expect(sanitizeRedirectQuery('https://evil.example')).toBeUndefined()
    expect(sanitizeRedirectQuery(undefined)).toBeUndefined()
  })
})

describe('登录后回跳目标', () => {
  const resolve = resolverFor({
    '/app/account': { name: 'app-account' },
    '/app/student': { name: 'app-student', roles: ['student'] },
    '/app/teacher': { name: 'app-teacher', roles: ['teacher'] },
  })

  it('允许回到站内、已匹配、角色允许的页面', () => {
    expect(pickPostLoginRedirect('/app/account', 'student', resolve)).toBe('/app/account')
    expect(pickPostLoginRedirect('/app/student', 'student', resolve)).toBe('/app/student')
    expect(pickPostLoginRedirect('/app/teacher', 'teacher', resolve)).toBe('/app/teacher')
  })

  it('拒绝越过角色边界的回跳', () => {
    expect(pickPostLoginRedirect('/app/teacher', 'student', resolve)).toBeNull()
    expect(pickPostLoginRedirect('/app/student', 'teacher', resolve)).toBeNull()
    expect(pickPostLoginRedirect('/app/student', 'admin', resolve)).toBeNull()
  })

  it('拒绝外部地址与协议相对地址', () => {
    expect(pickPostLoginRedirect('https://evil.example', 'student', resolve)).toBeNull()
    expect(pickPostLoginRedirect('//evil.example', 'student', resolve)).toBeNull()
  })

  it('拒绝解析到 404 兜底的目标', () => {
    expect(pickPostLoginRedirect('/no-such-page', 'student', resolve)).toBeNull()
  })

  it('拒绝没匹配到任何路由的目标', () => {
    const unmatched = (): ResolvedInternalRoute => ({
      matched: false,
      name: undefined,
      fullPath: '/',
      roles: undefined,
    })
    expect(pickPostLoginRedirect('/app/account', 'student', unmatched)).toBeNull()
  })
})
