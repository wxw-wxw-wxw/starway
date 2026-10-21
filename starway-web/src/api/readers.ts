import { ApiCode, ApiError } from './errors'

/**
 * 通用 JSON 读取器：后端 DTO 是 snake_case、且大量使用「指针 + 无 omitempty」，
 * 所以 `null` 表示「未知」，必须与 `0` / `false` / `''` 严格区分。
 *
 * 这里刻意**不用 as 断言**，也刻意不去改 B 的 `api/ai/parse.ts`：
 * 那一份服务于 AI 工作台，本批不动它的文件。
 */

export function malformedResponseError(where: string): ApiError {
  return new ApiError({
    reason: 'http',
    status: 200,
    code: ApiCode.malformedResponse,
    message: `malformed payload: ${where}`,
  })
}

export function asRecord(input: unknown): Record<string, unknown> | null {
  if (typeof input !== 'object' || input === null || Array.isArray(input)) {
    return null
  }
  return input as Record<string, unknown>
}

export function asArray(input: unknown): unknown[] | null {
  return Array.isArray(input) ? input : null
}

export function readString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  return typeof value === 'string' ? value : null
}

export function readNonEmptyString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  return typeof value === 'string' && value !== '' ? value : null
}

/** 「指针 + 无 omitempty」的字段：缺失或 null 都表示未知。 */
export function readOptionalString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  return typeof value === 'string' ? value : null
}

export function readOptionalBool(record: Record<string, unknown>, key: string): boolean | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  return typeof value === 'boolean' ? value : null
}

export function readOptionalInt(record: Record<string, unknown>, key: string): number | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  return typeof value === 'number' && Number.isInteger(value) ? value : null
}

/**
 * 「字段在场吗」——用于区分 `absent`（未提供，保持原值）
 * 与 `null`（明确清空），PATCH 的三种意图就靠它分开。
 */
export function hasField(record: Record<string, unknown>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(record, key)
}

export type OptionalField<T> = { kind: 'absent' } | { kind: 'null' } | { kind: 'value'; value: T }

/**
 * 把 PATCH 里的一个可空字段读成三态。
 * 类型不对**不是**「未提供」——那是报文损坏，必须报错而不是悄悄当成没改。
 */
export function readOptionalField(
  record: Record<string, unknown>,
  key: string,
  where: string,
): OptionalField<string> {
  if (!hasField(record, key)) {
    return { kind: 'absent' }
  }
  const value = record[key]
  if (value === null) {
    return { kind: 'null' }
  }
  if (typeof value === 'string') {
    return { kind: 'value', value }
  }
  throw malformedResponseError(`${where}.${key}`)
}

export function readOptionalIntField(
  record: Record<string, unknown>,
  key: string,
  where: string,
): OptionalField<number> {
  if (!hasField(record, key)) {
    return { kind: 'absent' }
  }
  const value = record[key]
  if (value === null) {
    return { kind: 'null' }
  }
  if (typeof value === 'number' && Number.isInteger(value)) {
    return { kind: 'value', value }
  }
  throw malformedResponseError(`${where}.${key}`)
}

/** 「有时给、有时整个字段不出现」的字段：缺失与 null 都是「未知」，但类型错了要报错。 */
export function readStrictOptionalString(
  record: Record<string, unknown>,
  key: string,
  where: string,
): string | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'string') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

export function readStrictOptionalInt(
  record: Record<string, unknown>,
  key: string,
  where: string,
): number | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

export function readStrictOptionalBool(
  record: Record<string, unknown>,
  key: string,
  where: string,
): boolean | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'boolean') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

/** 枚举：不在允许集合里就是报文损坏，不能当成「未知」放过去。 */
export function readEnum<T extends readonly string[]>(
  record: Record<string, unknown>,
  key: string,
  allowed: T,
  where: string,
): T[number] {
  const value = record[key]
  if (typeof value !== 'string' || !allowed.includes(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value as T[number]
}

export function readOptionalEnum<T extends readonly string[]>(
  record: Record<string, unknown>,
  key: string,
  allowed: T,
  where: string,
): T[number] | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'string' || !allowed.includes(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value as T[number]
}

export function readArray(record: Record<string, unknown>, key: string, where: string): unknown[] {
  const value = record[key]
  if (!Array.isArray(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

export function expectObject(input: unknown, where: string): Record<string, unknown> {
  const record = asRecord(input)
  if (record === null) {
    throw malformedResponseError(where)
  }
  return record
}
