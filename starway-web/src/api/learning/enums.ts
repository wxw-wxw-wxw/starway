/**
 * 学习画像与学习事件的**真实**取值集合（按后端源码核对）。
 *
 * - `detail_level` / `guidance_mode` / 事件状态 / 证据方向 / 证据强度 / 复习判断
 *   在后端是受约束的枚举，非法值一律是报文损坏。
 * - `event_type` / `source_type` **不是**冻结枚举：后端只限制长度，
 *   所以界面必须能安全展示未知值，不能因为多了一种新类型就打坏整页。
 */

export const DETAIL_LEVELS = ['concise', 'standard', 'detailed'] as const
export type DetailLevel = (typeof DETAIL_LEVELS)[number]

export const GUIDANCE_MODES = ['hint_first', 'direct'] as const
export type GuidanceMode = (typeof GUIDANCE_MODES)[number]

export const EVENT_STATUSES = [
  'active',
  'resolved_by_user',
  'hidden',
  'disputed',
  'superseded',
] as const
export type EventStatus = (typeof EVENT_STATUSES)[number]

export const EVIDENCE_DIRECTIONS = ['positive', 'neutral', 'negative'] as const
export type EvidenceDirection = (typeof EVIDENCE_DIRECTIONS)[number]

export const EVIDENCE_STRENGTHS = ['low', 'medium', 'high'] as const
export type EvidenceStrength = (typeof EVIDENCE_STRENGTHS)[number]

export const REVIEW_DECISIONS = ['mastered', 'needs_review'] as const
export type ReviewDecision = (typeof REVIEW_DECISIONS)[number]

export const DETAIL_LEVEL_LABELS: Record<DetailLevel, string> = {
  concise: '简洁',
  standard: '标准',
  detailed: '详细',
}

export const GUIDANCE_MODE_LABELS: Record<GuidanceMode, string> = {
  hint_first: '先给提示',
  direct: '直接讲解',
}

export const EVENT_STATUS_LABELS: Record<EventStatus, string> = {
  active: '有效',
  resolved_by_user: '已标记掌握',
  hidden: '已隐藏',
  disputed: '有异议',
  superseded: '已被替换',
}

export const EVIDENCE_DIRECTION_LABELS: Record<EvidenceDirection, string> = {
  positive: '正向',
  neutral: '中性',
  negative: '负向',
}

export const EVIDENCE_STRENGTH_LABELS: Record<EvidenceStrength, string> = {
  low: '低',
  medium: '中',
  high: '高',
}

export const REVIEW_DECISION_LABELS: Record<ReviewDecision, string> = {
  mastered: '已掌握',
  needs_review: '需要复习',
}

/** 已知来源（后端常量）；未列出的值按原样展示，不强行归类。 */
export const KNOWN_SOURCE_LABELS: Record<string, string> = {
  main: '主对话',
  side: '旁路追问',
  user_action: '用户操作',
  review: '复习',
  assignment_submission: '作业提交',
  teacher_feedback: '教师反馈',
  course_progress: '课程进度',
  practice: '练习',
}

/** 只有 main / side 派生的记录允许「提出异议」与「删除」。 */
export const DELETABLE_SOURCES: readonly string[] = ['main', 'side']

/** `resolve` 不允许用在用户自评事件上（后端硬规则）。 */
export const SELF_ASSESSMENT_EVENT_TYPE = 'user_self_assessment'

/** 四个偏好文本的长度上限（trim 后按 Unicode 字符计），与后端一致。 */
export const PROFILE_TEXT_LIMITS = {
  educationStage: 50,
  gradeLevel: 50,
  primarySubject: 100,
  learningGoal: 1000,
} as const
