/**
 * 复习中心的合成夹具。字段名与省略规则严格按后端真实 JSON
 * （`internal/handler/review_plan.go`、`review_session.go`、`review_agent_stream.go`）：
 *
 * - `omitempty` 字段（question/answer/feedback/result/result_source/snoozed_until/
 *   current_item/active_run/next_action/next_request_id/finished_at）为空时**整个不出现**；
 * - 公开 DTO 里没有标准答案、grading_rules、内部 reason/confidence、user_id、conversation_id；
 * - 历史列表是摘要，不含题目正文。
 */

export const PLAN_ID = 'b0000000-0000-4000-8000-000000000001'
export const PLAN_ID_B = 'b0000000-0000-4000-8000-000000000002'
export const KP_ID = 'k0000000-0000-4000-8000-000000000001'
export const SESSION_ID = 'e0000000-0000-4000-8000-000000000001'
export const ITEM_1 = 'i0000000-0000-4000-8000-000000000001'
export const ITEM_2 = 'i0000000-0000-4000-8000-000000000002'
export const ITEM_3 = 'i0000000-0000-4000-8000-000000000003'
export const RUN_ID = 'r0000000-0000-4000-8000-000000000001'
export const REQUEST_ID = 'review_generate_0f3c2c54-0000-4000-8000-000000000001_1'

export const PLAN_CREATED_AT = '2026-10-17T09:00:00.000001Z'
export const PLAN_UPDATED_AT = '2026-10-17T09:12:34.123456Z'

export function reviewPlan(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: PLAN_ID,
    knowledge_point_id: KP_ID,
    stage: 2,
    status: 'active',
    next_review_at: '2026-10-17T10:00:00Z',
    version: 3,
    created_at: PLAN_CREATED_AT,
    updated_at: PLAN_UPDATED_AT,
    ...overrides,
  }
}

export function reviewPlanPage(
  items: Record<string, unknown>[],
  page: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    items,
    limit: 20,
    offset: 0,
    total: items.length,
    has_more: false,
    ...page,
  }
}

export function duePage(
  items: Record<string, unknown>[],
  page: Record<string, unknown> = {},
): Record<string, unknown> {
  return { ...reviewPlanPage(items, page), poll_interval_seconds: 600 }
}

export function reviewItem(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: ITEM_1,
    session_id: SESSION_ID,
    ordinal: 1,
    difficulty: 'medium',
    status: 'awaiting_answer',
    question: '合成题目：求一次函数在给定区间的取值。',
    hint_count: 0,
    created_at: '2026-10-17T09:00:01Z',
    updated_at: '2026-10-17T09:00:02Z',
    ...overrides,
  }
}

export function activeRun(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: RUN_ID,
    request_id: REQUEST_ID,
    mode: 'review_generate',
    status: 'pending',
    created_at: '2026-10-17T09:00:00Z',
    updated_at: '2026-10-17T09:00:00Z',
    ...overrides,
  }
}

export function reviewSession(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const base: Record<string, unknown> = {
    id: SESSION_ID,
    plan_id: PLAN_ID,
    status: 'awaiting_answer',
    start_stage: 2,
    item_count: 1,
    current_item: reviewItem(),
    items: [reviewItem()],
    next_action: 'answer',
    version: 4,
    created_at: '2026-10-17T09:00:00Z',
    updated_at: '2026-10-17T09:00:03Z',
  }
  return { ...base, ...overrides }
}

/** 出题刚创建：pending + 占位题 + active_run（next_action=stream）。 */
export function pendingSession(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const item = reviewItem({
    status: 'pending_generation',
    question: undefined,
  })
  // omitempty：没有题面时字段整个不出现。
  delete item['question']
  return reviewSession({
    status: 'pending',
    item_count: 0,
    current_item: item,
    items: [item],
    active_run: activeRun(),
    next_action: 'stream',
    next_request_id: REQUEST_ID,
    version: 1,
    ...overrides,
  })
}

export function answeredSession(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const item = reviewItem({
    status: 'pending_evaluation',
    answer: '我的合成答案',
  })
  return reviewSession({
    status: 'evaluating',
    items: [item],
    current_item: item,
    active_run: activeRun({
      id: 'r0000000-0000-4000-8000-000000000002',
      request_id: 'review_evaluate_0000',
      mode: 'review_evaluate',
      status: 'running',
    }),
    next_action: 'stream',
    next_request_id: 'review_evaluate_0000',
    version: 5,
    ...overrides,
  })
}

export function evaluatedSession(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const item = reviewItem({
    status: 'completed',
    answer: '我的合成答案',
    feedback: '合成公开反馈：思路正确。',
    result: 'passed',
  })
  const second = reviewItem({
    id: ITEM_2,
    ordinal: 2,
    status: 'awaiting_answer',
    question: '第二道合成题',
  })
  return reviewSession({
    status: 'awaiting_answer',
    item_count: 2,
    items: [item, second],
    current_item: second,
    next_action: 'answer',
    version: 6,
    ...overrides,
  })
}

export function awaitingSelfAssessmentSession(
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  const item = reviewItem({
    status: 'awaiting_self_assessment',
    answer: '我的合成答案',
    feedback: '合成公开反馈：需要你自己确认是否掌握。',
    result: 'partial',
  })
  return reviewSession({
    status: 'awaiting_self_assessment',
    items: [item],
    current_item: item,
    next_action: 'self_assessment',
    version: 7,
    ...overrides,
  })
}

export function completedSession(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const item = reviewItem({
    status: 'completed',
    answer: '我的合成答案',
    feedback: '合成公开反馈：整场结束。',
    result: 'passed',
    self_assessment: 'mastered',
  })
  return reviewSession({
    status: 'completed',
    result: 'passed',
    result_source: 'self_assessment',
    items: [item],
    current_item: item,
    next_action: 'completed',
    finished_at: '2026-10-17T09:20:00Z',
    version: 9,
    ...overrides,
  })
}

export function retryableFailedSession(
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return reviewSession({
    status: 'retryable_failed',
    next_action: 'retry',
    version: 8,
    ...overrides,
  })
}

export function sessionSummary(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: SESSION_ID,
    plan_id: PLAN_ID,
    status: 'completed',
    start_stage: 2,
    result: 'passed',
    result_source: 'model',
    item_count: 2,
    finished_at: '2026-10-17T09:20:00Z',
    created_at: '2026-10-17T09:00:00Z',
    updated_at: '2026-10-17T09:20:00Z',
    ...overrides,
  }
}

export function sessionSummaryPage(
  items: Record<string, unknown>[],
  page: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    items,
    limit: 20,
    offset: 0,
    total: items.length,
    has_more: false,
    ...page,
  }
}

export function sideThread(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'h0000000-0000-4000-8000-000000000001',
    conversation_id: 'c0000000-0000-4000-8000-000000000001',
    anchor_message_id: 'm0000000-0000-4000-8000-000000000001',
    summary_through_turn_number: 0,
    next_turn_number: 1,
    version: 1,
    created_at: '2026-10-17T09:21:00Z',
    updated_at: '2026-10-17T09:21:00Z',
    ...overrides,
  }
}

/** 合成夹具有时需要在回执里改一道题：取第一题的普通对象副本。 */
export function firstItemOf(session: Record<string, unknown>): Record<string, unknown> {
  const items = session['items']
  if (!Array.isArray(items) || items.length === 0) {
    throw new Error('fixture session has no items')
  }
  return items[0] as Record<string, unknown>
}

/** 一帧 SSE 文本（event + 单行 data + 空行）。 */
export function sseEvent(name: string, data: Record<string, unknown>): string {
  return `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`
}

export function reviewCompletedData(
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    run_id: RUN_ID,
    request_id: REQUEST_ID,
    content: '合成题面',
    item_ordinal: 1,
    item_difficulty: 'medium',
    session_status: 'awaiting_answer',
    next_action: 'answer',
    ...overrides,
  }
}
