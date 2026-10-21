import {
  CHECK_STRENGTHS,
  EXECUTION_PATHS,
  RESULT_KINDS,
  STEP_ACTIONS,
  STEP_ROLES,
  STEP_STAGES,
  STEP_STATUSES,
  TERMINATION_REASONS,
  VISION_NEXT_ACTIONS,
  VISION_STATUSES,
} from '@/api/ai/enums'
import type {
  CheckStrength,
  ExecutionPath,
  ResultKind,
  StepAction,
  StepRole,
  StepStage,
  StepStatus,
  TerminationReason,
  VisionNextAction,
  VisionStatus,
} from '@/api/ai/enums'
import {
  asRecord,
  protocolViolation,
  readEnum,
  readNonEmptyString,
  readOptionalString,
  readStringArray,
} from '@/api/ai/parse'

import type { SseFrame } from './sseDecode'

/** 允许出现在主线事件流里的公开事件名。心跳是注释，不是事件。 */
export const STREAM_EVENT_NAMES = [
  'started',
  'progress',
  'delta',
  'notice',
  'step',
  'completed',
  'error',
] as const

export type StreamEventName = (typeof STREAM_EVENT_NAMES)[number]

export interface RunStep {
  sequence: number
  role: StepRole
  stage: StepStage
  action: StepAction | null
  status: StepStatus
  durationMs: number | null
  code: string | null
  evidenceRefs: string[]
}

export interface MainResult {
  resultKind: ResultKind
  executionPath: ExecutionPath
  checkStrength: CheckStrength | null
  terminationReason: TerminationReason
  body: string
  upgradedFromSimple: boolean
  missingInformation: string[]
  candidateId: string | null
  candidateGeneration: number | null
  sourceRunId: string | null
  solverTurnsStarted: number | null
  modelRequestsStarted: number | null
  toolCallsStarted: number | null
  verificationTurnsStarted: number | null
  revisionCount: number | null
  chargedTokens: number | null
  usageEstimated: boolean | null
  configVersion: string | null
  promptVersion: string | null
  schemaVersion: string | null
  protocolVersion: string | null
}

/**
 * 正式主结果能不能发布。
 *
 * 只有这几组组合是后端真实会产生的：
 * - answer + simple_workflow + structure/deterministic + answer_released
 * - answer + agent + semantic + answer_released
 * - clarification + （任意合法路径）+ clarification_released，且**不附**答案强度
 *
 * 其余一律拒绝发布，包括：
 * - 未知强度当成 semantic；
 * - clarification 带答案强度；
 * - **结果类别与终止原因不匹配**（例如答案却以 budget_exhausted / cancelled /
 *   upstream_failure / run_closed 收尾）——那种情况只说明「预算或时限到了」，
 *   不能当正式答案展示。
 *
 * 宁可显示「结果不符合已知格式」，也不给一个看起来像正式答案的东西。
 */
export function isPublishableMainResult(result: MainResult): boolean {
  if (result.resultKind === 'answer') {
    if (result.terminationReason !== 'answer_released') {
      return false
    }
    if (result.executionPath === 'simple_workflow') {
      return result.checkStrength === 'structure' || result.checkStrength === 'deterministic'
    }
    if (result.executionPath === 'agent') {
      return result.checkStrength === 'semantic'
    }
    return false
  }
  if (result.resultKind === 'clarification') {
    if (result.terminationReason !== 'clarification_released') {
      return false
    }
    const pathOk = result.executionPath === 'simple_workflow' || result.executionPath === 'agent'
    // 补问不附答案强度：带了强度说明这次响应的语义本身可疑。
    return pathOk && result.checkStrength === null
  }
  return false
}

export interface VisionCompletion {
  visionStatus: VisionStatus
  nextAction: VisionNextAction | null
  prompt: string | null
  clarificationId: string | null
}

export type RunStreamEvent =
  | { kind: 'started'; runId: string; requestId: string }
  | { kind: 'progress'; runId: string; requestId: string; stage: string }
  | { kind: 'delta'; runId: string; requestId: string; content: string }
  | { kind: 'notice'; runId: string | null; requestId: string; code: string; message: string }
  | { kind: 'step'; runId: string; requestId: string; step: RunStep }
  | {
      kind: 'completed'
      runId: string
      requestId: string
      mainResult: MainResult | null
      vision: VisionCompletion | null
      /** 没有主结果也没有视觉事实的收口帧（legacy 主线）。 */
      legacy: boolean
    }
  | {
      kind: 'error'
      runId: string | null
      requestId: string
      code: string
      message: string
      retryable: boolean
    }

export function isTerminalEvent(event: RunStreamEvent): boolean {
  return event.kind === 'completed' || event.kind === 'error'
}

function parseStep(input: unknown): RunStep {
  const record = asRecord(input)
  if (record === null) {
    throw protocolViolation('step payload is not an object')
  }
  const sequence = strictOptionalInt(record, 'sequence', 'step')
  if (sequence === null || sequence <= 0) {
    // 步骤序号必须是正整数。
    throw protocolViolation('step.sequence must be a positive integer')
  }
  const role = readEnum(record, 'role', STEP_ROLES)
  const stage = readEnum(record, 'stage', STEP_STAGES)
  const status = readEnum(record, 'status', STEP_STATUSES)
  if (role === null || stage === null || status === null) {
    throw protocolViolation('step role/stage/status not recognized')
  }
  const action = readEnum(record, 'action', STEP_ACTIONS)
  const evidenceRefs = readStringArray(record, 'evidence_refs')
  if (evidenceRefs === null) {
    throw protocolViolation('step.evidence_refs must be a string array')
  }
  return {
    sequence,
    role,
    stage,
    action,
    status,
    durationMs: strictOptionalInt(record, 'duration_ms', 'step'),
    code: readOptionalString(record, 'code'),
    evidenceRefs,
  }
}

/**
 * 可空字段的**严格**读取：区分「缺失/null = 未知」与「给了但类型不对 = 报文损坏」。
 *
 * 后者不能悄悄变成「未知」——那会把一个坏报文伪装成「服务端没提供该事实」。
 */
function strictOptionalString(
  record: Record<string, unknown>,
  key: string,
  where: string,
): string | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'string') {
    throw protocolViolation(`${where}.${key} must be a string when present`)
  }
  return value
}

function strictOptionalInt(
  record: Record<string, unknown>,
  key: string,
  where: string,
): number | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw protocolViolation(`${where}.${key} must be an integer when present`)
  }
  return value
}

function strictOptionalBool(
  record: Record<string, unknown>,
  key: string,
  where: string,
): boolean | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  if (typeof value !== 'boolean') {
    throw protocolViolation(`${where}.${key} must be a boolean when present`)
  }
  return value
}

function parseMainResult(input: unknown): MainResult {
  const record = asRecord(input)
  if (record === null) {
    throw protocolViolation('main_result is not an object')
  }
  const where = 'main_result'
  const resultKind = readEnum(record, 'result_kind', RESULT_KINDS)
  const executionPath = readEnum(record, 'execution_path', EXECUTION_PATHS)
  const terminationReason = readEnum(record, 'termination_reason', TERMINATION_REASONS)
  const body = readNonEmptyString(record, 'body')
  const upgradedRaw = record.upgraded_from_simple
  if (
    resultKind === null ||
    executionPath === null ||
    terminationReason === null ||
    body === null ||
    typeof upgradedRaw !== 'boolean'
  ) {
    throw protocolViolation('main_result required fields are missing or invalid')
  }
  // check_strength 是 omitempty：缺失即 null，绝不默认为某个强度；
  // 认不出来的取值同样保持 null，由发布校验拒绝，不在这里把整流判坏。
  const checkStrength = readEnum(record, 'check_strength', CHECK_STRENGTHS)
  const missing = record.missing_information
  let missingInformation: string[] = []
  if (missing !== undefined && missing !== null) {
    const parsed = readStringArray(record, 'missing_information')
    if (parsed === null) {
      throw protocolViolation('main_result.missing_information must be a string array')
    }
    missingInformation = parsed
  }
  return {
    resultKind,
    executionPath,
    checkStrength,
    terminationReason,
    body,
    upgradedFromSimple: upgradedRaw,
    missingInformation,
    candidateId: strictOptionalString(record, 'candidate_id', where),
    candidateGeneration: strictOptionalInt(record, 'candidate_generation', where),
    sourceRunId: strictOptionalString(record, 'source_run_id', where),
    solverTurnsStarted: strictOptionalInt(record, 'solver_turns_started', where),
    modelRequestsStarted: strictOptionalInt(record, 'model_requests_started', where),
    toolCallsStarted: strictOptionalInt(record, 'tool_calls_started', where),
    verificationTurnsStarted: strictOptionalInt(record, 'verification_turns_started', where),
    revisionCount: strictOptionalInt(record, 'revision_count', where),
    chargedTokens: strictOptionalInt(record, 'charged_tokens', where),
    usageEstimated: strictOptionalBool(record, 'usage_estimated', where),
    configVersion: strictOptionalString(record, 'config_version', where),
    promptVersion: strictOptionalString(record, 'prompt_version', where),
    schemaVersion: strictOptionalString(record, 'schema_version', where),
    protocolVersion: strictOptionalString(record, 'protocol_version', where),
  }
}

function parseVisionCompletion(record: Record<string, unknown>): VisionCompletion | null {
  const visionStatus = readEnum(record, 'vision_status', VISION_STATUSES)
  if (visionStatus === null) {
    return null
  }
  return {
    visionStatus,
    nextAction: readEnum(record, 'next_action', VISION_NEXT_ACTIONS),
    prompt: strictOptionalString(record, 'prompt', 'completed'),
    clarificationId: strictOptionalString(record, 'clarification_id', 'completed'),
  }
}

export interface StreamIdentity {
  /** 发起这次 stream 时已知的 request_id（必须完全一致）。 */
  requestId: string
  /** 已知的 run_id；为 null 时以第一帧为准。 */
  runId: string | null
}

export interface ParsedFrame {
  event: RunStreamEvent | null
  /** 帧里新出现的 run_id（若与已知不同则已抛错）。 */
  runId: string | null
}

/**
 * 把一个已解码的帧转成受控事件。
 *
 * 返回的 event 为 null 表示这帧只是心跳/注释，不是消息。
 * 任何身份不符、字段非法、未知业务事件都会抛协议异常，由上层受控停止并去核对状态。
 */
export function parseStreamFrame(frame: SseFrame, identity: StreamIdentity): ParsedFrame {
  if (frame.isCommentOnly) {
    return { event: null, runId: null }
  }
  if (frame.event === null) {
    // 有 data 却没有 event：按规范是 message，本流不接受。
    throw protocolViolation('frame has data but no event name')
  }
  if (!STREAM_EVENT_NAMES.includes(frame.event as StreamEventName)) {
    throw protocolViolation(`unknown stream event: ${frame.event}`)
  }
  const name = frame.event as StreamEventName
  if (!frame.hasData) {
    throw protocolViolation(`event ${name} has no data field`)
  }

  let parsed: unknown
  try {
    parsed = JSON.parse(frame.data)
  } catch {
    throw protocolViolation(`event ${name} data is not valid JSON`)
  }
  const record = asRecord(parsed)
  if (record === null) {
    throw protocolViolation(`event ${name} data is not a JSON object`)
  }

  const requestId = readNonEmptyString(record, 'request_id')
  if (requestId === null || requestId !== identity.requestId) {
    throw protocolViolation(`event ${name} request_id mismatch`)
  }

  // notice（pin 漂移那类）允许不带 run_id；其余事件运行号必须存在且一致。
  const runId = readNonEmptyString(record, 'run_id')
  const runIdOptional = name === 'notice' || name === 'error'
  if (!runIdOptional && runId === null) {
    throw protocolViolation(`event ${name} is missing run_id`)
  }
  if (runId !== null && identity.runId !== null && runId !== identity.runId) {
    throw protocolViolation(`event ${name} run_id mismatch`)
  }

  switch (name) {
    case 'started':
      return { event: { kind: 'started', runId: runId ?? '', requestId }, runId }

    case 'progress': {
      const stage = readNonEmptyString(record, 'stage')
      if (stage === null || stage.length > 64) {
        throw protocolViolation('progress.stage missing or too long')
      }
      return { event: { kind: 'progress', runId: runId ?? '', requestId, stage }, runId }
    }

    case 'delta': {
      const content = record.content
      if (typeof content !== 'string') {
        throw protocolViolation('delta.content must be a string')
      }
      return { event: { kind: 'delta', runId: runId ?? '', requestId, content }, runId }
    }

    case 'notice': {
      const code = readNonEmptyString(record, 'code')
      if (code === null) {
        throw protocolViolation('notice.code missing')
      }
      return {
        event: {
          kind: 'notice',
          runId,
          requestId,
          code,
          message: readOptionalString(record, 'message') ?? '',
        },
        runId,
      }
    }

    case 'step':
      return {
        event: { kind: 'step', runId: runId ?? '', requestId, step: parseStep(record.step) },
        runId,
      }

    case 'completed': {
      const hasMainResult = record.main_result !== undefined && record.main_result !== null
      const vision = parseVisionCompletion(record)
      const mainResult = hasMainResult ? parseMainResult(record.main_result) : null
      if (
        mainResult !== null &&
        vision !== null &&
        (vision.visionStatus === 'needs_clarification' || vision.visionStatus === 'needs_reupload')
      ) {
        // 图片还没满足条件时不可能有正式答案，同时出现就是自相矛盾。
        throw protocolViolation(
          'completed frame claims both a main result and an unmet image state',
        )
      }
      return {
        event: {
          kind: 'completed',
          runId: runId ?? '',
          requestId,
          mainResult,
          vision,
          // 既没有主结果也没有视觉事实：这是**合法**的 legacy 收口帧。
          // 「这次到底该不该有主结果」要按运行持久化的选择事实判断，
          // 那是工作台的事，解析层不越权替它判非法。
          legacy: mainResult === null && vision === null,
        },
        runId,
      }
    }

    case 'error': {
      const code = readNonEmptyString(record, 'code')
      const retryable = record.retryable
      if (code === null || typeof retryable !== 'boolean') {
        throw protocolViolation('error frame requires code and retryable')
      }
      return {
        event: {
          kind: 'error',
          runId,
          requestId,
          code,
          message: readOptionalString(record, 'message') ?? '',
          retryable,
        },
        runId,
      }
    }
  }
}
