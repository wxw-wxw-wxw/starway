import { describe, expect, it } from 'vitest'

import {
  REGISTER_PASSWORD_MAX_LENGTH,
  REGISTER_PASSWORD_MIN_LENGTH,
  USERNAME_MAX_LENGTH,
  USERNAME_MIN_LENGTH,
  countCodePoints,
  normalizeUsername,
  validateLoginPassword,
  validatePasswordConfirmation,
  validateRegisterPassword,
  validateUsername,
} from '@/api/fieldRules'

describe('码点计数', () => {
  it('用码点数而不是 UTF-16 码元数', () => {
    // '😀' 是 1 个码点，但 UTF-16 .length 是 2。
    expect(countCodePoints('😀')).toBe(1)
    expect('😀'.length).toBe(2)
  })

  it('中文与组合序列按码点计', () => {
    expect(countCodePoints('学生账号')).toBe(4)
    // 带 ZWJ 的序列是多码点（人 + ZWJ + 火箭），前后端一致按码点算，不按字素簇算。
    expect(countCodePoints('\u{1F9D1}\u200D\u{1F680}')).toBe(3)
  })
})

describe('用户名规则（trim 后 3～32 码点）', () => {
  it('去掉首尾空白', () => {
    expect(normalizeUsername('  alice  ')).toBe('alice')
    expect(validateUsername('  abc  ')).toBeNull()
  })

  it('只由空白组成视为太短', () => {
    expect(validateUsername('     ')).not.toBeNull()
  })

  it('边界值', () => {
    expect(validateUsername('a'.repeat(USERNAME_MIN_LENGTH - 1))).not.toBeNull()
    expect(validateUsername('a'.repeat(USERNAME_MIN_LENGTH))).toBeNull()
    expect(validateUsername('a'.repeat(USERNAME_MAX_LENGTH))).toBeNull()
    expect(validateUsername('a'.repeat(USERNAME_MAX_LENGTH + 1))).not.toBeNull()
  })

  it('按码点判断长度，不按 UTF-16 码元', () => {
    // 32 个 emoji = 32 码点（合法），但 .length 是 64。
    expect(validateUsername('😀'.repeat(32))).toBeNull()
    expect(validateUsername('😀'.repeat(33))).not.toBeNull()
  })

  it('首尾空白不计入长度', () => {
    const padded = ` ${'a'.repeat(USERNAME_MAX_LENGTH)} `
    expect(validateUsername(padded)).toBeNull()
  })
})

describe('注册密码规则（15～128 码点，原样保留空白）', () => {
  it('边界值', () => {
    expect(validateRegisterPassword('a'.repeat(REGISTER_PASSWORD_MIN_LENGTH - 1))).not.toBeNull()
    expect(validateRegisterPassword('a'.repeat(REGISTER_PASSWORD_MIN_LENGTH))).toBeNull()
    expect(validateRegisterPassword('a'.repeat(REGISTER_PASSWORD_MAX_LENGTH))).toBeNull()
    expect(validateRegisterPassword('a'.repeat(REGISTER_PASSWORD_MAX_LENGTH + 1))).not.toBeNull()
  })

  it('空格算作密码字符，不做 trim', () => {
    // 前后各一个空格 + 13 个字符 = 15 码点，合法；空格必须保留。
    const withSpaces = ` ${'a'.repeat(13)} `
    expect(countCodePoints(withSpaces)).toBe(15)
    expect(validateRegisterPassword(withSpaces)).toBeNull()
  })
})

describe('登录密码规则（1～128 码点）', () => {
  it('不把注册的 15 位下限强加给登录', () => {
    expect(validateLoginPassword('a')).toBeNull()
    expect(validateLoginPassword('short')).toBeNull()
  })

  it('空密码与超长密码被拒', () => {
    expect(validateLoginPassword('')).not.toBeNull()
    expect(validateLoginPassword('a'.repeat(128))).toBeNull()
    expect(validateLoginPassword('a'.repeat(129))).not.toBeNull()
  })

  it('纯空格密码是合法输入（长度 3），交由后端判定', () => {
    expect(validateLoginPassword('   ')).toBeNull()
  })
})

describe('确认密码只在前端比对', () => {
  it('两次不一致时给出错误', () => {
    expect(validatePasswordConfirmation('abcdefghijklmno', 'abcdefghijklmnp')).not.toBeNull()
  })

  it('一致时通过', () => {
    expect(validatePasswordConfirmation('abcdefghijklmno', 'abcdefghijklmno')).toBeNull()
  })

  it('确认为空时给出错误', () => {
    expect(validatePasswordConfirmation('abcdefghijklmno', '')).not.toBeNull()
  })
})
