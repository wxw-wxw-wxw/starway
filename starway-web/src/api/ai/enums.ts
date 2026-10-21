/**
 * 后端真实枚举值。
 *
 * 全部实读自 `internal/model/dual_path_run.go`、`internal/handler/conversation.go`、
 * `internal/model/image_clarification.go`、`internal/model/image_vision_analysis.go`。
 * 这里只放后端确实会出现的值：不添加「大学」这类前端想象的选项，
 * 未知值一律由校验拒绝，而不是悄悄落到某个默认分支。
 */

export const ANSWER_MODES = ['auto', 'concise', 'deep'] as const
export type AnswerMode = (typeof ANSWER_MODES)[number]

export const EXECUTION_PATHS = ['simple_workflow', 'agent'] as const
export type ExecutionPath = (typeof EXECUTION_PATHS)[number]

export const RESULT_KINDS = ['answer', 'clarification'] as const
export type ResultKind = (typeof RESULT_KINDS)[number]

export const CHECK_STRENGTHS = ['structure', 'deterministic', 'semantic'] as const
export type CheckStrength = (typeof CHECK_STRENGTHS)[number]

export const TERMINATION_REASONS = [
  'answer_released',
  'clarification_released',
  'budget_exhausted',
  'deadline_reached',
  'upstream_failure',
  'cancelled',
  'run_closed',
] as const
export type TerminationReason = (typeof TERMINATION_REASONS)[number]

export const STEP_ROLES = ['classifier', 'simple_generator', 'solver', 'checker', 'system'] as const
export type StepRole = (typeof STEP_ROLES)[number]

export const STEP_STAGES = [
  'classifying',
  'retrieving',
  'observing_image',
  'calculating',
  'generating_candidate',
  'checking',
  'revising',
] as const
export type StepStage = (typeof STEP_STAGES)[number]

export const STEP_ACTIONS = [
  'call_tool',
  'update_state',
  'submit_candidate',
  'request_clarification',
  'submit_verification',
] as const
export type StepAction = (typeof STEP_ACTIONS)[number]

export const STEP_STATUSES = ['started', 'succeeded', 'failed', 'skipped'] as const
export type StepStatus = (typeof STEP_STATUSES)[number]

export const MESSAGE_ROLES = ['user', 'assistant'] as const
export type MessageRole = (typeof MESSAGE_ROLES)[number]

export const MESSAGE_STATUSES = ['pending', 'completed', 'failed'] as const
export type MessageStatus = (typeof MESSAGE_STATUSES)[number]

export const RUN_STATUSES = ['pending', 'running', 'completed', 'failed', 'cancelled'] as const
export type RunStatus = (typeof RUN_STATUSES)[number]

export const MEMORY_SEARCH_MODES = ['off', 'auto', 'force'] as const
export type MemorySearchMode = (typeof MEMORY_SEARCH_MODES)[number]

/** 图片视觉结束状态；`sufficient` 只是「图片够了」，不等于有正式答案。 */
export const VISION_STATUSES = ['sufficient', 'needs_clarification', 'needs_reupload'] as const
export type VisionStatus = (typeof VISION_STATUSES)[number]

/** 主线 completed 帧上的下一步动作；纯文本时该字段省略。 */
export const VISION_NEXT_ACTIONS = [
  'completed',
  'answer_image_clarification',
  'reupload_images',
] as const
export type VisionNextAction = (typeof VISION_NEXT_ACTIONS)[number]

export const CLARIFICATION_STATUSES = ['pending', 'resolved', 'abandoned'] as const
export type ClarificationStatus = (typeof CLARIFICATION_STATUSES)[number]

export const IMAGE_AVAILABILITY = ['available', 'expired'] as const
export type ImageAvailability = (typeof IMAGE_AVAILABILITY)[number]

export const IMAGE_STATUSES = ['ready', 'delete_pending', 'deleting', 'deleted'] as const
export type ImageStatus = (typeof IMAGE_STATUSES)[number]

/** 会话可选的学科；后端只提供这两项。 */
export const SUBJECTS = ['math', 'physics'] as const
export type Subject = (typeof SUBJECTS)[number]

/** 会话可选的学段；后端只提供这三项。 */
export const EDUCATION_STAGES = ['primary', 'middle', 'high'] as const
export type EducationStage = (typeof EDUCATION_STAGES)[number]

// —— 展示标签：只覆盖真实枚举，没有「未知」的默认标签 ——

export const ANSWER_MODE_LABELS: Record<AnswerMode, string> = {
  auto: '自动',
  concise: '简明',
  deep: '深入',
}

export const SUBJECT_LABELS: Record<Subject, string> = {
  math: '数学',
  physics: '物理',
}

export const EDUCATION_STAGE_LABELS: Record<EducationStage, string> = {
  primary: '小学',
  middle: '初中',
  high: '高中',
}

export const STEP_ROLE_LABELS: Record<StepRole, string> = {
  classifier: '分类',
  simple_generator: '直答',
  solver: '求解',
  checker: '核查',
  system: '系统',
}

export const STEP_STAGE_LABELS: Record<StepStage, string> = {
  classifying: '判定题型',
  retrieving: '检索知识',
  observing_image: '读图',
  calculating: '计算',
  generating_candidate: '生成候选',
  checking: '核查',
  revising: '修订',
}

export const STEP_ACTION_LABELS: Record<StepAction, string> = {
  call_tool: '调用工具',
  update_state: '更新状态',
  submit_candidate: '提交候选',
  request_clarification: '请求澄清',
  submit_verification: '提交核验',
}

export const STEP_STATUS_LABELS: Record<StepStatus, string> = {
  started: '进行中',
  succeeded: '已完成',
  failed: '失败',
  skipped: '已跳过',
}

export const EXECUTION_PATH_LABELS: Record<ExecutionPath, string> = {
  simple_workflow: '简单工作流',
  agent: '智能体',
}

export const CHECK_STRENGTH_LABELS: Record<CheckStrength, string> = {
  structure: '结构检查',
  deterministic: '确定性检查',
  semantic: '语义核查',
}

export const TERMINATION_REASON_LABELS: Record<TerminationReason, string> = {
  answer_released: '已发布答案',
  clarification_released: '已发布澄清请求',
  budget_exhausted: '预算耗尽',
  deadline_reached: '到达时限',
  upstream_failure: '上游失败',
  cancelled: '已取消',
  run_closed: '运行关闭',
}

export const VISION_STATUS_LABELS: Record<VisionStatus, string> = {
  sufficient: '图片信息充足',
  needs_clarification: '需要补充说明',
  needs_reupload: '需要重新上传',
}

export function isOneOf<T extends readonly string[]>(list: T, value: unknown): value is T[number] {
  return typeof value === 'string' && (list as readonly string[]).includes(value)
}

/** 已知枚举给中文标签；未知返回 null（调用方显示「未提供」，不猜）。 */
export function labelOf<T extends string>(
  table: Record<T, string>,
  value: T | string | null | undefined,
): string | null {
  if (value === null || value === undefined) {
    return null
  }
  return table[value as T] ?? null
}
