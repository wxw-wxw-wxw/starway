import { jsonResponse } from './fetchStub'
import type { StubResponse } from './fetchStub'

/**
 * 后端 AI 契约的合成响应。
 *
 * 字段名与形状严格照抄 Go 结构体的 json tag（snake_case、指针字段给 null），
 * 因为这些响应会被前端的严格解析器逐字段校验 —— 编错了会直接解析失败。
 */

export const CONVERSATION_ID = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
export const CONVERSATION_ID_B = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
export const REQUEST_ID = '11111111-1111-4111-8111-111111111111'
export const RUN_ID = '22222222-2222-4222-8222-222222222222'
export const RUN_ID_B = '33333333-3333-4333-8333-333333333333'
export const IMAGE_ID = '44444444-4444-4444-8444-444444444444'

export function conversation(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: CONVERSATION_ID,
    user_id: 'user-1',
    title: '示例会话',
    subject: 'math',
    education_stage: 'high',
    version: 1,
    created_at: '2026-10-16T02:00:00Z',
    updated_at: '2026-10-16T02:00:00Z',
    ...overrides,
  }
}

export function messageImage(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: IMAGE_ID,
    ordinal: 1,
    original_filename: 'p.png',
    mime_type: 'image/png',
    size_bytes: 1234,
    width: 10,
    height: 20,
    ...overrides,
  }
}

export function message(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'msg-1',
    conversation_id: CONVERSATION_ID,
    sequence_number: 1,
    role: 'user',
    content: '提问正文',
    status: 'completed',
    version: 1,
    created_at: '2026-10-16T02:01:00Z',
    updated_at: '2026-10-16T02:01:00Z',
    ...overrides,
  }
}

export function runFacts(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    run_id: RUN_ID,
    has_retry: false,
    request_id: REQUEST_ID,
    status: 'completed',
    answer_mode: 'auto',
    result_kind: 'answer',
    execution_path: 'agent',
    upgraded_from_simple: false,
    check_strength: 'semantic',
    termination_reason: 'answer_released',
    source_run_id: null,
    solver_turns_started: null,
    model_requests_started: null,
    tool_calls_started: null,
    verification_turns_started: null,
    revision_count: null,
    charged_tokens: null,
    usage_estimated: null,
    config_version: null,
    prompt_version: null,
    schema_version: null,
    protocol_version: null,
    ...overrides,
  }
}

/** 实时运行对象：运行号叫 `id`，**没有** run_id。 */
export function run(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: RUN_ID,
    has_retry: false,
    conversation_id: CONVERSATION_ID,
    mode: 'main',
    memory_search_mode: 'auto',
    user_message_id: 'msg-1',
    assistant_message_id: 'msg-2',
    request_id: REQUEST_ID,
    status: 'completed',
    started_at: null,
    finished_at: null,
    error_code: null,
    version: 1,
    created_at: '2026-10-16T02:01:00Z',
    updated_at: '2026-10-16T02:02:00Z',
    answer_mode: 'auto',
    result_kind: 'answer',
    execution_path: 'agent',
    upgraded_from_simple: false,
    check_strength: 'semantic',
    termination_reason: 'answer_released',
    source_run_id: null,
    solver_turns_started: null,
    model_requests_started: null,
    tool_calls_started: null,
    verification_turns_started: null,
    revision_count: null,
    charged_tokens: null,
    usage_estimated: null,
    config_version: null,
    prompt_version: null,
    schema_version: null,
    protocol_version: null,
    ...overrides,
  }
}

/**
 * 一轮对话的**实时**形状（POST messages / GET agent-runs 返回的那个）。
 *
 * 关键：真实 Go 的 `newAgentRunTurnResponse()` 里，助手消息**不带** `run` 投影
 * ——那是历史消息接口才会附加的。给 202 的助手补一个并不存在的 `run` 字段，
 * 会把「前端靠 message.run.requestId 找本轮消息」这个缺陷掩盖掉。
 */
export function turn(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    user_message: message({ id: 'msg-1', role: 'user', sequence_number: 1, content: '提问正文' }),
    assistant_message: message({
      id: 'msg-2',
      role: 'assistant',
      sequence_number: 2,
      content: '',
      status: 'pending',
    }),
    run: run(),
    ...overrides,
  }
}

/** 历史消息接口的**投影**形状：助手消息带 run 事实（含 run_id）。 */
export function historyMessage(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return message({
    id: 'msg-history-2',
    role: 'assistant',
    sequence_number: 2,
    content: '历史里的正式答案',
    status: 'completed',
    run: runFacts(),
    ...overrides,
  })
}

export function turnResponse(overrides: Record<string, unknown> = {}, status = 200): StubResponse {
  return jsonResponse(turn(overrides), status)
}

export function conversationPage(items: Record<string, unknown>[], status = 200): StubResponse {
  return jsonResponse(
    {
      items,
      limit: 20,
      offset: 0,
      total: items.length,
      has_more: false,
    },
    status,
  )
}

export function messagePage(items: Record<string, unknown>[], status = 200): StubResponse {
  return jsonResponse(
    {
      items,
      limit: 20,
      offset: 0,
      total: items.length,
      has_more: false,
    },
    status,
  )
}

export function uploadResponse(
  overrides: Record<string, unknown> = {},
  status = 201,
): StubResponse {
  return jsonResponse(
    {
      image: {
        id: IMAGE_ID,
        upload_request_id: 'upload-1',
        original_filename: 'p.png',
        mime_type: 'image/png',
        size_bytes: 1234,
        width: 10,
        height: 20,
        status: 'ready',
        expires_at: '2026-10-17T02:00:00Z',
        version: 1,
        created_at: '2026-10-16T02:00:00Z',
        updated_at: '2026-10-16T02:00:00Z',
        ...overrides,
      },
      replayed: false,
    },
    status,
  )
}

export function previewResponse(status = 200): StubResponse {
  return jsonResponse(
    { url: 'https://storage.example/signed?token=x', expires_in_seconds: 300 },
    status,
  )
}

export function clarificationAnswerResponse(status = 201): StubResponse {
  return jsonResponse(
    {
      clarification: {
        id: 'clar-1',
        conversation_id: CONVERSATION_ID,
        source_message_id: 'msg-2',
        question_content: '请问是求什么？',
        answer_content: null,
        status: 'resolved',
        resolved_at: null,
        version: 1,
        created_at: '2026-10-16T02:03:00Z',
        updated_at: '2026-10-16T02:04:00Z',
      },
      continuation: turn(),
      replayed: false,
    },
    status,
  )
}

// —— SSE 帧构造 ——

export function sseFrame(event: string, data: Record<string, unknown>): string {
  return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
}

export function completedFrame(
  mainResult: Record<string, unknown> | null,
  requestId: string = REQUEST_ID,
  extra: Record<string, unknown> = {},
): string {
  return sseFrame('completed', {
    run_id: RUN_ID,
    request_id: requestId,
    ...(mainResult === null ? {} : { main_result: mainResult }),
    ...extra,
  })
}

export function answerMainResult(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    result_kind: 'answer',
    execution_path: 'agent',
    check_strength: 'semantic',
    termination_reason: 'answer_released',
    body: '正式答案正文',
    upgraded_from_simple: false,
    ...overrides,
  }
}

export function startedFrame(requestId: string = REQUEST_ID): string {
  return sseFrame('started', { run_id: RUN_ID, request_id: requestId })
}

export function deltaFrame(content: string, requestId: string = REQUEST_ID): string {
  return sseFrame('delta', { run_id: RUN_ID, request_id: requestId, content })
}

export function stepFrame(sequence: number, requestId: string = REQUEST_ID): string {
  return sseFrame('step', {
    run_id: RUN_ID,
    request_id: requestId,
    step: {
      sequence,
      role: 'solver',
      stage: 'calculating',
      status: 'started',
      evidence_refs: [],
    },
  })
}

export function errorFrame(
  code = 'internal_error',
  retryable = true,
  requestId: string = REQUEST_ID,
): string {
  return sseFrame('error', {
    run_id: RUN_ID,
    request_id: requestId,
    code,
    message: '出错了',
    retryable,
  })
}
