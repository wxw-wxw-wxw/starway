import { LEARNING_PATHS } from '@/api/learning/learningApi'

/**
 * 批次 E（学习画像 / 学习事件 / 复习计划）的合成夹具。
 *
 * 字段名与可缺省性严格按后端 JSON tag：
 * `internal/handler/learning_profile.go`、`learning_event.go`、`review_plan.go`。
 *
 * 刻意保留两处真实形状：
 * - **默认画像**（无持久化记录）version=0，且 `created_at/updated_at` **整个字段缺省**；
 * - 事件的四个可选字段缺席时**不出现**（不是 null），而 `resolved_at` 只在已解决时出现。
 */

/** 与 `courseHarness` 的学生 profile 一致：画像回执必须属于当前账号。 */
export const LEARNING_USER_ID = '11111111-1111-4111-8111-111111111111'
export const EVENT_ID = 'e0000000-0000-4000-8000-0000000000e1'
export const EVENT_ID_B = 'e0000000-0000-4000-8000-0000000000e2'
export const KNOWLEDGE_POINT_ID = 'k0000000-0000-4000-8000-0000000000e1'
export const PLAN_ID = 'p0000000-0000-4000-8000-0000000000e1'
export const CONVERSATION_ID = 'c0000000-0000-4000-8000-0000000000e1'
export const RUN_ID = 'f0000000-0000-4000-8000-0000000000e1'
export const SOURCE_ID = 's0000000-0000-4000-8000-0000000000e1'

export const PROFILE_PATH = LEARNING_PATHS.profile
export const EVENTS_PATH = LEARNING_PATHS.events

/** 已持久化的画像（version>=1，带时间）。 */
export function learningProfile(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    user_id: LEARNING_USER_ID,
    education_stage: '高中',
    grade_level: '高二',
    primary_subject: '数学',
    learning_goal: '把函数与几何的薄弱点补起来',
    detail_level: 'standard',
    guidance_mode: 'hint_first',
    prefer_examples: true,
    prefer_formulas: false,
    prefer_visuals: false,
    proactive_correction: true,
    review_reminders: true,
    personalization_enabled: true,
    version: 2,
    created_at: '2026-10-17T02:00:00Z',
    updated_at: '2026-10-17T02:05:00Z',
    ...overrides,
  }
}

/** 服务端默认画像：version=0、四个文本为 null、**时间字段整个缺省**。 */
export function defaultLearningProfile(
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    user_id: LEARNING_USER_ID,
    education_stage: null,
    grade_level: null,
    primary_subject: null,
    learning_goal: null,
    detail_level: 'standard',
    guidance_mode: 'hint_first',
    prefer_examples: false,
    prefer_formulas: false,
    prefer_visuals: false,
    proactive_correction: false,
    review_reminders: false,
    personalization_enabled: true,
    version: 0,
    ...overrides,
  }
}

export function learningEvent(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: EVENT_ID,
    subject: '数学',
    education_stage: '高中',
    knowledge_point_key: 'function.linear',
    knowledge_point_label: '一次函数',
    knowledge_point_id: KNOWLEDGE_POINT_ID,
    event_type: 'learning_signal',
    evidence_direction: 'negative',
    evidence_strength: 'medium',
    confidence: 0.72,
    summary: '把斜率与截距的符号弄混了',
    source_type: 'main',
    source_id: SOURCE_ID,
    conversation_id: CONVERSATION_ID,
    source_agent_run_id: RUN_ID,
    status: 'active',
    occurred_at: '2026-10-17T02:10:00Z',
    version: 3,
    created_at: '2026-10-17T02:10:00Z',
    updated_at: '2026-10-17T02:10:00Z',
    ...overrides,
  }
}

export function learningEventPage(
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

export function reviewPlan(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: PLAN_ID,
    knowledge_point_id: KNOWLEDGE_POINT_ID,
    stage: 1,
    status: 'active',
    next_review_at: '2026-10-18T02:00:00Z',
    version: 1,
    created_at: '2026-10-17T02:20:00Z',
    updated_at: '2026-10-17T02:20:00Z',
    ...overrides,
  }
}

export function reviewDecisionResult(
  overrides: Record<string, unknown> = {},
): Record<string, unknown> {
  return {
    decision_recorded: true,
    plan_created: true,
    plan_updated: true,
    knowledge_point_resolved: false,
    assessment_event_id: 'e0000000-0000-4000-8000-0000000000ff',
    plan: reviewPlan(),
    ...overrides,
  }
}
