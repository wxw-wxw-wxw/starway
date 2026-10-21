import { ApiCode } from '@/api/errors'
import { ApiError } from '@/api/errors'
import type { HttpResult } from '@/api/http'
import { malformedResponseError } from '@/api/readers'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

import { parseConversationPin } from './parse'
import type { ConversationPin } from './parse'

export const PIN_PATHS = {
  pin: (conversationId: string) =>
    `/api/v1/conversations/${encodeURIComponent(conversationId)}/pin`,
} as const

export interface PutPinInput {
  messageId: string
  /** 被固定消息自己的版本（不是 Pin 版本）。 */
  messageVersion: number
  /** 首次固定用 0（后端回 201）；替换用当前 Pin 的 version（回 200）。 */
  expectedVersion: number
}

function expectStatus(result: HttpResult, allowed: number[], where: string): void {
  if (!allowed.includes(result.status)) {
    throw malformedResponseError(`${where} unexpected success status ${result.status}`)
  }
}

export function createPinApi(session: SessionStore) {
  /**
   * 读取当前会话的 Pin。
   *
   * **只有**明确的 404 `conversation_pin_not_found` 才等于「没有 Pin」；
   * 其它 404（会话不存在/非本人/非主线）、403、网络失败一律不是「无 Pin」，
   * 由调用方按码区分 —— 这里不吞异常。
   */
  async function getPin(conversationId: string, scope?: RequestScope): Promise<ConversationPin> {
    const result = await session.authedRequestJson(PIN_PATHS.pin(conversationId), { scope })
    return parseConversationPin(result.json)
  }

  /** 首次固定（expectedVersion=0 → 201）或替换（当前 Pin version → 200）。 */
  async function putPin(
    conversationId: string,
    input: PutPinInput,
    scope?: RequestScope,
  ): Promise<ConversationPin> {
    const result = await session.authedRequestJson(PIN_PATHS.pin(conversationId), {
      method: 'PUT',
      body: {
        message_id: input.messageId,
        message_version: input.messageVersion,
        expected_version: input.expectedVersion,
      },
      scope,
    })
    expectStatus(result, [201, 200], 'put pin')
    return parseConversationPin(result.json)
  }

  /** 解除 Pin：`expected_version` 必须 ≥1；成功是 **204 且无 JSON 正文**。 */
  async function deletePin(
    conversationId: string,
    expectedVersion: number,
    scope?: RequestScope,
  ): Promise<void> {
    const result = await session.authedRequestJson(PIN_PATHS.pin(conversationId), {
      method: 'DELETE',
      body: { expected_version: expectedVersion },
      scope,
    })
    expectStatus(result, [204], 'delete pin')
  }

  return { getPin, putPin, deletePin }
}

export type PinApi = ReturnType<typeof createPinApi>

/** 便捷判定：这个错误是不是「确实没有 Pin」。 */
export function isNoPinError(error: unknown): boolean {
  return error instanceof ApiError && error.code === ApiCode.conversationPinNotFound
}
