/**
 * 复习中心的**真实**取值集合（按后端源码核对：`internal/model/review_{plan,session,item}.go`）。
 *
 * 与服务端保持同一口径：状态/难度/结论/来源都是受约束枚举，非法值算报文损坏；
 * `next_action` 的合法性由会话 DTO 与 SSE completed 帧共同决定。
 */

export const PLAN_STATUSES = ['active', 'paused'] as const
export type PlanStatus = (typeof PLAN_STATUSES)[number]

export const PLAN_STATUS_LABELS: Record<PlanStatus, string> = {
  active: '进行中',
  paused: '已暂停',
}

/** 计划阶段 S0–S4：只展示，排期与推进全由服务端计算。 */
export const PLAN_STAGES = [0, 1, 2, 3, 4] as const
export const STAGE_LABELS: Record<number, string> = {
  0: 'S0 需要巩固',
  1: 'S1 初步掌握',
  2: 'S2 短期稳定',
  3: 'S3 中期稳定',
  4: 'S4 长期稳定',
}

/** 场次 9 种状态；`retryable_failed` **不是**终态（仍占「每学生一场未结束复习」的位置）。 */
export const SESSION_STATUSES = [
  'pending',
  'generating',
  'awaiting_answer',
  'evaluating',
  'awaiting_self_assessment',
  'retryable_failed',
  'completed',
  'failed',
  'cancelled',
] as const
export type SessionStatus = (typeof SESSION_STATUSES)[number]

export const SESSION_STATUS_LABELS: Record<SessionStatus, string> = {
  pending: '准备出题',
  generating: '正在出题',
  awaiting_answer: '等待作答',
  evaluating: '正在评价',
  awaiting_self_assessment: '等待自评',
  retryable_failed: '运行失败（可重试）',
  completed: '已完成',
  failed: '已失败',
  cancelled: '已取消',
}

export const TERMINAL_SESSION_STATUSES: readonly SessionStatus[] = [
  'completed',
  'failed',
  'cancelled',
]

export function isTerminalSession(status: SessionStatus): boolean {
  return TERMINAL_SESSION_STATUSES.includes(status)
}

/** 题目 7 种状态。 */
export const ITEM_STATUSES = [
  'pending_generation',
  'awaiting_answer',
  'pending_evaluation',
  'awaiting_self_assessment',
  'completed',
  'retryable_failed',
  'failed',
] as const
export type ItemStatus = (typeof ITEM_STATUSES)[number]

export const ITEM_STATUS_LABELS: Record<ItemStatus, string> = {
  pending_generation: '等待出题',
  awaiting_answer: '等待作答',
  pending_evaluation: '等待评价',
  awaiting_self_assessment: '等待自评',
  completed: '已完成',
  retryable_failed: '失败（可重试）',
  failed: '失败',
}

export const DIFFICULTIES = ['basic', 'medium', 'advanced'] as const
export type Difficulty = (typeof DIFFICULTIES)[number]

export const DIFFICULTY_LABELS: Record<Difficulty, string> = {
  basic: '基础',
  medium: '中等',
  advanced: '进阶',
}

/** 题目/整场结论。 */
export const REVIEW_RESULTS = ['passed', 'partial', 'failed'] as const
export type ReviewResult = (typeof REVIEW_RESULTS)[number]

export const REVIEW_RESULT_LABELS: Record<ReviewResult, string> = {
  passed: '通过',
  partial: '部分通过',
  failed: '未通过',
}

export const RESULT_SOURCES = ['model', 'self_assessment'] as const
export type ResultSource = (typeof RESULT_SOURCES)[number]

export const RESULT_SOURCE_LABELS: Record<ResultSource, string> = {
  model: '模型评价',
  self_assessment: '本人自评',
}

export const SELF_ASSESSMENTS = ['mastered', 'needs_review'] as const
export type SelfAssessment = (typeof SELF_ASSESSMENTS)[number]

export const SELF_ASSESSMENT_LABELS: Record<SelfAssessment, string> = {
  mastered: '已掌握',
  needs_review: '需要复习',
}

/**
 * 场次 DTO 的 `next_action`（`stream_next_question` 只出现在 SSE completed 帧里）。
 */
export const NEXT_ACTIONS = ['stream', 'answer', 'self_assessment', 'completed', 'retry'] as const
export type NextAction = (typeof NEXT_ACTIONS)[number]

/** SSE completed 帧专用的下一步。 */
export const STREAM_NEXT_ACTIONS = [...NEXT_ACTIONS, 'stream_next_question'] as const
export type StreamNextAction = (typeof STREAM_NEXT_ACTIONS)[number]

/** 运行模式（复习只有两种）。 */
export const REVIEW_RUN_MODES = ['review_generate', 'review_evaluate'] as const
export type ReviewRunMode = (typeof REVIEW_RUN_MODES)[number]

/** SSE 的 progress.stage 合法值（agentruntime 契约）。 */
export const REVIEW_STAGES = [
  'loading_context',
  'planning',
  'retrieving_knowledge',
  'modeling_problem',
  'calculating',
  'generating_answer',
  'verifying_answer',
  'revising_answer',
  'rendering_answer',
  'analyzing_images',
] as const
export type ReviewStage = (typeof REVIEW_STAGES)[number]

export const REVIEW_STAGE_LABELS: Record<ReviewStage, string> = {
  loading_context: '读取复习上下文',
  planning: '规划解题',
  retrieving_knowledge: '检索知识',
  modeling_problem: '建立模型',
  calculating: '计算',
  generating_answer: '生成内容',
  verifying_answer: '校验内容',
  revising_answer: '修订内容',
  rendering_answer: '整理输出',
  analyzing_images: '分析图片',
}

/** 答案上限（trim 后按 Unicode 字符计），与后端一致。 */
export const MAX_REVIEW_ANSWER_CHARS = 10000

/** 每场最多 3 题、结算至少 1 题（前端只展示，服务端裁决）。 */
export const MAX_REVIEW_ITEMS = 3

/** 轮询间隔的合法范围（服务端当前固定 600）。 */
export const POLL_INTERVAL_MIN = 60
export const POLL_INTERVAL_MAX = 600
