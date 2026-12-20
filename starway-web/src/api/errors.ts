/**
 * 错误口径集中在这里。
 *
 * 后端所有失败响应都是**扁平**的 `{"code": "...", "message": "..."}`，
 * 没有 `data` 或 `error` 包装层（见 internal/handler/auth.go 的 errorResponse）。
 * 前端只按 `code` 做固定映射，不把后端 message 直接当唯一文案来源，
 * 也不把任何密码、令牌、Cookie 带进错误对象或日志。
 */

/** 后端错误码 + 少量前端本地合成码。 */
export const ApiCode = {
  // —— 前端本地合成（无 HTTP 响应，或响应不可用） ——
  networkError: 'network_error',
  requestTimeout: 'request_timeout',
  requestAborted: 'request_aborted',
  malformedResponse: 'malformed_response',
  unexpectedStatus: 'unexpected_status',
  csrfCookieMissing: 'csrf_cookie_missing',
  /** 结果属于已被作废的认证代次：必须丢弃，不能当成当前会话的结论。 */
  staleGeneration: 'stale_generation',

  // —— 认证 ——
  invalidCredentials: 'invalid_credentials',
  invalidRefreshCredentials: 'invalid_refresh_credentials',
  sessionInvalid: 'session_invalid',
  missingToken: 'missing_token',
  invalidToken: 'invalid_token',
  userDisabled: 'user_disabled',
  originNotAllowed: 'origin_not_allowed',
  refreshCsrfMismatch: 'refresh_csrf_mismatch',
  refreshConflict: 'refresh_conflict',
  authUnavailable: 'auth_unavailable',
  rateLimited: 'rate_limited',
  rateLimitUnavailable: 'rate_limit_unavailable',

  // —— 注册 / 请求体 ——
  usernameAlreadyExists: 'username_already_exists',
  invalidUsername: 'invalid_username',
  invalidPassword: 'invalid_password',
  invalidRegistrationRole: 'invalid_registration_role',
  currentPasswordIncorrect: 'current_password_incorrect',
  invalidPasswordChange: 'invalid_password_change',
  passwordChangeConflict: 'password_change_conflict',
  invalidRequest: 'invalid_request',
  invalidLoginRequest: 'invalid_login_request',
  internalError: 'internal_error',

  // —— 流式读取本地合成（都表示「本批不假装拿到了结果」） ——
  /** 200 但不是 text/event-stream：HTML 错误页不算流式成功。 */
  streamContentTypeInvalid: 'stream_content_type_invalid',
  /** 响应头迟迟不来。 */
  streamHeaderTimeout: 'stream_header_timeout',
  /** 长时间没有任何字节进展。 */
  streamStalled: 'stream_stalled',
  /** 总读取时长超限。 */
  streamTotalTimeout: 'stream_total_timeout',
  /** 单个未完成帧超过字节上限。 */
  streamFrameTooLarge: 'stream_frame_too_large',
  /** EOF 时还有半截帧，或终帧缺失：不能冒充完成。 */
  streamIncomplete: 'stream_incomplete',
  /** 帧本身违反协议（终帧重复、终帧后还有业务事件、非法 JSON 等）。 */
  streamProtocolViolation: 'stream_protocol_violation',
  /** 本地图片预检不通过（不做请求）。 */
  attachmentRejected: 'attachment_rejected',

  // —— 会话 / 运行 ——
  invalidConversationId: 'invalid_conversation_id',
  invalidConversationMetadata: 'invalid_conversation_metadata',
  invalidPagination: 'invalid_pagination',
  invalidCourseSearch: 'invalid_course_search',
  courseCursorRequired: 'course_cursor_required',
  invalidCourseCursor: 'invalid_course_cursor',
  invalidConversationVersion: 'invalid_conversation_version',
  invalidAgentRequestId: 'invalid_agent_request_id',
  invalidConversationMessage: 'invalid_conversation_message',
  invalidMemorySearchMode: 'invalid_memory_search_mode',
  invalidImageIds: 'invalid_image_ids',
  invalidAnswerMode: 'invalid_answer_mode',
  invalidSourceRunId: 'invalid_source_run_id',
  duplicateRequestField: 'duplicate_request_field',
  conversationNotFound: 'conversation_not_found',
  agentRunNotFound: 'agent_run_not_found',
  clarificationSourceUnavailable: 'clarification_source_unavailable',
  conversationUpdateConflict: 'conversation_update_conflict',
  conversationHasActiveRun: 'conversation_has_active_run',
  agentRequestConflict: 'agent_request_conflict',
  agentRunNotRetryable: 'agent_run_not_retryable',
  agentRunRetryConflict: 'agent_run_retry_conflict',
  runOutcomeUnknown: 'run_outcome_unknown',
  agentRunAdmissionTimeout: 'agent_run_admission_timeout',
  dualPathUnavailable: 'dual_path_unavailable',
  aiConversationForbidden: 'ai_conversation_forbidden',
  agentRunNotStreamable: 'agent_run_not_streamable',
  agentRunExpired: 'agent_run_expired',
  agentRuntimeUnavailable: 'agent_runtime_unavailable',
  agentRuntimeContextInvalid: 'agent_runtime_context_invalid',
  streamingUnsupported: 'streaming_unsupported',
  mainResultTooLarge: 'main_result_too_large',

  // —— 图片 ——
  aiImageNotFound: 'ai_image_not_found',
  aiImageUnavailable: 'ai_image_unavailable',
  aiImageExpired: 'ai_image_expired',
  invalidAiImage: 'invalid_ai_image',
  aiImageRequestTooLarge: 'ai_image_request_too_large',
  imageInUse: 'image_in_use',
  imageUploadRequestConflict: 'image_upload_request_conflict',
  imageUploadResultUncertain: 'image_upload_result_uncertain',
  aiImageInputUnavailable: 'ai_image_input_unavailable',
  aiImageUploadUnavailable: 'ai_image_upload_unavailable',
  aiImageRepositoryUnavailable: 'ai_image_repository_unavailable',
  objectStorageUnavailable: 'object_storage_unavailable',

  // —— 图片澄清 ——
  imageClarificationNotFound: 'image_clarification_not_found',
  imageClarificationConflict: 'image_clarification_conflict',
  imageClarificationUnavailable: 'image_clarification_unavailable',
  invalidImageClarificationAnswer: 'invalid_image_clarification_answer',
  invalidImageClarificationId: 'invalid_image_clarification_id',
  agentRunActive: 'agent_run_active',

  // —— 附件下载的本地合成码（后端 302 之后由浏览器读对象存储） ——
  /** 浏览器只拿到 opaque/opaqueredirect 响应：读不到内容，也不算下载成功。 */
  downloadOpaqueResponse: 'download_opaque_response',
  /** 拿到的是 JSON/HTML，而不是文件字节：拒绝用它冒充附件。 */
  downloadNotBinary: 'download_not_binary',
  /** 超过本地允许的下载上限，或响应比声明的更大。 */
  downloadTooLarge: 'download_too_large',
  /** 服务端登记了摘要，但本机无法计算摘要（WebCrypto 缺失或调用失败）：不静默放行。 */
  downloadNotVerified: 'download_not_verified',

  // —— 课程与选课（只列前端需要**编程分支**的码；纯文案映射见 domainMessages） ——
  courseUpdateConflict: 'course_update_conflict',
  courseStatusConflict: 'course_status_conflict',
  invalidCourseStatusTransition: 'invalid_course_status_transition',
  courseCapacityReached: 'course_capacity_reached',
  courseCapacityBelowEnrollment: 'course_capacity_below_enrollment',
  enrollmentAlreadyExists: 'enrollment_already_exists',
  courseNotOpenForEnrollment: 'course_not_open_for_enrollment',
  archivedCourseUpdate: 'archived_course_update',
  archivedCourseLessonCreation: 'archived_course_lesson_creation',
  lessonPositionConflict: 'lesson_position_conflict',
  lessonProgressNotFound: 'lesson_progress_not_found',
  courseNotFound: 'course_not_found',
  lessonNotFound: 'lesson_not_found',

  // —— 作业 / 提交 / 评分 ——
  assignmentNotFound: 'assignment_not_found',
  assignmentUpdateConflict: 'assignment_update_conflict',
  assignmentStatusConflict: 'assignment_status_conflict',
  assignmentNotEditable: 'assignment_not_editable',
  invalidAssignmentStatusTransition: 'invalid_assignment_status_transition',
  assignmentNotOpenForSubmission: 'assignment_not_open_for_submission',
  submissionDeadlinePassed: 'submission_deadline_passed',
  archivedCourseSubmission: 'archived_course_submission',
  submissionNotFound: 'submission_not_found',
  submissionAttemptNotFound: 'submission_attempt_not_found',
  submissionVersionConflict: 'submission_version_conflict',
  submissionRequestConflict: 'submission_request_conflict',
  /** 结果不确定：必须用**同一个 request_id** 显式重放，不能换编号。 */
  submissionResultUncertain: 'submission_result_uncertain',
  submissionGradeConflict: 'submission_grade_conflict',
  assignmentNotGradable: 'assignment_not_gradable',
  archivedCourseGrading: 'archived_course_grading',
  gradePublicationConflict: 'grade_publication_conflict',
  unsupportedSubmissionFileType: 'unsupported_submission_file_type',

  // —— 会话 Pin（只用前端需要**编程分支**的码；文案映射见下） ——
  conversationPinNotFound: 'conversation_pin_not_found',
  conversationPinVersionConflict: 'conversation_pin_version_conflict',
  messageNotPinEligible: 'message_not_pin_eligible',
  invalidConversationPinVersion: 'invalid_conversation_pin_version',
  invalidMessageVersion: 'invalid_message_version',

  // —— AI 旁路（side thread / side interaction） ——
  /**
   * 旁路把「会话不存在 / 线程不存在或已删除 / 锚点不合格 / 轮次不存在 / 运行不存在」
   * **合并成同一个 404**；前端按上下文区分是谁不见了，不要自造更细的码。
   */
  sideResourceNotFound: 'side_resource_not_found',
  sideActiveRunConflict: 'side_active_run_conflict',
  sideThreadClosed: 'side_thread_closed',
  /** 删除线程时的版本冲突（与 Pin 的冲突是两码事）。 */
  sideThreadConflict: 'side_thread_conflict',
  sideInteractionStateConflict: 'side_interaction_state_conflict',
  sideRetryNotAllowed: 'side_retry_not_allowed',
  sideRetryConflict: 'side_retry_conflict',
  invalidSideQuestion: 'invalid_side_question',
  invalidAnchorMessageId: 'invalid_anchor_message_id',
  invalidSideThreadVersion: 'invalid_side_thread_version',

  // —— 学习画像 / 学习事件 / 复习计划（只列前端需要编程分支的码） ——
  invalidLearningProfile: 'invalid_learning_profile',
  invalidLearningProfileVersion: 'invalid_learning_profile_version',
  emptyLearningProfilePatch: 'empty_learning_profile_patch',
  learningProfileNotFound: 'learning_profile_not_found',
  learningProfileVersionConflict: 'learning_profile_version_conflict',

  invalidLearningEventId: 'invalid_learning_event_id',
  invalidLearningEventVersion: 'invalid_learning_event_version',
  invalidLearningEventFilter: 'invalid_learning_event_filter',
  learningEventNotFound: 'learning_event_not_found',
  learningEventInvalidTransition: 'learning_event_invalid_transition',
  learningEventVersionConflict: 'learning_event_version_conflict',
  learningEventNotDeletable: 'learning_event_not_deletable',
  learningEventSourceUnavailable: 'learning_event_source_unavailable',

  invalidReviewDecision: 'invalid_review_decision',
  reviewDecisionKnowledgePointMissing: 'review_decision_knowledge_point_missing',
  reviewPlanNotFound: 'review_plan_not_found',
  reviewPlanVersionConflict: 'review_plan_version_conflict',

  // —— 复习中心（只列前端需要编程分支的码） ——
  invalidReviewPlanId: 'invalid_review_plan_id',
  invalidReviewPlanFilter: 'invalid_review_plan_filter',
  reviewPlanNotStartable: 'review_plan_not_startable',
  reviewPlanNotDue: 'review_plan_not_due',
  invalidReviewSessionId: 'invalid_review_session_id',
  reviewSessionNotFound: 'review_session_not_found',
  reviewSessionConflict: 'review_session_conflict',
  reviewSessionInvalidState: 'review_session_invalid_state',
  invalidReviewAnswer: 'invalid_review_answer',
  reviewAnswerTooLarge: 'review_answer_too_large',
  reviewItemNotFound: 'review_item_not_found',
  reviewAnswerConflict: 'review_answer_conflict',
  reviewRunConflict: 'review_run_conflict',
  sideReviewNotSettled: 'side_review_not_settled',
} as const

export type ApiCodeValue = (typeof ApiCode)[keyof typeof ApiCode]

/** 失败原因：区分「服务端明确答复」与「我们不知道服务端做了什么」。 */
export type ApiFailureReason =
  /** fetch 直接抛错：离线、连接被拒、DNS 失败。 */
  | 'network'
  /** 前端 10s 超时主动中止。结果未确认，不代表服务端没有执行。 */
  | 'timeout'
  /** 调用方自己中止（换页、清理）。不是用户可见错误。 */
  | 'aborted'
  /** 拿到了 HTTP 响应，但状态码非 2xx。 */
  | 'http'
  /** 请求还没发出去就被本地的前置条件挡住（例如缺 CSRF Cookie）。 */
  | 'local'
  /**
   * 结果在送达时已经失效：它属于一个更早的认证代次。
   * 既不是会话失效，也不是请求失败 —— 只是「不再算数」。
   */
  | 'superseded'

export interface ApiErrorInit {
  reason: ApiFailureReason
  code: string
  message: string
  status?: number
  retryAfterSeconds?: number | null
}

export class ApiError extends Error {
  readonly reason: ApiFailureReason

  readonly code: string

  /** 有 HTTP 响应时为其状态码；网络错误与超时为 0。 */
  readonly status: number

  /** 429 时的 Retry-After（秒）。没有则为 null。 */
  readonly retryAfterSeconds: number | null

  constructor(init: ApiErrorInit) {
    super(init.message)
    this.name = 'ApiError'
    this.reason = init.reason
    this.code = init.code
    this.status = init.status ?? 0
    this.retryAfterSeconds = init.retryAfterSeconds ?? null
  }
}

/** 明确表示「当前会话/刷新凭据已失效」：只有 401 才算。 */
export function isExplicitSessionExpiry(error: unknown): boolean {
  return error instanceof ApiError && error.reason === 'http' && error.status === 401
}

/** 结果未确认：网络、超时、本地配置缺件、服务端说不清楚。不能当成「已撤销」。 */
export function isUnconfirmedFailure(error: unknown): boolean {
  if (!(error instanceof ApiError)) {
    return true
  }
  if (error.reason === 'network' || error.reason === 'timeout' || error.reason === 'local') {
    return true
  }
  if (
    error.code === ApiCode.malformedResponse ||
    error.code === ApiCode.csrfCookieMissing ||
    error.code === ApiCode.refreshConflict
  ) {
    return true
  }
  if (error.reason !== 'http') {
    return false
  }
  return error.status === 409 || error.status === 429 || error.status >= 500
}

const FIXED_MESSAGES: Record<string, string> = {
  [ApiCode.networkError]: '无法连接后端服务。请确认 Go 已在 127.0.0.1:8080 运行。',
  [ApiCode.requestTimeout]: '请求超时，结果未确认，请稍后重试。',
  [ApiCode.requestAborted]: '请求已取消。',
  [ApiCode.malformedResponse]: '服务端返回了无法识别的内容，出于安全已停止处理。',
  [ApiCode.unexpectedStatus]: '服务端返回了异常响应，请稍后重试。',
  [ApiCode.csrfCookieMissing]: '本地校验 Cookie 缺失，请重新登录。',
  [ApiCode.staleGeneration]: '本次请求结果已作废（登录状态在此期间发生了变化），请刷新后重试。',

  [ApiCode.invalidCredentials]: '用户名或密码错误。',
  [ApiCode.invalidRefreshCredentials]: '登录状态已失效，请重新登录。',
  [ApiCode.sessionInvalid]: '会话无效或已过期，请重新登录。',
  [ApiCode.missingToken]: '登录状态已失效，请重新登录。',
  [ApiCode.invalidToken]: '登录状态已失效，请重新登录。',
  [ApiCode.userDisabled]: '账号已被禁用，请联系管理员。',
  [ApiCode.originNotAllowed]:
    '请求来源不被允许。请用 http://localhost:5173 打开，并确认后端 AUTH_PUBLIC_ORIGIN 与之完全一致。',
  [ApiCode.refreshCsrfMismatch]:
    '本地校验 Cookie 不匹配。请确认以 http://localhost:5173 访问，并重新登录。',
  [ApiCode.refreshConflict]: '会话刷新发生冲突（可能在其他标签页或窗口操作），请稍后重试。',
  [ApiCode.authUnavailable]: '认证服务暂不可用，请稍后重试。',
  [ApiCode.rateLimited]: '请求过于频繁，请稍后重试。',
  [ApiCode.rateLimitUnavailable]: '请求保护服务暂不可用，请稍后重试。',

  [ApiCode.usernameAlreadyExists]: '该用户名已被占用，请更换。',
  [ApiCode.invalidUsername]: '用户名长度必须为 3 到 32 个字符。',
  [ApiCode.invalidPassword]: '密码长度必须为 15 到 128 个字符。',
  [ApiCode.invalidRegistrationRole]: '只能注册学生或教师账号，管理员不开放注册。',
  [ApiCode.currentPasswordIncorrect]: '当前密码不正确，请检查后重试。',
  [ApiCode.invalidPasswordChange]:
    '新密码不符合要求，长度应为 15 到 128 个字符，且不能与当前密码相同。',
  [ApiCode.passwordChangeConflict]: '账号状态已发生变化，请重新登录后再确认账号安全状态。',
  [ApiCode.invalidRequest]: '请求体格式无效。',
  [ApiCode.invalidLoginRequest]: '用户名或密码格式无效。',
  [ApiCode.internalError]: '服务器内部错误，请稍后重试。',

  // —— 流式读取 ——
  [ApiCode.streamContentTypeInvalid]:
    '服务端返回的不是事件流（可能是错误页），已停止读取并改为核对运行状态。',
  [ApiCode.streamHeaderTimeout]: '等待回答开始超时，正在核对运行状态。',
  [ApiCode.streamStalled]: '回答长时间没有新内容，已停止读取并核对运行状态。',
  [ApiCode.streamTotalTimeout]: '本次读取已达时长上限，已停止接收并核对运行状态。',
  [ApiCode.streamFrameTooLarge]: '收到超大的数据帧，已受控停止并核对运行状态。',
  [ApiCode.streamIncomplete]: '事件流没有正常结束，已停止读取并核对运行状态。',
  [ApiCode.streamProtocolViolation]: '事件流内容自相矛盾，已停止读取并核对运行状态。',
  [ApiCode.attachmentRejected]:
    '这个文件不符合要求（仅支持 JPEG/PNG/静态 WebP，单张不超过 10MiB）。',

  // —— 会话 / 运行 ——
  [ApiCode.invalidConversationMetadata]: '题目、学科或学段不合法。',
  [ApiCode.invalidPagination]: '分页参数不合法。',
  [ApiCode.invalidCourseSearch]: '请输入所选搜索方式对应的名称或完整教师编号。',
  [ApiCode.courseCursorRequired]: '从第 20 页点击「下一页」继续浏览。',
  [ApiCode.invalidCourseCursor]: '请返回前 20 页重新翻页。',
  [ApiCode.invalidConversationVersion]: '会话版本号不合法。',
  [ApiCode.invalidAgentRequestId]: '请求编号格式无效。',
  [ApiCode.invalidConversationMessage]: '提问内容不符合要求。',
  [ApiCode.invalidMemorySearchMode]: '记忆检索模式不合法。',
  [ApiCode.invalidImageIds]: '图片编号格式无效或超出允许范围。',
  [ApiCode.invalidAnswerMode]: '回答偏好不合法。',
  [ApiCode.invalidSourceRunId]: '来源运行编号格式无效。',
  [ApiCode.duplicateRequestField]: '请求里出现了重复字段。',
  [ApiCode.conversationNotFound]: '这个会话不存在或不属于当前账号。',
  [ApiCode.agentRunNotFound]: '这个运行不存在，或尚未登记。',
  [ApiCode.clarificationSourceUnavailable]:
    '来源运行不可用（跨会话、非补问或已过期），请改发一个完整的新问题。',
  [ApiCode.conversationUpdateConflict]: '会话已被其他操作改动，请刷新后再试。',
  [ApiCode.conversationHasActiveRun]: '该会话已有正在进行的回答，请等它结束或先停止接收。',
  [ApiCode.agentRequestConflict]: '这个请求编号已经用于别的问题，不能复用。',
  [ApiCode.agentRunNotRetryable]: '当前运行不满足主动重试的条件。',
  [ApiCode.agentRunRetryConflict]: '重试请求发生冲突，请刷新后查看运行状态。',
  [ApiCode.runOutcomeUnknown]: '运行结果暂时无法确认，请用原请求编号核对状态。',
  [ApiCode.agentRunAdmissionTimeout]: '服务繁忙，暂时无法接单，请稍后重试。',
  [ApiCode.dualPathUnavailable]: '所选回答偏好当前不可用，请改回自动。',
  [ApiCode.aiConversationForbidden]: '当前账号没有使用 AI 对话的权限。',
  [ApiCode.agentRunNotStreamable]: '这个运行当前不能接收流式输出。',
  [ApiCode.agentRunExpired]: '这个运行已经过期，无法继续接收输出。',
  [ApiCode.agentRuntimeUnavailable]: 'AI 运行时暂不可用，请稍后重试。',
  [ApiCode.streamingUnsupported]: '当前服务不支持流式输出。',
  [ApiCode.mainResultTooLarge]: '正式结果过大，已停止接收，请核对运行状态。',

  // —— 图片 ——
  [ApiCode.aiImageNotFound]: '这张图片不存在或不属于当前账号。',
  [ApiCode.aiImageUnavailable]: '这张图片已不可用，请重新上传。',
  [ApiCode.aiImageExpired]: '这张图片已过期，请重新上传。',
  [ApiCode.invalidAiImage]: '图片文件无效（仅支持 JPEG/PNG/静态 WebP）。',
  [ApiCode.aiImageRequestTooLarge]: '图片超过大小限制。',
  [ApiCode.imageInUse]: '这张图片已被消息引用，不能删除。',
  [ApiCode.imageUploadRequestConflict]: '同一上传编号已用于其他图片，不会再新建一份。',
  [ApiCode.imageUploadResultUncertain]: '上传结果暂时无法确认，可用同一编号重试。',
  [ApiCode.aiImageInputUnavailable]: '图片上传暂时不可用，请稍后重试。',
  [ApiCode.aiImageUploadUnavailable]: '图片上传暂时不可用，请稍后重试。',
  [ApiCode.aiImageRepositoryUnavailable]: '图片数据服务暂时不可用，请稍后重试。',
  [ApiCode.objectStorageUnavailable]: '图片存储服务暂时不可用，请稍后重试。',

  // —— 图片澄清 ——
  [ApiCode.imageClarificationNotFound]: '这条图片澄清记录不存在或不属于当前账号。',
  [ApiCode.imageClarificationConflict]: '这条澄清已经用其他回答或编号解决。',
  [ApiCode.imageClarificationUnavailable]: '澄清服务暂时不可用，请稍后重试。',
  [ApiCode.invalidImageClarificationAnswer]: '澄清回答格式无效。',
  [ApiCode.invalidImageClarificationId]: '澄清编号格式无效。',
  [ApiCode.agentRunActive]: '该会话已有正在进行的回答，请稍后再试。',

  // —— 附件下载（本地合成） ——
  [ApiCode.downloadOpaqueResponse]:
    '浏览器没有把对象存储的响应交给页面（跨源读取被拦截），无法安全保存这个附件。',
  [ApiCode.downloadNotBinary]: '服务端返回的不是文件内容，已拒绝把它当附件保存。',
  [ApiCode.downloadTooLarge]: '附件超过了本地允许的下载上限。',
  [ApiCode.downloadNotVerified]:
    '这个附件登记了校验摘要，但当前环境无法计算摘要（浏览器不支持或计算失败），已停止保存以保证安全。请重试或改用支持 WebCrypto 的浏览器。',

  // —— 课程与选课 ——
  [ApiCode.courseNotFound]: '这门课不存在，或当前账号无权查看。',
  [ApiCode.lessonNotFound]: '这个课时不存在。',
  [ApiCode.courseUpdateConflict]: '课程资料已被其他操作改动，请刷新后重新编辑。',
  [ApiCode.courseStatusConflict]: '课程状态已被其他操作改动，请刷新后重试。',
  [ApiCode.invalidCourseStatusTransition]: '不允许从这个状态切换到你选择的状态。',
  [ApiCode.courseCapacityReached]: '这门课的名额已经满了。',
  [ApiCode.courseCapacityBelowEnrollment]: '容量不能小于当前已选课的人数。',
  [ApiCode.enrollmentAlreadyExists]: '你已经选过这门课了（含此前退课的记录）。',
  [ApiCode.courseNotOpenForEnrollment]: '这门课当前没有开放选课。',
  [ApiCode.archivedCourseUpdate]: '课程已归档，不能再修改资料。',
  [ApiCode.archivedCourseLessonCreation]: '课程已归档，不能再添加课时。',
  [ApiCode.lessonPositionConflict]: '这个课时序号已经被占用，请换一个序号。',
  [ApiCode.lessonProgressNotFound]: '尚无这门课时的学习进度记录。',

  // —— 作业 ——
  [ApiCode.assignmentNotFound]: '这个作业不存在，或当前账号无权查看。',
  [ApiCode.assignmentUpdateConflict]: '作业已被其他操作改动，请刷新后重新编辑。',
  [ApiCode.assignmentStatusConflict]: '作业状态已被其他操作改动，请刷新后重试。',
  [ApiCode.assignmentNotEditable]: '只有草稿状态的作业可以修改内容。',
  [ApiCode.invalidAssignmentStatusTransition]: '不允许从这个状态切换到你选择的状态。',
  [ApiCode.assignmentNotOpenForSubmission]: '这个作业当前不接受提交。',
  [ApiCode.submissionDeadlinePassed]: '已经过了截止时间，无法再提交。',
  [ApiCode.archivedCourseSubmission]: '课程已归档，无法再提交作业。',

  // —— 提交 / 评分 / 发布 ——
  [ApiCode.submissionNotFound]: '还没有提交记录。',
  [ApiCode.submissionAttemptNotFound]: '这次提交次数不存在。',
  [ApiCode.submissionVersionConflict]: '提交版本已经变化，请刷新后按最新版本重新提交。',
  [ApiCode.submissionRequestConflict]: '这个提交编号已经用于另一份内容，不能再复用。',
  [ApiCode.submissionResultUncertain]:
    '提交结果暂时无法确认：可以用同一编号重放这次提交，或先看历史记录核对。',
  [ApiCode.submissionGradeConflict]: '只能给最新一次提交评分，或版本已变化，请刷新后重试。',
  [ApiCode.assignmentNotGradable]: '只有已发布或已关闭的作业可以评分。',
  [ApiCode.archivedCourseGrading]: '课程已归档，不能再评分。',
  [ApiCode.gradePublicationConflict]: '作业或课程状态已变化，暂时无法发布成绩。',
  [ApiCode.unsupportedSubmissionFileType]: '这个文件类型不被接受，或文件内容与声明的类型不符。',

  // —— 会话 Pin ——
  [ApiCode.conversationPinNotFound]: '这个会话还没有固定上下文。',
  [ApiCode.conversationPinVersionConflict]:
    '固定上下文已被其他操作改动，请先刷新读取最新版本，再决定是否替换。',
  [ApiCode.messageNotPinEligible]:
    '这条消息不能固定为上下文（只能是本会话里已完成、且版本匹配的助手消息）。',
  [ApiCode.invalidConversationPinVersion]: '固定上下文的版本号不合法。',
  [ApiCode.invalidMessageVersion]: '消息版本号不合法。',

  // —— AI 旁路 ——
  [ApiCode.sideResourceNotFound]:
    '服务端找不到这条旁路资源（会话、线程、锚点或轮次之一），请刷新后重试。',
  [ApiCode.sideActiveRunConflict]:
    '这个会话已有正在进行的旁路追问，请等它结束或先停止接收，再开新的。',
  [ApiCode.sideThreadClosed]: '这条旁路线程已经关闭，不能再追问。',
  [ApiCode.sideThreadConflict]: '这条旁路线程已被其他操作改动，请刷新后重试。',
  [ApiCode.sideInteractionStateConflict]: '这次旁路追问的状态已经变化，请刷新后重试。',
  [ApiCode.sideRetryNotAllowed]:
    '这次运行不满足主动重试的条件（只有失败或已取消的旁路运行可以重试）。',
  [ApiCode.sideRetryConflict]: '这次运行已经创建过重试，不能重复重试。',
  [ApiCode.invalidSideQuestion]: '追问内容必须去首尾后 1 到 5000 个字符。',
  [ApiCode.invalidAnchorMessageId]: '锚点消息编号格式无效。',
  [ApiCode.invalidSideThreadVersion]: '旁路线程版本号不合法。',

  // —— 学习画像 / 学习事件 / 复习计划 ——
  [ApiCode.invalidLearningProfile]: '学习偏好内容不合法（不能含 NUL，且四个文本有长度上限）。',
  [ApiCode.invalidLearningProfileVersion]: '画像版本号不合法。',
  [ApiCode.emptyLearningProfilePatch]: '没有要修改的学习偏好。',
  [ApiCode.learningProfileNotFound]: '还没有已保存的学习偏好记录。',
  [ApiCode.learningProfileVersionConflict]:
    '学习偏好已被其他操作改动。你的改动还保留着，可以显式读取最新版本后再决定。',
  [ApiCode.invalidLearningEventId]: '学习记录编号格式无效。',
  [ApiCode.invalidLearningEventVersion]: '学习记录版本号不合法。',
  [ApiCode.invalidLearningEventFilter]: '筛选条件不合法（状态不在允许范围内，或筛选文本超长）。',
  [ApiCode.learningEventNotFound]: '这条学习记录不存在，或不属于当前账号。',
  [ApiCode.learningEventInvalidTransition]: '当前状态或来源不允许这个操作。',
  [ApiCode.learningEventVersionConflict]: '这条学习记录已被其他操作改动，请刷新后重试。',
  [ApiCode.learningEventNotDeletable]: '只有主对话或旁路追问派生的记录可以删除。',
  [ApiCode.learningEventSourceUnavailable]:
    '这条记录引用的来源（会话或运行）暂时不可用，暂时不能操作。',
  [ApiCode.invalidReviewDecision]: '复习判断只能是「已掌握」或「需要复习」。',
  [ApiCode.reviewDecisionKnowledgePointMissing]: '这条记录还没有规范的知识点，暂时不能安排复习。',
  [ApiCode.reviewPlanNotFound]: '复习计划不存在，或不属于当前账号。',
  [ApiCode.reviewPlanVersionConflict]: '复习计划已被其他操作改动，请稍后刷新再试。',

  [ApiCode.invalidReviewPlanId]: '复习计划编号格式无效。',
  [ApiCode.invalidReviewPlanFilter]: '筛选条件不合法（状态只能是 active 或 paused）。',
  [ApiCode.reviewPlanNotStartable]: '这个计划已暂停，暂时不能开始复习；先恢复计划。',
  [ApiCode.reviewPlanNotDue]: '这个计划还没有到期。若要提前复习，请明确确认。',
  [ApiCode.invalidReviewSessionId]: '复习场次编号格式无效。',
  [ApiCode.reviewSessionNotFound]: '复习场次不存在，或不属于当前账号。',
  [ApiCode.reviewSessionConflict]: '已经有一场未结束的复习，请先完成或取消它。',
  [ApiCode.reviewSessionInvalidState]: '当前复习状态不允许这个操作，请刷新后查看真实状态。',
  [ApiCode.invalidReviewAnswer]: '答案不能为空。',
  [ApiCode.reviewAnswerTooLarge]: '答案超出了长度上限（10000 字符）。',
  [ApiCode.reviewItemNotFound]: '这道复习题不存在，或不属于当前场次。',
  [ApiCode.reviewAnswerConflict]: '这道题已经提交过正式答案；请核对场次里的正式答案。',
  [ApiCode.reviewRunConflict]: '这个复习运行当前不能重试。',
  [ApiCode.sideReviewNotSettled]: '这道题的评价反馈还没有写回，暂时不能发起旁路追问。',
}

/**
 * 固定错误映射。已知 code 用本地文案；未知 code 回落一句不含服务端细节的通用提示。
 * 绝不把 error.message（可能来自网络中间层/HTML）直接渲染给用户。
 */
export function messageForApiError(error: unknown): string {
  if (!(error instanceof ApiError)) {
    return '出现未知问题，请稍后重试。'
  }
  const fixed = FIXED_MESSAGES[error.code]
  if (fixed !== undefined) {
    if (error.code === ApiCode.rateLimited && error.retryAfterSeconds !== null) {
      return `${fixed}（约 ${error.retryAfterSeconds} 秒后可再试）`
    }
    return fixed
  }
  return '服务暂时不可用，请稍后重试。'
}
