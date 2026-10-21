import { describe, expect, it } from 'vitest'

import { parseAccessToken, parseUserProfile } from '@/api/contracts'

const validProfile = {
  id: '0192f0aa-0000-7000-8000-000000000001',
  username: 'alice',
  role: 'student',
  status: 'active',
  created_at: '2026-10-16T02:03:04Z',
}

describe('用户资料校验', () => {
  it('接受合法响应', () => {
    expect(parseUserProfile(validProfile)).toEqual({
      id: validProfile.id,
      username: 'alice',
      role: 'student',
      status: 'active',
      createdAt: validProfile.created_at,
    })
  })

  it('接受 teacher 与 admin', () => {
    expect(parseUserProfile({ ...validProfile, role: 'teacher' })?.role).toBe('teacher')
    expect(parseUserProfile({ ...validProfile, role: 'admin' })?.role).toBe('admin')
  })

  it('拒绝未知或非法角色，绝不静默赋默认值', () => {
    for (const role of ['superadmin', 'ADMIN', 'student ', '', null, 1, undefined]) {
      expect(parseUserProfile({ ...validProfile, role })).toBeNull()
    }
  })

  it('拒绝未知状态', () => {
    for (const status of ['enabled', 'ACTIVE', '', null, 0]) {
      expect(parseUserProfile({ ...validProfile, status })).toBeNull()
    }
  })

  it('拒绝缺字段或字段类型不对', () => {
    expect(parseUserProfile({ ...validProfile, id: undefined })).toBeNull()
    expect(parseUserProfile({ ...validProfile, id: '' })).toBeNull()
    expect(parseUserProfile({ ...validProfile, username: 123 })).toBeNull()
    expect(parseUserProfile({ ...validProfile, created_at: null })).toBeNull()
  })

  it('拒绝坏 JSON 导致的结果与 HTML', () => {
    // http 层对坏 JSON / 空正文解析结果为 undefined。
    expect(parseUserProfile(undefined)).toBeNull()
    expect(parseUserProfile('<html>500</html>')).toBeNull()
    expect(parseUserProfile('{"id":"x"}')).toBeNull()
  })

  it('拒绝数组与 null', () => {
    expect(parseUserProfile([])).toBeNull()
    expect(parseUserProfile(null)).toBeNull()
    expect(parseUserProfile([validProfile])).toBeNull()
  })

  it('允许后端追加字段', () => {
    expect(parseUserProfile({ ...validProfile, nickname: '小爱' })?.username).toBe('alice')
  })
})

describe('访问令牌校验', () => {
  it('接受 Bearer 令牌', () => {
    expect(parseAccessToken({ access_token: 'tok', token_type: 'Bearer' })).toEqual({
      accessToken: 'tok',
      tokenType: 'Bearer',
    })
  })

  it('token_type 大小写不敏感但仍必须是 bearer', () => {
    expect(parseAccessToken({ access_token: 'tok', token_type: 'bearer' })?.tokenType).toBe(
      'bearer',
    )
    expect(parseAccessToken({ access_token: 'tok', token_type: 'Basic' })).toBeNull()
    expect(parseAccessToken({ access_token: 'tok', token_type: '' })).toBeNull()
  })

  it('拒绝空令牌、缺字段、坏 JSON', () => {
    expect(parseAccessToken({ access_token: '', token_type: 'Bearer' })).toBeNull()
    expect(parseAccessToken({ access_token: 'tok' })).toBeNull()
    expect(parseAccessToken(undefined)).toBeNull()
    expect(parseAccessToken('<html>')).toBeNull()
    expect(parseAccessToken([])).toBeNull()
  })
})
