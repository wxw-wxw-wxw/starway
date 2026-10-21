package service

import (
	"bytes"         // 编码公开 SSE 载荷时复用同一处缓冲，避免二次序列化。
	"context"       // 传递流式请求取消信号，并创建独立的终态清理上下文。
	"encoding/hex"  // 把原始内容摘要转成小写十六进制，交给 Runtime 校验。
	"encoding/json" // 重新编码视觉分析，并把仓储行还原成复用候选。
	"errors"        // 识别 Runtime 错误、调用取消和终态竞争。
	"fmt"           // 包装不会泄露第三方响应正文的业务错误。
	"strings"       // 聚合回答片段并限制完整回答大小。
	"time"          // 计算运行截止时间、pending 过期和终态时间。
	"unicode/utf8"  // 按字符数校验聚合回答长度。

	"github.com/jackc/pgx/v5/pgconn" // 按 SQLSTATE 分类步骤存储故障。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 调用并校验 Python Runtime 流。
	"github.com/wxw-wxw-wxw/starway/internal/cache"        // 主线回答提交后失效近期历史缓存。
	"github.com/wxw-wxw-wxw/starway/internal/config"       // 读取运行超时和清理配置。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 使用 AgentRun 和消息状态模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 执行授权查询和原子终态写入。
	"github.com/wxw-wxw-wxw/starway/internal/storage"      // 复用生产对象存储的内部读取签名能力。
)

const (
	mainRuntimeHistoryTurnLimit = 10

	// visionClarificationSourceFingerprintLength 是来源分析指纹的固定字节数。
	//
	// 与仓储的 visionSourceFingerprintLength 是同一个事实：来源指纹就是一枚
	// 32 字节 SHA-256。服务层只判断它是不是一枚完整指纹，真正的重算与比较
	// 都在仓储里完成。
	visionClarificationSourceFingerprintLength = 32

	agentRunStreamErrorRuntimeUnavailable = "runtime_unavailable"

	agentRunStreamErrorRuntimeTimeout = "runtime_timeout"

	agentRunStreamErrorRuntimeProtocol = "runtime_protocol_error"

	agentRunStreamErrorAnswerTooLarge = "runtime_answer_too_large"

	agentRunStreamMessageRuntimeUnavailable = "AI 服务暂时不可用，请稍后重试"

	agentRunStreamMessageRuntimeTimeout = "AI 回答超时，请重试"

	agentRunStreamMessageRuntimeProtocol = "AI 服务返回了无效响应，请重试"

	agentRunStreamMessageAnswerTooLarge = "AI 回答超过长度限制，请重试"

	agentRunStreamErrorVisionPersistence = "vision_analysis_persistence_failed"

	agentRunStreamMessageVisionPersistence = "读图结果没能保存，请重试"
)

var (
	// ErrAgentRunNotStreamable 表示运行不是可启动的 pending main 运行。
	ErrAgentRunNotStreamable = errors.New(
		"agent run is not streamable",
	)

	// ErrAgentRunExpired 表示 pending 运行超过允许的启动时间。
	ErrAgentRunExpired = errors.New(
		"agent run expired",
	)

	// ErrAgentRuntimeUnavailable 表示 Runtime 当前不能被调用。
	ErrAgentRuntimeUnavailable = errors.New(
		"agent runtime unavailable",
	)

	// ErrAgentRunStreamEmitterRequired 表示流式服务必须接收事件回调。
	ErrAgentRunStreamEmitterRequired = errors.New(
		"agent run stream emitter is required",
	)

	// ErrAgentRunRuntimeContextInvalid 表示持久化上下文无法构造合法 Runtime 请求。
	ErrAgentRunRuntimeContextInvalid = errors.New(
		"agent runtime context invalid",
	)

	// ErrAgentRunObjectStorageUnavailable 表示图片内部读取地址签名失败。
	//
	// 底层签名错误会带上对象键或临时地址，一律不进入错误链，对外只报固定错误码；
	// 带图运行整体失败关闭，绝不退回"丢掉图片按纯文字重新提问"。
	ErrAgentRunObjectStorageUnavailable = errors.New(
		"agent run object storage unavailable",
	)

	// ErrVisionAnalysisPersistenceFailed 表示读图结果没能落库。
	//
	// 结构化结果不落库就绝不外发，也不能继续走回答流程把它当成普通提问；
	// 底层错误同样不进入错误链。
	ErrVisionAnalysisPersistenceFailed = errors.New(
		"vision analysis persistence failed",
	)
)

// AgentRunStreamEventType 表示发给上层 SSE（服务器发送事件）处理器的领域事件类型。
type AgentRunStreamEventType string

const (
	AgentRunStreamEventStarted   AgentRunStreamEventType = "started"
	AgentRunStreamEventProgress  AgentRunStreamEventType = "progress"
	AgentRunStreamEventDelta     AgentRunStreamEventType = "delta"
	AgentRunStreamEventNotice    AgentRunStreamEventType = "notice"
	AgentRunStreamEventCompleted AgentRunStreamEventType = "completed"
	AgentRunStreamEventError     AgentRunStreamEventType = "error"
	AgentRunStreamEventHeartbeat AgentRunStreamEventType = "heartbeat"

	// AgentRunStreamEventStep 是轻量步骤事件。
	//
	// 协议层早有 `step` 事件，但服务层此前没有对应分支：运行器一旦下发就会被
	// 当成协议错误。任务 15 把它接进来（序号、角色、阶段、行动、状态、耗时、
	// 固定错误码与证据引用），**不含**任何模型原文、签名地址或工具正文。
	AgentRunStreamEventStep AgentRunStreamEventType = "step"
)

// AgentRunStreamNoticeTrajectoryIncomplete 是"轨迹不完整"告警的固定 code：
// 复用既有 notice 通道，不新增事件类型，也不携带任何正文。
const AgentRunStreamNoticeTrajectoryIncomplete = "trajectory_incomplete"

// ErrAgentRunStepUnavailable 表示轻量步骤写入器未装配。
//
// 这是**装配缺陷**，不是"步骤库暂时写失败"：dual_path 的 step 事件必须失败关闭，
// 不能静默丢步骤后按成功报告。
var ErrAgentRunStepUnavailable = errors.New("agent run step writer unavailable")

// RunSelection 是**请求范围**的执行选择快照：在 `Start` 之前确定一次，
// 此后请求构造、结果验收、落库与发布全部读这一份快照，不再读取能力开关。
type RunSelection struct {
	// Selection 是本次运行的执行选择（legacy / dual_path）。
	Selection agentruntime.AgentExecutionSelection

	// AnswerMode 是本次运行**已持久化的**回答模式；legacy 运行没有该列，
	// 按协议缺省取 auto。
	AnswerMode string
}

// resolveRunSelection 按**持久化事实** + 当前能力开关确定本次执行选择。
//
//   - 持久化 NULL（未按新能力准入）⇒ legacy：历史运行**永不**因为开关后来打开
//     而升级成新路径；
//   - 持久化非 NULL ⇒ 必须走 dual_path；若当前能力不可用则**拒绝**，绝不静默
//     回落到 legacy 执行（回落会把新路径请求当旧路径跑，违背冻结语义）。
func (s *AgentRunStreamService) resolveRunSelection(
	userID string,
	persistedAnswerMode *string,
) (RunSelection, error) {
	if persistedAnswerMode == nil {
		return RunSelection{
			Selection:  agentruntime.AgentExecutionSelectionLegacy,
			AnswerMode: model.AnswerModeAuto,
		}, nil
	}

	if s.dualPathAdmission == nil || !s.dualPathAdmission.Enabled(userID) {
		return RunSelection{}, ErrDualPathUnavailable
	}

	return RunSelection{
		Selection:  agentruntime.AgentExecutionSelectionDualPath,
		AnswerMode: *persistedAnswerMode,
	}, nil
}

// WithDualPathAdmission 注入双路径能力开关（未注入即不可用，默认 legacy）。
func (s *AgentRunStreamService) WithDualPathAdmission(
	admission DualPathAdmission,
) *AgentRunStreamService {
	s.dualPathAdmission = admission
	return s
}

// ContinuationFactsProvider 提供通用补问的来源链事实与窗口核对能力。
//
// 由来源读取仓储实现：读取与核对都只读，权威判定仍在创建继续运行的写事务里。
type ContinuationFactsProvider interface {
	LoadContinuationSource(
		ctx context.Context,
		userID string,
		conversationID string,
		sourceRunID string,
		maxRefs int,
	) (*repository.ContinuationSourceFacts, error)

	VerifyContinuationWindow(
		ctx context.Context,
		userID string,
		conversationID string,
		beforeSequence int64,
		historyTurnLimit int,
		requiredMessageIDs []string,
	) error
}

// AgentRunMainFinalizer 原子完成一次双路径主线运行。
type AgentRunMainFinalizer interface {
	FinalizeMainRun(
		ctx context.Context,
		input repository.FinalizeMainRunInput,
	) (*model.AgentRun, error)
}

// ErrMainResultTooLarge 表示已经编码的最终公开载荷超过单帧字节预算。
var ErrMainResultTooLarge = errors.New("agent runtime main result too large")

// ErrMainResultPersistFailed 表示主结果**确定没能落库**（事务已确定回滚）。
//
// 它与"提交结果未知"严格区分：未知走 ErrAgentRunCommitOutcomeUnknown，不追加
// 任何终态；确定回滚才走这里，按可重试的固定失败收口，绝不永久停在 running。
var ErrMainResultPersistFailed = errors.New("agent runtime main result not persisted")

// maxMainResultFrameBytes 与协议侧单帧字节预算一致（512 KiB）。
//
// 限制对象是**已编码的 JSON 载荷**（与 Python 对编码后事件 JSON 的口径一致），
// 不是字符数：中文与多字节会放大实际字节，字符上限不等于字节上限。
const maxMainResultFrameBytes = 512 * 1024

// AgentRunStepWriter 写入轻量步骤（由仓储实现）。
//
// 服务侧声明窄接口，避免 service 直接依赖具体仓储类型。
type AgentRunStepWriter interface {
	AppendStep(ctx context.Context, step model.AgentRunStep) (model.AgentRunStep, bool, error)
}

// AgentRunStreamEvent 是业务层传给 SSE Handler（接口处理层）的统一事件。
type AgentRunStreamEvent struct {
	Type AgentRunStreamEventType

	RunID string

	RequestID string

	Stage agentruntime.AgentProgressStage

	Content string

	ErrorCode string

	ErrorMessage string

	NoticeCode string

	NoticeMessage string

	// VisionStatus、NextAction 与 Prompt 只在带图主线的 completed 事件上有值：
	// 读图结论状态、用户下一步动作，以及可以直接展示的安全提示（澄清问题或
	// 重传原因，只来自协议校验过的字段）。纯文字运行三者都为空，SSE 序列化时
	// 被省略，事件 JSON 与接入读图之前保持逐字节一致。
	VisionStatus string

	NextAction string

	Prompt string

	// ClarificationID 只在读图结论是 needs_clarification 的 completed 事件上有值：
	// 它是本次运行已经创建好的待处理澄清编号，客户端据此调用回答接口继续。
	// 纯文字、sufficient 与 needs_reupload 三者都为空，SSE 序列化时被省略，
	// completed 事件里不会出现空的 clarification_id。
	ClarificationID string

	Retryable bool

	// Step 只在 step 事件上有值：已持久化的轻量步骤事实。
	Step *model.AgentRunStep

	// MainResult 只在双路径 completed 事件上有值：正式公开的主结果投影。
	MainResult *AgentRunMainResultPayload

	// PreEncoded 是**已经编码并校验过**的最终公开载荷字节。
	//
	// 服务层在进入完成事务之前就把 dual_path 的 completed 载荷编好并校验字节
	// 上限，因此 handler 直接写出这串字节，不再二次 Marshal：被校验的字节
	// 就是被写出的字节。为空表示事件尚未编码（由 handler 按同一编码器编码）。
	PreEncoded []byte
}

// AgentRunMainResultPayload 是 completed 事件里正式公开的主结果投影。
//
// 只包含**允许公开**的事实：正文、结果类别、执行路径、升级事实、核查强度、
// 终止原因、来源运行、计量与版本，**以及**实时已知的候选身份与缺项列表。
//
// `candidate_generation` / `candidate_id` / `missing_information` 这三项**确实**
// 出现在载荷里（它们是实时已知的公开事实），只是**没有持久化列**——因此
// **历史投影**保持未知，实时与历史的口径差异只体现在"历史读不到"，而不是
// "实时不发布"。
type AgentRunMainResultPayload struct {
	// CandidateGeneration / CandidateID / MissingInformation 是**实时已知**的
	// 公开事实：智能体路径的答案必然带候选身份，通用补问必然带缺项列表。
	//
	// 它们没有持久化列，因此**只影响历史重放**（历史保持未知），
	// 不能据此把实时事实一起删掉。
	CandidateGeneration *int `json:"candidate_generation,omitempty"`

	CandidateID *string `json:"candidate_id,omitempty"`

	MissingInformation []string `json:"missing_information,omitempty"`

	ResultKind string `json:"result_kind"`

	ExecutionPath string `json:"execution_path"`

	UpgradedFromSimple bool `json:"upgraded_from_simple"`

	CheckStrength string `json:"check_strength,omitempty"`

	TerminationReason string `json:"termination_reason"`

	Body string `json:"body"`

	SourceRunID string `json:"source_run_id,omitempty"`

	SolverTurnsStarted *int `json:"solver_turns_started,omitempty"`

	ModelRequestsStarted *int `json:"model_requests_started,omitempty"`

	ToolCallsStarted *int `json:"tool_calls_started,omitempty"`

	VerificationTurnsStarted *int `json:"verification_turns_started,omitempty"`

	RevisionCount *int `json:"revision_count,omitempty"`

	ChargedTokens *int64 `json:"charged_tokens,omitempty"`

	UsageEstimated *bool `json:"usage_estimated,omitempty"`

	ConfigVersion string `json:"config_version,omitempty"`

	PromptVersion string `json:"prompt_version,omitempty"`

	SchemaVersion string `json:"schema_version,omitempty"`

	ProtocolVersion string `json:"protocol_version"`
}

// AgentRunSSEStepPayload 是 step 事件的公开 JSON 形状。
type AgentRunSSEStepPayload struct {
	Sequence int `json:"sequence"`

	Role string `json:"role"`

	Stage string `json:"stage"`

	Action string `json:"action,omitempty"`

	Status string `json:"status"`

	DurationMS *int `json:"duration_ms,omitempty"`

	Code string `json:"code,omitempty"`

	EvidenceRefs []string `json:"evidence_refs"`
}

// AgentRunSSEPayload 是**公开 SSE 载荷的唯一形状**（JSON 字段与线上契约一致）。
//
// 归属放在 service：handler 依赖 service（方向正确），service 不依赖 handler。
// 编码也只有一处，保证"校验的就是最终公开载荷"。
type AgentRunSSEPayload struct {
	RunID string `json:"run_id,omitempty"`

	RequestID string `json:"request_id,omitempty"`

	Stage string `json:"stage,omitempty"`

	Content string `json:"content,omitempty"`

	Code string `json:"code,omitempty"`

	Message string `json:"message,omitempty"`

	Retryable *bool `json:"retryable,omitempty"`

	VisionStatus string `json:"vision_status,omitempty"`

	NextAction string `json:"next_action,omitempty"`

	Prompt string `json:"prompt,omitempty"`

	ClarificationID string `json:"clarification_id,omitempty"`

	Step *AgentRunSSEStepPayload `json:"step,omitempty"`

	MainResult *AgentRunMainResultPayload `json:"main_result,omitempty"`
}

// EncodeAgentRunSSEPayload 把领域事件编成**最终公开载荷字节**。
//
// 编码只在这里发生一次：handler 直接写出这串字节，不再二次 Marshal。
// 关闭 HTML 转义（SetEscapeHTML(false)），与协议侧"不额外膨胀"的口径一致——
// 默认转义会把 & < > 写成 \u0026 等，白白放大帧字节。
func EncodeAgentRunSSEPayload(event AgentRunStreamEvent) ([]byte, error) {
	payload := BuildAgentRunSSEPayload(event)

	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		return nil, err
	}
	// json.Encoder 会补一个换行；帧格式由 handler 负责，这里去掉它。
	encoded := buffer.Bytes()
	if len(encoded) > 0 && encoded[len(encoded)-1] == '\n' {
		encoded = encoded[:len(encoded)-1]
	}
	return encoded, nil
}

// BuildAgentRunSSEPayload 把领域事件投影成公开载荷（导出给 handler 测试对照）。
func BuildAgentRunSSEPayload(event AgentRunStreamEvent) AgentRunSSEPayload {
	payload := AgentRunSSEPayload{
		RunID:           event.RunID,
		RequestID:       event.RequestID,
		Stage:           string(event.Stage),
		Content:         event.Content,
		VisionStatus:    event.VisionStatus,
		NextAction:      event.NextAction,
		Prompt:          event.Prompt,
		ClarificationID: event.ClarificationID,
		MainResult:      event.MainResult,
	}

	if event.Type == AgentRunStreamEventNotice {
		payload.Code = event.NoticeCode
		payload.Message = event.NoticeMessage
	} else {
		payload.Code = event.ErrorCode
		payload.Message = event.ErrorMessage
	}

	if event.Type == AgentRunStreamEventError {
		retryable := event.Retryable
		payload.Retryable = &retryable
	}

	if event.Step != nil {
		step := event.Step
		stepPayload := AgentRunSSEStepPayload{
			Sequence:     step.StepNo,
			Role:         step.Role,
			Stage:        step.Stage,
			Status:       step.Status,
			DurationMS:   step.DurationMS,
			EvidenceRefs: step.EvidenceRefs,
		}
		if step.Action != nil {
			stepPayload.Action = *step.Action
		}
		if step.Code != nil {
			stepPayload.Code = *step.Code
		}
		if stepPayload.EvidenceRefs == nil {
			stepPayload.EvidenceRefs = []string{}
		}
		payload.Step = &stepPayload
	}
	return payload
}

// ConversationPinDriftRecorder 持久化检测结果并限制提醒频率。
type ConversationPinDriftRecorder interface {
	RecordDriftAssessment(
		ctx context.Context,
		userID string,
		conversationID string,
		drift bool,
	) (bool, error)
}

// AgentRunStreamRepository 定义主回答编排所需的仓储能力。
type AgentRunStreamRepository interface {
	GetRuntimeContext(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.AgentRunRuntimeContext, error)

	Start(
		ctx context.Context,
		runID string,
		expectedVersion int,
		startedAt time.Time,
	) (*model.AgentRun, error)

	Complete(
		ctx context.Context,
		input repository.CompleteAgentRunInput,
	) (*model.AgentRun, error)

	Fail(
		ctx context.Context,
		input repository.FailAgentRunInput,
	) (*model.AgentRun, error)

	Cancel(
		ctx context.Context,
		input repository.CancelAgentRunInput,
	) (*model.AgentRun, error)
}

// AgentRunRuntimeClient 定义内部 Runtime 流式调用能力。
type AgentRunRuntimeClient interface {
	Available() bool

	Stream(
		ctx context.Context,
		request agentruntime.AgentRuntimeRequest,
		onEvent func(agentruntime.AgentRuntimeEvent) error,
	) error
}

// AgentRunVisionRepository 定义读图结果的持久化与复用候选读取能力。
//
// 与 AgentRunStreamRepository 分开：纯文字主线完全不需要它，装配时留空也不
// 影响既有行为；带图主线缺了它必须失败关闭。
type AgentRunVisionRepository interface {
	// LoadVisionAnalysisCandidate 读取当前运行可以直接复用的候选分析。
	// 没有候选不是错误，返回 (nil, nil)。
	LoadVisionAnalysisCandidate(
		ctx context.Context,
		query repository.VisionAnalysisCandidateQuery,
	) (*model.MessageVisionAnalysis, error)

	SaveMessageVisionAnalysis(
		ctx context.Context,
		input repository.SaveMessageVisionAnalysisInput,
	) (*repository.SaveMessageVisionAnalysisResult, error)
}

// AgentRunInternalImageSigner 定义内部读取地址的签名能力。
//
// 服务只依赖这个窄接口：对象存储客户端仍由生产装配创建并持有，服务层既不新建
// 第二套客户端，也不读取任何环境变量。
type AgentRunInternalImageSigner interface {
	PresignInternalRead(
		ctx context.Context,
		input storage.PresignInternalReadInput,
	) (string, error)
}

// AgentRunClarificationRepository 定义"完成原运行并创建待处理澄清"的原子能力。
//
// 与 AgentRunStreamRepository 分开：纯文字主线完全不需要它，装配时留空也不
// 影响既有行为；只有读图结论是 needs_clarification 的运行会用到它，缺了它
// 必须失败关闭，绝不能退化成"完成运行但没有澄清行"的半状态。
type AgentRunClarificationRepository interface {
	CompleteWithImageClarification(
		ctx context.Context,
		input repository.CompleteAgentRunWithImageClarificationInput,
	) (*repository.CompleteAgentRunWithImageClarificationResult, error)
}

// AgentRunVisionOptions 是读图链路的显式配置。
type AgentRunVisionOptions struct {
	// InternalReadTTL 是内部读取地址的有效期，必须为正。
	InternalReadTTL time.Duration
}

// AgentRunStreamDependencies 是主回答编排的可选依赖。
//
// 用具名字段取代原先含义不明的可变参数：调用点把缓存和读图依赖传串时编译器会
// 直接报错，而不是在运行期表现为缓存静默失效。零值下纯文字主线保持原行为。
type AgentRunStreamDependencies struct {
	ContextCache cache.ContextCache

	VisionRepository AgentRunVisionRepository

	// ClarificationRepository 提供 needs_clarification 结论的原子完成能力。
	ClarificationRepository AgentRunClarificationRepository

	InternalImageSigner AgentRunInternalImageSigner

	VisionOptions AgentRunVisionOptions

	// StepRepository 是轻量步骤写入器（可选装配；未装配时 dual_path 的 step
	// 事件固定失败关闭，绝不静默丢步骤）。
	StepRepository AgentRunStepWriter

	// DualPathAdmission 是双路径新能力的注入缝；默认 nil 表示未装配（不可用）。
	DualPathAdmission DualPathAdmission

	// MainRunFinalizer 原子完成双路径主线运行（可选装配；dual_path 收到主结果时
	// 未装配即固定失败关闭）。
	MainRunFinalizer AgentRunMainFinalizer

	// ContinuationFacts 提供通用补问来源链事实（可选装配；未装配时带来源的运行
	// 固定失败关闭，绝不回落成普通提问）。
	ContinuationFacts ContinuationFactsProvider
}

// AgentRunStreamService 负责主回答运行的状态编排和完整回答落库。
type AgentRunStreamService struct {
	repository AgentRunStreamRepository

	runtimeClient AgentRunRuntimeClient

	runtimeConfig config.AgentRuntimeConfig

	contextCache cache.ContextCache

	pinDriftRecorder ConversationPinDriftRecorder

	visionRepository AgentRunVisionRepository

	clarificationRepository AgentRunClarificationRepository

	internalImageSigner AgentRunInternalImageSigner

	// stepRepository 是轻量步骤写入器；未装配时 dual_path 的 step 事件固定失败关闭。
	stepRepository AgentRunStepWriter

	// dualPathAdmission 是双路径新能力开关；未装配即不可用。
	dualPathAdmission DualPathAdmission

	// mainRunFinalizer 原子完成双路径主线运行。
	mainRunFinalizer AgentRunMainFinalizer

	// continuationFacts 提供通用补问来源链事实。
	continuationFacts ContinuationFactsProvider

	visionOptions AgentRunVisionOptions

	now func() time.Time
}

// NewAgentRunStreamService 创建主回答流式编排服务。
//
// 依赖全部显式传入：上下文缓存与读图依赖放在一个具名结构里。带图运行时缺依赖
// 的处理不在构造期，而在真正要签名图片时失败关闭——纯文字主线不受影响。
func NewAgentRunStreamService(
	repository AgentRunStreamRepository,
	runtimeClient AgentRunRuntimeClient,
	runtimeConfig config.AgentRuntimeConfig,
	pinDriftRecorder ConversationPinDriftRecorder,
	dependencies AgentRunStreamDependencies,
) *AgentRunStreamService {
	return &AgentRunStreamService{
		repository:              repository,
		runtimeClient:           runtimeClient,
		runtimeConfig:           runtimeConfig,
		pinDriftRecorder:        pinDriftRecorder,
		contextCache:            dependencies.ContextCache,
		visionRepository:        dependencies.VisionRepository,
		clarificationRepository: dependencies.ClarificationRepository,
		internalImageSigner:     dependencies.InternalImageSigner,
		visionOptions:           dependencies.VisionOptions,
		stepRepository:          dependencies.StepRepository,
		dualPathAdmission:       dependencies.DualPathAdmission,
		mainRunFinalizer:        dependencies.MainRunFinalizer,
		continuationFacts:       dependencies.ContinuationFacts,
		now:                     time.Now,
	}
}

// Stream 启动并执行一条当前用户的主回答运行。
func (s *AgentRunStreamService) Stream(
	ctx context.Context,
	userID string,
	requestID string,
	emit func(AgentRunStreamEvent) error,
) error {
	if emit == nil {
		return ErrAgentRunStreamEmitterRequired
	}

	if s == nil || s.repository == nil || s.runtimeClient == nil {
		return ErrAgentRuntimeUnavailable
	}

	if !s.runtimeConfig.Enabled {
		return ErrAgentRuntimeUnavailable
	}

	if ctx == nil {
		return ErrAgentRunStreamEmitterRequired
	}

	requestID, err := normalizeAgentRequestID(requestID)
	if err != nil {
		return err
	}

	runtimeContext, err := s.repository.GetRuntimeContext(
		ctx,
		userID,
		requestID,
	)
	if err != nil {
		return err
	}

	if err := validateMainRuntimeContext(runtimeContext, userID, requestID); err != nil {
		return err
	}

	now := s.currentTime()
	if now.Before(runtimeContext.Turn.Run.CreatedAt) {
		now = runtimeContext.Turn.Run.CreatedAt
	}

	if s.runtimeConfig.PendingStartTTL <= 0 ||
		now.Sub(runtimeContext.Turn.Run.CreatedAt) >=
			s.runtimeConfig.PendingStartTTL {
		return ErrAgentRunExpired
	}

	// 图片描述符必须在第一次 emit 之前构造：签名失败要返回稳定 503，不能先发
	// started 再报错。纯文字运行不触碰签名器与视觉仓储。
	runtimeImages, fingerprintImages, err := s.buildAgentRunRuntimeImages(
		ctx,
		runtimeContext,
	)
	if err != nil {
		return err
	}

	// 澄清专用来源事实同样必须在第一次 emit 之前定型：三个字段来自已经提交
	// 的澄清行与来源分析行，缺回答、缺完整指纹都返回稳定错误，绝不带着半个
	// 来源去查候选或落库。普通带图运行在这里拿到 nil，后面的路径逐字不变。
	clarificationSource, err := visionClarificationSource(runtimeContext)
	if err != nil {
		return err
	}

	// 复用候选只在"直接重试父运行且本次带图"时才查：不递归沿重试链搜索，
	// 没有候选不是错误，版本不兼容也不是用户错误。
	reusableVisionAnalysis, err := s.loadReusableVisionCandidate(
		ctx,
		runtimeContext,
		fingerprintImages,
		clarificationSource,
	)
	if err != nil {
		return err
	}

	// 请求范围执行选择快照：在**第一次 emit 之前**（也就是 Start 之前）确定一次，
	// 此后不再读取能力开关。持久化 NULL 的旧运行保持 legacy；按新能力准入的
	// 运行必须走 dual_path，能力不可用时固定失败、不静默回落。
	runSelection, err := s.resolveRunSelection(
		runtimeContext.UserID,
		runtimeContext.Turn.Run.AnswerMode,
	)
	if err != nil {
		return err
	}

	// 通用补问继续：来源链事实 + 本次运行的权威用户消息构成 continuation_context。
	// 带来源的运行在装配缺失或窗口不足时**固定失败**，绝不回落成普通提问。
	var continuationContext *agentruntime.AgentRuntimeContinuationContext
	if sourceRunID := runtimeContext.Turn.Run.SourceRunID; sourceRunID != nil && *sourceRunID != "" {
		continuationContext, err = s.buildContinuationContext(
			ctx,
			runtimeContext,
			*sourceRunID,
		)
		if err != nil {
			return err
		}
	}

	if runSelection.Selection == agentruntime.AgentExecutionSelectionDualPath {
		// 双路径必需的完成依赖必须在**发出 Runtime 请求之前**预检：
		// 不能等模型真跑完才发现缺装配——那会白白消耗预算并把运行卡在 running。
		if s.mainRunFinalizer == nil || s.stepRepository == nil {
			return ErrAgentRuntimeUnavailable
		}
	}

	// 在第一次 emit 前完成 Runtime 请求构造和契约校验，保证普通 HTTP 错误仍可返回。
	runtimeRequest, err := buildMainRuntimeRequest(
		runtimeContext,
		&runtimeContext.Turn.Run,
		now,
		s.runtimeConfig.MainTotalTimeout,
		runtimeImages,
		reusableVisionAnalysis,
		runSelection,
		continuationContext,
	)
	if err != nil {
		return err
	}

	if !s.runtimeClient.Available() {
		return ErrAgentRuntimeUnavailable
	}

	started, err := s.repository.Start(
		ctx,
		runtimeContext.Turn.Run.ID,
		runtimeContext.Turn.Run.Version,
		now,
	)
	if errors.Is(err, repository.ErrAgentRunStateConflict) {
		return ErrAgentRunNotStreamable
	}
	if err != nil {
		return err
	}
	if err := emit(AgentRunStreamEvent{
		Type:      AgentRunStreamEventStarted,
		RunID:     started.ID,
		RequestID: requestID,
	}); err != nil {
		return s.cancelAfterFailure(
			started,
			runtimeContext,
			err,
		)
	}

	totalTimeout := s.runtimeConfig.MainTotalTimeout
	if totalTimeout <= 0 {
		totalTimeout = time.Nanosecond
	}
	runtimeCtx, cancelRuntime := context.WithTimeout(ctx, totalTimeout)
	defer cancelRuntime()

	var answer strings.Builder
	var callbackErr error
	var remoteError *agentruntime.RuntimeError

	// 回调内的所有写出都经过 streamEmit：写出/刷新失败会被**标记成因**，
	// 与模型协议失败彻底分开。否则一个客户端断开（写出失败）会被当成协议错误
	// 失败关闭，而一个协议错误又会被当成取消收口——两种归因都错。
	streamEmit := func(event AgentRunStreamEvent) error {
		if err := emit(event); err != nil {
			return &streamWriteFailureError{cause: err}
		}

		return nil
	}

	// 协议主结果：只在 dual_path 的 completed 事件上出现，收尾时才发布。
	var mainResult *agentruntime.AgentRuntimeMainResultOutput

	// 读图链路状态：hasImages 取自真正发出去的请求，保证屏障与 Runtime 看到
	// 的请求是同一个；visionPersisted 表示结构化结果已经落库。
	hasImages := len(runtimeRequest.Images) > 0
	visionPersisted := false
	visionStatus := ""
	visionPrompt := ""
	var visionErr error

	runtimeErr := s.runtimeClient.Stream(
		runtimeCtx,
		runtimeRequest,
		func(event agentruntime.AgentRuntimeEvent) error {
			switch event.Type {
			case agentruntime.AgentRuntimeEventProgress:
				callbackErr = streamEmit(AgentRunStreamEvent{
					Type:      AgentRunStreamEventProgress,
					RunID:     started.ID,
					RequestID: requestID,
					Stage:     event.Stage,
				})

			case agentruntime.AgentRuntimeEventDelta:
				// 服务层第二道闸门：带图运行在视觉结果落库之前收到回答增量，
				// 说明发送顺序有问题。回答一旦流给用户，后面再报"读图结果没
				// 保存"就已经晚了，所以这里必须立刻按协议错误终止，不能只
				// 依赖 Runtime 的发送顺序。
				if hasImages && !visionPersisted {
					callbackErr = agentruntime.ErrRuntimeEventOrder

					break
				}

				// 非充分结论之后 Runtime 不得再产出回答：客户端状态机已经挡过
				// 一次，这里再挡一次是为了保证"正文就是提示文本"没有例外——
				// 不能让一段回答被静默丢弃之后仍然按澄清问题收尾。
				if visionSettledStatus(visionStatus) {
					callbackErr = agentruntime.ErrRuntimeEventOrder

					break
				}

				if utf8.RuneCountInString(answer.String())+
					utf8.RuneCountInString(event.Content) >
					agentruntime.MaxMainAnswerLength {
					callbackErr = agentruntime.ErrRuntimeAnswerTooLarge
				} else {
					answer.WriteString(event.Content)
					callbackErr = streamEmit(AgentRunStreamEvent{
						Type:      AgentRunStreamEventDelta,
						RunID:     started.ID,
						RequestID: requestID,
						Content:   event.Content,
					})
				}

			case agentruntime.AgentRuntimeEventNotice:
				callbackErr = recordPinDriftAssessment(
					s.pinDriftRecorder,
					s.runtimeConfig,
					runtimeContext.UserID,
					runtimeRequest.Conversation.ID,
					requestID,
					event.Code,
					streamEmit,
				)

			case agentruntime.AgentRuntimeEventVisionAnalysis:
				// 客户端状态机已经挡住重复视觉与纯文字视觉事件，这里是第二层
				// 防御：任何不符合"带图且尚未处理视觉"的到达顺序都按协议错误
				// 终止，绝不写入第二条分析。
				if !hasImages || visionPersisted {
					callbackErr = agentruntime.ErrRuntimeEventOrder

					break
				}

				visionErr = s.persistVisionAnalysis(
					runtimeCtx,
					started,
					runtimeContext,
					runtimeRequest,
					fingerprintImages,
					clarificationSource,
					event,
				)
				if visionErr != nil {
					// 落库失败：停止外发并交给下面的读图失败分支，用独立
					// 持久化上下文结束运行。
					// 只有真正的没能落库才是持久化失败，它保持读图失败分支；
					// 协议非法的结果不同：它不改写持久化失败，而是走既有 Runtime
					// 协议错误路径失败关闭——不落库，也不创建第二条澄清。
					callbackErr = visionErr

					if !errors.Is(
						visionErr,
						ErrVisionAnalysisPersistenceFailed,
					) {
						visionErr = nil
					}

					break
				}

				visionPersisted = true
				visionStatus = string(event.VisionAnalysis.Status)
				visionPrompt = visionSafePrompt(*event.VisionAnalysis)

			case agentruntime.AgentRuntimeEventStep:
				// 轻量步骤只属于双路径主线：旁路与复习不接受 step 事件。
				if string(runtimeRequest.ExecutionSelection) !=
					string(agentruntime.AgentExecutionSelectionDualPath) {
					callbackErr = agentruntime.ErrRuntimeEventOrder

					break
				}
				callbackErr = s.appendRuntimeStep(runtimeCtx, started, requestID, event, streamEmit)

			case agentruntime.AgentRuntimeEventHeartbeat:
				callbackErr = streamEmit(AgentRunStreamEvent{
					Type:      AgentRunStreamEventHeartbeat,
					RunID:     started.ID,
					RequestID: requestID,
				})

			case agentruntime.AgentRuntimeEventError:
				remoteError = &agentruntime.RuntimeError{
					Code:      event.Code,
					Message:   event.Message,
					Retryable: event.Retryable,
				}

			case agentruntime.AgentRuntimeEventCompleted:
				// Runtime completed 只代表生成完成，数据库终态成功后才对外发送。
				// 双路径主结果在这里**只捕获、不发布**：正文必须等
				// FinalizeMainRun 的原子事务成功之后才对外可见。
				//
				// 快照必须**在接收点立即重建**，而不是等 runner 返回后再复制：
				// runner 返回之后事件对象仍可能被上层复用/改写，等到收尾时才拷贝
				// 就已经晚了。这里做的是**深拷贝**（指针与序列都换新地址），
				// 因此收尾等待期间对原对象的任何改写都污染不到提交参数与发布事实。
				if event.Output != nil && event.Output.MainResult != nil {
					mainResult = freezeMainResult(event.Output.MainResult)
				}
				callbackErr = nil

			default:
				callbackErr = agentruntime.ErrRuntimeInvalidResponse
			}

			if callbackErr != nil {
				return callbackErr
			}

			return nil
		},
	)

	// 读图落库失败必须排在所有分支之前：它是"已经收到结构化结果但没能保存"，
	// 要按固定的可重试错误码失败，而不是被当成调用方取消或协议错误。这里同时
	// 立即取消 runtimeCtx，后面的 delta 一个都不会再外发。
	if visionErr != nil {
		cancelRuntime()

		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			ErrVisionAnalysisPersistenceFailed,
		)
	}

	if callbackErr != nil {
		return s.settleCallbackFailure(
			started,
			runtimeContext,
			requestID,
			emit,
			callbackErr,
		)
	}

	if ctx.Err() != nil {
		return s.cancelAfterFailure(
			started,
			runtimeContext,
			ctx.Err(),
		)
	}

	if remoteError != nil {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			remoteError,
		)
	}

	if runtimeErr != nil {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			runtimeErr,
		)
	}

	// 双路径主线：拿到真实主结果就走**预编码闸门 + 原子完成**这条路；
	// 唯一允许没有主结果的 dual_path 收尾是图片非充分提前停止（保留图片
	// 专用行为，继续走下面的既有收尾）。
	if runSelection.Selection == agentruntime.AgentExecutionSelectionDualPath {
		switch {
		case mainResult != nil:
			return s.finishDualPathMainRun(
				runtimeCtx,
				started,
				runtimeContext,
				requestID,
				runSelection,
				mainResult,
				now,
				emit,
			)
		case hasImages && visionSettledStatus(visionStatus):
			// 图片专用澄清/重传：保持既有语义与既有事务。
		default:
			// 正常 dual_path 解题完成却没有主结果：固定失败，绝不拿 delta
			// 或旧自由文本补成答案。
			return s.failAndEmit(
				started,
				runtimeContext,
				requestID,
				emit,
				agentruntime.ErrRuntimeMissingTerminal,
			)
		}
	}

	// 非充分结论不进回答流程：正文就是协议校验过的澄清问题或重传原因，
	// 运行照常完成，回答增量恒为零。
	completedContent := answer.String()
	if visionSettledStatus(visionStatus) {
		completedContent = visionPrompt
	}

	if strings.TrimSpace(completedContent) == "" {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			agentruntime.ErrRuntimeMissingTerminal,
		)
	}

	finishedAt := s.currentTime()
	if finishedAt.Before(now) {
		finishedAt = now
	}

	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()

	// needs_clarification 走另一条完成路径：除了完成运行与助手消息，还要在
	// 同一个事务里创建一条待处理澄清，completed 事件因此带上澄清编号。
	// 其余状态保持原样：不创建澄清行，事件里也不会出现空的 clarification_id。
	clarificationID := ""

	if visionStatus == model.VisionAnalysisStatusNeedsClarification {
		completed, err := s.completeWithImageClarification(
			persistenceCtx,
			started,
			visionPrompt,
			finishedAt,
		)
		if err != nil {
			return err
		}

		clarificationID = completed.Clarification.ID
	} else if _, err := s.repository.Complete(
		persistenceCtx,
		repository.CompleteAgentRunInput{
			RunID:           started.ID,
			ExpectedVersion: started.Version,
			Content:         completedContent,
			FinishedAt:      finishedAt,
		},
	); err != nil {
		return err
	}

	s.invalidateRecentContext(persistenceCtx, runtimeContext)
	s.cacheNextRecentContext(
		persistenceCtx,
		runtimeContext,
		runtimeRequest.ContextPolicy.HistoryTurnLimit,
	)

	return emit(AgentRunStreamEvent{
		Type:            AgentRunStreamEventCompleted,
		RunID:           started.ID,
		RequestID:       requestID,
		VisionStatus:    visionStatus,
		NextAction:      visionNextAction(visionStatus),
		Prompt:          visionCompletedPrompt(visionStatus, visionPrompt),
		ClarificationID: clarificationID,
	})
}

// finishDualPathMainRun 把双路径主结果收尾成一次权威完成。
//
// 顺序是冻结的：**先**把最终公开载荷编码并校验字节上限（此时还没写任何成功
// 事实），**再**进 FinalizeMainRun 的原子事务，事务成功之后才把同一串字节
// 交给 handler 发布。因此"被校验的字节"就是"被写出的字节"，编码失败也不会
// 留下成功事实。
//
// runCtx 是**本次运行自己的总期限上下文**（runtimeCtx ＝ 外层请求上下文 +
// 冻结的主回答总时限）。收尾核验必须看它，而不是只看外层请求上下文：外层
// 请求可能仍然有效，但本次运行的总期限已经耗尽，那时照样不能再提交。
// 这里既不重置也不延长这个期限。
func (s *AgentRunStreamService) finishDualPathMainRun(
	runCtx context.Context,
	started *model.AgentRun,
	runtimeContext *repository.AgentRunRuntimeContext,
	requestID string,
	selection RunSelection,
	mainResult *agentruntime.AgentRuntimeMainResultOutput,
	now time.Time,
	emit func(AgentRunStreamEvent) error,
) error {
	if s.mainRunFinalizer == nil {
		// 未装配完成器：这是装配缺陷，固定失败关闭，不发 completed。
		return ErrAgentRuntimeUnavailable
	}

	// 收尾路径再冻结一次（幂等）：即使调用方传入的是共享对象，也保证预编码
	// 正文、最终提交参数与公开元数据来自**同一份独立事实**。
	mainResult = freezeMainResult(mainResult)

	finishedAt := s.currentTime()
	if finishedAt.Before(now) {
		finishedAt = now
	}

	finalizeInput, err := mapMainResultToFinalize(
		started.ID,
		started.Version,
		selection.AnswerMode,
		runtimeContext.Turn.Run.SourceRunID,
		mainResult,
		finishedAt,
	)
	if err != nil {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			ErrMainResultInvalid,
		)
	}

	completedEvent := AgentRunStreamEvent{
		Type:       AgentRunStreamEventCompleted,
		RunID:      started.ID,
		RequestID:  requestID,
		MainResult: buildMainResultPayload(mainResult),
	}
	encoded, err := EncodeAgentRunSSEPayload(completedEvent)
	if err != nil {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			ErrMainResultInvalid,
		)
	}
	if len(encoded) > maxMainResultFrameBytes {
		// 超限：零成功事实，走失败收口。
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			ErrMainResultTooLarge,
		)
	}
	completedEvent.PreEncoded = encoded

	// 进入独立持久化事务之前**再次**核验取消与总期限：堵住既有的那一次
	// ctx.Err() 检查之后、到真正落库之前的空隙。
	//
	// 核验对象是运行自己的总期限上下文：外部请求取消（外部取消会传播进来）
	// 与"外部请求仍有效但本次运行总期限已耗尽"都由这里覆盖，两者都会在提交
	// 之前被挡住，不会写出一个已经超期的成功事实。
	if runCtx != nil {
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return s.cancelAfterFailure(started, runtimeContext, ctxErr)
		}
	}

	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()

	if _, err := s.mainRunFinalizer.FinalizeMainRun(
		persistenceCtx,
		finalizeInput,
	); err != nil {
		switch {
		case errors.Is(err, repository.ErrAgentRunCommitOutcomeUnknown):
			// 结果未知：不重跑、不追加 Fail/Cancel、不发 completed，
			// 交由后续读取呈现权威状态。
			return err
		case errors.Is(err, repository.ErrAgentRunStateConflict):
			// 已有终态或 CAS 冲突：尊重真实赢家，绝不改写，也不发 completed。
			return err
		default:
			// 确定未完成（回滚确定）：走冻结失败流程，不能永久停在 running。
			// **保留底层原因**（判错用），但对外固定为可重试的持久化失败码，
			// 不回显底层错误文本，也不再谎报成"结果不合规范"。
			return s.failAndEmit(
				started,
				runtimeContext,
				requestID,
				emit,
				&mainRunSettlementError{
					code:  "main_result_persist_failed",
					cause: err,
				},
			)
		}
	}

	s.invalidateRecentContext(persistenceCtx, runtimeContext)
	s.cacheNextRecentContext(
		persistenceCtx,
		runtimeContext,
		mainRuntimeHistoryTurnLimit,
	)

	return emit(completedEvent)
}

// buildMainResultPayload 把协议主结果投影成**公开**载荷。
//
// 逐项复制**全部**允许公开的事实，包括候选身份与缺项列表：它们实时已知，就要
// 实时发布。历史侧读不到这三项只是因为**没有对应持久化列**，不能因此把实时
// 事实也一并删掉（那会把"实时已知"降级成"从不知道"）。
func buildMainResultPayload(
	result *agentruntime.AgentRuntimeMainResultOutput,
) *AgentRunMainResultPayload {
	if result == nil {
		return nil
	}
	payload := &AgentRunMainResultPayload{
		CandidateGeneration:      result.CandidateGeneration,
		CandidateID:              result.CandidateID,
		MissingInformation:       result.MissingInformation,
		ResultKind:               string(result.ResultKind),
		ExecutionPath:            result.ExecutionPath,
		UpgradedFromSimple:       result.UpgradedFromSimple,
		TerminationReason:        string(result.TerminationReason),
		Body:                     result.Body,
		SolverTurnsStarted:       result.SolverTurnsStarted,
		ModelRequestsStarted:     result.ModelRequestsStarted,
		ToolCallsStarted:         result.ToolCallsStarted,
		VerificationTurnsStarted: result.VerificationTurnsStarted,
		RevisionCount:            result.RevisionCount,
		ChargedTokens:            result.ChargedTokens,
		UsageEstimated:           result.UsageEstimated,
		ProtocolVersion:          result.ProtocolVersion,
	}
	if result.CheckStrength != nil {
		payload.CheckStrength = string(*result.CheckStrength)
	}
	if result.SourceRunID != nil {
		payload.SourceRunID = *result.SourceRunID
	}
	if result.ConfigVersion != nil {
		payload.ConfigVersion = *result.ConfigVersion
	}
	if result.PromptVersion != nil {
		payload.PromptVersion = *result.PromptVersion
	}
	if result.SchemaVersion != nil {
		payload.SchemaVersion = *result.SchemaVersion
	}
	return payload
}

// completeWithImageClarification 原子完成原运行并创建待处理澄清。
//
// 澄清问题只来自协议已经校验过的读图结论：仓储会再比一次分析行里的问题，
// 服务层既不拼写也不改写学生看到的问题。缺依赖时失败关闭——此时运行已经
// 收到 needs_clarification 结论，没有澄清行就等于把学生停在一步走不下去的
// 状态上。
func (s *AgentRunStreamService) completeWithImageClarification(
	ctx context.Context,
	started *model.AgentRun,
	clarificationQuestion string,
	finishedAt time.Time,
) (*repository.CompleteAgentRunWithImageClarificationResult, error) {
	if s.clarificationRepository == nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	completed, err := s.clarificationRepository.CompleteWithImageClarification(
		ctx,
		repository.CompleteAgentRunWithImageClarificationInput{
			RunID:                 started.ID,
			ExpectedVersion:       started.Version,
			FinishedAt:            finishedAt,
			ClarificationQuestion: clarificationQuestion,
		},
	)
	if err != nil {
		return nil, err
	}

	if completed == nil || completed.Clarification.ID == "" {
		// 提交后必须拿到澄清编号：拿不到就说明这组写入无法安全确认，
		// 不能用一个空编号骗客户端去调用回答接口。
		return nil, repository.ErrImageClarificationUnavailable
	}

	return completed, nil
}

// appendRuntimeStep 落库一条轻量步骤并按**真实错误分类**处理失败。
//
// 分类纪律（顺序即优先级）：
//  1. **请求取消 / 运行总期限**最高优先：直接终止，**不得**被下面的可降级分支
//     吞成"轨迹不完整告警"后继续跑；
//  2. 协议类错误（序号/字段非法、同序号不同事实、运行不存在、终态后追加）都是
//     **协议失败**，终止本次运行；
//  3. 只有**显式白名单**里的"步骤存储自身故障、且运行仍可继续"才降级为
//     trajectory_incomplete 告警并继续；
//  4. 未分类错误**默认终止**（fail-closed），绝不自动宣称它可降级。
func (s *AgentRunStreamService) appendRuntimeStep(
	ctx context.Context,
	started *model.AgentRun,
	requestID string,
	event agentruntime.AgentRuntimeEvent,
	emit func(AgentRunStreamEvent) error,
) error {
	if event.Step == nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}
	if s.stepRepository == nil {
		// 未装配步骤仓储：这是装配缺陷，固定失败关闭，不静默丢步骤。
		return ErrAgentRunStepUnavailable
	}

	step := model.AgentRunStep{
		RunID:        started.ID,
		StepNo:       event.Step.Sequence,
		Role:         string(event.Step.Role),
		Stage:        string(event.Step.Stage),
		Status:       string(event.Step.Status),
		DurationMS:   event.Step.DurationMS,
		Code:         event.Step.Code,
		EvidenceRefs: event.Step.EvidenceRefs,
	}
	if event.Step.Action != nil {
		action := string(*event.Step.Action)
		step.Action = &action
	}

	persisted, _, err := s.stepRepository.AppendStep(ctx, step)
	if err == nil {
		saved := persisted
		return emit(AgentRunStreamEvent{
			Type:      AgentRunStreamEventStep,
			RunID:     started.ID,
			RequestID: requestID,
			Step:      &saved,
		})
	}

	terminal, code, cause := classifyRuntimeStepError(ctx, err)
	if terminal {
		if cause != nil {
			// 取消与期限原样传播：调用方必须能用 errors.Is 辨别这两类归因。
			return cause
		}
		// 其余终止类：固定码 + 保留底层原因（供判别），展示文案固定。
		return &agentRunStepError{code: code, cause: err}
	}

	// 可降级：明确告知本请求轨迹不完整，**不**伪造核心失败、也不重跑模型。
	return emit(AgentRunStreamEvent{
		Type:          AgentRunStreamEventNotice,
		RunID:         started.ID,
		RequestID:     requestID,
		NoticeCode:    AgentRunStreamNoticeTrajectoryIncomplete,
		NoticeMessage: "本次回答的步骤记录不完整",
	})
}

// classifyRuntimeStepError 判定步骤写入失败是"必须终止"还是"可降级"。
//
// 返回 (是否终止, 固定码, 需要原样传播的原因)。
// **取消与期限保留各自的真实归因**：不把期限错误写成取消，也不丢掉原始 cause。
func classifyRuntimeStepError(ctx context.Context, err error) (bool, string, error) {
	// ① 取消/期限最高优先：先于任何"存储故障"判断，且原样传播 ctx 错误本身，
	//    因此 errors.Is(err, context.Canceled) 与 (err, context.DeadlineExceeded)
	//    都能正确辨别。
	if ctxErr := ctx.Err(); ctxErr != nil {
		return true, "", ctxErr
	}

	switch {
	case errors.Is(err, repository.ErrAgentRunStepInvalid):
		return true, "step_protocol_invalid", nil
	case errors.Is(err, repository.ErrAgentRunStepConflict):
		return true, "step_protocol_conflict", nil
	case errors.Is(err, repository.ErrAgentRunStepRunNotFound):
		return true, "step_run_not_found", nil
	case errors.Is(err, repository.ErrAgentRunStepTerminal):
		// 终态后追加是**终态竞争**：安全终止，不改写已终态的核心结果。
		return true, "step_after_terminal", nil
	}

	// ② 显式白名单：步骤存储自身的连接类故障，且运行仍可继续。
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "08") {
		return false, "step_store_unavailable", nil
	}

	// ③ 未分类错误默认终止（fail-closed），保留底层原因供判别。
	return true, "step_store_unclassified", nil
}

// agentRunStepError 是步骤写入的**受控终止错误**。
//
// 展示文案固定（不带正文、不夹带底层错误文本），但保留底层原因：
// errors.Is/As 仍能判别到具体的仓储哨兵。
type agentRunStepError struct {
	code string

	cause error
}

func (e *agentRunStepError) Error() string {
	return "agent runtime step rejected: " + e.code
}

func (e *agentRunStepError) Unwrap() error { return e.cause }

func recordPinDriftAssessment(
	recorder ConversationPinDriftRecorder,
	runtimeConfig config.AgentRuntimeConfig,
	userID string,
	conversationID string,
	requestID string,
	code string,
	emit func(AgentRunStreamEvent) error,
) error {
	if recorder == nil || emit == nil {
		return nil
	}

	var drift bool
	switch code {
	case "pin_drift":
		drift = true
	case "pin_related":
		drift = false
	default:
		return agentruntime.ErrRuntimeInvalidResponse
	}

	timeout := runtimeConfig.CleanupTimeout
	if timeout <= 0 {
		timeout = time.Second
	}
	persistenceCtx, cancel := context.WithTimeout(
		context.Background(),
		timeout,
	)
	defer cancel()

	shouldNotify, err := recorder.RecordDriftAssessment(
		persistenceCtx,
		userID,
		conversationID,
		drift,
	)
	if err != nil || !shouldNotify {
		return nil
	}

	return emit(AgentRunStreamEvent{
		Type:          AgentRunStreamEventNotice,
		RequestID:     requestID,
		NoticeCode:    "pin_drift",
		NoticeMessage: "当前问题似乎偏离了固定内容主题；如果要切换主题，可以解除当前固定内容。",
	})
}

func (s *AgentRunStreamService) failAndEmit(
	started *model.AgentRun,
	runtimeContext *repository.AgentRunRuntimeContext,
	requestID string,
	emit func(AgentRunStreamEvent) error,
	runtimeErr error,
) error {
	code, message, retryable := classifyFailure(runtimeErr)
	finishedAt := s.currentTime()
	if started.StartedAt != nil && finishedAt.Before(*started.StartedAt) {
		finishedAt = *started.StartedAt
	}

	persistenceCtx, cancelPersistence := s.newPersistenceContext()
	defer cancelPersistence()

	if _, err := s.repository.Fail(
		persistenceCtx,
		repository.FailAgentRunInput{
			RunID:           started.ID,
			ExpectedVersion: started.Version,
			FinishedAt:      finishedAt,
			ErrorCode:       code,
			ErrorMessage:    message,
		},
	); err != nil {
		return err
	}
	s.invalidateRecentContext(persistenceCtx, runtimeContext)

	if err := emit(AgentRunStreamEvent{
		Type:         AgentRunStreamEventError,
		RunID:        started.ID,
		RequestID:    requestID,
		ErrorCode:    code,
		ErrorMessage: message,
		Retryable:    retryable,
	}); err != nil {
		return err
	}

	return nil
}

func (s *AgentRunStreamService) cancelAfterFailure(
	started *model.AgentRun,
	runtimeContext *repository.AgentRunRuntimeContext,
	originalErr error,
) error {
	cleanupTimeout := s.runtimeConfig.CleanupTimeout
	if cleanupTimeout <= 0 {
		cleanupTimeout = time.Second
	}

	cleanupCtx, cancel := context.WithTimeout(
		context.Background(),
		cleanupTimeout,
	)
	defer cancel()

	_, err := s.repository.Cancel(
		cleanupCtx,
		repository.CancelAgentRunInput{
			RunID:           started.ID,
			ExpectedVersion: started.Version,
			FinishedAt:      s.finishTime(started),
		},
	)
	if err == nil {
		s.invalidateRecentContext(cleanupCtx, runtimeContext)
	}
	if err != nil &&
		!errors.Is(err, repository.ErrAgentRunStateConflict) {
		return fmt.Errorf("%w: cancel cleanup failed", originalErr)
	}

	return originalErr
}

// errStreamWriteFailure 标记"失败发生在向客户端写出或刷新的时候"。
//
// 它与业务语义失败必须分开：写出失败是**连接侧**问题（客户端断开、每帧写出
// 期限到期），既不是模型协议错误，也不该按确定失败去解释运行结果。
var errStreamWriteFailure = errors.New("agent run stream write failure")

// streamWriteFailureError 包装一次写出失败，同时保留底层原因。
//
// 保留 cause 是必需的：底层若是 ctx 取消或期限，errors.Is 仍要能判别出来；
// 而 Is 只对标记哨兵成立，因此两种归因可以同时成立且互不覆盖。
type streamWriteFailureError struct {
	cause error
}

func (e *streamWriteFailureError) Error() string {
	return errStreamWriteFailure.Error()
}

func (e *streamWriteFailureError) Unwrap() error { return e.cause }

func (e *streamWriteFailureError) Is(target error) bool {
	return target == errStreamWriteFailure
}

// settleCallbackFailure 按**冻结退出表**给回调期失败分类收口。
//
// 绝不把一切失败都写成 cancelled：
//   - 写出/刷新失败、请求取消、运行总期限 ⇒ 外部信号导致的停止，按取消收口；
//   - 终态竞争 ⇒ CAS 收口，只在版本仍匹配时生效，冲突被容忍，**不覆盖赢家**；
//   - 其余（模型协议非法、回答超长、步骤协议非法/冲突/运行不存在/存储未分类）
//     ⇒ **确定失败**，用固定错误码失败关闭，而不是谎报成用户取消。
func (s *AgentRunStreamService) settleCallbackFailure(
	started *model.AgentRun,
	runtimeContext *repository.AgentRunRuntimeContext,
	requestID string,
	emit func(AgentRunStreamEvent) error,
	callbackErr error,
) error {
	if errors.Is(callbackErr, errStreamWriteFailure) ||
		errors.Is(callbackErr, context.Canceled) ||
		errors.Is(callbackErr, context.DeadlineExceeded) {

		return s.cancelAfterFailure(started, runtimeContext, callbackErr)
	}

	// 步骤写入的**确定失败**（step_protocol_invalid / step_protocol_conflict /
	// step_run_not_found / step_after_terminal）：按冻结退出表**失败收口**，
	// 用各自的固定码对外报错，绝不再统一写成 cancelled。终态竞争同样落在这里，
	// 但它的 CAS 冲突会被容忍，因此已经落库的赢家结果一个字节都不会被改写。
	var stepErr *agentRunStepError
	if errors.As(callbackErr, &stepErr) {
		return s.failAndEmit(
			started,
			runtimeContext,
			requestID,
			emit,
			callbackErr,
		)
	}

	// 其余回调期失败保持**既有**收口语义（模型协议错误、回答超长、读图落库
	// 失败、来源评估失败等一律按原路径处理），本任务不据此扩大语义变更面。
	return s.cancelAfterFailure(started, runtimeContext, callbackErr)
}

// fixedFailureCoder 由"自带固定错误码"的受控失败实现，供分类器取码。
type fixedFailureCoder interface {
	FixedFailureCode() string
}

// FixedFailureCode 返回步骤写入的固定码。
func (e *agentRunStepError) FixedFailureCode() string { return e.code }

// mainRunSettlementError 是主结果落库的**确定失败**。
//
// 展示文案固定，绝不回显底层错误文本；底层原因仍由 Unwrap 保留，因此
// errors.Is/As 依然能判别到具体仓储哨兵，供日志与反证使用。
type mainRunSettlementError struct {
	code string

	cause error
}

func (e *mainRunSettlementError) Error() string {
	return "main run settlement failed: " + e.code
}

func (e *mainRunSettlementError) Unwrap() error { return e.cause }

// FixedFailureCode 返回主结果落库失败的固定码。
func (e *mainRunSettlementError) FixedFailureCode() string { return e.code }

// classifyFailure 先识别带固定码的受控失败，再回落到通用 Runtime 分类。
//
// 步骤协议非法、运行不存在、主结果超限、主结果确定落库失败都必须**原样透出
// 各自的固定码**，否则会被统一压成 runtime_unavailable，冻结退出表就落空了。
func classifyFailure(runtimeErr error) (string, string, bool) {
	var coded fixedFailureCoder
	if errors.As(runtimeErr, &coded) {
		code := coded.FixedFailureCode()
		if entry, known := fixedFailureMessages[code]; known {
			return code, entry.message, entry.retryable
		}

		return code, "AI 回答处理失败，请重试", false
	}

	switch {
	case errors.Is(runtimeErr, ErrAgentRunStepUnavailable):
		return "agent_run_step_unavailable", "AI 回答的过程记录暂时不可用", true
	case errors.Is(runtimeErr, ErrMainResultInvalid):
		return "main_result_invalid", "AI 回答的结果不合规范", false
	case errors.Is(runtimeErr, ErrMainResultTooLarge):
		return "main_result_too_large", "AI 回答超过允许的大小", false
	case errors.Is(runtimeErr, ErrMainResultPersistFailed):
		return "main_result_persist_failed", "AI 回答保存失败，请重试", true
	}

	return classifyRuntimeError(runtimeErr)
}

// fixedFailureMessages 是固定失败码对应的安全文案与可重试性。
//
// 文案固定：不带正文、不夹带底层错误文本；底层原因由 Unwrap 保留供判别。
var fixedFailureMessages = map[string]struct {
	message   string
	retryable bool
}{
	"step_protocol_invalid":      {"AI 回答的过程记录不合规范", false},
	"step_protocol_conflict":     {"AI 回答的过程记录出现冲突", false},
	"step_run_not_found":         {"AI 回答对应的运行记录不存在", false},
	"step_after_terminal":        {"该运行已经结束，无法再写入过程记录", false},
	"step_store_unclassified":    {"AI 回答的过程记录写入失败", true},
	"main_result_invalid":        {"AI 回答的结果不合规范", false},
	"main_result_too_large":      {"AI 回答超过允许的大小", false},
	"main_result_persist_failed": {"AI 回答保存失败，请重试", true},
}

func (s *AgentRunStreamService) invalidateRecentContext(
	ctx context.Context,
	runtimeContext *repository.AgentRunRuntimeContext,
) {
	if runtimeContext == nil {
		return
	}
	cache.InvalidateScopeBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheScope{
			Kind:           cache.ContextCacheKindMainRecent,
			UserID:         runtimeContext.UserID,
			ConversationID: runtimeContext.Turn.Run.ConversationID,
		},
	)
}

func (s *AgentRunStreamService) cacheNextRecentContext(
	ctx context.Context,
	runtimeContext *repository.AgentRunRuntimeContext,
	limit int,
) {
	if s == nil || s.contextCache == nil || runtimeContext == nil || limit < 1 {
		return
	}
	reader, ok := s.repository.(interface {
		GetNextMainRecentContextSnapshot(
			context.Context,
			string,
			string,
			int,
		) (*repository.MainRecentContextSnapshot, error)
	})
	if !ok {
		return
	}
	snapshot, err := reader.GetNextMainRecentContextSnapshot(
		ctx,
		runtimeContext.UserID,
		runtimeContext.Turn.Run.ConversationID,
		limit,
	)
	if err != nil || snapshot == nil || snapshot.HasActiveRun ||
		snapshot.DataVersion < 1 || snapshot.Boundary < 1 {
		return
	}
	cache.SetBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheKey{
			Scope: cache.ContextCacheScope{
				Kind:           cache.ContextCacheKindMainRecent,
				UserID:         runtimeContext.UserID,
				ConversationID: runtimeContext.Turn.Run.ConversationID,
			},
			DataVersion: snapshot.DataVersion,
			Boundary:    snapshot.Boundary,
			Limit:       limit,
		},
		snapshot.Value,
	)
}

func (s *AgentRunStreamService) currentTime() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}

	return s.now()
}

// newPersistenceContext 为终态落库提供不受客户端断开影响的短上下文。
func (s *AgentRunStreamService) newPersistenceContext() (
	context.Context,
	context.CancelFunc,
) {
	timeout := s.runtimeConfig.CleanupTimeout
	if timeout <= 0 {
		timeout = time.Second
	}

	return context.WithTimeout(context.Background(), timeout)
}

func (s *AgentRunStreamService) finishTime(
	started *model.AgentRun,
) time.Time {
	now := s.currentTime()
	if started.StartedAt != nil && now.Before(*started.StartedAt) {
		return *started.StartedAt
	}
	if now.Before(started.CreatedAt) {
		return started.CreatedAt
	}

	return now
}

func validateMainRuntimeContext(
	runtimeContext *repository.AgentRunRuntimeContext,
	userID string,
	requestID string,
) error {
	if runtimeContext == nil {
		return ErrAgentRunRuntimeContextInvalid
	}

	turn := runtimeContext.Turn
	if runtimeContext.UserID != userID ||
		turn.Run.RequestID != requestID ||
		turn.Run.Mode != model.AgentRunModeMain ||
		turn.Run.Status != model.AgentRunStatusPending ||
		turn.Run.UserMessageID == nil ||
		turn.Run.AssistantMessageID == nil ||
		*turn.Run.UserMessageID != turn.UserMessage.ID ||
		*turn.Run.AssistantMessageID != turn.AssistantMessage.ID ||
		turn.UserMessage.ConversationID != turn.Run.ConversationID ||
		turn.AssistantMessage.ConversationID != turn.Run.ConversationID {
		return ErrAgentRunNotStreamable
	}

	if runtimeContext.UserStatus != model.UserStatusActive {
		return ErrUserDisabled
	}

	if runtimeContext.UserRole != model.UserRoleStudent &&
		runtimeContext.UserRole != model.UserRoleTeacher {
		return ErrAIConversationForbidden
	}

	if runtimeContext.ConversationSubject == nil ||
		runtimeContext.ConversationEducationStage == nil ||
		!isRuntimeSubject(*runtimeContext.ConversationSubject) ||
		!isRuntimeEducationStage(*runtimeContext.ConversationEducationStage) {
		return ErrAgentRunRuntimeContextInvalid
	}

	if turn.UserMessage.Role != model.MessageRoleUser ||
		turn.UserMessage.Status != model.MessageStatusCompleted ||
		strings.TrimSpace(turn.UserMessage.Content) == "" ||
		turn.AssistantMessage.Role != model.MessageRoleAssistant ||
		turn.AssistantMessage.Status != model.MessageStatusPending {
		return ErrAgentRunNotStreamable
	}

	return nil
}

// buildContinuationContext 构造通用补问继续的协议上下文。
//
// 纪律（冻结）：
//   - `source_question_content` 取**链首**原题逐字；`clarification_question` 取
//     被回复的补问逐字；
//   - `answer_content` 取**本次运行权威用户消息**的正文，与请求里的
//     `message.content` 逐字相同（协议会再比一次，不一致整体拒绝）；
//   - `required_message_ids` 只包含**已完成的来源消息**，不含本次消息；
//   - 构造前做窗口自检：必要引用必须落在本次请求实际会加载的历史窗口内，
//     否则**整体拒绝**，不截断必要来源后继续。
func (s *AgentRunStreamService) buildContinuationContext(
	ctx context.Context,
	runtimeContext *repository.AgentRunRuntimeContext,
	sourceRunID string,
) (*agentruntime.AgentRuntimeContinuationContext, error) {
	if s.continuationFacts == nil {
		return nil, ErrDualPathUnavailable
	}

	facts, err := s.continuationFacts.LoadContinuationSource(
		ctx,
		runtimeContext.UserID,
		runtimeContext.Turn.Run.ConversationID,
		sourceRunID,
		repository.MaxContinuationRequiredMessageIDs,
	)
	if err != nil {
		return nil, err
	}

	if err := s.continuationFacts.VerifyContinuationWindow(
		ctx,
		runtimeContext.UserID,
		runtimeContext.Turn.Run.ConversationID,
		runtimeContext.Turn.UserMessage.SequenceNumber,
		mainRuntimeHistoryTurnLimit,
		facts.RequiredMessageIDs,
	); err != nil {
		return nil, err
	}

	return &agentruntime.AgentRuntimeContinuationContext{
		SourceRunID:           facts.SourceRunID,
		SourceMessageID:       facts.SourceMessageID,
		SourceQuestionContent: facts.SourceQuestionContent,
		ClarificationQuestion: facts.ClarificationQuestion,
		// 本次补充就是本次运行的权威用户消息正文；同一个值也进 message.content，
		// 因此两者逐字一致。
		AnswerContent:      runtimeContext.Turn.UserMessage.Content,
		RequiredMessageIDs: facts.RequiredMessageIDs,
	}, nil
}

// buildMainRuntimeRequest 把仓储读出的上下文装配成协议请求。
func buildMainRuntimeRequest(
	runtimeContext *repository.AgentRunRuntimeContext,
	started *model.AgentRun,
	startedAt time.Time,
	totalTimeout time.Duration,
	images []agentruntime.AgentRuntimeImage,
	reusableVisionAnalysis *agentruntime.AgentRuntimeReusableVisionAnalysis,
	selection RunSelection,
	continuationContext *agentruntime.AgentRuntimeContinuationContext,
) (agentruntime.AgentRuntimeRequest, error) {
	if runtimeContext == nil || started == nil ||
		runtimeContext.ConversationSubject == nil ||
		runtimeContext.ConversationEducationStage == nil ||
		runtimeContext.Turn.UserMessage.ID == "" {
		return agentruntime.AgentRuntimeRequest{}, ErrAgentRunRuntimeContextInvalid
	}

	if totalTimeout <= 0 {
		totalTimeout = time.Nanosecond
	}

	// 澄清继续运行在这里把强制上下文装进请求：原问题、原分析与澄清问答都从
	// 仓储读出的事实转成协议结构，装配失败按稳定错误处理，绝不降级成普通问题。
	clarificationContext, err := buildRuntimeClarificationContext(
		runtimeContext,
	)
	if err != nil {
		return agentruntime.AgentRuntimeRequest{}, err
	}

	request := agentruntime.AgentRuntimeRequest{
		ContractVersion: agentruntime.ContractVersion,
		RequestID:       started.RequestID,
		RunID:           started.ID,
		Mode:            agentruntime.AgentRunModeMain,
		MemorySearchMode: agentruntime.AgentMemorySearchMode(
			started.MemorySearchMode,
		),
		User: agentruntime.AgentRuntimeUser{
			ID:   runtimeContext.UserID,
			Role: agentruntime.AgentUserRole(runtimeContext.UserRole),
		},
		Conversation: agentruntime.AgentRuntimeConversation{
			ID:             started.ConversationID,
			Subject:        agentruntime.AgentSubject(*runtimeContext.ConversationSubject),
			EducationStage: agentruntime.AgentEducationStage(*runtimeContext.ConversationEducationStage),
		},
		Message: agentruntime.AgentRuntimeMessage{
			ID:             runtimeContext.Turn.UserMessage.ID,
			SequenceNumber: runtimeContext.Turn.UserMessage.SequenceNumber,
			Content:        runtimeContext.Turn.UserMessage.Content,
		},
		ContextPolicy: agentruntime.AgentRuntimeContextPolicy{
			BeforeSequence:   runtimeContext.Turn.UserMessage.SequenceNumber,
			HistoryTurnLimit: mainRuntimeHistoryTurnLimit,
			MemoryEnabled:    false,
		},
		Locale:     agentruntime.AgentLocaleChinese,
		DeadlineAt: startedAt.Add(totalTimeout),
		// 图片与复用候选只对带图主线出现：纯文字运行两个字段都是 nil，
		// 编码时被 omitempty 丢掉，请求 JSON 保持原样。
		Images:                 images,
		ReusableVisionAnalysis: reusableVisionAnalysis,
		// 澄清上下文同样只在澄清继续运行（或它的直接重试）出现：
		// 普通运行保持 nil，字段完全不出现在请求 JSON 里。
		ClarificationContext: clarificationContext,
		// 通用补问继续的上下文；普通提问保持 nil，字段不出现在请求 JSON 里。
		ContinuationContext: continuationContext,
	}

	// 执行选择与回答模式**只在 dual_path 请求里显式写入**：两者都是 omitempty，
	// legacy 请求保持零值 ⇒ 字段完全不出现在请求 JSON 里，字节与接入新路径之前
	// 逐字一致。内部快照仍然保留（收尾、验收、发布都读它）。
	if selection.Selection == agentruntime.AgentExecutionSelectionDualPath {
		request.ExecutionSelection = selection.Selection
		request.AnswerMode = agentruntime.AgentAnswerMode(selection.AnswerMode)
	}

	if err := request.Validate(); err != nil {
		return agentruntime.AgentRuntimeRequest{}, ErrAgentRunRuntimeContextInvalid
	}

	return request, nil
}

// buildRuntimeClarificationContext 把仓储读出的澄清事实转成协议结构。
//
// 普通运行在这里拿到 nil，请求里不会出现该字段；澄清继续运行（或它的直接
// 重试）拿到强制上下文。
//
// 来源分析按协议唯一的紧凑编码口径解码：解不出来、状态不是待澄清、澄清问题
// 与分析里那一份不一致，都在这里被拒。任何一处断裂都返回稳定错误，不降级成
// 普通问题——学生已经回答了澄清，丢掉上下文就等于让模型在没有原题目的情况下
// 重新回答一遍。
func buildRuntimeClarificationContext(
	runtimeContext *repository.AgentRunRuntimeContext,
) (*agentruntime.AgentRuntimeClarificationContext, error) {
	if runtimeContext == nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	stored := runtimeContext.Clarification
	if stored == nil {
		return nil, nil
	}

	// resolved 的澄清按迁移约束必然有回答与来源运行；缺任何一项都是结构不完整，
	// 不能按"没有澄清"处理。
	if stored.Clarification.AnswerContent == nil ||
		stored.Clarification.SourceRunID == nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	source, err := decodeStoredVisionCandidate(stored.SourceAnalysis)
	if err != nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	context := &agentruntime.AgentRuntimeClarificationContext{
		ID:                    stored.Clarification.ID,
		SourceMessageID:       stored.Clarification.SourceMessageID,
		SourceRunID:           *stored.Clarification.SourceRunID,
		SourceQuestionContent: stored.SourceQuestion,
		ClarificationQuestion: stored.Clarification.QuestionContent,
		AnswerContent:         *stored.Clarification.AnswerContent,
		SourceVisionAnalysis:  *source,
	}

	if err := context.Validate(); err != nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	return context, nil
}

func classifyRuntimeError(
	runtimeErr error,
) (string, string, bool) {
	var remoteError *agentruntime.RuntimeError
	if errors.As(runtimeErr, &remoteError) {
		return remoteError.Code, remoteError.Message, remoteError.Retryable
	}

	switch {
	case errors.Is(runtimeErr, context.DeadlineExceeded),
		errors.Is(runtimeErr, agentruntime.ErrRuntimeNoEventTimeout):
		return agentRunStreamErrorRuntimeTimeout,
			agentRunStreamMessageRuntimeTimeout,
			true

	case errors.Is(runtimeErr, ErrVisionAnalysisPersistenceFailed):
		return agentRunStreamErrorVisionPersistence,
			agentRunStreamMessageVisionPersistence,
			true

	case errors.Is(runtimeErr, agentruntime.ErrRuntimeAnswerTooLarge):
		return agentRunStreamErrorAnswerTooLarge,
			agentRunStreamMessageAnswerTooLarge,
			true

	case errors.Is(runtimeErr, agentruntime.ErrRuntimeInvalidResponse),
		errors.Is(runtimeErr, agentruntime.ErrRuntimeEventTooLarge),
		errors.Is(runtimeErr, agentruntime.ErrRuntimeMissingTerminal),
		errors.Is(runtimeErr, agentruntime.ErrRuntimeEventOrder):
		return agentRunStreamErrorRuntimeProtocol,
			agentRunStreamMessageRuntimeProtocol,
			true

	default:
		return agentRunStreamErrorRuntimeUnavailable,
			agentRunStreamMessageRuntimeUnavailable,
			true
	}
}

func isRuntimeSubject(value string) bool {
	return value == string(agentruntime.AgentSubjectMath) ||
		value == string(agentruntime.AgentSubjectPhysics)
}

func isRuntimeEducationStage(value string) bool {
	switch value {
	case string(agentruntime.AgentEducationStagePrimary),
		string(agentruntime.AgentEducationStageMiddle),
		string(agentruntime.AgentEducationStageHigh):
		return true
	default:
		return false
	}
}

// buildAgentRunRuntimeImages 校验并签名本次运行要交给 Runtime 的图片。
//
// 纯文字、旁路与复习运行直接返回 nil：没有图片时既不查库也不调签名，行为与
// 接入读图之前完全一致。带图运行的生命周期判断全部使用同一条 SQL 返回的数据库
// 观察时间——多实例部署下各进程本地时钟有偏差，用本机时间会把已经过期的图片
// 当成可用。任何一张不满足都失败关闭，绝不退回"丢掉图片按纯文字提问"。
func (s *AgentRunStreamService) buildAgentRunRuntimeImages(
	ctx context.Context,
	runtimeContext *repository.AgentRunRuntimeContext,
) ([]agentruntime.AgentRuntimeImage, []repository.VisionSourceFingerprintImage, error) {
	if runtimeContext == nil {
		return nil, nil, ErrAgentRunRuntimeContextInvalid
	}

	images := runtimeContext.Turn.Images
	if len(images) == 0 {
		return nil, nil, nil
	}

	// 带图却缺少签名能力、缺少视觉仓储，或读取期限配置非正数，都属于装配
	// 错误：这里失败关闭，由 Handler 映射成固定的 503。
	if s.internalImageSigner == nil || s.visionRepository == nil ||
		s.visionOptions.InternalReadTTL <= 0 {
		return nil, nil, ErrAgentRunObjectStorageUnavailable
	}

	observedAt := runtimeContext.ObservedAt
	if observedAt.IsZero() {
		return nil, nil, ErrAgentRunRuntimeContextInvalid
	}

	// 先整批校验、再整批签名：中间任何一张不满足都失败关闭，而且失败发生在
	// 任何一次签名之前。否则第二张图片已经过期时，第一张的临时地址早就签出来
	// 了——虽然它不会被使用，但"带图运行要么整批成立、要么一张都不签"是更容易
	// 守住的边界。
	fingerprintImages := make(
		[]repository.VisionSourceFingerprintImage,
		0,
		len(images),
	)

	for index, image := range images {
		// 消息图片按 ordinal 连续绑定、从 1 开始，这里按位次取同一个序号：
		// 来源指纹里的 ordinal 必须与数据库行一致。
		if image.Status != model.AIImageStatusReady ||
			image.ObjectKey == nil ||
			*image.ObjectKey == "" ||
			!image.ExpiresAt.After(observedAt) {
			return nil, nil, ErrAgentRunRuntimeContextInvalid
		}

		fingerprintImages = append(
			fingerprintImages,
			repository.VisionSourceFingerprintImage{
				Ordinal: index + 1,
				ID:      image.ID,
				SHA256:  image.SHA256,
			},
		)
	}

	descriptors := make([]agentruntime.AgentRuntimeImage, 0, len(images))

	for index, image := range images {
		fetchURL, err := s.internalImageSigner.PresignInternalRead(
			ctx,
			storage.PresignInternalReadInput{
				ObjectKey: *image.ObjectKey,
				Expires:   s.visionOptions.InternalReadTTL,
			},
		)
		if err != nil || fetchURL == "" {
			// 底层签名错误会带上对象键或临时地址，一律不进入错误链。
			return nil, nil, ErrAgentRunObjectStorageUnavailable
		}

		descriptors = append(descriptors, agentruntime.AgentRuntimeImage{
			ID:        image.ID,
			Ordinal:   index + 1,
			MimeType:  agentruntime.AgentRuntimeImageMimeType(image.MIMEType),
			SizeBytes: image.SizeBytes,
			Width:     image.Width,
			Height:    image.Height,
			SHA256:    hex.EncodeToString(image.SHA256),
			FetchURL:  fetchURL,
			ExpiresAt: observedAt.Add(s.visionOptions.InternalReadTTL),
		})
	}

	return descriptors, fingerprintImages, nil
}

// visionClarificationSource 返回本次读图的澄清专用来源事实。
//
// 普通运行拿到 nil：请求里不会出现澄清上下文，指纹仍由调用方按消息正文与
// 图片算好。澄清继续运行（或它的直接重试）拿到三个字段，全部取自已经通过
// 校验的澄清行与来源分析行：
//
//   - 澄清编号：候选读取与落库两侧都用它区分这是哪一条澄清的继续；
//   - 原运行指纹：必须取来源分析行自己落库的那 32 字节。它不是本次消息或
//     当前运行重算出来的值——候选行是按原运行那枚指纹落库的，换一枚就永远
//     匹配不上；
//   - 规范化回答：澄清行落库前已经校验过首尾无空白、1～2000 字符，这里
//     原样传递，不做二次改写。
//
// 任何一项缺失都返回上下文错误：少了来源事实，这次读图就会被当成普通带图
// 运行，保存与候选两侧按两套口径各记一笔。
func visionClarificationSource(
	runtimeContext *repository.AgentRunRuntimeContext,
) (*repository.VisionAnalysisClarificationSource, error) {
	if runtimeContext == nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	stored := runtimeContext.Clarification
	if stored == nil {
		return nil, nil
	}

	if stored.Clarification.AnswerContent == nil {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	if len(stored.SourceAnalysis.SourceFingerprint) !=
		visionClarificationSourceFingerprintLength {
		return nil, ErrAgentRunRuntimeContextInvalid
	}

	return &repository.VisionAnalysisClarificationSource{
		ClarificationID: stored.Clarification.ID,
		SourceFingerprint: append(
			[]byte(nil),
			stored.SourceAnalysis.SourceFingerprint...,
		),
		AnswerContent: *stored.Clarification.AnswerContent,
	}, nil
}

// loadReusableVisionCandidate 读取直接父运行上可以复用的读图结果。
//
// 只在"直接重试父运行"这一种情况下查：不递归沿重试链向上搜索，避免把很久
// 以前、图片早已不同的分析当成候选。候选能否复用由仓储按候选行自己的三个版本
// 字段重算指纹后决定；读出来的行还要在这里再走一次严格解码与校验，解不出来就
// 当作没有候选——版本不兼容是正常情况，不是用户错误，重新读图即可。
func (s *AgentRunStreamService) loadReusableVisionCandidate(
	ctx context.Context,
	runtimeContext *repository.AgentRunRuntimeContext,
	fingerprintImages []repository.VisionSourceFingerprintImage,
	clarification *repository.VisionAnalysisClarificationSource,
) (*agentruntime.AgentRuntimeReusableVisionAnalysis, error) {
	// 澄清继续运行把专用来源事实一并交给仓储：候选行是按澄清指纹落库的，
	// 少了这三个字段就永远匹配不上，只能当成没有候选。
	if s.visionRepository == nil || len(fingerprintImages) == 0 {
		return nil, nil
	}

	turn := runtimeContext.Turn
	if turn.Run.RetryOfRunID == nil {
		return nil, nil
	}

	candidate, err := s.visionRepository.LoadVisionAnalysisCandidate(
		ctx,
		repository.VisionAnalysisCandidateQuery{
			RunID:          turn.Run.ID,
			UserID:         runtimeContext.UserID,
			ConversationID: turn.Run.ConversationID,
			MessageContent: turn.UserMessage.Content,
			Images:         fingerprintImages,
			Clarification:  clarification,
		},
	)
	if err != nil {
		return nil, err
	}

	if candidate == nil {
		return nil, nil
	}

	reusable, err := decodeStoredVisionCandidate(*candidate)
	if err != nil {
		return nil, nil
	}

	return reusable, nil
}

// decodeStoredVisionCandidate 把仓储行还原成经过严格校验的复用候选。
//
// 先拼成线上形状再交给候选自己的严格解码：未知字段、缺少来源字段、分析本身
// 不合法都会在这里被拒，避免把一行坏数据当成可复用结果发给 Runtime。
func decodeStoredVisionCandidate(
	stored model.MessageVisionAnalysis,
) (*agentruntime.AgentRuntimeReusableVisionAnalysis, error) {
	envelope, err := json.Marshal(struct {
		Analysis json.RawMessage `json:"analysis"`

		ModelName string `json:"model_name"`

		PromptVersion string `json:"prompt_version"`

		PersistenceSchemaVersion string `json:"persistence_schema_version"`

		Repaired bool `json:"repaired"`
	}{
		Analysis:                 json.RawMessage(stored.AnalysisJSON),
		ModelName:                stored.ModelName,
		PromptVersion:            stored.PromptVersion,
		PersistenceSchemaVersion: stored.SchemaVersion,
		Repaired:                 stored.Repaired,
	})
	if err != nil {
		return nil, err
	}

	var reusable agentruntime.AgentRuntimeReusableVisionAnalysis
	if err := json.Unmarshal(envelope, &reusable); err != nil {
		return nil, err
	}

	return &reusable, nil
}

// persistVisionAnalysis 完成读图结果落库的全部步骤。
//
// 顺序固定：先独立校验事件与请求（不因为"客户端已经检查过"就直接入库）、再按
// 协议唯一的紧凑编码口径重新编码分析、计算来源指纹与精简投影，最后同步写入。
// 任何一步失败都返回错误，由调用方取消运行并按固定错误码失败：结构化结果不
// 落库就绝不外发。
func (s *AgentRunStreamService) persistVisionAnalysis(
	ctx context.Context,
	started *model.AgentRun,
	runtimeContext *repository.AgentRunRuntimeContext,
	request agentruntime.AgentRuntimeRequest,
	fingerprintImages []repository.VisionSourceFingerprintImage,
	clarification *repository.VisionAnalysisClarificationSource,
	event agentruntime.AgentRuntimeEvent,
) error {
	// nil 表示普通带图运行，非 nil 表示这次读图属于澄清继续运行：两者
	// 的来源口径不同，落库入口按它分叉。
	if s.visionRepository == nil || started == nil || runtimeContext == nil {
		return ErrAgentRunRuntimeContextInvalid
	}

	if err := event.Validate(); err != nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	if err := event.ValidateForRequest(request); err != nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	if event.VisionAnalysis == nil || event.VisionSource == nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	// 落库用的字节必须与协议校验用的是同一份紧凑编码。这里不能改用
	// json.Marshal：外层编码会用默认选项把 MarshalJSON 的返回值重新转义一遍，
	// < > & 因此膨胀成六字节转义写法，让一份已经通过 64 KiB 校验的合法分析在
	// 落库时被误判超限（internal/agentruntime 有正反两面的字节用例）。
	encoded, err := event.VisionAnalysis.MarshalCompactJSON()
	if err != nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	// 协议边界已经按 64 KiB 卡过一次，这里按将要写入的字节复校一遍：
	// 数据库的 JSONB 长度约束是最后一道护栏，不该由它来兜底。
	if len(encoded) > agentruntime.MaxVisionAnalysisBytes {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	// 两种来源口径在落库入口分叉。普通带图运行的指纹仍由这里算好：图片
	// 已经固化在指纹里，落库时不再重复传图片。澄清继续运行的指纹只有一个
	// 作者（仓储）：这里只交澄清编号、原运行指纹与规范化回答，并保持来源
	// 指纹为空，避免同一枚指纹有两位作者。
	var fingerprint []byte

	if clarification == nil {
		fingerprint, err = repository.ComputeVisionSourceFingerprint(
			repository.VisionSourceFingerprintInput{
				MessageContent: runtimeContext.Turn.UserMessage.Content,
				Images:         fingerprintImages,
				ModelName:      event.VisionSource.ModelName,
				PromptVersion:  event.VisionSource.PromptVersion,
				SchemaVersion:  event.VisionSource.PersistenceSchemaVersion,
			},
		)
		if err != nil {
			return ErrAgentRunRuntimeContextInvalid
		}
	}

	projection, err := repository.BuildVisionAnalysisProjection(
		repository.VisionAnalysisProjectionInput{
			Status:                string(event.VisionAnalysis.Status),
			CombinedProblemText:   event.VisionAnalysis.CombinedProblemText,
			ClarificationQuestion: event.VisionAnalysis.ClarificationQuestion,
			ReuploadReason:        event.VisionAnalysis.ReuploadReason,
			UncertaintyDescriptions: visionUncertaintyDescriptions(
				*event.VisionAnalysis,
			),
		},
	)
	if err != nil {
		return agentruntime.ErrRuntimeInvalidResponse
	}

	saveInput := repository.SaveMessageVisionAnalysisInput{
		MessageID:         runtimeContext.Turn.UserMessage.ID,
		AgentRunID:        started.ID,
		SourceFingerprint: fingerprint,
		Status:            string(event.VisionAnalysis.Status),
		ModelName:         event.VisionSource.ModelName,
		PromptVersion:     event.VisionSource.PromptVersion,
		SchemaVersion:     event.VisionSource.PersistenceSchemaVersion,
		Repaired:          event.VisionSource.Repaired,
		AnalysisJSON:      encoded,
		CompactProjection: projection,
	}

	if clarification != nil {
		// 有序图片与澄清来源一起交给仓储：它按当前图片顺序重算澄清指纹。
		// SourceFingerprint 保持为空，仓储拒绝既给指纹又给澄清来源的调用。
		saveInput.Clarification = clarification
		saveInput.Images = fingerprintImages
	}

	if _, err := s.visionRepository.SaveMessageVisionAnalysis(
		ctx,
		saveInput,
	); err != nil {
		// 保存结果不确定也走这里：用户重试时可以通过已经落库的行复用。
		return ErrVisionAnalysisPersistenceFailed
	}

	return nil
}

// visionSafePrompt 返回可以直接交给用户的提示文本。
//
// 只使用协议里已经校验过的澄清问题或重传原因：这两个字段本来就是给用户看的
// 内容。结构化分析（图片描述、疑点、跨图说明）绝不外发。
func visionSafePrompt(analysis agentruntime.AgentRuntimeVisionAnalysis) string {
	switch analysis.Status {
	case agentruntime.AgentVisionStatusNeedsClarification:
		if analysis.ClarificationQuestion != nil {
			return *analysis.ClarificationQuestion
		}

	case agentruntime.AgentVisionStatusNeedsReupload:
		if analysis.ReuploadReason != nil {
			return *analysis.ReuploadReason
		}
	}

	return ""
}

// visionUncertaintyDescriptions 按原顺序取出疑点描述，供精简投影使用。
func visionUncertaintyDescriptions(
	analysis agentruntime.AgentRuntimeVisionAnalysis,
) []string {
	descriptions := make([]string, 0, len(analysis.Uncertainties))

	for _, uncertainty := range analysis.Uncertainties {
		descriptions = append(descriptions, uncertainty.Description)
	}

	return descriptions
}

// visionSettledStatus 判断读图结论是否把用户停在下一步动作上。
//
// 这两种状态不进回答流程：助手消息正文就是提示文本，回答增量恒为零。
func visionSettledStatus(status string) bool {
	return status == model.VisionAnalysisStatusNeedsClarification ||
		status == model.VisionAnalysisStatusNeedsReupload
}

// visionNextAction 返回带图运行完成后客户端应当执行的动作。
//
// 纯文字运行的状态是空字符串，返回空值：completed 事件的 JSON 与接入读图
// 之前逐字节一致。
func visionNextAction(status string) string {
	switch status {
	case model.VisionAnalysisStatusSufficient:
		return "completed"

	case model.VisionAnalysisStatusNeedsClarification:
		return "answer_image_clarification"

	case model.VisionAnalysisStatusNeedsReupload:
		return "reupload_images"
	}

	return ""
}

// visionCompletedPrompt 只在非充分结论时把提示文本带进 completed 事件。
func visionCompletedPrompt(status string, prompt string) string {
	if visionSettledStatus(status) {
		return prompt
	}

	return ""
}
