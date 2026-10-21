import {
  expectObject,
  malformedResponseError,
  readArray,
  readEnum,
  readStrictOptionalString,
} from '@/api/readers'

import {
  DETAIL_LEVELS,
  EVIDENCE_DIRECTIONS,
  EVIDENCE_STRENGTHS,
  EVENT_STATUSES,
  GUIDANCE_MODES,
} from './enums'
import type {
  DetailLevel,
  EvidenceDirection,
  EvidenceStrength,
  EventStatus,
  GuidanceMode,
} from './enums'

/**
 * 学习画像 / 学习事件 / 复习计划 DTO 的严格运行时解析。
 *
 * 对应后端：`internal/handler/learning_profile.go`、`learning_event.go`、`review_plan.go`。
 *
 * 三条要点：
 * 1. 画像的 `created_at/updated_at` 在**默认画像（version=0）**时整个字段缺省；
 *    这里用 `null` 表示「服务端没有给时间」，绝不本地补一个 `now()`。
 * 2. 事件的四个可缺省字段（subject/education_stage/knowledge_point_id/conversation_id/
 *    source_agent_run_id/resolved_at）**缺失与 null 都是未知**，但类型错了要报错。
 * 3. `event_type` / `source_type` 是自由字符串（不是枚举），保留原值；
 *    状态/方向/强度/布尔这些受约束的值非法即报文损坏。
 */

export interface LearningProfile {
  userId: string
  educationStage: string | null
  gradeLevel: string | null
  primarySubject: string | null
  learningGoal: string | null
  detailLevel: DetailLevel
  guidanceMode: GuidanceMode
  preferExamples: boolean
  preferFormulas: boolean
  preferVisuals: boolean
  proactiveCorrection: boolean
  reviewReminders: boolean
  personalizationEnabled: boolean
  version: number
  /** 默认画像时缺省；`null` 表示服务端没有给。 */
  createdAt: string | null
  updatedAt: string | null
}

export interface LearningEvent {
  id: string
  subject: string | null
  educationStage: string | null
  knowledgePointKey: string
  knowledgePointLabel: string
  knowledgePointId: string | null
  eventType: string
  evidenceDirection: EvidenceDirection
  evidenceStrength: EvidenceStrength
  confidence: number
  summary: string
  sourceType: string
  sourceId: string
  conversationId: string | null
  sourceAgentRunId: string | null
  status: EventStatus
  occurredAt: string
  resolvedAt: string | null
  version: number
  createdAt: string
  updatedAt: string
}

export interface LearningEventPage {
  items: LearningEvent[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
}

export interface ReviewPlan {
  id: string
  knowledgePointId: string
  stage: number
  status: 'active' | 'paused'
  nextReviewAt: string
  snoozedUntil: string | null
  lastReviewedAt: string | null
  createdFromLearningEventId: string | null
  latestTriggerLearningEventId: string | null
  version: number
  createdAt: string
  updatedAt: string
}

export interface ReviewDecisionResult {
  decisionRecorded: boolean
  planCreated: boolean
  planUpdated: boolean
  knowledgePointResolved: boolean
  /** 无派生事件时后端返回空串（字段始终出现）。 */
  assessmentEventId: string
  /** 无计划时整个字段缺省。 */
  plan: ReviewPlan | null
}

function requiredString(record: Record<string, unknown>, key: string, where: string): string {
  const value = record[key]
  if (typeof value !== 'string' || value === '') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

/** 自由字符串（event_type/source_type/knowledge_point_label）：非空即保留原值。 */
function freeString(record: Record<string, unknown>, key: string, where: string): string {
  const value = record[key]
  if (typeof value !== 'string' || value.trim() === '') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredInt(record: Record<string, unknown>, key: string, where: string): number {
  const value = record[key]
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredBool(record: Record<string, unknown>, key: string, where: string): boolean {
  const value = record[key]
  if (typeof value !== 'boolean') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

function requiredTime(record: Record<string, unknown>, key: string, where: string): string {
  const value = record[key]
  if (typeof value !== 'string' || value === '') {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

export function parseLearningProfile(input: unknown): LearningProfile {
  const record = expectObject(input, 'learning_profile')
  const where = 'learning_profile'
  return {
    userId: requiredString(record, 'user_id', where),
    educationStage: readStrictOptionalString(record, 'education_stage', where),
    gradeLevel: readStrictOptionalString(record, 'grade_level', where),
    primarySubject: readStrictOptionalString(record, 'primary_subject', where),
    learningGoal: readStrictOptionalString(record, 'learning_goal', where),
    detailLevel: readEnum(record, 'detail_level', DETAIL_LEVELS, where),
    guidanceMode: readEnum(record, 'guidance_mode', GUIDANCE_MODES, where),
    preferExamples: requiredBool(record, 'prefer_examples', where),
    preferFormulas: requiredBool(record, 'prefer_formulas', where),
    preferVisuals: requiredBool(record, 'prefer_visuals', where),
    proactiveCorrection: requiredBool(record, 'proactive_correction', where),
    reviewReminders: requiredBool(record, 'review_reminders', where),
    personalizationEnabled: requiredBool(record, 'personalization_enabled', where),
    version: requiredInt(record, 'version', where),
    // 默认画像时整个字段缺省 —— 保持 null，不伪造时间。
    createdAt: readStrictOptionalString(record, 'created_at', where),
    updatedAt: readStrictOptionalString(record, 'updated_at', where),
  }
}

export function parseLearningEvent(input: unknown): LearningEvent {
  const record = expectObject(input, 'learning_event')
  const where = 'learning_event'
  const confidence = record['confidence']
  if (typeof confidence !== 'number' || !Number.isFinite(confidence)) {
    throw malformedResponseError(`${where}.confidence`)
  }
  if (confidence < 0 || confidence > 1) {
    throw malformedResponseError(`${where}.confidence`)
  }
  return {
    id: requiredString(record, 'id', where),
    subject: readStrictOptionalString(record, 'subject', where),
    educationStage: readStrictOptionalString(record, 'education_stage', where),
    knowledgePointKey: freeString(record, 'knowledge_point_key', where),
    knowledgePointLabel: freeString(record, 'knowledge_point_label', where),
    knowledgePointId: readStrictOptionalString(record, 'knowledge_point_id', where),
    eventType: freeString(record, 'event_type', where),
    evidenceDirection: readEnum(record, 'evidence_direction', EVIDENCE_DIRECTIONS, where),
    evidenceStrength: readEnum(record, 'evidence_strength', EVIDENCE_STRENGTHS, where),
    confidence,
    summary: freeString(record, 'summary', where),
    sourceType: freeString(record, 'source_type', where),
    sourceId: requiredString(record, 'source_id', where),
    conversationId: readStrictOptionalString(record, 'conversation_id', where),
    sourceAgentRunId: readStrictOptionalString(record, 'source_agent_run_id', where),
    status: readEnum(record, 'status', EVENT_STATUSES, where),
    occurredAt: requiredTime(record, 'occurred_at', where),
    resolvedAt: readStrictOptionalString(record, 'resolved_at', where),
    version: requiredInt(record, 'version', where),
    createdAt: requiredTime(record, 'created_at', where),
    updatedAt: requiredTime(record, 'updated_at', where),
  }
}

export function parseLearningEventPage(input: unknown): LearningEventPage {
  const record = expectObject(input, 'learning_event_page')
  const where = 'learning_event_page'
  const items = readArray(record, 'items', where).map((item) => parseLearningEvent(item))
  const limit = requiredInt(record, 'limit', where)
  const offset = requiredInt(record, 'offset', where)
  const total = requiredInt(record, 'total', where)
  return {
    items,
    limit,
    offset,
    total,
    hasMore: requiredBool(record, 'has_more', where),
  }
}

export function parseReviewPlan(input: unknown): ReviewPlan {
  const record = expectObject(input, 'review_plan')
  const where = 'review_plan'
  const status = record['status']
  if (status !== 'active' && status !== 'paused') {
    throw malformedResponseError(`${where}.status`)
  }
  return {
    id: requiredString(record, 'id', where),
    knowledgePointId: requiredString(record, 'knowledge_point_id', where),
    stage: requiredInt(record, 'stage', where),
    status,
    nextReviewAt: requiredTime(record, 'next_review_at', where),
    snoozedUntil: readStrictOptionalString(record, 'snoozed_until', where),
    lastReviewedAt: readStrictOptionalString(record, 'last_reviewed_at', where),
    createdFromLearningEventId: readStrictOptionalString(
      record,
      'created_from_learning_event_id',
      where,
    ),
    latestTriggerLearningEventId: readStrictOptionalString(
      record,
      'latest_trigger_learning_event_id',
      where,
    ),
    version: requiredInt(record, 'version', where),
    createdAt: requiredTime(record, 'created_at', where),
    updatedAt: requiredTime(record, 'updated_at', where),
  }
}

export function parseReviewDecisionResult(input: unknown): ReviewDecisionResult {
  const record = expectObject(input, 'review_decision_result')
  const where = 'review_decision_result'
  const assessmentEventId = record['assessment_event_id']
  if (typeof assessmentEventId !== 'string') {
    throw malformedResponseError(`${where}.assessment_event_id`)
  }
  const plan = record['plan']
  return {
    decisionRecorded: requiredBool(record, 'decision_recorded', where),
    planCreated: requiredBool(record, 'plan_created', where),
    planUpdated: requiredBool(record, 'plan_updated', where),
    knowledgePointResolved: requiredBool(record, 'knowledge_point_resolved', where),
    assessmentEventId,
    plan: plan === undefined ? null : parseReviewPlan(plan),
  }
}

/** PATCH 画像的返回也是完整画像；这里再核一次 `user_id` 属于当前账号。 */
export function parseLearningProfileForUser(
  input: unknown,
  expectedUserId: string,
): LearningProfile {
  const profile = parseLearningProfile(input)
  if (profile.userId !== expectedUserId) {
    throw malformedResponseError('learning_profile.user_id')
  }
  return profile
}
