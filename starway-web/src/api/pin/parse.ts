import {
  expectObject,
  malformedResponseError,
  readNonEmptyString,
  readStrictOptionalInt,
  readStrictOptionalString,
} from '@/api/readers'

/**
 * 会话 Pin 的严格解析（后端 `internal/handler/conversation_pin.go` 的
 * `conversationPinResponse`；GET 与 PUT 返回**同一形状**）。
 *
 * 两个版本号是**两件事**，绝不能混：
 * - `messageVersion`：被固定的那条助手消息自己的版本（PUT 时要精确匹配）；
 * - `version`：Pin 自己的乐观锁版本（从 1 起，替换 +1），PUT/DELETE 的
 *   `expected_version` 针对的是它。
 *
 * 响应里**没有固定消息的正文**：只有 `message_id` 与 `message_version`。
 * 想显示完整内容必须另拿到匹配 id/version 的权威消息。
 */
export interface ConversationPin {
  /** Pin 自身的 ID（不是消息 ID）。 */
  id: string
  conversationId: string
  messageId: string
  messageVersion: number
  /** Pin 自己的乐观锁版本。 */
  version: number
  driftCount: number
  /** 从未提醒过时是 null。 */
  lastDriftNoticeAt: string | null
  createdAt: string
  updatedAt: string
}

export function parseConversationPin(input: unknown): ConversationPin {
  const record = expectObject(input, 'conversation_pin')
  return {
    id: readNonEmptyString(record, 'id') ?? fail('conversation_pin.id'),
    conversationId:
      readNonEmptyString(record, 'conversation_id') ?? fail('conversation_pin.conversation_id'),
    messageId: readNonEmptyString(record, 'message_id') ?? fail('conversation_pin.message_id'),
    messageVersion: requiredInt(record, 'message_version', 'conversation_pin'),
    version: requiredInt(record, 'version', 'conversation_pin'),
    driftCount: requiredInt(record, 'drift_count', 'conversation_pin'),
    lastDriftNoticeAt: readStrictOptionalString(record, 'last_drift_notice_at', 'conversation_pin'),
    createdAt: readNonEmptyString(record, 'created_at') ?? fail('conversation_pin.created_at'),
    updatedAt: readNonEmptyString(record, 'updated_at') ?? fail('conversation_pin.updated_at'),
  }
}

function fail(where: string): never {
  throw malformedResponseError(where)
}

function requiredInt(record: Record<string, unknown>, key: string, where: string): number {
  const value = readStrictOptionalInt(record, key, where)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}
