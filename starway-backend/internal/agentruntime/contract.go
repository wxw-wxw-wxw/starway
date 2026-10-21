// Package agentruntime 定义 Go 后端与 Python Runtime（运行时）的内部协议。
package agentruntime

import (
	"bytes"         // 为严格 JSON 解码器提供内存输入。
	"encoding/hex"  // 校验协议中的 UUID 字符串。
	"encoding/json" // 编解码 Go 与 Python 之间的 JSON 消息。
	"fmt"           // 构造不包含敏感值的校验错误。
	"io"            // 判断严格解码后是否还有额外 JSON。
	"math"          // 拒绝非有限的置信度与区域坐标。
	"net/url"       // 严格解析内部图片读取地址。
	"strings"       // 检查请求编号、文本和错误字段的空白。
	"time"          // 表示 Runtime 请求的绝对截止时间。
	"unicode"       // 按 Unicode 空白规则检查内部读取地址。
	"unicode/utf8"  // 按字符数和 UTF-8 有效性校验文本。
)

const (
	// ContractVersion 是双方必须同时支持的唯一内部协议版本；
	// 版本不一致由健康检查判为不可用，不做静默兼容。
	//
	// 1.3 在 1.2 之上增加视觉来源事实（model_name / prompt_version /
	// persistence_schema_version / repaired）与复用候选字段。
	//
	// 1.4 在 1.3 之上增加澄清继续主线的 clarification_context：把原问题、
	// 原结构化分析与澄清问答一次带回 Python。版本仍然严格匹配：升级是原子的，
	// 1.3 请求（含只有版本字面量不同的普通请求）一律被拒绝，半升级的 Runtime
	// 会在健康检查与请求边界立刻暴露，不靠缺省值兼容。
	//
	// 1.5 在 1.4 之上增加双路径主线的三个维度与结果事实：启动时的显式新旧选择
	// execution_selection、回答表达偏好 answer_mode、通用继续上下文
	// continuation_context，以及 step 轻量步骤事件与主结果载荷 main_result。
	// 选择字段缺省即旧语义（legacy），不得凭 answer_mode 或 deep 暗中启用新引擎；
	// 一次请求的选择不在中途切换，新分支失败不回落旧自由文本。
	ContractVersion = "1.5"

	MaxAgentRequestIDLength = 100

	MaxMainQuestionLength = 20_000

	MaxSideQuestionLength = 5_000

	MaxDeltaBytes = 8 * 1024

	MaxMainAnswerLength = 100_000

	MaxSideAnswerLength = 20_000

	MaxSafeErrorMessageLength = 2_000

	// 复习模式结构化输出的大小上限，与 model 层复习题目、参考答案、
	// 公开反馈和内部理由的上限逐项一致：协议在入口先拦，仓储再兜底校验。
	MaxReviewOutputQuestionLength = 5_000

	MaxReviewOutputStandardAnswerLength = 10_000

	MaxReviewOutputFeedbackLength = 10_000

	MaxReviewOutputReasonLength = 2_000

	// 图片描述符与结构化视觉分析的冻结边界，数值与 Python 端逐项一致；
	// 两端任一处漂移都会被跨语言黄金夹具和边界测试直接顶出来。
	MaxRuntimeImages = 3

	MaxRuntimeImageSizeBytes = 10 * 1024 * 1024

	MaxRuntimeImagesTotalSizeBytes = 20 * 1024 * 1024

	MaxRuntimeImageDimension = 4096

	MaxRuntimeImagePixels = 16_000_000

	MaxRuntimeImageFetchURLLength = 4096

	MaxVisionAnalysisBytes = 64 * 1024

	MaxVisionCombinedProblemTextLength = 20_000

	MaxVisionTranscribedTextLength = 20_000

	MaxVisionObservationsPerImage = 64

	MaxVisionQualityIssuesPerImage = 16

	MaxVisionCrossImageNotes = 32

	MaxVisionUncertainties = 32

	MaxVisionItemTextLength = 2_000

	MaxVisionClarificationQuestionLength = 1_000

	MaxVisionReuploadReasonLength = 1_000

	// MaxClarificationAnswerLength 是澄清回答的字符上限。
	//
	// 与数据库 answer_content 列和业务层口径逐项一致：回答既出现在请求的
	// clarification_context.answer_content 里，也出现在同一条请求的
	// message.content 里，两处共用这一个上限。
	MaxClarificationAnswerLength = 2_000

	// MaxVisionSourceVersionLength 是视觉来源三个版本字段的最大字符数。
	// 它们是部署事实（模型名、提示词版本、持久化结构版本），
	// 按 Unicode 字符数计，与 Python 端同名常量逐项一致。
	MaxVisionSourceVersionLength = 100

	// MaxMainClarificationQuestionLength 是**通用补问**（非图片专用澄清）问题
	// 的字符上限；与 Python 端 agent/dual_path/types.py 的
	// MAX_CLARIFICATION_QUESTION_LENGTH 逐项一致。
	MaxMainClarificationQuestionLength = 2_000

	// MaxMainClarificationMissingItems 是通用补问缺项的数量上限。
	MaxMainClarificationMissingItems = 8

	// MaxMainClarificationMissingItemLength 是通用补问单项缺项的字符上限。
	MaxMainClarificationMissingItemLength = 1_000

	// MaxRunStepEvidenceRefs / MaxRunStepEvidenceRefLength 是轻量步骤证据引用的
	// 数量与单项长度上限；与 Python 端 MAX_EVIDENCE_IDS / MAX_EVIDENCE_ID_LENGTH
	// 逐项一致。
	MaxRunStepEvidenceRefs = 32

	MaxRunStepEvidenceRefLength = 64

	// MaxContinuationRequiredMessageIDs 是通用继续上下文里必要消息编号的
	// 数量上限。
	MaxContinuationRequiredMessageIDs = 32

	// maxVisionAnalysisEnvelopeBytes 是解码 analysis 前对原始载荷的粗筛上限。
	// 合法分析的紧凑 JSON 不超过 MaxVisionAnalysisBytes，这里留一倍余量，
	// 只拦明显超限的载荷，精确边界仍由解码后的紧凑 JSON 复核。
	maxVisionAnalysisEnvelopeBytes = 2 * MaxVisionAnalysisBytes
)

// AgentRunMode 表示一次内部运行的业务模式。
type AgentRunMode string

const (
	AgentRunModeMain AgentRunMode = "main"

	AgentRunModeSide AgentRunMode = "side"

	AgentRunModeReviewGenerate AgentRunMode = "review_generate"

	AgentRunModeReviewEvaluate AgentRunMode = "review_evaluate"
)

// AgentRuntimeReviewDifficulty 表示复习题目的难度。
//
// 难度由 Go 在出题前决定，Python 只能回显同一取值。
type AgentRuntimeReviewDifficulty string

const (
	AgentRuntimeReviewDifficultyBasic AgentRuntimeReviewDifficulty = "basic"

	AgentRuntimeReviewDifficultyMedium AgentRuntimeReviewDifficulty = "medium"

	AgentRuntimeReviewDifficultyAdvanced AgentRuntimeReviewDifficulty = "advanced"
)

// AgentRuntimeReviewResult 表示一道复习题的模型结论。
type AgentRuntimeReviewResult string

const (
	AgentRuntimeReviewResultPassed AgentRuntimeReviewResult = "passed"

	AgentRuntimeReviewResultPartial AgentRuntimeReviewResult = "partial"

	AgentRuntimeReviewResultFailed AgentRuntimeReviewResult = "failed"
)

// AgentMemorySearchMode 表示本次运行使用的记忆检索策略。
type AgentMemorySearchMode string

const (
	AgentMemorySearchModeOff   AgentMemorySearchMode = "off"
	AgentMemorySearchModeAuto  AgentMemorySearchMode = "auto"
	AgentMemorySearchModeForce AgentMemorySearchMode = "force"
)

// AgentUserRole 表示允许使用 Runtime 的用户角色。
type AgentUserRole string

const (
	AgentUserRoleStudent AgentUserRole = "student"

	AgentUserRoleTeacher AgentUserRole = "teacher"
)

// AgentSubject 表示当前支持的学科。
type AgentSubject string

const (
	AgentSubjectMath    AgentSubject = "math"
	AgentSubjectPhysics AgentSubject = "physics"
)

// AgentEducationStage 表示当前支持的学习阶段。
type AgentEducationStage string

const (
	AgentEducationStagePrimary AgentEducationStage = "primary"

	AgentEducationStageMiddle AgentEducationStage = "middle"

	AgentEducationStageHigh AgentEducationStage = "high"
)

// AgentLocale 表示 Runtime 的输出语言区域。
type AgentLocale string

const AgentLocaleChinese AgentLocale = "zh-CN"

// AgentProgressStage 表示可以安全暴露给客户端的高层阶段。
type AgentProgressStage string

const (
	AgentProgressStageLoadingContext      AgentProgressStage = "loading_context"
	AgentProgressStagePlanning            AgentProgressStage = "planning"
	AgentProgressStageRetrievingKnowledge AgentProgressStage = "retrieving_knowledge"
	AgentProgressStageModelingProblem     AgentProgressStage = "modeling_problem"
	AgentProgressStageCalculating         AgentProgressStage = "calculating"
	AgentProgressStageGeneratingAnswer    AgentProgressStage = "generating_answer"
	AgentProgressStageVerifyingAnswer     AgentProgressStage = "verifying_answer"
	AgentProgressStageRevisingAnswer      AgentProgressStage = "revising_answer"
	AgentProgressStageRenderingAnswer     AgentProgressStage = "rendering_answer"
	AgentProgressStageAnalyzingImages     AgentProgressStage = "analyzing_images"
)

// AgentVisionStatus 表示初次读图的业务结论。
type AgentVisionStatus string

const (
	AgentVisionStatusSufficient AgentVisionStatus = "sufficient"

	AgentVisionStatusNeedsClarification AgentVisionStatus = "needs_clarification"

	AgentVisionStatusNeedsReupload AgentVisionStatus = "needs_reupload"
)

// AgentVisionEvidenceSource 表示一条观察的证据来源。
//
// visual_layout 只代表外观线索，不能被后续节点当成确定已知条件，
// 因此协议必须原样保留来源，不能压成无来源的字符串。
type AgentVisionEvidenceSource string

const (
	AgentVisionEvidenceSourceExplicitText AgentVisionEvidenceSource = "explicit_text"

	AgentVisionEvidenceSourceExplicitMarker AgentVisionEvidenceSource = "explicit_marker"

	AgentVisionEvidenceSourceVisualLayout AgentVisionEvidenceSource = "visual_layout"
)

// AgentVisionQualityIssue 表示图片质量问题代码。
type AgentVisionQualityIssue string

const (
	AgentVisionQualityIssueBlur AgentVisionQualityIssue = "blur"

	AgentVisionQualityIssueCropped AgentVisionQualityIssue = "cropped"

	AgentVisionQualityIssueOccluded AgentVisionQualityIssue = "occluded"

	AgentVisionQualityIssueGlare AgentVisionQualityIssue = "glare"

	AgentVisionQualityIssueRotated AgentVisionQualityIssue = "rotated"

	AgentVisionQualityIssueLowContrast AgentVisionQualityIssue = "low_contrast"

	AgentVisionQualityIssueIncompletePage AgentVisionQualityIssue = "incomplete_page"

	AgentVisionQualityIssueOther AgentVisionQualityIssue = "other"
)

// AgentRuntimeImageMimeType 表示允许的图片媒体类型。
type AgentRuntimeImageMimeType string

const (
	AgentRuntimeImageMimeTypeJPEG AgentRuntimeImageMimeType = "image/jpeg"

	AgentRuntimeImageMimeTypePNG AgentRuntimeImageMimeType = "image/png"

	AgentRuntimeImageMimeTypeWebP AgentRuntimeImageMimeType = "image/webp"
)

// AgentRuntimeEventType 表示 Python 返回的一条内部事件类型。
type AgentRuntimeEventType string

const (
	AgentRuntimeEventProgress  AgentRuntimeEventType = "progress"
	AgentRuntimeEventDelta     AgentRuntimeEventType = "delta"
	AgentRuntimeEventNotice    AgentRuntimeEventType = "notice"
	AgentRuntimeEventCompleted AgentRuntimeEventType = "completed"
	AgentRuntimeEventError     AgentRuntimeEventType = "error"
	AgentRuntimeEventHeartbeat AgentRuntimeEventType = "heartbeat"

	AgentRuntimeEventVisionAnalysis AgentRuntimeEventType = "vision_analysis"

	// AgentRuntimeEventStep 是双路径主线的轻量步骤事件：只承载受控角色/阶段/
	// 动作/状态、耗时、固定 code 与证据引用，不携带任何探索正文。
	AgentRuntimeEventStep AgentRuntimeEventType = "step"
)

// AgentExecutionSelection 是启动时固定的新旧执行选择。
//
// 它是封闭标记且**缺省即 legacy**：缺失或被置空只能按冻结兼容规则走旧执行器，
// 不得凭 answer_mode 或 deep 暗中启用新引擎。一次请求的选择不在中途切换。
type AgentExecutionSelection string

const (
	AgentExecutionSelectionLegacy AgentExecutionSelection = "legacy"

	AgentExecutionSelectionDualPath AgentExecutionSelection = "dual_path"
)

// AgentAnswerMode 表示本次主线的回答表达偏好。
//
// 它与业务 mode（main/side/review_*）和预算的 main/side 是三个互不顶替的
// 维度：表达偏好只影响篇幅与展开程度，不改变执行路径。
type AgentAnswerMode string

const (
	AgentAnswerModeAuto AgentAnswerMode = "auto"

	AgentAnswerModeConcise AgentAnswerMode = "concise"

	AgentAnswerModeDeep AgentAnswerMode = "deep"
)

// ExecutionPathSimpleWorkflow / ExecutionPathAgent 是本次运行**实际**走过的
// 执行路径字面量；由真实分类/执行结果产生，请求不得强行宣称。
const (
	ExecutionPathSimpleWorkflow = "simple_workflow"

	ExecutionPathAgent = "agent"
)

// AgentRunResultKind 表示新主线一次运行真实发布的结果类别。
type AgentRunResultKind string

const (
	AgentRunResultKindAnswer AgentRunResultKind = "answer"

	AgentRunResultKindClarification AgentRunResultKind = "clarification"
)

// AgentCheckStrength 表示正式答案的核查强度。
type AgentCheckStrength string

const (
	AgentCheckStrengthStructure AgentCheckStrength = "structure"

	AgentCheckStrengthDeterministic AgentCheckStrength = "deterministic"

	AgentCheckStrengthSemantic AgentCheckStrength = "semantic"
)

// AgentTerminationReason 表示一次运行的固定终止原因。
type AgentTerminationReason string

const (
	AgentTerminationReasonAnswerReleased AgentTerminationReason = "answer_released"

	AgentTerminationReasonClarificationReleased AgentTerminationReason = "clarification_released"

	AgentTerminationReasonBudgetExhausted AgentTerminationReason = "budget_exhausted"

	AgentTerminationReasonDeadlineReached AgentTerminationReason = "deadline_reached"

	AgentTerminationReasonUpstreamFailure AgentTerminationReason = "upstream_failure"

	AgentTerminationReasonCancelled AgentTerminationReason = "cancelled"

	AgentTerminationReasonRunClosed AgentTerminationReason = "run_closed"
)

// AgentRunStepRole / Stage / Action / Status 与 model.AgentRunStep* 及 Python
// agent/dual_path/types.py 的 ProgressRole / ProgressStage 与行动判别联合
// 一字不差：这是"报告事实、不暴露探索"的受控面。
type AgentRunStepRole string

const (
	AgentRunStepRoleClassifier AgentRunStepRole = "classifier"

	AgentRunStepRoleSimpleGenerator AgentRunStepRole = "simple_generator"

	AgentRunStepRoleSolver AgentRunStepRole = "solver"

	AgentRunStepRoleChecker AgentRunStepRole = "checker"

	AgentRunStepRoleSystem AgentRunStepRole = "system"
)

type AgentRunStepStage string

const (
	AgentRunStepStageClassifying AgentRunStepStage = "classifying"

	AgentRunStepStageRetrieving AgentRunStepStage = "retrieving"

	AgentRunStepStageObservingImage AgentRunStepStage = "observing_image"

	AgentRunStepStageCalculating AgentRunStepStage = "calculating"

	AgentRunStepStageGeneratingCandidate AgentRunStepStage = "generating_candidate"

	AgentRunStepStageChecking AgentRunStepStage = "checking"

	AgentRunStepStageRevising AgentRunStepStage = "revising"
)

type AgentRunStepAction string

const (
	AgentRunStepActionCallTool AgentRunStepAction = "call_tool"

	AgentRunStepActionUpdateState AgentRunStepAction = "update_state"

	AgentRunStepActionSubmitCandidate AgentRunStepAction = "submit_candidate"

	AgentRunStepActionRequestClarification AgentRunStepAction = "request_clarification"

	AgentRunStepActionSubmitVerification AgentRunStepAction = "submit_verification"
)

type AgentRunStepStatus string

const (
	AgentRunStepStatusStarted AgentRunStepStatus = "started"

	AgentRunStepStatusSucceeded AgentRunStepStatus = "succeeded"

	AgentRunStepStatusFailed AgentRunStepStatus = "failed"

	AgentRunStepStatusSkipped AgentRunStepStatus = "skipped"
)

// AgentRuntimeUser 表示发起本次运行的最小用户信息。
type AgentRuntimeUser struct {
	ID   string        `json:"id"`
	Role AgentUserRole `json:"role"`
}

// AgentRuntimeConversation 表示本次运行所属会话的学科上下文。
type AgentRuntimeConversation struct {
	ID             string              `json:"id"`
	Subject        AgentSubject        `json:"subject"`
	EducationStage AgentEducationStage `json:"education_stage"`
}

// AgentRuntimeMessage 表示触发本次运行的用户消息或旁路问题。
type AgentRuntimeMessage struct {
	ID             string `json:"id"`
	SequenceNumber int64  `json:"sequence_number"`
	Content        string `json:"content"`
}

// AgentRuntimeContextPolicy 表示 Python 读取上下文时必须遵守的边界。
type AgentRuntimeContextPolicy struct {
	BeforeSequence   int64 `json:"before_sequence"`
	HistoryTurnLimit int   `json:"history_turn_limit"`
	MemoryEnabled    bool  `json:"memory_enabled"`
}

// AgentRuntimeImage 是主线请求携带的一张图片的内部描述符。
//
// 描述符只描述 Go 已经落库的图片：Python 不下载、不跟随 fetch_url，也不做
// 任何对象存储访问，地址与摘要都只作为协议字段被校验和比较。错误文本里
// 不得出现地址与摘要的原始取值，它们都可以复用为访问凭据。
type AgentRuntimeImage struct {
	ID string `json:"id"`

	Ordinal int `json:"ordinal"`

	MimeType AgentRuntimeImageMimeType `json:"mime_type"`

	SizeBytes int64 `json:"size_bytes"`

	Width int `json:"width"`

	Height int `json:"height"`

	SHA256 string `json:"sha256"`

	FetchURL string `json:"fetch_url"`

	ExpiresAt time.Time `json:"expires_at"`
}

// Validate 校验图片描述符的编号、媒体类型、大小、摘要、地址与到期时间。
func (image AgentRuntimeImage) Validate() error {
	if !isCanonicalUUID(image.ID) {
		return fmt.Errorf("image.id must be a canonical lowercase UUID")
	}

	if image.Ordinal < 1 || image.Ordinal > MaxRuntimeImages {
		return fmt.Errorf("image.ordinal is invalid")
	}

	if !isRuntimeImageMimeType(image.MimeType) {
		return fmt.Errorf("image.mime_type is invalid")
	}

	if image.SizeBytes < 1 || image.SizeBytes > MaxRuntimeImageSizeBytes {
		return fmt.Errorf("image.size_bytes is invalid")
	}

	if image.Width < 1 || image.Width > MaxRuntimeImageDimension ||
		image.Height < 1 || image.Height > MaxRuntimeImageDimension {
		return fmt.Errorf("image.dimensions are invalid")
	}

	// 先除后乘：宽高各自可达 4096，直接相乘会在小字长平台上溢出，
	// 用整除比较可以把倍数关系变成不会溢出的单次除法。
	if image.Width > MaxRuntimeImagePixels/image.Height {
		return fmt.Errorf("image pixel count exceeds limit")
	}

	if !isLowerHexDigest(image.SHA256) {
		return fmt.Errorf("image.sha256 is invalid")
	}

	if !isValidInternalFetchURL(image.FetchURL) {
		return fmt.Errorf("image.fetch_url is invalid")
	}

	if image.ExpiresAt.IsZero() || image.ExpiresAt.Location() == nil {
		return fmt.Errorf("image.expires_at must be timezone-aware")
	}

	// 与 Python 同一口径：等于当前时刻也算过期。
	if !image.ExpiresAt.After(time.Now()) {
		return fmt.Errorf("image.expires_at must be in the future")
	}

	return nil
}

// AgentRuntimeRequest 是 Go 发给 Python Runtime 的完整请求。
//
// message 与 context_policy 用 omitzero：主线/旁路必须携带它们，复习模式则
// 一个字段都不允许出现，零值自然不进入 JSON。
type AgentRuntimeRequest struct {
	ContractVersion string `json:"contract_version"`

	RequestID string `json:"request_id"`

	RunID string `json:"run_id"`

	Mode AgentRunMode `json:"mode"`

	MemorySearchMode AgentMemorySearchMode `json:"memory_search_mode,omitempty"`

	User AgentRuntimeUser `json:"user"`

	Conversation AgentRuntimeConversation `json:"conversation"`

	Message AgentRuntimeMessage `json:"message,omitzero"`

	ContextPolicy AgentRuntimeContextPolicy `json:"context_policy,omitzero"`

	SideThreadID *string `json:"side_thread_id"`

	AnchorMessageID *string `json:"anchor_message_id"`

	// ReviewSessionID 与 ReviewItemID 只在复习模式出现：Python 拿这两个编号
	// 去只读数据库加载权威的题目快照和隐藏评分规则，请求本身不携带题目正文。
	ReviewSessionID *string `json:"review_session_id,omitempty"`

	ReviewItemID *string `json:"review_item_id,omitempty"`

	Locale AgentLocale `json:"locale"`

	DeadlineAt time.Time `json:"deadline_at"`

	// Images 只允许出现在主线请求里：旁路与复习模式携带图片描述符一律被拒。
	// 没有图片时字段完全不出现，纯文字请求的黄金字节保持不变。
	Images []AgentRuntimeImage `json:"images,omitempty"`

	// ReusableVisionAnalysis 是带图主线重试时的可选复用候选，指向上一次
	// 同源分析的持久化结果。没有候选时字段完全不出现：纯文字请求的字节
	// 与 1.2 时期逐字节一致，也不会出现 null 让读者误判。
	ReusableVisionAnalysis *AgentRuntimeReusableVisionAnalysis `json:"reusable_vision_analysis,omitempty"`

	// ClarificationContext 只在澄清继续主线上出现，把原问题、原结构化分析
	// 与澄清问答一次带全。没有澄清上下文时字段完全不出现，不写 null：
	// 普通请求的黄金字节除版本字面量外与 1.3 时期逐字节一致。
	ClarificationContext *AgentRuntimeClarificationContext `json:"clarification_context,omitempty"`

	// ExecutionSelection 是启动时固定的新旧执行选择；缺省即 legacy，字段
	// 完全不出现，旧主线/旁路/复习请求的黄金字节只随版本字面量变化。
	ExecutionSelection AgentExecutionSelection `json:"execution_selection,omitempty"`

	// AnswerMode 是主线的回答表达偏好；缺省即 auto，字段完全不出现。
	AnswerMode AgentAnswerMode `json:"answer_mode,omitempty"`

	// ContinuationContext 只在通用补问继续主线上出现，与图片专用的
	// ClarificationContext 分开命名与校验。两者不得同时出现。
	ContinuationContext *AgentRuntimeContinuationContext `json:"continuation_context,omitempty"`
}

// selectionOrDefault 返回规范化的新旧选择：缺省按 legacy。
func (r AgentRuntimeRequest) selectionOrDefault() AgentExecutionSelection {
	if r.ExecutionSelection == "" {
		return AgentExecutionSelectionLegacy
	}

	return r.ExecutionSelection
}

// answerModeOrDefault 返回规范化的回答模式：缺省按 auto。
func (r AgentRuntimeRequest) answerModeOrDefault() AgentAnswerMode {
	if r.AnswerMode == "" {
		return AgentAnswerModeAuto
	}

	return r.AnswerMode
}

// isDualPath 判断本次请求是否明确选择了双路径新主线。
func (r AgentRuntimeRequest) isDualPath() bool {
	return r.ExecutionSelection == AgentExecutionSelectionDualPath
}

// AgentRuntimeContinuationContext 是通用补问继续主线的隐藏上下文。
//
// 它与图片专用的 clarification_context 是两件事：这里描述的是通用补问
// 继续这次新运行所需的来源关系镜像（来源运行、原题、上一次补问、学生这次
// 的回答与必要消息身份）。业务权威来自 Go 已验收仓储，这里只做保留与校验，
// 请求内容与来源镜像不得矛盾。
type AgentRuntimeContinuationContext struct {
	SourceRunID string

	SourceMessageID string

	SourceQuestionContent string

	ClarificationQuestion string

	AnswerContent string

	RequiredMessageIDs []string
}

// Validate 校验通用继续上下文自身的编号、文本与必要引用。
func (context AgentRuntimeContinuationContext) Validate() error {
	for name, value := range map[string]string{
		"source_run_id":     context.SourceRunID,
		"source_message_id": context.SourceMessageID,
	} {
		if !isUUID(value) {
			return fmt.Errorf("continuation_context.%s must be a UUID", name)
		}
	}

	if !isValidVisionText(
		context.SourceQuestionContent,
		MaxMainQuestionLength,
	) {
		return fmt.Errorf(
			"continuation_context.source_question_content is invalid",
		)
	}

	if !isValidVisionText(
		context.ClarificationQuestion,
		MaxMainClarificationQuestionLength,
	) {
		return fmt.Errorf(
			"continuation_context.clarification_question is invalid",
		)
	}

	if !isValidVisionText(
		context.AnswerContent,
		MaxClarificationAnswerLength,
	) {
		return fmt.Errorf("continuation_context.answer_content is invalid")
	}

	if len(context.RequiredMessageIDs) > MaxContinuationRequiredMessageIDs {
		return fmt.Errorf(
			"continuation_context.required_message_ids exceed limit",
		)
	}

	for position, messageID := range context.RequiredMessageIDs {
		if !isUUID(messageID) {
			return fmt.Errorf(
				"continuation_context.required_message_ids must be UUIDs",
			)
		}

		for _, earlier := range context.RequiredMessageIDs[:position] {
			if earlier == messageID {
				return fmt.Errorf(
					"continuation_context.required_message_ids cannot repeat",
				)
			}
		}
	}

	return nil
}

// continuationContextWire 是通用继续上下文的线上形状，字段顺序与 Python
// 端逐项一致。
type continuationContextWire struct {
	SourceRunID string `json:"source_run_id"`

	SourceMessageID string `json:"source_message_id"`

	SourceQuestionContent string `json:"source_question_content"`

	ClarificationQuestion string `json:"clarification_question"`

	AnswerContent string `json:"answer_content"`

	RequiredMessageIDs []string `json:"required_message_ids"`
}

// MarshalJSON 校验后按线上形状编码。
func (context AgentRuntimeContinuationContext) MarshalJSON() ([]byte, error) {
	if err := context.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(continuationContextWire{
		SourceRunID:           context.SourceRunID,
		SourceMessageID:       context.SourceMessageID,
		SourceQuestionContent: context.SourceQuestionContent,
		ClarificationQuestion: context.ClarificationQuestion,
		AnswerContent:         context.AnswerContent,
		RequiredMessageIDs:    nonNilSlice(context.RequiredMessageIDs),
	})
}

// UnmarshalJSON 严格解码通用继续上下文。
func (context *AgentRuntimeContinuationContext) UnmarshalJSON(
	data []byte,
) error {
	var payload continuationContextWire

	if err := decodeStrictJSON(data, &payload); err != nil {
		return err
	}

	decoded := AgentRuntimeContinuationContext{
		SourceRunID:           payload.SourceRunID,
		SourceMessageID:       payload.SourceMessageID,
		SourceQuestionContent: payload.SourceQuestionContent,
		ClarificationQuestion: payload.ClarificationQuestion,
		AnswerContent:         payload.AnswerContent,
		RequiredMessageIDs:    payload.RequiredMessageIDs,
	}

	if err := decoded.Validate(); err != nil {
		return err
	}

	*context = decoded

	return nil
}

// AgentRuntimeClarificationContext 是澄清继续主线的隐藏上下文。
//
// 它是协议里唯一同时携带原问题、原分析与用户回答的结构，因此三者的关系在
// 两端都要逐项校验：回答必须就是这条请求的用户消息正文，来源分析必须仍在
// 等这条澄清，且分析的图片编号、ordinal 与顺序必须与当前图片描述符一致。
//
// 对象键、SHA-256、Base64 与任何长期密钥都不在这里；原分析的完整 JSON 只
// 存在于这条内部请求与 Python 的 AgentState 里，不写数据库消息正文，
// 也不进 SSE。
type AgentRuntimeClarificationContext struct {
	// ID 是澄清行编号。
	ID string

	// SourceMessageID 是提出原问题的用户消息。
	SourceMessageID string

	// SourceRunID 是产生这条澄清的运行。
	SourceRunID string

	// SourceQuestionContent 是原用户问题正文。
	SourceQuestionContent string

	// ClarificationQuestion 是系统上一次问出去的澄清问题。
	ClarificationQuestion string

	// AnswerContent 是学生这次的回答，必须等于请求的消息正文。
	AnswerContent string

	// SourceVisionAnalysis 是原运行里已经落库的完整视觉分析及其来源事实。
	SourceVisionAnalysis AgentRuntimeReusableVisionAnalysis
}

// Validate 校验澄清上下文的编号、文本与来源分析。
//
// 这里只管"这一块自己是否自洽"：与请求的模式、图片、消息正文之间的交叉关系
// 由 AgentRuntimeRequest.validateClarificationContext 统一判定。
func (
	context AgentRuntimeClarificationContext,
) Validate() error {
	for name, value := range map[string]string{
		"id":                context.ID,
		"source_message_id": context.SourceMessageID,
		"source_run_id":     context.SourceRunID,
	} {
		if !isUUID(value) {
			return fmt.Errorf("clarification_context.%s must be a UUID", name)
		}
	}

	if !isValidVisionText(
		context.SourceQuestionContent,
		MaxMainQuestionLength,
	) {
		return fmt.Errorf(
			"clarification_context.source_question_content is invalid",
		)
	}

	if !isValidVisionText(
		context.ClarificationQuestion,
		MaxVisionClarificationQuestionLength,
	) {
		return fmt.Errorf(
			"clarification_context.clarification_question is invalid",
		)
	}

	if !isValidVisionText(
		context.AnswerContent,
		MaxClarificationAnswerLength,
	) {
		return fmt.Errorf(
			"clarification_context.answer_content is invalid",
		)
	}

	source := context.SourceVisionAnalysis
	if err := source.Validate(); err != nil {
		return err
	}

	if source.Analysis.Status != AgentVisionStatusNeedsClarification {
		return fmt.Errorf(
			"clarification_context source analysis must be needs_clarification",
		)
	}

	if source.Analysis.ClarificationQuestion == nil ||
		*source.Analysis.ClarificationQuestion !=
			context.ClarificationQuestion {
		return fmt.Errorf(
			"clarification_context must repeat the source clarification question",
		)
	}

	return nil
}

// clarificationContextWire 是澄清上下文的线上形状。
//
// 字段顺序与 Python 端逐项一致：编号三段、文本三段、来源分析在末尾。
type clarificationContextWire struct {
	ID string `json:"id"`

	SourceMessageID string `json:"source_message_id"`

	SourceRunID string `json:"source_run_id"`

	SourceQuestionContent string `json:"source_question_content"`

	ClarificationQuestion string `json:"clarification_question"`

	AnswerContent string `json:"answer_content"`

	SourceVisionAnalysis AgentRuntimeReusableVisionAnalysis `json:"source_vision_analysis"`
}

// MarshalJSON 校验后按线上形状编码。
func (context AgentRuntimeClarificationContext) MarshalJSON() ([]byte, error) {
	if err := context.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(clarificationContextWire{
		ID:                    context.ID,
		SourceMessageID:       context.SourceMessageID,
		SourceRunID:           context.SourceRunID,
		SourceQuestionContent: context.SourceQuestionContent,
		ClarificationQuestion: context.ClarificationQuestion,
		AnswerContent:         context.AnswerContent,
		SourceVisionAnalysis:  context.SourceVisionAnalysis,
	})
}

// UnmarshalJSON 严格解码澄清上下文。
//
// 未知字段、缺失字段、类型不匹配一律拒绝：这是一个"要么完整、要么不存在"
// 的区块，任何缺省都会被下游当成已知事实使用。
func (context *AgentRuntimeClarificationContext) UnmarshalJSON(
	data []byte,
) error {
	var payload struct {
		ID string `json:"id"`

		SourceMessageID string `json:"source_message_id"`

		SourceRunID string `json:"source_run_id"`

		SourceQuestionContent string `json:"source_question_content"`

		ClarificationQuestion string `json:"clarification_question"`

		AnswerContent string `json:"answer_content"`

		SourceVisionAnalysis json.RawMessage `json:"source_vision_analysis"`
	}

	if err := decodeStrictJSON(data, &payload); err != nil {
		return err
	}

	if len(bytes.TrimSpace(payload.SourceVisionAnalysis)) == 0 {
		return fmt.Errorf(
			"clarification_context requires source_vision_analysis",
		)
	}

	var source AgentRuntimeReusableVisionAnalysis
	if err := source.UnmarshalJSON(payload.SourceVisionAnalysis); err != nil {
		return err
	}

	decoded := AgentRuntimeClarificationContext{
		ID:                    payload.ID,
		SourceMessageID:       payload.SourceMessageID,
		SourceRunID:           payload.SourceRunID,
		SourceQuestionContent: payload.SourceQuestionContent,
		ClarificationQuestion: payload.ClarificationQuestion,
		AnswerContent:         payload.AnswerContent,
		SourceVisionAnalysis:  source,
	}

	if err := decoded.Validate(); err != nil {
		return err
	}

	*context = decoded

	return nil
}

// Validate 校验请求字段、模式交叉关系和大小边界。
func (r AgentRuntimeRequest) Validate() error {
	if r.ContractVersion != ContractVersion {
		return fmt.Errorf("unsupported contract_version")
	}

	if err := validateRequestID(r.RequestID); err != nil {
		return err
	}

	for name, value := range map[string]string{
		"run_id":          r.RunID,
		"user.id":         r.User.ID,
		"conversation.id": r.Conversation.ID,
	} {
		if !isUUID(value) {
			return fmt.Errorf("%s must be a UUID", name)
		}
	}

	if !isAgentRunMode(r.Mode) {
		return fmt.Errorf("mode is invalid")
	}

	if r.MemorySearchMode != "" &&
		r.MemorySearchMode != AgentMemorySearchModeOff &&
		r.MemorySearchMode != AgentMemorySearchModeAuto &&
		r.MemorySearchMode != AgentMemorySearchModeForce {
		return fmt.Errorf("memory_search_mode is invalid")
	}

	if r.User.Role != AgentUserRoleStudent &&
		r.User.Role != AgentUserRoleTeacher {
		return fmt.Errorf("user.role is invalid")
	}

	if r.Conversation.Subject != AgentSubjectMath &&
		r.Conversation.Subject != AgentSubjectPhysics {
		return fmt.Errorf("conversation.subject is invalid")
	}

	if r.Conversation.EducationStage != AgentEducationStagePrimary &&
		r.Conversation.EducationStage != AgentEducationStageMiddle &&
		r.Conversation.EducationStage != AgentEducationStageHigh {
		return fmt.Errorf("conversation.education_stage is invalid")
	}

	if r.Locale != AgentLocaleChinese {
		return fmt.Errorf("locale is invalid")
	}

	if r.DeadlineAt.IsZero() ||
		r.DeadlineAt.Location() == nil {
		return fmt.Errorf("deadline_at must be timezone-aware")
	}

	// 澄清上下文先于图片列表校验：它首先是模式级事实，"哪些模式允许携带
	// 它"必须比"图片列表本身是否合法"先判，否则旁路与复习模式会拿到一条
	// 与被拒原因无关的图片错误。
	if err := r.validateClarificationContext(); err != nil {
		return err
	}

	if err := r.validateImages(); err != nil {
		return err
	}

	if err := r.validateReusableVisionAnalysis(); err != nil {
		return err
	}

	if err := r.validateSelection(); err != nil {
		return err
	}

	if isReviewMode(r.Mode) {
		return r.validateReviewMode()
	}

	return r.validateConversationMode()
}

// validateSelection 校验新旧选择、回答模式与通用继续的三维交叉关系。
//
// 三个维度互不顶替：业务模式（main/side/review_*）、回答模式（auto/concise/
// deep）、启动新旧选择（legacy/dual_path）。只有主线使用后两者；旁路与复习
// 一律 legacy + auto，显式新选择或非默认回答模式一律拒绝。
func (r AgentRuntimeRequest) validateSelection() error {
	selection := r.selectionOrDefault()
	if selection != AgentExecutionSelectionLegacy &&
		selection != AgentExecutionSelectionDualPath {
		return fmt.Errorf("execution_selection is invalid")
	}

	if r.AnswerMode != "" && !isAgentAnswerMode(r.AnswerMode) {
		return fmt.Errorf("answer_mode is invalid")
	}

	if r.Mode != AgentRunModeMain {
		if r.ExecutionSelection == AgentExecutionSelectionDualPath {
			return fmt.Errorf("only main mode may select dual_path")
		}

		if r.AnswerMode != "" && r.AnswerMode != AgentAnswerModeAuto {
			return fmt.Errorf("only main mode may set answer_mode")
		}
	}

	context := r.ContinuationContext
	if context == nil {
		return nil
	}

	// 通用继续只属于明确选择双路径的主线运行。
	if r.Mode != AgentRunModeMain || !r.isDualPath() {
		return fmt.Errorf(
			"continuation_context requires dual_path main mode",
		)
	}

	// 与图片专用的澄清继续、复用候选互斥：都能带原题，同时出现会让
	// "这次运行的来源"含糊，必须拒绝而不是静默任选其一。
	if r.ClarificationContext != nil {
		return fmt.Errorf(
			"continuation_context cannot coexist with clarification_context",
		)
	}

	if r.ReusableVisionAnalysis != nil {
		return fmt.Errorf(
			"continuation_context cannot coexist with reusable_vision_analysis",
		)
	}

	if err := context.Validate(); err != nil {
		return err
	}

	// 请求正文与来源镜像不得矛盾：学生这次的回答就是这条请求的消息正文。
	if strings.TrimSpace(r.Message.Content) != "" &&
		r.Message.Content != context.AnswerContent {
		return fmt.Errorf(
			"continuation_context.answer_content must equal message.content",
		)
	}

	return nil
}

// isAgentAnswerMode 判断回答表达偏好是否在协议白名单内。
func isAgentAnswerMode(mode AgentAnswerMode) bool {
	switch mode {
	case AgentAnswerModeAuto,
		AgentAnswerModeConcise,
		AgentAnswerModeDeep:
		return true
	default:
		return false
	}
}

// isAgentExecutionSelection 判断新旧选择字面量是否受控。
func isAgentExecutionSelection(selection AgentExecutionSelection) bool {
	return selection == AgentExecutionSelectionLegacy ||
		selection == AgentExecutionSelectionDualPath
}

// isAgentRunResultKind / isAgentCheckStrength / isAgentTerminationReason 判断
// 主结果载荷的受控字面量。
func isAgentRunResultKind(kind AgentRunResultKind) bool {
	return kind == AgentRunResultKindAnswer ||
		kind == AgentRunResultKindClarification
}

func isAgentCheckStrength(strength AgentCheckStrength) bool {
	switch strength {
	case AgentCheckStrengthStructure,
		AgentCheckStrengthDeterministic,
		AgentCheckStrengthSemantic:
		return true
	default:
		return false
	}
}

func isAgentTerminationReason(reason AgentTerminationReason) bool {
	switch reason {
	case AgentTerminationReasonAnswerReleased,
		AgentTerminationReasonClarificationReleased,
		AgentTerminationReasonBudgetExhausted,
		AgentTerminationReasonDeadlineReached,
		AgentTerminationReasonUpstreamFailure,
		AgentTerminationReasonCancelled,
		AgentTerminationReasonRunClosed:
		return true
	default:
		return false
	}
}

func isAgentRunStepRole(role AgentRunStepRole) bool {
	switch role {
	case AgentRunStepRoleClassifier,
		AgentRunStepRoleSimpleGenerator,
		AgentRunStepRoleSolver,
		AgentRunStepRoleChecker,
		AgentRunStepRoleSystem:
		return true
	default:
		return false
	}
}

func isAgentRunStepStage(stage AgentRunStepStage) bool {
	switch stage {
	case AgentRunStepStageClassifying,
		AgentRunStepStageRetrieving,
		AgentRunStepStageObservingImage,
		AgentRunStepStageCalculating,
		AgentRunStepStageGeneratingCandidate,
		AgentRunStepStageChecking,
		AgentRunStepStageRevising:
		return true
	default:
		return false
	}
}

// isAgentRunStepAction 判断轻量步骤动作是否受控；空动作（仅阶段）合法。
func isAgentRunStepAction(action AgentRunStepAction) bool {
	switch action {
	case AgentRunStepActionCallTool,
		AgentRunStepActionUpdateState,
		AgentRunStepActionSubmitCandidate,
		AgentRunStepActionRequestClarification,
		AgentRunStepActionSubmitVerification:
		return true
	default:
		return false
	}
}

func isAgentRunStepStatus(status AgentRunStepStatus) bool {
	switch status {
	case AgentRunStepStatusStarted,
		AgentRunStepStatusSucceeded,
		AgentRunStepStatusFailed,
		AgentRunStepStatusSkipped:
		return true
	default:
		return false
	}
}

// validateImages 校验图片描述符列表，并限制只有主线可以携带图片。
//
// 列表本身的编号唯一性、ordinal 位置和总大小先校验，再按模式判断：
// 旁路与复习模式一律拒绝任何图片，避免复习运行拿到可伪造的题目来源。
func (r AgentRuntimeRequest) validateImages() error {
	if len(r.Images) > MaxRuntimeImages {
		return fmt.Errorf("images cannot exceed %d entries", MaxRuntimeImages)
	}

	var total int64

	for position, image := range r.Images {
		if err := image.Validate(); err != nil {
			return err
		}

		if image.Ordinal != position+1 {
			return fmt.Errorf("image.ordinal must equal its position")
		}

		for _, earlier := range r.Images[:position] {
			if earlier.ID == image.ID {
				return fmt.Errorf("image.id cannot repeat")
			}
		}

		total += image.SizeBytes

		if total > MaxRuntimeImagesTotalSizeBytes {
			return fmt.Errorf("images total size exceeds limit")
		}
	}

	if r.Mode != AgentRunModeMain && len(r.Images) > 0 {
		return fmt.Errorf("only main mode may include images")
	}

	return nil
}

// validateReusableVisionAnalysis 校验可复用视觉分析候选。
//
// 候选只能用于确实携带图片的主线运行：无图主线、旁路与两种复习模式
// 携带候选一律拒绝。候选内部的分析结果还必须与本次请求的图片编号、
// ordinal 和顺序逐项一致，否则复用会绕过“分析属于这批图片”的前提。
func (r AgentRuntimeRequest) validateReusableVisionAnalysis() error {
	if r.ReusableVisionAnalysis == nil {
		return nil
	}

	if r.Mode != AgentRunModeMain || len(r.Images) == 0 {
		return fmt.Errorf(
			"reusable_vision_analysis is only allowed in main mode with images",
		)
	}

	if err := r.ReusableVisionAnalysis.Validate(); err != nil {
		return err
	}

	return requireAnalysisMatchesRequest(
		r.ReusableVisionAnalysis.Analysis,
		r.Images,
	)
}

// validateClarificationContext 校验澄清上下文与请求其余部分的交叉关系。
//
// 协议 1.4 的两端严格校验在这里收口：只有带图主线可以携带它；消息正文必须
// 就是澄清回答；来源分析必须仍在等这条澄清、问题一字不差、图片编号与顺序与
// 当前描述符逐项一致。任何一条不成立都返回请求无效，绝不降级成普通问题——
// 降级会让 Python 在缺少原问题与原分析的情况下重新猜一遍，学生看到的回答会
// 与他自己提供的澄清无关。
func (r AgentRuntimeRequest) validateClarificationContext() error {
	context := r.ClarificationContext
	if context == nil {
		return nil
	}

	if r.Mode != AgentRunModeMain {
		return fmt.Errorf(
			"clarification_context is only allowed in main mode",
		)
	}

	if len(r.Images) == 0 {
		return fmt.Errorf(
			"clarification_context requires at least one image",
		)
	}

	if err := context.Validate(); err != nil {
		return err
	}

	if r.Message.Content != context.AnswerContent {
		return fmt.Errorf(
			"clarification_context.answer_content must equal message.content",
		)
	}

	return requireAnalysisMatchesRequest(
		context.SourceVisionAnalysis.Analysis,
		r.Images,
	)
}

// validateConversationMode 校验主线与旁路模式的消息、上下文策略和旁路标识。
func (r AgentRuntimeRequest) validateConversationMode() error {
	if r.ReviewSessionID != nil || r.ReviewItemID != nil {
		return fmt.Errorf("main or side mode cannot include review identifiers")
	}

	if !isUUID(r.Message.ID) {
		return fmt.Errorf("message.id must be a UUID")
	}

	if r.Message.SequenceNumber < 1 {
		return fmt.Errorf("message.sequence_number must be positive")
	}

	if strings.TrimSpace(r.Message.Content) == "" {
		return fmt.Errorf("message.content cannot be blank")
	}

	if !utf8.ValidString(r.Message.Content) {
		return fmt.Errorf("message.content must be valid UTF-8")
	}

	if r.ContextPolicy.BeforeSequence < 1 {
		return fmt.Errorf("context_policy.before_sequence must be positive")
	}

	if r.ContextPolicy.HistoryTurnLimit < 1 ||
		r.ContextPolicy.HistoryTurnLimit > 10 {
		return fmt.Errorf("context_policy.history_turn_limit is invalid")
	}

	if r.ContextPolicy.MemoryEnabled {
		return fmt.Errorf("context_policy.memory_enabled must be false")
	}

	switch r.Mode {
	case AgentRunModeMain:
		if r.SideThreadID != nil || r.AnchorMessageID != nil {
			return fmt.Errorf("main mode cannot include side identifiers")
		}

		if utf8.RuneCountInString(r.Message.Content) >
			MaxMainQuestionLength {
			return fmt.Errorf("main question exceeds limit")
		}

	case AgentRunModeSide:
		if r.SideThreadID == nil ||
			!isUUID(*r.SideThreadID) {
			return fmt.Errorf("side mode requires side_thread_id")
		}

		if r.AnchorMessageID == nil ||
			!isUUID(*r.AnchorMessageID) {
			return fmt.Errorf("side mode requires anchor_message_id")
		}

		if utf8.RuneCountInString(r.Message.Content) >
			MaxSideQuestionLength {
			return fmt.Errorf("side question exceeds limit")
		}

		if r.ContextPolicy.HistoryTurnLimit > 3 {
			return fmt.Errorf("side history limit exceeds 3")
		}
	}

	return nil
}

// validateReviewMode 校验复习模式严格字段组合。
//
// 复习请求只带用户、会话、复习会话与题目编号、区域和截止时间：题目正文、
// 学生答案和评分规则都由 Python 按编号从只读数据库加载，因此请求里既不能
// 出现被伪造的 message/context_policy，也不能出现旁路标识。
func (r AgentRuntimeRequest) validateReviewMode() error {
	if r.Message != (AgentRuntimeMessage{}) {
		return fmt.Errorf("review mode cannot include message")
	}

	if r.ContextPolicy != (AgentRuntimeContextPolicy{}) {
		return fmt.Errorf("review mode cannot include context_policy")
	}

	if r.SideThreadID != nil || r.AnchorMessageID != nil {
		return fmt.Errorf("review mode cannot include side identifiers")
	}

	if r.ReviewSessionID == nil || !isUUID(*r.ReviewSessionID) {
		return fmt.Errorf("review mode requires review_session_id")
	}

	if r.ReviewItemID == nil || !isUUID(*r.ReviewItemID) {
		return fmt.Errorf("review mode requires review_item_id")
	}

	return nil
}

// AgentRuntimeVisionRegion 是归一化区域。
//
// 坐标是相对整图宽高的 0～1 比例，只用于指向图片中的位置，不携带像素坐标、
// 裁剪图或对象键。坐标都是 IEEE-754 双精度值，两端用同样的加法口径比较，
// 不做近似或四舍五入。
type AgentRuntimeVisionRegion struct {
	ImageID string `json:"image_id"`

	X float64 `json:"x"`

	Y float64 `json:"y"`

	Width float64 `json:"width"`

	Height float64 `json:"height"`
}

// Validate 校验区域坐标的有限性、归一化范围与区域归属。
func (region AgentRuntimeVisionRegion) Validate() error {
	if !isCanonicalUUID(region.ImageID) {
		return fmt.Errorf("region.image_id must be a canonical lowercase UUID")
	}

	// 有限性必须先判：NaN 与所有阈值比较都是假，只做范围比较会放它过去。
	if !isFiniteNumber(region.X) ||
		!isFiniteNumber(region.Y) ||
		!isFiniteNumber(region.Width) ||
		!isFiniteNumber(region.Height) {
		return fmt.Errorf("region coordinates must be finite")
	}

	if region.X < 0 || region.X > 1 ||
		region.Y < 0 || region.Y > 1 ||
		region.Width <= 0 || region.Width > 1 ||
		region.Height <= 0 || region.Height > 1 {
		return fmt.Errorf("region coordinates are out of range")
	}

	if region.X+region.Width > 1 ||
		region.Y+region.Height > 1 {
		return fmt.Errorf("region must stay inside the image")
	}

	return nil
}

// AgentRuntimeVisionObservation 是一条带来源的图片观察。
//
// 证据来源必须原样保留：外观线索不能被后续节点压成没有来源的确定已知条件。
type AgentRuntimeVisionObservation struct {
	Text string `json:"text"`

	EvidenceSource AgentVisionEvidenceSource `json:"evidence_source"`

	Confidence float64 `json:"confidence"`

	// Region 为空时字段完全不出现，与 Python 侧省略 None 的结果一致。
	Region *AgentRuntimeVisionRegion `json:"region,omitempty"`
}

// Validate 校验观察文本、证据来源、置信度与区域。
func (observation AgentRuntimeVisionObservation) Validate() error {
	if !isValidVisionText(
		observation.Text,
		MaxVisionItemTextLength,
	) {
		return fmt.Errorf("observation.text is invalid")
	}

	if !isAgentVisionEvidenceSource(observation.EvidenceSource) {
		return fmt.Errorf("observation.evidence_source is invalid")
	}

	if !isValidVisionConfidence(observation.Confidence) {
		return fmt.Errorf("observation.confidence is invalid")
	}

	if observation.Region != nil {
		return observation.Region.Validate()
	}

	return nil
}

// AgentRuntimeVisionImageAnalysis 是单张图片的结构化分析。
//
// 转写文本可以为空，但不可以是非空的纯空白字符串；needs_reupload 状态
// 要求它和观察列表都为空。
type AgentRuntimeVisionImageAnalysis struct {
	ID string `json:"id"`

	Ordinal int `json:"ordinal"`

	TranscribedText string `json:"transcribed_text"`

	Observations []AgentRuntimeVisionObservation `json:"observations"`

	QualityIssues []AgentVisionQualityIssue `json:"quality_issues"`
}

// MarshalJSON 校验后按线上形状编码，空数组仍然写成 [] 而不是 null。
func (image AgentRuntimeVisionImageAnalysis) MarshalJSON() ([]byte, error) {
	if err := image.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(image.wire())
}

// wire 返回单图分析的线上形状：观察与质量问题始终是数组。
func (image AgentRuntimeVisionImageAnalysis) wire() visionImageAnalysisWire {
	return visionImageAnalysisWire{
		ID:              image.ID,
		Ordinal:         image.Ordinal,
		TranscribedText: image.TranscribedText,
		Observations:    nonNilSlice(image.Observations),
		QualityIssues:   nonNilSlice(image.QualityIssues),
	}
}

// visionImageAnalysisWire 是单图分析的线上形状，与 MarshalJSON 共用。
type visionImageAnalysisWire struct {
	ID string `json:"id"`

	Ordinal int `json:"ordinal"`

	TranscribedText string `json:"transcribed_text"`

	Observations []AgentRuntimeVisionObservation `json:"observations"`

	QualityIssues []AgentVisionQualityIssue `json:"quality_issues"`
}

// Validate 校验单图分析的编号、转写文本、观察列表与质量问题。
func (image AgentRuntimeVisionImageAnalysis) Validate() error {
	if !isCanonicalUUID(image.ID) {
		return fmt.Errorf("analysis image.id must be a canonical lowercase UUID")
	}

	if image.Ordinal < 1 || image.Ordinal > MaxRuntimeImages {
		return fmt.Errorf("analysis image.ordinal is invalid")
	}

	if !isValidVisionOptionalText(
		image.TranscribedText,
		MaxVisionTranscribedTextLength,
	) {
		return fmt.Errorf("analysis image.transcribed_text is invalid")
	}

	if len(image.Observations) > MaxVisionObservationsPerImage {
		return fmt.Errorf("analysis image.observations exceed limit")
	}

	for _, observation := range image.Observations {
		if err := observation.Validate(); err != nil {
			return err
		}

		if observation.Region != nil &&
			observation.Region.ImageID != image.ID {
			return fmt.Errorf(
				"observation.region.image_id must equal its image id",
			)
		}
	}

	if len(image.QualityIssues) > MaxVisionQualityIssuesPerImage {
		return fmt.Errorf("analysis image.quality_issues exceed limit")
	}

	for position, issue := range image.QualityIssues {
		if !isAgentVisionQualityIssue(issue) {
			return fmt.Errorf("analysis image.quality_issues is invalid")
		}

		for _, earlier := range image.QualityIssues[:position] {
			if earlier == issue {
				return fmt.Errorf("analysis image.quality_issues cannot repeat")
			}
		}
	}

	return nil
}

// AgentRuntimeVisionCrossImageNote 描述两张以上图片之间的关系。
//
// 编号顺序即语义顺序，不排序、不去重。
type AgentRuntimeVisionCrossImageNote struct {
	Text string `json:"text"`

	ImageIDs []string `json:"image_ids"`

	EvidenceSource AgentVisionEvidenceSource `json:"evidence_source"`

	Confidence float64 `json:"confidence"`
}

// MarshalJSON 校验后按线上形状编码，空数组仍然写成 [] 而不是 null。
func (note AgentRuntimeVisionCrossImageNote) MarshalJSON() ([]byte, error) {
	if err := note.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(note.wire())
}

// wire 返回跨图说明的线上形状：编号始终是数组。
func (note AgentRuntimeVisionCrossImageNote) wire() visionCrossImageNoteWire {
	return visionCrossImageNoteWire{
		Text:           note.Text,
		ImageIDs:       nonNilSlice(note.ImageIDs),
		EvidenceSource: note.EvidenceSource,
		Confidence:     note.Confidence,
	}
}

// visionCrossImageNoteWire 是跨图说明的线上形状，与 MarshalJSON 共用。
type visionCrossImageNoteWire struct {
	Text string `json:"text"`

	ImageIDs []string `json:"image_ids"`

	EvidenceSource AgentVisionEvidenceSource `json:"evidence_source"`

	Confidence float64 `json:"confidence"`
}

// Validate 校验跨图说明的文本、编号数量、来源与置信度。
//
// 编号是否来自本次分析由上层结合图片列表判断。
func (note AgentRuntimeVisionCrossImageNote) Validate() error {
	if !isValidVisionText(note.Text, MaxVisionItemTextLength) {
		return fmt.Errorf("cross_image_note.text is invalid")
	}

	if len(note.ImageIDs) < 2 || len(note.ImageIDs) > MaxRuntimeImages {
		return fmt.Errorf("cross_image_note.image_ids is invalid")
	}

	if !isAgentVisionEvidenceSource(note.EvidenceSource) {
		return fmt.Errorf("cross_image_note.evidence_source is invalid")
	}

	if !isValidVisionConfidence(note.Confidence) {
		return fmt.Errorf("cross_image_note.confidence is invalid")
	}

	return nil
}

// AgentRuntimeVisionUncertainty 是一条不确定说明。
//
// 不确定项是"不可靠"的显式表达：它说明哪里不确定，但不能被当成已确认的
// 题目条件。
type AgentRuntimeVisionUncertainty struct {
	Description string `json:"description"`

	ImageIDs []string `json:"image_ids"`

	Region *AgentRuntimeVisionRegion `json:"region,omitempty"`
}

// MarshalJSON 校验后按线上形状编码，空数组仍然写成 [] 而不是 null。
func (uncertainty AgentRuntimeVisionUncertainty) MarshalJSON() ([]byte, error) {
	if err := uncertainty.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(uncertainty.wire())
}

// wire 返回不确定项的线上形状：编号始终是数组，区域为空时省略。
func (uncertainty AgentRuntimeVisionUncertainty) wire() visionUncertaintyWire {
	return visionUncertaintyWire{
		Description: uncertainty.Description,
		ImageIDs:    nonNilSlice(uncertainty.ImageIDs),
		Region:      uncertainty.Region,
	}
}

// visionUncertaintyWire 是不确定项的线上形状，与 MarshalJSON 共用。
type visionUncertaintyWire struct {
	Description string `json:"description"`

	ImageIDs []string `json:"image_ids"`

	Region *AgentRuntimeVisionRegion `json:"region,omitempty"`
}

// Validate 校验不确定说明的描述、编号数量与区域。
//
// 区域编号是否出现在 image_ids 里由上层判断：这里只看得到本项自己的字段。
func (uncertainty AgentRuntimeVisionUncertainty) Validate() error {
	if !isValidVisionText(
		uncertainty.Description,
		MaxVisionItemTextLength,
	) {
		return fmt.Errorf("uncertainty.description is invalid")
	}

	if len(uncertainty.ImageIDs) < 1 ||
		len(uncertainty.ImageIDs) > MaxRuntimeImages {
		return fmt.Errorf("uncertainty.image_ids is invalid")
	}

	if uncertainty.Region != nil {
		return uncertainty.Region.Validate()
	}

	return nil
}

// AgentRuntimeVisionAnalysis 是初次读图的结构化视觉结果。
//
// 三种状态的必填与禁止字段在协议层冻结：禁止字段必须为空，序列化时省略。
// 这里不接受"先按当前协议解析、再由业务层解释"的宽松形状。
type AgentRuntimeVisionAnalysis struct {
	SchemaVersion string `json:"schema_version"`

	Status AgentVisionStatus `json:"status"`

	CombinedProblemText *string `json:"combined_problem_text,omitempty"`

	Images []AgentRuntimeVisionImageAnalysis `json:"images"`

	CrossImageNotes []AgentRuntimeVisionCrossImageNote `json:"cross_image_notes"`

	Uncertainties []AgentRuntimeVisionUncertainty `json:"uncertainties"`

	ClarificationQuestion *string `json:"clarification_question,omitempty"`

	ReuploadReason *string `json:"reupload_reason,omitempty"`
}

// MarshalJSON 校验后按线上形状编码。
func (analysis AgentRuntimeVisionAnalysis) MarshalJSON() ([]byte, error) {
	return analysis.MarshalCompactJSON()
}

// MarshalCompactJSON 返回视觉分析的唯一紧凑编码：紧凑 JSON、不转义 < > &、
// 不转义非 ASCII、与协议校验完全相同的省略规则。
//
// 协议 64 KiB 校验、事件编码与服务层落库必须共用这一份字节口径。落库若图省事
// 改用 json.Marshal，字节会重新膨胀：即便本类型实现了 MarshalJSON，标准库仍会
// 用默认选项把返回值重新转义一遍，< > & 变成反斜杠 u003c 之类的六字节写法，
// 一份已经通过协议校验的合法分析（数学题正文里出现 <、> 并不罕见）就会在落库
// 时被误判超限。
//
// 编码前先做完整校验。校验内部调用不校验的同一个编码函数，不会递归。
func (analysis AgentRuntimeVisionAnalysis) MarshalCompactJSON() ([]byte, error) {
	if err := analysis.Validate(); err != nil {
		return nil, err
	}

	return marshalVisionAnalysisCompact(analysis)
}

// marshalVisionAnalysisCompact 是视觉分析紧凑编码的唯一实现，不做校验。
//
// 校验与编码互相调用就会无限递归，因此校验路径只能走这里，不能走上面那个
// 带校验的入口。
func marshalVisionAnalysisCompact(
	analysis AgentRuntimeVisionAnalysis,
) ([]byte, error) {
	return marshalWithoutHTMLEscape(analysis.wire())
}

// wire 返回视觉分析的线上形状：图片、跨图说明与不确定项始终是数组。
func (analysis AgentRuntimeVisionAnalysis) wire() visionAnalysisWire {
	return visionAnalysisWire{
		SchemaVersion:         analysis.SchemaVersion,
		Status:                analysis.Status,
		CombinedProblemText:   analysis.CombinedProblemText,
		Images:                nonNilSlice(analysis.Images),
		CrossImageNotes:       nonNilSlice(analysis.CrossImageNotes),
		Uncertainties:         nonNilSlice(analysis.Uncertainties),
		ClarificationQuestion: analysis.ClarificationQuestion,
		ReuploadReason:        analysis.ReuploadReason,
	}
}

// visionAnalysisWire 是视觉分析的线上形状，与 MarshalJSON 共用。
//
// 紧凑大小校验必须用这份形状而不是 MarshalJSON：MarshalJSON 会先调用
// Validate，校验再回头调用 MarshalJSON 就会形成无限递归。
type visionAnalysisWire struct {
	SchemaVersion string `json:"schema_version"`

	Status AgentVisionStatus `json:"status"`

	CombinedProblemText *string `json:"combined_problem_text,omitempty"`

	Images []AgentRuntimeVisionImageAnalysis `json:"images"`

	CrossImageNotes []AgentRuntimeVisionCrossImageNote `json:"cross_image_notes"`

	Uncertainties []AgentRuntimeVisionUncertainty `json:"uncertainties"`

	ClarificationQuestion *string `json:"clarification_question,omitempty"`

	ReuploadReason *string `json:"reupload_reason,omitempty"`
}

// Validate 校验版本、状态矩阵、图片顺序、引用归属与紧凑 JSON 大小。
func (analysis AgentRuntimeVisionAnalysis) Validate() error {
	if analysis.SchemaVersion != "1" {
		return fmt.Errorf("analysis.schema_version is invalid")
	}

	if !isAgentVisionStatus(analysis.Status) {
		return fmt.Errorf("analysis.status is invalid")
	}

	if err := analysis.validateOptionalTexts(); err != nil {
		return err
	}

	if len(analysis.Images) < 1 || len(analysis.Images) > MaxRuntimeImages {
		return fmt.Errorf("analysis.images must contain 1 to 3 entries")
	}

	for position, image := range analysis.Images {
		if err := image.Validate(); err != nil {
			return err
		}

		if image.Ordinal != position+1 {
			return fmt.Errorf("analysis image.ordinal must equal its position")
		}

		for _, earlier := range analysis.Images[:position] {
			if earlier.ID == image.ID {
				return fmt.Errorf("analysis image.id cannot repeat")
			}
		}
	}

	if err := analysis.validateReferences(); err != nil {
		return err
	}

	if err := analysis.validateStatusMatrix(); err != nil {
		return err
	}

	return analysis.validateCompactSize()
}

// validateOptionalTexts 校验可以为空的三种结构化文本。
func (analysis AgentRuntimeVisionAnalysis) validateOptionalTexts() error {
	for name, field := range map[string]struct {
		value     *string
		maxLength int
	}{
		"combined_problem_text": {
			analysis.CombinedProblemText,
			MaxVisionCombinedProblemTextLength,
		},
		"clarification_question": {
			analysis.ClarificationQuestion,
			MaxVisionClarificationQuestionLength,
		},
		"reupload_reason": {
			analysis.ReuploadReason,
			MaxVisionReuploadReasonLength,
		},
	} {
		if field.value == nil {
			continue
		}

		if !isValidVisionText(*field.value, field.maxLength) {
			return fmt.Errorf("analysis.%s is invalid", name)
		}
	}

	return nil
}

// validateReferences 校验跨图说明与不确定项只引用本次分析里的图片。
func (analysis AgentRuntimeVisionAnalysis) validateReferences() error {
	if len(analysis.CrossImageNotes) > MaxVisionCrossImageNotes {
		return fmt.Errorf("analysis.cross_image_notes exceed limit")
	}

	if len(analysis.Uncertainties) > MaxVisionUncertainties {
		return fmt.Errorf("analysis.uncertainties exceed limit")
	}

	known := make(map[string]struct{}, len(analysis.Images))
	for _, image := range analysis.Images {
		known[image.ID] = struct{}{}
	}

	for _, note := range analysis.CrossImageNotes {
		if err := note.Validate(); err != nil {
			return err
		}

		if err := validateKnownImageReferences(note.ImageIDs, known); err != nil {
			return err
		}
	}

	for _, uncertainty := range analysis.Uncertainties {
		if err := uncertainty.Validate(); err != nil {
			return err
		}

		if err := validateKnownImageReferences(
			uncertainty.ImageIDs,
			known,
		); err != nil {
			return err
		}

		if uncertainty.Region != nil &&
			!containsString(
				uncertainty.ImageIDs,
				uncertainty.Region.ImageID,
			) {
			return fmt.Errorf(
				"uncertainty.region.image_id must appear in image_ids",
			)
		}
	}

	return nil
}

// validateStatusMatrix 冻结三种状态的必填与禁止字段。
func (analysis AgentRuntimeVisionAnalysis) validateStatusMatrix() error {
	switch analysis.Status {
	case AgentVisionStatusSufficient:
		if analysis.CombinedProblemText == nil {
			return fmt.Errorf("sufficient must provide combined problem text")
		}

		if analysis.ClarificationQuestion != nil {
			return fmt.Errorf("sufficient cannot provide clarification question")
		}

		if analysis.ReuploadReason != nil {
			return fmt.Errorf("sufficient cannot provide reupload reason")
		}

		return nil

	case AgentVisionStatusNeedsClarification:
		if analysis.CombinedProblemText == nil {
			return fmt.Errorf(
				"needs_clarification must provide combined problem text",
			)
		}

		if analysis.ReuploadReason != nil {
			return fmt.Errorf(
				"needs_clarification cannot provide reupload reason",
			)
		}

		if analysis.ClarificationQuestion == nil {
			return fmt.Errorf(
				"needs_clarification must provide a clarification question",
			)
		}

		if len(analysis.Uncertainties) < 1 {
			return fmt.Errorf("needs_clarification requires uncertainties")
		}

		return nil
	}

	if analysis.CombinedProblemText != nil {
		return fmt.Errorf("needs_reupload cannot provide combined problem text")
	}

	if analysis.ClarificationQuestion != nil {
		return fmt.Errorf("needs_reupload cannot provide clarification question")
	}

	if analysis.ReuploadReason == nil {
		return fmt.Errorf("needs_reupload must provide a reupload reason")
	}

	if len(analysis.Uncertainties) < 1 {
		return fmt.Errorf("needs_reupload requires uncertainties")
	}

	if len(analysis.CrossImageNotes) > 0 {
		return fmt.Errorf("needs_reupload cannot provide cross image notes")
	}

	for _, image := range analysis.Images {
		if image.TranscribedText != "" || len(image.Observations) > 0 {
			return fmt.Errorf(
				"needs_reupload cannot provide transcribed text or observations",
			)
		}
	}

	return nil
}

// validateCompactSize 复核紧凑 JSON 的 UTF-8 字节数。
//
// 与 Python 侧同一口径：紧凑、无多余空格、省略空值字段、不转义非 ASCII。
// 字节口径只有一份：与事件编码、服务层落库共用 marshalVisionAnalysisCompact。
func (analysis AgentRuntimeVisionAnalysis) validateCompactSize() error {
	data, err := marshalVisionAnalysisCompact(analysis)
	if err != nil {
		return fmt.Errorf("analysis cannot be encoded")
	}

	if len(data) > MaxVisionAnalysisBytes {
		return fmt.Errorf("analysis exceeds compact JSON size limit")
	}

	return nil
}

// AgentRuntimeVisionSource 是视觉结果的来源事实。
//
// 它与 analysis 是两件事：analysis 描述“图上有什么”，来源字段描述“这份结果
// 由哪个模型、按哪版提示词、按哪版持久化结构产生，是否经过一次格式修复”。
// 三个版本字段都必须是已规范化的短标识符：先 TrimSpace 后非空，按 Unicode
// 字符数 1～100，带首尾空白或纯空白的取值一律拒绝，序列化只使用规范化取值。
//
// repaired 同样是来源事实，但不参与复用兼容判定：复用后必须原样保留。
type AgentRuntimeVisionSource struct {
	ModelName string

	PromptVersion string

	// PersistenceSchemaVersion 是持久化结构版本，与分析自身的
	// schema_version 是两个概念，禁止互相代替。
	PersistenceSchemaVersion string

	Repaired bool
}

// Validate 校验三个来源版本字段的规范化取值。
func (source AgentRuntimeVisionSource) Validate() error {
	for name, value := range map[string]string{
		"model_name":                 source.ModelName,
		"prompt_version":             source.PromptVersion,
		"persistence_schema_version": source.PersistenceSchemaVersion,
	} {
		if !isValidVisionSourceVersion(value) {
			return fmt.Errorf("vision source %s is invalid", name)
		}
	}

	return nil
}

// wire 返回来源字段的线上形状，字段顺序与 Python 端逐项一致。
func (source AgentRuntimeVisionSource) wire() visionSourceWire {
	return visionSourceWire{
		ModelName:                source.ModelName,
		PromptVersion:            source.PromptVersion,
		PersistenceSchemaVersion: source.PersistenceSchemaVersion,
		Repaired:                 source.Repaired,
	}
}

// visionSourceWire 是来源字段的线上形状，与事件和复用候选共用。
type visionSourceWire struct {
	ModelName string `json:"model_name"`

	PromptVersion string `json:"prompt_version"`

	PersistenceSchemaVersion string `json:"persistence_schema_version"`

	Repaired bool `json:"repaired"`
}

// AgentRuntimeReusableVisionAnalysis 是 Go 交给 Python 的可复用视觉分析候选。
//
// 只在带图主线的重试请求里出现，且 Go 已经按候选行自己的版本字段重算过当前
// 输入指纹、确认完全一致才会放进来；是否与 Python 当前的视觉模型配置兼容，
// 由 Python 逐字比较三个版本字段后决定。不兼容不是错误：Python 忽略候选，
// 正常重新下载、读图。
type AgentRuntimeReusableVisionAnalysis struct {
	Analysis AgentRuntimeVisionAnalysis

	Source AgentRuntimeVisionSource
}

// Validate 校验内部分析与来源字段。
func (candidate AgentRuntimeReusableVisionAnalysis) Validate() error {
	if err := candidate.Analysis.Validate(); err != nil {
		return err
	}

	return candidate.Source.Validate()
}

// reusableVisionAnalysisWire 是复用候选的线上形状：analysis 在前，来源字段在后。
type reusableVisionAnalysisWire struct {
	Analysis AgentRuntimeVisionAnalysis `json:"analysis"`

	ModelName string `json:"model_name"`

	PromptVersion string `json:"prompt_version"`

	PersistenceSchemaVersion string `json:"persistence_schema_version"`

	Repaired bool `json:"repaired"`
}

// MarshalJSON 校验后按线上形状编码。
func (candidate AgentRuntimeReusableVisionAnalysis) MarshalJSON() ([]byte, error) {
	if err := candidate.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(reusableVisionAnalysisWire{
		Analysis:                 candidate.Analysis,
		ModelName:                candidate.Source.ModelName,
		PromptVersion:            candidate.Source.PromptVersion,
		PersistenceSchemaVersion: candidate.Source.PersistenceSchemaVersion,
		Repaired:                 candidate.Source.Repaired,
	})
}

// UnmarshalJSON 严格解码复用候选，并要求 repaired 显式存在。
//
// 候选是来源事实的载体：依赖缺省 false 会把“未知”伪装成“未修复”，
// 因此这里与视觉事件用同一条规则。
func (candidate *AgentRuntimeReusableVisionAnalysis) UnmarshalJSON(
	data []byte,
) error {
	var payload struct {
		Analysis json.RawMessage `json:"analysis"`

		ModelName string `json:"model_name"`

		PromptVersion string `json:"prompt_version"`

		PersistenceSchemaVersion string `json:"persistence_schema_version"`

		Repaired *bool `json:"repaired"`
	}

	if err := decodeStrictJSON(data, &payload); err != nil {
		return err
	}

	if payload.Repaired == nil {
		return fmt.Errorf(
			"reusable_vision_analysis.repaired is required",
		)
	}

	analysis, err := decodeVisionAnalysis(payload.Analysis)
	if err != nil {
		return err
	}

	decoded := AgentRuntimeReusableVisionAnalysis{
		Analysis: *analysis,
		Source: AgentRuntimeVisionSource{
			ModelName:                payload.ModelName,
			PromptVersion:            payload.PromptVersion,
			PersistenceSchemaVersion: payload.PersistenceSchemaVersion,
			Repaired:                 *payload.Repaired,
		},
	}

	if err := decoded.Validate(); err != nil {
		return err
	}

	*candidate = decoded

	return nil
}

// DecodeRequest 严格解码并校验一份 Runtime 请求 JSON。
func DecodeRequest(data []byte) (AgentRuntimeRequest, error) {
	var request AgentRuntimeRequest

	if err := decodeStrictJSON(data, &request); err != nil {
		return AgentRuntimeRequest{}, err
	}

	if err := request.Validate(); err != nil {
		return AgentRuntimeRequest{}, err
	}

	return request, nil
}

// AgentRuntimeReviewGenerationOutput 是 review_generate 的隐藏出题结构。
//
// 题目、参考答案和评分规则都不对外公开：Go 校验后写入复习题目行的隐藏字段，
// 只有公开题面（或题目消息）才会进入面向学生的响应。
type AgentRuntimeReviewGenerationOutput struct {
	Question string `json:"question"`

	StandardAnswer string `json:"standard_answer"`

	// GradingRules 是结构化评分规则，必须是 JSON 对象。
	GradingRules json.RawMessage `json:"grading_rules"`

	Difficulty AgentRuntimeReviewDifficulty `json:"difficulty"`
}

// Validate 校验出题结构的大小、文本和枚举。
func (o AgentRuntimeReviewGenerationOutput) Validate() error {
	if !isValidReviewOutputText(
		o.Question,
		MaxReviewOutputQuestionLength,
	) {
		return fmt.Errorf("review question is invalid")
	}

	if !isValidReviewOutputText(
		o.StandardAnswer,
		MaxReviewOutputStandardAnswerLength,
	) {
		return fmt.Errorf("review standard answer is invalid")
	}

	if !isReviewDifficulty(o.Difficulty) {
		return fmt.Errorf("review difficulty is invalid")
	}

	if !isGradingRules(o.GradingRules) {
		return fmt.Errorf("review grading rules must be a JSON object")
	}

	return nil
}

// AgentRuntimeReviewEvaluationOutput 是 review_evaluate 的隐藏评价结构。
type AgentRuntimeReviewEvaluationOutput struct {
	Result AgentRuntimeReviewResult `json:"result"`

	Confidence float64 `json:"confidence"`

	// Feedback 是面向学生的公开反馈。
	Feedback string `json:"feedback"`

	// Reason 是模型的内部理由，只入库，不对外返回，可以为空。
	Reason string `json:"reason"`
}

// Validate 校验评价结构的大小、文本和枚举。
func (o AgentRuntimeReviewEvaluationOutput) Validate() error {
	if !isReviewResult(o.Result) {
		return fmt.Errorf("review evaluation result is invalid")
	}

	if o.Confidence < 0 || o.Confidence > 1 {
		return fmt.Errorf("review evaluation confidence is invalid")
	}

	if !isValidReviewOutputText(
		o.Feedback,
		MaxReviewOutputFeedbackLength,
	) {
		return fmt.Errorf("review feedback is invalid")
	}

	if !isValidReviewOutputNote(
		o.Reason,
		MaxReviewOutputReasonLength,
	) {
		return fmt.Errorf("review reason is invalid")
	}

	return nil
}

// AgentRuntimeMainResultOutput 是**新主线**一次运行真实完成时的结果载荷。
//
// 它是独立类型，不复用复习模式的 RuntimeStructuredCompletion 或 review 的
// completed.output 判别联合：正式答案与通用补问在这里按 result_kind 分开，
// 技术失败走 error 事件，绝不伪装成补问或成功答案。所有可选字段用指针表达
// "未知/未适用"，绝不用零值冒充已知。
//
// 字段逐项对齐已提交的 model.AgentRunCompletion 与 FinalizeMainRunInput：
// 这里只保留与校验镜像，不伪造未产生的事实，也不重新指定来源运行。
type AgentRuntimeMainResultOutput struct {
	RunID string

	ResultKind AgentRunResultKind

	AnswerMode AgentAnswerMode

	ExecutionPath string

	UpgradedFromSimple bool

	// CandidateGeneration / CandidateID 只在确实适用时出现（智能体答案由
	// 程序铸造的代次与候选编号）；简化路径与补问都必须省略。
	CandidateGeneration *int

	CandidateID *string

	// CheckStrength 只描述正式答案的放行事实：通用补问必须省略。
	CheckStrength *AgentCheckStrength

	TerminationReason AgentTerminationReason

	// Body 是权威正文：正式答案或通用补问问题本身。
	Body string

	// MissingInformation 只在通用补问出现：非空、保序、去重。
	MissingInformation []string

	// SourceRunID 是通用继续的来源镜像，不得重新指定或清空。
	SourceRunID *string

	SolverTurnsStarted *int

	ModelRequestsStarted *int

	ToolCallsStarted *int

	VerificationTurnsStarted *int

	RevisionCount *int

	ChargedTokens *int64

	UsageEstimated *bool

	ConfigVersion *string

	PromptVersion *string

	SchemaVersion *string

	ProtocolVersion string
}

// mainResultOutputWire 是主结果载荷的线上形状，字段顺序与 Python 端逐项一致。
type mainResultOutputWire struct {
	RunID string `json:"run_id"`

	ResultKind AgentRunResultKind `json:"result_kind"`

	AnswerMode AgentAnswerMode `json:"answer_mode"`

	ExecutionPath string `json:"execution_path"`

	UpgradedFromSimple bool `json:"upgraded_from_simple"`

	CandidateGeneration *int `json:"candidate_generation,omitempty"`

	CandidateID *string `json:"candidate_id,omitempty"`

	CheckStrength *AgentCheckStrength `json:"check_strength,omitempty"`

	TerminationReason AgentTerminationReason `json:"termination_reason"`

	Body string `json:"body"`

	MissingInformation []string `json:"missing_information,omitempty"`

	SourceRunID *string `json:"source_run_id,omitempty"`

	SolverTurnsStarted *int `json:"solver_turns_started,omitempty"`

	ModelRequestsStarted *int `json:"model_requests_started,omitempty"`

	ToolCallsStarted *int `json:"tool_calls_started,omitempty"`

	VerificationTurnsStarted *int `json:"verification_turns_started,omitempty"`

	RevisionCount *int `json:"revision_count,omitempty"`

	ChargedTokens *int64 `json:"charged_tokens,omitempty"`

	UsageEstimated *bool `json:"usage_estimated,omitempty"`

	ConfigVersion *string `json:"config_version,omitempty"`

	PromptVersion *string `json:"prompt_version,omitempty"`

	SchemaVersion *string `json:"schema_version,omitempty"`

	ProtocolVersion string `json:"protocol_version"`
}

// wire 返回主结果载荷的线上形状：缺项表示"未知/未适用"，不写成零值。
func (result AgentRuntimeMainResultOutput) wire() mainResultOutputWire {
	return mainResultOutputWire{
		RunID:                    result.RunID,
		ResultKind:               result.ResultKind,
		AnswerMode:               result.AnswerMode,
		ExecutionPath:            result.ExecutionPath,
		UpgradedFromSimple:       result.UpgradedFromSimple,
		CandidateGeneration:      result.CandidateGeneration,
		CandidateID:              result.CandidateID,
		CheckStrength:            result.CheckStrength,
		TerminationReason:        result.TerminationReason,
		Body:                     result.Body,
		MissingInformation:       result.MissingInformation,
		SourceRunID:              result.SourceRunID,
		SolverTurnsStarted:       result.SolverTurnsStarted,
		ModelRequestsStarted:     result.ModelRequestsStarted,
		ToolCallsStarted:         result.ToolCallsStarted,
		VerificationTurnsStarted: result.VerificationTurnsStarted,
		RevisionCount:            result.RevisionCount,
		ChargedTokens:            result.ChargedTokens,
		UsageEstimated:           result.UsageEstimated,
		ConfigVersion:            result.ConfigVersion,
		PromptVersion:            result.PromptVersion,
		SchemaVersion:            result.SchemaVersion,
		ProtocolVersion:          result.ProtocolVersion,
	}
}

// Validate 校验主结果载荷的类别矩阵、字面量与大小边界。
func (result AgentRuntimeMainResultOutput) Validate() error {
	if !isUUID(result.RunID) {
		return fmt.Errorf("main_result.run_id must be a UUID")
	}

	if !isAgentRunResultKind(result.ResultKind) {
		return fmt.Errorf("main_result.result_kind is invalid")
	}

	if !isAgentAnswerMode(result.AnswerMode) {
		return fmt.Errorf("main_result.answer_mode is invalid")
	}

	if !isExecutionPathLiteral(result.ExecutionPath) {
		return fmt.Errorf("main_result.execution_path is invalid")
	}

	if !isAgentTerminationReason(result.TerminationReason) {
		return fmt.Errorf("main_result.termination_reason is invalid")
	}

	if result.ProtocolVersion != ContractVersion {
		return fmt.Errorf("main_result.protocol_version is invalid")
	}

	if err := result.validateUsageBounds(); err != nil {
		return err
	}

	if result.CandidateID != nil && !isUUID(*result.CandidateID) {
		return fmt.Errorf("main_result.candidate_id must be a UUID")
	}

	if result.CandidateGeneration != nil && *result.CandidateGeneration < 1 {
		return fmt.Errorf("main_result.candidate_generation is invalid")
	}

	if result.SourceRunID != nil && !isUUID(*result.SourceRunID) {
		return fmt.Errorf("main_result.source_run_id must be a UUID")
	}

	// 公共组合规则先于类别分支：补问不得成为绕过答案分支公共约束的入口。
	if err := result.validateCommonCombinations(); err != nil {
		return err
	}

	switch result.ResultKind {
	case AgentRunResultKindAnswer:
		return result.validateAnswerKind()

	default:
		return result.validateClarificationKind()
	}
}

// validateCommonCombinations 校验路径、回答模式、升级标记与候选身份的
// 公共组合规则（与结果类别无关）。
func (result AgentRuntimeMainResultOutput) validateCommonCombinations() error {
	if result.ExecutionPath == ExecutionPathSimpleWorkflow {
		if result.AnswerMode == AgentAnswerModeDeep {
			return fmt.Errorf(
				"main_result simple_workflow cannot be deep",
			)
		}

		if result.UpgradedFromSimple {
			return fmt.Errorf(
				"main_result simple_workflow cannot claim upgrade",
			)
		}

		if result.CandidateGeneration != nil || result.CandidateID != nil {
			return fmt.Errorf(
				"main_result simple_workflow cannot carry candidate identity",
			)
		}
	}

	// 候选身份成对：适用时两项同时出现。
	if (result.CandidateGeneration == nil) != (result.CandidateID == nil) {
		return fmt.Errorf(
			"main_result candidate identity must be complete",
		)
	}

	return nil
}

// validateAnswerKind 冻结"正式答案"类别的必填与禁止字段。
//
// 强度必须存在，且与实际执行路径一致：简化路径只可能给出结构或确定性
// 强度，语义强度只可能来自完整智能体路径。
func (result AgentRuntimeMainResultOutput) validateAnswerKind() error {
	if result.CheckStrength == nil ||
		!isAgentCheckStrength(*result.CheckStrength) {
		return fmt.Errorf("main_result answer requires check_strength")
	}

	if result.ExecutionPath == ExecutionPathSimpleWorkflow {
		if *result.CheckStrength == AgentCheckStrengthSemantic {
			return fmt.Errorf(
				"main_result simple answer cannot be semantic",
			)
		}
	} else {
		if *result.CheckStrength != AgentCheckStrengthSemantic {
			return fmt.Errorf(
				"main_result agent answer must be semantic",
			)
		}

		// 智能体路径的答案必然来自真实释放的候选，身份必须完整。
		if result.CandidateGeneration == nil {
			return fmt.Errorf(
				"main_result agent answer requires a complete candidate identity",
			)
		}
	}

	if len(result.MissingInformation) > 0 {
		return fmt.Errorf(
			"main_result answer cannot carry missing information",
		)
	}

	if result.TerminationReason !=
		AgentTerminationReasonAnswerReleased {
		return fmt.Errorf(
			"main_result answer termination reason is invalid",
		)
	}

	if !isValidVisionText(result.Body, MaxMainAnswerLength) {
		return fmt.Errorf("main_result answer body is invalid")
	}

	return nil
}

// validateClarificationKind 冻结"通用补问"类别的必填与禁止字段。
func (result AgentRuntimeMainResultOutput) validateClarificationKind() error {
	if result.CheckStrength != nil {
		return fmt.Errorf(
			"main_result clarification cannot carry check strength",
		)
	}

	if result.CandidateGeneration != nil || result.CandidateID != nil {
		return fmt.Errorf(
			"main_result clarification cannot carry candidate identity",
		)
	}

	if result.TerminationReason !=
		AgentTerminationReasonClarificationReleased {
		return fmt.Errorf(
			"main_result clarification termination reason is invalid",
		)
	}

	if !isValidVisionText(
		result.Body,
		MaxMainClarificationQuestionLength,
	) {
		return fmt.Errorf("main_result clarification body is invalid")
	}

	if len(result.MissingInformation) < 1 ||
		len(result.MissingInformation) >
			MaxMainClarificationMissingItems {
		return fmt.Errorf(
			"main_result clarification requires missing information",
		)
	}

	for position, item := range result.MissingInformation {
		if !isValidVisionText(
			item,
			MaxMainClarificationMissingItemLength,
		) {
			return fmt.Errorf(
				"main_result missing_information item is invalid",
			)
		}

		for _, earlier := range result.MissingInformation[:position] {
			if earlier == item {
				return fmt.Errorf(
					"main_result missing_information cannot repeat",
				)
			}
		}
	}

	return nil
}

// validateUsageBounds 校验计量与版本元数据的非负与规范化。
func (result AgentRuntimeMainResultOutput) validateUsageBounds() error {
	for name, value := range map[string]*int{
		"solver_turns_started":       result.SolverTurnsStarted,
		"model_requests_started":     result.ModelRequestsStarted,
		"tool_calls_started":         result.ToolCallsStarted,
		"verification_turns_started": result.VerificationTurnsStarted,
		"revision_count":             result.RevisionCount,
	} {
		if value != nil && *value < 0 {
			return fmt.Errorf("main_result.%s is invalid", name)
		}
	}

	if result.ChargedTokens != nil && *result.ChargedTokens < 0 {
		return fmt.Errorf("main_result.charged_tokens is invalid")
	}

	for name, value := range map[string]*string{
		"config_version": result.ConfigVersion,
		"prompt_version": result.PromptVersion,
		"schema_version": result.SchemaVersion,
	} {
		if value != nil && !isValidVisionSourceVersion(*value) {
			return fmt.Errorf("main_result.%s is invalid", name)
		}
	}

	return nil
}

// isExecutionPathLiteral 判断实际执行路径字面量是否受控。
func isExecutionPathLiteral(path string) bool {
	return path == ExecutionPathSimpleWorkflow ||
		path == ExecutionPathAgent
}

// MarshalJSON 校验后按线上形状编码。
func (result AgentRuntimeMainResultOutput) MarshalJSON() ([]byte, error) {
	if err := result.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(result.wire())
}

// UnmarshalJSON 严格解码主结果载荷。
func (result *AgentRuntimeMainResultOutput) UnmarshalJSON(
	data []byte,
) error {
	var payload mainResultOutputWire

	if err := decodeStrictJSON(data, &payload); err != nil {
		return err
	}

	decoded := AgentRuntimeMainResultOutput{
		RunID:                    payload.RunID,
		ResultKind:               payload.ResultKind,
		AnswerMode:               payload.AnswerMode,
		ExecutionPath:            payload.ExecutionPath,
		UpgradedFromSimple:       payload.UpgradedFromSimple,
		CandidateGeneration:      payload.CandidateGeneration,
		CandidateID:              payload.CandidateID,
		CheckStrength:            payload.CheckStrength,
		TerminationReason:        payload.TerminationReason,
		Body:                     payload.Body,
		MissingInformation:       payload.MissingInformation,
		SourceRunID:              payload.SourceRunID,
		SolverTurnsStarted:       payload.SolverTurnsStarted,
		ModelRequestsStarted:     payload.ModelRequestsStarted,
		ToolCallsStarted:         payload.ToolCallsStarted,
		VerificationTurnsStarted: payload.VerificationTurnsStarted,
		RevisionCount:            payload.RevisionCount,
		ChargedTokens:            payload.ChargedTokens,
		UsageEstimated:           payload.UsageEstimated,
		ConfigVersion:            payload.ConfigVersion,
		PromptVersion:            payload.PromptVersion,
		SchemaVersion:            payload.SchemaVersion,
		ProtocolVersion:          payload.ProtocolVersion,
	}

	if err := decoded.Validate(); err != nil {
		return err
	}

	*result = decoded

	return nil
}

// AgentRuntimeStep 是一条轻量步骤事实，与 model.AgentRunStep 逐项对齐。
//
// 只承载受控角色/阶段/动作/状态、耗时、固定 code 与必要证据引用：这里没有
// 也不允许出现原始推理、候选轨迹、工具正文、模型原始错误、签名地址或 Base64。
// DurationMS 未知时为 nil——"未知"不写成 0。
type AgentRuntimeStep struct {
	Sequence int

	Role AgentRunStepRole

	Stage AgentRunStepStage

	Action *AgentRunStepAction

	Status AgentRunStepStatus

	DurationMS *int

	Code *string

	EvidenceRefs []string
}

// stepWire 是轻量步骤的线上形状，字段顺序与 Python 端逐项一致。
type stepWire struct {
	Sequence int `json:"sequence"`

	Role AgentRunStepRole `json:"role"`

	Stage AgentRunStepStage `json:"stage"`

	Action *AgentRunStepAction `json:"action,omitempty"`

	Status AgentRunStepStatus `json:"status"`

	DurationMS *int `json:"duration_ms,omitempty"`

	Code *string `json:"code,omitempty"`

	EvidenceRefs []string `json:"evidence_refs"`
}

// Validate 校验轻量步骤的受控字面量、编号、耗时与证据引用。
func (step AgentRuntimeStep) Validate() error {
	if step.Sequence < 1 {
		return fmt.Errorf("step.sequence must be positive")
	}

	if !isAgentRunStepRole(step.Role) {
		return fmt.Errorf("step.role is invalid")
	}

	if !isAgentRunStepStage(step.Stage) {
		return fmt.Errorf("step.stage is invalid")
	}

	if step.Action != nil && !isAgentRunStepAction(*step.Action) {
		return fmt.Errorf("step.action is invalid")
	}

	if !isAgentRunStepStatus(step.Status) {
		return fmt.Errorf("step.status is invalid")
	}

	if step.DurationMS != nil && *step.DurationMS < 0 {
		return fmt.Errorf("step.duration_ms is invalid")
	}

	if step.Code != nil && !isSafeErrorCode(*step.Code) {
		return fmt.Errorf("step.code is invalid")
	}

	if len(step.EvidenceRefs) > MaxRunStepEvidenceRefs {
		return fmt.Errorf("step.evidence_refs exceed limit")
	}

	for position, ref := range step.EvidenceRefs {
		if !isValidEvidenceRef(ref) {
			return fmt.Errorf("step.evidence_refs is invalid")
		}

		for _, earlier := range step.EvidenceRefs[:position] {
			if earlier == ref {
				return fmt.Errorf("step.evidence_refs cannot repeat")
			}
		}
	}

	return nil
}

// wire 返回轻量步骤的线上形状：证据引用始终是数组。
func (step AgentRuntimeStep) wire() stepWire {
	return stepWire{
		Sequence:     step.Sequence,
		Role:         step.Role,
		Stage:        step.Stage,
		Action:       step.Action,
		Status:       step.Status,
		DurationMS:   step.DurationMS,
		Code:         step.Code,
		EvidenceRefs: nonNilSlice(step.EvidenceRefs),
	}
}

// MarshalJSON 校验后按线上形状编码。步骤统一走最小转义口径（不转义 < > &），
// 与 Python 端一致，避免同一步骤因为转义差异产生不同字节。
func (step AgentRuntimeStep) MarshalJSON() ([]byte, error) {
	if err := step.Validate(); err != nil {
		return nil, err
	}

	return marshalWithoutHTMLEscape(step.wire())
}

// UnmarshalJSON 严格解码轻量步骤。
func (step *AgentRuntimeStep) UnmarshalJSON(data []byte) error {
	var payload stepWire

	if err := decodeStrictJSON(data, &payload); err != nil {
		return err
	}

	decoded := AgentRuntimeStep{
		Sequence:     payload.Sequence,
		Role:         payload.Role,
		Stage:        payload.Stage,
		Action:       payload.Action,
		Status:       payload.Status,
		DurationMS:   payload.DurationMS,
		Code:         payload.Code,
		EvidenceRefs: payload.EvidenceRefs,
	}

	if err := decoded.Validate(); err != nil {
		return err
	}

	*step = decoded

	return nil
}

// isValidEvidenceRef 判断证据引用是否符合受控形状（与 Python 端同一正则语义）。
func isValidEvidenceRef(value string) bool {
	if value == "" || len(value) > MaxRunStepEvidenceRefLength {
		return false
	}

	for _, character := range value {
		if character >= 'a' && character <= 'z' {
			continue
		}

		if character >= 'A' && character <= 'Z' {
			continue
		}

		if character >= '0' && character <= '9' {
			continue
		}

		if character == '.' || character == '_' ||
			character == ':' || character == '-' {
			continue
		}

		return false
	}

	return true
}

// AgentRuntimeEventOutputKind 表示 completed 事件携带的结构化输出类型。
type AgentRuntimeEventOutputKind string

const (
	AgentRuntimeEventOutputReviewGeneration AgentRuntimeEventOutputKind = "review_generation"

	AgentRuntimeEventOutputReviewEvaluation AgentRuntimeEventOutputKind = "review_evaluation"

	// AgentRuntimeEventOutputMainResult 是双路径新主线运行的正式结果载荷。
	AgentRuntimeEventOutputMainResult AgentRuntimeEventOutputKind = "main_result"
)

// AgentRuntimeEventOutput 是 completed 事件里受模式约束的结构化输出。
//
// 判别字段不进入 JSON：三种结构的字段名互不相交，严格解码时一个对象最多
// 只能匹配其中一种，因此"评价结构出现在出题运行里"或"主结果出现在复习
// 运行里"都会被直接拒绝。
type AgentRuntimeEventOutput struct {
	Kind AgentRuntimeEventOutputKind

	Generation *AgentRuntimeReviewGenerationOutput

	Evaluation *AgentRuntimeReviewEvaluationOutput

	MainResult *AgentRuntimeMainResultOutput
}

// Validate 校验判别字段与内容一一对应。
func (o *AgentRuntimeEventOutput) Validate() error {
	if o == nil {
		return fmt.Errorf("output is required")
	}

	switch o.Kind {
	case AgentRuntimeEventOutputReviewGeneration:
		if o.Generation == nil || o.Evaluation != nil ||
			o.MainResult != nil {
			return fmt.Errorf("review generation output is invalid")
		}

		return o.Generation.Validate()

	case AgentRuntimeEventOutputReviewEvaluation:
		if o.Evaluation == nil || o.Generation != nil ||
			o.MainResult != nil {
			return fmt.Errorf("review evaluation output is invalid")
		}

		return o.Evaluation.Validate()

	case AgentRuntimeEventOutputMainResult:
		if o.MainResult == nil || o.Generation != nil ||
			o.Evaluation != nil {
			return fmt.Errorf("main result output is invalid")
		}

		return o.MainResult.Validate()

	default:
		return fmt.Errorf("output kind is invalid")
	}
}

// MarshalJSON 只输出判别字段对应的那一份结构，不暴露内部判别值。
func (o AgentRuntimeEventOutput) MarshalJSON() ([]byte, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}

	switch o.Kind {
	case AgentRuntimeEventOutputReviewGeneration:
		return json.Marshal(o.Generation)

	case AgentRuntimeEventOutputReviewEvaluation:
		return json.Marshal(o.Evaluation)

	case AgentRuntimeEventOutputMainResult:
		return marshalWithoutHTMLEscape(o.MainResult)
	}

	return nil, fmt.Errorf("output kind is invalid")
}

// AgentRuntimeEvent 是经协议校验后的统一内部事件表示。
type AgentRuntimeEvent struct {
	Type AgentRuntimeEventType

	RequestID string

	Stage AgentProgressStage

	Content string

	Code string

	Message string

	Retryable bool

	// Output 只在 review 模式的 completed 事件里出现。
	Output *AgentRuntimeEventOutput

	// VisionAnalysis 只在携带图片的主线运行的 vision_analysis 事件里出现。
	VisionAnalysis *AgentRuntimeVisionAnalysis

	// VisionSource 是同一批视觉结果的来源事实，与 VisionAnalysis 同生共死：
	// 缺了它就等于丢掉“这份结果是谁产的、要不要重新读图”的依据。
	VisionSource *AgentRuntimeVisionSource

	// Step 只在双路径主线的 step 事件里出现：轻量步骤只报告受控事实。
	Step *AgentRuntimeStep
}

// Validate 校验事件类型、请求编号、白名单阶段和大小限制。
//
// 这里只能校验输出自身的形状：输出类型是否与本次请求的模式相符，取决于
// 请求，由 ValidateForMode 在客户端按原始请求二次校验。
func (e AgentRuntimeEvent) Validate() error {
	if err := validateRequestID(e.RequestID); err != nil {
		return err
	}

	switch e.Type {
	case AgentRuntimeEventProgress:
		if !isProgressStage(e.Stage) {
			return fmt.Errorf("progress.stage is invalid")
		}

	case AgentRuntimeEventDelta:
		if e.Content == "" {
			return fmt.Errorf("delta.content cannot be empty")
		}

		if !utf8.ValidString(e.Content) {
			return fmt.Errorf("delta.content must be valid UTF-8")
		}

		if len([]byte(e.Content)) > MaxDeltaBytes {
			return fmt.Errorf("delta.content exceeds byte limit")
		}

	case AgentRuntimeEventNotice:
		if e.Code != "pin_drift" && e.Code != "pin_related" {
			return fmt.Errorf("notice.code is invalid")
		}

	case AgentRuntimeEventCompleted:
		if e.Output != nil {
			if err := e.Output.Validate(); err != nil {
				return err
			}
		}

	case AgentRuntimeEventHeartbeat:

	case AgentRuntimeEventVisionAnalysis:
		if e.VisionAnalysis == nil {
			return fmt.Errorf("vision_analysis requires analysis")
		}

		if err := e.VisionAnalysis.Validate(); err != nil {
			return err
		}

		// 来源字段必须显式存在：缺省值会把“来源未知”伪装成
		// “某个默认模型、默认提示词产出的未修复结果”。
		if e.VisionSource == nil {
			return fmt.Errorf(
				"vision_analysis requires source fields",
			)
		}

		if err := e.VisionSource.Validate(); err != nil {
			return err
		}

	case AgentRuntimeEventError:
		if !isSafeErrorCode(e.Code) {
			return fmt.Errorf("error.code is invalid")
		}

		if strings.TrimSpace(e.Message) == "" {
			return fmt.Errorf("error.message cannot be blank")
		}

		if utf8.RuneCountInString(e.Message) >
			MaxSafeErrorMessageLength {
			return fmt.Errorf("error.message exceeds length limit")
		}

	case AgentRuntimeEventStep:
		if e.Step == nil {
			return fmt.Errorf("step event requires step")
		}

		if err := e.Step.Validate(); err != nil {
			return err
		}

	default:
		return fmt.Errorf("event type is invalid")
	}

	// 结构化输出只属于终态 completed：其他事件带上它说明双方理解不一致。
	if e.Output != nil && e.Type != AgentRuntimeEventCompleted {
		return fmt.Errorf("only completed events may carry output")
	}

	// 视觉分析同样只属于 vision_analysis 事件，不能让 delta 之类的事件
	// 夹带一份分析结果绕开模式与请求级校验。
	if e.VisionAnalysis != nil && e.Type != AgentRuntimeEventVisionAnalysis {
		return fmt.Errorf("only vision_analysis events may carry analysis")
	}

	// 来源字段与视觉分析同生共死：单独挂在别的事件上同样说明双方理解不一致。
	if e.VisionSource != nil && e.Type != AgentRuntimeEventVisionAnalysis {
		return fmt.Errorf(
			"only vision_analysis events may carry source fields",
		)
	}

	// 轻量步骤同样只属于 step 事件，不能让 delta 之类的事件夹带一份步骤。
	if e.Step != nil && e.Type != AgentRuntimeEventStep {
		return fmt.Errorf("only step events may carry a step")
	}

	return nil
}

// ValidateForMode 按原始请求模式校验事件，拒绝模式与输出不匹配的响应。
//
// main 的回答文本只由 delta 累积（双路径新主线的正文放在 main_result 里，
// 由 ValidateForRequest 按选择进一步约束）；side 的 completed 必须没有
// output；review_generate 与 review_evaluate 的 completed 必须分别带出题
// 结构和评价结构。Go 保存隐藏内容之前必须先过这一关，不能只做宽松解码。
func (e AgentRuntimeEvent) ValidateForMode(mode AgentRunMode) error {
	if err := e.Validate(); err != nil {
		return err
	}

	// 初次读图的进度与视觉事件、以及双路径轻量步骤，只允许出现在主线运行里；
	// 它们是否真的对应一次带图/双路径请求，由 ValidateForRequest 继续判断。
	if mode != AgentRunModeMain {
		if e.Type == AgentRuntimeEventVisionAnalysis {
			return fmt.Errorf(
				"vision_analysis events are only allowed in main mode",
			)
		}

		if e.Type == AgentRuntimeEventStep {
			return fmt.Errorf(
				"step events are only allowed in main mode",
			)
		}

		if e.Type == AgentRuntimeEventProgress &&
			e.Stage == AgentProgressStageAnalyzingImages {
			return fmt.Errorf(
				"analyzing_images progress is only allowed in main mode",
			)
		}
	}

	if e.Type != AgentRuntimeEventCompleted {
		return nil
	}

	if isReviewMode(mode) {
		expected := AgentRuntimeEventOutputReviewGeneration
		if mode == AgentRunModeReviewEvaluate {
			expected = AgentRuntimeEventOutputReviewEvaluation
		}

		if e.Output == nil {
			return fmt.Errorf("review completed event requires output")
		}

		if e.Output.Kind != expected {
			return fmt.Errorf("completed output does not match run mode")
		}

		return nil
	}

	if mode == AgentRunModeSide {
		if e.Output != nil {
			return fmt.Errorf(
				"side completed event must not include output",
			)
		}

		return nil
	}

	// 主线只接受主结果载荷；出题/评价结构出现在主线上一律拒绝。
	if e.Output != nil &&
		e.Output.Kind != AgentRuntimeEventOutputMainResult {
		return fmt.Errorf("main completed event output kind is invalid")
	}

	return nil
}

// ValidateForRequest 按原始请求校验事件，拒绝与请求不一致的视觉结果。
//
// 在模式校验之外继续要求：事件与请求同属一个逻辑请求、请求确实携带图片，
// 并且分析结果与请求图片逐项一致；请求带澄清上下文时，视觉结果不得再是
// 待澄清——那是把已经问过的问题再问一遍，属于协议错误。
//
// 比较必须按序逐项进行：只比较集合会让换序、换图或 ordinal 漂移悄悄通过。
func (e AgentRuntimeEvent) ValidateForRequest(
	request AgentRuntimeRequest,
) error {
	if err := e.ValidateForMode(request.Mode); err != nil {
		return err
	}

	if e.RequestID != request.RequestID {
		return fmt.Errorf("event request_id does not match the request")
	}

	switch e.Type {
	case AgentRuntimeEventVisionAnalysis:
		if err := requireRequestImages(request); err != nil {
			return err
		}

		// 澄清继续运行不允许二次澄清：这条请求已经把原问题、原分析与用户回答
		// 一次带全，再返回 needs_clarification 说明模型要重问一遍已经问过的
		// 东西。Python 的转换逻辑保留为第一层防线，这里是独立的失败关闭边界：
		// 不依赖对端实现，也绝不让第二条澄清落库。
		if request.ClarificationContext != nil &&
			e.VisionAnalysis.Status == AgentVisionStatusNeedsClarification {
			return fmt.Errorf(
				"clarification continuation must not request clarification again",
			)
		}

		return requireAnalysisMatchesRequest(
			*e.VisionAnalysis,
			request.Images,
		)

	case AgentRuntimeEventProgress:
		if e.Stage == AgentProgressStageAnalyzingImages {
			return requireRequestImages(request)
		}

	case AgentRuntimeEventStep:
		// 轻量步骤只属于明确选择双路径的主线运行：legacy 主线、旁路与复习
		// 都不接新主线载荷，避免旧运行被误标成新引擎产出的轨迹。
		if !request.isDualPath() {
			return fmt.Errorf(
				"step events are only allowed in dual_path main runs",
			)
		}

	case AgentRuntimeEventCompleted:
		if e.Output == nil {
			// 受限例外：图片三态非充分结论的视觉提前完成**不含**主结果载荷
			// （零下游调用、零答案）。单帧结构层不强制 main_result；"只有已
			// 收到匹配的非充分视觉结果才允许空收尾"由客户端完整流状态机判定。
			return nil
		}

		if e.Output.Kind != AgentRuntimeEventOutputMainResult {
			// 主线 legacy 不应带任何结构化输出。
			if !isReviewMode(request.Mode) {
				return fmt.Errorf(
					"completed output is not allowed for this request",
				)
			}

			return nil
		}

		if !request.isDualPath() {
			return fmt.Errorf(
				"main_result output requires a dual_path request",
			)
		}

		return requireMainResultMatchesRequest(
			*e.Output.MainResult,
			request,
		)
	}

	return nil
}

// requireMainResultMatchesRequest 核对主结果载荷与原始请求的身份、选择、
// 回答模式与来源镜像。
//
// 运行编号、回答模式与来源运行必须与请求一致：结果不得改指别的运行、
// 更不得重新指定或清空通用继续的来源。
func requireMainResultMatchesRequest(
	result AgentRuntimeMainResultOutput,
	request AgentRuntimeRequest,
) error {
	if result.RunID != request.RunID {
		return fmt.Errorf(
			"main_result run_id does not match the request",
		)
	}

	if result.AnswerMode != request.answerModeOrDefault() {
		return fmt.Errorf(
			"main_result answer_mode does not match the request",
		)
	}

	context := request.ContinuationContext
	if context == nil {
		if result.SourceRunID != nil {
			return fmt.Errorf(
				"main_result source_run_id must be absent without a source run",
			)
		}

		return nil
	}

	if result.SourceRunID == nil ||
		*result.SourceRunID != context.SourceRunID {
		return fmt.Errorf(
			"main_result source_run_id must repeat the continuation source",
		)
	}

	return nil
}

// MarshalJSON 只输出当前事件类型允许的字段，避免变体字段串线。
func (e AgentRuntimeEvent) MarshalJSON() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}

	switch e.Type {
	case AgentRuntimeEventProgress:
		return json.Marshal(struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Stage     AgentProgressStage    `json:"stage"`
		}{e.Type, e.RequestID, e.Stage})

	case AgentRuntimeEventDelta:
		return json.Marshal(struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Content   string                `json:"content"`
		}{e.Type, e.RequestID, e.Content})

	case AgentRuntimeEventNotice:
		return json.Marshal(struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Code      string                `json:"code"`
		}{e.Type, e.RequestID, e.Code})

	case AgentRuntimeEventCompleted:
		// output 为空时完全不出现，main/side 的黄金事件保持原样。
		//
		// 编码口径必须与 Python 端一致：主结果载荷内部已经用
		// marshalWithoutHTMLEscape 关掉 HTML 转义，若这里再用 json.Marshal
		// 包一层，标准库会把返回的字节**重新转义**一遍（< > & 变成
		// < 之类），一份通过字符上限的合法正文会在封装后膨胀到超出
		// 单帧字节上限。因此主线结果与轻量步骤都走同一份最小转义口径。
		if e.Output != nil &&
			e.Output.Kind == AgentRuntimeEventOutputMainResult {
			return marshalWithoutHTMLEscape(struct {
				Type      AgentRuntimeEventType    `json:"type"`
				RequestID string                   `json:"request_id"`
				Output    *AgentRuntimeEventOutput `json:"output,omitempty"`
			}{e.Type, e.RequestID, e.Output})
		}

		return json.Marshal(struct {
			Type      AgentRuntimeEventType    `json:"type"`
			RequestID string                   `json:"request_id"`
			Output    *AgentRuntimeEventOutput `json:"output,omitempty"`
		}{e.Type, e.RequestID, e.Output})

	case AgentRuntimeEventError:
		return json.Marshal(struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Code      string                `json:"code"`
			Message   string                `json:"message"`
			Retryable bool                  `json:"retryable"`
		}{e.Type, e.RequestID, e.Code, e.Message, e.Retryable})

	case AgentRuntimeEventHeartbeat:
		return json.Marshal(struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
		}{e.Type, e.RequestID})

	case AgentRuntimeEventStep:
		// 步骤统一走最小转义口径（与 Python 端一致），并平铺在事件顶层：
		// 两端在这里必须逐字段同形同序，跨语言黄金字节才成立。
		return marshalWithoutHTMLEscape(struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Step      *AgentRuntimeStep     `json:"step"`
		}{e.Type, e.RequestID, e.Step})

	case AgentRuntimeEventVisionAnalysis:
		// 来源字段平铺在事件顶层，不套一层 source 对象：Python 端的事件
		// 模型与 Go 端在这里必须逐字段同形同序，跨语言黄金字节才成立。
		return marshalWithoutHTMLEscape(struct {
			Type                     AgentRuntimeEventType       `json:"type"`
			RequestID                string                      `json:"request_id"`
			Analysis                 *AgentRuntimeVisionAnalysis `json:"analysis"`
			ModelName                string                      `json:"model_name"`
			PromptVersion            string                      `json:"prompt_version"`
			PersistenceSchemaVersion string                      `json:"persistence_schema_version"`
			Repaired                 bool                        `json:"repaired"`
		}{
			e.Type,
			e.RequestID,
			e.VisionAnalysis,
			e.VisionSource.ModelName,
			e.VisionSource.PromptVersion,
			e.VisionSource.PersistenceSchemaVersion,
			e.VisionSource.Repaired,
		})
	}

	return nil, fmt.Errorf("event type is invalid")
}

// DecodeEvent 严格解码并校验一条 Runtime NDJSON 事件。
func DecodeEvent(data []byte) (AgentRuntimeEvent, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		return AgentRuntimeEvent{}, fmt.Errorf("invalid event JSON: %w", err)
	}

	rawType, ok := envelope["type"]
	if !ok {
		return AgentRuntimeEvent{}, fmt.Errorf("event type is required")
	}

	var eventType AgentRuntimeEventType
	if err := json.Unmarshal(rawType, &eventType); err != nil {
		return AgentRuntimeEvent{}, fmt.Errorf("event type is invalid")
	}

	switch eventType {
	case AgentRuntimeEventProgress:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Stage     AgentProgressStage    `json:"stage"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}
		return newProgressEvent(payload.RequestID, payload.Stage)

	case AgentRuntimeEventDelta:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Content   string                `json:"content"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}
		return newDeltaEvent(payload.RequestID, payload.Content)

	case AgentRuntimeEventNotice:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Code      string                `json:"code"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}
		return newNoticeEvent(payload.RequestID, payload.Code)

	case AgentRuntimeEventCompleted:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Output    json.RawMessage       `json:"output"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}

		output, err := decodeAgentRuntimeEventOutput(payload.Output)
		if err != nil {
			return AgentRuntimeEvent{}, err
		}

		return newCompletedEvent(payload.RequestID, output)

	case AgentRuntimeEventError:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Code      string                `json:"code"`
			Message   string                `json:"message"`
			Retryable *bool                 `json:"retryable"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}
		if payload.Retryable == nil {
			return AgentRuntimeEvent{}, fmt.Errorf("error.retryable is required")
		}
		return newErrorEvent(
			payload.RequestID,
			payload.Code,
			payload.Message,
			*payload.Retryable,
		)

	case AgentRuntimeEventStep:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Step      *AgentRuntimeStep     `json:"step"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}
		return newStepEvent(payload.RequestID, payload.Step)

	case AgentRuntimeEventHeartbeat:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}
		return newHeartbeatEvent(payload.RequestID)

	case AgentRuntimeEventVisionAnalysis:
		var payload struct {
			Type      AgentRuntimeEventType `json:"type"`
			RequestID string                `json:"request_id"`
			Analysis  json.RawMessage       `json:"analysis"`

			ModelName string `json:"model_name"`

			PromptVersion string `json:"prompt_version"`

			PersistenceSchemaVersion string `json:"persistence_schema_version"`

			// 指针接收：repaired 必须显式出现，不能用缺省 false
			// 掩盖一条 1.2 时期的老事件。
			Repaired *bool `json:"repaired"`
		}
		if err := decodeStrictJSON(data, &payload); err != nil {
			return AgentRuntimeEvent{}, err
		}

		if payload.Repaired == nil {
			return AgentRuntimeEvent{}, fmt.Errorf(
				"vision_analysis.repaired is required",
			)
		}

		analysis, err := decodeVisionAnalysis(payload.Analysis)
		if err != nil {
			return AgentRuntimeEvent{}, err
		}

		return newVisionAnalysisEvent(
			payload.RequestID,
			analysis,
			AgentRuntimeVisionSource{
				ModelName:                payload.ModelName,
				PromptVersion:            payload.PromptVersion,
				PersistenceSchemaVersion: payload.PersistenceSchemaVersion,
				Repaired:                 *payload.Repaired,
			},
		)

	default:
		return AgentRuntimeEvent{}, fmt.Errorf("event type is invalid")
	}
}

func newVisionAnalysisEvent(
	requestID string,
	analysis *AgentRuntimeVisionAnalysis,
	source AgentRuntimeVisionSource,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:           AgentRuntimeEventVisionAnalysis,
		RequestID:      requestID,
		VisionAnalysis: analysis,
		VisionSource:   &source,
	}
	return event, event.Validate()
}

// decodeVisionAnalysis 严格解析 vision_analysis 的 analysis 字段。
//
// 解码前先用原始载荷做一次粗筛：结构化视觉分析是本协议里唯一可能夹带大段
// 模型输出的结构，先按粗筛上限拒绝明显超限的载荷，避免在超长输入上做完整
// 解码；精确的 64 KiB 边界仍由解码后的紧凑 JSON 复核。
func decodeVisionAnalysis(
	raw json.RawMessage,
) (*AgentRuntimeVisionAnalysis, error) {
	trimmed := bytes.TrimSpace(raw)

	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("vision_analysis requires analysis")
	}

	if len(trimmed) > maxVisionAnalysisEnvelopeBytes {
		return nil, fmt.Errorf("vision_analysis payload exceeds size limit")
	}

	var analysis AgentRuntimeVisionAnalysis
	if err := decodeStrictJSON(trimmed, &analysis); err != nil {
		return nil, err
	}

	if err := analysis.Validate(); err != nil {
		return nil, err
	}

	return &analysis, nil
}

func newProgressEvent(
	requestID string,
	stage AgentProgressStage,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventProgress,
		RequestID: requestID,
		Stage:     stage,
	}
	return event, event.Validate()
}

func newDeltaEvent(
	requestID string,
	content string,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventDelta,
		RequestID: requestID,
		Content:   content,
	}
	return event, event.Validate()
}

func newNoticeEvent(
	requestID string,
	code string,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventNotice,
		RequestID: requestID,
		Code:      code,
	}
	return event, event.Validate()
}

func newCompletedEvent(
	requestID string,
	output *AgentRuntimeEventOutput,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventCompleted,
		RequestID: requestID,
		Output:    output,
	}
	return event, event.Validate()
}

// decodeAgentRuntimeEventOutput 严格解析 completed.output。
//
// 出题结构与评价结构的字段名互不相交，且都拒绝未知字段，所以一个对象最多
// 只能通过其中一种；两种都不过就说明输出既不是出题结构也不是评价结构。
// output 缺失或显式 null 表示没有结构化输出，交给 ValidateForMode 按模式判断。
func decodeAgentRuntimeEventOutput(
	raw json.RawMessage,
) (*AgentRuntimeEventOutput, error) {
	if len(bytes.TrimSpace(raw)) == 0 ||
		bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}

	var generation AgentRuntimeReviewGenerationOutput
	if err := decodeStrictJSON(raw, &generation); err == nil &&
		generation.Validate() == nil {
		return &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputReviewGeneration,
			Generation: &generation,
		}, nil
	}

	var evaluation AgentRuntimeReviewEvaluationOutput
	if err := decodeStrictJSON(raw, &evaluation); err == nil &&
		evaluation.Validate() == nil {
		return &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputReviewEvaluation,
			Evaluation: &evaluation,
		}, nil
	}

	var mainResult AgentRuntimeMainResultOutput
	if err := decodeStrictJSON(raw, &mainResult); err == nil &&
		mainResult.Validate() == nil {
		return &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputMainResult,
			MainResult: &mainResult,
		}, nil
	}

	return nil, fmt.Errorf("completed output is invalid")
}

// isAgentRunMode 判断运行模式是否在协议白名单内。
func isAgentRunMode(mode AgentRunMode) bool {
	switch mode {
	case AgentRunModeMain,
		AgentRunModeSide,
		AgentRunModeReviewGenerate,
		AgentRunModeReviewEvaluate:
		return true
	default:
		return false
	}
}

// isReviewMode 判断模式是否属于复习子 Agent。
func isReviewMode(mode AgentRunMode) bool {
	return mode == AgentRunModeReviewGenerate ||
		mode == AgentRunModeReviewEvaluate
}

// isReviewDifficulty 判断难度是否在复习题目的取值范围内。
func isReviewDifficulty(difficulty AgentRuntimeReviewDifficulty) bool {
	switch difficulty {
	case AgentRuntimeReviewDifficultyBasic,
		AgentRuntimeReviewDifficultyMedium,
		AgentRuntimeReviewDifficultyAdvanced:
		return true
	default:
		return false
	}
}

// isReviewResult 判断结论是否在复习题目的取值范围内。
func isReviewResult(result AgentRuntimeReviewResult) bool {
	switch result {
	case AgentRuntimeReviewResultPassed,
		AgentRuntimeReviewResultPartial,
		AgentRuntimeReviewResultFailed:
		return true
	default:
		return false
	}
}

// isGradingRules 判断评分规则是否是 JSON 对象。
//
// json.Unmarshal 会把 null 解成空映射且不报错，所以额外拒绝空结果。
func isGradingRules(rules json.RawMessage) bool {
	var object map[string]any
	if err := json.Unmarshal(rules, &object); err != nil {
		return false
	}

	return object != nil
}

// isValidReviewOutputText 校验隐藏输出文本非空、是合法 UTF-8 且不超字符上限。
func isValidReviewOutputText(
	value string,
	maxLength int,
) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}

	return isValidReviewOutputNote(value, maxLength)
}

// isValidReviewOutputNote 校验可以为空的隐藏说明文本。
func isValidReviewOutputNote(
	value string,
	maxLength int,
) bool {
	if !utf8.ValidString(value) {
		return false
	}

	return utf8.RuneCountInString(value) <= maxLength
}

func newErrorEvent(
	requestID string,
	code string,
	message string,
	retryable bool,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventError,
		RequestID: requestID,
		Code:      code,
		Message:   message,
		Retryable: retryable,
	}
	return event, event.Validate()
}

func newHeartbeatEvent(
	requestID string,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventHeartbeat,
		RequestID: requestID,
	}
	return event, event.Validate()
}

func newStepEvent(
	requestID string,
	step *AgentRuntimeStep,
) (AgentRuntimeEvent, error) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventStep,
		RequestID: requestID,
		Step:      step,
	}
	return event, event.Validate()
}

func decodeStrictJSON(
	data []byte,
	target any,
) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("JSON must contain one value")
		}

		return fmt.Errorf("invalid trailing JSON: %w", err)
	}

	return nil
}

func validateRequestID(
	requestID string,
) error {
	if strings.TrimSpace(requestID) != requestID ||
		requestID == "" ||
		utf8.RuneCountInString(requestID) > MaxAgentRequestIDLength {
		return fmt.Errorf("request_id is invalid")
	}

	return nil
}

func isProgressStage(
	stage AgentProgressStage,
) bool {
	switch stage {
	case AgentProgressStageLoadingContext,
		AgentProgressStagePlanning,
		AgentProgressStageRetrievingKnowledge,
		AgentProgressStageModelingProblem,
		AgentProgressStageCalculating,
		AgentProgressStageGeneratingAnswer,
		AgentProgressStageVerifyingAnswer,
		AgentProgressStageRevisingAnswer,
		AgentProgressStageRenderingAnswer,
		AgentProgressStageAnalyzingImages:
		return true
	default:
		return false
	}
}

func isSafeErrorCode(
	code string,
) bool {
	if len(code) == 0 || len(code) > 100 {
		return false
	}

	for index, value := range code {
		if index == 0 {
			if value < 'a' || value > 'z' {
				return false
			}
			continue
		}

		if value != '_' &&
			(value < 'a' || value > 'z') &&
			(value < '0' || value > '9') {
			return false
		}
	}

	return true
}

func isUUID(
	value string,
) bool {
	if len(value) != 36 {
		return false
	}

	for _, position := range []int{8, 13, 18, 23} {
		if value[position] != '-' {
			return false
		}
	}

	compact := value[:8] +
		value[9:13] +
		value[14:18] +
		value[19:23] +
		value[24:]

	_, err := hex.DecodeString(compact)
	return err == nil
}

// isCanonicalUUID 判断是否是 36 位规范小写 UUID 文本。
//
// 不复用 isUUID：那个函数经 hex.DecodeString 接受大写。图片编号必须逐字节
// 比较，不能让大小写差异形成重复绕过，所以这里额外要求全小写十六进制。
func isCanonicalUUID(
	value string,
) bool {
	if !isUUID(value) {
		return false
	}

	for index := 0; index < len(value); index++ {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}

		if !isLowerHexDigit(value[index]) {
			return false
		}
	}

	return true
}

// isLowerHexDigit 判断单个字节是否是小写十六进制字符。
func isLowerHexDigit(
	character byte,
) bool {
	return (character >= '0' && character <= '9') ||
		(character >= 'a' && character <= 'f')
}

// isLowerHexDigest 判断是否恰好 64 位小写十六进制文本。
func isLowerHexDigest(
	value string,
) bool {
	if len(value) != 64 {
		return false
	}

	for index := 0; index < len(value); index++ {
		if !isLowerHexDigit(value[index]) {
			return false
		}
	}

	return true
}

// isFiniteNumber 拒绝 NaN 与正负无穷，避免两端对同一数值得出不同结论。
//
// NaN 与所有阈值比较都是假，只做范围比较会把它当成合法值放过去。
func isFiniteNumber(
	value float64,
) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// isValidVisionConfidence 校验置信度是 0～1 之间的有限值。
func isValidVisionConfidence(
	value float64,
) bool {
	if !isFiniteNumber(value) {
		return false
	}

	return value >= 0 && value <= 1
}

// isValidInternalFetchURL 校验短期内部读取地址的形状，不发起任何网络访问。
//
// 只检查协议、主机、用户信息和 fragment，允许签名 query，也不要求地址可达：
// Python 不会下载或跟随这个地址，Go 侧同样只做形状校验。
func isValidInternalFetchURL(
	value string,
) bool {
	if value == "" ||
		len([]byte(value)) > MaxRuntimeImageFetchURLLength {
		return false
	}

	for _, character := range value {
		if unicode.IsSpace(character) ||
			character < ' ' ||
			character == 0x7f {
			return false
		}
	}

	if strings.Contains(value, "#") {
		return false
	}

	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}

	if parsed.Host == "" {
		return false
	}

	// net/url 把用户信息拆进 User，主机名里不会留下 @，所以必须单独判断。
	return parsed.User == nil
}

// isValidVisionText 校验结构化视觉文本非空、是合法 UTF-8 且不超字符上限。
func isValidVisionText(
	value string,
	maxLength int,
) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}

	return isValidVisionOptionalText(value, maxLength)
}

// isValidVisionOptionalText 校验可以为空、但不能是纯空白的结构化文本。
func isValidVisionOptionalText(
	value string,
	maxLength int,
) bool {
	if value != "" && strings.TrimSpace(value) == "" {
		return false
	}

	return isValidReviewOutputNote(value, maxLength)
}

// isValidVisionSourceVersion 校验来源版本字段的规范化取值。
//
// 必须是已规范化的短标识符：等于自身 TrimSpace 的结果（因此带首尾空白或
// 纯空白都被拒绝）、合法 UTF-8、按 Unicode 字符数不超过上限。
func isValidVisionSourceVersion(value string) bool {
	if value == "" || value != strings.TrimSpace(value) {
		return false
	}

	if !utf8.ValidString(value) {
		return false
	}

	return utf8.RuneCountInString(value) <= MaxVisionSourceVersionLength
}

// isAgentVisionStatus 判断读图结论是否在协议白名单内。
func isAgentVisionStatus(
	status AgentVisionStatus,
) bool {
	switch status {
	case AgentVisionStatusSufficient,
		AgentVisionStatusNeedsClarification,
		AgentVisionStatusNeedsReupload:
		return true
	default:
		return false
	}
}

// isAgentVisionEvidenceSource 判断证据来源是否在协议白名单内。
func isAgentVisionEvidenceSource(
	source AgentVisionEvidenceSource,
) bool {
	switch source {
	case AgentVisionEvidenceSourceExplicitText,
		AgentVisionEvidenceSourceExplicitMarker,
		AgentVisionEvidenceSourceVisualLayout:
		return true
	default:
		return false
	}
}

// isAgentVisionQualityIssue 判断质量问题代码是否在协议白名单内。
func isAgentVisionQualityIssue(
	issue AgentVisionQualityIssue,
) bool {
	switch issue {
	case AgentVisionQualityIssueBlur,
		AgentVisionQualityIssueCropped,
		AgentVisionQualityIssueOccluded,
		AgentVisionQualityIssueGlare,
		AgentVisionQualityIssueRotated,
		AgentVisionQualityIssueLowContrast,
		AgentVisionQualityIssueIncompletePage,
		AgentVisionQualityIssueOther:
		return true
	default:
		return false
	}
}

// isRuntimeImageMimeType 判断图片媒体类型是否在协议白名单内。
func isRuntimeImageMimeType(
	mimeType AgentRuntimeImageMimeType,
) bool {
	switch mimeType {
	case AgentRuntimeImageMimeTypeJPEG,
		AgentRuntimeImageMimeTypePNG,
		AgentRuntimeImageMimeTypeWebP:
		return true
	default:
		return false
	}
}

// validateKnownImageReferences 校验引用列表去重且全部来自本次分析图片。
func validateKnownImageReferences(
	imageIDs []string,
	known map[string]struct{},
) error {
	for position, imageID := range imageIDs {
		if _, ok := known[imageID]; !ok {
			return fmt.Errorf(
				"referenced image id must belong to this analysis",
			)
		}

		for _, earlier := range imageIDs[:position] {
			if earlier == imageID {
				return fmt.Errorf("referenced image id cannot repeat")
			}
		}
	}

	return nil
}

// containsString 判断列表里是否出现过指定文本。
func containsString(
	values []string,
	target string,
) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}

	return false
}

// requireRequestImages 限定视觉进度与视觉事件只用于携带图片的主线请求。
func requireRequestImages(
	request AgentRuntimeRequest,
) error {
	if len(request.Images) == 0 {
		return fmt.Errorf(
			"vision progress and events require a request with images",
		)
	}

	return nil
}

// requireAnalysisMatchesRequest 逐项按序比较分析结果与原始请求图片。
//
// 编号、ordinal 与顺序必须完全一致：只比较集合或只比较编号会放过换序与
// ordinal 漂移。
func requireAnalysisMatchesRequest(
	analysis AgentRuntimeVisionAnalysis,
	images []AgentRuntimeImage,
) error {
	if len(analysis.Images) != len(images) {
		return fmt.Errorf("analysis image count does not match the request")
	}

	for index, expected := range images {
		actual := analysis.Images[index]

		if actual.ID != expected.ID || actual.Ordinal != expected.Ordinal {
			return fmt.Errorf("analysis image does not match the request")
		}
	}

	return nil
}

// nonNilSlice 把空切片换成非 nil 空切片，让空数组编码成 [] 而不是 null。
//
// Python 侧的空元组序列化成 []，Go 必须给出同样的结果，否则两端的紧凑
// JSON 大小和字节形状会对不上。
func nonNilSlice[T any](
	values []T,
) []T {
	if values == nil {
		return []T{}
	}

	return values
}

// marshalWithoutHTMLEscape 用与 Python 相同的最小转义规则编码 JSON。
//
// Python 的 json.dumps 不转义 < > &，Go 默认会转义；两侧必须用同一份紧凑
// 字节口径比较视觉分析的大小，所以这里关掉 HTML 转义，并去掉 Encoder 追加
// 的换行。U+2028 与 U+2029 除外：Go 无论如何都会转义它们，夹具因此只用
// ASCII 文本，避免两种 JSON 实现的转义差异形成伪边界。
func marshalWithoutHTMLEscape(
	value any,
) ([]byte, error) {
	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(value); err != nil {
		return nil, err
	}

	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}
