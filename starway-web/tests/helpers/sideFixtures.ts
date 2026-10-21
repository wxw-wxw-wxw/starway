import { sseFrame } from './aiFixtures'

/**
 * 批次 D（旁路追问 + 会话 Pin）的合成夹具。
 *
 * 字段名与类型严格按真实 JSON tag：
 * `internal/handler/side_interaction.go`（sideThreadResponse / sideInteractionResponse /
 * 三段联合响应 / 列表包装）、`internal/handler/conversation_pin.go`（conversationPinResponse）、
 * `internal/handler/conversation.go`（agentRunResponse）。
 *
 * 两处刻意与主线不同：
 * - 旁路**没有** main_result / 视觉事实，正文叫 `answer_content`；
 * - 旁路的通用运行查询里两条消息是**零值对象**（id 为空），不是缺席。
 */

export const SIDE_THREAD_ID = 'd0000000-0000-4000-8000-000000000001'
export const SIDE_THREAD_ID_B = 'd0000000-0000-4000-8000-000000000002'
export const SIDE_INTERACTION_ID = 'e0000000-0000-4000-8000-000000000001'
export const SIDE_INTERACTION_ID_B = 'e0000000-0000-4000-8000-000000000002'
export const SIDE_RUN_ID = 'f0000000-0000-4000-8000-000000000001'
export const SIDE_REQUEST_ID = '11111111-1111-4111-8111-111111111101'
export const SIDE_REQUEST_ID_B = '11111111-1111-4111-8111-111111111102'
export const PIN_ID = 'a0000000-0000-4000-8000-0000000000f1'
export const CONVERSATION_ID_D = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa01'
export const CONVERSATION_ID_E = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa02'

export function sideThread(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: SIDE_THREAD_ID,
    conversation_id: CONVERSATION_ID_D,
    anchor_message_id: 'msg-anchor-1',
    next_turn_number: 1,
    summary_through_turn_number: 0,
    version: 1,
    created_at: '2026-10-16T09:00:00.000001Z',
    updated_at: '2026-10-16T09:00:00.000002Z',
    ...overrides,
  }
}

export function sideThreadPage(
  items: Record<string, unknown>[],
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    items,
    limit: 20,
    offset: 0,
    total: items.length,
    has_more: false,
    ...overrides,
  }
}

/** 旁路运行：字段与主线 run 同形状，但 `mode` 是 `side`、没有主结果事实。 */
export function sideRunObject(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: SIDE_RUN_ID,
    conversation_id: CONVERSATION_ID_D,
    mode: 'side',
    memory_search_mode: 'auto',
    user_message_id: null,
    assistant_message_id: null,
    side_interaction_id: SIDE_INTERACTION_ID,
    request_id: SIDE_REQUEST_ID,
    status: 'running',
    started_at: '2026-10-16T09:01:00.000001Z',
    finished_at: null,
    error_code: null,
    version: 1,
    created_at: '2026-10-16T09:01:00.000001Z',
    updated_at: '2026-10-16T09:01:00.000002Z',
    answer_mode: null,
    result_kind: null,
    execution_path: null,
    upgraded_from_simple: null,
    check_strength: null,
    termination_reason: null,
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

export function sideInteraction(
  overrides: Record<string, unknown> = {},
  latestRun: Record<string, unknown> | null = null,
): Record<string, unknown> {
  return {
    id: SIDE_INTERACTION_ID,
    side_thread_id: SIDE_THREAD_ID,
    turn_number: 1,
    question_content: '合成旁路问题',
    answer_content: '',
    version: 1,
    created_at: '2026-10-16T09:01:00.000001Z',
    updated_at: '2026-10-16T09:01:00.000002Z',
    // `omitempty`：缺席是合法的（这次追问还没有运行摘要）
    ...(latestRun === null ? {} : { latest_run: latestRun }),
    ...overrides,
  }
}

export function sideInteractionPage(
  items: Record<string, unknown>[],
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return { items, limit: 20, offset: 0, total: items.length, has_more: false, ...overrides }
}

/** 202 的三段联合响应：thread + interaction + run。 */
export function createdSideInteraction(
  threadOverrides: Record<string, unknown> = {},
  interactionOverrides: Record<string, unknown> = {},
  runOverrides: Record<string, unknown> = {},
): Record<string, unknown> {
  const run = sideRunObject(runOverrides)
  return {
    thread: sideThread(threadOverrides),
    interaction: sideInteraction(interactionOverrides, run),
    run,
  }
}

/** 通用运行查询：旁路的两条消息是**零值对象**（字段全在、id 为空）。 */
export function sideRunQuery(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const zeroMessage = {
    id: '',
    conversation_id: '',
    sequence_number: 0,
    role: '',
    content: '',
    status: '',
    version: 0,
    created_at: '0001-01-01T00:00:00Z',
    updated_at: '0001-01-01T00:00:00Z',
  }
  return {
    user_message: zeroMessage,
    assistant_message: zeroMessage,
    run: sideRunObject(overrides),
  }
}

export function pinResponse(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: PIN_ID,
    conversation_id: CONVERSATION_ID_D,
    message_id: 'msg-anchor-1',
    message_version: 2,
    version: 1,
    drift_count: 0,
    last_drift_notice_at: null,
    created_at: '2026-10-16T09:00:00.000001Z',
    updated_at: '2026-10-16T09:00:00.000002Z',
    ...overrides,
  }
}

/** 旁路流的一帧：只允许 started/progress/delta/notice/heartbeat/completed/error。 */
export function sideFrame(
  event: string,
  data: Record<string, unknown> = {},
  requestId = SIDE_REQUEST_ID,
): string {
  return sseFrame(event, { run_id: SIDE_RUN_ID, request_id: requestId, ...data })
}

/** 合法旁路 completed：**不带** main_result 与视觉事实。 */
export function sideCompletedFrame(requestId = SIDE_REQUEST_ID): string {
  return sideFrame('completed', {}, requestId)
}

/** pin_drift 是非终止的 notice 帧。 */
export function pinDriftFrame(
  message = '当前问题似乎偏离了固定内容主题；如果要切换主题，可以解除当前固定内容。',
  requestId = SIDE_REQUEST_ID,
): string {
  return sideFrame('notice', { code: 'pin_drift', message }, requestId)
}

/** 与旁路 run_id 一致的错误终帧（主线夹具的 errorFrame 用的是主线 run_id，不能混用）。 */
export function sideErrorFrame(
  code = 'internal_error',
  retryable = true,
  requestId = SIDE_REQUEST_ID,
): string {
  return sideFrame('error', { code, message: '出错了', retryable }, requestId)
}

/** 故意把 main_result 混进旁路终帧：用来证明这类帧被拒绝。 */
export function sideCompletedFrameWithMainResult(
  requestId = SIDE_REQUEST_ID,
  body = '不该出现的主线答案',
): string {
  return sideFrame(
    'completed',
    {
      main_result: {
        result_kind: 'answer',
        execution_path: 'agent',
        check_strength: 'semantic',
        termination_reason: 'answer_released',
        body,
        upgraded_from_simple: false,
      },
    },
    requestId,
  )
}
