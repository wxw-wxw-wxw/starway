import { ApiCode, ApiError } from '@/api/errors'

import {
  ANSWER_MODES,
  CHECK_STRENGTHS,
  CLARIFICATION_STATUSES,
  EDUCATION_STAGES,
  EXECUTION_PATHS,
  IMAGE_AVAILABILITY,
  IMAGE_STATUSES,
  MEMORY_SEARCH_MODES,
  MESSAGE_ROLES,
  MESSAGE_STATUSES,
  RESULT_KINDS,
  RUN_STATUSES,
  SUBJECTS,
  TERMINATION_REASONS,
  VISION_STATUSES,
} from './enums'
import type {
  AnswerMode,
  CheckStrength,
  ClarificationStatus,
  EducationStage,
  ExecutionPath,
  ImageAvailability,
  ImageStatus,
  MemorySearchMode,
  MessageRole,
  MessageStatus,
  ResultKind,
  RunStatus,
  Subject,
  TerminationReason,
  VisionStatus,
} from './enums'

/**
 * 后端 DTO 的严格运行时解析。
 *
 * 和 A 的 `api/contracts.ts` 同一个原则：**不用 as 断言**。
 * 后端字段是 snake_case、且大量使用「指针 + 无 omitempty」，
 * 所以 `null` 表示「未知」，与 `0` / `false` 严格区分 —— 这里必须原样保留。
 */

export function malformedResponseError(where: string): ApiError {
  return new ApiError({
    reason: 'http',
    status: 200,
    code: ApiCode.malformedResponse,
    message: `malformed payload: ${where}`,
  })
}

export function protocolViolation(where: string): ApiError {
  return new ApiError({
    reason: 'local',
    code: ApiCode.streamProtocolViolation,
    message: `stream protocol violation: ${where}`,
  })
}

export function asRecord(input: unknown): Record<string, unknown> | null {
  if (typeof input !== 'object' || input === null || Array.isArray(input)) {
    return null
  }
  return input as Record<string, unknown>
}

export function readString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  return typeof value === 'string' ? value : null
}

export function readNonEmptyString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  return typeof value === 'string' && value !== '' ? value : null
}

/** 「指针 + 无 omitempty」的字段：缺失或 null 都表示未知。 */
export function readOptionalString(record: Record<string, unknown>, key: string): string | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  return typeof value === 'string' ? value : null
}

export function readOptionalBool(record: Record<string, unknown>, key: string): boolean | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  return typeof value === 'boolean' ? value : null
}

export function readOptionalInt(record: Record<string, unknown>, key: string): number | null {
  const value = record[key]
  if (value === undefined || value === null) {
    return null
  }
  return typeof value === 'number' && Number.isInteger(value) ? value : null
}

export function readStringArray(record: Record<string, unknown>, key: string): string[] | null {
  const value = record[key]
  if (!Array.isArray(value)) {
    return null
  }
  if (!value.every((item) => typeof item === 'string')) {
    return null
  }
  return value as string[]
}

function readEnum<T extends readonly string[]>(
  record: Record<string, unknown>,
  key: string,
  allowed: T,
): T[number] | null {
  const value = record[key]
  if (typeof value !== 'string') {
    return null
  }
  return (allowed as readonly string[]).includes(value) ? (value as T[number]) : null
}

function requireEnum<T extends readonly string[]>(
  record: Record<string, unknown>,
  key: string,
  allowed: T,
  where: string,
): T[number] {
  const value = readEnum(record, key, allowed)
  if (value === null) {
    throw malformedResponseError(`${where}.${key}`)
  }
  return value
}

// ————————————————————— 会话 —————————————————————

export interface Conversation {
  id: string
  title: string | null
  subject: Subject | null
  educationStage: EducationStage | null
  version: number
  createdAt: string
  updatedAt: string
}

export function parseConversation(input: unknown): Conversation | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const id = readNonEmptyString(record, 'id')
  const version = readOptionalInt(record, 'version')
  const createdAt = readNonEmptyString(record, 'created_at')
  if (id === null || version === null || createdAt === null) {
    return null
  }
  // subject / education_stage 可以是 null：题目与元数据本来就是可选的。
  const subjectRaw = record.subject
  if (
    subjectRaw !== null &&
    subjectRaw !== undefined &&
    !SUBJECTS.includes(subjectRaw as Subject)
  ) {
    return null
  }
  const stageRaw = record.education_stage
  if (
    stageRaw !== null &&
    stageRaw !== undefined &&
    !EDUCATION_STAGES.includes(stageRaw as EducationStage)
  ) {
    return null
  }
  return {
    id,
    title: readOptionalString(record, 'title'),
    subject: (subjectRaw ?? null) as Subject | null,
    educationStage: (stageRaw ?? null) as EducationStage | null,
    version,
    createdAt,
    updatedAt: readNonEmptyString(record, 'updated_at') ?? createdAt,
  }
}

export interface Page<T> {
  items: T[]
  limit: number
  offset: number
  total: number
  hasMore: boolean
}

export function parsePage<T>(
  input: unknown,
  parseItem: (raw: unknown) => T | null,
  where: string,
): Page<T> | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const rawItems = record.items
  if (!Array.isArray(rawItems)) {
    throw malformedResponseError(`${where}.items`)
  }
  const limit = readOptionalInt(record, 'limit')
  const offset = readOptionalInt(record, 'offset')
  const total = readOptionalInt(record, 'total')
  if (limit === null || offset === null || total === null) {
    throw malformedResponseError(`${where}.pagination`)
  }
  const items: T[] = []
  for (const raw of rawItems) {
    const item = parseItem(raw)
    if (item === null) {
      // 单条坏数据不能悄悄消失，也不能当合法分页继续用。
      throw malformedResponseError(`${where}.items[]`)
    }
    items.push(item)
  }
  return {
    items,
    limit,
    offset,
    total,
    hasMore: record.has_more === true,
  }
}

// ————————————————————— 图片 —————————————————————

/**
 * 图片的公共字段。
 *
 * 注意后端有**三种**图片对象，字段并不一样：
 * - `conversationMessageImageResponse`：有 `ordinal` 与 `availability`；
 * - `agentRunImageResponse`：有 `ordinal`；
 * - `aiImageResponse`（上传/删除回执）：**没有** `ordinal`，但有 `status`/`version`。
 * 所以 ordinal 只在消息与轮次里要求，上传回执不能要求它。
 */
interface ImageCore {
  id: string
  originalFilename: string
  mimeType: string
  sizeBytes: number
  width: number
  height: number
}

function parseImageCore(record: Record<string, unknown>): ImageCore | null {
  const id = readNonEmptyString(record, 'id')
  const sizeBytes = readOptionalInt(record, 'size_bytes')
  const width = readOptionalInt(record, 'width')
  const height = readOptionalInt(record, 'height')
  if (id === null || sizeBytes === null || width === null || height === null) {
    return null
  }
  return {
    id,
    originalFilename: readString(record, 'original_filename') ?? '',
    mimeType: readString(record, 'mime_type') ?? '',
    sizeBytes,
    width,
    height,
  }
}

export interface MessageImage extends ImageCore {
  ordinal: number
  /** `available` / `expired`：历史图片是否还能取到授权预览。 */
  availability: ImageAvailability | null
}

function parseMessageImage(input: unknown): MessageImage | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const core = parseImageCore(record)
  const ordinal = readOptionalInt(record, 'ordinal')
  if (core === null || ordinal === null) {
    return null
  }
  return { ...core, ordinal, availability: readEnum(record, 'availability', IMAGE_AVAILABILITY) }
}

/**
 * `vision_analysis` 里**已验证的公开事实**。
 *
 * 后端这个对象是 Python 分析与 Go 契约共同冻结的：`status` 必然是
 * `sufficient` / `needs_clarification` / `needs_reupload` 之一，且
 * `needs_clarification` 必带 `clarification_question`、`needs_reupload` 必带 `reupload_reason`。
 * 这里只取这几点用于「历史图片下一步是什么」，**不渲染**整个对象，
 * 也不去猜契约里没有的字段（原始值仍完整保留在 `visionAnalysis` 里备查）。
 */
export interface VisionSummary {
  status: VisionStatus
  clarificationQuestion: string | null
  reuploadReason: string | null
}

export function parseVisionSummary(input: unknown): VisionSummary | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const status = readEnum(record, 'status', VISION_STATUSES)
  if (status === null) {
    return null
  }
  return {
    status,
    clarificationQuestion: readOptionalString(record, 'clarification_question'),
    reuploadReason: readOptionalString(record, 'reupload_reason'),
  }
}

export interface UploadedImage extends ImageCore {
  status: ImageStatus
  version: number
  uploadedAt: string
}

/** 上传/删除回执里的 image：没有 ordinal，多出状态与版本。 */
export function parseUploadedImage(input: unknown): UploadedImage | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const core = parseImageCore(record)
  const status = readEnum(record, 'status', IMAGE_STATUSES)
  const version = readOptionalInt(record, 'version')
  if (core === null || status === null || version === null) {
    return null
  }
  return {
    ...core,
    status,
    version,
    uploadedAt: readNonEmptyString(record, 'created_at') ?? '',
  }
}

export interface UploadResult {
  image: UploadedImage
  replayed: boolean
}

export function parseUploadResult(input: unknown): UploadResult | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const image = parseUploadedImage(record.image)
  if (image === null || typeof record.replayed !== 'boolean') {
    return null
  }
  return { image, replayed: record.replayed }
}

export interface DeleteResult {
  image: UploadedImage
  replayed: boolean
}

export function parseDeleteResult(input: unknown): DeleteResult | null {
  return parseUploadResult(input)
}

export interface PreviewResult {
  url: string
  expiresInSeconds: number
}

export function parsePreviewResult(input: unknown): PreviewResult | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const url = readNonEmptyString(record, 'url')
  const expiresInSeconds = readOptionalInt(record, 'expires_in_seconds')
  if (url === null || expiresInSeconds === null) {
    return null
  }
  return { url, expiresInSeconds }
}

// ————————————————————— 运行与消息 —————————————————————

/** 历史消息上附带的运行事实（runFactsResponse）。null 表示未知，不是 0。 */
export interface RunFacts {
  runId: string | null
  /** 权威子运行存在性；旧服务未提供时为未知。 */
  hasRetry: boolean | null
  requestId: string
  status: RunStatus
  answerMode: AnswerMode | null
  resultKind: ResultKind | null
  executionPath: ExecutionPath | null
  upgradedFromSimple: boolean | null
  checkStrength: CheckStrength | null
  terminationReason: TerminationReason | null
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

export function parseRunFacts(input: unknown): RunFacts | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const requestId = readNonEmptyString(record, 'request_id')
  const status = readEnum(record, 'status', RUN_STATUSES)
  if (requestId === null || status === null) {
    return null
  }
  if (record.has_retry != null && typeof record.has_retry !== 'boolean') return null
  return {
    runId: readOptionalString(record, 'run_id'),
    hasRetry: readOptionalBool(record, 'has_retry'),
    requestId,
    status,
    answerMode: readEnum(record, 'answer_mode', ANSWER_MODES),
    resultKind: readEnum(record, 'result_kind', RESULT_KINDS),
    executionPath: readEnum(record, 'execution_path', EXECUTION_PATHS),
    upgradedFromSimple: readOptionalBool(record, 'upgraded_from_simple'),
    checkStrength: readEnum(record, 'check_strength', CHECK_STRENGTHS),
    terminationReason: readEnum(record, 'termination_reason', TERMINATION_REASONS),
    sourceRunId: readOptionalString(record, 'source_run_id'),
    solverTurnsStarted: readOptionalInt(record, 'solver_turns_started'),
    modelRequestsStarted: readOptionalInt(record, 'model_requests_started'),
    toolCallsStarted: readOptionalInt(record, 'tool_calls_started'),
    verificationTurnsStarted: readOptionalInt(record, 'verification_turns_started'),
    revisionCount: readOptionalInt(record, 'revision_count'),
    chargedTokens: readOptionalInt(record, 'charged_tokens'),
    usageEstimated: readOptionalBool(record, 'usage_estimated'),
    configVersion: readOptionalString(record, 'config_version'),
    promptVersion: readOptionalString(record, 'prompt_version'),
    schemaVersion: readOptionalString(record, 'schema_version'),
    protocolVersion: readOptionalString(record, 'protocol_version'),
  }
}

export interface Message {
  id: string
  conversationId: string
  sequenceNumber: number
  role: MessageRole
  content: string
  status: MessageStatus
  version: number
  createdAt: string
  /** 后端返回 `updated_at`；缺失时回落成 createdAt（老的合成夹具没有它）。 */
  updatedAt: string
  images: MessageImage[]
  /**
   * 后端这里是 json.RawMessage：**完整原值**备查，任何地方都不直接渲染它
   * （里面有 2 万字符级的转写文本，形状也不是给界面用的）。
   */
  visionAnalysis: unknown
  /** 从 vision_analysis 里取出的、契约保证的公开事实。 */
  vision: VisionSummary | null
  run: RunFacts | null
}

export function parseMessage(input: unknown): Message | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const id = readNonEmptyString(record, 'id')
  const conversationId = readNonEmptyString(record, 'conversation_id')
  const sequenceNumber = readOptionalInt(record, 'sequence_number')
  const content = readString(record, 'content')
  const version = readOptionalInt(record, 'version')
  const createdAt = readNonEmptyString(record, 'created_at')
  if (
    id === null ||
    conversationId === null ||
    sequenceNumber === null ||
    content === null ||
    version === null ||
    createdAt === null
  ) {
    return null
  }
  const role = requireEnum(record, 'role', MESSAGE_ROLES, 'message')
  const status = requireEnum(record, 'status', MESSAGE_STATUSES, 'message')

  let images: MessageImage[] = []
  if (record.images !== undefined) {
    const rawImages = record.images
    if (!Array.isArray(rawImages)) {
      throw malformedResponseError('message.images')
    }
    images = []
    for (const raw of rawImages) {
      const parsed = parseMessageImage(raw)
      if (parsed === null) {
        throw malformedResponseError('message.images[]')
      }
      images.push(parsed)
    }
  }

  let run: RunFacts | null = null
  if (record.run !== undefined && record.run !== null) {
    run = parseRunFacts(record.run)
    if (run === null) {
      throw malformedResponseError('message.run')
    }
  }

  return {
    id,
    conversationId,
    sequenceNumber,
    role,
    content,
    status,
    version,
    createdAt,
    updatedAt: readNonEmptyString(record, 'updated_at') ?? createdAt,
    images,
    visionAnalysis: record.vision_analysis,
    vision: parseVisionSummary(record.vision_analysis),
    run,
  }
}

export interface RunImage {
  id: string
  ordinal: number
  originalFilename: string
  mimeType: string
  sizeBytes: number
  width: number
  height: number
}

function parseRunImage(input: unknown): RunImage | null {
  return parseMessageImage(input)
}

export interface Run {
  /** 注意：实时运行对象里运行号叫 `id`；只有历史事实里才有 `run_id`。 */
  id: string
  hasRetry: boolean | null
  retryOfRunId: string | null
  requestId: string
  conversationId: string
  status: RunStatus
  mode: string
  memorySearchMode: MemorySearchMode
  /** 这一轮对应的助手消息 ID：把实时结果挂到正确气泡上的权威依据。 */
  assistantMessageId: string | null
  errorCode: string | null
  answerMode: AnswerMode | null
  resultKind: ResultKind | null
  executionPath: ExecutionPath | null
  checkStrength: CheckStrength | null
  terminationReason: TerminationReason | null
  sourceRunId: string | null
  upgradedFromSimple: boolean | null
  revisionCount: number | null
  chargedTokens: number | null
  usageEstimated: boolean | null
  version: number
}

export function parseRun(input: unknown): Run | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  if (record.has_retry != null && typeof record.has_retry !== 'boolean') return null
  if (record.retry_of_run_id != null && typeof record.retry_of_run_id !== 'string') return null
  const id = readNonEmptyString(record, 'id')
  const requestId = readNonEmptyString(record, 'request_id')
  const conversationId = readNonEmptyString(record, 'conversation_id')
  const status = readEnum(record, 'status', RUN_STATUSES)
  const memorySearchMode = readEnum(record, 'memory_search_mode', MEMORY_SEARCH_MODES)
  const version = readOptionalInt(record, 'version')
  if (
    id === null ||
    requestId === null ||
    conversationId === null ||
    status === null ||
    memorySearchMode === null ||
    version === null
  ) {
    return null
  }
  return {
    id,
    hasRetry: readOptionalBool(record, 'has_retry'),
    retryOfRunId: readOptionalString(record, 'retry_of_run_id'),
    requestId,
    conversationId,
    status,
    mode: readString(record, 'mode') ?? '',
    memorySearchMode,
    assistantMessageId: readOptionalString(record, 'assistant_message_id'),
    errorCode: readOptionalString(record, 'error_code'),
    answerMode: readEnum(record, 'answer_mode', ANSWER_MODES),
    resultKind: readEnum(record, 'result_kind', RESULT_KINDS),
    executionPath: readEnum(record, 'execution_path', EXECUTION_PATHS),
    checkStrength: readEnum(record, 'check_strength', CHECK_STRENGTHS),
    terminationReason: readEnum(record, 'termination_reason', TERMINATION_REASONS),
    sourceRunId: readOptionalString(record, 'source_run_id'),
    upgradedFromSimple: readOptionalBool(record, 'upgraded_from_simple'),
    revisionCount: readOptionalInt(record, 'revision_count'),
    chargedTokens: readOptionalInt(record, 'charged_tokens'),
    usageEstimated: readOptionalBool(record, 'usage_estimated'),
    version,
  }
}

export interface ClarificationSnapshot {
  id: string
  questionContent: string
  status: ClarificationStatus
  version: number
}

export function parseClarificationSnapshot(input: unknown): ClarificationSnapshot | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const id = readNonEmptyString(record, 'id')
  const questionContent = readString(record, 'question_content')
  const status = readEnum(record, 'status', CLARIFICATION_STATUSES)
  const version = readOptionalInt(record, 'version')
  if (id === null || questionContent === null || status === null || version === null) {
    return null
  }
  return { id, questionContent, status, version }
}

/** 「完整的一轮」：POST messages、GET agent-runs、retry、澄清 continuation 都是它。 */
export interface Turn {
  userMessage: Message
  assistantMessage: Message
  run: Run
  images: RunImage[]
  imageClarification: ClarificationSnapshot | null
}

export function parseTurn(input: unknown): Turn | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const userMessage = parseMessage(record.user_message)
  const assistantMessage = parseMessage(record.assistant_message)
  const run = parseRun(record.run)
  if (userMessage === null || assistantMessage === null || run === null) {
    return null
  }
  let images: RunImage[] = []
  if (record.images !== undefined && record.images !== null) {
    if (!Array.isArray(record.images)) {
      throw malformedResponseError('turn.images')
    }
    for (const raw of record.images) {
      const parsed = parseRunImage(raw)
      if (parsed === null) {
        throw malformedResponseError('turn.images[]')
      }
      images.push(parsed)
    }
  }
  let imageClarification: ClarificationSnapshot | null = null
  if (record.image_clarification !== undefined && record.image_clarification !== null) {
    imageClarification = parseClarificationSnapshot(record.image_clarification)
    if (imageClarification === null) {
      throw malformedResponseError('turn.image_clarification')
    }
  }
  return { userMessage, assistantMessage, run, images, imageClarification }
}

export interface ClarificationRecord {
  id: string
  conversationId: string
  questionContent: string
  answerContent: string | null
  status: ClarificationStatus
  version: number
}

export function parseClarificationRecord(input: unknown): ClarificationRecord | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const id = readNonEmptyString(record, 'id')
  const conversationId = readNonEmptyString(record, 'conversation_id')
  const questionContent = readString(record, 'question_content')
  const status = readEnum(record, 'status', CLARIFICATION_STATUSES)
  const version = readOptionalInt(record, 'version')
  if (
    id === null ||
    conversationId === null ||
    questionContent === null ||
    status === null ||
    version === null
  ) {
    return null
  }
  return {
    id,
    conversationId,
    questionContent,
    answerContent: readOptionalString(record, 'answer_content'),
    status,
    version,
  }
}

export interface ClarificationAnswerResult {
  clarification: ClarificationRecord
  continuation: Turn
  replayed: boolean
}

export function parseClarificationAnswerResult(input: unknown): ClarificationAnswerResult | null {
  const record = asRecord(input)
  if (record === null) {
    return null
  }
  const clarification = parseClarificationRecord(record.clarification)
  const continuation = parseTurn(record.continuation)
  if (clarification === null || continuation === null || typeof record.replayed !== 'boolean') {
    return null
  }
  return { clarification, continuation, replayed: record.replayed }
}

export { readEnum, requireEnum }
